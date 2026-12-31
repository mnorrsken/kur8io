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
	"fmt"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
)

const (
	metallbCheck     = "networking-metallb-not-ready"
	kubeVIPCheck     = "networking-kube-vip-no-leader"
	addressCheck     = "networking-service-no-address"
	announceCheck    = "networking-service-not-announced"
	configCheck      = "networking-metallb-config-invalid"
	bgpNodeCheck     = "networking-bgp-node-lost-sessions"
	bgpRouterCheck   = "networking-bgp-router-down"
	bgpEstablished   = "Established"
	bgpActive        = "Active"
	kindNamespace    = "Namespace"
	relatedNS        = "rel-a"
	keyNodeNames     = "nodeNames"
	ingressCheck     = "networking-ingress-controller-not-ready"
	gatewayCheck     = "networking-gateway-not-programmed"
	routeCheck       = "networking-route-not-programmed"
	certManagerCheck = "networking-certificate-not-renewed"
	unreachableCheck = "networking-node-unreachable"
	mtuCheck         = "networking-node-mtu"
	blockedCheck     = "networking-node-test-blocked"
	missingCheck     = "networking-endpoints-missing"
	staleEPCheck     = "networking-endpoints-stale"
	conntrackCheck   = "networking-conntrack-stale"
	keyStale         = "stale"
	keyRelated       = "related"
	keyObjects       = "objects"
	dnsPodName       = "coredns"
	relatedKindName  = "related-services"
)

