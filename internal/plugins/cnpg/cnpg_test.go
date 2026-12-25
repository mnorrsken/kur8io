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

package cnpg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/mnorrsken/kur8io/pkg/plugin/plugintest"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

const (
	ns       = "db"
	system   = "7722057755207913500"
	testNode = "node-1"
	pg1      = "pg-1"
	pg2      = "pg-2"
	pg3      = "pg-3"
	other    = "other"

	keySystemID       = "systemID"
	keyPrimaryProblem = "primaryProblem"
	keyBlocked        = "blocked"
	startingUp        = "starting up"
	crashingUnknown   = stateCrashing + "/"
	stuckUnknown      = stateStuck + "/"
	replayed          = "0/6000060"
	hibernated        = "hibernated"
	noPrimary         = "no primary"
)

var t0 = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

// line is a line of PostgreSQL's log, ago before t0.
func line(ago time.Duration, backend, severity, message string) string {
	b, _ := json.Marshal(map[string]any{"level": "info", "ts": t0.Add(-ago), "logger": "postgres", "msg": "record",
		"record": map[string]any{"error_severity": severity, "message": message, "backend_type": backend}})
	return string(b)
}

// raw is a line a program wrote to stderr a minute before t0.
func raw(logger, msg string) string {
	b, _ := json.Marshal(map[string]any{"ts": t0.Add(-time.Minute), "logger": logger, "msg": msg, "pipe": "stderr"})
	return string(b)
}

// every repeats a line of a running server every 5 seconds for 2 minutes.
func every(backend, severity, message string) string {
	var out []string
	for ago := 2 * time.Minute; ago > 0; ago -= 5 * time.Second {
		out = append(out, line(ago, backend, severity, message))
	}
	return strings.Join(out, "\n")
}

const (
	removed = "could not receive data from WAL stream: ERROR:  requested WAL segment 000000010000000000000007 has already been removed"
	noCheck = "could not locate a valid checkpoint record at 412/D9000028"
	badLink = "record with incorrect prev-link E600/A3B00 at 0/50000A0"
)

func TestReadLogs(t *testing.T) {
	for _, c := range []struct {
		name, log string
		stopped   string
		running   string
		recover   bool
	}{
		{name: "empty"},
		{name: "not JSON", log: "panic: x\nFATAL:  could not locate a valid checkpoint record"},
		{name: "healthy", log: line(time.Minute, "startup", "LOG", "invalid record length at 0/50000A0: expected at least 24, got 0")},

		{name: "no checkpoint", log: line(time.Minute, "startup", "PANIC", noCheck), stopped: ClassDamaged},
		{name: "cut transaction log", log: line(time.Minute, "startup", "FATAL",
			`could not read from file "pg_xact/0000" at offset 0: read too few bytes`), stopped: ClassDamaged},
		{name: "missing file", log: line(time.Minute, "startup", "FATAL",
			`could not open file "pg_xact/0000": No such file or directory`), stopped: ClassDamaged},
		{name: "a file the disk cannot read", log: line(time.Minute, "startup", "PANIC",
			`could not read file "pg_wal/0001": read 0 of 8192: Input/output error`)},
		{name: "full disk", log: line(time.Minute, "startup", "FATAL", `could not write to file "pg_wal/x": No space left on device`)},
		{name: "a client's words", log: line(time.Minute, "client backend", "FATAL", noCheck)},
		{name: "only a warning", log: line(time.Minute, "startup", "LOG", noCheck)},
		{name: "long ago", log: line(time.Hour, "startup", "PANIC", noCheck)},
		{name: "the last stop had another reason", log: line(2*time.Minute, "startup", "PANIC", noCheck) + "\n" +
			line(time.Minute, "startup", "FATAL", "could not map anonymous shared memory: Cannot allocate memory")},
		{name: "another major version", log: raw("postgres",
			"2026-12-22 09:31:07.575 UTC [33] FATAL:  database files are incompatible with server")},
		{name: "control file checksum before the log is open", log: raw("postgres",
			"2026-12-22 09:31:07.575 UTC [33] FATAL:  incorrect checksum in control file"), stopped: ClassDamaged},
		{name: "timeline", log: line(time.Minute, "startup", "FATAL",
			"requested timeline 4 is not a child of this server's history"), stopped: ClassDiverged},
		{name: "rewind", log: raw("pg_rewind",
			"pg_rewind: error: could not find previous WAL record at 2/A8241C48"), stopped: ClassDiverged},
		{name: "rewind of another system", log: raw("pg_rewind",
			"pg_rewind: error: source and target clusters are from different systems")},

		{name: "WAL removed", log: every("walreceiver", "FATAL", removed), running: ClassOutdated},
		{name: "WAL removed, once", log: line(time.Minute, "walreceiver", "FATAL", removed)},
		{name: "WAL removed, said by a client", log: every("client backend", "FATAL", removed)},
		{name: "WAL of another history", log: every("startup", "LOG", badLink), running: ClassDiverged},
		{name: "end of the WAL, each time further", log: line(100*time.Second, "startup", "LOG", badLink) + "\n" +
			line(50*time.Second, "startup", "LOG", "record with incorrect prev-link E600/A3B00 at 0/60000A0") + "\n" +
			line(time.Second, "startup", "LOG", "record with incorrect prev-link E600/A3B00 at 0/70000A0")},
		{name: "ahead of the primary", log: every("walreceiver", "LOG", "requested start point 0/08000000 on timeline 2 "+
			"is ahead of the upstream server's flush position 0/07002EF8, waiting"), running: ClassDiverged},
		{name: "diverged goes before outdated", log: every("walreceiver", "FATAL", removed) + "\n" +
			every("startup", "LOG", badLink), running: ClassDiverged},

		{name: "crash recovery", log: line(time.Minute, "startup", "LOG", "redo in progress, elapsed time: 10.00 s, current LSN: 0/50000A0") + "\n" +
			line(50*time.Second, "startup", "LOG", "redo in progress, elapsed time: 20.00 s, current LSN: 0/60000A0"), recover: true},
		{name: "from the archive", log: line(time.Minute, "startup", "LOG", `restored log file "000000010000000000000007" from archive`) + "\n" +
			line(50*time.Second, "startup", "LOG", `restored log file "000000010000000000000008" from archive`), recover: true},
		{name: "the same file from the archive again", log: every("startup", "LOG", `restored log file "000000010000000000000007" from archive`)},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := readLogs(strings.NewReader(c.log), t0)
			if err != nil {
				t.Fatal(err)
			}
			if got.stopped.class != c.stopped || got.running.class != c.running || got.recovering != c.recover {
				t.Errorf("got %+v", got)
			}
		})
	}
}

