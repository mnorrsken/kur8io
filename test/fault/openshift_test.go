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
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// The rules for OpenShift's network on the OKD lab (make test-fault-okd).
// These tests break things through the API and in the pods of OVN-Kubernetes,
// Multus and the router; none of them needs SSH to the node.

const (
	eipCheck        = "networking-egressip-not-assigned"
	eipPartCheck    = "networking-egressip-partly-assigned"
	eipAppliedCheck = "networking-egressip-not-applied"
	portsCheck      = "cni-ovn-ports-out-of-sync"
	multusCheck     = "cni-multus-not-answering"
	refusedCheck    = "cni-multus-attachment-refused"
	osRouterCheck   = "networking-openshift-router-not-ready"
	egressLabel     = "k8s.ovn.org/egress-assignable"
	multusNamespace = "openshift-multus"
	routerNamespace = "openshift-ingress"
	routerLabel     = "ingresscontroller.operator.openshift.io/deployment-ingresscontroller"
)

// kubectl runs kubectl on the cluster and fails the test if it fails.
func kubectl(t *testing.T, args ...string) string {
	t.Helper()
	out, err := run("kubectl", append([]string{"--context", env.Context}, args...)...)
	if err != nil {
		t.Fatalf("kubectl %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(out)
}

// nbctl runs ovn-nbctl on the node's northbound database.
func nbctl(ctx context.Context, t *testing.T, args ...string) string {
	t.Helper()
	pod := ovnPod(ctx, t, ovnNodeLabel)
	return kubectl(t, append([]string{"-n", ovnNamespace, "exec", pod.Name, "-c", "nbdb", "--", "ovn-nbctl"}, args...)...)
}

// egressNode sets or removes the label that lets a node hold EgressIPs.
func egressNode(t *testing.T, node string, on bool) {
	t.Helper()
	label := egressLabel + "-"
	if on {
		label = egressLabel + "="
	}
	kubectl(t, "label", "node", node, label, "--overwrite")
}

// testNamespace makes a namespace for one test and waits until OpenShift has
// given it the user IDs its pods run as.
func testNamespace(ctx context.Context, t *testing.T, name string) {
	t.Helper()
	ns := &corev1.Namespace{Name: name, Labels: map[string]string{"kur8io-fault": name}}
	eventually(t, "namespace "+name, 2*time.Minute, func() (bool, string) {
		err := env.Client.Create(ctx, ns.DeepCopy())
		return err == nil, fmt.Sprint(err)
	})
	t.Cleanup(func() { _ = env.Client.Delete(ctx, ns) })
	eventually(t, "namespace "+name+" set up", 2*time.Minute, func() (bool, string) {
		if err := env.Client.Get(ctx, client.ObjectKey{Name: name}, ns); err != nil {
			return false, err.Error()
		}
		return ns.Annotations["openshift.io/sa.scc.uid-range"] != "", fmt.Sprint(ns.Annotations)
	})
}

// curlPod runs a pod with curl in namespace, from an image the node has.
func curlPod(ctx context.Context, t *testing.T, namespace string) *corev1.Pod {
	t.Helper()
	image := kubectl(t, "-n", multusNamespace, "get", "daemonset", "multus", "-o", "jsonpath={.spec.template.spec.containers[0].image}")
	apply(t, `
apiVersion: v1
kind: Pod
metadata: {name: web, namespace: `+namespace+`, labels: {app: web}}
spec:
  terminationGracePeriodSeconds: 1
  securityContext: {runAsNonRoot: true, seccompProfile: {type: RuntimeDefault}}
  containers:
  - name: c
    image: `+image+`
    command: [sleep, infinity]
    securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
`)
	kubectl(t, "-n", namespace, "wait", "--for=condition=Ready", "pod/web", "--timeout=2m")
	var pod corev1.Pod
	if err := env.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: "web"}, &pod); err != nil {
		t.Fatal(err)
	}
	return &pod
}

