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
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The agent's DaemonSet when the watchdog is switched on or off on an
// existing install that another tool made (Helm first, then Argo CD). The
// second tool does not own the first one's fields, so a field the chart only
// leaves out would stay, and the API server refuses privileged together with
// allowPrivilegeEscalation: false.
var _ = Describe("Agent DaemonSet", func() {
	ctx := context.Background()

	apply := func(manager string, watchdog bool) (*corev1.SecurityContext, error) {
		GinkgoHelper()
		helm, err := exec.LookPath("helm")
		if err != nil {
			Skip("helm is not installed")
		}
		out, err := exec.Command(helm, "template", "watchdog", filepath.Join("..", "..", "charts", "kur8io"),
			"--namespace", "default", "--show-only", "templates/agent.yaml",
			"--set", fmt.Sprintf("agent.watchdog.enabled=%t", watchdog)).Output()
		Expect(err).NotTo(HaveOccurred())
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
		for {
			u := &unstructured.Unstructured{}
			if err := dec.Decode(&u.Object); errors.Is(err, io.EOF) {
				Fail("the chart has no agent DaemonSet")
			} else {
				Expect(err).NotTo(HaveOccurred())
			}
			if u.GetKind() != "DaemonSet" {
				continue
			}
			u.SetNamespace("default")
			if err := k8sClient.Apply(ctx, client.ApplyConfigurationFromUnstructured(u),
				client.FieldOwner(manager), client.ForceOwnership); err != nil {
				return nil, err
			}
			ds := &appsv1.DaemonSet{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(u), ds)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, ds) })
			return ds.Spec.Template.Spec.Containers[0].SecurityContext, nil
		}
	}

	DescribeTable("takes over when another tool switches the watchdog", func(before, after bool) {
		_, err := apply("helm", before)
		Expect(err).NotTo(HaveOccurred())
		sc, err := apply("argocd-controller", after)
		Expect(err).NotTo(HaveOccurred())

		Expect(sc.Privileged).To(HaveValue(Equal(after)))
		Expect(sc.AllowPrivilegeEscalation).To(HaveValue(Equal(after)))
		Expect(sc.ReadOnlyRootFilesystem).To(HaveValue(BeTrue()))
		if after {
			Expect(sc.Capabilities.Drop).To(BeEmpty())
		} else {
			Expect(sc.Capabilities.Drop).To(ConsistOf(corev1.Capability("ALL")))
		}
	},
		Entry("on", false, true),
		Entry("off", true, false),
	)
})
