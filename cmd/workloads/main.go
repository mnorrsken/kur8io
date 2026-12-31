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

// Command workloads is Kuratio Workloads: Kuratio for the teams' own
// workloads. See internal/workloads.
package main

import (
	"crypto/tls"
	"flag"
	"os"
	"strings"

	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	crmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	workloadsv1alpha1 "github.com/mnorrsken/kur8io/api/workloads/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/metrics"
	"github.com/mnorrsken/kur8io/internal/version"
	"github.com/mnorrsken/kur8io/internal/workloads"
)

var setupLog = ctrl.Log.WithName("setup")

func main() {
	var metricsAddr, probeAddr, namespace string
	var leaderElect bool
	var qps float64
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address of the HTTPS metrics endpoint, or 0 for none.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address of the health endpoint.")
	flag.BoolVar(&leaderElect, "leader-elect", false, "Let only one replica work at a time.")
	flag.StringVar(&namespace, "namespace", ownNamespace(),
		"Kuratio Workloads' own namespace, with the shared Checks and Runbooks and the Policy named platform.")
	flag.Float64Var(&qps, "kube-api-qps", 50,
		"Requests per second to the API server at most. Every check reads every namespace that joined.")
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	setupLog.Info("Starting Kuratio Workloads", "version", version.String(), "namespace", namespace)

	if err := run(metricsAddr, probeAddr, namespace, leaderElect, float32(qps)); err != nil {
		setupLog.Error(err, "Kuratio Workloads stopped")
		os.Exit(1)
	}
}

func run(metricsAddr, probeAddr, namespace string, leaderElect bool, qps float32) error {
	scheme, err := workloads.Scheme()
	if err != nil {
		return err
	}
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return err
	}
	cfg.QPS, cfg.Burst = qps, int(2*qps)
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme: scheme,
		Cache:  workloads.Cache(namespace),
		Metrics: metricsserver.Options{BindAddress: metricsAddr, SecureServing: true,
			FilterProvider: filters.WithAuthenticationAndAuthorization,
			TLSOpts:        []func(*tls.Config){func(c *tls.Config) { c.NextProtos = []string{"http/1.1"} }}},
		HealthProbeBindAddress:  probeAddr,
		LeaderElection:          leaderElect,
		LeaderElectionID:        workloadsv1alpha1.GroupVersion.Group,
		LeaderElectionNamespace: namespace,
	})
	if err != nil {
		return err
	}
	crmetrics.Registry.MustRegister(&metrics.State{
		Reader:     mgr.GetClient(),
		PolicyName: workloadsv1alpha1.PlatformPolicyName,
		Leader: func() bool {
			select {
			case <-mgr.Elected():
				return true
			default:
				return false
			}
		},
	})
	if err := workloads.Setup(mgr, workloads.Options{Namespace: namespace, Clock: clock.RealClock{},
		Recorder: mgr.GetEventRecorder("kur8io-workloads")}); err != nil {
		return err
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return err
	}
	return mgr.Start(ctrl.SetupSignalHandler())
}

// ownNamespace is the namespace of the pod's ServiceAccount, or
// kur8io-workloads outside a cluster.
func ownNamespace() string {
	b, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace")
	if ns := strings.TrimSpace(string(b)); err == nil && ns != "" {
		return ns
	}
	return "kur8io-workloads"
}
