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

package nodeops

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent/distro"
	"github.com/mnorrsken/kur8io/internal/agent/systemd"
)

type fakeUnits struct {
	restarts []string
	reboots  int
}

func (f *fakeUnits) State(context.Context, string) (systemd.State, error) {
	return systemd.State{LoadState: "loaded", ActiveState: "active", SubState: "running"}, nil
}
func (f *fakeUnits) Restart(_ context.Context, u string) error {
	f.restarts = append(f.restarts, u)
	return nil
}
func (f *fakeUnits) Reboot(context.Context) error { f.reboots++; return nil }

// pod makes a pod cgroup with anon memory and an empty cgroup.kill.
func pod(t *testing.T, dir string, anonMiB int64) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	stat := "file 100\nanon " + strconv.FormatInt(anonMiB<<20, 10) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "memory.stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.kill"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

const appsNS = "apps"

func killed(t *testing.T, dir string) bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "cgroup.kill"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data) == "1"
}

func TestFreeMemory(t *testing.T) {
	root := t.TempDir()
	// kind: systemd driver under kubelet.slice, uids with underscores.
	sd := filepath.Join(root, "kubelet.slice", "kubelet-kubepods.slice")
	big := pod(t, filepath.Join(sd, "kubelet-kubepods-burstable.slice", "kubelet-kubepods-burstable-pod1111_aa.slice"), 900)
	small := pod(t, filepath.Join(sd, "kubelet-kubepods-besteffort.slice", "kubelet-kubepods-besteffort-pod2222_bb.slice"), 50)
	sys := pod(t, filepath.Join(sd, "kubelet-kubepods-besteffort.slice", "kubelet-kubepods-besteffort-pod3333_cc.slice"), 2000)
	static := pod(t, filepath.Join(sd, "kubelet-kubepods-burstable.slice", "kubelet-kubepods-burstable-pod4444_dd.slice"), 3000)
	unknown := pod(t, filepath.Join(sd, "kubelet-kubepods-besteffort.slice", "kubelet-kubepods-besteffort-pod5555_ee.slice"), 4000)
	// Guaranteed pods sit directly under kubepods and are never seen.
	guaranteed := pod(t, filepath.Join(sd, "kubelet-kubepods-pod6666_ff.slice"), 5000)
	// cgroupfs driver.
	fsPod := pod(t, filepath.Join(root, "kubepods", "burstable", "pod7777-ab"), 800)
	own := pod(t, filepath.Join(root, "kubepods", "besteffort", "pod8888-cd"), 6000)

	sbs := []Sandbox{
		{UID: "1111-aa", Namespace: appsNS, Name: "big"},
		{UID: "2222-bb", Namespace: appsNS, Name: "small"},
		{UID: "3333-cc", Namespace: "kube-system", Name: "coredns"},
		{UID: "4444-dd", Namespace: appsNS, Name: "static", Static: true},
		{UID: "6666-ff", Namespace: appsNS, Name: "guaranteed"},
		{UID: "7777-ab", Namespace: appsNS, Name: "fs"},
		{UID: "8888-cd", Namespace: "kur8io-system", Name: "agent"},
	}
	o := &Ops{CgroupRoot: root, OwnNamespace: "kur8io-system",
		Sandboxes: func(context.Context) ([]Sandbox, error) { return sbs, nil }}

	msg, err := o.FreeMemory(context.Background(), kur8iov1alpha1.FreeMemoryAction{MaxPods: 3}, true)
	if err != nil || msg != "dry run: would kill apps/small (50 MiB, besteffort); "+
		"would kill apps/big (900 MiB, burstable); would kill apps/fs (800 MiB, burstable)" {
		t.Fatalf("dry run = %q, %v", msg, err)
	}
	if killed(t, small) {
		t.Fatal("a dry run killed")
	}

	msg, err = o.FreeMemory(context.Background(), kur8iov1alpha1.FreeMemoryAction{MaxPods: 2}, false)
	if err != nil || !strings.Contains(msg, "killed apps/small") || !strings.Contains(msg, "killed apps/big") {
		t.Fatalf("FreeMemory = %q, %v", msg, err)
	}
	if !killed(t, small) || !killed(t, big) || killed(t, fsPod) {
		t.Fatal("wrong pods killed")
	}
	for _, d := range []string{sys, static, unknown, guaranteed, own} {
		if killed(t, d) {
			t.Fatalf("%s must never be killed", d)
		}
	}

	o.Sandboxes = func(context.Context) ([]Sandbox, error) { return sbs[2:5], nil }
	if _, err := o.FreeMemory(context.Background(), kur8iov1alpha1.FreeMemoryAction{MaxPods: 1,
		ExcludeNamespaces: []string{appsNS}}, false); err == nil || !strings.Contains(err.Error(), "no pod may be killed") {
		t.Fatalf("nothing to kill: %v", err)
	}
}

func TestRebootAndRestart(t *testing.T) {
	host := t.TempDir()
	units := &fakeUnits{}
	k3s, _ := distro.Get(distro.K3s)
	stopped := false
	o := &Ops{HostRoot: host, Distro: k3s, Units: units, BeforeReboot: func() { stopped = true }}
	ctx := context.Background()

	if msg, err := o.Run(ctx, kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRebootNode}, true); err != nil ||
		msg != "dry run: would reboot the node" || units.reboots != 0 || stopped {
		t.Fatalf("dry run = %q, %v", msg, err)
	}
	if msg, err := o.Run(ctx, kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRebootNode}, false); err != nil ||
		msg != "reboot requested" || units.reboots != 1 || !stopped {
		t.Fatalf("reboot = %q, %v", msg, err)
	}

	if err := os.MkdirAll(filepath.Join(host, "run", "systemd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host, "run", "systemd", "container"), []byte("docker\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Run(ctx, kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRebootNode}, false); err == nil ||
		units.reboots != 1 {
		t.Fatalf("a container node was rebooted: %v", err)
	}

	restart := kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartSystemdUnit,
		RestartSystemdUnit: &kur8iov1alpha1.RestartSystemdUnitAction{Unit: "kubelet.service"}}
	if _, err := o.Run(ctx, restart, false); err == nil {
		t.Fatal("kubelet.service is not on the k3s allowlist")
	}
	restart.RestartSystemdUnit.Unit = "k3s-agent.service"
	if msg, err := o.Run(ctx, restart, false); err != nil || msg != "restarted k3s-agent.service" {
		t.Fatalf("restart = %q, %v", msg, err)
	}
}
