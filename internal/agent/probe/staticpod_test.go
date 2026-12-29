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

package probe

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent/distro"
)

const (
	apiServerLog = "/var/log/pods/kube-system_kube-apiserver-cp1_1/kube-apiserver/2.log"
	badFlag      = "Error: unknown flag: --nope"
	apiServer    = "kube-apiserver"
	staticSocket = "/static.sock"
)

// staticCRI is a container runtime with one container per entry of
// containers, all in the newest of its pods.
type staticCRI struct {
	runtimeapi.UnimplementedRuntimeServiceServer
	pods       []*runtimeapi.PodSandbox
	containers []*runtimeapi.ContainerStatus
	hang       bool
}

func (f *staticCRI) ListPodSandbox(ctx context.Context, _ *runtimeapi.ListPodSandboxRequest) (*runtimeapi.ListPodSandboxResponse, error) {
	if f.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &runtimeapi.ListPodSandboxResponse{Items: f.pods}, nil
}

func (f *staticCRI) ListContainers(_ context.Context, req *runtimeapi.ListContainersRequest) (*runtimeapi.ListContainersResponse, error) {
	resp := &runtimeapi.ListContainersResponse{}
	if req.GetFilter().GetPodSandboxId() != "new" {
		return resp, nil
	}
	for _, c := range f.containers {
		resp.Containers = append(resp.Containers, &runtimeapi.Container{Id: c.Id, State: c.State, CreatedAt: c.CreatedAt})
	}
	return resp, nil
}

func (f *staticCRI) ContainerStatus(_ context.Context, req *runtimeapi.ContainerStatusRequest) (*runtimeapi.ContainerStatusResponse, error) {
	for _, c := range f.containers {
		if c.Id == req.GetContainerId() {
			return &runtimeapi.ContainerStatusResponse{Status: c}, nil
		}
	}
	return &runtimeapi.ContainerStatusResponse{}, nil
}

func staticSandbox(id string, created int64, source string) *runtimeapi.PodSandbox {
	return &runtimeapi.PodSandbox{Id: id, CreatedAt: created, Annotations: map[string]string{"kubernetes.io/config.source": source}}
}

func TestStaticPod(t *testing.T) {
	// A short path: unix socket paths are limited to about 100 bytes.
	root, err := os.MkdirTemp("", "cri")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(root) }()
	writeLog(t, root, apiServerLog, "2026-12-29T02:57:04.442797419Z stderr F "+badFlag+"\n")
	lis, err := net.Listen("unix", filepath.Join(root, staticSocket))
	if err != nil {
		t.Fatal(err)
	}
	cri := &staticCRI{}
	srv := grpc.NewServer()
	runtimeapi.RegisterRuntimeServiceServer(srv, cri)
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()

	ended := time.Date(2026, 12, 29, 2, 57, 4, 0, time.UTC)
	exited := func(id string, created int64, message string) *runtimeapi.ContainerStatus {
		return &runtimeapi.ContainerStatus{Id: id, CreatedAt: created, State: runtimeapi.ContainerState_CONTAINER_EXITED,
			ExitCode: 1, Reason: "Error", Message: message, FinishedAt: ended.UnixNano(), LogPath: apiServerLog}
	}
	running := &runtimeapi.ContainerStatus{Id: "run", CreatedAt: 9, State: runtimeapi.ContainerState_CONTAINER_RUNNING}
	pods := []*runtimeapi.PodSandbox{staticSandbox("new", 2, "file"), staticSandbox("old", 1, "file")}
	const lastExit = "Error exit 1 at 2026-12-29T02:57:04Z"
	kubeadm := []string{apiServer}
	tests := []struct {
		name                         string
		cri                          staticCRI
		static                       []string
		container, lastExit, lastLog string
	}{
		{"crashed", staticCRI{pods: pods, containers: []*runtimeapi.ContainerStatus{exited("a", 1, "")}}, kubeadm,
			containerExited, lastExit, badFlag},
		{"runs between two crashes", staticCRI{pods: pods, containers: []*runtimeapi.ContainerStatus{exited("a", 1, ""), running}},
			kubeadm, containerRunning, lastExit, badFlag},
		{"never crashed", staticCRI{pods: pods, containers: []*runtimeapi.ContainerStatus{running}}, kubeadm, containerRunning, "", ""},
		{"the program cannot start", staticCRI{pods: pods,
			containers: []*runtimeapi.ContainerStatus{exited("a", 1, "exec: no such file")}}, kubeadm,
			containerExited, lastExit, "exec: no such file"},
		{"no image", staticCRI{pods: pods}, kubeadm, containerNotStarted, "", ""},
		{"no manifest", staticCRI{}, kubeadm, containerNoPod, "", ""},
		{"not a static pod", staticCRI{pods: []*runtimeapi.PodSandbox{staticSandbox("new", 2, "api")}}, kubeadm, containerNoPod, "", ""},
		{"the runtime hangs", staticCRI{hang: true}, kubeadm, "", "", ""},
		{"k3s has none", staticCRI{}, nil, "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cri.pods, cri.containers, cri.hang = tt.cri.pods, tt.cri.containers, tt.cri.hang
			// No service account: the API server cannot be asked at all.
			env := &Env{HostRoot: root, ServiceAccountDir: t.TempDir(),
				Distro: distro.Distribution{CRISockets: []string{staticSocket}, APIEndpoints: []string{"127.0.0.1:1"}, StaticPods: tt.static}}
			r := Run(context.Background(), env, &kur8iov1alpha1.NodeSource{Probe: kur8iov1alpha1.ProbeAPIServerReadyz,
				Timeout: metav1Duration(500 * time.Millisecond)})
			check(t, r, false, "cluster CA")
			if r["container"] != tt.container || r["lastExit"] != tt.lastExit || r["lastLog"] != tt.lastLog {
				t.Fatalf("container %q, lastExit %q, lastLog %q", r["container"], r["lastExit"], r["lastLog"])
			}
		})
	}
}

