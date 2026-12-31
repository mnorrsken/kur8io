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
	"fmt"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// The OVN-Kubernetes rules, on the OKD lab (make test-fault-okd). The lab has
// one node, so its ovnkube-node pod and the control plane run side by side.

const (
	ovnHealthCheck   = "cni-ovn-node-health"
	ovnNotReadyCheck = "cni-ovn-node-not-ready"
	ovnLeaderCheck   = "cni-ovn-control-plane-no-leader"
	ovsCheck         = "cni-ovn-vswitchd-down"
	ovnNodeLabel     = "ovnkube-node"
	ovnControlLabel  = "ovnkube-control-plane"
	ovnCNIFile       = "/run/multus/cni/net.d/10-ovn-kubernetes.conf"
)

// ovnPod returns the only pod with the app label, once it is ready.
func ovnPod(ctx context.Context, t *testing.T, app string) *corev1.Pod {
	t.Helper()
	var pod corev1.Pod
	eventually(t, app+" ready", 5*time.Minute, func() (bool, string) {
		var pods corev1.PodList
		if err := env.Client.List(ctx, &pods, client.InNamespace(ovnNamespace), client.MatchingLabels{"app": app}); err != nil {
			return false, err.Error()
		}
		if len(pods.Items) != 1 || pods.Items[0].DeletionTimestamp != nil {
			return false, fmt.Sprintf("%d pods, or one that ends", len(pods.Items))
		}
		pod = pods.Items[0]
		for _, c := range pod.Status.Conditions {
			if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
				return true, pod.Name
			}
		}
		return false, pod.Name + " not ready"
	})
	return &pod
}

// freezeCommand is freeze for the process whose command line matches the
// regular expression: on the lab, ovnkube-node and the control plane both run
// a process named ovnkube. The pattern must not match itself, or it freezes
// the sudo that runs pkill.
func freezeCommand(t *testing.T, node, pattern string) {
	t.Helper()
	if pids := strings.Fields(nodeExec(t, node, "pgrep", "-f", "--", pattern)); len(pids) != 1 {
		t.Fatalf("%s matches the processes %v; want one", pattern, pids)
	}
	nodeExec(t, node, "pkill", "-STOP", "-f", "--", pattern)
	t.Cleanup(func() { _, _ = onNode(node, "pkill", "-CONT", "-f", "--", pattern) })
}

// freezeContainer freezes the whole container that process runs in, through
// its cgroup. SIGSTOP does not do for northd: OKD runs it under a shell with
// job control, which sees its child stop and exits, and the kubelet then
// starts the container again. A daemon that really hangs tells its shell
// nothing.
func freezeContainer(t *testing.T, node, process string) {
	t.Helper()
	file := nodeExec(t, node, "sh", "-c",
		"echo /sys/fs/cgroup$(cut -d: -f3 /proc/$(pgrep -x "+process+")/cgroup)/cgroup.freeze")
	nodeExec(t, node, "sh", "-c", "echo 1 > "+file)
	t.Cleanup(func() { _, _ = onNode(node, "sh", "-c", "[ ! -e "+file+" ] || echo 0 > "+file) })
}

// ovnRepaired waits for find's incident to propose runbook, checks that
// nothing was restarted before the approval, approves, and waits until the
// repair is verified and old is replaced.
func ovnRepaired(ctx context.Context, t *testing.T, find func() *kur8iov1alpha1.KuratioIncident, runbook string,
	old *corev1.Pod, timeout time.Duration) *kur8iov1alpha1.KuratioIncident {
	t.Helper()
	rem := awaitingApproval(ctx, t, find, runbook, time.Now(), timeout)
	inc := find()
	t.Logf("evidence: %v", inc.Status.Evidence)
	var p corev1.Pod
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(old), &p); err != nil || p.UID != old.UID || p.DeletionTimestamp != nil {
		t.Fatalf("%s was restarted without an approval (%v)", old.Name, err)
	}
	approve(ctx, t, rem)
	if phase := remediationEnds(ctx, t, rem); phase != kur8iov1alpha1.RemediationSucceeded {
		t.Fatalf("remediation %s: %+v %v", phase, rem.Status.Steps, rem.Status.Conditions)
	}
	if now := ovnPod(ctx, t, old.Labels["app"]); now.UID == old.UID {
		t.Fatalf("%s was not replaced", old.Name)
	}
	return inc
}

// ovnDaemonHung freezes one of the node's OVN daemons. The pod stays ready,
// or keeps running, and nothing in OKD restarts it; the plugin's NodeHealth
// probe names the part, and Kuratio restarts the pod once that is approved.
func ovnDaemonHung(t *testing.T, freeze func(node string), problem string) {
	t.Helper()
	needCNI(t, cniOVN)
	ctx := context.Background()
	defer dump(t)
	node := env.ControlPlanes[0]
	pod := ovnPod(ctx, t, ovnNodeLabel)
	shortCooldown(t, "cni-restart-ovnkube-node")

	freeze(node)
	find := func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, ovnHealthCheck, node) }
	inc := ovnRepaired(ctx, t, find, "cni-restart-ovnkube-node", pod, 12*time.Minute)
	if got := evidence(inc, "problems"); !strings.Contains(got, problem) {
		t.Fatalf("problems %q; want %s", got, problem)
	}
}

// TestOVNNorthdHung: northd no longer copies the northbound database to the
// southbound one, and does not answer. ovnkube waits for it when it collects
// the daemons' metrics, so that page hangs.
func TestOVNNorthdHung(t *testing.T) {
	ovnDaemonHung(t, func(node string) { freezeContainer(t, node, "ovn-northd") }, "ovn-daemons")
}

