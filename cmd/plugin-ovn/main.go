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
// loopback address, and serves its probe on /run/kur8io/plugins/ovn.sock for
// the node agent. It needs no API access.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/mnorrsken/kur8io/internal/plugins/ovn"
	"github.com/mnorrsken/kur8io/internal/version"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

func main() {
	dir := flag.String("socket-dir", sdk.DefaultSocketDir, "directory of the plugin sockets")
	ovnkube := flag.String("ovnkube-metrics", ovn.DefaultOVNKubeAddress, "host:port of ovnkube's own metrics")
	daemons := flag.String("ovn-metrics", ovn.DefaultOVNAddress, "host:port of the OVN daemons' metrics")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	p := &ovn.Plugin{OVNKubeAddress: *ovnkube, OVNAddress: *daemons}
	log.Info("Serving", "plugin", ovn.Name, "version", version.Version, "dir", *dir)
	if err := sdk.Serve(ctx, p.SDK(version.Version), *dir); err != nil {
		log.Error("Serving", "error", err)
		os.Exit(1)
	}
}
