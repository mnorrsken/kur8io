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
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// The CNI plugins' rules: Cilium on kind (make test-fault-cilium) and on the
// k3s lab installed with Cilium, Flannel on the k3s lab, host-local on kind
// (kindnet) and on the k3s lab (Flannel).

const (
	ciliumHealthCheck = "cni-cilium-agent-health"
	sandboxCheck      = "cni-pod-sandbox-failing"
	staleCheck        = "cni-host-local-stale"
)

// ciliumWorker returns a worker node and its Cilium agent pod.
func ciliumWorker(ctx context.Context, t *testing.T) (string, *corev1.Pod) {
	t.Helper()
	node := workerNode(ctx, t)
	var pods corev1.PodList
	if err := env.Client.List(ctx, &pods, client.InNamespace(metav1.NamespaceSystem),
		client.MatchingLabels{"k8s-app": "cilium"}); err != nil {
		t.Fatal(err)
	}
	for i := range pods.Items {
		if pods.Items[i].Spec.NodeName == node {
			return node, &pods.Items[i]
		}
	}
	t.Fatalf("no Cilium agent pod on %s", node)
	return "", nil
}

// freeze stops a process on a node with SIGSTOP and resumes it at the end
// of the test, if it is still there.
func freeze(t *testing.T, node, process string) {
	t.Helper()
	nodeExec(t, node, "pkill", "-STOP", "-x", process)
	t.Cleanup(func() { _, _ = onNode(node, "pkill", "-CONT", "-x", process) })
}

// TestCiliumAgentHung freezes the Cilium agent on a worker. Its pod still
// looks ready for a while (the fault cluster's liveness probe waits 30
// minutes), but the agent no longer answers on its socket: the plugin's
// AgentHealth probe says so and Kuratio restarts the pod. A pod scheduled on
// the node meanwhile is stuck on sandbox creation; Kuratio does not recreate
// it while the node's CNI incident is open, and it starts once the agent is
// back.
func TestCiliumAgentHung(t *testing.T) {
	needCNI(t, "cilium")
	ctx := context.Background()
	defer dump(t)
	node, agent := ciliumWorker(ctx, t)

	freeze(t, node, "cilium-agent")
	frozen := time.Now()
	deploy := stuckDeployment(ctx, t, "kur8io-fault-sandbox", node)

	find := func() *kur8iov1alpha1.Incident { return incidentFor(ctx, ciliumHealthCheck, node) }
	rem := waitRemediated(ctx, t, find, frozen, 8*time.Minute)
	if rem.Spec.RunbookRef != "cni-restart-cilium-agent" {
		t.Fatalf("runbook %s ran; want cni-restart-cilium-agent", rem.Spec.RunbookRef)
	}
	eventually(t, "agent pod replaced", 3*time.Minute, func() (bool, string) {
		var p corev1.Pod
		err := env.Client.Get(ctx, client.ObjectKeyFromObject(agent), &p)
		return err != nil, "old pod still there"
	})

	// The stuck pod got its incident on the node, and starts now.
	var podName string
	eventually(t, "stuck pod running", 5*time.Minute, func() (bool, string) {
		var pods corev1.PodList
		if err := env.Client.List(ctx, &pods, client.InNamespace(deploy.Namespace),
			client.MatchingLabels(deploy.Spec.Selector.MatchLabels)); err != nil || len(pods.Items) == 0 {
			return false, fmt.Sprintf("no pod: %v", err)
		}
		podName = pods.Items[0].Name
		return pods.Items[0].Status.Phase == corev1.PodRunning, string(pods.Items[0].Status.Phase)
	})
	var stuck *kur8iov1alpha1.Incident
	eventually(t, "sandbox incident", 2*time.Minute, func() (bool, string) {
		var list kur8iov1alpha1.IncidentList
		if err := env.Client.List(ctx, &list); err != nil {
			return false, err.Error()
		}
		for i := range list.Items {
			inc := &list.Items[i]
			if inc.Spec.CheckRef == sandboxCheck && inc.Spec.Target.Namespace == deploy.Namespace {
				stuck = inc
				return true, inc.Spec.Target.Name
			}
		}
		return false, "none"
	})
	if stuck.Spec.Target.Kind != "Pod" || stuck.Spec.NodeName != node {
		t.Fatalf("sandbox incident %s: target %+v, node %q; want a Pod on %s", stuck.Name, stuck.Spec.Target,
			stuck.Spec.NodeName, node)
	}
	// A recreation, if one was tried, did not delete the pod while the
	// agent was down: it was skipped by its precondition.
	if ref := stuck.Status.RemediationRef; ref != "" {
		var r kur8iov1alpha1.Remediation
		if err := env.Client.Get(ctx, client.ObjectKey{Name: ref}, &r); err != nil {
			t.Fatal(err)
		}
		for _, s := range r.Status.Steps {
			if s.Phase != kur8iov1alpha1.StepSkipped && s.StartTime != nil && s.StartTime.Time.Before(rem.Status.CompletionTime.Time) {
				t.Fatalf("pod recreated while the CNI incident was open: %+v", s)
			}
		}
	}
	t.Logf("pod %s on %s is running", podName, node)
}

