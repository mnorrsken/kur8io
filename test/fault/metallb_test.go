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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	// topologyNetworking is kind.yaml with MetalLB in its FRR-K8s mode,
	// Traefik with the Gateway API, and cert-manager.
	topologyNetworking = "networking"
	metallbNamespace   = "metallb-system"
	bgpNodeCheck       = "networking-bgp-node-lost-sessions"
	bgpRouterCheck     = "networking-bgp-router-down"
	frrImage           = "quay.io/frrouting/frr:10.6.2"
	kubeVIPImage       = "ghcr.io/kube-vip/kube-vip:v1.3.2"
	established        = "Established"
)

// apply creates the objects in doc and deletes them after the test. It tries
// for a while: MetalLB's webhook may not answer yet.
func apply(t *testing.T, doc string) {
	t.Helper()
	ctx := context.Background()
	dec := utilyaml.NewYAMLOrJSONDecoder(strings.NewReader(doc), 4096)
	for {
		u := &unstructured.Unstructured{}
		if err := dec.Decode(&u.Object); err != nil || len(u.Object) == 0 {
			return
		}
		eventually(t, "create "+u.GetKind()+" "+u.GetName(), 2*time.Minute, func() (bool, string) {
			err := env.Client.Create(ctx, u.DeepCopy())
			return err == nil, fmt.Sprint(err)
		})
		t.Cleanup(func() { _ = env.Client.Delete(ctx, u) })
	}
}

// podOn is the pod of namespace with the label on a node.
func podOn(ctx context.Context, t *testing.T, ns, key, value, node string) *corev1.Pod {
	t.Helper()
	var pods corev1.PodList
	if err := env.Client.List(ctx, &pods, client.InNamespace(ns), client.MatchingLabels{key: value}); err != nil {
		t.Fatal(err)
	}
	for i := range pods.Items {
		if pods.Items[i].Spec.NodeName == node && pods.Items[i].DeletionTimestamp == nil {
			return &pods.Items[i]
		}
	}
	t.Fatalf("no pod with %s=%s on %s", key, value, node)
	return nil
}

func replaced(ctx context.Context, old *corev1.Pod) bool {
	var p corev1.Pod
	return env.Client.Get(ctx, client.ObjectKeyFromObject(old), &p) != nil
}

// TestMetalLBSpeakerHung freezes a speaker. Its pod is not ready (the fault
// cluster has no liveness probe on it), and Kuratio restarts it.
func TestMetalLBSpeakerHung(t *testing.T) {
	needTopology(t, topologyNetworking)
	ctx := context.Background()
	defer dump(t)
	quickCheck(t, "networking-metallb-not-ready")
	node := env.Cluster + "-worker2"
	var old *corev1.Pod
	// A new speaker first waits for a Secret that the controller makes.
	eventually(t, "the speaker is ready", 5*time.Minute, func() (bool, string) {
		old = podOn(ctx, t, metallbNamespace, "component", "speaker", node)
		for _, c := range old.Status.Conditions {
			if c.Type == corev1.PodReady {
				return c.Status == corev1.ConditionTrue, c.Message
			}
		}
		return false, string(old.Status.Phase)
	})

	freeze(t, node, "speaker")
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident {
		return incidentIn(t, "networking-metallb-not-ready", metallbNamespace, old.Name)
	}, time.Now(), 8*time.Minute)
	if rem.Spec.RunbookRef != "networking-restart-metallb-pod" {
		t.Fatalf("runbook %s ran", rem.Spec.RunbookRef)
	}
	if !replaced(ctx, old) {
		t.Fatalf("%s is still there", old.Name)
	}
}

