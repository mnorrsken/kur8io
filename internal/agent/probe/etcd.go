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
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// maxEtcdMetrics bounds the /metrics answer of one member (about 100 kB).
const maxEtcdMetrics = 4 << 20

// etcd reads the node's own etcd member on its plain-HTTP metrics listener,
// which needs no certificate. It adds:
//
//	member            bool    the host's files show a member on this node
//	                          (kubeadm); false when they cannot tell (k3s)
//	healthy           bool    /health says true
//	reason            string  /health's reason, e.g. "RAFT NO LEADER"
//	nospace           bool    the NOSPACE alarm is raised
//	hasLeader         bool    the member knows a leader
//	isLeader          bool    the member is the leader
//	dbSizeBytes       int     size of the database file
//	dbSizeInUseBytes  int     the part of it in use
//	quotaBytes        int     the space quota
//	quotaPercent      int     dbSizeBytes as a percentage of quotaBytes
//	freePercent       int     the part of the file not in use, which a
//	                          defragmentation gives back
//	sampled           bool    false on the first run and after the member
//	                          restarted: the disk numbers below are 0 then
//	walFsyncs         int     WAL fsyncs since the last run
//	walFsyncP99Ms     double  99th percentile of their duration, as the
//	                          upper bound of etcd's histogram bucket
//	backendCommitP99Ms double the same for backend commits
//
// ok means healthy. The metrics are 0 when /metrics cannot be read.
func etcd(ctx context.Context, env *Env, r Result) {
	etcdAt(ctx, env, time.Now(), r)
}

func etcdAt(ctx context.Context, env *Env, now time.Time, r Result) {
	e := env.Distro.Etcd
	r["member"], r["healthy"], r["reason"], r["nospace"] = false, false, "", false
	r["hasLeader"], r["isLeader"] = false, false
	for _, k := range []string{"dbSizeBytes", "dbSizeInUseBytes", "quotaBytes", "quotaPercent", "freePercent", "walFsyncs"} {
		r[k] = int64(0)
	}
	r["sampled"], r["walFsyncP99Ms"], r["backendCommitP99Ms"] = false, 0.0, 0.0
	base := env.EtcdMetricsURL
	if base == "" {
		base = e.MetricsURL
	}
	if base == "" {
		r.fail(fmt.Errorf("the %s distribution has no etcd member", env.Distro.Name))
		return
	}
	if e.MemberFile != "" {
		_, err := os.Stat(filepath.Join(env.HostRoot, e.MemberFile))
		r["member"] = err == nil
	}

	client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	healthErr := etcdHealth(ctx, client, base, r)
	m, buckets, metricsErr := etcdMetrics(ctx, client, base)
	if metricsErr == nil {
		if prev, _, ok := env.Samples.swap(ctx, "etcd-disk", now, buckets); ok {
			r["sampled"] = true
			n, p99 := histogramP99(buckets, prev, walFsyncBucket)
			r["walFsyncs"], r["walFsyncP99Ms"] = n, p99
			_, r["backendCommitP99Ms"] = histogramP99(buckets, prev, backendCommitBucket)
		}
		size, inUse, quota := m["etcd_mvcc_db_total_size_in_bytes"], m["etcd_mvcc_db_total_size_in_use_in_bytes"],
			m["etcd_server_quota_backend_bytes"]
		r["dbSizeBytes"], r["dbSizeInUseBytes"], r["quotaBytes"] = size, inUse, quota
		r["hasLeader"], r["isLeader"] = m["etcd_server_has_leader"] == 1, m["etcd_server_is_leader"] == 1
		if quota > 0 {
			r["quotaPercent"] = size * 100 / quota
		}
		if size > 0 && inUse <= size {
			r["freePercent"] = (size - inUse) * 100 / size
		}
	}
	switch {
	case healthErr != nil:
		r.fail(healthErr)
	case r["healthy"] != true:
		r.fail(fmt.Errorf("etcd member is not healthy: %s", r["reason"]))
	case metricsErr != nil:
		r.fail(metricsErr)
	}
}

// etcdHealth reads /health. etcd answers 503 with the same JSON when the
// member is not healthy.
func etcdHealth(ctx context.Context, client *http.Client, base string, r Result) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/health", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	var h struct {
		Health string `json:"health"`
		Reason string `json:"reason"`
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if err := json.Unmarshal(body, &h); err != nil {
		return fmt.Errorf("/health: status %d, %q", resp.StatusCode, cutBody(body))
	}
	r["healthy"] = h.Health == "true"
	r["reason"] = h.Reason
	r["nospace"] = strings.Contains(h.Reason, "NOSPACE")
	return nil
}

// The histograms of disk latency, by bucket.
const (
	walFsyncBucket      = "etcd_disk_wal_fsync_duration_seconds_bucket"
	backendCommitBucket = "etcd_disk_backend_commit_duration_seconds_bucket"
)

// etcdMetrics reads the unlabelled gauges of /metrics, and the buckets of
// the disk latency histograms keyed by "<metric> <le>".
func etcdMetrics(ctx context.Context, client *http.Client, base string) (map[string]int64, map[string]float64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/metrics", nil)
	if err != nil {
		return nil, nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("/metrics: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("/metrics: status %d", resp.StatusCode)
	}
	m := map[string]int64{}
	buckets := map[string]float64{}
	sc := bufio.NewScanner(io.LimitReader(resp.Body, maxEtcdMetrics))
	for sc.Scan() {
		for _, h := range []string{walFsyncBucket, backendCommitBucket} {
			if labels, v, ok := series(sc.Text(), h); ok {
				buckets[h+" "+labels["le"]] = v
			}
		}
		name, value, ok := strings.Cut(sc.Text(), " ")
		if !ok || strings.HasPrefix(name, "#") || strings.Contains(name, "{") {
			continue
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			continue
		}
		m[name] = int64(f)
	}
	if err := sc.Err(); err != nil {
		return nil, nil, fmt.Errorf("/metrics: %w", err)
	}
	if _, ok := m["etcd_mvcc_db_total_size_in_bytes"]; !ok {
		return nil, nil, errors.New("/metrics has no etcd_mvcc_db_total_size_in_bytes")
	}
	return m, buckets, nil
}

// histogramP99 returns how many observations the histogram h gained since
// prev, and the upper bound in milliseconds of the bucket that holds their
// 99th percentile: the largest finite bound when it is above all of them,
// 0 without observations.
func histogramP99(now, prev map[string]float64, h string) (int64, float64) {
	type bucket struct{ le, delta float64 }
	var bs []bucket
	for k, v := range now {
		name, le, _ := strings.Cut(k, " ")
		if name != h {
			continue
		}
		bound, err := strconv.ParseFloat(le, 64) // "+Inf" parses as +Inf
		if err != nil {
			continue
		}
		bs = append(bs, bucket{bound, v - prev[k]})
	}
	slices.SortFunc(bs, func(a, b bucket) int { return cmp.Compare(a.le, b.le) })
	if len(bs) == 0 || bs[len(bs)-1].delta <= 0 {
		return 0, 0
	}
	total := bs[len(bs)-1].delta
	largest := 0.0
	for _, b := range bs {
		if !math.IsInf(b.le, 1) {
			largest = b.le
		}
		if b.delta >= 0.99*total {
			if math.IsInf(b.le, 1) {
				return int64(total), largest * 1000
			}
			return int64(total), b.le * 1000
		}
	}
	return int64(total), largest * 1000
}

func cutBody(b []byte) string {
	if len(b) > maxBody {
		b = b[:maxBody]
	}
	return string(b)
}
