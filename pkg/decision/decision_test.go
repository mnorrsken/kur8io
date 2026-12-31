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

package decision

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	domain  = kur8iov1alpha1.Domain("node")
	plugin  = "cilium"
	pluginX = "Resync"
)

func enforcePolicy() *kur8iov1alpha1.KuratioPolicy {
	return &kur8iov1alpha1.KuratioPolicy{
		Name: kur8iov1alpha1.PolicyName,
		Spec: kur8iov1alpha1.PolicySpec{
			DefaultMode: kur8iov1alpha1.ModeObserve,
			Domains:     []kur8iov1alpha1.DomainPolicy{{Name: domain, Mode: kur8iov1alpha1.ModeEnforce}},
			SoakPeriod:  &metav1.Duration{},
		},
	}
}

func step(t kur8iov1alpha1.ActionType) []kur8iov1alpha1.Step {
	return []kur8iov1alpha1.Step{{Name: "step", Action: kur8iov1alpha1.Action{Type: t}}}
}

// usePlugin makes the runbook one plugin step, listed in the Policy and found
// with the given risk.
func usePlugin(in *Input, scope kur8iov1alpha1.PluginScope, risk kur8iov1alpha1.Risk) {
	in.Runbook.Spec.Steps = step(kur8iov1alpha1.ActionPlugin)
	in.Runbook.Spec.Steps[0].Action.Plugin = &kur8iov1alpha1.PluginAction{Plugin: plugin, Action: pluginX, Scope: scope}
	in.Policy.Spec.Plugins = []kur8iov1alpha1.PluginPolicy{{Name: plugin, Actions: []kur8iov1alpha1.PluginCall{pluginX}}}
	in.Policy.Status.Plugins = []kur8iov1alpha1.PluginStatus{{Name: plugin, Node: "worker-1", Scope: scope,
		Actions: []kur8iov1alpha1.PluginActionStatus{{Name: pluginX, Risk: risk}}}}
}

// outOfService makes the runbook one MarkNodeOutOfService step.
func outOfService(proof kur8iov1alpha1.OutOfServiceProof) func(*Input) {
	return func(in *Input) {
		in.Runbook.Spec.Steps = step(kur8iov1alpha1.ActionMarkNodeOutOfService)
		in.Runbook.Spec.Steps[0].Action.MarkNodeOutOfService = &kur8iov1alpha1.MarkNodeOutOfServiceAction{Proof: proof}
	}
}

