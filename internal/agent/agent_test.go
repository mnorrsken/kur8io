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
*/package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent/distro"
	"github.com/mnorrsken/kur8io/internal/agent/journal"
	"github.com/mnorrsken/kur8io/internal/agent/nodeops"
	"github.com/mnorrsken/kur8io/internal/agent/probe"
	"github.com/mnorrsken/kur8io/internal/agent/store"
	"github.com/mnorrsken/kur8io/internal/agent/systemd"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/metrics"
	"github.com/mnorrsken/kur8io/internal/pluginclient"
	"github.com/mnorrsken/kur8io/pkg/plugin/plugintest"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

const (
	nodeName    = "worker-1"
	checkName   = "kubelet-healthz"
	unitName    = "k3s-agent.service"
	nodeDomain  = "node"
	kubeletUnit = "kubelet.service"
	stepName    = "restart"
	remUID      = "uid-1"
	roleLabel   = "role"
	restarted   = "restarted k3s-agent.service"
)

var t0 = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func newClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := kur8iov1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).
		WithStatusSubresource(&kur8iov1alpha1.KuratioIncident{}, &kur8iov1alpha1.KuratioRemediation{}, &kur8iov1alpha1.KuratioNodeCheckReport{}).
		WithObjects(objs...).Build()
}

func openJournal(t *testing.T) (*journal.Journal, string) {
	t.Helper()
	dir := t.TempDir()
	j, err := journal.Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	return j, dir
}

func healthCheck(selector *metav1.LabelSelector) kur8iov1alpha1.KuratioCheck {
	return kur8iov1alpha1.KuratioCheck{
		Name: checkName,
		Spec: kur8iov1alpha1.CheckSpec{
			Domain: nodeDomain,
			Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceNode,
				Node: &kur8iov1alpha1.NodeSource{Probe: kur8iov1alpha1.ProbeKubeletHealthz, NodeSelector: selector}},
			FaultWhen: "!result.ok",
			Evidence:  []kur8iov1alpha1.EvidenceRule{{Name: "error", Expression: "result.error"}},
		},
	}
}

func pluginCheck(plugin kur8iov1alpha1.PluginName) kur8iov1alpha1.KuratioCheck {
	return kur8iov1alpha1.KuratioCheck{Name: "plugin-" + string(plugin), Spec: kur8iov1alpha1.CheckSpec{Domain: nodeDomain,
		Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourcePlugin,
			Plugin: &kur8iov1alpha1.PluginSource{Plugin: plugin, Probe: "AgentHealth"}},
		FaultWhen: "!result.ok"}}
}

