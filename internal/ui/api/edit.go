package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/mnorrsken/kur8io/internal/ui/edit"
	"github.com/mnorrsken/kur8io/internal/ui/model"
)

// Editor reads and writes rules with a user's own token.
type Editor interface {
	accessor
	Get(ctx context.Context, token, resource, name string) (map[string]any, error)
	Update(ctx context.Context, token, resource string, o map[string]any, user string, dryRun bool) (map[string]any, error)
}

// EnableEditing lets signed-in users change checks, runbooks and policies.
// token is as in EnableApprovals.
func (s *Server) EnableEditing(token func(*http.Request) (string, error), e Editor) {
	s.token, s.editor = token, e
}

// maxEdit is more than any rule needs; the API server takes objects up to
// about 1.5 MB.
const maxEdit = 1 << 20

// Editable is an object as a person can change it.
type Editable struct {
	UserState
	YAML string `json:"yaml,omitempty"`
	// Version of the object that the YAML shows; an edit sends it back.
	Version   string           `json:"version,omitempty"`
	ManagedBy *model.ManagedBy `json:"managedBy,omitempty"`
}

// EditResult is what an edit does, or would do in a dry run: the object before,
// and after it with the defaults that the API server fills in.
type EditResult struct {
	Before string `json:"before"`
	After  string `json:"after"`
}

func (s *Server) editState(r *http.Request, resource, name string) (UserState, string) {
	if s.editor == nil {
		return UserState{State: "off"}, ""
	}
	return s.userState(r, s.editor, model.Ask{Verb: "update", Resource: resource, Name: name})
}

func readOnly(m *model.ManagedBy) string {
	return "this object belongs to " + m.Tool + ". Change it there: " + m.Tool + " would undo a change made here"
}

func (s *Server) editable(w http.ResponseWriter, r *http.Request) {
	resource, name := r.PathValue("resource"), r.PathValue("name")
	if edit.Kinds[resource] == "" {
		writeError(w, http.StatusNotFound, resource+" cannot be edited")
		return
	}
	st, tok := s.editState(r, resource, name)
	if st.State != "ok" {
		writeJSON(w, Editable{UserState: st})
		return
	}
	live, err := s.editor.Get(r.Context(), tok, resource, name)
	if err != nil {
		writeEditError(w, err)
		return
	}
	out := Editable{UserState: st, Version: edit.Version(live), ManagedBy: edit.ManagedBy(live)}
	if !out.ManagedBy.Editable() {
		out.State, out.Message = "denied", readOnly(out.ManagedBy)
	}
	if out.YAML, err = edit.YAML(edit.Form(live)); err != nil {
		writeEditError(w, err)
		return
	}
	writeJSON(w, out)
}

// edit saves a changed object, or says in a dry run what saving would do. Like
// approve, it never answers 401.
func (s *Server) edit(w http.ResponseWriter, r *http.Request) {
	resource, name := r.PathValue("resource"), r.PathValue("name")
	if s.editor == nil {
		writeError(w, http.StatusForbidden, "editing is not enabled")
		return
	}
	if edit.Kinds[resource] == "" {
		writeError(w, http.StatusNotFound, resource+" cannot be edited")
		return
	}
	if !fromThisUI(w, r) {
		return
	}
	var in struct {
		YAML    string `json:"yaml"`
		Version string `json:"version"`
		// DryRun must be there: a client that forgets it must not save.
		DryRun *bool `json:"dryRun"`
	}
	if err := decode(w, r, maxEdit, &in); err != nil || in.Version == "" || in.DryRun == nil {
		writeError(w, http.StatusBadRequest, "send yaml, dryRun and the version that was edited")
		return
	}
	st, tok := s.editState(r, resource, name)
	if st.State != "ok" {
		writeError(w, http.StatusForbidden, st.Message)
		return
	}
	before, after, err := s.write(r.Context(), tok, resource, name, in.YAML, in.Version, st.User, *in.DryRun)
	if err != nil {
		slog.Info("edit refused", "resource", resource, "name", name, "user", st.User, "dryRun", *in.DryRun, "err", err)
		writeEditError(w, err)
		return
	}
	var out EditResult
	if out.Before, err = edit.YAML(edit.Form(before)); err == nil {
		out.After, err = edit.YAML(edit.Form(after))
	}
	if !*in.DryRun {
		slog.Info("object changed", "resource", resource, "name", name, "user", st.User)
	}
	if err != nil {
		writeEditError(w, err)
		return
	}
	writeJSON(w, out)
}

