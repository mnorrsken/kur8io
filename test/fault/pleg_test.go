//go:build fault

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

package fault

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const plegCheck = "node-kubelet-pleg-unhealthy"

// pauseNodeCheck keeps a Node-source check off every node for one test: its
// node selector matches no node.
func pauseNodeCheck(t *testing.T, name string) {
	t.Helper()
	changeCheck(t, name, func(s *kur8iov1alpha1.CheckSpec) {
		s.Source.Node.NodeSelector = &metav1.LabelSelector{
			MatchLabels: map[string]string{"kur8io.nlforge.se/fault-test-paused": "true"},
		}
	})
}

// TestPLEGUnhealthy freezes containerd until the kubelet reports its PLEG as
// not healthy. The runtime and kubelet checks are paused, so only the PLEG
// rule sees the fault; its runbook restarts the runtime.
func TestPLEGUnhealthy(t *testing.T) {
	ctx := context.Background()
	var node, unit, runbook string
	switch env.Topology {
	case "basic":
		node, unit, runbook = env.Cluster+"-worker", "containerd", "node-restart-containerd"
	case topologyK3s:
		node, unit, runbook = k3sAgentNode(t), "k3s-agent", "node-restart-k3s-agent"
	default:
		t.Skipf("runs on the basic and k3s topologies; this run is %s", env.Topology)
	}
	defer dump(t)
	// Other tests ran the same runbook minutes ago.
	shortCooldown(t, runbook)
	pauseNodeCheck(t, runtimeCheck)
	pauseNodeCheck(t, kubeletCheck)

	nodeExec(t, node, "pkill", "-STOP", "-x", "containerd")
	t.Cleanup(func() { _, _ = onNode(node, "pkill", "-CONT", "-x", "containerd") })
	stopped := time.Now()

	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, plegCheck, node) },
		stopped, 15*time.Minute)
	if rem.Spec.RunbookRef != runbook {
		t.Fatalf("runbook %s ran; want %s", rem.Spec.RunbookRef, runbook)
	}
	if got := nodeExec(t, node, "systemctl", "is-active", unit); got != "active" {
		t.Fatalf("%s is %s after the fix", unit, got)
	}
	eventually(t, node+" ready", 3*time.Minute, func() (bool, string) {
		return nodeReady(ctx, node), readyWord(nodeReady(ctx, node))
	})
}
