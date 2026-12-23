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

package controller

import (
	"context"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/yaml"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
)

const (
	eipCheck        = "networking-egressip-not-assigned"
	eipPartCheck    = "networking-egressip-partly-assigned"
	eipAppliedCheck = "networking-egressip-not-applied"
	egressSvcCheck  = "networking-egress-service-no-node"
	anpCheck        = "networking-admin-policy-not-applied"
	banpCheck       = "networking-baseline-policy-not-applied"
	egressFWCheck   = "networking-egress-firewall-not-applied"
	egressQoSCheck  = "networking-egress-qos-not-applied"
	extRouteCheck   = "networking-external-route-not-applied"
	udnCheck        = "networking-user-network-not-created"
	cudnCheck       = "networking-cluster-user-network-not-created"
	osRouterCheck   = "networking-openshift-router-not-ready"
	osRouteCheck    = "networking-openshift-route-not-admitted"
	multusCheck     = "cni-multus-not-answering"
	refusedCheck    = "cni-multus-attachment-refused"
	portsCheck      = "cni-ovn-ports-out-of-sync"
	keyProblems     = "problems"
	keyEgressNodes  = "egress-nodes"
	keyCordoned     = "cordonedNodes"
	keyInfra        = "infraNamespaces"
	keyBlocked      = "blocked-pods"
)

