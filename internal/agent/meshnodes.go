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

package agent

import (
	"math"
	"net/netip"
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/fields"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/mnorrsken/kur8io/internal/agent/mesh"
)

const defaultKubeletPort = 10250

// nodeCache keeps the agent's own node and, for the Mesh, of the others only
// what MeshNodes reads.
func (a *Agent) nodeCache() cache.ByObject {
	if a.Mesh == nil {
		return cache.ByObject{Field: fields.OneTermEqualSelector("metadata.name", a.NodeName)}
	}
	return cache.ByObject{Transform: func(obj any) (any, error) {
		n, ok := obj.(*corev1.Node)
		if !ok || n.Name == a.NodeName {
			return obj, nil
		}
		t := &corev1.Node{Name: n.Name, UID: n.UID, ResourceVersion: n.ResourceVersion,
			Status: corev1.NodeStatus{Addresses: n.Status.Addresses, DaemonEndpoints: n.Status.DaemonEndpoints}}
		for _, c := range n.Status.Conditions {
			if c.Type == corev1.NodeReady {
				t.Status.Conditions = []corev1.NodeCondition{{Type: c.Type, Status: c.Status}}
			}
		}
		return t, nil
	}}
}

// nodeChanges leaves out the updates of other nodes that change nothing the
// agent keeps: every node writes its status every few minutes.
func (a *Agent) nodeChanges() predicate.Predicate {
	return predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		was, ok := e.ObjectOld.(*corev1.Node)
		now, ok2 := e.ObjectNew.(*corev1.Node)
		return !ok || !ok2 || now.Name == a.NodeName || !equality.Semantic.DeepEqual(was.Status, now.Status)
	}}
}

// MeshNodes returns the own node, the other nodes to test, which are Ready
// and have an address of the same IP family, and the addresses of all nodes.
func MeshNodes(own string, nodes []corev1.Node) (self mesh.Peer, peers []mesh.Peer, known []netip.Addr) {
	addrs := func(n *corev1.Node) []netip.Addr {
		var out []netip.Addr
		for _, a := range n.Status.Addresses {
			if ip, err := netip.ParseAddr(a.Address); err == nil && a.Type == corev1.NodeInternalIP {
				out = append(out, ip.Unmap())
			}
		}
		return out
	}
	for i := range nodes {
		if ips := addrs(&nodes[i]); nodes[i].Name == own && len(ips) > 0 {
			self = mesh.Peer{Node: own, Addr: ips[0]}
		}
	}
	for i := range nodes {
		n := &nodes[i]
		if n.Name == own {
			continue
		}
		ips := addrs(n)
		known = append(known, ips...)
		ready := slices.ContainsFunc(n.Status.Conditions, func(c corev1.NodeCondition) bool {
			return c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue
		})
		same := slices.IndexFunc(ips, func(ip netip.Addr) bool { return ip.Is4() == self.Addr.Is4() })
		if !ready || same < 0 {
			continue
		}
		port := n.Status.DaemonEndpoints.KubeletEndpoint.Port
		if port <= 0 || port > math.MaxUint16 {
			port = defaultKubeletPort
		}
		peers = append(peers, mesh.Peer{Node: n.Name, Addr: ips[same], KubeletPort: uint16(port)})
	}
	return self, peers, known
}
