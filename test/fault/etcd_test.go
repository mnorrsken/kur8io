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
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	etcdCheck     = "etcd-member-unhealthy"
	quotaCheck    = "etcd-db-near-quota"
	nospaceCheck  = "etcd-nospace"
	etcdManifest  = "/etc/kubernetes/manifests/etcd.yaml"
	etcdBackup    = "/root/etcd.yaml.orig"
	fillNamespace = "kur8io-fault-etcd"
	// fillMiB is how much the tests write to etcd and delete again.
	fillMiB = 60
)

// etcdContainer is the running etcd container's id on a kind node.
func etcdContainer(node string) string {
	out, _ := onNode(node, "crictl", "ps", "--name", "etcd", "--state", "running", "-q")
	return strings.TrimSpace(out)
}

// etcdHealthy reads the node's member's /health.
func etcdHealthy(node string) (bool, string) {
	out, err := onNode(node, "curl", "-s", "--max-time", "3", "http://127.0.0.1:2381/health")
	return err == nil && strings.Contains(out, `"health":"true"`), strings.TrimSpace(out)
}

// etcdGauge reads one unlabelled gauge of the node's member; -1 when the
// member does not answer.
func etcdGauge(node, name string) int64 {
	out, err := onNode(node, "sh", "-c", "curl -s --max-time 3 http://127.0.0.1:2381/metrics | grep '^"+name+" '")
	_, v, _ := strings.Cut(strings.TrimSpace(out), " ")
	f, perr := strconv.ParseFloat(v, 64)
	if err != nil || perr != nil {
		return -1
	}
	return int64(f)
}

// etcdMetric is etcdGauge for a member that must answer.
func etcdMetric(t *testing.T, node, name string) int64 {
	t.Helper()
	v := etcdGauge(node, name)
	if v < 0 {
		t.Fatalf("%s on %s: no answer", name, node)
	}
	return v
}

// etcdctl runs etcdctl in the node's etcd container (kind), as kubeadm's
// healthcheck client.
func etcdctl(t *testing.T, node string, args ...string) string {
	t.Helper()
	return nodeExec(t, node, append([]string{"crictl", "exec", etcdContainer(node), "etcdctl",
		"--endpoints=https://127.0.0.1:2379", "--cacert=/etc/kubernetes/pki/etcd/ca.crt",
		"--cert=/etc/kubernetes/pki/etcd/healthcheck-client.crt",
		"--key=/etc/kubernetes/pki/etcd/healthcheck-client.key"}, args...)...)
}

// compact compacts etcd's history up to the current revision (kind), so
// what the tests deleted becomes free space in every member's file.
func compact(t *testing.T, node string) {
	t.Helper()
	var st []struct {
		Status struct {
			Header struct {
				Revision int64 `json:"revision"`
			} `json:"header"`
		} `json:"Status"`
	}
	if err := json.Unmarshal([]byte(etcdctl(t, node, "endpoint", "status", "-w", "json")), &st); err != nil ||
		len(st) == 0 {
		t.Fatalf("etcd status: %v", err)
	}
	etcdctl(t, node, "compact", strconv.FormatInt(st[0].Status.Header.Revision, 10), "--physical")
}

// fill writes up to n ConfigMaps of 900 KiB to etcd and stops at the first
// error, which it returns.
func fill(ctx context.Context, t *testing.T, n int) error {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: fillNamespace}}
	if err := env.Client.Create(ctx, ns); client.IgnoreAlreadyExists(err) != nil {
		t.Fatal(err)
	}
	blob := strings.Repeat("x", 900<<10)
	for i := range n {
		cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("fill-%d", i), Namespace: fillNamespace},
			Data: map[string]string{"blob": blob}}
		if err := env.Client.Create(ctx, cm); client.IgnoreAlreadyExists(err) != nil {
			return err
		}
	}
	return nil
}

// emptyFill deletes what fill wrote.
func emptyFill(ctx context.Context) error {
	return env.Client.DeleteAllOf(ctx, &corev1.ConfigMap{}, client.InNamespace(fillNamespace))
}