func TestApplies(t *testing.T) {
	node := &corev1.Node{Name: nodeName, Labels: map[string]string{roleLabel: "worker"}}
	match := &metav1.LabelSelector{MatchLabels: map[string]string{roleLabel: "worker"}}
	miss := &metav1.LabelSelector{MatchLabels: map[string]string{roleLabel: "control-plane"}}
	invalid := healthCheck(nil)
	invalid.Status.Conditions = []metav1.Condition{{Type: kur8iov1alpha1.ConditionReady, Status: metav1.ConditionFalse}}
	tests := []struct {
		name  string
		check kur8iov1alpha1.KuratioCheck
		node  *corev1.Node
		want  bool
	}{
		{"no selector", healthCheck(nil), node, true},
		{"no selector, no node yet", healthCheck(nil), nil, true},
		{"selector matches", healthCheck(match), node, true},
		{"selector does not match", healthCheck(miss), node, false},
		{"selector but no node yet", healthCheck(match), nil, false},
		{"marked invalid by the controller", invalid, node, false},
		{"plugin listed in the Policy", pluginCheck("cilium"), node, true},
		{"plugin the Policy does not list", pluginCheck("flannel"), node, false},
	}
	pol := &kur8iov1alpha1.KuratioPolicy{Name: kur8iov1alpha1.PolicyName,
		Spec: kur8iov1alpha1.PolicySpec{Plugins: []kur8iov1alpha1.PluginPolicy{{Name: "cilium"}}}}
	for _, tt := range tests {
		if got := applies(&tt.check, tt.node, pol); got != tt.want {
			t.Errorf("%s: applies = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestRunCheck(t *testing.T) {
	ctx := context.Background()
	healthy := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !healthy {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	eng, err := engine.New()
	if err != nil {
		t.Fatal(err)
	}
	j, dir := openJournal(t)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clk := clocktesting.NewFakePassiveClock(t0)
	r := &Runner{NodeName: nodeName, Store: st, Engine: eng, Journal: j, Clock: clk,
		Env: &probe.Env{KubeletHealthzURL: srv.URL}}
	chk := healthCheck(nil)

	// without the API, the fault goes to the journal only
	r.RunCheck(ctx, &chk, nil)
	r.RunCheck(ctx, &chk, nil)
	if got := readKinds(t, dir); strings.Join(got, ",") != "fault,evidence,sync-failed" {
		t.Fatalf("journal = %v", got)
	}

	// with the API, the incident is written, and says since when
	clk.SetTime(t0.Add(3 * time.Minute))
	c := newClient(t)
	r.SetClient(c)
	r.RunCheck(ctx, &chk, nil)
	var list kur8iov1alpha1.KuratioIncidentList
	if err := c.List(ctx, &list); err != nil || len(list.Items) != 1 {
		t.Fatalf("incidents = %v, %v", list.Items, err)
	}
	inc := list.Items[0]
	if inc.Labels[incident.LabelNode] != nodeName || inc.Spec.NodeName != nodeName ||
		inc.Spec.Target != (kur8iov1alpha1.Target{Kind: kindNode, Name: nodeName}) {
		t.Fatalf("incident = %+v", inc)
	}
	if !inc.Status.FaultPresent || !strings.Contains(inc.Status.Evidence[0].Value, "status 503") {
		t.Fatalf("status = %+v", inc.Status)
	}
	if st := inc.Status; !st.FaultSince.Time.Equal(t0.Add(3*time.Minute)) || !st.FaultStartTime.Time.Equal(t0) {
		t.Fatalf("faultSince %v, faultStartTime %v", st.FaultSince, st.FaultStartTime)
	}

	// the fault clears
	healthy = true
	clk.SetTime(t0.Add(4 * time.Minute))
	r.RunCheck(ctx, &chk, nil)
	if err := c.Get(ctx, client.ObjectKeyFromObject(&inc), &inc); err != nil {
		t.Fatal(err)
	}
	if inc.Status.FaultPresent {
		t.Fatal("the incident still has the fault")
	}
	if got := readKinds(t, dir); strings.Join(got, ",") != "fault,evidence,sync-failed,synced,clear" {
		t.Fatalf("journal = %v", got)
	}

	// an expression error is journaled once and writes nothing
	bad := healthCheck(nil)
	bad.Name = "bad"
	bad.Spec.FaultWhen = "result.nope"
	r.RunCheck(ctx, &bad, nil)
	r.RunCheck(ctx, &bad, nil)
	if got := readKinds(t, dir); strings.Join(got, ",") != "fault,evidence,sync-failed,synced,clear,probe-error" {
		t.Fatalf("journal = %v", got)
	}

	// a probe from a newer release is an error, not a fault: no incident
	newer := healthCheck(nil)
	newer.Name = "newer"
	newer.Spec.Source.Node.Probe = "FromTheFuture"
	r.RunCheck(ctx, &newer, nil)
	r.RunCheck(ctx, &newer, nil)
	if got := readKinds(t, dir); strings.Join(got, ",") != "fault,evidence,sync-failed,synced,clear,probe-error,probe-error" {
		t.Fatalf("journal = %v", got)
	}
	if err := c.List(ctx, &list); err != nil || len(list.Items) != 1 {
		t.Fatalf("incidents = %v, %v", list.Items, err)
	}

	// the runs and syncs are counted
	for _, m := range []struct {
		c    prometheus.Collector
		want float64
	}{
		{metrics.AgentCheckRuns.WithLabelValues(chk.Name, "Fault"), 3},
		{metrics.AgentCheckRuns.WithLabelValues(chk.Name, "Pass"), 1},
		{metrics.AgentCheckRuns.WithLabelValues(bad.Name, "Error"), 2},
		{metrics.AgentCheckRuns.WithLabelValues(newer.Name, "Error"), 2},
		{metrics.AgentSyncs.WithLabelValues("failed"), 2},
		{metrics.AgentSyncs.WithLabelValues("ok"), 2},
	} {
		if got := testutil.ToFloat64(m.c); got != m.want {
			t.Errorf("%v = %v, want %v", m.c, got, m.want)
		}
	}
}

func TestTrackSince(t *testing.T) {
	clk := clocktesting.NewFakePassiveClock(t0)
	r := &Runner{Clock: clk}
	a, b := kur8iov1alpha1.Target{Kind: "Pod", Name: "a"}, kur8iov1alpha1.Target{Kind: "Pod", Name: "b"}
	minutes := 0
	run := func(obs ...incident.Observation) []incident.Observation {
		clk.SetTime(t0.Add(time.Duration(minutes) * time.Minute))
		minutes++
		r.trackSince("c", obs)
		return obs
	}
	run(incident.Observation{Target: a, Fault: true}, incident.Observation{Target: b, Fault: true})
	// No answer about a is no end of its fault; b's is over.
	run(incident.Observation{Target: a, Err: errors.New("no answer")}, incident.Observation{Target: b})
	obs := run(incident.Observation{Target: a, Fault: true}, incident.Observation{Target: b, Fault: true})
	if !obs[0].Since.Equal(t0) || !obs[1].Since.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("since %s and %s", obs[0].Since, obs[1].Since)
	}
	// A target that is not named any more, such as a pod that left.
	run(incident.Observation{Target: b, Fault: true})
	if obs = run(incident.Observation{Target: a, Fault: true}); !obs[0].Since.Equal(t0.Add(4 * time.Minute)) {
		t.Fatalf("since %s after it was gone", obs[0].Since)
	}
}

func TestTickRunsDueChecksOnce(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	eng, _ := engine.New()
	st, _ := store.Open(t.TempDir())
	chk := healthCheck(nil)
	chk.Spec.Interval = metav1.Duration{Duration: time.Minute}
	if err := st.SetChecks([]kur8iov1alpha1.KuratioCheck{chk}); err != nil {
		t.Fatal(err)
	}
	clk := clocktesting.NewFakePassiveClock(t0)
	r := &Runner{NodeName: nodeName, Store: st, Engine: eng, Clock: clk, Env: &probe.Env{KubeletHealthzURL: srv.URL}}
	count := func() int {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			r.mu.Lock()
			busy := len(r.running)
			r.mu.Unlock()
			if busy == 0 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		return hits
	}

	ctx := context.Background()
	r.tick(ctx)
	if n := count(); n != 1 {
		t.Fatalf("first tick ran %d probes", n)
	}
	clk.SetTime(t0.Add(30 * time.Second))
	r.tick(ctx)
	if n := count(); n != 1 {
		t.Fatalf("a tick before the interval ran a probe (%d)", n)
	}
	clk.SetTime(t0.Add(time.Minute))
	r.tick(ctx)
	if n := count(); n != 2 {
		t.Fatalf("a tick after the interval ran %d probes in all", n)
	}
	if !r.Heartbeat().Equal(t0.Add(time.Minute)) {
		t.Fatal("heartbeat not updated")
	}
}

type fakeUnits struct {
	state    systemd.State
	err      error
	restarts []string
	reboots  int
}

func (f *fakeUnits) State(context.Context, string) (systemd.State, error) { return f.state, f.err }
func (f *fakeUnits) Restart(_ context.Context, unit string) error {
	f.restarts = append(f.restarts, unit)
	return f.err
}
func (f *fakeUnits) Reboot(context.Context) error {
	f.reboots++
	return f.err
}

func TestExecutor(t *testing.T) {
	k3s, _ := distro.Get(distro.K3s)
	loaded := loadedUnit
	tests := []struct {
		name     string
		unit     string
		dryRun   bool
		node     string
		units    *fakeUnits
		journal  []journal.Entry
		phase    kur8iov1alpha1.StepPhase
		message  string
		restarts int
	}{
		{name: "restarts the unit", unit: unitName, units: &fakeUnits{state: loaded},
			phase: kur8iov1alpha1.StepSucceeded, message: restarted, restarts: 1},
		{name: "dry run restarts nothing", unit: unitName, dryRun: true, units: &fakeUnits{state: loaded},
			phase: kur8iov1alpha1.StepSucceeded, message: "dry run: would restart k3s-agent.service, now active (running)"},
		{name: "refuses a unit not on the allowlist", unit: kubeletUnit, units: &fakeUnits{state: loaded},
			phase: kur8iov1alpha1.StepFailed, message: "may not be restarted on k3s"},
		{name: "fails on a unit the node does not have", unit: unitName,
			units: &fakeUnits{state: systemd.State{LoadState: "not-found"}},
			phase: kur8iov1alpha1.StepFailed, message: "is not-found on this node"},
		{name: "never repeats an action started before a crash", unit: unitName, units: &fakeUnits{state: loaded},
			journal: []journal.Entry{{Kind: journal.KindActionStart, RemediationUID: remUID, Step: stepName}},
			phase:   kur8iov1alpha1.StepFailed, message: "the agent stopped during this action"},
		{name: "a reboot that never wrote its end took the node down", unit: unitName, units: &fakeUnits{state: loaded},
			journal: []journal.Entry{{Kind: journal.KindActionStart, RemediationUID: remUID, Step: stepName,
				Action: string(kur8iov1alpha1.ActionRebootNode)}},
			phase: kur8iov1alpha1.StepSucceeded, message: "the node went down for the reboot"},
		{name: "reports a finished action whose status was lost", unit: unitName, units: &fakeUnits{state: loaded},
			journal: []journal.Entry{{Kind: journal.KindActionStart, RemediationUID: remUID, Step: stepName},
				{Kind: journal.KindActionEnd, RemediationUID: remUID, Step: stepName, Message: restarted}},
			phase: kur8iov1alpha1.StepSucceeded, message: restarted},
		{name: "ignores another node's remediation", unit: unitName, node: "worker-2", units: &fakeUnits{state: loaded},
			phase: kur8iov1alpha1.StepRunning},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			rb := &kur8iov1alpha1.KuratioRunbook{
				Name: "restart-k3s", Generation: 1,
				Spec: kur8iov1alpha1.RunbookSpec{Steps: []kur8iov1alpha1.Step{{Name: stepName,
					Action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartSystemdUnit,
						RestartSystemdUnit: &kur8iov1alpha1.RestartSystemdUnitAction{Unit: tt.unit}}}}},
			}
			node := nodeName
			if tt.node != "" {
				node = tt.node
			}
			start := metav1.NewTime(t0)
			rem := &kur8iov1alpha1.KuratioRemediation{
				Name: "rem", UID: remUID,
				Spec: kur8iov1alpha1.RemediationSpec{RunbookRef: rb.Name, RunbookGeneration: 1, NodeName: node,
					DryRun: tt.dryRun},
				Status: kur8iov1alpha1.RemediationStatus{Phase: kur8iov1alpha1.RemediationRunning,
					Steps: []kur8iov1alpha1.StepStatus{{Name: stepName, Phase: kur8iov1alpha1.StepRunning, StartTime: &start}}},
			}
			c := newClient(t, rb, rem)
			j, _ := openJournal(t)
			for _, e := range tt.journal {
				if err := j.Append(e); err != nil {
					t.Fatal(err)
				}
			}
			x := &Executor{Client: c, NodeName: nodeName, Ops: &nodeops.Ops{Distro: k3s, Units: tt.units}, Journal: j,
				Clock: clocktesting.NewFakePassiveClock(t0.Add(time.Second))}
			req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rem)}
			if _, err := x.Reconcile(ctx, req); err != nil {
				t.Fatal(err)
			}
			if err := c.Get(ctx, req.NamespacedName, rem); err != nil {
				t.Fatal(err)
			}
			s := rem.Status.Steps[0]
			if s.Phase != tt.phase || !strings.Contains(s.Message, tt.message) {
				t.Fatalf("step = %s %q, want %s %q", s.Phase, s.Message, tt.phase, tt.message)
			}
			if len(tt.units.restarts) != tt.restarts {
				t.Fatalf("%d restarts, want %d", len(tt.units.restarts), tt.restarts)
			}

			// A second reconcile changes nothing and restarts nothing.
			if _, err := x.Reconcile(ctx, req); err != nil {
				t.Fatal(err)
			}
			if len(tt.units.restarts) != tt.restarts {
				t.Fatal("a second reconcile restarted again")
			}
			if tt.restarts > 0 {
				acts, _ := j.Actions()
				if a := acts[journal.ActionKey(remUID, stepName)]; !a.Started || !a.Ended {
					t.Fatalf("journal action = %+v", a)
				}
			}
		})
	}
}

