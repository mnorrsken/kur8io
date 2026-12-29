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
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
)

// What the container of a static pod does, in the field container.
const (
	containerRunning    = "running"
	containerExited     = "exited"
	containerNotStarted = "not started"
	containerNoPod      = "no pod"
)

// staticPodTimeout bounds asking the container runtime, which may hang. It is
// on top of the probe's own timeout: an API server that hangs uses that up.
const staticPodTimeout = 3 * time.Second

// Bounds of what is read from the end of a container's log, and of lastLog.
const (
	maxLogTail = 16 << 10
	maxLogLine = 512
)

// containerLogDir is where the kubelet has the containers write their logs.
const containerLogDir = "/var/log/pods/"

// staticPod adds what the container runtime knows about a static pod of the
// control plane. It needs no API server, so it can say why that one is down:
//
//	container  string, "running", "exited", "not started" (the pod is there
//	           but has no container, mostly because of its image) or "no pod"
//	           (no usable manifest); "" when the runtime does not say
//	lastExit   string, how and when the last container that ended did so
//	lastLog    string, the line of its log that most likely says why
//
// It never changes ok or error.
func staticPod(ctx context.Context, env *Env, component string, r Result) {
	if !slices.Contains(env.Distro.StaticPods, component) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), staticPodTimeout)
	defer cancel()
	conn, err := dialCRI(env)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	rs := runtimeapi.NewRuntimeServiceClient(conn)
	sbs, err := rs.ListPodSandbox(ctx, &runtimeapi.ListPodSandboxRequest{Filter: &runtimeapi.PodSandboxFilter{
		State:         &runtimeapi.PodSandboxStateValue{State: runtimeapi.PodSandboxState_SANDBOX_READY},
		LabelSelector: map[string]string{"component": component, "io.kubernetes.pod.namespace": "kube-system"},
	}})
	if err != nil {
		return
	}
	// While the kubelet replaces the pod there can be two: the new one counts.
	pods := slices.DeleteFunc(sbs.GetItems(), func(sb *runtimeapi.PodSandbox) bool {
		return sb.GetAnnotations()["kubernetes.io/config.source"] != "file"
	})
	if len(pods) == 0 {
		r["container"] = containerNoPod
		return
	}
	pod := slices.MaxFunc(pods, func(a, b *runtimeapi.PodSandbox) int { return cmp.Compare(a.GetCreatedAt(), b.GetCreatedAt()) })
	list, err := rs.ListContainers(ctx, &runtimeapi.ListContainersRequest{
		Filter: &runtimeapi.ContainerFilter{PodSandboxId: pod.GetId()}})
	if err != nil {
		return
	}
	cs := list.GetContainers()
	// The newest first.
	slices.SortFunc(cs, func(a, b *runtimeapi.Container) int { return cmp.Compare(b.GetCreatedAt(), a.GetCreatedAt()) })
	r["container"] = containerNotStarted
	if len(cs) > 0 {
		switch cs[0].GetState() {
		case runtimeapi.ContainerState_CONTAINER_RUNNING:
			r["container"] = containerRunning
		case runtimeapi.ContainerState_CONTAINER_EXITED:
			r["container"] = containerExited
		}
	}
	i := slices.IndexFunc(cs, func(c *runtimeapi.Container) bool {
		return c.GetState() == runtimeapi.ContainerState_CONTAINER_EXITED
	})
	if i < 0 {
		return
	}
	resp, err := rs.ContainerStatus(ctx, &runtimeapi.ContainerStatusRequest{ContainerId: cs[i].GetId()})
	if err != nil {
		return
	}
	st := resp.GetStatus()
	r["lastExit"] = strings.TrimSpace(fmt.Sprintf("%s exit %d at %s", st.GetReason(), st.GetExitCode(),
		time.Unix(0, st.GetFinishedAt()).UTC().Format(time.RFC3339)))
	// The runtime has a message when it could not start the program at all.
	msg := st.GetMessage()
	if msg == "" {
		msg = lastLogLine(env.HostRoot, st.GetLogPath())
	}
	r["lastLog"] = strings.ToValidUTF8(msg[:min(len(msg), maxLogLine)], "")
}

// logError matches the lines with which Go programs, and Kubernetes' own, end:
// klog's errors, "Error: unknown flag" and panics, whose last line is only
// the end of a stack trace.
var logError = regexp.MustCompile(`^([EF]\d{4} |Error|panic: |fatal error: )`)

// lastLogLine returns the last error in a container's log, or its last line
// when there is none; "" when it cannot be read.
func lastLogLine(hostRoot, path string) string {
	path = filepath.Clean(path)
	if !strings.HasPrefix(path, containerLogDir) {
		return ""
	}
	f, err := os.Open(filepath.Join(hostRoot, path))
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	start := max(0, fi.Size()-maxLogTail)
	data, err := io.ReadAll(io.NewSectionReader(f, start, maxLogTail))
	if err != nil {
		return ""
	}
	if start > 0 {
		// The first line is cut.
		_, data, _ = bytes.Cut(data, []byte("\n"))
	}
	last, lastError := "", ""
	for line := range strings.SplitSeq(string(data), "\n") {
		// "<time> <stream> <F or P> <text>", the CRI log format.
		parts := strings.SplitN(line, " ", 4)
		if len(parts) < 4 || strings.TrimSpace(parts[3]) == "" {
			continue
		}
		last = strings.TrimSpace(parts[3])
		if logError.MatchString(last) {
			lastError = last
		}
	}
	return cmp.Or(lastError, last)
}
