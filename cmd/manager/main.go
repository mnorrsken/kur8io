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

package main

import (
	"crypto/tls"
	"flag"
	"os"
	"strings"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	crmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/actions"
	"github.com/mnorrsken/kur8io/internal/apiserver"
	"github.com/mnorrsken/kur8io/internal/bundle"
	"github.com/mnorrsken/kur8io/internal/controller"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/fence"
	"github.com/mnorrsken/kur8io/internal/metrics"
	"github.com/mnorrsken/kur8io/internal/notify"
	"github.com/mnorrsken/kur8io/internal/pluginclient"
	"github.com/mnorrsken/kur8io/internal/version"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
	// +kubebuilder:scaffold:imports
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(kur8iov1alpha1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme
}

// nolint:gocyclo
func main() {
	var metricsAddr string
	var metricsCertPath, metricsCertName, metricsCertKey string
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var apiEndpoints string
	var nodeAgent bool
	var fencing bool
	var namespace string
	var nodeName, clusterPluginDir string
	var tlsOpts []func(*tls.Config)
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP, or leave as 0 to disable the metrics service.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
	flag.StringVar(&metricsCertPath, "metrics-cert-path", "",
		"The directory that contains the metrics server certificate.")
	flag.StringVar(&metricsCertName, "metrics-cert-name", "tls.crt", "The name of the metrics server certificate file.")
	flag.StringVar(&metricsCertKey, "metrics-cert-key", "tls.key", "The name of the metrics server key file.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics server")
	flag.StringVar(&namespace, "namespace", ownNamespace(),
		"Kuratio's namespace, where the notification webhook Secret is read.")
	flag.StringVar(&nodeName, "node-name", os.Getenv("NODE_NAME"),
		"The node this replica runs on, where it calls the cluster plugins. Empty calls none.")
	flag.StringVar(&clusterPluginDir, "cluster-plugin-dir", sdk.ClusterSocketDir,
		"The directory of the cluster plugins' sockets on the node.")
	flag.BoolVar(&fencing, "fencing", false,
		"Watch the node agents' Leases, to prove that a node's watchdog has reset it. The agents need --fencing too.")
	flag.BoolVar(&nodeAgent, "node-agent", true,
		"Whether the node agent is installed. Without it no repair that needs the agent is proposed or run.")
	flag.StringVar(&apiEndpoints, "api-endpoints", "",
		"API server endpoints (host:port, comma-separated) tried in order instead of the kubernetes Service. "+
			"\"local\" stands for the API server on this node (127.0.0.1:6443). Empty uses the in-cluster config.")
	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	setupLog.Info("Starting kur8io manager", "version", version.String())

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancellation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("Disabling HTTP/2")
		c.NextProtos = []string{"http/1.1"}
	}

	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	// Kuratio serves no admission webhooks: a webhook that fails closed is one
	// of the faults it repairs, so it must not depend on one itself.

	// Metrics endpoint is enabled in 'config/default/kustomization.yaml'. The Metrics options configure the server.
	// More info:
	// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.25.0/pkg/metrics/server
	// - https://book.kubebuilder.io/reference/metrics.html
	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}

	if secureMetrics {
		// FilterProvider is used to protect the metrics endpoint with authn/authz.
		// These configurations ensure that only authorized users and service accounts
		// can access the metrics endpoint. The RBAC are configured in 'config/rbac/kustomization.yaml'. More info:
		// https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.25.0/pkg/metrics/filters#WithAuthenticationAndAuthorization
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	// If the certificate is not specified, controller-runtime will automatically
	// generate self-signed certificates for the metrics server. While convenient for development and testing,
	// this setup is not recommended for production.
	//
	// TODO(user): If you enable certManager, uncomment the following lines:
	// - [METRICS-WITH-CERTS] at config/default/kustomization.yaml to generate and use certificates
	// managed by cert-manager for the metrics server.
	// - [PROMETHEUS-WITH-CERTS] at config/prometheus/kustomization.yaml for TLS certification.
	if len(metricsCertPath) > 0 {
		setupLog.Info("Initializing metrics certificate watcher using provided certificates",
			"metrics-cert-path", metricsCertPath, "metrics-cert-name", metricsCertName, "metrics-cert-key", metricsCertKey)

		metricsServerOptions.CertDir = metricsCertPath
		metricsServerOptions.CertName = metricsCertName
		metricsServerOptions.KeyName = metricsCertKey
	}

	// Talk to the API server directly, so the controller works with
	// kube-proxy or the CNI down.
	cfg := ctrl.GetConfigOrDie()
	eps, err := apiserver.Parse(apiEndpoints, []string{"127.0.0.1:6443"})
	if err != nil {
		setupLog.Error(err, "Invalid --api-endpoints")
		os.Exit(1)
	}
	if len(eps) > 0 {
		setupLog.Info("Using API server endpoints", "endpoints", eps)
		cfg = apiserver.Config(cfg, &apiserver.Dialer{Endpoints: eps, Log: setupLog})
	}

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsServerOptions,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "2bbcaf76.nlforge.se",
		// LeaderElectionReleaseOnCancel defines if the leader should step down voluntarily
		// when the Manager ends. This requires the binary to immediately end when the
		// Manager is stopped, otherwise, this setting is unsafe. Setting this significantly
		// speeds up voluntary leader transitions as the new leader don't have to wait
		// LeaseDuration time first.
		//
		// In the default scaffold provided, the program ends immediately after
		// the manager stops, so would be fine to enable this option. However,
		// if you are doing or is intended to do any operation such as perform cleanups
		// after the manager stops then its usage might be unsafe.
		// LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		setupLog.Error(err, "Failed to start manager")
		os.Exit(1)
	}

	eng, err := engine.New()
	if err != nil {
		setupLog.Error(err, "Failed to build the CEL engine")
		os.Exit(1)
	}
	clk := clock.RealClock{}
	recorder := mgr.GetEventRecorder("kur8io")

	// Kuratio's gauges, served on the same /metrics endpoint. Only the leader
	// reports them.
	crmetrics.Registry.MustRegister(&metrics.State{
		Reader: mgr.GetClient(),
		Leader: func() bool {
			select {
			case <-mgr.Elected():
				return true
			default:
				return false
			}
		},
	})

	// Cluster plugins, such as a storage backend's, on this replica's node.
	var clusterPlugins *pluginclient.Registry
	if nodeName != "" {
		clusterPlugins = &pluginclient.Registry{Dir: clusterPluginDir, NodeName: nodeName,
			Scope: kur8iov1alpha1.PluginScopeCluster}
		defer clusterPlugins.Close()
		if err := mgr.Add(&controller.ClusterPluginReporter{Client: mgr.GetClient(), Plugins: clusterPlugins,
			NodeName: nodeName, APIReader: mgr.GetAPIReader(), Namespace: namespace, Elected: mgr.Elected()}); err != nil {
			setupLog.Error(err, "Failed to add the cluster plugin reporter")
			os.Exit(1)
		}
	}

	if err := (&controller.CheckReconciler{
		Client:     mgr.GetClient(),
		Scheme:     mgr.GetScheme(),
		APIReader:  mgr.GetAPIReader(),
		RESTMapper: mgr.GetRESTMapper(),
		Engine:     eng,
		Clock:      clk,
		Recorder:   recorder,
		Namespace:  namespace,
		Plugins:    clusterPlugins,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "check")
		os.Exit(1)
	}
	if err := (&controller.RunbookReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Engine:   eng,
		Recorder: recorder,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "runbook")
		os.Exit(1)
	}
	if err := (&controller.IncidentReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Scheme:    mgr.GetScheme(),
		Engine:    eng,
		Clock:     clk,
		Recorder:  recorder,
		NoAgent:   !nodeAgent,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "incident")
		os.Exit(1)
	}
	executor := &actions.Executor{Client: mgr.GetClient(), Reader: mgr.GetAPIReader()}
	if fencing {
		tracker := &fence.Tracker{Reader: mgr.GetAPIReader(), Namespace: namespace, Clock: clk}
		if err := mgr.Add(tracker); err != nil {
			setupLog.Error(err, "Failed to add the fence tracker")
			os.Exit(1)
		}
		executor.Fence = tracker
	}
	if err := (&controller.RemediationReconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		APIReader: mgr.GetAPIReader(),
		Engine:    eng,
		Actions:   executor,
		Clock:     clk,
		Recorder:  recorder,
		Plugins:   clusterPlugins,
		NoAgent:   !nodeAgent,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "remediation")
		os.Exit(1)
	}
	if err := (&controller.NotificationReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Clock:     clk,
		Recorder:  recorder,
		Namespace: namespace,
		Sender:    &notify.Sender{Client: notify.NewHTTPClient(mgr.GetAPIReader())},
		Collector: &bundle.Collector{Reader: mgr.GetAPIReader()},
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "notification")
		os.Exit(1)
	}
	if err := (&controller.IncidentGroupReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Clock:     clk,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "incidentgroup")
		os.Exit(1)
	}
	if err := mgr.Add(&controller.NodeResults{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Clock:     clk,
	}); err != nil {
		setupLog.Error(err, "Failed to add the results of the nodes")
		os.Exit(1)
	}
	if err := (&controller.PolicyReconciler{
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Clock:    clk,
		Recorder: recorder,
		NoAgent:  !nodeAgent,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "policy")
		os.Exit(1)
	}
	// +kubebuilder:scaffold:builder

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("Starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "Failed to run manager")
		os.Exit(1)
	}
}

// ownNamespace is the namespace of the pod's ServiceAccount, or
// kur8io-system outside a cluster.
func ownNamespace() string {
	b, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace")
	if ns := strings.TrimSpace(string(b)); err == nil && ns != "" {
		return ns
	}
	return "kur8io-system"
}