// stuckDeployment makes a one-pod Deployment on node, deleted at the end of
// the test.
func stuckDeployment(ctx context.Context, t *testing.T, name, node string) *appsv1.Deployment {
	t.Helper()
	labels := map[string]string{"app": name}
	one := int32(1)
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: metav1.NamespaceDefault},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					NodeName:   node,
					Containers: []corev1.Container{{Name: "pause", Image: "registry.k8s.io/pause:3.10"}},
				},
			},
		},
	}
	if err := env.Client.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = env.Client.Delete(context.Background(), d, client.PropagationPolicy(metav1.DeletePropagationForeground))
	})
	return d
}

// TestCiliumNodeUnreachable drops cilium-health's probes from one node to
// another. Kuratio reports it and leaves it to a human: the cause is
// between the nodes.
func TestCiliumNodeUnreachable(t *testing.T) {
	needCNI(t, "cilium")
	ctx := context.Background()
	defer dump(t)
	node, _ := ciliumWorker(ctx, t)
	// cilium-health probes ICMP and HTTP on 4240, to the node and to its
	// health endpoint.
	rules := [][]string{
		{"INPUT", "-p", "icmp", "-j", "DROP"},
		{"INPUT", "-p", "tcp", "--dport", "4240", "-j", "DROP"},
		{"FORWARD", "-p", "tcp", "--dport", "4240", "-j", "DROP"},
		{"FORWARD", "-p", "icmp", "-j", "DROP"},
	}
	for _, r := range rules {
		nodeExec(t, node, append([]string{"iptables", "-I"}, r...)...)
		t.Cleanup(func() { _, _ = onNode(node, append([]string{"iptables", "-D"}, r...)...) })
	}
	dropped := time.Now()
	// The other nodes see this one unreachable.
	waitUndiagnosed(t, func() *kur8iov1alpha1.Incident {
		var list kur8iov1alpha1.IncidentList
		if err := env.Client.List(ctx, &list); err != nil {
			return nil
		}
		for i := range list.Items {
			inc := &list.Items[i]
			if inc.Spec.CheckRef == "cni-cilium-node-connectivity" && inc.Spec.NodeName != node &&
				strings.Contains(evidence(inc, "unreachable-nodes")+evidence(inc, "unreachable-pods-on"), node) {
				return inc
			}
		}
		return nil
	}, dropped, 12*time.Minute)
}

