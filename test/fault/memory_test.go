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
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const memoryCheck = "node-memory-exhausted"

// hogMiB is how much memory a hog holds: kind nodes share the Docker VM's,
// the k3s lab agent has 2 GiB.
func hogMiB() int64 {
	if env.Topology == topologyK3s {
		return 600
	}
	return 1024
}

// hogScript holds mib of anonymous memory until killed: tail keeps the last
// bytes of a stream that never ends.
func hogScript(mib int64) string {
	n := mib << 20
	return fmt.Sprintf("{ head -c %d /dev/zero; sleep 3600; } | tail -c %d >/dev/null", n, n)
}

// memAvailable is the node's MemAvailable in bytes.
func memAvailable(t *testing.T, node string) int64 {
	t.Helper()
	f := strings.Fields(nodeExec(t, node, "grep", "MemAvailable:", "/proc/meminfo"))
	if len(f) < 2 {
		t.Fatalf("meminfo on %s: %v", node, f)
	}
	kb, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return kb << 10
}

// waitHogHolds waits until the node has lost most of a hog's memory and
// returns MemAvailable then.
func waitHogHolds(t *testing.T, node string, before int64) int64 {
	t.Helper()
	var held int64
	eventually(t, "hog holds its memory", 3*time.Minute, func() (bool, string) {
		held = memAvailable(t, node)
		return before-held > hogMiB()<<20*3/4, fmt.Sprintf("available %d MiB, was %d MiB", held>>20, before>>20)
	})
	return held
}

// faultBelow makes the memory check see a fault on node while MemAvailable is
// under threshold, for 30s instead of 2m, and restores the check afterwards.
// The real thresholds (pressure, 3% left) would need the node to thrash. The
// other nodes do not run the check meanwhile: they may have less memory free
// than the threshold and would lose pods.
func faultBelow(t *testing.T, node string, threshold int64) {
	t.Helper()
	changeCheck(t, memoryCheck, func(s *kur8iov1alpha1.CheckSpec) {
		s.FaultWhen = kur8iov1alpha1.CELExpression(fmt.Sprintf("result.ok && result.memAvailableBytes < %d", threshold))
		s.For = metav1.Duration{Duration: 30 * time.Second}
		s.Source.Node.NodeSelector = &metav1.LabelSelector{MatchLabels: map[string]string{corev1.LabelHostname: node}}
	})
}

// TestMemoryHogKilled: a BestEffort pod takes the node's memory. Kuratio must
// pick node-free-memory, kill that pod through its cgroup and see the
// memory come back.
func TestMemoryHogKilled(t *testing.T) {
	ctx := context.Background()
	node := env.Cluster + "-worker"
	if env.Topology == topologyK3s {
		node = k3sAgentNode(t)
	} else {
		needTopology(t, "basic")
	}
	defer dump(t)

	before := memAvailable(t, node)
	hog := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "kur8io-fault-memory-hog-", Namespace: "default"},
		Spec: corev1.PodSpec{
			NodeName:      node,
			RestartPolicy: corev1.RestartPolicyNever,
			Containers: []corev1.Container{{Name: "hog", Image: "busybox:1.37",
				Command: []string{"sh", "-c", hogScript(hogMiB())}}},
		},
	}
	if err := env.Client.Create(ctx, hog); err != nil {
		t.Fatal(err)
	}
	held := waitHogHolds(t, node, before)
	faultBelow(t, node, (before+held)/2)
	start := time.Now()

	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, memoryCheck, node) },
		start, 6*time.Minute)
	if rem.Spec.RunbookRef != "node-free-memory" {
		t.Fatalf("runbook %s ran; want node-free-memory", rem.Spec.RunbookRef)
	}
	if msg := rem.Status.Steps[0].Message; !strings.Contains(msg, "killed default/"+hog.Name) {
		t.Fatalf("step message %q does not name the hog %s", msg, hog.Name)
	}
	eventually(t, "hog pod ended", time.Minute, func() (bool, string) {
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(hog), hog); err != nil {
			return false, err.Error()
		}
		return hog.Status.Phase == corev1.PodFailed, string(hog.Status.Phase)
	})
}

