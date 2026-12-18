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
	// crashLoopCheck stands for the three crash-loop checks, which share
	// their faultWhen.
	crashLoopCheck   = "control-plane-crash-loop"
	replicasCheck    = "dns-coredns-replicas-missing"
	namespaceCheck   = "api-machinery-namespace-stuck-terminating"
	plegCheck        = "node-kubelet-pleg-unhealthy"
	unscheduledCheck = "control-plane-pods-not-scheduled"
	csrCheck         = "node-kubelet-csr-pending"
	webhookCheck     = "api-machinery-webhook-failing-closed"
	apiServiceCheck  = "api-machinery-apiservice-unavailable"
	certCheck        = "node-certificates-expiring"
	// controlPlaneDomain is the control-plane rules' domain.
	controlPlaneDomain = "control-plane"
)

// Keys and values of the objects and results the rule tests build.
const (
	keyMetadata       = "metadata"
	keyPhase          = "phase"
	keyMessage        = "message"
	keyReason         = "reason"
	keyObject         = "object"
	keyWaiting        = "waiting"
	keyKubeletVersion = "kubeletVersion"
	keyError          = "error"
	keyNode           = "node"
	condFalse         = "False"
	phasePending      = "Pending"
	phaseRunning      = "Running"
	keyName           = "name"
	keyNodeInfo       = "nodeInfo"
	keyNamespace      = "namespace"
	keyResult         = "result"
	keyControlPlane   = "control-plane"
	condReady         = "Ready"
	keySpec           = "spec"
	keyConditions     = "conditions"
	keyType           = "type"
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
			RESTMapper: k8sClient.RESTMapper(), Engine: newEngine(), Clock: clocktesting.NewFakePassiveClock(testT0),
			Namespace: metav1.NamespaceDefault}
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
			case webhookCheck, apiServiceCheck:
				domain = "api-machinery"
			}
			inc := faultyIncidentIn(ctx, domain, fmt.Sprintf("rule-case-%d", ruleCase), check, testT0)
			inc.Status.Evidence = []kur8iov1alpha1.EvidenceEntry{
				{Name: keyError, Value: "connection refused"},
				{Name: "kubelet-version", Value: version},
				{Name: keyControlPlane, Value: controlPlane},
			}
			switch check {
			case runtimeCheck, plegCheck:
				inc.Status.Evidence = append(inc.Status.Evidence, kur8iov1alpha1.EvidenceEntry{Name: "runtime", Value: runtime})
			case leaderCheck:
				// The leader check records the Lease's component.
				inc.Status.Evidence = append(inc.Status.Evidence, kur8iov1alpha1.EvidenceEntry{Name: "component", Value: runtime})
			case etcdCheck:
				// The etcd member check records /health's reason.
				inc.Status.Evidence = append(inc.Status.Evidence, kur8iov1alpha1.EvidenceEntry{Name: keyReason, Value: runtime})
			case quotaCheck:
				// The quota check records how much of the database is free.
				inc.Status.Evidence = append(inc.Status.Evidence, kur8iov1alpha1.EvidenceEntry{Name: "free-percent", Value: runtime})
			case csrCheck:
				// The CSR check records the signer and who asked.
				inc.Status.Evidence = append(inc.Status.Evidence,
					kur8iov1alpha1.EvidenceEntry{Name: "signer", Value: runtime},
					kur8iov1alpha1.EvidenceEntry{Name: "requester", Value: version})
			case webhookCheck:
				// The webhook check records the webhook's Service and the
				// API server's error.
				inc.Status.Evidence = []kur8iov1alpha1.EvidenceEntry{{Name: "service", Value: runtime}, {Name: keyError, Value: version}}
			case apiServiceCheck:
				// The APIService check records its Available reason.
				inc.Status.Evidence = append(inc.Status.Evidence, kur8iov1alpha1.EvidenceEntry{Name: keyReason, Value: runtime})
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
		Entry("CSR: kubelet serving, from a node", csrCheck, "system:node:w1", "", "kubernetes.io/kubelet-serving",
			"node-approve-kubelet-serving-csr"),
		Entry("CSR: kubelet serving, from someone else: a human looks", csrCheck, "alice", "",
			"kubernetes.io/kubelet-serving", ""),
		Entry("CSR: kubelet client: a human looks", csrCheck, "system:node:w1", "",
			"kubernetes.io/kube-apiserver-client-kubelet", ""),
		Entry("webhook: pods do not answer", webhookCheck, `failed calling webhook "x": context deadline exceeded`, "",
			"policy-system/policy-webhook", "api-machinery-restart-webhook-pods"),
		Entry("webhook: no endpoints: a human looks", webhookCheck,
			`failed calling webhook "x": no endpoints available for service "policy-webhook"`, "", "policy-system/policy-webhook", ""),
		Entry("webhook: called by URL: a human looks", webhookCheck, `failed calling webhook "x": connection refused`, "", "", ""),
		Entry("APIService: pods do not answer", apiServiceCheck, "", "", "FailedDiscoveryCheck",
			"api-machinery-restart-apiservice-pods"),
		Entry("APIService: no endpoints: a human looks", apiServiceCheck, "", "", "MissingEndpoints", ""),
		Entry("certificates, k3s agent", certCheck, "v1.37.3+k3s1", "false", "", "node-renew-k3s-agent-certificates"),
		Entry("certificates, k3s server", certCheck, "v1.37.3+k3s1", "true", "", "node-renew-k3s-server-certificates"),
		Entry("certificates, kubeadm: a human looks", certCheck, "v1.37.0", "true", "", ""),
		Entry("PLEG, kubeadm containerd", plegCheck, "v1.37.0", "false", "containerd://2.3.7", "node-restart-containerd"),
		Entry("PLEG, kubeadm CRI-O", plegCheck, "v1.37.0", "false", "cri-o://1.37.1", "node-restart-crio"),
		Entry("PLEG, k3s agent", plegCheck, "v1.37.3+k3s1", "false", "containerd://2.3.7-k3s1", "node-restart-k3s-agent"),
		Entry("PLEG, k3s server", plegCheck, "v1.37.3+k3s1", "true", "containerd://2.3.7-k3s1", "node-restart-k3s-server"),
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

	It("give the three crash-loop checks the same faultWhen and evidence", func() {
		checks, _ := loadRules()
		var loops []*kur8iov1alpha1.Check
		for _, c := range checks {
			if strings.HasSuffix(c.Name, "-crash-loop") {
				loops = append(loops, c)
			}
		}
		Expect(loops).To(HaveLen(3))
		for _, c := range loops[1:] {
			Expect(c.Spec.FaultWhen).To(Equal(loops[0].Spec.FaultWhen), c.Name)
			Expect(c.Spec.Evidence).To(Equal(loops[0].Spec.Evidence), c.Name)
		}
	})

	DescribeTable("the new Kubernetes rules see their fault",
		func(check string, object map[string]any, want bool) {
			checks, runbooks := loadRules()
			var chk *kur8iov1alpha1.Check
			for _, c := range checks {
				if c.Name == check {
					chk = c
				}
			}
			Expect(chk).NotTo(BeNil())
			// Only PLEG (the runtime runbooks) and the APIService check have
			// runbooks; the rest detect only.
			for _, rb := range runbooks {
				if check != plegCheck && check != apiServiceCheck {
					Expect(rb.Spec.Diagnosis.Checks).NotTo(ContainElement(check), "runbook %s", rb.Name)
				}
			}
			vars := map[string]any{keyObject: object, "now": testT0}
			got, err := newEngine().EvalBool(ctx, engine.KindCheckKubernetes, string(chk.Spec.FaultWhen), vars)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
			for _, ev := range chk.Spec.Evidence {
				if !want {
					break
				}
				_, err := newEngine().EvalEvidence(ctx, engine.KindCheckKubernetes, string(ev.Expression), vars)
				Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
			}
		},
		Entry("crash loop: held back", crashLoopCheck,
			crashingPod(4, map[string]any{keyWaiting: map[string]any{keyReason: "CrashLoopBackOff"}}, time.Minute), true),
		Entry("crash loop: running for a moment between crashes", crashLoopCheck,
			crashingPod(5, runningSince(2*time.Second), 40*time.Second), true),
		Entry("crash loop: just ended, not yet held back", crashLoopCheck,
			crashingPod(6, map[string]any{"terminated": map[string]any{"exitCode": int64(1),
				"finishedAt": testT0.Add(-time.Second).Format(time.RFC3339)}}, 30*time.Second), true),
		Entry("crash loop: restarted once by a reboot", crashLoopCheck,
			crashingPod(1, runningSince(time.Minute), time.Minute), false),
		Entry("crash loop: old restarts, running for long", crashLoopCheck,
			crashingPod(7, runningSince(2*time.Hour), 2*time.Hour), false),
		Entry("crash loop: waiting for an image", crashLoopCheck,
			crashingPod(0, map[string]any{keyWaiting: map[string]any{keyReason: "ImagePullBackOff"}}, 0), false),
		Entry("crash loop: no status yet", crashLoopCheck, map[string]any{
			keyMetadata: map[string]any{keyName: "p"}, keySpec: map[string]any{}, podStatus: map[string]any{}}, false),
		Entry("CoreDNS replicas: one of two available", replicasCheck, coreDNSDeployment(2, 1), true),
		Entry("CoreDNS replicas: none available", replicasCheck, coreDNSDeployment(2, 0), true),
		Entry("CoreDNS replicas: scaled to zero", replicasCheck, coreDNSDeployment(0, 0), true),
		Entry("CoreDNS replicas: all available", replicasCheck, coreDNSDeployment(2, 2), false),
		Entry("namespace: terminating for 6 minutes", namespaceCheck, terminatingNamespace(6*time.Minute), true),
		Entry("namespace: terminating for a minute", namespaceCheck, terminatingNamespace(time.Minute), false),
		Entry("PLEG: not healthy", plegCheck, map[string]any{keyMetadata: map[string]any{keyName: "w1"},
			podStatus: map[string]any{keyNodeInfo: map[string]any{"containerRuntimeVersion": "containerd://2.3.7", keyKubeletVersion: "v1.37.0"},
				keyConditions: []any{map[string]any{keyType: condReady, podStatus: condFalse,
					keyMessage: "container runtime is down, PLEG is not healthy: pleg was last seen active 3m0.4s ago; threshold is 3m0s"}}}}, true),
		Entry("PLEG: node not ready for another reason", plegCheck, map[string]any{keyMetadata: map[string]any{keyName: "w1"},
			podStatus: map[string]any{keyConditions: []any{map[string]any{keyType: condReady, podStatus: condFalse,
				keyMessage: "container runtime network not ready: NetworkReady=false"}}}}, false),
		Entry("APIService: discovery fails", apiServiceCheck, apiServiceObject(true, condFalse), true),
		Entry("APIService: available", apiServiceCheck, apiServiceObject(true, "True"), false),
		Entry("APIService: served by the API server", apiServiceCheck, apiServiceObject(false, condFalse), false),
		Entry("namespace: active", namespaceCheck, map[string]any{
			keyMetadata: map[string]any{keyName: "team-a"}, podStatus: map[string]any{keyPhase: "Active"}}, false),
	)

	It("sees certificates that expire within 30 days", func() {
		checks, _ := loadRules()
		var chk *kur8iov1alpha1.Check
		for _, c := range checks {
			if c.Name == certCheck {
				chk = c
			}
		}
		Expect(chk).NotTo(BeNil())
		node := map[string]any{keyMetadata: map[string]any{keyName: "w1", "labels": map[string]any{}},
			podStatus: map[string]any{keyNodeInfo: map[string]any{keyKubeletVersion: "v1.37.3+k3s1"}}}
		cert := func(path string, days float64) map[string]any {
			return map[string]any{"path": path, "subject": "CN=x", "notAfter": "2027-01-10T00:00:00Z", "daysLeft": days}
		}
		result := func(certs ...map[string]any) map[string]any {
			list := make([]any, 0, len(certs))
			for _, c := range certs {
				list = append(list, c)
			}
			r := map[string]any{"ok": true, keyError: "", "certificates": list, "unreadable": []string{},
				"soonest": "", "minDaysLeft": 36500.0}
			if len(certs) > 0 {
				r["soonest"], r["minDaysLeft"] = certs[0]["path"], certs[0]["daysLeft"]
			}
			return r
		}
		e := newEngine()
		eval := func(r map[string]any) bool {
			got, err := e.EvalBool(ctx, engine.KindCheckNode, string(chk.Spec.FaultWhen), map[string]any{keyResult: r, keyNode: node})
			Expect(err).NotTo(HaveOccurred())
			return got
		}
		Expect(eval(result(cert("/a.crt", 45.5), cert("/b.crt", 3000)))).To(BeFalse())
		Expect(eval(result())).To(BeFalse())
		r := result(cert("/var/lib/rancher/k3s/agent/client-kubelet.crt", 12.7), cert("/b.crt", 29.9), cert("/c.crt", 300))
		Expect(eval(r)).To(BeTrue())
		ev := map[string]string{}
		for _, rule := range chk.Spec.Evidence {
			v, err := e.EvalEvidence(ctx, engine.KindCheckNode, string(rule.Expression), map[string]any{keyResult: r, keyNode: node})
			Expect(err).NotTo(HaveOccurred(), rule.Name)
			ev[string(rule.Name)] = v
		}
		Expect(ev).To(Equal(map[string]string{
			"soonest": "/var/lib/rancher/k3s/agent/client-kubelet.crt", "days-left": "12",
			"expiring":        "/var/lib/rancher/k3s/agent/client-kubelet.crt (2027-01-10T00:00:00Z), /b.crt (2027-01-10T00:00:00Z)",
			"kubelet-version": "v1.37.3+k3s1", keyControlPlane: "false",
		}))
	})

	DescribeTable("the detect-only node metrics rules see their fault",
		func(check string, result map[string]any, want bool) {
			checks, runbooks := loadRules()
			var chk *kur8iov1alpha1.Check
			for _, c := range checks {
				if c.Name == check {
					chk = c
				}
			}
			Expect(chk).NotTo(BeNil())
			for _, rb := range runbooks {
				Expect(rb.Spec.Diagnosis.Checks).NotTo(ContainElement(check), "runbook %s", rb.Name)
			}
			vars := map[string]any{keyResult: result, keyNode: map[string]any{keyMetadata: map[string]any{keyName: "cp1"},
				podStatus: map[string]any{keyNodeInfo: map[string]any{keyKubeletVersion: "v1.37.0"}}}}
			e := newEngine()
			got, err := e.EvalBool(ctx, engine.KindCheckNode, string(chk.Spec.FaultWhen), vars)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
			for _, ev := range chk.Spec.Evidence {
				_, err := e.EvalEvidence(ctx, engine.KindCheckNode, string(ev.Expression), vars)
				Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
			}
		},
		Entry("etcd: slow WAL fsync", "etcd-slow-disk", etcdDisk(true, 400, 128, 16), true),
		Entry("etcd: slow backend commit", "etcd-slow-disk", etcdDisk(true, 400, 8, 512), true),
		Entry("etcd: a Raspberry Pi's worst", "etcd-slow-disk", etcdDisk(true, 400, 32, 32), false),
		Entry("etcd: too few fsyncs to tell", "etcd-slow-disk", etcdDisk(true, 2, 1024, 16), false),
		Entry("etcd: first run", "etcd-slow-disk", etcdDisk(false, 0, 0, 0), false),
		Entry("throttling: 31 a minute", "control-plane-apiserver-throttling",
			flowControl(true, 31, map[string]any{"global-default": 30.0, "workload-low": 1.0}), true),
		Entry("throttling: a few", "control-plane-apiserver-throttling",
			flowControl(true, 4, map[string]any{"global-default": 4.0}), false),
		Entry("throttling: first run", "control-plane-apiserver-throttling", flowControl(false, 0, map[string]any{}), false),
	)

	DescribeTable("the unscheduled-pods rule counts pods the scheduler never looked at",
		func(pods []any, want bool, count string) {
			checks, _ := loadRules()
			var chk *kur8iov1alpha1.Check
			for _, c := range checks {
				if c.Name == unscheduledCheck {
					chk = c
				}
			}
			Expect(chk).NotTo(BeNil())
			Expect(chk.Spec.Source.Kubernetes.Aggregate).NotTo(BeNil())
			vars := map[string]any{"objects": pods, "now": testT0}
			got, err := newEngine().EvalBool(ctx, engine.KindCheckAggregate, string(chk.Spec.FaultWhen), vars)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
			if !want {
				return
			}
			ev := map[string]string{}
			for _, e := range chk.Spec.Evidence {
				v, err := newEngine().EvalEvidence(ctx, engine.KindCheckAggregate, string(e.Expression), vars)
				Expect(err).NotTo(HaveOccurred(), "evidence %s", e.Name)
				ev[string(e.Name)] = v
			}
			Expect(ev).To(HaveKeyWithValue("pods", count))
			Expect(ev["names"]).To(ContainSubstring("default/never-looked-at"))
		},
		Entry("one pod waiting 3 minutes", []any{pendingPod("never-looked-at", 3*time.Minute, nil)}, true, "1"),
		Entry("only a new pod", []any{pendingPod("new", 30*time.Second, nil)}, false, ""),
		Entry("unschedulable: the scheduler did look", []any{pendingPod("no-fit", 10*time.Minute, func(p map[string]any) {
			p[podStatus] = map[string]any{keyPhase: phasePending, keyConditions: []any{
				map[string]any{keyType: "PodScheduled", podStatus: condFalse, keyReason: "Unschedulable"}}}
		})}, false, ""),
		Entry("another scheduler's pod", []any{pendingPod("other", 10*time.Minute, func(p map[string]any) {
			p["spec"].(map[string]any)["schedulerName"] = "volcano"
		})}, false, ""),
		Entry("held by a scheduling gate", []any{pendingPod("gated", 10*time.Minute, func(p map[string]any) {
			p["spec"].(map[string]any)["schedulingGates"] = []any{map[string]any{keyName: "example.com/wait"}}
		})}, false, ""),
		Entry("bound, waiting for its kubelet", []any{pendingPod("bound", 10*time.Minute, func(p map[string]any) {
			p["spec"].(map[string]any)["nodeName"] = "w1"
		})}, false, ""),
		Entry("two of three", []any{pendingPod("never-looked-at", 3*time.Minute, nil), pendingPod("b", 4*time.Minute, nil),
			pendingPod("new", time.Second, nil)}, true, "2"),
		Entry("none pending", []any{}, false, ""),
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
				keyMetadata: map[string]any{keyName: "coredns-1", keyNamespace: metav1.NamespaceSystem},
				keySpec:     map[string]any{"nodeName": "worker-1"},
				podStatus: map[string]any{
					keyPhase: phaseRunning,
					"containerStatuses": []any{map[string]any{
						keyName: "coredns", "restartCount": int64(0), "state": map[string]any{"running": map[string]any{}},
					}},
					keyConditions: []any{map[string]any{keyType: condReady, podStatus: condFalse, keyMessage: "containers not ready"}},
				},
			}
			mut(pod)
			got, err := newEngine().EvalBool(ctx, engine.KindCheckKubernetes, string(chk.Spec.FaultWhen),
				map[string]any{keyObject: pod})
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
			// Evidence is only taken when the fault is present.
			for _, ev := range chk.Spec.Evidence {
				if !want {
					break
				}
				_, err := newEngine().EvalEvidence(ctx, engine.KindCheckKubernetes, string(ev.Expression),
					map[string]any{keyObject: pod})
				Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
			}
		},
		Entry("running, not ready", func(map[string]any) {}, true),
		Entry("ready", func(p map[string]any) {
			status(p)["conditions"] = []any{map[string]any{keyType: condReady, podStatus: "True"}}
		}, false),
		Entry("crash looping", func(p map[string]any) {
			c := status(p)["containerStatuses"].([]any)[0].(map[string]any)
			c["state"] = map[string]any{keyWaiting: map[string]any{keyReason: "CrashLoopBackOff"}}
		}, false),
		Entry("terminating", func(p map[string]any) {
			p["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-15T12:00:00Z"
		}, false),
		Entry("pending", func(p map[string]any) {
			status(p)["phase"] = phasePending
		}, false),
		Entry("no status yet", func(p map[string]any) { p[podStatus] = map[string]any{keyPhase: phaseRunning} }, false),
	)
})

