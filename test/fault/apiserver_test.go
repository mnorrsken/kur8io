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
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	leaseName         = "2bbcaf76.nlforge.se"
	apiServerManifest = "/etc/kubernetes/manifests/kube-apiserver.yaml"
)

// leaderNode returns the node of the controller that holds the lease. The
// controller runs on the host network, so its identity starts with the
// node name.
func leaderNode(ctx context.Context) (string, string) {
	var l coordinationv1.Lease
	if err := env.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: leaseName}, &l); err != nil {
		return "", err.Error()
	}
	if l.Spec.HolderIdentity == nil {
		return "", "lease has no holder"
	}
	node, _, _ := strings.Cut(*l.Spec.HolderIdentity, "_")
	return node, *l.Spec.HolderIdentity
}

// TestKubeletStoppedWithOneAPIServerDown: the API server on the control
// plane that runs the leading controller stops. Then a worker's kubelet
// stops. The controller and the agent must reach another API server and
// still repair it.
func TestKubeletStoppedWithOneAPIServerDown(t *testing.T) {
	needTopology(t, "ha")
	ctx := context.Background()
	worker := env.Cluster + "-worker"
	defer dump(t)

	var cp string
	eventually(t, "leader elected", 2*time.Minute, func() (bool, string) {
		var msg string
		cp, msg = leaderNode(ctx)
		return cp != "", msg
	})
	nodeExec(t, cp, "sh", "-c", "cp "+apiServerManifest+" /root/kube-apiserver.yaml && rm "+apiServerManifest)
	t.Cleanup(func() {
		_, _ = onNode(cp, "cp", "/root/kube-apiserver.yaml", apiServerManifest)
		_, _ = onNode(worker, "systemctl", "start", "kubelet")
		eventually(t, "API server back on "+cp, 3*time.Minute, func() (bool, string) {
			out, err := onNode(cp, "curl", "-sk", "https://127.0.0.1:6443/livez")
			return err == nil && strings.TrimSpace(out) == "ok", out
		})
	})
	eventually(t, "API server down on "+cp, 2*time.Minute, func() (bool, string) {
		out, err := onNode(cp, "curl", "-sk", "--max-time", "2", "https://127.0.0.1:6443/livez")
		return err != nil, out
	})

	nodeExec(t, worker, "systemctl", "stop", "kubelet")
	stopped := time.Now()

	waitRepaired(ctx, t, kubeletCheck, worker, "kubelet", stopped, 5*time.Minute)
	// The API server must still be down: otherwise this proved nothing.
	if out, err := onNode(cp, "curl", "-sk", "--max-time", "2", "https://127.0.0.1:6443/livez"); err == nil {
		t.Fatalf("API server on %s is back (%s); the fault was not in place", cp, out)
	}
	leader, id := leaderNode(ctx)
	t.Logf("API server down on %s; the lease is held by %s (%s)", cp, leader, id)
}

// TestOnlyAPIServerCrashes gives the only API server a flag it does not know.
// Nobody can read its pod or write an incident then, so the agent's journal
// must say why it is down. The API is back before the agent acts on its own.
func TestOnlyAPIServerCrashes(t *testing.T) {
	needTopology(t, "basic")
	defer dump(t)
	cp := env.ControlPlanes[0]
	const journal = "/var/lib/kur8io/journal.jsonl"
	before := nodeExec(t, cp, "sh", "-c", "wc -l < "+journal)
	nodeExec(t, cp, "cp", apiServerManifest, "/root/kube-apiserver.yaml")
	t.Cleanup(func() {
		_, _ = onNode(cp, "cp", "/root/kube-apiserver.yaml", apiServerManifest)
		eventually(t, "API server back on "+cp, 4*time.Minute, func() (bool, string) {
			out, err := onNode(cp, "curl", "-sk", "https://127.0.0.1:6443/readyz")
			return err == nil && strings.TrimSpace(out) == "ok", out
		})
	})
	nodeExec(t, cp, "sed", "-i", `s/^\(    - kube-apiserver\)$/\1\n    - --kur8io-fault-test=1/`, apiServerManifest)
	if out := nodeExec(t, cp, "grep", "-c", "kur8io-fault-test", apiServerManifest); out != "1" {
		t.Fatalf("the flag was not added to %s", apiServerManifest)
	}

	eventually(t, "the reason in the agent's journal", 4*time.Minute, func() (bool, string) {
		out, _ := onNode(cp, "sh", "-c", "tail -n +$(("+strings.TrimSpace(before)+" + 1)) "+journal+
			` | grep '"kind":"evidence","check":"control-plane-apiserver-not-ready"'`)
		return strings.Contains(out, "last-log: Error: unknown flag: --kur8io-fault-test") &&
			strings.Contains(out, "exit 1"), out
	})
}
