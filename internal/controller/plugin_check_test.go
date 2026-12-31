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
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/events"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/actions"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/pluginclient"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

const (
	storePlugin  = "store"
	storeProbe   = "Daemons"
	storeAction  = "RestartDaemon"
	storeNS      = "store-system"
	kindDeploy   = "Deployment"
	clusterNode  = "cp-1"
	storeDaemon1 = "osd-1"
	storeDaemon2 = "osd-2"
	// fieldNode is the node field of a plugin target.
	fieldNode = "node"
	// evDaemon is a daemon's field and evidence.
	evDaemon = "daemon"
)

// storeFake is a cluster plugin whose probe lists daemons, each up or not.
type storeFake struct {
	mu    sync.Mutex
	up    map[string]bool
	fail  bool
	acted []string
}

func (f *storeFake) plugin() *sdk.Plugin {
	return &sdk.Plugin{Name: storePlugin, Version: "0.1.0",
		Probes: []sdk.Probe{{Name: storeProbe, Run: func(_ context.Context, req sdk.ProbeRequest) (sdk.Result, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.fail {
				return sdk.Result{}, errors.New("backend unreachable")
			}
			var targets []any
			for _, name := range []string{storeDaemon1, storeDaemon2} {
				if up, ok := f.up[name]; ok {
					targets = append(targets, map[string]any{keyKind: kindDeploy, keyNamespace: storeNS, keyName: name,
						fieldNode: "w-" + name, "up": up, "asked": req.Node})
				}
			}
			return sdk.Result{OK: true, Values: map[string]any{"targets": targets}}, nil
		}}},
		Actions: []sdk.Action{{Name: storeAction, Risk: sdk.RiskLow, DryRun: true,
			Run: func(_ context.Context, req sdk.ActRequest) (string, error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				if !req.DryRun {
					f.acted = append(f.acted, req.Target.Name)
				}
				return "restarted " + req.Target.Name, nil
			}}},
	}
}

func (f *storeFake) set(up map[string]bool, fail bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.up, f.fail = up, fail
}

// serveCluster serves p in a temporary directory until the spec ends. A
// Ginkgo spec is not a testing.TB, so plugintest.Serve does not fit.
func serveCluster(p *sdk.Plugin) string {
	GinkgoHelper()
	dir, err := os.MkdirTemp("", "kc")
	Expect(err).NotTo(HaveOccurred())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sdk.Serve(ctx, p, dir) }()
	DeferCleanup(func() {
		cancel()
		Expect(<-done).To(Succeed())
		_ = os.RemoveAll(dir)
	})
	Eventually(func() error { _, err := os.Stat(sdk.SocketPath(dir, p.Name)); return err }).Should(Succeed())
	return dir
}

