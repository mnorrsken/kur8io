// Package model links Kuratio's objects to each other and turns them into
// the rows and summaries the UI shows. Objects stay raw maps for the
// browser; the typed copy (Kuratio's Go types) is used only to find links and
// to ask Kuratio's own rules (pkg/decision) what happens next, so fields newer
// than those types still reach the UI.
package model

import (
	"cmp"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"k8s.io/apimachinery/pkg/runtime"

	kv1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/pkg/decision"
)

// Kuratio's kinds, as the UI calls them. The API's resource names have a
// prefix, which only the package kube knows.
const (
	Checks       = "checks"
	Runbooks     = "runbooks"
	Incidents    = "incidents"
	Remediations = "remediations"
	Policies     = "policies"
	Groups       = "incidentgroups"
	Reports      = "nodecheckreports"
)

// Resources are all of Kuratio's resources. Kuratio before v0.17.0 has no
// groups, and before v0.18.0 no reports.
var Resources = []string{Checks, Runbooks, Incidents, Remediations, Policies, Groups, Reports}

// Optional are those that older Kuratio versions, or roles made for them, do
// not have. The UI works without them.
var Optional = []string{Groups, Reports}

// PolicyName is the Policy Kuratio reads.
const PolicyName = "cluster"

// Source lists raw objects by resource name. The maps are shared and must
// not be changed.
type Source interface {
	List(resource string) []map[string]any
}

// Event is one Kubernetes Event about an object.
type Event struct {
	Time    time.Time `json:"time"`
	Type    string    `json:"type"`
	Reason  string    `json:"reason"`
	Action  string    `json:"action,omitempty"`
	Message string    `json:"message"`
	Count   int32     `json:"count"`
	Source  string    `json:"source,omitempty"`
}

// Index builds snapshots and keeps the latest until the source changes.
type Index struct {
	src Source
	// own is Kuratio Workloads' own namespace; empty for the cluster version.
	own     string
	gen     atomic.Uint64
	mu      sync.Mutex
	built   uint64
	snap    *Snapshot
	tenants *Tenants
}

// NewIndex returns an index over src.
func NewIndex(src Source) *Index {
	i := &Index{src: src}
	i.gen.Store(1)
	return i
}

// Invalidate marks the snapshot stale; call it on every change.
func (i *Index) Invalidate() { i.gen.Add(1) }

// Generation grows with every change.
func (i *Index) Generation() uint64 { return i.gen.Load() }

// Snapshot returns a snapshot of the current objects. Of Kuratio Workloads it
// has only the shared rules: see Tenants.
func (i *Index) Snapshot() *Snapshot {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.build()
	return i.snap
}

func (i *Index) build() {
	g := i.gen.Load()
	if i.snap != nil && i.built == g {
		return
	}
	if i.own == "" {
		i.snap = Build(i.src)
	} else {
		i.tenants = BuildTenants(i.src, i.own)
		i.snap = i.tenants.Rules
	}
	i.built = g
}

// Object is one API object, raw and typed.
type Object[T any] struct {
	Raw   map[string]any
	Typed T
}

// Snapshot holds every object at one point in time, by name.
type Snapshot struct {
	// Namespace of a team in Kuratio Workloads; empty for the cluster version.
	Namespace string

	Checks       map[string]*Object[kv1.KuratioCheck]
	Runbooks     map[string]*Object[kv1.KuratioRunbook]
	Incidents    map[string]*Object[kv1.KuratioIncident]
	Remediations map[string]*Object[kv1.KuratioRemediation]
	Policies     map[string]*Object[kv1.KuratioPolicy]
	Groups       map[string]*Object[kv1.KuratioIncidentGroup]
	// Reports of the node agents, by node.
	Reports map[string]*Object[kv1.KuratioNodeCheckReport]

	// policy is the one that counts in a team's namespace.
	policy *Object[kv1.KuratioPolicy]
	now    func() time.Time
}

// Build reads every object from src.
func Build(src Source) *Snapshot {
	return &Snapshot{
		now:          clock(src),
		Checks:       load[kv1.KuratioCheck](src, Checks),
		Runbooks:     load[kv1.KuratioRunbook](src, Runbooks),
		Incidents:    load[kv1.KuratioIncident](src, Incidents),
		Remediations: load[kv1.KuratioRemediation](src, Remediations),
		Policies:     load[kv1.KuratioPolicy](src, Policies),
		Groups:       load[kv1.KuratioIncidentGroup](src, Groups),
		Reports:      load[kv1.KuratioNodeCheckReport](src, Reports),
	}
}

