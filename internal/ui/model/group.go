package model

import (
	"cmp"
	"slices"
	"time"

	kv1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// GroupRow is one group of incidents that began at about the same time.
type GroupRow struct {
	Name     string `json:"name"`
	Severity string `json:"severity,omitempty"`
	// Count is how many incidents it has. Kuratio lists at most 100 of them.
	Count  int `json:"count"`
	Listed int `json:"listed"`
	// Ongoing is how many of the listed faults are still there.
	Ongoing int      `json:"ongoing"`
	Domains []string `json:"domains"`
	// FirstCheck and FirstTarget are of the fault seen first, which need not be
	// the cause.
	FirstCheck  string      `json:"firstCheck,omitempty"`
	FirstTarget *kv1.Target `json:"firstTarget,omitempty"`
	Created     time.Time   `json:"created"`
	Start       *time.Time  `json:"start,omitempty"`
	End         *time.Time  `json:"end,omitempty"`
}

// GroupRow builds the row of a group.
func (s *Snapshot) GroupRow(o *Object[kv1.KuratioIncidentGroup]) GroupRow {
	st := &o.Typed.Status
	r := GroupRow{
		Name: o.Typed.Name, Severity: string(st.Severity), Count: max(int(st.IncidentCount), len(st.Incidents)), Listed: len(st.Incidents),
		Domains: []string{}, Created: o.Typed.CreationTimestamp.Time, Start: ptime(st.StartTime), End: ptime(st.EndTime),
	}
	for i := range st.Incidents {
		g := &st.Incidents[i]
		if i == 0 {
			r.FirstCheck, r.FirstTarget = g.CheckRef, &g.Target
		}
		if g.EndTime.IsZero() {
			r.Ongoing++
		}
		if !slices.Contains(r.Domains, string(g.Domain)) {
			r.Domains = append(r.Domains, string(g.Domain))
		}
	}
	return r
}

// CompareGroups sorts groups: those with a fault that is still there first,
// then the newest.
func CompareGroups(a, b GroupRow) int {
	over := func(r GroupRow) int {
		if r.End != nil {
			return 1
		}
		return 0
	}
	began := func(r GroupRow) time.Time {
		if r.Start != nil {
			return *r.Start
		}
		return r.Created
	}
	return cmp.Or(over(a)-over(b), began(b).Compare(began(a)), cmp.Compare(a.Name, b.Name))
}

// GroupMember is one incident as it was in a group.
type GroupMember struct {
	Name     string     `json:"name"`
	Check    string     `json:"check"`
	Domain   string     `json:"domain"`
	Target   kv1.Target `json:"target"`
	Node     string     `json:"node,omitempty"`
	Severity string     `json:"severity,omitempty"`
	Start    time.Time  `json:"start"`
	End      *time.Time `json:"end,omitempty"`
	// Exists is false when the incident has been deleted since.
	Exists bool `json:"exists"`
	// Phase of the incident now; empty when it is about a later fault, in
	// another group.
	Phase string `json:"phase,omitempty"`
}

// GroupMembers returns the incidents of a group, the one seen first at the
// top, as Kuratio lists them.
func (s *Snapshot) GroupMembers(g *kv1.KuratioIncidentGroup) []GroupMember {
	out := make([]GroupMember, 0, len(g.Status.Incidents))
	for _, m := range g.Status.Incidents {
		row := GroupMember{
			Name: m.Name, Check: m.CheckRef, Domain: string(m.Domain), Target: m.Target, Node: m.NodeName,
			Severity: string(m.Severity), Start: m.StartTime.Time, End: ptime(m.EndTime),
		}
		if inc, ok := s.Incidents[m.Name]; ok {
			row.Exists = true
			if groupName(inc) == g.Name {
				row.Phase = string(inc.Typed.Status.Phase)
			}
		}
		out = append(out, row)
	}
	return out
}

// GroupOf returns the group of an incident's latest fault, or nil. An incident
// that is alone has the name of a group that does not exist.
func (s *Snapshot) GroupOf(inc *Object[kv1.KuratioIncident]) *GroupRow {
	g, ok := s.Groups[groupName(inc)]
	if !ok {
		return nil
	}
	r := s.GroupRow(g)
	return &r
}

func groupName(inc *Object[kv1.KuratioIncident]) string {
	if inc.Typed.Status.Group == nil {
		return ""
	}
	return inc.Typed.Status.Group.Name
}
