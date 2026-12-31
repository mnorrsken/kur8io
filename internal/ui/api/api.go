// Package api serves the JSON API used by the web UI.
package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	kv1 "github.com/mnorrsken/kur8io/api/v1alpha1"

	"github.com/mnorrsken/kur8io/internal/ui/auth"
	"github.com/mnorrsken/kur8io/internal/ui/edit"
	"github.com/mnorrsken/kur8io/internal/ui/model"
	"github.com/mnorrsken/kur8io/internal/version"
)

// Backend is what the API reads: the cached objects and, on demand, the
// Events about one of them.
type Backend interface {
	model.Source
	Synced() bool
	Installed() bool
	Events(ctx context.Context, uid string) ([]model.Event, error)
	// ApprovedBy says who set a remediation's approval; nil when unknown. The
	// namespace is empty in the cluster version.
	ApprovedBy(ctx context.Context, namespace, name string) (*model.ApprovedBy, error)
	// Schema returns the OpenAPI schema of a resource's spec.
	Schema(ctx context.Context, resource string) (json.RawMessage, error)
}

// Server holds the API handlers.
type Server struct {
	idx     *model.Index
	backend Backend
	hub     *Hub
	fixture bool
	// token returns the token of the user who sent a request. It is set with
	// approver, editor or both: what users may do here.
	token    func(*http.Request) (string, error)
	approver Approver
	editor   Editor
	// tenants is set for Kuratio Workloads: what each user may see.
	tenants *tenants
}

// New returns an API server. fixture says the data is made up, so the UI
// can say so.
func New(idx *model.Index, backend Backend, hub *Hub, fixture bool) *Server {
	return &Server{idx: idx, backend: backend, hub: hub, fixture: fixture}
}

// Register adds the API routes to mux. Call it after EnableTenants.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", s.readyz)
	mux.HandleFunc("GET /api/v1/version", s.version)
	mux.HandleFunc("GET /api/v1/stream", s.hub.ServeHTTP)
	mux.HandleFunc("GET /api/v1/overview", s.overview)
	mux.HandleFunc("GET /api/v1/incidents", s.incidents)
	mux.HandleFunc("GET /api/v1/remediations", s.remediations)
	mux.HandleFunc("GET /api/v1/checks", s.checks)
	mux.HandleFunc("GET /api/v1/checks/{name}", s.check)
	mux.HandleFunc("GET /api/v1/runbooks", s.runbooks)
	mux.HandleFunc("GET /api/v1/runbooks/{name}", s.runbook)
	mux.HandleFunc("GET /api/v1/catalog", s.catalog)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	if s.tenants != nil {
		const object = "/api/v1/ns/{namespace}/"
		mux.HandleFunc("GET /api/v1/policies", s.policies)
		mux.HandleFunc("GET "+object+"incidents/{name}", s.incident)
		mux.HandleFunc("GET "+object+"remediations/{name}", s.remediation)
		mux.HandleFunc("GET "+object+"policies/{name}", s.policy)
		mux.HandleFunc("GET "+auth.TokenPath+"ns/{namespace}/remediations/{name}/approval", s.approval)
		mux.HandleFunc("POST "+auth.TokenPath+"ns/{namespace}/remediations/{name}/approval", s.approve)
		return
	}
	mux.HandleFunc("GET /api/v1/incidents/{name}", s.incident)
	mux.HandleFunc("GET /api/v1/groups", s.groups)
	mux.HandleFunc("GET /api/v1/groups/{name}", s.group)
	mux.HandleFunc("GET /api/v1/remediations/{name}", s.remediation)
	mux.HandleFunc("GET /api/v1/nodes", s.nodes)
	mux.HandleFunc("GET /api/v1/nodes/{name}", s.node)
	mux.HandleFunc("GET /api/v1/policies/{name}", s.policy)
	mux.HandleFunc("GET /api/v1/schemas/{resource}", s.schema)
	// Everything that uses the user's own token. The browser sends the token
	// to these paths only (auth.TokenPath).
	mux.HandleFunc("GET "+auth.TokenPath+"remediations/{name}/approval", s.approval)
	mux.HandleFunc("POST "+auth.TokenPath+"remediations/{name}/approval", s.approve)
	mux.HandleFunc("GET "+auth.TokenPath+"edit/{resource}/{name}", s.editable)
	mux.HandleFunc("POST "+auth.TokenPath+"edit/{resource}/{name}", s.edit)
}