// TestDecide starts from a low-risk restart of a unit on a node, in enforce.
func TestDecide(t *testing.T) {
	suggest := func(in *Input) { in.Policy.Spec.Domains[0].Mode = kur8iov1alpha1.ModeSuggest }
	observe := func(in *Input) { in.Policy.Spec.Domains[0].Mode = kur8iov1alpha1.ModeObserve }
	high := func(in *Input) { in.Runbook.Spec.Risk = kur8iov1alpha1.RiskHigh }
	noAgent := func(in *Input) { in.NoAgent = true }
	auto := func(names ...string) func(*Input) {
		return func(in *Input) { in.Policy.Spec.AutoApprove = names }
	}
	tests := []struct {
		name   string
		change []func(*Input)
		want   Next
		reason Reason
	}{
		{"enforce, low risk", nil, Run, ReasonLowRisk},
		{"enforce, high risk", []func(*Input){high}, Approval, ReasonAwaitingApproval},
		{"enforce, unknown risk", []func(*Input){func(in *Input) { in.Runbook.Spec.Risk = "" }},
			Approval, ReasonAwaitingApproval},
		{"enforce, still soaking", []func(*Input){func(in *Input) { in.Policy.Spec.SoakPeriod = nil }},
			Approval, ReasonAwaitingApproval},
		{"suggest, low risk", []func(*Input){suggest}, Approval, ReasonAwaitingApproval},
		{"suggest, high risk", []func(*Input){suggest, high}, Approval, ReasonAwaitingApproval},
		{"observe", []func(*Input){observe}, Record, ReasonModeObserve},
		{"no Policy", []func(*Input){func(in *Input) { in.Policy = nil }}, Record, ReasonModeObserve},
		{"unknown mode", []func(*Input){func(in *Input) { in.Policy.Spec.Domains[0].Mode = "yolo" }},
			Record, ReasonModeObserve},

		{"named in autoApprove", []func(*Input){high, auto("restart")}, Run, ReasonAutoApproved},
		{"all in autoApprove", []func(*Input){high, auto("*")}, Run, ReasonAutoApproved},
		{"another one in autoApprove", []func(*Input){high, auto("other")}, Approval, ReasonAwaitingApproval},
		{"autoApprove counts only in enforce", []func(*Input){suggest, high, auto("*")},
			Approval, ReasonAwaitingApproval},

		{"a human must say that the node is off", []func(*Input){auto("*"), outOfService(kur8iov1alpha1.ProofApproval)},
			Approval, ReasonAwaitingApproval},
		{"even when the runbook is named", []func(*Input){high, auto("restart"), outOfService(kur8iov1alpha1.ProofApproval)},
			Approval, ReasonAwaitingApproval},
		{"the watchdog proves that the node is off", []func(*Input){outOfService(kur8iov1alpha1.ProofWatchdog)},
			Run, ReasonLowRisk},

		{"last resort without the API", []func(*Input){high, func(in *Input) {
			in.LastResort, in.Runbook.Spec.LastResort = true, true
		}}, Run, ReasonLastResort},
		{"last resort with the API", []func(*Input){high, func(in *Input) { in.Runbook.Spec.LastResort = true }},
			Approval, ReasonAwaitingApproval},
		{"last resort in suggest", []func(*Input){suggest, high, func(in *Input) {
			in.LastResort, in.Runbook.Spec.LastResort = true, true
		}}, Approval, ReasonAwaitingApproval},

		{"no agent, enforce", []func(*Input){noAgent}, Report, ReasonNoAgent},
		{"no agent, suggest", []func(*Input){noAgent, suggest}, Report, ReasonNoAgent},
		{"no agent, autoApprove", []func(*Input){noAgent, high, auto("*")}, Report, ReasonNoAgent},
		{"no agent, observe", []func(*Input){noAgent, observe}, Record, ReasonModeObserve},
		{"no agent needed", []func(*Input){noAgent, func(in *Input) {
			in.Runbook.Spec.Steps = step(kur8iov1alpha1.ActionRestartPod)
		}}, Run, ReasonLowRisk},
		{"no agent, one of two steps needs it", []func(*Input){noAgent, func(in *Input) {
			in.Runbook.Spec.Steps = append(step(kur8iov1alpha1.ActionRestartPod), step(kur8iov1alpha1.ActionRebootNode)...)
		}}, Report, ReasonNoAgent},

		{"plugin action, low risk", []func(*Input){func(in *Input) {
			usePlugin(in, kur8iov1alpha1.PluginScopeNode, kur8iov1alpha1.RiskLow)
		}}, Run, ReasonLowRisk},
		{"the plugin raises the risk", []func(*Input){func(in *Input) {
			usePlugin(in, kur8iov1alpha1.PluginScopeNode, kur8iov1alpha1.RiskHigh)
		}}, Approval, ReasonAwaitingApproval},
		{"a plugin action nobody declared", []func(*Input){func(in *Input) {
			usePlugin(in, kur8iov1alpha1.PluginScopeNode, kur8iov1alpha1.RiskLow)
			in.Policy.Status.Plugins = nil
		}}, Approval, ReasonAwaitingApproval},
		{"a plugin action the Policy does not list", []func(*Input){func(in *Input) {
			usePlugin(in, kur8iov1alpha1.PluginScopeNode, kur8iov1alpha1.RiskLow)
			in.Policy.Spec.Plugins[0].Actions = nil
		}}, Skip, ReasonPluginNotAllowed},
		{"no agent, cluster plugin", []func(*Input){noAgent, func(in *Input) {
			usePlugin(in, kur8iov1alpha1.PluginScopeCluster, kur8iov1alpha1.RiskLow)
		}}, Run, ReasonLowRisk},
		{"no agent, node plugin", []func(*Input){noAgent, func(in *Input) {
			usePlugin(in, kur8iov1alpha1.PluginScopeNode, kur8iov1alpha1.RiskLow)
		}}, Report, ReasonNoAgent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := Input{Policy: enforcePolicy(), Runbook: &kur8iov1alpha1.KuratioRunbook{Name: "restart",
				Spec: kur8iov1alpha1.RunbookSpec{Domain: domain, Risk: kur8iov1alpha1.RiskLow,
					Steps: step(kur8iov1alpha1.ActionRestartSystemdUnit)}}}
			for _, change := range tt.change {
				change(&in)
			}
			got := Decide(in)
			if got.Next != tt.want || got.Reason != tt.reason {
				t.Errorf("Decide = %+v, want %s (%s)", got, tt.want, tt.reason)
			}
			if got.Message == "" || got.Mode != ModeFor(in.Policy, domain) || got.Risk != Risk(in.Runbook, in.Policy) {
				t.Errorf("Decide = %+v, want a message, the mode in effect and the risk", got)
			}
		})
	}
}

