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

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// readyMessage is the message of the node's Ready condition.
func readyMessage(ctx context.Context, name string) string {
	var n corev1.Node
	if err := env.Client.Get(ctx, client.ObjectKey{Name: name}, &n); err != nil {
		return err.Error()
	}
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return string(c.Status) + ": " + c.Message
		}
	}
	return "no Ready condition"
}

const kindCNIConfig = "/etc/cni/net.d/10-kindnet.conflist"

// TestKubeletStoppedWithCNIDown: pod networking on a worker is down (its CNI
// config is gone, so the node is NotReady), and then its kubelet stops.
// Kuratio must not depend on what it repairs: the agent and controller run on
// the host network and must still detect the fault and restart the kubelet.
func TestKubeletStoppedWithCNIDown(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	worker := env.Cluster + "-worker2"
	defer dump(t)

	eventually(t, "worker ready", 3*time.Minute, func() (bool, string) {
		return nodeReady(ctx, worker), readyWord(nodeReady(ctx, worker))
	})
	nodeExec(t, worker, "sh", "-c", "cp "+kindCNIConfig+" /root/cni.conflist && rm "+kindCNIConfig)
	t.Cleanup(func() {
		// A new file, not a rename: containerd only reloads on a write.
		_, _ = run("docker", "exec", worker, "sh", "-c", "cp /root/cni.conflist "+kindCNIConfig)
		_, _ = run("docker", "exec", worker, "systemctl", "start", "kubelet")
		eventually(t, "worker ready again", 3*time.Minute, func() (bool, string) {
			return nodeReady(ctx, worker), readyWord(nodeReady(ctx, worker))
		})
	})
	eventually(t, "CNI down", 2*time.Minute, func() (bool, string) {
		msg := readyMessage(ctx, worker)
		return strings.Contains(msg, "network not ready"), msg
	})

	nodeExec(t, worker, "systemctl", "stop", "kubelet")
	stopped := time.Now()

	waitKubeletRepaired(ctx, t, worker, stopped, 4*time.Minute)
	eventually(t, "CNI still down after the fix", time.Minute, func() (bool, string) {
		msg := readyMessage(ctx, worker)
		return strings.Contains(msg, "network not ready"), msg
	})
}
