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

package cilium

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

// serve answers path on a Unix socket with body, as the Cilium agent would.
// The fixtures are answers of Cilium 1.20.6 on kind.
func serve(t *testing.T, path string, body []byte) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cil")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sock
}

func fixture(t *testing.T, name string, edit func(map[string]any)) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(m)
	}
	out, _ := json.Marshal(m)
	return out
}

func TestAgentHealth(t *testing.T) {
	ctx := context.Background()
	p := &Plugin{APISocket: serve(t, "/v1/healthz", fixture(t, "healthz.json", nil))}
	res, err := p.agentHealth(ctx, sdk.ProbeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Values["ipamUsed"] != 2 || res.Values["ipamCapacity"] != 254 || res.Values["healthState"] != stateOK {
		t.Fatalf("healthy: %+v", res)
	}
	// An empty list is a list, not null: rules join it.
	if names, ok := res.Values["failingControllerNames"].([]string); !ok || names == nil {
		t.Fatalf("failingControllerNames = %#v", res.Values["failingControllerNames"])
	}

	p.APISocket = serve(t, "/v1/healthz", fixture(t, "healthz.json", func(m map[string]any) {
		m["kubernetes"] = map[string]any{"state": "Failure", "msg": "timeout"}
		m["controllers"].([]any)[0].(map[string]any)["status"].(map[string]any)["consecutive-failure-count"] = 3
	}))
	res, _ = p.agentHealth(ctx, sdk.ProbeRequest{})
	if res.OK || !strings.Contains(res.Error, "Kubernetes connection Failure") || res.Values["failingControllers"] != 1 {
		t.Fatalf("failing: %+v", res)
	}

	// A hung agent: the socket accepts, nothing answers.
	dir, err := os.MkdirTemp("", "cil")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	l, err := net.Listen("unix", filepath.Join(dir, "hung.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	p.APISocket = filepath.Join(dir, "hung.sock")
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	res, _ = p.agentHealth(tctx, sdk.ProbeRequest{})
	if res.OK || tctx.Err() != nil || !strings.Contains(res.Error, "does not answer") {
		t.Fatalf("hung: %+v, caller's context: %v", res, tctx.Err())
	}

	p.APISocket = filepath.Join(t.TempDir(), "none.sock")
	res, _ = p.agentHealth(ctx, sdk.ProbeRequest{})
	if res.OK || res.Values["reachable"] != false || !strings.Contains(res.Error, "does not answer") {
		t.Fatalf("down: %+v", res)
	}
}

func TestNodeConnectivity(t *testing.T) {
	ctx := context.Background()
	now := func() time.Time { return time.Date(2026, 12, 18, 9, 12, 11, 0, time.UTC) }
	p := &Plugin{HealthSocket: serve(t, "/v1beta/status", fixture(t, "health.json", nil)), Now: now}
	res, err := p.nodeConnectivity(ctx, sdk.ProbeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	// The local node is left out.
	if !res.OK || res.Values["nodes"] != 1 || res.Values["ageSeconds"] != 60 {
		t.Fatalf("healthy: %+v", res)
	}

	p.HealthSocket = serve(t, "/v1beta/status", fixture(t, "health.json", func(m map[string]any) {
		n := m["nodes"].([]any)[0].(map[string]any)
		ep := n["health-endpoint"].(map[string]any)["primary-address"].(map[string]any)
		ep["http"].(map[string]any)["status"] = "Get \"http://10.244.0.138:4240/hello\": context deadline exceeded"
	}))
	res, _ = p.nodeConnectivity(ctx, sdk.ProbeRequest{})
	if res.OK || res.Values["unreachableEndpoints"] != 1 || res.Values["unreachableNodes"] != 0 ||
		!strings.Contains(res.Error, "pods on kur8io-cilium-dev-control-plane") {
		t.Fatalf("endpoint unreachable: %+v", res)
	}
}
