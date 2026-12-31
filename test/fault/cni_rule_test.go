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

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const networkCheck = "node-network-not-ready"

// TestKindnetConfigRemoved: kindnet's CNI configuration disappears from a
// kind worker, so the node's network is not ready. After the check's for,
// Kuratio must restart the kindnet pod on that node, which writes the
// configuration again.
func TestKindnetConfigRemoved(t *testing.T) {
	needTopology(t, "basic")
	worker := env.Cluster + "-worker"
	waitNetworkRepaired(t, worker, "/etc/cni/net.d/10-kindnet.conflist", "cni-restart-kindnet")
}

// TestK3sFlannelConfigRemoved: the Flannel configuration that k3s-agent
// writes disappears. Kuratio must restart k3s-agent.
func TestK3sFlannelConfigRemoved(t *testing.T) {
	needTopology(t, topologyK3s)
	needCNI(t, "flannel")
	agent := k3sAgentNode(t)
	waitNetworkRepaired(t, agent, "/var/lib/rancher/k3s/agent/etc/cni/net.d/10-flannel.conflist",
		"cni-restart-k3s-agent")
}

// waitNetworkRepaired removes conf on node, waits for the network-not-ready
// incident to be repaired by runbook, and checks that conf is back and the
// node Ready. A copy of conf puts it back if the test fails.
func waitNetworkRepaired(t *testing.T, node, conf, runbook string) {
	t.Helper()
	ctx := context.Background()
	defer dump(t)

	backup := "/root/kur8io-fault-cni.bak"
	nodeExec(t, node, "cp", conf, backup)
	nodeExec(t, node, "rm", conf)
	t.Cleanup(func() {
		_, _ = onNode(node, "sh", "-c", "[ -e "+conf+" ] || cp "+backup+" "+conf+"; rm -f "+backup)
	})
	removed := time.Now()
	eventually(t, "network not ready", 2*time.Minute, func() (bool, string) {
		ready := nodeReady(ctx, node)
		return !ready, readyWord(ready)
	})

	find := func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, networkCheck, node) }
	rem := waitRemediated(ctx, t, find, removed, 8*time.Minute)
	if rem.Spec.RunbookRef != runbook {
		t.Fatalf("runbook %s ran; want %s", rem.Spec.RunbookRef, runbook)
	}
	eventually(t, "node ready", 3*time.Minute, func() (bool, string) {
		ready := nodeReady(ctx, node)
		return ready, readyWord(ready)
	})
	nodeExec(t, node, "test", "-s", conf)
}