var _ = Describe("Cluster plugins", func() {
	ctx := context.Background()

	It("runs a cluster plugin's probe in the controller, one incident per target", func() {
		fake := &storeFake{}
		dir := serveCluster(fake.plugin())
		reg := &pluginclient.Registry{Dir: dir, NodeName: clusterNode, Scope: kur8iov1alpha1.PluginScopeCluster}
		DeferCleanup(reg.Close)
		r := &CheckReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient,
			RESTMapper: k8sClient.RESTMapper(), Engine: newEngine(), Clock: clocktesting.NewFakePassiveClock(testT0),
			Plugins: reg}

		pol := validPolicy()
		pol.Spec.Plugins = []kur8iov1alpha1.PluginPolicy{{Name: storePlugin}}
		create(ctx, pol)
		chk := &kur8iov1alpha1.KuratioCheck{Name: "store-daemons", Spec: kur8iov1alpha1.CheckSpec{
			Domain: testDomain, Interval: dur(time.Minute),
			Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourcePlugin, Plugin: &kur8iov1alpha1.PluginSource{
				Plugin: storePlugin, Probe: storeProbe, Scope: kur8iov1alpha1.PluginScopeCluster}},
			FaultWhen: "!result.up && result.asked == ''",
			Evidence:  []kur8iov1alpha1.EvidenceRule{{Name: evDaemon, Expression: "result.name"}},
		}}
		create(ctx, chk)
		incidents := func() []kur8iov1alpha1.KuratioIncident {
			GinkgoHelper()
			_, err := r.Reconcile(ctx, reconcile.Request{Name: chk.Name})
			Expect(err).NotTo(HaveOccurred())
			var list kur8iov1alpha1.KuratioIncidentList
			Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: chk.Name})).To(Succeed())
			for i := range list.Items {
				DeferCleanup(func(ctx context.Context) { _ = k8sClient.Delete(ctx, &list.Items[i]) })
			}
			return list.Items
		}
		lastResult := func() kur8iov1alpha1.CheckResult {
			GinkgoHelper()
			var c kur8iov1alpha1.KuratioCheck
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(chk), &c)).To(Succeed())
			return c.Status.LastResult
		}
		// The interval is not over after a run: change the spec to run again.
		again := func() {
			GinkgoHelper()
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(chk), chk)).To(Succeed())
			chk.Spec.Interval = dur(chk.Spec.Interval.Duration + time.Second)
			Expect(k8sClient.Update(ctx, chk)).To(Succeed())
		}

		By("a daemon that is down opens an incident on its node")
		fake.set(map[string]bool{storeDaemon1: false, storeDaemon2: true}, false)
		list := incidents()
		Expect(list).To(HaveLen(1))
		Expect(list[0].Spec.Target).To(Equal(kur8iov1alpha1.Target{Kind: kindDeploy, Namespace: storeNS, Name: storeDaemon1}))
		Expect(list[0].Spec.NodeName).To(Equal("w-osd-1"))
		Expect(list[0].Status.FaultPresent).To(BeTrue())
		Expect(list[0].Status.Evidence).To(ContainElement(kur8iov1alpha1.EvidenceEntry{Name: evDaemon, Value: storeDaemon1}))
		Expect(lastResult()).To(Equal(kur8iov1alpha1.CheckFault))

		By("a probe that fails changes no incident")
		again()
		fake.set(nil, true)
		list = incidents()
		Expect(list).To(HaveLen(1))
		Expect(list[0].Status.FaultPresent).To(BeTrue())
		Expect(lastResult()).To(Equal(kur8iov1alpha1.CheckError))

		By("a daemon the probe no longer lists is resolved")
		again()
		fake.set(map[string]bool{storeDaemon2: true}, false)
		list = incidents()
		Expect(list).To(HaveLen(1))
		Expect(list[0].Status.FaultPresent).To(BeFalse())
		Expect(lastResult()).To(Equal(kur8iov1alpha1.CheckPass))
	})

	It("waits for a plugin that is starting before it calls it an error", func() {
		pol := validPolicy()
		pol.Spec.Plugins = []kur8iov1alpha1.PluginPolicy{{Name: storePlugin}}
		create(ctx, pol)
		now := testT0
		reg := &pluginclient.Registry{Dir: GinkgoT().TempDir(), NodeName: clusterNode,
			Scope: kur8iov1alpha1.PluginScopeCluster, Now: func() time.Time { return now }}
		DeferCleanup(reg.Close)
		clk := clocktesting.NewFakePassiveClock(now)
		rec := events.NewFakeRecorder(10)
		r := &CheckReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient,
			RESTMapper: k8sClient.RESTMapper(), Engine: newEngine(), Clock: clk, Recorder: rec, Plugins: reg}
		chk := &kur8iov1alpha1.KuratioCheck{Name: "store-starting", Spec: kur8iov1alpha1.CheckSpec{
			Domain: testDomain, Interval: dur(time.Minute),
			Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourcePlugin, Plugin: &kur8iov1alpha1.PluginSource{
				Plugin: storePlugin, Probe: storeProbe, Scope: kur8iov1alpha1.PluginScopeCluster}},
			FaultWhen: "!result.up",
		}}
		create(ctx, chk)
		// An earlier run passed.
		chk.Status.LastResult = kur8iov1alpha1.CheckPass
		chk.Status.LastRunTime = &metav1.Time{Time: now.Add(-time.Hour)}
		Expect(k8sClient.Status().Update(ctx, chk)).To(Succeed())
		run := func(at time.Time) time.Duration {
			GinkgoHelper()
			now = at
			clk.SetTime(at)
			res, err := r.Reconcile(ctx, reconcile.Request{Name: chk.Name})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(chk), chk)).To(Succeed())
			return res.RequeueAfter
		}
		failed := func() int {
			n := 0
			for len(rec.Events) > 0 {
				if strings.Contains(<-rec.Events, EventPluginFailed) {
					n++
				}
			}
			return n
		}

		Expect(run(testT0)).To(Equal(pluginRetry))
		Expect(run(testT0.Add(pluginRetry))).To(Equal(pluginRetry))
		Expect(chk.Status.LastResult).To(Equal(kur8iov1alpha1.CheckPass))
		Expect(chk.Status.LastRunTime.Time).To(BeTemporally("==", testT0.Add(-time.Hour)))
		Expect(failed()).To(BeZero())

		Expect(run(testT0.Add(time.Minute))).To(Equal(time.Minute))
		Expect(chk.Status.LastResult).To(Equal(kur8iov1alpha1.CheckError))
		Expect(failed()).To(Equal(1))
	})

	It("reports the cluster plugins of nodes that have a controller only", func() {
		const gone, other = "cp-gone", "cp-2"
		pol := validPolicy()
		pol.Spec.Plugins = []kur8iov1alpha1.PluginPolicy{{Name: storePlugin}}
		create(ctx, pol)
		dir := serveCluster((&storeFake{}).plugin())
		reporter := func(node string, elected bool) *ClusterPluginReporter {
			reg := &pluginclient.Registry{Dir: dir, NodeName: node, Scope: kur8iov1alpha1.PluginScopeCluster}
			DeferCleanup(reg.Close)
			ch := make(chan struct{})
			if elected {
				close(ch)
			}
			return &ClusterPluginReporter{Client: k8sClient, APIReader: k8sClient, Plugins: reg, NodeName: node,
				Namespace: metav1.NamespaceDefault, Elected: ch}
		}
		nodes := func() []string {
			GinkgoHelper()
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pol), pol)).To(Succeed())
			out := make([]string, 0, len(pol.Status.Plugins))
			for _, st := range pol.Status.Plugins {
				out = append(out, string(st.Scope)+"/"+st.Node)
			}
			return out
		}
		replica := func(node string) *corev1.Pod {
			GinkgoHelper()
			pod := &corev1.Pod{Name: "kur8io-" + node, Namespace: metav1.NamespaceDefault,
				Labels: controllerPods, Spec: corev1.PodSpec{NodeName: node,
					Containers: []corev1.Container{{Name: "manager", Image: "manager"}}}}
			create(ctx, pod)
			return pod
		}
		const cluster, node = "Cluster/", "Node/"

		By("every replica reports its own node")
		leader, standby := reporter(clusterNode, true), reporter(other, false)
		for _, r := range []*ClusterPluginReporter{leader, standby, reporter(gone, false)} {
			r.report(ctx)
		}
		// A node agent's entry, of a node without a controller.
		agent := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": kur8iov1alpha1.GroupVersion.String(), keyKind: "KuratioPolicy",
			"metadata": map[string]any{keyName: pol.Name},
			"status": map[string]any{"plugins": []any{map[string]any{keyName: "cni", fieldNode: "w-1",
				"scope": string(kur8iov1alpha1.PluginScopeNode)}}}}}
		Expect(k8sClient.Status().Apply(ctx, client.ApplyConfigurationFromUnstructured(agent),
			client.FieldOwner("kur8io-agent/w-1"))).To(Succeed())
		all := []string{cluster + clusterNode, cluster + other, cluster + gone, node + "w-1"}
		Expect(nodes()).To(ConsistOf(all))

		By("the leader removes nothing when it does not find even its own pod")
		pod2 := replica(other)
		leader.report(ctx)
		Expect(nodes()).To(ConsistOf(all))

		By("a standby removes nothing")
		replica(clusterNode)
		standby.report(ctx)
		Expect(nodes()).To(ConsistOf(all))

		By("the leader removes the node without a controller")
		leader.report(ctx)
		Expect(nodes()).To(ConsistOf(cluster+clusterNode, cluster+other, node+"w-1"))

		By("a replica that comes back writes its entry again")
		Expect(k8sClient.Delete(ctx, pod2, client.GracePeriodSeconds(0))).To(Succeed())
		leader.report(ctx)
		Expect(nodes()).To(ConsistOf(cluster+clusterNode, node+"w-1"))
		replica(other)
		standby.report(ctx)
		leader.report(ctx)
		Expect(nodes()).To(ConsistOf(cluster+clusterNode, cluster+other, node+"w-1"))

		By("nothing is written while nothing changes")
		version := pol.ResourceVersion
		standby.report(ctx)
		leader.report(ctx)
		nodes()
		Expect(pol.ResourceVersion).To(Equal(version))
	})

	It("runs a cluster plugin's action in the controller", func() {
		fake := &storeFake{}
		dir := serveCluster(fake.plugin())
		reg := &pluginclient.Registry{Dir: dir, NodeName: clusterNode, Scope: kur8iov1alpha1.PluginScopeCluster}
		DeferCleanup(reg.Close)
		clk := clocktesting.NewFakePassiveClock(testT0)
		r := &RemediationReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient,
			Engine: newEngine(), Actions: &actions.Executor{Client: k8sClient, Reader: k8sClient}, Clock: clk,
			Plugins: reg}

		pol := withPolicy(ctx, kur8iov1alpha1.ModeEnforce)
		pol.Spec.Plugins = []kur8iov1alpha1.PluginPolicy{{Name: storePlugin,
			Actions: []kur8iov1alpha1.PluginCall{storeAction}}}
		Expect(k8sClient.Update(ctx, pol)).To(Succeed())
		pol.Status.Plugins = []kur8iov1alpha1.PluginStatus{{Name: storePlugin, Node: clusterNode,
			Scope: kur8iov1alpha1.PluginScopeCluster, Actions: []kur8iov1alpha1.PluginActionStatus{
				{Name: storeAction, Risk: kur8iov1alpha1.RiskLow, DryRun: true}}}}
		Expect(k8sClient.Status().Update(ctx, pol)).To(Succeed())

		rb := readyRunbook(ctx, "store-restart", "store-daemons-act", func(rb *kur8iov1alpha1.KuratioRunbook) {
			rb.Spec.Steps = []kur8iov1alpha1.Step{{Name: "restart", Action: kur8iov1alpha1.Action{
				Type: kur8iov1alpha1.ActionPlugin, Plugin: &kur8iov1alpha1.PluginAction{
					Plugin: storePlugin, Action: storeAction, Scope: kur8iov1alpha1.PluginScopeCluster}}}}
		})
		inc := faultyIncident(ctx, "store-restart-inc", "store-daemons-act", testT0)
		rem := &kur8iov1alpha1.KuratioRemediation{Name: "store-restart", Spec: kur8iov1alpha1.RemediationSpec{
			IncidentRef: inc.Name, RunbookRef: rb.Name, RunbookGeneration: rb.Generation, Risk: rb.Spec.Risk,
			Target: kur8iov1alpha1.Target{Kind: kindDeploy, Namespace: storeNS, Name: storeDaemon1}}}
		create(ctx, rem)

		Eventually(func() kur8iov1alpha1.StepPhase {
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rem)})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(rem), rem)).To(Succeed())
			if len(rem.Status.Steps) == 0 {
				return ""
			}
			return rem.Status.Steps[0].Phase
		}).WithTimeout(10*time.Second).Should(Equal(kur8iov1alpha1.StepSucceeded),
			func() string { return phaseMessage(rem.Status.Conditions) })
		Expect(rem.Status.Steps[0].Message).To(Equal("restarted " + storeDaemon1))
		Expect(meta.FindStatusCondition(rem.Status.Conditions, kur8iov1alpha1.ConditionProgressing)).NotTo(BeNil())
		fake.mu.Lock()
		Expect(fake.acted).To(Equal([]string{storeDaemon1}))
		fake.mu.Unlock()
	})
})