func TestExecutorRestartError(t *testing.T) {
	k3s, _ := distro.Get(distro.K3s)
	units := &fakeUnits{state: loadedUnit}
	j, _ := openJournal(t)
	x := &Executor{NodeName: nodeName, Ops: &nodeops.Ops{Distro: k3s, Units: units}, Journal: j,
		Clock: clocktesting.NewFakePassiveClock(t0)}
	start := metav1.NewTime(t0)
	rem := &kur8iov1alpha1.KuratioRemediation{UID: "u"}
	s := &kur8iov1alpha1.StepStatus{Name: stepName, Phase: kur8iov1alpha1.StepRunning, StartTime: &start}
	spec := &kur8iov1alpha1.Step{Action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartSystemdUnit,
		RestartSystemdUnit: &kur8iov1alpha1.RestartSystemdUnitAction{Unit: unitName}}}
	x.Ops.Units = &failingUnits{fakeUnits: units}
	if err := x.runStep(context.Background(), rem, s, spec); err != nil {
		t.Fatal(err)
	}
	if s.Phase != kur8iov1alpha1.StepFailed || !strings.Contains(s.Message, "job failed") {
		t.Fatalf("step = %+v", s)
	}
	acts, _ := j.Actions()
	if a := acts[journal.ActionKey("u", stepName)]; a.Error == "" {
		t.Fatalf("journal did not record the error: %+v", a)
	}
}

type failingUnits struct{ *fakeUnits }

func (f *failingUnits) Restart(context.Context, string) error { return errors.New("job failed") }

func readKinds(t *testing.T, dir string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, journal.FileName))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		var e journal.Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e.Kind)
	}
	return out
}

