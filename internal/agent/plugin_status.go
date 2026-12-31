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

package agent

import (
	"context"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// pluginScanInterval is how often the agent looks for plugin sockets.
const pluginScanInterval = 30 * time.Second

// reportPlugins looks for plugin sockets and writes what it found to the
// Policy's status.plugins, with server-side apply as the field manager
// kur8io-agent/<node>: each agent owns its own node's entries, so the agents
// never overwrite each other. It writes only when something changed.
func (a *Agent) reportPlugins(ctx context.Context, c client.Client) error {
	log := logf.FromContext(ctx).WithName("plugins")
	var last []kur8iov1alpha1.PluginStatus
	written := false
	t := time.NewTicker(pluginScanInterval)
	defer t.Stop()
	for {
		if pol := a.Store.Get().Policy; pol != nil && a.Runner.Plugins != nil {
			found := a.Runner.Plugins.Scan(ctx, pol)
			if !written || !equality.Semantic.DeepEqual(found, last) {
				if err := a.applyPluginStatus(ctx, c, found); err != nil {
					log.Error(err, "Writing the plugins found to the Policy status")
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

func (a *Agent) applyPluginStatus(ctx context.Context, c client.Client, found []kur8iov1alpha1.PluginStatus) error {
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
		"kind":       "KuratioPolicy",
		"metadata":   map[string]any{"name": kur8iov1alpha1.PolicyName},
		"status":     map[string]any{"plugins": entries},
	}}
	return c.Status().Apply(ctx, client.ApplyConfigurationFromUnstructured(u),
		client.FieldOwner("kur8io-agent/"+a.NodeName), client.ForceOwnership)
}
