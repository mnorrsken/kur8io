package model

import (
	"cmp"
	"slices"
	"time"

	kv1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// NodeRow is one node with a report.
type NodeRow struct {
	Name string `json:"name"`
	// Checks have a result on the node; Faults and Errors are some of them.
	Checks        int        `json:"checks"`
	Faults        int        `json:"faults"`
	Errors        int        `json:"errors"`
	OpenIncidents int        `json:"openIncidents"`
	Reported      *time.Time `json:"reported,omitempty"`
	// Stale is true when the report is too old to say anything about now.
	Stale bool `json:"stale"`
}

// NodeRow builds the row of a node.
func (s *Snapshot) NodeRow(o *Object[kv1.KuratioNodeCheckReport]) NodeRow {
	r := NodeRow{Name: o.Typed.Name, Checks: len(o.Typed.Status.Checks), Reported: ptime(o.Typed.Status.ReportTime), Stale: s.stale(o)}
	for _, c := range o.Typed.Status.Checks {
		switch c.Result {
		case kv1.CheckFault:
			r.Faults++
		case kv1.CheckError:
			r.Errors++
		}
	}
	for _, inc := range s.Incidents {
		if inc.Typed.Spec.NodeName == r.Name && Open(&inc.Typed) {
			r.OpenIncidents++
		}
	}
	return r
}

// CompareNodes sorts nodes: those that need a look first, then by name.
func CompareNodes(a, b NodeRow) int {
	rank := func(r NodeRow) int {
		switch {
		case r.Stale:
			return 0
		case r.Faults > 0 || r.Errors > 0:
			return 1
		}
		return 2
	}
	return cmp.Or(rank(a)-rank(b), cmp.Compare(a.Name, b.Name))
}

func (s *Snapshot) stale(o *Object[kv1.KuratioNodeCheckReport]) bool {
	t := o.Typed.Status.ReportTime
	return t.IsZero() || s.now().Sub(t.Time) > kv1.NodeCheckReportMaxAge
}

// NodeResult is what one check last saw on one node.
type NodeResult struct {
	Node     string     `json:"node"`
	Check    string     `json:"check"`
	Domain   string     `json:"domain,omitempty"`
	Severity string     `json:"severity,omitempty"`
	Result   string     `json:"result"`
	Since    time.Time  `json:"since"`
	Message  string     `json:"message,omitempty"`
	Reported *time.Time `json:"reported,omitempty"`
	Stale    bool       `json:"stale"`
}

// NodeResults returns the results of a node's report, or those of a check on
// all nodes: with a fault first, then those without an answer.
func (s *Snapshot) NodeResults(node, check string) []NodeResult {
	out := []NodeResult{}
	for name, o := range s.Reports {
		if node != "" && name != node {
			continue
		}
		for _, c := range o.Typed.Status.Checks {
			if check != "" && c.Name != check {
				continue
			}
			r := NodeResult{Node: name, Check: c.Name, Result: string(c.Result), Since: c.LastTransitionTime.Time, Message: c.Message,
				Reported: ptime(o.Typed.Status.ReportTime), Stale: s.stale(o)}
			if chk, ok := s.Checks[c.Name]; ok {
				r.Domain, r.Severity = string(chk.Typed.Spec.Domain), string(chk.Typed.Spec.Severity)
			}
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b NodeResult) int {
		return cmp.Or(resultRank(b)-resultRank(a), cmp.Compare(a.Check, b.Check), cmp.Compare(a.Node, b.Node))
	})
	return out
}

// resultRank is how much a result matters; 0 is a node that reports no more.
func resultRank(r NodeResult) int {
	switch {
	case r.Stale:
		return 0
	case r.Result == string(kv1.CheckFault):
		return 3
	case r.Result == string(kv1.CheckError):
		return 2
	}
	return 1
}

// NodeSummary sums a check up over the nodes that it runs on.
type NodeSummary struct {
	Total  int `json:"total"`
	Faults int `json:"faults"`
	Errors int `json:"errors"`
	// Stale nodes report no more: nobody knows their result.
	Stale int `json:"stale"`
}

// nodeSummary returns nil when no node reports the check: the controller runs
// it, or Kuratio has no reports yet. worst is the result over all nodes.
func (s *Snapshot) nodeSummary(check string) (sum *NodeSummary, worst string) {
	list := s.NodeResults("", check)
	if len(list) == 0 {
		return nil, ""
	}
	sum = &NodeSummary{Total: len(list)}
	for _, r := range list {
		switch resultRank(r) {
		case 0:
			sum.Stale++
		case 2:
			sum.Errors++
		case 3:
			sum.Faults++
		}
	}
	if !list[0].Stale {
		worst = list[0].Result
	}
	return sum, worst
}
