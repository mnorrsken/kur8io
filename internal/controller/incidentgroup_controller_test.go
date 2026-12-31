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
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/incidentgroup"
)

var _ = Describe("IncidentGroup Controller", func() {
	var (
		ctx context.Context
		clk *clocktesting.FakePassiveClock
		r   *IncidentGroupReconciler
	)

	BeforeEach(func() {
		ctx = context.Background()
		clk = clocktesting.NewFakePassiveClock(testT0)
		r = &IncidentGroupReconciler{Client: k8sClient, APIReader: k8sClient, Clock: clk}
		// A pass looks at all incidents, also those other specs left behind.
		Expect(k8sClient.DeleteAllOf(ctx, &kur8iov1alpha1.KuratioIncident{})).To(Succeed())
		DeferCleanup(func(ctx context.Context) {
			Expect(k8sClient.DeleteAllOf(ctx, &kur8iov1alpha1.KuratioIncidentGroup{})).To(Succeed())
		})
	})

	pass := func() time.Duration {
		GinkgoHelper()
		// A new one each time, as after a restart: it must keep nothing.
		r = &IncidentGroupReconciler{Client: r.Client, APIReader: r.APIReader, Clock: clk}
		res, err := r.Reconcile(ctx, reconcile.Request{})
		Expect(err).NotTo(HaveOccurred())
		return res.RequeueAfter
	}
	groups := func() []kur8iov1alpha1.KuratioIncidentGroup {
		GinkgoHelper()
		var list kur8iov1alpha1.KuratioIncidentGroupList
		Expect(k8sClient.List(ctx, &list)).To(Succeed())
		return list.Items
	}
	groupOfIncident := func(inc *kur8iov1alpha1.KuratioIncident) string {
		GinkgoHelper()
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(inc), inc)).To(Succeed())
		Expect(inc.Status.Group).NotTo(BeNil())
		return inc.Status.Group.Name
	}

	It("groups faults that began together and records how they ended", func() {
		a := faultyIncident(ctx, "group-a", "check-a", testT0)
		b := faultyIncident(ctx, "group-b", "check-b", testT0)
		later := faultyIncident(ctx, "group-later", "check-a", testT0.Add(time.Hour))
		pass()
		name := groupOfIncident(a)
		Expect(groupOfIncident(b)).To(Equal(name))
		Expect(groupOfIncident(later)).NotTo(Equal(name))
		Expect(a.Status.Phase).To(Equal(kur8iov1alpha1.IncidentDetected), "only the group is written")
		Expect(a.Status.Evidence).To(HaveLen(1))

		By("making an object only for the group with two incidents")
		got := groups()
		Expect(got).To(HaveLen(1))
		Expect(got[0].Name).To(Equal(name))
		st := got[0].Status
		Expect(st.IncidentCount).To(BeEquivalentTo(2))
		Expect(st.EndTime).To(BeNil())
		Expect(st.Incidents[0].Name).To(Equal("group-a"))
		Expect(st.Incidents[0].Target).To(Equal(a.Spec.Target))

		By("writing nothing when nothing changed")
		version := got[0].ResourceVersion
		pass()
		Expect(groups()[0].ResourceVersion).To(Equal(version))

		By("ending the group with its last fault")
		observe(ctx, a, false, testT0.Add(2*time.Minute))
		pass()
		Expect(groups()[0].Status.EndTime).To(BeNil())
		observe(ctx, b, false, testT0.Add(3*time.Minute))
		clk.SetTime(testT0.Add(3 * time.Minute))
		Expect(pass()).To(Equal(DefaultIncidentRetention))
		Expect(groups()[0].Status.EndTime.Time).To(BeTemporally("==", testT0.Add(3*time.Minute)))

		By("keeping the record when an incident sees its fault again days later")
		observe(ctx, a, true, testT0.Add(72*time.Hour))
		clk.SetTime(testT0.Add(72 * time.Hour))
		pass()
		Expect(groupOfIncident(a)).NotTo(Equal(name))
		Expect(groups()).To(HaveLen(1))
		Expect(groups()[0].Status.Incidents).To(HaveLen(2))
		Expect(groups()[0].Status.EndTime.Time).To(BeTemporally("==", testT0.Add(3*time.Minute)))

		By("deleting it after the retention, and not making it again")
		clk.SetTime(testT0.Add(3*time.Minute + DefaultIncidentRetention))
		pass()
		Expect(groups()).To(BeEmpty())
		pass()
		Expect(groups()).To(BeEmpty())
	})

	It("keeps groups for as long as the Policy says", func() {
		p := validPolicy()
		p.Spec.IncidentRetention = &metav1.Duration{}
		create(ctx, p)
		a := faultyIncident(ctx, "group-keep-a", "check-a", testT0)
		b := faultyIncident(ctx, "group-keep-b", "check-b", testT0)
		pass()
		observe(ctx, a, false, testT0.Add(time.Minute))
		observe(ctx, b, false, testT0.Add(time.Minute))
		clk.SetTime(testT0.Add(1000 * 24 * time.Hour))
		Expect(pass()).To(BeZero())
		Expect(groups()).To(HaveLen(1))
	})

	It("holds more incidents than a group lists", func() {
		for i := range incidentgroup.MaxListed + 1 {
			faultyIncident(ctx, fmt.Sprintf("group-many-%d", i), "check-a", testT0)
		}
		pass()
		Expect(groups()).To(HaveLen(1))
		Expect(groups()[0].Status.Incidents).To(HaveLen(incidentgroup.MaxListed))
		Expect(groups()[0].Status.IncidentCount).To(BeEquivalentTo(incidentgroup.MaxListed + 1))
	})

	It("leaves the fault of a new check alone", func() {
		chk := validCheck("group-new-check")
		create(ctx, chk)
		at := chk.CreationTimestamp.Add(time.Minute)
		a := faultyIncident(ctx, "group-new-a", chk.Name, at)
		b := faultyIncident(ctx, "group-new-b", "check-b", at.Add(time.Second))
		pass()
		Expect(groupOfIncident(a)).NotTo(Equal(groupOfIncident(b)))
		Expect(groups()).To(BeEmpty())
	})

	It("tries again when an incident cannot be written", func() {
		a := faultyIncident(ctx, "group-retry-a", "check-a", testT0)
		b := faultyIncident(ctx, "group-retry-b", "check-b", testT0)
		cl, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		fail := true
		r.Client = interceptor.NewClient(cl, interceptor.Funcs{SubResourcePatch: func(ctx context.Context, c client.Client,
			sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if fail && obj.GetName() == a.Name {
				return fmt.Errorf("no answer")
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		}})
		_, err = r.Reconcile(ctx, reconcile.Request{})
		Expect(err).To(MatchError(ContainSubstring("no answer")))
		Expect(groups()).To(BeEmpty())
		fail = false
		pass()
		Expect(groupOfIncident(a)).To(Equal(groupOfIncident(b)))
		Expect(groups()).To(HaveLen(1))
	})

	It("waits quietly when the CRD is missing", func() {
		cl, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		r.APIReader = interceptor.NewClient(cl, interceptor.Funcs{List: func(context.Context, client.WithWatch,
			client.ObjectList, ...client.ListOption) error {
			return &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: "kur8io.nlforge.se", Kind: "IncidentGroup"}}
		}})
		Expect(pass()).To(Equal(groupsMissingRetry))
	})

	It("ignores the updates that every run of a check makes", func() {
		was := faultyIncident(ctx, "group-events", "check-a", testT0)
		is := was.DeepCopy()
		seen := metav1.NewTime(testT0.Add(time.Minute))
		is.Status.LastSeenTime, is.Status.LastCheckedTime = &seen, &seen
		Expect(groupMayChange(event.UpdateEvent{ObjectOld: was, ObjectNew: is})).To(BeFalse())
		is.Status.FaultSince = &seen
		Expect(groupMayChange(event.UpdateEvent{ObjectOld: was, ObjectNew: is})).To(BeTrue())
	})
})
