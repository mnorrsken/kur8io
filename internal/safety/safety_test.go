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
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/pkg/decision"
)

var now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

const (
	nodeName  = "worker-1"
	domain    = kur8iov1alpha1.Domain("node")
	targetKey = "Node//worker-1"
	labelRole = "role"
	pauseOn   = "true"
	elevenUTC = "0 11 * * *"
)

func d(x time.Duration) metav1.Duration { return metav1.Duration{Duration: x} }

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

// baseInput passes every rule: enforce mode, low risk, a plain node and no
// history. Each test case changes one thing.
func baseInput() Input {
	return Input{
		Now:    now,
		Policy: enforcePolicy(),
		Runbook: &kur8iov1alpha1.KuratioRunbook{
			Name: "restart-kubelet",
			Spec: kur8iov1alpha1.RunbookSpec{
				Domain:   domain,
				Risk:     kur8iov1alpha1.RiskLow,
				Cooldown: d(30 * time.Minute),
			},
		},
		Target: kur8iov1alpha1.Target{Kind: "Node", Name: nodeName},
		Node:   &corev1.Node{Name: nodeName, Labels: map[string]string{labelRole: "worker"}},
		Steps:  []StepTarget{{Action: kur8iov1alpha1.ActionRestartSystemdUnit}},
	}
}

// nodeStep is a step that the node agent runs.
var nodeStep = []kur8iov1alpha1.Step{{Name: "restart",
	Action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartSystemdUnit}}}

// argoInstance is Argo CD's tracking label.
const argoInstance = "argocd.argoproj.io/instance"

