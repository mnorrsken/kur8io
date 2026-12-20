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
	"fmt"
	"maps"
	"time"

	corev1 "k8s.io/api/core/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/metrics"
)

const (
	// maxPluginTargets caps how many targets one cluster plugin probe may
	// name per run.
	maxPluginTargets = 256
	// kindPlugin is the target kind of a cluster plugin probe that names no
	// targets.
	kindPlugin = "Plugin"
	// EventPluginFailed is the reason of the Event for a cluster plugin
	// probe that failed.
	EventPluginFailed = "PluginFailed"
	// varResult and fieldName are a CEL variable and an object field.
	varResult = "result"
	fieldName = "name"
)

// clusterPlugin reports whether a check calls a plugin with scope Cluster,
// which the controller runs.
func clusterPlugin(src *kur8iov1alpha1.CheckSource) bool {
	return src.Type == kur8iov1alpha1.SourcePlugin && src.Plugin != nil &&
		src.Plugin.Scope == kur8iov1alpha1.PluginScopeCluster
}

// runPlugin calls the probe of a cluster plugin on this controller's node
// and writes the observations to incidents. A probe that fails says
// nothing about the targets: the run is an Error and the incidents stay as
// they are.
func (r *CheckReconciler) runPlugin(ctx context.Context, chk *kur8iov1alpha1.Check,
	now time.Time) (kur8iov1alpha1.CheckResult, error) {
	pol, err := getPolicy(ctx, r.Client)
	if err != nil {
		return kur8iov1alpha1.CheckError, err
	}
	src := chk.Spec.Source.Plugin
	if r.Plugins == nil {
		err = fmt.Errorf("this controller calls no cluster plugins")
	}
	var res map[string]any
	if err == nil {
		res, err = r.Plugins.Probe(ctx, pol, src)
	}
	if err != nil {
		metrics.CheckEvaluationErrors.WithLabelValues(chk.Name).Inc()
		if r.Recorder != nil {
			r.Recorder.Eventf(chk, nil, corev1.EventTypeWarning, EventPluginFailed, "Probe", "%s", cut(err.Error(), 512))
		}
		return kur8iov1alpha1.CheckError, nil
	}

	items, complete, err := pluginTargets(res, string(src.Plugin))
	if err != nil {
		metrics.CheckEvaluationErrors.WithLabelValues(chk.Name).Inc()
		if r.Recorder != nil {
			r.Recorder.Eventf(chk, nil, corev1.EventTypeWarning, EventPluginFailed, "Probe", "%s", cut(err.Error(), 512))
		}
		return kur8iov1alpha1.CheckError, nil
	}
	maint := incident.MaintenanceNames(pol)
	obs := make([]incident.Observation, 0, len(items))
	for _, it := range items {
		o := incident.Observation{Target: it.target, NodeName: it.node}
		vars := map[string]any{
			varResult:          it.result,
			"node":             map[string]any{"metadata": map[string]any{fieldName: it.node}},
			"maintenanceNodes": maint,
		}
		judge(ctx, r.Engine, chk, engine.KindCheckNode, vars, &o)
		obs = append(obs, o)
	}
	if err := incident.Apply(ctx, r.Client, now, chk, obs, complete); err != nil {
		return kur8iov1alpha1.CheckError, err
	}
	return summarize(obs), nil
}

// pluginTarget is one item a cluster plugin probe named.
type pluginTarget struct {
	target kur8iov1alpha1.Target
	node   string
	result map[string]any
}

// pluginTargets splits a cluster plugin probe's result into its targets.
// Each item of `targets` is a target of its own, judged with the item's
// fields plus ok, error and latencyMs of the call. Without `targets` the
// whole result is one target: the plugin. complete is false when the list
// was cut.
func pluginTargets(res map[string]any, plugin string) ([]pluginTarget, bool, error) {
	raw, ok := res["targets"]
	if !ok {
		return []pluginTarget{{target: kur8iov1alpha1.Target{Kind: kindPlugin, Name: plugin}, result: res}}, true, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, false, fmt.Errorf("plugin %s: targets is a %T, not a list", plugin, raw)
	}
	complete := len(list) <= maxPluginTargets
	if !complete {
		list = list[:maxPluginTargets]
	}
	out := make([]pluginTarget, 0, len(list))
	seen := map[kur8iov1alpha1.Target]bool{}
	for i, x := range list {
		m, ok := x.(map[string]any)
		if !ok {
			return nil, false, fmt.Errorf("plugin %s: targets[%d] is a %T, not a map", plugin, i, x)
		}
		kind, _ := m["kind"].(string)
		ns, _ := m["namespace"].(string)
		name, _ := m[fieldName].(string)
		node, _ := m["node"].(string)
		t := kur8iov1alpha1.Target{Kind: kind, Namespace: ns, Name: name}
		switch {
		case kind == "" || name == "":
			return nil, false, fmt.Errorf("plugin %s: targets[%d] needs a kind and a name", plugin, i)
		case len(kind) > 63 || len(ns) > 63 || len(name) > 253 || len(node) > 253:
			return nil, false, fmt.Errorf("plugin %s: targets[%d] has a kind, namespace, name or node too long", plugin, i)
		case seen[t]:
			return nil, false, fmt.Errorf("plugin %s: targets[%d] names %s %s/%s twice", plugin, i, kind, ns, name)
		}
		seen[t] = true
		result := maps.Clone(m)
		for _, k := range []string{"ok", "error", "latencyMs"} {
			if _, has := result[k]; !has {
				result[k] = res[k]
			}
		}
		out = append(out, pluginTarget{target: t, node: node, result: result})
	}
	return out, complete, nil
}
