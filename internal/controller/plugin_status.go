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
	"cmp"
	"context"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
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

// controllerPods selects the controller's pods in its own namespace, as the
// chart labels them.
var controllerPods = client.MatchingLabels{"app.kubernetes.io/component": "controller"}

// ClusterPluginReporter writes the cluster plugins found on this replica's
// node to the Policy's status.plugins, with server-side apply as the field
// manager kur8io-controller/<node>. Every replica runs it, leader or not:
// the leader can move to any of them, and the status shows where the
// plugin is missing. The leader also removes the entries of nodes that no
// longer have a replica, which nobody else would update.
type ClusterPluginReporter struct {
	Client   client.Client
	Plugins  *pluginclient.Registry
	NodeName string
	// APIReader lists the controller's pods in Namespace, uncached: a cache
	// would hold every pod of the cluster.
	APIReader client.Reader
	Namespace string
	// Elected is closed once this replica is the leader.
	Elected <-chan struct{}
	// Interval between scans; zero means pluginScanInterval.
	Interval time.Duration
}

// NeedLeaderElection is false: every replica reports its own node.
func (p *ClusterPluginReporter) NeedLeaderElection() bool { return false }

// Start scans until ctx ends.
func (p *ClusterPluginReporter) Start(ctx context.Context) error {
	interval := p.Interval
	if interval <= 0 {
		interval = pluginScanInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		p.report(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// report scans once and writes only what differs from the Policy's status.
func (p *ClusterPluginReporter) report(ctx context.Context) {
	log := logf.FromContext(ctx).WithName("cluster-plugins")
	pol, err := getPolicy(ctx, p.Client)
	if err != nil {
		log.Error(err, "Reading the Policy")
	}
	if pol == nil {
		return
	}
	byNode := map[string][]kur8iov1alpha1.PluginStatus{}
	for _, st := range pol.Status.Plugins {
		if st.Scope == kur8iov1alpha1.PluginScopeCluster {
			byNode[st.Node] = append(byNode[st.Node], st)
		}
	}
	// Compared with the status and not with what was written last: the leader
	// may have removed the entries while this replica was starting.
	written := byNode[p.NodeName]
	slices.SortFunc(written, func(a, b kur8iov1alpha1.PluginStatus) int { return cmp.Compare(a.Name, b.Name) })
	if found := p.Plugins.Scan(ctx, pol); !equality.Semantic.DeepEqual(found, written) {
		if err := p.apply(ctx, p.NodeName, found); err != nil {
			log.Error(err, "Writing the cluster plugins found to the Policy status")
		}
	}

	select {
	case <-p.Elected:
	default:
		return
	}
	delete(byNode, p.NodeName)
	if len(byNode) == 0 || p.Namespace == "" {
		return
	}
	replicas, err := p.replicaNodes(ctx)
	if err != nil {
		log.Error(err, "Listing the controller's pods")
		return
	}
	if !replicas[p.NodeName] {
		// Not even this replica is found: the pods have other labels.
		return
	}
	for node := range byNode {
		if replicas[node] {
			continue
		}
		if err := p.apply(ctx, node, nil); err != nil {
			log.Error(err, "Removing the cluster plugins of a node without a controller", "node", node)
			continue
		}
		log.Info("Removed the cluster plugins of a node without a controller", "node", node)
	}
}

// replicaNodes are the nodes that have a replica of the controller, running
// or about to.
func (p *ClusterPluginReporter) replicaNodes(ctx context.Context) (map[string]bool, error) {
	var pods corev1.PodList
	if err := p.APIReader.List(ctx, &pods, client.InNamespace(p.Namespace), controllerPods); err != nil {
		return nil, err
	}
	nodes := map[string]bool{}
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.DeletionTimestamp == nil && pod.Status.Phase != corev1.PodFailed && pod.Status.Phase != corev1.PodSucceeded {
			nodes[pod.Spec.NodeName] = true
		}
	}
	return nodes, nil
}

// apply makes found the cluster plugins of node in the status.
func (p *ClusterPluginReporter) apply(ctx context.Context, node string, found []kur8iov1alpha1.PluginStatus) error {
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
		"metadata":   map[string]any{fieldName: kur8iov1alpha1.PolicyName},
		"status":     map[string]any{"plugins": entries},
	}}
	return p.Client.Status().Apply(ctx, client.ApplyConfigurationFromUnstructured(u),
		client.FieldOwner("kur8io-controller/"+node), client.ForceOwnership)
}
