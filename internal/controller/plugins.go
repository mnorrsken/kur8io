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
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// Reasons of the Plugins condition.
const (
	ReasonPluginFound   = "Found"
	ReasonPluginMissing = "Missing"
)

// pluginCall is one probe or action a check or runbook needs.
type pluginCall struct {
	plugin kur8iov1alpha1.PluginName
	call   kur8iov1alpha1.PluginCall
	action bool
	// cluster is true for a plugin with scope Cluster.
	cluster bool
}

func checkPluginCalls(spec *kur8iov1alpha1.CheckSpec) []pluginCall {
	if p := spec.Source.Plugin; spec.Source.Type == kur8iov1alpha1.SourcePlugin && p != nil {
		return []pluginCall{{plugin: p.Plugin, call: p.Probe, cluster: p.Scope == kur8iov1alpha1.PluginScopeCluster}}
	}
	return nil
}

func runbookPluginCalls(spec *kur8iov1alpha1.RunbookSpec) []pluginCall {
	var out []pluginCall
	for _, s := range spec.Steps {
		if a := s.Action.Plugin; s.Action.Type == kur8iov1alpha1.ActionPlugin && a != nil {
			out = append(out, pluginCall{plugin: a.Plugin, call: a.Action, action: true,
				cluster: a.Scope == kur8iov1alpha1.PluginScopeCluster})
		}
	}
	return out
}

// callProbe names a plugin probe in messages.
const callProbe = "probe"

// pluginProblem says why a call cannot be made on any node, or "" when at
// least one node agent (for a cluster plugin: one controller replica)
// found the plugin with it.
func pluginProblem(pol *kur8iov1alpha1.KuratioPolicy, c pluginCall) string {
	what := callProbe
	if c.action {
		what = "action"
	}
	who := "node agent"
	if c.cluster {
		who = "controller replica"
	}
	if pol == nil {
		return fmt.Sprintf("there is no Policy, so no %s calls plugin %s", who, c.plugin)
	}
	i := slices.IndexFunc(pol.Spec.Plugins, func(p kur8iov1alpha1.PluginPolicy) bool { return p.Name == c.plugin })
	switch {
	case i < 0:
		return fmt.Sprintf("plugin %s is not in the Policy's spec.plugins", c.plugin)
	case c.action && !slices.Contains(pol.Spec.Plugins[i].Actions, c.call):
		return fmt.Sprintf("the Policy's spec.plugins does not list action %s of plugin %s", c.call, c.plugin)
	}
	var lastErr string
	nodes := 0
	for _, st := range pol.Status.Plugins {
		if st.Name != c.plugin || (st.Scope == kur8iov1alpha1.PluginScopeCluster) != c.cluster {
			continue
		}
		nodes++
		if st.Error != "" {
			lastErr = st.Error
			continue
		}
		offers := slices.Contains(st.Probes, c.call)
		if c.action {
			offers = slices.ContainsFunc(st.Actions, func(a kur8iov1alpha1.PluginActionStatus) bool { return a.Name == c.call })
		}
		if offers {
			return ""
		}
		lastErr = fmt.Sprintf("plugin %s %s has no %s %s", c.plugin, st.Version, what, c.call)
	}
	if nodes == 0 {
		return fmt.Sprintf("no %s has found plugin %s", who, c.plugin)
	}
	return lastErr
}

// setPlugins sets the Plugins condition for calls, or removes it when there
// are none. It reports whether the conditions changed.
func setPlugins(conds *[]metav1.Condition, generation int64, pol *kur8iov1alpha1.KuratioPolicy, calls []pluginCall) bool {
	if len(calls) == 0 {
		return meta.RemoveStatusCondition(conds, kur8iov1alpha1.ConditionPlugins)
	}
	var problems []string
	for _, c := range calls {
		if p := pluginProblem(pol, c); p != "" {
			problems = append(problems, p)
		}
	}
	c := metav1.Condition{Type: kur8iov1alpha1.ConditionPlugins, Status: metav1.ConditionTrue,
		Reason: ReasonPluginFound, Message: "every plugin call was found", ObservedGeneration: generation}
	if len(problems) > 0 {
		c.Status, c.Reason = metav1.ConditionFalse, ReasonPluginMissing
		c.Message = cut(strings.Join(problems, "; "), maxConditionMessage)
	}
	return meta.SetStatusCondition(conds, c)
}

// onPolicy maps a Policy change to every object of list that calls a
// plugin, so their Plugins condition follows what the agents found.
func onPolicy[L client.ObjectList](c client.Reader, newList func() L,
	calls func(L) []string) func(context.Context, client.Object) []reconcile.Request {
	return func(ctx context.Context, _ client.Object) []reconcile.Request {
		list := newList()
		if err := c.List(ctx, list); err != nil {
			return nil
		}
		var out []reconcile.Request
		for _, name := range calls(list) {
			out = append(out, reconcile.Request{Name: name})
		}
		return out
	}
}
