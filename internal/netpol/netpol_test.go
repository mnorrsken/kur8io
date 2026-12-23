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

package netpol

import (
	"net/netip"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"sigs.k8s.io/yaml"
)

func policy(t *testing.T, spec string) networkingv1.NetworkPolicy {
	t.Helper()
	p := networkingv1.NetworkPolicy{Name: "p", Namespace: "infra"}
	if err := yaml.Unmarshal([]byte(spec), &p.Spec); err != nil {
		t.Fatal(err)
	}
	return p
}

func pod(namespace string, labels map[string]string) *corev1.Pod {
	return &corev1.Pod{Name: "x", Namespace: namespace, Labels: labels, Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Ports: []corev1.ContainerPort{{Name: "dns", ContainerPort: 5353, Protocol: corev1.ProtocolUDP},
			{Name: "web", ContainerPort: 5353}}}}}}
}

func TestEgress(t *testing.T) {
	client := pod("infra", map[string]string{"app": "client"})
	dns := Peer{Pod: pod("kube-system", map[string]string{"k8s-app": "kube-dns"}),
		Namespace: map[string]string{"kubernetes.io/metadata.name": "kube-system"},
		IPs:       []netip.Addr{netip.MustParseAddr("10.96.0.10"), netip.MustParseAddr("10.244.0.2")}}
	api := Peer{IPs: []netip.Addr{netip.MustParseAddr("192.0.2.1")}}
	udp := Port{Protocol: corev1.ProtocolUDP, Numbers: []int32{53, 5353}}
	tcp := Port{Protocol: corev1.ProtocolTCP, Numbers: []int32{443, 6443}}
	for name, tt := range map[string]struct {
		spec      string
		isolating bool
		dns, api  bool
	}{
		"deny all":                     {"{podSelector: {}, policyTypes: [Egress]}", true, false, false},
		"only ingress":                 {"{podSelector: {}, policyTypes: [Ingress]}", false, false, false},
		"another pod":                  {"{podSelector: {matchLabels: {app: web}}, policyTypes: [Egress]}", false, false, false},
		"types left out, with egress":  {"{podSelector: {}, egress: [{}]}", true, true, true},
		"types left out, no egress":    {"{podSelector: {}}", false, false, false},
		"every peer, port 53":          {"{podSelector: {}, policyTypes: [Egress], egress: [{ports: [{port: 53, protocol: UDP}]}]}", true, true, false},
		"port 53 of TCP only":          {"{podSelector: {}, policyTypes: [Egress], egress: [{ports: [{port: 53}]}]}", true, false, false},
		"UDP, any port":                {"{podSelector: {}, policyTypes: [Egress], egress: [{ports: [{protocol: UDP}]}]}", true, true, false},
		"the port by name":             {"{podSelector: {}, policyTypes: [Egress], egress: [{ports: [{port: dns, protocol: UDP}]}]}", true, true, false},
		"the name of a TCP port":       {"{podSelector: {}, policyTypes: [Egress], egress: [{ports: [{port: web, protocol: UDP}]}]}", true, false, false},
		"a range of ports":             {"{podSelector: {}, policyTypes: [Egress], egress: [{ports: [{port: 6000, endPort: 7000}]}]}", true, false, true},
		"a range that ends before":     {"{podSelector: {}, policyTypes: [Egress], egress: [{ports: [{port: 6000, endPort: 6442}]}]}", true, false, false},
		"pods of the same namespace":   {"{podSelector: {}, policyTypes: [Egress], egress: [{to: [{podSelector: {}}]}]}", true, false, false},
		"all namespaces":               {"{podSelector: {}, policyTypes: [Egress], egress: [{to: [{namespaceSelector: {}}]}]}", true, true, false},
		"that namespace, those pods":   {"{podSelector: {}, policyTypes: [Egress], egress: [{to: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: kube-system}}, podSelector: {matchLabels: {k8s-app: kube-dns}}}]}]}", true, true, false},
		"that namespace, other pods":   {"{podSelector: {}, policyTypes: [Egress], egress: [{to: [{namespaceSelector: {}, podSelector: {matchLabels: {k8s-app: coredns}}}]}]}", true, false, false},
		"an expression":                {"{podSelector: {matchExpressions: [{key: app, operator: In, values: [client]}]}, policyTypes: [Egress], egress: [{to: [{namespaceSelector: {matchExpressions: [{key: kubernetes.io/metadata.name, operator: NotIn, values: [x]}]}}]}]}", true, true, false},
		"all addresses":                {"{podSelector: {}, policyTypes: [Egress], egress: [{to: [{ipBlock: {cidr: 0.0.0.0/0}}]}]}", true, true, true},
		"all but private addresses":    {"{podSelector: {}, policyTypes: [Egress], egress: [{to: [{ipBlock: {cidr: 0.0.0.0/0, except: [10.0.0.0/8]}}]}]}", true, false, true},
		"the Service's address":        {"{podSelector: {}, policyTypes: [Egress], egress: [{to: [{ipBlock: {cidr: 10.96.0.10/32}}]}]}", true, true, false},
		"two rules, the second is DNS": {"{podSelector: {}, policyTypes: [Egress], egress: [{to: [{podSelector: {}}]}, {to: [{namespaceSelector: {}}], ports: [{port: 53, protocol: UDP}]}]}", true, true, false},
		"right peer, wrong port":       {"{podSelector: {}, policyTypes: [Egress], egress: [{to: [{namespaceSelector: {}}], ports: [{port: 80, protocol: UDP}]}]}", true, false, false},
	} {
		by := Isolating([]networkingv1.NetworkPolicy{policy(t, tt.spec)}, client, networkingv1.PolicyTypeEgress)
		if (len(by) == 1) != tt.isolating {
			t.Errorf("%s: limited by %d policies", name, len(by))
			continue
		}
		if got := EgressAllowed(by, dns, udp); got != tt.dns {
			t.Errorf("%s: DNS allowed: %t", name, got)
		}
		if got := EgressAllowed(by, api, tcp); got != tt.api {
			t.Errorf("%s: the API allowed: %t", name, got)
		}
	}
	// What one of two policies allows is allowed.
	both := []networkingv1.NetworkPolicy{policy(t, "{podSelector: {}, policyTypes: [Egress]}"),
		policy(t, "{podSelector: {matchLabels: {app: client}}, policyTypes: [Egress], egress: [{ports: [{port: 53, protocol: UDP}]}]}")}
	if by := Isolating(both, client, networkingv1.PolicyTypeEgress); len(by) != 2 || !EgressAllowed(by, dns, udp) || EgressAllowed(by, api, tcp) {
		t.Errorf("two policies: %d", len(by))
	}
}

