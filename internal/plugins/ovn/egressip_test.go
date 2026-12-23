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

package ovn

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/yaml"

	"github.com/mnorrsken/kur8io/pkg/plugin/plugintest"
	pb "github.com/mnorrsken/kur8io/pkg/plugin/v1alpha1"
)

const (
	shop        = "shop"
	webPod      = "shop/web"
	policyTable = "Logical_Router_Policy"
	natTable    = "NAT"
)

// northbound serves tables as an OVSDB server does, and returns its socket.
// Each connection gets the next of the states; the last one stays. It fails
// the test on anything but a select.
func northbound(t *testing.T, states ...map[string][]string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "nb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(func() { _ = l.Close() })
	wg.Go(func() {
		for n := 0; ; n++ {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			var req struct {
				Method string            `json:"method"`
				ID     any               `json:"id"`
				Params []json.RawMessage `json:"params"`
			}
			if err := json.NewDecoder(conn).Decode(&req); err != nil {
				t.Errorf("reading the request: %v", err)
			}
			// The server may ask first whether the client lives.
			_, _ = conn.Write([]byte(`{"id":"echo","method":"echo","params":[]}`))
			state := states[min(n, len(states)-1)]
			results := []string{}
			for _, p := range req.Params[1:] {
				var op struct{ Op, Table string }
				if err := json.Unmarshal(p, &op); err != nil || op.Op != "select" || req.Method != "transact" {
					t.Errorf("the plugin sent %s %s (%v)", req.Method, p, err)
				}
				results = append(results, `{"rows":[`+strings.Join(state[op.Table], ",")+`]}`)
			}
			_, _ = conn.Write([]byte(`{"id":"kur8io","error":null,"result":[` + strings.Join(results, ",") + `]}`))
			_ = conn.Close()
		}
	})
	return path
}

func ids(pairs ...string) string {
	var out []string
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, `["`+pairs[i]+`","`+pairs[i+1]+`"]`)
	}
	return `["map",[` + strings.Join(out, ",") + `]]`
}

func policyRow(name, ip string) string {
	return `{"match":"ip4.src == ` + ip + `","external_ids":` + ids(idName, name, idOwner, ownerEgressIP) + `}`
}

func natRow(ip, external, owner string) string {
	own := ids()
	if owner != "" {
		own = ids(idOwner, owner)
	}
	return `{"logical_ip":"` + ip + `","external_ip":"` + external + `","external_ids":` + own + `}`
}

func portRow(pod string) string {
	return `{"name":"shop_` + pod + `","external_ids":` + ids("namespace", shop, "pod", "true") + `}`
}

func newPod(name, node, ip string, change func(*corev1.Pod)) *corev1.Pod {
	start := metav1.NewTime(at.Add(-time.Hour))
	p := &corev1.Pod{Namespace: shop, Name: name, Labels: map[string]string{"app": name},
		Spec:   corev1.PodSpec{NodeName: node},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, StartTime: &start, PodIPs: []corev1.PodIP{{IP: ip}}}}
	if change != nil {
		change(p)
	}
	return p
}

func newNamespace(labels map[string]string) *corev1.Namespace {
	return &corev1.Namespace{Name: shop, Labels: labels}
}

// apiPlugin is a plugin on node n1 (10.0.0.1/24) with an API that has the
// objects and the EgressIPs. The fake client ignores field selectors, so it
// filters pods by node itself.
func apiPlugin(t *testing.T, socket string, egress []string, objects ...runtime.Object) *Plugin {
	t.Helper()
	node := &corev1.Node{Name: "n1", Annotations: map[string]string{annotationPrimary: `{"ipv4":"10.0.0.1/24"}`}}
	kube := fake.NewClientset(append(objects, node)...)
	kube.PrependReactor("list", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		la := a.(k8stesting.ListAction)
		on, one := la.GetListRestrictions().Fields.RequiresExactMatch("spec.nodeName")
		list := &corev1.PodList{}
		for _, o := range objects {
			if p, ok := o.(*corev1.Pod); ok && (!one || p.Spec.NodeName == on) &&
				(la.GetNamespace() == "" || la.GetNamespace() == p.Namespace) {
				list.Items = append(list.Items, *p)
			}
		}
		return true, list, nil
	})
	eips := make([]runtime.Object, 0, len(egress))
	for _, doc := range egress {
		u := &unstructured.Unstructured{}
		if err := yaml.Unmarshal([]byte(doc), &u.Object); err != nil {
			t.Fatal(err)
		}
		u.SetAPIVersion("k8s.ovn.org/v1")
		u.SetKind("EgressIP")
		eips = append(eips, u)
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{egressIPs: "EgressIPList"}, eips...)
	return &Plugin{Node: "n1", Northbound: socket, Kube: kube, Dynamic: dyn, Recheck: time.Millisecond,
		Now: func() time.Time { return at }}
}

func probe(t *testing.T, p *Plugin, name string) (*pb.ProbeResponse, error) {
	t.Helper()
	_, c := plugintest.Serve(t, p.SDK("test"))
	return c.Probe(context.Background(), &pb.ProbeRequest{Probe: name, Node: "n1"})
}

