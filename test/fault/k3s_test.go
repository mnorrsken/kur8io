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
	"slices"
	"testing"
	"time"
)

// TestK3sAgentStopped: on a k3s agent node the kubelet runs inside
// k3s-agent, so stopping that unit stops the kubelet, containerd's
// management and the node's API load balancer on 6444. Kuratio must pick the
// k3s-agent runbook (low risk), reach the API through the server's address,
// restart the unit and verify it.
func TestK3sAgentStopped(t *testing.T) {
	needTopology(t, topologyK3s)
	ctx := context.Background()
	defer dump(t)

	var agent string
	for n := range env.NodeIPs {
		if !slices.Contains(env.ControlPlanes, n) {
			agent = n
		}
	}
	if agent == "" {
		t.Fatalf("no k3s agent node among %v", env.NodeIPs)
	}
	eventually(t, "agent ready", 3*time.Minute, func() (bool, string) {
		return nodeReady(ctx, agent), readyWord(nodeReady(ctx, agent))
	})

	nodeExec(t, agent, "systemctl", "stop", "k3s-agent")
	t.Cleanup(func() { _, _ = onNode(agent, "systemctl", "start", "k3s-agent") })
	stopped := time.Now()

	rem := waitKubeletRepaired(ctx, t, agent, "k3s-agent", stopped, 5*time.Minute)
	if rem.Spec.RunbookRef != "node-restart-k3s-agent" {
		t.Fatalf("runbook %s ran; want node-restart-k3s-agent", rem.Spec.RunbookRef)
	}
	eventually(t, "node ready", 3*time.Minute, func() (bool, string) {
		return nodeReady(ctx, agent), readyWord(nodeReady(ctx, agent))
	})
}