func TestAPIEndpoints(t *testing.T) {
	https, other := "https", "metrics"
	port, otherPort := int32(6443), int32(9000)
	notReady := false
	eps := []discoveryv1.EndpointSlice{
		{
			Ports: []discoveryv1.EndpointPort{{Name: &other, Port: &otherPort}, {Name: &https, Port: &port}},
			Endpoints: []discoveryv1.Endpoint{
				{Addresses: []string{"10.0.0.1"}},
				{Addresses: []string{"10.0.0.2"}, Conditions: discoveryv1.EndpointConditions{Ready: &notReady}},
				{Addresses: []string{"fd00::3"}},
			},
		},
		{Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"10.0.0.9"}}}}, // no port
	}
	got := APIEndpoints(eps)
	if want := []string{"10.0.0.1:6443", "[fd00::3]:6443"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("endpoints = %v, want %v", got, want)
	}
}

func TestOffline(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	eng, err := engine.New()
	if err != nil {
		t.Fatal(err)
	}
	kubeadm, _ := distro.Get(distro.Kubeadm)
	tests := []struct {
		name     string
		change   func(rb *kur8iov1alpha1.KuratioRunbook, p *kur8iov1alpha1.KuratioPolicy, n *corev1.Node)
		restarts int
		noted    string
	}{
		{name: "runs the offline runbook", restarts: 1, noted: "ran runbook restart-kubelet without the API"},
		{name: "not a runbook marked offline", change: func(rb *kur8iov1alpha1.KuratioRunbook, _ *kur8iov1alpha1.KuratioPolicy, _ *corev1.Node) {
			rb.Spec.Offline = false
		}, noted: "no offline runbook matches"},
		{name: "domain in suggest", change: func(_ *kur8iov1alpha1.KuratioRunbook, p *kur8iov1alpha1.KuratioPolicy, _ *corev1.Node) {
			p.Spec.Domains[0].Mode = kur8iov1alpha1.ModeSuggest
		}, noted: "held: AwaitingApproval"},
		{name: "domain still soaking", change: func(_ *kur8iov1alpha1.KuratioRunbook, p *kur8iov1alpha1.KuratioPolicy, _ *corev1.Node) {
			p.Spec.SoakPeriod = nil
		}, noted: "held: AwaitingApproval"},
		{name: "control-plane node: acts on its own node", change: func(_ *kur8iov1alpha1.KuratioRunbook, _ *kur8iov1alpha1.KuratioPolicy,
			n *corev1.Node) {
			n.Labels = map[string]string{"node-role.kubernetes.io/control-plane": ""}
		}, restarts: 1, noted: "ran runbook restart-kubelet without the API"},
		{name: "only a last resort matches", change: func(rb *kur8iov1alpha1.KuratioRunbook, _ *kur8iov1alpha1.KuratioPolicy, _ *corev1.Node) {
			rb.Spec.LastResort = true
		}, noted: "only a last-resort runbook matches"},
		{name: "paused node", change: func(_ *kur8iov1alpha1.KuratioRunbook, _ *kur8iov1alpha1.KuratioPolicy, n *corev1.Node) {
			n.Annotations = map[string]string{"kur8io.nlforge.se/pause": "true"}
		}, noted: "held: Paused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			j, dir := openJournal(t)
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			rb, pol, node := offlineRunbook(), enforcePolicy(), &corev1.Node{Name: nodeName}
			if tt.change != nil {
				tt.change(&rb, pol, node)
			}
			if err := errors.Join(st.SetRunbooks([]kur8iov1alpha1.KuratioRunbook{rb}), st.SetPolicy(pol), st.SetNode(node)); err != nil {
				t.Fatal(err)
			}
			units := &fakeUnits{state: loadedUnit}
			clk := clocktesting.NewFakePassiveClock(t0)
			r := &Runner{NodeName: nodeName, Store: st, Engine: eng, Journal: j, Clock: clk,
				Env: &probe.Env{KubeletHealthzURL: srv.URL, Distro: kubeadm, Units: units},
				Ops: &nodeops.Ops{Distro: kubeadm, Units: units}}
			chk := healthCheck(nil)
			r.SetClient(nil)

			r.RunCheck(ctx, &chk, nil)
			if len(units.restarts) != 0 {
				t.Fatal("acted before the API was gone for 5 minutes")
			}
			clk.SetTime(t0.Add(OfflineAfter))
			r.RunCheck(ctx, &chk, nil)
			if len(units.restarts) != tt.restarts {
				t.Fatalf("restarts = %v, want %d", units.restarts, tt.restarts)
			}
			if got := journalMessages(t, dir); !strings.Contains(got, tt.noted) {
				t.Fatalf("offline journal = %q, want %q", got, tt.noted)
			}
			if tt.restarts == 0 {
				return
			}

			// The cooldown holds a second run.
			clk.SetTime(t0.Add(OfflineAfter + time.Minute))
			r.RunCheck(ctx, &chk, nil)
			if len(units.restarts) != 1 {
				t.Fatalf("restarts = %v after the first run", units.restarts)
			}
			if got := journalMessages(t, dir); !strings.Contains(got, "Cooldown") {
				t.Fatalf("offline journal = %q", got)
			}

			// The action is reported once the API is back.
			c := newClient(t)
			r.SetClient(c)
			r.RunCheck(ctx, &chk, nil)
			var evs eventsv1.EventList
			if err := c.List(ctx, &evs); err != nil || len(evs.Items) != 1 {
				t.Fatalf("events = %+v, %v", evs.Items, err)
			}
			if ev := evs.Items[0]; ev.Reason != "OfflineRemediation" || ev.Regarding.Name != nodeName ||
				!strings.Contains(ev.Note, "restarted "+kubeletUnit) {
				t.Fatalf("event = %+v", ev)
			}
		})
	}
}

