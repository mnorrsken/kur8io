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
	"path/filepath"
	"strings"
	"testing"
	"time"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
)

func TestCPUThrottling(t *testing.T) {
	root := t.TempDir()
	const pods = "kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod1.slice/"
	id := func(c string) string { return strings.Repeat(c, 64) }
	cgroup := func(dir, limit string, usage, periods, throttled int) {
		t.Helper()
		p := filepath.Join(root, "sys/fs/cgroup", dir)
		writeTestFile(t, filepath.Join(p, "cpu.max"), []byte(limit+"\n"))
		writeTestFile(t, filepath.Join(p, "cpu.stat"), fmt.Appendf(nil,
			"usage_usec %d\nuser_usec 1\nnr_periods %d\nnr_throttled %d\nthrottled_usec 5\n", usage, periods, throttled))
	}
	container := func(id, ns, pod, name string) *runtimeapi.Container {
		return &runtimeapi.Container{Id: id, Metadata: &runtimeapi.ContainerMetadata{Name: name}, Labels: map[string]string{
			"io.kubernetes.pod.namespace": ns, "io.kubernetes.pod.name": pod}}
	}
	list := []*runtimeapi.Container{
		container(id("a"), "kube-system", "dns-1", "dns"), container(id("b"), "kube-system", "dns-1", "metrics"),
		container(id("c"), "kube-system", "free-1", "free"), container(id("d"), "app", "web-1", "web"),
		container(id("e"), "kube-system", "crio-1", "crio"), container(id("f"), "kube-system", "gone-1", "gone"),
	}
	env := &Env{HostRoot: root, Samples: NewSamples(), InfraNamespaces: func() []string { return []string{"kube-system"} },
		Containers: func(context.Context) ([]*runtimeapi.Container, error) { return list, nil }}
	write := func(usage, periods, throttled int) {
		cgroup(pods+"cri-containerd-"+id("a")+".scope", "10000 100000", usage, periods, throttled)
		cgroup(pods+"cri-containerd-"+id("b")+".scope", "50000 100000", 0, periods, 0)
		cgroup(pods+"cri-containerd-"+id("c")+".scope", "max 100000", usage, 0, 0)
		cgroup(pods+"cri-containerd-"+id("d")+".scope", "10000 100000", usage, periods, throttled)
		cgroup("kubepods/burstable/pod2/"+id("e"), "20000 100000", usage, periods, throttled/2)
	}
	ctx := WithCheck(context.Background(), "cpu")
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	run := func(at time.Time) string {
		t.Helper()
		r := Result{"ok": true}
		cpuThrottling(ctx, env, at, r)
		if r["ok"] != true {
			t.Fatalf("result %v", r)
		}
		return fmt.Sprint(r["targets"])
	}
	write(5_000_000, 1000, 900)
	first := "[map[container:dns kind:Pod limitMillicores:100 name:dns-1 namespace:kube-system throttledPercent:0 " +
		"usedMillicores:0] map[container:crio kind:Pod limitMillicores:200 name:crio-1 namespace:kube-system " +
		"throttledPercent:0 usedMillicores:0]]"
	if got := run(t0); got != first {
		t.Fatalf("first run\n got %s\nwant %s", got, first)
	}
	// 100 seconds: 10 of CPU, 1000 periods, 800 throttled.
	write(15_000_000, 2000, 1700)
	second := "[map[container:dns kind:Pod limitMillicores:100 name:dns-1 namespace:kube-system throttledPercent:80 " +
		"usedMillicores:100] map[container:crio kind:Pod limitMillicores:200 name:crio-1 namespace:kube-system " +
		"throttledPercent:40 usedMillicores:100]]"
	if got := run(t0.Add(100 * time.Second)); got != second {
		t.Fatalf("second run\n got %s\nwant %s", got, second)
	}
	// Containers that are gone are forgotten.
	list = list[:1]
	run(t0.Add(200 * time.Second))
	if len(env.Samples.last) != 1 {
		t.Fatalf("samples kept: %v", env.Samples.last)
	}
}
