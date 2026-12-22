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

package ceph

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

const (
	ns       = DefaultNamespace
	osd0     = "rook-ceph-osd-0"
	testNode = "node-1"
)

var t0 = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

// metrics is testdata/metrics.txt, the mgr's answer of a healthy cluster,
// with each old line replaced by the new.
func metrics(t *testing.T, replace ...string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/metrics.txt")
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	for i := 0; i < len(replace); i += 2 {
		if !strings.Contains(s, replace[i]) {
			t.Fatalf("the fixture has no line %q", replace[i])
		}
		s = strings.Replace(s, replace[i], replace[i+1], 1)
	}
	return s
}

const (
	osd0Up   = `ceph_osd_up{ceph_daemon="osd.0"} 1.0`
	osd0Down = `ceph_osd_up{ceph_daemon="osd.0"} 0.0`
	monAIn   = `ceph_mon_quorum_status{ceph_daemon="mon.a"} 1.0`
	monAOut  = `ceph_mon_quorum_status{ceph_daemon="mon.a"} 0.0`
	monBIn   = `ceph_mon_quorum_status{ceph_daemon="mon.b"} 1.0`
	monBOut  = `ceph_mon_quorum_status{ceph_daemon="mon.b"} 0.0`
)

// inactive takes one placement group of the pool with id 1 out of service.
func inactive(t *testing.T, replace ...string) string {
	t.Helper()
	return metrics(t, append(replace, `ceph_pg_active{pool_id="1"} 32.0`, `ceph_pg_active{pool_id="1"} 31.0`)...)
}

// Container states of a daemon.
var (
	stateLoop    = corev1.ContainerStatus{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: crashLoop}}}
	stateRunning = corev1.ContainerStatus{State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}
	// stateBetween runs for a moment between two crashes.
	stateBetween = exited(time.Minute)
)

// exited is a container that exited d ago and has run since.
func exited(d time.Duration) corev1.ContainerStatus {
	s := corev1.ContainerStatus{State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{
		StartedAt: metav1.NewTime(t0.Add(-d))}}}
	s.LastTerminationState.Terminated = &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1,
		FinishedAt: metav1.NewTime(t0.Add(-d))}
	return s
}

// daemonPod is an OSD or monitor pod.
func daemonPod(typ, id string, state corev1.ContainerStatus) *corev1.Pod {
	name := "rook-ceph-" + typ + "-" + id + "-abc"
	state.Name = typ
	return &corev1.Pod{Namespace: ns, Name: name, UID: types.UID("uid-" + name), ResourceVersion: "7",
		CreationTimestamp: metav1.NewTime(t0.Add(-time.Hour)),
		Labels:            map[string]string{appLabel: "rook-ceph-" + typ, idLabel: id},
		Spec:              corev1.PodSpec{NodeName: testNode},
		Status: corev1.PodStatus{Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{Name: "log-collector", State: stateRunning.State}, state}},
	}
}

type env struct {
	plugin *Plugin
	kube   *fake.Clientset
	// body is the mgr's answer.
	body string
}

// newEnv is a plugin with a fake API server and a mgr behind its Service.
func newEnv(t *testing.T, pods ...*corev1.Pod) *env {
	t.Helper()
	e := &env{body: metrics(t)}
	mgr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(e.body))
	}))
	t.Cleanup(mgr.Close)
	host, port, err := net.SplitHostPort(mgr.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.ParseInt(port, 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	objs := make([]runtime.Object, 0, len(pods)+1)
	objs = append(objs, &discoveryv1.EndpointSlice{Namespace: ns, Name: "mgr-x",
		Labels:      map[string]string{discoveryv1.LabelServiceName: mgrService},
		AddressType: discoveryv1.AddressTypeIPv4,
		Ports:       []discoveryv1.EndpointPort{{Name: new(mgrPort), Port: new(int32(n))}},
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{host}}},
	})
	for _, p := range pods {
		objs = append(objs, p)
	}
	e.kube = fake.NewClientset(objs...)
	cluster := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "ceph.rook.io/v1", "kind": kindCephCluster,
		"metadata": map[string]any{"namespace": ns, "name": ns},
		"status": map[string]any{"ceph": map[string]any{"details": map[string]any{
			"OSD_DOWN": map[string]any{"severity": "HEALTH_WARN", "message": "1 osds down"},
		}}},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{cephClusters: "CephClusterList"}, cluster)
	e.plugin = &Plugin{Namespace: ns, Kube: e.kube, Dynamic: dyn, Now: func() time.Time { return t0 },
		Settle: 50 * time.Millisecond, SettlePoll: time.Millisecond}
	return e
}

