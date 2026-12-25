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
*/ // Package probe runs the node probes of Checks with a Node source. Each probe
// returns a result map that the check's CEL expressions read as `result`.
// Every result has:
//
//	ok         bool    the probe's own idea of healthy
//	error      string  why not, empty when ok
//	latencyMs  int     how long the probe took
//
// plus fields of its own, listed on each probe. A probe never fails as a
// whole: a broken component is a result with ok false, not an error.
package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent/conntrack"
	"github.com/mnorrsken/kur8io/internal/agent/distro"
	"github.com/mnorrsken/kur8io/internal/agent/mesh"
	"github.com/mnorrsken/kur8io/internal/agent/systemd"
)

// DefaultKubeletHealthzURL is the kubelet's local health endpoint. The agent
// runs on the host network, so 127.0.0.1 is the node.
const DefaultKubeletHealthzURL = "http://127.0.0.1:10248/healthz"

// DefaultTimeout applies when the Check sets none.
const DefaultTimeout = 5 * time.Second

// maxBody is how much of an HTTP body is kept in a result.
const maxBody = 256

// Env is what the probes need from the node.
type Env struct {
	// HostRoot is where the host's paths are mounted, e.g. /host. Empty
	// means the paths are used as they are.
	HostRoot string
	// ProcRoot is the node's /proc; empty means /proc.
	ProcRoot          string
	Distro            distro.Distribution
	Units             systemd.Units
	KubeletHealthzURL string
	// APIServerURL is the node's own API server for APIServerReadyz; empty
	// means https:// and the distribution's first local endpoint.
	APIServerURL string
	// ServiceAccountDir holds the agent's ca.crt and token; empty means the
	// in-cluster default.
	ServiceAccountDir string
	// EtcdMetricsURL is the node's etcd metrics listener for the Etcd
	// probe; empty means the distribution's.
	EtcdMetricsURL string
	// ServiceAddress is the kubernetes Service's ClusterIP and port, for
	// the ServiceProxy probe.
	ServiceAddress string
	// DirectEndpoints lists the API servers the agent reaches without the
	// Service, for the ServiceProxy probe.
	DirectEndpoints func() []string
	// Samples keeps counters between runs, for the probes that report
	// rates (APIServerFlowControl, Etcd). Nil means no rates.
	Samples *Samples
	// SysRoot is the kernel's sysfs, for VolumeMounts; empty means /sys.
	// The agent's own is the node's for block devices and filesystems.
	SysRoot string
	// KubeletDir is the kubelet's root directory on the node, for
	// VolumeMounts; empty means DefaultKubeletDir.
	KubeletDir string
	// KubeletURL is the kubelet's API on the node, for VolumeStats; empty
	// means DefaultKubeletURL.
	KubeletURL string
	// Sandboxes lists the node's pod sandbox IDs; nil means asking the
	// container runtime. For tests.
	Sandboxes func(context.Context) (map[string]bool, error)
	// Inotify reports whether root has no inotify instances or watches
	// left, for KernelLimits; nil tries. For tests.
	Inotify func() (noInstances, noWatches bool, err error)
	// InfraNamespaces are the namespaces CPUThrottling looks at.
	InfraNamespaces func() []string
	// Containers lists the node's running containers; nil means asking the
	// container runtime. For tests.
	Containers func(context.Context) ([]*runtimeapi.Container, error)
	// Mesh tests the way to the other nodes, for NodeNetwork; nil when it
	// is turned off.
	Mesh *mesh.Mesh
	// StaleConntrack finds stale connection tracking entries, for the probe
	// of that name; nil when it is turned off.
	StaleConntrack func(context.Context) ([]conntrack.Stale, error)
	// Unanswered lists the agent's own checks without an answer, for
	// AgentChecks.
	Unanswered func() []Unanswered
}

// firstExisting returns the first of paths that exists under root.
func firstExisting(root string, paths []string) string {
	for _, p := range paths {
		if _, err := os.Stat(filepath.Join(root, p)); err == nil {
			return p
		}
	}
	return ""
}

// Result of one probe.
type Result map[string]any

func (r Result) fail(err error) {
	r["ok"] = false
	r["error"] = err.Error()
}

