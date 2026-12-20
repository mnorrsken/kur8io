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

package safety

import (
	"slices"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// ReasonPluginNotAllowed: a step runs a plugin action the Policy does not
// list.
const ReasonPluginNotAllowed Reason = "PluginNotAllowed"

// Risk is the risk a runbook runs at: its own, raised to high when a plugin
// step's action is declared high by the plugin on any node, or is declared
// nowhere. Only entries of the step's scope count: a cluster plugin's as a
// controller replica found it, a node plugin's as the agents did. A plugin can raise a runbook's risk, never lower it.
func Risk(rb *kur8iov1alpha1.Runbook, pol *kur8iov1alpha1.Policy) kur8iov1alpha1.Risk {
	if rb.Spec.Risk == kur8iov1alpha1.RiskHigh {
		return kur8iov1alpha1.RiskHigh
	}
	for _, s := range rb.Spec.Steps {
		a := s.Action.Plugin
		if s.Action.Type != kur8iov1alpha1.ActionPlugin || a == nil {
			continue
		}
		declared := false
		if pol != nil {
			for _, p := range pol.Status.Plugins {
				if p.Name != a.Plugin || (p.Scope == kur8iov1alpha1.PluginScopeCluster) != (a.Scope == kur8iov1alpha1.PluginScopeCluster) {
					continue
				}
				for _, x := range p.Actions {
					if x.Name != a.Action {
						continue
					}
					if x.Risk != kur8iov1alpha1.RiskLow {
						return kur8iov1alpha1.RiskHigh
					}
					declared = true
				}
			}
		}
		if !declared {
			return kur8iov1alpha1.RiskHigh
		}
	}
	return rb.Spec.Risk
}

// checkPlugins refuses a runbook with a plugin action the Policy does not
// list. The node agent refuses it too; this keeps it from being proposed.
func checkPlugins(in Input) []Finding {
	for _, s := range in.Runbook.Spec.Steps {
		a := s.Action.Plugin
		if s.Action.Type != kur8iov1alpha1.ActionPlugin || a == nil {
			continue
		}
		allowed := false
		if in.Policy != nil {
			i := slices.IndexFunc(in.Policy.Spec.Plugins, func(p kur8iov1alpha1.PluginPolicy) bool { return p.Name == a.Plugin })
			allowed = i >= 0 && slices.Contains(in.Policy.Spec.Plugins[i].Actions, a.Action)
		}
		if !allowed {
			return refuse(ReasonPluginNotAllowed,
				"step %s runs action %s of plugin %s, which the Policy's spec.plugins does not list", s.Name, a.Action, a.Plugin)
		}
	}
	return nil
}