func targets(t *testing.T, res sdk.Result, err error) []map[string]any {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	list := res.Values[keyTargets].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, x := range list {
		out = append(out, x.(map[string]any))
	}
	return out
}

func TestHealthy(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	res, err := e.plugin.health(ctx, sdk.ProbeRequest{})
	if got := targets(t, res, err); !res.OK || got[0]["health"] != "HEALTH_OK" || got[0][keyName] != ns {
		t.Errorf("health %+v %+v", res, got)
	}
	res, err = e.plugin.daemons(ctx, sdk.ProbeRequest{})
	if got := targets(t, res, err); !res.OK || len(got) != 0 {
		t.Errorf("daemons %+v", got)
	}
	res, err = e.plugin.pools(ctx, sdk.ProbeRequest{})
	got := targets(t, res, err)
	if len(got) != 2 || got[0][keyName] != ".mgr" || got[1][keyName] != "replicapool" || got[1]["pgActive"] != int64(32) {
		t.Errorf("pools %+v", got)
	}
}

func TestDegraded(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, daemonPod(typeOSD, "0", stateLoop))
	e.body = metrics(t, osd0Up, osd0Down, `ceph_health_status 0.0`, `ceph_health_status 1.0`,
		"# TYPE ceph_health_detail gauge", "# TYPE ceph_health_detail gauge\n"+
			`ceph_health_detail{name="OSD_DOWN",severity="HEALTH_WARN"} 1.0`)
	res, err := e.plugin.health(ctx, sdk.ProbeRequest{})
	got := targets(t, res, err)
	if res.OK || got[0]["health"] != "HEALTH_WARN" ||
		!slices.Equal(got[0]["messages"].([]string), []string{"HEALTH_WARN OSD_DOWN: 1 osds down"}) {
		t.Errorf("health %+v %+v", res, got)
	}
	res, err = e.plugin.daemons(ctx, sdk.ProbeRequest{})
	got = targets(t, res, err)
	if len(got) != 1 || got[0][keyName] != osd0 || got[0]["node"] != testNode || got[0]["crashed"] != true ||
		got[0]["safe"] != true {
		t.Errorf("daemons %+v", got)
	}
}

// TestIncompleteMetrics: what the mgr leaves out is unknown, never healthy.
func TestIncompleteMetrics(t *testing.T) {
	ctx := context.Background()
	without := func(prefix string) string {
		var keep []string
		for l := range strings.Lines(metrics(t)) {
			if !strings.HasPrefix(l, prefix) {
				keep = append(keep, l)
			}
		}
		return strings.Join(keep, "")
	}
	e := newEnv(t, daemonPod(typeOSD, "0", stateLoop))
	for name, body := range map[string]string{
		"standby mgr": "# nothing\n", "no OSDs": without("ceph_osd_up"), "no monitors": without("ceph_mon_quorum_status"),
	} {
		e.body = body
		for probe, run := range map[string]func(context.Context, sdk.ProbeRequest) (sdk.Result, error){
			"health": e.plugin.health, "daemons": e.plugin.daemons, "pools": e.plugin.pools} {
			if _, err := run(ctx, sdk.ProbeRequest{}); err == nil {
				t.Errorf("%s, %s: no error", name, probe)
			}
		}
	}
	for _, m := range poolMetrics {
		e.body = without(m + `{pool_id="1"`)
		if _, err := e.plugin.pools(ctx, sdk.ProbeRequest{}); err == nil {
			t.Errorf("pools without %s: no error", m)
		}
	}
}

