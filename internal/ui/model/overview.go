package model

import (
	"cmp"
	"slices"

	kv1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// DomainRow is one domain on the overview.
type DomainRow struct {
	Name string `json:"name"`
	Mode string `json:"mode"`
	// ModeSource is where the mode comes from: status, spec, default or none.
	ModeSource  string `json:"modeSource"`
	Checks      int    `json:"checks"`
	Runbooks    int    `json:"runbooks"`
	Open        int    `json:"open"`
	Undiagnosed int    `json:"undiagnosed"`
}

// Overview is the first page: what needs a human now, and how each domain
// stands.
type Overview struct {
	Counts struct {
		Checks       int `json:"checks"`
		Runbooks     int `json:"runbooks"`
		Incidents    int `json:"incidents"`
		Open         int `json:"open"`
		Critical     int `json:"critical"` // of the open ones
		Remediations int `json:"remediations"`
	} `json:"counts"`
	OpenByPhase      map[string]int   `json:"openByPhase"`
	Domains          []DomainRow      `json:"domains"`
	AwaitingApproval []RemediationRow `json:"awaitingApproval"`
	// Held are the remediations that Kuratio's safety gate holds for now.
	Held          []RemediationRow `json:"held"`
	Paused        bool             `json:"paused"`
	OpenIncidents []IncidentRow    `json:"openIncidents"`
	// OpenGroups are the groups with a fault that is still there.
	OpenGroups      []GroupRow       `json:"openGroups"`
	Recent          []RemediationRow `json:"recentRemediations"`
	ChecksFailing   []CheckRow       `json:"checksFailing"`
	RunbooksFailing []RunbookRow     `json:"runbooksFailing"`
	// Policy is the raw cluster Policy, or nil: its status (domains,
	// maintenance, plugins) is shown as the controller wrote it.
	Policy map[string]any `json:"policy"`
}

// MaxRecent is how many finished remediations the overview lists.
const MaxRecent = 10

// Overview builds the overview.
func (s *Snapshot) Overview() *Overview {
	o := &Overview{
		OpenByPhase: map[string]int{}, Domains: []DomainRow{}, AwaitingApproval: []RemediationRow{},
		Held: []RemediationRow{}, Paused: s.Paused(),
		OpenIncidents: []IncidentRow{}, OpenGroups: []GroupRow{}, Recent: []RemediationRow{}, ChecksFailing: []CheckRow{}, RunbooksFailing: []RunbookRow{},
	}
	o.Counts.Checks, o.Counts.Runbooks = len(s.Checks), len(s.Runbooks)
	o.Counts.Incidents, o.Counts.Remediations = len(s.Incidents), len(s.Remediations)

	domains := map[string]*DomainRow{}
	dom := func(name string) *DomainRow {
		if name == "" {
			return nil
		}
		d, ok := domains[name]
		if !ok {
			d = &DomainRow{Name: name}
			d.Mode, d.ModeSource = s.Mode(name)
			domains[name] = d
		}
		return d
	}
	if p := s.Policy(); p != nil {
		o.Policy = p.Raw
		for _, d := range p.Typed.Spec.Domains {
			dom(string(d.Name))
		}
		for _, d := range p.Typed.Status.Domains {
			dom(d.Name)
		}
	}
	for _, c := range s.Checks {
		if d := dom(string(c.Typed.Spec.Domain)); d != nil {
			d.Checks++
		}
		row := s.CheckRow(c)
		if row.LastResult == string(kv1.CheckError) || (row.Ready != nil && row.Ready.Status == "False") {
			o.ChecksFailing = append(o.ChecksFailing, row)
		}
	}
	for _, rb := range s.Runbooks {
		if d := dom(string(rb.Typed.Spec.Domain)); d != nil {
			d.Runbooks++
		}
		row := s.RunbookRow(rb)
		if row.OpenBreakers > 0 || (row.Ready != nil && row.Ready.Status == "False") {
			o.RunbooksFailing = append(o.RunbooksFailing, row)
		}
	}
	for _, inc := range s.IncidentsWhere(Open) {
		o.Counts.Open++
		o.OpenByPhase[string(inc.Typed.Status.Phase)]++
		if d := dom(string(inc.Typed.Spec.Domain)); d != nil {
			d.Open++
			if inc.Typed.Status.Phase == kv1.IncidentUndiagnosed {
				d.Undiagnosed++
			}
		}
		if inc.Typed.Status.Severity == kv1.SeverityCritical {
			o.Counts.Critical++
		}
		o.OpenIncidents = append(o.OpenIncidents, s.IncidentRow(inc))
	}
	slices.SortFunc(o.OpenIncidents, CompareUrgent)
	for _, g := range s.Groups {
		if row := s.GroupRow(g); row.End == nil {
			o.OpenGroups = append(o.OpenGroups, row)
		}
	}
	slices.SortFunc(o.OpenGroups, CompareGroups)
	for _, r := range s.Remediations {
		row := s.RemediationRow(r)
		switch row.Blocked {
		case BlockedApproval:
			o.AwaitingApproval = append(o.AwaitingApproval, row)
		case BlockedHeld:
			o.Held = append(o.Held, row)
		}
		switch r.Typed.Status.Phase {
		case kv1.RemediationSucceeded, kv1.RemediationFailed, kv1.RemediationRejected, kv1.RemediationSkipped:
			o.Recent = append(o.Recent, row)
		}
	}
	newest := func(a, b RemediationRow) int {
		return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(a.Name, b.Name))
	}
	slices.SortFunc(o.AwaitingApproval, newest)
	slices.SortFunc(o.Held, newest)
	slices.SortFunc(o.Recent, func(a, b RemediationRow) int {
		ta, tb := a.Created, b.Created
		if a.Completed != nil {
			ta = *a.Completed
		}
		if b.Completed != nil {
			tb = *b.Completed
		}
		return cmp.Or(tb.Compare(ta), cmp.Compare(a.Name, b.Name))
	})
	if len(o.Recent) > MaxRecent {
		o.Recent = o.Recent[:MaxRecent]
	}
	slices.SortFunc(o.ChecksFailing, func(a, b CheckRow) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(o.RunbooksFailing, func(a, b RunbookRow) int { return cmp.Compare(a.Name, b.Name) })
	for _, d := range domains {
		o.Domains = append(o.Domains, *d)
	}
	slices.SortFunc(o.Domains, func(a, b DomainRow) int { return cmp.Compare(a.Name, b.Name) })
	return o
}
