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
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// memory reads the node's memory from /proc. /proc/meminfo and
// /proc/pressure/memory are not namespaced, so a container sees the node's.
// It adds:
//
//	memTotalBytes, memAvailableBytes  int
//	availablePercent                  double, MemAvailable of MemTotal
//	pressureAvailable                 bool, false on kernels without PSI
//	pressureSomeAvg10, pressureSomeAvg60, pressureFullAvg10, pressureFullAvg60
//	                                  double, percent of time stalled on
//	                                  memory ("full": no task could run)
//
// ok is false only when /proc/meminfo cannot be read.
func memory(env *Env, r Result) {
	proc := env.ProcRoot
	if proc == "" {
		proc = "/proc"
	}
	r["memTotalBytes"], r["memAvailableBytes"], r["availablePercent"] = int64(0), int64(0), 0.0
	r["pressureAvailable"] = false
	for _, k := range []string{"pressureSomeAvg10", "pressureSomeAvg60", "pressureFullAvg10", "pressureFullAvg60"} {
		r[k] = 0.0
	}
	data, err := os.ReadFile(filepath.Join(proc, "meminfo"))
	if err != nil {
		r.fail(err)
		return
	}
	total, avail, err := parseMeminfo(data)
	if err != nil {
		r.fail(err)
		return
	}
	r["memTotalBytes"], r["memAvailableBytes"] = total, avail
	r["availablePercent"] = float64(avail) * 100 / float64(total)

	data, err = os.ReadFile(filepath.Join(proc, "pressure", "memory"))
	if err != nil {
		return
	}
	psi, err := parsePressure(data)
	if err != nil {
		return
	}
	r["pressureAvailable"] = true
	r["pressureSomeAvg10"], r["pressureSomeAvg60"] = psi["some avg10"], psi["some avg60"]
	r["pressureFullAvg10"], r["pressureFullAvg60"] = psi["full avg10"], psi["full avg60"]
}

// parseMeminfo returns MemTotal and MemAvailable in bytes.
func parseMeminfo(data []byte) (total, avail int64, err error) {
	var haveTotal, haveAvail bool
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		var dst *int64
		switch f[0] {
		case "MemTotal:":
			dst, haveTotal = &total, true
		case "MemAvailable:":
			dst, haveAvail = &avail, true
		default:
			continue
		}
		v, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			return 0, 0, fmt.Errorf("meminfo %s: %w", f[0], err)
		}
		*dst = v * 1024 // kB
	}
	if !haveTotal || !haveAvail || total <= 0 {
		return 0, 0, fmt.Errorf("meminfo has no MemTotal or MemAvailable")
	}
	return total, avail, nil
}

// parsePressure reads a PSI file into "some avg10" and the like.
func parsePressure(data []byte) (map[string]float64, error) {
	out := map[string]float64{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		for _, kv := range f[1:] {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || !strings.HasPrefix(k, "avg") {
				continue
			}
			x, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return nil, fmt.Errorf("pressure %s %s: %w", f[0], k, err)
			}
			out[f[0]+" "+k] = x
		}
	}
	if _, ok := out["some avg10"]; !ok {
		return nil, fmt.Errorf("pressure has no some line")
	}
	return out, nil
}
