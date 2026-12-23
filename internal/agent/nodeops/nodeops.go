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

// Package nodeops runs the node-side actions on the agent's own node:
// RestartSystemdUnit, RestartStaticPod, FreeMemory, RebootNode,
// EtcdDefragment, ReleaseStaleIPs, RemoveUnusedImages, VacuumJournal
// RestartTimeSync and FlushStaleConntrack. It needs no API server, so
// the agent runs the same code for a Remediation and offline.
package nodeops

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

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent/distro"
	"github.com/mnorrsken/kur8io/internal/agent/systemd"
)

// Units is what the node actions need from systemd.
type Units interface {
	systemd.Units
	Reboot(ctx context.Context) error
}

// Sandbox is a pod as the container runtime knows it.
type Sandbox struct {
	UID, Namespace, Name string
	// Static is a pod the kubelet runs from a file (a control-plane
	// component on kubeadm).
	Static bool
}

// Ops runs node actions.
type Ops struct {
	// HostRoot is where the host's directories are mounted, e.g. /host.
	HostRoot string
	// CgroupRoot is the node's cgroup v2 tree; empty means
	// HostRoot/sys/fs/cgroup.
	CgroupRoot string
	Distro     distro.Distribution
	Units      Units
	// OwnNamespace is Kuratio's namespace; its pods are never killed.
	OwnNamespace string
	// Sandboxes lists the node's pods. Nil asks the container runtime.
	Sandboxes func(ctx context.Context) ([]Sandbox, error)
	// Runtime connects to the container runtime. Nil dials the
	// distribution's CRI socket.
	Runtime func(ctx context.Context) (runtimeapi.RuntimeServiceClient, func(), error)
	// Etcd connects to the node's own etcd member. Nil dials the
	// distribution's endpoint with its client certificate.
	Etcd func(ctx context.Context) (pb.MaintenanceClient, func(), error)
	// BeforeReboot runs just before a reboot is requested (the watchdog
	// stops being fed, so a reboot that hangs still happens).
	BeforeReboot func()
	// Images connects to the container runtime's image service. Nil dials
	// the distribution's CRI socket.
	Images func(ctx context.Context) (runtimeapi.ImageServiceClient, func(), error)
	// ImageFilesystem is how full the images' filesystem is, in percent of
	// its space and of its inodes.
	ImageFilesystem func(ctx context.Context) (used, inodes float64, err error)
	// FlushConntrack deletes the stale connection tracking entries; nil
	// when that is turned off.
	FlushConntrack func(ctx context.Context, dryRun bool) (string, error)
	// Now and Settle are for tests; the zero values mean the real clock and
	// imageSettle.
	Now    func() time.Time
	Settle time.Duration

	images imageUse
}

// NeverKilled are the namespaces FreeMemory leaves alone besides Kuratio's
// own.
var NeverKilled = []string{"kube-system"}

// Run runs one node action. It returns what it did, for the step's
// message.
func (o *Ops) Run(ctx context.Context, a kur8iov1alpha1.Action, dryRun bool) (string, error) {
	switch a.Type {
	case kur8iov1alpha1.ActionRestartSystemdUnit:
		if a.RestartSystemdUnit == nil {
			return "", errors.New("restartSystemdUnit parameters are missing")
		}
		return o.restartUnit(ctx, a.RestartSystemdUnit.Unit, dryRun)
	case kur8iov1alpha1.ActionFreeMemory:
		p := kur8iov1alpha1.FreeMemoryAction{MaxPods: 1}
		if a.FreeMemory != nil {
			p = *a.FreeMemory
		}
		return o.FreeMemory(ctx, p, dryRun)
	case kur8iov1alpha1.ActionRebootNode:
		return o.Reboot(ctx, dryRun)
	case kur8iov1alpha1.ActionRestartStaticPod:
		if a.RestartStaticPod == nil {
			return "", errors.New("restartStaticPod parameters are missing")
		}
		return o.RestartStaticPod(ctx, string(a.RestartStaticPod.Component), dryRun)
	case kur8iov1alpha1.ActionEtcdDefragment:
		return o.EtcdDefragment(ctx, dryRun)
	case kur8iov1alpha1.ActionReleaseStaleIPs:
		return o.ReleaseStaleIPs(ctx, time.Now(), dryRun)
	case kur8iov1alpha1.ActionRemoveUnusedImages:
		var p kur8iov1alpha1.RemoveUnusedImagesAction
		if a.RemoveUnusedImages != nil {
			p = *a.RemoveUnusedImages
		}
		return o.RemoveUnusedImages(ctx, p, dryRun)
	case kur8iov1alpha1.ActionRestartTimeSync:
		return o.RestartTimeSync(ctx, dryRun)
	case kur8iov1alpha1.ActionFlushStaleConntrack:
		if o.FlushConntrack == nil {
			return "", errors.New("the agent may not change connection tracking (agent.staleConntrack is false)")
		}
		return o.FlushConntrack(ctx, dryRun)
	case kur8iov1alpha1.ActionVacuumJournal:
		var p kur8iov1alpha1.VacuumJournalAction
		if a.VacuumJournal != nil {
			p = *a.VacuumJournal
		}
		return o.VacuumJournal(ctx, p, time.Now(), dryRun)
	}
	return "", fmt.Errorf("%s is not a node action", a.Type)
}