// Known reports whether this agent has the probe p. A Check from a newer
// release can name a probe that an agent of an older one does not have.
func Known(p kur8iov1alpha1.NodeProbe) bool {
	switch p {
	case kur8iov1alpha1.ProbeKubeletHealthz, kur8iov1alpha1.ProbeHTTP, kur8iov1alpha1.ProbeTCP,
		kur8iov1alpha1.ProbeDNS, kur8iov1alpha1.ProbeSystemdUnit, kur8iov1alpha1.ProbeContainerRuntime,
		kur8iov1alpha1.ProbeCNIConfig, kur8iov1alpha1.ProbeMemory, kur8iov1alpha1.ProbeAPIServerReadyz,
		kur8iov1alpha1.ProbeEtcd, kur8iov1alpha1.ProbeServiceProxy, kur8iov1alpha1.ProbeCertificates,
		kur8iov1alpha1.ProbeAPIServerFlowControl, kur8iov1alpha1.ProbeHostLocalIPAM, kur8iov1alpha1.ProbeVolumeMounts,
		kur8iov1alpha1.ProbeVolumeStats, kur8iov1alpha1.ProbeNodeFilesystems, kur8iov1alpha1.ProbeContainerLogs,
		kur8iov1alpha1.ProbeKernelLimits, kur8iov1alpha1.ProbeTimeSync, kur8iov1alpha1.ProbeCPUThrottling,
		kur8iov1alpha1.ProbeNodeNetwork, kur8iov1alpha1.ProbeStaleConntrack, kur8iov1alpha1.ProbeAPIServerStorage,
		kur8iov1alpha1.ProbeAgentChecks:
		return true
	}
	return false
}

// Run runs the probe a NodeSource names.
func Run(ctx context.Context, env *Env, src *kur8iov1alpha1.NodeSource) Result {
	timeout := src.Timeout.Duration
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	r := Result{"ok": true, "error": ""}
	switch src.Probe {
	case kur8iov1alpha1.ProbeKubeletHealthz:
		u := env.KubeletHealthzURL
		if u == "" {
			u = DefaultKubeletHealthzURL
		}
		httpGet(ctx, u, r)
		if r["ok"] == true && strings.TrimSpace(r["body"].(string)) != "ok" {
			r.fail(fmt.Errorf("healthz answered %q", r["body"]))
		}
	case kur8iov1alpha1.ProbeHTTP:
		httpGet(ctx, src.URL, r)
	case kur8iov1alpha1.ProbeTCP:
		tcp(ctx, src.Address, r)
	case kur8iov1alpha1.ProbeDNS:
		dns(ctx, src.DNSName, src.DNSServer, r)
	case kur8iov1alpha1.ProbeSystemdUnit:
		unit(ctx, env.Units, src.Unit, r)
	case kur8iov1alpha1.ProbeContainerRuntime:
		criRuntime(ctx, env, r)
	case kur8iov1alpha1.ProbeCNIConfig:
		cniConfig(env, r)
	case kur8iov1alpha1.ProbeMemory:
		memory(env, r)
	case kur8iov1alpha1.ProbeAPIServerReadyz:
		apiServerReadyz(ctx, env, r)
	case kur8iov1alpha1.ProbeEtcd:
		etcd(ctx, env, r)
	case kur8iov1alpha1.ProbeHostLocalIPAM:
		hostLocalIPAM(ctx, env, time.Now(), r)
	case kur8iov1alpha1.ProbeServiceProxy:
		serviceProxy(ctx, env, r)
	case kur8iov1alpha1.ProbeCertificates:
		certificates(env, time.Now(), r)
	case kur8iov1alpha1.ProbeAPIServerFlowControl:
		apiServerFlowControl(ctx, env, time.Now(), r)
	case kur8iov1alpha1.ProbeVolumeMounts:
		volumeMounts(env, r)
	case kur8iov1alpha1.ProbeVolumeStats:
		volumeStats(ctx, env, time.Now(), r)
	case kur8iov1alpha1.ProbeNodeFilesystems:
		nodeFilesystems(ctx, env, time.Now(), r)
	case kur8iov1alpha1.ProbeContainerLogs:
		containerLogs(env, r)
	case kur8iov1alpha1.ProbeKernelLimits:
		kernelLimits(ctx, env, r)
	case kur8iov1alpha1.ProbeTimeSync:
		timeSync(ctx, env, r)
	case kur8iov1alpha1.ProbeCPUThrottling:
		cpuThrottling(ctx, env, time.Now(), r)
	case kur8iov1alpha1.ProbeNodeNetwork:
		nodeNetwork(ctx, env, r)
	case kur8iov1alpha1.ProbeStaleConntrack:
		staleConntrack(ctx, env, r)
	case kur8iov1alpha1.ProbeAPIServerStorage:
		apiServerStorage(ctx, env, r)
	case kur8iov1alpha1.ProbeAgentChecks:
		agentChecks(env, r)
	default:
		r.fail(fmt.Errorf("unknown probe %q", src.Probe))
	}
	r["latencyMs"] = time.Since(start).Milliseconds()
	return r
}

// httpGet adds statusCode and body (cut to 256 bytes). ok means a 2xx.
func httpGet(ctx context.Context, url string, r Result) {
	r["statusCode"] = int64(0)
	r["body"] = ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		r.fail(err)
		return
	}
	// No proxy and no shared connections: the probe sees the endpoint as it
	// is now.
	client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		r.fail(err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	r["statusCode"] = int64(resp.StatusCode)
	r["body"] = string(body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		r.fail(fmt.Errorf("status %d", resp.StatusCode))
	}
}

func tcp(ctx context.Context, address string, r Result) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		r.fail(err)
		return
	}
	_ = conn.Close()
}

