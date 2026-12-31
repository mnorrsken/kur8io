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

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	controlPlaneCrashLoopCheck = "control-plane-crash-loop"
	controlPlaneNoStartCheck   = "control-plane-cannot-start"
	kubeProxyCrashLoopCheck    = "kube-proxy-crash-loop"
	coreDNSCrashLoopCheck      = "dns-coredns-crash-loop"
	coreDNSReplicasCheck       = "dns-coredns-replicas-missing"
)

// waitUndiagnosed waits for find's incident to end Undiagnosed with no
// runbook matching, as a detect-only rule's incident does, and returns it.
func waitUndiagnosed(t *testing.T, find func() *kur8iov1alpha1.KuratioIncident, since time.Time,
	timeout time.Duration) *kur8iov1alpha1.KuratioIncident {
	t.Helper()
	var inc *kur8iov1alpha1.KuratioIncident
	eventually(t, "incident Undiagnosed", timeout, func() (bool, string) {
		inc = find()
		if inc == nil {
			return false, "no incident yet"
		}
		if inc.Status.RemediationRef != "" {
			t.Fatalf("remediation %s for a detect-only rule", inc.Status.RemediationRef)
		}
		return inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed,
			fmt.Sprintf("%s after %s", inc.Status.Phase, time.Since(since).Round(time.Second))
	})
	if inc.Status.UndiagnosedReason != kur8iov1alpha1.UndiagnosedNoMatch {
		t.Fatalf("undiagnosed reason %s; want %s", inc.Status.UndiagnosedReason, kur8iov1alpha1.UndiagnosedNoMatch)
	}
	t.Logf("evidence: %v", inc.Status.Evidence)
	return inc
}

// waitCleared waits until find's incident no longer has its fault.
func waitCleared(t *testing.T, find func() *kur8iov1alpha1.KuratioIncident, timeout time.Duration) {
	t.Helper()
	eventually(t, "fault cleared", timeout, func() (bool, string) {
		inc := find()
		if inc == nil {
			return false, "incident gone"
		}
		return !inc.Status.FaultPresent, fmt.Sprintf("fault present %v", inc.Status.FaultPresent)
	})
}

// evidence returns an incident's evidence entry, or "".
func evidence(inc *kur8iov1alpha1.KuratioIncident, name string) string {
	for _, e := range inc.Status.Evidence {
		if string(e.Name) == name {
			return e.Value
		}
	}
	return ""
}

// TestSchedulerCrashLoop gives the scheduler's static pod a flag it does not
// know, so it exits on every start.
func TestSchedulerCrashLoop(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	cp := env.ControlPlanes[0]
	manifest := "/etc/kubernetes/manifests/kube-scheduler.yaml"
	backup := "/root/kube-scheduler.yaml.orig"
	nodeExec(t, cp, "cp", manifest, backup)
	t.Cleanup(func() {
		_, _ = onNode(cp, "cp", backup, manifest)
		eventually(t, "kube-scheduler leads again", 4*time.Minute, func() (bool, string) {
			return leaseFresh(ctx, "kube-scheduler")
		})
	})
	nodeExec(t, cp, "sed", "-i", `s/^\(    - kube-scheduler\)$/\1\n    - --kur8io-fault-test=1/`, manifest)
	if out := nodeExec(t, cp, "grep", "-c", "kur8io-fault-test", manifest); out != "1" {
		t.Fatalf("the flag was not added to %s", manifest)
	}
	broken := time.Now()

	pod := "kube-scheduler-" + cp
	find := func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, controlPlaneCrashLoopCheck, pod) }
	inc := waitUndiagnosed(t, find, broken, 9*time.Minute)
	if !strings.Contains(evidence(inc, "last-exit"), "exit 1") {
		t.Fatalf("last-exit evidence %q; want exit 1", evidence(inc, "last-exit"))
	}

	nodeExec(t, cp, "cp", backup, manifest)
	waitCleared(t, find, 4*time.Minute)
}