func TestCheck(t *testing.T) {
	tests := []struct {
		name        string
		change      func(*Input)
		wantOutcome Outcome
		wantReason  Reason
		wantRetryAt time.Time
	}{
		{"base input proceeds", func(*Input) {}, Proceed, "", time.Time{}},

		// Modes and approval.
		{"no policy means observe", func(in *Input) { in.Policy = nil }, Refuse, ReasonModeObserve, time.Time{}},
		{"observe default for unlisted domain", func(in *Input) { in.Runbook.Spec.Domain = "dns" }, Refuse, ReasonModeObserve, time.Time{}},
		{"suggest waits for approval", func(in *Input) {
			in.Policy.Spec.Domains[0].Mode = kur8iov1alpha1.ModeSuggest
		}, Wait, ReasonAwaitingApproval, time.Time{}},
		{"suggest approved proceeds", func(in *Input) {
			in.Policy.Spec.Domains[0].Mode = kur8iov1alpha1.ModeSuggest
			in.Approval = kur8iov1alpha1.ApprovalApproved
		}, Proceed, "", time.Time{}},
		{"high risk in enforce waits for approval", func(in *Input) {
			in.Runbook.Spec.Risk = kur8iov1alpha1.RiskHigh
		}, Wait, ReasonAwaitingApproval, time.Time{}},
		{"rejected is refused", func(in *Input) {
			in.Runbook.Spec.Risk = kur8iov1alpha1.RiskHigh
			in.Approval = kur8iov1alpha1.ApprovalRejected
		}, Refuse, ReasonRejected, time.Time{}},
		{"rejected low risk is refused too", func(in *Input) {
			in.Approval = kur8iov1alpha1.ApprovalRejected
		}, Refuse, ReasonRejected, time.Time{}},
		{"offline last resort, high risk, enforce proceeds", func(in *Input) {
			in.Runbook.Spec.Risk, in.Runbook.Spec.LastResort, in.LastResort = kur8iov1alpha1.RiskHigh, true, true
		}, Proceed, "", time.Time{}},
		{"offline last resort still waits in suggest", func(in *Input) {
			in.Policy.Spec.Domains[0].Mode = kur8iov1alpha1.ModeSuggest
			in.Runbook.Spec.Risk, in.Runbook.Spec.LastResort, in.LastResort = kur8iov1alpha1.RiskHigh, true, true
		}, Wait, ReasonAwaitingApproval, time.Time{}},
		{"high risk needs approval unless the runbook is a last resort", func(in *Input) {
			in.Runbook.Spec.Risk, in.LastResort = kur8iov1alpha1.RiskHigh, true
		}, Wait, ReasonAwaitingApproval, time.Time{}},
		{"last resort online still needs approval", func(in *Input) {
			in.Runbook.Spec.Risk, in.Runbook.Spec.LastResort = kur8iov1alpha1.RiskHigh, true
		}, Wait, ReasonAwaitingApproval, time.Time{}},
		// The Policy's autoApprove.
		{"auto-approved high risk proceeds in enforce", func(in *Input) {
			autoApprove(in, "reboot")
		}, Proceed, "", time.Time{}},
		{"a human must say that a node is off", func(in *Input) {
			autoApprove(in, decision.AutoApproveAll)
			in.Runbook.Spec.Steps = []kur8iov1alpha1.Step{{Name: "mark", Action: kur8iov1alpha1.Action{
				Type:                 kur8iov1alpha1.ActionMarkNodeOutOfService,
				MarkNodeOutOfService: &kur8iov1alpha1.MarkNodeOutOfServiceAction{Proof: kur8iov1alpha1.ProofApproval}}}}
		}, Wait, ReasonAwaitingApproval, time.Time{}},
		{"all high risk auto-approved", func(in *Input) {
			autoApprove(in, decision.AutoApproveAll)
		}, Proceed, "", time.Time{}},
		{"another runbook auto-approved", func(in *Input) {
			autoApprove(in, "reboot-memory")
		}, Wait, ReasonAwaitingApproval, time.Time{}},
		{"auto-approved still waits in suggest", func(in *Input) {
			autoApprove(in, decision.AutoApproveAll)
			in.Policy.Spec.Domains[0].Mode = kur8iov1alpha1.ModeSuggest
		}, Wait, ReasonAwaitingApproval, time.Time{}},
		{"auto-approved still waits during the soak", func(in *Input) {
			autoApprove(in, decision.AutoApproveAll)
			in.Policy.Spec.SoakPeriod = nil
		}, Wait, ReasonAwaitingApproval, time.Time{}},
		{"auto-approved does nothing in observe", func(in *Input) {
			autoApprove(in, decision.AutoApproveAll)
			in.Policy.Spec.Domains[0].Mode = kur8iov1alpha1.ModeObserve
		}, Refuse, ReasonModeObserve, time.Time{}},
		{"a human can still reject an auto-approved one", func(in *Input) {
			autoApprove(in, decision.AutoApproveAll)
			in.Approval = kur8iov1alpha1.ApprovalRejected
		}, Refuse, ReasonRejected, time.Time{}},
		{"auto-approved still respects pause", func(in *Input) {
			autoApprove(in, decision.AutoApproveAll)
			in.Policy.Spec.Paused = true
		}, Wait, ReasonPaused, time.Time{}},
		{"auto-approved still respects one node at a time", func(in *Input) {
			autoApprove(in, decision.AutoApproveAll)
			in.History.ActiveNodes = []string{"other"}
		}, Wait, ReasonBlastRadius, time.Time{}},
		{"auto-approved still needs quorum on a control-plane node", func(in *Input) {
			autoApprove(in, decision.AutoApproveAll)
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRebootNode}}
			in.ControlPlane = &Quorum{Members: 1}
		}, Wait, ReasonQuorum, time.Time{}},
		{"auto-approved does not list a plugin action", func(in *Input) {
			usePlugin(in, kur8iov1alpha1.RiskHigh)
			autoApprove(in, decision.AutoApproveAll)
			in.Policy.Spec.Plugins = nil
		}, Refuse, ReasonPluginNotAllowed, time.Time{}},
		// Plugin actions.
		{"unlisted plugin action is refused", func(in *Input) {
			usePlugin(in, kur8iov1alpha1.RiskLow)
			in.Policy.Spec.Plugins = []kur8iov1alpha1.PluginPolicy{{Name: pluginCilium}}
		}, Refuse, ReasonPluginNotAllowed, time.Time{}},
		{"listed low-risk plugin action proceeds", func(in *Input) {
			usePlugin(in, kur8iov1alpha1.RiskLow)
		}, Proceed, "", time.Time{}},
		{"plugin action declared high waits for approval in enforce", func(in *Input) {
			usePlugin(in, kur8iov1alpha1.RiskHigh)
		}, Wait, ReasonAwaitingApproval, time.Time{}},
		{"plugin action no agent declared counts as high", func(in *Input) {
			usePlugin(in, kur8iov1alpha1.RiskLow)
			in.Policy.Status.Plugins = nil
		}, Wait, ReasonAwaitingApproval, time.Time{}},
		{"cluster plugin action declared low only by a node agent counts as high", func(in *Input) {
			usePlugin(in, kur8iov1alpha1.RiskLow)
			in.Runbook.Spec.Steps[0].Action.Plugin.Scope = kur8iov1alpha1.PluginScopeCluster
		}, Wait, ReasonAwaitingApproval, time.Time{}},
		{"cluster plugin action declared low by a controller replica proceeds", func(in *Input) {
			usePlugin(in, kur8iov1alpha1.RiskLow)
			in.Runbook.Spec.Steps[0].Action.Plugin.Scope = kur8iov1alpha1.PluginScopeCluster
			in.Policy.Status.Plugins[0].Scope = kur8iov1alpha1.PluginScopeCluster
		}, Proceed, "", time.Time{}},
		{"FreeMemory on a control-plane node needs no quorum", func(in *Input) {
			in.Node.Labels = map[string]string{"node-role.kubernetes.io/control-plane": ""}
			in.ControlPlane = &Quorum{Members: 1}
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionFreeMemory}}
		}, Proceed, "", time.Time{}},
		{"RebootNode on a control-plane node needs quorum", func(in *Input) {
			in.Runbook.Spec.Risk, in.Approval = kur8iov1alpha1.RiskHigh, kur8iov1alpha1.ApprovalApproved
			in.Node.Labels = map[string]string{"node-role.kubernetes.io/control-plane": ""}
			in.ControlPlane = &Quorum{Members: 1}
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRebootNode}}
		}, Wait, ReasonQuorum, time.Time{}},
		{"approval does not unlock observe", func(in *Input) {
			in.Policy = nil
			in.Approval = kur8iov1alpha1.ApprovalApproved
		}, Refuse, ReasonModeObserve, time.Time{}},

		// Pause.
		{"cluster paused in spec", func(in *Input) { in.Policy.Spec.Paused = true }, Wait, ReasonPaused, time.Time{}},
		{"cluster paused by annotation", func(in *Input) {
			in.Policy.Annotations = map[string]string{kur8iov1alpha1.PauseAnnotation: pauseOn}
		}, Wait, ReasonPaused, time.Time{}},
		{"node paused", func(in *Input) {
			in.Node.Annotations = map[string]string{kur8iov1alpha1.PauseAnnotation: pauseOn}
		}, Wait, ReasonPaused, time.Time{}},
		{"namespace paused", func(in *Input) {
			in.Namespace = &corev1.Namespace{Name: "kube-system",
				Annotations: map[string]string{kur8iov1alpha1.PauseAnnotation: pauseOn}}
		}, Wait, ReasonPaused, time.Time{}},
		{"pause annotation must be true", func(in *Input) {
			in.Node.Annotations = map[string]string{kur8iov1alpha1.PauseAnnotation: "false"}
		}, Proceed, "", time.Time{}},

		// Maintenance windows.
		{"open window waits until it closes", func(in *Input) {
			in.Policy.Spec.MaintenanceWindows = []kur8iov1alpha1.MaintenanceWindow{
				{Name: "noon", Schedule: elevenUTC, Duration: d(2 * time.Hour)}}
		}, Wait, ReasonMaintenance, now.Add(time.Hour)},
		{"closed window proceeds", func(in *Input) {
			in.Policy.Spec.MaintenanceWindows = []kur8iov1alpha1.MaintenanceWindow{
				{Name: "night", Schedule: "0 2 * * *", Duration: d(3 * time.Hour)}}
		}, Proceed, "", time.Time{}},
		{"invalid schedule fails closed", func(in *Input) {
			in.Policy.Spec.MaintenanceWindows = []kur8iov1alpha1.MaintenanceWindow{
				{Name: "bad", Schedule: "every tuesday", Duration: d(time.Hour)}}
		}, Wait, ReasonInvalidPolicy, time.Time{}},

		// Exclusions.
		{"excluded node", func(in *Input) {
			in.Policy.Spec.Exclusions.NodeSelector = &metav1.LabelSelector{MatchLabels: map[string]string{labelRole: "worker"}}
		}, Refuse, ReasonExcluded, time.Time{}},
		{"node not matching exclusion", func(in *Input) {
			in.Policy.Spec.Exclusions.NodeSelector = &metav1.LabelSelector{MatchLabels: map[string]string{labelRole: "gpu"}}
		}, Proceed, "", time.Time{}},
		{"empty exclusion selector excludes nothing", func(in *Input) {
			in.Policy.Spec.Exclusions.NodeSelector = &metav1.LabelSelector{}
		}, Proceed, "", time.Time{}},
		{"invalid exclusion selector fails closed", func(in *Input) {
			in.Policy.Spec.Exclusions.NodeSelector = &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
				{Key: labelRole, Operator: "Sometimes"}}}
		}, Wait, ReasonInvalidPolicy, time.Time{}},
		{"excluded namespace", func(in *Input) {
			in.Node = nil
			in.Target = kur8iov1alpha1.Target{Kind: "Pod", Namespace: "storage", Name: "csi-1"}
			in.Policy.Spec.Exclusions.Namespaces = []string{"storage"}
		}, Refuse, ReasonExcluded, time.Time{}},

		// Circuit breaker.
		{"breaker at threshold", func(in *Input) {
			in.Runbook.Status.Breakers = []kur8iov1alpha1.Breaker{{Target: targetKey, Failures: 3}}
		}, Refuse, ReasonCircuitOpen, time.Time{}},
		{"breaker marked open", func(in *Input) {
			in.Runbook.Status.Breakers = []kur8iov1alpha1.Breaker{{Target: targetKey, Failures: 1, Open: true}}
		}, Refuse, ReasonCircuitOpen, time.Time{}},
		{"breaker below threshold", func(in *Input) {
			in.Runbook.Status.Breakers = []kur8iov1alpha1.Breaker{{Target: targetKey, Failures: 2}}
		}, Proceed, "", time.Time{}},
		{"breaker of another target", func(in *Input) {
			in.Runbook.Status.Breakers = []kur8iov1alpha1.Breaker{{Target: "Node//worker-2", Failures: 9}}
		}, Proceed, "", time.Time{}},
		{"policy threshold", func(in *Input) {
			in.Policy.Spec.RateLimits.CircuitBreakerFailures = 2
			in.Runbook.Status.Breakers = []kur8iov1alpha1.Breaker{{Target: targetKey, Failures: 2}}
		}, Refuse, ReasonCircuitOpen, time.Time{}},

		// Cooldown.
		{"in cooldown", func(in *Input) { in.History.LastRun = now.Add(-10 * time.Minute) },
			Wait, ReasonCooldown, now.Add(20 * time.Minute)},
		{"in cooldown of a runbook that does the same", func(in *Input) {
			in.History.LastRun, in.History.LastRunbook = now.Add(-10*time.Minute), "other"
		}, Wait, ReasonCooldown, now.Add(20 * time.Minute)},
		{"cooldown over", func(in *Input) { in.History.LastRun = now.Add(-31 * time.Minute) }, Proceed, "", time.Time{}},
		{"unset cooldown uses the default", func(in *Input) {
			in.Runbook.Spec.Cooldown = metav1.Duration{}
			in.History.LastRun = now.Add(-10 * time.Minute)
		}, Wait, ReasonCooldown, now.Add(20 * time.Minute)},

		// Backoff: base 1m, three failures in a row is 4m.
		{"in backoff", func(in *Input) {
			in.History.ConsecutiveFailures = 3
			in.History.LastFailure = now.Add(-3 * time.Minute)
		}, Wait, ReasonBackoff, now.Add(time.Minute)},
		{"backoff over", func(in *Input) {
			in.History.ConsecutiveFailures = 3
			in.History.LastFailure = now.Add(-5 * time.Minute)
		}, Proceed, "", time.Time{}},

		// Global rate limit: default 6 per hour.
		{"rate limit reached", func(in *Input) {
			for i := range 6 {
				in.History.StartsLastHour = append(in.History.StartsLastHour, now.Add(-time.Duration(50-i)*time.Minute))
			}
		}, Wait, ReasonRateLimit, now.Add(10 * time.Minute)},
		{"old starts do not count", func(in *Input) {
			for i := range 6 {
				in.History.StartsLastHour = append(in.History.StartsLastHour, now.Add(-time.Duration(61+i)*time.Minute))
			}
		}, Proceed, "", time.Time{}},
		{"policy rate limit", func(in *Input) {
			in.Policy.Spec.RateLimits.MaxActionsPerHour = 1
			in.History.StartsLastHour = []time.Time{now.Add(-5 * time.Minute)}
		}, Wait, ReasonRateLimit, now.Add(55 * time.Minute)},

		// Ownership.
		{"rollout restart of an Argo CD workload", func(in *Input) {
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRolloutRestart, Object: &metav1.ObjectMeta{
				Name: "coredns", Labels: map[string]string{"argocd.argoproj.io/instance": "dns"}}}}
		}, Refuse, ReasonManagedElsewhere, time.Time{}},
		{"rollout restart of an operator-owned workload", func(in *Input) {
			yes := true
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRolloutRestart, Object: &metav1.ObjectMeta{
				Name: "rook-ceph-mon-a", OwnerReferences: []metav1.OwnerReference{{Kind: "CephCluster", Name: "ceph", Controller: &yes}}}}}
		}, Refuse, ReasonManagedElsewhere, time.Time{}},
		{"rollout restart of a Flux workload", func(in *Input) {
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRolloutRestart, Object: &metav1.ObjectMeta{
				Name: "x", Labels: map[string]string{"kustomize.toolkit.fluxcd.io/name": "infra"}}}}
		}, Refuse, ReasonManagedElsewhere, time.Time{}},
		{"rollout restart of an unmanaged workload", func(in *Input) {
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRolloutRestart, Object: &metav1.ObjectMeta{Name: "coredns"}}}
		}, Proceed, "", time.Time{}},
		{"unknown owner fails closed", func(in *Input) {
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRolloutRestart}}
		}, Refuse, ReasonManagedElsewhere, time.Time{}},
		{"pod restart of a managed pod is fine", func(in *Input) {
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRestartPod, Object: &metav1.ObjectMeta{
				Name: "cilium-x", Labels: map[string]string{"argocd.argoproj.io/instance": pluginCilium}}}}
		}, Proceed, "", time.Time{}},
		{"restarting a Service's pods needs no owner check", func(in *Input) {
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRestartServicePods}}
		}, Proceed, "", time.Time{}},
		{"growing an Argo CD claim without max-size", func(in *Input) {
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionExpandPVC, Object: &metav1.ObjectMeta{
				Name: "data", Labels: map[string]string{argoInstance: "db"}}}}
		}, Refuse, ReasonManagedElsewhere, time.Time{}},
		{"growing an Argo CD claim with max-size", func(in *Input) {
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionExpandPVC, Object: &metav1.ObjectMeta{
				Name: "data", Labels: map[string]string{argoInstance: "db"},
				Annotations: map[string]string{kur8iov1alpha1.MaxSizeAnnotation: "50Gi"}}}}
		}, Proceed, "", time.Time{}},
		{"approving a kubelet CSR needs no owner check", func(in *Input) {
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionApproveKubeletServingCSR}}
		}, Proceed, "", time.Time{}},

		// No node agent.
		{"a node-side step needs the agent", func(in *Input) {
			in.NoAgent = true
			in.Runbook.Spec.Steps = nodeStep
		}, Refuse, ReasonNoAgent, time.Time{}},
		{"approval does not replace the agent", func(in *Input) {
			in.NoAgent, in.Approval = true, kur8iov1alpha1.ApprovalApproved
			in.Runbook.Spec.Steps = nodeStep
		}, Refuse, ReasonNoAgent, time.Time{}},
		{"other steps run without the agent", func(in *Input) {
			in.NoAgent = true
			in.ControlPlane = &Quorum{Members: 1}
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRestartPod}}
		}, Proceed, "", time.Time{}},
		{"without the agent quorum is not known", func(in *Input) {
			in.NoAgent = true
			in.ControlPlane = &Quorum{Members: 3, HealthyOthers: 2}
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRestartPod, ControlPlanePod: true}}
		}, Wait, ReasonQuorum, time.Time{}},

		// Blast radius and quorum.
		{"remediation running on another node", func(in *Input) { in.History.ActiveNodes = []string{"worker-2"} },
			Wait, ReasonBlastRadius, time.Time{}},
		{"only this node active", func(in *Input) { in.History.ActiveNodes = []string{nodeName} }, Proceed, "", time.Time{}},
		{"no node, no blast radius rule", func(in *Input) {
			in.Node = nil
			in.History.ActiveNodes = []string{"worker-2"}
		}, Proceed, "", time.Time{}},
		{"quorum would be lost", func(in *Input) { in.ControlPlane = &Quorum{Members: 3, HealthyOthers: 1} },
			Wait, ReasonQuorum, time.Time{}},
		{"quorum holds without the node", func(in *Input) { in.ControlPlane = &Quorum{Members: 3, HealthyOthers: 2} },
			Proceed, "", time.Time{}},
		{"five members need three others", func(in *Input) { in.ControlPlane = &Quorum{Members: 5, HealthyOthers: 2} },
			Wait, ReasonQuorum, time.Time{}},
		{"a pod that is not control plane does not need quorum", func(in *Input) {
			in.ControlPlane = &Quorum{Members: 1}
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRestartPod}}
		}, Proceed, "", time.Time{}},
		{"a control-plane pod needs quorum", func(in *Input) {
			in.ControlPlane = &Quorum{Members: 1}
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRestartPod, ControlPlanePod: true}}
		}, Wait, ReasonQuorum, time.Time{}},
		{"a rollout restart of control-plane pods needs quorum", func(in *Input) {
			in.ControlPlane = &Quorum{Members: 3, HealthyOthers: 1}
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRolloutRestart, ControlPlanePod: true,
				Object: &metav1.ObjectMeta{Name: "x"}}}
		}, Wait, ReasonQuorum, time.Time{}},
		{"restarting a static pod on a lone control plane waits", func(in *Input) {
			in.ControlPlane = &Quorum{Members: 1}
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRestartStaticPod}}
		}, Wait, ReasonQuorum, time.Time{}},
		{"restarting a static pod while the other two are healthy proceeds", func(in *Input) {
			in.ControlPlane = &Quorum{Members: 3, HealthyOthers: 2}
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRestartStaticPod}}
		}, Proceed, "", time.Time{}},
		{"one node-side step among pod steps needs quorum", func(in *Input) {
			in.ControlPlane = &Quorum{Members: 1}
			in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRestartPod},
				{Action: kur8iov1alpha1.ActionRestartSystemdUnit}}
		}, Wait, ReasonQuorum, time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := baseInput()
			tt.change(&in)
			v := Check(in)
			if v.Outcome != tt.wantOutcome {
				t.Fatalf("outcome = %s, want %s (findings %+v)", v.Outcome, tt.wantOutcome, v.Findings)
			}
			if tt.wantReason == "" {
				if len(v.Findings) != 0 {
					t.Fatalf("findings = %+v, want none", v.Findings)
				}
				return
			}
			if !hasReason(v, tt.wantReason) {
				t.Fatalf("findings = %+v, want reason %s", v.Findings, tt.wantReason)
			}
			if !v.RetryAt.Equal(tt.wantRetryAt) {
				t.Fatalf("RetryAt = %s, want %s", v.RetryAt, tt.wantRetryAt)
			}
		})
	}
}

