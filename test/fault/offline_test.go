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

	eventsv1 "k8s.io/api/events/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// blockAPI drops the node's traffic to the API servers (6443, also after
// the kubernetes Service's DNAT).
const blockAPI = "iptables %s OUTPUT -p tcp --dport 6443 -j DROP"

// TestKubeletStoppedWithoutAPI: a worker loses the API servers, then its
// kubelet stops. Nobody else can see it, so after 5 minutes without the API
// the node agent must restart kubelet.service on its own, from its cached
// runbook and Policy, and report it as an Event once the API is back.
func TestKubeletStoppedWithoutAPI(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	worker := env.Cluster + "-worker"
	defer dump(t)

	nodeExec(t, worker, "sh", "-c", strings.ReplaceAll(blockAPI, "%s", "-I"))
	unblock := func() { _, _ = onNode(worker, "sh", "-c", strings.ReplaceAll(blockAPI, "%s", "-D")) }
	t.Cleanup(unblock)
	blocked := time.Now()
	nodeExec(t, worker, "systemctl", "stop", "kubelet")
	t.Cleanup(func() { _, _ = onNode(worker, "systemctl", "start", "kubelet") })

	eventually(t, "kubelet restarted by the agent", 8*time.Minute, func() (bool, string) {
		out, _ := onNode(worker, "systemctl", "is-active", "kubelet")
		return strings.TrimSpace(out) == "active", "kubelet " + strings.TrimSpace(out)
	})
	if d := time.Since(blocked); d < 5*time.Minute {
		t.Fatalf("the agent acted %s after losing the API; want at least 5m", d.Round(time.Second))
	}
	journal, _ := onNode(worker, "sh", "-c", "grep '\"kind\":\"offline\"' /var/lib/kur8io/journal.jsonl")
	t.Logf("offline journal:\n%s", journal)

	unblock()
	eventually(t, "OfflineRemediation event", 3*time.Minute, func() (bool, string) {
		var evs eventsv1.EventList
		if err := env.Client.List(ctx, &evs, client.InNamespace("default")); err != nil {
			return false, err.Error()
		}
		for _, ev := range evs.Items {
			if ev.Reason == "OfflineRemediation" && ev.Regarding.Name == worker && ev.EventTime.After(blocked) {
				return strings.Contains(ev.Note, "restarted kubelet.service"), ev.Note
			}
		}
		return false, "no event"
	})
	eventually(t, "node ready", 2*time.Minute, func() (bool, string) {
		return nodeReady(ctx, worker), readyWord(nodeReady(ctx, worker))
	})
}