var _ = Describe("The networking rules", func() {
	ctx := context.Background()
	// decode reads JSON as the API client does: whole numbers are int64.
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
	decode := func(doc string) any {
		GinkgoHelper()
		doc = strings.NewReplacer("FRESH", testT0.Add(-10*time.Second).Format(time.RFC3339),
			"STALE", testT0.Add(-5*time.Minute).Format(time.RFC3339),
			"RETIRED", testT0.Add(-48*time.Hour).Format(time.RFC3339)).Replace(doc)
		var out any
		Expect(json.Unmarshal([]byte(doc), &out)).To(Succeed(), doc)
		return fix(out)
	}
	lookup := func(name string) *kur8iov1alpha1.KuratioCheck {
		GinkgoHelper()
		checks, _ := loadRules()
		i := slices.IndexFunc(checks, func(c *kur8iov1alpha1.KuratioCheck) bool { return c.Name == name })
		Expect(i).To(BeNumerically(">=", 0))
		return checks[i]
	}
	// see evaluates a check; a check that aggregates gets objects instead of
	// object. It returns the evidence, or nil without a fault.
	see := func(name string, vars map[string]any) map[string]string {
		GinkgoHelper()
		chk, kind := lookup(name), engine.KindCheckKubernetes
		if chk.Spec.Source.Kubernetes.Aggregate != nil {
			kind = engine.KindCheckAggregate
		}
		vars[keyNow] = testT0
		scope := newEngine().Scope(ctx, kind, chk.Spec.Variables, vars)
		fault, err := scope.EvalBool(ctx, string(chk.Spec.FaultWhen))
		Expect(err).NotTo(HaveOccurred())
		if !fault {
			return nil
		}
		out := map[string]string{}
		for _, ev := range chk.Spec.Evidence {
			out[string(ev.Name)], err = scope.EvalEvidence(ctx, string(ev.Expression))
			Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
		}
		return out
	}
	object := func(doc, related string) map[string]any {
		GinkgoHelper()
		return map[string]any{keyObject: decode(doc), keyRelated: decode(related), keyNodeNames: []string{"n1", "n2"},
			keyCordoned: []string{}, keyInfra: []string{}, keyInvolved: map[string]any{}}
	}

	metallbPod := func(labels, ready string) string {
		return `{"metadata":{"name":"p","labels":` + labels + `},"spec":{"nodeName":"n1"},"status":{"phase":"Running",` +
			`"containerStatuses":[{"name":"speaker","ready":false,"restartCount":2,"state":{"running":{}}}],` +
			`"conditions":[{"type":"Ready","status":"` + ready + `"}]}}`
	}
	lease := func(renewed string) string {
		return `{"metadata":{"name":"plndr-cp-lock"},"spec":{"holderIdentity":"n1","renewTime":"` + renewed + `"}}`
	}
	vipPod := func(node, owner string) string {
		return `{"pods":[{"metadata":{"name":"v","ownerReferences":[{"kind":"` + owner + `"}]},"spec":{"nodeName":"` + node +
			`"},"status":{"phase":"Running"}}]}`
	}
	service := func(pool, ingress string) string {
		return `{"metadata":{"name":"web","namespace":"shop","annotations":{` + pool + `}},"spec":{"type":"LoadBalancer"},` +
			`"status":{"loadBalancer":{` + ingress + `}}}`
	}
	const (
		pool    = `"metallb.io/ip-allocated-from-pool":"main"`
		address = `"ingress":[{"ip":"10.0.0.9"}]`
	)
	announced := func(l2, bgp, ready string) string {
		status := func(ns string) string {
			if ns == "" {
				return `[]`
			}
			return `[{"metadata":{"name":"s"}},{"status":{"node":"n1","serviceName":"web","serviceNamespace":"` + ns + `"}}]`
		}
		return `{"l2":` + status(l2) + `,"bgp":` + status(bgp) + `,"slices":[{"metadata":{"name":"x","namespace":"shop"},"endpoints":null},` +
			`{"metadata":{"name":"web-1","namespace":"shop","labels":{"kubernetes.io/service-name":"web"}},` +
			`"endpoints":[{"conditions":{"ready":` + ready + `}}]}]}`
	}

	DescribeTable("of an object see their fault",
		func(check, doc, related, evidence, want string) {
			got := see(check, object(doc, related))
			if evidence == "" {
				Expect(got).To(BeNil())
				return
			}
			Expect(got).To(HaveKeyWithValue(evidence, want))
		},
		Entry("a speaker of the chart", metallbCheck, metallbPod(`{"app.kubernetes.io/component":"speaker"}`, condFalse), `{}`,
			"not-ready-containers", "speaker"),
		Entry("a controller of the manifests", metallbCheck, metallbPod(`{"component":"controller"}`, condFalse), `{}`, "restarts", "2"),
		Entry("a ready speaker", metallbCheck, metallbPod(`{"component":"speaker"}`, "True"), `{}`, "", ""),
		Entry("another pod in the namespace", metallbCheck, metallbPod(`{"app":"web"}`, condFalse), `{}`, "", ""),

		Entry("the holder of the virtual IP hangs", kubeVIPCheck, lease("STALE"), vipPod("n1", "DaemonSet"), "holder-has-pod", "yes"),
		Entry("the holder's node has no kube-vip now", kubeVIPCheck, lease("STALE"), vipPod("n2", "DaemonSet"), "holder-has-pod", "no"),
		Entry("the holder is a static pod", kubeVIPCheck, lease("STALE"), vipPod("n1", "Node"), "holder-has-pod", "no"),
		Entry("the virtual IP is held", kubeVIPCheck, lease("FRESH"), vipPod("n1", "DaemonSet"), "", ""),
		Entry("a Lease nobody uses since days", kubeVIPCheck, lease("RETIRED"), vipPod("n1", "DaemonSet"), "", ""),
		Entry("kube-vip was removed", kubeVIPCheck, lease("STALE"), `{"pods":[]}`, "", ""),

		Entry("no address, the pool is full", addressCheck, service("", ""),
			`{"pools":[{"metadata":{"name":"main"},"status":{"availableIPv4":0,"availableIPv6":0}},
			{"metadata":{"name":"other"},"status":{"availableIPv4":3}},{"metadata":{"name":"old"}}]}`, "full-pools", "main"),
		Entry("no address, it asked for one", addressCheck, service(`"metallb.io/loadBalancerIPs":"10.9.9.9"`, `"ingress":[]`),
			`{"pools":[]}`, "asked-for", "metallb.io/loadBalancerIPs=10.9.9.9"),
		Entry("no address without MetalLB", addressCheck, service("", ""), `{}`, "full-pools", "no MetalLB"),
		Entry("an address", addressCheck, service("", address), `{"pools":[]}`, "", ""),

		Entry("nobody announces it", announceCheck, service(pool, address), announced("", "", "true"), "address", "10.0.0.9"),
		Entry("only a Service of the same name elsewhere is announced", announceCheck, service(pool, address),
			announced("other", "other", "true"), "pool", "main"),
		Entry("announced by L2", announceCheck, service(pool, address), announced("shop", "", "true"), "", ""),
		Entry("announced by BGP", announceCheck, service(pool, address), announced("", "shop", "true"), "", ""),
		Entry("no ready endpoint, so rightly not announced", announceCheck, service(pool, address), announced("", "", "false"), "", ""),
		Entry("an address of another load balancer", announceCheck, service("", address), announced("", "", "true"), "", ""),
		Entry("a MetalLB that does not say what it announces", announceCheck, service(pool, address), `{"slices":[]}`, "", ""),
	)

	conds := func(list ...string) string {
		out := make([]string, len(list))
		for i, c := range list {
			f := strings.Split(c, "=")
			out[i] = `{"type":"` + f[0] + `","status":"` + f[1] + `","reason":"Why","message":"told"}`
		}
		return `"conditions":[` + strings.Join(out, ",") + `]`
	}
	gateway := func(own, listener string) string {
		return `{"metadata":{"name":"g"},"spec":{"gatewayClassName":"traefik"},"status":{` + own +
			`,"listeners":[{"name":"web",` + listener + `}]}}`
	}
	certificate := func(status string) string {
		return `{"metadata":{"name":"c"},"spec":{"issuerRef":{"name":"ca"}},"status":{` + status + `}}`
	}
	good := conds("Accepted=True", "Programmed=True")
	DescribeTable("about what comes into the cluster see their fault",
		func(check, doc, evidence, want string) {
			got := see(check, object(doc, `{}`))
			if evidence == "" {
				Expect(got).To(BeNil())
				return
			}
			Expect(got).To(HaveKeyWithValue(evidence, want))
		},
		Entry("a Traefik that is not ready", ingressCheck, metallbPod(`{}`, condFalse), "node", "n1"),
		Entry("a Traefik that is ready", ingressCheck, metallbPod(`{}`, "True"), "", ""),
		Entry("a Gateway that works", gatewayCheck, gateway(good, conds("Accepted=True", "ResolvedRefs=True", "Conflicted=False")), "", ""),
		Entry("a Gateway no controller took", gatewayCheck, `{"metadata":{"name":"g"},"spec":{"gatewayClassName":"x"},"status":{`+
			conds("Accepted=Unknown", "Programmed=Unknown")+`}}`, "gateway", "Accepted Why: told; Programmed Why: told"),
		Entry("a listener without its Secret", gatewayCheck, gateway(good, conds("Accepted=True", "ResolvedRefs=False")),
			"listeners", "web ResolvedRefs Why: told"),
		Entry("a Gateway without a status", gatewayCheck, `{"metadata":{"name":"g"},"spec":{"gatewayClassName":"x"}}`, "", ""),
		Entry("a route to a missing Service", routeCheck, `{"metadata":{"name":"r"},"status":{"parents":[{"parentRef":{"name":"g"},`+
			conds("Accepted=True", "ResolvedRefs=False")+`},{"parentRef":{"name":"h"},`+conds("Accepted=True")+`}]}}`,
			"problems", "Gateway g ResolvedRefs Why: told"),
		Entry("a route that works", routeCheck, `{"metadata":{"name":"r"},"status":{"parents":[{"parentRef":{"name":"g"},`+
			conds("Accepted=True", "ResolvedRefs=True")+`}]}}`, "", ""),
		Entry("a route no controller took", routeCheck, `{"metadata":{"name":"r"},"status":{"parents":[]}}`, "", ""),
		Entry("a certificate that was never issued", certManagerCheck, certificate(conds("Ready=False", "Issuing=True")),
			"valid-until", "never issued"),
		Entry("a renewal that is overdue", certManagerCheck, certificate(conds("Ready=True")+
			`,"notAfter":"2030-01-01T00:00:00Z","renewalTime":"RETIRED"`), "issuer", "Issuer/ca"),
		Entry("a renewal that is due now", certManagerCheck, certificate(conds("Ready=True")+
			`,"notAfter":"2030-01-01T00:00:00Z","renewalTime":"STALE"`), "", ""),
		Entry("a new certificate without a status", certManagerCheck, `{"metadata":{"name":"c"},"spec":{"issuerRef":{"name":"ca"}}}`, "", ""),
	)

	session := func(node, router, status string) string {
		return `{"status":{"node":"` + node + `","peer":"` + router + `","bgpStatus":"` + status + `"}}`
	}
	node := func(name, ready string) string {
		return `{"metadata":{"name":"` + name + `"},"status":{"conditions":[{"type":"Ready","status":"` + ready + `"}]}}`
	}
	DescribeTable("tell a node without BGP sessions from a router that is down",
		func(sessions []string, wantNode, wantRouter string) {
			list := `[` + strings.Join(sessions, ",") + `]`
			got := see(bgpNodeCheck, object(node("n1", "True"), `{"sessions":`+list+`}`))
			if wantNode == "" {
				Expect(got).To(BeNil())
			} else {
				Expect(got).To(HaveKeyWithValue("has-a-session", wantNode))
			}
			Expect(see(bgpNodeCheck, object(node("n1", condFalse), `{"sessions":`+list+`}`))).To(BeNil(), "node not ready")
			got = see(bgpRouterCheck, map[string]any{keyObjects: decode(list)})
			if wantRouter == "" {
				Expect(got).To(BeNil())
			} else {
				Expect(got).To(HaveKeyWithValue("sessions-down", wantRouter))
			}
		},
		Entry("all sessions up", []string{session("n1", "r1", bgpEstablished), session("n2", "r1", bgpEstablished)}, "", ""),
		Entry("this node lost its only session", []string{session("n1", "r1", bgpActive), session("n2", "r1", bgpEstablished)}, "no", ""),
		Entry("this node lost one of two", []string{session("n1", "r1", bgpActive), session("n1", "r2", bgpEstablished),
			session("n2", "r1", bgpEstablished)}, "yes", ""),
		Entry("the other node lost its session", []string{session("n1", "r1", bgpEstablished), session("n2", "r1", "Idle")}, "", ""),
		Entry("every node lost the router", []string{session("n1", "r1", "Connect"), session("n2", "r1", "Connect"),
			session("n1", "r2", bgpEstablished), session("n2", "r2", bgpEstablished)}, "", "r1 from n1 Connect, r1 from n2 Connect"),
		Entry("the only node with a session to a router lost it", []string{session("n1", "r1", bgpActive)}, "", "r1 from n1 Active"),
		Entry("a state that is not filled in yet", []string{`{"metadata":{"name":"s"}}`}, "", ""),
		Entry("no sessions", nil, "", ""),
	)

	It("stay within the cost of an evaluation with 100 nodes and 3 routers", func() {
		for _, status := range []string{bgpEstablished, bgpActive} {
			sessions := make([]string, 0, 300)
			for n := range 100 {
				for r := range 3 {
					st := status
					if n == 0 {
						st = bgpActive
					}
					sessions = append(sessions, session(fmt.Sprintf("node-%03d", n), fmt.Sprintf("10.0.0.%d", r), st))
				}
			}
			list := `[` + strings.Join(sessions, ",") + `]`
			see(bgpNodeCheck, object(node("node-000", "True"), `{"sessions":`+list+`}`))
			see(bgpRouterCheck, map[string]any{keyObjects: decode(list)})
		}
	})

	infraService := `{"metadata":{"name":"dns","namespace":"infra"},"spec":{"type":"ClusterIP","selector":{"app":"dns"}}}`
	endpoints := func(ready string, uids ...string) string {
		out := make([]string, len(uids))
		for i, u := range uids {
			out[i] = `{"addresses":["10.244.0.` + u + `"],"conditions":{"ready":` + ready + `},"targetRef":{"kind":"Pod","name":"dns-` + u +
				`","uid":"` + u + `"}}`
		}
		return `{"metadata":{"name":"dns-x","namespace":"infra","labels":{"kubernetes.io/service-name":"dns"}},"endpoints":[` +
			strings.Join(out, ",") + `]}`
	}
	dnsPods := func(app, ready string) string {
		return `"pods":[{"metadata":{"name":"dns-1","namespace":"infra","uid":"1","labels":{"app":"` + app +
			`"}},"status":{"conditions":[{"type":"Ready","status":"` + ready + `"}]}}]`
	}
	DescribeTable("about the endpoints of infrastructure Services see their fault",
		func(check, doc, related, evidence, want string) {
			got := see(check, object(doc, related))
			if evidence == "" {
				Expect(got).To(BeNil())
				return
			}
			Expect(got).To(HaveKeyWithValue(evidence, want))
		},
		Entry("a ready pod without a slice", missingCheck, infraService, `{`+dnsPods("dns", "True")+`,"slices":[]}`, "selector", "app=dns"),
		Entry("a ready pod, and a slice without a ready endpoint", missingCheck, infraService,
			`{`+dnsPods("dns", "True")+`,"slices":[`+endpoints("false", "1")+`]}`, "selector", "app=dns"),
		Entry("a ready pod and endpoint", missingCheck, infraService,
			`{`+dnsPods("dns", "True")+`,"slices":[`+endpoints("true", "1")+`]}`, "", ""),
		Entry("no ready pod", missingCheck, infraService, `{`+dnsPods("dns", condFalse)+`,"slices":[]}`, "", ""),
		Entry("only a pod of another app", missingCheck, infraService, `{`+dnsPods("web", "True")+`,"slices":[]}`, "", ""),
		Entry("a Service without a selector", missingCheck,
			`{"metadata":{"name":"ext","namespace":"infra"},"spec":{"type":"ClusterIP"}}`, `{`+dnsPods("dns", "True")+`,"slices":[]}`, "", ""),
		Entry("a slice with a pod that is gone", staleEPCheck, endpoints("true", "1", "7"), `{`+dnsPods("dns", "True")+`}`,
			"gone-pods", "dns-7 (10.244.0.7)"),
		Entry("a slice whose pods are there", staleEPCheck, endpoints("true", "1"), `{`+dnsPods("dns", "True")+`}`, "", ""),
		Entry("an empty slice", staleEPCheck, `{"metadata":{"name":"x","namespace":"infra"},"endpoints":null}`, `{"pods":[]}`, "", ""),
	)

	It("see stale connection tracking entries, and none when the table was not read", func() {
		chk := lookup(conntrackCheck)
		for _, tt := range []struct {
			result map[string]any
			want   bool
		}{
			{map[string]any{"ok": false, keyStale: int64(3), "entries": []any{"a to b: 3"}}, true},
			{map[string]any{"ok": true, keyStale: int64(0), "entries": []any{}}, false},
			{map[string]any{"ok": false, keyError: "the API is not available"}, false},
		} {
			got, err := newEngine().EvalBool(ctx, engine.KindCheckNode, string(chk.Spec.FaultWhen),
				map[string]any{keyResult: tt.result, keyNode: map[string]any{}, varMaintenance: []string{}})
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(tt.want))
		}
	})

	peer := func(node, state string, heard bool) string {
		return fmt.Sprintf(`{"node":%q,"address":"10.0.0.2","state":%q,"heard":%t,"mtu":1500,"pathMtu":1400}`, node, state, heard)
	}
	DescribeTable("about the network between nodes see their fault",
		func(check, peers string, maintenance []string, evidence, want string) {
			chk := lookup(check)
			result := map[string]any{"ok": true, "port": int64(8084)}
			if peers != "" {
				result["peers"] = decode(`[` + peers + `]`)
			}
			vars := map[string]any{keyResult: result, keyNode: map[string]any{}, varMaintenance: append([]string{}, maintenance...)}
			fault, err := newEngine().EvalBool(ctx, engine.KindCheckNode, string(chk.Spec.FaultWhen), vars)
			Expect(err).NotTo(HaveOccurred())
			Expect(fault).To(Equal(evidence != ""))
			for _, ev := range chk.Spec.Evidence {
				if !fault {
					break
				}
				val, err := newEngine().EvalEvidence(ctx, engine.KindCheckNode, string(ev.Expression), vars)
				Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
				if string(ev.Name) == evidence {
					Expect(val).To(Equal(want))
				}
			}
		},
		Entry("nothing comes back", unreachableCheck, peer("n2", "silent", false)+","+peer("n3", "ok", true), nil,
			"nothing-comes-back-from", "n2 (10.0.0.2)"),
		Entry("one direction is lost", unreachableCheck, peer("n2", "silent", true)+","+peer("n3", "ok", true), nil,
			"own-packets-lost-to", "n2 (10.0.0.2)"),
		Entry("the count of the others", unreachableCheck, peer("n2", "silent", true)+","+peer("n3", "ok", true), nil,
			"nodes-reached", "1 of 2"),
		Entry("a node in maintenance", unreachableCheck, peer("n2", "silent", false), []string{"n2"}, "", ""),
		Entry("a node without an agent", unreachableCheck, peer("n2", "noAgent", false), nil, "", ""),
		Entry("the test is turned off", unreachableCheck, "", nil, "", ""),
		Entry("large packets are lost", mtuCheck, peer("n2", "mtu", true), nil,
			"large-packets-lost-to", "n2 (10.0.0.2): 1500 bytes are lost, 1400 arrive"),
		Entry("all sizes arrive", mtuCheck, peer("n2", "ok", true), nil, "", ""),
		Entry("no agent answers", blockedCheck, peer("n2", "noAgent", false)+","+peer("n3", "noAgent", false), nil,
			"open-between-the-nodes", "UDP port 8084"),
		Entry("one agent answers", blockedCheck, peer("n2", "noAgent", false)+","+peer("n3", "ok", false), nil, "", ""),
		Entry("the only node", blockedCheck, " ", nil, "", ""),
	)

	It("report an invalid configuration of MetalLB once", func() {
		got := see(configCheck, map[string]any{keyObjects: decode(`[{"metadata":{"name":"controller"},"status":{"result":"Valid"}},
			{"metadata":{"name":"speaker-n1"},"status":{"result":"Invalid","conditions":[
			{"type":"configReconcilerValid","status":"False","message":"peer p has no password"}]}},{"metadata":{"name":"new"}}]`)})
		Expect(got).To(Equal(map[string]string{"seen-by": "speaker-n1", keyError: "configReconcilerValid: peer p has no password"}))
		Expect(see(configCheck, map[string]any{keyObjects: []any{}})).To(BeNil())
	})
})