// TestRealLogs: logs of CloudNativePG 1.31 with PostgreSQL 19, one of a
// replica whose slot was invalidated, one with an empty control file.
func TestRealLogs(t *testing.T) {
	for file, want := range map[string]logs{
		"outdated.jsonl": {running: finding{class: ClassOutdated}},
		"damaged.jsonl":  {stopped: finding{class: ClassDamaged}},
	} {
		data, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		var last logLine
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
			t.Fatal(err)
		}
		got, err := readLogs(strings.NewReader(string(data)), last.TS.Add(time.Second))
		if err != nil || got.running.class != want.running.class || got.stopped.class != want.stopped.class {
			t.Errorf("%s: %+v, %v", file, got, err)
		}
	}
}

// env is a cluster of three with a healthy primary pg-1 and replica pg-3,
// and a replica pg-2 that the tests break.
type env struct {
	plugin  *Plugin
	kube    *fake.Clientset
	cluster map[string]any
	// policies are in the pods' namespace; closed is the pods' port.
	policies []networkingv1.NetworkPolicy
	closed   bool
	pods     map[string]*corev1.Pod

	mu sync.Mutex
	// status is each instance's answer; a string is a server that is down,
	// nil no answer at all. Several are given one after the other.
	status    map[string][]any
	log, prev string
}

func primaryStatus(followers ...string) map[string]any {
	repl := make([]any, 0, len(followers))
	for _, f := range followers {
		repl = append(repl, map[string]any{"applicationName": f, "state": "streaming"})
	}
	return map[string]any{"isPrimary": true, "currentLsn": "0/9000000", keySystemID: system,
		"instanceManagerVersion": "1.31.0", "replicationInfo": repl}
}

func replicaStatus(lsn string) map[string]any {
	return map[string]any{"receivedLsn": lsn, "replayLsn": lsn, keySystemID: system, "instanceManagerVersion": "1.31.0"}
}

// diverged is the Cluster's status.divergedInstances with one instance.
func diverged(name string) map[string]any {
	return map[string]any{name: map[string]any{"timeLineID": int64(1), "primaryTimeLineID": int64(2),
		"forkLSN": "0/5000000", "replayLSN": replayed}}
}

func with(m map[string]any, key string, value any) map[string]any {
	m[key] = value
	return m
}

func instance(name string) *corev1.Pod {
	yes := true
	return &corev1.Pod{Namespace: ns, Name: name, UID: types.UID("uid-" + name), ResourceVersion: "7",
		Labels: map[string]string{clusterLabel: "pg", roleLabel: "instance"},
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "postgresql.cnpg.io/v1", Kind: kindCluster, Name: "pg",
			Controller: &yes}},
		Spec: corev1.PodSpec{NodeName: testNode, Containers: []corev1.Container{{Name: container}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.0.0.1",
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: container, State: corev1.ContainerState{
				Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(t0.Add(-time.Hour))}}}}}}
}

// crash puts the pod's server in a crash loop.
func crash(pod *corev1.Pod, restarts int32) {
	pod.Status.Conditions[0].Status = corev1.ConditionFalse
	pod.Status.ContainerStatuses[0] = corev1.ContainerStatus{Name: container, RestartCount: restarts,
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: crashLoop}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
			ExitCode: 1, FinishedAt: metav1.NewTime(t0.Add(-time.Minute))}}}
}

// newEnv has pg-2 up, without the primary's WAL and not getting on.
func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{
		cluster: map[string]any{"apiVersion": "postgresql.cnpg.io/v1", "kind": kindCluster,
			"metadata": map[string]any{"namespace": ns, "name": "pg", "annotations": map[string]any{}},
			"spec":     map[string]any{"instances": int64(3)},
			"status": map[string]any{"phase": phaseHealthy, "currentPrimary": pg1, "targetPrimary": pg1,
				keySystemID: system, "readyInstances": int64(3)}},
		pods: map[string]*corev1.Pod{pg1: instance(pg1), pg2: instance(pg2), pg3: instance(pg3)},
		status: map[string][]any{pg1: {primaryStatus(pg3)}, pg2: {replicaStatus(replayed)},
			pg3: {replicaStatus("0/9000000")}},
	}
	return e
}