// patchCheck changes a check for the test and puts it back afterwards.
func patchCheck(t *testing.T, name string, mut func(*kur8iov1alpha1.CheckSpec)) {
	t.Helper()
	ctx := context.Background()
	var c kur8iov1alpha1.Check
	if err := env.Client.Get(ctx, client.ObjectKey{Name: name}, &c); err != nil {
		t.Fatal(err)
	}
	was := c.Spec.DeepCopy()
	mut(&c.Spec)
	if err := env.Client.Update(ctx, &c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := env.Client.Get(ctx, client.ObjectKey{Name: name}, &c); err == nil {
			c.Spec = *was
			_ = env.Client.Update(ctx, &c)
		}
	})
}

// fragmentedOn makes the quota check fault on one node as soon as 40 MiB of
// its member's file is free, instead of at 80% of a 2 GiB quota.
func fragmentedOn(t *testing.T, node string) {
	patchCheck(t, quotaCheck, func(s *kur8iov1alpha1.CheckSpec) {
		s.FaultWhen = "result.ok && result.dbSizeBytes - result.dbSizeInUseBytes > 40 * 1048576"
		s.Interval = metav1.Duration{Duration: 15 * time.Second}
		s.For = metav1.Duration{Duration: 15 * time.Second}
		s.Source.Node.NodeSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/hostname": node}}
	})
}

// notLeader picks a control-plane node that does not run the leading
// controller.
func notLeader(ctx context.Context, t *testing.T) string {
	t.Helper()
	var leader string
	eventually(t, "leader elected", 2*time.Minute, func() (bool, string) {
		var msg string
		leader, msg = leaderNode(ctx)
		return leader != "", msg
	})
	return env.ControlPlanes[slices.IndexFunc(env.ControlPlanes, func(n string) bool { return n != leader })]
}

// TestEtcdMemberHung: the etcd member on one of three control planes hangs
// (SIGSTOP). Its liveness probe is removed first, so the kubelet leaves it
// alone. The other two keep quorum, so Kuratio must restart it with
// etcd-restart-member.
func TestEtcdMemberHung(t *testing.T) {
	needTopology(t, "ha")
	ctx := context.Background()
	defer dump(t)
	cp := notLeader(ctx, t)

	before := etcdContainer(cp)
	nodeExec(t, cp, "sh", "-c", "cp "+etcdManifest+" "+etcdBackup+" && "+
		"sed -i '/livenessProbe:/,/timeoutSeconds:/d' "+etcdManifest)
	t.Cleanup(func() {
		_, _ = onNode(cp, "pkill", "-CONT", "-x", "etcd")
		changed := etcdContainer(cp)
		_, _ = onNode(cp, "cp", etcdBackup, etcdManifest)
		// The kubelet starts a member from the restored manifest.
		eventually(t, "etcd from the restored manifest on "+cp, 4*time.Minute, func() (bool, string) {
			id := etcdContainer(cp)
			ok, out := etcdHealthy(cp)
			return ok && id != "" && id != changed, "container " + id + ", health " + out
		})
	})
	eventually(t, "etcd without a liveness probe", 4*time.Minute, func() (bool, string) {
		id := etcdContainer(cp)
		ok, out := etcdHealthy(cp)
		return ok && id != "" && id != before, "container " + id + ", health " + out
	})
	hung := etcdContainer(cp)

	nodeExec(t, cp, "pkill", "-STOP", "-x", "etcd")
	stopped := time.Now()
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.Incident { return incidentFor(ctx, etcdCheck, cp) },
		stopped, 7*time.Minute)
	if rem.Spec.RunbookRef != "etcd-restart-member" {
		t.Fatalf("runbook %s ran; want etcd-restart-member", rem.Spec.RunbookRef)
	}
	if msg := rem.Status.Steps[0].Message; !strings.Contains(msg, "stopped container etcd") {
		t.Fatalf("step message %q", msg)
	}
	eventually(t, "a new etcd member healthy on "+cp, 3*time.Minute, func() (bool, string) {
		id := etcdContainer(cp)
		ok, out := etcdHealthy(cp)
		return ok && id != hung, "container " + id + ", health " + out
	})
}

