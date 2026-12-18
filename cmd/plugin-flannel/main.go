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

// Command plugin-flannel is Kuratio's Flannel plugin. It runs as a DaemonSet
// on the host network and serves its probes on
// /run/kur8io/plugins/flannel.sock for the node agent.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/mnorrsken/kur8io/internal/plugins/flannel"
	"github.com/mnorrsken/kur8io/internal/version"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

func main() {
	dir := flag.String("socket-dir", sdk.DefaultSocketDir, "directory of the plugin sockets")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	p := &flannel.Plugin{}
	if cfg, err := rest.InClusterConfig(); err != nil {
		log.Warn("No API access; routes are not checked", "error", err)
	} else {
		cfg.Timeout = 5 * time.Second
		cs, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			log.Error("Making the API client", "error", err)
			os.Exit(1)
		}
		p.Nodes = func(ctx context.Context) ([]corev1.Node, error) {
			list, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{ResourceVersion: "0"})
			if err != nil {
				return nil, err
			}
			return list.Items, nil
		}
	}
	log.Info("Serving", "plugin", flannel.Name, "version", version.Version, "dir", *dir)
	if err := sdk.Serve(ctx, p.SDK(version.Version), *dir); err != nil {
		log.Error("Serving", "error", err)
		os.Exit(1)
	}
}
