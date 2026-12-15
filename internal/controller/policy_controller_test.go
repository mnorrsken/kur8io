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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/safety"
)

var _ = Describe("Policy Controller", func() {
	ctx := context.Background()

	reconcilePolicy := func(p *kur8iov1alpha1.Policy) *metav1.Condition {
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
		run := func(p *kur8iov1alpha1.Policy) (kur8iov1alpha1.DomainStatus, time.Duration) {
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
		Expect(p.Spec.SoakPeriod.Duration).To(Equal(safety.DefaultSoak))

		d, after := run(p)
		Expect(d.Name).To(Equal(testDomain))
		Expect(d.Mode).To(Equal(kur8iov1alpha1.ModeSuggest))
		Expect(d.SinceTime.Time).To(BeTemporally("==", t0))
		Expect(after).To(Equal(time.Hour))
		Expect(safety.ModeFor(p, testDomain)).To(Equal(kur8iov1alpha1.ModeSuggest))

		By("a failed remediation on day 2 restarts the soak")
		inc := validIncident("soak-inc")
		create(ctx, inc)
		DeferCleanup(k8sClient.Delete, ctx, inc)
		rem := &kur8iov1alpha1.Remediation{Name: "soak-rem", Spec: kur8iov1alpha1.RemediationSpec{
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
		end := failed.Add(safety.DefaultSoak)
		clk.SetTime(end.Add(-30 * time.Minute))
		_, after = run(p)
		Expect(after).To(Equal(30 * time.Minute))
		clk.SetTime(end)
		d, after = run(p)
		Expect(d.Mode).To(Equal(kur8iov1alpha1.ModeEnforce))
		Expect(d.EnforceTime.Time).To(BeTemporally("==", end))
		Expect(after).To(BeZero())
		Expect(safety.ModeFor(p, testDomain)).To(Equal(kur8iov1alpha1.ModeEnforce))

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
