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
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// maxAPIServerMetrics bounds the API server's /metrics answer, which runs to
// several MB on a busy server.
const maxAPIServerMetrics = 64 << 20

// rejectedMetric counts the requests API Priority and Fairness turned away
// with 429, labelled by priority level and reason.
const rejectedMetric = "apiserver_flowcontrol_rejected_requests_total"

// apiServerFlowControl reads the node's own API server's /metrics and turns
// the requests API Priority and Fairness rejected (429) into a rate since
// the probe's last run. The agent needs get on the /metrics URL. It adds:
//
//	url                    string
//	statusCode             int, 0 without an answer
//	sampled                bool, false on the first run and after the API
//	                       server restarted: the rates are 0 then
//	intervalSeconds        double, time since the last run
//	rejectedPerMinute      double, all priority levels
//	rejectedByLevel        map of string to double, per minute, by
//	                       priority level
//	busiestLevel           string, the level with the most rejections,
//	                       empty when none
//
// ok means 200.
func apiServerFlowControl(ctx context.Context, env *Env, now time.Time, r Result) {
	r["statusCode"], r["sampled"], r["intervalSeconds"] = int64(0), false, 0.0
	r["rejectedPerMinute"], r["rejectedByLevel"], r["busiestLevel"] = 0.0, map[string]any{}, ""
	resp, err := apiServerGet(ctx, env, "/metrics", r)
	if err != nil {
		r.fail(err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	r["statusCode"] = int64(resp.StatusCode)
	if resp.StatusCode != http.StatusOK {
		r.fail(fmt.Errorf("status %d", resp.StatusCode))
		return
	}
	byLevel, err := rejectedByLevel(io.LimitReader(resp.Body, maxAPIServerMetrics))
	if err != nil {
		r.fail(err)
		return
	}
	prev, elapsed, ok := env.Samples.swap(ctx, rejectedMetric, now, byLevel)
	if !ok {
		return
	}
	minutes := elapsed.Minutes()
	r["sampled"], r["intervalSeconds"] = true, elapsed.Seconds()
	rates := map[string]any{}
	total, busiest, most := 0.0, "", 0.0
	for level, v := range byLevel {
		rate := (v - prev[level]) / minutes
		if rate <= 0 {
			continue
		}
		rates[level] = rate
		total += rate
		if rate > most || (rate == most && level < busiest) {
			busiest, most = level, rate
		}
	}
	r["rejectedPerMinute"], r["rejectedByLevel"], r["busiestLevel"] = total, rates, busiest
}

// rejectedByLevel sums the rejected-requests counter by priority level.
func rejectedByLevel(body io.Reader) (map[string]float64, error) {
	out := map[string]float64{}
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		labels, value, ok := series(sc.Text(), rejectedMetric)
		if !ok {
			continue
		}
		out[labels["priority_level"]] += value
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("/metrics: %w", err)
	}
	return out, nil
}

// series parses one line of the text exposition format for the metric name:
// its labels and its value. Label values with an escaped quote are not
// needed here and are cut at it.
func series(line, name string) (map[string]string, float64, bool) {
	rest, ok := strings.CutPrefix(line, name)
	if !ok || (rest != "" && rest[0] != '{' && rest[0] != ' ') {
		return nil, 0, false
	}
	labels := map[string]string{}
	if strings.HasPrefix(rest, "{") {
		end := strings.Index(rest, "}")
		if end < 0 {
			return nil, 0, false
		}
		for kv := range strings.SplitSeq(rest[1:end], ",") {
			k, v, ok := strings.Cut(kv, "=")
			if ok {
				labels[strings.TrimSpace(k)] = strings.Trim(v, `"`)
			}
		}
		rest = rest[end+1:]
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return nil, 0, false
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return nil, 0, false
	}
	return labels, v, true
}
