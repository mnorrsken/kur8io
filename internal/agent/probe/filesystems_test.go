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
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNodeFilesystems(t *testing.T) {
	const gib = 1 << 30
	summary := func(nodeFree, imageCapacity, imageFree int64) string {
		return fmt.Sprintf(`{"node":{
 "fs":{"capacityBytes":%d,"availableBytes":%d,"usedBytes":1,"inodes":1000,"inodesFree":100},
 "runtime":{"imageFs":{"capacityBytes":%d,"availableBytes":%d,"usedBytes":7,"inodes":1000,"inodesFree":900}}}}`,
			int64(100*gib), nodeFree, imageCapacity, imageFree)
	}
	answer := summary(40*gib, 200*gib, 50*gib)
	env := fakeKubelet(t, func() string { return answer })
	writeTestFile(t, filepath.Join(env.HostRoot, "var/log/journal/0123456789abcdef0123456789abcdef/system.journal"),
		make([]byte, 3000))
	writeTestFile(t, filepath.Join(env.HostRoot, "var/log/pods/app_web-1_uid/web/0.log"), make([]byte, 2<<20))
	ctx := WithCheck(context.Background(), "disk")
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	run := func(at time.Time) Result {
		t.Helper()
		r := Result{"ok": true}
		nodeFilesystems(ctx, env, at, r)
		if r["ok"] != true {
			t.Fatalf("result %v", r)
		}
		return r
	}

	r := run(t0)
	node, image := r["node"].(map[string]any), r["image"].(map[string]any)
	if node["usedPercent"] != 60.0 || node["inodesUsedPercent"] != 90.0 || node["fullInSeconds"] != int64(-1) ||
		image["usedPercent"] != 75.0 || image["inodesUsedPercent"] != 10.0 || r["shared"] != false ||
		r["journalBytes"] != int64(3000) || fmt.Sprint(r["largestLogs"]) != "[app/web-1 2Mi]" {
		t.Fatalf("result %v", r)
	}
	answer = summary(35*gib, 200*gib, 45*gib)
	run(t0.Add(5 * time.Minute))
	// 10 GiB in 10 minutes: 30 left on the node's, 40 on the images'.
	answer = summary(30*gib, 200*gib, 40*gib)
	r = run(t0.Add(10 * time.Minute))
	node, image = r["node"].(map[string]any), r["image"].(map[string]any)
	if node["fullInSeconds"] != int64(1800) || image["fullInSeconds"] != int64(2400) {
		t.Fatalf("growing: %v", r)
	}
	if used, inodes, err := ImageFilesystem(ctx, env); err != nil || used != 80 || inodes != 10 {
		t.Fatalf("ImageFilesystem: %v %v %v", used, inodes, err)
	}
	// One disk, read twice while it is written to.
	answer = summary(30*gib, 100*gib, 30*gib-5<<20)
	if r = run(t0.Add(11 * time.Minute)); r["shared"] != true {
		t.Fatalf("one disk: %v", r)
	}
	// Two disks of one size.
	answer = summary(30*gib, 100*gib, 60*gib)
	if r = run(t0.Add(12 * time.Minute)); r["shared"] != false {
		t.Fatalf("two disks: %v", r)
	}

	// Without the numbers there is no result, so the check is an error and
	// not a disk that is fine.
	for _, s := range []string{`{"node":{}}`, `{"node":{"fs":{"capacityBytes":100,"availableBytes":10}}}`, `{`} {
		answer = s
		r = Result{"ok": true}
		nodeFilesystems(ctx, env, t0, r)
		_, hasNode := r["node"]
		_, hasShared := r["shared"]
		if r["ok"] != false || hasNode || hasShared {
			t.Errorf("%s: %v", s, r)
		}
		if _, _, err := ImageFilesystem(ctx, env); err == nil {
			t.Errorf("%s: no error", s)
		}
	}
}

func TestContainerLogs(t *testing.T) {
	root := t.TempDir()
	r := Result{"ok": true}
	containerLogs(&Env{HostRoot: root}, r)
	if r["ok"] != true || len(r["targets"].([]any)) != 0 {
		t.Fatalf("no folder: %v", r)
	}
	logs := filepath.Join(root, podLogDir)
	writeTestFile(t, filepath.Join(logs, "app_web-1_u1/web/0.log"), make([]byte, 100))
	writeTestFile(t, filepath.Join(logs, "app_web-1_u1/web/0.log.20261222-120000.gz"), make([]byte, 50))
	writeTestFile(t, filepath.Join(logs, "app_web-1_u1/proxy/0.log"), make([]byte, 10))
	writeTestFile(t, filepath.Join(logs, "app_db-0_old/db/0.log"), make([]byte, 5))
	writeTestFile(t, filepath.Join(logs, "app_db-0_new/db/0.log"), make([]byte, 400))
	writeTestFile(t, filepath.Join(logs, "stray.log"), make([]byte, 999))
	// A link to a file elsewhere (dockershim) is not a log on this disk.
	if err := os.Symlink(filepath.Join(logs, "stray.log"), filepath.Join(logs, "app_web-1_u1/web/1.log")); err != nil {
		t.Fatal(err)
	}
	r = Result{"ok": true}
	containerLogs(&Env{HostRoot: root}, r)
	want := "[map[bytes:400 container:db containerBytes:400 kind:Pod name:db-0 namespace:app] " +
		"map[bytes:160 container:web containerBytes:150 kind:Pod name:web-1 namespace:app]]"
	if got := fmt.Sprint(r["targets"]); got != want || r["pods"] != int64(2) {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}

func TestSteadyRate(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	// value gives the value at each minute; want is the rate per minute at
	// the end, or -1 for none yet.
	for _, c := range []struct {
		name    string
		minutes int
		value   func(min int) float64
		want    float64
	}{
		{"too short", 9, func(m int) float64 { return float64(m) }, -1},
		{"steady", 10, func(m int) float64 { return 100 + 3*float64(m) }, 3},
		{"steady for hours", 300, func(m int) float64 { return 100 + 3*float64(m) }, 3},
		{"one jump", 20, func(m int) float64 {
			if m >= 5 {
				return 5000
			}
			return 100
		}, 0},
		{"a jump, then steady", 20, func(m int) float64 {
			if m >= 2 {
				return 5000 + 3*float64(m)
			}
			return 100
		}, 3},
		{"files deleted 5 minutes ago", 30, func(m int) float64 {
			if m >= 25 {
				return 50 + float64(m)
			}
			return 100 + 3*float64(m)
		}, -1},
	} {
		s := NewSamples()
		var got float64
		var ok bool
		for m := range c.minutes + 1 {
			got, ok = s.steadyRate(ctx, "k", t0.Add(time.Duration(m)*time.Minute), c.value(m))
		}
		got *= 60
		if ok != (c.want >= 0) || ok && (got < c.want-0.01 || got > c.want+0.01) {
			t.Errorf("%s: %v per minute, %v; want %v", c.name, got, ok, c.want)
		}
		if n := len(s.steps["k"]); n > maxSteps {
			t.Errorf("%s: %d values kept", c.name, n)
		}
	}
}
