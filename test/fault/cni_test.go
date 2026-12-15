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
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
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

	eventually(t, "remediation succeeded", 4*time.Minute, func() (bool, string) {
		inc := incidentFor(ctx, kubeletCheck, worker)
		if inc == nil {
			return false, "no incident yet"
		}
		if inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed {
			t.Fatalf("incident is Undiagnosed: %s %v", inc.Status.UndiagnosedReason, inc.Status.History)
		}
		if inc.Status.RemediationRef == "" {
			return false, "incident " + string(inc.Status.Phase)
		}
		var rem kur8iov1alpha1.Remediation
		if err := env.Client.Get(ctx, client.ObjectKey{Name: inc.Status.RemediationRef}, &rem); err != nil {
			return false, err.Error()
		}
		switch rem.Status.Phase {
		case kur8iov1alpha1.RemediationFailed, kur8iov1alpha1.RemediationSkipped, kur8iov1alpha1.RemediationRejected:
			t.Fatalf("remediation %s: %s %+v %v", rem.Name, rem.Status.Phase, rem.Status.Steps, rem.Status.Conditions)
		case kur8iov1alpha1.RemediationSucceeded:
			return true, fmt.Sprintf("%s after %s", rem.Name, time.Since(stopped).Round(time.Second))
		}
		return false, fmt.Sprintf("remediation %s %v", rem.Status.Phase, rem.Status.Conditions)
	})
	if got := nodeExec(t, worker, "systemctl", "is-active", "kubelet"); got != "active" {
		t.Fatalf("kubelet is %s after the fix", got)
	}
	eventually(t, "CNI still down after the fix", time.Minute, func() (bool, string) {
		msg := readyMessage(ctx, worker)
		return strings.Contains(msg, "network not ready"), msg
	})
}
