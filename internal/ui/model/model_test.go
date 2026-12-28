package model_test

import (
	"slices"
	"testing"
	"time"

	"github.com/mnorrsken/kur8io/internal/ui/fixture"
	"github.com/mnorrsken/kur8io/internal/ui/model"
)

func snapshot(t *testing.T) *model.Snapshot {
	t.Helper()
	src, err := fixture.New(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return model.Build(src)
}

// mapSource serves raw objects for tests that need their own data.
type mapSource map[string][]map[string]any

func (m mapSource) List(r string) []map[string]any { return m[r] }

func obj(kind, name string, spec, status map[string]any) map[string]any {
	return map[string]any{
		"apiVersion": "kur8io.nlforge.se/v1alpha1", "kind": kind,
		"metadata": map[string]any{"name": name}, "spec": spec, "status": status,
	}
}

func TestMode(t *testing.T) {
	policy := obj("Policy", "cluster",
		map[string]any{"defaultMode": "suggest", "domains": []any{
			map[string]any{"name": "dns", "mode": "enforce"}, map[string]any{"name": "etcd", "mode": "enforce"},
			map[string]any{"name": "node", "mode": "enforce"}}},
		// The controller holds etcd in suggest while it soaks; node is done.
		map[string]any{"domains": []any{map[string]any{"name": "etcd", "mode": "suggest", "sinceTime": "2026-01-01T00:00:00Z"},
			map[string]any{"name": "node", "mode": "enforce", "enforceTime": "2026-01-01T00:00:00Z"}}})
	tests := []struct {
		name   string
		src    mapSource
		domain string
		mode   string
		from   string
	}{
		{"no policy", mapSource{}, "dns", "observe", "none"},
		{"other policy name", mapSource{model.Policies: {obj("Policy", "other", map[string]any{"defaultMode": "enforce"}, nil)}}, "dns", "observe", "none"},
		{"from status", mapSource{model.Policies: {policy}}, "etcd", "suggest", "status"},
		{"soak over", mapSource{model.Policies: {policy}}, "node", "enforce", "status"},
		{"enforce not reported yet", mapSource{model.Policies: {policy}}, "dns", "suggest", "spec"},
		{"default", mapSource{model.Policies: {policy}}, "cni", "suggest", "default"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mode, from := model.Build(tt.src).Mode(tt.domain)
			if mode != tt.mode || from != tt.from {
				t.Errorf("Mode(%q) = %s, %s; want %s, %s", tt.domain, mode, from, tt.mode, tt.from)
			}
		})
	}
}

func TestBadValueKeepsRawObject(t *testing.T) {
	// A field of the wrong type must not drop the object.
	src := mapSource{model.Checks: {obj("Check", "odd", map[string]any{"domain": "node", "interval": 30}, nil)}}
	s := model.Build(src)
	c, ok := s.Checks["odd"]
	if !ok {
		t.Fatal("check missing")
	}
	if c.Raw["spec"].(map[string]any)["interval"] != 30 {
		t.Error("raw object changed")
	}
}

func TestLinks(t *testing.T) {
	s := snapshot(t)
	var names []string
	for _, rb := range s.RunbooksFor("node-memory") {
		names = append(names, rb.Typed.Name)
	}
	if len(names) != 2 || names[0] != "free-memory" || names[1] != "reboot-hung-node" {
		t.Errorf("RunbooksFor(node-memory) = %v", names)
	}
	rems := s.RemediationsFor("etcd-cp-2-c47")
	if len(rems) != 1 || rems[0].Typed.Name != "etcd-cp-2-c47-1" {
		t.Errorf("RemediationsFor = %v", rems)
	}

	// Made for etcd-cp-2-c47, and shared.
	if rems := s.RemediationsFor("etcd-no-leader-cp-2-9d2"); len(rems) != 1 || rems[0].Typed.Name != "etcd-cp-2-c47-1" {
		t.Errorf("RemediationsFor a joined incident = %v", rems)
	}
	if row := s.RemediationRow(s.Remediations["etcd-cp-2-c47-1"]); len(row.Joined) != 1 || row.Joined[0] != "etcd-no-leader-cp-2-9d2" {
		t.Errorf("joined = %v", row.Joined)
	}
	if row := s.RemediationRow(s.Remediations["kubelet-worker-2-a91-1"]); row.Joined != nil {
		t.Errorf("joined of one without status.incidents = %v", row.Joined)
	}

	inc := s.IncidentRow(s.Incidents["kubelet-worker-2-a91"])
	if inc.Runbook != "restart-kubelet" || inc.RemediationPhase != "Running" || inc.Mode != "enforce" {
		t.Errorf("incident row = %+v", inc)
	}
	chk := s.CheckRow(s.Checks["kubelet-healthz"])
	if chk.OpenIncidents != 2 || len(chk.Runbooks) != 1 || chk.Probe != "KubeletHealthz" || chk.Interval != "30s" {
		t.Errorf("check row = %+v", chk)
	}
	rb := s.RunbookRow(s.Runbooks["restart-etcd-member"])
	if rb.OpenBreakers != 1 || rb.Risk != "high" || len(rb.Actions) != 1 || rb.Actions[0] != "RestartStaticPod" {
		t.Errorf("runbook row = %+v", rb)
	}
	rem := s.RemediationRow(s.Remediations["coredns-5d8f-x2-b13-1"])
	if rem.Domain != "dns" || rem.Steps != 1 || rem.StepsDone != 1 || rem.Progressing == nil || rem.Progressing.Reason != "Succeeded" {
		t.Errorf("remediation row = %+v", rem)
	}
}