// TestMetalLBAddresses: a full pool, a pool without an advertisement and a
// peer whose password is missing. Kuratio reports each and names it, and
// says nothing about the Service that works.
func TestMetalLBAddresses(t *testing.T) {
	needTopology(t, topologyNetworking)
	defer dump(t)
	const ns = "kube-system"
	for _, c := range []string{"networking-service-no-address", "networking-service-not-announced", "networking-metallb-config-invalid"} {
		quickCheck(t, c)
	}
	service := func(name, pool string) string {
		return fmt.Sprintf(`
apiVersion: v1
kind: Service
metadata: {name: %s, namespace: %s, annotations: {metallb.io/address-pool: %s}}
spec: {type: LoadBalancer, selector: {k8s-app: kube-dns}, ports: [{port: 53, protocol: UDP}]}
---`, name, ns, pool)
	}
	apply(t, `
apiVersion: metallb.io/v1beta1
kind: IPAddressPool
metadata: {name: small, namespace: metallb-system}
spec: {addresses: [10.200.0.1/32], autoAssign: false}
---
apiVersion: metallb.io/v1beta1
kind: L2Advertisement
metadata: {name: small, namespace: metallb-system}
spec: {ipAddressPools: [small]}
---
apiVersion: metallb.io/v1beta1
kind: IPAddressPool
metadata: {name: quiet, namespace: metallb-system}
spec: {addresses: [10.201.0.1/32], autoAssign: false}
---`+service("lb-works", "small"))
	eventually(t, "the first Service has the address", 2*time.Minute, func() (bool, string) {
		var s corev1.Service
		err := env.Client.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "lb-works"}, &s)
		return err == nil && len(s.Status.LoadBalancer.Ingress) == 1, fmt.Sprint(s.Status, err)
	})
	apply(t, service("lb-full", "small")+service("lb-quiet", "quiet"))
	reported(t, "networking-service-no-address", ns, "lb-full", "small", 4*time.Minute)
	reported(t, "networking-service-not-announced", ns, "lb-quiet", "10.201.0.1", 4*time.Minute)

	apply(t, `
apiVersion: metallb.io/v1beta2
kind: BGPPeer
metadata: {name: no-password, namespace: metallb-system}
spec: {myASN: 64501, peerASN: 64500, peerAddress: 192.0.2.1, passwordSecret: {name: missing}}`)
	reported(t, "networking-metallb-config-invalid", "", metallbNamespace, "no-password", 4*time.Minute)
	for _, c := range []string{"networking-service-no-address", "networking-service-not-announced"} {
		if inc := incidentIn(t, c, ns, "lb-works"); inc != nil {
			t.Fatalf("%s for a Service that works: %v", c, inc.Status.Evidence)
		}
	}
}

// TestBGPSessions: MetalLB has BGP sessions to a router next to the kind
// nodes. On one node the session is shut down inside FRR: Kuratio restarts
// that node's routing pod, and the session comes back. Then the router
// itself goes away: that is one report, and no pod is restarted.
func TestBGPSessions(t *testing.T) {
	needTopology(t, topologyNetworking)
	ctx := context.Background()
	defer dump(t)
	router, ip := startRouter(t)
	apply(t, fmt.Sprintf(`
apiVersion: metallb.io/v1beta2
kind: BGPPeer
metadata: {name: router, namespace: metallb-system}
spec: {myASN: 64501, peerASN: 64500, peerAddress: %s, holdTime: 9s, keepaliveTime: 3s}`, ip))
	// frr-k8s writes the states only about every two minutes.
	sessions := func(want int) func() (bool, string) {
		return func() (bool, string) {
			up, all := bgpUp(ctx, t)
			return up == want && all == 3, fmt.Sprintf("%d of %d up", up, all)
		}
	}
	eventually(t, "all sessions up", 6*time.Minute, sessions(3))

	node := env.Cluster + "-worker"
	old := podOn(ctx, t, metallbNamespace, "app", "frr-k8s", node)
	if out, err := run("kubectl", "--context", env.Context, "-n", metallbNamespace, "exec", old.Name, "-c", "frr", "--",
		"vtysh", "-c", "conf t", "-c", "router bgp 64501", "-c", "neighbor "+ip+" shutdown"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, bgpNodeCheck, node) }, time.Now(),
		20*time.Minute)
	if rem.Spec.RunbookRef != "networking-restart-routing-pod" || !replaced(ctx, old) {
		t.Fatalf("runbook %s ran; the old pod is gone: %t", rem.Spec.RunbookRef, replaced(ctx, old))
	}
	eventually(t, "all sessions up again", 3*time.Minute, sessions(3))

	quickCheck(t, bgpRouterCheck)
	pods := map[string]*corev1.Pod{}
	for _, n := range []string{"-worker", "-worker2", "-control-plane"} {
		pods[n] = podOn(ctx, t, metallbNamespace, "app", "frr-k8s", env.Cluster+n)
	}
	if out, err := run("docker", "rm", "-f", router); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	reported(t, bgpRouterCheck, "", metallbNamespace, ip, 8*time.Minute)
	// Longer than the node check waits: it must not take this for a fault
	// of the nodes.
	time.Sleep(6 * time.Minute)
	for n, p := range pods {
		if replaced(ctx, p) {
			t.Errorf("the routing pod on %s was restarted, but the router is down", n)
		}
	}
}