// TestEvidenceWithoutAPI: a fault that no incident can be written for leaves
// its evidence in the journal, once, and only after the check's for.
func TestEvidenceWithoutAPI(t *testing.T) {
	ctx := context.Background()
	healthy := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !healthy {
			http.Error(w, "password=hunter2", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	eng, err := engine.New()
	if err != nil {
		t.Fatal(err)
	}
	j, dir := openJournal(t)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clk := clocktesting.NewFakePassiveClock(t0)
	r := &Runner{NodeName: nodeName, Store: st, Engine: eng, Journal: j, Clock: clk,
		Env: &probe.Env{KubeletHealthzURL: srv.URL}}
	chk := healthCheck(nil)
	chk.Spec.For = metav1.Duration{Duration: time.Minute}
	chk.Spec.Evidence = append(chk.Spec.Evidence, kur8iov1alpha1.EvidenceRule{Name: "body", Expression: "result.body"},
		kur8iov1alpha1.EvidenceRule{Name: "empty", Expression: "''"})
	at := func(d time.Duration, want string) {
		t.Helper()
		clk.SetTime(t0.Add(d))
		r.RunCheck(ctx, &chk, nil)
		if got := strings.Join(readKinds(t, dir), ","); got != want {
			t.Fatalf("after %s: journal = %s, want %s", d, got, want)
		}
	}
	at(0, "fault,sync-failed")
	at(59*time.Second, "fault,sync-failed")
	at(time.Minute, "fault,sync-failed,evidence")
	at(2*time.Minute, "fault,sync-failed,evidence")
	healthy = true
	at(3*time.Minute, "fault,sync-failed,evidence,clear")
	healthy = false
	at(210*time.Second, "fault,sync-failed,evidence,clear,fault")
	at(270*time.Second, "fault,sync-failed,evidence,clear,fault,evidence")
	data, err := os.ReadFile(filepath.Join(dir, journal.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); strings.Contains(got, "hunter2") ||
		!strings.Contains(got, `"message":"error: status 503; body: password=[REDACTED]`) || strings.Contains(got, "empty:") {
		t.Fatalf("journal:\n%s", got)
	}

	// With the API the incident has the evidence.
	r.SetClient(newClient(t))
	healthy = true
	at(6*time.Minute, "fault,sync-failed,evidence,clear,fault,evidence,clear,synced")
	healthy = false
	at(7*time.Minute, "fault,sync-failed,evidence,clear,fault,evidence,clear,synced,fault")
	at(9*time.Minute, "fault,sync-failed,evidence,clear,fault,evidence,clear,synced,fault")
}

// TestOfflineSameAction: two checks see the same fault, and each has its own
// runbook that restarts the kubelet. Without the API it restarts once.
func TestOfflineSameAction(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	eng, err := engine.New()
	if err != nil {
		t.Fatal(err)
	}
	kubeadm, _ := distro.Get(distro.Kubeadm)
	for _, same := range []bool{true, false} {
		t.Run(fmt.Sprintf("same=%v", same), func(t *testing.T) {
			j, dir := openJournal(t)
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			second := offlineRunbook()
			second.Name, second.Spec.Diagnosis = "second", kur8iov1alpha1.Diagnosis{Name: "second", Checks: []string{"second-check"}}
			want := 1
			if !same {
				second.Spec.Steps[0].Action.RestartSystemdUnit = &kur8iov1alpha1.RestartSystemdUnitAction{Unit: "containerd.service"}
				want = 2
			}
			if err := errors.Join(st.SetRunbooks([]kur8iov1alpha1.KuratioRunbook{offlineRunbook(), second}), st.SetPolicy(enforcePolicy()),
				st.SetNode(&corev1.Node{Name: nodeName})); err != nil {
				t.Fatal(err)
			}
			units := &fakeUnits{state: loadedUnit}
			clk := clocktesting.NewFakePassiveClock(t0)
			r := &Runner{NodeName: nodeName, Store: st, Engine: eng, Journal: j, Clock: clk,
				Env: &probe.Env{KubeletHealthzURL: srv.URL, Distro: kubeadm, Units: units},
				Ops: &nodeops.Ops{Distro: kubeadm, Units: units}}
			a, b := healthCheck(nil), healthCheck(nil)
			b.Name = "second-check"
			r.SetClient(nil)
			for _, d := range []time.Duration{0, OfflineAfter, OfflineAfter + time.Minute} {
				clk.SetTime(t0.Add(d))
				r.RunCheck(ctx, &a, nil)
				r.RunCheck(ctx, &b, nil)
			}
			if len(units.restarts) != want {
				t.Fatalf("restarts = %v, want %d", units.restarts, want)
			}
			if got := journalMessages(t, dir); strings.Contains(got, "which does the same as second") != same {
				t.Fatalf("offline journal = %q", got)
			}
		})
	}
}

// journalMessages joins the messages of the offline journal entries.
func journalMessages(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, journal.FileName))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		var e journal.Entry
		if err := json.Unmarshal([]byte(line), &e); err == nil && e.Kind == journal.KindOffline {
			out = append(out, e.Message)
		}
	}
	return strings.Join(out, " | ")
}

// TestOfflineAPIUnanswered: the agent still has its client, but the API
// servers do not answer. A healthy check that makes no API call must not
// count as the API being back.
func TestOfflineAPIUnanswered(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	eng, err := engine.New()
	if err != nil {
		t.Fatal(err)
	}
	kubeadm, _ := distro.Get(distro.Kubeadm)
	j, _ := openJournal(t)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(st.SetRunbooks([]kur8iov1alpha1.KuratioRunbook{offlineRunbook()}), st.SetPolicy(enforcePolicy()),
		st.SetNode(&corev1.Node{Name: nodeName})); err != nil {
		t.Fatal(err)
	}
	unanswered := errors.New("dial tcp 10.0.0.1:6443: i/o timeout")
	cl := interceptor.NewClient(newClient(t).(client.WithWatch), interceptor.Funcs{
		Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
			return unanswered
		},
		SubResourcePatch: func(context.Context, client.Client, string, client.Object, client.Patch,
			...client.SubResourcePatchOption) error {
			return unanswered
		},
	})
	units := &fakeUnits{state: loadedUnit}
	clk := clocktesting.NewFakePassiveClock(t0)
	r := &Runner{NodeName: nodeName, Store: st, Engine: eng, Journal: j, Clock: clk,
		Env: &probe.Env{KubeletHealthzURL: srv.URL, Distro: kubeadm, Units: units},
		Ops: &nodeops.Ops{Distro: kubeadm, Units: units}}
	r.SetClient(cl)
	faulty, healthy := healthCheck(nil), healthCheck(nil)
	healthy.Name, healthy.Spec.FaultWhen = "always-healthy", "false"

	r.RunCheck(ctx, &faulty, nil) // the write fails: the API is gone from now
	clk.SetTime(t0.Add(4 * time.Minute))
	r.RunCheck(ctx, &healthy, nil) // no call, no proof either way
	clk.SetTime(t0.Add(OfflineAfter))
	r.RunCheck(ctx, &faulty, nil)
	if len(units.restarts) != 1 {
		t.Fatalf("restarts = %v, want one after 5 minutes without an answer", units.restarts)
	}
}

