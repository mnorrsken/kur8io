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

	"google.golang.org/grpc"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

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

const (
	appsNS     = "apps"
	kubeSystem = "kube-system"
)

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
		{UID: "3333-cc", Namespace: kubeSystem, Name: "coredns"},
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

// fakeRuntime is a container runtime with pods and their containers.
type fakeRuntime struct {
	runtimeapi.RuntimeServiceClient
	pods       []*runtimeapi.PodSandbox
	containers map[string][]*runtimeapi.Container
	stopped    []string
}

func (f *fakeRuntime) ListPodSandbox(_ context.Context, req *runtimeapi.ListPodSandboxRequest,
	_ ...grpc.CallOption) (*runtimeapi.ListPodSandboxResponse, error) {
	var out []*runtimeapi.PodSandbox
	for _, p := range f.pods {
		match := true
		for k, v := range req.GetFilter().GetLabelSelector() {
			match = match && p.GetLabels()[k] == v
		}
		if match {
			out = append(out, p)
		}
	}
	return &runtimeapi.ListPodSandboxResponse{Items: out}, nil
}

func (f *fakeRuntime) ListContainers(_ context.Context, req *runtimeapi.ListContainersRequest,
	_ ...grpc.CallOption) (*runtimeapi.ListContainersResponse, error) {
	return &runtimeapi.ListContainersResponse{Containers: f.containers[req.GetFilter().GetPodSandboxId()]}, nil
}

func (f *fakeRuntime) StopContainer(_ context.Context, req *runtimeapi.StopContainerRequest,
	_ ...grpc.CallOption) (*runtimeapi.StopContainerResponse, error) {
	f.stopped = append(f.stopped, req.GetContainerId())
	return &runtimeapi.StopContainerResponse{}, nil
}

func staticPod(id, component string, static bool) *runtimeapi.PodSandbox {
	src := "api"
	if static {
		src = "file"
	}
	return &runtimeapi.PodSandbox{Id: id,
		Metadata:    &runtimeapi.PodSandboxMetadata{Name: component + "-cp1", Namespace: kubeSystem},
		Labels:      map[string]string{"component": component, "io.kubernetes.pod.namespace": kubeSystem},
		Annotations: map[string]string{"kubernetes.io/config.source": src}}
}

func TestRestartStaticPod(t *testing.T) {
	ctx := context.Background()
	rt := &fakeRuntime{
		pods: []*runtimeapi.PodSandbox{staticPod("sb-api", "kube-apiserver", true),
			staticPod("sb-sched", "kube-scheduler", false)},
		containers: map[string][]*runtimeapi.Container{"sb-api": {{Id: "c-api",
			Metadata: &runtimeapi.ContainerMetadata{Name: "kube-apiserver"}}}},
	}
	kubeadm, _ := distro.Get(distro.Kubeadm)
	o := &Ops{Distro: kubeadm,
		Runtime: func(context.Context) (runtimeapi.RuntimeServiceClient, func(), error) { return rt, func() {}, nil }}
	act := func(c kur8iov1alpha1.StaticPodComponent) kur8iov1alpha1.Action {
		return kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartStaticPod,
			RestartStaticPod: &kur8iov1alpha1.RestartStaticPodAction{Component: c}}
	}

	msg, err := o.Run(ctx, act("kube-apiserver"), true)
	if err != nil || msg != "dry run: would stop container kube-apiserver of kube-system/kube-apiserver-cp1" ||
		len(rt.stopped) != 0 {
		t.Fatalf("dry run = %q, %v, stopped %v", msg, err, rt.stopped)
	}
	msg, err = o.Run(ctx, act("kube-apiserver"), false)
	if err != nil || !strings.Contains(msg, "stopped container kube-apiserver") || len(rt.stopped) != 1 ||
		rt.stopped[0] != "c-api" {
		t.Fatalf("restart = %q, %v, stopped %v", msg, err, rt.stopped)
	}
	// A pod with that label but not from a manifest is not a static pod.
	if _, err := o.Run(ctx, act("kube-scheduler"), false); err == nil ||
		!strings.Contains(err.Error(), "no static pod kube-scheduler") {
		t.Fatalf("scheduler: %v", err)
	}
	// Not on the allowlist (etcd, or anything on k3s).
	if _, err := o.RestartStaticPod(ctx, "etcd", false); err == nil {
		t.Fatal("etcd restarted")
	}
	o.Distro, _ = distro.Get(distro.K3s)
	if _, err := o.Run(ctx, act("kube-apiserver"), false); err == nil || len(rt.stopped) != 1 {
		t.Fatalf("restarted on k3s: %v", err)
	}
	// A pod without a running container: the kubelet is on it.
	o.Distro = kubeadm
	rt.containers = nil
	if _, err := o.Run(ctx, act("kube-apiserver"), false); err == nil ||
		!strings.Contains(err.Error(), "no running container") {
		t.Fatalf("no container: %v", err)
	}
}

func TestRestartTimeSync(t *testing.T) {
	u := &fakeUnits{}
	o := &Ops{Units: u}
	a := kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartTimeSync}
	msg, err := o.Run(context.Background(), a, true)
	if err != nil || msg != "dry run: would restart chronyd.service, now active (running)" || len(u.restarts) != 0 {
		t.Fatalf("dry run: %q %v, restarts %v", msg, err, u.restarts)
	}
	if msg, err = o.Run(context.Background(), a, false); err != nil || msg != "restarted chronyd.service" ||
		len(u.restarts) != 1 {
		t.Fatalf("%q %v, restarts %v", msg, err, u.restarts)
	}
	if msg, err = (&Ops{}).RestartTimeSync(context.Background(), false); err == nil {
		t.Fatalf("no systemd: %q", msg)
	}
}
