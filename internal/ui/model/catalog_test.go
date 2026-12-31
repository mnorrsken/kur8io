package model

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	kv1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/pkg/catalog"
)

func find(t *testing.T, c Catalog, kind, from, name string) CatalogEntry {
	t.Helper()
	i := slices.IndexFunc(c.Entries, func(e CatalogEntry) bool { return e.Kind == kind && e.From == from && e.Name == name })
	if i < 0 {
		t.Fatalf("no entry %s %s %s", kind, from, name)
	}
	return c.Entries[i]
}

func check(src kv1.CheckSource) *Object[kv1.KuratioCheck] {
	return &Object[kv1.KuratioCheck]{Typed: kv1.KuratioCheck{Spec: kv1.CheckSpec{Source: src}}}
}

func runbook(actions ...kv1.Action) *Object[kv1.KuratioRunbook] {
	o := &Object[kv1.KuratioRunbook]{}
	for _, a := range actions {
		o.Typed.Spec.Steps = append(o.Typed.Spec.Steps, kv1.Step{Action: a})
	}
	return o
}

func pluginPolicy(allowed ...kv1.PluginCall) *Object[kv1.KuratioPolicy] {
	o := &Object[kv1.KuratioPolicy]{}
	o.Typed.Spec.Plugins = []kv1.PluginPolicy{{Name: "ceph", Actions: allowed}, {Name: "mine"}}
	o.Typed.Status.Plugins = []kv1.PluginStatus{
		{Name: "ceph", Scope: kv1.PluginScopeCluster, Probes: []kv1.PluginCall{"Health"},
			Actions: []kv1.PluginActionStatus{{Name: "RestartDaemon", Risk: kv1.RiskLow}}},
		{Name: "mine", Scope: kv1.PluginScopeNode, Probes: []kv1.PluginCall{"Look"},
			Actions: []kv1.PluginActionStatus{{Name: "Fix", Risk: kv1.RiskHigh}}},
	}
	return o
}

