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
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mnorrsken/kur8io/internal/agent/journald"
)

// Fields several probes' results have.
const (
	fieldName        = "name"
	fieldKind        = "kind"
	fieldNamespace   = "namespace"
	fieldUsedPercent = "usedPercent"
)

// podLogDir is where the kubelet has the runtime write container logs:
// <namespace>_<name>_<uid>/<container>/<restart>.log, and the rotated files
// next to it.
const podLogDir = "/var/log/pods"

// maxLargestLogs is how many pods largestLogs names.
const maxLargestLogs = 3

// nodeFilesystems asks the node's kubelet for /stats/summary (see
// volumeStats for how) and adds:
//
//	node, image   the kubelet's filesystem and the one with the images:
//	              {capacityBytes, availableBytes, usedPercent, inodes,
//	              inodesUsedPercent, fullInSeconds (when the space runs out
//	              at the rate it was used over the last 30 to 60 minutes; -1
//	              while it does not shrink, or for the first 10 minutes)}
//	shared        bool, whether the two are the same filesystem
//	journalBytes  int, the size of the systemd journal on disk
//	largestLogs   list of string, the pods with the most container logs
//
// A probe that fails adds none of them, so the check is an error and its
// incidents stay as they are.
func nodeFilesystems(ctx context.Context, env *Env, now time.Time, r Result) {
	s, err := kubeletSummary(ctx, env, r)
	if err != nil {
		r.fail(err)
		return
	}
	node, err := filesystem(ctx, env.Samples, "fs/node", now, s.Node.Fs)
	if err != nil {
		r.fail(fmt.Errorf("the kubelet's filesystem: %w", err))
		return
	}
	image, err := filesystem(ctx, env.Samples, "fs/image", now, s.Node.Runtime.ImageFs)
	if err != nil {
		r.fail(fmt.Errorf("the images' filesystem: %w", err))
		return
	}
	files, err := journald.Files(env.HostRoot)
	if err != nil {
		r.fail(fmt.Errorf("reading the journal's size: %w", err))
		return
	}
	logs, err := podLogs(env.HostRoot)
	if err != nil {
		r.fail(fmt.Errorf("reading the container logs' sizes: %w", err))
		return
	}
	largest := []string{}
	for _, l := range logs[:min(maxLargestLogs, len(logs))] {
		largest = append(largest, fmt.Sprintf("%s/%s %dMi", l.namespace, l.pod, l.bytes>>20))
	}
	r["node"], r["image"] = node, image
	r["shared"] = sameFilesystem(s.Node.Fs, s.Node.Runtime.ImageFs)
	r["journalBytes"], r["largestLogs"] = journald.Size(files), largest
}

// filesystem turns the kubelet's numbers into a result.
func filesystem(ctx context.Context, samples *Samples, key string, now time.Time,
	f *fsStats) (map[string]any, error) {
	if f == nil || f.CapacityBytes == nil || f.AvailableBytes == nil || *f.CapacityBytes == 0 {
		return nil, errors.New("the kubelet does not report it yet")
	}
	capacity, avail := float64(*f.CapacityBytes), float64(*f.AvailableBytes)
	used := max(capacity-avail, 0)
	out := map[string]any{
		"capacityBytes": int64(*f.CapacityBytes), "availableBytes": int64(*f.AvailableBytes),
		fieldUsedPercent: percent(used, capacity), "inodes": int64(0), "inodesUsedPercent": 0.0,
		"fullInSeconds": int64(-1),
	}
	// btrfs has no fixed number of inodes and reports 0.
	if f.Inodes != nil && f.InodesFree != nil && *f.Inodes > 0 {
		inodes := float64(*f.Inodes)
		out["inodes"] = int64(*f.Inodes)
		out["inodesUsedPercent"] = percent(max(inodes-float64(*f.InodesFree), 0), inodes)
	}
	if rate, ok := samples.steadyRate(ctx, key, now, used); ok && rate > 0 {
		out["fullInSeconds"] = int64(avail / rate)
	}
	return out, nil
}

