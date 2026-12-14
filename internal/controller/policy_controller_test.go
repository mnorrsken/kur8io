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