func TestEgressIP(t *testing.T) {
	const (
		eip      = "{metadata: {name: out}, spec: {namespaceSelector: {matchLabels: {team: a}}}, status: {items: [{node: n1, egressIP: 10.0.0.9}]}}"
		eipOnN2  = "{metadata: {name: out}, spec: {namespaceSelector: {matchLabels: {team: a}}}, status: {items: [{node: n2, egressIP: 10.0.0.9}]}}"
		eipWeb   = "{metadata: {name: web}, spec: {namespaceSelector: {matchLabels: {team: a}}, podSelector: {matchLabels: {app: web}}}, status: {items: [{node: n1, egressIP: 10.0.0.8}]}}"
		eipOther = "{metadata: {name: out}, spec: {namespaceSelector: {matchLabels: {team: a}}}, status: {items: [{node: n1, egressIP: 192.168.7.9}]}}"
		eipNone  = "{metadata: {name: out}, spec: {namespaceSelector: {matchLabels: {team: a}}}}"
	)
	team := map[string]string{"team": "a"}
	ns, web, far := newNamespace(team), newPod("web", "n1", "10.128.0.5", nil), newPod("far", "n2", "10.128.2.5", nil)
	policies := []string{policyRow("out_shop/web", "10.128.0.5")}
	both := []string{natRow("10.128.0.5", "10.0.0.9", ownerEgressIP), natRow("10.128.2.5", "10.0.0.9", ownerEgressIP)}
	good := map[string][]string{policyTable: policies, natTable: both}
	plain := natRow("10.128.0.5", "10.0.0.1", "")
	cases := map[string]struct {
		egress  []string
		objects []runtime.Object
		states  []map[string][]string
		pods    []any
		missing []any
		node    float64
		checked float64
	}{
		"applied": {egress: []string{eip}, states: []map[string][]string{good}, checked: 3},
		"a pod's translation is the node's": {egress: []string{eip}, checked: 3,
			states: []map[string][]string{{policyTable: policies, natTable: {plain, both[1]}}},
			pods:   []any{webPod}, missing: []any{partSNAT}, node: 1},
		"no translation at all": {egress: []string{eip}, checked: 3,
			states: []map[string][]string{{policyTable: policies, natTable: {both[1]}}},
			pods:   []any{webPod}, missing: []any{partSNAT}},
		"a pod on another node leaves here": {egress: []string{eip}, checked: 3,
			states: []map[string][]string{{policyTable: policies, natTable: {both[0]}}},
			pods:   []any{"shop/far"}, missing: []any{partSNAT}},
		"no policy, the cluster's network is translated": {egress: []string{eipOnN2}, checked: 1,
			states: []map[string][]string{{natTable: {natRow("10.128.0.0/14", "10.0.0.1", "")}}},
			pods:   []any{webPod}, missing: []any{partPolicy}, node: 1},
		"the policy has an old address": {egress: []string{eipOnN2}, checked: 1,
			states: []map[string][]string{{policyTable: {policyRow("out_shop/web", "10.128.0.4")}}},
			pods:   []any{webPod}, missing: []any{partPolicy}},
		"right a moment later": {egress: []string{eip}, checked: 3,
			states: []map[string][]string{{}, good}},
		"two EgressIPs for a pod, one serves it": {egress: []string{eip, eipWeb}, checked: 2,
			states: []map[string][]string{{policyTable: {policyRow("web_shop/web", "10.128.0.5")}, natTable: {both[1]}}}},
		"two EgressIPs for a pod, none serves it": {egress: []string{eip, eipWeb}, checked: 2,
			states: []map[string][]string{{natTable: {both[1]}}}, pods: []any{webPod}, missing: []any{partPolicy}},
		"an address on another network card": {egress: []string{eipOther}, checked: 1,
			states: []map[string][]string{{policyTable: policies}}},
		"not assigned": {egress: []string{eipNone}, states: []map[string][]string{{}}},
		"no EgressIP":  {states: []map[string][]string{{}}},
		"pods without a network of OVN's": {egress: []string{eip}, states: []map[string][]string{{}}, objects: []runtime.Object{ns,
			newPod("host", "n1", "10.0.0.1", func(p *corev1.Pod) { p.Spec.HostNetwork = true }),
			newPod("done", "n1", "10.128.0.6", func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded }),
			newPod("new", "n1", "10.128.0.7", func(p *corev1.Pod) {
				start := metav1.NewTime(at.Add(-time.Minute))
				p.Status.StartTime = &start
			})}},
		"a namespace with a network of its own": {egress: []string{eip}, states: []map[string][]string{{}}, objects: []runtime.Object{
			newNamespace(map[string]string{"team": "a", labelUserNetwork: ""}), web}},
		"another namespace": {egress: []string{eip}, states: []map[string][]string{{}}, objects: []runtime.Object{newNamespace(nil), web}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if tc.objects == nil {
				tc.objects = []runtime.Object{ns, web, far}
			}
			resp, err := probe(t, apiPlugin(t, northbound(t, tc.states...), tc.egress, tc.objects...), "EgressIP")
			if err != nil {
				t.Fatal(err)
			}
			v := resp.GetValues().AsMap()
			if tc.pods == nil {
				tc.pods, tc.missing = []any{}, []any{}
			}
			if resp.GetOk() != (len(tc.pods) == 0) || !reflect.DeepEqual(v["pods"], tc.pods) ||
				!reflect.DeepEqual(v["missing"], tc.missing) || v["nodeAddressCount"] != tc.node || v["checked"] != tc.checked {
				t.Errorf("ok %v, error %q, values %v", resp.GetOk(), resp.GetError(), v)
			}
		})
	}
}

