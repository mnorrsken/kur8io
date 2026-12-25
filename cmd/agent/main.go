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
*/ // Command agent is Kuratio's node agent. It runs as a DaemonSet on the host
// network: it probes its node, writes Incidents, and runs the node-side steps
// of Remediations for its node.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	_ "k8s.io/client-go/plugin/pkg/client/auth"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	crmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent"
	"github.com/mnorrsken/kur8io/internal/agent/conntrack"
	"github.com/mnorrsken/kur8io/internal/agent/distro"
	agentfence "github.com/mnorrsken/kur8io/internal/agent/fence"
	"github.com/mnorrsken/kur8io/internal/agent/journal"
	"github.com/mnorrsken/kur8io/internal/agent/mesh"
	"github.com/mnorrsken/kur8io/internal/agent/nodeops"
	"github.com/mnorrsken/kur8io/internal/agent/probe"
	"github.com/mnorrsken/kur8io/internal/agent/store"
	"github.com/mnorrsken/kur8io/internal/agent/systemd"
	"github.com/mnorrsken/kur8io/internal/agent/watchdog"
	"github.com/mnorrsken/kur8io/internal/apiserver"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/fence"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/pluginclient"
	"github.com/mnorrsken/kur8io/internal/version"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

func main() {
	var (
		nodeName     string
		stateDir     string
		hostRoot     string
		distribution string
		healthAddr   string
		metricsAddr  string
		apiEndpoints string
		meshPort     uint
		staleCT      bool
		wd           watchdogFlags
	)
	flag.StringVar(&nodeName, "node-name", os.Getenv("NODE_NAME"), "The node this agent runs on.")
	flag.StringVar(&stateDir, "state-dir", "/var/lib/kur8io", "Directory for the journal and the snapshot.")
	flag.StringVar(&hostRoot, "host-root", "/host", "Where the host's directories are mounted.")
	flag.StringVar(&distribution, "distribution", distro.Auto,
		"Kubernetes distribution: kubeadm, k3s or auto (from the Node object).")
	flag.StringVar(&healthAddr, "health-probe-bind-address", ":8082", "Address of /healthz and /readyz.")
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0",
		"Address of /metrics, plain HTTP on the host network. \"0\" turns it off.")
	flag.StringVar(&apiEndpoints, "api-endpoints", "",
		"API server endpoints (host:port, comma-separated) tried in order instead of the kubernetes Service. "+
			"\"local\" stands for the distribution's endpoints on this node. Empty uses the in-cluster config.")
	flag.UintVar(&meshPort, "node-network-port", 0,
		"UDP port on the node's address where the agents of the nodes test the network between them. 0 turns it off.")
	flag.BoolVar(&staleCT, "stale-conntrack", false,
		"Look for stale UDP connection tracking entries, and delete them for a runbook. Needs CAP_NET_ADMIN.")
	flag.StringVar(&wd.device, "watchdog-device", "",
		"Watchdog device the agent feeds while its probe loop runs, e.g. /dev/watchdog. Empty: no watchdog.")
	flag.DurationVar(&wd.timeout, "watchdog-timeout", 5*time.Minute,
		"How long the node may go without the agent before the watchdog reboots it.")
	flag.BoolVar(&wd.fencing, "fencing", false,
		"Stop feeding the watchdog when the node is cut off from the cluster, so the controller can prove that it "+
			"is off. Needs --watchdog-device and --node-network-port.")
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	log := ctrl.Log.WithName("agent")

	err := run(nodeName, stateDir, hostRoot, distribution, healthAddr, metricsAddr, apiEndpoints, meshPort, staleCT, wd)
	if err != nil {
		log.Error(err, "Agent failed")
		os.Exit(1)
	}
}

type watchdogFlags struct {
	device  string
	timeout time.Duration
	fencing bool
}

