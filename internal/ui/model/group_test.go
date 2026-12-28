package model_test

import (
	"slices"
	"testing"

	"github.com/mnorrsken/kur8io-ui/internal/model"
)

func member(name, domain, start, end string) map[string]any {
	m := map[string]any{"name": name, "checkRef": "c-" + name, "domain": domain, "startTime": start,
		"target": map[string]any{"kind": "Node", "name": "n-" + name}}
	if end != "" {
		m["endTime"] = end
	}
	return m
}

func TestGroups(t *testing.T) {
	const t0, t1 = "2026-01-01T10:00:00Z", "2026-01-01T10:03:00Z"
	inc := func(name, group string) map[string]any {
		return obj("Incident", name, nil, map[string]any{"phase": "Diagnosed",
			"group": map[string]any{"name": group, "faultSince": t0, "startTime": t0}})
	}
	s := model.Build(mapSource{
		model.Incidents: {inc("a", "g"), inc("b", "later"), obj("Incident", "none", nil, nil)},
		model.Groups: {
			obj("IncidentGroup", "g", nil, map[string]any{"startTime": t0, "incidentCount": int64(120), "severity": "critical",
				"incidents": []any{member("a", "node", t0, ""), member("b", "dns", t0, t1), member("gone", "node", t1, "")}}),
			obj("IncidentGroup", "over", nil, map[string]any{"startTime": t1, "endTime": t1, "incidentCount": int64(1),
				"incidents": []any{member("x", "node", t1, t1)}}),
			obj("IncidentGroup", "empty", nil, nil),
		},
	})

	g := s.GroupRow(s.Groups["g"])
	if g.Count != 120 || g.Listed != 3 || g.Ongoing != 2 || g.FirstCheck != "c-a" || g.FirstTarget.Name != "n-a" ||
		!slices.Equal(g.Domains, []string{"node", "dns"}) || g.End != nil {
		t.Errorf("row = %+v", g)
	}
	var order []string
	for _, r := range model.Rows(s.Groups, s.GroupRow, model.CompareGroups) {
		order = append(order, r.Name)
	}
	if !slices.Equal(order, []string{"g", "empty", "over"}) {
		t.Errorf("order = %v", order)
	}

	type state struct {
		exists bool
		phase  string
	}
	want := map[string]state{"a": {true, "Diagnosed"}, "b": {true, ""}, "gone": {false, ""}}
	for _, m := range s.GroupMembers(&s.Groups["g"].Typed) {
		if got := (state{m.Exists, m.Phase}); got != want[m.Name] {
			t.Errorf("member %s = %+v, want %+v", m.Name, got, want[m.Name])
		}
	}

	if got := s.GroupOf(s.Incidents["a"]); got == nil || got.Name != "g" {
		t.Errorf("group of a = %+v", got)
	}
	for _, name := range []string{"b", "none"} {
		if got := s.GroupOf(s.Incidents[name]); got != nil {
			t.Errorf("group of %s = %+v, want none", name, got)
		}
	}
	if o := s.Overview(); len(o.OpenGroups) != 2 || o.OpenGroups[0].Name != "g" {
		t.Errorf("open groups = %+v", o.OpenGroups)
	}
}
