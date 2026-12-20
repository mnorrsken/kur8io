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
	"maps"
	"os"
	"sync"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/meta"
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
		chk := &kur8iov1alpha1.Check{Name: "store-daemons", Spec: kur8iov1alpha1.CheckSpec{
			Domain: testDomain, Interval: dur(time.Minute),
			Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourcePlugin, Plugin: &kur8iov1alpha1.PluginSource{
				Plugin: storePlugin, Probe: storeProbe, Scope: kur8iov1alpha1.PluginScopeCluster}},
			FaultWhen: "!result.up && result.asked == ''",
			Evidence:  []kur8iov1alpha1.EvidenceRule{{Name: "daemon", Expression: "result.name"}},
		}}
		create(ctx, chk)
		incidents := func() []kur8iov1alpha1.Incident {
			GinkgoHelper()
			_, err := r.Reconcile(ctx, reconcile.Request{Name: chk.Name})
			Expect(err).NotTo(HaveOccurred())
			var list kur8iov1alpha1.IncidentList
			Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: chk.Name})).To(Succeed())
			for i := range list.Items {
				DeferCleanup(func(ctx context.Context) { _ = k8sClient.Delete(ctx, &list.Items[i]) })
			}
			return list.Items
		}
		lastResult := func() kur8iov1alpha1.CheckResult {
			GinkgoHelper()
			var c kur8iov1alpha1.Check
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
		Expect(list[0].Status.Evidence).To(ContainElement(kur8iov1alpha1.EvidenceEntry{Name: "daemon", Value: storeDaemon1}))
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

		rb := readyRunbook(ctx, "store-restart", "store-daemons-act", func(rb *kur8iov1alpha1.Runbook) {
			rb.Spec.Steps = []kur8iov1alpha1.Step{{Name: "restart", Action: kur8iov1alpha1.Action{
				Type: kur8iov1alpha1.ActionPlugin, Plugin: &kur8iov1alpha1.PluginAction{
					Plugin: storePlugin, Action: storeAction, Scope: kur8iov1alpha1.PluginScopeCluster}}}}
		})
		inc := faultyIncident(ctx, "store-restart-inc", "store-daemons-act", testT0)
		rem := &kur8iov1alpha1.Remediation{Name: "store-restart", Spec: kur8iov1alpha1.RemediationSpec{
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

func TestPluginTargets(t *testing.T) {
	base := map[string]any{"ok": true, "error": "", "latencyMs": int64(3)}
	with := func(targets any) map[string]any {
		m := map[string]any{"targets": targets}
		maps.Copy(m, base)
		return m
	}
	item := func(kind, name string) map[string]any { return map[string]any{keyKind: kind, keyName: name} }

	got, complete, err := pluginTargets(base, storePlugin)
	if err != nil || !complete || len(got) != 1 ||
		got[0].target != (kur8iov1alpha1.Target{Kind: kindPlugin, Name: storePlugin}) {
		t.Fatalf("no targets: %+v %v %v", got, complete, err)
	}
	got, _, err = pluginTargets(with([]any{map[string]any{keyKind: kindDeploy, keyNamespace: "ns", keyName: "a",
		fieldNode: "w1", "ok": false}}), storePlugin)
	if err != nil || len(got) != 1 || got[0].node != "w1" || got[0].result["ok"] != false ||
		got[0].result["latencyMs"] != int64(3) {
		t.Fatalf("one target: %+v %v", got, err)
	}
	many := make([]any, maxPluginTargets+1)
	for i := range many {
		many[i] = item(kindDeploy, string(rune('a'+i%26))+time.Duration(i).String())
	}
	if got, complete, err = pluginTargets(with(many), storePlugin); err != nil || complete || len(got) != maxPluginTargets {
		t.Fatalf("cut: %d %v %v", len(got), complete, err)
	}
	for name, bad := range map[string]any{
		"not a list":    "x",
		"not a map":     []any{"x"},
		"no name":       []any{map[string]any{keyKind: kindDeploy}},
		"twice":         []any{item(kindDeploy, "a"), item(kindDeploy, "a")},
		"kind too long": []any{item(string(make([]byte, 64)), "a")},
	} {
		if _, _, err := pluginTargets(with(bad), storePlugin); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
