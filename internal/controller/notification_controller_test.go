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
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/bundle"
	"github.com/mnorrsken/kur8io/internal/notify"
	"github.com/mnorrsken/kur8io/internal/safety"
)

// sink records what a webhook or Alertmanager received.
type sink struct {
	mu     sync.Mutex
	bodies []string
	fail   bool
}

func (s *sink) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	s.bodies = append(s.bodies, r.URL.Path+" "+string(b))
}

func (s *sink) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bodies...)
}

func (s *sink) setFail(f bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = f
}

const (
	secretNS   = "default"
	hookSecret = "kur8io-webhook"
	hookKey    = "url"
	// bundleRunbook is the runbook the bundle spec expects to find.
	bundleRunbook = "kubelet-runbook"
)

var _ = Describe("Notification Controller", func() {
	var (
		ctx      context.Context
		clk      *clocktesting.FakePassiveClock
		r        *NotificationReconciler
		hook, am *sink
		hookSrv  *httptest.Server
		amSrv    *httptest.Server
	)

	BeforeEach(func() {
		ctx = context.Background()
		clk = clocktesting.NewFakePassiveClock(testT0)
		hook, am = &sink{}, &sink{}
		hookSrv, amSrv = httptest.NewServer(hook), httptest.NewServer(am)
		DeferCleanup(hookSrv.Close)
		DeferCleanup(amSrv.Close)
		r = &NotificationReconciler{Client: k8sClient, APIReader: k8sClient, Clock: clk, Namespace: secretNS,
			Sender: &notify.Sender{Client: http.DefaultClient}, Collector: &bundle.Collector{Reader: k8sClient}}
	})

	reconcileOnce := func(inc *kur8iov1alpha1.KuratioIncident) time.Duration {
		GinkgoHelper()
		res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(inc)})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(inc), inc)).To(Succeed())
		return res.RequeueAfter
	}
	// undiagnosedIncident is an incident that became Undiagnosed at "at".
	undiagnosedIncident := func(name string, at time.Time) *kur8iov1alpha1.KuratioIncident {
		GinkgoHelper()
		inc := faultyIncident(ctx, name, "kubelet-healthz", at.Add(-time.Minute))
		inc.Status.Phase = kur8iov1alpha1.IncidentUndiagnosed
		inc.Status.UndiagnosedReason = kur8iov1alpha1.UndiagnosedNoMatch
		inc.Status.History = append(inc.Status.History, kur8iov1alpha1.HistoryEntry{
			Time: metav1.NewTime(at), Phase: kur8iov1alpha1.IncidentUndiagnosed, Message: "no runbook matches"})
		Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())
		return inc
	}
	setPhase := func(inc *kur8iov1alpha1.KuratioIncident, phase kur8iov1alpha1.IncidentPhase, at time.Time) {
		GinkgoHelper()
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(inc), inc)).To(Succeed())
		inc.Status.Phase = phase
		inc.Status.History = append(inc.Status.History, kur8iov1alpha1.HistoryEntry{Time: metav1.NewTime(at), Phase: phase})
		Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())
	}
	withChannels := func() {
		GinkgoHelper()
		create(ctx, &corev1.Secret{Name: hookSecret, Namespace: secretNS,
			StringData: map[string]string{hookKey: hookSrv.URL + "/hook"}})
		p := validPolicy()
		p.Spec.Notification = kur8iov1alpha1.Notification{
			WebhookURL:      &kur8iov1alpha1.SecretKeyRef{Name: hookSecret, Key: hookKey},
			AlertmanagerURL: amSrv.URL,
		}
		create(ctx, p)
	}

	It("collects a redacted bundle once per episode", func() {
		node := &corev1.Node{Name: testNode, Labels: map[string]string{"role": "worker"}}
		create(ctx, node)
		node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionFalse,
			Reason: "KubeletNotReady", Message: "PLEG is not healthy"}}
		node.Status.Images = []corev1.ContainerImage{{Names: []string{"registry.example/big:1"}}}
		Expect(k8sClient.Status().Update(ctx, node)).To(Succeed())
		create(ctx, &corev1.Event{
			Name: "worker-1.nodenotready", Namespace: "default",
			InvolvedObject: corev1.ObjectReference{Kind: nodeKind, Name: testNode},
			Type:           corev1.EventTypeWarning, Reason: "NodeNotReady", Count: 3,
			Message:       "node is not ready; token=abc123secret",
			LastTimestamp: metav1.NewTime(testT0.Add(-time.Minute)),
			Source:        corev1.EventSource{Component: "node-controller"},
		})
		readyRunbook(ctx, bundleRunbook, "kubelet-healthz", nil)
		readyRunbook(ctx, "other-check", "dns", nil)

		inc := undiagnosedIncident("bundle", testT0)
		Expect(reconcileOnce(inc)).To(BeZero(), "no channel, nothing to resend")
		b := inc.Status.Bundle
		Expect(b).NotTo(BeNil())
		Expect(b.Errors).To(BeEmpty())
		Expect(b.Target).To(ContainSubstring("PLEG is not healthy"))
		Expect(b.Target).To(ContainSubstring(`"role":"worker"`))
		Expect(b.Target).NotTo(ContainSubstring("registry.example"), "node images are dropped")
		Expect(b.Events).To(HaveLen(1))
		Expect(b.Events[0].Reason).To(Equal("NodeNotReady"))
		Expect(b.Events[0].Source).To(Equal("node-controller"))
		Expect(b.Events[0].Message).NotTo(ContainSubstring("abc123secret"))
		Expect(b.Runbooks).To(Equal([]string{bundleRunbook}))
		Expect(inc.Status.Notification.Since.Time).To(BeTemporally("==", testT0))

		By("not collecting again in the same episode")
		collected := b.CollectedTime
		clk.SetTime(testT0.Add(time.Hour))
		reconcileOnce(inc)
		Expect(inc.Status.Bundle.CollectedTime).To(Equal(collected))

		By("collecting again in the next episode, and keeping the bundle after it ends")
		setPhase(inc, kur8iov1alpha1.IncidentResolved, testT0.Add(2*time.Hour))
		reconcileOnce(inc)
		Expect(inc.Status.Notification).To(BeNil())
		Expect(inc.Status.Bundle.CollectedTime).To(Equal(collected))
		setPhase(inc, kur8iov1alpha1.IncidentUndiagnosed, testT0.Add(3*time.Hour))
		clk.SetTime(testT0.Add(3 * time.Hour))
		reconcileOnce(inc)
		Expect(inc.Status.Bundle.CollectedTime.Time).To(BeTemporally("==", testT0.Add(3*time.Hour)))
	})

	It("records what it could not collect", func() {
		inc := undiagnosedIncident("no-target", testT0)
		reconcileOnce(inc)
		Expect(inc.Status.Bundle.Errors).To(ContainElement(ContainSubstring("not found")))
	})

	It("notifies the webhook once and refreshes the alert every minute, then resolves both", func() {
		withChannels()
		inc := undiagnosedIncident("notify", testT0)

		Expect(reconcileOnce(inc)).To(Equal(AlertResend))
		Expect(hook.got()).To(HaveLen(1))
		Expect(am.got()).To(HaveLen(1))
		var p notify.Payload
		Expect(json.Unmarshal([]byte(strings.TrimPrefix(hook.got()[0], "/hook ")), &p)).To(Succeed())
		Expect(p.Status).To(Equal(notify.StatusUndiagnosed))
		Expect(p.Incident).To(Equal("notify"))
		Expect(p.Bundle).NotTo(BeNil())
		Expect(am.got()[0]).To(HavePrefix("/api/v2/alerts "))
		ns := inc.Status.Notification
		Expect(ns.WebhookSentTime).NotTo(BeNil())
		Expect(ns.AlertSentTime).NotTo(BeNil())
		Expect(ns.LastError).To(BeEmpty())

		By("sending nothing before the resend interval")
		clk.SetTime(testT0.Add(30 * time.Second))
		Expect(reconcileOnce(inc)).To(Equal(30 * time.Second))
		Expect(hook.got()).To(HaveLen(1))
		Expect(am.got()).To(HaveLen(1))

		By("refreshing the alert only")
		clk.SetTime(testT0.Add(AlertResend))
		reconcileOnce(inc)
		Expect(hook.got()).To(HaveLen(1))
		Expect(am.got()).To(HaveLen(2))

		By("announcing the end")
		end := testT0.Add(10 * time.Minute)
		setPhase(inc, kur8iov1alpha1.IncidentResolved, end)
		clk.SetTime(end)
		Expect(reconcileOnce(inc)).To(BeZero())
		Expect(inc.Status.Notification).To(BeNil())
		Expect(hook.got()).To(HaveLen(2))
		Expect(hook.got()[1]).To(ContainSubstring(`"status":"resolved"`))
		Expect(am.got()).To(HaveLen(3))
		Expect(am.got()[2]).To(ContainSubstring(`"endsAt":"` + end.Format(time.RFC3339)))
	})

	It("notifies when the gate has held a remediation for 30 minutes, then when the hold ends", func() {
		withChannels()
		inc := faultyIncident(ctx, "notify-held", "kubelet-healthz", testT0)
		rem := &kur8iov1alpha1.KuratioRemediation{
			Name: "notify-held-rem",
			Spec: kur8iov1alpha1.RemediationSpec{IncidentRef: inc.Name, RunbookRef: "rb", RunbookGeneration: 1,
				Risk: kur8iov1alpha1.RiskLow, Target: inc.Spec.Target, NodeName: inc.Spec.NodeName},
		}
		create(ctx, rem)
		rem.Status.Phase = kur8iov1alpha1.RemediationPending
		meta.SetStatusCondition(&rem.Status.Conditions, metav1.Condition{Type: kur8iov1alpha1.ConditionProgressing,
			Status: metav1.ConditionFalse, Reason: string(safety.ReasonQuorum), Message: "without it 0 of 1 members are healthy"})
		Expect(k8sClient.Status().Update(ctx, rem)).To(Succeed())
		inc.Status.RemediationRef = rem.Name
		Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())
		created := rem.CreationTimestamp.Time

		By("waiting until the remediation has been held for 30 minutes")
		clk.SetTime(created.Add(10 * time.Minute))
		Expect(reconcileOnce(inc)).To(Equal(20 * time.Minute))
		Expect(inc.Status.Notification).To(BeNil())
		Expect(hook.got()).To(BeEmpty())

		By("notifying both channels")
		clk.SetTime(created.Add(31 * time.Minute))
		Expect(reconcileOnce(inc)).To(Equal(AlertResend))
		Expect(inc.Status.Notification.Remediation).To(Equal(rem.Name))
		Expect(hook.got()).To(HaveLen(1))
		var p notify.Payload
		Expect(json.Unmarshal([]byte(strings.TrimPrefix(hook.got()[0], "/hook ")), &p)).To(Succeed())
		Expect(p.Status).To(Equal(notify.StatusHeld))
		Expect(p.Remediation).To(Equal(rem.Name))
		Expect(p.Reason).To(Equal(string(safety.ReasonQuorum)))
		Expect(p.Message).To(ContainSubstring("0 of 1 members"))
		Expect(am.got()).To(HaveLen(1))
		Expect(am.got()[0]).To(ContainSubstring(notify.AlertNameHeld))

		By("announcing the end when the remediation runs")
		rem.Status.Phase = kur8iov1alpha1.RemediationRunning
		Expect(k8sClient.Status().Update(ctx, rem)).To(Succeed())
		end := created.Add(40 * time.Minute)
		clk.SetTime(end)
		Expect(reconcileOnce(inc)).To(BeZero())
		Expect(inc.Status.Notification).To(BeNil())
		Expect(hook.got()).To(HaveLen(2))
		Expect(hook.got()[1]).To(ContainSubstring(`"status":"resolved"`))
		Expect(am.got()).To(HaveLen(2))
		Expect(am.got()[1]).To(ContainSubstring(notify.AlertNameHeld))
		Expect(am.got()[1]).To(ContainSubstring(`"endsAt":"` + end.UTC().Format(time.RFC3339)))
	})

	It("says what is wrong and what the held runbook does", func() {
		withChannels()
		check, rb := validCheck("described"), validRunbook("restart-described")
		check.Spec.Description, rb.Spec.Description = "The kubelet does not answer.", "Restarts the kubelet."
		create(ctx, check)
		create(ctx, rb)
		inc := faultyIncident(ctx, "notify-described", check.Name, testT0)
		rem := &kur8iov1alpha1.KuratioRemediation{
			Name: "notify-described-rem",
			Spec: kur8iov1alpha1.RemediationSpec{IncidentRef: inc.Name, RunbookRef: rb.Name, RunbookGeneration: 1,
				Risk: kur8iov1alpha1.RiskLow, Target: inc.Spec.Target, NodeName: inc.Spec.NodeName},
		}
		create(ctx, rem)
		inc.Status.RemediationRef = rem.Name
		Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())
		clk.SetTime(rem.CreationTimestamp.Add(31 * time.Minute))
		reconcileOnce(inc)
		Expect(hook.got()).To(HaveLen(1))
		Expect(hook.got()[0]).To(And(ContainSubstring(`"checkDescription":"The kubelet does not answer."`),
			ContainSubstring(`"runbookDescription":"Restarts the kubelet."`)))

		By("a check that is gone does not stop the notice")
		Expect(k8sClient.Delete(ctx, check)).To(Succeed())
		rem.Status.Phase = kur8iov1alpha1.RemediationRunning
		Expect(k8sClient.Status().Update(ctx, rem)).To(Succeed())
		reconcileOnce(inc)
		Expect(hook.got()).To(HaveLen(2))
		Expect(hook.got()[1]).NotTo(ContainSubstring("checkDescription"))
	})

	It("sends one notice for a held remediation that several incidents wait for", func() {
		withChannels()
		a := faultyIncident(ctx, "notify-shared-a", "kubelet-healthz", testT0)
		b := faultyIncident(ctx, "notify-shared-b", "etcd-health", testT0)
		rem := &kur8iov1alpha1.KuratioRemediation{
			Name: "notify-shared-rem",
			Spec: kur8iov1alpha1.RemediationSpec{IncidentRef: a.Name, RunbookRef: "rb", RunbookGeneration: 1,
				Risk: kur8iov1alpha1.RiskHigh, Target: a.Spec.Target, NodeName: a.Spec.NodeName},
		}
		create(ctx, rem)
		rem.Status.Phase = kur8iov1alpha1.RemediationAwaitingApproval
		rem.Status.Incidents = []string{a.Name, b.Name}
		Expect(k8sClient.Status().Update(ctx, rem)).To(Succeed())
		for inc, s := range map[*kur8iov1alpha1.KuratioIncident]kur8iov1alpha1.Severity{
			a: kur8iov1alpha1.SeverityWarning, b: kur8iov1alpha1.SeverityCritical} {
			inc.Status.RemediationRef, inc.Status.Severity = rem.Name, s
			Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())
		}
		clk.SetTime(rem.CreationTimestamp.Add(31 * time.Minute))
		reconcileOnce(b)
		Expect(b.Status.Notification).To(BeNil())
		Expect(hook.got()).To(BeEmpty())
		reconcileOnce(a)
		Expect(hook.got()).To(HaveLen(1))
		Expect(hook.got()[0]).To(And(ContainSubstring(`"incidents":["`+a.Name+`","`+b.Name+`"]`),
			ContainSubstring(`"severity":"critical"`)))
		Expect(am.got()[0]).To(And(ContainSubstring(notify.AlertNameHeld+"Critical"), ContainSubstring(b.Name)))

		By("the end has the same labels, also when the second fault is gone")
		b.Status.Severity = kur8iov1alpha1.SeverityInfo
		Expect(k8sClient.Status().Update(ctx, b)).To(Succeed())
		rem.Status.Phase = kur8iov1alpha1.RemediationRunning
		Expect(k8sClient.Status().Update(ctx, rem)).To(Succeed())
		reconcileOnce(a)
		Expect(am.got()).To(HaveLen(2))
		Expect(am.got()[1]).To(ContainSubstring(notify.AlertNameHeld + "Critical"))
	})

	It("sends the same group in all notices of an incident", func() {
		withChannels()
		inc := undiagnosedIncident("notify-group", testT0)
		inc.Status.FaultSince = &metav1.Time{Time: testT0}
		Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())

		By("giving the group a few seconds")
		clk.SetTime(testT0.Add(time.Second))
		Expect(reconcileOnce(inc)).To(Equal(GroupWait - time.Second))
		Expect(hook.got()).To(BeEmpty())
		Expect(inc.Status.Bundle).NotTo(BeNil(), "only the sending waits")

		ref := func(name string, at time.Time) *kur8iov1alpha1.IncidentGroupRef {
			return &kur8iov1alpha1.IncidentGroupRef{Name: name, FaultSince: metav1.NewTime(at), StartTime: metav1.NewTime(at)}
		}
		inc.Status.Group = ref("group-1", testT0)
		Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())
		reconcileOnce(inc)
		Expect(hook.got()).To(HaveLen(1))
		Expect(hook.got()[0]).To(ContainSubstring(`"group":"group-1"`))
		Expect(am.got()[0]).To(ContainSubstring(`"group":"group-1"`))

		By("keeping it when the incident moves to another group")
		inc.Status.Group = ref("group-2", testT0.Add(time.Minute))
		Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())
		setPhase(inc, kur8iov1alpha1.IncidentResolved, testT0.Add(2*time.Minute))
		clk.SetTime(testT0.Add(2 * time.Minute))
		reconcileOnce(inc)
		Expect(am.got()).To(HaveLen(2))
		Expect(am.got()[1]).To(ContainSubstring(`"group":"group-1"`))
	})

	It("sends the first notice without a group when none comes", func() {
		withChannels()
		inc := undiagnosedIncident("notify-no-group", testT0)
		// The group of an older fault says nothing about this one.
		inc.Status.FaultSince = &metav1.Time{Time: testT0}
		old := metav1.NewTime(testT0.Add(-time.Hour))
		inc.Status.Group = &kur8iov1alpha1.IncidentGroupRef{Name: "group-before", FaultSince: old, StartTime: old}
		Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())
		clk.SetTime(testT0.Add(GroupWait))
		reconcileOnce(inc)
		Expect(hook.got()).To(HaveLen(1))
		Expect(hook.got()[0]).NotTo(ContainSubstring(`"group"`))
		Expect(am.got()).To(HaveLen(1))
	})

	It("retries a failed delivery and records the error", func() {
		withChannels()
		hook.setFail(true)
		inc := undiagnosedIncident("retry", testT0)

		Expect(reconcileOnce(inc)).To(Equal(NotifyRetry))
		Expect(inc.Status.Notification.WebhookSentTime).To(BeNil())
		Expect(inc.Status.Notification.LastError).To(ContainSubstring("status 500"))
		Expect(inc.Status.Notification.LastError).NotTo(ContainSubstring("/hook"), "the URL path is not shown")

		hook.setFail(false)
		clk.SetTime(testT0.Add(NotifyRetry))
		reconcileOnce(inc)
		Expect(inc.Status.Notification.WebhookSentTime).NotTo(BeNil())
		Expect(inc.Status.Notification.LastError).To(BeEmpty())
		Expect(hook.got()).To(HaveLen(1))
	})

	It("reports a missing webhook Secret", func() {
		p := validPolicy()
		p.Spec.Notification.WebhookURL = &kur8iov1alpha1.SecretKeyRef{Name: "missing", Key: hookKey}
		create(ctx, p)
		inc := undiagnosedIncident("no-secret", testT0)
		Expect(reconcileOnce(inc)).To(Equal(NotifyRetry))
		Expect(inc.Status.Notification.LastError).To(ContainSubstring("secret default/missing"))
	})

	It("gives up on the resolved notice after an hour", func() {
		withChannels()
		inc := undiagnosedIncident("give-up", testT0)
		reconcileOnce(inc)
		hook.setFail(true)
		am.setFail(true)
		end := testT0.Add(time.Minute)
		setPhase(inc, kur8iov1alpha1.IncidentResolved, end)
		clk.SetTime(end)
		Expect(reconcileOnce(inc)).To(Equal(NotifyRetry))
		Expect(inc.Status.Notification).NotTo(BeNil())

		clk.SetTime(end.Add(ResolveGiveUp + time.Second))
		reconcileOnce(inc)
		Expect(inc.Status.Notification).To(BeNil())
	})

	It("leaves other incidents alone", func() {
		withChannels()
		inc := faultyIncident(ctx, "detected", "kubelet-healthz", testT0)
		Expect(reconcileOnce(inc)).To(BeZero())
		Expect(inc.Status.Bundle).To(BeNil())
		Expect(inc.Status.Notification).To(BeNil())
		Expect(hook.got()).To(BeEmpty())
	})
})
