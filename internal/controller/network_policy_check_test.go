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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/incident"
)

var _ = Describe("NetworkPolicy checks", func() {
	const infraNS, appNS = "netpol-infra", "netpol-app"
	ctx := context.Background()
	clk := clocktesting.NewFakePassiveClock(testT0)
	create := func(o client.Object) {
		GinkgoHelper()
		Expect(k8sClient.Create(ctx, o)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, o, client.GracePeriodSeconds(0))
	}
	pod := func(ns, name string, change func(*corev1.Pod)) {
		GinkgoHelper()
		p := &corev1.Pod{Name: name, Namespace: ns, Labels: map[string]string{appLabel: name},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "x"}}}}
		if change != nil {
			change(p)
		}
		create(p)
		p.Status = corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.7.7", PodIPs: []corev1.PodIP{{IP: "10.244.7.7"}}}
		Expect(k8sClient.Status().Update(ctx, p)).To(Succeed())
	}
	policy := func(ns, name string, spec networkingv1.NetworkPolicySpec) {
		GinkgoHelper()
		create(&networkingv1.NetworkPolicy{Name: name, Namespace: ns, Spec: spec})
	}
	egress := []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}
	apiUser := func(p *corev1.Pod) {
		p.Spec.ServiceAccountName = "operator"
		p.Spec.Volumes = []corev1.Volume{{Name: "token", Projected: &corev1.ProjectedVolumeSource{
			Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token"}}}}}}
	}
	// run runs a built-in rule and returns its incidents by target.
	run := func(name string) map[string]map[string]string {
		GinkgoHelper()
		checks, _ := loadRules()
		i := slices.IndexFunc(checks, func(c *kur8iov1alpha1.KuratioCheck) bool { return c.Name == name })
		Expect(i).To(BeNumerically(">=", 0))
		rule := checks[i]
		rule.Spec.For = dur(0)
		Expect(k8sClient.Create(ctx, rule)).To(Succeed())
		defer func() { Expect(k8sClient.Delete(ctx, rule)).To(Succeed()) }()
		r := &CheckReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient, RESTMapper: k8sClient.RESTMapper(),
			Engine: newEngine(), Clock: clk, Namespace: infraNS}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rule)})
		Expect(err).NotTo(HaveOccurred())
		var list kur8iov1alpha1.KuratioIncidentList
		Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: name})).To(Succeed())
		out := map[string]map[string]string{}
		for i := range list.Items {
			inc := &list.Items[i]
			Expect(k8sClient.Delete(ctx, inc)).To(Succeed())
			Expect(inc.Spec.Target.Kind).To(Equal("NetworkPolicy"))
			ev := map[string]string{}
			for _, e := range inc.Status.Evidence {
				ev[string(e.Name)] = e.Value
			}
			out[inc.Spec.Target.Namespace+"/"+inc.Spec.Target.Name] = ev
		}
		clk.SetTime(clk.Now().Add(time.Hour))
		return out
	}

	It("name the policy that blocks DNS, the API and the DNS server", func() {
		for _, ns := range []string{infraNS, appNS} {
			create(&corev1.Namespace{Name: ns})
		}
		create(&corev1.ServiceAccount{Name: "operator", Namespace: infraNS})
		create(&corev1.Service{Name: kubeDNS, Namespace: metav1.NamespaceSystem, Spec: corev1.ServiceSpec{
			Selector: map[string]string{appLabel: dnsPodName}, Ports: []corev1.ServicePort{{Port: 53, Protocol: corev1.ProtocolUDP}}}})
		pod(metav1.NamespaceSystem, dnsPodName, nil)
		pod(infraNS, "operator", apiUser)
		pod(infraNS, "open", nil)
		pod(infraNS, "cache", nil)
		pod(infraNS, "own-dns", func(p *corev1.Pod) { p.Spec.DNSPolicy = corev1.DNSDefault })
		pod(infraNS, "host", func(p *corev1.Pod) { p.Spec.HostNetwork = true })
		pod(appNS, "app", nil)

		By("nothing is limited")
		Expect(run("networking-policy-blocks-dns")).To(BeEmpty())
		Expect(run("networking-policy-blocks-dns-server")).To(BeEmpty())

		By("a pod that a policy names and allows nothing is so on purpose, and applications are not looked at")
		policy(infraNS, "cache-only", networkingv1.NetworkPolicySpec{PolicyTypes: egress,
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{appLabel: "cache"}}})
		policy(appNS, "deny-all", networkingv1.NetworkPolicySpec{PolicyTypes: egress})
		Expect(run("networking-policy-blocks-dns")).To(BeEmpty())

		By("a deny-all policy, with an exception for one pod")
		udp := corev1.ProtocolUDP
		dnsRule := networkingv1.NetworkPolicyEgressRule{Ports: []networkingv1.NetworkPolicyPort{{Protocol: &udp}}}
		policy(infraNS, "z-deny-all", networkingv1.NetworkPolicySpec{PolicyTypes: egress})
		policy(infraNS, "a-open", networkingv1.NetworkPolicySpec{PolicyTypes: egress, Egress: []networkingv1.NetworkPolicyEgressRule{dnsRule},
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{appLabel: "open"}}})
		Expect(run("networking-policy-blocks-dns")).To(Equal(map[string]map[string]string{
			infraNS + "/z-deny-all": {"policies": "z-deny-all", keyBlocked: infraNS + "/operator", "how-many": "1"}}))
		Expect(run("networking-policy-blocks-api")).To(Equal(map[string]map[string]string{
			infraNS + "/z-deny-all": {"policies": "z-deny-all", keyBlocked: infraNS + "/operator", "how-many": "1"}}))

		By("the DNS server lets in its own namespace only")
		policy(metav1.NamespaceSystem, "dns-in", networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{appLabel: dnsPodName}},
			Ingress:     []networkingv1.NetworkPolicyIngressRule{{From: []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{}}}}}})
		got := run("networking-policy-blocks-dns-server")
		Expect(got).To(HaveKey("kube-system/dns-in"))
		Expect(got["kube-system/dns-in"]).To(HaveKeyWithValue(keyBlocked,
			appNS+"/app, "+infraNS+"/cache, "+infraNS+"/open, "+infraNS+"/operator"))
	})
})