func TestPodState(t *testing.T) {
	pod := func(edit func(*corev1.Pod), state corev1.ContainerStatus) *corev1.Pod {
		p := daemonPod(typeOSD, "0", state)
		if edit != nil {
			edit(p)
		}
		return p
	}
	waiting := corev1.ContainerStatus{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}}
	for _, c := range []struct {
		name             string
		pod              *corev1.Pod
		crashed, running bool
	}{
		{"none", nil, false, false},
		{"running", pod(nil, stateRunning), false, true},
		{"crash loop", pod(nil, stateLoop), true, false},
		{"between two crashes", pod(nil, stateBetween), true, true},
		{"crashed long ago", pod(nil, exited(time.Hour)), false, true},
		{"being deleted", pod(func(p *corev1.Pod) { p.DeletionTimestamp = &metav1.Time{Time: t0} }, stateLoop), false, false},
		{"another container crashes", pod(func(p *corev1.Pod) { p.Status.ContainerStatuses[0].State = stateLoop.State },
			stateRunning), false, true},
		{"starting", pod(nil, waiting), false, false},
		{"init container crash loop", pod(func(p *corev1.Pod) {
			p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "activate", State: stateLoop.State}}
		}, waiting), true, false},
	} {
		if state, crashed, running := podState(c.pod, typeOSD, t0); crashed != c.crashed || running != c.running {
			t.Errorf("%s: %s crashed %v running %v", c.name, state, crashed, running)
		}
	}
}

// TestDaemonNode: a drained node's OSD has a pending pod on no node, and
// evicted pods beside it; its target still names the node.
func TestDaemonNode(t *testing.T) {
	pending := daemonPod(typeOSD, "0", stateRunning)
	pending.Name, pending.CreationTimestamp = "new", metav1.NewTime(t0)
	pending.Spec = corev1.PodSpec{NodeSelector: map[string]string{corev1.LabelHostname: testNode}}
	pending.Status = corev1.PodStatus{Phase: corev1.PodPending}
	canary := daemonPod(typeMon, "a", stateLoop)
	canary.Labels[canaryLabel] = "true"
	e := newEnv(t, daemonPod(typeOSD, "0", stateLoop), pending, canary)
	e.body = metrics(t, osd0Up, osd0Down, monAIn, monAOut)
	res, err := e.plugin.daemons(context.Background(), sdk.ProbeRequest{})
	got := targets(t, res, err)
	if len(got) != 2 {
		t.Fatalf("daemons %+v", got)
	}
	if got[0]["daemon"] != "mon.a" || got[0]["podState"] != "Missing" {
		t.Errorf("a canary pod counts as the monitor: %+v", got[0])
	}
	if got[1]["pod"] != "new" || got[1]["node"] != testNode || got[1]["crashed"] != false {
		t.Errorf("drained OSD %+v", got[1])
	}
}

