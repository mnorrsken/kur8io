package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	kv1 "github.com/mnorrsken/kur8io/api/v1alpha1"

	"github.com/mnorrsken/kur8io/internal/ui/auth"
	"github.com/mnorrsken/kur8io/internal/ui/model"
)

// accessor asks what a user may do, with their own token.
type accessor interface {
	Access(ctx context.Context, token string, ask model.Ask) (model.Access, error)
}

// Approver sets approvals with a user's own token.
type Approver interface {
	accessor
	Approve(ctx context.Context, token string, d model.Decision) error
}

// EnableApprovals lets signed-in users approve and reject remediations. token
// returns the token of the user who sent the request, or auth.ErrSignIn.
// Without this call nobody can.
func (s *Server) EnableApprovals(token func(*http.Request) (string, error), a Approver) {
	s.token, s.approver = token, a
}

// UserState says whether the user can make a change here.
type UserState struct {
	// State is off (such changes are not enabled), signin, denied (Kubernetes
	// does not let them, or does not accept the login) or ok.
	State string `json:"state"`
	// User is the name Kubernetes knows them by.
	User    string `json:"user,omitempty"`
	Message string `json:"message,omitempty"`
}

// approvalState asks whether the user can answer a remediation.
func (s *Server) approvalState(r *http.Request, namespace, name string) (UserState, string) {
	if s.approver == nil {
		return UserState{State: "off"}, ""
	}
	return s.userState(r, s.approver, model.Ask{Verb: "patch", Resource: model.Remediations, Namespace: namespace, Name: name})
}

// userState asks for the user's access to an object. The token is empty unless
// the state is ok.
func (s *Server) userState(r *http.Request, a accessor, ask model.Ask) (UserState, string) {
	tok, err := s.token(r)
	if errors.Is(err, auth.ErrSignIn) {
		return UserState{State: "signin", Message: err.Error()}, ""
	}
	if err != nil {
		slog.Warn("reading the user's token", "err", err)
		return UserState{State: "signin", Message: "the login could not be read"}, ""
	}
	acc, err := a.Access(r.Context(), tok, ask)
	switch {
	case apierrors.IsUnauthorized(err):
		slog.Warn("the API server does not accept the user's token; does it trust this issuer and client ID?", "err", err)
		return UserState{State: "denied", Message: "the Kubernetes API server does not accept this login"}, ""
	case err != nil:
		slog.Warn("asking for the user's access", "err", err)
		return UserState{State: "denied", Message: "the Kubernetes API server could not say whether you may do this"}, ""
	case !acc.Allowed:
		return UserState{State: "denied", User: acc.User, Message: "Kubernetes RBAC does not let " + acc.User + " " + ask.Verb + " " + ask.Resource}, ""
	}
	return UserState{State: "ok", User: acc.User}, tok
}

func (s *Server) approval(w http.ResponseWriter, r *http.Request) {
	st, _ := s.approvalState(r, r.PathValue("namespace"), r.PathValue("name"))
	writeJSON(w, st)
}

// fromThisUI refuses a change that another site could have sent: the login is
// in cookies, which the browser adds by itself.
func fromThisUI(w http.ResponseWriter, r *http.Request) bool {
	if err := http.NewCrossOriginProtection().Check(r); err != nil {
		writeError(w, http.StatusForbidden, "cross-origin request refused")
		return false
	}
	if ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || ct != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "send application/json")
		return false
	}
	return true
}

func decode(w http.ResponseWriter, r *http.Request, limit int64, into any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	return dec.Decode(into)
}

// approve sets a human's answer. It never answers 401: the page would start a
// login on its own, and that can go round in circles when Kubernetes does not
// accept the login.
func (s *Server) approve(w http.ResponseWriter, r *http.Request) {
	if s.approver == nil {
		writeError(w, http.StatusForbidden, "approvals are not enabled")
		return
	}
	if !fromThisUI(w, r) {
		return
	}
	var in struct {
		Approval string `json:"approval"`
		UID      string `json:"uid"`
	}
	if err := decode(w, r, 4096, &in); err != nil || in.UID == "" ||
		(in.Approval != string(kv1.ApprovalApproved) && in.Approval != string(kv1.ApprovalRejected)) {
		writeError(w, http.StatusBadRequest, "approval must be Approved or Rejected, with the remediation's uid")
		return
	}
	name := r.PathValue("name")
	snap, ok := s.snapshot(w, r)
	if !ok {
		return
	}
	o, ok := snap.Remediations[name]
	if !ok {
		writeError(w, http.StatusNotFound, "remediation not found")
		return
	}
	if string(o.Typed.UID) != in.UID {
		writeError(w, http.StatusConflict, "this is a newer remediation with the same name; look at it first")
		return
	}
	if snap.RemediationRow(o).Blocked != model.BlockedApproval {
		writeError(w, http.StatusConflict, "this remediation does not wait for approval any more")
		return
	}
	st, tok := s.approvalState(r, snap.Namespace, name)
	if st.State != "ok" {
		writeError(w, http.StatusForbidden, st.Message)
		return
	}
	err := s.approver.Approve(r.Context(), tok, model.Decision{Namespace: snap.Namespace, Name: name, UID: in.UID, Approval: in.Approval, User: st.User})
	if err != nil {
		slog.Warn("setting an approval failed", "namespace", snap.Namespace, "remediation", name, "approval", in.Approval, "user", st.User, "err", err)
		switch {
		case apierrors.IsForbidden(err), apierrors.IsUnauthorized(err):
			writeError(w, http.StatusForbidden, err.Error())
		case apierrors.IsNotFound(err):
			writeError(w, http.StatusNotFound, "the remediation is gone")
		case apierrors.IsInvalid(err), apierrors.IsConflict(err):
			// Somebody else answered, or it was replaced, just now.
			writeError(w, http.StatusConflict, err.Error())
		default:
			writeError(w, http.StatusBadGateway, "the Kubernetes API server did not take the answer: "+err.Error())
		}
		return
	}
	slog.Info("approval set", "namespace", snap.Namespace, "remediation", name, "uid", in.UID, "approval", in.Approval, "user", st.User)
	w.WriteHeader(http.StatusNoContent)
}
