package model

import (
	"cmp"
	"maps"
	"slices"
	"time"

	kv1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	workloadsv1alpha1 "github.com/mnorrsken/kur8io/api/workloads/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/tenancy"
	"github.com/mnorrsken/kur8io/pkg/decision"
)

// WorkloadResources are the resources of Kuratio Workloads.
var WorkloadResources = []string{Checks, Runbooks, Incidents, Remediations, Policies}

// Tenants are the objects of Kuratio Workloads at one point in time, kept apart
// by namespace: nothing here joins two namespaces before a caller has said which
// ones a user may see.
type Tenants struct {
	// Rules has the shared Checks and Runbooks, and nothing of a team.
	Rules *Snapshot
	// Teams are the namespaces that joined. Each has its own objects and the
	// shared rules.
	Teams map[string]*Snapshot
}

// NewTenantIndex returns an index over src for Kuratio Workloads. own is its own
// namespace, where the shared rules and the platform's Policy are.
func NewTenantIndex(src Source, own string) *Index {
	i := NewIndex(src)
	i.own = own
	return i
}

// Tenants returns the current objects by namespace.
func (i *Index) Tenants() *Tenants {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.build()
	return i.tenants
}

// inNamespace is a source with the objects of one namespace.
type inNamespace map[string][]map[string]any

func (s inNamespace) List(resource string) []map[string]any { return s[resource] }

// BuildTenants reads every object from src.
func BuildTenants(src Source, own string) *Tenants {
	byNamespace := map[string]inNamespace{}
	for _, res := range WorkloadResources {
		for _, raw := range src.List(res) {
			md, _ := raw["metadata"].(map[string]any)
			ns, _ := md["namespace"].(string)
			if byNamespace[ns] == nil {
				byNamespace[ns] = inNamespace{}
			}
			byNamespace[ns][res] = append(byNamespace[ns][res], raw)
		}
	}
	now := clock(src)
	shared := byNamespace[own]
	rules := EmptySnapshot("")
	rules.now, rules.Checks, rules.Runbooks = now, load[kv1.KuratioCheck](shared, Checks), load[kv1.KuratioRunbook](shared, Runbooks)
	var platform *kv1.KuratioPolicy
	if p, ok := load[kv1.KuratioPolicy](shared, Policies)[workloadsv1alpha1.PlatformPolicyName]; ok {
		platform = &p.Typed
	}

	t := &Tenants{Rules: rules, Teams: map[string]*Snapshot{}}
	for ns, objs := range byNamespace {
		policies := load[kv1.KuratioPolicy](objs, Policies)
		team, ok := policies[workloadsv1alpha1.TeamPolicyName]
		if !ok || !tenancy.Joined(&team.Typed, own) {
			continue
		}
		s := EmptySnapshot(ns)
		s.now, s.Checks, s.Runbooks = now, rules.Checks, rules.Runbooks
		s.Incidents, s.Remediations = load[kv1.KuratioIncident](objs, Incidents), load[kv1.KuratioRemediation](objs, Remediations)
		s.Policies = policies
		s.policy = &Object[kv1.KuratioPolicy]{Raw: team.Raw, Typed: *tenancy.Effective(platform, &team.Typed)}
		t.Teams[ns] = s
	}
	return t
}

// EmptySnapshot is a namespace without any object: what a user sees of one that
// they may not see, so that it looks the same as one that does not exist.
func EmptySnapshot(namespace string) *Snapshot {
	s := Build(inNamespace{})
	s.Namespace = namespace
	return s
}

// domains are those of the rules.
func (s *Snapshot) domains() []string {
	seen := map[string]bool{}
	for _, c := range s.Checks {
		seen[string(c.Typed.Spec.Domain)] = true
	}
	for _, rb := range s.Runbooks {
		seen[string(rb.Typed.Spec.Domain)] = true
	}
	delete(seen, "")
	return slices.Sorted(maps.Keys(seen))
}