func (s *Server) readyz(w http.ResponseWriter, _ *http.Request) {
	if !s.backend.Synced() {
		http.Error(w, "caches not synced", http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ok\n"))
}

func (s *Server) version(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"version": version.Version, "commit": version.Commit, "fixture": s.fixture, "editing": s.editor != nil, "workloads": s.tenants != nil})
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request) {
	out := struct {
		*model.Overview
		Synced    bool `json:"synced"`
		Installed bool `json:"installed"`
		// AllNamespaces are those the user may see, in Kuratio Workloads: what a
		// filter can choose from.
		AllNamespaces []string `json:"allNamespaces,omitempty"`
	}{Synced: s.backend.Synced(), Installed: s.backend.Installed()}
	if s.tenants == nil {
		out.Overview = s.idx.Snapshot().Overview()
	} else {
		all, ok := s.visible(w, r)
		if !ok {
			return
		}
		for _, t := range all {
			out.AllNamespaces = append(out.AllNamespaces, t.Namespace)
		}
		out.Overview = model.JoinOverviews(s.idx.Snapshot(), chosen(all, r))
	}
	writeJSON(w, out)
}

// rows are those of one kind in every snapshot, sorted.
func rows[T, R any](snaps []*model.Snapshot, objects func(*model.Snapshot) map[string]*model.Object[T],
	row func(*model.Snapshot, *model.Object[T]) R, compare func(a, b R) int) []R {
	out := []R{}
	for _, snap := range snaps {
		for _, o := range objects(snap) {
			out = append(out, row(snap, o))
		}
	}
	slices.SortFunc(out, compare)
	return out
}

func (s *Server) incidents(w http.ResponseWriter, r *http.Request) {
	snaps, ok := s.snapshots(w, r)
	if !ok {
		return
	}
	objects := func(s *model.Snapshot) map[string]*model.Object[kv1.KuratioIncident] { return s.Incidents }
	writeJSON(w, rows(snaps, objects, (*model.Snapshot).IncidentRow, func(a, b model.IncidentRow) int {
		// Open first, the most severe on top; the resolved ones newest first.
		ao, bo := a.Phase != string(kv1.IncidentResolved), b.Phase != string(kv1.IncidentResolved)
		if ao != bo {
			if ao {
				return -1
			}
			return 1
		}
		if ao {
			return model.CompareUrgent(a, b)
		}
		return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Namespace, b.Namespace))
	}))
}

func (s *Server) groups(w http.ResponseWriter, _ *http.Request) {
	snap := s.idx.Snapshot()
	writeJSON(w, model.Rows(snap.Groups, snap.GroupRow, model.CompareGroups))
}

func (s *Server) group(w http.ResponseWriter, r *http.Request) {
	snap := s.idx.Snapshot()
	o, ok := snap.Groups[r.PathValue("name")]
	if !ok {
		writeError(w, http.StatusNotFound, "group not found")
		return
	}
	d := s.detail(r, snap, o.Raw, string(o.Typed.UID), "")
	row := snap.GroupRow(o)
	d.Group, d.Members = &row, snap.GroupMembers(&o.Typed)
	writeJSON(w, d)
}

func (s *Server) nodes(w http.ResponseWriter, _ *http.Request) {
	snap := s.idx.Snapshot()
	writeJSON(w, model.Rows(snap.Reports, snap.NodeRow, model.CompareNodes))
}

func (s *Server) node(w http.ResponseWriter, r *http.Request) {
	snap := s.idx.Snapshot()
	name := r.PathValue("name")
	o, ok := snap.Reports[name]
	if !ok {
		writeError(w, http.StatusNotFound, "no report of this node")
		return
	}
	d := s.detail(r, snap, o.Raw, string(o.Typed.UID), "")
	row := snap.NodeRow(o)
	d.Node, d.Results, d.Maintenance = &row, snap.NodeResults(name, ""), snap.Maintenance(name)
	for _, inc := range snap.IncidentsWhere(func(i *kv1.KuratioIncident) bool { return i.Spec.NodeName == name && model.Open(i) }) {
		d.Incidents = append(d.Incidents, snap.IncidentRow(inc))
	}
	writeJSON(w, d)
}

