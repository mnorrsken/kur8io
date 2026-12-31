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
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/actions"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/metrics"
	"github.com/mnorrsken/kur8io/internal/safety"
)

const (
	appLabel = "app"
	dnsName  = "dns"
	cpNode   = "cp-1"
	cpPeer   = "cp-2"
)

var _ = Describe("Remediation Controller", func() {
	var (
		ctx context.Context
		clk *clocktesting.FakePassiveClock
		r   *RemediationReconciler
	)

	BeforeEach(func() {
		ctx = context.Background()
		clk = clocktesting.NewFakePassiveClock(testT0)
		r = &RemediationReconciler{
			Client:    k8sClient,
			Scheme:    k8sClient.Scheme(),
			APIReader: k8sClient,
			Engine:    newEngine(),
			Actions:   &actions.Executor{Client: k8sClient, Reader: k8sClient},
			Clock:     clk,
		}
	})

	reconcileRem := func(rem *kur8iov1alpha1.KuratioRemediation) reconcile.Result {
		GinkgoHelper()
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rem)})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(rem), rem)).To(Succeed())
		return res
	}
	progress := func(rem *kur8iov1alpha1.KuratioRemediation) *metav1.Condition {
		return meta.FindStatusCondition(rem.Status.Conditions, kur8iov1alpha1.ConditionProgressing)
	}
	// newRemediation creates a remediation of rb for inc.
	newRemediation := func(name string, inc *kur8iov1alpha1.KuratioIncident, rb *kur8iov1alpha1.KuratioRunbook,
		mut func(*kur8iov1alpha1.KuratioRemediation)) *kur8iov1alpha1.KuratioRemediation {
		GinkgoHelper()
		rem := &kur8iov1alpha1.KuratioRemediation{
			Name: name,
			Spec: kur8iov1alpha1.RemediationSpec{
				IncidentRef: inc.Name, RunbookRef: rb.Name, RunbookGeneration: rb.Generation,
				Risk: rb.Spec.Risk, Target: inc.Spec.Target, NodeName: inc.Spec.NodeName,
			},
		}
		if mut != nil {
			mut(rem)
		}
		create(ctx, rem)
		return rem
	}
	// skipStep is a step that changes nothing: its precondition is false.
	skipStep := func(rb *kur8iov1alpha1.KuratioRunbook) {
		rb.Spec.Steps[0].Preconditions = []kur8iov1alpha1.CELExpression{"target.name == 'no-such-node'"}
		rb.Spec.Verification = kur8iov1alpha1.Verification{Delay: dur(30 * time.Second), Retries: 1}
	}
	breakers := func(rb *kur8iov1alpha1.KuratioRunbook) []kur8iov1alpha1.Breaker {
		GinkgoHelper()
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(rb), rb)).To(Succeed())
		return rb.Status.Breakers
	}

	It("gives preconditions the other open incidents on the incident's node", func() {
		const node = "w-preconditions"
		onNode := func(name, nodeName string, fault bool) *kur8iov1alpha1.KuratioIncident {
			GinkgoHelper()
			inc := validIncident(name)
			inc.Labels = map[string]string{incident.LabelNode: nodeName}
			inc.Spec.CheckRef, inc.Spec.Domain, inc.Spec.NodeName = "check-"+name, domainCNI, nodeName
			inc.Spec.Target = kur8iov1alpha1.Target{Kind: nodeKind, Name: nodeName}
			create(ctx, inc)
			inc.Status = kur8iov1alpha1.IncidentStatus{Phase: kur8iov1alpha1.IncidentDetected, FaultPresent: fault}
			Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())
			return inc
		}
		self := onNode("pre-self", node, true)
		onNode("pre-cni", node, true)
		onNode("pre-cni-gone", node, false)
		onNode("pre-other-node", "w-elsewhere", true)

		got, err := r.nodeIncidents(ctx, self)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(ConsistOf(map[string]any{"name": "pre-cni", keyCheckRef: "check-pre-cni", keyDomain: domainCNI,
			"phase": string(kur8iov1alpha1.IncidentDetected)}))
		ok, err := r.Engine.EvalBool(ctx, engine.KindPrecondition, "!nodeIncidents.exists(i, i.domain == 'cni')",
			map[string]any{"incident": map[string]any{}, "target": map[string]any{}, "nodeIncidents": got})
		Expect(err).NotTo(HaveOccurred())
		Expect(ok).To(BeFalse())

		// targetObject: the live Pod, or an empty map once it is gone.
		pod := &corev1.Pod{Name: "pre-stuck", Namespace: metav1.NamespaceDefault,
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "pause"}}}}
		create(ctx, pod)
		obj, err := r.targetObject(ctx, kur8iov1alpha1.Target{Kind: kindPod, Namespace: pod.Namespace, Name: pod.Name})
		Expect(err).NotTo(HaveOccurred())
		Expect(obj).To(HaveKeyWithValue("metadata", HaveKeyWithValue("name", "pre-stuck")))
		obj, err = r.targetObject(ctx, kur8iov1alpha1.Target{Kind: kindPod, Namespace: pod.Namespace, Name: "gone"})
		Expect(err).NotTo(HaveOccurred())
		Expect(obj).To(BeEmpty())
	})

	It("is Skipped in observe mode", func() {
		rb := readyRunbook(ctx, "rem-observe", "rem-observe-check", nil)
		inc := faultyIncident(ctx, "rem-observe-inc", "rem-observe-check", testT0)
		rem := newRemediation("rem-observe", inc, rb, nil)
		refused := metrics.GateFindings.WithLabelValues(string(safety.ReasonModeObserve), "Refuse")
		before := testutil.ToFloat64(refused)
		reconcileRem(rem)
		Expect(testutil.ToFloat64(refused)).To(Equal(before + 1))
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationSkipped))
		Expect(progress(rem).Reason).To(Equal(string(safety.ReasonModeObserve)))
	})

	It("waits for approval in suggest mode, then runs", func() {
		withPolicy(ctx, kur8iov1alpha1.ModeSuggest)
		rb := readyRunbook(ctx, "rem-approve", "rem-approve-check", skipStep)
		inc := faultyIncident(ctx, "rem-approve-inc", "rem-approve-check", testT0)
		rem := newRemediation("rem-approve", inc, rb, nil)

		reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationAwaitingApproval))
		Expect(rem.Status.Steps).To(BeEmpty())

		rem.Spec.Approval = kur8iov1alpha1.ApprovalApproved
		Expect(k8sClient.Update(ctx, rem)).To(Succeed())
		reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationVerifying))
		Expect(rem.Status.StartTime.Time).To(BeTemporally("==", testT0))
		Expect(rem.Status.Steps).To(HaveLen(1))
		Expect(rem.Status.Steps[0].Phase).To(Equal(kur8iov1alpha1.StepSkipped))
		Expect(rem.Status.Steps[0].Message).To(ContainSubstring("precondition 0 is false"))
	})

	It("runs a high-risk runbook without approval only when the Policy names it", func() {
		p := validPolicy()
		p.Spec.DefaultMode, p.Spec.SoakPeriod = kur8iov1alpha1.ModeEnforce, &metav1.Duration{}
		p.Spec.AutoApprove = []string{"rem-auto"}
		create(ctx, p)
		high := func(rb *kur8iov1alpha1.KuratioRunbook) {
			skipStep(rb)
			rb.Spec.Risk = kur8iov1alpha1.RiskHigh
		}
		inc := faultyIncident(ctx, "rem-auto-inc", "rem-auto-check", testT0)
		other := newRemediation("rem-auto-other", inc, readyRunbook(ctx, "rem-auto-other", "rem-auto-check", high), nil)
		reconcileRem(other)
		Expect(other.Status.Phase).To(Equal(kur8iov1alpha1.RemediationAwaitingApproval))

		rem := newRemediation("rem-auto", inc, readyRunbook(ctx, "rem-auto", "rem-auto-check", high), nil)
		reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationVerifying))
		Expect(rem.Spec.Approval).To(BeEmpty())
	})

	It("is Rejected when a human rejects it", func() {
		withPolicy(ctx, kur8iov1alpha1.ModeSuggest)
		rb := readyRunbook(ctx, "rem-reject", "rem-reject-check", nil)
		inc := faultyIncident(ctx, "rem-reject-inc", "rem-reject-check", testT0)
		rem := newRemediation("rem-reject", inc, rb, func(rem *kur8iov1alpha1.KuratioRemediation) {
			rem.Spec.Approval = kur8iov1alpha1.ApprovalRejected
		})
		reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationRejected))
	})

	It("is Skipped when the fault cleared or the runbook changed", func() {
		withPolicy(ctx, kur8iov1alpha1.ModeEnforce)
		rb := readyRunbook(ctx, "rem-stale", "rem-stale-check", nil)
		inc := faultyIncident(ctx, "rem-stale-inc", "rem-stale-check", testT0)

		cleared := newRemediation("rem-cleared", inc, rb, nil)
		observe(ctx, inc, false, testT0)
		reconcileRem(cleared)
		Expect(cleared.Status.Phase).To(Equal(kur8iov1alpha1.RemediationSkipped))
		Expect(progress(cleared).Message).To(ContainSubstring("fault cleared"))

		observe(ctx, inc, true, testT0)
		changed := newRemediation("rem-changed", inc, rb, nil)
		rb.Spec.Cooldown = dur(time.Hour)
		Expect(k8sClient.Update(ctx, rb)).To(Succeed())
		reconcileRem(changed)
		Expect(changed.Status.Phase).To(Equal(kur8iov1alpha1.RemediationSkipped))
		Expect(progress(changed).Message).To(ContainSubstring("changed after this remediation was created"))
	})

	It("restarts a pod, verifies, and succeeds", func() {
		withPolicy(ctx, kur8iov1alpha1.ModeEnforce)
		ns := &corev1.Namespace{Name: "rem-restart"}
		create(ctx, ns)
		pod := &corev1.Pod{
			Name: dnsName, Namespace: ns.Name, Labels: map[string]string{appLabel: dnsName},
			OwnerReferences: rsOwner(dnsName, "00000000-0000-0000-0000-000000000001"),
			Spec:            corev1.PodSpec{NodeName: testNode, Containers: []corev1.Container{{Name: "c", Image: pauseImage}}},
		}
		create(ctx, pod)
		rb := readyRunbook(ctx, "rem-restart", "rem-restart-check", func(rb *kur8iov1alpha1.KuratioRunbook) {
			rb.Spec.Steps[0] = kur8iov1alpha1.Step{Name: "restart-dns", Action: kur8iov1alpha1.Action{
				Type: kur8iov1alpha1.ActionRestartPod,
				RestartPod: &kur8iov1alpha1.RestartPodAction{Namespace: ns.Name,
					LabelSelector: metav1.LabelSelector{MatchLabels: map[string]string{appLabel: dnsName}}},
			}}
		})
		// The pod must be older than the step, or it counts as a replacement.
		t := time.Now().Add(time.Minute).Truncate(time.Second)
		clk.SetTime(t)
		inc := faultyIncident(ctx, "rem-restart-inc", "rem-restart-check", t)
		rem := newRemediation("rem-restart", inc, rb, nil)

		res := reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationRunning))
		Expect(rem.Status.Steps[0].Message).To(Equal("deleted pod dns; 0 left to restart"))
		Expect(res.RequeueAfter).To(Equal(5 * time.Second))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pod), pod)).To(Succeed())
		Expect(pod.DeletionTimestamp).NotTo(BeNil(), "the pod was not deleted")

		By("the step waits until the pod is gone")
		clk.SetTime(t.Add(5 * time.Second))
		reconcileRem(rem)
		Expect(rem.Status.Steps[0].Message).To(Equal("waiting for pod dns to go; 0 left to restart"))
		// No kubelet in envtest to finish the deletion.
		Expect(k8sClient.Delete(ctx, pod, client.GracePeriodSeconds(0))).To(Succeed())
		clk.SetTime(t.Add(10 * time.Second))
		res = reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationVerifying))
		Expect(rem.Status.Steps[0].Phase).To(Equal(kur8iov1alpha1.StepSucceeded))
		Expect(res.RequeueAfter).To(Equal(30 * time.Second))

		By("an observation from before the delay does not count")
		clk.SetTime(t.Add(41 * time.Second))
		observe(ctx, inc, false, t.Add(20*time.Second))
		reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationVerifying))
		Expect(rem.Status.VerificationAttempts).To(BeZero())

		By("a passing observation after the delay succeeds")
		observe(ctx, inc, false, clk.Now())
		reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationSucceeded))
		Expect(rem.Status.VerificationAttempts).To(Equal(int32(1)))
		Expect(breakers(rb)).To(BeEmpty())
	})

	It("fails after the retries and opens the circuit breaker at the limit", func() {
		p := withPolicy(ctx, kur8iov1alpha1.ModeEnforce)
		p.Spec.RateLimits.CircuitBreakerFailures = 1
		Expect(k8sClient.Update(ctx, p)).To(Succeed())
		rb := readyRunbook(ctx, "rem-verify-fail", "rem-verify-fail-check", skipStep)
		inc := faultyIncident(ctx, "rem-verify-fail-inc", "rem-verify-fail-check", testT0)
		rem := newRemediation("rem-verify-fail", inc, rb, nil)
		reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationVerifying))

		for i := 1; i <= 2; i++ {
			clk.SetTime(testT0.Add(time.Duration(i) * time.Minute))
			observe(ctx, inc, true, clk.Now())
			reconcileRem(rem)
			Expect(rem.Status.VerificationAttempts).To(Equal(int32(i)))
		}
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationFailed))
		Expect(progress(rem).Message).To(ContainSubstring("verification failed 2 times"))
		Expect(testutil.ToFloat64(metrics.Verifications.WithLabelValues(rb.Name, "fail"))).To(Equal(2.0))
		Expect(testutil.ToFloat64(metrics.Remediations.WithLabelValues(rb.Name, "Failed", "false"))).To(Equal(1.0))
		Expect(testutil.ToFloat64(metrics.BreakersOpened.WithLabelValues(rb.Name))).To(Equal(1.0))
		Expect(breakers(rb)).To(ConsistOf(HaveField("Failures", int32(1))))
		Expect(rb.Status.Breakers[0].Open).To(BeTrue())
		Expect(rb.Status.Breakers[0].Target).To(Equal(safety.TargetKey(inc.Spec.Target)))

		By("a second call does not count the failure twice")
		reconcileRem(rem)
		Expect(breakers(rb)[0].Failures).To(Equal(int32(1)))

		By("the open breaker refuses the next remediation")
		next := newRemediation("rem-verify-fail-2", inc, rb, nil)
		reconcileRem(next)
		Expect(next.Status.Phase).To(Equal(kur8iov1alpha1.RemediationSkipped))
		Expect(progress(next).Reason).To(Equal(string(safety.ReasonCircuitOpen)))
	})

	It("fails verification when no check result arrives", func() {
		withPolicy(ctx, kur8iov1alpha1.ModeEnforce)
		rb := readyRunbook(ctx, "rem-silent", "rem-silent-check", skipStep)
		inc := faultyIncident(ctx, "rem-silent-inc", "rem-silent-check", testT0)
		rem := newRemediation("rem-silent", inc, rb, nil)
		reconcileRem(rem)
		// delay 30s + (retries 1 + 2) x default interval 30s
		clk.SetTime(testT0.Add(2 * time.Minute))
		reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationFailed))
		Expect(progress(rem).Message).To(ContainSubstring("is check rem-silent-check running?"))
	})

	It("leaves node-side steps to the agent and times them out", func() {
		withPolicy(ctx, kur8iov1alpha1.ModeEnforce)
		rb := readyRunbook(ctx, "rem-node-side", "rem-node-side-check", nil)
		inc := faultyIncident(ctx, "rem-node-side-inc", "rem-node-side-check", testT0)
		rem := newRemediation("rem-node-side", inc, rb, nil)

		res := reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationRunning))
		Expect(rem.Status.Steps[0].Phase).To(Equal(kur8iov1alpha1.StepRunning))
		Expect(rem.Status.Steps[0].Message).To(Equal("waiting for the node agent on node " + testNode))
		Expect(res.RequeueAfter).To(Equal(5 * time.Minute))

		clk.SetTime(testT0.Add(5 * time.Minute))
		reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationFailed))
		Expect(rem.Status.Steps[0].Message).To(HavePrefix("timed out after 5m0s"))
	})

	It("keeps the newest finished remediations of an incident", func() {
		now := testT0.Add(24 * time.Hour)
		clk.SetTime(now)
		const incName = "rem-prune-inc"
		rems := make([]*kur8iov1alpha1.KuratioRemediation, 0, 13)
		for i := range 13 {
			rem := &kur8iov1alpha1.KuratioRemediation{
				Name:   fmt.Sprintf("rem-prune-%02d", i),
				Labels: map[string]string{LabelIncident: incName},
				Spec: kur8iov1alpha1.RemediationSpec{IncidentRef: incName, RunbookRef: "rem-prune", RunbookGeneration: 1, DryRun: true,
					Risk: kur8iov1alpha1.RiskLow, Target: kur8iov1alpha1.Target{Kind: "Node", Name: testNode}},
			}
			create(ctx, rem)
			// Finished hours apart, oldest first; the last one a minute ago.
			done := metav1.NewTime(now.Add(-time.Duration(13-i) * time.Hour))
			if i == 12 {
				done = metav1.NewTime(now.Add(-time.Minute))
			}
			rem.Status.Phase, rem.Status.CompletionTime = kur8iov1alpha1.RemediationSucceeded, &done
			Expect(k8sClient.Status().Update(ctx, rem)).To(Succeed())
			rems = append(rems, rem)
		}
		other := &kur8iov1alpha1.KuratioRemediation{Name: "rem-prune-other", Labels: map[string]string{LabelIncident: "rem-prune-other"},
			Spec: rems[0].Spec}
		create(ctx, other)

		Eventually(func() int {
			reconcileRem(rems[12])
			var list kur8iov1alpha1.KuratioRemediationList
			Expect(k8sClient.List(ctx, &list, client.MatchingLabels{LabelIncident: incName})).To(Succeed())
			return len(list.Items)
		}).Should(Equal(keepRemediations))
		for i, rem := range rems {
			err := k8sClient.Get(ctx, client.ObjectKeyFromObject(rem), &kur8iov1alpha1.KuratioRemediation{})
			if i < 3 {
				Expect(apierrors.IsNotFound(err)).To(BeTrue(), "%s should be gone", rem.Name)
			} else {
				Expect(err).NotTo(HaveOccurred(), "%s should be kept", rem.Name)
			}
		}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(other), other)).To(Succeed())
	})

	It("waits while a control-plane node's peers could not keep quorum", func() {
		withPolicy(ctx, kur8iov1alpha1.ModeEnforce)
		for i, ready := range []corev1.ConditionStatus{corev1.ConditionTrue, corev1.ConditionTrue, corev1.ConditionFalse} {
			n := &corev1.Node{
				Name:   []string{cpNode, cpPeer, "cp-3"}[i],
				Labels: map[string]string{"node-role.kubernetes.io/control-plane": "true"}}
			create(ctx, n)
			n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: ready}}
			Expect(k8sClient.Status().Update(ctx, n)).To(Succeed())
		}
		rb := readyRunbook(ctx, "rem-quorum", "rem-quorum-check", nil)
		inc := validIncident("rem-quorum-inc")
		inc.Spec.CheckRef = "rem-quorum-check"
		inc.Spec.Target.Name, inc.Spec.NodeName = cpNode, cpNode
		create(ctx, inc)
		observe(ctx, inc, true, testT0)
		rem := newRemediation("rem-quorum", inc, rb, nil)

		res := reconcileRem(rem)
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationPending))
		Expect(progress(rem).Reason).To(Equal(string(safety.ReasonQuorum)))
		Expect(res.RequeueAfter).To(Equal(time.Minute))

		By("restarting a pod needs quorum only if it is a control-plane component")
		for _, p := range []struct{ name, tier string }{{"rem-quorum-dns", ""}, {"rem-quorum-apiserver", "control-plane"}} {
			pod := &corev1.Pod{
				Name: p.name, Namespace: metav1.NamespaceSystem, Labels: map[string]string{appLabel: p.name},
				OwnerReferences: rsOwner(p.name, "00000000-0000-0000-0000-000000000002"),
				Spec:            corev1.PodSpec{NodeName: cpNode, Containers: []corev1.Container{{Name: "c", Image: pauseImage}}},
			}
			if p.tier != "" {
				pod.Labels["tier"] = p.tier
			}
			create(ctx, pod)
			prb := readyRunbook(ctx, p.name, "rem-quorum-check", func(rb *kur8iov1alpha1.KuratioRunbook) {
				rb.Spec.Steps[0] = kur8iov1alpha1.Step{Name: "restart", Action: kur8iov1alpha1.Action{
					Type: kur8iov1alpha1.ActionRestartPod,
					RestartPod: &kur8iov1alpha1.RestartPodAction{Namespace: metav1.NamespaceSystem,
						LabelSelector: metav1.LabelSelector{MatchLabels: map[string]string{appLabel: p.name}}},
				}}
			})
			// The pod must be older than the step, or it counts as a replacement.
			clk.SetTime(time.Now().Add(time.Minute).Truncate(time.Second))
			prem := newRemediation(p.name, inc, prb, nil)
			reconcileRem(prem)
			if p.tier == "" {
				Expect(prem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationRunning), "%+v", prem.Status.Conditions)
			} else {
				Expect(prem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationPending))
				Expect(progress(prem).Reason).To(Equal(string(safety.ReasonQuorum)))
			}
		}

		By("a Ready peer whose etcd member is faulty does not count")
		cp3 := &corev1.Node{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: "cp-3"}, cp3)).To(Succeed())
		cp3.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
		Expect(k8sClient.Status().Update(ctx, cp3)).To(Succeed())
		etcdInc := validIncident("rem-quorum-etcd")
		etcdInc.Spec.Domain, etcdInc.Spec.CheckRef = etcdDomain, "etcd-member-unhealthy"
		etcdInc.Spec.Target.Name, etcdInc.Spec.NodeName = cpPeer, cpPeer
		create(ctx, etcdInc)
		observe(ctx, etcdInc, true, clk.Now())
		rem2 := newRemediation("rem-quorum-2", inc, rb, nil)
		reconcileRem(rem2)
		Expect(rem2.Status.Phase).To(Equal(kur8iov1alpha1.RemediationPending))
		Expect(progress(rem2).Reason).To(Equal(string(safety.ReasonQuorum)))
		Expect(progress(rem2).Message).To(ContainSubstring("1 of 3 members are healthy"))

		By("once it is healthy again, quorum holds")
		observe(ctx, etcdInc, false, clk.Now())
		reconcileRem(rem2)
		Expect(progress(rem2).Reason).NotTo(Equal(string(safety.ReasonQuorum)), "%+v", rem2.Status.Conditions)
	})

	It("dry-runs a drain without changing anything, whatever the mode", func() {
		n := &corev1.Node{Name: "drain-node"}
		create(ctx, n)
		ns := &corev1.Namespace{Name: "rem-drain"}
		create(ctx, ns)
		pod := &corev1.Pod{
			Name: appLabel, Namespace: ns.Name,
			OwnerReferences: rsOwner(appLabel, "00000000-0000-0000-0000-000000000002"),
			Spec:            corev1.PodSpec{NodeName: n.Name, Containers: []corev1.Container{{Name: "c", Image: pauseImage}}},
		}
		create(ctx, pod)
		rb := readyRunbook(ctx, "rem-drain", "rem-drain-check", func(rb *kur8iov1alpha1.KuratioRunbook) {
			rb.Spec.Risk = kur8iov1alpha1.RiskHigh
			rb.Spec.Steps[0] = kur8iov1alpha1.Step{Name: "drain", Action: kur8iov1alpha1.Action{
				Type: kur8iov1alpha1.ActionDrain, Drain: &kur8iov1alpha1.DrainAction{}}}
		})
		inc := validIncident("rem-drain-inc")
		inc.Spec.CheckRef = "rem-drain-check"
		inc.Spec.Target.Name, inc.Spec.NodeName = n.Name, n.Name
		create(ctx, inc)
		rem := newRemediation("rem-drain", inc, rb, func(rem *kur8iov1alpha1.KuratioRemediation) { rem.Spec.DryRun = true })
		steps := metrics.Steps.WithLabelValues("Drain", "Succeeded", "true")
		before := testutil.ToFloat64(steps)

		reconcileRem(rem)
		Expect(testutil.ToFloat64(steps)).To(Equal(before + 1))
		Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationSucceeded))
		Expect(rem.Status.Steps[0].Message).To(Equal("dry run: would evict 1 pods from node drain-node"))
		Expect(progress(rem).Message).To(ContainSubstring("dry run complete"))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(n), n)).To(Succeed())
		Expect(n.Spec.Unschedulable).To(BeFalse())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pod), pod)).To(Succeed())
		Expect(pod.DeletionTimestamp).To(BeNil())

		Expect(breakers(rb)).To(BeEmpty())
	})

	Context("without the node agent", func() {
		It("skips a remediation that needs the agent, approved or not", func() {
			r.NoAgent = true
			withPolicy(ctx, kur8iov1alpha1.ModeSuggest)
			rb := readyRunbook(ctx, "rem-noagent", "rem-noagent-check", nil)
			inc := faultyIncident(ctx, "rem-noagent-inc", "rem-noagent-check", testT0)
			rem := newRemediation("rem-noagent", inc, rb, func(rem *kur8iov1alpha1.KuratioRemediation) {
				rem.Spec.Approval = kur8iov1alpha1.ApprovalApproved
			})
			reconcileRem(rem)
			Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationSkipped))
			Expect(progress(rem).Reason).To(Equal(string(safety.ReasonNoAgent)))
			Expect(rem.Status.Steps).To(BeEmpty())
		})

		It("fails a dry run, and a step that waits when the agent is turned off, at once", func() {
			p := withPolicy(ctx, kur8iov1alpha1.ModeEnforce)
			p.Spec.SoakPeriod = &metav1.Duration{}
			Expect(k8sClient.Update(ctx, p)).To(Succeed())
			rb := readyRunbook(ctx, "rem-noagent-run", "rem-noagent-run-check", nil)
			inc := faultyIncident(ctx, "rem-noagent-run-inc", "rem-noagent-run-check", testT0)
			rem := newRemediation("rem-noagent-run", inc, rb, nil)
			reconcileRem(rem)
			Expect(rem.Status.Phase).To(Equal(kur8iov1alpha1.RemediationRunning))
			Expect(rem.Status.Steps[0].Phase).To(Equal(kur8iov1alpha1.StepRunning))

			r.NoAgent = true
			dry := newRemediation("rem-noagent-dry", inc, rb, func(rem *kur8iov1alpha1.KuratioRemediation) { rem.Spec.DryRun = true })
			for _, x := range []*kur8iov1alpha1.KuratioRemediation{rem, dry} {
				reconcileRem(x)
				Expect(x.Status.Phase).To(Equal(kur8iov1alpha1.RemediationFailed))
				Expect(x.Status.Steps[0].Message).To(ContainSubstring("turned off"))
			}
		})
	})
})