// TestCiliumIPAMExhausted fills a worker's pod range: the fault cluster
// gives each node a /28.
func TestCiliumIPAMExhausted(t *testing.T) {
	needTopology(t, "cilium")
	ctx := context.Background()
	defer dump(t)
	node, _ := ciliumWorker(ctx, t)
	used, capacity := ciliumIPAM(t, node)
	labels := map[string]string{"app": "kur8io-fault-fill"}
	n := int32(capacity - used)
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "kur8io-fault-fill", Namespace: metav1.NamespaceDefault},
		Spec: appsv1.DeploymentSpec{
			Replicas: &n,
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{NodeName: node,
					Containers: []corev1.Container{{Name: "pause", Image: "registry.k8s.io/pause:3.10"}}},
			},
		},
	}
	if err := env.Client.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = env.Client.Delete(context.Background(), d, client.PropagationPolicy(metav1.DeletePropagationForeground))
	})
	filled := time.Now()
	waitUndiagnosed(t, func() *kur8iov1alpha1.Incident { return incidentFor(ctx, "cni-cilium-ipam-exhausted", node) },
		filled, 10*time.Minute)
}

var ipamStatus = regexp.MustCompile(`IPv4: (\d+)/(\d+) allocated`)

// ciliumIPAM asks the node's Cilium agent how many of its pod addresses
// are in use.
func ciliumIPAM(t *testing.T, node string) (used, capacity int) {
	t.Helper()
	out := nodeExec(t, node, "curl", "-s", "--unix-socket", "/var/run/cilium/cilium.sock", "http://localhost/v1/healthz")
	m := ipamStatus.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no IPAM status in %.300s", out)
	}
	used, _ = strconv.Atoi(m[1])
	capacity, _ = strconv.Atoi(m[2])
	return used, capacity
}

// TestFlannelInterfaceDown takes flannel.1 down on a k3s agent: pods there
// lose the other nodes. The Flannel plugin sees it, and Kuratio restarts
// k3s-agent, which brings Flannel's interface back.
func TestFlannelInterfaceDown(t *testing.T) {
	needTopology(t, topologyK3s)
	needCNI(t, "flannel")
	ctx := context.Background()
	defer dump(t)
	agent := k3sAgentNode(t)
	nodeExec(t, agent, "ip", "link", "set", "flannel.1", "down")
	t.Cleanup(func() { _, _ = onNode(agent, "ip", "link", "set", "flannel.1", "up") })
	down := time.Now()
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.Incident { return incidentFor(ctx, "cni-flannel-backend", agent) },
		down, 8*time.Minute)
	if rem.Spec.RunbookRef != "cni-restart-k3s-agent" {
		t.Fatalf("runbook %s ran; want cni-restart-k3s-agent", rem.Spec.RunbookRef)
	}
	eventually(t, "flannel.1 up", 2*time.Minute, func() (bool, string) {
		out, err := onNode(agent, "cat", "/sys/class/net/flannel.1/flags")
		if err != nil {
			return false, err.Error()
		}
		flags, err := strconv.ParseInt(strings.TrimSpace(out), 0, 64)
		return err == nil && flags&1 == 1, strings.TrimSpace(out)
	})
}

// TestNetworkUnavailable sets a k3s agent's NetworkUnavailable condition,
// as a CNI does when the node's network is gone. Restarting k3s-agent
// starts Flannel again, which sets it back to False.
func TestNetworkUnavailable(t *testing.T) {
	needTopology(t, topologyK3s)
	needCNI(t, "flannel")
	ctx := context.Background()
	defer dump(t)
	agent := k3sAgentNode(t)
	var n corev1.Node
	if err := env.Client.Get(ctx, client.ObjectKey{Name: agent}, &n); err != nil {
		t.Fatal(err)
	}
	set := false
	for i, c := range n.Status.Conditions {
		if c.Type == corev1.NodeNetworkUnavailable {
			n.Status.Conditions[i].Status, n.Status.Conditions[i].Reason = corev1.ConditionTrue, "KuratioFaultTest"
			n.Status.Conditions[i].LastTransitionTime = metav1.Now()
			set = true
		}
	}
	if !set {
		n.Status.Conditions = append(n.Status.Conditions, corev1.NodeCondition{Type: corev1.NodeNetworkUnavailable,
			Status: corev1.ConditionTrue, Reason: "KuratioFaultTest", LastTransitionTime: metav1.Now()})
	}
	if err := env.Client.Status().Update(ctx, &n); err != nil {
		t.Fatal(err)
	}
	made := time.Now()
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.Incident {
		return incidentFor(ctx, "node-network-unavailable", agent)
	}, made, 8*time.Minute)
	if rem.Spec.RunbookRef != "cni-restart-k3s-agent" {
		t.Fatalf("runbook %s ran; want cni-restart-k3s-agent", rem.Spec.RunbookRef)
	}
}