var _ = Describe("The rules for OpenShift's network", func() {
	ctx := context.Background()
	// see evaluates a check on YAML and returns the evidence, or nil without a
	// fault.
	see := func(name, object, related string) map[string]string {
		GinkgoHelper()
		checks, _ := loadRules()
		i := slices.IndexFunc(checks, func(c *kur8iov1alpha1.Check) bool { return c.Name == name })
		Expect(i).To(BeNumerically(">=", 0), name)
		chk := checks[i]
		decode := func(doc string) map[string]any {
			GinkgoHelper()
			// Through JSON as the API client does: whole numbers are int64.
			js, err := yaml.YAMLToJSON([]byte(doc))
			Expect(err).NotTo(HaveOccurred(), doc)
			u := &unstructured.Unstructured{}
			Expect(u.UnmarshalJSON(append([]byte(`{"apiVersion":"v1","kind":"X","o":`), append(js, '}')...))).To(Succeed())
			return u.Object["o"].(map[string]any)
		}
		vars := map[string]any{keyNow: testT0, keyObject: decode(object), keyRelated: decode(related), keyNodeNames: []string{testNode},
			keyCordoned: []string{}, keyInfra: []string{}, keyInvolved: map[string]any{}}
		kind := engine.KindCheckKubernetes
		if chk.Spec.Source.Plugin != nil {
			kind = engine.KindCheckNode
			vars = map[string]any{keyResult: decode(object), keyNode: map[string]any{}, "maintenanceNodes": []string{}}
		}
		fault, err := newEngine().EvalBool(ctx, kind, string(chk.Spec.FaultWhen), vars)
		Expect(err).NotTo(HaveOccurred())
		if !fault {
			return nil
		}
		out := map[string]string{}
		for _, ev := range chk.Spec.Evidence {
			out[string(ev.Name)], err = newEngine().EvalEvidence(ctx, kind, string(ev.Expression), vars)
			Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
		}
		return out
	}

	const (
		eip      = "metadata: {name: out}, spec: {egressIPs: [10.0.0.9, 10.0.0.8]}"
		dual     = "metadata: {name: out}, spec: {egressIPs: [10.0.0.9, 'fd00::9']}"
		none     = "{nodes: [], events: []}"
		nodes    = "nodes: [{metadata: {name: n1}, status: {conditions: [{type: Ready, status: 'True'}]}}, {metadata: {name: n2}, status: {conditions: [{type: Ready, status: Unknown}]}}]"
		zoneBad  = "{metadata: {name: x}, status: {conditions: [{type: Ready-In-Zone-n1, status: 'True', message: fine}, {type: Ready-In-Zone-n2, status: 'False', reason: SetupFailed, message: told}]}}"
		zoneGood = "{metadata: {name: x}, status: {conditions: [{type: Ready-In-Zone-n1, status: 'True', message: fine}]}}"
		netBad   = "{metadata: {name: x}, status: {conditions: [{type: NetworkCreated, status: 'False', reason: SyncError, message: told}]}}"
		netGood  = "{metadata: {name: x}, status: {conditions: [{type: NetworkCreated, status: 'True', reason: Created, message: fine}]}}"
		fresh    = "{metadata: {name: x}}"
		router   = "metadata: {name: r, labels: {ingresscontroller.operator.openshift.io/deployment-ingresscontroller: default}}, spec: {nodeName: n1}"
		running  = "phase: Running, containerStatuses: [{name: router, restartCount: 2, state: {running: {}}}]"
		sandbox  = "Failed to create pod sandbox: rpc error: Multus: [a/b]: error loading k8s delegates k8s args: "
	)
	event := func(message string) string {
		return "{metadata: {name: e}, source: {host: n1}, lastTimestamp: '" + testT0.Add(-time.Minute).Format(time.RFC3339) +
			"', message: '" + message + "'}"
	}

	DescribeTable("see their fault",
		func(check, object, related, evidence, want string) {
			got := see(check, object, related)
			if evidence == "" {
				Expect(got).To(BeNil())
				return
			}
			Expect(got).To(HaveKeyWithValue(evidence, want))
		},
		Entry("an EgressIP that never had a node", eipCheck, "{"+eip+"}", none, keyEgressNodes,
			"no node has the label k8s.ovn.org/egress-assignable"),
		Entry("an EgressIP that lost its node", eipCheck, "{"+eip+", status: {items: []}}", "{"+nodes+", events: []}", keyEgressNodes,
			"n1, n2 (not ready)"),
		Entry("the reason OVN gives", eipCheck, "{"+eip+"}", "{nodes: [], events: ["+
			"{type: Warning, reason: NoMatchingNodeFound, message: no nodes, involvedObject: {kind: EgressIP, name: out}},"+
			"{type: Warning, reason: Other, message: x, involvedObject: {kind: EgressIP, name: other}},"+
			"{type: Warning, reason: Rebooted, message: x, involvedObject: {kind: Node, name: out}}]}", "reason", "NoMatchingNodeFound: no nodes"),
		Entry("only the IPv4 address is held", eipCheck, "{"+dual+", status: {items: [{node: n1, egressIP: 10.0.0.9}]}}", none,
			"addresses", "10.0.0.9, fd00::9"),
		Entry("one address of two is held", eipCheck, "{"+eip+", status: {items: [{node: n1, egressIP: 10.0.0.9}]}}", none, "", ""),
		Entry("an EgressIP that is being deleted", eipCheck,
			"{metadata: {name: out, deletionTimestamp: '2026-01-01T00:00:00Z'}, spec: {egressIPs: [10.0.0.9]}}", none, "", ""),
		Entry("part: one address of two is held", eipPartCheck, "{"+eip+", status: {items: [{node: n1, egressIP: 10.0.0.9}]}}", none,
			"not-assigned", "10.0.0.8"),
		Entry("part: both are held", eipPartCheck,
			"{"+eip+", status: {items: [{node: n1, egressIP: 10.0.0.9}, {node: n2, egressIP: 10.0.0.8}]}}", none, "", ""),
		Entry("part: none is held", eipPartCheck, "{"+eip+"}", none, "", ""),
		Entry("part: a family is missing", eipPartCheck, "{"+dual+", status: {items: [{node: n1, egressIP: 10.0.0.9}]}}", none, "", ""),
		Entry("OVN lacks the EgressIP", eipAppliedCheck, "{ok: false, error: x, checked: 3, podCount: 2, pods: [a/b, c/d], egressIPs: [out], "+
			"missing: [policy], nodeAddressCount: 1}", "{}", "leave-with-the-node-address", "1"),
		Entry("OVN has it", eipAppliedCheck, "{ok: true, checked: 3}", "{}", "", ""),

		Entry("an EgressService without a node", egressSvcCheck,
			"{metadata: {name: s}, spec: {sourceIPBy: LoadBalancerIP, nodeSelector: {matchLabels: {a: b}}}, status: {host: ''}}", "{}",
			"node-selector", "a=b"),
		Entry("an EgressService without a status", egressSvcCheck, "{metadata: {name: s}, spec: {}}", "{}", "source-address", ""),
		Entry("an EgressService with a node", egressSvcCheck, "{metadata: {name: s}, spec: {}, status: {host: n1}}", "{}", "", ""),
		Entry("an EgressService of every node", egressSvcCheck, "{metadata: {name: s}, spec: {}, status: {host: ALL}}", "{}", "", ""),

		Entry("an admin policy that a node refused", anpCheck, zoneBad, "{}", keyProblems, "n2: told"),
		Entry("an admin policy in force", anpCheck, zoneGood, "{}", "", ""),
		Entry("a new admin policy", anpCheck, fresh, "{}", "", ""),
		Entry("a baseline policy that a node refused", banpCheck, zoneBad, "{}", keyProblems, "n2: told"),
		Entry("an EgressQoS that a node refused", egressQoSCheck, zoneBad, "{}", keyProblems, "n2: told"),
		Entry("an EgressFirewall with a bad rule", egressFWCheck,
			"{metadata: {name: default}, status: {status: EgressFirewall Rules not correctly applied, messages: ['n1: bad', 'n2: bad']}}", "{}",
			keyProblems, "n1: bad; n2: bad"),
		Entry("an EgressFirewall in force", egressFWCheck,
			"{metadata: {name: default}, status: {status: EgressFirewall Rules applied, messages: ['n1: fine']}}", "{}", "", ""),
		Entry("an external route that failed", extRouteCheck, "{metadata: {name: x}, status: {status: Fail, messages: ['n1: bad']}}", "{}",
			keyProblems, "n1: bad"),
		Entry("an external route that works", extRouteCheck, "{metadata: {name: x}, status: {status: Success, messages: ['n1: fine']}}", "{}", "", ""),
		Entry("a user network that is not there", udnCheck, netBad, "{}", keyProblems, "SyncError: told"),
		Entry("a user network", udnCheck, netGood, "{}", "", ""),
		Entry("a cluster-wide user network that is not there", cudnCheck, netBad, "{}", keyProblems, "SyncError: told"),

		Entry("a router that is not ready", osRouterCheck,
			"{"+router+", status: {"+running+", conditions: [{type: Ready, status: 'False'}]}}", "{}", "ingress-controller", "default"),
		Entry("a router that is ready", osRouterCheck,
			"{"+router+", status: {"+running+", conditions: [{type: Ready, status: 'True'}]}}", "{}", "", ""),
		Entry("a Route whose host is taken", osRouteCheck, "{metadata: {name: r}, spec: {host: a.b}, status: {ingress: ["+
			"{routerName: default, conditions: [{type: Admitted, status: 'False', reason: HostAlreadyClaimed, message: told}]},"+
			"{routerName: other, conditions: [{type: Admitted, status: 'True'}]}]}}", "{}", keyProblems, "default HostAlreadyClaimed: told"),
		Entry("a Route that works", osRouteCheck,
			"{metadata: {name: r}, spec: {}, status: {ingress: [{routerName: default, conditions: [{type: Admitted, status: 'True'}]}]}}", "{}", "", ""),
		Entry("a Route no router took", osRouteCheck, "{metadata: {name: r}, spec: {}, status: {}}", "{}", "", ""),

		Entry("Multus hangs", multusCheck, "{ok: false, error: no answer, installed: true}", "{}", keyError, "no answer"),
		Entry("a missing attachment", refusedCheck, event(sandbox+"cannot find a network-attachment-definition (x) in namespace (a)"), "{}",
			keyReason, "cannot find a network-attachment-definition (x) in namespace (a)"),
		Entry("an attachment of another namespace", refusedCheck, event(sandbox+"GetNetworkDelegates: namespace isolation enabled, x"), "{}",
			keyNode, "n1"),
		Entry("a pod that is stuck for another reason", refusedCheck, event("Failed to create pod sandbox: no IP addresses"), "{}", "", ""),
		Entry("is not recreated for a missing attachment", sandboxCheck, event(sandbox+"cannot find a network-attachment-definition (x)"), "{}", "", ""),
		Entry("is recreated for another reason", sandboxCheck, event("Failed to create pod sandbox: no IP addresses"), "{}", keyNode, "n1"),
		Entry("a pod without a port", portsCheck, "{ok: false, missingCount: 1, missing: [a/b], staleCount: 0, stale: []}", "{}",
			"pods-without-a-port", "1: a/b"),
	)

	It("offer a restart only where it helps, and with approval where it cuts connections", func() {
		_, runbooks := loadRules()
		risks := map[string]kur8iov1alpha1.Risk{}
		for _, rb := range runbooks {
			for _, c := range rb.Spec.Diagnosis.Checks {
				risks[c] = rb.Spec.Risk
			}
		}
		for _, c := range []string{eipCheck, eipPartCheck, egressSvcCheck, anpCheck, banpCheck, egressFWCheck, egressQoSCheck, extRouteCheck,
			udnCheck, cudnCheck, osRouteCheck, osRouterCheck, refusedCheck} {
			Expect(risks).NotTo(HaveKey(c))
		}
		for _, c := range []string{eipAppliedCheck, portsCheck} {
			Expect(risks).To(HaveKeyWithValue(c, kur8iov1alpha1.RiskHigh))
		}
		Expect(risks).To(HaveKeyWithValue(multusCheck, kur8iov1alpha1.RiskLow))
	})
})