// outside starts a web server on this machine that answers with the address a
// request comes from, and returns a function that has the pod ask it.
func outside(t *testing.T, namespace, node string) func() string {
	t.Helper()
	conn, err := net.Dial("udp", net.JoinHostPort(env.NodeIPs[node], "9"))
	if err != nil {
		t.Fatal(err)
	}
	own := conn.LocalAddr().(*net.UDPAddr).IP
	_ = conn.Close()
	l, err := net.Listen("tcp", net.JoinHostPort(own.String(), "0"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		_, _ = fmt.Fprint(w, host)
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return func() string {
		out, err := run("kubectl", "--context", env.Context, "-n", namespace, "exec", "web", "--", "curl", "-s", "-m", "3",
			"http://"+l.Addr().String()+"/")
		if err != nil {
			return "nothing"
		}
		return strings.TrimSpace(out)
	}
}

// leavesWith waits until the pod's traffic leaves with the address.
func leavesWith(t *testing.T, source func() string, want string) {
	t.Helper()
	eventually(t, "traffic leaves with "+want, time.Minute, func() (bool, string) {
		got := source()
		return got == want, got
	})
}

// TestOpenShiftEgressIP goes through the two ways an EgressIP fails, and
// looks from outside which address the pod's traffic has. First no node may
// hold it. Then a node holds it, and the status stays like that, but OVN's
// database has the node's own address for the pod.
func TestOpenShiftEgressIP(t *testing.T) {
	needCNI(t, cniOVN)
	ctx := context.Background()
	defer dump(t)
	const ns = "kur8io-fault-egress"
	node := env.ControlPlanes[0]
	nodeIP, egressIP := env.NodeIPs[node], getenv("OKD_LAB_EGRESS_IP", "10.14.20.31")
	for _, c := range []string{eipCheck, eipPartCheck, eipAppliedCheck} {
		quickCheck(t, c)
	}
	shortCooldown(t, "networking-restart-ovnkube-node-egressip")
	egressNode(t, node, false)
	t.Cleanup(func() { egressNode(t, node, false) })
	testNamespace(ctx, t, ns)
	source := outside(t, ns, node)
	pod := curlPod(ctx, t, ns)
	apply(t, `
apiVersion: k8s.ovn.org/v1
kind: EgressIP
metadata: {name: kur8io-fault}
spec: {egressIPs: ["`+egressIP+`"], namespaceSelector: {matchLabels: {kur8io-fault: `+ns+`}}}
`)
	reported(t, eipCheck, "", "kur8io-fault", "no node has the label", 3*time.Minute)
	leavesWith(t, source, nodeIP)

	egressNode(t, node, true)
	cleared(t, eipCheck)
	leavesWith(t, source, egressIP)

	// The one node takes one address of an EgressIP.
	kubectl(t, "patch", "egressip", "kur8io-fault", "--type=merge", "-p",
		`{"spec":{"egressIPs":["`+egressIP+`","`+getenv("OKD_LAB_EGRESS_IP2", "10.14.20.32")+`"]}}`)
	reported(t, eipPartCheck, "", "kur8io-fault", "on "+node, 3*time.Minute)
	kubectl(t, "patch", "egressip", "kur8io-fault", "--type=merge", "-p", `{"spec":{"egressIPs":["`+egressIP+`"]}}`)
	cleared(t, eipPartCheck)
	leavesWith(t, source, egressIP)

	ovn := ovnPod(ctx, t, ovnNodeLabel)
	eventually(t, "the pod is old enough to be checked", 3*time.Minute, func() (bool, string) {
		age := time.Since(pod.Status.StartTime.Time)
		return age > 130*time.Second, age.String()
	})
	podIP := pod.Status.PodIP
	row := nbctl(ctx, t, "--bare", "--columns=_uuid", "find", "NAT", "logical_ip="+podIP, "external_ip="+egressIP)
	nbctl(ctx, t, "remove", "Logical_Router", "GR_"+node, "nat", row, "--", "--id=@n", "create", "NAT", "type=snat",
		"external_ip="+nodeIP, "logical_ip="+podIP, "--", "add", "Logical_Router", "GR_"+node, "nat", "@n")
	leavesWith(t, source, nodeIP)
	if got := kubectl(t, "get", "egressip", "kur8io-fault", "-o", "jsonpath={.status.items[*].node}"); got != node {
		t.Fatalf("the status names node %q; the fault is that it still names %s", got, node)
	}
	find := func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, eipAppliedCheck, node) }
	inc := ovnRepaired(ctx, t, find, "networking-restart-ovnkube-node-egressip", ovn, 12*time.Minute)
	if got := evidence(inc, "leave-with-the-node-address"); got != "1" {
		t.Fatalf("%q pods leave with the node's address; want 1", got)
	}
	leavesWith(t, source, egressIP)
}