// start makes the plugin; the cluster and pods are fixed from here on.
func (e *env) start(t *testing.T) *Plugin {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		name := strings.TrimPrefix(r.URL.Path, "/")
		all := e.status[name]
		if len(all) > 1 {
			e.status[name] = all[1:]
		}
		switch s := all[0].(type) {
		case nil:
			w.WriteHeader(http.StatusServiceUnavailable)
		case string:
			http.Error(w, s, http.StatusInternalServerError)
		default:
			_ = json.NewEncoder(w).Encode(s)
		}
	}))
	t.Cleanup(srv.Close)
	objs := make([]runtime.Object, 0, len(e.pods))
	for _, p := range e.pods {
		objs = append(objs, p)
	}
	for i := range e.policies {
		objs = append(objs, &e.policies[i])
	}
	if e.closed {
		srv.Close()
	}
	e.kube = fake.NewClientset(objs...)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{clusters: "ClusterList"}, &unstructured.Unstructured{Object: e.cluster})
	e.plugin = &Plugin{Kube: e.kube, Dynamic: dyn, Now: func() time.Time { return t0 },
		StatusURL: func(p *corev1.Pod) string { return srv.URL + "/" + p.Name },
		Logs: func(_ context.Context, _ *corev1.Pod, previous bool) (io.ReadCloser, error) {
			switch {
			case previous:
				return io.NopCloser(strings.NewReader(e.prev)), nil
			case e.log == "error":
				return nil, errors.New("no kubelet")
			}
			return io.NopCloser(strings.NewReader(e.log)), nil
		},
		ProbeGap: time.Millisecond, ActGap: time.Millisecond, TakeUp: 100 * time.Millisecond, TakeUpPoll: time.Millisecond}
	return e.plugin
}

// set changes a field of the Cluster.
func (e *env) set(value any, path ...string) {
	if err := unstructured.SetNestedField(e.cluster, value, path...); err != nil {
		panic(err)
	}
}

