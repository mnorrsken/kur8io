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
	"fmt"
	"io"
	"os"
	"path/filepath"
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
	"github.com/mnorrsken/kur8io/internal/engine"
)

const (
	kubeletCheck = "node-kubelet-healthz"
	runtimeCheck = "node-container-runtime"
	networkCheck = "node-network-not-ready"
	memoryCheck  = "node-memory-exhausted"
	apiCheck     = "control-plane-apiserver-not-ready"
	leaderCheck  = "control-plane-no-leader"
	etcdCheck    = "etcd-member-unhealthy"
	quotaCheck   = "etcd-db-near-quota"
	nospaceCheck = "etcd-nospace"
	proxyCheck   = "kube-proxy-service-unreachable"
	answerCheck  = "dns-coredns-not-answering"
	upCheck      = "dns-upstream-failing"
	// controlPlaneDomain is the control-plane rules' domain.
	controlPlaneDomain = "control-plane"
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

	ruleCase := 0
	DescribeTable("the node rules pick one runbook per node type",
		func(check, version, controlPlane, runtime, want string) {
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
			ruleCase++
			domain := kur8iov1alpha1.Domain(testDomain)
			switch check {
			case networkCheck:
				domain = "cni"
			case apiCheck, leaderCheck:
				domain = controlPlaneDomain
			case etcdCheck, quotaCheck, nospaceCheck:
				domain = etcdDomain
			case proxyCheck:
				domain = "kube-proxy"
			case answerCheck, upCheck:
				domain = dnsName
			}
			inc := faultyIncidentIn(ctx, domain, fmt.Sprintf("rule-case-%d", ruleCase), check, testT0)
			inc.Status.Evidence = []kur8iov1alpha1.EvidenceEntry{
				{Name: "error", Value: "connection refused"},
				{Name: "kubelet-version", Value: version},
				{Name: "control-plane", Value: controlPlane},
			}
			switch check {
			case runtimeCheck:
				inc.Status.Evidence = append(inc.Status.Evidence, kur8iov1alpha1.EvidenceEntry{Name: "runtime", Value: runtime})
			case leaderCheck:
				// The leader check records the Lease's component.
				inc.Status.Evidence = append(inc.Status.Evidence, kur8iov1alpha1.EvidenceEntry{Name: "component", Value: runtime})
			case etcdCheck:
				// The etcd member check records /health's reason.
				inc.Status.Evidence = append(inc.Status.Evidence, kur8iov1alpha1.EvidenceEntry{Name: "reason", Value: runtime})
			case quotaCheck:
				// The quota check records how much of the database is free.
				inc.Status.Evidence = append(inc.Status.Evidence, kur8iov1alpha1.EvidenceEntry{Name: "free-percent", Value: runtime})
			case answerCheck:
				// The CoreDNS check records whether the pod's port opened.
				inc.Status.Evidence = append(inc.Status.Evidence, kur8iov1alpha1.EvidenceEntry{Name: "reachable", Value: runtime})
			case networkCheck:
				// The CNI check records the node's providerID instead.
				inc.Status.Evidence = append(inc.Status.Evidence, kur8iov1alpha1.EvidenceEntry{Name: "provider", Value: runtime})
			}
			Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())

			// An hour on, past any rule's for.
			ir := &IncidentReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Engine: newEngine(),
				Clock: clocktesting.NewFakePassiveClock(testT0.Add(time.Hour))}
			_, err := ir.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(inc)})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(inc), inc)).To(Succeed())
			if want == "" {
				Expect(inc.Status.UndiagnosedReason).To(Equal(kur8iov1alpha1.UndiagnosedNoMatch), "history: %v", inc.Status.History)
				return
			}
			Expect(inc.Status.UndiagnosedReason).To(BeEmpty(), "history: %v", inc.Status.History)
			Expect(inc.Status.Diagnosis).NotTo(BeNil())
			Expect(inc.Status.Diagnosis.RunbookRef).To(Equal(want))
		},
		Entry("kubelet, kubeadm worker", kubeletCheck, "v1.37.0", "false", "", "node-restart-kubelet"),
		Entry("network, kind", networkCheck, "v1.37.0", "false", "kind://docker/kind/kind-worker", "cni-restart-kindnet"),
		Entry("network, k3s agent", networkCheck, "v1.37.3+k3s1", "false", "k3s://k3s-agent", "cni-restart-k3s-agent"),
		Entry("network, k3s server", networkCheck, "v1.37.3+k3s1", "true", "k3s://k3s-server", "cni-restart-k3s-server"),
		Entry("network, other kubeadm: no runbook yet", networkCheck, "v1.37.0", "false", "", ""),
		Entry("kubelet, kubeadm control plane", kubeletCheck, "v1.37.0", "true", "", "node-restart-kubelet"),
		Entry("kubelet, k3s agent", kubeletCheck, "v1.37.3+k3s1", "false", "", "node-restart-k3s-agent"),
		Entry("kubelet, k3s server", kubeletCheck, "v1.37.3+k3s1", "true", "", "node-restart-k3s-server"),
		Entry("kubelet, node not known yet", kubeletCheck, "", "false", "", "node-restart-kubelet"),
		Entry("runtime, kubeadm containerd", runtimeCheck, "v1.37.0", "false", "containerd://2.3.7", "node-restart-containerd"),
		Entry("runtime, kubeadm CRI-O", runtimeCheck, "v1.37.0", "true", "cri-o://1.37.1", "node-restart-crio"),
		Entry("runtime, k3s agent", runtimeCheck, "v1.37.3+k3s1", "false", "containerd://2.3.7-k3s1", "node-restart-k3s-agent"),
		Entry("runtime, k3s server", runtimeCheck, "v1.37.3+k3s1", "true", "containerd://2.3.7-k3s1", "node-restart-k3s-server"),
		Entry("runtime, unknown runtime", runtimeCheck, "v1.37.0", "false", "docker://27.0.1", ""),
		Entry("runtime, node not known yet", runtimeCheck, "", "false", "", ""),
		Entry("memory: free memory first, not the last-resort reboot", memoryCheck, "v1.37.0", "false", "",
			"node-free-memory"),
		Entry("API server, kubeadm", apiCheck, "v1.37.0", "true", "", "control-plane-restart-apiserver"),
		Entry("API server, k3s: no runbook", apiCheck, "v1.37.3+k3s1", "true", "", ""),
		Entry("no leader: scheduler", leaderCheck, "", "", "kube-scheduler", "control-plane-restart-scheduler"),
		Entry("no leader: controller-manager", leaderCheck, "", "", "kube-controller-manager",
			"control-plane-restart-controller-manager"),
		Entry("etcd member down, kubeadm", etcdCheck, "v1.37.0", "true", "", "etcd-restart-member"),
		Entry("etcd member down, k3s", etcdCheck, "v1.37.3+k3s1", "true", "", "etcd-restart-k3s-server"),
		Entry("etcd member without a leader: no runbook", etcdCheck, "v1.37.0", "true", "RAFT NO LEADER", ""),
		Entry("etcd near quota, mostly free", quotaCheck, "", "", "60", "etcd-defragment"),
		Entry("etcd near quota, mostly in use: no runbook", quotaCheck, "", "", "10", ""),
		Entry("etcd NOSPACE: no runbook", nospaceCheck, "", "", "", ""),
		Entry("kube-proxy, kubeadm", proxyCheck, "v1.37.0", "false", "", "kube-proxy-restart-pod"),
		Entry("kube-proxy, k3s agent", proxyCheck, "v1.37.3+k3s1", "false", "", "kube-proxy-restart-k3s-agent"),
		Entry("kube-proxy, k3s server", proxyCheck, "v1.37.3+k3s1", "true", "", "kube-proxy-restart-k3s-server"),
		Entry("CoreDNS not answering, port open", answerCheck, "v1.37.0", "false", "true", "dns-restart-coredns-not-answering"),
		Entry("CoreDNS not answering, port closed: a human decides", answerCheck, "v1.37.0", "false", "false", ""),
		Entry("DNS upstream failing: detect only", upCheck, "v1.37.0", "false", "", ""),
	)

	DescribeTable("the CoreDNS rule sees a pod that runs but stays not ready",
		func(mut func(pod map[string]any), want bool) {
			checks, _ := loadRules()
			var chk *kur8iov1alpha1.Check
			for _, c := range checks {
				if c.Name == "dns-coredns-not-ready" {
					chk = c
				}
			}
			Expect(chk).NotTo(BeNil())
			pod := map[string]any{
				"metadata": map[string]any{"name": "coredns-1", "namespace": "kube-system"},
				"spec":     map[string]any{"nodeName": "worker-1"},
				podStatus: map[string]any{
					"phase": "Running",
					"containerStatuses": []any{map[string]any{
						"name": "coredns", "restartCount": int64(0), "state": map[string]any{"running": map[string]any{}},
					}},
					"conditions": []any{map[string]any{"type": "Ready", "status": "False", "message": "containers not ready"}},
				},
			}
			mut(pod)
			got, err := newEngine().EvalBool(ctx, engine.KindCheckKubernetes, string(chk.Spec.FaultWhen),
				map[string]any{"object": pod})
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
			// Evidence is only taken when the fault is present.
			for _, ev := range chk.Spec.Evidence {
				if !want {
					break
				}
				_, err := newEngine().EvalEvidence(ctx, engine.KindCheckKubernetes, string(ev.Expression),
					map[string]any{"object": pod})
				Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
			}
		},
		Entry("running, not ready", func(map[string]any) {}, true),
		Entry("ready", func(p map[string]any) {
			status(p)["conditions"] = []any{map[string]any{"type": "Ready", "status": "True"}}
		}, false),
		Entry("crash looping", func(p map[string]any) {
			c := status(p)["containerStatuses"].([]any)[0].(map[string]any)
			c["state"] = map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}}
		}, false),
		Entry("terminating", func(p map[string]any) {
			p["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-15T12:00:00Z"
		}, false),
		Entry("pending", func(p map[string]any) {
			status(p)["phase"] = "Pending"
		}, false),
		Entry("no status yet", func(p map[string]any) { p[podStatus] = map[string]any{"phase": "Running"} }, false),
	)
})

const podStatus = "status"

// status returns a pod's status map, for the CoreDNS rule table.
func status(pod map[string]any) map[string]any { return pod[podStatus].(map[string]any) }
