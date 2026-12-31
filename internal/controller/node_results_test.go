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
	"k8s.io/apimachinery/pkg/runtime/schema"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

var _ = Describe("Results of the checks on the nodes", func() {
	const pass, fault, noAnswer = kur8iov1alpha1.CheckPass, kur8iov1alpha1.CheckFault, kur8iov1alpha1.CheckError
	const onA, onB = "on-nodes-a", "on-nodes-b"
	ctx := context.Background()

	// report writes the report of a node, one result per check name.
	report := func(node string, at time.Time, results map[string]kur8iov1alpha1.CheckResult) {
		GinkgoHelper()
		rep := &kur8iov1alpha1.KuratioNodeCheckReport{Name: node}
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(rep), rep); err != nil {
			create(ctx, rep)
		}
		rep.Status = kur8iov1alpha1.NodeCheckReportStatus{ReportTime: new(metav1.NewTime(at)), CheckCount: int32(len(results))}
		for name, res := range results {
			rep.Status.Checks = append(rep.Status.Checks,
				kur8iov1alpha1.NodeCheckResult{Name: name, Result: res, LastTransitionTime: metav1.NewTime(at)})
		}
		Expect(k8sClient.Status().Update(ctx, rep)).To(Succeed())
	}
	last := func(name string) kur8iov1alpha1.CheckResult {
		GinkgoHelper()
		var chk kur8iov1alpha1.KuratioCheck
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: name}, &chk)).To(Succeed())
		return chk.Status.LastResult
	}

	watching := func() client.WithWatch {
		GinkgoHelper()
		cl, err := client.NewWithWatch(cfg, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		return cl
	}

	It("sums the reports of the nodes up in the checks", func() {
		for _, name := range []string{onA, onB, "on-nodes-c"} {
			create(ctx, validCheck(name)) // a Node source
		}
		central := validCheck("by-the-controller")
		central.Spec.Source = kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceKubernetes,
			Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: nodeKind}}
		central.Spec.FaultWhen = "object.spec.unschedulable"
		create(ctx, central)
		central.Status.LastResult = pass
		Expect(k8sClient.Status().Update(ctx, central)).To(Succeed())

		patches := 0
		clk := clocktesting.NewFakePassiveClock(testT0)
		counting := interceptor.NewClient(watching(), interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, p client.Patch,
				opts ...client.SubResourcePatchOption) error {
				patches++
				return c.SubResource(sub).Patch(ctx, obj, p, opts...)
			}})
		r := &NodeResults{Client: counting, APIReader: k8sClient, Clock: clk}
		run := func(wantPatches int, a, b, c kur8iov1alpha1.CheckResult) {
			GinkgoHelper()
			patches = 0
			// The API server answers from its cache, which may be a little behind.
			Eventually(func(g Gomega) {
				g.Expect(r.pass(ctx)).To(Succeed())
				g.Expect([]kur8iov1alpha1.CheckResult{last(onA), last(onB), last("on-nodes-c")}).
					To(Equal([]kur8iov1alpha1.CheckResult{a, b, c}))
			}).WithTimeout(10 * time.Second).Should(Succeed())
			Expect(patches).To(Equal(wantPatches))
			Expect(last("by-the-controller")).To(Equal(pass))
		}

		report("node-1", testT0, map[string]kur8iov1alpha1.CheckResult{
			onA: pass, onB: noAnswer, "by-the-controller": fault})
		report("node-2", testT0, map[string]kur8iov1alpha1.CheckResult{onA: fault, onB: pass, "gone": fault})
		run(2, fault, noAnswer, "")

		By("writing nothing when nothing changed")
		run(0, fault, noAnswer, "")

		By("a fault on one node counts more than no answer on another")
		report("node-2", testT0, map[string]kur8iov1alpha1.CheckResult{onA: fault, onB: fault, "on-nodes-c": pass})
		run(2, fault, fault, pass)

		By("leaving out a node that reports no more")
		report("node-1", testT0.Add(16*time.Minute), map[string]kur8iov1alpha1.CheckResult{onA: pass})
		clk.SetTime(testT0.Add(16 * time.Minute))
		run(3, pass, "", "")
	})

	It("says that the CRD is missing", func() {
		missing := interceptor.NewClient(watching(), interceptor.Funcs{
			List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
				return &meta.NoKindMatchError{GroupKind: schema.GroupKind{Kind: "NodeCheckReport"}}
			}})
		r := &NodeResults{Client: k8sClient, APIReader: missing, Clock: clocktesting.NewFakePassiveClock(testT0)}
		Expect(r.pass(ctx)).To(MatchError(ContainSubstring("apply the CRDs")))
	})
})