func (s *Server) remediations(w http.ResponseWriter, r *http.Request) {
	snaps, ok := s.snapshots(w, r)
	if !ok {
		return
	}
	objects := func(s *model.Snapshot) map[string]*model.Object[kv1.KuratioRemediation] { return s.Remediations }
	writeJSON(w, rows(snaps, objects, (*model.Snapshot).RemediationRow, model.CompareNewest))
}

func (s *Server) checks(w http.ResponseWriter, r *http.Request) {
	snap := s.idx.Snapshot()
	row := snap.CheckRow
	if s.tenants != nil {
		teams, ok := s.snapshots(w, r)
		if !ok {
			return
		}
		row = func(o *model.Object[kv1.KuratioCheck]) model.CheckRow { return model.JoinCheck(snap, teams, o) }
	}
	writeJSON(w, model.Rows(snap.Checks, row, func(a, b model.CheckRow) int {
		return cmp.Or(cmp.Compare(a.Domain, b.Domain), cmp.Compare(a.Name, b.Name))
	}))
}

func (s *Server) runbooks(w http.ResponseWriter, r *http.Request) {
	snap := s.idx.Snapshot()
	row := snap.RunbookRow
	if s.tenants != nil {
		teams, ok := s.snapshots(w, r)
		if !ok {
			return
		}
		row = func(o *model.Object[kv1.KuratioRunbook]) model.RunbookRow { return model.JoinRunbook(snap, teams, o) }
	}
	writeJSON(w, model.Rows(snap.Runbooks, row, func(a, b model.RunbookRow) int {
		return cmp.Or(cmp.Compare(a.Domain, b.Domain), cmp.Compare(a.Name, b.Name))
	}))
}

// Detail is the response of every detail endpoint: the object, and the
// objects it links to as rows. Fields that do not apply to a kind stay
// empty.
type Detail struct {
	Object      map[string]any `json:"object"`
	YAML        string         `json:"yaml"`
	Events      []model.Event  `json:"events"`
	EventsError string         `json:"eventsError,omitempty"`
	// Mode in force for the object's domain, and where it comes from.
	Mode       string `json:"mode,omitempty"`
	ModeSource string `json:"modeSource,omitempty"`
	// Paused is true when the Policy stops every action in the cluster.
	Paused bool `json:"paused"`
	// Maintenance is the entry of the incident's node, if it is in
	// maintenance.
	Maintenance *kv1.NodeMaintenance `json:"maintenance,omitempty"`

	// CheckDescription says what is wrong, on the page of an incident or a
	// remediation. A runbook's is in its own object.
	CheckDescription string `json:"checkDescription,omitempty"`

	Check        *model.CheckRow        `json:"check,omitempty"`
	Runbook      *model.RunbookRow      `json:"runbook,omitempty"`
	Incident     *model.IncidentRow     `json:"incident,omitempty"`
	Checks       []model.CheckRow       `json:"checks,omitempty"`
	Runbooks     []model.RunbookRow     `json:"runbooks,omitempty"`
	Incidents    []model.IncidentRow    `json:"incidents,omitempty"`
	Remediations []model.RemediationRow `json:"remediations,omitempty"`
	// Group is the group itself, or that of the incident.
	Group   *model.GroupRow     `json:"group,omitempty"`
	Members []model.GroupMember `json:"members,omitempty"`
	// Node is the node itself. Results are of its checks, or of one check on
	// all nodes.
	Node    *model.NodeRow     `json:"node,omitempty"`
	Results []model.NodeResult `json:"results,omitempty"`

	// Namespaces says what a shared rule does in each namespace that the user
	// may see, in Kuratio Workloads. Domains are the modes in force in the
	// namespace of a Policy.
	Namespaces []model.RuleInNamespace `json:"namespaces,omitempty"`
	Domains    []model.DomainRow       `json:"domains,omitempty"`
}

