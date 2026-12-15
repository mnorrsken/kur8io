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
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/yaml"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// rulesDir holds the built-in rules the chart installs.
var rulesDir = filepath.Join("..", "..", "charts", "kur8io", "rules")

// loadRules decodes every Check and Runbook under rulesDir.
func loadRules() ([]*kur8iov1alpha1.Check, []*kur8iov1alpha1.Runbook) {
	GinkgoHelper()
	var checks []*kur8iov1alpha1.Check
	var runbooks []*kur8iov1alpha1.Runbook
	err := filepath.WalkDir(rulesDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".yaml" {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rd := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(data)))
		for {
			b, err := rd.Read()
			if errors.Is(err, io.EOF) {
				return nil
			} else if err != nil {
				return err
			}
			var meta metav1.TypeMeta
			Expect(yaml.Unmarshal(b, &meta)).To(Succeed())
			if meta.Kind == "" {
				continue
			}
			switch meta.Kind {
			case "Check":
				c := &kur8iov1alpha1.Check{}
				Expect(yaml.UnmarshalStrict(b, c)).To(Succeed(), path)
				checks = append(checks, c)
			case "Runbook":
				rb := &kur8iov1alpha1.Runbook{}
				Expect(yaml.UnmarshalStrict(b, rb)).To(Succeed(), path)
				runbooks = append(runbooks, rb)
			default:
				Fail(path + ": unexpected kind " + meta.Kind)
			}
		}
	})
	Expect(err).NotTo(HaveOccurred())
	return checks, runbooks
}

var _ = Describe("Built-in rules", func() {
	var ctx context.Context

	BeforeEach(func() {
		ctx = context.Background()
	})

	It("are valid and compile", func() {
		checks, runbooks := loadRules()
		Expect(checks).NotTo(BeEmpty())
		cr := &CheckReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient,
			RESTMapper: k8sClient.RESTMapper(), Engine: newEngine(), Clock: clocktesting.NewFakePassiveClock(testT0)}
		for _, c := range checks {
			create(ctx, c)
			_, err := cr.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(c)})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(c), c)).To(Succeed())
			Expect(isReady(c.Status.Conditions, c.Generation)).To(BeTrue(), "check %s: %v", c.Name, c.Status.Conditions)
		}
		rr := &RunbookReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Engine: newEngine()}
		for _, rb := range runbooks {
			create(ctx, rb)
			_, err := rr.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rb)})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(rb), rb)).To(Succeed())
			Expect(isReady(rb.Status.Conditions, rb.Generation)).To(BeTrue(), "runbook %s: %v", rb.Name, rb.Status.Conditions)
		}
	})

	DescribeTable("the kubelet rule picks one runbook per node type",
		func(version, controlPlane, want string) {
			checks, runbooks := loadRules()
			rr := &RunbookReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Engine: newEngine()}
			for _, c := range checks {
				create(ctx, c)
			}
			for _, rb := range runbooks {
				create(ctx, rb)
				_, err := rr.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rb)})
				Expect(err).NotTo(HaveOccurred())
			}
			name := "kubelet-" + strings.NewReplacer("+", "-", ".", "-").Replace(version) + "-" + controlPlane
			inc := faultyIncident(ctx, name, "node-kubelet-healthz", testT0)
			inc.Status.Evidence = []kur8iov1alpha1.EvidenceEntry{
				{Name: "error", Value: "connection refused"},
				{Name: "kubelet-version", Value: version},
				{Name: "control-plane", Value: controlPlane},
			}
			Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())

			// An hour on, past any rule's for.
			ir := &IncidentReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Engine: newEngine(),
				Clock: clocktesting.NewFakePassiveClock(testT0.Add(time.Hour))}
			_, err := ir.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(inc)})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(inc), inc)).To(Succeed())
			Expect(inc.Status.UndiagnosedReason).To(BeEmpty(), "history: %v", inc.Status.History)
			Expect(inc.Status.Diagnosis).NotTo(BeNil())
			Expect(inc.Status.Diagnosis.RunbookRef).To(Equal(want))
		},
		Entry("kubeadm worker", "v1.37.0", "false", "node-restart-kubelet"),
		Entry("kubeadm control plane", "v1.37.0", "true", "node-restart-kubelet"),
		Entry("k3s agent", "v1.37.3+k3s1", "false", "node-restart-k3s-agent"),
		Entry("k3s server", "v1.37.3+k3s1", "true", "node-restart-k3s-server"),
		Entry("node not known yet", "", "false", "node-restart-kubelet"),
	)
})
