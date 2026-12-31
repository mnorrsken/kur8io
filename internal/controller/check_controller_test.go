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
	"context"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus/testutil"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/metrics"
)

func newEngine() *engine.Engine {
	e, err := engine.New()
	Expect(err).NotTo(HaveOccurred())
	return e
}

func ready(conds []metav1.Condition) *metav1.Condition {
	return meta.FindStatusCondition(conds, kur8iov1alpha1.ConditionReady)
}

const (
	stateKey = "state"
	// probeAgentHealth is the Cilium plugin's probe.
	probeAgentHealth = "AgentHealth"
	faultNotOK       = "!result.ok"
	stateBad         = "bad"
	stateGood        = "good"
	kindCM           = "ConfigMap"
	kubeDNS          = "kube-dns"
)

var _ = Describe("Check Controller", func() {
	var (
		ctx context.Context
		clk *clocktesting.FakePassiveClock
		r   *CheckReconciler
	)

	BeforeEach(func() {
		ctx = context.Background()
		clk = clocktesting.NewFakePassiveClock(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))
		r = &CheckReconciler{
			Client:     k8sClient,
			Scheme:     k8sClient.Scheme(),
			APIReader:  k8sClient,
			RESTMapper: k8sClient.RESTMapper(),
			Engine:     newEngine(),
			Clock:      clk,
		}
	})

	reconcileCheck := func(name string) reconcile.Result {
		res, err := r.Reconcile(ctx, reconcile.Request{Name: name})
		Expect(err).NotTo(HaveOccurred())
		return res
	}
	getCheck := func(name string) *kur8iov1alpha1.KuratioCheck {
		var c kur8iov1alpha1.KuratioCheck
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: name}, &c)).To(Succeed())
		return &c
	}

	It("marks a valid node check Ready and does not run it", func() {
		c := validCheck("node-check")
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)

		Expect(reconcileCheck(c.Name).RequeueAfter).To(BeZero())
		got := getCheck(c.Name)
		Expect(ready(got.Status.Conditions).Status).To(Equal(metav1.ConditionTrue))
		Expect(got.Status.LastRunTime).To(BeNil())
	})

	It("reports an expression that does not compile", func() {
		c := validCheck("bad-expr")
		c.Spec.FaultWhen = "object.ok"
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)

		reconcileCheck(c.Name)
		cond := ready(getCheck(c.Name).Status.Conditions)
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Message).To(ContainSubstring("faultWhen"))
		Expect(cond.Message).To(ContainSubstring("undeclared reference to 'object'"))
	})

	It("reports a kind the API server does not serve", func() {
		c := validCheck("bad-kind")
		c.Spec.Source = kur8iov1alpha1.CheckSource{
			Type:       kur8iov1alpha1.SourceKubernetes,
			Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "example.com/v1", Kind: "Nope"},
		}
		c.Spec.FaultWhen = "true"
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)

		reconcileCheck(c.Name)
		cond := ready(getCheck(c.Name).Status.Conditions)
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Message).To(ContainSubstring("is not served"))
	})

	It("runs a Kubernetes check on its interval and keeps incidents in step", func() {
		ns := &corev1.Namespace{Name: "check-run"}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		bad := &corev1.ConfigMap{Name: stateBad, Namespace: ns.Name,
			Data: map[string]string{stateKey: stateBad}}
		good := &corev1.ConfigMap{Name: stateGood, Namespace: ns.Name,
			Data: map[string]string{stateKey: stateGood}}
		Expect(k8sClient.Create(ctx, bad)).To(Succeed())
		Expect(k8sClient.Create(ctx, good)).To(Succeed())

		c := &kur8iov1alpha1.KuratioCheck{
			Name: "configmap-state",
			Spec: kur8iov1alpha1.CheckSpec{
				Domain: testDomain,
				Source: kur8iov1alpha1.CheckSource{
					Type:       kur8iov1alpha1.SourceKubernetes,
					Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: kindCM, Namespace: ns.Name},
				},
				Interval:  dur(30 * time.Second),
				FaultWhen: "object.?data.?state.orValue('') == 'bad'",
				Evidence:  []kur8iov1alpha1.EvidenceRule{{Name: stateKey, Expression: "object.data.state"}},
			},
		}
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)

		By("the first run creates an incident for the bad object only")
		runs := metrics.CheckRuns.WithLabelValues(c.Name, string(kur8iov1alpha1.CheckFault))
		Expect(reconcileCheck(c.Name).RequeueAfter).To(Equal(30 * time.Second))
		Expect(testutil.ToFloat64(runs)).To(Equal(1.0))
		got := getCheck(c.Name)
		Expect(got.Status.LastResult).To(Equal(kur8iov1alpha1.CheckFault))
		Expect(got.Status.LastRunTime.Time).To(BeTemporally("==", clk.Now()))

		var list kur8iov1alpha1.KuratioIncidentList
		Eventually(func() int {
			Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: c.Name})).To(Succeed())
			return len(list.Items)
		}).Should(Equal(1))
		inc := list.Items[0]
		DeferCleanup(k8sClient.Delete, ctx, &inc)
		Expect(inc.Spec.Target).To(Equal(kur8iov1alpha1.Target{Kind: kindCM, Namespace: ns.Name, Name: stateBad}))
		Expect(inc.Status.FaultPresent).To(BeTrue())
		Expect(inc.Status.Phase).To(Equal(kur8iov1alpha1.IncidentDetected))
		Expect(inc.Status.Evidence).To(ConsistOf(kur8iov1alpha1.EvidenceEntry{Name: stateKey, Value: stateBad}))

		By("a reconcile before the interval does not run it again")
		clk.SetTime(clk.Now().Add(10 * time.Second))
		Expect(reconcileCheck(c.Name).RequeueAfter).To(Equal(20 * time.Second))

		By("after the fix and the interval, the incident is no longer faulty")
		bad.Data[stateKey] = stateGood
		Expect(k8sClient.Update(ctx, bad)).To(Succeed())
		clk.SetTime(clk.Now().Add(20 * time.Second))
		reconcileCheck(c.Name)
		Expect(getCheck(c.Name).Status.LastResult).To(Equal(kur8iov1alpha1.CheckPass))
		Eventually(func() bool {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(&inc), &inc)).To(Succeed())
			return inc.Status.FaultPresent
		}).Should(BeFalse())
		Expect(inc.Status.LastCheckedTime.Time).To(BeTemporally("==", clk.Now()))
	})

	It("probes each ready endpoint of an Endpoints check by its own address", func() {
		ns := &corev1.Namespace{Name: "check-endpoints"}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		dnsPort, metricsPort := dnsName, "metrics"
		port53, port9153 := int32(53), int32(9153)
		udp := corev1.ProtocolUDP
		yes, no := true, false
		nodeA, nodeB := "node-a", "node-b"
		pod := func(name string) *corev1.ObjectReference {
			return &corev1.ObjectReference{Kind: kindPod, Namespace: ns.Name, Name: name}
		}
		slice := &discoveryv1.EndpointSlice{
			Name: "kube-dns-1", Namespace: ns.Name,
			Labels:      map[string]string{discoveryv1.LabelServiceName: kubeDNS},
			AddressType: discoveryv1.AddressTypeIPv4,
			Ports: []discoveryv1.EndpointPort{
				{Name: &metricsPort, Port: &port9153},
				{Name: &dnsPort, Port: &port53, Protocol: &udp},
			},
			Endpoints: []discoveryv1.Endpoint{
				{Addresses: []string{"10.0.0.1"}, NodeName: &nodeA, TargetRef: pod("coredns-a")},
				{Addresses: []string{"10.0.0.2"}, NodeName: &nodeB, TargetRef: pod("coredns-b")},
				{Addresses: []string{"10.0.0.3"}, TargetRef: pod("coredns-starting"),
					Conditions: discoveryv1.EndpointConditions{Ready: &no}},
				{Addresses: []string{"10.0.0.4"}, TargetRef: pod("coredns-leaving"),
					Conditions: discoveryv1.EndpointConditions{Ready: &yes, Terminating: &yes}},
			},
		}
		Expect(k8sClient.Create(ctx, slice)).To(Succeed())

		var probed []string
		var mu sync.Mutex
		r.ProbeEndpoint = func(_ context.Context, address string, isUDP bool, src *kur8iov1alpha1.EndpointsSource) map[string]any {
			mu.Lock()
			probed = append(probed, address)
			mu.Unlock()
			Expect(isUDP).To(BeTrue())
			Expect(src.DNSNames).To(Equal([]string{"kubernetes.default.svc.cluster.local."}))
			answered := address != "10.0.0.2:53"
			return map[string]any{"address": address, "reachable": true, "ok": answered,
				"lookups": []any{map[string]any{"answered": answered}}}
		}

		c := &kur8iov1alpha1.KuratioCheck{
			Name: "coredns-answers",
			Spec: kur8iov1alpha1.CheckSpec{
				Domain: testDomain,
				Source: kur8iov1alpha1.CheckSource{
					Type: kur8iov1alpha1.SourceEndpoints,
					Endpoints: &kur8iov1alpha1.EndpointsSource{Namespace: ns.Name, Name: kubeDNS, Port: dnsPort,
						Probe: kur8iov1alpha1.EndpointProbeDNS, DNSNames: []string{"kubernetes.default.svc.cluster.local."}},
				},
				Interval:  dur(30 * time.Second),
				Variables: []kur8iov1alpha1.CheckVariable{{Name: "first", Expression: "result.lookups[0]"}, {Name: "on", Expression: "result.node"}},
				FaultWhen: "result.reachable && !variables.first.answered",
				Evidence: []kur8iov1alpha1.EvidenceRule{
					{Name: "node", Expression: "variables.on"},
					{Name: keyEndpoint, Expression: "result.address"},
				},
			},
		}
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)

		Expect(reconcileCheck(c.Name).RequeueAfter).To(Equal(30 * time.Second))
		Expect(ready(getCheck(c.Name).Status.Conditions).Status).To(Equal(metav1.ConditionTrue))
		Expect(getCheck(c.Name).Status.LastResult).To(Equal(kur8iov1alpha1.CheckFault))
		Expect(probed).To(ConsistOf("10.0.0.1:53", "10.0.0.2:53"))

		var list kur8iov1alpha1.KuratioIncidentList
		Eventually(func() int {
			Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: c.Name})).To(Succeed())
			return len(list.Items)
		}).Should(Equal(1))
		inc := list.Items[0]
		DeferCleanup(k8sClient.Delete, ctx, &inc)
		Expect(inc.Spec.Target).To(Equal(kur8iov1alpha1.Target{Kind: kindPod, Namespace: ns.Name, Name: "coredns-b"}))
		Expect(inc.Spec.NodeName).To(Equal(nodeB))
		Expect(inc.Status.Evidence).To(ConsistOf(
			kur8iov1alpha1.EvidenceEntry{Name: "node", Value: nodeB},
			kur8iov1alpha1.EvidenceEntry{Name: keyEndpoint, Value: "10.0.0.2:53"}))

		By("once the pod is gone from the slice, its incident is no longer faulty")
		slice.Endpoints = slice.Endpoints[:1]
		Expect(k8sClient.Update(ctx, slice)).To(Succeed())
		clk.SetTime(clk.Now().Add(30 * time.Second))
		reconcileCheck(c.Name)
		Expect(getCheck(c.Name).Status.LastResult).To(Equal(kur8iov1alpha1.CheckPass))
		Eventually(func() bool {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(&inc), &inc)).To(Succeed())
			return inc.Status.FaultPresent
		}).Should(BeFalse())
	})

	It("gives a Lease's incident the holder's node, from nodeName, and knows now", func() {
		ns := &corev1.Namespace{Name: "check-lease"}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		holder := "cp-2_0f1e2d3c"
		renewed := metav1.NewMicroTime(clk.Now().Add(-2 * time.Minute))
		lease := &coordinationv1.Lease{Name: "kube-scheduler", Namespace: ns.Name,
			Spec: coordinationv1.LeaseSpec{HolderIdentity: &holder, RenewTime: &renewed}}
		Expect(k8sClient.Create(ctx, lease)).To(Succeed())
		fresh := metav1.NewMicroTime(clk.Now())
		Expect(k8sClient.Create(ctx, &coordinationv1.Lease{Name: "kube-controller-manager", Namespace: ns.Name,
			Spec: coordinationv1.LeaseSpec{HolderIdentity: &holder, RenewTime: &fresh}})).To(Succeed())

		c := &kur8iov1alpha1.KuratioCheck{
			Name: "lease-stale",
			Spec: kur8iov1alpha1.CheckSpec{
				Domain: testDomain,
				Source: kur8iov1alpha1.CheckSource{
					Type: kur8iov1alpha1.SourceKubernetes,
					Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "coordination.k8s.io/v1", Kind: "Lease",
						Namespace: ns.Name, NodeName: "object.spec.holderIdentity.split('_')[0]"},
				},
				FaultWhen: "now - timestamp(object.spec.renewTime) > duration('1m')",
			},
		}
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)

		reconcileCheck(c.Name)
		Expect(getCheck(c.Name).Status.LastResult).To(Equal(kur8iov1alpha1.CheckFault))
		var list kur8iov1alpha1.KuratioIncidentList
		Eventually(func() int {
			Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: c.Name})).To(Succeed())
			return len(list.Items)
		}).Should(Equal(1))
		DeferCleanup(k8sClient.Delete, ctx, &list.Items[0])
		Expect(list.Items[0].Spec.Target.Name).To(Equal("kube-scheduler"))
		Expect(list.Items[0].Spec.NodeName).To(Equal(cpPeer))
	})

	It("counts the Events about one object toward one incident on it, with involvedObject", func() {
		ns := &corev1.Namespace{Name: "check-events"}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		event := func(name, pod string, ago time.Duration) {
			at := metav1.NewTime(clk.Now().Add(-ago))
			Expect(k8sClient.Create(ctx, &corev1.Event{Name: name, Namespace: ns.Name,
				InvolvedObject: corev1.ObjectReference{APIVersion: "v1", Kind: kindPod, Namespace: ns.Name, Name: pod},
				Reason:         "FailedCreatePodSandBox", Message: "failed to setup network for sandbox " + name,
				Source:         corev1.EventSource{Component: "kubelet", Host: "w1"},
				FirstTimestamp: at, LastTimestamp: at, Count: 1, Type: corev1.EventTypeWarning})).To(Succeed())
		}
		// web-1: an old try and a recent one. web-2: only an old one.
		event("web-1.a", "web-1", 20*time.Minute)
		event("web-1.b", "web-1", time.Minute)
		event("web-2.a", "web-2", 20*time.Minute)

		c := &kur8iov1alpha1.KuratioCheck{
			Name: "sandbox-events",
			Spec: kur8iov1alpha1.CheckSpec{
				Domain: testDomain,
				Source: kur8iov1alpha1.CheckSource{
					Type: kur8iov1alpha1.SourceKubernetes,
					Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: "Event", Namespace: ns.Name,
						FieldSelector: "reason=FailedCreatePodSandBox", InvolvedObject: true},
				},
				FaultWhen: "now - timestamp(object.lastTimestamp) < duration('5m')",
			},
		}
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)

		reconcileCheck(c.Name)
		Expect(getCheck(c.Name).Status.LastResult).To(Equal(kur8iov1alpha1.CheckFault))
		var list kur8iov1alpha1.KuratioIncidentList
		Eventually(func() int {
			Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: c.Name})).To(Succeed())
			return len(list.Items)
		}).Should(Equal(1))
		DeferCleanup(k8sClient.Delete, ctx, &list.Items[0])
		Expect(list.Items[0].Spec.Target).To(Equal(kur8iov1alpha1.Target{Kind: kindPod, Namespace: ns.Name, Name: "web-1"}))
		Expect(list.Items[0].Spec.NodeName).To(Equal("w1"))
	})

	It("gives the live object an Event is about as involved, with getInvolvedObject", func() {
		ns := &corev1.Namespace{Name: "check-involved"}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		pod := func(name string) *corev1.Pod {
			p := &corev1.Pod{Name: name, Namespace: ns.Name, Labels: map[string]string{"tier": "db"},
				Spec: corev1.PodSpec{NodeName: "w1", Containers: []corev1.Container{{Name: "c", Image: "db:1"}}}}
			Expect(k8sClient.Create(ctx, p)).To(Succeed())
			return p
		}
		event := func(name, pod string, uid types.UID) {
			at := metav1.NewTime(clk.Now().Add(-time.Minute))
			Expect(k8sClient.Create(ctx, &corev1.Event{Name: name, Namespace: ns.Name,
				InvolvedObject: corev1.ObjectReference{APIVersion: "v1", Kind: kindPod, Namespace: ns.Name, Name: pod,
					UID: uid},
				Reason: "Unhealthy", Message: "Readiness probe failed",
				Source: corev1.EventSource{Component: componentKubelet, Host: "w1"}, FirstTimestamp: at, LastTimestamp: at,
				Count: 1, Type: corev1.EventTypeWarning})).To(Succeed())
		}
		// db-0: the pod the Event is about. db-1: replaced since, another
		// UID. db-2: gone.
		db0, _ := pod("db-0"), pod("db-1")
		event("db-0.a", "db-0", db0.UID)
		event("db-1.a", "db-1", "old-uid")
		event("db-2.a", "db-2", "gone-uid")

		c := &kur8iov1alpha1.KuratioCheck{
			Name: "involved-events",
			Spec: kur8iov1alpha1.CheckSpec{
				Domain: testDomain,
				Source: kur8iov1alpha1.CheckSource{
					Type: kur8iov1alpha1.SourceKubernetes,
					Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: kindEvent, Namespace: ns.Name,
						FieldSelector: "reason=Unhealthy", InvolvedObject: true, GetInvolvedObject: true},
				},
				FaultWhen: "involved.?metadata.?labels.?tier.orValue('') == 'db'",
				Evidence:  []kur8iov1alpha1.EvidenceRule{{Name: keyImage, Expression: "involved.spec.containers[0].image"}},
			},
		}
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)

		reconcileCheck(c.Name)
		Expect(getCheck(c.Name).Status.LastResult).To(Equal(kur8iov1alpha1.CheckFault))
		var list kur8iov1alpha1.KuratioIncidentList
		Eventually(func() int {
			Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: c.Name})).To(Succeed())
			return len(list.Items)
		}).Should(Equal(1))
		DeferCleanup(k8sClient.Delete, ctx, &list.Items[0])
		Expect(list.Items[0].Spec.Target).To(Equal(kur8iov1alpha1.Target{Kind: kindPod, Namespace: ns.Name, Name: "db-0"}))
		Expect(list.Items[0].Status.Evidence).To(ContainElement(kur8iov1alpha1.EvidenceEntry{Name: keyImage, Value: "db:1"}))
	})

	It("says whether a node agent found a check's plugin probe", func() {
		c := &kur8iov1alpha1.KuratioCheck{
			Name: "plugin-probe",
			Spec: kur8iov1alpha1.CheckSpec{
				Domain: testDomain,
				Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourcePlugin,
					Plugin: &kur8iov1alpha1.PluginSource{Plugin: pluginCilium, Probe: probeAgentHealth}},
				FaultWhen: faultNotOK,
			},
		}
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)
		pluginsCond := func() *metav1.Condition {
			reconcileCheck(c.Name)
			return meta.FindStatusCondition(getCheck(c.Name).Status.Conditions, kur8iov1alpha1.ConditionPlugins)
		}

		pol := &kur8iov1alpha1.KuratioPolicy{Name: kur8iov1alpha1.PolicyName}
		Expect(k8sClient.Create(ctx, pol)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, pol)
		cond := pluginsCond()
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Message).To(ContainSubstring("spec.plugins"))
		// A plugin is not needed to be Ready: its DaemonSet may start later.
		Expect(ready(getCheck(c.Name).Status.Conditions).Status).To(Equal(metav1.ConditionTrue))

		pol.Spec.Plugins = []kur8iov1alpha1.PluginPolicy{{Name: "cilium"}}
		Expect(k8sClient.Update(ctx, pol)).To(Succeed())
		Expect(pluginsCond().Message).To(ContainSubstring("no node agent has found"))

		pol.Status.Plugins = []kur8iov1alpha1.PluginStatus{{Name: "cilium", Node: "w1", Version: "v0.3.0",
			APIVersion: "v1alpha1", Probes: []kur8iov1alpha1.PluginCall{probeAgentHealth}}}
		Expect(k8sClient.Status().Update(ctx, pol)).To(Succeed())
		Expect(pluginsCond().Status).To(Equal(metav1.ConditionTrue))
	})

	It("aggregates: one incident for all matching objects, on the target it names", func() {
		ns := &corev1.Namespace{Name: "check-aggregate"}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		for _, cm := range []struct{ name, state string }{{"a", stateBad}, {"b", stateBad}, {"c", stateGood}, {"skip", stateBad}} {
			Expect(k8sClient.Create(ctx, &corev1.ConfigMap{Name: cm.name, Namespace: ns.Name,
				Data: map[string]string{stateKey: cm.state}})).To(Succeed())
		}
		target := kur8iov1alpha1.Target{Kind: "Lease", Namespace: ns.Name, Name: "owner"}
		c := &kur8iov1alpha1.KuratioCheck{
			Name: "configmaps-aggregate",
			Spec: kur8iov1alpha1.CheckSpec{
				Domain: testDomain,
				Source: kur8iov1alpha1.CheckSource{
					Type: kur8iov1alpha1.SourceKubernetes,
					Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: kindCM, Namespace: ns.Name,
						FieldSelector: "metadata.name!=skip",
						Aggregate:     &kur8iov1alpha1.AggregateTarget{APIVersion: "coordination.k8s.io/v1", Target: target}},
				},
				FaultWhen: "objects.exists(o, o.?data.?state.orValue('') == 'bad')",
				Evidence: []kur8iov1alpha1.EvidenceRule{{Name: "bad",
					Expression: "string(objects.filter(o, o.?data.?state.orValue('') == 'bad').size())"}},
			},
		}
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)

		reconcileCheck(c.Name)
		got := getCheck(c.Name)
		Expect(ready(got.Status.Conditions).Status).To(Equal(metav1.ConditionTrue))
		Expect(got.Status.LastResult).To(Equal(kur8iov1alpha1.CheckFault))
		var list kur8iov1alpha1.KuratioIncidentList
		Eventually(func() int {
			Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: c.Name})).To(Succeed())
			return len(list.Items)
		}).Should(Equal(1))
		inc := list.Items[0]
		DeferCleanup(k8sClient.Delete, ctx, &inc)
		Expect(inc.Spec.Target).To(Equal(target))
		// The field selector leaves skip out.
		Expect(inc.Status.Evidence).To(ConsistOf(kur8iov1alpha1.EvidenceEntry{Name: "bad", Value: "2"}))

		By("with every object fixed, the one incident clears")
		for _, name := range []string{"a", "b"} {
			cm := &corev1.ConfigMap{}
			Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns.Name, Name: name}, cm)).To(Succeed())
			cm.Data[stateKey] = stateGood
			Expect(k8sClient.Update(ctx, cm)).To(Succeed())
		}
		clk.SetTime(clk.Now().Add(time.Minute))
		reconcileCheck(c.Name)
		Expect(getCheck(c.Name).Status.LastResult).To(Equal(kur8iov1alpha1.CheckPass))
		Eventually(func() bool {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(&inc), &inc)).To(Succeed())
			return inc.Status.FaultPresent
		}).Should(BeFalse())
	})

	It("shares variables between faultWhen, nodeName and evidence, one value for each object", func() {
		ns := &corev1.Namespace{Name: "check-variables"}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		for name, state := range map[string]string{"a": stateBad, "b": stateGood, "c": stateBad} {
			Expect(k8sClient.Create(ctx, &corev1.ConfigMap{Name: name, Namespace: ns.Name,
				Data: map[string]string{stateKey: state}})).To(Succeed())
		}
		c := &kur8iov1alpha1.KuratioCheck{
			Name: "with-variables",
			Spec: kur8iov1alpha1.CheckSpec{
				Domain: testDomain,
				Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceKubernetes,
					Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: kindCM, Namespace: ns.Name,
						FieldSelector: "metadata.name!=kube-root-ca.crt", NodeName: "'node-' + variables.id"}},
				Variables: []kur8iov1alpha1.CheckVariable{
					{Name: "id", Expression: "object.metadata.name"},
					{Name: "faulty", Expression: "[variables.id].filter(n, object.data.state == 'bad')"},
				},
				FaultWhen: "size(variables.faulty) > 0",
				Evidence:  []kur8iov1alpha1.EvidenceRule{{Name: "names", Expression: "variables.faulty.join(', ')"}},
			},
		}
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)
		DeferCleanup(func() {
			Expect(k8sClient.DeleteAllOf(ctx, &kur8iov1alpha1.KuratioIncident{},
				client.MatchingLabels{incident.LabelCheck: c.Name})).To(Succeed())
		})
		reconcileCheck(c.Name)
		Expect(getCheck(c.Name).Status.LastResult).To(Equal(kur8iov1alpha1.CheckFault))
		var list kur8iov1alpha1.KuratioIncidentList
		Eventually(func() map[string]string {
			Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: c.Name})).To(Succeed())
			got := map[string]string{}
			for _, inc := range list.Items {
				got[inc.Spec.Target.Name] = inc.Spec.NodeName + " " + inc.Status.Evidence[0].Value
			}
			return got
		}).Should(Equal(map[string]string{"a": "node-a a", "c": "node-c c"}))

		By("an error in a variable is an error of the check, not a pass")
		c = getCheck(c.Name)
		c.Spec.Variables[1].Expression = "[object.data.nope]"
		Expect(k8sClient.Update(ctx, c)).To(Succeed())
		clk.SetTime(clk.Now().Add(10 * time.Minute))
		reconcileCheck(c.Name)
		Expect(getCheck(c.Name).Status.LastResult).To(Equal(kur8iov1alpha1.CheckError))

		By("a variable that reads a later one is reported by its name")
		c = getCheck(c.Name)
		c.Spec.Variables[0].Expression = "size(variables.faulty)"
		Expect(k8sClient.Update(ctx, c)).To(Succeed())
		reconcileCheck(c.Name)
		Expect(ready(getCheck(c.Name).Status.Conditions).Message).To(And(ContainSubstring("variable id"),
			ContainSubstring("undeclared reference to 'variables'")))

		By("a name must be one that CEL can read")
		c = getCheck(c.Name)
		c.Spec.Variables[0].Name = "not-a-name"
		Expect(k8sClient.Update(ctx, c)).NotTo(Succeed())
	})

	It("aggregates only the objects that where keeps", func() {
		ns := &corev1.Namespace{Name: "check-aggregate-where"}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		for _, name := range []string{"a", "b", "c"} {
			Expect(k8sClient.Create(ctx, &corev1.ConfigMap{Name: name, Namespace: ns.Name})).To(Succeed())
		}
		agg := &kur8iov1alpha1.AggregateTarget{APIVersion: "v1", Kind: "Namespace", Name: ns.Name,
			Where: "object.metadata.name != 'b' && now > timestamp('2020-01-01T00:00:00Z')"}
		c := &kur8iov1alpha1.KuratioCheck{
			Name: "aggregate-where",
			Spec: kur8iov1alpha1.CheckSpec{
				Domain: testDomain,
				Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceKubernetes,
					Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: kindCM, Namespace: ns.Name,
						FieldSelector: "metadata.name!=kube-root-ca.crt", Aggregate: agg}},
				FaultWhen: "objects.map(o, o.metadata.name).join(',') == 'a,c'",
			},
		}
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)
		DeferCleanup(func() {
			Expect(k8sClient.DeleteAllOf(ctx, &kur8iov1alpha1.KuratioIncident{},
				client.MatchingLabels{incident.LabelCheck: c.Name})).To(Succeed())
		})
		reconcileCheck(c.Name)
		Expect(getCheck(c.Name).Status.LastResult).To(Equal(kur8iov1alpha1.CheckFault))

		By("a where that fails on an object is an error, not a pass")
		c = getCheck(c.Name)
		c.Spec.Source.Kubernetes.Aggregate.Where = "object.data.state == 'bad'"
		Expect(k8sClient.Update(ctx, c)).To(Succeed())
		clk.SetTime(clk.Now().Add(10 * time.Minute))
		reconcileCheck(c.Name)
		Expect(getCheck(c.Name).Status.LastResult).To(Equal(kur8iov1alpha1.CheckError))

		By("a where that does not compile is reported")
		c = getCheck(c.Name)
		c.Spec.Source.Kubernetes.Aggregate.Where = "objects.size() > 0"
		Expect(k8sClient.Update(ctx, c)).To(Succeed())
		reconcileCheck(c.Name)
		Expect(ready(getCheck(c.Name).Status.Conditions).Message).To(ContainSubstring("aggregate.where"))
	})

	It("reports a field selector that does not parse, and object in an aggregate", func() {
		c := &kur8iov1alpha1.KuratioCheck{
			Name: "bad-aggregate",
			Spec: kur8iov1alpha1.CheckSpec{
				Domain: testDomain,
				Source: kur8iov1alpha1.CheckSource{
					Type: kur8iov1alpha1.SourceKubernetes,
					Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: kindCM, FieldSelector: "a=b=c",
						Aggregate: &kur8iov1alpha1.AggregateTarget{APIVersion: "v1", Kind: "Namespace",
							Name: metav1.NamespaceDefault}},
				},
				FaultWhen: "object.ok",
			},
		}
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)
		reconcileCheck(c.Name)
		msg := ready(getCheck(c.Name).Status.Conditions).Message
		Expect(msg).To(ContainSubstring("source.kubernetes.fieldSelector"))
		Expect(msg).To(ContainSubstring("undeclared reference to 'object'"))
	})

	It("reports a nodeName expression that does not compile", func() {
		c := &kur8iov1alpha1.KuratioCheck{
			Name: "bad-node-name",
			Spec: kur8iov1alpha1.CheckSpec{
				Domain: testDomain,
				Source: kur8iov1alpha1.CheckSource{
					Type: kur8iov1alpha1.SourceKubernetes,
					Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: kindCM,
						NodeName: "object.spec.("},
				},
				FaultWhen: "1 == 1",
			},
		}
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)
		reconcileCheck(c.Name)
		Expect(ready(getCheck(c.Name).Status.Conditions).Message).To(ContainSubstring("source.kubernetes.nodeName"))
	})

	It("counts an expression that fails on an object as an error, not a fault", func() {
		ns := &corev1.Namespace{Name: "check-error"}
		Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		Expect(k8sClient.Create(ctx, &corev1.ConfigMap{
			Name: "no-data", Namespace: ns.Name})).To(Succeed())

		c := &kur8iov1alpha1.KuratioCheck{
			Name: "missing-field",
			Spec: kur8iov1alpha1.CheckSpec{
				Domain: testDomain,
				Source: kur8iov1alpha1.CheckSource{
					Type:       kur8iov1alpha1.SourceKubernetes,
					Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: kindCM, Namespace: ns.Name},
				},
				FaultWhen: "object.data.state == 'bad'",
			},
		}
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)

		reconcileCheck(c.Name)
		Expect(getCheck(c.Name).Status.LastResult).To(Equal(kur8iov1alpha1.CheckError))
		Expect(testutil.ToFloat64(metrics.CheckEvaluationErrors.WithLabelValues(c.Name))).To(Equal(1.0))
		var list kur8iov1alpha1.KuratioIncidentList
		Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: c.Name})).To(Succeed())
		Expect(list.Items).To(BeEmpty())
	})
})
