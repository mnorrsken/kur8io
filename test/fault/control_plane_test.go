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
	"slices"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const apiCheck = "control-plane-apiserver-not-ready"

// apiServerContainer is the running kube-apiserver container's id on a node.
func apiServerContainer(node string) string {
	out, _ := onNode(node, "crictl", "ps", "--name", "kube-apiserver", "--state", "running", "-q")
	return strings.TrimSpace(out)
}

// readyz is the node's own API server's /readyz answer.
func readyz(node string) (bool, string) {
	out, err := onNode(node, "curl", "-sk", "--max-time", "3", "https://127.0.0.1:6443/readyz")
	return err == nil && strings.TrimSpace(out) == "ok", strings.TrimSpace(out)
}

// TestAPIServerNotReady: the API server on one of three control planes hangs
// (SIGSTOP). Its liveness probe is removed first, so the kubelet leaves it
// alone and only Kuratio can bring it back: it must pick
// control-plane-restart-apiserver, which stops the container through the
// runtime, and the kubelet must start a working one.
func TestAPIServerNotReady(t *testing.T) {
	needTopology(t, "ha")
	ctx := context.Background()
	defer dump(t)

	var leader string
	eventually(t, "leader elected", 2*time.Minute, func() (bool, string) {
		var msg string
		leader, msg = leaderNode(ctx)
		return leader != "", msg
	})
	// Not the leading controller's node: its local API server is the one
	// it tries first.
	i := slices.IndexFunc(env.ControlPlanes, func(n string) bool { return n != leader })
	cp := env.ControlPlanes[i]

	before := apiServerContainer(cp)
	nodeExec(t, cp, "sh", "-c", "cp "+apiServerManifest+" /root/kube-apiserver.yaml.orig && "+
		"sed -i '/livenessProbe:/,/timeoutSeconds:/d' "+apiServerManifest)
	t.Cleanup(func() {
		_, _ = onNode(cp, "pkill", "-CONT", "-x", "kube-apiserver")
		_, _ = onNode(cp, "cp", "/root/kube-apiserver.yaml.orig", apiServerManifest)
		eventually(t, "API server ready again on "+cp, 4*time.Minute, func() (bool, string) { return readyz(cp) })
	})
	eventually(t, "API server without a liveness probe", 4*time.Minute, func() (bool, string) {
		id := apiServerContainer(cp)
		ok, out := readyz(cp)
		return ok && id != "" && id != before, "container " + id + ", readyz " + out
	})
	hung := apiServerContainer(cp)

	nodeExec(t, cp, "pkill", "-STOP", "-x", "kube-apiserver")
	stopped := time.Now()
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, apiCheck, cp) },
		stopped, 7*time.Minute)
	if rem.Spec.RunbookRef != "control-plane-restart-apiserver" {
		t.Fatalf("runbook %s ran; want control-plane-restart-apiserver", rem.Spec.RunbookRef)
	}
	if msg := rem.Status.Steps[0].Message; !strings.Contains(msg, "stopped container kube-apiserver") {
		t.Fatalf("step message %q", msg)
	}
	eventually(t, "a new API server ready on "+cp, 3*time.Minute, func() (bool, string) {
		id := apiServerContainer(cp)
		ok, out := readyz(cp)
		return ok && id != hung, "container " + id + ", readyz " + out
	})
}

const leaderCheck = "control-plane-no-leader"

// TestNoSchedulerLeader and TestNoControllerManagerLeader: every instance of
// the component hangs (SIGSTOP), so nobody renews its Lease. Their liveness
// probes are removed first, so the kubelet leaves them alone. Kuratio must
// restart the instance on the last holder's node, and the fresh instance
// must take the Lease.
func TestNoSchedulerLeader(t *testing.T) {
	testNoLeader(t, "kube-scheduler", "control-plane-restart-scheduler")
}

func TestNoControllerManagerLeader(t *testing.T) {
	testNoLeader(t, "kube-controller-manager", "control-plane-restart-controller-manager")
}

func testNoLeader(t *testing.T, component, runbook string) {
	needTopology(t, "ha")
	ctx := context.Background()
	defer dump(t)
	manifest := "/etc/kubernetes/manifests/" + component + ".yaml"
	backup := "/root/" + component + ".yaml.orig"
	// argv[0] is the component; its process name is cut to 15 characters.
	pattern := "^(/usr/local/bin/)?" + component + "( |$)"
	running := func(node string) string {
		out, _ := onNode(node, "crictl", "ps", "--name", component, "--state", "running", "-q")
		return strings.TrimSpace(out)
	}

	before := map[string]string{}
	for _, cp := range env.ControlPlanes {
		before[cp] = running(cp)
		nodeExec(t, cp, "sh", "-c", "cp "+manifest+" "+backup+" && sed -i '/livenessProbe:/,/timeoutSeconds:/d' "+manifest)
	}
	t.Cleanup(func() {
		for _, cp := range env.ControlPlanes {
			_, _ = onNode(cp, "pkill", "-CONT", "-f", pattern)
			_, _ = onNode(cp, "cp", backup, manifest)
		}
		eventually(t, component+" leads again", 4*time.Minute, func() (bool, string) { return leaseFresh(ctx, component) })
	})
	for _, cp := range env.ControlPlanes {
		eventually(t, component+" without a liveness probe on "+cp, 4*time.Minute, func() (bool, string) {
			id := running(cp)
			return id != "" && id != before[cp], "container " + id
		})
	}
	eventually(t, component+" leads", 3*time.Minute, func() (bool, string) { return leaseFresh(ctx, component) })

	for _, cp := range env.ControlPlanes {
		nodeExec(t, cp, "pkill", "-STOP", "-f", pattern)
	}
	stopped := time.Now()
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident {
		return incidentForTarget(ctx, leaderCheck, component)
	}, stopped, 8*time.Minute)
	if rem.Spec.RunbookRef != runbook {
		t.Fatalf("runbook %s ran; want %s", rem.Spec.RunbookRef, runbook)
	}
	if msg := rem.Status.Steps[0].Message; !strings.Contains(msg, "stopped container "+component) {
		t.Fatalf("step message %q", msg)
	}
	eventually(t, component+" leads after the restart", 3*time.Minute, func() (bool, string) {
		return leaseFresh(ctx, component)
	})
}

// leaseFresh reports whether a kube-system Lease was renewed in the last
// 15 seconds, and by whom.
func leaseFresh(ctx context.Context, name string) (bool, string) {
	var l coordinationv1.Lease
	if err := env.Client.Get(ctx, client.ObjectKey{Namespace: "kube-system", Name: name}, &l); err != nil {
		return false, err.Error()
	}
	if l.Spec.RenewTime == nil || l.Spec.HolderIdentity == nil {
		return false, "not held"
	}
	age := time.Since(l.Spec.RenewTime.Time)
	return age < 15*time.Second, fmt.Sprintf("held by %s, renewed %s ago", *l.Spec.HolderIdentity, age.Round(time.Second))
}