// TestEtcdDefragment: 60 MiB is written to etcd, deleted and compacted, so
// every member's file is mostly free space. With the quota check made to
// fault on one member, Kuratio must defragment that member, and its file
// must shrink.
func TestEtcdDefragment(t *testing.T) {
	needTopology(t, "ha")
	ctx := context.Background()
	defer dump(t)
	cp := notLeader(ctx, t)
	eventually(t, "etcd running on "+cp, 3*time.Minute, func() (bool, string) {
		ok, out := etcdHealthy(cp)
		return ok && etcdContainer(cp) != "", out
	})

	t.Cleanup(func() {
		_ = env.Client.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: fillNamespace}})
	})
	if err := fill(ctx, t, fillMiB); err != nil {
		t.Fatal(err)
	}
	if err := emptyFill(ctx); err != nil {
		t.Fatal(err)
	}
	compact(t, cp)
	size := etcdMetric(t, cp, "etcd_mvcc_db_total_size_in_bytes")
	t.Logf("etcd on %s: %d MiB, %d MiB in use", cp, size>>20, etcdMetric(t, cp, "etcd_mvcc_db_total_size_in_use_in_bytes")>>20)

	start := time.Now()
	fragmentedOn(t, cp)
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.Incident { return incidentFor(ctx, quotaCheck, cp) },
		start, 5*time.Minute)
	if rem.Spec.RunbookRef != "etcd-defragment" {
		t.Fatalf("runbook %s ran; want etcd-defragment", rem.Spec.RunbookRef)
	}
	if msg := rem.Status.Steps[0].Message; !strings.Contains(msg, "defragmented etcd member") {
		t.Fatalf("step message %q", msg)
	}
	if after := etcdMetric(t, cp, "etcd_mvcc_db_total_size_in_bytes"); after > size/2 {
		t.Fatalf("etcd on %s is %d MiB after the defragmentation, was %d MiB", cp, after>>20, size>>20)
	}
}

// TestEtcdNoSpace: etcd's quota is set just above its size and filled until
// it raises NOSPACE. etcd then refuses writes, so no Incident can be written;
// the agent must record the fault in its journal, and Kuratio must not
// restart the member. The test recovers by hand: compact, defragment,
// disarm.
func TestEtcdNoSpace(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	cp := env.Cluster + "-control-plane"

	quota := etcdMetric(t, cp, "etcd_mvcc_db_total_size_in_bytes") + 30<<20
	nodeExec(t, cp, "sh", "-c", "cp "+etcdManifest+" "+etcdBackup+" && "+
		fmt.Sprintf("sed -i 's|- etcd$|- etcd\\n    - --quota-backend-bytes=%d|' ", quota)+etcdManifest)
	recovered := false
	recover := func() {
		if recovered {
			return
		}
		recovered = true
		compact(t, cp)
		etcdctl(t, cp, "defrag")
		etcdctl(t, cp, "alarm", "disarm")
		_ = env.Client.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: fillNamespace}})
		nodeExec(t, cp, "cp", etcdBackup, etcdManifest)
		eventually(t, "etcd back on its normal quota", 4*time.Minute, func() (bool, string) {
			ok, out := etcdHealthy(cp)
			return ok && etcdGauge(cp, "etcd_server_quota_backend_bytes") > quota, out
		})
	}
	t.Cleanup(recover)
	eventually(t, "etcd on a quota of "+strconv.FormatInt(quota>>20, 10)+" MiB", 4*time.Minute, func() (bool, string) {
		ok, out := etcdHealthy(cp)
		return ok && etcdGauge(cp, "etcd_server_quota_backend_bytes") == quota, out
	})
	eventually(t, "API server back", 3*time.Minute, func() (bool, string) { return readyz(cp) })

	err := fill(ctx, t, 60)
	if err == nil || !strings.Contains(err.Error(), "database space exceeded") {
		t.Fatalf("filling etcd ended with %v; want database space exceeded", err)
	}
	eventually(t, "the agent's journal records NOSPACE", 2*time.Minute, func() (bool, string) {
		out, _ := onNode(cp, "sh", "-c", "grep '\"etcd-nospace\"' /var/lib/kur8io/journal.jsonl | grep '\"fault\"' | tail -1")
		return strings.TrimSpace(out) != "", out
	})
	// A minute more under NOSPACE: the member check must stay quiet. No
	// Incident can be written now, so the journal is what shows it. (The
	// restarts for the quota change make it fault briefly, before and after.)
	memberFaults := func() string {
		out, _ := onNode(cp, "sh", "-c", "grep '\"etcd-member-unhealthy\"' /var/lib/kur8io/journal.jsonl | grep -c '\"fault\"'")
		return strings.TrimSpace(out)
	}
	before := memberFaults()
	time.Sleep(time.Minute)
	if after := memberFaults(); after != before {
		t.Fatalf("etcd-member-unhealthy faulted under NOSPACE: %s journal entries, %s before", after, before)
	}
	recover()
}

