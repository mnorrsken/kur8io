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
	"io"
	"os/exec"
	"path/filepath"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The chart without the node agent (agent.enabled: false) and with the
// controller on the pod network (manager.hostNetwork: false).
var _ = Describe("Chart without node access", func() {
	ctx := context.Background()
	const (
		noAgent = "agent.enabled=false"
		podNet  = "manager.hostNetwork=false"
	)

	render := func(values ...string) ([]*unstructured.Unstructured, error) {
		GinkgoHelper()
		helm, err := exec.LookPath("helm")
		if err != nil {
			Skip("helm is not installed")
		}
		args := make([]string, 0, 5+2*len(values))
		args = append(args, "template", "rootless", filepath.Join("..", "..", "charts", "kur8io"),
			"--namespace", metav1.NamespaceDefault)
		for _, v := range values {
			args = append(args, "--set", v)
		}
		out, err := exec.Command(helm, args...).Output()
		if err != nil {
			return nil, err
		}
		var objs []*unstructured.Unstructured
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
		for {
			u := &unstructured.Unstructured{}
			if err := dec.Decode(&u.Object); errors.Is(err, io.EOF) {
				return objs, nil
			} else if err != nil {
				return nil, err
			}
			if len(u.Object) > 0 {
				objs = append(objs, u)
			}
		}
	}
	ofKind := func(objs []*unstructured.Unstructured, kind string) []*unstructured.Unstructured {
		var out []*unstructured.Unstructured
		for _, u := range objs {
			if u.GetKind() == kind {
				out = append(out, u)
			}
		}
		return out
	}
	// apply renders the controller and applies it as one tool would.
	apply := func(manager string, values ...string) *appsv1.Deployment {
		GinkgoHelper()
		objs, err := render(values...)
		Expect(err).NotTo(HaveOccurred())
		deps := ofKind(objs, "Deployment")
		Expect(deps).To(HaveLen(1))
		deps[0].SetNamespace(metav1.NamespaceDefault)
		Expect(k8sClient.Apply(ctx, client.ApplyConfigurationFromUnstructured(deps[0]),
			client.FieldOwner(manager), client.ForceOwnership)).To(Succeed())
		d := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(deps[0]), d)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, d) })
		return d
	}

	It("runs in a namespace with the restricted Pod Security level", func() {
		ns := &corev1.Namespace{GenerateName: "restricted-",
			Labels: map[string]string{"pod-security.kubernetes.io/enforce": "restricted"}}
		create(ctx, ns)
		admit := func(values ...string) error {
			t := apply("helm", values...).Spec.Template
			return k8sClient.Create(ctx, &corev1.Pod{Name: "controller", Namespace: ns.Name, Spec: t.Spec}, client.DryRunAll)
		}
		sa := &corev1.ServiceAccount{Name: "rootless-kur8io", Namespace: ns.Name}
		create(ctx, sa)

		Expect(admit(noAgent)).To(MatchError(ContainSubstring("violates PodSecurity")), "the test must see a violation")
		Expect(admit(noAgent, podNet)).To(Succeed())
	})

	It("moves to the pod network and back when another tool takes over", func() {
		spec := apply("helm").Spec.Template.Spec
		Expect(spec.HostNetwork).To(BeTrue())
		Expect(spec.Containers[0].LivenessProbe.HTTPGet.Host).To(Equal("127.0.0.1"))

		spec = apply("argocd-controller", podNet).Spec.Template.Spec
		c := spec.Containers[0]
		Expect(spec.HostNetwork).To(BeFalse())
		Expect(c.LivenessProbe.HTTPGet.Host).To(BeEmpty())
		Expect(c.ReadinessProbe.HTTPGet.Host).To(BeEmpty())
		Expect(c.Ports[0].HostPort).To(BeZero())
		Expect(c.Args).To(ContainElements("--health-probe-bind-address=:8081", "--api-endpoints=", "--node-agent=true"))

		spec = apply("argocd-controller").Spec.Template.Spec
		Expect(spec.HostNetwork).To(BeTrue())
		Expect(spec.Containers[0].ReadinessProbe.HTTPGet.Host).To(Equal("127.0.0.1"))
		Expect(spec.Containers[0].Args).To(ContainElements("--health-probe-bind-address=127.0.0.1:8081", "--api-endpoints=local"))
	})

	It("keeps the host network with values of a chart that did not have the setting", func() {
		Expect(apply("helm", "manager.hostNetwork=null").Spec.Template.Spec.HostNetwork).To(BeTrue())
	})

	It("starts fencing in the controller and the agent, only with what it needs", func() {
		const fencing, watchdog = "agent.fencing.enabled=true", "agent.watchdog.enabled=true"
		containers := func(objs []*unstructured.Unstructured) string {
			GinkgoHelper()
			out := ""
			for _, kind := range []string{"Deployment", "DaemonSet"} {
				for _, u := range ofKind(objs, kind) {
					cs, _, err := unstructured.NestedSlice(u.Object, "spec", "template", "spec", "containers")
					Expect(err).NotTo(HaveOccurred())
					if args, _, _ := unstructured.NestedStringSlice(cs[0].(map[string]any), "args"); slices.Contains(args, "--fencing=true") {
						out += kind + " "
					}
				}
			}
			return out
		}
		objs, err := render(watchdog, fencing)
		Expect(err).NotTo(HaveOccurred())
		Expect(containers(objs)).To(Equal("Deployment DaemonSet "))
		// Values of a chart that did not have the setting.
		for _, off := range []string{"agent.fencing.enabled=false", "agent.fencing=null"} {
			objs, err = render(watchdog, off)
			Expect(err).NotTo(HaveOccurred())
			Expect(containers(objs)).To(BeEmpty())
		}
		for _, refused := range [][]string{
			{fencing}, {fencing, watchdog, "agent.nodeNetworkPort=0"}, {fencing, watchdog, "agent.ownNodeOnly=false"}} {
			_, err = render(refused...)
			Expect(err).To(HaveOccurred(), "%v", refused)
		}
	})

	It("leaves out addresses that are the pod itself on the pod network", func() {
		d := apply("helm", podNet, "apiServer.endpoints={local,127.0.0.1:16443,localhost:6443,[::1]:6443}",
			"apiServer.extraEndpoints={10.0.0.1:6443,10.0.0.2:6443}")
		Expect(d.Spec.Template.Spec.Containers[0].Args).To(ContainElement("--api-endpoints=10.0.0.1:6443,10.0.0.2:6443"))
	})

	It("installs no DaemonSet and no check that needs the agent", func() {
		objs, err := render(noAgent)
		Expect(err).NotTo(HaveOccurred())
		Expect(ofKind(objs, "DaemonSet")).To(BeEmpty())
		checks := map[string]bool{}
		for _, c := range ofKind(objs, "KuratioCheck") {
			typ, _, _ := unstructured.NestedString(c.Object, "spec", "source", "type")
			Expect(typ).NotTo(BeElementOf("Node", "Plugin"), c.GetName())
			checks[c.GetName()] = true
		}
		Expect(checks).To(HaveKey("dns-coredns-not-ready"))
		runbooks := map[string]bool{}
		for _, rb := range ofKind(objs, "KuratioRunbook") {
			runbooks[rb.GetName()] = true
		}
		Expect(runbooks).NotTo(HaveKey("node-restart-kubelet"), "its only check is a node check")
		Expect(runbooks).To(HaveKey("cni-reboot-node"), "the controller finds its fault")
	})

	DescribeTable("refuses what would not work or not be safe", func(values ...string) {
		_, err := render(values...)
		Expect(err).To(HaveOccurred())
	},
		Entry("pod network and suggest", podNet, "policyPack=suggest"),
		Entry("pod network and node-recovery", podNet, "policyPack=node-recovery"),
		Entry("pod network and unsafe", podNet, "policyPack=unsafe"),
		Entry("no agent and node-recovery", noAgent, "policyPack=node-recovery"),
		Entry("no agent and flannel", noAgent, "plugins.flannel.enabled=true"),
		Entry("no agent and cilium", noAgent, "plugins.cilium.enabled=true"),
		Entry("no agent and ovn", noAgent, "plugins.ovn.enabled=true"),
	)

	It("allows the other combinations", func() {
		for _, v := range [][]string{{noAgent, podNet, "policyPack=observe"}, {noAgent, "policyPack=unsafe"},
			{noAgent, "policyPack=suggest"},
			{noAgent, podNet, "plugins.ceph.enabled=true"},
			{noAgent, podNet, "plugins.cnpg.enabled=true"}, {podNet, "plugins.cilium.enabled=true"}} {
			_, err := render(v...)
			Expect(err).NotTo(HaveOccurred(), "%v", v)
		}
	})
})
