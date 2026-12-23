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
	"net/netip"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/mnorrsken/kur8io/internal/agent/mesh"
)

func TestMeshNodes(t *testing.T) {
	node := func(name string, ready corev1.ConditionStatus, port int32, ips ...string) corev1.Node {
		n := corev1.Node{Name: name, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: ready}},
			DaemonEndpoints: corev1.NodeDaemonEndpoints{KubeletEndpoint: corev1.DaemonEndpoint{Port: port}}}}
		for _, ip := range ips {
			n.Status.Addresses = append(n.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: ip})
		}
		n.Status.Addresses = append(n.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeHostName, Address: name})
		return n
	}
	self, peers, known := MeshNodes("me", []corev1.Node{
		node("dual", corev1.ConditionTrue, 10255, "fd00::2", "10.0.0.2"),
		node("me", corev1.ConditionTrue, 0, "10.0.0.1", "fd00::1"),
		node("down", corev1.ConditionUnknown, 0, "10.0.0.3"),
		node("v6", corev1.ConditionTrue, 0, "fd00::4"),
		node("new", corev1.ConditionTrue, 0),
	})
	if self.Node != "me" || self.Addr != netip.MustParseAddr("10.0.0.1") {
		t.Errorf("self %+v", self)
	}
	if len(peers) != 1 || peers[0] != (mesh.Peer{Node: "dual", Addr: netip.MustParseAddr("10.0.0.2"), KubeletPort: 10255}) {
		t.Errorf("peers %+v", peers)
	}
	// A node that is not Ready may still ask: its packets are answered.
	if len(known) != 4 || !slices.Contains(known, netip.MustParseAddr("10.0.0.3")) {
		t.Errorf("known %v", known)
	}
	if self, peers, _ := MeshNodes("other", nil); self.Addr.IsValid() || peers != nil {
		t.Errorf("without nodes: %+v %+v", self, peers)
	}
}
