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
	"slices"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/pluginclient"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

// refusingReader fails every list with err, when there is one.
type refusingReader struct {
	client.Reader
	err error
}

func (r *refusingReader) List(ctx context.Context, l client.ObjectList, opts ...client.ListOption) error {
	if r.err != nil {
		return r.err
	}
	return r.Reader.List(ctx, l, opts...)
}

var _ = Describe("The Answering condition", func() {
	ctx := context.Background()
	const probeName = "Things"
	var (
		mu      sync.Mutex
		targets []any
		clk     *clocktesting.FakePassiveClock
		rec     *events.FakeRecorder
		reader  *refusingReader
		r       *CheckReconciler
		pol     *kur8iov1alpha1.KuratioPolicy
	)
	target := func(name string, fields ...string) any {
		t := map[string]any{keyKind: kindDeploy, keyNamespace: storeNS, keyName: name, "up": true}
		for i := 0; i < len(fields); i += 2 {
			delete(t, "up")
			t[fields[i]] = fields[i+1]
		}
		return t
	}
	down := func(name string) any {
		return map[string]any{keyKind: kindDeploy, keyNamespace: storeNS, keyName: name, "up": false}
	}
	set := func(list ...any) {
		mu.Lock()
		defer mu.Unlock()
		targets = list
	}
	BeforeEach(func() {
		set()
		dir := serveCluster(&sdk.Plugin{Name: storePlugin, Version: "1", Probes: []sdk.Probe{{Name: probeName,
			Run: func(context.Context, sdk.ProbeRequest) (sdk.Result, error) {
				mu.Lock()
				defer mu.Unlock()
				return sdk.Result{OK: true, Values: map[string]any{"targets": slices.Clone(targets)}}, nil
			}}}})
		clk = clocktesting.NewFakePassiveClock(testT0)
		reg := &pluginclient.Registry{Dir: dir, NodeName: clusterNode, Scope: kur8iov1alpha1.PluginScopeCluster,
			Now: func() time.Time { return clk.Now() }}
		DeferCleanup(reg.Close)
		rec = events.NewFakeRecorder(50)
		reader = &refusingReader{Reader: k8sClient}
		r = &CheckReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: reader,
			RESTMapper: k8sClient.RESTMapper(), Engine: newEngine(), Clock: clk, Recorder: rec, Plugins: reg}
		pol = validPolicy()
		pol.Spec.Plugins = []kur8iov1alpha1.PluginPolicy{{Name: storePlugin}}
		create(ctx, pol)
	})
	pluginCheck := func(name string, plugin kur8iov1alpha1.PluginName, scope kur8iov1alpha1.PluginScope) *kur8iov1alpha1.KuratioCheck {
		chk := &kur8iov1alpha1.KuratioCheck{Name: name, Spec: kur8iov1alpha1.CheckSpec{
			Domain: testDomain, Interval: dur(time.Minute),
			Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourcePlugin,
				Plugin: &kur8iov1alpha1.PluginSource{Plugin: plugin, Probe: probeName, Scope: scope}},
			FaultWhen: "!result.up"}}
		create(ctx, chk)
		DeferCleanup(func() {
			_ = k8sClient.DeleteAllOf(ctx, &kur8iov1alpha1.KuratioIncident{}, client.MatchingLabels{incident.LabelCheck: name})
		})
		return chk
	}
	// runAt runs the check at a time after testT0 and returns its condition.
	runAt := func(chk *kur8iov1alpha1.KuratioCheck, after time.Duration) (*metav1.Condition, error) {
		GinkgoHelper()
		clk.SetTime(testT0.Add(after))
		_, err := r.Reconcile(ctx, reconcile.Request{Name: chk.Name})
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(chk), chk)).To(Succeed())
		return meta.FindStatusCondition(chk.Status.Conditions, kur8iov1alpha1.ConditionAnswering), err
	}
	forget := func() {
		for len(rec.Events) > 0 {
			<-rec.Events
		}
	}
	present := func(chk *kur8iov1alpha1.KuratioCheck) map[string]bool {
		GinkgoHelper()
		var list kur8iov1alpha1.KuratioIncidentList
		Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: chk.Name})).To(Succeed())
		out := map[string]bool{}
		for _, i := range list.Items {
			out[i.Spec.Target.Name] = i.Status.FaultPresent
		}
		return out
	}

	It("keeps why a plugin cannot judge a target, and since when", func() {
		chk := pluginCheck("answering-unknown", storePlugin, kur8iov1alpha1.PluginScopeCluster)
		set(down("a"), down("b"))
		c, err := runAt(chk, 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Status).To(Equal(metav1.ConditionTrue))
		Expect(present(chk)).To(Equal(map[string]bool{"a": true, "b": true}))
		forget()

		By("a target without an answer keeps its incident, and a fault elsewhere does not hide it")
		set(target("a", sdk.Unknown, "port 8000 does not answer"), target("c", sdk.Unknown, "nor this"), down("b"))
		for _, at := range []time.Duration{time.Hour, 2 * time.Hour} {
			c, err = runAt(chk, at)
			Expect(err).NotTo(HaveOccurred())
			Expect(c.Status).To(Equal(metav1.ConditionFalse))
			Expect(c.Reason).To(Equal(ReasonNoAnswer))
			Expect(c.Message).To(Equal("2 of 3 targets, first Deployment store-system/a: port 8000 does not answer"))
			Expect(c.LastTransitionTime.Time).To(BeTemporally("==", testT0.Add(time.Hour)))
			Expect(chk.Status.LastResult).To(Equal(kur8iov1alpha1.CheckFault))
			Expect(present(chk)).To(Equal(map[string]bool{"a": true, "b": true}))
			Expect(<-rec.Events).To(And(ContainSubstring(EventPluginFailed), ContainSubstring("port 8000")))
		}

		By("the answer is back")
		set(target("a"), target("b"))
		c, err = runAt(chk, 3*time.Hour)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Status).To(Equal(metav1.ConditionTrue))
		Expect(c.LastTransitionTime.Time).To(BeTemporally("==", testT0.Add(3*time.Hour)))
		Expect(present(chk)).To(Equal(map[string]bool{"a": false, "b": false}))
	})

	It("does not blame a plugin that waits on purpose, or an old one that only leaves a field out", func() {
		chk := pluginCheck("answering-later", storePlugin, kur8iov1alpha1.PluginScopeCluster)
		set(down("a"))
		_, err := runAt(chk, 0)
		Expect(err).NotTo(HaveOccurred())
		forget()
		set(target("a", sdk.Later, "its repair waits"))
		c, err := runAt(chk, time.Hour)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Status).To(Equal(metav1.ConditionTrue))
		Expect(chk.Status.LastResult).To(Equal(kur8iov1alpha1.CheckError))
		Expect(present(chk)).To(Equal(map[string]bool{"a": true}))
		Expect(rec.Events).To(BeEmpty())

		set(target("a", "detail", "x"))
		c, err = runAt(chk, 2*time.Hour)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Reason).To(Equal(ReasonNoAnswer))
		Expect(c.Message).To(ContainSubstring("no such key"))
	})

	It("tells a plugin that is down from one that is not turned on", func() {
		off := pluginCheck("answering-off", "other", kur8iov1alpha1.PluginScopeCluster)
		c, err := runAt(off, 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(c).To(BeNil())

		pol.Spec.Plugins = append(pol.Spec.Plugins, kur8iov1alpha1.PluginPolicy{Name: "other"})
		Expect(k8sClient.Update(ctx, pol)).To(Succeed())
		c, err = runAt(off, time.Hour)
		Expect(err).NotTo(HaveOccurred())
		Expect(c).To(BeNil(), "it may still be starting")
		c, err = runAt(off, time.Hour+2*time.Minute)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Reason).To(Equal(ReasonPluginDown))
		Expect(c.Message).To(ContainSubstring("does not run on node " + clusterNode))

		pol.Spec.Plugins = pol.Spec.Plugins[:1]
		Expect(k8sClient.Update(ctx, pol)).To(Succeed())
		c, err = runAt(off, 2*time.Hour)
		Expect(err).NotTo(HaveOccurred())
		Expect(c).To(BeNil())
	})

	It("knows a node plugin that no agent has found", func() {
		chk := pluginCheck("answering-nowhere", storePlugin, kur8iov1alpha1.PluginScopeNode)
		for _, at := range []time.Duration{0, time.Hour} {
			c, err := runAt(chk, at)
			Expect(err).NotTo(HaveOccurred())
			Expect(c.Reason).To(Equal(ReasonPluginDown))
			Expect(c.LastTransitionTime.Time).To(BeTemporally("==", testT0))
		}
		// One node is enough: it may not be meant for the others.
		pol.Status.Plugins = []kur8iov1alpha1.PluginStatus{{Name: storePlugin, Node: "w1", Error: "x"}}
		Expect(k8sClient.Status().Update(ctx, pol)).To(Succeed())
		c, err := runAt(chk, 2*time.Hour)
		Expect(err).NotTo(HaveOccurred())
		Expect(c).To(BeNil())
	})

	It("says that the objects cannot be read, and tries again", func() {
		chk := &kur8iov1alpha1.KuratioCheck{Name: "answering-forbidden", Spec: kur8iov1alpha1.CheckSpec{
			Domain: testDomain, Interval: dur(time.Minute),
			Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceKubernetes,
				Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: "ConfigMap", Namespace: storeNS}},
			FaultWhen: valueTrue}}
		create(ctx, chk)
		c, err := runAt(chk, 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Status).To(Equal(metav1.ConditionTrue))

		reader.err = errors.New("configmaps is forbidden")
		for _, at := range []time.Duration{time.Hour, time.Hour + time.Second} {
			c, err = runAt(chk, at)
			Expect(err).To(MatchError(ContainSubstring("forbidden")))
			Expect(c.Reason).To(Equal(ReasonNoAnswer))
			Expect(c.Message).To(ContainSubstring("configmaps is forbidden"))
			Expect(c.LastTransitionTime.Time).To(BeTemporally("==", testT0.Add(time.Hour)))
			Expect(chk.Status.LastResult).To(Equal(kur8iov1alpha1.CheckError))
			Expect(chk.Status.LastRunTime.Time).To(BeTemporally("==", testT0))
		}
		reader.err = nil
		c, err = runAt(chk, time.Hour+2*time.Second)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Status).To(Equal(metav1.ConditionTrue))
		Expect(chk.Status.LastResult).To(Equal(kur8iov1alpha1.CheckPass))

		By("a check that was just changed is not held back by its last run")
		chk.Spec.Interval = dur(time.Hour)
		Expect(k8sClient.Update(ctx, chk)).To(Succeed())
		reader.err = errors.New("configmaps is forbidden")
		_, err = runAt(chk, time.Hour+3*time.Second)
		Expect(err).To(HaveOccurred())
		reader.err = nil
		c, err = runAt(chk, time.Hour+4*time.Second)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Status).To(Equal(metav1.ConditionTrue))
		Expect(chk.Status.ObservedGeneration).To(Equal(chk.Generation))

		By("nobody waits for the answer of a check that is not valid")
		reader.err = errors.New("configmaps is forbidden")
		_, err = runAt(chk, 3*time.Hour)
		Expect(err).To(HaveOccurred())
		chk.Spec.FaultWhen = "object.("
		Expect(k8sClient.Update(ctx, chk)).To(Succeed())
		c, err = runAt(chk, 4*time.Hour)
		Expect(err).NotTo(HaveOccurred())
		Expect(c).To(BeNil())
	})

	It("cuts a long reason", func() {
		var conds []metav1.Condition
		setAnswering(&conds, 1, testT0, errors.New(strings.Repeat("x", 2*maxConditionMessage)))
		Expect(len(conds[0].Message)).To(BeNumerically("<=", maxConditionMessage+3))
	})
})
