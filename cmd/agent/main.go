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
	"context"
	"errors"
	"flag"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"time"

	_ "k8s.io/client-go/plugin/pkg/client/auth"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	crmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent"
	"github.com/mnorrsken/kur8io/internal/agent/conntrack"
	"github.com/mnorrsken/kur8io/internal/agent/distro"
	"github.com/mnorrsken/kur8io/internal/agent/journal"
	"github.com/mnorrsken/kur8io/internal/agent/mesh"
	"github.com/mnorrsken/kur8io/internal/agent/nodeops"
	"github.com/mnorrsken/kur8io/internal/agent/probe"
	"github.com/mnorrsken/kur8io/internal/agent/store"
	"github.com/mnorrsken/kur8io/internal/agent/systemd"
	"github.com/mnorrsken/kur8io/internal/agent/watchdog"
	"github.com/mnorrsken/kur8io/internal/apiserver"
	"github.com/mnorrsken/kur8io/internal/engine"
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

	if wdf.device != "" {
		wd, err := watchdog.Open(wdf.device, wdf.timeout, nodeops.InContainer(hostRoot), runner.Heartbeat,
			log.WithName("watchdog"))
		if err != nil {
			// The agent still works without it.
			log.Error(err, "No watchdog")
			_ = j.Append(journal.Entry{Kind: journal.KindStart, Message: "no watchdog: " + err.Error()})
		} else {
			log.Info("Watchdog armed", "device", wdf.device, "timeout", wd.Timeout())
			ops.BeforeReboot = wd.Stop
			go wd.Run(ctx)
		}
	}
	go func() { _ = runner.Run(ctx) }()
	go ops.WatchImages(ctrl.LoggerInto(ctx, log))
	return a.RunAPI(ctx)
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