// TestFRRConfigNotApplied gives FRR on one node a line that it does not
// know. frr-k8s cannot load the configuration, and Kuratio reports the node.
func TestFRRConfigNotApplied(t *testing.T) {
	needTopology(t, topologyNetworking)
	ctx := context.Background()
	defer dump(t)
	const check = "networking-frr-config-not-applied"
	quickCheck(t, check)
	node, other := env.Cluster+"-worker", env.Cluster+"-worker2"
	old := podOn(ctx, t, metallbNamespace, "app", "frr-k8s", node)
	apply(t, `
apiVersion: frrk8s.metallb.io/v1beta1
kind: FRRConfiguration
metadata: {name: kur8io-fault, namespace: metallb-system}
spec:
  nodeSelector: {matchLabels: {kubernetes.io/hostname: `+node+`}}
  raw: {rawConfig: "no such line in frr"}`)
	inc := waitUndiagnosed(t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, check, node) }, time.Now(), 8*time.Minute)
	t.Logf("evidence: %v", inc.Status.Evidence)
	if inc := incidentForTarget(ctx, check, other); inc != nil {
		t.Fatalf("%s is reported too: %v", other, inc.Status.Evidence)
	}
	if replaced(ctx, old) {
		t.Fatal("the routing pod was restarted")
	}
}

// bgpUp counts the sessions that are up, and all of them.
func bgpUp(ctx context.Context, t *testing.T) (up, all int) {
	t.Helper()
	list := &unstructured.UnstructuredList{}
	list.SetAPIVersion("frrk8s.metallb.io/v1beta1")
	list.SetKind("BGPSessionStateList")
	if err := env.Client.List(ctx, list); err != nil {
		t.Fatal(err)
	}
	for _, s := range list.Items {
		if st, _, _ := unstructured.NestedString(s.Object, "status", "bgpStatus"); st == established {
			up++
		}
	}
	return up, len(list.Items)
}

