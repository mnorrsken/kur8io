/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package pluginclient

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/pkg/plugin/plugintest"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

const (
	demo        = "demo"
	probeHealth = "Health"
	nodeN1      = "n1"
	demoVersion = "0.1.0"
)

func demoPlugin() *sdk.Plugin {
	return &sdk.Plugin{Name: demo, Version: demoVersion,
		Probes: []sdk.Probe{{Name: probeHealth, Run: func(_ context.Context, req sdk.ProbeRequest) (sdk.Result, error) {
			// A value named ok cannot hide the probe's own ok.
			return sdk.Result{OK: false, Error: "down, token=abc123", Values: map[string]any{"node": req.Node, "ok": true}}, nil
		}}},
		Actions: []sdk.Action{
			{Name: "Fix", Risk: sdk.RiskLow, DryRun: true, Run: func(_ context.Context, req sdk.ActRequest) (string, error) {
				return "fixed " + req.Target.Name + " " + req.Remediation + "/" + req.Step, nil
			}},
			{Name: "Wipe", Run: func(context.Context, sdk.ActRequest) (string, error) { return "wiped", nil }},
		},
	}
}

func policy(actions ...kur8iov1alpha1.PluginCall) *kur8iov1alpha1.KuratioPolicy {
	return &kur8iov1alpha1.KuratioPolicy{Spec: kur8iov1alpha1.PolicySpec{
		Plugins: []kur8iov1alpha1.PluginPolicy{{Name: demo, Actions: actions}}}}
}

func TestProbe(t *testing.T) {
	ctx := context.Background()
	dir, _ := plugintest.Serve(t, demoPlugin())
	r := &Registry{Dir: dir, NodeName: nodeN1}
	defer r.Close()
	src := &kur8iov1alpha1.PluginSource{Plugin: demo, Probe: probeHealth}

	if _, err := r.Probe(ctx, nil, src); err == nil || !strings.Contains(err.Error(), "not in the Policy") {
		t.Fatalf("no Policy: %v", err)
	}
	res, err := r.Probe(ctx, policy(), src)
	if err != nil {
		t.Fatal(err)
	}
	if res["ok"] != false || res["node"] != nodeN1 || strings.Contains(res["error"].(string), "abc123") {
		t.Fatalf("result: %v", res)
	}
	if _, ok := res["latencyMs"].(int64); !ok {
		t.Fatalf("latencyMs: %v", res)
	}
	if _, err := r.Probe(ctx, policy(), &kur8iov1alpha1.PluginSource{Plugin: demo, Probe: "Other"}); err == nil {
		t.Fatal("a probe the plugin does not offer ran")
	}
	other := &Registry{Dir: t.TempDir(), NodeName: nodeN1}
	if _, err := other.Probe(ctx, policy(), src); err == nil || !strings.Contains(err.Error(), "does not run on node n1") {
		t.Fatalf("no socket: %v", err)
	}
}

// serve serves p in dir and returns a function that stops it, as a DaemonSet
// update does.
func serve(t *testing.T, p *sdk.Plugin, dir string) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sdk.Serve(ctx, p, dir) }()
	path := sdk.SocketPath(dir, p.Name)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if c, err := net.Dial("unix", path); err == nil {
			_ = c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the plugin does not listen on %s", path)
		}
	}
	return sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serving %s: %v", p.Name, err)
		}
	})
}

func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "kp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestRestartWithNewVersion(t *testing.T) {
	ctx := context.Background()
	dir := shortDir(t)
	r := &Registry{Dir: dir, NodeName: nodeN1}
	defer r.Close()
	stop := serve(t, demoPlugin(), dir)
	if got := r.Scan(ctx, policy()); len(got) != 1 || got[0].Version != demoVersion {
		t.Fatalf("first version: %+v", got)
	}

	// Nothing calls the plugin while it restarts.
	stop()
	next := demoPlugin()
	next.Version = "0.2.0"
	next.Probes = append(next.Probes, sdk.Probe{Name: "New",
		Run: func(context.Context, sdk.ProbeRequest) (sdk.Result, error) { return sdk.Result{OK: true}, nil }})
	stop = serve(t, next, dir)
	defer stop()
	if got := r.Scan(ctx, policy()); len(got) != 1 || got[0].Error != "" || got[0].Version != "0.2.0" || len(got[0].Probes) != 2 {
		t.Fatalf("after the restart: %+v", got)
	}
	if _, err := r.Probe(ctx, policy(), &kur8iov1alpha1.PluginSource{Plugin: demo, Probe: "New"}); err != nil {
		t.Fatalf("the new version's probe: %v", err)
	}
}

