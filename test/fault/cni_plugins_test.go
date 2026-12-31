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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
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

	find := func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, ciliumHealthCheck, node) }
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
	var stuck *kur8iov1alpha1.KuratioIncident
	eventually(t, "sandbox incident", 2*time.Minute, func() (bool, string) {
		var list kur8iov1alpha1.KuratioIncidentList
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
		var r kur8iov1alpha1.KuratioRemediation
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

// blockHealthPort makes the kubelet's probes of a host-network pod on node
// fail, while the process itself keeps working. The returned function takes
// the block away; it is also gone at the end of the test.
func blockHealthPort(t *testing.T, node, port string) func() {
	t.Helper()
	rule := []string{"INPUT", "-i", "lo", "-p", "tcp", "--dport", port, "-j", "REJECT"}
	nodeExec(t, node, append([]string{"iptables", "-I"}, rule...)...)
	unblock := func() { _, _ = onNode(node, append([]string{"iptables", "-D"}, rule...)...) }
	t.Cleanup(unblock)
	return unblock
}

// podGone waits until pod is deleted.
func podGone(ctx context.Context, t *testing.T, pod *corev1.Pod, timeout time.Duration) {
	t.Helper()
	eventually(t, pod.Name+" deleted", timeout, func() (bool, string) {
		var p corev1.Pod
		err := env.Client.Get(ctx, client.ObjectKeyFromObject(pod), &p)
		return apierrors.IsNotFound(err), fmt.Sprintf("get: %v", err)
	})
}

// readySystemPod waits for a ready kube-system pod with a label that is not
// being deleted, on node if it is set, and returns it.
func readySystemPod(ctx context.Context, t *testing.T, labels client.MatchingLabels, node string) *corev1.Pod {
	t.Helper()
	var found *corev1.Pod
	eventually(t, "ready pod", 5*time.Minute, func() (bool, string) {
		var pods corev1.PodList
		if err := env.Client.List(ctx, &pods, client.InNamespace(metav1.NamespaceSystem), labels); err != nil {
			return false, err.Error()
		}
		for i := range pods.Items {
			p := &pods.Items[i]
			if p.DeletionTimestamp != nil || node != "" && p.Spec.NodeName != node {
				continue
			}
			for _, c := range p.Status.Conditions {
				if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
					found = p
					return true, p.Name
				}
			}
		}
		return false, "none"
	})
	return found
}

// TestCiliumAgentNotReady makes the readiness probe of a worker's Cilium
// agent fail while the agent still answers on its socket, so the plugin sees
// no fault: the rule on the pod's readiness restarts it.
func TestCiliumAgentNotReady(t *testing.T) {
	needTopology(t, "cilium")
	ctx := context.Background()
	defer dump(t)
	labels := client.MatchingLabels{"k8s-app": "cilium"}
	node := workerNode(ctx, t)
	agent := readySystemPod(ctx, t, labels, node)

	unblock := blockHealthPort(t, node, "9879")
	blocked := time.Now()
	podGone(ctx, t, agent, 9*time.Minute)
	unblock()
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident {
		return incidentForTarget(ctx, "cni-cilium-not-ready", agent.Name)
	}, blocked, 8*time.Minute)
	if rem.Spec.RunbookRef != "cni-restart-cilium-not-ready" {
		t.Fatalf("runbook %s ran; want cni-restart-cilium-not-ready", rem.Spec.RunbookRef)
	}
	readySystemPod(ctx, t, labels, node)
}

// TestCiliumOperatorNotReady does the same to the Cilium operator. Its
// restart is high risk: Kuratio leaves the pod alone until the remediation
// is approved.
func TestCiliumOperatorNotReady(t *testing.T) {
	needTopology(t, "cilium")
	ctx := context.Background()
	defer dump(t)
	labels := client.MatchingLabels{"io.cilium/app": "operator"}
	// The operator's liveness probe asks the same port and the chart has no
	// value for it: without this the kubelet restarts it after 30 seconds.
	operatorLiveness(ctx, t, 180)
	operator := readySystemPod(ctx, t, labels, "")

	unblock := blockHealthPort(t, operator.Spec.NodeName, "9234")
	blocked := time.Now()
	rem := awaitingApproval(ctx, t, func() *kur8iov1alpha1.KuratioIncident {
		return incidentForTarget(ctx, "cni-cilium-operator-not-ready", operator.Name)
	}, "cni-restart-cilium-operator", blocked, 9*time.Minute)
	// Long enough for the controller to act, if it wrongly would.
	time.Sleep(time.Minute)
	var p corev1.Pod
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(operator), &p); err != nil || p.UID != operator.UID ||
		p.DeletionTimestamp != nil {
		t.Fatalf("operator pod %s was touched before the approval: %v", operator.Name, err)
	}

	approve(ctx, t, rem)
	podGone(ctx, t, operator, 4*time.Minute)
	unblock()
	if phase := remediationEnds(ctx, t, rem); phase != kur8iov1alpha1.RemediationSucceeded {
		t.Fatalf("remediation %s: %+v", phase, rem.Status.Steps)
	}
	readySystemPod(ctx, t, labels, "")
}

