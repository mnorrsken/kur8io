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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

var _ = Describe("Runbook Controller", func() {
	ctx := context.Background()

	reconcileRunbook := func(rb *kur8iov1alpha1.KuratioRunbook) *metav1.Condition {
		r := &RunbookReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Engine: newEngine()}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rb)})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(rb), rb)).To(Succeed())
		return ready(rb.Status.Conditions)
	}

	It("marks a valid runbook Ready", func() {
		rb := validRunbook("rb-valid")
		rb.Spec.Diagnosis.When = "evidence['error'].contains('refused')"
		rb.Spec.Steps[0].Preconditions = []kur8iov1alpha1.CELExpression{"target.kind == 'Node'"}
		Expect(k8sClient.Create(ctx, rb)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, rb)

		cond := reconcileRunbook(rb)
		Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		Expect(rb.Status.ObservedGeneration).To(Equal(rb.Generation))
	})

	It("reports expressions that do not compile", func() {
		rb := validRunbook("rb-invalid")
		rb.Spec.Diagnosis.When = "result.ok"
		rb.Spec.Steps[0].Preconditions = []kur8iov1alpha1.CELExpression{"target.kind =="}
		Expect(k8sClient.Create(ctx, rb)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, rb)

		cond := reconcileRunbook(rb)
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Message).To(ContainSubstring("diagnosis.when"))
		Expect(cond.Message).To(ContainSubstring("step restart-kubelet precondition 0"))
	})
})
