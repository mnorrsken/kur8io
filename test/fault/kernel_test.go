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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	clockCheck  = "capacity-clock-not-synchronized"
	kernelCheck = "capacity-kernel-limit-near"
	restartTime = "capacity-restart-time-sync"
)

// TestCapacityTimeServiceStopped: a kind node has no time service, so the
// test makes one. It is enabled and stops; Kuratio starts it again.
func TestCapacityTimeServiceStopped(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	node := env.Cluster + "-worker"
	defer dump(t)
	changeCheck(t, clockCheck, func(s *kur8iov1alpha1.CheckSpec) {
		s.For, s.Interval = metav1.Duration{Duration: 30 * time.Second}, metav1.Duration{Duration: 15 * time.Second}
	})
	const unit = "openntpd.service"
	nodeExec(t, node, "sh", "-c", fmt.Sprintf(`printf '[Service]\nExecStart=/bin/sleep infinity\n[Install]\nWantedBy=multi-user.target\n' `+
		"> /etc/systemd/system/%[1]s && systemctl daemon-reload && systemctl enable --now %[1]s", unit))
	t.Cleanup(func() {
		_, _ = onNode(node, "sh", "-c", fmt.Sprintf("systemctl disable --now %[1]s; rm -f /etc/systemd/system/%[1]s; "+
			"systemctl daemon-reload", unit))
	})
	time.Sleep(time.Minute)
	if inc := incidentFor(ctx, clockCheck, node); inc != nil {
		t.Fatalf("incident while the service runs: %v", inc.Status.Evidence)
	}
	nodeExec(t, node, "systemctl", "stop", unit)
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, clockCheck, node) },
		time.Now(), 5*time.Minute)
	if rem.Spec.RunbookRef != restartTime {
		t.Fatalf("runbook %s ran", rem.Spec.RunbookRef)
	}
	if out := nodeExec(t, node, "systemctl", "is-active", unit); strings.TrimSpace(out) != "active" {
		t.Fatalf("the service is %s", out)
	}
}

// TestCapacityKernelLimitNear: the connection tracking table is nearly full.
// The kernel's tables of a kind node are the machine's, so the test lowers
// the check's limit instead. Kuratio reports the node with a proposal and
// changes nothing.
func TestCapacityKernelLimitNear(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	node := env.Cluster + "-worker"
	defer dump(t)
	const conntrackMax = "/proc/sys/net/netfilter/nf_conntrack_max"
	before := nodeExec(t, node, "cat", conntrackMax)
	changeCheck(t, kernelCheck, func(s *kur8iov1alpha1.CheckSpec) {
		s.For, s.Interval = metav1.Duration{Duration: 30 * time.Second}, metav1.Duration{Duration: 15 * time.Second}
		s.FaultWhen = "result.limits.exists(l, l.name == 'conntrack' && l.used > 0)"
		for i := range s.Evidence {
			s.Evidence[i].Expression = kur8iov1alpha1.CELExpression(strings.ReplaceAll(string(s.Evidence[i].Expression),
				"l.usedPercent >= 80.0", "l.name == 'conntrack'"))
		}
	})
	eventually(t, "kernel limit reported", 4*time.Minute, func() (bool, string) {
		inc := incidentFor(ctx, kernelCheck, node)
		if inc == nil {
			return false, "no incident yet"
		}
		return inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed &&
				strings.Contains(fmt.Sprint(inc.Status.Evidence), "sysctl net.netfilter.nf_conntrack_max="),
			fmt.Sprintf("%s %v", inc.Status.Phase, inc.Status.Evidence)
	})
	if after := nodeExec(t, node, "cat", conntrackMax); after != before {
		t.Fatalf("the limit went from %s to %s", before, after)
	}
}

// TestK3sClockOff: the clock of the agent node jumps 30 seconds ahead.
// Kuratio sees it from the servers' clocks and restarts the time service,
// which sets it right.
func TestK3sClockOff(t *testing.T) {
	needTopology(t, topologyK3s)
	ctx := context.Background()
	node := k3sAgentNode(t)
	defer dump(t)
	changeCheck(t, clockCheck, func(s *kur8iov1alpha1.CheckSpec) {
		s.For, s.Interval = metav1.Duration{Duration: 30 * time.Second}, metav1.Duration{Duration: 15 * time.Second}
	})
	nodeExec(t, node, "date", "-s", "+30 seconds")
	start := time.Now()
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, clockCheck, node) },
		start, 8*time.Minute)
	if rem.Spec.RunbookRef != restartTime {
		t.Fatalf("runbook %s ran", rem.Spec.RunbookRef)
	}
}
