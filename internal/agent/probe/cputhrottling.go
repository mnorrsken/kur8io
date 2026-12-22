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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
)

// containerDir is a container's cgroup, of any runtime and cgroup driver:
// cri-containerd-<id>.scope, crio-<id>.scope or <id>.
var containerDir = regexp.MustCompile(`^(?:[a-z-]+-)?([0-9a-f]{64})(?:\.scope)?$`)

// maxCgroupDepth bounds the cgroup walk: kind nests pods five deep.
const maxCgroupDepth = 8

// cpuThrottling reads how often the running containers in the infrastructure
// namespaces waited for their CPU limit since the last run. Each of their
// pods with a CPU limit is a target:
//
//	targets  list of {kind Pod, namespace, name, container (the one that
//	         waited most), throttledPercent (of the 100 ms periods in which
//	         it ran), limitMillicores, usedMillicores}
//	pods     int, how many targets
//
// The first run after the agent or a container started has nothing to
// compare with: that container counts as 0% throttled.
func cpuThrottling(ctx context.Context, env *Env, now time.Time, r Result) {
	r["pods"] = int64(0)
	if env.InfraNamespaces == nil {
		r.fail(errors.New("the infrastructure namespaces are not known"))
		return
	}
	list := env.Containers
	if list == nil {
		list = env.criContainers
	}
	containers, err := list(ctx)
	if err != nil {
		r.fail(err)
		return
	}
	dirs, err := containerCgroups(filepath.Join(env.HostRoot, "sys", "fs", "cgroup"))
	if err != nil {
		r.fail(fmt.Errorf("reading the cgroup tree: %w", err))
		return
	}
	infra := env.InfraNamespaces()
	targets := []any{}
	byPod := map[string]map[string]any{}
	for _, c := range containers {
		ns, pod := c.GetLabels()["io.kubernetes.pod.namespace"], c.GetLabels()["io.kubernetes.pod.name"]
		dir := dirs[c.GetId()]
		if dir == "" || !slices.Contains(infra, ns) {
			continue
		}
		limit, limited := cpuLimit(dir)
		stat := cpuStat(dir)
		if !limited || stat == nil {
			continue
		}
		throttled, used := 0.0, 0.0
		if was, span, ok := env.Samples.swap(ctx, "cpu/"+c.GetId(), now, stat); ok {
			throttled = percent(stat["nr_throttled"]-was["nr_throttled"], stat["nr_periods"]-was["nr_periods"])
			used = (stat["usage_usec"] - was["usage_usec"]) / float64(span.Microseconds()) * 1000
		}
		t := byPod[ns+"/"+pod]
		if t == nil {
			t = map[string]any{fieldKind: "Pod", fieldNamespace: ns, fieldName: pod, "throttledPercent": -1.0}
			byPod[ns+"/"+pod] = t
			targets = append(targets, t)
		}
		if throttled > t["throttledPercent"].(float64) {
			t["container"], t["throttledPercent"] = c.GetMetadata().GetName(), throttled
			t["limitMillicores"], t["usedMillicores"] = limit, int64(used)
		}
	}
	env.Samples.keepOnly(ctx, "cpu/", now)
	r["pods"], r["targets"] = int64(len(targets)), targets
}

// containerCgroups finds the containers' cgroups by container ID.
func containerCgroups(root string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return err
			}
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		if m := containerDir.FindStringSubmatch(d.Name()); m != nil {
			out[m[1]] = path
			return fs.SkipDir
		}
		rel, _ := filepath.Rel(root, path)
		if strings.Count(rel, string(filepath.Separator))+1 >= maxCgroupDepth {
			return fs.SkipDir
		}
		return nil
	})
	return out, err
}

// cpuLimit reads cpu.max ("quota period" in microseconds, or "max period").
func cpuLimit(dir string) (millicores int64, limited bool) {
	data, err := os.ReadFile(filepath.Join(dir, "cpu.max"))
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(data))
	if len(f) != 2 {
		return 0, false
	}
	quota, err1 := strconv.ParseInt(f[0], 10, 64)
	period, err2 := strconv.ParseInt(f[1], 10, 64)
	if err1 != nil || err2 != nil || period <= 0 {
		return 0, false
	}
	return quota * 1000 / period, true
}

// cpuStat reads the counters of cpu.stat this probe uses; nil without them.
func cpuStat(dir string) map[string]float64 {
	data, err := os.ReadFile(filepath.Join(dir, "cpu.stat"))
	if err != nil {
		return nil
	}
	out := map[string]float64{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), " ")
		switch k {
		case "usage_usec", "nr_periods", "nr_throttled":
			if n, err := strconv.ParseFloat(v, 64); err == nil {
				out[k] = n
			}
		}
	}
	if len(out) != 3 {
		return nil
	}
	return out
}

// criContainers lists the running containers.
func (env *Env) criContainers(ctx context.Context) ([]*runtimeapi.Container, error) {
	conn, err := dialCRI(env)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	resp, err := runtimeapi.NewRuntimeServiceClient(conn).ListContainers(ctx, &runtimeapi.ListContainersRequest{
		Filter: &runtimeapi.ContainerFilter{State: &runtimeapi.ContainerStateValue{
			State: runtimeapi.ContainerState_CONTAINER_RUNNING}}})
	if err != nil {
		return nil, fmt.Errorf("CRI ListContainers: %w", err)
	}
	return resp.GetContainers(), nil
}
