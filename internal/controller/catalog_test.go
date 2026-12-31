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
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/yaml"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/pkg/catalog"
)

// The examples in the catalog are there to be copied, so the API server and
// the engine must take them.
var _ = Describe("Catalog", func() {
	It("has examples that are valid and compile", func() {
		ctx := context.Background()
		c := catalog.All()
		probes, actions := c.Probes, c.Actions
		for _, p := range c.Plugins {
			probes, actions = append(probes, p.Probes...), append(actions, p.Actions...)
		}
		checks := make([]string, 0, len(c.Sources)+len(probes))
		for _, s := range c.Sources {
			checks = append(checks, s.Example)
		}
		for _, p := range probes {
			checks = append(checks, p.Example)
		}

		cr := &CheckReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient,
			RESTMapper: k8sClient.RESTMapper(), Engine: newEngine(), Clock: clocktesting.NewFakePassiveClock(testT0),
			Namespace: metav1.NamespaceDefault}
		for i, ex := range checks {
			chk := &kur8iov1alpha1.KuratioCheck{}
			Expect(yaml.UnmarshalStrict([]byte(ex), &chk.Spec)).To(Succeed(), ex)
			chk.Name, chk.Spec.Domain = fmt.Sprintf("catalog-%d", i), "catalog"
			create(ctx, chk)
			_, err := cr.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(chk)})
			Expect(err).NotTo(HaveOccurred(), ex)
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(chk), chk)).To(Succeed())
			Expect(isReady(chk.Status.Conditions, chk.Generation)).To(BeTrue(), "%s\n%v", ex, chk.Status.Conditions)
		}
		for i, a := range actions {
			ex := a.Example
			step := kur8iov1alpha1.Step{Name: "it"}
			Expect(yaml.UnmarshalStrict([]byte(ex), &step)).To(Succeed(), ex)
			rb := &kur8iov1alpha1.KuratioRunbook{Spec: kur8iov1alpha1.RunbookSpec{Domain: "catalog", Risk: a.Risk,
				Diagnosis: kur8iov1alpha1.Diagnosis{Name: "it", Checks: []string{"it"}},
				Steps:     []kur8iov1alpha1.Step{step}}}
			rb.Name = fmt.Sprintf("catalog-%d", i)
			create(ctx, rb)
		}
	})

	It("has a guide whose rules are valid and compile", func() {
		ctx := context.Background()
		data, err := os.ReadFile(filepath.Join("..", "..", "docs", "write-rules.md"))
		Expect(err).NotTo(HaveOccurred())
		cr := &CheckReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient,
			RESTMapper: k8sClient.RESTMapper(), Engine: newEngine(), Clock: clocktesting.NewFakePassiveClock(testT0),
			Namespace: metav1.NamespaceDefault}
		rr := &RunbookReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Engine: newEngine()}
		checks, runbooks := 0, 0
		for _, block := range regexp.MustCompile("(?s)```yaml\n(.*?)```").FindAllSubmatch(data, -1) {
			for doc := range bytes.SplitSeq(block[1], []byte("\n---\n")) {
				var meta metav1.TypeMeta
				Expect(yaml.Unmarshal(doc, &meta)).To(Succeed(), string(doc))
				switch meta.Kind {
				case "KuratioCheck":
					checks++
					chk := &kur8iov1alpha1.KuratioCheck{}
					Expect(yaml.UnmarshalStrict(doc, chk)).To(Succeed(), string(doc))
					create(ctx, chk)
					_, err := cr.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(chk)})
					Expect(err).NotTo(HaveOccurred())
					Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(chk), chk)).To(Succeed())
					Expect(isReady(chk.Status.Conditions, chk.Generation)).To(BeTrue(), "%s: %v", chk.Name, chk.Status.Conditions)
				case "KuratioRunbook":
					runbooks++
					rb := &kur8iov1alpha1.KuratioRunbook{}
					Expect(yaml.UnmarshalStrict(doc, rb)).To(Succeed(), string(doc))
					create(ctx, rb)
					_, err := rr.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rb)})
					Expect(err).NotTo(HaveOccurred())
					Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(rb), rb)).To(Succeed())
					Expect(isReady(rb.Status.Conditions, rb.Generation)).To(BeTrue(), "%s: %v", rb.Name, rb.Status.Conditions)
				}
			}
		}
		Expect(checks).To(Equal(2))
		Expect(runbooks).To(Equal(1))
	})
})