func TestRestartDaemon(t *testing.T) {
	osd := sdk.Target{Kind: kindDeployment, Namespace: ns, Name: osd0}
	mon := sdk.Target{Kind: kindDeployment, Namespace: ns, Name: "rook-ceph-mon-a"}
	crashedOSD, crashedMon := daemonPod(typeOSD, "0", stateLoop), daemonPod(typeMon, "a", stateLoop)
	for _, c := range []struct {
		name   string
		body   func(*testing.T) string
		pods   []*corev1.Pod
		target sdk.Target
		dry    bool
		// refused is part of the error, "" when the pod is deleted.
		refused string
	}{
		{name: "crashed OSD", body: func(t *testing.T) string { return metrics(t, osd0Up, osd0Down) },
			pods: []*corev1.Pod{crashedOSD}, target: osd},
		{name: "dry run", body: func(t *testing.T) string { return metrics(t, osd0Up, osd0Down) },
			pods: []*corev1.Pod{crashedOSD}, target: osd, dry: true},
		{name: "OSD that is up", body: func(t *testing.T) string { return metrics(t) },
			pods: []*corev1.Pod{crashedOSD}, target: osd, refused: "is not down"},
		{name: "OSD down but running", body: func(t *testing.T) string { return metrics(t, osd0Up, osd0Down) },
			pods: []*corev1.Pod{daemonPod(typeOSD, "0", stateRunning)}, target: osd, refused: "has not crashed"},
		{name: "running again after a crash", body: func(t *testing.T) string { return metrics(t, osd0Up, osd0Down) },
			pods: []*corev1.Pod{daemonPod(typeOSD, "0", stateBetween)}, target: osd, refused: "may be starting"},
		{name: "every copy of a placement group gone", body: func(t *testing.T) string {
			return metrics(t, osd0Up, osd0Down, `ceph_pg_stale{pool_id="1"} 0.0`, `ceph_pg_stale{pool_id="1"} 3.0`)
		}, pods: []*corev1.Pod{crashedOSD}, target: osd, refused: "no OSD reports"},
		{name: "a pool without numbers", body: func(t *testing.T) string {
			return metrics(t, osd0Up, osd0Down, `ceph_pg_active{pool_id="1"} 32.0`, "")
		}, pods: []*corev1.Pod{crashedOSD}, target: osd, refused: "does not report ceph_pg_active"},
		{name: "no pod", body: func(t *testing.T) string { return metrics(t, osd0Up, osd0Down) },
			target: osd, refused: "has not crashed (Missing)"},
		{name: "a placement group does not serve", body: func(t *testing.T) string { return inactive(t, osd0Up, osd0Down) },
			pods: []*corev1.Pod{crashedOSD}, target: osd, refused: "31 of 32 placement groups active"},
		{name: "dry run when unsafe", body: func(t *testing.T) string { return inactive(t, osd0Up, osd0Down) },
			pods: []*corev1.Pod{crashedOSD}, target: osd, dry: true, refused: "placement groups active"},
		{name: "no quorum", body: func(t *testing.T) string {
			return metrics(t, osd0Up, osd0Down, monAIn, monAOut, monBIn, monBOut)
		}, pods: []*corev1.Pod{crashedOSD}, target: osd, refused: "monitors are in quorum"},
		{name: "crashed monitor", body: func(t *testing.T) string { return metrics(t, monAIn, monAOut) },
			pods: []*corev1.Pod{crashedMon}, target: mon},
		{name: "second monitor down", body: func(t *testing.T) string { return metrics(t, monAIn, monAOut, monBIn, monBOut) },
			pods: []*corev1.Pod{crashedMon}, target: mon, refused: "only 1 of 3 monitors"},
		{name: "not a daemon", body: func(t *testing.T) string { return metrics(t) },
			target: sdk.Target{Kind: kindDeployment, Namespace: ns, Name: "rook-ceph-mgr-a"}, refused: "not an OSD"},
		{name: "another namespace", body: func(t *testing.T) string { return metrics(t) },
			target:  sdk.Target{Kind: kindDeployment, Namespace: "app", Name: osd0},
			refused: "not a daemon Deployment"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, c.pods...)
			e.body = c.body(t)
			msg, err := e.plugin.restartDaemon(context.Background(), sdk.ActRequest{Target: c.target, DryRun: c.dry})
			var deleted []k8stesting.DeleteActionImpl
			for _, a := range e.kube.Actions() {
				if d, ok := a.(k8stesting.DeleteActionImpl); ok {
					deleted = append(deleted, d)
				}
			}
			if c.refused != "" {
				if err == nil || !strings.Contains(err.Error(), c.refused) || len(deleted) != 0 {
					t.Fatalf("got %q, %v, %d deletes; want a refusal about %q", msg, err, len(deleted), c.refused)
				}
				return
			}
			if err != nil || len(deleted) != 1 {
				t.Fatalf("got %q, %v, %d deletes", msg, err, len(deleted))
			}
			opts := deleted[0].DeleteOptions
			if dry := len(opts.DryRun) > 0; dry != c.dry {
				t.Errorf("dry run %v, want %v", dry, c.dry)
			}
			if pre := opts.Preconditions; pre == nil || *pre.UID != c.pods[0].UID || *pre.ResourceVersion != "7" {
				t.Errorf("preconditions %+v; want the pod as it was read", pre)
			}
		})
	}
}