// DomainModes returns the mode in force of each domain that the rules or the
// team's Policy name.
func (s *Snapshot) DomainModes() []DomainRow {
	names := s.domains()
	if p := s.Policy(); p != nil {
		for _, d := range p.Typed.Spec.Domains {
			names = append(names, string(d.Name))
		}
	}
	slices.Sort(names)
	out := []DomainRow{}
	for _, name := range slices.Compact(names) {
		d := DomainRow{Name: name}
		d.Mode, d.ModeSource = s.Mode(name)
		out = append(out, d)
	}
	return out
}

// NamespaceRow is how a team's namespace stands.
type NamespaceRow struct {
	Name string `json:"name"`
	// Mode in force, or empty when it is not the same for all rules.
	Mode   string `json:"mode,omitempty"`
	Paused bool   `json:"paused,omitempty"`
	// CanRepair says whether the team gave Kuratio the right to repair.
	CanRepair        *Cond `json:"canRepair,omitempty"`
	Open             int   `json:"open"`
	Critical         int   `json:"critical"`
	Undiagnosed      int   `json:"undiagnosed"`
	AwaitingApproval int   `json:"awaitingApproval"`
}

// NamespaceRow builds the row of a team's namespace.
func (s *Snapshot) NamespaceRow() NamespaceRow {
	r := NamespaceRow{Name: s.Namespace, Paused: s.Paused()}
	var modes []string
	for _, d := range s.domains() {
		m, _ := s.Mode(d)
		modes = append(modes, m)
	}
	r.Mode = common(modes)
	if p := s.Policy(); p != nil {
		r.CanRepair = cond(p.Typed.Status.Conditions, workloadsv1alpha1.ConditionCanRepair)
	}
	for _, inc := range s.Incidents {
		if !Open(&inc.Typed) {
			continue
		}
		r.Open++
		if inc.Typed.Status.Severity == kv1.SeverityCritical {
			r.Critical++
		}
		if inc.Typed.Status.Phase == kv1.IncidentUndiagnosed {
			r.Undiagnosed++
		}
	}
	for _, rem := range s.Remediations {
		if blocked(&rem.Typed) == BlockedApproval {
			r.AwaitingApproval++
		}
	}
	return r
}

// PolicyRow is the Policy of a team's namespace, and how the namespace stands.
type PolicyRow struct {
	NamespaceRow
	// Asked is the mode that the team's Policy asks for, or empty when it is not
	// the same for all rules. The platform's Policy and the soak can hold it back.
	Asked string `json:"asked,omitempty"`
	// Ready says whether the Policy is valid; nil before the controller read it.
	Ready *Cond `json:"ready,omitempty"`
	// MaxActionsPerHour is 0 when the Policy does not say.
	MaxActionsPerHour int32 `json:"maxActionsPerHour,omitempty"`
	// Windows are the names of the team's own maintenance windows.
	Windows []string  `json:"windows"`
	Created time.Time `json:"created"`
}

// PolicyRow builds the row of a team's Policy.
func (s *Snapshot) PolicyRow() PolicyRow {
	r := PolicyRow{NamespaceRow: s.NamespaceRow(), Windows: []string{}}
	o, ok := s.Policies[workloadsv1alpha1.TeamPolicyName]
	if !ok {
		return r
	}
	p := &o.Typed
	var asked []string
	for _, d := range s.domains() {
		asked = append(asked, string(decision.SpecMode(p, kv1.Domain(d))))
	}
	r.Asked = common(asked)
	r.Ready = cond(p.Status.Conditions, kv1.ConditionReady)
	r.MaxActionsPerHour, r.Created = p.Spec.RateLimits.MaxActionsPerHour, p.CreationTimestamp.Time
	for _, w := range p.Spec.MaintenanceWindows {
		r.Windows = append(r.Windows, string(w.Name))
	}
	return r
}

