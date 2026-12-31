//go:build fault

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

package fault

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/plugins/ceph"
)

// The Ceph rules (charts/kur8io/rules/storage/ceph.yaml) on the k3s lab,
// where the ansible playbook installs Rook-Ceph: six OSDs on two nodes,
// three copies on different OSDs, min_size 2.

const (
	cephHealthCheck = "storage-ceph-health"
	cephDaemonCheck = "storage-ceph-daemon-down"
	cephFullCheck   = "storage-ceph-pool-near-full"
	cephPGsCheck    = "storage-ceph-pgs-stuck"
	cephRunbook     = "storage-ceph-restart-daemon"
	cephPool        = "replicapool"
	healthOK        = "HEALTH_OK"
)

// needCeph skips the test without Rook-Ceph, and waits until Ceph is
// healthy: what an earlier test broke must have healed.
func needCeph(t *testing.T) {
	t.Helper()
	if !env.Ceph {
		t.Skip("needs Rook-Ceph")
	}
	eventually(t, "Ceph healthy", 10*time.Minute, func() (bool, string) {
		out, err := cephTool("ceph", "health")
		return err == nil && strings.HasPrefix(out, healthOK), out
	})
}

// cephTool runs a command in Rook's toolbox pod.
func cephTool(args ...string) (string, error) {
	return run("kubectl", append([]string{"--context", env.Context, "-n", ceph.DefaultNamespace, "exec",
		"deploy/rook-ceph-tools", "--"}, args...)...)
}

func cephMust(t *testing.T, args ...string) string {
	t.Helper()
	out, err := cephTool(args...)
	if err != nil {
		t.Fatalf("%v: %v: %s", args, err, out)
	}
	return out
}

// daemonPods are the pods of the OSDs or monitors ("osd", "mon") on node.
func daemonPods(ctx context.Context, t *testing.T, typ, node string) []corev1.Pod {
	t.Helper()
	var list corev1.PodList
	if err := env.Client.List(ctx, &list, client.InNamespace(ceph.DefaultNamespace),
		client.MatchingLabels{"app": "rook-ceph-" + typ}); err != nil {
		t.Fatal(err)
	}
	var out []corev1.Pod
	for _, p := range list.Items {
		if p.Spec.NodeName == node && p.DeletionTimestamp == nil {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		t.Fatalf("no %s pod on %s", typ, node)
	}
	return out
}

// deploymentOf is the name of a daemon's Deployment, the incident's target.
func deploymentOf(p *corev1.Pod) string {
	return p.Labels["app"] + "-" + p.Labels["ceph_daemon_id"]
}

// crashDaemon kills the daemon of this one pod again and again, until the
// test ends: its container crash-loops, and only a new pod runs. The pod is
// told by its UID in the process's cgroup.
func crashDaemon(t *testing.T, p *corev1.Pod) {
	t.Helper()
	unit := "kur8io-fault-" + p.Name
	process := "ceph-" + strings.TrimPrefix(p.Labels["app"], "rook-ceph-")
	script := fmt.Sprintf("while :; do for p in $(pgrep -x %s); do "+
		"tr _ - < /proc/$p/cgroup | grep -q %s && kill -9 $p; done; sleep 1; done", process, p.UID)
	nodeExec(t, p.Spec.NodeName, "systemd-run", "--collect", "--unit="+unit, "sh", "-c", script)
	t.Cleanup(func() { _, _ = onNode(p.Spec.NodeName, "systemctl", "stop", unit) })
}

// podUID returns the UID of the daemon's current pod, or "".
func podUID(ctx context.Context, p *corev1.Pod) types.UID {
	var list corev1.PodList
	if err := env.Client.List(ctx, &list, client.InNamespace(p.Namespace), client.MatchingLabels{
		"app": p.Labels["app"], "ceph_daemon_id": p.Labels["ceph_daemon_id"]}); err != nil {
		return ""
	}
	for _, x := range list.Items {
		if x.DeletionTimestamp == nil {
			return x.UID
		}
	}
	return ""
}

// TestCephOSDCrashed: an OSD crash-loops on a worker. Every placement group
// still has two copies, so Kuratio restarts its pod, and the OSD is up again.
func TestCephOSDCrashed(t *testing.T) { testDaemonCrashed(t, "osd") }

// TestCephMonitorCrashed: the same for one monitor of three.
func TestCephMonitorCrashed(t *testing.T) { testDaemonCrashed(t, "mon") }

func testDaemonCrashed(t *testing.T, typ string) {
	needCeph(t)
	ctx := context.Background()
	defer dump(t)
	pod := &daemonPods(ctx, t, typ, k3sAgentNode(t))[0]
	target := deploymentOf(pod)
	crashDaemon(t, pod)
	crashed := time.Now()

	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, cephDaemonCheck, target) },
		crashed, 15*time.Minute)
	if rem.Spec.RunbookRef != cephRunbook {
		t.Fatalf("runbook %s ran", rem.Spec.RunbookRef)
	}
	if uid := podUID(ctx, pod); uid == pod.UID || uid == "" {
		t.Fatalf("the pod of %s is %q, was %q; want a new one", target, uid, pod.UID)
	}
	eventually(t, "Ceph healthy again", 5*time.Minute, func() (bool, string) {
		out, err := cephTool("ceph", "health", "detail")
		return err == nil && strings.HasPrefix(out, healthOK), out
	})
}

