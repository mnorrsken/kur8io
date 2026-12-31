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
	"encoding/json"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
)

const (
	oomCheck    = "capacity-infra-oom-killed"
	pendCheck   = "capacity-infra-pod-unschedulable"
	quotaBlocks = "capacity-infra-quota-blocks-pods"
	pdbCheck    = "capacity-pdb-blocks-drain"
	cpuCheck    = "capacity-infra-cpu-throttled"
	proposed    = "proposed"
)

var _ = Describe("The sizing and scheduling rules", func() {
	ctx := context.Background()
	object := func(doc string) map[string]any {
		GinkgoHelper()
		var out map[string]any
		dec := json.NewDecoder(strings.NewReader(strings.ReplaceAll(doc, "RECENT", testT0.Add(-10*time.Minute).Format(time.RFC3339))))
		Expect(dec.Decode(&out)).To(Succeed())
		// As the API client gives them: whole numbers are int64.
		var fix func(any) any
		fix = func(v any) any {
			switch x := v.(type) {
			case map[string]any:
				for k := range x {
					x[k] = fix(x[k])
				}
			case []any:
				for i := range x {
					x[i] = fix(x[i])
				}
			case float64:
				return int64(x)
			}
			return v
		}
		return fix(out).(map[string]any)
	}
	pod := func(resources, status string) string {
		return `{"metadata":{"name":"p","namespace":"kube-system"},"spec":{"containers":[
			{"name":"a","resources":` + resources + `},{"name":"b","resources":{}}]},"status":` + status + `}`
	}
	oom := func(reason, finished string, restarts string) string {
		return `{"containerStatuses":[{"name":"b","restartCount":0,"lastState":{}},{"name":"a","restartCount":` + restarts +
			`,"lastState":{"terminated":{"reason":"` + reason + `","finishedAt":"` + finished + `"}}}]}`
	}
	pending := func(message string) string {
		return `{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False","reason":"Unschedulable","message":"` +
			message + `"}]}`
	}
	event := func(message, at string) string {
		return `{"metadata":{"name":"e","namespace":"kube-system"},"message":"` + message + `","lastTimestamp":"` + at + `"}`
	}
	pdb := func(ns, spec, extra string) string {
		return `{"metadata":{"name":"b","namespace":"` + ns + `"` + extra + `},"spec":` + spec + `,"status":{"expectedPods":2,` +
			`"desiredHealthy":2,"currentHealthy":2,"disruptionsAllowed":0}}`
	}
	const quota = `pods \"p\" is forbidden: exceeded quota: small, requested: cpu=1,memory=1Gi, used: cpu=1,memory=0, limited: cpu=1,memory=2Gi`

	DescribeTable("see their fault and propose a value",
		func(check, doc string, cordoned []string, want string) {
			checks, _ := loadRules()
			i := slices.IndexFunc(checks, func(c *kur8iov1alpha1.KuratioCheck) bool { return c.Name == check })
			Expect(i).To(BeNumerically(">=", 0))
			chk := checks[i]
			vars := map[string]any{keyObject: object(doc), keyNow: testT0, keyNodeNames: []string{"w1"}, keyInvolved: map[string]any{},
				keyCordoned: append([]string{}, cordoned...), keyInfra: []string{"kube-system"}}
			got, err := newEngine().EvalBool(ctx, engine.KindCheckKubernetes, string(chk.Spec.FaultWhen), vars)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want != ""))
			if !got {
				return
			}
			for _, ev := range chk.Spec.Evidence {
				val, err := newEngine().EvalEvidence(ctx, engine.KindCheckKubernetes, string(ev.Expression), vars)
				Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
				if ev.Name == proposed {
					Expect(val).To(Equal(want))
				}
			}
		},
		Entry("OOM-killed at its limit", oomCheck, pod(`{"limits":{"memory":"128Mi"}}`, oom("OOMKilled", "RECENT", "3")), nil,
			"memory limit of a: 192Mi"),
		Entry("OOM-killed without a limit", oomCheck, pod(`{}`, oom("OOMKilled", "RECENT", "3")), nil,
			"a has no limit of its own: the pod or the node ran out of memory"),
		Entry("OOM-killed once", oomCheck, pod(`{}`, oom("OOMKilled", "RECENT", "1")), nil, ""),
		Entry("OOM-killed last week", oomCheck, pod(`{}`, oom("OOMKilled", "2026-12-01T00:00:00Z", "9")), nil, ""),
		Entry("crashed for another reason", oomCheck, pod(`{}`, oom("Error", "RECENT", "9")), nil, ""),
		Entry("a pod that has not started", oomCheck, pod(`{}`, `{"phase":"Pending"}`), nil, ""),
		Entry("no node has the CPU", pendCheck, pod(`{"requests":{"cpu":"1500m","memory":"1Gi"}}`,
			pending("0/3 nodes are available: 3 Insufficient cpu.")), nil,
			"free on one node, or lower the requests: cpu 1500m, memory 1024Mi"),
		Entry("no node matches", pendCheck, pod(`{}`, pending("0/3 nodes are available: 3 node(s) had untolerated taint(s).")), nil, ""),
		Entry("over the quota", quotaBlocks, event(quota, "RECENT"), nil, "raise ResourceQuota small by up to: cpu=1,memory=1Gi"),
		Entry("the quota wants limits", quotaBlocks, event(`pods \"p\" is forbidden: failed quota: small: must specify limits.cpu for: a`,
			"RECENT"), nil, "set the requests or limits that the quota asks for, or a LimitRange with defaults"),
		Entry("over the LimitRange", quotaBlocks, event(`Pod \"p\" is forbidden: maximum cpu usage per Container is 1, but limit is 2`,
			"RECENT"), nil, "change the LimitRange, or the requests and limits of the pods, to fit"),
		Entry("over the quota yesterday", quotaBlocks, event(quota, "2026-12-01T00:00:00Z"), nil, ""),
		Entry("refused for another reason", quotaBlocks, event(`pods \"p\" is forbidden: violates PodSecurity`, "RECENT"), nil, ""),
		Entry("a budget for all pods", pdbCheck, pdb("kube-system", `{"minAvailable":2}`, ""), nil, "maxUnavailable: 1"),
		Entry("a budget in percent", pdbCheck, pdb("kube-system", `{"maxUnavailable":"0%"}`, ""), nil, "maxUnavailable: 1"),
		Entry("an application's budget", pdbCheck, pdb("shop", `{"minAvailable":2}`, ""), nil, ""),
		Entry("an application's budget during a drain", pdbCheck, pdb("shop", `{"minAvailable":2}`, ""), []string{"w1"},
			"maxUnavailable: 1"),
		Entry("an operator's budget", pdbCheck, pdb("kube-system", `{"minAvailable":2}`,
			`,"ownerReferences":[{"kind":"Cluster","name":"db","controller":true}]`), nil, ""),
		Entry("a budget that waits for a sick pod", pdbCheck, strings.Replace(pdb("kube-system", `{"minAvailable":1}`, ""),
			`"desiredHealthy":2,"currentHealthy":2`, `"desiredHealthy":1,"currentHealthy":1`, 1), nil, ""),
	)

	It("report a container that waits for its CPU limit", func() {
		checks, _ := loadRules()
		i := slices.IndexFunc(checks, func(c *kur8iov1alpha1.KuratioCheck) bool { return c.Name == cpuCheck })
		Expect(i).To(BeNumerically(">=", 0))
		for throttled, want := range map[float64]bool{49.9: false, 50: true} {
			vars := map[string]any{varNode: map[string]any{}, varMaintenance: []string{}, varResult: map[string]any{
				keyContainer: "a", "throttledPercent": throttled, "limitMillicores": int64(100), "usedMillicores": int64(98)}}
			got, err := newEngine().EvalBool(ctx, engine.KindCheckNode, string(checks[i].Spec.FaultWhen), vars)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
			for _, ev := range checks[i].Spec.Evidence {
				val, err := newEngine().EvalEvidence(ctx, engine.KindCheckNode, string(ev.Expression), vars)
				Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
				if ev.Name == proposed {
					Expect(val).To(Equal("CPU limit of a: 150m, or none"))
				}
			}
		}
	})

	It("look only at the infrastructure namespaces, as the Policy lists them", func() {
		const own, listed, other = "infra-own", "infra-listed", "infra-other"
		for _, ns := range []string{own, listed, other} {
			create(ctx, &corev1.Namespace{Name: ns})
			create(ctx, &appsv1.Deployment{Name: "ingress", Namespace: ns, Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"a": "b"}},
				Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"a": "b"}},
					Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "i"}}}}}})
		}
		pol := &kur8iov1alpha1.KuratioPolicy{Name: kur8iov1alpha1.PolicyName}
		// A namespace that does not exist, and one listed twice over.
		pol.Spec.InfraNamespaces = []string{listed, "infra-missing", metav1.NamespaceSystem}
		create(ctx, pol)
		chk := validCheck("infra-scope")
		chk.Spec.Source = kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceKubernetes,
			Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "apps/v1", Kind: "Deployment", InfraNamespaces: true}}
		chk.Spec.FaultWhen = "object.metadata.name == 'ingress' && object.metadata.namespace in infraNamespaces"
		chk.Spec.Evidence = nil
		create(ctx, chk)
		clk := clocktesting.NewFakePassiveClock(testT0)
		r := &CheckReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient,
			RESTMapper: k8sClient.RESTMapper(), Engine: newEngine(), Clock: clk, Namespace: own}
		faults := func() []string {
			GinkgoHelper()
			_, err := r.Reconcile(ctx, reconcile.Request{Name: chk.Name})
			Expect(err).NotTo(HaveOccurred())
			var list kur8iov1alpha1.KuratioIncidentList
			Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: chk.Name})).To(Succeed())
			out := []string{}
			for _, inc := range list.Items {
				if inc.Status.FaultPresent {
					out = append(out, inc.Spec.Target.Namespace)
				}
				DeferCleanup(func() { _ = k8sClient.Delete(ctx, &inc) })
			}
			slices.Sort(out)
			return out
		}
		Expect(faults()).To(Equal([]string{listed, own}))

		// Taken off the list, its incident ends.
		pol.Spec.InfraNamespaces = nil
		Expect(k8sClient.Update(ctx, pol)).To(Succeed())
		clk.SetTime(testT0.Add(time.Hour))
		Expect(faults()).To(Equal([]string{own}))

		both := validCheck("infra-and-namespace")
		both.Spec.Source = *chk.Spec.Source.DeepCopy()
		both.Spec.Source.Kubernetes.Namespace = own
		Expect(k8sClient.Create(ctx, both)).To(MatchError(ContainSubstring("exclude each other")))
	})
})
