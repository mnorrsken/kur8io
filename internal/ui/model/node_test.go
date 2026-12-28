package model_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mnorrsken/kur8io/internal/ui/model"
)

func report(node string, age time.Duration, checks ...string) map[string]any {
	var list []any
	for _, c := range checks {
		name, result, _ := strings.Cut(c, "=")
		list = append(list, map[string]any{"name": name, "result": result, "lastTransitionTime": "2026-01-01T10:00:00Z"})
	}
	return obj("NodeCheckReport", node, nil, map[string]any{
		"reportTime": time.Now().Add(-age).UTC().Format(time.RFC3339), "checks": list})
}

func TestNodes(t *testing.T) {
	check := func(name, last string) map[string]any {
		return obj("Check", name, map[string]any{"domain": "node", "severity": "critical"}, map[string]any{"lastResult": last})
	}
	inc := func(name, node, phase string) map[string]any {
		return obj("Incident", name, map[string]any{"nodeName": node}, map[string]any{"phase": phase})
	}
	s := model.Build(mapSource{
		model.Checks: {check("a", "Pass"), check("b", "Pass"), check("old", "Pass"), check("central", "Error")},
		model.Reports: {
			report("n1", time.Minute, "a=Pass", "b=Error"),
			report("n2", 14*time.Minute, "a=Fault", "b=Pass"),
			report("n3", 16*time.Minute, "a=Fault", "old=Fault", "gone=Pass"),
			report("n4", 0, "a=Pass"),
			obj("NodeCheckReport", "n5", nil, nil),
		},
		model.Incidents: {inc("i1", "n1", "Diagnosed"), inc("i2", "n1", "Resolved"), inc("i3", "", "Detected")},
	})

	for name, want := range map[string]string{
		"a":       "Fault {4 1 0 1}",
		"b":       "Error {2 0 1 0}",
		"old":     " {1 0 0 1}", // nobody knows now
		"central": "Error <nil>",
	} {
		r := s.CheckRow(s.Checks[name])
		got := r.LastResult + " <nil>"
		if r.Nodes != nil {
			got = fmt.Sprintf("%s %v", r.LastResult, *r.Nodes)
		}
		if got != want {
			t.Errorf("check %s = %q, want %q", name, got, want)
		}
	}

	var rows []string
	for _, r := range model.Rows(s.Reports, s.NodeRow, model.CompareNodes) {
		rows = append(rows, fmt.Sprintf("%s %d/%d/%d/%d %v", r.Name, r.Checks, r.Faults, r.Errors, r.OpenIncidents, r.Stale))
	}
	if got, want := strings.Join(rows, "; "),
		"n3 3/2/0/0 true; n5 0/0/0/0 true; n1 2/0/1/1 false; n2 2/1/0/0 false; n4 1/0/0/0 false"; got != want {
		t.Errorf("nodes\n got %s\nwant %s", got, want)
	}

	text := func(list []model.NodeResult) string {
		var out []string
		for _, r := range list {
			out = append(out, r.Node+" "+r.Check+" "+r.Result+" "+r.Severity)
		}
		return strings.Join(out, "; ")
	}
	if got, want := text(s.NodeResults("", "a")), "n2 a Fault critical; n1 a Pass critical; n4 a Pass critical; n3 a Fault critical"; got != want {
		t.Errorf("results of a\n got %s\nwant %s", got, want)
	}
	if got, want := text(s.NodeResults("n1", "")), "n1 b Error critical; n1 a Pass critical"; got != want {
		t.Errorf("results on n1\n got %s\nwant %s", got, want)
	}
}
