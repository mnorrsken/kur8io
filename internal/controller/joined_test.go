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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/safety"
)

var _ = Describe("Incidents with the same repair", func() {
	const (
		firstCheck, secondCheck = "join-first-check", "join-second-check"
		firstRb, secondRb       = "join-rb-first", "join-rb-second"
		// secondDomain is not testDomain, so that its mode can differ.
		secondDomain = etcdDomain
	)
	var (
		ctx context.Context
		clk *clocktesting.FakePassiveClock
		r   *IncidentReconciler
		rr  *RemediationReconciler
	)

	BeforeEach(func() {
		ctx = context.Background()
		clk = clocktesting.NewFakePassiveClock(testT0)
		r = &IncidentReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Engine: newEngine(), Clock: clk}
		rr = &RemediationReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient,
			Engine: newEngine(), Clock: clk}
	})

	reconcileIncident := func(inc *kur8iov1alpha1.KuratioIncident) time.Duration {
		GinkgoHelper()
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(inc)})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(inc), inc)).To(Succeed())
		return res.RequeueAfter
	}
	reconcileRem := func(rem *kur8iov1alpha1.KuratioRemediation) {
		GinkgoHelper()
		_, err := rr.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rem)})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(rem), rem)).To(Succeed())
	}
	remediationOf := func(inc *kur8iov1alpha1.KuratioIncident) *kur8iov1alpha1.KuratioRemediation {
		GinkgoHelper()
		var rem kur8iov1alpha1.KuratioRemediation
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: inc.Status.RemediationRef}, &rem)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, &rem) })
		return &rem
	}
	// policy sets the mode of the first and the second incident's domain.
	policy := func(first, second kur8iov1alpha1.Mode) {
		GinkgoHelper()
		p := validPolicy()
		p.Spec.Domains = []kur8iov1alpha1.DomainPolicy{{Name: testDomain, Mode: first}, {Name: secondDomain, Mode: second}}
		create(ctx, p)
	}
	inSecondDomain := func(rb *kur8iov1alpha1.KuratioRunbook) { rb.Spec.Domain = secondDomain }
	runbooks := func(change func(rb *kur8iov1alpha1.KuratioRunbook)) {
		GinkgoHelper()
		readyRunbook(ctx, firstRb, firstCheck, nil)
		readyRunbook(ctx, secondRb, secondCheck, func(rb *kur8iov1alpha1.KuratioRunbook) {
			inSecondDomain(rb)
			// Neither makes it another repair.
			rb.Spec.Risk = kur8iov1alpha1.RiskHigh
			rb.Spec.Steps[0].Name, rb.Spec.Steps[0].Timeout = "again", dur(time.Minute)
			rb.Spec.Verification = kur8iov1alpha1.Verification{Delay: dur(time.Minute), Retries: 1}
			if change != nil {
				change(rb)
			}
		})
	}
	first := func() *kur8iov1alpha1.KuratioIncident {
		GinkgoHelper()
		inc := faultyIncident(ctx, "join-first", firstCheck, testT0)
		reconcileIncident(inc)
		return inc
	}
	second := func(change func(inc *kur8iov1alpha1.KuratioIncident)) *kur8iov1alpha1.KuratioIncident {
		GinkgoHelper()
		inc := faultyIncidentIn(ctx, secondDomain, "join-second", secondCheck, testT0)
		if change != nil {
			change(inc)
			Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())
		}
		reconcileIncident(inc)
		return inc
	}
	// end puts the remediation in a phase, its step done at.
	end := func(rem *kur8iov1alpha1.KuratioRemediation, phase kur8iov1alpha1.RemediationPhase, step kur8iov1alpha1.StepPhase, at time.Time) {
		GinkgoHelper()
		t := metav1.NewTime(at)
		rem.Status.Phase, rem.Status.StartTime = phase, &t
		rem.Status.Steps = []kur8iov1alpha1.StepStatus{{Name: "step", Phase: step, StartTime: &t, CompletionTime: &t}}
		if terminal(phase) {
			rem.Status.CompletionTime = &t
		}
		Expect(k8sClient.Status().Update(ctx, rem)).To(Succeed())
	}
	// noRemediationLeft: specs share the target, so one left over would be joined.
	noRemediationLeft := func() {
		GinkgoHelper()
		var list kur8iov1alpha1.KuratioRemediationList
		Expect(k8sClient.List(ctx, &list)).To(Succeed())
		Expect(list.Items).To(BeEmpty())
	}
	BeforeEach(noRemediationLeft)

	It("share one remediation, which lists them", func() {
		policy(kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeSuggest)
		runbooks(nil)
		a := first()
		rem := remediationOf(a)
		b := second(nil)
		Expect(b.Status.RemediationRef).To(Equal(rem.Name))
		Expect(b.Status.Diagnosis.RunbookRef).To(Equal(secondRb), "it keeps its own diagnosis")
		var list kur8iov1alpha1.KuratioRemediationList
		Expect(k8sClient.List(ctx, &list)).To(Succeed())
		Expect(list.Items).To(HaveLen(1))

		reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationAwaitingApproval))
		Expect(rem.Status.Incidents).To(Equal([]string{a.Name, b.Name}))
		Expect(r.joinedIncidents(ctx, rem)).To(ConsistOf(
			reconcile.Request{Name: a.Name}, reconcile.Request{Name: b.Name}))

		By("one whose fault clears leaves the list")
		observe(ctx, b, false, testT0.Add(time.Minute))
		reconcileIncident(b)
		Expect(b.Status.Phase).To(Equal(kur8iov1alpha1.IncidentResolved))
		reconcileRem(rem)
		Expect(rem.Status.Incidents).To(Equal([]string{a.Name}))
	})

	It("follow the shared remediation, and each is verified by its own check", func() {
		policy(kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeSuggest)
		runbooks(nil)
		a := first()
		rem := remediationOf(a)
		b := second(nil)

		end(rem, kur8iov1alpha1.RemediationVerifying, kur8iov1alpha1.StepSucceeded, testT0)
		reconcileIncident(b)
		Expect(b.Status.Phase).To(Equal(kur8iov1alpha1.IncidentVerifying))

		By("the repair works for the first: the second waits for its own check, 1m after the step")
		end(rem, kur8iov1alpha1.RemediationSucceeded, kur8iov1alpha1.StepSucceeded, testT0)
		reconcileIncident(a)
		Expect(a.Status.Phase).To(Equal(kur8iov1alpha1.IncidentResolved))
		clk.SetTime(testT0.Add(40 * time.Second))
		observe(ctx, b, false, clk.Now())
		// 1m delay, then (1 retry + 2) runs of 30s.
		Expect(reconcileIncident(b)).To(Equal(150*time.Second - 40*time.Second))
		Expect(b.Status.Phase).To(Equal(kur8iov1alpha1.IncidentVerifying), "a look from before the delay does not count")

		clk.SetTime(testT0.Add(time.Minute))
		observe(ctx, b, true, clk.Now())
		reconcileIncident(b)
		Expect(b.Status.Phase).To(Equal(kur8iov1alpha1.IncidentVerifying), "one retry is left")

		clk.SetTime(testT0.Add(80 * time.Second))
		observe(ctx, b, false, clk.Now())
		Expect(reconcileIncident(b)).To(BeZero())
		Expect(b.Status.Phase).To(Equal(kur8iov1alpha1.IncidentResolved))
		Expect(b.Status.ResolvedTime.Time).To(BeTemporally("==", clk.Now()))
	})

	It("leaves the one that the repair did not fix to a human", func() {
		policy(kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeSuggest)
		runbooks(nil)
		rem := remediationOf(first())
		b := second(nil)
		end(rem, kur8iov1alpha1.RemediationSucceeded, kur8iov1alpha1.StepSucceeded, testT0)
		clk.SetTime(testT0.Add(90 * time.Second))
		observe(ctx, b, true, clk.Now())
		reconcileIncident(b)
		Expect(b.Status.Phase).To(Equal(kur8iov1alpha1.IncidentUndiagnosed))
		Expect(b.Status.UndiagnosedReason).To(Equal(kur8iov1alpha1.UndiagnosedVerificationFailed))
		Expect(b.Status.History[len(b.Status.History)-1].Message).To(And(ContainSubstring(rem.Name), ContainSubstring("still present")))
	})

	It("resolves the one that the repair fixed, also when it did not fix the first", func() {
		policy(kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeSuggest)
		runbooks(nil)
		rem := remediationOf(first())
		b := second(nil)
		end(rem, kur8iov1alpha1.RemediationFailed, kur8iov1alpha1.StepSucceeded, testT0)
		clk.SetTime(testT0.Add(30 * time.Second))
		reconcileIncident(b)
		Expect(b.Status.Phase).To(Equal(kur8iov1alpha1.IncidentVerifying))
		clk.SetTime(testT0.Add(time.Minute))
		observe(ctx, b, false, clk.Now())
		reconcileIncident(b)
		Expect(b.Status.Phase).To(Equal(kur8iov1alpha1.IncidentResolved))
	})

	It("does not wait forever for a check that gives no result", func() {
		policy(kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeSuggest)
		runbooks(nil)
		rem := remediationOf(first())
		b := second(nil)
		end(rem, kur8iov1alpha1.RemediationSucceeded, kur8iov1alpha1.StepSucceeded, testT0)
		clk.SetTime(testT0.Add(150 * time.Second))
		reconcileIncident(b)
		Expect(b.Status.Phase).To(Equal(kur8iov1alpha1.IncidentUndiagnosed))
		Expect(b.Status.History[len(b.Status.History)-1].Message).To(ContainSubstring("gave no result"))
	})

	It("goes on to its own last resort when the shared repair fails", func() {
		policy(kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeSuggest)
		runbooks(nil)
		readyRunbook(ctx, "join-rb-last", secondCheck, func(rb *kur8iov1alpha1.KuratioRunbook) {
			inSecondDomain(rb)
			rb.Spec.LastResort, rb.Spec.Risk = true, kur8iov1alpha1.RiskHigh
			rb.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRebootNode}
		})
		rem := remediationOf(first())
		b := second(nil)
		By("the step failed, so there is nothing to wait for")
		end(rem, kur8iov1alpha1.RemediationFailed, kur8iov1alpha1.StepFailed, testT0)
		reconcileIncident(b)
		Expect(b.Status.Phase).To(Equal(kur8iov1alpha1.IncidentDiagnosed), "history: %v", b.Status.History)
		Expect(b.Status.Diagnosis.RunbookRef).To(Equal("join-rb-last"))
		last := remediationOf(b)
		Expect(last.Spec.IncidentRef).To(Equal(b.Name))
	})

	It("gives a joined incident its own remediation when the shared one is skipped", func() {
		// The first may run without approval, the second may not.
		policy(kur8iov1alpha1.ModeEnforce, kur8iov1alpha1.ModeSuggest)
		runbooks(nil)
		a := first()
		rem := remediationOf(a)
		b := second(nil)
		Expect(b.Status.RemediationRef).To(Equal(rem.Name))

		By("the first fault clears before the start: the repair does not run for the second")
		observe(ctx, a, false, testT0.Add(time.Second))
		reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationSkipped))
		reconcileIncident(b)
		own := remediationOf(b)
		Expect(own.Name).NotTo(Equal(rem.Name))
		Expect(own.Spec.IncidentRef).To(Equal(b.Name))
		Expect(own.Spec.RunbookRef).To(Equal(secondRb))
		Expect(own.Spec.Risk).To(Equal(kur8iov1alpha1.RiskHigh))
		reconcileRem(own)
		Expect(own.Status.Phase).To(Equal(kur8iov1alpha1.RemediationAwaitingApproval))
	})

	It("does not ask again for a joined incident when a human rejects the shared one", func() {
		policy(kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeSuggest)
		runbooks(nil)
		rem := remediationOf(first())
		b := second(nil)
		rem.Spec.Approval = kur8iov1alpha1.ApprovalRejected
		Expect(k8sClient.Update(ctx, rem)).To(Succeed())
		reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationRejected))
		reconcileIncident(b)
		Expect(b.Status.Phase).To(Equal(kur8iov1alpha1.IncidentDiagnosed))
		Expect(b.Status.RemediationRef).To(Equal(rem.Name))
	})

	DescribeTable("make their own remediation", func(firstMode, secondMode kur8iov1alpha1.Mode, change func(*kur8iov1alpha1.KuratioRunbook),
		changeRem func(*kur8iov1alpha1.KuratioRemediation), changeInc func(*kur8iov1alpha1.KuratioIncident)) {
		policy(firstMode, secondMode)
		runbooks(change)
		rem := remediationOf(first())
		if changeRem != nil {
			changeRem(rem)
		}
		b := second(changeInc)
		own := remediationOf(b)
		Expect(own.Name).NotTo(Equal(rem.Name))
		Expect(own.Spec.IncidentRef).To(Equal(b.Name))
	},
		Entry("for another unit", kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeSuggest, func(rb *kur8iov1alpha1.KuratioRunbook) {
			rb.Spec.Steps[0].Action.RestartSystemdUnit.Unit = "containerd.service"
		}, nil, nil),
		Entry("with one more step", kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeSuggest, func(rb *kur8iov1alpha1.KuratioRunbook) {
			s := *rb.Spec.Steps[0].DeepCopy()
			s.Name, s.Action.RestartSystemdUnit.Unit = "more", "containerd.service"
			rb.Spec.Steps = append(rb.Spec.Steps, s)
		}, nil, nil),
		Entry("with preconditions", kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeSuggest, func(rb *kur8iov1alpha1.KuratioRunbook) {
			rb.Spec.Steps[0].Preconditions = []kur8iov1alpha1.CELExpression{"target.name != ''"}
		}, nil, nil),
		Entry("when it runs by itself and the other waits for approval", kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeEnforce,
			func(rb *kur8iov1alpha1.KuratioRunbook) { rb.Spec.Risk = kur8iov1alpha1.RiskLow }, nil, nil),
		Entry("when a human rejected the other", kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeSuggest, nil,
			func(rem *kur8iov1alpha1.KuratioRemediation) {
				rem.Spec.Approval = kur8iov1alpha1.ApprovalRejected
				Expect(k8sClient.Update(ctx, rem)).To(Succeed())
			}, nil),
		Entry("when the other has ended", kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeSuggest, nil,
			func(rem *kur8iov1alpha1.KuratioRemediation) {
				end(rem, kur8iov1alpha1.RemediationSucceeded, kur8iov1alpha1.StepSucceeded, testT0)
			}, nil),
		Entry("when the fault began after the other's steps", kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeSuggest, nil,
			func(rem *kur8iov1alpha1.KuratioRemediation) {
				end(rem, kur8iov1alpha1.RemediationVerifying, kur8iov1alpha1.StepSucceeded, testT0)
			}, func(inc *kur8iov1alpha1.KuratioIncident) {
				inc.Status.FaultSince = &metav1.Time{Time: testT0.Add(time.Second)}
			}),
	)

	It("join a repair that runs already, and one that a human approved", func() {
		policy(kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeEnforce)
		runbooks(func(rb *kur8iov1alpha1.KuratioRunbook) { rb.Spec.Risk = kur8iov1alpha1.RiskLow })
		rem := remediationOf(first())
		rem.Spec.Approval = kur8iov1alpha1.ApprovalApproved
		Expect(k8sClient.Update(ctx, rem)).To(Succeed())
		b := second(nil)
		Expect(b.Status.RemediationRef).To(Equal(rem.Name))

		end(rem, kur8iov1alpha1.RemediationRunning, kur8iov1alpha1.StepRunning, testT0)
		c := faultyIncidentIn(ctx, secondDomain, "join-third", secondCheck, testT0.Add(time.Second))
		reconcileIncident(c)
		Expect(c.Status.RemediationRef).To(Equal(rem.Name))
	})

	It("do not repeat an action that another runbook just ran", func() {
		policy(kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeSuggest)
		runbooks(nil)
		rem := remediationOf(first())
		end(rem, kur8iov1alpha1.RemediationSucceeded, kur8iov1alpha1.StepSucceeded, testT0)
		clk.SetTime(testT0.Add(5 * time.Minute))
		own := remediationOf(second(nil))
		own.Spec.Approval = kur8iov1alpha1.ApprovalApproved
		Expect(k8sClient.Update(ctx, own)).To(Succeed())
		reconcileRem(own)
		Expect(own.Status.StartTime).To(BeNil(), "it restarted the unit again")
		c := meta.FindStatusCondition(own.Status.Conditions, kur8iov1alpha1.ConditionProgressing)
		Expect(c.Reason).To(Equal(string(safety.ReasonCooldown)))
		Expect(c.Message).To(ContainSubstring("runbook " + firstRb + ", which does the same as " + secondRb))

		By("the cooldown ends")
		clk.SetTime(testT0.Add(31 * time.Minute))
		reconcileRem(own)
		Expect(own.Status.Phase).To(Equal(kur8iov1alpha1.RemediationRunning))
	})
})