// common returns the value that all have, or "".
func common(values []string) string {
	if len(values) == 0 || slices.ContainsFunc(values, func(v string) bool { return v != values[0] }) {
		return ""
	}
	return values[0]
}

// JoinOverviews builds the overview of several namespaces.
func JoinOverviews(rules *Snapshot, teams []*Snapshot) *Overview {
	o := newOverview()
	o.Counts.Checks, o.Counts.Runbooks = len(rules.Checks), len(rules.Runbooks)
	for _, s := range teams {
		p := s.Overview()
		o.Counts.Incidents += p.Counts.Incidents
		o.Counts.Open += p.Counts.Open
		o.Counts.Critical += p.Counts.Critical
		o.Counts.Remediations += p.Counts.Remediations
		for phase, n := range p.OpenByPhase {
			o.OpenByPhase[phase] += n
		}
		o.AwaitingApproval = append(o.AwaitingApproval, p.AwaitingApproval...)
		o.Held = append(o.Held, p.Held...)
		o.OpenIncidents = append(o.OpenIncidents, p.OpenIncidents...)
		o.Recent = append(o.Recent, p.Recent...)
		o.Namespaces = append(o.Namespaces, s.NamespaceRow())
	}
	for _, c := range rules.Checks {
		if row := JoinCheck(rules, teams, c); row.failing() {
			o.ChecksFailing = append(o.ChecksFailing, row)
		}
	}
	for _, rb := range rules.Runbooks {
		if row := JoinRunbook(rules, teams, rb); row.failing() {
			o.RunbooksFailing = append(o.RunbooksFailing, row)
		}
	}
	o.sort()
	return o
}

// JoinCheck builds the row of a shared check for several namespaces. The mode is
// empty when it differs.
func JoinCheck(rules *Snapshot, teams []*Snapshot, o *Object[kv1.KuratioCheck]) CheckRow {
	r := rules.CheckRow(o)
	var modes []string
	for _, s := range teams {
		t := s.CheckRow(o)
		r.OpenIncidents += t.OpenIncidents
		modes = append(modes, t.Mode)
	}
	r.Mode = common(modes)
	return r
}

// NextVaries is the Next of a shared runbook when namespaces differ, or when
// there is none to say it for.
const NextVaries = "Varies"

// JoinRunbook builds the row of a shared runbook for several namespaces. The mode
// is empty, and Next is NextVaries, when they differ.
func JoinRunbook(rules *Snapshot, teams []*Snapshot, o *Object[kv1.KuratioRunbook]) RunbookRow {
	r := rules.RunbookRow(o)
	var modes []string
	varies := Next{Next: NextVaries, Message: "it depends on the Policy of each namespace", Risk: r.Risk}
	r.Next = varies
	for i, s := range teams {
		t := s.RunbookRow(o)
		if i == 0 {
			r.Next = t.Next
		} else if t.Next != r.Next {
			r.Next = varies
		}
		modes = append(modes, t.Mode)
	}
	r.Mode = common(modes)
	return r
}

// RuleInNamespace is what a shared rule does in one namespace.
type RuleInNamespace struct {
	Namespace string `json:"namespace"`
	Mode      string `json:"mode"`
	Paused    bool   `json:"paused,omitempty"`
	// Next is what happens with an incident that a runbook diagnoses.
	Next *Next `json:"next,omitempty"`
}

// RuleInNamespaces says for several namespaces what a rule of this domain does
// there. rb is nil for a check.
func RuleInNamespaces(teams []*Snapshot, domain string, rb *kv1.KuratioRunbook) []RuleInNamespace {
	out := []RuleInNamespace{}
	for _, s := range teams {
		r := RuleInNamespace{Namespace: s.Namespace, Paused: s.Paused()}
		r.Mode, _ = s.Mode(domain)
		if rb != nil {
			n := s.Next(rb)
			r.Next = &n
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b RuleInNamespace) int { return cmp.Compare(a.Namespace, b.Namespace) })
	return out
}
