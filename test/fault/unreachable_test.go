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
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	fencing "github.com/mnorrsken/kur8io/internal/fence"
)

const (
	nodeUnreachableCheck = "node-unreachable"
	// movesName is a StatefulSet that starts on the node that is lost and may
	// run on others.
	movesName = "fault-moves"
)

// runOn makes the StatefulSet and waits until its pod runs on node.
func runOn(ctx context.Context, t *testing.T, node string) *corev1.Pod {
	t.Helper()
	labels := map[string]string{"app": movesName}
	soon := int64(5)
	sts := &appsv1.StatefulSet{Namespace: metav1.NamespaceDefault, Name: movesName, Spec: appsv1.StatefulSetSpec{
		Selector: &metav1.LabelSelector{MatchLabels: labels},
		Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: corev1.PodSpec{
			Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
				PreferredDuringSchedulingIgnoredDuringExecution: []corev1.PreferredSchedulingTerm{{Weight: 100,
					Preference: corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{{
						Key: corev1.LabelHostname, Operator: corev1.NodeSelectorOpIn, Values: []string{node}}}}}}}},
			Tolerations: []corev1.Toleration{{Key: corev1.TaintNodeUnreachable, Operator: corev1.TolerationOpExists,
				Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &soon}},
			Containers: []corev1.Container{{Name: "c", Image: "registry.k8s.io/pause:3.10"}},
		}}}}
	if err := env.Client.Create(ctx, sts); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(context.Background(), sts) })
	return waitMoved(ctx, t, func(n string) bool { return n == node }, 2*time.Minute)
}

// waitMoved waits until the StatefulSet's pod runs on a node that is right.
func waitMoved(ctx context.Context, t *testing.T, right func(node string) bool, timeout time.Duration) *corev1.Pod {
	t.Helper()
	var p corev1.Pod
	eventually(t, "the StatefulSet's pod runs", timeout, func() (bool, string) {
		if err := env.Client.Get(ctx, client.ObjectKey{Namespace: metav1.NamespaceDefault, Name: movesName + "-0"}, &p); err != nil {
			return false, err.Error()
		}
		return right(p.Spec.NodeName) && p.Status.Phase == corev1.PodRunning && p.DeletionTimestamp == nil,
			fmt.Sprintf("on %s, %s, deleted %v", p.Spec.NodeName, p.Status.Phase, p.DeletionTimestamp)
	})
	return &p
}

// outOfService returns the value of the node's out-of-service taint.
func outOfService(ctx context.Context, node string) (string, bool) {
	var n corev1.Node
	if err := env.Client.Get(ctx, client.ObjectKey{Name: node}, &n); err != nil {
		return err.Error(), false
	}
	i := slices.IndexFunc(n.Spec.Taints, func(t corev1.Taint) bool { return t.Key == corev1.TaintNodeOutOfService })
	if i < 0 {
		return "", false
	}
	return n.Spec.Taints[i].Value, true
}

// TestNodeOutOfService switches a worker off. The pod of a StatefulSet there
// stays, and no new one starts, until a human confirms that the node is off:
// Kuratio then marks it, the pod starts on another node, and the taint goes
// when the node is back.
func TestNodeOutOfService(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	node := env.Cluster + "-worker2"
	old := runOn(ctx, t, node)

	if out, err := run("docker", "stop", "-t", "5", node); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	stopped := time.Now()
	t.Cleanup(func() { _, _ = run("docker", "start", node) })

	find := func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, nodeUnreachableCheck, node) }
	var rem kur8iov1alpha1.KuratioRemediation
	eventually(t, "a remediation waits for approval", 10*time.Minute, func() (bool, string) {
		inc := find()
		if inc == nil || inc.Status.RemediationRef == "" {
			return false, "none yet"
		}
		if err := env.Client.Get(ctx, client.ObjectKey{Name: inc.Status.RemediationRef}, &rem); err != nil {
			return false, err.Error()
		}
		return rem.Status.Phase == kur8iov1alpha1.RemediationAwaitingApproval, fmt.Sprintf("%s after %s: %v",
			rem.Status.Phase, time.Since(stopped).Round(time.Second), inc.Status.Evidence)
	})
	// Nothing moves by itself.
	time.Sleep(30 * time.Second)
	var p corev1.Pod
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(old), &p); err != nil || p.UID != old.UID {
		t.Fatalf("the pod is not the one on the lost node: %v, %s on %s", err, p.UID, p.Spec.NodeName)
	}
	if v, ok := outOfService(ctx, node); ok {
		t.Fatalf("marked without approval: %s", v)
	}

	rem.Spec.Approval = kur8iov1alpha1.ApprovalApproved
	if err := env.Client.Update(ctx, &rem); err != nil {
		t.Fatal(err)
	}
	approved := time.Now()
	waitMoved(ctx, t, func(n string) bool { return n != node }, 3*time.Minute)
	t.Logf("the pod runs elsewhere %s after the approval", time.Since(approved).Round(time.Second))
	if v, ok := outOfService(ctx, node); !ok || v != kur8iov1alpha1.OutOfServiceTaintValue {
		t.Fatalf("out-of-service taint: %q, %t", v, ok)
	}
	waitRemediated(ctx, t, find, approved, 3*time.Minute)

	if out, err := run("docker", "start", node); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	eventually(t, "the taint is gone", 6*time.Minute, func() (bool, string) {
		v, ok := outOfService(ctx, node)
		return !ok && nodeReady(ctx, node), fmt.Sprintf("taint %q, node %s", v, readyWord(nodeReady(ctx, node)))
	})
}