// crashingPod is a kube-system pod whose one container restarted at times
// relative to testT0, for the crash-loop rules.
func crashingPod(restarts int64, state map[string]any, lastEnded time.Duration) map[string]any {
	c := map[string]any{keyName: "main", "restartCount": restarts, "state": state}
	if lastEnded != 0 {
		c["lastState"] = map[string]any{"terminated": map[string]any{
			"exitCode": int64(1), keyReason: "Error", keyMessage: "flag provided but not defined",
			"finishedAt": testT0.Add(-lastEnded).Format(time.RFC3339),
		}}
	}
	return map[string]any{
		keyMetadata: map[string]any{keyName: "kube-scheduler-cp1", keyNamespace: metav1.NamespaceSystem},
		keySpec:     map[string]any{"nodeName": "cp1"},
		podStatus:   map[string]any{keyPhase: phaseRunning, "containerStatuses": []any{c}},
	}
}

func runningSince(ago time.Duration) map[string]any {
	return map[string]any{"running": map[string]any{"startedAt": testT0.Add(-ago).Format(time.RFC3339)}}
}

func coreDNSDeployment(wanted, available int64) map[string]any {
	st := map[string]any{keyConditions: []any{
		map[string]any{keyType: "Available", podStatus: condFalse, keyMessage: "Deployment does not have minimum availability."},
	}}
	if available > 0 {
		st["availableReplicas"] = available
	}
	return map[string]any{
		keyMetadata: map[string]any{keyName: "coredns", keyNamespace: metav1.NamespaceSystem},
		keySpec:     map[string]any{"replicas": wanted},
		podStatus:   st,
	}
}