func TestIngress(t *testing.T) {
	server := pod("infra", map[string]string{"k8s-app": "kube-dns"})
	udp := Port{Protocol: corev1.ProtocolUDP, Numbers: []int32{53, 5353}}
	same := Peer{Pod: pod("infra", nil), IPs: []netip.Addr{netip.MustParseAddr("10.244.0.7")}}
	other := Peer{Pod: pod("web", nil), Namespace: map[string]string{"team": "a"}, IPs: []netip.Addr{netip.MustParseAddr("10.244.0.8")}}
	for name, tt := range map[string]struct {
		spec        string
		same, other bool
	}{
		"deny all":           {"{podSelector: {}}", false, false},
		"the same namespace": {"{podSelector: {}, ingress: [{from: [{podSelector: {}}]}]}", true, false},
		"team a":             {"{podSelector: {}, ingress: [{from: [{namespaceSelector: {matchLabels: {team: a}}}]}]}", false, true},
		"the server's port":  {"{podSelector: {}, ingress: [{ports: [{port: dns, protocol: UDP}]}]}", true, true},
		"metrics only":       {"{podSelector: {}, ingress: [{ports: [{port: 9153}]}]}", false, false},
	} {
		by := Isolating([]networkingv1.NetworkPolicy{policy(t, tt.spec)}, server, networkingv1.PolicyTypeIngress)
		if len(by) != 1 {
			t.Fatalf("%s: limited by %d policies", name, len(by))
		}
		if got := IngressAllowed(by, server, same, udp); got != tt.same {
			t.Errorf("%s: from the same namespace: %t", name, got)
		}
		if got := IngressAllowed(by, server, other, udp); got != tt.other {
			t.Errorf("%s: from another namespace: %t", name, got)
		}
	}
}