func (e *env) targets(t *testing.T, run func(context.Context, sdk.ProbeRequest) (sdk.Result, error)) []map[string]any {
	t.Helper()
	res, err := run(context.Background(), sdk.ProbeRequest{})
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

// writes are the changes the plugin made, dry runs left out.
func (e *env) writes() []string {
	var out []string
	for _, a := range e.kube.Actions() {
		switch x := a.(type) {
		case k8stesting.DeleteActionImpl:
			if len(x.DeleteOptions.DryRun) == 0 {
				out = append(out, "delete "+x.Name)
			}
		case k8stesting.PatchActionImpl:
			if len(x.PatchOptions.DryRun) == 0 {
				out = append(out, "patch "+x.Name+" "+string(x.Patch))
			}
		}
	}
	return out
}

func TestReplicas(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(*env)
		// want is the state and reason of pg-2, "" when it is not listed and
		// "?" when nobody can say.
		want           string
		unsafe, detail string
		// later is true when nobody is to blame that it is not judged.
		later bool
	}{
		{name: "streaming", setup: func(e *env) { e.status[pg1] = []any{primaryStatus(pg2, pg3)} }},
		{name: "stuck", want: stuckUnknown},
		{name: "cannot connect", setup: func(e *env) {
			e.log = line(time.Minute, "walreceiver", "FATAL", "could not connect to the primary server")
		}, want: stuckUnknown, detail: "could not connect"},
		{name: "catching up from the archive", setup: func(e *env) {
			e.status[pg2] = []any{replicaStatus(replayed), replicaStatus("0/7000060")}
		}},
		{name: "connects between the two looks", setup: func(e *env) {
			e.status[pg1] = []any{primaryStatus(pg3), primaryStatus(pg2, pg3)}
		}},
		{name: "outdated, with a ready pod", setup: func(e *env) { e.log = every("walreceiver", "FATAL", removed) },
			want: "not-streaming/outdated"},
		{name: "outdated, still starting", setup: func(e *env) {
			e.status[pg2], e.log = []any{startingUp}, every("walreceiver", "FATAL", removed)
		}, want: "starting/outdated"},
		{name: "WAL of another history", setup: func(e *env) { e.log = every("startup", "LOG", badLink) },
			want: "not-streaming/diverged"},
		{name: "end of the WAL, and the primary is not further", setup: func(e *env) {
			e.log = every("startup", "LOG", badLink)
			e.status[pg1] = []any{with(primaryStatus(pg3), "currentLsn", "0/50000A0")}
		}, want: stuckUnknown},
		{name: "damaged", setup: func(e *env) { crash(e.pods[pg2], 4); e.log = line(time.Minute, "startup", "PANIC", noCheck) },
			want: "crashing/damaged"},
		{name: "damaged, seen between two crashes", setup: func(e *env) {
			crash(e.pods[pg2], 4)
			e.pods[pg2].Status.ContainerStatuses[0].State = corev1.ContainerState{Running: &corev1.ContainerStateRunning{
				StartedAt: metav1.NewTime(t0.Add(-time.Second))}}
			e.prev = line(time.Minute, "startup", "PANIC", noCheck)
		}, want: "crashing/damaged"},
		{name: "stopped only once", setup: func(e *env) { crash(e.pods[pg2], 1); e.log = line(time.Minute, "startup", "PANIC", noCheck) },
			want: crashingUnknown},
		{name: "crashes for another reason", setup: func(e *env) { crash(e.pods[pg2], 9); e.log = line(time.Minute, "startup", "FATAL", "out of memory") },
			want: crashingUnknown},
		{name: "a log nobody can read", setup: func(e *env) { crash(e.pods[pg2], 9); e.log = "error" }, want: crashingUnknown},
		{name: "crash recovery that gets on", setup: func(e *env) {
			e.status[pg2] = []any{startingUp}
			e.log = line(20*time.Second, "startup", "LOG", "redo in progress, elapsed time: 10.00 s, current LSN: 0/50000A0") + "\n" +
				line(10*time.Second, "startup", "LOG", "redo in progress, elapsed time: 20.00 s, current LSN: 0/60000A0")
		}},
		{name: "starting for no reason", setup: func(e *env) { e.status[pg2] = []any{startingUp} }, want: "starting/"},
		{name: "no answer", setup: func(e *env) { e.status[pg2] = []any{nil} }, want: "unreachable/"},
		{name: "a copy is being made", setup: func(e *env) {
			e.pods[pg2].Status.Phase = corev1.PodPending
			e.pods[pg2].Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}
			e.pods[pg2].Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "bootstrap-instance",
				State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
		}},
		{name: "no node for it", setup: func(e *env) {
			e.pods[pg2].Status = corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{
				{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable"}}}
		}, want: "not-started/"},
		{name: "being deleted", setup: func(e *env) {
			e.pods[pg2].DeletionTimestamp, e.pods[pg2].Finalizers = &metav1.Time{Time: t0.Add(time.Minute)}, []string{"x"}
		}},
		{name: "does not go away", setup: func(e *env) {
			e.pods[pg2].DeletionTimestamp, e.pods[pg2].Finalizers = &metav1.Time{Time: t0.Add(-time.Minute)}, []string{"x"}
		}, want: "terminating/"},
		{name: "fenced by a human", setup: func(e *env) { e.set(`["pg-2"]`, "metadata", "annotations", "cnpg.io/fencedInstances") }},
		{name: "fenced by the operator, diverged", setup: func(e *env) {
			e.set(`["pg-2"]`, "metadata", "annotations", "cnpg.io/fencedInstances")
			e.set(diverged(pg2), "status", "divergedInstances")
		}, want: "diverged/diverged"},
		{name: "the primary gives no answer", setup: func(e *env) { e.status[pg1] = []any{nil} }, want: "?"},
		{name: "a failover", setup: func(e *env) { e.set(pg3, "status", "targetPrimary") }, want: "?", later: true},
		{name: hibernated, setup: func(e *env) { e.set("on", "metadata", "annotations", "cnpg.io/hibernation") }},
		{name: "a replica cluster", setup: func(e *env) { e.set(map[string]any{"enabled": true, "source": "x"}, "spec", "replica") }},
		{name: "old CloudNativePG", setup: func(e *env) {
			e.log = every("walreceiver", "FATAL", removed)
			e.status[pg1] = []any{with(primaryStatus(pg3), "instanceManagerVersion", "1.27.0")}
		}, want: "not-streaming/outdated", unsafe: "needs 1.28.2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			if c.setup != nil {
				c.setup(e)
			}
			p := e.start(t)
			var got map[string]any
			for _, x := range e.targets(t, p.replicas) {
				if x[keyName] == pg1 || (x[keyName] == pg3 && x["broken"] != nil) {
					t.Errorf("unexpected target %+v", x)
				}
				if x[keyName] == pg2 {
					got = x
				}
			}
			state := ""
			switch {
			case got != nil && got["broken"] == nil:
				state = "?"
				if later, unknown := got[sdk.Later] != nil, got[sdk.Unknown] != nil; later != c.later || unknown == c.later {
					t.Errorf("later %v, unknown %v", got[sdk.Later], got[sdk.Unknown])
				}
			case got != nil:
				state = fmt.Sprintf("%s/%s", got["state"], got["reason"])
				if why := got["unsafeReason"].(string); (why == "") != (c.unsafe == "") || !strings.Contains(why, c.unsafe) {
					t.Errorf("unsafeReason %q, want %q", why, c.unsafe)
				}
			}
			if state != c.want {
				t.Errorf("got %q %+v, want %q", state, got, c.want)
			}
			if d, _ := got[keyDetail].(string); !strings.Contains(d, c.detail) {
				t.Errorf("detail %q, want %q", d, c.detail)
			}
			if w := e.writes(); len(w) != 0 {
				t.Errorf("a probe wrote %v", w)
			}
		})
	}
}