// offlineRunbook restarts the kubelet and may run without the API.
func offlineRunbook() kur8iov1alpha1.KuratioRunbook {
	return kur8iov1alpha1.KuratioRunbook{Name: "restart-kubelet", Spec: kur8iov1alpha1.RunbookSpec{
		Domain:    nodeDomain,
		Diagnosis: kur8iov1alpha1.Diagnosis{Name: "kubelet-down", Checks: []string{checkName}},
		Risk:      kur8iov1alpha1.RiskLow,
		Offline:   true,
		Steps: []kur8iov1alpha1.Step{{Name: "restart", Action: kur8iov1alpha1.Action{
			Type:               kur8iov1alpha1.ActionRestartSystemdUnit,
			RestartSystemdUnit: &kur8iov1alpha1.RestartSystemdUnitAction{Unit: kubeletUnit}}}},
		Cooldown: metav1.Duration{Duration: 30 * time.Minute},
	}}
}

var loadedUnit = systemd.State{LoadState: "loaded", ActiveState: "active", SubState: "running"}

// rebootName names the last-resort runbook and its step.
const rebootName = "reboot"

// rebootRunbook is a last resort after offlineRunbook.
func rebootRunbook() kur8iov1alpha1.KuratioRunbook {
	rb := offlineRunbook()
	rb.Name, rb.Spec.Risk, rb.Spec.LastResort = rebootName, kur8iov1alpha1.RiskHigh, true
	rb.Spec.Steps = []kur8iov1alpha1.Step{{Name: rebootName, Action: kur8iov1alpha1.Action{
		Type: kur8iov1alpha1.ActionRebootNode}}}
	rb.Spec.Cooldown = metav1.Duration{Duration: time.Hour}
	return rb
}

// enforcePolicy puts the node domain in enforce, with no soak.
func enforcePolicy() *kur8iov1alpha1.KuratioPolicy {
	return &kur8iov1alpha1.KuratioPolicy{Name: kur8iov1alpha1.PolicyName, Spec: kur8iov1alpha1.PolicySpec{
		Domains:    []kur8iov1alpha1.DomainPolicy{{Name: nodeDomain, Mode: kur8iov1alpha1.ModeEnforce}},
		SoakPeriod: &metav1.Duration{}}}
}

