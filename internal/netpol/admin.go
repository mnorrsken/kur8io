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
	"cmp"
	"net/netip"
	"slices"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AdminPolicy is an AdminNetworkPolicy or a BaselineAdminNetworkPolicy
// (policy.networking.k8s.io/v1alpha1), with the fields that matter here.
type AdminPolicy struct {
	metav1.ObjectMeta `json:"metadata"`

	Spec struct {
		// Priority: the lowest number goes first. The baseline has none.
		Priority int32        `json:"priority"`
		Subject  AdminSubject `json:"subject"`
		Ingress  []AdminRule  `json:"ingress"`
		Egress   []AdminRule  `json:"egress"`
	} `json:"spec"`
	Status struct {
		Conditions []metav1.Condition `json:"conditions"`
	} `json:"status"`
}

// AdminSubject selects pods: all of some namespaces, or some of them.
type AdminSubject struct {
	Namespaces *metav1.LabelSelector `json:"namespaces"`
	Pods       *AdminPods            `json:"pods"`
}

// AdminPods selects pods by the labels of their namespace and their own.
type AdminPods struct {
	NamespaceSelector metav1.LabelSelector `json:"namespaceSelector"`
	PodSelector       metav1.LabelSelector `json:"podSelector"`
}

// AdminRule is one rule. From is set for ingress, To for egress.
type AdminRule struct {
	Action string      `json:"action"`
	From   []AdminPeer `json:"from"`
	To     []AdminPeer `json:"to"`
	Ports  []AdminPort `json:"ports"`
}

// AdminPeer has one field set.
type AdminPeer struct {
	AdminSubject `json:",inline"`

	Networks []string `json:"networks"`
}

// AdminPort has one field set.
type AdminPort struct {
	PortNumber *struct {
		Protocol corev1.Protocol `json:"protocol"`
		Port     int32           `json:"port"`
	} `json:"portNumber"`
	NamedPort *string `json:"namedPort"`
	PortRange *struct {
		Protocol corev1.Protocol `json:"protocol"`
		Start    int32           `json:"start"`
		End      int32           `json:"end"`
	} `json:"portRange"`
}

// Verdict is what admin policies say about a connection.
type Verdict int

const (
	// NoVerdict leaves the connection to the next tier.
	NoVerdict Verdict = iota
	// Allowed and Denied are final.
	Allowed
	Denied
	// Unsure: a rule may match or not. Treat it as Allowed.
	Unsure
)

// Actions of a rule.
const (
	actionAllow = "Allow"
	actionDeny  = "Deny"
	actionPass  = "Pass"
)

// match says whether something matches; the API leaves some of it open.
type match int

const (
	no match = iota
	maybe
	yes
)

// AdminVerdict goes through the policies in their order and returns what the
// first rule that matches says about a connection between pod, the policies'
// subject, and other, with the policy that denies it. dir is the direction
// seen from pod; port is one of the end that listens.
func AdminVerdict(policies []AdminPolicy, dir networkingv1.PolicyType, pod, other Peer, port Port) (Verdict, *AdminPolicy) {
	sorted := make([]*AdminPolicy, len(policies))
	for i := range policies {
		sorted[i] = &policies[i]
	}
	slices.SortStableFunc(sorted, func(a, b *AdminPolicy) int { return cmp.Compare(a.Spec.Priority, b.Spec.Priority) })
	server := other.Pod
	if dir == networkingv1.PolicyTypeIngress {
		server = pod.Pod
	}
	for i, p := range sorted {
		if p.Spec.Subject.matches(pod) != yes {
			continue
		}
		rules := p.Spec.Egress
		if dir == networkingv1.PolicyTypeIngress {
			rules = p.Spec.Ingress
		}
		for _, r := range rules {
			m := min(r.matchesPeer(dir, other), r.matchesPort(port, server))
			switch {
			case m == no:
				continue
			case m == maybe, !p.enforced(), sharesPriority(sorted, i, pod):
				return Unsure, nil
			case r.Action == actionAllow:
				return Allowed, nil
			case r.Action == actionDeny:
				return Denied, p
			case r.Action == actionPass:
				return NoVerdict, nil
			}
			return Unsure, nil
		}
	}
	return NoVerdict, nil
}

