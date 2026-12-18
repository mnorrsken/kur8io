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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAPIServerFlowControl(t *testing.T) {
	cert, caPEM := apiServerCert(t)
	var global, workload float64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer agent-token" || r.URL.Path != "/metrics" {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		_, _ = fmt.Fprintf(w, `# HELP apiserver_flowcontrol_rejected_requests_total [BETA] Number of requests rejected
# TYPE apiserver_flowcontrol_rejected_requests_total counter
apiserver_flowcontrol_rejected_requests_total{flow_schema="global-default",priority_level="global-default",reason="queue-full"} %g
apiserver_flowcontrol_rejected_requests_total{flow_schema="global-default",priority_level="global-default",reason="time-out"} 1
apiserver_flowcontrol_rejected_requests_total{flow_schema="service-accounts",priority_level="workload-low",reason="concurrency-limit"} %g
apiserver_flowcontrol_rejected_requests_total_other 99
apiserver_request_total{code="429"} 1000
`, global, workload)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()
	sa := t.TempDir()
	for name, data := range map[string][]byte{"ca.crt": caPEM, "token": []byte("agent-token\n")} {
		if err := os.WriteFile(filepath.Join(sa, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := &Env{APIServerURL: srv.URL, ServiceAccountDir: sa, Samples: NewSamples()}
	t0 := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	probe := func(at time.Time) Result {
		r := emptyResult()
		apiServerFlowControl(context.Background(), env, at, r)
		if r["ok"] != true || r["statusCode"] != int64(200) {
			t.Fatalf("not ok: %v", r)
		}
		return r
	}

	global, workload = 10, 4
	if r := probe(t0); r["sampled"] != false || r["rejectedPerMinute"] != 0.0 {
		t.Fatalf("first run: %v", r)
	}
	// Two minutes later: 60 more in global-default, 2 more in workload-low.
	global, workload = 70, 6
	r := probe(t0.Add(2 * time.Minute))
	if r["sampled"] != true || r["intervalSeconds"] != 120.0 || r["rejectedPerMinute"] != 31.0 ||
		r["busiestLevel"] != "global-default" {
		t.Fatalf("second run: %v", r)
	}
	if by := r["rejectedByLevel"].(map[string]any); by["global-default"] != 30.0 || by["workload-low"] != 1.0 {
		t.Fatalf("by level: %v", by)
	}
	// Nothing new: no level listed.
	r = probe(t0.Add(3 * time.Minute))
	if r["rejectedPerMinute"] != 0.0 || r["busiestLevel"] != "" || len(r["rejectedByLevel"].(map[string]any)) != 0 {
		t.Fatalf("quiet run: %v", r)
	}
	// The API server restarted: its counters began again.
	global, workload = 5, 0
	if r = probe(t0.Add(4 * time.Minute)); r["sampled"] != false {
		t.Fatalf("after a restart: %v", r)
	}

	// Without get on /metrics.
	env.ServiceAccountDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(env.ServiceAccountDir, "ca.crt"), caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	r = emptyResult()
	apiServerFlowControl(context.Background(), env, t0.Add(5*time.Minute), r)
	if r["ok"] != false || r["statusCode"] != int64(403) {
		t.Fatalf("forbidden: %v", r)
	}
}

func TestEtcdDiskLatency(t *testing.T) {
	// Buckets in ms: 1, 2, 4, 8, +Inf.
	var counts [2][5]float64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"health":"true","reason":""}`))
			return
		}
		_, _ = fmt.Fprintf(w, etcdMetricsText[:len(etcdMetricsText)-len("etcd_disk_wal_fsync_duration_seconds_bucket{le=\"0.001\"} 12\n")], 1)
		for i, h := range []string{walFsyncBucket, backendCommitBucket} {
			for j, le := range []string{"0.001", "0.002", "0.004", "0.008", "+Inf"} {
				_, _ = fmt.Fprintf(w, "%s{le=%q} %g\n", h, le, counts[i][j])
			}
		}
	}))
	defer srv.Close()
	env := &Env{EtcdMetricsURL: srv.URL, Samples: NewSamples()}
	t0 := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	run := func(at time.Time) Result {
		r := emptyResult()
		etcdAt(context.Background(), env, at, r)
		if r["ok"] != true {
			t.Fatalf("not ok: %v", r)
		}
		return r
	}

	counts = [2][5]float64{{100, 100, 100, 100, 100}, {50, 50, 50, 50, 50}}
	if r := run(t0); r["sampled"] != false || r["walFsyncP99Ms"] != 0.0 {
		t.Fatalf("first run: %v", r)
	}
	// 1000 fsyncs: 980 under 1 ms, 15 under 4 ms, 5 slower than 8 ms. The
	// 99th is in the 4 ms bucket. 100 commits, 2 over 8 ms: the 99th is
	// past the largest bound.
	counts = [2][5]float64{{1080, 1080, 1095, 1095, 1100}, {148, 148, 148, 148, 150}}
	r := run(t0.Add(time.Minute))
	if r["sampled"] != true || r["walFsyncs"] != int64(1000) || r["walFsyncP99Ms"] != 4.0 || r["backendCommitP99Ms"] != 8.0 {
		t.Fatalf("second run: %v", r)
	}
	// No fsyncs since: 0.
	if r = run(t0.Add(2 * time.Minute)); r["walFsyncs"] != int64(0) || r["walFsyncP99Ms"] != 0.0 {
		t.Fatalf("idle: %v", r)
	}
}

func TestSamplesPerCheck(t *testing.T) {
	s := NewSamples()
	t0 := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	fast, slow := WithCheck(context.Background(), "fast"), WithCheck(context.Background(), "slow")
	s.swap(slow, "k", t0, map[string]float64{"a": 1})
	s.swap(fast, "k", t0.Add(45*time.Second), map[string]float64{"a": 5})
	// The slow check's window is its own minute, not the 15 s since the
	// fast check ran.
	prev, elapsed, ok := s.swap(slow, "k", t0.Add(time.Minute), map[string]float64{"a": 7})
	if !ok || elapsed != time.Minute || prev["a"] != 1 {
		t.Fatalf("slow: %v %v %v", prev, elapsed, ok)
	}
}