// TestK3sEtcdUnreachable: the k3s server's etcd health endpoint stops
// answering (a firewall rule; k3s's etcd runs inside k3s and cannot be
// stopped alone). Kuratio must pick etcd-restart-k3s-server, and the safety
// gate must hold it: the lab has one server, so no quorum to spare.
func TestK3sEtcdUnreachable(t *testing.T) {
	needTopology(t, topologyK3s)
	ctx := context.Background()
	defer dump(t)
	server := env.ControlPlanes[0]
	since := nodeExec(t, server, "systemctl", "show", "k3s", "-p", "ActiveEnterTimestamp")

	rule := []string{"INPUT", "-i", "lo", "-p", "tcp", "--dport", "2381", "-j", "REJECT"}
	nodeExec(t, server, append([]string{"iptables", "-I"}, rule...)...)
	t.Cleanup(func() { _, _ = onNode(server, append([]string{"iptables", "-D"}, rule...)...) })

	heldFor(ctx, t, etcdCheck, server, "etcd-restart-k3s-server", 4*time.Minute)
	if now := nodeExec(t, server, "systemctl", "show", "k3s", "-p", "ActiveEnterTimestamp"); now != since {
		t.Fatalf("k3s was restarted: %s, was %s", now, since)
	}
}

// TestK3sEtcdFragmented: as TestEtcdDefragment, on the k3s server. k3s has
// no etcdctl, so the API server's own compaction (every 5 minutes) frees
// the space. Kuratio must pick etcd-defragment, and the gate must hold it on
// the only member.
func TestK3sEtcdFragmented(t *testing.T) {
	needTopology(t, topologyK3s)
	ctx := context.Background()
	defer dump(t)
	server := env.ControlPlanes[0]

	t.Cleanup(func() {
		_ = env.Client.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: fillNamespace}})
	})
	if err := fill(ctx, t, fillMiB); err != nil {
		t.Fatal(err)
	}
	if err := emptyFill(ctx); err != nil {
		t.Fatal(err)
	}
	fragmentedOn(t, server)
	size := etcdMetric(t, server, "etcd_mvcc_db_total_size_in_bytes")
	heldFor(ctx, t, quotaCheck, server, "etcd-defragment", 9*time.Minute)
	if after := etcdMetric(t, server, "etcd_mvcc_db_total_size_in_bytes"); after < size {
		t.Fatalf("etcd shrank from %d to %d MiB; the defragmentation must have been held", size>>20, after>>20)
	}
}

// heldFor waits for check's incident on node to get a remediation of runbook
// that the safety gate holds for quorum, and checks it is still held a
// minute later.
func heldFor(ctx context.Context, t *testing.T, check, node, runbook string, timeout time.Duration) {
	t.Helper()
	held := func() (bool, string) {
		inc := incidentFor(ctx, check, node)
		if inc == nil || inc.Status.RemediationRef == "" {
			return false, "no remediation yet"
		}
		var rem kur8iov1alpha1.Remediation
		if err := env.Client.Get(ctx, client.ObjectKey{Name: inc.Status.RemediationRef}, &rem); err != nil {
			return false, err.Error()
		}
		if rem.Spec.RunbookRef != runbook {
			t.Fatalf("runbook %s; want %s", rem.Spec.RunbookRef, runbook)
		}
		switch rem.Status.Phase {
		case kur8iov1alpha1.RemediationPending, kur8iov1alpha1.RemediationAwaitingApproval:
		default:
			t.Fatalf("remediation on the only server is %s: %+v", rem.Status.Phase, rem.Status.Steps)
		}
		for _, c := range rem.Status.Conditions {
			if strings.Contains(c.Message, "quorum") {
				return true, c.Message
			}
		}
		return false, fmt.Sprintf("%s: %v", rem.Status.Phase, rem.Status.Conditions)
	}
	eventually(t, "remediation held for quorum", timeout, held)
	time.Sleep(time.Minute)
	if ok, msg := held(); !ok {
		t.Fatalf("no longer held: %s", msg)
	}
}