// TestInTurn: of a cluster's broken replicas one is repaired at a time, and
// one that cannot be repaired right now is held back. An incident is judged
// once, so it would end as undiagnosed otherwise.
func TestInTurn(t *testing.T) {
	stuck, damaged, outdated := replica{state: stateStuck, broken: true},
		replica{state: stateCrashing, broken: true, class: ClassDamaged},
		replica{state: stateStuck, broken: true, class: ClassOutdated}
	crashes := replica{state: stateCrashing, broken: true}
	const both = "0 1"
	later, never := refusal{why: "a failover", later: true}, refusal{why: "one instance"}
	for _, c := range []struct {
		name string
		all  []*found
		// want are the replicas that get an incident, in the order given.
		want, waiting string
	}{
		{name: "none"},
		{name: "one", all: []*found{{replica: outdated}}, want: "0"},
		{name: "the least drastic first", all: []*found{{replica: outdated}, {replica: damaged}, {replica: stuck}},
			want: "2", waiting: both},
		{name: "damaged before outdated", all: []*found{{replica: outdated}, {replica: damaged}}, want: "1", waiting: "0"},
		{name: "no repair, so nobody waits for it", all: []*found{{replica: damaged}, {replica: crashes}}, want: both},
		{name: "not now", all: []*found{{replica: damaged, no: later}}, waiting: "0"},
		{name: "no repair, whenever", all: []*found{{replica: crashes, no: later}}, want: "0"},
		{name: "never, so a human must know", all: []*found{{replica: damaged, no: never}, {replica: outdated}}, want: both},
		{name: "nobody can say", all: []*found{{replica: damaged, err: errors.New("x")}, {replica: outdated}}, want: "1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for i, f := range c.all {
				f.pod = &corev1.Pod{Name: strconv.Itoa(i)}
			}
			waiting := inTurn(c.all)
			for _, f := range c.all {
				if f.err == nil {
					got = append(got, f.pod.Name)
				}
			}
			if got := strings.Join(got, " "); got != c.want || strings.Join(waiting, " ") != c.waiting {
				t.Errorf("incidents for %q, waiting %q; want %q, %q", got, waiting, c.want, c.waiting)
			}
		})
	}
}

// TestReplicasInTurn is the same through the probe.
func TestReplicasInTurn(t *testing.T) {
	e := newEnv(t)
	e.set(diverged(pg3), "status", "divergedInstances")
	e.status[pg1] = []any{primaryStatus()}
	got := e.targets(t, e.start(t).replicas)
	if len(got) != 2 || got[0][keyName] != pg2 || got[0]["broken"] != true || got[0]["waiting"] != pg3 ||
		got[1][keyName] != pg3 || got[1]["broken"] != nil || got[1][sdk.Later] == nil {
		t.Errorf("got %+v", got)
	}

	e = newEnv(t)
	e.set("Failing over", "status", "phase")
	if got := e.targets(t, e.start(t).replicas); len(got) != 1 || got[0]["broken"] != nil {
		t.Errorf("in a failover: %+v", got)
	}
}

// TestBlocked: nothing answers on the instances' port. The plugin says from
// where it asked and which NetworkPolicies may be the reason.
func TestBlocked(t *testing.T) {
	policy := func(name string, change func(*networkingv1.NetworkPolicy)) networkingv1.NetworkPolicy {
		p := networkingv1.NetworkPolicy{Namespace: ns, Name: name, Spec: networkingv1.NetworkPolicySpec{
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}}}
		if change != nil {
			change(&p)
		}
		return p
	}
	from := func(cidr string) func(*networkingv1.NetworkPolicy) {
		return func(p *networkingv1.NetworkPolicy) {
			p.Spec.Ingress = []networkingv1.NetworkPolicyIngressRule{{From: []networkingv1.NetworkPolicyPeer{
				{IPBlock: &networkingv1.IPBlock{CIDR: cidr}}}}}
		}
	}
	const nonePolicy = "no NetworkPolicy limits"
	many := make([]networkingv1.NetworkPolicy, 0, maxPolicies+2)
	for i := range maxPolicies + 2 {
		many = append(many, policy(fmt.Sprintf("p%d", i), nil))
	}
	for _, c := range []struct {
		name     string
		policies []networkingv1.NetworkPolicy
		want     string
	}{
		{"no policy", nil, nonePolicy + " who may connect to it"},
		{"one that blocks", []networkingv1.NetworkPolicy{policy("ingress", nil)}, "connect to it: ingress; none allows this node on port 8000"},
		{"one for other nodes", []networkingv1.NetworkPolicy{policy("ingress", from("192.0.2.0/28"))}, "ingress; none allows this node"},
		{"one that allows the node", []networkingv1.NetworkPolicy{policy("ingress", from("192.0.2.18/32"))}, "ingress; they seem to allow this node"},
		{"one for other pods", []networkingv1.NetworkPolicy{policy("web", func(p *networkingv1.NetworkPolicy) {
			p.Spec.PodSelector.MatchLabels = map[string]string{"app": "web"}
		})}, nonePolicy},
		{"one in another namespace", []networkingv1.NetworkPolicy{policy("ingress", func(p *networkingv1.NetworkPolicy) {
			p.Namespace = other
		})}, nonePolicy},
		{"only for what goes out", []networkingv1.NetworkPolicy{policy("egress", func(p *networkingv1.NetworkPolicy) {
			p.Spec.PolicyTypes = []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}
		})}, nonePolicy},
		{"many", many, "p0, p1, p2, p3, p4 and 2 more; none allows"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.policies, e.closed = c.policies, true
			p := e.start(t)
			p.Node, p.NodeIP = "cp-1", "192.0.2.18"
			got := e.targets(t, p.replicas)
			if len(got) != 2 {
				t.Fatalf("got %+v", got)
			}
			for _, x := range got {
				why, _ := x[sdk.Unknown].(string)
				if !strings.Contains(why, "asking instance pg-1 from node cp-1 (192.0.2.18)") || !strings.Contains(why, c.want) {
					t.Errorf("%v: %q, want %q", x[keyName], why, c.want)
				}
			}
		})
	}
}

