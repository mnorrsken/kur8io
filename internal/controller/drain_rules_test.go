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
	"fmt"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utiljson "k8s.io/apimachinery/pkg/util/json"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
)

var _ = Describe("The rules for drains, volumes and stored objects", func() {
	ctx := context.Background()
	decode := func(doc string) any {
		GinkgoHelper()
		var out map[string]any
		Expect(utiljson.Unmarshal([]byte(`{"v":`+doc+`}`), &out)).To(Succeed(), doc)
		return out["v"]
	}
	// see returns the evidence, or nil without a fault.
	see := func(name string, kind engine.Kind, vars map[string]any) map[string]string {
		GinkgoHelper()
		checks, _ := loadRules()
		i := slices.IndexFunc(checks, func(c *kur8iov1alpha1.KuratioCheck) bool { return c.Name == name })
		Expect(i).To(BeNumerically(">=", 0))
		scope := newEngine().Scope(ctx, kind, checks[i].Spec.Variables, vars)
		fault, err := scope.EvalBool(ctx, string(checks[i].Spec.FaultWhen))
		Expect(err).NotTo(HaveOccurred())
		if !fault {
			return nil
		}
		out := map[string]string{}
		for _, ev := range checks[i].Spec.Evidence {
			out[string(ev.Name)], err = scope.EvalEvidence(ctx, string(ev.Expression))
			Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
		}
		return out
	}
	object := func(doc, related string) map[string]any {
		GinkgoHelper()
		return map[string]any{keyObject: decode(doc), keyRelated: decode(related), keyNow: testT0,
			keyNodeNames: []string{"n1"}, keyCordoned: []string{"n1"}, keyInfra: []string{metav1.NamespaceSystem},
			keyInvolved: map[string]any{}}
	}
	const (
		web      = `{"app":"web","tier":"front"}`
		selWeb   = `{"selector":{"matchLabels":{"app":"web"}}}`
		selFront = `{"selector":{"matchExpressions":[{"key":"tier","operator":"In","values":["front","back"]},` +
			`{"key":"canary","operator":"DoesNotExist"},{"key":"app","operator":"NotIn","values":["db"]},{"key":"app","operator":"Exists"}]}}`
		selDB  = `{"selector":{"matchExpressions":[{"key":"app","operator":"In","values":["db"]}]}}`
		always = `{"unhealthyPodEvictionPolicy":"AlwaysAllow","selector":{"matchLabels":{"app":"web"}}}`
		rs     = "ReplicaSet"
		front  = "front"
	)
	pod := func(node, owner, ready string) string {
		return fmt.Sprintf(`{"metadata":{"name":"a","namespace":"shop","labels":%s,"ownerReferences":[{"kind":%q}]},`+
			`"spec":{"nodeName":%q},"status":{"phase":"Running","conditions":[{"type":"Ready","status":%q}]}}`,
			web, owner, node, ready)
	}
	budget := func(name, spec string, allowed, healthy, desired int) string {
		return fmt.Sprintf(`{"metadata":{"name":%q,"namespace":"shop","uid":%q},"spec":%s,"status":{"disruptionsAllowed":%d,`+
			`"currentHealthy":%d,"desiredHealthy":%d,"expectedPods":2}}`, name, name, spec, allowed, healthy, desired)
	}

	DescribeTable("see what holds a drain",
		func(p string, budgets []string, want string) {
			got := see("node-drain-blocked", engine.KindCheckKubernetes, object(p, `{"budgets":[`+strings.Join(budgets, ",")+`]}`))
			if want == "" {
				Expect(got).To(BeNil())
				return
			}
			Expect(got).To(SatisfyAll(HaveKeyWithValue("budgets", want), HaveKeyWithValue(varNode, "n1")))
			Expect(strings.Contains(got[keyReason], "more than one")).To(Equal(len(budgets) > 1))
		},
		Entry("a budget that allows none", pod("n1", rs, "True"), []string{budget("web", selWeb, 0, 2, 2)},
			"web wants 2 healthy, has 2"),
		Entry("a budget selected by expressions", pod("n1", rs, "True"), []string{budget(front, selFront, 0, 1, 2)},
			"front wants 2 healthy, has 1"),
		Entry("a budget for other pods", pod("n1", rs, "True"), []string{budget("db", selDB, 0, 2, 2)}, ""),
		Entry("a budget that allows one", pod("n1", rs, "True"), []string{budget("web", selWeb, 1, 2, 1)}, ""),
		Entry("two budgets, though both allow one", pod("n1", rs, "True"),
			[]string{budget("web", selWeb, 1, 2, 1), budget(front, selFront, 1, 2, 1)}, "web wants 1 healthy, has 2; front wants 1 healthy, has 2"),
		Entry("the pod runs on another node", pod("n2", rs, "True"), []string{budget("web", selWeb, 0, 2, 2)}, ""),
		Entry("a drain leaves DaemonSets", pod("n1", "DaemonSet", "True"), []string{budget("web", selWeb, 0, 2, 2)}, ""),
		Entry("a broken pod while enough others are healthy", pod("n1", rs, "False"),
			[]string{budget("web", selWeb, 0, 1, 1)}, ""),
		Entry("a broken pod while too few are healthy", pod("n1", rs, "False"),
			[]string{budget("web", selWeb, 0, 0, 1)}, "web wants 1 healthy, has 0"),
		Entry("a broken pod that may always go", pod("n1", rs, "False"), []string{budget("web", always, 0, 0, 1)}, ""),
		Entry("no labels", strings.Replace(pod("n1", rs, "True"), `"labels":`+web+`,`, "", 1), []string{budget("web", selWeb, 0, 2, 2)}, ""),
		Entry("an empty selector is every pod", pod("n1", rs, "True"), []string{budget("all", `{"selector":{}}`, 0, 2, 2)},
			"all wants 2 healthy, has 2"),
	)

	uncounted := strings.Replace(budget("web", selWeb, 0, 0, 0), `"expectedPods":2`, `"expectedPods":0`, 1)
	DescribeTable("see budgets that cannot work",
		func(b string, others []string, want string) {
			got := see("capacity-pdb-broken", engine.KindCheckKubernetes, object(b,
				`{"budgets":[`+strings.Join(append(others, b), ",")+`]}`))
			if want == "" {
				Expect(got).To(BeNil())
				return
			}
			Expect(got["cannot-count"] + got["same-pods-as"]).To(Equal(want))
			Expect(got[proposed]).NotTo(BeEmpty())
		},
		Entry("alone", budget("web", selWeb, 1, 2, 1), nil, ""),
		Entry("the same selector: the last by name", budget("web", selWeb, 1, 2, 1), []string{budget("a", selWeb, 1, 2, 1)}, "a"),
		Entry("the same selector: not the first by name", budget("a", selWeb, 1, 2, 1), []string{budget("web", selWeb, 1, 2, 1)}, ""),
		Entry("the narrower one", budget("a", `{"selector":{"matchLabels":`+web+`}}`, 1, 2, 1), []string{budget("web", selWeb, 1, 2, 1)}, "web"),
		Entry("not the wider one", budget("web", selWeb, 1, 2, 1), []string{budget("a", `{"selector":{"matchLabels":`+web+`}}`, 1, 2, 1)}, ""),
		Entry("other pods", budget("web", selWeb, 1, 2, 1), []string{budget("a", `{"selector":{"matchLabels":{"app":"db"}}}`, 1, 2, 1)}, ""),
		Entry("the same selector: Kubernetes counted for the other one only", uncounted, []string{budget("a", selWeb, 1, 2, 1)}, "a"),
		Entry("the same selector: no pods at all", uncounted, []string{strings.Replace(uncounted, `"web"`, `"a"`, 2)}, ""),
		Entry("expressions are not compared", budget("web", selWeb, 1, 2, 1), []string{budget("a", selFront, 1, 2, 1)}, ""),
		Entry("the API server cannot count the pods", `{"metadata":{"name":"b","namespace":"shop","uid":"b"},"spec":`+selFront+`,"status":{`+
			`"disruptionsAllowed":0,"expectedPods":0,"conditions":[{"type":"DisruptionAllowed","status":"False","reason":"SyncFailed",`+
			`"message":"daemonsets.apps does not implement the scale subresource"}]}}`, nil,
			"daemonsets.apps does not implement the scale subresource"),
	)

	DescribeTable("see volumes that nobody deletes",
		func(policy, phase, extra string, want bool) {
			got := see("storage-pv-delete-failing", engine.KindCheckKubernetes, object(`{"metadata":{"name":"pv","annotations":{`+
				`"pv.kubernetes.io/provisioned-by":"rancher.io/local-path"}`+extra+`},"spec":{"persistentVolumeReclaimPolicy":"`+policy+
				`","claimRef":{"namespace":"shop","name":"data"}},"status":{"phase":"`+phase+`"}}`, `{}`))
			Expect(got != nil).To(Equal(want))
			if want {
				Expect(got).To(SatisfyAll(HaveKeyWithValue("claim", "shop/data"), HaveKeyWithValue("provisioner", "rancher.io/local-path")))
			}
		},
		Entry("released, to be deleted", "Delete", "Released", "", true),
		Entry("the deletion failed", "Delete", "Failed", "", true),
		Entry("released, to be kept", "Retain", "Released", "", false),
		Entry("in use", "Delete", "Bound", "", false),
		Entry("deletion has begun", "Delete", "Released", `,"deletionTimestamp":"2026-12-01T00:00:00Z"`, false),
	)

	DescribeTable("see FRR refuse its configuration",
		func(node, status string, want bool) {
			got := see("networking-frr-config-not-applied", engine.KindCheckKubernetes,
				object(`{"metadata":{"name":"`+node+`"},"status":`+status+`}`, `{}`))
			Expect(got != nil).To(Equal(want))
		},
		Entry("applied", "n1", `{"lastReloadResult":"success","lastConversionResult":"success"}`, false),
		Entry("not started yet", "n1", `{"lastReloadResult":"","lastConversionResult":""}`, false),
		Entry("cannot reload", "n1", `{"lastReloadResult":"permission denied","lastConversionResult":"success"}`, true),
		Entry("cannot translate", "n1", `{"lastReloadResult":"success","lastConversionResult":"failed: no router"}`, true),
		Entry("a node that is gone", "n9", `{"lastReloadResult":"permission denied"}`, false),
	)

	DescribeTable("see objects that fill the API server's memory",
		func(mib, nodeGiB int64, known, want bool) {
			got := see("control-plane-stored-objects-large", engine.KindCheckNode, map[string]any{
				varResult: decode(fmt.Sprintf(`{"ok":true,"known":%t,"totalBytes":%d,"memTotalBytes":%d,"largest":[`+
					`{"resource":"sbomreports.aquasecurity.github.io","bytes":%d,"objects":461},`+
					`{"resource":"secrets","bytes":4194304,"objects":-1}]}`, known, (mib+4)<<20, nodeGiB<<30, mib<<20)),
				varNode: map[string]any{}, varMaintenance: []string{}})
			Expect(got != nil).To(Equal(want))
			if want {
				Expect(got["largest"]).To(Equal(fmt.Sprintf("sbomreports.aquasecurity.github.io %d MiB in 461 objects", mib)))
			}
		},
		Entry("358 MiB on 8 GiB", int64(358), int64(8), true, true),
		Entry("90 MiB on 8 GiB", int64(90), int64(8), true, false),
		Entry("358 MiB on 64 GiB", int64(358), int64(64), true, false),
		Entry("the memory is not known", int64(358), int64(0), true, false),
		Entry("700 MiB on 64 GiB", int64(700), int64(64), true, true),
	)
})