func TestCatalogOfAnEmptyCluster(t *testing.T) {
	c := (&Snapshot{}).Catalog()
	all := catalog.All()
	want := len(all.Sources) + len(all.Probes) + len(all.Actions)
	for _, p := range all.Plugins {
		want += len(p.Probes) + len(p.Actions)
	}
	if len(c.Entries) != want {
		t.Errorf("%d entries, want %d", len(c.Entries), want)
	}
	for _, e := range c.Entries {
		if !e.Known || e.Description == "" || e.Example == "" || len(e.RunsIn) == 0 {
			t.Errorf("%s %s %s is not described", e.Kind, e.From, e.Name)
		}
		if (e.From == FromCore) != (e.Available == "") {
			t.Errorf("%s %s: available is %q", e.From, e.Name, e.Available)
		}
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, list := range []string{"params", "results", "notes", "checks", "runbooks", "runsIn"} {
		if strings.Contains(string(b), `"`+list+`":null`) {
			t.Errorf("%s is null, which the page cannot loop over", list)
		}
	}
	if got := find(t, c, KindAction, "ceph", "RestartDaemon").Available; got != AvailableNoPlugin {
		t.Errorf("without a Policy a plugin's action is %q", got)
	}
}

func TestCatalogUses(t *testing.T) {
	s := &Snapshot{
		Checks: map[string]*Object[kv1.KuratioCheck]{
			"b-memory": check(kv1.CheckSource{Type: kv1.SourceNode, Node: &kv1.NodeSource{Probe: kv1.ProbeMemory}}),
			"a-memory": check(kv1.CheckSource{Type: kv1.SourceNode, Node: &kv1.NodeSource{Probe: kv1.ProbeMemory}}),
			"newer":    check(kv1.CheckSource{Type: kv1.SourceNode, Node: &kv1.NodeSource{Probe: "FromTheFuture"}}),
			"pods":     check(kv1.CheckSource{Type: kv1.SourceKubernetes, Kubernetes: &kv1.KubernetesSource{}}),
			"ceph":     check(kv1.CheckSource{Type: kv1.SourcePlugin, Plugin: &kv1.PluginSource{Plugin: "ceph", Probe: "Health"}}),
			"broken":   check(kv1.CheckSource{}),
		},
		Runbooks: map[string]*Object[kv1.KuratioRunbook]{
			"twice": runbook(kv1.Action{Type: kv1.ActionRestartPod}, kv1.Action{Type: kv1.ActionRestartPod}),
			"ceph": runbook(kv1.Action{Type: kv1.ActionPlugin,
				Plugin: &kv1.PluginAction{Plugin: "ceph", Action: "RestartDaemon"}}),
			"broken": runbook(kv1.Action{}),
		},
	}
	c := s.Catalog()
	tests := []struct {
		kind, from, name string
		known            bool
		checks, runbooks []string
	}{
		{KindProbe, FromCore, "Memory", true, []string{"a-memory", "b-memory"}, nil},
		{KindSource, FromCore, "Node", true, []string{"a-memory", "b-memory", "newer"}, nil},
		{KindProbe, FromCore, "FromTheFuture", false, []string{"newer"}, nil},
		{KindSource, FromCore, "Kubernetes", true, []string{"pods"}, nil},
		{KindProbe, "ceph", "Health", true, []string{"ceph"}, nil},
		{KindAction, FromCore, "RestartPod", true, nil, []string{"twice"}},
		{KindAction, FromCore, "Plugin", true, nil, []string{"ceph"}},
		{KindAction, "ceph", "RestartDaemon", true, nil, []string{"ceph"}},
	}
	for _, tt := range tests {
		e := find(t, c, tt.kind, tt.from, tt.name)
		if e.Known != tt.known || !slices.Equal(e.Checks, tt.checks) || !slices.Equal(e.Runbooks, tt.runbooks) {
			t.Errorf("%s %s: known %v, checks %v, runbooks %v", tt.from, tt.name, e.Known, e.Checks, e.Runbooks)
		}
	}
	if slices.ContainsFunc(c.Entries, func(e CatalogEntry) bool { return e.Name == "" }) {
		t.Error("a rule without a type made an entry without a name")
	}
}

func TestCatalogPluginsOfTheCluster(t *testing.T) {
	policy := func(o *Object[kv1.KuratioPolicy]) *Snapshot {
		return &Snapshot{Policies: map[string]*Object[kv1.KuratioPolicy]{kv1.PolicyName: o}}
	}
	c := policy(pluginPolicy()).Catalog()
	allowed := policy(pluginPolicy("RestartDaemon")).Catalog()
	tests := []struct {
		name string
		got  Available
		want Available
	}{
		{"a probe that the plugin offers", find(t, c, KindProbe, "ceph", "Health").Available, AvailableYes},
		{"a probe that its version lacks", find(t, c, KindProbe, "ceph", "Pools").Available, AvailableNotOffered},
		{"an action that the Policy does not list", find(t, c, KindAction, "ceph", "RestartDaemon").Available, AvailableNotAllowed},
		{"an action that it lists", find(t, allowed, KindAction, "ceph", "RestartDaemon").Available, AvailableYes},
		{"a plugin that does not run", find(t, c, KindProbe, "cilium", "AgentHealth").Available, AvailableNoPlugin},
		{"a plugin of the user", find(t, c, KindProbe, "mine", "Look").Available, AvailableYes},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, tt.got, tt.want)
		}
	}
	fix := find(t, c, KindAction, "mine", "Fix")
	if fix.Known || fix.Risk != "high" || !slices.Equal(fix.RunsIn, []catalog.Runner{catalog.Agent}) {
		t.Errorf("the action of the user's plugin: %+v", fix)
	}
	if e := find(t, c, KindAction, "ceph", "RestartDaemon"); !slices.Equal(e.RunsIn, []catalog.Runner{catalog.Controller}) {
		t.Errorf("RestartDaemon runs in %v", e.RunsIn)
	}
}
