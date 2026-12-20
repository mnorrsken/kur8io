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

package controller

import (
	"context"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/pluginclient"
)

// pluginScanInterval is how often a controller replica looks for cluster
// plugin sockets.
const pluginScanInterval = 30 * time.Second

// ClusterPluginReporter writes the cluster plugins found on this replica's
// node to the Policy's status.plugins, with server-side apply as the field
// manager kur8io-controller/<node>. Every replica runs it, leader or not:
// the leader can move to any of them, and the status shows where the
// plugin is missing.
type ClusterPluginReporter struct {
	Client   client.Client
	Plugins  *pluginclient.Registry
	NodeName string
	// Interval between scans; zero means pluginScanInterval.
	Interval time.Duration
}

// NeedLeaderElection is false: every replica reports its own node.
func (p *ClusterPluginReporter) NeedLeaderElection() bool { return false }

// Start scans until ctx ends, writing only when something changed.
func (p *ClusterPluginReporter) Start(ctx context.Context) error {
	log := logf.FromContext(ctx).WithName("cluster-plugins")
	interval := p.Interval
	if interval <= 0 {
		interval = pluginScanInterval
	}
	var last []kur8iov1alpha1.PluginStatus
	written := false
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		pol, err := getPolicy(ctx, p.Client)
		if err != nil {
			log.Error(err, "Reading the Policy")
		}
		if pol != nil {
			found := p.Plugins.Scan(ctx, pol)
			if !written || !equality.Semantic.DeepEqual(found, last) {
				if err := p.apply(ctx, found); err != nil {
					log.Error(err, "Writing the cluster plugins found to the Policy status")
				} else {
					last, written = found, true
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (p *ClusterPluginReporter) apply(ctx context.Context, found []kur8iov1alpha1.PluginStatus) error {
	entries := make([]any, 0, len(found))
	for i := range found {
		u, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&found[i])
		if err != nil {
			return err
		}
		entries = append(entries, u)
	}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": kur8iov1alpha1.GroupVersion.String(),
		"kind":       "Policy",
		"metadata":   map[string]any{fieldName: kur8iov1alpha1.PolicyName},
		"status":     map[string]any{"plugins": entries},
	}}
	return p.Client.Status().Apply(ctx, client.ApplyConfigurationFromUnstructured(u),
		client.FieldOwner("kur8io-controller/"+p.NodeName), client.ForceOwnership)
}