func TestOfflineLastResort(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	eng, err := engine.New()
	if err != nil {
		t.Fatal(err)
	}
	kubeadm, _ := distro.Get(distro.Kubeadm)
	for _, mode := range []kur8iov1alpha1.Mode{kur8iov1alpha1.ModeEnforce, kur8iov1alpha1.ModeSuggest} {
		t.Run(string(mode), func(t *testing.T) {
			j, dir := openJournal(t)
			stateDir := t.TempDir()
			st, err := store.Open(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			// The first choice runs in enforce; suggest is set before the
			// last resort is due.
			pol := enforcePolicy()
			if err := errors.Join(st.SetRunbooks([]kur8iov1alpha1.KuratioRunbook{rebootRunbook(), offlineRunbook()}), st.SetPolicy(pol),
				st.SetNode(&corev1.Node{Name: nodeName})); err != nil {
				t.Fatal(err)
			}
			units := &fakeUnits{state: loadedUnit}
			clk := clocktesting.NewFakePassiveClock(t0)
			r := &Runner{NodeName: nodeName, Store: st, Engine: eng, Journal: j, Clock: clk,
				Env: &probe.Env{KubeletHealthzURL: srv.URL, Distro: kubeadm, Units: units},
				Ops: &nodeops.Ops{HostRoot: t.TempDir(), Distro: kubeadm, Units: units}}
			chk := healthCheck(nil)
			r.SetClient(nil)
			r.RunCheck(ctx, &chk, nil)

			at := func(d time.Duration) {
				clk.SetTime(t0.Add(d))
				r.RunCheck(ctx, &chk, nil)
			}
			at(OfflineAfter)
			if len(units.restarts) != 1 || units.reboots != 0 {
				t.Fatalf("first choice: restarts %v, reboots %d", units.restarts, units.reboots)
			}
			at(OfflineAfter + 30*time.Second)
			if units.reboots != 0 {
				t.Fatal("the last resort ran within the first choice's verification window")
			}
			if got := journalMessages(t, dir); !strings.Contains(got, "the last resort reboot may follow") {
				t.Fatalf("offline journal = %q", got)
			}
			if mode == kur8iov1alpha1.ModeSuggest {
				pol.Spec.Domains[0].Mode = kur8iov1alpha1.ModeSuggest
				if err := st.SetPolicy(pol); err != nil {
					t.Fatal(err)
				}
			}
			// Past the first choice's cooldown, the fault still the same run.
			at(OfflineAfter + 31*time.Minute)
			if mode == kur8iov1alpha1.ModeSuggest {
				if units.reboots != 0 {
					t.Fatal("a last resort ran in suggest without approval")
				}
				return
			}
			if units.reboots != 1 || len(units.restarts) != 1 {
				t.Fatalf("last resort: restarts %v, reboots %d", units.restarts, units.reboots)
			}
			if got := journalMessages(t, dir); !strings.Contains(got,
				"ran the last resort reboot without the API") {
				t.Fatalf("offline journal = %q", got)
			}

			// The node comes back: the reboot's report survives in the
			// snapshot and is posted, as is the first choice's.
			st2, err := store.Open(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			if n := len(st2.Get().OfflineReports); n != 2 {
				t.Fatalf("%d offline reports kept, want 2", n)
			}
			r.Store = st2
			c := newClient(t)
			r.SetClient(c)
			at(OfflineAfter + 32*time.Minute)
			var evs eventsv1.EventList
			if err := c.List(ctx, &evs); err != nil || len(evs.Items) != 2 {
				t.Fatalf("events = %+v, %v", evs.Items, err)
			}
			if n := len(st2.Get().OfflineReports); n != 0 {
				t.Fatalf("%d offline reports left after reporting", n)
			}
		})
	}
}

// TestOfflineReportCutOff: the reboot ended the agent before it finished
// its report. The next agent completes it from the journal and posts it.
func TestOfflineReportCutOff(t *testing.T) {
	ctx := context.Background()
	j, _ := openJournal(t)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const uid = "offline-reboot-1"
	if err := errors.Join(
		st.PutOfflineReport(store.OfflineReport{ID: uid, Time: t0, Check: checkName, Runbook: rebootName,
			Message: "ran the last resort reboot without the API" + startedSuffix}),
		j.Append(journal.Entry{Kind: journal.KindActionStart, RemediationUID: uid, Step: rebootName,
			Action: string(kur8iov1alpha1.ActionRebootNode)}),
	); err != nil {
		t.Fatal(err)
	}
	r := &Runner{NodeName: nodeName, Store: st, Journal: j, Clock: clocktesting.NewFakePassiveClock(t0.Add(time.Minute))}
	c := newClient(t)
	r.reportOffline(ctx, c)
	var evs eventsv1.EventList
	if err := c.List(ctx, &evs); err != nil || len(evs.Items) != 1 {
		t.Fatalf("events = %+v, %v", evs.Items, err)
	}
	if ev := evs.Items[0]; ev.Type != corev1.EventTypeNormal ||
		!strings.Contains(ev.Note, "step reboot: the node went down for the reboot") {
		t.Fatalf("event = %s %q", ev.Type, ev.Note)
	}
	if n := len(st.Get().OfflineReports); n != 0 {
		t.Fatalf("%d reports left", n)
	}
}

// pluginCNI is the test plugin's name.
const pluginCNI = "cni"

// TestRunPluginCheck comes after TestRunCheck, which counts the global sync
// metrics.
func TestRunPluginCheck(t *testing.T) {
	ctx := context.Background()
	healthy := false
	dir, _ := plugintest.Serve(t, &sdk.Plugin{Name: pluginCNI, Version: "v1", Probes: []sdk.Probe{{Name: "Health",
		Run: func(context.Context, sdk.ProbeRequest) (sdk.Result, error) {
			if healthy {
				return sdk.Result{OK: true, Values: map[string]any{"peers": 2}}, nil
			}
			return sdk.Result{OK: false, Error: "agent down", Values: map[string]any{"peers": 2}}, nil
		}}}})
	eng, err := engine.New()
	if err != nil {
		t.Fatal(err)
	}
	j, jdir := openJournal(t)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg := &pluginclient.Registry{Dir: dir, NodeName: nodeName}
	defer reg.Close()
	r := &Runner{NodeName: nodeName, Store: st, Engine: eng, Journal: j, Clock: clocktesting.NewFakePassiveClock(t0),
		Plugins: reg}
	c := newClient(t)
	r.SetClient(c)
	chk := kur8iov1alpha1.KuratioCheck{Name: "plugin-check", Spec: kur8iov1alpha1.CheckSpec{Domain: nodeDomain,
		Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourcePlugin,
			Plugin: &kur8iov1alpha1.PluginSource{Plugin: pluginCNI, Probe: "Health"}},
		Variables: []kur8iov1alpha1.CheckVariable{{Name: "why", Expression: "result.error"}},
		FaultWhen: "variables.why != '' && result.peers > 1",
		Evidence:  []kur8iov1alpha1.EvidenceRule{{Name: "error", Expression: "variables.why"}}}}

	// not listed in the Policy: an error, no incident
	if err := st.SetPolicy(&kur8iov1alpha1.KuratioPolicy{Name: kur8iov1alpha1.PolicyName}); err != nil {
		t.Fatal(err)
	}
	r.RunCheck(ctx, &chk, nil)
	var list kur8iov1alpha1.KuratioIncidentList
	if err := c.List(ctx, &list); err != nil || len(list.Items) != 0 {
		t.Fatalf("incidents = %v, %v", list.Items, err)
	}
	if got := readKinds(t, jdir); strings.Join(got, ",") != "probe-error" {
		t.Fatalf("journal = %v", got)
	}

	// listed: the plugin's fault is an incident on this node
	if err := st.SetPolicy(&kur8iov1alpha1.KuratioPolicy{Name: kur8iov1alpha1.PolicyName, Spec: kur8iov1alpha1.PolicySpec{
		Plugins: []kur8iov1alpha1.PluginPolicy{{Name: pluginCNI}}}}); err != nil {
		t.Fatal(err)
	}
	r.RunCheck(ctx, &chk, nil)
	if err := c.List(ctx, &list); err != nil || len(list.Items) != 1 {
		t.Fatalf("incidents = %v, %v", list.Items, err)
	}
	inc := list.Items[0]
	if inc.Spec.Target != (kur8iov1alpha1.Target{Kind: kindNode, Name: nodeName}) || !inc.Status.FaultPresent ||
		inc.Status.Evidence[0].Value != "agent down" {
		t.Fatalf("incident = %+v", inc)
	}

	healthy = true
	r.RunCheck(ctx, &chk, nil)
	if err := c.Get(ctx, client.ObjectKeyFromObject(&inc), &inc); err != nil || inc.Status.FaultPresent {
		t.Fatalf("the fault did not clear: %+v, %v", inc.Status, err)
	}

	// a plugin that is starting is no error, one that stays away is
	now := t0
	away := &pluginclient.Registry{Dir: t.TempDir(), NodeName: nodeName, Now: func() time.Time { return now }}
	defer away.Close()
	r.Plugins = away
	before := len(readKinds(t, jdir))
	r.RunCheck(ctx, &chk, nil)
	if got := readKinds(t, jdir); len(got) != before {
		t.Fatalf("starting: journal = %v", got)
	}
	now = now.Add(time.Minute)
	r.RunCheck(ctx, &chk, nil)
	if got := readKinds(t, jdir); len(got) != before+1 || got[before] != "probe-error" {
		t.Fatalf("away: journal = %v", got)
	}
}

// TestUnanswered: what the probe AgentChecks says about the runner's checks.
func TestUnanswered(t *testing.T) {
	ctx := context.Background()
	const unit, fUp, fName = "Unit", "up", "name"
	var targets []any
	dir, _ := plugintest.Serve(t, &sdk.Plugin{Name: pluginCNI, Version: "v1", Probes: []sdk.Probe{{Name: "Units",
		Run: func(context.Context, sdk.ProbeRequest) (sdk.Result, error) {
			return sdk.Result{OK: true, Values: map[string]any{"targets": targets}}, nil
		}}}})
	eng, err := engine.New()
	if err != nil {
		t.Fatal(err)
	}
	j, jdir := openJournal(t)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPolicy(&kur8iov1alpha1.KuratioPolicy{Name: kur8iov1alpha1.PolicyName, Spec: kur8iov1alpha1.PolicySpec{
		Plugins: []kur8iov1alpha1.PluginPolicy{{Name: pluginCNI}, {Name: "gone"}}}}); err != nil {
		t.Fatal(err)
	}
	now := t0
	clk := clocktesting.NewFakePassiveClock(now)
	reg := &pluginclient.Registry{Dir: dir, NodeName: nodeName, Now: func() time.Time { return clk.Now() }}
	defer reg.Close()
	r := &Runner{NodeName: nodeName, Store: st, Engine: eng, Journal: j, Clock: clk, Plugins: reg, Env: &probe.Env{}}
	r.Env.Unanswered = r.Unanswered
	c := newClient(t)
	r.SetClient(c)
	units := kur8iov1alpha1.KuratioCheck{Name: "units", Spec: kur8iov1alpha1.CheckSpec{Domain: nodeDomain,
		Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourcePlugin,
			Plugin: &kur8iov1alpha1.PluginSource{Plugin: pluginCNI, Probe: "Units"}},
		FaultWhen: "!result.up"}}
	run := func(chk *kur8iov1alpha1.KuratioCheck, after time.Duration) {
		clk.SetTime(t0.Add(after))
		r.RunCheck(ctx, chk, nil)
	}
	item := func(name, key string, value any) any {
		return map[string]any{"kind": unit, fName: name, key: value}
	}
	// present are the incidents' targets, those without the fault with a -.
	present := func() string {
		t.Helper()
		var list kur8iov1alpha1.KuratioIncidentList
		if err := c.List(ctx, &list); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, i := range list.Items {
			if i.Status.FaultPresent {
				out = append(out, i.Spec.Target.Name)
			} else {
				out = append(out, "-"+i.Spec.Target.Name)
			}
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	unanswered := func() string {
		t.Helper()
		res := probe.Run(ctx, r.Env, &kur8iov1alpha1.NodeSource{Probe: kur8iov1alpha1.ProbeAgentChecks})
		list := res["unanswered"].([]any)
		out := make([]string, 0, len(list))
		for _, x := range list {
			m := x.(map[string]any)
			out = append(out, fmt.Sprintf("%s %d %s", m["check"], m["seconds"], m["message"]))
		}
		if (res["ok"] == true) != (len(out) == 0) {
			t.Errorf("ok is %v with %v", res["ok"], out)
		}
		return strings.Join(out, "; ")
	}
	// result is what the node's report says about a check.
	result := func(check string) string {
		n := r.results[check]
		return strings.TrimSpace(string(n.result) + " " + n.message)
	}

	targets = []any{item("a", fUp, false), item("b", fUp, false)}
	run(&units, 0)
	if got := result("units"); got != "Fault" {
		t.Errorf("result %q", got)
	}
	if got := present(); got != "a b" || unanswered() != "" {
		t.Fatalf("incidents %q, unanswered %q", got, unanswered())
	}

	// a has no answer: its incident stays, b's ends, c is new
	targets = []any{item("a", sdk.Unknown, "no socket"), item("c", fUp, false)}
	run(&units, time.Minute)
	run(&units, 3*time.Minute)
	if got := present(); got != "-b a c" {
		t.Errorf("one unknown: incidents %q", got)
	}
	if got := unanswered(); got != "units 120 Unit a: no socket" {
		t.Errorf("one unknown: %q", got)
	}
	if got := result("units"); got != "Fault Unit a: no socket" {
		t.Errorf("one unknown: result %q", got)
	}

	// no target has an answer: the journal does not say that the fault is
	// gone, and a target that is gone is still resolved
	targets = []any{item("a", sdk.Unknown, "no socket")}
	run(&units, 4*time.Minute)
	if got := present(); got != "-b -c a" {
		t.Errorf("all unknown: incidents %q", got)
	}
	if got := strings.Join(readKinds(t, jdir), ","); got != "fault,synced,probe-error" {
		t.Errorf("all unknown: journal %s", got)
	}

	if got := result("units"); got != "Error Unit a: no socket" {
		t.Errorf("all unknown: result %q", got)
	}

	// on purpose is an answer
	targets = []any{item("a", sdk.Later, "it waits")}
	run(&units, 5*time.Minute)
	if got := present(); got != "-b -c a" || unanswered() != "" {
		t.Errorf("later: incidents %q, unanswered %q", got, unanswered())
	}

	// an expression that fails, and a plugin that is not on this node
	bad := healthCheck(nil)
	bad.Name, bad.Spec.FaultWhen = "bad", "result.nope"
	bad.Spec.Source.Node.Probe = kur8iov1alpha1.ProbeAgentChecks
	run(&bad, 6*time.Minute)
	gone := pluginCheck("gone")
	run(&gone, 6*time.Minute)
	run(&gone, 8*time.Minute)
	if got := unanswered(); !strings.HasPrefix(got, "bad 120 ") || strings.Contains(got, "gone") {
		t.Errorf("a bad expression: %q", got)
	}
	if b, g := result("bad"), result("plugin-gone"); !strings.HasPrefix(b, "Error ") || !strings.HasPrefix(g, "Error ") {
		t.Errorf("results %q and %q", b, g)
	}
	// nobody waits for a check that is gone
	r.tick(ctx)
	if got := unanswered(); got != "" {
		t.Errorf("after the check is gone: %q", got)
	}
	if len(r.results) != 0 {
		t.Errorf("after the checks are gone: results %v", r.results)
	}
}