// bootID identifies the node's current boot; empty while it is unreachable.
func bootID(node string) string {
	out, err := onNode(node, "cat", "/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// waitRebooted waits for a new boot id, then for the node to be Ready.
func waitRebooted(t *testing.T, node, boot string, timeout time.Duration) {
	t.Helper()
	eventually(t, "node rebooted", timeout, func() (bool, string) {
		id := bootID(node)
		return id != "" && id != boot, "boot id " + id
	})
	eventually(t, "node ready", 5*time.Minute, func() (bool, string) {
		return nodeReady(context.Background(), node), readyWord(nodeReady(context.Background(), node))
	})
}

// TestK3sRebootWithoutAPI: the agent node loses the API, then a process
// outside Kubernetes takes its memory. No pod can be killed, so after 5
// minutes without the API the agent runs node-free-memory, which fails, and
// then the last resort: it reboots its own node. It reports both once the
// API is back.
func TestK3sRebootWithoutAPI(t *testing.T) {
	needTopology(t, topologyK3s)
	ctx := context.Background()
	defer dump(t)
	agent := k3sAgentNode(t)
	// The reboot runbook allows one reboot an hour.
	shortCooldown(t, "node-reboot-memory")

	boot := bootID(agent)
	before := memAvailable(t, agent)
	nodeExec(t, agent, "systemd-run", "--unit", "kur8io-fault-hog", "--collect", "sh", "-c", hogScript(hogMiB()))
	t.Cleanup(func() { _, _ = onNode(agent, "systemctl", "stop", "kur8io-fault-hog") })
	held := waitHogHolds(t, agent, before)
	threshold := (before + held) / 2
	faultBelow(t, agent, threshold)
	eventually(t, "agent cached the changed check", time.Minute, func() (bool, string) {
		_, err := onNode(agent, "grep", "-q", strconv.FormatInt(threshold, 10), "/var/lib/kur8io/snapshot.json")
		if err != nil {
			return false, "not yet"
		}
		return true, "threshold in the snapshot"
	})

	nodeExec(t, agent, "sh", "-c", strings.ReplaceAll(blockAPI, "%s", "-I"))
	t.Cleanup(func() { _, _ = onNode(agent, "sh", "-c", strings.ReplaceAll(blockAPI, "%s", "-D")) })
	blocked := time.Now()

	waitRebooted(t, agent, boot, 15*time.Minute)
	if d := time.Since(blocked); d < 5*time.Minute {
		t.Fatalf("the node rebooted %s after losing the API; want at least 5m", d.Round(time.Second))
	}
	eventually(t, "OfflineRemediation events", 5*time.Minute, func() (bool, string) {
		var evs eventsv1.EventList
		if err := env.Client.List(ctx, &evs, client.InNamespace("default")); err != nil {
			return false, err.Error()
		}
		var freed, rebooted bool
		var notes []string
		for _, ev := range evs.Items {
			if ev.Reason != "OfflineRemediation" || ev.Regarding.Name != agent || !ev.EventTime.After(blocked) {
				continue
			}
			notes = append(notes, ev.Note)
			freed = freed || strings.Contains(ev.Note, "ran runbook node-free-memory")
			rebooted = rebooted || strings.Contains(ev.Note, "ran the last resort node-reboot-memory")
		}
		return freed && rebooted, strings.Join(notes, " | ")
	})
}

// TestK3sNodeRecoveryPack: the chart's Policy pack node-recovery, with the API
// up. A process outside Kubernetes takes the agent node's memory, so killing a
// pod does not help, and Kuratio reboots the node without a human.
func TestK3sNodeRecoveryPack(t *testing.T) {
	needTopology(t, topologyK3s)
	ctx := context.Background()
	defer dump(t)
	agent := k3sAgentNode(t)
	shortCooldown(t, "node-free-memory")
	shortCooldown(t, "node-reboot-memory")
	usePolicyPack(t, "node-recovery")

	boot := bootID(agent)
	before := memAvailable(t, agent)
	nodeExec(t, agent, "systemd-run", "--unit", "kur8io-fault-hog", "--collect", "sh", "-c", hogScript(hogMiB()))
	t.Cleanup(func() { _, _ = onNode(agent, "systemctl", "stop", "kur8io-fault-hog") })
	held := waitHogHolds(t, agent, before)
	faultBelow(t, agent, (before+held)/2)
	start := time.Now()

	waitRebooted(t, agent, boot, 15*time.Minute)
	t.Logf("rebooted %s after the fault", time.Since(start).Round(time.Second))
	eventually(t, "reboot remediation succeeded", 10*time.Minute, func() (bool, string) {
		inc := incidentFor(ctx, memoryCheck, agent)
		if inc == nil || inc.Status.RemediationRef == "" {
			return false, "no remediation"
		}
		var rem kur8iov1alpha1.KuratioRemediation
		if err := env.Client.Get(ctx, client.ObjectKey{Name: inc.Status.RemediationRef}, &rem); err != nil {
			return false, err.Error()
		}
		if rem.Spec.RunbookRef != "node-reboot-memory" || rem.Spec.Approval != "" {
			t.Fatalf("remediation %s ran %s with approval %q; want node-reboot-memory without one",
				rem.Name, rem.Spec.RunbookRef, rem.Spec.Approval)
		}
		return rem.Status.Phase == kur8iov1alpha1.RemediationSucceeded,
			fmt.Sprintf("%s %+v %v", rem.Status.Phase, rem.Status.Steps, rem.Status.Conditions)
	})
}

// usePolicyPack puts the spec of one of the chart's Policy packs on the
// cluster's Policy for one test, and the suite's own back afterwards. The
// suite's rate limits stay: the tests before this one may have used up the
// default ones.
func usePolicyPack(t *testing.T, pack string) {
	t.Helper()
	ctx := context.Background()
	out, err := run("helm", "template", "kur8io", filepath.Join("..", "..", "charts", "kur8io"),
		"--set", "policyPack="+pack, "--show-only", "templates/policy.yaml")
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var want, pol kur8iov1alpha1.KuratioPolicy
	if err := yaml.UnmarshalStrict([]byte(out), &want); err != nil {
		t.Fatal(err)
	}
	key := client.ObjectKey{Name: kur8iov1alpha1.PolicyName}
	if err := env.Client.Get(ctx, key, &pol); err != nil {
		t.Fatal(err)
	}
	was := pol.DeepCopy()
	pol.Spec = want.Spec
	pol.Spec.RateLimits = was.Spec.RateLimits
	// A patch, as in changeCheck.
	if err := env.Client.Patch(ctx, &pol, client.MergeFrom(was)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := env.Client.Get(ctx, key, &pol); err == nil {
			base := pol.DeepCopy()
			pol.Spec = was.Spec
			_ = env.Client.Patch(ctx, &pol, client.MergeFrom(base))
		}
	})
}

// TestK3sWatchdog: the agent node hangs so hard that neither the agent nor
// k3s runs. Nobody feeds the watchdog, so the kernel reboots the node once
// its timeout (1m in this suite) passes.
func TestK3sWatchdog(t *testing.T) {
	needTopology(t, topologyK3s)
	defer dump(t)
	agent := k3sAgentNode(t)

	nodeExec(t, agent, "modprobe", "softdog")
	// The agent opens the device when it starts; the kubelet restarts it.
	nodeExec(t, agent, "pkill", "-TERM", "-x", "agent")
	// The agent's container has its own /dev node, so fuser on the host's
	// cannot see it; the driver's state can.
	eventually(t, "watchdog armed", 3*time.Minute, func() (bool, string) {
		out, _ := onNode(agent, "cat", "/sys/class/watchdog/watchdog0/state")
		return strings.TrimSpace(out) == "active", out
	})

	boot := bootID(agent)
	nodeExec(t, agent, "sh", "-c", "systemctl kill --signal=SIGSTOP k3s-agent && pkill -STOP -x agent")
	t.Cleanup(func() {
		_, _ = onNode(agent, "sh", "-c", "pkill -CONT -x agent; systemctl kill --signal=SIGCONT k3s-agent")
	})
	stopped := time.Now()
	waitRebooted(t, agent, boot, 5*time.Minute)
	t.Logf("rebooted %s after the agent stopped", time.Since(stopped).Round(time.Second))
}