// clock is that of src: a made-up cluster's can stand still.
func clock(src Source) func() time.Time {
	if c, ok := src.(interface{ Now() time.Time }); ok {
		return c.Now
	}
	return time.Now
}

func load[T any](src Source, resource string) map[string]*Object[T] {
	raws := src.List(resource)
	out := make(map[string]*Object[T], len(raws))
	for _, raw := range raws {
		o := &Object[T]{Raw: raw}
		// Unknown fields are ignored; a value of the wrong type leaves the
		// typed copy partly empty, but the raw object still shows.
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &o.Typed); err != nil {
			slog.Debug("decoding object", "resource", resource, "err", err)
		}
		md, _ := raw["metadata"].(map[string]any)
		name, _ := md["name"].(string)
		out[name] = o
	}
	return out
}

// Policy returns the Policy Kuratio reads, or nil. For a team's namespace it is
// the team's object, with what counts together with the platform's as its typed
// copy.
func (s *Snapshot) Policy() *Object[kv1.KuratioPolicy] {
	if s.policy != nil {
		return s.policy
	}
	if p, ok := s.Policies[PolicyName]; ok {
		return p
	}
	return nil
}

// Mode returns the mode in force for a domain, as Kuratio's own rules give it,
// and where it comes from: "status" (the controller reports it, the soak
// period counted), "spec", "default" (the Policy's defaultMode) or "none" (no
// Policy: observe).
func (s *Snapshot) Mode(domain string) (string, string) {
	p := s.Policy()
	if p == nil {
		return string(decision.DefaultMode), "none"
	}
	mode, key := decision.ModeFor(&p.Typed, kv1.Domain(domain)), decision.SoakKey(&p.Typed, kv1.Domain(domain))
	for _, d := range p.Typed.Status.Domains {
		if d.Name == key && d.Mode == mode {
			return string(mode), "status"
		}
	}
	if key == decision.SoakAll {
		return string(mode), "default"
	}
	return string(mode), "spec"
}

// Open reports whether an incident still needs something: every phase but
// Resolved.
func Open(inc *kv1.KuratioIncident) bool { return inc.Status.Phase != kv1.IncidentResolved }

// RunbooksFor returns the runbooks whose diagnosis names the check.
func (s *Snapshot) RunbooksFor(check string) []*Object[kv1.KuratioRunbook] {
	var out []*Object[kv1.KuratioRunbook]
	for _, rb := range s.Runbooks {
		if slices.Contains(rb.Typed.Spec.Diagnosis.Checks, check) {
			out = append(out, rb)
		}
	}
	slices.SortFunc(out, func(a, b *Object[kv1.KuratioRunbook]) int { return cmp.Compare(a.Typed.Name, b.Typed.Name) })
	return out
}

// joined returns the incidents that share a remediation made for another one.
func joined(rem *kv1.KuratioRemediation) []string {
	var out []string
	for _, name := range rem.Status.Incidents {
		if name != rem.Spec.IncidentRef {
			out = append(out, name)
		}
	}
	return out
}

// RemediationsFor returns the remediations of an incident, newest first, also
// those that were made for another one and that it shares.
func (s *Snapshot) RemediationsFor(incident string) []*Object[kv1.KuratioRemediation] {
	var out []*Object[kv1.KuratioRemediation]
	for _, r := range s.Remediations {
		if r.Typed.Spec.IncidentRef == incident || slices.Contains(joined(&r.Typed), incident) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b *Object[kv1.KuratioRemediation]) int {
		return cmp.Or(b.Typed.CreationTimestamp.Compare(a.Typed.CreationTimestamp.Time), cmp.Compare(a.Typed.Name, b.Typed.Name))
	})
	return out
}

// IncidentsWhere returns the incidents that match, newest first.
func (s *Snapshot) IncidentsWhere(match func(*kv1.KuratioIncident) bool) []*Object[kv1.KuratioIncident] {
	var out []*Object[kv1.KuratioIncident]
	for _, inc := range s.Incidents {
		if match(&inc.Typed) {
			out = append(out, inc)
		}
	}
	slices.SortFunc(out, func(a, b *Object[kv1.KuratioIncident]) int {
		return cmp.Or(b.Typed.CreationTimestamp.Compare(a.Typed.CreationTimestamp.Time), cmp.Compare(a.Typed.Name, b.Typed.Name))
	})
	return out
}
