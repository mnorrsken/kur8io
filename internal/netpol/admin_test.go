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

func admin(t *testing.T, docs ...string) []AdminPolicy {
	t.Helper()
	out := make([]AdminPolicy, len(docs))
	for i, d := range docs {
		if err := yaml.UnmarshalStrict([]byte(d), &out[i]); err != nil {
			t.Fatalf("%v in %s", err, d)
		}
	}
	return out
}

func TestAdminVerdict(t *testing.T) {
	client := Peer{Pod: pod("infra", map[string]string{"app": "client"}), Namespace: map[string]string{"team": "a"}}
	// As on OKD: the Service has port 53, its pods listen on 5353.
	dns := Peer{Pod: pod("openshift-dns", map[string]string{"dns": "default"}),
		Namespace: map[string]string{"kubernetes.io/metadata.name": "openshift-dns"},
		IPs:       []netip.Addr{netip.MustParseAddr("172.30.0.10"), netip.MustParseAddr("10.128.0.2")}}
	api := Peer{IPs: []netip.Addr{netip.MustParseAddr("192.0.2.1")}}
	udp := Port{Protocol: corev1.ProtocolUDP, Numbers: []int32{53, 5353}, Listen: []int32{5353}}
	tcp := Port{Protocol: corev1.ProtocolTCP, Numbers: []int32{443, 6443}, Listen: []int32{6443}}
	const (
		all      = "subject: {namespaces: {}}"
		toAll    = "to: [{namespaces: {}}]"
		denyAll  = "{action: Deny, " + toAll + "}"
		allowAll = "{action: Allow, " + toAll + "}"
	)
	policy := func(name, priority, subject, rules string) string {
		return "{metadata: {name: " + name + "}, spec: {priority: " + priority + ", " + subject + ", egress: [" + rules + "]}}"
	}
	for name, tt := range map[string]struct {
		policies []string
		dns, api Verdict
		by       string
	}{
		"none":                       {nil, NoVerdict, NoVerdict, ""},
		"deny all pods":              {[]string{policy("p", "5", all, denyAll)}, Denied, NoVerdict, "p"},
		"another namespace's pods":   {[]string{policy("p", "5", "subject: {namespaces: {matchLabels: {team: b}}}", denyAll)}, NoVerdict, NoVerdict, ""},
		"these pods":                 {[]string{policy("p", "5", "subject: {pods: {namespaceSelector: {matchLabels: {team: a}}, podSelector: {matchLabels: {app: client}}}}", denyAll)}, Denied, NoVerdict, "p"},
		"other pods there":           {[]string{policy("p", "5", "subject: {pods: {namespaceSelector: {}, podSelector: {matchLabels: {app: web}}}}", denyAll)}, NoVerdict, NoVerdict, ""},
		"the first rule counts":      {[]string{policy("p", "5", all, allowAll+", "+denyAll)}, Allowed, NoVerdict, ""},
		"pass skips the rest":        {[]string{policy("p", "5", all, "{action: Pass, "+toAll+"}, "+denyAll)}, NoVerdict, NoVerdict, ""},
		"the lowest number first":    {[]string{policy("p", "7", all, denyAll), policy("q", "3", all, allowAll)}, Allowed, NoVerdict, ""},
		"two with the same priority": {[]string{policy("p", "5", all, denyAll), policy("q", "5", all, allowAll)}, Unsure, NoVerdict, ""},
		"allows the Service's port, not the pods'": {[]string{policy("p", "5", all,
			"{action: Allow, "+toAll+", ports: [{portNumber: {protocol: UDP, port: 53}}]}, "+denyAll)}, Denied, NoVerdict, "p"},
		"allows the pods' port": {[]string{policy("p", "5", all,
			"{action: Allow, "+toAll+", ports: [{portNumber: {protocol: UDP, port: 5353}}]}, "+denyAll)}, Allowed, NoVerdict, ""},
		"by the port's name": {[]string{policy("p", "5", all,
			"{action: Allow, "+toAll+", ports: [{namedPort: dns}]}, "+denyAll)}, Allowed, NoVerdict, ""},
		"a range for another protocol": {[]string{policy("p", "5", all,
			"{action: Deny, "+toAll+", ports: [{portRange: {protocol: TCP, start: 1, end: 65535}}]}")}, NoVerdict, NoVerdict, ""},
		"a range": {[]string{policy("p", "5", all,
			"{action: Deny, to: [{networks: [0.0.0.0/0]}], ports: [{portRange: {protocol: TCP, start: 6000, end: 7000}}]}")}, NoVerdict, Denied, "p"},
		"every address":              {[]string{policy("p", "5", all, "{action: Deny, to: [{networks: [0.0.0.0/0]}]}")}, Denied, Denied, "p"},
		"the Service's address only": {[]string{policy("p", "5", all, "{action: Deny, to: [{networks: [172.30.0.0/16]}]}")}, Unsure, NoVerdict, ""},
		"nodes":                      {[]string{policy("p", "5", all, "{action: Deny, to: [{nodes: {}}]}")}, NoVerdict, Unsure, ""},
	} {
		// nodes is a field this package does not know: read it leniently.
		var policies []AdminPolicy
		if name == "nodes" {
			policies = make([]AdminPolicy, 1)
			if err := yaml.Unmarshal([]byte(tt.policies[0]), &policies[0]); err != nil {
				t.Fatal(err)
			}
		} else {
			policies = admin(t, tt.policies...)
		}
		got, by := AdminVerdict(policies, networkingv1.PolicyTypeEgress, client, dns, udp)
		gotAPI, byAPI := AdminVerdict(policies, networkingv1.PolicyTypeEgress, client, api, tcp)
		if got != tt.dns || gotAPI != tt.api {
			t.Errorf("%s: DNS %v, API %v; want %v and %v", name, got, gotAPI, tt.dns, tt.api)
		}
		for _, p := range []*AdminPolicy{by, byAPI} {
			if p != nil && p.Name != tt.by {
				t.Errorf("%s: %s is to blame; want %q", name, p.Name, tt.by)
			}
		}
	}

	// A policy that a node could not set up may not be in force.
	broken := admin(t, "{metadata: {name: p}, spec: {priority: 500, "+all+", egress: ["+denyAll+"]}, "+
		"status: {conditions: [{type: Ready-In-Zone-n1, status: 'False'}]}}")
	if got, _ := AdminVerdict(broken, networkingv1.PolicyTypeEgress, client, dns, udp); got != Unsure {
		t.Errorf("not enforced: %v; want unsure", got)
	}
	// Into the DNS server, whose own port counts.
	in := admin(t, "{metadata: {name: p}, spec: {priority: 5, subject: {namespaces: {matchLabels: {kubernetes.io/metadata.name: openshift-dns}}}, "+
		"ingress: [{action: Deny, from: [{namespaces: {matchLabels: {team: a}}}], ports: [{namedPort: dns}]}]}}")
	if got, _ := AdminVerdict(in, networkingv1.PolicyTypeIngress, dns, client, udp); got != Denied {
		t.Errorf("ingress: %v; want denied", got)
	}
}