func terminatingNamespace(since time.Duration) map[string]any {
	md := map[string]any{keyName: "team-a"}
	if since != 0 {
		md["deletionTimestamp"] = testT0.Add(-since).Format(time.RFC3339)
	}
	return map[string]any{keyMetadata: md, podStatus: map[string]any{keyPhase: "Terminating", keyConditions: []any{
		map[string]any{keyType: "NamespaceFinalizersRemaining", podStatus: "True",
			keyMessage: "Some content in the namespace has finalizers remaining: example.com/keep in 1 resource instances"},
		map[string]any{keyType: "NamespaceDeletionDiscoveryFailure", podStatus: condFalse},
	}}}
}

// pendingPod is a Pending pod made age before testT0, without a node or a
// PodScheduled condition unless mut adds them.
func pendingPod(name string, age time.Duration, mut func(map[string]any)) map[string]any {
	p := map[string]any{
		keyMetadata: map[string]any{keyNamespace: metav1.NamespaceDefault, keyName: name,
			"creationTimestamp": testT0.Add(-age).Format(time.RFC3339)},
		keySpec:   map[string]any{"schedulerName": "default-scheduler"},
		podStatus: map[string]any{keyPhase: phasePending},
	}
	if mut != nil {
		mut(p)
	}
	return p
}