// TestManyUnknown: the reasons must fit in one answer of a plugin.
func TestManyUnknown(t *testing.T) {
	e := newEnv(t)
	e.closed = true
	for i := range 200 {
		name := fmt.Sprintf("pg-%d", 10+i)
		e.pods[name] = instance(name)
	}
	p := e.start(t)
	p.Node = strings.Repeat("n", 253)
	got, size := e.targets(t, p.replicas), 0
	for _, x := range got {
		b, _ := json.Marshal(x)
		size += len(b)
	}
	if len(got) != 202 || size > 64<<10 {
		t.Errorf("%d targets, %d bytes", len(got), size)
	}
}

// TestOldPhase: the operator leaves its phase as it was while an instance is
// not ready. A repair must not wait for a failover or a copy that is done.
func TestOldPhase(t *testing.T) {
	const at, long, short = "currentPrimaryTimestamp", "2026-12-22T08:00:00.123456Z", time.Minute
	for _, c := range []struct {
		name, phase string
		setup       func(*env)
		want        bool
	}{
		{"failover done", phaseFailover, func(e *env) { e.set(long, "status", at) }, true},
		{"switchover done", phaseSwitchover, func(e *env) { e.set(long, "status", at) }, true},
		{"failover just done", phaseFailover, func(e *env) {
			e.set(t0.Add(-short).UTC().Format(time.RFC3339Nano), "status", at)
		}, false},
		{"nobody knows since when", phaseFailover, nil, false},
		{"unreadable time", phaseFailover, func(e *env) { e.set("x", "status", at) }, false},
		{"failover runs", phaseFailover, func(e *env) {
			e.set(long, "status", at)
			e.set("pending", "status", "targetPrimary")
		}, false},
		{"new primary not ready", phaseFailover, func(e *env) {
			e.set(long, "status", at)
			crash(e.pods[pg1], 3)
		}, false},
		{"new primary's server down", phaseFailover, func(e *env) {
			e.set(long, "status", at)
			e.status[pg1] = []any{"shutting down"}
		}, false},
		{"copy done", phaseCreating, nil, true},
		{"copy not begun", phaseCreating, func(e *env) { delete(e.pods, pg3) }, false},
		{"copy runs", phaseCreating, func(e *env) { e.pods[pg3].Status.Phase = corev1.PodPending }, false},
		{"upgrade", "Upgrading cluster", func(e *env) { e.set(long, "status", at) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.set(c.phase, "status", "phase")
			e.set(diverged(pg2), "status", "divergedInstances")
			if c.setup != nil {
				c.setup(e)
			}
			p := e.start(t)
			got := false
			for _, x := range e.targets(t, p.replicas) {
				got = got || (x[keyName] == pg2 && x["broken"] == true && x["safe"] == true)
			}
			if got != c.want {
				t.Errorf("incident: %v, want %v", got, c.want)
			}
			_, err := p.recreate(context.Background(), act(pg2, ClassDiverged, true))
			if (err == nil) != c.want {
				t.Errorf("made again: %v, want %v", err, c.want)
			}
		})
	}
}

func TestClusters(t *testing.T) {
	cond := func(typ, status, reason string) any {
		return map[string]any{"type": typ, "status": status, "reason": reason, "message": "m",
			"lastTransitionTime": "2026-12-22T09:27:35Z"}
	}
	for _, c := range []struct {
		name  string
		setup func(*env)
		key   string
		want  any
	}{
		{"healthy", func(*env) {}, keyPrimaryProblem, ""},
		{"primary not ready", func(e *env) { crash(e.pods[pg1], 3) }, keyPrimaryProblem, "the primary pg-1 is not ready"},
		{"primary gone", func(e *env) { delete(e.pods, pg1) }, keyPrimaryProblem, "the primary pg-1 has no pod"},
		{"failover that hangs", func(e *env) { e.set("pending", "status", "targetPrimary") }, keyPrimaryProblem,
			"the primary moves from pg-1 to pending"},
		{"full disk", func(e *env) { e.set("Not enough disk space", "status", "phase") }, keyBlocked, true},
		{"an upgrade", func(e *env) { e.set("Upgrading cluster", "status", "phase") }, keyBlocked, false},
		{"nobody to promote", func(e *env) {
			e.set([]any{cond("NoPromotableInstance", "True", "OnlyDivergedInstances")}, "status", "conditions")
		}, keyBlocked, true},
		{"archiving", func(e *env) {
			e.set([]any{cond("ContinuousArchiving", "False", "ContinuousArchivingFailing")}, "status", "conditions")
		}, "archivingProblem", "ContinuousArchivingFailing: m"},
		{"backup", func(e *env) {
			e.set([]any{cond("LastBackupSucceeded", "False", "LastBackupFailed")}, "status", "conditions")
		}, "backupProblem", "LastBackupFailed: m"},
	} {
		e := newEnv(t)
		c.setup(e)
		got := e.targets(t, e.start(t).clusterStates)
		if len(got) != 1 || got[0][c.key] != c.want {
			t.Errorf("%s: got %+v, want %s=%v", c.name, got, c.key, c.want)
		}
	}
	e := newEnv(t)
	e.set("on", "metadata", "annotations", "cnpg.io/hibernation")
	if got := e.targets(t, e.start(t).clusterStates); len(got) != 0 {
		t.Errorf("a hibernated cluster is listed: %+v", got)
	}
}

func act(name, reason string, dryRun bool) sdk.ActRequest {
	req := sdk.ActRequest{Target: sdk.Target{Kind: kindPod, Namespace: ns, Name: name}, DryRun: dryRun}
	if reason != "" {
		req.Params = map[string]string{ParamReason: reason}
	}
	return req
}

