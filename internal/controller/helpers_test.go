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
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

var testT0 = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

// create creates obj and deletes it when the spec ends.
const (
	pauseImage = "registry.k8s.io/pause:3.10"
	replicaSet = "ReplicaSet"
)

// rsOwner makes a ReplicaSet the controller of a pod.
func rsOwner(name string, uid types.UID) []metav1.OwnerReference {
	return []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: replicaSet, Name: name, UID: uid, Controller: new(true)}}
}

func create(ctx context.Context, obj client.Object) {
	GinkgoHelper()
	Expect(k8sClient.Create(ctx, obj)).To(Succeed())
	DeferCleanup(func(ctx context.Context) {
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, obj))).To(Succeed())
	})
}

// readyRunbook creates a runbook for check and runs the Runbook reconciler,
// so it is Ready.
func readyRunbook(ctx context.Context, name, check string, mut func(*kur8iov1alpha1.KuratioRunbook)) *kur8iov1alpha1.KuratioRunbook {
	GinkgoHelper()
	rb := validRunbook(name)
	rb.Spec.Diagnosis.Checks = []string{check}
	if mut != nil {
		mut(rb)
	}
	create(ctx, rb)
	r := &RunbookReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Engine: newEngine()}
	_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rb)})
	Expect(err).NotTo(HaveOccurred())
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(rb), rb)).To(Succeed())
	Expect(isReady(rb.Status.Conditions, rb.Generation)).To(BeTrue())
	return rb
}

// faultyIncident creates an incident for check as the check would leave it
// after seeing the fault: Detected, fault present.
func faultyIncident(ctx context.Context, name, check string, at time.Time) *kur8iov1alpha1.KuratioIncident {
	GinkgoHelper()
	return faultyIncidentIn(ctx, testDomain, name, check, at)
}

// faultyIncidentIn is faultyIncident in another domain.
func faultyIncidentIn(ctx context.Context, domain kur8iov1alpha1.Domain, name, check string,
	at time.Time) *kur8iov1alpha1.KuratioIncident {
	GinkgoHelper()
	inc := validIncident(name)
	inc.Spec.CheckRef = check
	inc.Spec.Domain = domain
	create(ctx, inc)
	t := metav1.NewTime(at)
	inc.Status = kur8iov1alpha1.IncidentStatus{
		Phase:           kur8iov1alpha1.IncidentDetected,
		FaultPresent:    true,
		FirstSeenTime:   &t,
		FaultSince:      &t,
		LastSeenTime:    &t,
		LastCheckedTime: &t,
		Evidence:        []kur8iov1alpha1.EvidenceEntry{{Name: keyError, Value: "connection refused"}},
		History:         []kur8iov1alpha1.HistoryEntry{{Time: t, Phase: kur8iov1alpha1.IncidentDetected}},
	}
	Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())
	return inc
}

// observe records a check observation on an incident, as the check does.
func observe(ctx context.Context, inc *kur8iov1alpha1.KuratioIncident, fault bool, at time.Time) {
	GinkgoHelper()
	Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(inc), inc)).To(Succeed())
	t := metav1.NewTime(at)
	inc.Status.FaultPresent = fault
	inc.Status.LastCheckedTime = &t
	if fault {
		inc.Status.LastSeenTime = &t
		if inc.Status.FaultSince == nil {
			inc.Status.FaultSince = &t
		}
	} else {
		inc.Status.FaultSince = nil
	}
	Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())
}

// withPolicy creates the cluster Policy with a default mode.
func withPolicy(ctx context.Context, mode kur8iov1alpha1.Mode) *kur8iov1alpha1.KuratioPolicy {
	GinkgoHelper()
	p := validPolicy()
	p.Spec.DefaultMode = mode
	create(ctx, p)
	return p
}