// TestOpenShiftOVNStalePort gives OVN a port of a pod that does not exist.
// ovnkube removes it when it starts again.
func TestOpenShiftOVNStalePort(t *testing.T) {
	needCNI(t, cniOVN)
	ctx := context.Background()
	defer dump(t)
	node := env.ControlPlanes[0]
	quickCheck(t, portsCheck)
	pod := ovnPod(ctx, t, ovnNodeLabel)
	const port = "kur8io-fault_gone"
	nbctl(ctx, t, "lsp-add", node, port, "--", "set", "Logical_Switch_Port", port,
		"external_ids:pod=true", "external_ids:namespace=kur8io-fault")
	t.Cleanup(func() { nbctl(ctx, t, "--if-exists", "lsp-del", port) })
	inc := ovnRepaired(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, portsCheck, node) },
		"cni-restart-ovnkube-node-ports", pod, 12*time.Minute)
	if got := evidence(inc, "ports-without-a-pod"); got != "1: kur8io-fault/gone" {
		t.Fatalf("ports without a pod: %q", got)
	}
	if out := nbctl(ctx, t, "--bare", "--columns=name", "find", "Logical_Switch_Port", "name="+port); out != "" {
		t.Fatalf("OVN still has the port %s", out)
	}
}

// TestOpenShiftMultusHung freezes the node's Multus daemon. Its pod stays
// ready; Kuratio restarts it without asking.
func TestOpenShiftMultusHung(t *testing.T) {
	needTopology(t, topologyOKD)
	ctx := context.Background()
	defer dump(t)
	node := env.ControlPlanes[0]
	quickCheck(t, multusCheck)
	shortCooldown(t, "cni-restart-multus")
	old := podOn(ctx, t, multusNamespace, "app", "multus", node)
	before := ""
	if inc := incidentFor(ctx, multusCheck, node); inc != nil {
		before = inc.Status.RemediationRef
	}
	stopped := time.Now()
	kubectl(t, "-n", multusNamespace, "exec", old.Name, "-c", "kube-multus", "--", "pkill", "-STOP", "-x", "multus-daemon")
	waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident {
		// Not the remediation of an earlier run.
		if inc := incidentFor(ctx, multusCheck, node); inc != nil && inc.Status.RemediationRef != before {
			return inc
		}
		return nil
	}, stopped, 8*time.Minute)
	if !replaced(ctx, old) {
		t.Fatalf("%s was not replaced", old.Name)
	}
}

// TestOpenShiftMultusAttachmentRefused starts a pod with a network that does
// not exist. That is only reported, and the pod is not made again; it starts
// once the network is there.
func TestOpenShiftMultusAttachmentRefused(t *testing.T) {
	needTopology(t, topologyOKD)
	ctx := context.Background()
	defer dump(t)
	const ns = "kur8io-fault-multus"
	quickCheck(t, refusedCheck)
	quickCheck(t, "cni-pod-sandbox-failing")
	testNamespace(ctx, t, ns)
	apply(t, `
apiVersion: v1
kind: Pod
metadata: {name: wants-net, namespace: `+ns+`, annotations: {k8s.v1.cni.cncf.io/networks: blue}}
spec:
  terminationGracePeriodSeconds: 1
  securityContext: {runAsNonRoot: true, seccompProfile: {type: RuntimeDefault}}
  containers:
  - name: c
    image: registry.k8s.io/pause:3.10
    securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
`)
	reported(t, refusedCheck, ns, "wants-net", "cannot find a network-attachment-definition (blue)", 4*time.Minute)
	if inc := incidentIn(t, "cni-pod-sandbox-failing", ns, "wants-net"); inc != nil && inc.Status.FaultPresent {
		t.Fatalf("%s would have the pod made again", inc.Name)
	}
	apply(t, `
apiVersion: k8s.cni.cncf.io/v1
kind: NetworkAttachmentDefinition
metadata: {name: blue, namespace: `+ns+`}
spec: {config: '{"cniVersion":"0.3.1","name":"blue","type":"bridge","bridge":"kur8io-blue","ipam":{}}'}
`)
	kubectl(t, "-n", ns, "wait", "--for=condition=Ready", "pod/wants-net", "--timeout=4m")
	eventually(t, "the incident is over", 8*time.Minute, func() (bool, string) {
		inc := incidentIn(t, refusedCheck, ns, "wants-net")
		return inc != nil && !inc.Status.FaultPresent, "fault present"
	})
}