// startRouter runs FRR in a container on kind's network. It takes a BGP
// session from any node. It returns the container and its address.
func startRouter(t *testing.T) (name, ip string) {
	t.Helper()
	dir, name := t.TempDir(), env.Cluster+"-router"
	for file, text := range map[string]string{
		"daemons":    "bgpd=yes\nvtysh_enable=yes\nzebra_options=\"-A 127.0.0.1\"\nbgpd_options=\"-A 127.0.0.1\"\n",
		"vtysh.conf": "",
		"frr.conf": `frr defaults traditional
router bgp 64500
 bgp router-id 10.255.255.1
 no bgp ebgp-requires-policy
 no bgp default ipv4-unicast
 neighbor NODES peer-group
 neighbor NODES remote-as 64501
 bgp listen range 0.0.0.0/0 peer-group NODES
 address-family ipv4 unicast
  neighbor NODES activate
 exit-address-family
`} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = run("docker", "rm", "-f", name) })
	// Copied, not mounted: the container changes the owner of its files.
	for _, args := range [][]string{
		{"create", "--name", name, "--network", "kind", "--privileged", frrImage},
		{"cp", dir + "/.", name + ":/etc/frr"},
		{"start", name},
	} {
		if out, err := run("docker", args...); err != nil {
			t.Fatalf("docker %v: %v: %s", args, err, out)
		}
	}
	out, err := run("docker", "inspect", "-f", "{{.NetworkSettings.Networks.kind.IPAddress}}", name)
	if err != nil || strings.TrimSpace(out) == "" {
		t.Fatalf("the router's address: %v: %s", err, out)
	}
	return name, strings.TrimSpace(out)
}

// TestKubeVIPHung freezes kube-vip on the only control plane. Nobody renews
// the Lease of the virtual IP, and Kuratio restarts its pod.
func TestKubeVIPHung(t *testing.T) {
	needTopology(t, topologyNetworking)
	ctx := context.Background()
	defer dump(t)
	quickCheck(t, "networking-kube-vip-no-leader")
	node := env.ControlPlanes[0]
	apply(t, `
apiVersion: v1
kind: ServiceAccount
metadata: {name: kube-vip, namespace: kube-system}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: kur8io-fault-kube-vip}
rules:
  - {apiGroups: [""], resources: [services, nodes, endpoints], verbs: [list, get, watch]}
  - {apiGroups: [coordination.k8s.io], resources: [leases], verbs: [list, get, watch, update, create]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: kur8io-fault-kube-vip}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: kur8io-fault-kube-vip}
subjects: [{kind: ServiceAccount, name: kube-vip, namespace: kube-system}]
---
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: kube-vip-ds, namespace: kube-system}
spec:
  selector: {matchLabels: {app.kubernetes.io/name: kube-vip-ds}}
  template:
    metadata: {labels: {app.kubernetes.io/name: kube-vip-ds}}
    spec:
      serviceAccountName: kube-vip
      hostNetwork: true
      nodeSelector: {node-role.kubernetes.io/control-plane: ""}
      tolerations: [{operator: Exists}]
      containers:
        - name: kube-vip
          image: `+kubeVIPImage+`
          args: [manager]
          securityContext: {capabilities: {add: [NET_ADMIN, NET_RAW]}}
          env:
            - {name: vip_arp, value: "true"}
            - {name: port, value: "6443"}
            - {name: vip_nodename, valueFrom: {fieldRef: {fieldPath: spec.nodeName}}}
            - {name: vip_interface, value: lo}
            - {name: vip_subnet, value: "32"}
            - {name: cp_enable, value: "true"}
            - {name: cp_namespace, value: kube-system}
            - {name: vip_leaderelection, value: "true"}
            - {name: vip_leasename, value: plndr-cp-lock}
            - {name: address, value: 10.255.0.1}
`)
	fresh := func() (bool, string) { return leaseFresh(ctx, "plndr-cp-lock") }
	eventually(t, "kube-vip holds the virtual IP", 4*time.Minute, fresh)
	old := podOn(ctx, t, "kube-system", "app.kubernetes.io/name", "kube-vip-ds", node)

	freeze(t, node, "kube-vip")
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident {
		return incidentForTarget(ctx, "networking-kube-vip-no-leader", "plndr-cp-lock")
	}, time.Now(), 10*time.Minute)
	if rem.Spec.RunbookRef != "networking-restart-kube-vip" || !replaced(ctx, old) {
		t.Fatalf("runbook %s ran; the old pod is gone: %t", rem.Spec.RunbookRef, replaced(ctx, old))
	}
	eventually(t, "the virtual IP is held again", time.Minute, fresh)
}