func (s *Server) detail(r *http.Request, snap *model.Snapshot, raw map[string]any, uid, domain string) Detail {
	d := Detail{Object: raw, Events: []model.Event{}, Paused: snap.Paused()}
	if text, err := edit.YAML(raw); err == nil {
		d.YAML = text
	}
	if domain != "" {
		d.Mode, d.ModeSource = snap.Mode(domain)
	}
	if uid != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		ev, err := s.events(ctx, r, snap, uid)
		if err != nil {
			slog.Debug("listing events", "uid", uid, "err", err)
			d.EventsError = err.Error()
		} else if ev != nil {
			d.Events = ev
		}
	}
	return d
}

func (s *Server) incident(w http.ResponseWriter, r *http.Request) {
	snap, ok := s.snapshot(w, r)
	if !ok {
		return
	}
	o, ok := snap.Incidents[r.PathValue("name")]
	if !ok {
		writeError(w, http.StatusNotFound, "incident not found")
		return
	}
	inc := &o.Typed
	d := s.detail(r, snap, o.Raw, string(inc.UID), string(inc.Spec.Domain))
	d.Maintenance = snap.Maintenance(inc.Spec.NodeName)
	d.Group = snap.GroupOf(o)
	if c, ok := snap.Checks[inc.Spec.CheckRef]; ok {
		row := snap.CheckRow(c)
		d.Check, d.CheckDescription = &row, c.Typed.Spec.Description
	}
	if inc.Status.Diagnosis != nil {
		if rb, ok := snap.Runbooks[inc.Status.Diagnosis.RunbookRef]; ok {
			row := snap.RunbookRow(rb)
			d.Runbook = &row
		}
	}
	// The other runbooks that name the check, so the page can show what
	// did not match.
	for _, rb := range snap.RunbooksFor(inc.Spec.CheckRef) {
		d.Runbooks = append(d.Runbooks, snap.RunbookRow(rb))
	}
	for _, rem := range snap.RemediationsFor(inc.Name) {
		d.Remediations = append(d.Remediations, snap.RemediationRow(rem))
	}
	writeJSON(w, d)
}

func (s *Server) remediation(w http.ResponseWriter, r *http.Request) {
	snap, ok := s.snapshot(w, r)
	if !ok {
		return
	}
	o, ok := snap.Remediations[r.PathValue("name")]
	if !ok {
		writeError(w, http.StatusNotFound, "remediation not found")
		return
	}
	rem := &o.Typed
	rb, hasRunbook := snap.Runbooks[rem.Spec.RunbookRef]
	inc, hasIncident := snap.Incidents[rem.Spec.IncidentRef]
	domain := ""
	switch {
	case hasRunbook:
		domain = string(rb.Typed.Spec.Domain)
	case hasIncident:
		domain = string(inc.Typed.Spec.Domain)
	}
	out := RemediationDetail{Detail: s.detail(r, snap, o.Raw, string(rem.UID), domain), Blocked: snap.RemediationRow(o).Blocked}
	if hasRunbook {
		row := snap.RunbookRow(rb)
		out.Runbook = &row
		out.RunbookObject = rb.Raw
		out.RunbookChanged = rb.Typed.Generation != 0 && rb.Typed.Generation != rem.Spec.RunbookGeneration
	}
	if hasIncident {
		row := snap.IncidentRow(inc)
		out.Incident = &row
		out.Evidence = inc.Typed.Status.Evidence
		if c, ok := snap.Checks[inc.Typed.Spec.CheckRef]; ok {
			out.CheckDescription = c.Typed.Spec.Description
		}
	}
	for _, name := range snap.RemediationRow(o).Joined {
		if j, ok := snap.Incidents[name]; ok {
			out.Incidents = append(out.Incidents, snap.IncidentRow(j))
		}
	}
	if rem.Spec.Approval != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		by, err := s.backend.ApprovedBy(ctx, rem.Namespace, rem.Name)
		if err != nil {
			slog.Debug("reading who approved", "remediation", rem.Name, "err", err)
		}
		out.ApprovedBy = by
	}
	writeJSON(w, out)
}

