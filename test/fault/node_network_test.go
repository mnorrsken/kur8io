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
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	unreachableCheck = "networking-node-unreachable"
	nodeMTUCheck     = "networking-node-mtu"
	testBlockedCheck = "networking-node-test-blocked"
)

func nodeIP(ctx context.Context, t *testing.T, name string) string {
	t.Helper()
	var n corev1.Node
	if err := env.Client.Get(ctx, client.ObjectKey{Name: name}, &n); err != nil {
		t.Fatal(err)
	}
	for _, a := range n.Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			return a.Address
		}
	}
	t.Fatalf("node %s has no address", name)
	return ""
}

// nodeReported waits until the check's incident about node is reported with
// want in its evidence, and no repair.
func nodeReported(t *testing.T, check, node, want string) {
	t.Helper()
	eventually(t, check+" on "+node, 5*time.Minute, func() (bool, string) {
		inc := incidentFor(context.Background(), check, node)
		if inc == nil {
			return false, "no incident yet"
		}
		return inc.Status.FaultPresent && inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed && inc.Status.RemediationRef == "" &&
			strings.Contains(fmt.Sprint(inc.Status.Evidence), want), fmt.Sprintf("%s %v", inc.Status.Phase, inc.Status.Evidence)
	})
}

// cleared waits until no incident of the check has its fault any more.
func cleared(t *testing.T, check string) {
	t.Helper()
	eventually(t, check+" over", 4*time.Minute, func() (bool, string) {
		var list kur8iov1alpha1.KuratioIncidentList
		if err := env.Client.List(context.Background(), &list); err != nil {
			return false, err.Error()
		}
		for _, inc := range list.Items {
			if inc.Spec.CheckRef == check && inc.Status.FaultPresent {
				return false, fmt.Sprintf("%s: %v", inc.Spec.NodeName, inc.Status.Evidence)
			}
		}
		return true, "no fault"
	})
}

// TestNodeNetwork breaks the network between two workers. First one worker
// drops everything from the other: each reports its own side, and the
// control plane, which reaches both, reports nothing. Then a worker's
// interface takes only packets of 1400 bytes: the others report the size
// that still arrives. Last, a frozen agent is no fault of the network.
func TestNodeNetwork(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	for _, c := range []string{unreachableCheck, nodeMTUCheck, testBlockedCheck} {
		quickCheck(t, c)
	}
	cp, a, b := env.ControlPlanes[0], env.Cluster+"-worker", env.Cluster+"-worker2"
	healthy := func(check string, nodes ...string) {
		t.Helper()
		for _, n := range nodes {
			if inc := incidentFor(ctx, check, n); inc != nil && inc.Status.FaultPresent {
				t.Errorf("%s on %s: %v", check, n, inc.Status.Evidence)
			}
		}
	}

	rule := []string{"INPUT", "-s", nodeIP(ctx, t, a), "-j", "DROP"}
	undo := func() { _, _ = onNode(b, append([]string{"iptables", "-D"}, rule...)...) }
	t.Cleanup(undo)
	nodeExec(t, b, append([]string{"iptables", "-I"}, rule...)...)
	nodeReported(t, unreachableCheck, a, "{own-packets-lost-to "+b)
	nodeReported(t, unreachableCheck, b, "{nothing-comes-back-from "+a)
	healthy(unreachableCheck, cp)
	undo()
	cleared(t, unreachableCheck)

	resize := func(mtu string) { _, _ = onNode(b, "ip", "link", "set", "eth0", "mtu", mtu) }
	was := strings.TrimSpace(nodeExec(t, b, "cat", "/sys/class/net/eth0/mtu"))
	t.Cleanup(func() { resize(was) })
	resize("1400")
	size, err := strconv.Atoi(was)
	if err != nil {
		t.Fatal(err)
	}
	// Docker Desktop's network takes 65535 bytes; the agent sends 9000 at most.
	want := fmt.Sprintf("%s (%s): %d bytes are lost, 1400 arrive", b, nodeIP(ctx, t, b), min(size, 9000))
	nodeReported(t, nodeMTUCheck, a, want)
	nodeReported(t, nodeMTUCheck, cp, want)
	healthy(nodeMTUCheck, b)
	healthy(unreachableCheck, cp, a, b)
	resize(was)
	cleared(t, nodeMTUCheck)

	freeze(t, b, "agent")
	time.Sleep(2 * time.Minute)
	healthy(unreachableCheck, cp, a)
	healthy(nodeMTUCheck, cp, a)
	healthy(testBlockedCheck, cp, a)
}