// operator makes the fake API server act as the operator does: once a pod
// has the mark it is replaced.
func (e *env) operator() {
	e.kube.PrependReactor("patch", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		pa := a.(k8stesting.PatchActionImpl)
		if len(pa.PatchOptions.DryRun) == 0 && strings.Contains(string(pa.Patch), `"true"`) {
			next := instance(pa.Name)
			next.UID = "new"
			_ = e.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("pods"), next, ns)
			return true, next, nil
		}
		return false, nil, nil
	})
}

const marked = `patch pg-2 {"metadata":{"uid":"uid-pg-2","annotations":{"alpha.cnpg.io/unrecoverable":"true"}}}`

func TestRecreate(t *testing.T) {
	for reason, setup := range map[string]func(*env){
		ClassOutdated: func(e *env) { e.log = every("walreceiver", "FATAL", removed) },
		ClassDiverged: func(e *env) { e.log = every("startup", "LOG", badLink) },
		ClassDamaged:  func(e *env) { crash(e.pods[pg2], 4); e.log = line(time.Minute, "startup", "PANIC", noCheck) },
	} {
		e := newEnv(t)
		setup(e)
		p := e.start(t)
		e.operator()
		msg, err := p.recreate(context.Background(), act(pg2, reason, true))
		if err != nil || !strings.Contains(msg, "would") || len(e.writes()) != 0 {
			t.Errorf("%s, dry run: %q %v %v", reason, msg, err, e.writes())
		}
		// The fake API server does not know dry run: start over.
		p = e.start(t)
		e.operator()
		// A human approved another reason than the one that is there now.
		for _, not := range []string{ClassOutdated, ClassDiverged, ClassDamaged, "", "any"} {
			if not == reason {
				continue
			}
			if msg, err := p.recreate(context.Background(), act(pg2, not, false)); err == nil {
				t.Errorf("%s: went ahead for %q: %s", reason, not, msg)
			}
		}
		if w := e.writes(); len(w) != 0 {
			t.Errorf("%s: wrote %v", reason, w)
		}
		msg, err = p.recreate(context.Background(), act(pg2, reason, false))
		if err != nil || len(e.writes()) != 1 || e.writes()[0] != marked {
			t.Errorf("%s: %q %v %v", reason, msg, err, e.writes())
		}
	}
}