// TestOVNControllerHung: ovn-controller no longer programs OVS, and does not
// answer ovnkube either.
func TestOVNControllerHung(t *testing.T) {
	ovnDaemonHung(t, func(node string) { freeze(t, node, "ovn-controller") }, "ovn-daemons")
}

// TestOVNKubeHung: ovnkube itself hangs, and with it the metrics the plugin
// reads.
func TestOVNKubeHung(t *testing.T) {
	ovnDaemonHung(t, func(node string) { freezeCommand(t, node, "ovnkube .*[-]-init-node ") }, "ovnkube")
}

// TestOVNNodeNotReady removes the node's OVN CNI configuration. Only the
// pod's readiness sees that; ovnkube writes the file when it starts.
func TestOVNNodeNotReady(t *testing.T) {
	needCNI(t, cniOVN)
	ctx := context.Background()
	defer dump(t)
	node := env.ControlPlanes[0]
	pod := ovnPod(ctx, t, ovnNodeLabel)

	const backup = "/root/kur8io-fault-ovn.bak"
	nodeExec(t, node, "cp", ovnCNIFile, backup)
	nodeExec(t, node, "rm", ovnCNIFile)
	t.Cleanup(func() {
		_, _ = onNode(node, "sh", "-c", "[ -e "+ovnCNIFile+" ] || cp "+backup+" "+ovnCNIFile+"; rm -f "+backup)
	})
	find := func() *kur8iov1alpha1.KuratioIncident {
		var list kur8iov1alpha1.KuratioIncidentList
		if err := env.Client.List(ctx, &list); err != nil {
			return nil
		}
		for i := range list.Items {
			if inc := &list.Items[i]; inc.Spec.CheckRef == ovnNotReadyCheck && inc.Spec.Target.Name == pod.Name {
				return inc
			}
		}
		return nil
	}
	ovnRepaired(ctx, t, find, "cni-restart-ovnkube-node-not-ready", pod, 12*time.Minute)
	nodeExec(t, node, "test", "-s", ovnCNIFile)
	eventually(t, "node ready", 3*time.Minute, func() (bool, string) {
		ready := nodeReady(ctx, node)
		return ready, readyWord(ready)
	})
}

// TestOVNControlPlaneNoLeader freezes the control plane's ovnkube, the only
// one: nobody renews the Lease. After the approved restart a new pod does.
func TestOVNControlPlaneNoLeader(t *testing.T) {
	needCNI(t, cniOVN)
	ctx := context.Background()
	defer dump(t)
	node := env.ControlPlanes[0]
	pod := ovnPod(ctx, t, ovnControlLabel)

	freezeCommand(t, node, "ovnkube .*[-]-init-cluster-manager ")
	find := func() *kur8iov1alpha1.KuratioIncident {
		return incidentForTarget(ctx, ovnLeaderCheck, "ovn-kubernetes-master")
	}
	ovnRepaired(ctx, t, find, "cni-restart-ovnkube-control-plane", pod, 12*time.Minute)
	var lease coordinationv1.Lease
	if err := env.Client.Get(ctx, client.ObjectKey{Namespace: ovnNamespace, Name: "ovn-kubernetes-master"}, &lease); err != nil {
		t.Fatal(err)
	}
	if h := lease.Spec.HolderIdentity; h == nil || *h == pod.Name {
		t.Fatalf("the Lease's holder is still %s", pod.Name)
	}
}

// TestOVSDown stops ovs-vswitchd. That is only reported: nothing is
// restarted. OVS carries the node's own address, so the test may not reach
// the node or the API meanwhile. A timer on the node starts OVS again. Keep
// this test the last one.
func TestOVSDown(t *testing.T) {
	needCNI(t, cniOVN)
	ctx := context.Background()
	defer dump(t)
	node := env.ControlPlanes[0]
	pod := ovnPod(ctx, t, ovnNodeLabel)

	const down = 4 * time.Minute
	nodeExec(t, node, "systemd-run", "--unit=kur8io-fault-ovs", fmt.Sprintf("--on-active=%d", int(down.Seconds())),
		"systemctl", "start", "ovs-vswitchd.service")
	stopped := time.Now()
	// In the background on the node: the answer may never come back.
	nodeExec(t, node, "systemd-run", "--unit=kur8io-fault-ovs-stop", "--on-active=2", "systemctl", "stop", "ovs-vswitchd.service")

	// The incident ends Undiagnosed while OVS is down. If the API could not
	// be reached then, its history still says so.
	var inc *kur8iov1alpha1.KuratioIncident
	eventually(t, "OVS incident Undiagnosed", down+6*time.Minute, func() (bool, string) {
		if inc = incidentFor(ctx, ovsCheck, node); inc == nil {
			return false, "no incident yet"
		}
		for _, h := range inc.Status.History {
			if h.Phase == kur8iov1alpha1.IncidentUndiagnosed {
				return true, fmt.Sprintf("after %s", h.Time.Sub(stopped).Round(time.Second))
			}
		}
		return false, string(inc.Status.Phase)
	})
	if inc.Status.RemediationRef != "" {
		t.Fatalf("remediation %s for a detect-only rule", inc.Status.RemediationRef)
	}
	waitCleared(t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, ovsCheck, node) }, down+6*time.Minute)
	if state := nodeExec(t, node, "systemctl", "is-active", "ovs-vswitchd.service"); state != "active" {
		t.Fatalf("ovs-vswitchd is %s", state)
	}
	if now := ovnPod(ctx, t, ovnNodeLabel); now.UID != pod.UID {
		t.Fatalf("%s was restarted", pod.Name)
	}
}
