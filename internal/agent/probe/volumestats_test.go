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
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mnorrsken/kur8io/internal/agent/distro"
)

const bearer = "Bearer agent-token"

const statsSummary = `{"node":{"nodeName":"w1"},"pods":[
 {"podRef":{"name":"db-0","namespace":"app"},"volume":[
  {"name":"data","pvcRef":{"name":"data-db-0","namespace":"app"},
   "capacityBytes":1000,"usedBytes":%d,"availableBytes":%d,"inodes":100,"inodesUsed":95},
  {"name":"tmp","capacityBytes":1000,"usedBytes":10,"availableBytes":990}]},
 {"podRef":{"name":"backup","namespace":"app"},"volume":[
  {"name":"src","pvcRef":{"name":"data-db-0","namespace":"app"},
   "capacityBytes":1000,"usedBytes":%d,"availableBytes":%d}]}]}`

const kubeletCertFile = "/var/lib/kubelet/pki/kubelet.crt"

// fakeKubelet serves /stats/summary for the agent's token and returns the
// environment of an agent on its node.
func fakeKubelet(t *testing.T, summary func() string) *Env {
	t.Helper()
	cert, certPEM := apiServerCert(t)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != bearer:
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
		case r.URL.Path != "/stats/summary":
			http.NotFound(w, r)
		default:
			_, _ = fmt.Fprint(w, summary())
		}
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	host, sa := t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(sa, "token"), []byte("agent-token\n"))
	other, _ := apiServerCert(t)
	// The kubelet's file holds its certificate after another (its CA).
	writeTestFile(t, filepath.Join(host, kubeletCertFile),
		append(pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: other.Certificate[0]}), certPEM...))
	return &Env{HostRoot: host, KubeletURL: srv.URL, ServiceAccountDir: sa, Samples: NewSamples(),
		Distro: distro.Distribution{KubeletServingCerts: []string{"/var/lib/kubelet/pki/missing.pem", kubeletCertFile}}}
}

func TestVolumeStats(t *testing.T) {
	used := int64(400)
	env := fakeKubelet(t, func() string { return fmt.Sprintf(statsSummary, used, 900-used, used, 900-used) })
	ctx := WithCheck(context.Background(), "volumes")
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	run := func(at time.Time) map[string]any {
		t.Helper()
		r := Result{"ok": true}
		volumeStats(ctx, env, at, r)
		if r["ok"] != true || r["volumes"] != int64(1) {
			t.Fatalf("result %v", r)
		}
		return r["targets"].([]any)[0].(map[string]any)
	}
	c := run(t0)
	if c["kind"] != "PersistentVolumeClaim" || c["namespace"] != "app" || c["name"] != "data-db-0" ||
		fmt.Sprint(c["pods"]) != "[db-0 backup]" || c["usedBytes"] != int64(400) ||
		c["usedPercent"] != 400.0/900*100 || c["inodesUsedPercent"] != 95.0 || c["fullInSeconds"] != int64(-1) {
		t.Fatalf("claim %v", c)
	}
	// 100 bytes in 10 minutes, 400 left: full in 40 minutes.
	used = 500
	if c = run(t0.Add(10 * time.Minute)); c["fullInSeconds"] != int64(2400) {
		t.Fatalf("growing: %v", c["fullInSeconds"])
	}
	// Files deleted: the trend begins again.
	used = 300
	if c = run(t0.Add(15 * time.Minute)); c["fullInSeconds"] != int64(-1) {
		t.Fatalf("after a delete: %v", c["fullInSeconds"])
	}

	// A kubelet whose certificate is not on the node is not trusted.
	other, _ := apiServerCert(t)
	writeTestFile(t, filepath.Join(env.HostRoot, kubeletCertFile), pem.EncodeToMemory(&pem.Block{Type: pemCertificate,
		Bytes: other.Certificate[0]}))
	r := Result{"ok": true}
	volumeStats(ctx, env, t0, r)
	if _, named := r["targets"]; r["ok"] != false || named {
		t.Fatalf("unknown certificate: %v", r)
	}
}

func TestSamplesRate(t *testing.T) {
	s := NewSamples()
	ctx := context.Background()
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		min  int
		v    float64
		want float64
		ok   bool
	}{
		{0, 0, 0, false},
		{5, 300, 0, false},       // under 10 minutes
		{10, 600, 1, true},       // since minute 0
		{30, 1800, 1, true},      // the newer baseline moves up to minute 30
		{45, 1800, 0.6667, true}, // still since minute 0
		{70, 1800, 0, true},      // since minute 30
	} {
		got, ok := s.rate(ctx, "k", t0.Add(time.Duration(c.min)*time.Minute), c.v)
		if ok != c.ok || (ok && fmt.Sprintf("%.2f", got) != fmt.Sprintf("%.2f", c.want)) {
			t.Errorf("minute %d: %v %v, want %v %v", c.min, got, ok, c.want, c.ok)
		}
	}
	s.forgetTrends(t0.Add(3 * time.Hour))
	if len(s.trends) != 0 {
		t.Errorf("trends kept: %v", s.trends)
	}
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