// TestRecreateNotTakenUp: the mark must not stay when the operator does
// nothing, also when the step's own time is over.
func TestRecreateNotTakenUp(t *testing.T) {
	for _, limit := range []time.Duration{time.Minute, 50 * time.Millisecond} {
		e := newEnv(t)
		e.log = every("walreceiver", "FATAL", removed)
		p := e.start(t)
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		_, err := p.recreate(ctx, act(pg2, ClassOutdated, false))
		cancel()
		if err == nil || !strings.Contains(err.Error(), "did not take up") {
			t.Errorf("error %v", err)
		}
		pod, err := e.kube.CoreV1().Pods(ns).Get(context.Background(), pg2, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := pod.Annotations[unrecoverable]; ok || len(e.writes()) != 2 {
			t.Errorf("the mark is still there: %v, writes %v", pod.Annotations, e.writes())
		}
	}
}

func TestRestart(t *testing.T) {
	e := newEnv(t)
	p := e.start(t)
	msg, err := p.restart(context.Background(), act(pg2, "", true))
	if err != nil || !strings.Contains(msg, "would") || len(e.writes()) != 0 {
		t.Errorf("dry run: %q %v %v", msg, err, e.writes())
	}
	// The fake API server does not know dry run: start over.
	p = e.start(t)
	if _, err = p.restart(context.Background(), act(pg2, "", false)); err != nil || len(e.writes()) != 1 || e.writes()[0] != "delete pg-2" {
		t.Errorf("%v %v", err, e.writes())
	}
	for name, setup := range map[string]func(*env){
		"outdated":    func(e *env) { e.log = every("walreceiver", "FATAL", removed) },
		"crashing":    func(e *env) { crash(e.pods[pg2], 4) },
		"starting":    func(e *env) { e.status[pg2] = []any{startingUp} },
		"unreachable": func(e *env) { e.status[pg2] = []any{nil} },
	} {
		e := newEnv(t)
		setup(e)
		if msg, err := e.start(t).restart(context.Background(), act(pg2, "", false)); err == nil || len(e.writes()) != 0 {
			t.Errorf("%s: %q %v", name, msg, e.writes())
		}
	}
}

// TestRefusals: whatever is wrong or unknown around the replica, both
// actions leave it alone, in dry run too.
func TestRefusals(t *testing.T) {
	annotate := func(e *env, name string) { e.pods[name].Annotations = map[string]string{unrecoverable: "true"} }
	for _, c := range []struct {
		name   string
		target string
		setup  func(*env)
		want   string
	}{
		{"the primary", pg1, nil, "it is the primary"},
		{"the coming primary", pg2, func(e *env) { e.set(pg2, "status", "targetPrimary") }, "it is the primary"},
		{"a healthy replica", pg3, nil, "not broken"},
		{"back again", pg2, func(e *env) { e.status[pg1] = []any{primaryStatus(pg2, pg3)} }, "not broken"},
		{"back at the last moment", pg2, func(e *env) {
			e.status[pg1] = []any{primaryStatus(pg3), primaryStatus(pg3), primaryStatus(pg2, pg3)}
		}, "gets WAL from the primary again"},
		{"a pod that says it is a primary", pg2, func(e *env) { e.status[pg2] = []any{primaryStatus()} }, "says it is a primary"},
		{"a switchover", pg2, func(e *env) { e.set(pg3, "status", "targetPrimary") }, "the primary moves"},
		{noPrimary, pg2, func(e *env) { e.set("", "status", "currentPrimary") }, noPrimary},
		{"primary not ready", pg2, func(e *env) { crash(e.pods[pg1], 3) }, "is not ready"},
		{"primary's server down", pg2, func(e *env) { e.status[pg1] = []any{"shutting down"} }, "the server is down"},
		{"primary gives no answer", pg2, func(e *env) { e.status[pg1] = []any{nil} }, "status 503"},
		{"primary is none", pg2, func(e *env) { e.status[pg1] = []any{replicaStatus("0/9000000")} }, noPrimary},
		{"primary restarts", pg2, func(e *env) {
			e.status[pg1] = []any{with(primaryStatus(pg3), "mightBeUnavailable", true)}
		}, "not steady"},
		{"primary of another system", pg2, func(e *env) { e.status[pg1] = []any{with(primaryStatus(pg3), keySystemID, "1")} },
			"primary's system ID"},
		{"replica of another system", pg2, func(e *env) { e.status[pg2] = []any{with(replicaStatus(replayed), keySystemID, "1")} },
			"replica's system ID"},
		{"paused replay", pg2, func(e *env) { e.status[pg2] = []any{with(replicaStatus(replayed), "replayPaused", true)} }, "paused"},
		{"an upgrade", pg2, func(e *env) { e.set("Upgrading cluster", "status", "phase") }, "Upgrading cluster"},
		{"an unknown phase", pg2, func(e *env) { e.set("", "status", "phase") }, "phase"},
		{"a single instance", pg2, func(e *env) { e.set(int64(1), "spec", "instances") }, "single instance"},
		{hibernated, pg2, func(e *env) { e.set("on", "metadata", "annotations", "cnpg.io/hibernation") }, hibernated},
		{"reconciliation off", pg2, func(e *env) { e.set("disabled", "metadata", "annotations", "cnpg.io/reconciliationLoop") }, "disabled"},
		{stateFenced, pg2, func(e *env) { e.set(`["pg-2"]`, "metadata", "annotations", "cnpg.io/fencedInstances") }, stateFenced},
		{"all fenced", pg2, func(e *env) { e.set(`["*"]`, "metadata", "annotations", "cnpg.io/fencedInstances") }, stateFenced},
		{"a replica cluster", pg2, func(e *env) { e.set(map[string]any{"primary": other, "source": other}, "spec", "replica") },
			"replica of another cluster"},
		{"another one is made again", pg2, func(e *env) { annotate(e, pg3) }, "pg-3 is being replaced"},
		{"another one is new", pg2, func(e *env) { e.pods[pg3].Status.Phase = corev1.PodPending }, "pg-3 is being replaced"},
		{"marked already", pg2, func(e *env) { annotate(e, pg2) }, "already marked"},
		{"not of a Cluster", pg2, func(e *env) { e.pods[pg2].OwnerReferences = nil }, "does not belong"},
		{"no such pod", "pg-9", nil, "no instance"},
	} {
		for _, dry := range []bool{false, true} {
			for action, reason := range map[string]string{ActionRestartReplica: "", ActionRecreateReplica: ClassOutdated} {
				e := newEnv(t)
				if action == ActionRecreateReplica {
					e.log = every("walreceiver", "FATAL", removed)
				}
				if c.setup != nil {
					c.setup(e)
				}
				p := e.start(t)
				run := p.restart
				if action == ActionRecreateReplica {
					run = p.recreate
				}
				msg, err := run(context.Background(), act(c.target, reason, dry))
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("%s, %s: %q, error %v, want %q", c.name, action, msg, err, c.want)
				}
				if w := e.writes(); len(w) != 0 {
					t.Errorf("%s, %s: wrote %v", c.name, action, w)
				}
			}
		}
	}
	e := newEnv(t)
	e.log = every("walreceiver", "FATAL", removed)
	for _, v := range []string{"1.27.0", "1.28.1", "", "x"} {
		e.status[pg1] = []any{with(primaryStatus(pg3), "instanceManagerVersion", v)}
		if _, err := e.start(t).recreate(context.Background(), act(pg2, ClassOutdated, false)); err == nil || len(e.writes()) != 0 {
			t.Errorf("version %q: %v", v, e.writes())
		}
	}
	p := e.start(t)
	p.Namespaces = []string{other}
	if _, err := p.restart(context.Background(), act(pg2, "", false)); err == nil {
		t.Error("acted in a namespace it does not look after")
	}
}

// TestServe calls the plugin as the controller does.
func TestServe(t *testing.T) {
	e := newEnv(t)
	e.log = every("walreceiver", "FATAL", removed)
	_, client := plugintest.Serve(t, e.start(t).SDK("test"))
	d, err := client.Describe(context.Background(), nil)
	if err != nil || len(d.GetProbes()) != 2 || len(d.GetActions()) != 2 {
		t.Fatalf("%v %v", d, err)
	}
}

func TestLSN(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"1/0", "0/FFFFFFFF", true}, {"0/06000060", "0/6000060", false}, {"0/5", "0/6", false}, {"", "0/1", false}, {"0/2", "x", false}} {
		if got := past(c.a, c.b); got != c.want {
			t.Errorf("past(%q, %q) = %v", c.a, c.b, got)
		}
	}
}