// TestHostLocalStaleIPs leaves host-local allocations of containers that
// never existed on a worker, older than 10 minutes, as a node that lost
// power does. Kuratio releases them and leaves the real ones alone.
func TestHostLocalStaleIPs(t *testing.T) {
	var node, dir string
	ctx := context.Background()
	switch {
	case env.CNI == "kindnet":
		node, dir = workerNode(ctx, t), "/run/cni-ipam-state/kindnet"
	case env.CNI == "flannel":
		node, dir = k3sAgentNode(t), "/var/lib/cni/networks/cbr0"
	default:
		t.Skipf("needs host-local IPAM (kindnet or Flannel); this cluster runs %s", env.CNI)
	}
	defer dump(t)
	// A pod on the pod network, so host-local has made its folder and
	// holds one real allocation (a worker may run host-network pods only).
	real := stuckDeployment(ctx, t, "hostlocal-real", node)
	if err := wait.PollUntilContextTimeout(ctx, 5*time.Second, 3*time.Minute, true,
		func(ctx context.Context) (bool, error) {
			var pods corev1.PodList
			err := env.Client.List(ctx, &pods, client.InNamespace(real.Namespace),
				client.MatchingLabels(real.Spec.Selector.MatchLabels))
			return err == nil && len(pods.Items) == 1 && pods.Items[0].Status.PodIP != "", nil
		}); err != nil {
		t.Fatalf("pod %s got no IP on %s: %v", real.Name, node, err)
	}
	before := nodeExec(t, node, "ls", dir)
	ip := freeAddress(t, node, dir)
	stale := dir + "/" + ip
	nodeExec(t, node, "sh", "-c", "printf 'deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef\\r\\neth0' > "+
		stale+" && touch -d '-20 minutes' "+stale)
	t.Cleanup(func() { _, _ = onNode(node, "rm", "-f", stale) })
	made := time.Now()

	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.Incident { return incidentFor(ctx, staleCheck, node) },
		made, 6*time.Minute)
	if rem.Spec.RunbookRef != "cni-release-stale-ips" {
		t.Fatalf("runbook %s ran; want cni-release-stale-ips", rem.Spec.RunbookRef)
	}
	if out, err := onNode(node, "test", "-e", stale); err == nil {
		t.Fatalf("%s is still there: %s", stale, out)
	}
	// The real allocations stay.
	for _, f := range strings.Fields(before) {
		if net := strings.Count(f, "."); net == 3 {
			nodeExec(t, node, "test", "-e", dir+"/"+f)
		}
	}
}

// freeAddress returns an address of the node's range that host-local has
// not handed out: the highest one of the /24 the existing files are in.
func freeAddress(t *testing.T, node, dir string) string {
	t.Helper()
	for _, f := range strings.Fields(nodeExec(t, node, "ls", dir)) {
		parts := strings.Split(f, ".")
		if len(parts) != 4 {
			continue
		}
		for last := 250; last > 200; last-- {
			ip := fmt.Sprintf("%s.%s.%s.%d", parts[0], parts[1], parts[2], last)
			if _, err := onNode(node, "test", "-e", dir+"/"+ip); err != nil {
				return ip
			}
		}
	}
	t.Fatalf("no allocation in %s to take the range from", dir)
	return ""
}