// TestOpenShiftRefusedObjects makes one object of each kind that the API
// server takes and OVN-Kubernetes or the router then refuses.
func TestOpenShiftRefusedObjects(t *testing.T) {
	needCNI(t, cniOVN)
	ctx := context.Background()
	defer dump(t)
	const ns = "kur8io-fault-refused"
	cases := []struct{ check, namespace, name, want string }{
		{"networking-admin-policy-not-applied", "", "kur8io-fault", "priority ranges 0-99"},
		{"networking-baseline-policy-not-applied", "", "default", "label selector operator"},
		{"networking-egress-firewall-not-applied", ns, "default", "invalid CIDR address"},
		{"networking-egress-qos-not-applied", ns, "default", "label selector operator"},
		{"networking-external-route-not-applied", "", "kur8io-fault", "unable to find multus network"},
		{"networking-user-network-not-created", ns, "kur8io-fault", "primary-user-defined-network"},
		{"networking-cluster-user-network-not-created", "", "kur8io-fault", "primary-user-defined-network"},
		{"networking-egress-service-no-node", ns, "balanced", "kur8io-fault=nowhere"},
		{"networking-openshift-route-not-admitted", ns, "taken", "HostAlreadyClaimed"},
	}
	for _, c := range cases {
		quickCheck(t, c.check)
	}
	host := kubectl(t, "-n", "openshift-console", "get", "route", "console", "-o", "jsonpath={.spec.host}")
	testNamespace(ctx, t, ns)
	curlPod(ctx, t, ns)
	subject := "namespaces: {matchLabels: {kur8io-fault: nobody}}"
	badSelector := "{matchExpressions: [{key: a, operator: Foo}]}"
	apply(t, `
apiVersion: policy.networking.k8s.io/v1alpha1
kind: AdminNetworkPolicy
metadata: {name: kur8io-fault}
spec: {priority: 500, subject: {`+subject+`}, egress: [{action: Deny, to: [{namespaces: {}}]}]}
---
apiVersion: policy.networking.k8s.io/v1alpha1
kind: BaselineAdminNetworkPolicy
metadata: {name: default}
spec: {subject: {`+subject+`}, egress: [{action: Deny, to: [{namespaces: `+badSelector+`}]}]}
---
apiVersion: k8s.ovn.org/v1
kind: EgressFirewall
metadata: {name: default, namespace: `+ns+`}
spec: {egress: [{type: Deny, to: {cidrSelector: 192.0.2.4/33}}]}
---
apiVersion: k8s.ovn.org/v1
kind: EgressQoS
metadata: {name: default, namespace: `+ns+`}
spec: {egress: [{dscp: 30, dstCIDR: 192.0.2.0/24, podSelector: `+badSelector+`}]}
---
apiVersion: k8s.ovn.org/v1
kind: AdminPolicyBasedExternalRoute
metadata: {name: kur8io-fault}
spec:
  from: {namespaceSelector: {matchLabels: {kur8io-fault: `+ns+`}}}
  nextHops:
    dynamic:
    - {podSelector: {matchLabels: {app: web}}, namespaceSelector: {matchLabels: {kur8io-fault: `+ns+`}}, networkAttachmentName: x/y}
---
apiVersion: v1
kind: Service
metadata: {name: balanced, namespace: `+ns+`}
spec: {type: LoadBalancer, selector: {app: web}, ports: [{port: 80}]}
---
apiVersion: k8s.ovn.org/v1
kind: EgressService
metadata: {name: balanced, namespace: `+ns+`}
spec: {sourceIPBy: LoadBalancerIP, nodeSelector: {matchLabels: {kur8io-fault: nowhere}}}
---
apiVersion: route.openshift.io/v1
kind: Route
metadata: {name: taken, namespace: `+ns+`}
spec: {host: `+host+`, to: {kind: Service, name: balanced}}
---
apiVersion: k8s.ovn.org/v1
kind: UserDefinedNetwork
metadata: {name: kur8io-fault, namespace: `+ns+`}
spec: {topology: Layer2, layer2: {role: Primary, subnets: [10.200.0.0/16]}}
---
apiVersion: k8s.ovn.org/v1
kind: ClusterUserDefinedNetwork
metadata: {name: kur8io-fault}
spec:
  namespaceSelector: {matchLabels: {kur8io-fault: `+ns+`}}
  network: {topology: Layer2, layer2: {role: Primary, subnets: [10.201.0.0/16]}}
`)
	for _, c := range cases {
		reported(t, c.check, c.namespace, c.name, c.want, 3*time.Minute)
	}
}

