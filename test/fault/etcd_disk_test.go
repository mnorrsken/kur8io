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

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// TestEtcdSlowDisk limits etcd's writes to 10 a second with the cgroup v2
// io.max of its process (kind: the etcd container; k3s: k3s itself, which
// runs etcd), so its fsyncs wait. Detect only: the incident is Undiagnosed.
func TestEtcdSlowDisk(t *testing.T) {
	var pid, dataDir string
	switch env.Topology {
	case "basic":
		pid, dataDir = "$(pgrep -x etcd | head -1)", "/var/lib/etcd"
	case topologyK3s:
		pid, dataDir = "$(systemctl show -P MainPID k3s)", "/var/lib/rancher/k3s/server/db"
	default:
		t.Skipf("runs on the basic and k3s topologies; this run is %s", env.Topology)
	}
	ctx := context.Background()
	defer dump(t)
	cp := env.ControlPlanes[0]
	// The whole disk under the data folder, and the process's cgroup.
	limit := func(wiops string) string {
		return "set -e; cg=/sys/fs/cgroup$(cut -d: -f3 /proc/" + pid + "/cgroup); " +
			"dev=$(findmnt -no MAJ:MIN -T " + dataDir + " | tr -d ' '); " +
			"if [ -e /sys/dev/block/$dev/partition ]; then dev=$(cat /sys/dev/block/$dev/../dev); fi; " +
			"echo \"$dev wiops=" + wiops + "\" > $cg/io.max; cat $cg/io.max"
	}
	t.Cleanup(func() { _, _ = onNode(cp, "sh", "-c", limit("max")) })
	t.Logf("io.max: %s", nodeExec(t, cp, "sh", "-c", limit("10")))
	since := time.Now()

	find := func() *kur8iov1alpha1.Incident { return incidentFor(ctx, "etcd-slow-disk", cp) }
	inc := waitUndiagnosed(t, find, since, 20*time.Minute)
	t.Logf("wal fsync p99 %s ms, backend commit p99 %s ms", evidence(inc, "wal-fsync-p99-ms"),
		evidence(inc, "backend-commit-p99-ms"))
	nodeExec(t, cp, "sh", "-c", limit("max"))
	waitCleared(t, find, 5*time.Minute)
}