func hasReason(v Verdict, r Reason) bool {
	for _, f := range v.Findings {
		if f.Reason == r {
			return true
		}
	}
	return false
}

// autoApprove makes the runbook high risk, named reboot, and sets the
// Policy's autoApprove.
func autoApprove(in *Input, names ...string) {
	in.Runbook.Name, in.Runbook.Spec.Risk = "reboot", kur8iov1alpha1.RiskHigh
	in.Policy.Spec.AutoApprove = names
}

func TestCheckCombinesFindings(t *testing.T) {
	t.Run("refuse wins over wait", func(t *testing.T) {
		in := baseInput()
		in.Policy.Spec.Paused = true
		in.Policy.Spec.Exclusions.Namespaces = []string{"x"}
		in.Target.Namespace = "x"
		v := Check(in)
		if v.Outcome != Refuse || !hasReason(v, ReasonPaused) || !hasReason(v, ReasonExcluded) {
			t.Fatalf("verdict = %+v, want Refuse with both findings", v)
		}
		if !v.RetryAt.IsZero() {
			t.Fatalf("RetryAt = %s, want zero for Refuse", v.RetryAt)
		}
	})
	t.Run("latest known retry", func(t *testing.T) {
		in := baseInput()
		in.History.LastRun = now.Add(-10 * time.Minute) // cooldown until +20m
		in.History.ConsecutiveFailures = 6              // backoff 32m
		in.History.LastFailure = now
		v := Check(in)
		if v.Outcome != Wait || !v.RetryAt.Equal(now.Add(32*time.Minute)) {
			t.Fatalf("verdict = %+v, want Wait until +32m", v)
		}
	})
	t.Run("unknown end wins", func(t *testing.T) {
		in := baseInput()
		in.History.LastRun = now.Add(-10 * time.Minute)
		in.Policy.Spec.Paused = true
		v := Check(in)
		if v.Outcome != Wait || !v.RetryAt.IsZero() {
			t.Fatalf("verdict = %+v, want Wait with no RetryAt", v)
		}
	})
}

