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
	"crypto/tls"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mnorrsken/kur8io/internal/agent/systemd"
)

// loaded is the load state of a unit that exists.
const loaded = "loaded"

func TestKernelLimits(t *testing.T) {
	answer := `{"node":{"rlimit":{"maxpid":32768,"curproc":30000}}}`
	env := fakeKubelet(t, func() string { return answer })
	noInstances, noWatches := false, false
	env.Inotify = func() (bool, bool, error) { return noInstances, noWatches, nil }
	env.ProcRoot = t.TempDir()
	put := func(name, value string) {
		t.Helper()
		writeTestFile(t, filepath.Join(env.ProcRoot, "sys", name), []byte(value+"\n"))
	}
	put("fs/file-nr", "4768\t0\t9223372036854775807")
	put("kernel/threads-max", "60000")
	put("fs/inotify/max_user_instances", "128")
	put("fs/inotify/max_user_watches", "8192")
	run := func() map[string]string {
		t.Helper()
		r := Result{"ok": true}
		kernelLimits(context.Background(), env, r)
		if r["ok"] != true {
			t.Fatalf("result %v", r)
		}
		out := map[string]string{}
		for _, l := range r["limits"].([]any) {
			m := l.(map[string]any)
			out[m["name"].(string)] = fmt.Sprintf("%.0f%% %s=%d", m["usedPercent"], m["sysctl"], m["proposed"])
		}
		return out
	}
	want := map[string]string{
		"files":             "0% fs.file-max=9223372036854775807",
		"processes":         "92% kernel.pid_max=65536",
		"inotify-instances": "0% fs.inotify.max_user_instances=256",
		"inotify-watches":   "0% fs.inotify.max_user_watches=16384",
	}
	if got := run(); !maps.Equal(got, want) {
		t.Fatalf("got %v", got)
	}
	put("net/netfilter/nf_conntrack_count", "900")
	put("net/netfilter/nf_conntrack_max", "1000")
	put("kernel/threads-max", "32768")
	noInstances, noWatches = true, true
	want["conntrack"] = "90% net.netfilter.nf_conntrack_max=2000"
	want["processes"] = "92% kernel.threads-max=65536"
	want["inotify-instances"] = "100% fs.inotify.max_user_instances=256"
	want["inotify-watches"] = "100% fs.inotify.max_user_watches=16384"
	if got := run(); !maps.Equal(got, want) {
		t.Fatalf("got %v", got)
	}

	// A kubelet that does not answer makes the run an error, not a node
	// that has enough of everything.
	answer = "{"
	r := Result{"ok": true}
	kernelLimits(context.Background(), env, r)
	if _, has := r["limits"]; r["ok"] != false || has {
		t.Fatalf("result %v", r)
	}
}

func TestMajorityOffset(t *testing.T) {
	for _, c := range []struct {
		offsets []time.Duration
		want    time.Duration
	}{
		{nil, 0},
		{[]time.Duration{30}, 30},
		{[]time.Duration{-30}, -30},
		{[]time.Duration{0, 30}, 0},         // another node is wrong
		{[]time.Duration{30, 30}, 30},       // this one is
		{[]time.Duration{-30, -31}, -30},    // behind
		{[]time.Duration{0, 0, -30}, 0},     // a worker of three servers
		{[]time.Duration{30, 31, 30}, 30},   // is wrong itself
		{[]time.Duration{0, 1, 30, -30}, 0}, // two are wrong, each its way
	} {
		if got := majorityOffset(c.offsets); got != c.want {
			t.Errorf("%v: %v, want %v", c.offsets, got, c.want)
		}
	}
}

func TestTimeSync(t *testing.T) {
	cert, certPEM := apiServerCert(t)
	ahead := time.Duration(0)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the agent sent its token")
		}
		w.Header().Set("Date", time.Now().Add(ahead).UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()
	ep := strings.TrimPrefix(srv.URL, "https://")
	env := &Env{ServiceAccountDir: t.TempDir(), DirectEndpoints: func() []string { return []string{ep} },
		Units: fakeUnits{state: systemd.State{LoadState: loaded, ActiveState: "active"}}}
	writeTestFile(t, filepath.Join(env.ServiceAccountDir, "ca.crt"), certPEM)
	ctx := context.Background()

	// The server is on this node, so it says nothing about the clock.
	r := Result{"ok": true}
	timeSync(ctx, env, r)
	if r["ok"] != true || r["servers"] != int64(0) || r["offsetSeconds"] != 0.0 || r["unitState"] != env.Units.(fakeUnits).state.ActiveState {
		t.Fatalf("own server: %v", r)
	}
	ahead = -time.Minute
	got := clockOffsets(ctx, env, []string{ep, "127.0.0.1:1"})
	if len(got) != 1 || got[0] < 58*time.Second || got[0] > 62*time.Second {
		t.Fatalf("offsets %v", got)
	}
	// Another CA's server is not asked.
	_, otherPEM := apiServerCert(t)
	writeTestFile(t, filepath.Join(env.ServiceAccountDir, "ca.crt"), otherPEM)
	if got = clockOffsets(ctx, env, []string{ep}); len(got) != 0 {
		t.Fatalf("trusted a server of another CA: %v", got)
	}
	env.Units = nil
	r = Result{"ok": true}
	timeSync(ctx, env, r)
	if _, has := r["unit"]; r["ok"] != false || has {
		t.Fatalf("no systemd: %v", r)
	}
}
