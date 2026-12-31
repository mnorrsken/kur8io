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
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/incident"
)

var _ = Describe("Admission checks", func() {
	It("make one incident per webhook that cannot be called, on its Service", func() {
		ctx := context.Background()
		clk := clocktesting.NewFakePassiveClock(testT0)
		none := admissionregistrationv1.SideEffectClassNone
		fail := admissionregistrationv1.Fail
		// The rules match a resource that does not exist, so envtest's API
		// server never calls it; the fake Admit says what it would do.
		vwc := &admissionregistrationv1.ValidatingWebhookConfiguration{
			Name: "policy",
			Webhooks: []admissionregistrationv1.ValidatingWebhook{{
				Name:                    "pods.policy.example.com",
				ClientConfig:            admissionregistrationv1.WebhookClientConfig{Service: &admissionregistrationv1.ServiceReference{Namespace: "policy-system", Name: "policy-webhook"}},
				SideEffects:             &none,
				FailurePolicy:           &fail,
				AdmissionReviewVersions: []string{"v1"},
				Rules: []admissionregistrationv1.RuleWithOperations{{
					Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create},
					APIGroups:  []string{"example.com"}, APIVersions: []string{"v1"}, Resources: []string{"nothings"},
				}},
			}},
		}
		Expect(k8sClient.Create(ctx, vwc)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, vwc)

		var answer func(obj client.Object) error
		var kinds []string
		r := &CheckReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient,
			RESTMapper: k8sClient.RESTMapper(), Engine: newEngine(), Clock: clk, Namespace: "kur8io-system",
			Admit: func(_ context.Context, obj client.Object) error {
				Expect(obj.GetNamespace()).To(Equal("kur8io-system"))
				Expect(obj.GetGenerateName()).To(Equal(admissionProbeName))
				kinds = append(kinds, map[bool]string{true: kindPod, false: "ConfigMap"}[isPod(obj)])
				return answer(obj)
			}}
		c := &kur8iov1alpha1.KuratioCheck{
			Name: "webhooks-failing",
			Spec: kur8iov1alpha1.CheckSpec{
				Domain: testDomain,
				Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceAdmission,
					Admission: &kur8iov1alpha1.AdmissionSource{Kinds: []kur8iov1alpha1.AdmissionKind{
						kur8iov1alpha1.AdmissionPod, kur8iov1alpha1.AdmissionConfigMap}}},
				Interval:  dur(time.Minute),
				FaultWhen: "!result.ok",
				Evidence: []kur8iov1alpha1.EvidenceRule{
					{Name: "webhook", Expression: "result.webhook"},
					{Name: "kind", Expression: "result.kind"},
					{Name: "configuration", Expression: "result.configurationKind + '/' + result.configuration"},
				},
			},
		}
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)
		run := func() error {
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(c)})
			clk.SetTime(clk.Now().Add(time.Minute))
			return err
		}
		result := func() kur8iov1alpha1.CheckResult {
			var got kur8iov1alpha1.KuratioCheck
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(c), &got)).To(Succeed())
			return got.Status.LastResult
		}

		By("a webhook that cannot be called blocks Pods")
		answer = func(obj client.Object) error {
			if isPod(obj) {
				return apierrors.NewInternalError(errors.New(`failed calling webhook "pods.policy.example.com": ` +
					`failed to call webhook: Post "https://policy-webhook.policy-system.svc:443/validate?timeout=10s": ` +
					`no endpoints available for service "policy-webhook"`))
			}
			return nil
		}
		Expect(run()).To(Succeed())
		Expect(result()).To(Equal(kur8iov1alpha1.CheckFault))
		var list kur8iov1alpha1.KuratioIncidentList
		Eventually(func() int {
			Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: c.Name})).To(Succeed())
			return len(list.Items)
		}).Should(Equal(1))
		inc := list.Items[0]
		DeferCleanup(k8sClient.Delete, ctx, &inc)
		Expect(inc.Spec.Target).To(Equal(kur8iov1alpha1.Target{Kind: "Service", Namespace: "policy-system", Name: "policy-webhook"}))
		Expect(inc.Status.Evidence).To(ConsistOf(
			kur8iov1alpha1.EvidenceEntry{Name: "webhook", Value: "pods.policy.example.com"},
			kur8iov1alpha1.EvidenceEntry{Name: "kind", Value: "Pod"},
			kur8iov1alpha1.EvidenceEntry{Name: "configuration", Value: "ValidatingWebhookConfiguration/policy"},
		))

		By("a webhook that denies works: the fault clears")
		answer = func(client.Object) error {
			return apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "x", errors.New(`admission webhook "pods.policy.example.com" denied the request`))
		}
		Expect(run()).To(Succeed())
		Expect(result()).To(Equal(kur8iov1alpha1.CheckPass))
		Eventually(func() bool {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(&inc), &inc)).To(Succeed())
			return inc.Status.FaultPresent
		}).Should(BeFalse())

		By("an API server that does not answer is an error, not a pass")
		answer = func(client.Object) error { return errors.New("connection refused") }
		Expect(run()).To(MatchError(ContainSubstring("creating a Pod with dry run")))
		Expect(kinds).NotTo(BeEmpty())

		By("without its namespace the controller cannot run it")
		r.Namespace = ""
		Expect(run()).To(MatchError(ContainSubstring("own namespace")))
	})
})

func isPod(obj client.Object) bool {
	_, ok := obj.(*corev1.Pod)
	return ok
}
