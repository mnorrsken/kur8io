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

	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/plugins/ceph"
	"github.com/mnorrsken/kur8io/internal/plugins/cnpg"
	"github.com/mnorrsken/kur8io/internal/safety"
)

// The chart's policy packs, rendered with helm: which built-in runbooks each
// one lets run without a human.
var _ = Describe("Policy packs", func() {
	ctx := context.Background()

	// render returns the Policy the chart makes, nil if none.
	render := func(args ...string) (*kur8iov1alpha1.KuratioPolicy, error) {
		GinkgoHelper()
		helm, err := exec.LookPath("helm")
		if err != nil {
			Skip("helm is not installed")
		}
		out, err := exec.Command(helm, append([]string{"template", "kur8io",
			filepath.Join("..", "..", "charts", "kur8io"), "--namespace", "kur8io-system"}, args...)...).Output()
		if err != nil {
			return nil, err
		}
		var pol *kur8iov1alpha1.KuratioPolicy
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
		for {
			var raw map[string]any
			if err := dec.Decode(&raw); errors.Is(err, io.EOF) {
				return pol, nil
			} else if err != nil {
				return nil, err
			}
			if raw["kind"] != "KuratioPolicy" {
				continue
			}
			Expect(pol).To(BeNil(), "two Policies")
			b, err := yaml.Marshal(raw)
			Expect(err).NotTo(HaveOccurred())
			pol = &kur8iov1alpha1.KuratioPolicy{}
			Expect(yaml.UnmarshalStrict(b, pol)).To(Succeed())
		}
	}
	pack := func(name string) *kur8iov1alpha1.KuratioPolicy {
		GinkgoHelper()
		pol, err := render("--set", "policyPack="+name, "--set", "plugins.flannel.enabled=true",
			"--set", "plugins.cilium.enabled=true", "--set", "plugins.ovn.enabled=true",
			"--set", "plugins.ceph.enabled=true", "--set", "plugins.cnpg.enabled=true")
		Expect(err).NotTo(HaveOccurred())
		Expect(pol).NotTo(BeNil())
		// The API server takes it as it is, and the controller finds no
		// problem in it.
		stored := pol.DeepCopy()
		Expect(k8sClient.Create(ctx, stored, client.DryRunAll)).To(Succeed())
		Expect(stored.Spec.RateLimits.MaxActionsPerHour).To(BeEquivalentTo(safety.DefaultMaxActionsPerHour))
		Expect(stored.Spec.Plugins).To(HaveLen(5))
		// As the controller reports the plugins.
		stored.Status.Plugins = []kur8iov1alpha1.PluginStatus{{Name: ceph.Name, Node: testNode,
			Scope:   kur8iov1alpha1.PluginScopeCluster,
			Actions: []kur8iov1alpha1.PluginActionStatus{{Name: ceph.ActionRestartDaemon, Risk: kur8iov1alpha1.RiskLow, DryRun: true}}},
			{Name: cnpg.Name, Node: testNode, Scope: kur8iov1alpha1.PluginScopeCluster,
				Actions: []kur8iov1alpha1.PluginActionStatus{
					{Name: cnpg.ActionRestartReplica, Risk: kur8iov1alpha1.RiskLow, DryRun: true},
					{Name: cnpg.ActionRecreateReplica, Risk: kur8iov1alpha1.RiskHigh, DryRun: true}}}}
		return stored
	}
	// verdicts are the built-in runbooks that would run, and those that would
	// wait for approval. The rest is refused.
	verdicts := func(pol *kur8iov1alpha1.KuratioPolicy) (run, wait, refused []string) {
		GinkgoHelper()
		_, runbooks := loadRules()
		for _, rb := range runbooks {
			switch safety.Check(safety.Input{Now: time.Now(), Policy: pol, Runbook: rb}).Outcome {
			case safety.Proceed:
				run = append(run, rb.Name)
			case safety.Wait:
				wait = append(wait, rb.Name)
			default:
				refused = append(refused, rb.Name)
			}
		}
		return run, wait, refused
	}

	It("none is the default and makes no Policy", func() {
		for _, args := range [][]string{nil, {"--set", "policyPack=none"}, {"--set", "policyPack="}} {
			pol, err := render(args...)
			Expect(err).NotTo(HaveOccurred())
			Expect(pol).To(BeNil(), "%v", args)
		}
	})

	It("an unknown name fails the install", func() {
		_, err := render("--set", "policyPack=Unsafe")
		Expect(err).To(HaveOccurred())
	})

	It("observe runs nothing and proposes nothing", func() {
		run, wait, refused := verdicts(pack("observe"))
		Expect(run).To(BeEmpty())
		Expect(wait).To(BeEmpty())
		Expect(refused).NotTo(BeEmpty())
	})

	It("suggest proposes every built-in runbook and runs none", func() {
		run, wait, refused := verdicts(pack("suggest"))
		Expect(run).To(BeEmpty())
		Expect(wait).NotTo(BeEmpty())
		Expect(refused).To(BeEmpty())
	})

	It("node-recovery runs only what brings back a node and proposes the rest", func() {
		run, wait, refused := verdicts(pack("node-recovery"))
		Expect(run).To(ConsistOf("node-restart-kubelet", "node-restart-k3s-agent", "node-restart-containerd",
			"node-restart-crio", "node-free-memory", "node-reboot-memory", "node-mark-fenced", "node-remove-out-of-service"))
		Expect(wait).To(ContainElements("node-restart-k3s-server", "node-renew-k3s-agent-certificates",
			"node-renew-k3s-server-certificates", "node-approve-kubelet-serving-csr", "cni-reboot-node"))
		Expect(refused).To(BeEmpty())
	})

	It("unsafe runs every built-in runbook, but for those where a human is the proof", func() {
		run, wait, refused := verdicts(pack("unsafe"))
		Expect(run).NotTo(BeEmpty())
		Expect(wait).To(ConsistOf("node-mark-out-of-service", "node-mark-out-of-service-unproven"))
		Expect(refused).To(BeEmpty())
	})
})
