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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	coordinationv1 "k8s.io/api/coordination/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/fence"
)

// The chart's ValidatingAdmissionPolicy, rendered with helm, as the API
// server enforces it.
var _ = Describe("Agent admission policy", func() {
	const agentUser = "system:serviceaccount:kur8io-system:kur8io-agent"
	ctx := context.Background()

	agentClient := func(node string) client.Client {
		GinkgoHelper()
		c := rest.CopyConfig(cfg)
		c.Impersonate = rest.ImpersonationConfig{UserName: agentUser}
		if node != "" {
			c.Impersonate.Extra = map[string][]string{"authentication.kubernetes.io/node-name": {node}}
		}
		cl, err := client.New(c, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())
		return cl
	}

	It("lets the agent write only the objects of its own node", func() {
		helm, err := exec.LookPath("helm")
		if err != nil {
			Skip("helm is not installed")
		}
		out, err := exec.Command(helm, "template", "kur8io", filepath.Join("..", "..", "charts", "kur8io"),
			"--namespace", "kur8io-system", "--show-only", "templates/agent-admission.yaml").Output()
		Expect(err).NotTo(HaveOccurred())
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
		for {
			var u unstructured.Unstructured
			if err := dec.Decode(&u.Object); errors.Is(err, io.EOF) {
				break
			} else {
				Expect(err).NotTo(HaveOccurred())
			}
			if len(u.Object) == 0 {
				continue
			}
			Expect(k8sClient.Create(ctx, &u)).To(Succeed())
			DeferCleanup(k8sClient.Delete, ctx, &u)
		}
		// RBAC as the chart grants it is not under test here.
		crb := &rbacv1.ClusterRoleBinding{
			Name:     "admission-test-agent",
			RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"},
			Subjects: []rbacv1.Subject{{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: agentUser}},
		}
		create(ctx, crb)
		DeferCleanup(k8sClient.Delete, ctx, crb)

		By("another node's incident is refused")
		other := validIncident("admission-other")
		other.Spec.NodeName = "worker-9"
		// A dry run passes admission too, and leaves nothing behind while the
		// policy is not active yet.
		Eventually(func() error {
			return agentClient(testNode).Create(ctx, other.DeepCopy(), client.DryRunAll)
		}).WithTimeout(30 * time.Second).Should(MatchError(ContainSubstring("may only write objects of its own node")))

		By("its own node's incident is allowed, status included")
		own := validIncident("admission-own")
		ac := agentClient(testNode)
		Expect(ac.Create(ctx, own)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, own)
		own.Status.FaultPresent = true
		Expect(ac.Status().Update(ctx, own)).To(Succeed())

		By("a remediation of another node cannot be written")
		rem := validRemediation("admission-rem")
		rem.Spec.NodeName = "worker-9"
		create(ctx, rem)
		DeferCleanup(k8sClient.Delete, ctx, rem)
		rem.Status.Phase = kur8iov1alpha1.RemediationRunning
		err = ac.Status().Update(ctx, rem)
		Expect(apierrors.IsForbidden(err) || apierrors.IsInvalid(err)).To(BeTrue(), "%v", err)

		By("a token without a node is refused")
		Expect(agentClient("").Create(ctx, validIncident("admission-nonode"))).
			To(MatchError(ContainSubstring("names no node")))

		By("the controller is not limited")
		Expect(k8sClient.Create(ctx, other)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, other)

		By("in the Policy status it writes its own node's node plugins, not the cluster plugins there")
		pol := validPolicy()
		create(ctx, pol)
		pol.Status.Plugins = []kur8iov1alpha1.PluginStatus{
			{Name: "ceph", Node: testNode, Scope: kur8iov1alpha1.PluginScopeCluster, Version: "v1"},
			{Name: pluginCilium, Node: "worker-7", Scope: kur8iov1alpha1.PluginScopeNode},
		}
		Expect(k8sClient.Status().Update(ctx, pol)).To(Succeed())
		// Another policy than the one for incidents, which the API server
		// makes active at another moment.
		Eventually(func() error {
			return agentClient("").Status().Update(ctx, pol.DeepCopy(), client.DryRunAll)
		}).WithTimeout(30 * time.Second).Should(MatchError(ContainSubstring("names no node")))
		pol.Status.Plugins = append(pol.Status.Plugins,
			kur8iov1alpha1.PluginStatus{Name: pluginCilium, Node: testNode, Scope: kur8iov1alpha1.PluginScopeNode})
		Expect(ac.Status().Update(ctx, pol)).To(Succeed())
		pol.Status.Plugins[0].Version = "v2"
		Expect(ac.Status().Update(ctx, pol)).To(MatchError(ContainSubstring("may only change its own node")))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pol), pol)).To(Succeed())
		pol.Status.Plugins = append(pol.Status.Plugins,
			kur8iov1alpha1.PluginStatus{Name: "store", Node: testNode, Scope: kur8iov1alpha1.PluginScopeCluster})
		Expect(ac.Status().Update(ctx, pol)).To(MatchError(ContainSubstring("may only change its own node")))

		By("it writes the Lease of its own node only")
		lease := func(name string) *coordinationv1.Lease {
			return &coordinationv1.Lease{Name: name, Namespace: metav1.NamespaceDefault}
		}
		Eventually(func() error {
			return ac.Create(ctx, lease(fence.LeaseName("worker-9")), client.DryRunAll)
		}).WithTimeout(30 * time.Second).Should(MatchError(ContainSubstring("may only write the Lease of its own node")))
		mine := lease(fence.LeaseName(testNode))
		Expect(ac.Create(ctx, mine)).To(Succeed())
		fence.Record{Node: testNode, Pod: "p", PodUID: "u"}.Apply(mine, time.Now())
		Expect(ac.Update(ctx, mine)).To(Succeed())
		leader := lease("the-controller")
		create(ctx, leader)
		Expect(ac.Update(ctx, leader)).To(MatchError(ContainSubstring("may only write the Lease of its own node")))
		Expect(ac.Delete(ctx, leader)).To(MatchError(ContainSubstring("may only write the Lease of its own node")))
		Expect(agentClient("").Update(ctx, mine)).To(MatchError(ContainSubstring("names no node")))
		Expect(ac.Delete(ctx, mine)).To(Succeed())

		By("it writes the report of its own node only")
		report := func(name string) *kur8iov1alpha1.KuratioNodeCheckReport {
			return &kur8iov1alpha1.KuratioNodeCheckReport{Name: name}
		}
		Eventually(func() error {
			return ac.Create(ctx, report("worker-9"), client.DryRunAll)
		}).WithTimeout(30 * time.Second).Should(MatchError(ContainSubstring("may only write the report of its own node")))
		others := report("worker-9")
		create(ctx, others)
		Expect(ac.Status().Update(ctx, others)).To(MatchError(ContainSubstring("may only write the report of its own node")))
		Expect(agentClient("").Create(ctx, report(testNode))).To(MatchError(ContainSubstring("names no node")))
		reported := report(testNode)
		Expect(ac.Create(ctx, reported)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, reported)
		reported.Status.FaultCount = 1
		Expect(ac.Status().Update(ctx, reported)).To(Succeed())
	})
})
