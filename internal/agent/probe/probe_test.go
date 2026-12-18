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
*/package probe

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent/distro"
	"github.com/mnorrsken/kur8io/internal/agent/systemd"
	"github.com/mnorrsken/kur8io/internal/engine"
)

func src(p kur8iov1alpha1.NodeProbe) *kur8iov1alpha1.NodeSource {
	return &kur8iov1alpha1.NodeSource{Probe: p, Timeout: metav1Duration(2 * time.Second)}
}

func check(t *testing.T, r Result, ok bool, errPart string) {
	t.Helper()
	if r["ok"] != ok {
		t.Fatalf("ok = %v, want %v; result %v", r["ok"], ok, r)
	}
	if !strings.Contains(r["error"].(string), errPart) {
		t.Fatalf("error = %q, want it to contain %q", r["error"], errPart)
	}
	if _, has := r["latencyMs"].(int64); !has {
		t.Fatalf("no latencyMs in %v", r)
	}
}

func TestKubeletHealthz(t *testing.T) {
	body := "ok"
	code := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	env := &Env{KubeletHealthzURL: srv.URL}
	ctx := context.Background()

	check(t, Run(ctx, env, src(kur8iov1alpha1.ProbeKubeletHealthz)), true, "")
	body = "[-]syncloop failed"
	check(t, Run(ctx, env, src(kur8iov1alpha1.ProbeKubeletHealthz)), false, "healthz answered")
	code = http.StatusInternalServerError
	r := Run(ctx, env, src(kur8iov1alpha1.ProbeKubeletHealthz))
	check(t, r, false, "status 500")
	if r["statusCode"] != int64(500) {
		t.Fatalf("statusCode = %v", r["statusCode"])
	}
	srv.Close()
	check(t, Run(ctx, env, src(kur8iov1alpha1.ProbeKubeletHealthz)), false, "connection refused")
}

func TestHTTPAndTCP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	ctx := context.Background()
	s := src(kur8iov1alpha1.ProbeHTTP)
	s.URL = srv.URL
	check(t, Run(ctx, &Env{}, s), true, "")

	s = src(kur8iov1alpha1.ProbeTCP)
	s.Address = strings.TrimPrefix(srv.URL, "http://")
	check(t, Run(ctx, &Env{}, s), true, "")
	srv.Close()
	check(t, Run(ctx, &Env{}, s), false, "refused")
}

func TestDNS(t *testing.T) {
	ctx := context.Background()
	s := src(kur8iov1alpha1.ProbeDNS)
	s.DNSName = "localhost"
	r := Run(ctx, &Env{}, s)
	check(t, r, true, "")
	if len(r["addresses"].([]string)) == 0 {
		t.Fatal("localhost resolved to nothing")
	}

	// A server that does not answer.
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close() }()
	s.DNSName = "kubernetes.default.svc.cluster.local"
	s.DNSServer = pc.LocalAddr().String()
	s.Timeout = metav1Duration(300 * time.Millisecond)
	check(t, Run(ctx, &Env{}, s), false, "")
}

type fakeUnits struct {
	state systemd.State
	err   error
}

func (f fakeUnits) State(context.Context, string) (systemd.State, error) { return f.state, f.err }
func (f fakeUnits) Restart(context.Context, string) error                { return nil }

func TestSystemdUnit(t *testing.T) {
	ctx := context.Background()
	s := src(kur8iov1alpha1.ProbeSystemdUnit)
	s.Unit = "k3s.service"
	tests := []struct {
		units   systemd.Units
		ok      bool
		errPart string
	}{
		{fakeUnits{state: systemd.State{LoadState: "loaded", ActiveState: "active", SubState: "running"}}, true, ""},
		{fakeUnits{state: systemd.State{LoadState: "loaded", ActiveState: "failed", SubState: "failed"}}, false, "is failed"},
		{fakeUnits{state: systemd.State{LoadState: "not-found", ActiveState: "inactive"}}, false, "is not-found"},
		{fakeUnits{err: errors.New("no bus")}, false, "no bus"},
		{nil, false, "not available"},
	}
	for _, tt := range tests {
		r := Run(ctx, &Env{Units: tt.units}, s)
		check(t, r, tt.ok, tt.errPart)
	}
}

type fakeCRI struct {
	runtimeapi.UnimplementedRuntimeServiceServer
	ready bool
}

func (f *fakeCRI) Version(context.Context, *runtimeapi.VersionRequest) (*runtimeapi.VersionResponse, error) {
	return &runtimeapi.VersionResponse{RuntimeName: "containerd", RuntimeVersion: "v2.3.7-k3s1"}, nil
}

func (f *fakeCRI) Status(context.Context, *runtimeapi.StatusRequest) (*runtimeapi.StatusResponse, error) {
	return &runtimeapi.StatusResponse{Status: &runtimeapi.RuntimeStatus{Conditions: []*runtimeapi.RuntimeCondition{
		{Type: runtimeapi.RuntimeReady, Status: f.ready},
		{Type: runtimeapi.NetworkReady, Status: true},
	}}}, nil
}

func TestContainerRuntime(t *testing.T) {
	// A short path: unix socket paths are limited to about 100 bytes.
	root, err := os.MkdirTemp("", "cri")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(root) }()
	env := &Env{HostRoot: root, Distro: distro.Distribution{CRISockets: []string{"/missing.sock", "/c.sock"}}}
	ctx := context.Background()

	check(t, Run(ctx, env, src(kur8iov1alpha1.ProbeContainerRuntime)), false, "no CRI socket")

	lis, err := net.Listen("unix", filepath.Join(root, "c.sock"))
	if err != nil {
		t.Fatal(err)
	}
	cri := &fakeCRI{ready: true}
	srv := grpc.NewServer()
	runtimeapi.RegisterRuntimeServiceServer(srv, cri)
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()

	r := Run(ctx, env, src(kur8iov1alpha1.ProbeContainerRuntime))
	check(t, r, true, "")
	if r["socket"] != "/c.sock" || r["runtimeVersion"] != "v2.3.7-k3s1" || r["networkReady"] != true {
		t.Fatalf("result = %v", r)
	}
	cri.ready = false
	check(t, Run(ctx, env, src(kur8iov1alpha1.ProbeContainerRuntime)), false, "not ready")
}