// TestSchedulerImageMissing gives the scheduler's static pod an image that
// does not exist, so the kubelet never starts it.
func TestSchedulerImageMissing(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	cp := env.ControlPlanes[0]
	manifest := "/etc/kubernetes/manifests/kube-scheduler.yaml"
	backup := "/root/kube-scheduler.yaml.orig"
	image := "registry.invalid/kube-scheduler:kur8io-fault-test"
	nodeExec(t, cp, "cp", manifest, backup)
	t.Cleanup(func() {
		_, _ = onNode(cp, "cp", backup, manifest)
		eventually(t, "kube-scheduler leads again", 4*time.Minute, func() (bool, string) {
			return leaseFresh(ctx, "kube-scheduler")
		})
	})
	nodeExec(t, cp, "sed", "-i", "s#image: .*#image: "+image+"#", manifest)
	broken := time.Now()

	pod := "kube-scheduler-" + cp
	find := func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, controlPlaneNoStartCheck, pod) }
	inc := waitUndiagnosed(t, find, broken, 9*time.Minute)
	if got := evidence(inc, "waiting"); !strings.Contains(got, "Pull") {
		t.Fatalf("waiting evidence %q; want the failed pull", got)
	}
	if got := evidence(inc, "image"); got != image {
		t.Fatalf("image evidence %q; want %s", got, image)
	}
	if crash := incidentForTarget(ctx, controlPlaneCrashLoopCheck, pod); crash != nil && crash.Status.FaultPresent {
		t.Fatal("the crash-loop check sees this fault too")
	}

	nodeExec(t, cp, "cp", backup, manifest)
	waitCleared(t, find, 4*time.Minute)
}