// TestRestartWaitsForCrash: the container runs when the action starts and
// crashes a moment later; only then the pod is deleted.
func TestRestartWaitsForCrash(t *testing.T) {
	e := newEnv(t, daemonPod(typeOSD, "0", stateBetween))
	e.body = metrics(t, osd0Up, osd0Down)
	e.plugin.Settle = 10 * time.Second
	reads := 0
	e.kube.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		reads++
		state := stateBetween
		if reads > 2 {
			state = stateLoop
		}
		return true, &corev1.PodList{Items: []corev1.Pod{*daemonPod(typeOSD, "0", state)}}, nil
	})
	msg, err := e.plugin.restartDaemon(context.Background(),
		sdk.ActRequest{Target: sdk.Target{Kind: kindDeployment, Namespace: ns, Name: osd0}})
	if err != nil || reads != 3 {
		t.Fatalf("%q, %v after %d reads", msg, err, reads)
	}
}

// TestFlapping: a crashing daemon joins again for a moment at every start.
// It stays reported until it has run steadily for a while.
func TestFlapping(t *testing.T) {
	for _, c := range []struct {
		name  string
		state corev1.ContainerStatus
		body  []string
		want  bool
		safe  bool
	}{
		{name: "between two crashes", state: stateBetween, want: true, safe: true},
		{name: "crash loop that Ceph has not seen", state: stateLoop, want: true, safe: true},
		{name: "another monitor down too", state: stateBetween, body: []string{monBIn, monBOut}, want: true},
		{name: "steady since its crash", state: exited(steadyAfter)},
		{name: "never crashed", state: stateRunning},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, daemonPod(typeMon, "a", c.state))
			e.body = metrics(t, c.body...)
			res, err := e.plugin.daemons(context.Background(), sdk.ProbeRequest{})
			var got map[string]any
			for _, x := range targets(t, res, err) {
				if x["daemon"] == "mon.a" {
					got = x
				}
			}
			if (got != nil) != c.want {
				t.Fatalf("reported %+v, want %v", got, c.want)
			}
			if c.want && (got["up"] != true || got["flapping"] != true || got["crashed"] != true || got["safe"] != c.safe) {
				t.Errorf("target %+v", got)
			}
		})
	}
}

// TestRestartWaitsForCeph: the container has just crashed and Ceph still has
// the daemon up; only when Ceph has it down the pod is deleted.
func TestRestartWaitsForCeph(t *testing.T) {
	e := newEnv(t, daemonPod(typeMon, "a", stateLoop))
	e.body = metrics(t)
	e.plugin.Settle = 10 * time.Second
	reads := 0
	e.kube.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		reads++
		if reads > 2 {
			e.body = metrics(t, monAIn, monAOut)
		}
		return false, nil, nil
	})
	msg, err := e.plugin.restartDaemon(context.Background(),
		sdk.ActRequest{Target: sdk.Target{Kind: kindDeployment, Namespace: ns, Name: "rook-ceph-mon-a"}})
	if err != nil || reads != 3 {
		t.Fatalf("%q, %v after %d reads", msg, err, reads)
	}
}
