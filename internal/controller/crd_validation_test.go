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
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// These specs run against the real API server in envtest, so they prove the
// generated CRD schemas and CEL rules, not just the Go types.
// pluginCilium is a plugin name used in the cases.
const pluginCilium = "cilium"

// sourceMessage is the CRD's message for a source that does not match its type.
const sourceMessage = "set kubernetes for type Kubernetes, node for type Node, endpoints for type Endpoints, admission for type Admission, networkPolicy for type NetworkPolicy, webhooks for type Webhooks and plugin for type Plugin"

var _ = Describe("CRD validation", func() {
	DescribeTable("rejects invalid objects on create",
		func(obj client.Object, wantMessage string) {
			err := k8sClient.Create(ctx, obj)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected Invalid, got %v", err)
			Expect(err.Error()).To(ContainSubstring(wantMessage))
		},
		Entry("check: Node source without node", func() client.Object {
			c := validCheck("bad-source")
			c.Spec.Source.Node = nil
			return c
		}(), sourceMessage),
		Entry("check: both sources", func() client.Object {
			c := validCheck("bad-both")
			c.Spec.Source.Kubernetes = &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: kindPod}
			return c
		}(), sourceMessage),
		Entry("check: Endpoints source without endpoints", func() client.Object {
			c := validCheck("bad-endpoints")
			c.Spec.Source = kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceEndpoints}
			return c
		}(), sourceMessage),
		Entry("check: Admission source without admission", func() client.Object {
			c := validCheck("bad-admission")
			c.Spec.Source = kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceAdmission}
			return c
		}(), sourceMessage),
		Entry("check: NetworkPolicy source without networkPolicy", func() client.Object {
			c := validCheck("bad-network-policy")
			c.Spec.Source = kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceNetworkPolicy}
			return c
		}(), sourceMessage),
		Entry("check: Webhooks source without webhooks", func() client.Object {
			c := validCheck("bad-webhooks")
			c.Spec.Source = kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceWebhooks}
			return c
		}(), sourceMessage),
		Entry("check: Admission source with a Node source too", func() client.Object {
			c := validCheck("bad-admission-both")
			c.Spec.Source.Type = kur8iov1alpha1.SourceAdmission
			c.Spec.Source.Admission = &kur8iov1alpha1.AdmissionSource{Kinds: []kur8iov1alpha1.AdmissionKind{kur8iov1alpha1.AdmissionPod}}
			return c
		}(), sourceMessage),
		Entry("check: Plugin source without plugin", func() client.Object {
			c := validCheck("bad-plugin")
			c.Spec.Source = kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourcePlugin}
			return c
		}(), sourceMessage),
		Entry("check: Plugin source with a bad probe name", func() client.Object {
			c := validCheck("bad-plugin-probe")
			c.Spec.Source = kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourcePlugin,
				Plugin: &kur8iov1alpha1.PluginSource{Plugin: pluginCilium, Probe: "agent health"}}
			return c
		}(), "spec.source.plugin.probe"),
		Entry("check: Plugin source with a long parameter", func() client.Object {
			c := validCheck("bad-plugin-param")
			c.Spec.Source = kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourcePlugin,
				Plugin: &kur8iov1alpha1.PluginSource{Plugin: pluginCilium, Probe: probeAgentHealth,
					Params: kur8iov1alpha1.PluginParams{"x": kur8iov1alpha1.PluginParamValue(strings.Repeat("a", 1025))}}}
			return c
		}(), "spec.source.plugin.params.x"),
		Entry("check: involvedObject on a kind that is not Event", func() client.Object {
			c := validCheck("bad-involved")
			c.Spec.Source = kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceKubernetes,
				Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: kindPod, InvolvedObject: true}}
			return c
		}(), "involvedObject needs apiVersion v1, kind Event and no aggregate"),
		Entry("check: getInvolvedObject without involvedObject", func() client.Object {
			c := validCheck("bad-get-involved")
			c.Spec.Source = kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceKubernetes,
				Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: kindEvent, GetInvolvedObject: true}}
			return c
		}(), "getInvolvedObject needs involvedObject"),
		Entry("check: Admission source with a kind it cannot create", func() client.Object {
			c := validCheck("bad-admission-kind")
			c.Spec.Source = kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceAdmission,
				Admission: &kur8iov1alpha1.AdmissionSource{Kinds: []kur8iov1alpha1.AdmissionKind{"Secret"}}}
			return c
		}(), "Unsupported value"),
		Entry("check: DNS endpoint probe without names", func() client.Object {
			c := validCheck("bad-endpoint-names")
			c.Spec.Source = kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceEndpoints,
				Endpoints: &kur8iov1alpha1.EndpointsSource{Namespace: metav1.NamespaceSystem, Name: kubeDNS, Port: dnsName,
					Probe: kur8iov1alpha1.EndpointProbeDNS}}
			return c
		}(), "dnsNames is required for probe DNS"),
		Entry("check: DNS endpoint name without the final dot", func() client.Object {
			c := validCheck("bad-endpoint-name")
			c.Spec.Source = kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceEndpoints,
				Endpoints: &kur8iov1alpha1.EndpointsSource{Namespace: metav1.NamespaceSystem, Name: kubeDNS, Port: dnsName,
					Probe: kur8iov1alpha1.EndpointProbeDNS, DNSNames: []string{"kubernetes.default"}}}
			return c
		}(), "dnsNames[0]"),
		Entry("check: SystemdUnit probe without unit", func() client.Object {
			c := validCheck("bad-unit")
			c.Spec.Source.Node.Probe = kur8iov1alpha1.ProbeSystemdUnit
			return c
		}(), "unit is required for probe SystemdUnit"),
		Entry("check: unit on another probe", func() client.Object {
			c := validCheck("bad-extra-unit")
			c.Spec.Source.Node.Unit = "kubelet.service"
			return c
		}(), "unit is required for probe SystemdUnit and not allowed otherwise"),
		Entry("check: non-http url", func() client.Object {
			c := validCheck("bad-url")
			c.Spec.Source.Node.Probe = kur8iov1alpha1.ProbeHTTP
			c.Spec.Source.Node.URL = "ftp://example.com/"
			return c
		}(), "url must be an http or https URL"),
		Entry("check: interval too short", func() client.Object {
			c := validCheck("bad-interval")
			c.Spec.Interval = dur(time.Second)
			return c
		}(), "interval must be between 5s and 24h"),
		Entry("check: bad domain", func() client.Object {
			c := validCheck("bad-domain")
			c.Spec.Domain = nodeKind
			return c
		}(), "spec.domain"),
		Entry("runbook: Drain with risk low", func() client.Object {
			r := validRunbook("bad-drain-risk")
			r.Spec.Steps = append(r.Spec.Steps, kur8iov1alpha1.Step{
				Name:   "drain",
				Action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionDrain},
			})
			return r
		}(), "a runbook with a Cordon or Drain step must have risk high"),
		Entry("runbook: offline with risk high, not a last resort", func() client.Object {
			r := validRunbook("bad-offline-risk")
			r.Spec.Offline, r.Spec.Risk = true, kur8iov1alpha1.RiskHigh
			return r
		}(), "an offline runbook must have risk low unless it is a last resort"),
		Entry("runbook: MarkNodeOutOfService on approval with risk low", func() client.Object {
			r := validRunbook("bad-out-of-service-risk")
			r.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionMarkNodeOutOfService,
				MarkNodeOutOfService: &kur8iov1alpha1.MarkNodeOutOfServiceAction{Proof: kur8iov1alpha1.ProofApproval}}
			return r
		}(), "whose proof is Approval must have risk high"),
		Entry("runbook: MarkNodeOutOfService without a proof", func() client.Object {
			r := validRunbook("bad-out-of-service-proof")
			r.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionMarkNodeOutOfService}
			return r
		}(), "markNodeOutOfService is required"),
		Entry("runbook: RebootNode with risk low", func() client.Object {
			r := validRunbook("bad-reboot-risk")
			r.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRebootNode}
			return r
		}(), "a runbook with a RebootNode step must have risk high"),
		Entry("runbook: ApproveKubeletServingCSR with risk low", func() client.Object {
			r := validRunbook("bad-csr-risk")
			r.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionApproveKubeletServingCSR}
			return r
		}(), "a runbook with an ApproveKubeletServingCSR step must have risk high"),
		Entry("runbook: Plugin step without its parameters", func() client.Object {
			r := validRunbook("bad-plugin-step")
			r.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionPlugin}
			return r
		}(), "plugin is required for type Plugin and not allowed otherwise"),
		Entry("runbook: plugin parameters on another type", func() client.Object {
			r := validRunbook("bad-plugin-other")
			r.Spec.Steps[0].Action.Plugin = &kur8iov1alpha1.PluginAction{Plugin: pluginCilium, Action: "Fix"}
			return r
		}(), "plugin is required for type Plugin and not allowed otherwise"),
		Entry("runbook: offline Plugin step", func() client.Object {
			r := validRunbook("bad-plugin-offline")
			r.Spec.Offline = true
			r.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionPlugin,
				Plugin: &kur8iov1alpha1.PluginAction{Plugin: pluginCilium, Action: "Fix"}}
			return r
		}(), "an offline runbook may only have node-side steps"),
		Entry("runbook: RestartStaticPod without its parameters", func() client.Object {
			r := validRunbook("bad-static-pod")
			r.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartStaticPod}
			return r
		}(), "restartStaticPod is required for type RestartStaticPod and not allowed otherwise"),
		Entry("runbook: RestartStaticPod of a component not on the list", func() client.Object {
			r := validRunbook("bad-static-pod-other")
			r.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartStaticPod,
				RestartStaticPod: &kur8iov1alpha1.RestartStaticPodAction{Component: "cloud-controller-manager"}}
			return r
		}(), "supported values"),
		Entry("runbook: offline EtcdDefragment", func() client.Object {
			r := validRunbook("bad-offline-defrag")
			r.Spec.Offline = true
			r.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionEtcdDefragment}
			return r
		}(), "not EtcdDefragment"),
		Entry("runbook: freeMemory on another type", func() client.Object {
			r := validRunbook("bad-free-memory")
			r.Spec.Steps[0].Action.FreeMemory = &kur8iov1alpha1.FreeMemoryAction{MaxPods: 1}
			return r
		}(), "freeMemory is only allowed for type FreeMemory"),
		Entry("runbook: expandPVC parameters on another type", func() client.Object {
			r := validRunbook("bad-expand-pvc")
			r.Spec.Steps[0].Action.ExpandPVC = &kur8iov1alpha1.ExpandPVCAction{PastCap: true}
			return r
		}(), "expandPVC is only allowed for type ExpandPVC"),
		Entry("runbook: FreeMemory maxPods over 5", func() client.Object {
			r := validRunbook("bad-free-memory-max")
			r.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionFreeMemory,
				FreeMemory: &kur8iov1alpha1.FreeMemoryAction{MaxPods: 6}}
			return r
		}(), "should be less than or equal to 5"),
		Entry("runbook: offline with a pod step", func() client.Object {
			r := validRunbook("bad-offline-pod")
			r.Spec.Offline = true
			r.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartPod,
				RestartPod: &kur8iov1alpha1.RestartPodAction{Namespace: "kube-system",
					LabelSelector: metav1.LabelSelector{MatchLabels: map[string]string{"a": "b"}}}}
			return r
		}(), "an offline runbook may only have node-side steps"),
		Entry("runbook: Cordon with risk low", func() client.Object {
			r := validRunbook("bad-cordon-risk")
			r.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionCordon}
			return r
		}(), "a runbook with a Cordon or Drain step must have risk high"),
		Entry("runbook: RolloutRestart without parameters", func() client.Object {
			r := validRunbook("bad-rollout")
			r.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRolloutRestart}
			return r
		}(), "rolloutRestart is required for type RolloutRestart"),
		Entry("runbook: parameters of another type", func() client.Object {
			r := validRunbook("bad-params")
			r.Spec.Steps[0].Action.Drain = &kur8iov1alpha1.DrainAction{}
			return r
		}(), "drain is only allowed for type Drain"),
		Entry("runbook: unknown action type", func() client.Object {
			r := validRunbook("bad-action")
			r.Spec.Steps[0].Action = kur8iov1alpha1.Action{Type: "RunShell"}
			return r
		}(), "spec.steps[0].action.type"),
		Entry("runbook: unit that is not a service", func() client.Object {
			r := validRunbook("bad-svc")
			r.Spec.Steps[0].Action.RestartSystemdUnit.Unit = "kubelet; reboot"
			return r
		}(), "spec.steps[0].action.restartSystemdUnit.unit"),
		Entry("runbook: no steps", func() client.Object {
			r := validRunbook("bad-steps")
			r.Spec.Steps = nil
			return r
		}(), "spec.steps"),
		Entry("incident: bad fingerprint", func() client.Object {
			i := validIncident("bad-fp")
			i.Spec.Fingerprint = "NOT-HEX"
			return i
		}(), "spec.fingerprint"),
		Entry("policy: wrong name", func() client.Object {
			p := validPolicy()
			p.Name = otherName
			return p
		}(), "the Policy must be named cluster"),
		Entry("policy: incidentRetention shorter than the longest cooldown", func() client.Object {
			p := validPolicy()
			p.Spec.IncidentRetention = &metav1.Duration{Duration: 167 * time.Hour}
			return p
		}(), "incidentRetention must be 0s or at least 168h"),
		Entry("policy: bad plugin name", func() client.Object {
			p := validPolicy()
			p.Spec.Plugins = []kur8iov1alpha1.PluginPolicy{{Name: "Cilium_1"}}
			return p
		}(), "spec.plugins[0].name"),
	)

	It("applies defaults", func() {
		c := validCheck("defaults")
		r := validRunbook("defaults")
		p := validPolicy()
		for _, o := range []client.Object{c, r, p} {
			Expect(k8sClient.Create(ctx, o)).To(Succeed())
			DeferCleanup(k8sClient.Delete, ctx, o)
		}
		Expect(c.Spec.Interval.Duration).To(Equal(30 * time.Second))
		Expect(c.Spec.Source.Node.Timeout.Duration).To(Equal(5 * time.Second))
		Expect(r.Spec.Cooldown.Duration).To(Equal(30 * time.Minute))
		Expect(r.Spec.Steps[0].Timeout.Duration).To(Equal(5 * time.Minute))
		Expect(r.Spec.Verification.Retries).To(Equal(int32(3)))
		Expect(p.Spec.DefaultMode).To(Equal(kur8iov1alpha1.ModeObserve))
		Expect(p.Spec.RateLimits.MaxActionsPerHour).To(Equal(int32(6)))
		Expect(p.Spec.RateLimits.CircuitBreakerFailures).To(Equal(int32(3)))
	})

	It("keeps the incident spec immutable", func() {
		i := validIncident("immutable")
		Expect(k8sClient.Create(ctx, i)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, i)

		i.Spec.CheckRef = otherName
		err := k8sClient.Update(ctx, i)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("spec is immutable"))
	})

	It("lets approval be set once and nothing else change", func() {
		r := validRemediation("approval")
		Expect(k8sClient.Create(ctx, r)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, r)

		changed := r.DeepCopy()
		changed.Spec.RunbookRef = otherName
		err := k8sClient.Update(ctx, changed)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("runbookRef is immutable"))

		changed = r.DeepCopy()
		changed.Spec.NodeName = ""
		err = k8sClient.Update(ctx, changed)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("nodeName is immutable"))

		r.Spec.Approval = kur8iov1alpha1.ApprovalApproved
		Expect(k8sClient.Update(ctx, r)).To(Succeed())

		changed = r.DeepCopy()
		changed.Spec.Approval = kur8iov1alpha1.ApprovalRejected
		err = k8sClient.Update(ctx, changed)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("approval can be set once and not changed"))

		changed = r.DeepCopy()
		changed.Spec.Approval = ""
		err = k8sClient.Update(ctx, changed)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("approval can be set once and not changed"))
	})

	It("lets agents select remediations by node name", func() {
		mine := validRemediation("on-worker-1")
		other := validRemediation("on-worker-2")
		other.Spec.NodeName = "worker-2"
		other.Spec.Target.Name = "worker-2"
		for _, o := range []client.Object{mine, other} {
			Expect(k8sClient.Create(ctx, o)).To(Succeed())
			DeferCleanup(k8sClient.Delete, ctx, o)
		}

		var list kur8iov1alpha1.KuratioRemediationList
		Expect(k8sClient.List(ctx, &list, client.MatchingFields{"spec.nodeName": testNode})).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Name).To(Equal("on-worker-1"))
	})

	It("accepts every sample in config/samples", func() {
		dir := filepath.Join("..", "..", "config", "samples")
		entries, err := os.ReadDir(dir)
		Expect(err).NotTo(HaveOccurred())

		decode := scheme.Codecs.UniversalDeserializer().Decode
		seen := 0
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), "kur8io_") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, e.Name()))
			Expect(err).NotTo(HaveOccurred())
			obj, _, err := decode(data, nil, nil)
			Expect(err).NotTo(HaveOccurred(), e.Name())
			o := obj.(client.Object)
			Expect(k8sClient.Create(ctx, o)).To(Succeed(), e.Name())
			DeferCleanup(k8sClient.Delete, ctx, o)
			seen++
		}
		Expect(seen).To(Equal(5))
	})
})