// dns adds addresses. ok means the name resolved to at least one address.
func dns(ctx context.Context, name, server string, r Result) {
	r["addresses"] = []string{}
	res := &net.Resolver{PreferGo: true}
	if server != "" {
		res.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, server)
		}
	}
	addrs, err := res.LookupHost(ctx, name)
	if err != nil {
		r.fail(err)
		return
	}
	slices.Sort(addrs)
	r["addresses"] = addrs
}

// unit adds loadState, activeState and subState. ok means active.
func unit(ctx context.Context, units systemd.Units, name string, r Result) {
	r["loadState"], r["activeState"], r["subState"] = "", "", ""
	if units == nil {
		r.fail(errors.New("systemd is not available"))
		return
	}
	st, err := units.State(ctx, name)
	if err != nil {
		r.fail(err)
		return
	}
	r["loadState"], r["activeState"], r["subState"] = st.LoadState, st.ActiveState, st.SubState
	switch {
	case st.LoadState != "loaded":
		r.fail(fmt.Errorf("unit %s is %s", name, st.LoadState))
	case st.ActiveState != "active":
		r.fail(fmt.Errorf("unit %s is %s (%s)", name, st.ActiveState, st.SubState))
	}
}

// criRuntime asks the container runtime over CRI. It adds socket, runtimeName,
// runtimeVersion, runtimeReady and networkReady. ok means RuntimeReady;
// networkReady (the runtime's view of CNI) is left to the expression.
func criRuntime(ctx context.Context, env *Env, r Result) {
	r["socket"], r["runtimeName"], r["runtimeVersion"] = "", "", ""
	r["runtimeReady"], r["networkReady"] = false, false
	sock := ""
	for _, s := range env.Distro.CRISockets {
		if _, err := os.Stat(filepath.Join(env.HostRoot, s)); err == nil {
			sock = s
			break
		}
	}
	if sock == "" {
		r.fail(fmt.Errorf("no CRI socket at %s", strings.Join(env.Distro.CRISockets, ", ")))
		return
	}
	r["socket"] = sock
	conn, err := grpc.NewClient("unix://"+filepath.Join(env.HostRoot, sock),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		r.fail(err)
		return
	}
	defer func() { _ = conn.Close() }()
	rs := runtimeapi.NewRuntimeServiceClient(conn)
	if v, err := rs.Version(ctx, &runtimeapi.VersionRequest{}); err == nil {
		r["runtimeName"], r["runtimeVersion"] = v.GetRuntimeName(), v.GetRuntimeVersion()
	}
	st, err := rs.Status(ctx, &runtimeapi.StatusRequest{})
	if err != nil {
		r.fail(fmt.Errorf("CRI status: %w", err))
		return
	}
	for _, c := range st.GetStatus().GetConditions() {
		switch c.GetType() {
		case runtimeapi.RuntimeReady:
			r["runtimeReady"] = c.GetStatus()
		case runtimeapi.NetworkReady:
			r["networkReady"] = c.GetStatus()
		}
	}
	if r["runtimeReady"] != true {
		r.fail(errors.New("the runtime is not ready"))
	}
}

// cniConfig reads the CNI configuration directory. It adds dir, files, name
// and plugins (the plugin types of the file in use). The runtime uses the
// first file in name order of the first directory that has one. ok means
// that file parses and names at least one plugin.
func cniConfig(env *Env, r Result) {
	r["dir"], r["name"] = "", ""
	r["files"], r["plugins"] = []string{}, []string{}
	for _, dir := range env.Distro.CNIConfDirs {
		entries, err := os.ReadDir(filepath.Join(env.HostRoot, dir))
		if err != nil {
			continue
		}
		var files []string
		for _, e := range entries {
			switch filepath.Ext(e.Name()) {
			case ".conf", ".conflist", ".json":
				if !e.IsDir() {
					files = append(files, e.Name())
				}
			}
		}
		if len(files) == 0 {
			continue
		}
		slices.Sort(files)
		r["dir"], r["files"] = dir, files
		data, err := os.ReadFile(filepath.Join(env.HostRoot, dir, files[0]))
		if err != nil {
			r.fail(err)
			return
		}
		var conf struct {
			Name    string `json:"name"`
			Type    string `json:"type"`
			Plugins []struct {
				Type string `json:"type"`
			} `json:"plugins"`
		}
		if err := json.Unmarshal(data, &conf); err != nil {
			r.fail(fmt.Errorf("%s: %w", files[0], err))
			return
		}
		plugins := []string{}
		if conf.Type != "" {
			plugins = append(plugins, conf.Type)
		}
		for _, p := range conf.Plugins {
			plugins = append(plugins, p.Type)
		}
		r["name"], r["plugins"] = conf.Name, plugins
		if len(plugins) == 0 {
			r.fail(fmt.Errorf("%s names no plugin", files[0]))
		}
		return
	}
	r.fail(fmt.Errorf("no CNI configuration in %s", strings.Join(env.Distro.CNIConfDirs, ", ")))
}