// RemediationDetail adds the runbook object, so the page can show each
// step's action next to its status. Incident is the one it was made for, and
// Incidents are the others that share it.
type RemediationDetail struct {
	Detail
	RunbookObject map[string]any `json:"runbookObject,omitempty"`
	// RunbookChanged is true when the runbook's generation is no longer the
	// one the remediation pinned; Kuratio then skips it.
	RunbookChanged bool `json:"runbookChanged"`
	// Evidence of the incident: what a human must know before they answer.
	Evidence   []kv1.EvidenceEntry `json:"evidence,omitempty"`
	ApprovedBy *model.ApprovedBy   `json:"approvedBy,omitempty"`
	Blocked    model.Blocked       `json:"blocked,omitempty"`
}

func (s *Server) check(w http.ResponseWriter, r *http.Request) {
	snap := s.idx.Snapshot()
	o, ok := snap.Checks[r.PathValue("name")]
	if !ok {
		writeError(w, http.StatusNotFound, "check not found")
		return
	}
	if s.tenants != nil {
		s.sharedCheck(w, r, snap, o)
		return
	}
	c := &o.Typed
	d := s.detail(r, snap, o.Raw, string(c.UID), string(c.Spec.Domain))
	row := snap.CheckRow(o)
	d.Check, d.Results = &row, snap.NodeResults("", c.Name)
	for _, rb := range snap.RunbooksFor(c.Name) {
		d.Runbooks = append(d.Runbooks, snap.RunbookRow(rb))
	}
	for _, inc := range snap.IncidentsWhere(func(i *kv1.KuratioIncident) bool { return i.Spec.CheckRef == c.Name }) {
		d.Incidents = append(d.Incidents, snap.IncidentRow(inc))
	}
	writeJSON(w, d)
}

func (s *Server) runbook(w http.ResponseWriter, r *http.Request) {
	snap := s.idx.Snapshot()
	o, ok := snap.Runbooks[r.PathValue("name")]
	if !ok {
		writeError(w, http.StatusNotFound, "runbook not found")
		return
	}
	if s.tenants != nil {
		s.sharedRunbook(w, r, snap, o)
		return
	}
	rb := &o.Typed
	d := s.detail(r, snap, o.Raw, string(rb.UID), string(rb.Spec.Domain))
	row := snap.RunbookRow(o)
	d.Runbook = &row
	for _, name := range rb.Spec.Diagnosis.Checks {
		if c, ok := snap.Checks[name]; ok {
			d.Checks = append(d.Checks, snap.CheckRow(c))
		}
	}
	for _, inc := range snap.IncidentsWhere(func(i *kv1.KuratioIncident) bool {
		return i.Status.Diagnosis != nil && i.Status.Diagnosis.RunbookRef == rb.Name
	}) {
		d.Incidents = append(d.Incidents, snap.IncidentRow(inc))
	}
	for _, rem := range snap.Remediations {
		if rem.Typed.Spec.RunbookRef == rb.Name {
			d.Remediations = append(d.Remediations, snap.RemediationRow(rem))
		}
	}
	slices.SortFunc(d.Remediations, model.CompareNewest)
	writeJSON(w, d)
}

func (s *Server) policy(w http.ResponseWriter, r *http.Request) {
	snap, ok := s.snapshot(w, r)
	if !ok {
		return
	}
	o, ok := snap.Policies[r.PathValue("name")]
	if !ok {
		writeError(w, http.StatusNotFound, "policy not found")
		return
	}
	d := s.detail(r, snap, o.Raw, string(o.Typed.UID), "")
	if s.tenants != nil {
		d.Domains = snap.DomainModes()
	}
	writeJSON(w, d)
}

func (s *Server) catalog(w http.ResponseWriter, r *http.Request) {
	snap := s.idx.Snapshot()
	if s.tenants == nil {
		writeJSON(w, snap.Catalog())
		return
	}
	// It names the shared rules, which everybody may read who is signed in.
	if _, ok := s.visible(w, r); ok {
		writeJSON(w, snap.WorkloadsCatalog())
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(v); err != nil && !errors.Is(err, context.Canceled) {
		slog.Debug("writing response", "err", err)
	}
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeStatus(w, code, map[string]any{"error": msg})
}

func writeStatus(w http.ResponseWriter, code int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}