// TestK3sFencing cuts a node off from the others, for good. Its watchdog
// resets it, Kuratio marks it without a human once that is certain, and the
// pod of a StatefulSet starts elsewhere. It needs a lab with three nodes.
func TestK3sFencing(t *testing.T) {
	needTopology(t, topologyK3s)
	if len(env.NodeIPs) < 3 {
		t.Skipf("fencing needs 3 nodes; the lab has %d", len(env.NodeIPs))
	}
	ctx := context.Background()
	defer dump(t)
	node := k3sAgentNode(t)
	for n := range env.NodeIPs {
		nodeExec(t, n, "modprobe", "softdog")
	}
	setFencing := func(on bool) {
		t.Helper()
		if out, err := run("helm", "--kube-context", env.Context, "upgrade", "kur8io", "../../charts/kur8io", "-n", namespace,
			"--reuse-values", "--set", fmt.Sprintf("agent.fencing.enabled=%t", on), "--wait", "--timeout", "5m"); err != nil {
			t.Errorf("%v: %s", err, out)
		}
	}
	// Runs after the node is back (cleanups run last first).
	t.Cleanup(func() { setFencing(false) })
	setFencing(true)
	eventually(t, "the node is fenced", 3*time.Minute, func() (bool, string) {
		var l coordinationv1.Lease
		if err := env.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: fencing.LeaseName(node)}, &l); err != nil {
			return false, err.Error()
		}
		r, err := fencing.Read(&l)
		return err == nil && r.Armed, fmt.Sprintf("%+v", r)
	})
	runOn(ctx, t, node)

	// A unit that starts at boot, so that the reset does not end it.
	rules := make([]string, 0, 2*len(env.NodeIPs))
	for n, ip := range env.NodeIPs {
		if n != node {
			rules = append(rules, "iptables -w -I INPUT -s "+ip+" -j DROP", "iptables -w -I OUTPUT -d "+ip+" -j DROP")
		}
	}
	const unit = "/etc/systemd/system/kur8io-fault-cut.service"
	boot := bootID(node)
	t.Cleanup(func() {
		_, _ = onNode(node, "sh", "-c", "systemctl disable kur8io-fault-cut; rm -f "+unit+"; "+strings.ReplaceAll(strings.Join(rules, "; "), " -I ", " -D "))
	})
	nodeExec(t, node, "sh", "-c", "printf '%s\\n' '[Unit]' 'Before=k3s-agent.service' '[Service]' 'Type=oneshot' "+
		"\"ExecStart=/bin/sh -c '"+strings.Join(rules, "; ")+"'\" '[Install]' 'WantedBy=multi-user.target' > "+unit+
		" && systemctl daemon-reload && systemctl enable --now kur8io-fault-cut")
	cut := time.Now()
	eventually(t, "the watchdog resets the node", 6*time.Minute, func() (bool, string) {
		if v, ok := outOfService(ctx, node); ok {
			t.Fatalf("marked before the reset: %s", v)
		}
		id := bootID(node)
		return id != "" && id != boot, "boot id " + id + " after " + time.Since(cut).Round(time.Second).String()
	})
	waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, nodeUnreachableCheck, node) }, cut, 15*time.Minute)
	waitMoved(ctx, t, func(n string) bool { return n != node }, 3*time.Minute)
}