func TestOverview(t *testing.T) {
	o := snapshot(t).Overview()
	if o.Counts.Open != 6 || o.Counts.Critical != 5 || o.Counts.Incidents != 7 {
		t.Errorf("counts = %+v", o.Counts)
	}
	if o.OpenByPhase["Undiagnosed"] != 1 || o.OpenByPhase["Resolved"] != 0 {
		t.Errorf("open by phase = %v", o.OpenByPhase)
	}
	if len(o.AwaitingApproval) != 1 || o.AwaitingApproval[0].Name != "etcd-cp-2-c47-1" {
		t.Errorf("awaiting approval = %+v", o.AwaitingApproval)
	}
	if len(o.Held) != 1 || o.Held[0].Name != "kubelet-worker-4-d08-2" {
		t.Errorf("held = %+v", o.Held)
	}
	if len(o.Recent) != 3 || o.Recent[0].Name != "etcd-cp-3-f61-1" {
		t.Errorf("recent = %+v", o.Recent)
	}
	// node-memory has no answer on one node.
	if len(o.ChecksFailing) != 2 || o.ChecksFailing[0].Name != "csi-node-ready" || o.ChecksFailing[1].Name != "node-memory" {
		t.Errorf("checks failing = %+v", o.ChecksFailing)
	}
	if len(o.RunbooksFailing) != 1 || o.RunbooksFailing[0].Name != "restart-etcd-member" {
		t.Errorf("runbooks failing = %+v", o.RunbooksFailing)
	}
	var storage *model.DomainRow
	for i := range o.Domains {
		if o.Domains[i].Name == "storage" {
			storage = &o.Domains[i]
		}
	}
	if storage == nil || storage.Undiagnosed != 1 || storage.Checks != 2 || storage.Mode != "observe" {
		t.Errorf("storage domain = %+v", storage)
	}
	if o.Policy == nil {
		t.Error("policy missing")
	}
}

func TestCompareUrgent(t *testing.T) {
	now := time.Now()
	row := func(name, severity string, age time.Duration) model.IncidentRow {
		return model.IncidentRow{Name: name, Severity: severity, Created: now.Add(-age)}
	}
	rows := []model.IncidentRow{
		row("info", "info", 0), row("old-warning", "warning", 3*time.Hour), row("not-recorded", "", 2*time.Hour),
		row("new-warning", "warning", time.Hour), row("old-critical", "critical", 9*time.Hour), row("critical", "critical", 8*time.Hour),
	}
	slices.SortFunc(rows, model.CompareUrgent)
	var got []string
	for _, r := range rows {
		got = append(got, r.Name)
	}
	want := []string{"critical", "old-critical", "new-warning", "not-recorded", "old-warning", "info"}
	if !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestIndexRebuildsOnInvalidate(t *testing.T) {
	src := mapSource{}
	idx := model.NewIndex(src)
	if n := len(idx.Snapshot().Checks); n != 0 {
		t.Fatalf("checks = %d", n)
	}
	src[model.Checks] = []map[string]any{obj("Check", "a", map[string]any{"domain": "node"}, nil)}
	if n := len(idx.Snapshot().Checks); n != 0 {
		t.Errorf("snapshot rebuilt without invalidate: %d checks", n)
	}
	idx.Invalidate()
	if n := len(idx.Snapshot().Checks); n != 1 {
		t.Errorf("checks after invalidate = %d", n)
	}
}