// On OKD the DNS server is in openshift-dns, and an AdminNetworkPolicy goes
// before every NetworkPolicy.
var _ = Describe("NetworkPolicy checks with admin policies", Ordered, func() {
	const infraNS, dnsNS = "anp-infra", "openshift-dns"
	ctx := context.Background()
	clk := clocktesting.NewFakePassiveClock(testT0)
	yes := true
	crd := func(kind, plural string) *apiextensionsv1.CustomResourceDefinition {
		c := &apiextensionsv1.CustomResourceDefinition{}
		c.Name = plural + ".policy.networking.k8s.io"
		c.Annotations = map[string]string{"api-approved.kubernetes.io": "unapproved, test only"}
		c.Spec = apiextensionsv1.CustomResourceDefinitionSpec{Group: "policy.networking.k8s.io", Scope: apiextensionsv1.ClusterScoped,
			Names: apiextensionsv1.CustomResourceDefinitionNames{Kind: kind, ListKind: kind + "List", Plural: plural, Singular: plural[:len(plural)-1]},
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{Name: "v1alpha1", Served: true, Storage: true,
				Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
					Type: "object", XPreserveUnknownFields: &yes}}}}}
		return c
	}
	create := func(o client.Object) {
		GinkgoHelper()
		Expect(k8sClient.Create(ctx, o)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, o, client.GracePeriodSeconds(0))
	}
	admin := func(kind, name, spec string) *unstructured.Unstructured {
		GinkgoHelper()
		u := &unstructured.Unstructured{}
		Expect(yaml.Unmarshal([]byte("{apiVersion: policy.networking.k8s.io/v1alpha1, kind: "+kind+", metadata: {name: "+name+"}, spec: "+
			spec+"}"), &u.Object)).To(Succeed())
		Expect(k8sClient.Create(ctx, u)).To(Succeed())
		return u
	}
	pod := func(ns, name string, ports ...corev1.ContainerPort) {
		GinkgoHelper()
		p := &corev1.Pod{Name: name, Namespace: ns, Labels: map[string]string{appLabel: name},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "x", Ports: ports}}}}
		create(p)
		p.Status = corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.128.7.7", PodIPs: []corev1.PodIP{{IP: "10.128.7.7"}}}
		Expect(k8sClient.Status().Update(ctx, p)).To(Succeed())
	}
	// run returns the evidence "blocked-pods" by the kind and name of the
	// policy to blame.
	run := func(name string) map[string]string {
		GinkgoHelper()
		checks, _ := loadRules()
		rule := checks[slices.IndexFunc(checks, func(c *kur8iov1alpha1.Check) bool { return c.Name == name })]
		rule.Spec.For = dur(0)
		Expect(k8sClient.Create(ctx, rule)).To(Succeed())
		defer func() { Expect(k8sClient.Delete(ctx, rule)).To(Succeed()) }()
		r := &CheckReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient, RESTMapper: k8sClient.RESTMapper(),
			Engine: newEngine(), Clock: clk, Namespace: infraNS}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rule)})
		Expect(err).NotTo(HaveOccurred())
		var list kur8iov1alpha1.IncidentList
		Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: name})).To(Succeed())
		out := map[string]string{}
		for i := range list.Items {
			inc := &list.Items[i]
			Expect(k8sClient.Delete(ctx, inc)).To(Succeed())
			for _, e := range inc.Status.Evidence {
				if string(e.Name) == keyBlocked {
					out[inc.Spec.Target.Kind+"/"+inc.Spec.Target.Name] = e.Value
				}
			}
		}
		clk.SetTime(clk.Now().Add(time.Hour))
		return out
	}

	BeforeAll(func() {
		crds := []*apiextensionsv1.CustomResourceDefinition{crd(kindAdminPolicy, "adminnetworkpolicies"),
			crd(kindBaselinePolicy, "baselineadminnetworkpolicies")}
		_, err := envtest.InstallCRDs(cfg, envtest.CRDInstallOptions{CRDs: crds})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			Expect(envtest.UninstallCRDs(cfg, envtest.CRDInstallOptions{CRDs: crds})).To(Succeed())
		})
	})

	It("blame the admin policy, the NetworkPolicy or the baseline", func() {
		const (
			subject  = "subject: {namespaces: {matchLabels: {kubernetes.io/metadata.name: " + infraNS + "}}}"
			toAll    = "to: [{namespaces: {}}]"
			dnsRule  = "blocks-dns"
			checkDNS = "networking-policy-blocks-dns"
		)
		for _, ns := range []string{infraNS, dnsNS} {
			create(&corev1.Namespace{Name: ns})
		}
		create(&corev1.Service{Name: "dns-default", Namespace: dnsNS, Spec: corev1.ServiceSpec{
			Selector: map[string]string{appLabel: dnsName}, Ports: []corev1.ServicePort{{Name: dnsName, Port: 53, Protocol: corev1.ProtocolUDP,
				TargetPort: intstr.FromString(dnsName)}}}})
		pod(dnsNS, dnsName, corev1.ContainerPort{Name: dnsName, ContainerPort: 5353, Protocol: corev1.ProtocolUDP})
		pod(infraNS, "app")
		Expect(run(checkDNS)).To(BeEmpty())

		By("a baseline that denies all")
		base := admin(kindBaselinePolicy, "default", "{"+subject+", egress: [{action: Deny, "+toAll+"}]}")
		Expect(run(checkDNS)).To(Equal(map[string]string{kindBaselinePolicy + "/default": infraNS + "/app"}))

		By("a NetworkPolicy goes before the baseline")
		np := &networkingv1.NetworkPolicy{Name: "dns", Namespace: infraNS, Spec: networkingv1.NetworkPolicySpec{
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}, Egress: []networkingv1.NetworkPolicyEgressRule{{}}}}
		create(np)
		Expect(run(checkDNS)).To(BeEmpty())

		By("an admin policy goes before both, and allows the Service's port, not that of its pods")
		anp := admin(kindAdminPolicy, dnsRule, "{priority: 5, "+subject+", egress: [{action: Allow, "+toAll+
			", ports: [{portNumber: {protocol: UDP, port: 53}}]}, {action: Deny, "+toAll+"}]}")
		Expect(run(checkDNS)).To(Equal(map[string]string{kindAdminPolicy + "/" + dnsRule: infraNS + "/app"}))

		By("an admin policy that allows it overrules a NetworkPolicy that does not")
		Expect(k8sClient.Delete(ctx, anp)).To(Succeed())
		np.Spec.Egress = nil
		Expect(k8sClient.Update(ctx, np)).To(Succeed())
		Expect(run(checkDNS)).To(Equal(map[string]string{kindNetworkPolicy + "/dns": infraNS + "/app"}))
		anp = admin(kindAdminPolicy, dnsRule, "{priority: 5, "+subject+", egress: [{action: Allow, "+toAll+"}]}")
		Expect(run(checkDNS)).To(BeEmpty())
		Expect(k8sClient.Delete(ctx, anp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, base)).To(Succeed())

		By("an admin policy on the DNS server")
		anp = admin(kindAdminPolicy, dnsRule, "{priority: 5, subject: {namespaces: {matchLabels: {kubernetes.io/metadata.name: "+dnsNS+
			"}}}, ingress: [{action: Deny, from: [{namespaces: {matchLabels: {kubernetes.io/metadata.name: "+infraNS+"}}}]}]}")
		Expect(run("networking-policy-blocks-dns-server")).To(HaveKeyWithValue(kindAdminPolicy+"/"+dnsRule, infraNS+"/app"))
		Expect(k8sClient.Delete(ctx, anp)).To(Succeed())
	})
})