var _ = Describe("Related and optional objects of a check", func() {
	ctx := context.Background()
	run := func(c *kur8iov1alpha1.KuratioCheck, maxObjects int) (*kur8iov1alpha1.KuratioCheck, []kur8iov1alpha1.KuratioIncident, error) {
		GinkgoHelper()
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(func() {
			Expect(k8sClient.Delete(ctx, c)).To(Succeed())
			Expect(k8sClient.DeleteAllOf(ctx, &kur8iov1alpha1.KuratioIncident{}, client.MatchingLabels{incident.LabelCheck: c.Name})).To(Succeed())
		})
		r := &CheckReconciler{Client: k8sClient, APIReader: k8sClient, RESTMapper: k8sClient.RESTMapper(), Engine: newEngine(),
			Clock: clocktesting.NewFakeClock(testT0), MaxObjects: maxObjects}
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(c)})
		var got kur8iov1alpha1.KuratioCheck
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(c), &got)).To(Succeed())
		var list kur8iov1alpha1.KuratioIncidentList
		Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: c.Name})).To(Succeed())
		return &got, list.Items, err
	}
	check := func(name string, src kur8iov1alpha1.KubernetesSource, fault string) *kur8iov1alpha1.KuratioCheck {
		c := &kur8iov1alpha1.KuratioCheck{Spec: kur8iov1alpha1.CheckSpec{Domain: testDomain, FaultWhen: kur8iov1alpha1.CELExpression(fault),
			Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceKubernetes, Kubernetes: &src}}}
		c.Name = name
		return c
	}
	const missing = "example.com/v1"

	It("compare an object with others, and see that a kind is not served", func() {
		for _, name := range []string{relatedNS, "rel-b"} {
			ns := &corev1.Namespace{}
			ns.Name = name
			Expect(k8sClient.Create(ctx, ns)).To(Succeed())
		}
		cm := &corev1.ConfigMap{}
		cm.Name, cm.Namespace = "here", relatedNS
		Expect(k8sClient.Create(ctx, cm)).To(Succeed())

		src := kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: kindNamespace, Related: []kur8iov1alpha1.RelatedObjects{
			{Name: "maps", APIVersion: "v1", Kind: kindCM}, {Name: "widgets", APIVersion: missing, Kind: "Widget"}}}
		const fault = "object.metadata.name.startsWith('rel-') && !('widgets' in related) && " +
			"related.maps.exists(m, m.metadata.namespace == object.metadata.name && m.metadata.name == 'here')"
		got, incidents, err := run(check(relatedKindName, src, fault), 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Status.LastResult).To(Equal(kur8iov1alpha1.CheckFault))
		Expect(incidents).To(HaveLen(1))
		Expect(incidents[0].Spec.Target.Name).To(Equal(relatedNS))

		By("failing when it cannot read all related objects")
		one := src
		one.FieldSelector = "metadata.name=rel-a"
		for i := range 2 {
			extra := &corev1.ConfigMap{}
			extra.Name, extra.Namespace = fmt.Sprintf("extra-%d", i), relatedNS
			Expect(k8sClient.Create(ctx, extra)).To(Succeed())
		}
		_, incidents, err = run(check(relatedKindName+"-many", one, fault), 1)
		Expect(err).To(MatchError(ContainSubstring("related maps: more than 1 objects")))
		Expect(incidents).To(BeEmpty())
	})

	It("pass without the add-on when the kind is optional, and are invalid when it is not", func() {
		src := kur8iov1alpha1.KubernetesSource{APIVersion: missing, Kind: "Widget", Optional: true,
			Aggregate: &kur8iov1alpha1.AggregateTarget{APIVersion: "v1", Kind: kindNamespace, Name: "x"}}
		// It would be a fault with an empty list too, so the check must not judge.
		got, incidents, err := run(check("optional-kind", src, "size(objects) == 0"), 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Status.LastResult).To(Equal(kur8iov1alpha1.CheckPass))
		Expect(got.Status.Conditions[0].Status).To(BeEquivalentTo("True"))
		Expect(incidents).To(BeEmpty())

		src.Optional = false
		got, _, err = run(check("required-kind", src, "size(objects) == 0"), 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Status.Conditions[0].Status).To(BeEquivalentTo(condFalse))
	})

	It("refuse related objects in a check that aggregates", func() {
		c := check("related-aggregate", kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: "Pod",
			Related:   []kur8iov1alpha1.RelatedObjects{{Name: "maps", APIVersion: "v1", Kind: kindCM}},
			Aggregate: &kur8iov1alpha1.AggregateTarget{APIVersion: "v1", Kind: kindNamespace, Name: "x"}}, "true")
		Expect(k8sClient.Create(ctx, c)).To(MatchError(ContainSubstring("related and aggregate exclude each other")))
	})
})
