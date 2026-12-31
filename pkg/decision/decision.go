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

// Package decision says what Kuratio does with a diagnosed incident, as far as
// the Policy and the Runbook alone settle it: record it, tell a human, wait for
// approval, or run the runbook. The controller's safety gate uses it, and so
// can another program that shows what will happen next, such as Kuratio UI.
//
// It is pure and reads nothing. What depends on the state of the cluster at
// that moment is left out: pause, maintenance windows, exclusions, cooldown,
// backoff, rate limits, the circuit breaker, ownership, one node at a time and
// quorum. Those hold or skip a Remediation later, and its Progressing condition
// says why.
//
// The answer is the one of the Kuratio version this package comes from. A
// cluster that runs another version may decide otherwise.
package decision

import (
	"fmt"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// DefaultMode is the mode of a domain when the Policy sets none, and of every
// domain when there is no Policy.
const DefaultMode = kur8iov1alpha1.ModeObserve

// Next is what happens to a diagnosed incident.
type Next string

const (
	// Record: the incident is recorded, no Remediation is made.
	Record Next = "Record"
	// Report: Kuratio cannot run the runbook. The incident becomes
	// Undiagnosed and a human is told.
	Report Next = "Report"
	// Skip: a Remediation is made, and the safety gate ends it as Skipped.
	Skip Next = "Skip"
	// Approval: a Remediation is made and waits for a human.
	Approval Next = "Approval"
	// Run: a Remediation is made and runs without a human.
	Run Next = "Run"
)

// Reason is a short code for why.
type Reason string

const (
	ReasonModeObserve      Reason = "ModeObserve"
	ReasonNoAgent          Reason = "NoNodeAgent"
	ReasonPluginNotAllowed Reason = "PluginNotAllowed"
	ReasonAwaitingApproval Reason = "AwaitingApproval"
	// ReasonLowRisk, ReasonAutoApproved and ReasonLastResort say why a
	// runbook runs without approval.
	ReasonLowRisk      Reason = "LowRisk"
	ReasonAutoApproved Reason = "AutoApproved"
	ReasonLastResort   Reason = "LastResort"
)

// Input is what the decision depends on.
type Input struct {
	// Policy is the cluster Policy with its status (the soak, and the plugins
	// found), or nil if there is none.
	Policy *kur8iov1alpha1.KuratioPolicy
	// Runbook is the one that was diagnosed.
	Runbook *kur8iov1alpha1.KuratioRunbook
	// NoAgent is set when Kuratio runs without the node agent. A reader of the
	// API learns it from NodeAgent.
	NoAgent bool
	// LastResort is set only by the node agent while it cannot reach the API,
	// for a last-resort runbook on its own node after the first choice failed.
	// Others leave it false.
	LastResort bool
}

// Decision is what happens next, and why.
type Decision struct {
	Next Next
	// Mode is the mode in effect for the runbook's domain.
	Mode kur8iov1alpha1.Mode
	// Risk is the risk the runbook runs at, plugins included.
	Risk   kur8iov1alpha1.Risk
	Reason Reason
	// Message says it in words.
	Message string
}

// Decide says what happens to an incident diagnosed with in.Runbook. An
// unknown mode or risk is treated as the safest value.
func Decide(in Input) Decision {
	domain := in.Runbook.Spec.Domain
	d := Decision{Mode: ModeFor(in.Policy, domain), Risk: Risk(in.Runbook, in.Policy)}
	set := func(n Next, r Reason, format string, args ...any) Decision {
		d.Next, d.Reason, d.Message = n, r, fmt.Sprintf(format, args...)
		return d
	}
	enforce := d.Mode == kur8iov1alpha1.ModeEnforce
	if !enforce && d.Mode != kur8iov1alpha1.ModeSuggest {
		return set(Record, ReasonModeObserve, "domain %s is in %s mode", domain, d.Mode)
	}
	if in.NoAgent && NeedsAgent(in.Runbook) {
		return set(Report, ReasonNoAgent, "runbook %s needs the node agent, which is turned off", in.Runbook.Name)
	}
	if msg := pluginNotAllowed(in.Runbook, in.Policy); msg != "" {
		return set(Skip, ReasonPluginNotAllowed, "%s", msg)
	}
	switch {
	case enforce && d.Risk == kur8iov1alpha1.RiskLow:
		return set(Run, ReasonLowRisk, "domain %s is in %s mode and the runbook risk is %s", domain, d.Mode, d.Risk)
	case enforce && in.LastResort && in.Runbook.Spec.LastResort:
		return set(Run, ReasonLastResort, "the last resort while the API cannot be reached")
	case enforce && AutoApproved(in.Policy, in.Runbook.Name) && !NeedsHuman(in.Runbook):
		return set(Run, ReasonAutoApproved, "the Policy's autoApprove names runbook %s", in.Runbook.Name)
	}
	return set(Approval, ReasonAwaitingApproval,
		"needs approval: domain %s is in %s mode and the runbook risk is %s", domain, d.Mode, d.Risk)
}

// NodeAgent reads from the Policy's status whether the node agent is installed
// (not whether it is healthy on each node). known is false without a Policy, or
// with a Kuratio that does not report it.
func NodeAgent(policy *kur8iov1alpha1.KuratioPolicy) (installed, known bool) {
	if policy == nil {
		return false, false
	}
	c := meta.FindStatusCondition(policy.Status.Conditions, kur8iov1alpha1.ConditionNodeAgent)
	if c == nil || c.Status == metav1.ConditionUnknown {
		return false, false
	}
	return c.Status == metav1.ConditionTrue, true
}

// ModeFor returns the mode of a domain. Without a Policy every domain is in
// observe mode.
//
// A domain set to enforce is in suggest until the Policy's status says its
// soak is over (see SoakKey and SoakPeriod).
func ModeFor(policy *kur8iov1alpha1.KuratioPolicy, domain kur8iov1alpha1.Domain) kur8iov1alpha1.Mode {
	m := SpecMode(policy, domain)
	if m != kur8iov1alpha1.ModeEnforce || SoakPeriod(policy) == 0 {
		return m
	}
	key := SoakKey(policy, domain)
	for _, d := range policy.Status.Domains {
		if d.Name == key && d.EnforceTime != nil {
			return kur8iov1alpha1.ModeEnforce
		}
	}
	return kur8iov1alpha1.ModeSuggest
}

// SpecMode is the mode the Policy's spec sets for a domain.
func SpecMode(policy *kur8iov1alpha1.KuratioPolicy, domain kur8iov1alpha1.Domain) kur8iov1alpha1.Mode {
	if policy == nil {
		return DefaultMode
	}
	for _, d := range policy.Spec.Domains {
		if d.Name == domain {
			return d.Mode
		}
	}
	if policy.Spec.DefaultMode != "" {
		return policy.Spec.DefaultMode
	}
	return DefaultMode
}

// DefaultSoak is the soak period when the Policy does not set one.
const DefaultSoak = 7 * 24 * time.Hour

// SoakAll is the soak key of the domains that defaultMode covers.
const SoakAll = "*"

// SoakKey is the name under which a domain's soak is tracked: its own name
// if the Policy lists it, else SoakAll.
func SoakKey(policy *kur8iov1alpha1.KuratioPolicy, domain kur8iov1alpha1.Domain) string {
	for _, d := range policy.Spec.Domains {
		if d.Name == domain {
			return string(domain)
		}
	}
	return SoakAll
}

// SoakPeriod is the Policy's soak period.
func SoakPeriod(policy *kur8iov1alpha1.KuratioPolicy) time.Duration {
	if policy == nil || policy.Spec.SoakPeriod == nil {
		return DefaultSoak
	}
	return policy.Spec.SoakPeriod.Duration
}

// AutoApproveAll in the Policy's autoApprove names every high-risk runbook.
const AutoApproveAll = "*"

// AutoApproved reports whether the Policy lets this runbook run without
// approval in enforce although its risk is high.
func AutoApproved(policy *kur8iov1alpha1.KuratioPolicy, runbook string) bool {
	return policy != nil && (slices.Contains(policy.Spec.AutoApprove, AutoApproveAll) ||
		(runbook != "" && slices.Contains(policy.Spec.AutoApprove, runbook)))
}

// NeedsHuman reports whether the approval of the runbook is itself the proof
// that a step is safe: a human says that the node is off. The Policy's
// autoApprove cannot stand in for that.
func NeedsHuman(rb *kur8iov1alpha1.KuratioRunbook) bool {
	return slices.ContainsFunc(rb.Spec.Steps, func(s kur8iov1alpha1.Step) bool {
		p := s.Action.MarkNodeOutOfService
		return s.Action.Type == kur8iov1alpha1.ActionMarkNodeOutOfService &&
			(p == nil || p.Proof != kur8iov1alpha1.ProofWatchdog)
	})
}

// Risk is the risk a runbook runs at: its own, raised to high when a plugin
// step's action is declared high by the plugin on any node, or is declared
// nowhere. Only entries of the step's scope count: a cluster plugin's as a
// controller replica found it, a node plugin's as the agents did. A plugin
// can raise a runbook's risk, never lower it.
func Risk(rb *kur8iov1alpha1.KuratioRunbook, pol *kur8iov1alpha1.KuratioPolicy) kur8iov1alpha1.Risk {
	if rb.Spec.Risk == kur8iov1alpha1.RiskHigh || NeedsHuman(rb) {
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
				if p.Name != a.Plugin ||
					(p.Scope == kur8iov1alpha1.PluginScopeCluster) != (a.Scope == kur8iov1alpha1.PluginScopeCluster) {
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

// pluginNotAllowed says which plugin action of the runbook the Policy does not
// list, or "" if it lists them all.
func pluginNotAllowed(rb *kur8iov1alpha1.KuratioRunbook, pol *kur8iov1alpha1.KuratioPolicy) string {
	for _, s := range rb.Spec.Steps {
		a := s.Action.Plugin
		if s.Action.Type != kur8iov1alpha1.ActionPlugin || a == nil {
			continue
		}
		allowed := false
		if pol != nil {
			i := slices.IndexFunc(pol.Spec.Plugins, func(p kur8iov1alpha1.PluginPolicy) bool { return p.Name == a.Plugin })
			allowed = i >= 0 && slices.Contains(pol.Spec.Plugins[i].Actions, a.Action)
		}
		if !allowed {
			return fmt.Sprintf("step %s runs action %s of plugin %s, which the Policy's spec.plugins does not list",
				s.Name, a.Action, a.Plugin)
		}
	}
	return ""
}

// NodeSide reports whether the node agent runs the action. A plugin action
// with scope Cluster runs in the controller.
func NodeSide(a kur8iov1alpha1.Action) bool {
	if a.Type == kur8iov1alpha1.ActionPlugin && a.Plugin != nil && a.Plugin.Scope == kur8iov1alpha1.PluginScopeCluster {
		return false
	}
	switch a.Type {
	case kur8iov1alpha1.ActionRestartSystemdUnit, kur8iov1alpha1.ActionFreeMemory, kur8iov1alpha1.ActionRebootNode,
		kur8iov1alpha1.ActionRestartStaticPod, kur8iov1alpha1.ActionEtcdDefragment,
		kur8iov1alpha1.ActionReleaseStaleIPs, kur8iov1alpha1.ActionRemoveUnusedImages,
		kur8iov1alpha1.ActionVacuumJournal, kur8iov1alpha1.ActionRestartTimeSync,
		kur8iov1alpha1.ActionFlushStaleConntrack, kur8iov1alpha1.ActionPlugin:
		return true
	}
	return false
}

// NeedsAgent reports whether the node agent runs any of the runbook's steps.
func NeedsAgent(rb *kur8iov1alpha1.KuratioRunbook) bool {
	return slices.ContainsFunc(rb.Spec.Steps, func(s kur8iov1alpha1.Step) bool { return NodeSide(s.Action) })
}