func TestLogicalPorts(t *testing.T) {
	ns, web := newNamespace(nil), newPod("web", "n1", "10.128.0.5", nil)
	far := newPod("far", "n2", "10.128.2.5", nil)
	host := newPod("host", "n1", "10.0.0.1", func(p *corev1.Pod) { p.Spec.HostNetwork = true })
	ending := newPod("ending", "n1", "10.128.0.6", func(p *corev1.Pod) {
		now := metav1.NewTime(at)
		p.DeletionTimestamp = &now
	})
	other := newPod("other", "n1", "10.128.0.8", nil)
	for name, tc := range map[string]struct {
		rows           []string
		missing, stale []any
	}{
		"in step":           {rows: []string{portRow("web"), portRow("other"), portRow("ending")}},
		"a pod without one": {rows: []string{portRow("web")}, missing: []any{"shop/other"}},
		"one without a pod": {rows: []string{portRow("web"), portRow("other"), portRow("gone")},
			stale: []any{"shop/gone"}},
		"a port on another network": {rows: []string{portRow("web"), portRow("other"),
			`{"name":"blue_shop_web","external_ids":` + ids("namespace", shop, "pod", "true") + `}`}},
	} {
		t.Run(name, func(t *testing.T) {
			p := apiPlugin(t, northbound(t, map[string][]string{"Logical_Switch_Port": tc.rows}), nil, ns, web, far, host, ending, other)
			resp, err := probe(t, p, "LogicalPorts")
			if err != nil {
				t.Fatal(err)
			}
			v := resp.GetValues().AsMap()
			if tc.missing == nil {
				tc.missing = []any{}
			}
			if tc.stale == nil {
				tc.stale = []any{}
			}
			if resp.GetOk() != (len(tc.missing)+len(tc.stale) == 0) || !reflect.DeepEqual(v["missing"], tc.missing) ||
				!reflect.DeepEqual(v["stale"], tc.stale) {
				t.Errorf("ok %v, error %q, values %v", resp.GetOk(), resp.GetError(), v)
			}
		})
	}
	// Without a single port the database is not what the probe thinks it is.
	p := apiPlugin(t, northbound(t, map[string][]string{}), nil, ns, web)
	if resp, err := probe(t, p, "LogicalPorts"); err == nil {
		t.Errorf("an empty database: %v; want an error", resp)
	}
}

// Whatever the probes cannot read is an error, and never a fault.
func TestUnreadable(t *testing.T) {
	ns, web := newNamespace(nil), newPod("web", "n1", "10.128.0.5", nil)
	eip := "{metadata: {name: out}, spec: {namespaceSelector: {}}, status: {items: [{node: n1, egressIP: 10.0.0.9}]}}"
	for name, change := range map[string]func(*Plugin){
		"no database":   func(p *Plugin) { p.Northbound += "x" },
		"no API access": func(p *Plugin) { p.Kube, p.Dynamic = nil, nil },
		"the API fails": func(p *Plugin) {
			p.Kube.(*fake.Clientset).PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, errors.New("no")
			})
		},
	} {
		for _, pr := range []string{"EgressIP", "LogicalPorts"} {
			p := apiPlugin(t, northbound(t, map[string][]string{}), []string{eip}, ns, web)
			change(p)
			if resp, err := probe(t, p, pr); err == nil {
				t.Errorf("%s, %s: %v; want an error", name, pr, resp)
			}
		}
	}
}

func TestReadRowsRefused(t *testing.T) {
	for name, answer := range map[string]string{
		"an error":             `{"id":"kur8io","error":{"error":"not allowed"},"result":null}`,
		"an unknown table":     `{"id":"kur8io","error":null,"result":[{"error":"unknown table","details":"no NAT"}]}`,
		"no result":            `{"id":"kur8io","error":null,"result":[]}`,
		"half an answer":       `{"id":"kur8io","error":null,"res`,
		"another call's reply": `{"id":"x","error":null,"result":[{"rows":[]}]}`,
	} {
		path := filepath.Join(t.TempDir(), "s")
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			_ = json.NewDecoder(conn).Decode(&struct{}{})
			_, _ = conn.Write([]byte(answer))
			_ = conn.Close()
		}()
		if rows, err := readRows(context.Background(), path, table{name: natTable}); err == nil {
			t.Errorf("%s: %v; want an error", name, rows)
		}
		_ = l.Close()
	}
}
