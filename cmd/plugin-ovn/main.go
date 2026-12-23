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

// Command plugin-ovn is Kuratio's OVN-Kubernetes plugin. It runs as a
// DaemonSet on the host network, where it reads ovnkube-node's metrics on the
// loopback address and the node's northbound database, and serves its probes
// on /run/kur8io/plugins/ovn.sock for the node agent. It reads pods and
// EgressIPs from the API.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/mnorrsken/kur8io/internal/plugins/ovn"
	"github.com/mnorrsken/kur8io/internal/version"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

func main() {
	dir := flag.String("socket-dir", sdk.DefaultSocketDir, "directory of the plugin sockets")
	ovnkube := flag.String("ovnkube-metrics", ovn.DefaultOVNKubeAddress, "host:port of ovnkube's own metrics")
	daemons := flag.String("ovn-metrics", ovn.DefaultOVNAddress, "host:port of the OVN daemons' metrics")
	northbound := flag.String("northbound", ovn.DefaultNorthbound, "socket of the node's northbound database")
	multus := flag.String("multus", ovn.DefaultMultusSocket, "socket of the node's Multus daemon")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	p := &ovn.Plugin{OVNKubeAddress: *ovnkube, OVNAddress: *daemons, Node: os.Getenv("NODE_NAME"),
		Northbound: *northbound, MultusSocket: *multus, Recheck: 5 * time.Second}
	if cfg, err := rest.InClusterConfig(); err != nil {
		log.Warn("No API access; EgressIPs and ports are not checked", "error", err)
	} else {
		cfg.Timeout = 10 * time.Second
		if p.Dynamic, err = dynamic.NewForConfig(cfg); err == nil {
			// Smaller than JSON; only for the API's own kinds.
			cfg.ContentType = runtime.ContentTypeProtobuf
			p.Kube, err = kubernetes.NewForConfig(cfg)
		}
		if err != nil {
			log.Error("Making the API client", "error", err)
			os.Exit(1)
		}
	}
	log.Info("Serving", "plugin", ovn.Name, "version", version.Version, "dir", *dir)
	if err := sdk.Serve(ctx, p.SDK(version.Version), *dir); err != nil {
		log.Error("Serving", "error", err)
		os.Exit(1)
	}
}
