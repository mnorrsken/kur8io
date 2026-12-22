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

// Command plugin-ceph is Kuratio's Rook-Ceph plugin, a cluster plugin: it
// runs as a DaemonSet on the control-plane nodes and serves its probes on
// /run/kur8io/cluster-plugins/ceph.sock for the controller. It reads the
// CephCluster, the daemons' pods and the Ceph mgr's metrics, and deletes a
// crashed daemon's pod. It has no Ceph key.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/go-logr/logr"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/mnorrsken/kur8io/internal/apiserver"
	"github.com/mnorrsken/kur8io/internal/plugins/ceph"
	"github.com/mnorrsken/kur8io/internal/version"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

func main() {
	dir := flag.String("socket-dir", sdk.ClusterSocketDir, "directory of the cluster plugin sockets")
	gid := flag.Int("socket-group", 65532, "group that may call the plugin: the controller's")
	namespace := flag.String("namespace", ceph.DefaultNamespace, "namespace of the Rook-Ceph cluster")
	endpoints := flag.String("api-endpoints", "",
		"API server endpoints (host:port, comma-separated) tried in order instead of the kubernetes Service. "+
			"\"local\" stands for the API server on this node (127.0.0.1:6443). Empty uses the in-cluster config.")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	p, err := newPlugin(*namespace, *endpoints, log)
	if err != nil {
		log.Error("Making the API client", "error", err)
		os.Exit(1)
	}
	log.Info("Serving", "plugin", ceph.Name, "version", version.Version, "dir", *dir, "namespace", *namespace)
	if err := sdk.ServeGroup(ctx, p.SDK(version.Version), *dir, *gid); err != nil {
		log.Error("Serving", "error", err)
		os.Exit(1)
	}
}

// newPlugin talks to the API servers directly, so the plugin works with
// kube-proxy down.
func newPlugin(namespace, endpoints string, log *slog.Logger) (*ceph.Plugin, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, err
	}
	cfg.Timeout = ceph.Timeout
	eps, err := apiserver.Parse(endpoints, []string{"127.0.0.1:6443"})
	if err != nil {
		return nil, err
	}
	if len(eps) > 0 {
		cfg = apiserver.Config(cfg, &apiserver.Dialer{Endpoints: eps, Log: logr.FromSlogHandler(log.Handler())})
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &ceph.Plugin{Namespace: namespace, Kube: kube, Dynamic: dyn}, nil
}