func run(nodeName, stateDir, hostRoot, distribution, healthAddr, metricsAddr, apiEndpoints string,
	meshPort uint, staleCT bool, wdf watchdogFlags) error {
	log := ctrl.Log.WithName("agent")
	if nodeName == "" {
		return errors.New("--node-name or NODE_NAME is required")
	}
	if meshPort > math.MaxUint16 {
		return fmt.Errorf("--node-network-port %d is not a port", meshPort)
	}
	if wdf.fencing && (wdf.device == "" || meshPort == 0) {
		return errors.New("--fencing needs --watchdog-device and --node-network-port")
	}
	log.Info("Starting kur8io agent", "version", version.String(), "node", nodeName)
	ctx := ctrl.SetupSignalHandler()

	j, err := journal.Open(stateDir, journal.DefaultMaxBytes)
	if err != nil {
		return err
	}
	defer func() { _ = j.Close() }()
	_ = j.Append(journal.Entry{Kind: journal.KindStart, Message: version.String()})

	st, err := store.Open(stateDir)
	if err != nil {
		if st == nil {
			return err
		}
		log.Error(err, "Ignoring the damaged snapshot")
	}

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(kur8iov1alpha1.AddToScheme(scheme))
	d, err := resolveDistribution(distribution, st, hostRoot)
	if err != nil {
		return err
	}
	log.Info("Distribution", "name", d.Name)

	cfg := ctrl.GetConfigOrDie()
	// In a pod, the in-cluster Host is the kubernetes Service's ClusterIP.
	service := apiserver.HostPort(cfg.Host)
	eps, err := apiserver.Parse(apiEndpoints, d.APIEndpoints)
	if err != nil {
		return err
	}
	var dialer *apiserver.Dialer
	if len(eps) > 0 {
		learned := st.Get().APIEndpoints
		log.Info("Using API server endpoints", "endpoints", eps, "learned", learned)
		dialer = &apiserver.Dialer{Endpoints: eps, Fallback: apiserver.HostPort(cfg.Host), Log: log}
		dialer.SetLearned(learned)
		cfg = apiserver.Config(cfg, dialer)
	}

	eng, err := engine.New()
	if err != nil {
		return err
	}
	units := &systemd.Client{PrivateSocket: filepath.Join(hostRoot, "run/systemd/private")}
	defer func() { _ = units.Close() }()
	clk := clock.RealClock{}
	ops := &nodeops.Ops{HostRoot: hostRoot, Distro: d, Units: units, OwnNamespace: os.Getenv("POD_NAMESPACE")}
	plugs := &pluginclient.Registry{Dir: filepath.Join(hostRoot, sdk.DefaultSocketDir), NodeName: nodeName}
	defer plugs.Close()
	runner := &agent.Runner{
		NodeName: nodeName,
		Store:    st,
		Engine:   eng,
		Env: &probe.Env{HostRoot: hostRoot, Distro: d, Units: units, ServiceAddress: service,
			Samples: probe.NewSamples()},
		Ops:     ops,
		Plugins: plugs,
		Journal: j,
		Clock:   clk,
	}
	if dialer != nil {
		runner.Env.DirectEndpoints = dialer.Direct
	}
	runner.Env.InfraNamespaces = func() []string {
		return incident.InfraNamespaces(st.Get().Policy, os.Getenv("POD_NAMESPACE"))
	}
	runner.Env.Unanswered = runner.Unanswered
	ops.ImageFilesystem = func(ctx context.Context) (used, inodes float64, err error) {
		return probe.ImageFilesystem(ctx, runner.Env)
	}
	a := &agent.Agent{
		NodeName: nodeName,
		Scheme:   scheme,
		Config:   cfg,
		Store:    st,
		Journal:  j,
		Runner:   runner,
		Executor: &agent.Executor{NodeName: nodeName, Ops: ops, Plugins: plugs, Journal: j, Clock: clk},
		Dialer:   dialer,
	}

	if meshPort != 0 {
		a.Mesh = &mesh.Mesh{Port: uint16(meshPort), Log: log.WithName("mesh")}
		runner.Env.Mesh = a.Mesh
	}
	if wdf.fencing {
		if a.Fence, err = newFence(nodeName, stateDir, hostRoot, cfg, a.Mesh); err != nil {
			// The rest of the agent still works. Not the watchdog: the Lease
			// may promise that nobody feeds it.
			log.Error(err, "No fencing and no watchdog")
			_ = j.Append(journal.Entry{Kind: journal.KindStart, Message: "no fencing and no watchdog: " + err.Error()})
			wdf.device = ""
		} else {
			a.Mesh.Quiet = a.Fence.Quiet
			a.Mesh.Seed(a.Fence.Nodes())
			go a.Fence.Run(ctx)
		}
	}
	if a.Mesh != nil {
		go a.Mesh.Serve(ctx)
	}

	if staleCT {
		a.Services = &agent.ServiceLookup{}
		table := &conntrack.Table{Lookup: a.Services.Lookup}
		runner.Env.StaleConntrack, ops.FlushConntrack = table.Stale, table.Flush
	}

	serve(ctx, "Health", &http.Server{Addr: healthAddr, Handler: a.HealthHandler(), ReadHeaderTimeout: 5 * time.Second})
	if metricsAddr != "0" {
		mux := http.NewServeMux()
		mux.Handle("/metrics", promhttp.HandlerFor(crmetrics.Registry, promhttp.HandlerOpts{}))
		serve(ctx, "Metrics", &http.Server{Addr: metricsAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second})
	}

	var wd atomic.Pointer[watchdog.Watchdog]
	ops.BeforeReboot = func() {
		if w := wd.Load(); w != nil {
			w.Stop()
		}
	}
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		if wdf.device != "" {
			runWatchdog(ctx, wdf, hostRoot, runner.Heartbeat, &wd, a.Fence, j)
		}
	}()
	// An orderly stop disarms the watchdog; wait for that.
	defer func() { <-watched }()
	go func() { _ = runner.Run(ctx) }()
	go ops.WatchImages(ctrl.LoggerInto(ctx, log))
	return a.RunAPI(ctx)
}

