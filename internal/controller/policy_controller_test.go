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
*/package controller

import (
	"context"
	"maps"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/pkg/decision"
)

var _ = Describe("Policy Controller", func() {
	ctx := context.Background()

	reconcilePolicy := func(p *kur8iov1alpha1.KuratioPolicy) *metav1.Condition {
		r := &PolicyReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(),
			Clock: clocktesting.NewFakePassiveClock(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(p)})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p)).To(Succeed())
		return ready(p.Status.Conditions)
	}

	It("keeps a domain set to enforce in suggest until it has soaked without problems", func() {
		t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
		clk := clocktesting.NewFakePassiveClock(t0)
		r := &PolicyReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Clock: clk}
		run := func(p *kur8iov1alpha1.KuratioPolicy) (kur8iov1alpha1.DomainStatus, time.Duration) {
			GinkgoHelper()
			res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(p)})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p)).To(Succeed())
			Expect(p.Status.Domains).To(HaveLen(1))
			return p.Status.Domains[0], res.RequeueAfter
		}
		p := validPolicy()
		p.Spec.SoakPeriod = nil // the default, 7 days
		p.Spec.Domains = []kur8iov1alpha1.DomainPolicy{{Name: testDomain, Mode: kur8iov1alpha1.ModeEnforce}}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, p)
		Expect(p.Spec.SoakPeriod.Duration).To(Equal(decision.DefaultSoak))

		d, after := run(p)
		Expect(d.Name).To(Equal(testDomain))
		Expect(d.Mode).To(Equal(kur8iov1alpha1.ModeSuggest))
		Expect(d.SinceTime.Time).To(BeTemporally("==", t0))
		Expect(after).To(Equal(time.Hour))
		Expect(decision.ModeFor(p, testDomain)).To(Equal(kur8iov1alpha1.ModeSuggest))

		By("a failed remediation on day 2 restarts the soak")
		inc := validIncident("soak-inc")
		create(ctx, inc)
		DeferCleanup(k8sClient.Delete, ctx, inc)
		rem := &kur8iov1alpha1.KuratioRemediation{Name: "soak-rem", Spec: kur8iov1alpha1.RemediationSpec{
			IncidentRef: inc.Name, RunbookRef: "rb", RunbookGeneration: 1, Risk: kur8iov1alpha1.RiskLow, Target: inc.Spec.Target}}
		create(ctx, rem)
		DeferCleanup(k8sClient.Delete, ctx, rem)
		failed := metav1.NewTime(t0.Add(48 * time.Hour))
		rem.Status.Phase, rem.Status.CompletionTime = kur8iov1alpha1.RemediationFailed, &failed
		Expect(k8sClient.Status().Update(ctx, rem)).To(Succeed())

		clk.SetTime(t0.Add(8 * 24 * time.Hour))
		d, after = run(p)
		Expect(d.Mode).To(Equal(kur8iov1alpha1.ModeSuggest))
		Expect(d.LastProblem).To(Equal(rem.Name))
		Expect(after).To(Equal(time.Hour))

		By("seven days after the problem, enforce takes effect")
		end := failed.Add(decision.DefaultSoak)
		clk.SetTime(end.Add(-30 * time.Minute))
		_, after = run(p)
		Expect(after).To(Equal(30 * time.Minute))
		clk.SetTime(end)
		d, after = run(p)
		Expect(d.Mode).To(Equal(kur8iov1alpha1.ModeEnforce))
		Expect(d.EnforceTime.Time).To(BeTemporally("==", end))
		Expect(after).To(BeZero())
		Expect(decision.ModeFor(p, testDomain)).To(Equal(kur8iov1alpha1.ModeEnforce))

		By("moving back to suggest ends enforce")
		p.Spec.Domains[0].Mode = kur8iov1alpha1.ModeSuggest
		Expect(k8sClient.Update(ctx, p)).To(Succeed())
		d, _ = run(p)
		Expect(d.Mode).To(Equal(kur8iov1alpha1.ModeSuggest))
		Expect(d.EnforceTime).To(BeNil())

		By("observe drops the domain")
		p.Spec.Domains[0].Mode = kur8iov1alpha1.ModeObserve
		Expect(k8sClient.Update(ctx, p)).To(Succeed())
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(p)})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p)).To(Succeed())
		Expect(p.Status.Domains).To(BeEmpty())
	})

	It("counts a shared remediation for the domains of all its incidents", func() {
		r := &PolicyReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
		p := validPolicy()
		p.Spec.Domains = []kur8iov1alpha1.DomainPolicy{{Name: testDomain, Mode: kur8iov1alpha1.ModeSuggest},
			{Name: etcdDomain, Mode: kur8iov1alpha1.ModeSuggest}}
		a := validIncident("soak-shared-a")
		create(ctx, a)
		b := faultyIncidentIn(ctx, "etcd", "soak-shared-b", "etcd-health", testT0)
		rem := validRemediation("soak-shared-rem")
		rem.Spec.IncidentRef = a.Name
		create(ctx, rem)
		at := metav1.NewTime(testT0)
		set := func(phase kur8iov1alpha1.RemediationPhase) {
			rem.Status.Phase, rem.Status.CompletionTime = phase, &at
			rem.Status.Incidents = []string{a.Name, b.Name}
			Expect(k8sClient.Status().Update(ctx, rem)).To(Succeed())
		}
		problems := func() []string {
			got, err := r.problems(ctx, p)
			Expect(err).NotTo(HaveOccurred())
			return slices.Sorted(maps.Keys(got))
		}
		set(kur8iov1alpha1.RemediationRejected)
		Expect(problems()).To(Equal([]string{"etcd", testDomain}))
		set(kur8iov1alpha1.RemediationSucceeded)
		Expect(problems()).To(BeEmpty())

		By("it worked for the first incident, not for the second")
		b.Status.RemediationRef = rem.Name
		b.Status.Phase, b.Status.UndiagnosedReason = kur8iov1alpha1.IncidentUndiagnosed, kur8iov1alpha1.UndiagnosedVerificationFailed
		Expect(k8sClient.Status().Update(ctx, b)).To(Succeed())
		Expect(problems()).To(Equal([]string{"etcd"}))
	})

	It("says whether the node agent is installed, and follows a change", func() {
		p := validPolicy()
		create(ctx, p)
		_, known := decision.NodeAgent(p)
		Expect(known).To(BeFalse())
		for _, noAgent := range []bool{false, true, false} {
			r := &PolicyReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), NoAgent: noAgent,
				Clock: clocktesting.NewFakePassiveClock(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))}
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(p)})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p)).To(Succeed())
			installed, known := decision.NodeAgent(p)
			Expect(known).To(BeTrue())
			Expect(installed).To(Equal(!noAgent))
			Expect(ready(p.Status.Conditions).Status).To(Equal(metav1.ConditionTrue))
		}
	})

	It("lists the nodes in maintenance: cordoned, or Ready for less than 5 minutes", func() {
		t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
		node := func(name string, cordoned bool, ready corev1.ConditionStatus, since time.Duration) {
			GinkgoHelper()
			n := &corev1.Node{Name: name, Spec: corev1.NodeSpec{Unschedulable: cordoned}}
			Expect(k8sClient.Create(ctx, n)).To(Succeed())
			DeferCleanup(k8sClient.Delete, ctx, n)
			n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: ready,
				LastTransitionTime: metav1.NewTime(t0.Add(-since))}}
			Expect(k8sClient.Status().Update(ctx, n)).To(Succeed())
		}
		node("maint-cordoned", true, corev1.ConditionTrue, time.Hour)
		node("maint-rebooted", false, corev1.ConditionTrue, 2*time.Minute)
		node("maint-long-ready", false, corev1.ConditionTrue, time.Hour)
		node("maint-not-ready", false, corev1.ConditionFalse, time.Minute)

		p := validPolicy()
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, p)
		r := &PolicyReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Clock: clocktesting.NewFakePassiveClock(t0)}
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(p)})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p)).To(Succeed())

		got := map[string]kur8iov1alpha1.NodeMaintenance{}
		for _, m := range p.Status.Maintenance {
			got[m.Node] = m
		}
		Expect(got).To(HaveKeyWithValue("maint-cordoned", HaveField("Reason", kur8iov1alpha1.MaintenanceCordoned)))
		Expect(got).To(HaveKey("maint-rebooted"))
		Expect(got["maint-rebooted"].Reason).To(Equal(kur8iov1alpha1.MaintenanceSettling))
		Expect(got["maint-rebooted"].UntilTime.Time).To(BeTemporally("==", t0.Add(3*time.Minute)))
		Expect(got).NotTo(HaveKey("maint-long-ready"))
		Expect(got).NotTo(HaveKey("maint-not-ready"), "a node that is down is a fault, not maintenance")
		Expect(res.RequeueAfter).To(BeNumerically(">", 0))
		Expect(res.RequeueAfter).To(BeNumerically("<=", 3*time.Minute), "looks again when the settling ends")

		// settlePeriod 0s: only the cordoned node.
		p.Spec.SettlePeriod = &metav1.Duration{}
		Expect(k8sClient.Update(ctx, p)).To(Succeed())
		_, err = r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(p)})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p)).To(Succeed())
		names := make([]string, 0, len(p.Status.Maintenance))
		for _, m := range p.Status.Maintenance {
			names = append(names, m.Node)
		}
		Expect(names).To(ContainElement("maint-cordoned"))
		Expect(names).NotTo(ContainElement("maint-rebooted"))
	})

	It("marks a valid policy Ready", func() {
		p := validPolicy()
		p.Spec.MaintenanceWindows = []kur8iov1alpha1.MaintenanceWindow{
			{Name: "night", Schedule: "0 2 * * *", Duration: dur(3 * time.Hour)}}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, p)

		Expect(reconcilePolicy(p).Status).To(Equal(metav1.ConditionTrue))
	})

	It("reports a schedule that does not parse", func() {
		p := validPolicy()
		p.Spec.MaintenanceWindows = []kur8iov1alpha1.MaintenanceWindow{
			{Name: stateBad, Schedule: "every night", Duration: dur(time.Hour)}}
		Expect(k8sClient.Create(ctx, p)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, p)

		cond := reconcilePolicy(p)
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Message).To(ContainSubstring("maintenance window bad"))
	})
})
