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

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// TestEtcdSlowDisk limits etcd's writes with the cgroup v2 io.max of its
// process, so its fsyncs wait: to 10 a second on kind (the etcd container),
// to 30 on k3s, where the limit is for k3s itself, which runs etcd; with 10
// the API server in it gives up and k3s stops. Detect only: the incident is
// Undiagnosed.
func TestEtcdSlowDisk(t *testing.T) {
	var pid, dataDir, writes string
	switch env.Topology {
	case "basic":
		pid, dataDir, writes = "$(pgrep -x etcd | head -1)", "/var/lib/etcd", "10"
	case topologyK3s:
		pid, dataDir, writes = "$(systemctl show -P MainPID k3s)", "/var/lib/rancher/k3s/server/db", "30"
	default:
		t.Skipf("runs on the basic and k3s topologies; this run is %s", env.Topology)
	}
	ctx := context.Background()
	defer dump(t)
	cp := env.ControlPlanes[0]
	// The whole disk under the data folder, and the process's cgroup. Found
	// once: if etcd stops under the limit, its process says nothing any more,
	// but the cgroup and its limit can stay.
	dev, file, ok := strings.Cut(nodeExec(t, cp, "sh", "-c", "set -e; cg=/sys/fs/cgroup$(cut -d: -f3 /proc/"+pid+"/cgroup); "+
		"dev=$(findmnt -no MAJ:MIN -T "+dataDir+" | tr -d ' '); "+
		"if [ -e /sys/dev/block/$dev/partition ]; then dev=$(cat /sys/dev/block/$dev/../dev); fi; "+
		"test -e $cg/io.max; echo $dev $cg/io.max"), " ")
	if !ok {
		t.Fatalf("no disk and cgroup of etcd: %q", dev)
	}
	limit := func(wiops string) string {
		return fmt.Sprintf("echo '%s wiops=%s' > %s && cat %[3]s", dev, wiops, file)
	}
	t.Cleanup(func() {
		out, err := onNode(cp, "sh", "-c", limit("max"))
		t.Logf("limit removed: %v %s", err, out)
		// Later tests need the API server, which may be on its way back.
		eventually(t, "API server answers", 5*time.Minute, func() (bool, string) {
			return nodeReady(ctx, cp), readyWord(nodeReady(ctx, cp))
		})
	})
	t.Logf("io.max: %s", nodeExec(t, cp, "sh", "-c", limit(writes)))
	since := time.Now()

	find := func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, "etcd-slow-disk", cp) }
	inc := waitUndiagnosed(t, find, since, 20*time.Minute)
	t.Logf("wal fsync p99 %s ms, backend commit p99 %s ms", evidence(inc, "wal-fsync-p99-ms"),
		evidence(inc, "backend-commit-p99-ms"))
	nodeExec(t, cp, "sh", "-c", limit("max"))
	waitCleared(t, find, 5*time.Minute)
}
