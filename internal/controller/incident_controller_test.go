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
	"github.com/prometheus/client_golang/prometheus/testutil"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/metrics"
)

var _ = Describe("Incident Controller", func() {
	var (
		ctx context.Context
		clk *clocktesting.FakePassiveClock
		r   *IncidentReconciler
	)

	BeforeEach(func() {
		ctx = context.Background()
		clk = clocktesting.NewFakePassiveClock(testT0)
		r = &IncidentReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Engine: newEngine(), Clock: clk}
	})

	// reconcileIncident runs the reconciler and returns the incident as stored.
	reconcileIncident := func(inc *kur8iov1alpha1.KuratioIncident) *kur8iov1alpha1.KuratioIncident {
		GinkgoHelper()
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(inc)})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(inc), inc)).To(Succeed())
		return inc
	}
	remediationOf := func(inc *kur8iov1alpha1.KuratioIncident) *kur8iov1alpha1.KuratioRemediation {
		GinkgoHelper()
		var rem kur8iov1alpha1.KuratioRemediation
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: inc.Status.RemediationRef}, &rem)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, &rem)
		return &rem
	}
	setRemediationPhase := func(rem *kur8iov1alpha1.KuratioRemediation, phase kur8iov1alpha1.RemediationPhase) {
		GinkgoHelper()
		rem.Status.Phase = phase
		Expect(k8sClient.Status().Update(ctx, rem)).To(Succeed())
	}

	It("is Undiagnosed with NoMatch when no runbook matches", func() {
		counter := metrics.IncidentTransitions.WithLabelValues(testDomain, "Undiagnosed", "NoMatch")
		before := testutil.ToFloat64(counter)
		inc := reconcileIncident(faultyIncident(ctx, "inc-nomatch", "nomatch-check", testT0))
		Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentUndiagnosed))
		Expect(inc.Status.UndiagnosedReason).To(Equal(kur8iov1alpha1.UndiagnosedNoMatch))
		Expect(testutil.ToFloat64(counter)).To(Equal(before + 1))
	})

	It("ignores runbooks whose diagnosis.when is false, or which are not Ready", func() {
		readyRunbook(ctx, "rb-when-false", "when-check", func(rb *kur8iov1alpha1.KuratioRunbook) {
			rb.Spec.Diagnosis.When = "evidence['error'] == 'timeout'"
		})
		notReady := validRunbook("rb-not-ready")
		notReady.Spec.Diagnosis.Checks = []string{"when-check"}
		create(ctx, notReady)

		inc := reconcileIncident(faultyIncident(ctx, "inc-when", "when-check", testT0))
		Expect(inc.Status.UndiagnosedReason).To(Equal(kur8iov1alpha1.UndiagnosedNoMatch))
	})

	It("is Undiagnosed with Conflict when two runbooks match", func() {
		readyRunbook(ctx, "rb-conflict-a", "conflict-check", nil)
		readyRunbook(ctx, "rb-conflict-b", "conflict-check", nil)
		inc := reconcileIncident(faultyIncident(ctx, "inc-conflict", "conflict-check", testT0))
		Expect(inc.Status.UndiagnosedReason).To(Equal(kur8iov1alpha1.UndiagnosedConflict))
		Expect(inc.Status.History[len(inc.Status.History)-1].Message).To(ContainSubstring("rb-conflict-a, rb-conflict-b"))
	})

	It("only records a diagnosis in observe mode", func() {
		readyRunbook(ctx, "rb-observe", "observe-check", func(rb *kur8iov1alpha1.KuratioRunbook) {
			rb.Spec.Diagnosis.When = "evidence['error'].contains('refused') && incident.spec.target.kind == 'Node'"
		})
		inc := reconcileIncident(faultyIncident(ctx, "inc-observe", "observe-check", testT0))
		Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentDiagnosed))
		Expect(inc.Status.Diagnosis).To(Equal(&kur8iov1alpha1.DiagnosisResult{Name: "kubelet-unresponsive", RunbookRef: "rb-observe"}))
		Expect(inc.Status.RemediationRef).To(BeEmpty())

		By("the fault clearing resolves it")
		observe(ctx, inc, false, testT0.Add(time.Minute))
		inc = reconcileIncident(inc)
		Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentResolved))
		Expect(inc.Status.ResolvedTime).To(BeNil(), "resolvedTime is only for a verified fix")
	})

	It("creates a remediation in suggest mode and follows it to Resolved", func() {
		withPolicy(ctx, kur8iov1alpha1.ModeSuggest)
		rb := readyRunbook(ctx, "rb-suggest", "suggest-check", nil)
		inc := reconcileIncident(faultyIncident(ctx, "inc-suggest", "suggest-check", testT0))
		Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentDiagnosed))
		Expect(inc.Status.RemediationRef).NotTo(BeEmpty())

		rem := remediationOf(inc)
		Expect(rem.Spec).To(Equal(kur8iov1alpha1.RemediationSpec{
			IncidentRef: inc.Name, RunbookRef: rb.Name, RunbookGeneration: rb.Generation,
			Risk: kur8iov1alpha1.RiskLow, Target: inc.Spec.Target, NodeName: inc.Spec.NodeName,
		}))
		Expect(metav1.IsControlledBy(rem, inc)).To(BeTrue())

		By("a second reconcile does not create another")
		name := inc.Status.RemediationRef
		Expect(reconcileIncident(inc).Status.RemediationRef).To(Equal(name))
		var list kur8iov1alpha1.KuratioRemediationList
		Expect(k8sClient.List(ctx, &list, client.MatchingLabels{LabelIncident: inc.Name})).To(Succeed())
		Expect(list.Items).To(HaveLen(1))

		By("the incident mirrors the remediation's phases")
		setRemediationPhase(rem, kur8iov1alpha1.RemediationRunning)
		Expect(reconcileIncident(inc).Status.Phase).To(Equal(kur8iov1alpha1.IncidentRemediating))
		setRemediationPhase(rem, kur8iov1alpha1.RemediationVerifying)
		Expect(reconcileIncident(inc).Status.Phase).To(Equal(kur8iov1alpha1.IncidentVerifying))
		setRemediationPhase(rem, kur8iov1alpha1.RemediationSucceeded)
		inc = reconcileIncident(inc)
		Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentResolved))
		Expect(inc.Status.ResolvedTime.Time).To(BeTemporally("==", testT0))
		Expect(inc.Status.History).To(HaveLen(5))
	})

	It("is Undiagnosed with VerificationFailed when the remediation fails", func() {
		withPolicy(ctx, kur8iov1alpha1.ModeSuggest)
		readyRunbook(ctx, "rb-fail", "fail-check", nil)
		inc := reconcileIncident(faultyIncident(ctx, "inc-fail", "fail-check", testT0))
		setRemediationPhase(remediationOf(inc), kur8iov1alpha1.RemediationFailed)
		inc = reconcileIncident(inc)
		Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentUndiagnosed))
		Expect(inc.Status.UndiagnosedReason).To(Equal(kur8iov1alpha1.UndiagnosedVerificationFailed))
	})

	It("escalates a failed remediation to the one last-resort runbook, and only once", func() {
		withPolicy(ctx, kur8iov1alpha1.ModeSuggest)
		readyRunbook(ctx, "rb-first", "esc-check", nil)
		readyRunbook(ctx, "rb-last", "esc-check", func(rb *kur8iov1alpha1.KuratioRunbook) {
			rb.Spec.LastResort, rb.Spec.Risk = true, kur8iov1alpha1.RiskHigh
		})

		By("the last resort is not a second match: the first choice is diagnosed")
		inc := reconcileIncident(faultyIncident(ctx, "inc-esc", "esc-check", testT0))
		Expect(inc.Status.Diagnosis.RunbookRef).To(Equal("rb-first"))
		first := remediationOf(inc)

		By("the first choice fails: a remediation of the last resort is made")
		setRemediationPhase(first, kur8iov1alpha1.RemediationFailed)
		inc = reconcileIncident(inc)
		Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentDiagnosed), "history: %v", inc.Status.History)
		Expect(inc.Status.Diagnosis.RunbookRef).To(Equal("rb-last"))
		last := remediationOf(inc)
		Expect(last.Name).To(Equal(first.Name + "-lr"))
		Expect(last.Spec.RunbookRef).To(Equal("rb-last"))
		Expect(last.Spec.Risk).To(Equal(kur8iov1alpha1.RiskHigh))

		By("the last resort fails too: Undiagnosed")
		setRemediationPhase(last, kur8iov1alpha1.RemediationFailed)
		inc = reconcileIncident(inc)
		Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentUndiagnosed))
		Expect(inc.Status.UndiagnosedReason).To(Equal(kur8iov1alpha1.UndiagnosedVerificationFailed))
	})

	It("does not choose a last-resort runbook first", func() {
		withPolicy(ctx, kur8iov1alpha1.ModeSuggest)
		readyRunbook(ctx, "rb-only-last", "only-last-check", func(rb *kur8iov1alpha1.KuratioRunbook) {
			rb.Spec.LastResort, rb.Spec.Risk = true, kur8iov1alpha1.RiskHigh
		})
		inc := reconcileIncident(faultyIncident(ctx, "inc-only-last", "only-last-check", testT0))
		Expect(inc.Status.UndiagnosedReason).To(Equal(kur8iov1alpha1.UndiagnosedNoMatch))
	})

	It("reopens a fault that comes back, and is Undiagnosed after too many reopens", func() {
		withPolicy(ctx, kur8iov1alpha1.ModeSuggest)
		readyRunbook(ctx, "rb-reopen", "reopen-check", nil)
		inc := reconcileIncident(faultyIncident(ctx, "inc-reopen", "reopen-check", testT0))
		seen := map[string]bool{}

		for i := range DefaultMaxReopens {
			By("a verified fix")
			rem := remediationOf(inc)
			Expect(seen[rem.Name]).To(BeFalse(), "a new episode reused remediation %s", rem.Name)
			seen[rem.Name] = true
			setRemediationPhase(rem, kur8iov1alpha1.RemediationSucceeded)
			observe(ctx, inc, false, clk.Now())
			Expect(reconcileIncident(inc).Status.Phase).To(Equal(kur8iov1alpha1.IncidentResolved))

			By("the fault comes back within the window")
			clk.SetTime(clk.Now().Add(10 * time.Minute))
			observe(ctx, inc, true, clk.Now())
			inc = reconcileIncident(inc)
			Expect(inc.Status.ReopenCount).To(Equal(int32(i + 1)))
			if i+1 < DefaultMaxReopens {
				Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentDiagnosed))
				Expect(inc.Status.RemediationRef).NotTo(BeEmpty())
			}
		}
		Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentUndiagnosed))
		Expect(inc.Status.UndiagnosedReason).To(Equal(kur8iov1alpha1.UndiagnosedReopened))
		Expect(inc.Status.RemediationRef).To(BeEmpty())
	})

	It("does not count a fault that returns after the window as a reopen", func() {
		withPolicy(ctx, kur8iov1alpha1.ModeSuggest)
		readyRunbook(ctx, "rb-late", "late-check", nil)
		inc := reconcileIncident(faultyIncident(ctx, "inc-late", "late-check", testT0))
		setRemediationPhase(remediationOf(inc), kur8iov1alpha1.RemediationSucceeded)
		observe(ctx, inc, false, clk.Now())
		reconcileIncident(inc)

		clk.SetTime(clk.Now().Add(2 * time.Hour))
		observe(ctx, inc, true, clk.Now())
		inc = reconcileIncident(inc)
		Expect(inc.Status.ReopenCount).To(BeZero())
		Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentDiagnosed))
		remediationOf(inc)
	})

	It("waits for the check's for before diagnosing, also when the fault comes back", func() {
		withPolicy(ctx, kur8iov1alpha1.ModeSuggest)
		chk := validCheck("for-check")
		chk.Spec.For = metav1.Duration{Duration: 2 * time.Minute}
		create(ctx, chk)
		readyRunbook(ctx, "rb-for", "for-check", nil)

		inc := reconcileIncident(faultyIncident(ctx, "inc-for", "for-check", testT0))
		Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentDetected))
		clk.SetTime(testT0.Add(time.Minute))
		observe(ctx, inc, true, clk.Now())
		Expect(reconcileIncident(inc).Status.Diagnosis).To(BeNil())

		clk.SetTime(testT0.Add(2 * time.Minute))
		observe(ctx, inc, true, clk.Now())
		inc = reconcileIncident(inc)
		Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentDiagnosed))
		setRemediationPhase(remediationOf(inc), kur8iov1alpha1.RemediationSucceeded)
		observe(ctx, inc, false, clk.Now())
		Expect(reconcileIncident(inc).Status.Phase).To(Equal(kur8iov1alpha1.IncidentResolved))

		By("the fault comes back: the wait starts again")
		clk.SetTime(testT0.Add(10 * time.Minute))
		observe(ctx, inc, true, clk.Now())
		inc = reconcileIncident(inc)
		Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentResolved))
		Expect(inc.Status.ReopenCount).To(BeZero())
		clk.SetTime(testT0.Add(12 * time.Minute))
		observe(ctx, inc, true, clk.Now())
		inc = reconcileIncident(inc)
		Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentDiagnosed))
		Expect(inc.Status.ReopenCount).To(Equal(int32(1)))
		remediationOf(inc)
	})

	It("resolves an incident whose fault cleared before diagnosis", func() {
		inc := faultyIncident(ctx, "inc-cleared", "cleared-check", testT0)
		observe(ctx, inc, false, testT0)
		Expect(reconcileIncident(inc).Status.Phase).To(Equal(kur8iov1alpha1.IncidentResolved))
	})

	Context("with old resolved incidents", func() {
		const day = 24 * time.Hour
		// resolvedIncident is an incident that was resolved at testT0.
		resolvedIncident := func(name string) *kur8iov1alpha1.KuratioIncident {
			GinkgoHelper()
			inc := faultyIncident(ctx, name, "old-check", testT0)
			observe(ctx, inc, false, testT0)
			Expect(reconcileIncident(inc).Status.Phase).To(Equal(kur8iov1alpha1.IncidentResolved))
			return inc
		}
		// at reconciles the incident that long after testT0. It returns when
		// the incident comes back and whether it is still there.
		at := func(inc *kur8iov1alpha1.KuratioIncident, d time.Duration) (time.Duration, bool) {
			GinkgoHelper()
			clk.SetTime(testT0.Add(d))
			res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(inc)})
			Expect(err).NotTo(HaveOccurred())
			err = k8sClient.Get(ctx, client.ObjectKeyFromObject(inc), inc)
			Expect(client.IgnoreNotFound(err)).NotTo(HaveOccurred())
			return res.RequeueAfter, err == nil
		}

		It("deletes one after 30 days without a Policy, and not before", func() {
			inc := resolvedIncident("inc-old")
			after, there := at(inc, 30*day-time.Minute)
			Expect(there).To(BeTrue())
			Expect(after).To(Equal(time.Minute))
			_, there = at(inc, 30*day)
			Expect(there).To(BeFalse())
		})

		It("follows the Policy, and keeps all with 0s", func() {
			pol := withPolicy(ctx, kur8iov1alpha1.ModeObserve)
			Expect(pol.Spec.IncidentRetention.Duration).To(Equal(DefaultIncidentRetention))
			inc := resolvedIncident("inc-old-policy")

			pol.Spec.IncidentRetention = &metav1.Duration{}
			Expect(k8sClient.Update(ctx, pol)).To(Succeed())
			after, there := at(inc, 365*day)
			Expect(there).To(BeTrue())
			Expect(after).To(BeZero())

			pol.Spec.IncidentRetention = &metav1.Duration{Duration: 7 * day}
			Expect(k8sClient.Update(ctx, pol)).To(Succeed())
			Expect(r.policyIncidents(ctx, pol)).To(ContainElement(
				reconcile.Request{NamespacedName: client.ObjectKeyFromObject(inc)}))
			_, there = at(inc, 7*day-time.Second)
			Expect(there).To(BeTrue())
			_, there = at(inc, 7*day)
			Expect(there).To(BeFalse())
		})

		It("counts from when the fault was last seen", func() {
			inc := resolvedIncident("inc-old-seen")
			// Seen again for less than the check's for: the phase stays.
			observe(ctx, inc, true, testT0.Add(10*day))
			observe(ctx, inc, false, testT0.Add(10*day))
			after, there := at(inc, 30*day)
			Expect(there).To(BeTrue())
			Expect(after).To(Equal(10 * day))
		})

		It("never deletes an incident that is not over", func() {
			undiagnosed := reconcileIncident(faultyIncident(ctx, "inc-old-open", "old-check", testT0))
			Expect(undiagnosed.Status.Phase).To(Equal(kur8iov1alpha1.IncidentUndiagnosed))
			_, there := at(undiagnosed, 365*day)
			Expect(there).To(BeTrue())

			clk.SetTime(testT0)
			back := resolvedIncident("inc-old-back")
			observe(ctx, back, true, testT0.Add(365*day))
			_, there = at(back, 365*day)
			Expect(there).To(BeTrue())
			Expect(back.Status.Phase).NotTo(Equal(kur8iov1alpha1.IncidentResolved))
		})

		It("waits until the notices are sent", func() {
			inc := resolvedIncident("inc-old-notice")
			inc.Status.Notification = &kur8iov1alpha1.NotificationStatus{Since: metav1.NewTime(testT0)}
			Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())
			_, there := at(inc, 365*day)
			Expect(there).To(BeTrue())
			inc.Status.Notification = nil
			Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())
			_, there = at(inc, 365*day)
			Expect(there).To(BeFalse())
		})

		It("does not delete one whose fault came back unseen by the cache", func() {
			inc := resolvedIncident("inc-old-race")
			stale := inc.DeepCopy()
			observe(ctx, inc, true, testT0.Add(31*day))
			_, err := r.expire(ctx, stale, testT0.Add(31*day))
			Expect(apierrors.IsConflict(err)).To(BeTrue())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(inc), inc)).To(Succeed())
		})
	})

	Context("without the node agent", func() {
		BeforeEach(func() { r.NoAgent = true })
		restartPod := func(rb *kur8iov1alpha1.KuratioRunbook) {
			rb.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartPod}
		}

		It("leaves an incident whose runbook needs the agent to a human", func() {
			withPolicy(ctx, kur8iov1alpha1.ModeEnforce)
			readyRunbook(ctx, "rb-noagent", "noagent-check", nil)
			inc := reconcileIncident(faultyIncident(ctx, "inc-noagent", "noagent-check", testT0))
			Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentUndiagnosed))
			Expect(inc.Status.UndiagnosedReason).To(Equal(kur8iov1alpha1.UndiagnosedNoMatch))
			Expect(inc.Status.RemediationRef).To(BeEmpty())
			Expect(inc.Status.Diagnosis.RunbookRef).To(Equal("rb-noagent"))
			Expect(inc.Status.History[len(inc.Status.History)-1].Message).To(ContainSubstring("needs the node agent"))
		})

		It("still records the diagnosis in observe mode", func() {
			readyRunbook(ctx, "rb-noagent-observe", "noagent-observe-check", nil)
			inc := reconcileIncident(faultyIncident(ctx, "inc-noagent-observe", "noagent-observe-check", testT0))
			Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentDiagnosed))
		})

		It("proposes a repair that needs no agent, but not a last resort that does", func() {
			withPolicy(ctx, kur8iov1alpha1.ModeSuggest)
			readyRunbook(ctx, "rb-noagent-pod", "noagent-pod-check", restartPod)
			readyRunbook(ctx, "rb-noagent-last", "noagent-pod-check", func(rb *kur8iov1alpha1.KuratioRunbook) {
				rb.Spec.LastResort, rb.Spec.Risk = true, kur8iov1alpha1.RiskHigh
			})
			inc := reconcileIncident(faultyIncident(ctx, "inc-noagent-pod", "noagent-pod-check", testT0))
			Expect(inc.Status.RemediationRef).NotTo(BeEmpty())
			setRemediationPhase(remediationOf(inc), kur8iov1alpha1.RemediationFailed)
			inc = reconcileIncident(inc)
			Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentUndiagnosed))
			Expect(inc.Status.UndiagnosedReason).To(Equal(kur8iov1alpha1.UndiagnosedVerificationFailed))
			Expect(inc.Status.Diagnosis.RunbookRef).To(Equal("rb-noagent-pod"))
		})
	})
})