// operatorLiveness sets how many times the Cilium operator's liveness probe
// may fail, waits for the rollout, and puts it back at the end of the test.
func operatorLiveness(ctx context.Context, t *testing.T, failures int32) {
	t.Helper()
	key := client.ObjectKey{Namespace: metav1.NamespaceSystem, Name: "cilium-operator"}
	set := func(n int32) (was int32, err error) {
		var d appsv1.Deployment
		if err := env.Client.Get(ctx, key, &d); err != nil {
			return 0, err
		}
		probe := d.Spec.Template.Spec.Containers[0].LivenessProbe
		if probe == nil {
			return 0, fmt.Errorf("%s has no liveness probe", key)
		}
		was = probe.FailureThreshold
		probe.FailureThreshold = n
		return was, env.Client.Update(ctx, &d)
	}
	was, err := set(failures)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = set(was) })
	eventually(t, "Cilium operator rolled out", 3*time.Minute, func() (bool, string) {
		var d appsv1.Deployment
		if err := env.Client.Get(ctx, key, &d); err != nil {
			return false, err.Error()
		}
		s := d.Status
		return s.ObservedGeneration == d.Generation && s.UpdatedReplicas == *d.Spec.Replicas &&
			s.Replicas == s.UpdatedReplicas && s.AvailableReplicas == s.UpdatedReplicas, fmt.Sprintf("%+v", s)
	})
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
	waitUndiagnosed(t, func() *kur8iov1alpha1.KuratioIncident {
		var list kur8iov1alpha1.KuratioIncidentList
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
	// A pod of an earlier test that still ends holds an address. Counted as
	// used, it would leave the range one short of full.
	eventually(t, "no pod of an earlier test on "+node, 3*time.Minute, func() (bool, string) {
		var pods corev1.PodList
		if err := env.Client.List(ctx, &pods, client.MatchingFields{"spec.nodeName": node}); err != nil {
			return false, err.Error()
		}
		for _, p := range pods.Items {
			if p.Namespace == metav1.NamespaceDefault || p.DeletionTimestamp != nil {
				return false, p.Namespace + "/" + p.Name + " is still there"
			}
		}
		return true, ""
	})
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
	waitUndiagnosed(t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, "cni-cilium-ipam-exhausted", node) },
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

// TestCiliumPolicyMapFull puts a NetworkPolicy with 300 addresses on a pod.
// The fault cluster's policy maps have room for 256, so Cilium cannot write
// the pod's rules. Kuratio reports the pod and the map, and restarts nothing.
func TestCiliumPolicyMapFull(t *testing.T) {
	needTopology(t, "cilium")
	ctx := context.Background()
	defer dump(t)
	const regeneration, pressure = "cni-cilium-endpoint-regeneration", "cni-cilium-map-pressure"
	quickCheck(t, regeneration)
	quickCheck(t, pressure)
	node, _ := ciliumWorker(ctx, t)
	apply(t, `
apiVersion: v1
kind: Pod
metadata: {name: kur8io-fault-policymap, namespace: default, labels: {app: kur8io-fault-policymap}}
spec: {nodeName: `+node+`, containers: [{name: pause, image: "registry.k8s.io/pause:3.10"}]}
`)
	eventually(t, "the pod runs", 2*time.Minute, func() (bool, string) {
		var p corev1.Pod
		err := env.Client.Get(ctx, client.ObjectKey{Namespace: metav1.NamespaceDefault, Name: "kur8io-fault-policymap"}, &p)
		return err == nil && p.Status.Phase == corev1.PodRunning, string(p.Status.Phase)
	})
	var blocks strings.Builder
	for i := range 300 {
		fmt.Fprintf(&blocks, "    - ipBlock: {cidr: 198.%d.%d.0/24}\n", 18+i/250, i%250)
	}
	apply(t, `
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: kur8io-fault-policymap, namespace: default}
spec:
  podSelector: {matchLabels: {app: kur8io-fault-policymap}}
  policyTypes: [Egress]
  egress:
  - to:
`+blocks.String())
	for check, want := range map[string]string{regeneration: "default/kur8io-fault-policymap", pressure: "cilium_policy"} {
		eventually(t, check+" reported", 5*time.Minute, func() (bool, string) {
			inc := incidentFor(ctx, check, node)
			if inc == nil {
				return false, "no incident yet"
			}
			return inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed && inc.Status.RemediationRef == "" &&
				strings.Contains(fmt.Sprint(inc.Status.Evidence), want), fmt.Sprintf("%s %v", inc.Status.Phase, inc.Status.Evidence)
		})
	}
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
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, "cni-flannel-backend", agent) },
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
// as a CNI does when the node's network is gone. Kuratio restarts k3s-agent.
// k3s starts its own Flannel without the code that sets the condition, so
// the test does the CNI's part and sets it back once k3s-agent is new.
func TestNetworkUnavailable(t *testing.T) {
	needTopology(t, topologyK3s)
	needCNI(t, "flannel")
	ctx := context.Background()
	defer dump(t)
	agent := k3sAgentNode(t)
	set := func(status corev1.ConditionStatus) error {
		n := corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: agent}}
		return env.Client.Status().Patch(ctx, &n, client.RawPatch(types.StrategicMergePatchType, fmt.Appendf(nil,
			`{"status":{"conditions":[{"type":"NetworkUnavailable","status":%q,"reason":"KuratioFaultTest","lastTransitionTime":%q}]}}`,
			status, time.Now().UTC().Format(time.RFC3339))))
	}
	pid := func() string {
		out, _ := onNode(agent, "systemctl", "show", "-P", "MainPID", "k3s-agent")
		return strings.TrimSpace(out)
	}
	before := pid()
	t.Cleanup(func() { _ = set(corev1.ConditionFalse) })
	if err := set(corev1.ConditionTrue); err != nil {
		t.Fatal(err)
	}
	made := time.Now()
	eventually(t, "k3s-agent restarted", 6*time.Minute, func() (bool, string) {
		now := pid()
		return now != "" && now != "0" && now != before, "MainPID " + before + ", now " + now
	})
	if err := set(corev1.ConditionFalse); err != nil {
		t.Fatal(err)
	}
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident {
		return incidentFor(ctx, "node-network-unavailable", agent)
	}, made, 4*time.Minute)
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

	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, staleCheck, node) },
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
