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
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/util/json"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
)

const (
	domainKuratio     = "kuratio"
	noAnswerCheck     = "kuratio-check-no-answer"
	agentAnswerCheck  = "kuratio-agent-no-answer"
	pluginDownCheck   = "kuratio-plugin-down"
	pluginHungCheck   = "kuratio-plugin-hung"
	podFailingCheck   = "kuratio-pod-failing"
	podsMissingCheck  = "kuratio-pods-missing"
	labelPart         = "app.kubernetes.io/part-of"
	labelPlugin       = "kur8io.nlforge.se/plugin"
	evWhy             = "why"
	describingTimeout = "describing plugin store: context deadline exceeded"
)

// The rules about Kuratio itself.
var _ = Describe("The kuratio rules", func() {
	ctx := context.Background()
	ago := regexp.MustCompile(`-\d+[hms]\b`)
	decode := func(doc string) any {
		GinkgoHelper()
		doc = ago.ReplaceAllStringFunc(doc, func(s string) string {
			d, err := time.ParseDuration(s)
			Expect(err).NotTo(HaveOccurred())
			return testT0.Add(d).UTC().Format(time.RFC3339)
		})
		var out any
		Expect(json.Unmarshal([]byte(doc), &out)).To(Succeed(), doc)
		return out
	}
	find := func(name string) *kur8iov1alpha1.KuratioCheck {
		GinkgoHelper()
		checks, _ := loadRules()
		i := slices.IndexFunc(checks, func(c *kur8iov1alpha1.KuratioCheck) bool { return c.Name == name })
		Expect(i).To(BeNumerically(">=", 0), name)
		return checks[i]
	}
	// see returns the evidence, or nil without a fault.
	see := func(chk *kur8iov1alpha1.KuratioCheck, kind engine.Kind, vars map[string]any) map[string]string {
		GinkgoHelper()
		fault, err := newEngine().EvalBool(ctx, kind, string(chk.Spec.FaultWhen), vars)
		Expect(err).NotTo(HaveOccurred())
		if !fault {
			return nil
		}
		out := map[string]string{}
		for _, ev := range chk.Spec.Evidence {
			out[string(ev.Name)], err = newEngine().EvalEvidence(ctx, kind, string(ev.Expression), vars)
			Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
		}
		return out
	}
	// judge wants evidence that contains want, or no fault without a name.
	judge := func(check, doc, related, evidence, want string) {
		GinkgoHelper()
		got := see(find(check), engine.KindCheckKubernetes, map[string]any{keyObject: decode(doc), keyRelated: decode(related),
			keyNow: testT0, keyNodeNames: []string{"n1"}, keyCordoned: []string{}, keyInfra: []string{},
			keyInvolved: map[string]any{}})
		if evidence == "" {
			Expect(got).To(BeNil())
			return
		}
		Expect(got).To(HaveKeyWithValue(evidence, ContainSubstring(want)))
	}

	check := func(status, reason, since string) string {
		return `{"metadata":{"name":"c"},"spec":{"domain":"database"},"status":{"conditions":[{"type":"Ready","status":"True",` +
			`"lastTransitionTime":"-99h"},{"type":"Answering","status":"` + status + `","reason":"` + reason +
			`","message":"told why","lastTransitionTime":"` + since + `"}]}}`
	}
	pod := func(since, ready string) string {
		return `{"metadata":{"name":"p","namespace":"kur8io-system","creationTimestamp":"-9h","labels":{"kur8io.nlforge.se/plugin":"store"}},"spec":{"nodeName":"n1"},` +
			`"status":{"phase":"Running","conditions":[{"type":"Ready","status":"` + ready + `"}],"containerStatuses":[{"name":"plugin",` +
			`"ready":true,"restartCount":0,"state":{"running":{"startedAt":"` + since + `"}}}]}}`
	}
	container := func(rest string) string {
		return `{"metadata":{"name":"p","creationTimestamp":"-9h"},"spec":{"nodeName":"n1"},"status":{"phase":"Running","containerStatuses":[{"name":"c",` + rest + `}]}}`
	}
	policy := func(name, node, err string) string {
		return `{"policies":[{"status":{"plugins":[{"name":"store","node":"n2","version":"1"},{"name":"` + name + `","node":"` + node +
			`","error":"` + err + `"}]}}]}`
	}
	daemonSet := func(have, want int) string {
		return fmt.Sprintf(`{"metadata":{"name":"d"},"status":{"currentNumberScheduled":%d,"desiredNumberScheduled":%d}}`, have, want)
	}
	DescribeTable("see their fault", judge,
		Entry("a check without an answer", noAnswerCheck, check("False", ReasonNoAnswer, "-16m"), `{}`, evWhy, "told why"),
		Entry("not for long", noAnswerCheck, check("False", ReasonNoAnswer, "-14m"), `{}`, "", ""),
		Entry("a check with an answer", noAnswerCheck, check("True", ReasonAnswered, "-16h"), `{}`, "", ""),
		Entry("a check whose plugin is down is said once", noAnswerCheck, check("False", ReasonPluginDown, "-16h"), `{}`, "", ""),
		Entry("a new check", noAnswerCheck, `{"metadata":{"name":"c"},"spec":{"domain":"x"}}`, `{}`, "", ""),
		Entry("a check of the node agents", noAnswerCheck, `{"metadata":{"name":"c"},"spec":{"domain":"x"},"status":{"conditions":[]}}`,
			`{}`, "", ""),

		Entry("a hung plugin", pluginHungCheck, pod("-31m", "True"), policy("store", "n1", describingTimeout), keyError, "deadline"),
		Entry("a hung plugin whose connection broke", pluginHungCheck, pod("-31m", "True"),
			policy("store", "n1", "the plugin may still be starting: "+describingTimeout), keyError, "deadline"),
		Entry("a pod that is young", pluginHungCheck, pod("-29m", "True"), policy("store", "n1", describingTimeout), "", ""),
		Entry("on another node", pluginHungCheck, pod("-31m", "True"), policy("store", "n3", describingTimeout), "", ""),
		Entry("another plugin", pluginHungCheck, pod("-31m", "True"), policy("other", "n1", describingTimeout), "", ""),
		Entry("a plugin that speaks another version", pluginHungCheck, pod("-31m", "True"),
			policy("store", "n1", "plugin store speaks interface v9; this agent knows v1"), "", ""),
		Entry("a plugin that is not turned on", pluginHungCheck, pod("-31m", "True"),
			policy("store", "n1", "plugin store is not in the Policy's spec.plugins"), "", ""),
		Entry("a plugin that works", pluginHungCheck, pod("-31m", "True"), policy("store", "n1", ""), "", ""),
		Entry("a node that is down", pluginHungCheck, pod("-31m", "False"), policy("store", "n1", describingTimeout), "", ""),
		Entry("no Policy", pluginHungCheck, pod("-31m", "True"), `{"policies":[]}`, "", ""),
		Entry("a Policy without a status", pluginHungCheck, pod("-31m", "True"), `{"policies":[{"spec":{}}]}`, "", ""),

		Entry("a pod that works", podFailingCheck, pod("-31m", "True"), `{}`, "", ""),
		Entry("a pod on a node that is down", podFailingCheck, pod("-31m", "False"), `{}`, "", ""),
		Entry("a pod that is not scheduled", podFailingCheck, `{"metadata":{"name":"p","creationTimestamp":"-3m"},"spec":{},"status":{"phase":"Pending","conditions":`+
			`[{"type":"PodScheduled","status":"False","message":"0/1 nodes"}]}}`, `{}`, "not-scheduled", "0/1 nodes"),
		Entry("an image that cannot be pulled", podFailingCheck, container(`"ready":false,"restartCount":0,"state":{"waiting":`+
			`{"reason":"ImagePullBackOff"}}`), `{}`, "waiting", "ImagePullBackOff"),
		Entry("a crash loop, between two crashes", podFailingCheck, container(`"ready":true,"restartCount":4,"state":{"running":{"startedAt":"-10s"}},`+
			`"lastState":{"terminated":{"exitCode":2,"finishedAt":"-1m"}}`), `{}`, "last-exit", "exit 2"),
		Entry("a crash long ago", podFailingCheck, container(`"ready":true,"restartCount":4,"state":{"running":{"startedAt":"-9h"}},`+
			`"lastState":{"terminated":{"exitCode":2,"finishedAt":"-9h"}}`), `{}`, "", ""),
		Entry("a new pod", podFailingCheck, `{"metadata":{"name":"p","creationTimestamp":"-1m"},"spec":{},"status":{"phase":"Pending"}}`,
			`{}`, "", ""),
		Entry("a container that is not ready", podFailingCheck, container(`"ready":false,"restartCount":0,"state":{"running":{"startedAt":"-9h"}}`),
			`{}`, "not-ready", "c"),
		Entry("a pod that is being deleted", podFailingCheck, `{"metadata":{"name":"p","creationTimestamp":"-9h","deletionTimestamp":"-1h"},"status":{"phase":"Pending"}}`,
			`{}`, "", ""),

		Entry("pods that are not made", podsMissingCheck, daemonSet(1, 3), `{}`, "pods", "1 of 3"),
		Entry("all pods made", podsMissingCheck, daemonSet(3, 3), `{}`, "", ""),
	)

	It("name the agent's checks that have no answer for long", func() {
		result := func(seconds int64) map[string]any {
			return map[string]any{keyNode: map[string]any{}, varMaintenance: []string{}, varResult: map[string]any{"unanswered": []any{
				map[string]any{"check": "new", "seconds": int64(10), keyMessage: "x"},
				map[string]any{"check": "old", "seconds": seconds, keyMessage: "no such key"}}}}
		}
		chk := find(agentAnswerCheck)
		Expect(see(chk, engine.KindCheckNode, result(900))).To(BeNil())
		Expect(see(chk, engine.KindCheckNode, result(901))).To(Equal(map[string]string{"checks": "old", evWhy: "old: no such key"}))
	})

	It("say once that plugins are down", func() {
		chk := find(pluginDownCheck)
		where := func(doc string) bool {
			GinkgoHelper()
			ok, err := newEngine().EvalBool(ctx, engine.KindCheckKubernetes, string(chk.Spec.Source.Kubernetes.Aggregate.Where),
				map[string]any{keyObject: decode(doc), keyRelated: map[string]any{}, keyNow: testT0, keyNodeNames: []string{},
					keyCordoned: []string{}, keyInfra: []string{}, keyInvolved: map[string]any{}})
			Expect(err).NotTo(HaveOccurred())
			return ok
		}
		Expect(where(check("False", ReasonPluginDown, "-16m"))).To(BeTrue())
		Expect(where(check("False", ReasonPluginDown, "-14m"))).To(BeFalse())
		Expect(where(check("False", ReasonNoAnswer, "-16h"))).To(BeFalse())
		Expect(where(`{"metadata":{"name":"c"}}`)).To(BeFalse())

		// All of the checks, and more, at the same time.
		objects := make([]any, 300)
		for i := range objects {
			objects[i] = decode(check("False", ReasonPluginDown, "-16m"))
		}
		Expect(see(chk, engine.KindCheckAggregate, map[string]any{keyObjects: []any{}, keyNow: testT0})).To(BeNil())
		Expect(see(chk, engine.KindCheckAggregate, map[string]any{keyObjects: objects, keyNow: testT0})).
			To(HaveKeyWithValue(evWhy, "told why"))
	})

	It("find a hung plugin in a big cluster", func() {
		entries := make([]string, 0, 2000)
		for i := range 1999 {
			entries = append(entries, fmt.Sprintf(`{"name":"store","node":"w%d","error":"%s"}`, i, describingTimeout))
		}
		entries = append(entries, `{"name":"store","node":"n1","error":"`+describingTimeout+`"}`)
		judge(pluginHungCheck, pod("-31m", "True"), `{"policies":[{"status":{"plugins":[`+strings.Join(entries, ",")+`]}}]}`,
			keyError, describingTimeout)
	})

	It("only restart a plugin, and nothing else", func() {
		_, runbooks := loadRules()
		n := 0
		for _, rb := range runbooks {
			if rb.Spec.Domain != domainKuratio {
				continue
			}
			n++
			Expect(rb.Spec.Risk).To(Equal(kur8iov1alpha1.RiskLow))
			Expect(rb.Spec.Steps).To(HaveLen(1))
			Expect(rb.Spec.Steps[0].Action.Type).To(BeEquivalentTo("RestartPod"))
			Expect(rb.Spec.Diagnosis.Checks).To(HaveLen(1))
			Expect(rb.Spec.Diagnosis.Checks[0]).To(Equal(pluginHungCheck))
		}
		Expect(n).To(Equal(1))
	})

	It("find every pod of the chart", func() {
		helm, err := exec.LookPath("helm")
		if err != nil {
			Skip("helm is not installed")
		}
		all := strings.Fields("flannel cilium ovn ceph cnpg")
		out, err := exec.Command(helm, "template", "x", filepath.Join("..", "..", "charts", "kur8io"),
			"--namespace", "x", "--set", "plugins."+strings.Join(all, ".enabled=true,plugins.")+".enabled=true").Output()
		Expect(err).NotTo(HaveOccurred())
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
		var plugins []string
		pods := 0
		for {
			// A Deployment has these fields too.
			var ds appsv1.DaemonSet
			if err := dec.Decode(&ds); errors.Is(err, io.EOF) {
				break
			} else {
				Expect(err).NotTo(HaveOccurred())
			}
			if len(ds.Spec.Template.Spec.Containers) == 0 {
				continue
			}
			pods++
			for _, l := range []map[string]string{ds.Labels, ds.Spec.Template.Labels} {
				Expect(l).To(HaveKeyWithValue(labelPart, domainKuratio), ds.Name)
			}
			// A selector cannot change on an upgrade.
			Expect(ds.Spec.Selector.MatchLabels).NotTo(Or(HaveKey(labelPart), HaveKey(labelPlugin)), ds.Name)
			if p, ok := ds.Spec.Template.Labels[labelPlugin]; ok {
				Expect(ds.Spec.Template.Spec.Containers[0].Command).To(Equal([]string{"/plugin-" + p}))
				plugins = append(plugins, p)
			}
		}
		Expect(pods).To(Equal(7))
		Expect(plugins).To(ConsistOf(all))
	})
})