// newFence prepares fencing. The Lease's client gives up on a request long
// before the evidence of the last renewal is too old.
func newFence(nodeName, stateDir, hostRoot string, cfg *rest.Config, m *mesh.Mesh) (*agentfence.Fence, error) {
	leases, err := agentfence.NewLeases(cfg, os.Getenv("POD_NAMESPACE"))
	if err != nil {
		return nil, err
	}
	boot, err := os.ReadFile(filepath.Join(hostRoot, "proc/sys/kernel/random/boot_id"))
	if err != nil {
		return nil, fmt.Errorf("reading the boot ID: %w", err)
	}
	return agentfence.New(agentfence.Config{
		Node: nodeName, Pod: os.Getenv("POD_NAME"), PodUID: types.UID(os.Getenv("POD_UID")),
		Boot: strings.TrimSpace(string(boot)), StateDir: stateDir,
		Leases: leases, Asker: m, Log: ctrl.Log.WithName("agent").WithName("fence"),
	})
}

// runWatchdog opens the watchdog and feeds it until ctx ends. Without one the
// agent still works. With fencing it first waits until opening it is allowed.
func runWatchdog(ctx context.Context, wdf watchdogFlags, hostRoot string, alive func() time.Time,
	opened *atomic.Pointer[watchdog.Watchdog], f *agentfence.Fence, j *journal.Journal) {
	log := ctrl.Log.WithName("agent").WithName("watchdog")
	timeout := wdf.timeout
	for waiting := false; f != nil; waiting = true {
		t, ok := f.MayOpen()
		if ok {
			// One that runs already keeps the timeout that the Lease has.
			timeout = cmp.Or(t, timeout)
			break
		}
		if !waiting {
			log.Info("The watchdog runs from before; it is fed when this node reaches the cluster")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
	wd, err := watchdog.Open(wdf.device, timeout, nodeops.InContainer(hostRoot), alive, log)
	if err != nil {
		log.Error(err, "No watchdog")
		_ = j.Append(journal.Entry{Kind: journal.KindStart, Message: "no watchdog: " + err.Error()})
		return
	}
	log.Info("Watchdog armed", "device", wdf.device, "timeout", wd.Timeout())
	if f != nil {
		wd.Allow, wd.MayDisarm = f.MayFeed, f.MayDisarm
		got := wd.Timeout()
		switch {
		case !wd.Survives:
			log.Info("No fencing: this watchdog stops when the agent dies", "device", wdf.device)
			got = 0
		case got < fence.MinTimeout || got > fence.MaxTimeout:
			log.Info("No fencing: the watchdog's timeout is out of range", "timeout", got,
				"min", fence.MinTimeout, "max", fence.MaxTimeout)
			got = 0
		}
		f.Opened(got)
	}
	opened.Store(wd)
	wd.Run(ctx)
}

// serve runs srv until ctx ends.
func serve(ctx context.Context, name string, srv *http.Server) {
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			ctrl.Log.WithName("agent").Error(err, name+" server stopped")
		}
	}()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
}

// resolveDistribution uses the flag, else the node in the snapshot, else the
// host's files. It needs no API server, so the agent starts during an outage.
func resolveDistribution(name string, st *store.Store, hostRoot string) (distro.Distribution, error) {
	if name != distro.Auto {
		return distro.Get(name)
	}
	if n := st.Get().Node; n != nil {
		return distro.Get(distro.Detect(n))
	}
	return distro.Get(distro.DetectHost(hostRoot))
}