// errChanged means that the object is not the one that the user edited.
var errChanged = errors.New("somebody changed this object after you opened it")

// errManaged means that the object may not be edited here.
type errManaged struct{ by *model.ManagedBy }

func (e errManaged) Error() string { return readOnly(e.by) }

func (s *Server) write(ctx context.Context, tok, resource, name, text, version, user string, dryRun bool) (before, after map[string]any, err error) {
	// Kuratio writes the status all the time. Between our read and write that
	// is a conflict although nobody changed the rule, so read it again.
	for try := range 5 {
		if try > 0 {
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-time.After(time.Duration(try) * 50 * time.Millisecond):
			}
		}
		before, err = s.editor.Get(ctx, tok, resource, name)
		if err != nil {
			return nil, nil, err
		}
		if m := edit.ManagedBy(before); !m.Editable() {
			return nil, nil, errManaged{m}
		}
		if edit.Version(before) != version {
			return nil, nil, errChanged
		}
		var o map[string]any
		if o, err = edit.Apply(before, text); err != nil {
			return nil, nil, err
		}
		after, err = s.editor.Update(ctx, tok, resource, o, user, dryRun)
		if !apierrors.IsConflict(err) {
			return before, after, err
		}
	}
	return nil, nil, err
}

// statusText is the API server's own words, without what says nothing to the
// user: the object's full type, and the rules it did not get to.
func statusText(st metav1.Status) string {
	if st.Reason == metav1.StatusReasonInvalid && st.Details != nil {
		var out []string
		for _, c := range st.Details.Causes {
			if c.Field != "<nil>" {
				out = append(out, c.Field+": "+c.Message)
			}
		}
		if len(out) > 0 {
			return strings.Join(out, "\n")
		}
	}
	if _, what, ok := strings.Cut(st.Message, "strict decoding error: "); ok {
		return strings.ReplaceAll(what, ", ", "\n")
	}
	return st.Message
}

func writeEditError(w http.ResponseWriter, err error) {
	var input *edit.InputError
	var managed errManaged
	var status apierrors.APIStatus
	msg := err.Error()
	if errors.As(err, &status) {
		msg = statusText(status.Status())
	}
	switch {
	case errors.As(err, &input), apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		writeError(w, http.StatusUnprocessableEntity, msg)
	case errors.As(err, &managed), apierrors.IsForbidden(err), apierrors.IsUnauthorized(err):
		writeError(w, http.StatusForbidden, msg)
	case apierrors.IsNotFound(err):
		writeError(w, http.StatusNotFound, "the object is gone")
	case errors.Is(err, errChanged), apierrors.IsConflict(err):
		writeError(w, http.StatusConflict, msg)
	default:
		slog.Warn("editing failed", "err", err)
		writeError(w, http.StatusBadGateway, "the Kubernetes API server did not take it: "+msg)
	}
}

// schema returns the fields of a resource's spec, for help while editing.
func (s *Server) schema(w http.ResponseWriter, r *http.Request) {
	resource := r.PathValue("resource")
	if edit.Kinds[resource] == "" {
		writeError(w, http.StatusNotFound, "no schema for "+resource)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	b, err := s.backend.Schema(ctx, resource)
	if err != nil {
		slog.Warn("reading the schema", "resource", resource, "err", err)
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, b)
}
