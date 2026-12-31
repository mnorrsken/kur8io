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

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// TestNodeMaintenance cordons a worker, as kubectl drain does, and breaks
// its kube-proxy rules: Kuratio lists the node in maintenance and opens no
// incident on it. Then the cordon is dated 3 hours back: the
// node-cordoned-too-long incident ends Undiagnosed, for a human.
func TestNodeMaintenance(t *testing.T) {
	ctx := context.Background()
	node := env.Cluster + "-worker"
	if env.Topology == topologyK3s {
		node = k3sAgentNode(t)
	} else {
		needTopology(t, "basic")
	}
	defer dump(t)

	setUnschedulable(ctx, t, node, true)
	t.Cleanup(func() { setUnschedulable(context.Background(), t, node, false) })
	eventually(t, node+" in maintenance", time.Minute, func() (bool, string) {
		var p kur8iov1alpha1.KuratioPolicy
		if err := env.Client.Get(ctx, client.ObjectKey{Name: kur8iov1alpha1.PolicyName}, &p); err != nil {
			return false, err.Error()
		}
		for _, m := range p.Status.Maintenance {
			if m.Node == node {
				return m.Reason == kur8iov1alpha1.MaintenanceCordoned, string(m.Reason)
			}
		}
		return false, fmt.Sprintf("maintenance: %v", p.Status.Maintenance)
	})

	// The agent sees this within 15 seconds on a node not in maintenance.
	breakServiceRules(ctx, t, node)
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Second) {
		if inc := incidentFor(ctx, proxyCheck, node); inc != nil && inc.Status.FaultPresent {
			t.Fatalf("incident %s on a node in maintenance", inc.Name)
		}
	}
	t.Log("no incident on the cordoned node for 90 seconds")
	restartKubeProxy(t, node)
	serviceAnswers(ctx, t, node, true, time.Minute)

	// Cordoned 3 hours ago, as far as Kuratio can tell.
	var n corev1.Node
	if err := env.Client.Get(ctx, client.ObjectKey{Name: node}, &n); err != nil {
		t.Fatal(err)
	}
	dated := false
	for i, taint := range n.Spec.Taints {
		if taint.Key == corev1.TaintNodeUnschedulable {
			n.Spec.Taints[i].TimeAdded = &metav1.Time{Time: time.Now().Add(-3 * time.Hour)}
			dated = true
		}
	}
	if !dated {
		t.Fatalf("%s has no %s taint: %v", node, corev1.TaintNodeUnschedulable, n.Spec.Taints)
	}
	if err := env.Client.Update(ctx, &n); err != nil {
		t.Fatal(err)
	}
	since := time.Now()
	waitUndiagnosed(t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, "node-cordoned-too-long", node) },
		since, 7*time.Minute)
}

// setUnschedulable cordons or uncordons a node.
func setUnschedulable(ctx context.Context, t *testing.T, node string, on bool) {
	t.Helper()
	var n corev1.Node
	if err := env.Client.Get(ctx, client.ObjectKey{Name: node}, &n); err != nil {
		t.Fatal(err)
	}
	base := n.DeepCopy()
	n.Spec.Unschedulable = on
	if err := env.Client.Patch(ctx, &n, client.MergeFrom(base)); err != nil {
		t.Fatal(err)
	}
}