func TestNodeAgent(t *testing.T) {
	policy := func(s metav1.ConditionStatus) *kur8iov1alpha1.KuratioPolicy {
		p := enforcePolicy()
		p.Status.Conditions = []metav1.Condition{{Type: kur8iov1alpha1.ConditionNodeAgent, Status: s}}
		return p
	}
	tests := []struct {
		name             string
		policy           *kur8iov1alpha1.KuratioPolicy
		installed, known bool
	}{
		{"no Policy", nil, false, false},
		{"not reported", enforcePolicy(), false, false},
		{"unknown", policy(metav1.ConditionUnknown), false, false},
		{"installed", policy(metav1.ConditionTrue), true, true},
		{"turned off", policy(metav1.ConditionFalse), false, true},
	}
	for _, tt := range tests {
		if installed, known := NodeAgent(tt.policy); installed != tt.installed || known != tt.known {
			t.Errorf("%s: NodeAgent = %t, %t, want %t, %t", tt.name, installed, known, tt.installed, tt.known)
		}
	}
}

func TestModeFor(t *testing.T) {
	const other kur8iov1alpha1.Domain = "dns"
	p := enforcePolicy()
	if got := ModeFor(nil, domain); got != kur8iov1alpha1.ModeObserve {
		t.Errorf("no policy: %s", got)
	}
	if got := ModeFor(p, domain); got != kur8iov1alpha1.ModeEnforce {
		t.Errorf("listed domain: %s", got)
	}
	p.Spec.DefaultMode = kur8iov1alpha1.ModeSuggest
	if got := ModeFor(p, other); got != kur8iov1alpha1.ModeSuggest {
		t.Errorf("default mode: %s", got)
	}
	p.Spec.DefaultMode = ""
	if got := ModeFor(p, other); got != kur8iov1alpha1.ModeObserve {
		t.Errorf("unset default mode: %s", got)
	}

	// With a soak period, enforce waits for the status.
	p.Spec.SoakPeriod = nil
	p.Spec.DefaultMode = kur8iov1alpha1.ModeEnforce
	for _, d := range []kur8iov1alpha1.Domain{domain, other} {
		if got := ModeFor(p, d); got != kur8iov1alpha1.ModeSuggest {
			t.Errorf("%s before its soak: %s", d, got)
		}
	}
	now := metav1.Now()
	p.Status.Domains = []kur8iov1alpha1.DomainStatus{{Name: string(domain), EnforceTime: &now}}
	if got := ModeFor(p, domain); got != kur8iov1alpha1.ModeEnforce {
		t.Errorf("listed domain after its soak: %s", got)
	}
	if got := ModeFor(p, other); got != kur8iov1alpha1.ModeSuggest {
		t.Errorf("unlisted domain while * soaks: %s", got)
	}
	p.Status.Domains = append(p.Status.Domains, kur8iov1alpha1.DomainStatus{Name: SoakAll, EnforceTime: &now})
	if got := ModeFor(p, other); got != kur8iov1alpha1.ModeEnforce {
		t.Errorf("unlisted domain after * soaked: %s", got)
	}
}