const podStatus = "status"

// status returns a pod's status map, for the CoreDNS rule table.
func status(pod map[string]any) map[string]any { return pod[podStatus].(map[string]any) }

// apiServiceObject is an APIService, served by a Service when svc, with
// its Available condition.
func apiServiceObject(svc bool, available string) map[string]any {
	spec := map[string]any{"group": "metrics.k8s.io", "version": "v1beta1"}
	if svc {
		spec["service"] = map[string]any{keyNamespace: metav1.NamespaceSystem, keyName: "metrics-server"}
	}
	return map[string]any{keyMetadata: map[string]any{keyName: "v1beta1.metrics.k8s.io"}, keySpec: spec,
		podStatus: map[string]any{keyConditions: []any{map[string]any{keyType: "Available", podStatus: available,
			keyReason: "FailedDiscoveryCheck", keyMessage: "failing or missing response from https://10.96.0.5:443"}}}}
}

// etcdDisk is an Etcd probe result with disk latency numbers.
func etcdDisk(sampled bool, fsyncs int64, walMs, commitMs float64) map[string]any {
	return map[string]any{"ok": true, keyError: "", "sampled": sampled, "walFsyncs": fsyncs,
		"walFsyncP99Ms": walMs, "backendCommitP99Ms": commitMs}
}

// flowControl is an APIServerFlowControl probe result.
func flowControl(sampled bool, perMinute float64, byLevel map[string]any) map[string]any {
	busiest := ""
	for k := range byLevel {
		busiest = k
	}
	return map[string]any{"ok": true, keyError: "", "statusCode": int64(200), "sampled": sampled,
		"intervalSeconds": 60.0, "rejectedPerMinute": perMinute, "rejectedByLevel": byLevel, "busiestLevel": busiest}
}
