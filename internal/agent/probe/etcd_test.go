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
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent/distro"
)

// etcdMetricsText is a cut of a member's /metrics: 200 MiB of a 1 GiB
// quota, 50 MiB of it in use.
const etcdMetricsText = `# HELP etcd_server_has_leader Whether or not a leader exists.
# TYPE etcd_server_has_leader gauge
etcd_server_has_leader %d
etcd_server_is_leader 0
etcd_mvcc_db_total_size_in_bytes 2.097152e+08
etcd_mvcc_db_total_size_in_use_in_bytes 5.24288e+07
etcd_server_quota_backend_bytes 1.073741824e+09
etcd_disk_wal_fsync_duration_seconds_bucket{le="0.001"} 12
`

func TestEtcd(t *testing.T) {
	root := t.TempDir()
	memberFile := "/etc/kubernetes/pki/etcd/server.crt"
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(memberFile)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, memberFile), []byte("cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	member := func(status int, health, reason string, leader int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			switch req.URL.Path {
			case "/health":
				w.WriteHeader(status)
				_, _ = fmt.Fprintf(w, `{"health":%q,"reason":%q}`, health, reason)
			case "/metrics":
				_, _ = fmt.Fprintf(w, etcdMetricsText, leader)
			default:
				http.NotFound(w, req)
			}
		}))
	}
	healthy := member(http.StatusOK, "true", "", 1)
	defer healthy.Close()
	nospace := member(http.StatusServiceUnavailable, "false", "ALARM NOSPACE", 1)
	defer nospace.Close()
	noLeader := member(http.StatusServiceUnavailable, "false", "RAFT NO LEADER", 0)
	defer noLeader.Close()
	down := member(http.StatusOK, "", "", 0)
	down.Close()

	tests := []struct {
		name      string
		url       string
		memberDir string
		ok        bool
		errSub    string
		member    bool
		hasLeader bool
		nospace   bool
	}{
		{name: "healthy member", url: healthy.URL, memberDir: memberFile, ok: true, member: true, hasLeader: true},
		{name: "NOSPACE", url: nospace.URL, memberDir: memberFile, errSub: "ALARM NOSPACE", member: true,
			hasLeader: true, nospace: true},
		{name: "no leader", url: noLeader.URL, memberDir: memberFile, errSub: "RAFT NO LEADER", member: true},
		{name: "not listening", url: down.URL, memberDir: memberFile, errSub: "connect", member: true},
		{name: "no member file (k3s)", url: healthy.URL, ok: true, hasLeader: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := &Env{HostRoot: root, EtcdMetricsURL: tt.url,
				Distro: distro.Distribution{Name: "test", Etcd: distro.Etcd{MemberFile: tt.memberDir}}}
			r := Run(context.Background(), env, &kur8iov1alpha1.NodeSource{Probe: kur8iov1alpha1.ProbeEtcd})
			if r["ok"] != tt.ok || r["member"] != tt.member || r["hasLeader"] != tt.hasLeader ||
				r["nospace"] != tt.nospace {
				t.Fatalf("result %v", r)
			}
			if !strings.Contains(r["error"].(string), tt.errSub) {
				t.Fatalf("error %q, want it to contain %q", r["error"], tt.errSub)
			}
			if tt.errSub == "connect" {
				if r["dbSizeBytes"] != int64(0) {
					t.Fatalf("metrics without a member: %v", r)
				}
				return
			}
			if r["dbSizeBytes"] != int64(200<<20) || r["dbSizeInUseBytes"] != int64(50<<20) ||
				r["quotaBytes"] != int64(1<<30) || r["quotaPercent"] != int64(19) || r["freePercent"] != int64(75) {
				t.Fatalf("metrics %v", r)
			}
		})
	}
}

func TestEtcdNoMember(t *testing.T) {
	env := &Env{Distro: distro.Distribution{Name: "none"}}
	r := Run(context.Background(), env, &kur8iov1alpha1.NodeSource{Probe: kur8iov1alpha1.ProbeEtcd})
	if r["ok"] != false || !strings.Contains(r["error"].(string), "no etcd member") {
		t.Fatalf("result %v", r)
	}
}