func TestStarting(t *testing.T) {
	ctx := context.Background()
	dir := shortDir(t)
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	r := &Registry{Dir: dir, NodeName: nodeN1, Now: func() time.Time { return now }}
	defer r.Close()
	src := &kur8iov1alpha1.PluginSource{Plugin: demo, Probe: probeHealth}
	probe := func(when string, starting bool) {
		t.Helper()
		_, err := r.Probe(ctx, policy(), src)
		if err == nil || errors.Is(err, ErrStarting) != starting {
			t.Fatalf("%s: %v, want starting %t", when, err, starting)
		}
	}
	probe("no socket yet", true)
	now = now.Add(startGrace - time.Second)
	probe("just before the end of the grace", true)
	now = now.Add(time.Second)
	probe("after the grace", false)

	stop := serve(t, demoPlugin(), dir)
	if _, err := r.Probe(ctx, policy(), src); err != nil {
		t.Fatalf("running: %v", err)
	}
	// What is not about reaching the plugin is no start.
	if _, err := r.Probe(ctx, policy(), &kur8iov1alpha1.PluginSource{Plugin: demo, Probe: "Other"}); err == nil ||
		errors.Is(err, ErrStarting) {
		t.Fatalf("a probe it does not have: %v", err)
	}
	stop()
	probe("gone again, a new grace", true)

	// A socket nobody listens on, as a killed plugin leaves it.
	l, err := net.Listen("unix", sdk.SocketPath(dir, demo))
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	probe("a dead socket", true)
	now = now.Add(startGrace)
	probe("a dead socket for a minute", false)

	// The connection has failed just now; the restart must not wait for it.
	defer serve(t, demoPlugin(), dir)()
	if _, err := r.Probe(ctx, policy(), src); err != nil {
		t.Fatalf("running again: %v", err)
	}
}

func TestAct(t *testing.T) {
	ctx := context.Background()
	dir, _ := plugintest.Serve(t, demoPlugin())
	r := &Registry{Dir: dir, NodeName: nodeN1}
	defer r.Close()
	target := kur8iov1alpha1.Target{Kind: "Node", Name: nodeN1}
	fix := &kur8iov1alpha1.PluginAction{Plugin: demo, Action: "Fix"}

	if _, err := r.Act(ctx, policy(), fix, target, "r", "s", false); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("unlisted action: %v", err)
	}
	msg, err := r.Act(ctx, policy("Fix"), fix, target, "r", "s", false)
	if err != nil || msg != "fixed n1 r/s" {
		t.Fatalf("act: %q %v", msg, err)
	}
	wipe := &kur8iov1alpha1.PluginAction{Plugin: demo, Action: "Wipe"}
	if _, err := r.Act(ctx, policy("Wipe"), wipe, target, "r", "s", false); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("an action without dry run ran: %v", err)
	}
}

func TestScan(t *testing.T) {
	ctx := context.Background()
	dir, _ := plugintest.Serve(t, demoPlugin())
	r := &Registry{Dir: dir, NodeName: nodeN1}
	defer r.Close()

	got := r.Scan(ctx, nil)
	if len(got) != 1 || got[0].Name != demo || !strings.Contains(got[0].Error, "not in the Policy") {
		t.Fatalf("unlisted: %+v", got)
	}
	got = r.Scan(ctx, policy())
	if len(got) != 1 || got[0].Error != "" || got[0].Version != demoVersion || got[0].APIVersion != sdk.APIVersion ||
		len(got[0].Probes) != 1 || len(got[0].Actions) != 2 {
		t.Fatalf("listed: %+v", got)
	}
	if a := got[0].Actions; a[0].Risk != kur8iov1alpha1.RiskLow || !a[0].DryRun || a[1].Risk != kur8iov1alpha1.RiskHigh || a[1].DryRun {
		t.Fatalf("actions: %+v", a)
	}
}

func TestClusterScope(t *testing.T) {
	ctx := context.Background()
	dir, _ := plugintest.Serve(t, demoPlugin())
	r := &Registry{Dir: dir, NodeName: "cp1", Scope: kur8iov1alpha1.PluginScopeCluster}
	defer r.Close()

	if got := r.Scan(ctx, policy()); len(got) != 1 || got[0].Scope != kur8iov1alpha1.PluginScopeCluster || got[0].Node != "cp1" {
		t.Fatalf("scan: %+v", got)
	}
	src := &kur8iov1alpha1.PluginSource{Plugin: demo, Probe: kur8iov1alpha1.PluginCall(demoPlugin().Probes[0].Name)}
	res, err := r.Probe(ctx, policy(), src)
	if err != nil {
		t.Fatal(err)
	}
	if res["node"] != "" {
		t.Fatalf("a cluster call named node %v", res["node"])
	}
	node := &Registry{Dir: dir, NodeName: nodeN1}
	defer node.Close()
	if got := node.Scan(ctx, policy()); len(got) != 1 || got[0].Scope != kur8iov1alpha1.PluginScopeNode {
		t.Fatalf("node scan: %+v", got)
	}
}
