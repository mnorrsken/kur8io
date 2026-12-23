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

// Package netpol says whether NetworkPolicies let traffic through. It reads
// the policies only; it sends nothing. Where the API leaves the meaning to the
// network plugin, it says "allowed", so that it never blames a policy that
// some plugins let through.
package netpol

import (
	"net/netip"
	"slices"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// Peer is one end of a connection.
type Peer struct {
	// Pod is nil for an end that is not on the pod network, such as an API
	// server: only an ipBlock can match it.
	Pod *corev1.Pod
	// Namespace has the labels of the pod's namespace.
	Namespace map[string]string
	// IPs are the addresses the peer is known by. A Service address may be
	// among them: whether an ipBlock is compared before or after the Service
	// is resolved is up to the plugin.
	IPs []netip.Addr
}

// Port is where a connection goes to. Numbers holds the port of the pod and
// that of its Service, for the same reason.
type Port struct {
	Protocol corev1.Protocol
	Numbers  []int32
	// Listen are the ports of the pods, or API servers, themselves: what
	// admin policies are compared with.
	Listen []int32
}

// Isolating returns the policies that limit the pod's traffic in one
// direction. Without any, all of it is allowed. policies are those of the
// pod's namespace.
func Isolating(policies []networkingv1.NetworkPolicy, pod *corev1.Pod, dir networkingv1.PolicyType) []*networkingv1.NetworkPolicy {
	var out []*networkingv1.NetworkPolicy
	for i := range policies {
		if p := &policies[i]; slices.Contains(types(p), dir) && selects(&p.Spec.PodSelector, pod.Labels) {
			out = append(out, p)
		}
	}
	return out
}

// types is spec.policyTypes with its default, which the API server fills in.
func types(p *networkingv1.NetworkPolicy) []networkingv1.PolicyType {
	switch {
	case len(p.Spec.PolicyTypes) > 0:
		return p.Spec.PolicyTypes
	case len(p.Spec.Egress) > 0:
		return []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}
	}
	return []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}
}

func selects(s *metav1.LabelSelector, l map[string]string) bool {
	sel, err := metav1.LabelSelectorAsSelector(s)
	return err == nil && sel.Matches(labels.Set(l))
}

// EgressAllowed says whether one of the policies lets their pod connect to
// the port of peer.
func EgressAllowed(policies []*networkingv1.NetworkPolicy, to Peer, port Port) bool {
	return slices.ContainsFunc(policies, func(p *networkingv1.NetworkPolicy) bool {
		return slices.ContainsFunc(p.Spec.Egress, func(r networkingv1.NetworkPolicyEgressRule) bool {
			return matches(p.Namespace, r.To, to) && open(r.Ports, port, to.Pod)
		})
	})
}

// IngressAllowed says whether one of the policies lets peer connect to the
// port of their pod.
func IngressAllowed(policies []*networkingv1.NetworkPolicy, pod *corev1.Pod, from Peer, port Port) bool {
	return slices.ContainsFunc(policies, func(p *networkingv1.NetworkPolicy) bool {
		return slices.ContainsFunc(p.Spec.Ingress, func(r networkingv1.NetworkPolicyIngressRule) bool {
			return matches(p.Namespace, r.From, from) && open(r.Ports, port, pod)
		})
	})
}

func matches(namespace string, peers []networkingv1.NetworkPolicyPeer, other Peer) bool {
	return len(peers) == 0 || slices.ContainsFunc(peers, func(p networkingv1.NetworkPolicyPeer) bool {
		if p.IPBlock != nil {
			return slices.ContainsFunc(other.IPs, func(ip netip.Addr) bool { return inBlock(p.IPBlock, ip) })
		}
		if other.Pod == nil {
			return false
		}
		if p.NamespaceSelector == nil {
			if other.Pod.Namespace != namespace {
				return false
			}
		} else if !selects(p.NamespaceSelector, other.Namespace) {
			return false
		}
		return p.PodSelector == nil || selects(p.PodSelector, other.Pod.Labels)
	})
}

func inBlock(b *networkingv1.IPBlock, ip netip.Addr) bool {
	in := func(cidr string) bool {
		p, err := netip.ParsePrefix(cidr)
		return err == nil && p.Contains(ip)
	}
	return in(b.CIDR) && !slices.ContainsFunc(b.Except, in)
}

// open says whether a rule's ports have the port. A port name is one of
// server, the pod that listens.
func open(rule []networkingv1.NetworkPolicyPort, port Port, server *corev1.Pod) bool {
	return len(rule) == 0 || slices.ContainsFunc(rule, func(r networkingv1.NetworkPolicyPort) bool {
		protocol := corev1.ProtocolTCP
		if r.Protocol != nil {
			protocol = *r.Protocol
		}
		switch {
		case protocol != port.Protocol:
			return false
		case r.Port == nil:
			return true
		case r.Port.Type == intstr.String:
			return server != nil && slices.ContainsFunc(server.Spec.Containers, func(c corev1.Container) bool {
				return slices.ContainsFunc(c.Ports, func(p corev1.ContainerPort) bool {
					return p.Name == r.Port.StrVal && cmpProtocol(p.Protocol) == protocol && slices.Contains(port.Numbers, p.ContainerPort)
				})
			})
		}
		last := r.Port.IntVal
		if r.EndPort != nil {
			last = *r.EndPort
		}
		return slices.ContainsFunc(port.Numbers, func(n int32) bool { return n >= r.Port.IntVal && n <= last })
	})
}

func cmpProtocol(p corev1.Protocol) corev1.Protocol {
	if p == "" {
		return corev1.ProtocolTCP
	}
	return p
}