func (o *Ops) restartUnit(ctx context.Context, unit string, dryRun bool) (string, error) {
	if !o.Distro.Allowed(unit) {
		return "", fmt.Errorf("unit %s may not be restarted on %s; allowed: %v", unit, o.Distro.Name, o.Distro.Units)
	}
	st, err := o.Units.State(ctx, unit)
	if err == nil && st.LoadState != "loaded" {
		err = fmt.Errorf("unit %s is %s on this node", unit, st.LoadState)
	}
	if err != nil {
		return "", err
	}
	if dryRun {
		return fmt.Sprintf("dry run: would restart %s, now %s (%s)", unit, st.ActiveState, st.SubState), nil
	}
	if err := o.Units.Restart(ctx, unit); err != nil {
		return "", err
	}
	return "restarted " + unit, nil
}

// InContainer reports whether the node is itself a container (kind): systemd
// marks that in /run/systemd/container. A reboot or a watchdog there would
// hit the machine the containers run on.
func InContainer(hostRoot string) bool {
	_, err := os.Stat(filepath.Join(hostRoot, "run", "systemd", "container"))
	return err == nil
}

// Reboot asks systemd to reboot the node.
func (o *Ops) Reboot(ctx context.Context, dryRun bool) (string, error) {
	if InContainer(o.HostRoot) {
		return "", errors.New("the node is a container (kind); it is not rebooted")
	}
	if dryRun {
		return "dry run: would reboot the node", nil
	}
	if o.BeforeReboot != nil {
		o.BeforeReboot()
	}
	if err := o.Units.Reboot(ctx); err != nil {
		return "", err
	}
	return "reboot requested", nil
}

// podCgroup is a pod's cgroup and memory.
type podCgroup struct {
	uid, qos, dir string
	bytes         int64
}

// QoS classes as the kubelet names their cgroups.
const (
	qosBestEffort = "besteffort"
	qosBurstable  = "burstable"
)

var systemdPod = regexp.MustCompile(`kubepods-(besteffort|burstable)-pod([0-9a-f_]+)\.slice$`)
var cgroupfsPod = regexp.MustCompile(`^pod([0-9a-f-]+)$`)

// maxDepth bounds the cgroup walk: kind nests pods four deep.
const maxDepth = 6

// podCgroups finds the BestEffort and Burstable pods' cgroups, for both
// kubelet cgroup drivers: systemd (kubepods-burstable-pod<uid>.slice, with
// any prefix such as kind's kubelet-) and cgroupfs (burstable/pod<uid>).
func podCgroups(root string) ([]podCgroup, error) {
	var out []podCgroup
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
		rel, _ := filepath.Rel(root, path)
		if rel != "." && strings.Count(rel, string(filepath.Separator))+1 > maxDepth {
			return fs.SkipDir
		}
		name := d.Name()
		var pc podCgroup
		if m := systemdPod.FindStringSubmatch(name); m != nil {
			pc = podCgroup{uid: strings.ReplaceAll(m[2], "_", "-"), qos: m[1], dir: path}
		} else if m := cgroupfsPod.FindStringSubmatch(name); m != nil {
			parent := filepath.Base(filepath.Dir(path))
			if parent != qosBestEffort && parent != qosBurstable {
				return fs.SkipDir
			}
			pc = podCgroup{uid: m[1], qos: parent, dir: path}
		} else {
			return nil
		}
		pc.bytes = anonBytes(path)
		out = append(out, pc)
		return fs.SkipDir
	})
	if err != nil {
		return nil, fmt.Errorf("reading the cgroup tree: %w", err)
	}
	return out, nil
}