func TestBackoff(t *testing.T) {
	tests := []struct {
		n    int32
		want time.Duration
	}{
		{0, 0},
		{1, time.Minute},
		{2, 2 * time.Minute},
		{3, 4 * time.Minute},
		{6, 32 * time.Minute},
		{7, time.Hour},
		{1000, time.Hour},
	}
	for _, tt := range tests {
		if got := Backoff(tt.n, time.Minute, time.Hour); got != tt.want {
			t.Errorf("Backoff(%d) = %s, want %s", tt.n, got, tt.want)
		}
	}
}

func TestWindowOpen(t *testing.T) {
	tests := []struct {
		name     string
		schedule string
		duration time.Duration
		at       time.Time
		wantOpen bool
		wantEnd  time.Time
		wantErr  bool
	}{
		{"inside", elevenUTC, 2 * time.Hour, now, true, now.Add(time.Hour), false},
		{"at the start", "0 12 * * *", time.Hour, now, true, now.Add(time.Hour), false},
		{"at the end it is closed", elevenUTC, time.Hour, now, false, time.Time{}, false},
		{"before", "0 13 * * *", time.Hour, now, false, time.Time{}, false},
		{"across midnight", "0 23 * * *", 3 * time.Hour,
			time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC), true, time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC), false},
		{"weekly, Sunday 02:00 (2026-12-13)", "0 2 * * 0", 3 * time.Hour,
			time.Date(2026, 12, 13, 4, 0, 0, 0, time.UTC), true, time.Date(2026, 12, 13, 5, 0, 0, 0, time.UTC), false},
		{"weekly, wrong day", "0 2 * * 0", 3 * time.Hour,
			time.Date(2026, 12, 14, 4, 0, 0, 0, time.UTC), false, time.Time{}, false},
		{"non-UTC now is read as UTC", elevenUTC, 2 * time.Hour,
			now.In(time.FixedZone("CET", 3600)), true, now.Add(time.Hour), false},
		{"bad schedule", "61 * * * *", time.Hour, now, false, time.Time{}, true},
		{"zero duration", elevenUTC, 0, now, false, time.Time{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := kur8iov1alpha1.MaintenanceWindow{Name: "w", Schedule: tt.schedule, Duration: d(tt.duration)}
			open, end, err := WindowOpen(w, tt.at)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if open != tt.wantOpen || !end.Equal(tt.wantEnd) {
				t.Fatalf("WindowOpen = %v, %s; want %v, %s", open, end, tt.wantOpen, tt.wantEnd)
			}
		})
	}
}

