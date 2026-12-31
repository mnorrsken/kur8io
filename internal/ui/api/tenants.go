package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	kv1 "github.com/mnorrsken/kur8io/api/v1alpha1"

	"github.com/mnorrsken/kur8io/internal/ui/auth"
	"github.com/mnorrsken/kur8io/internal/ui/model"
)

// Reader asks the API server what a user may see, with their own token.
type Reader interface {
	// MayRead reports whether the user may list all that the UI shows of a
	// namespace, or of every namespace when it is empty.
	MayRead(ctx context.Context, token, namespace string) (bool, error)
	// EventsAs lists the Events about an object, as the user.
	EventsAs(ctx context.Context, token, namespace, uid string) ([]model.Event, error)
}

// EnableTenants makes this the API of Kuratio Workloads: the UI's own cache has
// every namespace, and each user gets only those that Kubernetes lets them read.
// idx must be a tenant index. token is as in EnableApprovals.
func (s *Server) EnableTenants(token func(*http.Request) (string, error), r Reader, a Approver) {
	s.tenants = &tenants{reader: r, now: time.Now, users: map[[sha256.Size]byte]*grant{}}
	s.EnableApprovals(token, a)
}

const (
	// grantTTL is how long an answer about a user's rights is kept: who loses
	// access still sees the namespace for this long.
	grantTTL = time.Minute
	// maxAsking is how many namespaces are asked about at a time for one user.
	maxAsking = 10
)

// tenants remembers for a short time what each user may see.
type tenants struct {
	reader Reader
	now    func() time.Time

	mu sync.Mutex
	// users by the hash of their token.
	users map[[sha256.Size]byte]*grant
}

// grant is what one user may see. All of it is forgotten at the same time.
type grant struct {
	expires time.Time

	mu sync.Mutex
	// everything says whether the user may see all namespaces; nil before it
	// was asked.
	everything *bool
	namespaces map[string]bool
}

func (t *tenants) grant(token string) *grant {
	key, now := sha256.Sum256([]byte(token)), t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if g := t.users[key]; g != nil && now.Before(g.expires) {
		return g
	}
	maps.DeleteFunc(t.users, func(_ [sha256.Size]byte, g *grant) bool { return !now.Before(g.expires) })
	g := &grant{expires: now.Add(grantTTL), namespaces: map[string]bool{}}
	t.users[key] = g
	return g
}

// mayRead returns those of the namespaces that the user may see. An error means
// that it could not be found out for all of them; then nothing is shown.
func (t *tenants) mayRead(ctx context.Context, token string, namespaces []string) ([]string, error) {
	g := t.grant(token)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.everything == nil {
		ok, err := t.reader.MayRead(ctx, token, "")
		if err != nil {
			return nil, err
		}
		g.everything = &ok
	}
	if *g.everything {
		return namespaces, nil
	}

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		errs  []error
		slots = make(chan struct{}, maxAsking)
	)
	unknown := slices.DeleteFunc(slices.Clone(namespaces), func(ns string) bool {
		_, known := g.namespaces[ns]
		return known
	})
	for _, ns := range unknown {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			ok, err := t.reader.MayRead(ctx, token, ns)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			g.namespaces[ns] = ok
		})
	}
	wg.Wait()
	if len(errs) > 0 {
		return nil, errs[0]
	}
	var out []string
	for _, ns := range namespaces {
		if g.namespaces[ns] {
			out = append(out, ns)
		}
	}
	return out, nil
}

// visible returns the snapshots of the namespaces that the user may see, sorted
// by name: of all, or of those in only. It writes the answer itself when that
// cannot be found out.
func (s *Server) visible(w http.ResponseWriter, r *http.Request, only ...string) ([]*model.Snapshot, bool) {
	tok, err := s.token(r)
	if err != nil {
		if !errors.Is(err, auth.ErrSignIn) {
			slog.Warn("reading the user's token", "err", err)
		}
		writeSignIn(w, "sign in again: the login has ended")
		return nil, false
	}
	teams := s.idx.Tenants().Teams
	names := slices.Sorted(maps.Keys(teams))
	if len(only) > 0 {
		names = slices.DeleteFunc(names, func(ns string) bool { return !slices.Contains(only, ns) })
	}
	names, err = s.tenants.mayRead(r.Context(), tok, names)
	switch {
	case apierrors.IsUnauthorized(err):
		slog.Warn("the API server does not accept the user's token", "err", err)
		writeSignIn(w, "the Kubernetes API server does not accept this login")
		return nil, false
	case err != nil:
		if r.Context().Err() == nil {
			slog.Warn("asking what the user may see", "err", err)
		}
		writeError(w, http.StatusBadGateway, "the Kubernetes API server could not say what you may see")
		return nil, false
	}
	var out []*model.Snapshot
	for _, ns := range names {
		out = append(out, teams[ns])
	}
	return out, true
}

// writeSignIn says that the user must sign in again. It is not a 401: the page
// would start a login on its own, and that goes round in circles when Kubernetes
// does not accept the login.
func writeSignIn(w http.ResponseWriter, msg string) {
	writeStatus(w, http.StatusForbidden, map[string]any{"error": msg, "signin": true})
}