// TestOpenShiftAdminPolicyBlocksDNS has an AdminNetworkPolicy that lets DNS
// through on the Service's port, while the DNS server's pods listen on
// another. The pod's lookups fail, and the incident names the policy.
func TestOpenShiftAdminPolicyBlocksDNS(t *testing.T) {
	needCNI(t, cniOVN)
	ctx := context.Background()
	defer dump(t)
	const ns, check = "kur8io-fault-anp", "networking-policy-blocks-dns"
	quickCheck(t, check)
	infraNamespace(t, ns)
	eventually(t, "namespace set up", 2*time.Minute, func() (bool, string) {
		var n corev1.Namespace
		err := env.Client.Get(ctx, client.ObjectKey{Name: ns}, &n)
		return n.Annotations["openshift.io/sa.scc.uid-range"] != "", fmt.Sprint(err)
	})
	curlPod(ctx, t, ns)
	looksUp := func(want bool) {
		t.Helper()
		eventually(t, fmt.Sprintf("lookup works: %v", want), time.Minute, func() (bool, string) {
			out, err := run("kubectl", "--context", env.Context, "-n", ns, "exec", "web", "--", "timeout", "4",
				"getent", "hosts", "kubernetes.default.svc.cluster.local")
			return (err == nil) == want, out
		})
	}
	looksUp(true)
	policy := func(port string) string {
		return `
apiVersion: policy.networking.k8s.io/v1alpha1
kind: AdminNetworkPolicy
metadata: {name: kur8io-fault-dns}
spec:
  priority: 50
  subject: {namespaces: {matchLabels: {kubernetes.io/metadata.name: ` + ns + `}}}
  egress:
  - {action: Allow, to: [{namespaces: {}}], ports: [{portNumber: {protocol: UDP, port: ` + port + `}}]}
  - {action: Deny, to: [{namespaces: {}}]}
`
	}
	apply(t, policy("53"))
	looksUp(false)
	reported(t, check, "", "kur8io-fault-dns", ns+"/web", 3*time.Minute)
	kubectl(t, "delete", "adminnetworkpolicy", "kur8io-fault-dns")
	apply(t, policy("5353"))
	looksUp(true)
	cleared(t, check)
}

// TestOpenShiftRouterHung freezes the router's HAProxy. The pod is no longer
// ready. That is only reported.
func TestOpenShiftRouterHung(t *testing.T) {
	needTopology(t, topologyOKD)
	ctx := context.Background()
	defer dump(t)
	quickCheck(t, osRouterCheck)
	pod := podOn(ctx, t, routerNamespace, routerLabel, "default", env.ControlPlanes[0])
	signal := func(name string) {
		kubectl(t, "-n", routerNamespace, "exec", pod.Name, "-c", "router", "--", "pkill", name, "-x", "haproxy")
	}
	signal("-STOP")
	t.Cleanup(func() { signal("-CONT") })
	reported(t, osRouterCheck, routerNamespace, pod.Name, "default", 5*time.Minute)
	signal("-CONT")
	eventually(t, "the incident is over", 4*time.Minute, func() (bool, string) {
		inc := incidentIn(t, osRouterCheck, routerNamespace, pod.Name)
		return inc != nil && !inc.Status.FaultPresent, "fault present"
	})
}