// TestKubeProxyCrashLoop sets a proxy mode kube-proxy does not know and
// deletes the kube-proxy pod on a worker, so its new pod exits on every
// start. The old rules stay in place, so Services keep working.
func TestKubeProxyCrashLoop(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	var cm corev1.ConfigMap
	key := client.ObjectKey{Namespace: "kube-system", Name: "kube-proxy"}
	if err := env.Client.Get(ctx, key, &cm); err != nil {
		t.Fatal(err)
	}
	conf := cm.Data["config.conf"]
	if !strings.Contains(conf, "\nmode: ") {
		t.Fatalf("no mode in kube-proxy's config.conf:\n%s", conf)
	}
	worker := workerNode(ctx, t)
	restore := func() {
		var now corev1.ConfigMap
		if err := env.Client.Get(ctx, key, &now); err == nil && now.Data["config.conf"] != conf {
			now.Data["config.conf"] = conf
			_ = env.Client.Update(ctx, &now)
		}
	}
	t.Cleanup(func() {
		restore()
		if p := kubeProxyPod(ctx, t, worker); p != nil {
			_ = env.Client.Delete(ctx, p)
		}
	})
	lines := strings.Split(conf, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "mode: ") {
			lines[i] = `mode: "kur8io-fault-test"`
		}
	}
	cm.Data["config.conf"] = strings.Join(lines, "\n")
	if err := env.Client.Update(ctx, &cm); err != nil {
		t.Fatal(err)
	}
	old := kubeProxyPod(ctx, t, worker)
	if err := env.Client.Delete(ctx, old); err != nil {
		t.Fatal(err)
	}
	broken := time.Now()

	var pod string
	eventually(t, "a new kube-proxy pod on "+worker, 2*time.Minute, func() (bool, string) {
		p := kubeProxyPod(ctx, t, worker)
		if p == nil || p.UID == old.UID {
			return false, "old pod"
		}
		pod = p.Name
		return true, pod
	})
	find := func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, kubeProxyCrashLoopCheck, pod) }
	waitUndiagnosed(t, find, broken, 9*time.Minute)

	restore()
	if p := kubeProxyPod(ctx, t, worker); p != nil {
		if err := env.Client.Delete(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	waitCleared(t, find, 3*time.Minute)
}

// workerNode returns a node that is not a control plane.
func workerNode(ctx context.Context, t *testing.T) string {
	t.Helper()
	var nodes corev1.NodeList
	if err := env.Client.List(ctx, &nodes); err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes.Items {
		if _, cp := n.Labels["node-role.kubernetes.io/control-plane"]; !cp {
			return n.Name
		}
	}
	t.Fatal("no worker node")
	return ""
}

// kubeProxyPod returns the kube-proxy pod on a node that is not being
// deleted, or nil.
func kubeProxyPod(ctx context.Context, t *testing.T, node string) *corev1.Pod {
	t.Helper()
	var pods corev1.PodList
	if err := env.Client.List(ctx, &pods, client.InNamespace("kube-system"),
		client.MatchingLabels{"k8s-app": "kube-proxy"}); err != nil {
		t.Fatal(err)
	}
	for i := range pods.Items {
		if p := &pods.Items[i]; p.Spec.NodeName == node && p.DeletionTimestamp == nil {
			return p
		}
	}
	return nil
}

// TestCoreDNSForwardingLoop makes CoreDNS forward to itself. Its loop plugin
// finds the loop and exits, so every CoreDNS pod crash loops: one crash-loop
// incident per pod, and the Deployment has no replica available. Cluster
// DNS is down for the test.
func TestCoreDNSForwardingLoop(t *testing.T) {
	if env.Topology != "basic" && env.Topology != topologyK3s {
		t.Skipf("runs on the basic and k3s topologies; this run is %s", env.Topology)
	}
	ctx := context.Background()
	defer dump(t)
	var cm corev1.ConfigMap
	key := client.ObjectKey{Namespace: "kube-system", Name: "coredns"}
	if err := env.Client.Get(ctx, key, &cm); err != nil {
		t.Fatal(err)
	}
	corefile := cm.Data["Corefile"]
	if !strings.Contains(corefile, "forward . /etc/resolv.conf") || !strings.Contains(corefile, "loop") {
		t.Fatalf("the Corefile has no forward to /etc/resolv.conf or no loop plugin:\n%s", corefile)
	}
	var dep appsv1.Deployment
	if err := env.Client.Get(ctx, client.ObjectKey{Namespace: "kube-system", Name: "coredns"}, &dep); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		var now corev1.ConfigMap
		if err := env.Client.Get(ctx, key, &now); err == nil && now.Data["Corefile"] != corefile {
			now.Data["Corefile"] = corefile
			_ = env.Client.Update(ctx, &now)
		}
		// New pods read the restored Corefile at once.
		_ = env.Client.DeleteAllOf(ctx, &corev1.Pod{}, client.InNamespace("kube-system"),
			client.MatchingLabels{"k8s-app": "kube-dns"})
		eventually(t, "CoreDNS available again", 4*time.Minute, func() (bool, string) {
			var d appsv1.Deployment
			if err := env.Client.Get(ctx, client.ObjectKeyFromObject(&dep), &d); err != nil {
				return false, err.Error()
			}
			return d.Status.AvailableReplicas == *d.Spec.Replicas,
				fmt.Sprintf("%d of %d available", d.Status.AvailableReplicas, *d.Spec.Replicas)
		})
	})
	cm.Data["Corefile"] = strings.Replace(corefile, "forward . /etc/resolv.conf", "forward . 127.0.0.1:53", 1)
	if err := env.Client.Update(ctx, &cm); err != nil {
		t.Fatal(err)
	}
	// New pods read the new Corefile at once; running ones would wait for
	// the ConfigMap volume to sync and the reload plugin to notice.
	if err := env.Client.DeleteAllOf(ctx, &corev1.Pod{}, client.InNamespace("kube-system"),
		client.MatchingLabels{"k8s-app": "kube-dns"}); err != nil {
		t.Fatal(err)
	}
	broken := time.Now()

	var pod string
	eventually(t, "a CoreDNS pod in a crash loop", 4*time.Minute, func() (bool, string) {
		var pods corev1.PodList
		if err := env.Client.List(ctx, &pods, client.InNamespace("kube-system"),
			client.MatchingLabels{"k8s-app": "kube-dns"}); err != nil {
			return false, err.Error()
		}
		for _, p := range pods.Items {
			for _, c := range p.Status.ContainerStatuses {
				if c.State.Waiting != nil && c.State.Waiting.Reason == "CrashLoopBackOff" {
					pod = p.Name
					return true, pod
				}
			}
		}
		return false, fmt.Sprintf("%d pods, none held back yet", len(pods.Items))
	})
	waitUndiagnosed(t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, coreDNSCrashLoopCheck, pod) },
		broken, 9*time.Minute)
	waitUndiagnosed(t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, coreDNSReplicasCheck, dep.Name) },
		broken, 14*time.Minute)
}
