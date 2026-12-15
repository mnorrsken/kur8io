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
)

const runtimeCheck = "node-container-runtime"

// TestContainerdFrozen: containerd on a kind worker hangs (SIGSTOP): its CRI
// socket accepts but never answers, and the kubelet does not restart it.
// Kuratio must restart containerd.service; systemd kills the frozen process
// after its stop timeout. Running containers, the agent among them, keep
// running throughout.
func TestContainerdFrozen(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	worker := env.Cluster + "-worker2"
	defer dump(t)

	nodeExec(t, worker, "pkill", "-STOP", "-x", "containerd")
	t.Cleanup(func() { _, _ = onNode(worker, "pkill", "-CONT", "-x", "containerd") })
	stopped := time.Now()

	rem := waitRepaired(ctx, t, runtimeCheck, worker, "containerd", stopped, 6*time.Minute)
	if rem.Spec.RunbookRef != "node-restart-containerd" {
		t.Fatalf("runbook %s ran; want node-restart-containerd", rem.Spec.RunbookRef)
	}
	if out, _ := onNode(worker, "sh", "-c", "grep -l '^State:.*stopped' /proc/$(pidof containerd)/status"); out != "" {
		t.Fatalf("containerd is still frozen after the fix: %s", out)
	}
}