const (
	pluginCilium = "cilium"
	actionResync = "Resync"
)

// usePlugin makes the runbook one plugin step, listed in the Policy, its
// action declared with risk by the plugin on one node.
func usePlugin(in *Input, risk kur8iov1alpha1.Risk) {
	in.Runbook.Spec.Steps = []kur8iov1alpha1.Step{{Name: "resync", Action: kur8iov1alpha1.Action{
		Type: kur8iov1alpha1.ActionPlugin, Plugin: &kur8iov1alpha1.PluginAction{Plugin: pluginCilium, Action: actionResync}}}}
	in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionPlugin}}
	in.Policy.Spec.Plugins = []kur8iov1alpha1.PluginPolicy{{Name: pluginCilium, Actions: []kur8iov1alpha1.PluginCall{actionResync}}}
	in.Policy.Status.Plugins = []kur8iov1alpha1.PluginStatus{{Name: pluginCilium, Node: nodeName,
		Actions: []kur8iov1alpha1.PluginActionStatus{{Name: actionResync, Risk: risk, DryRun: true}}}}
}

func TestSameActions(t *testing.T) {
	restart := func(unit string) kur8iov1alpha1.Step {
		return kur8iov1alpha1.Step{Name: "a step", Action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartSystemdUnit,
			RestartSystemdUnit: &kur8iov1alpha1.RestartSystemdUnitAction{Unit: unit}}}
	}
	named := restart("k3s.service")
	named.Name, named.Timeout = "another name", metav1.Duration{Duration: time.Minute}
	tests := []struct {
		name string
		a, b []kur8iov1alpha1.Step
		want bool
	}{
		{"the same", []kur8iov1alpha1.Step{restart("k3s.service")}, []kur8iov1alpha1.Step{restart("k3s.service")}, true},
		{"another name and timeout", []kur8iov1alpha1.Step{restart("k3s.service")}, []kur8iov1alpha1.Step{named}, true},
		{"another unit", []kur8iov1alpha1.Step{restart("k3s.service")}, []kur8iov1alpha1.Step{restart("k3s-agent.service")}, false},
		{"one step more", []kur8iov1alpha1.Step{restart("a")}, []kur8iov1alpha1.Step{restart("a"), restart("b")}, false},
		{"another order", []kur8iov1alpha1.Step{restart("a"), restart("b")}, []kur8iov1alpha1.Step{restart("b"), restart("a")}, false},
		{"another action", []kur8iov1alpha1.Step{restart("a")},
			[]kur8iov1alpha1.Step{{Name: "a step", Action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRebootNode}}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, b := &kur8iov1alpha1.KuratioRunbook{}, &kur8iov1alpha1.KuratioRunbook{}
			a.Spec.Steps, b.Spec.Steps = tt.a, tt.b
			if got := SameActions(a, b); got != tt.want {
				t.Errorf("SameActions = %v, want %v", got, tt.want)
			}
		})
	}
}
