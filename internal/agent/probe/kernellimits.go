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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// kernelLimits reads how much of the kernel's tables the node uses. It adds:
//
//	limits  list of {name, used, max, usedPercent, sysctl (the setting that
//	        raises it), proposed (twice the present one)}
//
// The names are conntrack (missing when the node does not track
// connections), files, processes (as the kubelet counts them, which knows
// the node's own limit) and inotify-instances and inotify-watches. How many
// inotify instances a user has open is not in /proc for others to read, so
// the agent, which is root like most of the node's daemons, tries to open a
// few: these two are 0% or 100% used, and used is 0 or max.
//
// A probe that fails adds no limits, so the check is an error.
func kernelLimits(ctx context.Context, env *Env, r Result) {
	proc := env.ProcRoot
	if proc == "" {
		proc = "/proc"
	}
	read := func(name string) ([]int64, error) {
		data, err := os.ReadFile(filepath.Join(proc, "sys", name))
		if err != nil {
			return nil, err
		}
		var out []int64
		for f := range strings.FieldsSeq(string(data)) {
			n, err := strconv.ParseInt(f, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			out = append(out, n)
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("%s is empty", name)
		}
		return out, nil
	}
	limits := []any{}
	add := func(name, sysctl string, used, limit, setting int64) {
		// Some kernels allow as many open files as fit in 64 bits.
		proposed := max(setting*2, setting)
		limits = append(limits, map[string]any{fieldName: name, "used": used, "max": limit,
			fieldUsedPercent: percent(float64(used), float64(limit)), "sysctl": sysctl, "proposed": proposed})
	}

	count, err := read("net/netfilter/nf_conntrack_count")
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		r.fail(err)
		return
	default:
		limit, err := read("net/netfilter/nf_conntrack_max")
		if err != nil {
			r.fail(err)
			return
		}
		add("conntrack", "net.netfilter.nf_conntrack_max", count[0], limit[0], limit[0])
	}

	// Allocated, free (always 0) and the limit.
	files, err := read("fs/file-nr")
	if err == nil && len(files) != 3 {
		err = fmt.Errorf("fs/file-nr has %d numbers", len(files))
	}
	if err != nil {
		r.fail(err)
		return
	}
	add("files", "fs.file-max", files[0], files[2], files[2])

	threads, err := read("kernel/threads-max")
	if err != nil {
		r.fail(err)
		return
	}
	s, err := kubeletSummary(ctx, env, r)
	if err != nil {
		r.fail(err)
		return
	}
	if rl := s.Node.Rlimit; rl.MaxPID != nil && rl.CurProc != nil {
		// The kubelet takes the lower of the two settings.
		sysctl := "kernel.pid_max"
		if threads[0] <= *rl.MaxPID {
			sysctl = "kernel.threads-max"
		}
		add("processes", sysctl, *rl.CurProc, *rl.MaxPID, *rl.MaxPID)
	}

	try := env.Inotify
	if try == nil {
		try = tryInotify
	}
	noInstances, noWatches, err := try()
	if err != nil {
		r.fail(fmt.Errorf("trying inotify: %w", err))
		return
	}
	for _, l := range []struct {
		name, setting string
		exhausted     bool
	}{{"inotify-instances", "max_user_instances", noInstances}, {"inotify-watches", "max_user_watches", noWatches}} {
		limit, err := read("fs/inotify/" + l.setting)
		if err != nil {
			r.fail(err)
			return
		}
		used := int64(0)
		if l.exhausted {
			used = limit[0]
		}
		add(l.name, "fs.inotify."+l.setting, used, limit[0], limit[0])
	}
	r["limits"] = limits
}