// enforced is false when a node says that it could not set the policy up.
func (p *AdminPolicy) enforced() bool {
	return !slices.ContainsFunc(p.Status.Conditions, func(c metav1.Condition) bool { return c.Status == metav1.ConditionFalse })
}

// sharesPriority says whether another policy for the pod has the priority of
// sorted[i]. Which of the two goes first is not defined.
func sharesPriority(sorted []*AdminPolicy, i int, pod Peer) bool {
	return slices.ContainsFunc(sorted, func(p *AdminPolicy) bool {
		return p != sorted[i] && p.Spec.Priority == sorted[i].Spec.Priority && p.Spec.Subject.matches(pod) == yes
	})
}

func (s AdminSubject) matches(p Peer) match {
	switch {
	case s.Namespaces == nil && s.Pods == nil:
		return maybe
	case p.Pod == nil:
		// These select pods on the pod network only.
		return no
	case s.Namespaces != nil && selects(s.Namespaces, p.Namespace):
		return yes
	case s.Pods != nil && selects(&s.Pods.NamespaceSelector, p.Namespace) && selects(&s.Pods.PodSelector, p.Pod.Labels):
		return yes
	}
	return no
}

func (r AdminRule) matchesPeer(dir networkingv1.PolicyType, other Peer) match {
	peers := r.To
	if dir == networkingv1.PolicyTypeIngress {
		peers = r.From
	}
	best := no
	for _, p := range peers {
		m := p.matches(other)
		if len(p.Networks) > 0 {
			m = inNetworks(p.Networks, other.IPs)
		} else if p.Namespaces == nil && p.Pods == nil && other.Pod != nil {
			// "nodes" or something newer. A pod is not a node.
			m = no
		}
		best = max(best, m)
	}
	return best
}

// inNetworks is maybe when only some of the addresses are in the networks: a
// Service's and its pod's are both among them.
func inNetworks(networks []string, ips []netip.Addr) match {
	n := 0
	for _, ip := range ips {
		if slices.ContainsFunc(networks, func(s string) bool {
			p, err := netip.ParsePrefix(s)
			return err == nil && p.Contains(ip)
		}) {
			n++
		}
	}
	return some(n, len(ips))
}

func some(n, all int) match {
	switch n {
	case 0:
		return no
	case all:
		return yes
	}
	return maybe
}

func (r AdminRule) matchesPort(port Port, server *corev1.Pod) match {
	if len(r.Ports) == 0 {
		return yes
	}
	best := no
	for _, p := range r.Ports {
		m := maybe
		switch {
		case p.PortNumber != nil:
			m = inRange(port, p.PortNumber.Protocol, p.PortNumber.Port, p.PortNumber.Port)
		case p.PortRange != nil:
			m = inRange(port, p.PortRange.Protocol, p.PortRange.Start, p.PortRange.End)
		case p.NamedPort != nil && server != nil:
			m = no
			for _, n := range named(server, *p.NamedPort, port.Protocol) {
				if slices.Contains(port.Listen, n) {
					m = yes
				}
			}
		}
		best = max(best, m)
	}
	return best
}

func inRange(port Port, protocol corev1.Protocol, first, last int32) match {
	if cmpProtocol(protocol) != port.Protocol {
		return no
	}
	n := 0
	for _, p := range port.Listen {
		if p >= first && p <= last {
			n++
		}
	}
	return some(n, len(port.Listen))
}

// named returns the numbers of a pod's container ports with the name.
func named(pod *corev1.Pod, name string, protocol corev1.Protocol) []int32 {
	var out []int32
	for _, c := range pod.Spec.Containers {
		for _, p := range c.Ports {
			if p.Name == name && cmpProtocol(p.Protocol) == protocol {
				out = append(out, p.ContainerPort)
			}
		}
	}
	return out
}

// NamedPort returns the number a Service's named target port has in a pod, 0
// if the pod has no such port.
func NamedPort(pod *corev1.Pod, name string, protocol corev1.Protocol) int32 {
	if n := named(pod, name, protocol); len(n) > 0 {
		return n[0]
	}
	return 0
}