// sameFilesystem compares the two by size, which is all the kubelet tells.
// The number of inodes sets two disks of one size apart less often than
// their free space, but the free space of one disk can change between the
// kubelet's two readings.
func sameFilesystem(a, b *fsStats) bool {
	if *a.CapacityBytes != *b.CapacityBytes {
		return false
	}
	if a.Inodes != nil && b.Inodes != nil && *a.Inodes != *b.Inodes {
		return false
	}
	x, y := float64(*a.AvailableBytes), float64(*b.AvailableBytes)
	return max(x, y)-min(x, y) <= float64(*a.CapacityBytes)/100
}

// ImageFilesystem is how full the filesystem with the node's images is, in
// percent of its space and of its inodes, as the kubelet sees it now.
func ImageFilesystem(ctx context.Context, env *Env) (used, inodes float64, err error) {
	ctx, cancel := context.WithTimeout(ctx, DefaultTimeout)
	defer cancel()
	s, err := kubeletSummary(ctx, env, nil)
	if err != nil {
		return 0, 0, err
	}
	f, err := filesystem(ctx, nil, "", time.Time{}, s.Node.Runtime.ImageFs)
	if err != nil {
		return 0, 0, err
	}
	return f[fieldUsedPercent].(float64), f["inodesUsedPercent"].(float64), nil
}

// podLog is how much log a pod's containers have on the node.
type podLog struct {
	namespace, pod, container string
	// bytes of all containers; container is the one with the most, which
	// has containerBytes.
	bytes, containerBytes int64
}

// podLogs adds up the log files per pod, most first. A node without the
// folder has none.
func podLogs(hostRoot string) ([]podLog, error) {
	root := filepath.Join(hostRoot, podLogDir)
	pods, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []podLog
	for _, p := range pods {
		// No part can hold an underscore.
		parts := strings.Split(p.Name(), "_")
		if !p.IsDir() || len(parts) != 3 {
			continue
		}
		l := podLog{namespace: parts[0], pod: parts[1]}
		containers, err := os.ReadDir(filepath.Join(root, p.Name()))
		if err != nil {
			// The pod left meanwhile.
			continue
		}
		for _, c := range containers {
			if !c.IsDir() {
				continue
			}
			files, err := os.ReadDir(filepath.Join(root, p.Name(), c.Name()))
			if err != nil {
				continue
			}
			var n int64
			for _, f := range files {
				if fi, err := f.Info(); err == nil && fi.Mode().IsRegular() {
					n += fi.Size()
				}
			}
			l.bytes += n
			if l.container == "" || n > l.containerBytes {
				l.container, l.containerBytes = c.Name(), n
			}
		}
		out = append(out, l)
	}
	slices.SortStableFunc(out, func(a, b podLog) int { return cmp.Compare(b.bytes, a.bytes) })
	return out, nil
}

// containerLogs reads the size of the pods' log files. Each pod on the node
// is a target:
//
//	targets  list of {kind Pod, namespace, name, bytes, container (the one
//	         with the most), containerBytes}
//	pods     int, how many pods have logs
func containerLogs(env *Env, r Result) {
	r["pods"] = int64(0)
	logs, err := podLogs(env.HostRoot)
	if err != nil {
		r.fail(err)
		return
	}
	targets := []any{}
	seen := map[string]bool{}
	for _, l := range logs {
		// A pod made again under its name (a StatefulSet's) can have the old
		// one's folder next to its own for a while. The larger comes first.
		key := l.namespace + "/" + l.pod
		if seen[key] {
			continue
		}
		seen[key] = true
		targets = append(targets, map[string]any{fieldKind: "Pod", fieldNamespace: l.namespace, fieldName: l.pod,
			"bytes": l.bytes, "container": l.container, "containerBytes": l.containerBytes})
	}
	r["pods"], r["targets"] = int64(len(targets)), targets
}