// TestCephDegradedBackend: two OSDs crash-loop, and some placement groups
// have one copy left, below min_size. Kuratio reports the OSDs, the health
// and the placement groups, and restarts nothing: neither on its own, nor
// when a human's dry run asks the plugin directly.
func TestCephDegradedBackend(t *testing.T) {
	needCeph(t)
	ctx := context.Background()
	defer dump(t)
	pods := daemonPods(ctx, t, "osd", k3sAgentNode(t))
	if len(pods) < 2 {
		t.Fatalf("%d OSDs on the agent node; want 2", len(pods))
	}
	pods = pods[:2]
	// After 10 minutes Ceph would copy the data elsewhere, and could then do
	// without these OSDs.
	cephMust(t, "ceph", "osd", "set", "noout")
	t.Cleanup(func() { _, _ = cephTool("ceph", "osd", "unset", "noout") })
	start := time.Now()
	for i := range pods {
		crashDaemon(t, &pods[i])
	}
	untouched := func() {
		t.Helper()
		for i := range pods {
			if uid := podUID(ctx, &pods[i]); uid != pods[i].UID {
				t.Fatalf("%s was replaced on a degraded backend", pods[i].Name)
			}
			if inc := incidentForTarget(ctx, cephDaemonCheck, deploymentOf(&pods[i])); inc != nil &&
				inc.Status.FaultPresent && inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed && inc.Status.RemediationRef != "" {
				t.Fatalf("%s has remediation %s", inc.Name, inc.Status.RemediationRef)
			}
		}
	}
	undiagnosed := func(check, target string, since time.Time) func() (bool, string) {
		return func() (bool, string) {
			untouched()
			inc := incidentForTarget(ctx, check, target)
			if inc == nil || !inc.Status.FaultPresent || inc.Status.LastSeenTime.Time.Before(since) {
				return false, "no incident yet"
			}
			return inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed,
				fmt.Sprintf("%s after %s: %v", inc.Status.Phase, time.Since(since).Round(time.Second), inc.Status.Evidence)
		}
	}
	for i := range pods {
		eventually(t, deploymentOf(&pods[i])+" reported", 12*time.Minute,
			undiagnosed(cephDaemonCheck, deploymentOf(&pods[i]), start))
	}

	// The plugin refuses by itself too.
	inc := incidentForTarget(ctx, cephDaemonCheck, deploymentOf(&pods[0]))
	var rb kur8iov1alpha1.KuratioRunbook
	if err := env.Client.Get(ctx, client.ObjectKey{Name: cephRunbook}, &rb); err != nil {
		t.Fatal(err)
	}
	rem := &kur8iov1alpha1.KuratioRemediation{Name: "kur8io-fault-ceph-dry-run", Spec: kur8iov1alpha1.RemediationSpec{
		IncidentRef: inc.Name, RunbookRef: rb.Name, RunbookGeneration: rb.Generation, Risk: rb.Spec.Risk,
		Target: inc.Spec.Target, NodeName: inc.Spec.NodeName, DryRun: true}}
	if err := env.Client.Create(ctx, rem); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(context.Background(), rem) })
	eventually(t, "dry run refused", 5*time.Minute, func() (bool, string) {
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(rem), rem); err != nil {
			return false, err.Error()
		}
		msg := fmt.Sprintf("%s %+v %v", rem.Status.Phase, rem.Status.Steps, rem.Status.Conditions)
		if rem.Status.Phase == kur8iov1alpha1.RemediationSucceeded {
			t.Fatalf("the plugin would restart an OSD: %s", msg)
		}
		return rem.Status.Phase == kur8iov1alpha1.RemediationFailed && strings.Contains(msg, "placement groups active"), msg
	})

	eventually(t, "health reported", 15*time.Minute, undiagnosed(cephHealthCheck, ceph.DefaultNamespace, start))
	eventually(t, "placement groups reported", 10*time.Minute, undiagnosed(cephPGsCheck, cephPool, start))
	untouched()
}