func TestCNIConfig(t *testing.T) {
	root := t.TempDir()
	env := &Env{HostRoot: root, Distro: distro.Distribution{CNIConfDirs: []string{"/etc/cni/net.d", "/k3s/net.d"}}}
	ctx := context.Background()
	write := func(dir, name, data string) {
		t.Helper()
		p := filepath.Join(root, dir)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	check(t, Run(ctx, env, src(kur8iov1alpha1.ProbeCNIConfig)), false, "no CNI configuration")

	write("/k3s/net.d", "10-flannel.conflist", `{"name":"cbr0","plugins":[{"type":"flannel"},{"type":"portmap"}]}`)
	r := Run(ctx, env, src(kur8iov1alpha1.ProbeCNIConfig))
	check(t, r, true, "")
	if r["dir"] != "/k3s/net.d" || strings.Join(r["plugins"].([]string), ",") != "flannel,portmap" {
		t.Fatalf("result = %v", r)
	}

	write("/etc/cni/net.d", "05-cilium.conflist", `{"name":"cilium","plugins":[{"type":"cilium-cni"}]}`)
	write("/etc/cni/net.d", "README", "not a config")
	r = Run(ctx, env, src(kur8iov1alpha1.ProbeCNIConfig))
	check(t, r, true, "")
	if r["dir"] != "/etc/cni/net.d" || r["name"] != "cilium" {
		t.Fatalf("the first directory with a config should win: %v", r)
	}

	write("/etc/cni/net.d", "00-broken.conf", `{"name":`)
	check(t, Run(ctx, env, src(kur8iov1alpha1.ProbeCNIConfig)), false, "00-broken.conf")
}

// TestResultsWorkInCEL checks that every field type a probe returns can be
// read by a Check's expressions.
func TestResultsWorkInCEL(t *testing.T) {
	e, err := engine.New()
	if err != nil {
		t.Fatal(err)
	}
	r := Result{"ok": false, "error": "x", "latencyMs": int64(3), "statusCode": int64(500),
		"files": []string{"a.conf"}, "plugins": []string{}}
	vars := map[string]any{"result": map[string]any(r), "node": map[string]any{"metadata": map[string]any{"name": "n"}}}
	expr := "!result.ok && result.statusCode >= 500 && result.latencyMs < 10 && size(result.files) == 1 && " +
		"size(result.plugins) == 0 && node.metadata.name == 'n'"
	ok, err := e.EvalBool(context.Background(), engine.KindCheckNode, expr, vars)
	if err != nil || !ok {
		t.Fatalf("EvalBool = %v, %v", ok, err)
	}
}

func metav1Duration(d time.Duration) metav1.Duration { return metav1.Duration{Duration: d} }

func TestMemory(t *testing.T) {
	proc := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(proc, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(proc, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	src := &kur8iov1alpha1.NodeSource{Probe: kur8iov1alpha1.ProbeMemory}
	env := &Env{ProcRoot: proc}

	r := Run(context.Background(), env, src)
	if r["ok"] != false {
		t.Fatalf("without meminfo: %v", r)
	}

	write("meminfo", "MemTotal:        2000000 kB\nMemFree:          100000 kB\nMemAvailable:     50000 kB\n")
	r = Run(context.Background(), env, src)
	if r["ok"] != true || r["memTotalBytes"] != int64(2048000000) || r["memAvailableBytes"] != int64(51200000) ||
		r["availablePercent"] != 2.5 || r["pressureAvailable"] != false {
		t.Fatalf("meminfo only: %v", r)
	}

	write("pressure/memory", "some avg10=61.50 avg60=40.00 avg300=10.00 total=123\n"+
		"full avg10=35.25 avg60=30.00 avg300=5.00 total=99\n")
	r = Run(context.Background(), env, src)
	if r["pressureAvailable"] != true || r["pressureSomeAvg10"] != 61.5 || r["pressureFullAvg10"] != 35.25 ||
		r["pressureFullAvg60"] != 30.0 {
		t.Fatalf("with pressure: %v", r)
	}

	e, err := engine.New()
	if err != nil {
		t.Fatal(err)
	}
	ok, err := e.EvalBool(context.Background(), engine.KindCheckNode,
		"result.pressureFullAvg60 >= 25.0 || result.availablePercent < 3.0",
		map[string]any{"result": map[string]any(r)})
	if err != nil || !ok {
		t.Fatalf("CEL on the result = %v, %v", ok, err)
	}
}

// Known must list every probe of the API's enum, or the agent would skip it.
func TestKnown(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "api", "v1alpha1", "check_types.go"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(src), "+kubebuilder:validation:Enum=KubeletHealthz")
	if !ok {
		t.Fatal("no NodeProbe enum marker in check_types.go")
	}
	line, _, _ := strings.Cut("KubeletHealthz"+rest, "\n")
	for p := range strings.SplitSeq(line, ";") {
		if !Known(kur8iov1alpha1.NodeProbe(p)) {
			t.Errorf("Known(%q) = false", p)
		}
	}
	if Known("FromTheFuture") {
		t.Error("Known(FromTheFuture) = true")
	}
}