// chosen are the snapshots that the request's namespace filter names, or all
// without one.
func chosen(snaps []*model.Snapshot, r *http.Request) []*model.Snapshot {
	only := r.URL.Query()["namespace"]
	if len(only) == 0 {
		return snaps
	}
	return slices.DeleteFunc(slices.Clone(snaps), func(s *model.Snapshot) bool { return !slices.Contains(only, s.Namespace) })
}

// snapshots returns what a list is made of: the cluster's objects, or those of
// every namespace that the user may see.
func (s *Server) snapshots(w http.ResponseWriter, r *http.Request) ([]*model.Snapshot, bool) {
	if s.tenants == nil {
		return []*model.Snapshot{s.idx.Snapshot()}, true
	}
	return s.visible(w, r)
}

// snapshot returns where the request's object is: in the cluster, or in the
// namespace in its path. A namespace that the user may not see is empty, so that
// nobody can tell it from one that does not exist.
func (s *Server) snapshot(w http.ResponseWriter, r *http.Request) (*model.Snapshot, bool) {
	if s.tenants == nil {
		return s.idx.Snapshot(), true
	}
	ns := r.PathValue("namespace")
	snaps, ok := s.visible(w, r, ns)
	if !ok {
		return nil, false
	}
	if len(snaps) == 0 {
		return model.EmptySnapshot(ns), true
	}
	return snaps[0], true
}

// policies lists the Policies of the namespaces that the user may see: those
// that Kuratio Workloads looks at.
func (s *Server) policies(w http.ResponseWriter, r *http.Request) {
	teams, ok := s.visible(w, r)
	if !ok {
		return
	}
	out := []model.PolicyRow{}
	for _, t := range teams {
		out = append(out, t.PolicyRow())
	}
	writeJSON(w, out)
}

// events lists the Events about an object in snap.
func (s *Server) events(ctx context.Context, r *http.Request, snap *model.Snapshot, uid string) ([]model.Event, error) {
	if s.tenants == nil {
		return s.backend.Events(ctx, uid)
	}
	tok, err := s.token(r)
	if err != nil {
		return nil, err
	}
	return s.tenants.reader.EventsAs(ctx, tok, snap.Namespace, uid)
}

// sharedCheck shows a shared check with what the user may see of it. Its Events
// are in Kuratio Workloads' own namespace, which users cannot read.
func (s *Server) sharedCheck(w http.ResponseWriter, r *http.Request, rules *model.Snapshot, o *model.Object[kv1.KuratioCheck]) {
	teams, ok := s.visible(w, r)
	if !ok {
		return
	}
	c := &o.Typed
	d := s.detail(r, rules, o.Raw, "", "")
	row := model.JoinCheck(rules, teams, o)
	d.Check, d.Mode = &row, row.Mode
	d.Namespaces = model.RuleInNamespaces(teams, string(c.Spec.Domain), nil)
	for _, rb := range rules.RunbooksFor(c.Name) {
		d.Runbooks = append(d.Runbooks, model.JoinRunbook(rules, teams, rb))
	}
	d.Incidents = incidentsWhere(teams, func(i *kv1.KuratioIncident) bool { return i.Spec.CheckRef == c.Name })
	writeJSON(w, d)
}

// sharedRunbook is sharedCheck for a runbook.
func (s *Server) sharedRunbook(w http.ResponseWriter, r *http.Request, rules *model.Snapshot, o *model.Object[kv1.KuratioRunbook]) {
	teams, ok := s.visible(w, r)
	if !ok {
		return
	}
	rb := &o.Typed
	d := s.detail(r, rules, o.Raw, "", "")
	row := model.JoinRunbook(rules, teams, o)
	d.Runbook, d.Mode = &row, row.Mode
	d.Namespaces = model.RuleInNamespaces(teams, string(rb.Spec.Domain), rb)
	for _, name := range rb.Spec.Diagnosis.Checks {
		if c, ok := rules.Checks[name]; ok {
			d.Checks = append(d.Checks, model.JoinCheck(rules, teams, c))
		}
	}
	d.Incidents = incidentsWhere(teams, func(i *kv1.KuratioIncident) bool {
		return i.Status.Diagnosis != nil && i.Status.Diagnosis.RunbookRef == rb.Name
	})
	for _, t := range teams {
		for _, rem := range t.Remediations {
			if rem.Typed.Spec.RunbookRef == rb.Name {
				d.Remediations = append(d.Remediations, t.RemediationRow(rem))
			}
		}
	}
	slices.SortFunc(d.Remediations, model.CompareNewest)
	writeJSON(w, d)
}

func incidentsWhere(teams []*model.Snapshot, match func(*kv1.KuratioIncident) bool) []model.IncidentRow {
	var out []model.IncidentRow
	for _, t := range teams {
		for _, inc := range t.IncidentsWhere(match) {
			out = append(out, t.IncidentRow(inc))
		}
	}
	slices.SortFunc(out, func(a, b model.IncidentRow) int { return b.Created.Compare(a.Created) })
	return out
}