// TestCephPoolNearFull: a pool with little room left is reported, and
// nothing else happens. Instead of writing 20 GiB, the test writes some
// data and lowers the ratio at which Ceph calls an OSD full, which is what
// the pool's free room is counted to.
func TestCephPoolNearFull(t *testing.T) {
	needCeph(t)
	ctx := context.Background()
	defer dump(t)
	t.Cleanup(func() {
		_, _ = cephTool("ceph", "osd", "set-full-ratio", "0.95")
		_, _ = cephTool("rados", "-p", cephPool, "cleanup")
	})
	cephMust(t, "rados", "bench", "-p", cephPool, "30", "write", "-b", "4M", "-t", "4", "--no-cleanup",
		"--max-objects", "250")
	start := time.Now()
	used := func() float64 {
		var df struct {
			Pools []struct {
				Name  string `json:"name"`
				Stats struct {
					PercentUsed float64 `json:"percent_used"`
				} `json:"stats"`
			} `json:"pools"`
		}
		if err := json.Unmarshal([]byte(cephMust(t, "ceph", "df", "--format", "json")), &df); err != nil {
			t.Fatal(err)
		}
		for _, p := range df.Pools {
			if p.Name == cephPool {
				return p.Stats.PercentUsed * 100
			}
		}
		t.Fatalf("no pool %s", cephPool)
		return 0
	}
	for ratio := 0.30; used() < 82; ratio -= 0.01 {
		if ratio < 0.02 {
			t.Fatalf("the pool is %.0f%% used at the lowest full ratio", used())
		}
		cephMust(t, "ceph", "osd", "set-full-ratio", fmt.Sprintf("%.2f", ratio))
		time.Sleep(6 * time.Second)
	}
	t.Logf("%s is %.0f%% used", cephPool, used())
	eventually(t, "pool reported", 15*time.Minute, func() (bool, string) {
		inc := incidentForTarget(ctx, cephFullCheck, cephPool)
		if inc == nil {
			return false, "no incident yet"
		}
		if inc.Status.RemediationRef != "" {
			t.Fatalf("remediation %s for a full pool", inc.Status.RemediationRef)
		}
		return inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed,
			fmt.Sprintf("%s after %s: %v", inc.Status.Phase, time.Since(start).Round(time.Second), inc.Status.Evidence)
	})
}
