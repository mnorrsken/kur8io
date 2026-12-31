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
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/metrics"
	"github.com/mnorrsken/kur8io/internal/pluginclient"
)

const (
	// kindPlugin is the target kind of a cluster plugin probe that names no
	// targets.
	kindPlugin = "Plugin"
	// EventPluginFailed is the reason of the Event for a cluster plugin
	// probe that failed.
	EventPluginFailed = "PluginFailed"
	// pluginRetry is how soon a check whose plugin may still be starting tries
	// again.
	pluginRetry = 10 * time.Second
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
// they are. While the plugin may still be starting there is no run: the error
// is pluginclient.ErrStarting.
func (r *CheckReconciler) runPlugin(ctx context.Context, chk *kur8iov1alpha1.KuratioCheck,
	now time.Time) (outcome, error) {
	pol, err := getPolicy(ctx, r.Client)
	if err != nil {
		return outcome{}, err
	}
	src := chk.Spec.Source.Plugin
	if r.Plugins == nil {
		err = fmt.Errorf("this controller calls no cluster plugins")
	}
	var res map[string]any
	if err == nil {
		res, err = r.Plugins.Probe(ctx, pol, src)
	}
	if errors.Is(err, pluginclient.ErrStarting) {
		logf.FromContext(ctx).Info("Check waits for its plugin", "check", chk.Name, "reason", err.Error())
		return outcome{}, err
	}
	if err != nil {
		r.pluginFailed(chk, err)
		return outcome{result: kur8iov1alpha1.CheckError, noAnswer: err}, nil
	}

	items, complete, err := incident.Targets(res, kur8iov1alpha1.Target{Kind: kindPlugin, Name: string(src.Plugin)},
		"plugin "+string(src.Plugin))
	if err != nil {
		r.pluginFailed(chk, err)
		return outcome{result: kur8iov1alpha1.CheckError, noAnswer: err}, nil
	}
	maint := incident.MaintenanceNames(pol)
	obs := make([]incident.Observation, 0, len(items))
	for _, it := range items {
		o := incident.Observation{Target: it.Target, NodeName: it.Node}
		vars := map[string]any{
			varResult:          it.Result,
			"node":             map[string]any{"metadata": map[string]any{fieldName: it.Node}},
			"maintenanceNodes": maint,
		}
		if o.Err = incident.Unjudged(it.Result); o.Err == nil {
			judge(ctx, r.Engine, chk, engine.KindCheckNode, vars, &o)
		}
		obs = append(obs, o)
	}
	if err := incident.Apply(ctx, r.Client, now, chk, obs, complete); err != nil {
		return outcome{}, err
	}
	out := summarize(obs)
	if out.noAnswer != nil {
		r.pluginFailed(chk, out.noAnswer)
	}
	return out, nil
}

// pluginFailed counts and reports a run without an answer.
func (r *CheckReconciler) pluginFailed(chk *kur8iov1alpha1.KuratioCheck, err error) {
	metrics.CheckEvaluationErrors.WithLabelValues(chk.Name).Inc()
	if r.Recorder != nil {
		r.Recorder.Eventf(chk, nil, corev1.EventTypeWarning, EventPluginFailed, "Probe", "%s", cut(err.Error(), 512))
	}
}
