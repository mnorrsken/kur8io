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
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const kubeletCheck = "node-kubelet-healthz"

// TestKubeletStoppedOnWorker: the kubelet on a worker stops. Kuratio must
// see it through the node agent, restart kubelet.service through systemd,
// verify the fix and resolve the incident.
func TestKubeletStoppedOnWorker(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	worker := env.Cluster + "-worker"
	defer dump(t)

	// No false alarm on a healthy node.
	time.Sleep(30 * time.Second)
	if inc := incidentFor(ctx, kubeletCheck, worker); inc != nil && inc.Status.FaultPresent {
		t.Fatalf("incident on a healthy node: %+v", inc.Status)
	}

	nodeExec(t, worker, "systemctl", "stop", "kubelet")
	t.Cleanup(func() { _, _ = onNode(worker, "systemctl", "start", "kubelet") })
	stopped := time.Now()

	waitRepaired(ctx, t, kubeletCheck, worker, "kubelet", stopped, 4*time.Minute)
	eventually(t, "incident resolved", 2*time.Minute, func() (bool, string) {
		inc := incidentFor(ctx, kubeletCheck, worker)
		if inc == nil {
			return false, "no incident"
		}
		return inc.Status.Phase == kur8iov1alpha1.IncidentResolved, "incident " + string(inc.Status.Phase)
	})
	eventually(t, "node ready", 2*time.Minute, func() (bool, string) {
		return nodeReady(ctx, worker), readyWord(nodeReady(ctx, worker))
	})
}

// TestKubeletStoppedOnOnlyControlPlane: the kubelet on the only control-plane
// node stops. Restarting it would act on a control-plane member with no
// quorum to spare, so the safety gate must hold the remediation (Pending,
// QuorumAtRisk) and Kuratio must leave the kubelet alone.
func TestKubeletStoppedOnOnlyControlPlane(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	cp := env.Cluster + "-control-plane"
	defer dump(t)

	nodeExec(t, cp, "systemctl", "stop", "kubelet")
	t.Cleanup(func() {
		_, _ = onNode(cp, "systemctl", "start", "kubelet")
		eventually(t, "control plane ready again", 3*time.Minute, func() (bool, string) {
			return nodeReady(ctx, cp), readyWord(nodeReady(ctx, cp))
		})
	})

	held := func() (bool, string) {
		inc := incidentFor(ctx, kubeletCheck, cp)
		if inc == nil || inc.Status.RemediationRef == "" {
			return false, "no remediation yet"
		}
		var rem kur8iov1alpha1.KuratioRemediation
		if err := env.Client.Get(ctx, client.ObjectKey{Name: inc.Status.RemediationRef}, &rem); err != nil {
			return false, err.Error()
		}
		if rem.Status.Phase != kur8iov1alpha1.RemediationPending {
			t.Fatalf("remediation on the only control-plane node is %s: %+v", rem.Status.Phase, rem.Status.Steps)
		}
		for _, c := range rem.Status.Conditions {
			if c.Reason == "QuorumAtRisk" {
				return true, c.Message
			}
		}
		return false, fmt.Sprintf("pending: %v", rem.Status.Conditions)
	}
	eventually(t, "remediation held by the gate", 4*time.Minute, held)

	// It stays held: the gate is checked on every retry.
	time.Sleep(time.Minute)
	if ok, msg := held(); !ok {
		t.Fatalf("no longer held: %s", msg)
	}
	if got, _ := onNode(cp, "systemctl", "is-active", "kubelet"); got != "inactive\n" {
		t.Fatalf("kubelet on the control plane is %q; Kuratio must not have restarted it", got)
	}
}

func readyWord(ok bool) string {
	if ok {
		return "ready"
	}
	return "not ready"
}

// waitRepaired waits until the incident of check on node has a Remediation
// that succeeded, fails the test if it ends any other way, and checks that
// unit is active again. It returns the Remediation.
func waitRepaired(ctx context.Context, t *testing.T, check, node, unit string, stopped time.Time,
	timeout time.Duration) *kur8iov1alpha1.KuratioRemediation {
	t.Helper()
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, check, node) },
		stopped, timeout)
	if got := nodeExec(t, node, "systemctl", "is-active", unit); got != "active" {
		t.Fatalf("%s is %s after the fix", unit, got)
	}
	return rem
}

// waitRemediated waits until the incident that find returns has a
// Remediation that succeeded, and fails the test if it ends any other way.
func waitRemediated(ctx context.Context, t *testing.T, find func() *kur8iov1alpha1.KuratioIncident, stopped time.Time,
	timeout time.Duration) *kur8iov1alpha1.KuratioRemediation {
	t.Helper()
	var rem kur8iov1alpha1.KuratioRemediation
	eventually(t, "remediation succeeded", timeout, func() (bool, string) {
		inc := find()
		if inc == nil {
			return false, "no incident yet"
		}
		if inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed {
			t.Fatalf("incident is Undiagnosed: %s %v", inc.Status.UndiagnosedReason, inc.Status.History)
		}
		if inc.Status.RemediationRef == "" {
			return false, "incident " + string(inc.Status.Phase)
		}
		if err := env.Client.Get(ctx, client.ObjectKey{Name: inc.Status.RemediationRef}, &rem); err != nil {
			return false, err.Error()
		}
		switch rem.Status.Phase {
		case kur8iov1alpha1.RemediationFailed, kur8iov1alpha1.RemediationSkipped, kur8iov1alpha1.RemediationRejected:
			t.Fatalf("remediation %s: %s %+v %v", rem.Name, rem.Status.Phase, rem.Status.Steps, rem.Status.Conditions)
		case kur8iov1alpha1.RemediationSucceeded:
			return true, fmt.Sprintf("%s after %s: %+v", rem.Name, time.Since(stopped).Round(time.Second), rem.Status.Steps)
		}
		return false, fmt.Sprintf("remediation %s %v", rem.Status.Phase, rem.Status.Conditions)
	})
	return &rem
}
