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
	"fmt"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/actions"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/fence"
)

var _ = Describe("The rules for unreachable nodes", func() {
	const (
		unreachable = "node-unreachable"
		left        = "node-out-of-service-left"
		own         = `{"key":"node.kubernetes.io/out-of-service","value":"kur8io","effect":"NoExecute","timeAdded":"2026-12-24T12:00:00Z"}`
		medik8s     = `{"key":"node.kubernetes.io/out-of-service","value":"nodeshutdown","effect":"NoExecute"}`
		armed       = "armed"
		notArmed    = "not armed"
	)
	ctx := context.Background()

	It("stay within the cost limit with 2000 nodes", func() {
		var node map[string]any
		Expect(utiljson.Unmarshal([]byte(`{"metadata":{"name":"n1999"},"spec":{},"status":{"nodeInfo":{"bootID":"b1"}}}`), &node)).To(Succeed())
		leases := make([]any, 2000)
		for i := range leases {
			l := &coordinationv1.Lease{Name: fence.LeaseName(fmt.Sprintf("n%d", i))}
			fence.Record{Armed: true, Boot: "b1"}.Apply(l, testT0)
			u, err := runtime.DefaultUnstructuredConverter.ToUnstructured(l)
			Expect(err).NotTo(HaveOccurred())
			leases[i] = u
		}
		checks, _ := loadRules()
		c := checks[slices.IndexFunc(checks, func(c *kur8iov1alpha1.KuratioCheck) bool { return c.Name == unreachable })]
		i := slices.IndexFunc(c.Spec.Evidence, func(e kur8iov1alpha1.EvidenceRule) bool { return e.Name == "watchdog" })
		got, err := newEngine().EvalEvidence(ctx, engine.KindCheckKubernetes, string(c.Spec.Evidence[i].Expression),
			map[string]any{keyObject: node, keyRelated: map[string]any{"leases": leases}, keyNow: testT0,
				keyNodeNames: []string{}, keyCordoned: []string{}, keyInfra: []string{}, keyInvolved: map[string]any{}})
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(armed))
	})

	DescribeTable("see a node that does not answer, and one that is back",
		func(check, ready, taints string, rec *fence.Record, want, watchdog string) {
			var node map[string]any
			Expect(utiljson.Unmarshal([]byte(`{"metadata":{"name":"n1"},"spec":{"taints":[`+taints+`]},"status":{"nodeInfo":{"bootID":"b1"},`+
				`"volumesAttached":[{"name":"v","devicePath":""}],"conditions":[{"type":"Ready","status":"`+ready+
				`","lastTransitionTime":"2026-12-24T12:00:00Z"}]}}`), &node)).To(Succeed())
			leases := []any{}
			if rec != nil {
				l := &coordinationv1.Lease{Name: fence.LeaseName(rec.Node)}
				rec.Apply(l, testT0)
				u, err := runtime.DefaultUnstructuredConverter.ToUnstructured(l)
				Expect(err).NotTo(HaveOccurred())
				leases = append(leases, u)
			}
			vars := map[string]any{keyObject: node, keyRelated: map[string]any{"leases": leases}, keyNow: testT0,
				keyNodeNames: []string{"n1"}, keyCordoned: []string{}, keyInfra: []string{metav1.NamespaceSystem}, keyInvolved: map[string]any{}}
			checks, _ := loadRules()
			c := checks[slices.IndexFunc(checks, func(c *kur8iov1alpha1.KuratioCheck) bool { return c.Name == check })]
			fault, err := newEngine().EvalBool(ctx, engine.KindCheckKubernetes, string(c.Spec.FaultWhen), vars)
			Expect(err).NotTo(HaveOccurred())
			Expect(fault).To(Equal(want != ""))
			if !fault {
				return
			}
			evidence := map[string]string{}
			for _, ev := range c.Spec.Evidence {
				evidence[string(ev.Name)], err = newEngine().EvalEvidence(ctx, engine.KindCheckKubernetes, string(ev.Expression), vars)
				Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
			}
			Expect(evidence["watchdog"]).To(Equal(watchdog))
			Expect(evidence).To(ContainElement("2026-12-24T12:00:00Z"))

			// The first choice, and the one after it failed.
			_, runbooks := loadRules()
			ir := &IncidentReconciler{Client: k8sClient, Engine: newEngine(), Clock: clocktesting.NewFakePassiveClock(testT0)}
			inc := validIncident("unreachable")
			inc.Spec.CheckRef, inc.Spec.Domain = check, testDomain
			for name, v := range evidence {
				inc.Status.Evidence = append(inc.Status.Evidence, kur8iov1alpha1.EvidenceEntry{Name: kur8iov1alpha1.RuleName(name), Value: v})
			}
			var all []kur8iov1alpha1.KuratioRunbook
			for _, rb := range runbooks {
				rb.Status.Conditions = []metav1.Condition{{Type: kur8iov1alpha1.ConditionReady, Status: metav1.ConditionTrue}}
				all = append(all, *rb)
			}
			first, _, err := ir.match(ctx, inc, all, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(first).To(HaveLen(1))
			Expect(first[0].Name).To(Equal(want))
			last, _, err := ir.match(ctx, inc, all, true)
			Expect(err).NotTo(HaveOccurred())
			if want == "node-mark-fenced" {
				Expect(last).To(HaveLen(1))
				Expect(last[0].Name).To(Equal("node-mark-out-of-service-unproven"))
			} else {
				Expect(last).To(BeEmpty())
			}
		},
		Entry("lost, no fencing", unreachable, "Unknown", "", nil, "node-mark-out-of-service", notArmed),
		Entry("lost, fenced", unreachable, "Unknown", "", &fence.Record{Node: "n1", Armed: true, Boot: "b1"}, "node-mark-fenced", armed),
		Entry("lost, the Lease is not armed", unreachable, "Unknown", "", &fence.Record{Node: "n1", Boot: "b1"},
			"node-mark-out-of-service", notArmed),
		Entry("lost, the Lease is of an earlier boot", unreachable, "Unknown", "", &fence.Record{Node: "n1", Armed: true, Boot: "b0"},
			"node-mark-out-of-service", notArmed),
		Entry("lost, another node's Lease", unreachable, "Unknown", "", &fence.Record{Node: "n2", Armed: true, Boot: "b1"},
			"node-mark-out-of-service", notArmed),
		Entry("marked already", unreachable, "Unknown", own, nil, "", ""),
		Entry("marked by Medik8s", unreachable, "Unknown", medik8s, nil, "", ""),
		Entry("the kubelet reports a fault", unreachable, "False", "", nil, "", ""),
		Entry("ready", unreachable, "True", "", nil, "", ""),
		Entry("back, with the taint", left, "True", own, nil, "node-remove-out-of-service", ""),
		Entry("back, with the taint of Medik8s", left, "True", medik8s, nil, "", ""),
		Entry("away, with the taint", left, "Unknown", own, nil, "", ""),
		Entry("ready, no taint", left, "True", "", nil, "", ""),
	)

	It("waits for a human even when the Policy approves everything", func() {
		clk := clocktesting.NewFakePassiveClock(testT0)
		r := &RemediationReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient, Engine: newEngine(),
			Actions: &actions.Executor{Client: k8sClient, Reader: k8sClient}, Clock: clk}
		pol := validPolicy()
		pol.Spec.DefaultMode = kur8iov1alpha1.ModeEnforce
		pol.Spec.Domains = nil
		pol.Spec.SoakPeriod = &metav1.Duration{}
		pol.Spec.AutoApprove = []string{"*"}
		create(ctx, pol)

		const name = "w-off"
		n := &corev1.Node{Name: name}
		create(ctx, n)
		n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionUnknown}}
		Expect(k8sClient.Status().Update(ctx, n)).To(Succeed())

		_, runbooks := loadRules()
		rb := runbooks[slices.IndexFunc(runbooks, func(rb *kur8iov1alpha1.KuratioRunbook) bool { return rb.Name == "node-mark-out-of-service" })]
		create(ctx, rb)
		rr := &RunbookReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Engine: newEngine()}
		_, err := rr.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rb)})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(rb), rb)).To(Succeed())

		inc := faultyIncidentIn(ctx, testDomain, "off", unreachable, testT0)
		rem := &kur8iov1alpha1.KuratioRemediation{Name: "off", Spec: kur8iov1alpha1.RemediationSpec{IncidentRef: inc.Name,
			RunbookRef: rb.Name, RunbookGeneration: rb.Generation, Risk: rb.Spec.Risk,
			Target: kur8iov1alpha1.Target{Kind: nodeKind, Name: name}, NodeName: name}}
		create(ctx, rem)
		step := func() {
			GinkgoHelper()
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rem)})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(rem), rem)).To(Succeed())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(n), n)).To(Succeed())
		}
		step()
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationAwaitingApproval))
		Expect(n.Spec.Taints).NotTo(ContainElement(HaveField("Key", corev1.TaintNodeOutOfService)))

		rem.Spec.Approval = kur8iov1alpha1.ApprovalApproved
		Expect(k8sClient.Update(ctx, rem)).To(Succeed())
		clk.SetTime(testT0.Add(time.Minute))
		step()
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationVerifying), "%+v", rem.Status)
		Expect(n.Spec.Taints).To(ContainElement(HaveField("Value", kur8iov1alpha1.OutOfServiceTaintValue)))
	})
})
