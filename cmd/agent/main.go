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
	"net/http"
	"os"
	"time"

	_ "k8s.io/client-go/plugin/pkg/client/auth"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent"
	"github.com/mnorrsken/kur8io/internal/agent/distro"
	"github.com/mnorrsken/kur8io/internal/agent/journal"
	"github.com/mnorrsken/kur8io/internal/agent/probe"
	"github.com/mnorrsken/kur8io/internal/agent/store"
	"github.com/mnorrsken/kur8io/internal/agent/systemd"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/version"
)

func main() {
	var (
		nodeName     string
		stateDir     string
		hostRoot     string
		distribution string
		healthAddr   string
	)
	flag.StringVar(&nodeName, "node-name", os.Getenv("NODE_NAME"), "The node this agent runs on.")
	flag.StringVar(&stateDir, "state-dir", "/var/lib/kur8io", "Directory for the journal and the snapshot.")
	flag.StringVar(&hostRoot, "host-root", "/host", "Where the host's directories are mounted.")
	flag.StringVar(&distribution, "distribution", distro.Auto,
		"Kubernetes distribution: kubeadm, k3s or auto (from the Node object).")
	flag.StringVar(&healthAddr, "health-probe-bind-address", ":8082", "Address of /healthz and /readyz.")
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	log := ctrl.Log.WithName("agent")

	if err := run(nodeName, stateDir, hostRoot, distribution, healthAddr); err != nil {
		log.Error(err, "Agent failed")
		os.Exit(1)
	}
}

func run(nodeName, stateDir, hostRoot, distribution, healthAddr string) error {
	log := ctrl.Log.WithName("agent")
	if nodeName == "" {
		return errors.New("--node-name or NODE_NAME is required")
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
	cfg := ctrl.GetConfigOrDie()

	d, err := resolveDistribution(ctx, distribution, st, cfg, scheme, nodeName)
	if err != nil {
		return err
	}
	log.Info("Distribution", "name", d.Name)

	eng, err := engine.New()
	if err != nil {
		return err
	}
	units := &systemd.Client{}
	defer func() { _ = units.Close() }()
	clk := clock.RealClock{}
	runner := &agent.Runner{
		NodeName: nodeName,
		Store:    st,
		Engine:   eng,
		Env:      &probe.Env{HostRoot: hostRoot, Distro: d, Units: units},
		Journal:  j,
		Clock:    clk,
	}
	a := &agent.Agent{
		NodeName: nodeName,
		Scheme:   scheme,
		Config:   cfg,
		Store:    st,
		Journal:  j,
		Runner:   runner,
		Executor: &agent.Executor{NodeName: nodeName, Distro: d, Units: units, Journal: j, Clock: clk},
	}

	health := &http.Server{Addr: healthAddr, Handler: a.HealthHandler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := health.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error(err, "Health server stopped")
		}
	}()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = health.Shutdown(sctx)
	}()

	go func() { _ = runner.Run(ctx) }()
	return a.RunAPI(ctx)
}

// resolveDistribution uses the flag, else the node in the snapshot, else asks
// the API server for the node, retrying until it answers.
func resolveDistribution(ctx context.Context, name string, st *store.Store, cfg *rest.Config,
	scheme *runtime.Scheme, nodeName string) (distro.Distribution, error) {
	if name != distro.Auto {
		return distro.Get(name)
	}
	if n := st.Get().Node; n != nil {
		return distro.Get(distro.Detect(n))
	}
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return distro.Distribution{}, fmt.Errorf("creating client: %w", err)
	}
	wait := 5 * time.Second
	for {
		var n corev1.Node
		err := c.Get(ctx, client.ObjectKey{Name: nodeName}, &n)
		if err == nil {
			_ = st.SetNode(&n)
			return distro.Get(distro.Detect(&n))
		}
		ctrl.Log.WithName("agent").Error(err, "Cannot read the node to detect the distribution; retrying")
		select {
		case <-ctx.Done():
			return distro.Distribution{}, ctx.Err()
		case <-time.After(wait):
		}
		wait = min(wait*2, 2*time.Minute)
	}
}