// anonBytes is a cgroup's anonymous memory (what a leak grows), or its
// whole usage when memory.stat has no anon line.
func anonBytes(dir string) int64 {
	if data, err := os.ReadFile(filepath.Join(dir, "memory.stat")); err == nil {
		sc := bufio.NewScanner(bytes.NewReader(data))
		for sc.Scan() {
			if v, ok := strings.CutPrefix(sc.Text(), "anon "); ok {
				n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
				return n
			}
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "memory.current"))
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	return n
}

// victim is a pod FreeMemory may kill.
type victim struct {
	podCgroup
	ns, name string
}

// FreeMemory kills the BestEffort and Burstable pods that use the most
// memory, BestEffort first, by writing to their cgroup.kill: that works even
// when the container runtime hangs. The runtime only names the pods, so the
// ones never to kill can be left alone. It fails when there is nothing to
// kill, so the runbook's next resort can follow.
func (o *Ops) FreeMemory(ctx context.Context, p kur8iov1alpha1.FreeMemoryAction, dryRun bool) (string, error) {
	root := o.CgroupRoot
	if root == "" {
		root = filepath.Join(o.HostRoot, "sys", "fs", "cgroup")
	}
	cgs, err := podCgroups(root)
	if err != nil {
		return "", err
	}
	list := o.Sandboxes
	if list == nil {
		list = o.criSandboxes
	}
	sbs, err := list(ctx)
	if err != nil {
		return "", fmt.Errorf("naming the pods: %w", err)
	}
	byUID := make(map[string]Sandbox, len(sbs))
	for _, sb := range sbs {
		byUID[sb.UID] = sb
	}
	skip := slices.Concat(NeverKilled, []string{o.OwnNamespace}, p.ExcludeNamespaces)
	var vs []victim
	for _, cg := range cgs {
		sb, ok := byUID[cg.uid]
		if !ok || sb.Static || slices.Contains(skip, sb.Namespace) {
			continue
		}
		vs = append(vs, victim{podCgroup: cg, ns: sb.Namespace, name: sb.Name})
	}
	if len(vs) == 0 {
		return "", fmt.Errorf("no pod may be killed: %d BestEffort or Burstable pods, none outside %v, static pods "+
			"and unknown pods", len(cgs), skip)
	}
	slices.SortStableFunc(vs, func(a, b victim) int {
		if a.qos != b.qos {
			if a.qos == qosBestEffort {
				return -1
			}
			return 1
		}
		switch {
		case a.bytes > b.bytes:
			return -1
		case a.bytes < b.bytes:
			return 1
		}
		return strings.Compare(a.ns+"/"+a.name, b.ns+"/"+b.name)
	})
	n := max(int(p.MaxPods), 1)
	vs = vs[:min(n, len(vs))]
	var done []string
	for _, v := range vs {
		desc := fmt.Sprintf("%s/%s (%d MiB, %s)", v.ns, v.name, v.bytes>>20, v.qos)
		if dryRun {
			done = append(done, "would kill "+desc)
			continue
		}
		if err := os.WriteFile(filepath.Join(v.dir, "cgroup.kill"), []byte("1"), 0); err != nil {
			return strings.Join(done, "; "), fmt.Errorf("killing %s: %w", desc, err)
		}
		done = append(done, "killed "+desc)
	}
	msg := strings.Join(done, "; ")
	if dryRun {
		msg = "dry run: " + msg
	}
	return msg, nil
}

// runtime connects to the container runtime.
func (o *Ops) runtime(ctx context.Context) (runtimeapi.RuntimeServiceClient, func(), error) {
	if o.Runtime != nil {
		return o.Runtime(ctx)
	}
	conn, err := o.dialRuntime()
	if err != nil {
		return nil, nil, err
	}
	return runtimeapi.NewRuntimeServiceClient(conn), func() { _ = conn.Close() }, nil
}

// imageService connects to the container runtime's image service.
func (o *Ops) imageService(ctx context.Context) (runtimeapi.ImageServiceClient, func(), error) {
	if o.Images != nil {
		return o.Images(ctx)
	}
	conn, err := o.dialRuntime()
	if err != nil {
		return nil, nil, err
	}
	return runtimeapi.NewImageServiceClient(conn), func() { _ = conn.Close() }, nil
}

