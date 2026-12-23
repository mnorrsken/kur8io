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
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
)

// The API server's own estimate of what it stores, by group and resource.
const (
	resourceSizeMetric    = "apiserver_resource_size_estimate_bytes"
	resourceObjectsMetric = "apiserver_resource_objects"
)

// maxResources is how many resources apiServerStorage names.
const maxResources = 5

// apiServerStorage reads from the node's own API server's /metrics how large
// the stored objects of each resource are. The API server keeps most of them
// in memory. The agent needs get on the /metrics URL. It adds:
//
//	url         string
//	statusCode  int, 0 without an answer
//	known       bool, false when this version of Kubernetes does not say
//	totalBytes  int, all resources
//	largest     list of up to 5 maps, the largest first: resource (such as
//	            configmaps or sbomreports.aquasecurity.github.io), bytes and
//	            objects (-1 when unknown)
//	memTotalBytes int, the node's memory, 0 when it cannot be read
//
// ok means 200.
func apiServerStorage(ctx context.Context, env *Env, r Result) {
	r["statusCode"], r["known"], r["totalBytes"], r["largest"] = int64(0), false, int64(0), []any{}
	r["memTotalBytes"] = int64(0)
	if data, err := os.ReadFile(filepath.Join(cmp.Or(env.ProcRoot, "/proc"), "meminfo")); err == nil {
		if total, _, err := parseMeminfo(data); err == nil {
			r["memTotalBytes"] = total
		}
	}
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
	bytes, objects, err := storedResources(io.LimitReader(resp.Body, maxAPIServerMetrics))
	if err != nil {
		r.fail(err)
		return
	}
	names, total := make([]string, 0, len(bytes)), 0.0
	for name, b := range bytes {
		names = append(names, name)
		total += b
	}
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(bytes[b], bytes[a]), cmp.Compare(a, b))
	})
	largest := []any{}
	for _, name := range names[:min(len(names), maxResources)] {
		n, ok := objects[name]
		if !ok {
			n = -1
		}
		largest = append(largest, map[string]any{"resource": name, "bytes": int64(bytes[name]), "objects": int64(n)})
	}
	r["known"], r["totalBytes"], r["largest"] = len(bytes) > 0, int64(total), largest
}

// storedResources reads the size and the number of the stored objects of each
// resource. The API server writes -1 for one it could not read.
func storedResources(body io.Reader) (bytes, objects map[string]float64, err error) {
	bytes, objects = map[string]float64{}, map[string]float64{}
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		for metric, out := range map[string]map[string]float64{resourceSizeMetric: bytes, resourceObjectsMetric: objects} {
			labels, value, ok := series(sc.Text(), metric)
			if !ok || value < 0 {
				continue
			}
			name := labels["resource"]
			if g := labels["group"]; g != "" {
				name += "." + g
			}
			out[name] = value
		}
	}
	if err := sc.Err(); err != nil {
		return nil, nil, fmt.Errorf("/metrics: %w", err)
	}
	return bytes, objects, nil
}