// TestStaticPodOfAHungAPIServer: the probe's timeout is over when the
// container runtime is asked.
func TestStaticPodOfAHungAPIServer(t *testing.T) {
	root, err := os.MkdirTemp("", "cri")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(root) }()
	lis, err := net.Listen("unix", filepath.Join(root, staticSocket))
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	runtimeapi.RegisterRuntimeServiceServer(srv, &staticCRI{pods: []*runtimeapi.PodSandbox{staticSandbox("new", 1, "file")},
		containers: []*runtimeapi.ContainerStatus{{Id: "run", State: runtimeapi.ContainerState_CONTAINER_RUNNING}}})
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()
	// It takes connections and never answers.
	hung, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hung.Close() }()
	sa := t.TempDir()
	_, ca := apiServerCert(t)
	if err := os.WriteFile(filepath.Join(sa, "ca.crt"), ca, 0o600); err != nil {
		t.Fatal(err)
	}
	env := &Env{HostRoot: root, ServiceAccountDir: sa, APIServerURL: "https://" + hung.Addr().String(),
		Distro: distro.Distribution{CRISockets: []string{staticSocket}, StaticPods: []string{apiServer}}}
	r := Run(context.Background(), env, &kur8iov1alpha1.NodeSource{Probe: kur8iov1alpha1.ProbeAPIServerReadyz,
		Timeout: metav1Duration(200 * time.Millisecond)})
	check(t, r, false, "deadline exceeded")
	if r["container"] != containerRunning {
		t.Fatalf("container %q, want running", r["container"])
	}
}

func writeLog(t *testing.T, root, path, data string) {
	t.Helper()
	p := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLastLogLine(t *testing.T) {
	const pre = "2026-12-29T02:58:34.938032211Z stderr F "
	const failed = `E1229 02:58:34.937811       1 run.go:72] "command failed" err="context deadline exceeded"`
	tests := []struct{ name, path, log, want string }{
		{"the last line", apiServerLog, pre + "one\n" + pre + "two\n", "two"},
		{"an error before the last line", apiServerLog, pre + failed + "\n" + pre + "I1229 02:58:35.1 1 x.go:1] bye\n", failed},
		{"a panic", apiServerLog, pre + "panic: boom\n" + pre + "\n" + pre + "goroutine 1 [running]:\n" + pre + "main.main()\n", "panic: boom"},
		{"only the end is read", apiServerLog, pre + "Error: old\n" + strings.Repeat(pre+strings.Repeat("x", 100)+"\n", 200) +
			pre + "new\n", "new"},
		{"one line longer than what is read", apiServerLog, pre + strings.Repeat("x", 2*maxLogTail), ""},
		{"empty", apiServerLog, "", ""},
		{"outside the log folder", "/var/log/pods/../secret", pre + "secret\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeLog(t, root, tt.path, tt.log)
			if got := lastLogLine(root, tt.path); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
	if got := lastLogLine(t.TempDir(), apiServerLog); got != "" {
		t.Fatalf("no file: %q", got)
	}
}