func (o *Ops) dialRuntime() (*grpc.ClientConn, error) {
	sock := ""
	for _, s := range o.Distro.CRISockets {
		if _, err := os.Stat(filepath.Join(o.HostRoot, s)); err == nil {
			sock = s
			break
		}
	}
	if sock == "" {
		return nil, fmt.Errorf("no CRI socket at %s", strings.Join(o.Distro.CRISockets, ", "))
	}
	return grpc.NewClient("unix://"+filepath.Join(o.HostRoot, sock),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
}

// criSandboxes lists the ready pods through the container runtime.
func (o *Ops) criSandboxes(ctx context.Context) ([]Sandbox, error) {
	rs, done, err := o.runtime(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	resp, err := rs.ListPodSandbox(ctx, &runtimeapi.ListPodSandboxRequest{
		Filter: &runtimeapi.PodSandboxFilter{State: &runtimeapi.PodSandboxStateValue{
			State: runtimeapi.PodSandboxState_SANDBOX_READY}},
	})
	if err != nil {
		return nil, fmt.Errorf("CRI ListPodSandbox: %w", err)
	}
	out := make([]Sandbox, 0, len(resp.GetItems()))
	for _, it := range resp.GetItems() {
		md := it.GetMetadata()
		out = append(out, Sandbox{
			UID: md.GetUid(), Namespace: md.GetNamespace(), Name: md.GetName(),
			Static: it.GetAnnotations()["kubernetes.io/config.source"] == "file",
		})
	}
	return out, nil
}

// staticStopTimeout is how long the runtime waits after SIGTERM before it
// kills a static pod's container.
const staticStopTimeout = 30

// RestartStaticPod stops the running container of a control-plane static
// pod on this node; the kubelet starts it again, as after a crash. The pod
// must come from a manifest (kubernetes.io/config.source=file) in
// kube-system, with component=<component>, on the distribution's list.
func (o *Ops) RestartStaticPod(ctx context.Context, component string, dryRun bool) (string, error) {
	if !slices.Contains(o.Distro.StaticPods, component) {
		return "", fmt.Errorf("static pod %s may not be restarted on %s; allowed: %v", component, o.Distro.Name,
			o.Distro.StaticPods)
	}
	rs, done, err := o.runtime(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	sbs, err := rs.ListPodSandbox(ctx, &runtimeapi.ListPodSandboxRequest{Filter: &runtimeapi.PodSandboxFilter{
		State:         &runtimeapi.PodSandboxStateValue{State: runtimeapi.PodSandboxState_SANDBOX_READY},
		LabelSelector: map[string]string{"component": component, "io.kubernetes.pod.namespace": "kube-system"},
	}})
	if err != nil {
		return "", fmt.Errorf("CRI ListPodSandbox: %w", err)
	}
	var pods []*runtimeapi.PodSandbox
	for _, sb := range sbs.GetItems() {
		if sb.GetAnnotations()["kubernetes.io/config.source"] == "file" {
			pods = append(pods, sb)
		}
	}
	switch len(pods) {
	case 0:
		return "", fmt.Errorf("no static pod %s runs on this node", component)
	case 1:
	default:
		return "", fmt.Errorf("%d static pods %s run on this node; expected one", len(pods), component)
	}
	pod := pods[0]
	name := pod.GetMetadata().GetNamespace() + "/" + pod.GetMetadata().GetName()
	cs, err := rs.ListContainers(ctx, &runtimeapi.ListContainersRequest{Filter: &runtimeapi.ContainerFilter{
		PodSandboxId: pod.GetId(),
		State:        &runtimeapi.ContainerStateValue{State: runtimeapi.ContainerState_CONTAINER_RUNNING},
	}})
	if err != nil {
		return "", fmt.Errorf("CRI ListContainers: %w", err)
	}
	if len(cs.GetContainers()) == 0 {
		return "", fmt.Errorf("static pod %s has no running container; the kubelet is restarting it already", name)
	}
	var out []string
	for _, c := range cs.GetContainers() {
		cname := c.GetMetadata().GetName()
		if dryRun {
			out = append(out, fmt.Sprintf("would stop container %s of %s", cname, name))
			continue
		}
		if _, err := rs.StopContainer(ctx, &runtimeapi.StopContainerRequest{ContainerId: c.GetId(),
			Timeout: staticStopTimeout}); err != nil {
			return strings.Join(out, "; "), fmt.Errorf("stopping container %s of %s: %w", cname, name, err)
		}
		out = append(out, fmt.Sprintf("stopped container %s of %s; the kubelet starts it again", cname, name))
	}
	msg := strings.Join(out, "; ")
	if dryRun {
		msg = "dry run: " + msg
	}
	return msg, nil
}
