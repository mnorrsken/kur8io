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

// Package safety is the gate every remediation passes before and while it
// runs. It holds the safety model from the design: modes, risk levels,
// approval, pause, maintenance windows, exclusions, circuit breaker,
// cooldown, backoff, the global rate limit, ownership, blast radius and
// quorum. It is pure: callers gather the state, the gate only decides.
//
// The gate fails closed. When it cannot tell whether an action is safe, such
// as with an invalid schedule or an unknown owner, it does not proceed.
package safety

import (
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/robfig/cron/v3"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// Defaults used when there is no Policy, or a field is unset. They match the
// CRD defaults.
const (
	DefaultMode                   = kur8iov1alpha1.ModeObserve
	DefaultMaxActionsPerHour      = 6
	DefaultBackoffBase            = time.Minute
	DefaultBackoffMax             = time.Hour
	DefaultCircuitBreakerFailures = 3
	DefaultCooldown               = 30 * time.Minute
)

// Route says what happens to a diagnosed incident.
type Route int

const (
	// RouteRecord: record the incident only; create no remediation.
	RouteRecord Route = iota
	// RouteApproval: create a remediation that waits for a human.
	RouteApproval
	// RouteAutomatic: create a remediation that runs without a human.
	RouteAutomatic
)

func (r Route) String() string {
	return [...]string{"Record", "Approval", "Automatic"}[r]
}

// ModeFor returns the mode of a domain. Without a Policy every domain is in
// observe mode.
//
// A domain set to enforce is in suggest until the Policy's status says its
// soak is over (see SoakKey and SoakPeriod).
func ModeFor(policy *kur8iov1alpha1.Policy, domain kur8iov1alpha1.Domain) kur8iov1alpha1.Mode {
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
func SpecMode(policy *kur8iov1alpha1.Policy, domain kur8iov1alpha1.Domain) kur8iov1alpha1.Mode {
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
func SoakKey(policy *kur8iov1alpha1.Policy, domain kur8iov1alpha1.Domain) string {
	for _, d := range policy.Spec.Domains {
		if d.Name == domain {
			return string(domain)
		}
	}
	return SoakAll
}

// SoakPeriod is the Policy's soak period.
func SoakPeriod(policy *kur8iov1alpha1.Policy) time.Duration {
	if policy == nil || policy.Spec.SoakPeriod == nil {
		return DefaultSoak
	}
	return policy.Spec.SoakPeriod.Duration
}

// AutoApproveAll in the Policy's autoApprove names every high-risk runbook.
const AutoApproveAll = "*"

// AutoApproved reports whether the Policy lets this runbook run without
// approval in enforce although its risk is high.
func AutoApproved(policy *kur8iov1alpha1.Policy, runbook string) bool {
	return policy != nil && (slices.Contains(policy.Spec.AutoApprove, AutoApproveAll) ||
		(runbook != "" && slices.Contains(policy.Spec.AutoApprove, runbook)))
}

// RouteFor maps a mode and a runbook's risk to a route. Only a low-risk
// runbook in enforce mode runs without approval (checkMode knows the two
// exceptions: the Policy's autoApprove and an offline last resort). An
// unknown mode or risk is treated as the safest value.
func RouteFor(mode kur8iov1alpha1.Mode, risk kur8iov1alpha1.Risk) Route {
	switch mode {
	case kur8iov1alpha1.ModeEnforce:
		if risk == kur8iov1alpha1.RiskLow {
			return RouteAutomatic
		}
		return RouteApproval
	case kur8iov1alpha1.ModeSuggest:
		return RouteApproval
	default:
		return RouteRecord
	}
}

// Outcome is the gate's decision.
type Outcome int

const (
	// Proceed: the remediation may run now.
	Proceed Outcome = iota
	// Wait: not now. Ask again at RetryAt, or when the state changes if
	// RetryAt is zero.
	Wait
	// Refuse: never for this remediation. It ends and the incident escalates
	// to a human.
	Refuse
)

func (o Outcome) String() string {
	return [...]string{"Proceed", "Wait", "Refuse"}[o]
}

// Reason identifies one rule that stopped a remediation.
type Reason string

const (
	ReasonModeObserve      Reason = "ModeObserve"
	ReasonAwaitingApproval Reason = "AwaitingApproval"
	ReasonRejected         Reason = "Rejected"
	ReasonPaused           Reason = "Paused"
	ReasonMaintenance      Reason = "MaintenanceWindow"
	ReasonExcluded         Reason = "Excluded"
	ReasonInvalidPolicy    Reason = "InvalidPolicy"
	ReasonCircuitOpen      Reason = "CircuitOpen"
	ReasonCooldown         Reason = "Cooldown"
	ReasonBackoff          Reason = "Backoff"
	ReasonRateLimit        Reason = "RateLimit"
	ReasonManagedElsewhere Reason = "ManagedElsewhere"
	ReasonBlastRadius      Reason = "BlastRadius"
	ReasonQuorum           Reason = "QuorumAtRisk"
	ReasonNoAgent          Reason = "NoNodeAgent"
)

// Finding is one rule that stopped a remediation.
type Finding struct {
	Reason  Reason
	Outcome Outcome
	Message string
	// RetryAt is when this rule stops blocking, if known.
	RetryAt time.Time
}

// Verdict is the combined decision of all rules.
type Verdict struct {
	Outcome Outcome
	// Findings lists every rule that blocked, not just the first, so the
	// remediation's status can show all of them.
	Findings []Finding
	// RetryAt is the latest RetryAt of the Wait findings, or zero if any Wait
	// finding has no known end. Only set when Outcome is Wait.
	RetryAt time.Time
}

// Quorum describes the control-plane or etcd group the target node belongs to.
type Quorum struct {
	// Members is the size of the group, the target node included.
	Members int
	// HealthyOthers counts healthy members other than the target node.
	HealthyOthers int
}

// StepTarget is what one runbook step acts on.
type StepTarget struct {
	Action kur8iov1alpha1.ActionType
	// Object is the metadata of the object the step writes to: the workload
	// for RolloutRestart, the node for Cordon and Drain. nil when it could not
	// be read; steps that change desired state are then refused.
	Object *metav1.ObjectMeta
	// ControlPlanePod is set when a pod the step acts on is a control-plane
	// component (kube-apiserver, etcd, kube-scheduler,
	// kube-controller-manager), or when that could not be ruled out.
	ControlPlanePod bool
	// NodeSide is set when the node agent runs the step.
	NodeSide bool
}

// History is what has happened before, gathered by the caller.
type History struct {
	// LastRun is when this runbook last started on this target. Zero if never.
	LastRun time.Time
	// StartsLastHour are the start times of all remediations in the cluster
	// within the last hour, dry runs excluded.
	StartsLastHour []time.Time
	// ConsecutiveFailures counts failed remediations in a row on this target,
	// any runbook.
	ConsecutiveFailures int32
	// LastFailure is when the last of those failed.
	LastFailure time.Time
	// ActiveNodes are the nodes with a remediation running right now, this
	// one excluded.
	ActiveNodes []string
}

// Input is everything the gate needs. The caller reads it from the API.
type Input struct {
	Now time.Time

	// Policy is the cluster Policy, or nil if there is none.
	Policy *kur8iov1alpha1.Policy
	// Runbook to run. Its status carries the circuit-breaker state.
	Runbook *kur8iov1alpha1.Runbook
	// Target of the remediation.
	Target kur8iov1alpha1.Target
	// Approval set on the remediation by a human, if any.
	Approval kur8iov1alpha1.Approval

	// Node the remediation acts on, or nil if it acts on no single node.
	Node *corev1.Node
	// Namespace of the target, or nil for cluster-scoped targets.
	Namespace *corev1.Namespace
	// ControlPlane is set when Node is a control-plane or etcd member.
	ControlPlane *Quorum

	Steps   []StepTarget
	History History

	// NoAgent is set when Kuratio runs without the node agent: nobody can run
	// a node-side step, and nobody checks the etcd members.
	NoAgent bool

	// LastResort is set only by the node agent while it cannot reach the
	// API, for a last-resort runbook on its own node after the lower-risk
	// runbook for the same fault failed. In enforce mode the runbook then
	// runs without approval even if its risk is high: nobody can approve.
	LastResort bool
}

// Check runs every rule and combines the findings. The order of the rules
// does not matter: all of them always run.
func Check(in Input) Verdict {
	fs := make([]Finding, 0, len(rules))
	for _, rule := range rules {
		fs = append(fs, rule(in)...)
	}
	return combine(fs)
}

var rules = []func(Input) []Finding{
	checkMode,
	checkPause,
	checkMaintenance,
	checkExclusions,
	checkCircuitBreaker,
	checkCooldown,
	checkBackoff,
	checkRateLimit,
	checkOwnership,
	checkBlastRadius,
	checkPlugins,
	checkAgent,
}

func combine(fs []Finding) Verdict {
	v := Verdict{Outcome: Proceed, Findings: fs}
	unknownEnd := false
	for _, f := range fs {
		v.Outcome = max(v.Outcome, f.Outcome)
		if f.Outcome == Wait {
			if f.RetryAt.IsZero() {
				unknownEnd = true
			} else if f.RetryAt.After(v.RetryAt) {
				v.RetryAt = f.RetryAt
			}
		}
	}
	if v.Outcome != Wait || unknownEnd {
		v.RetryAt = time.Time{}
	}
	return v
}

func wait(r Reason, retryAt time.Time, format string, args ...any) []Finding {
	return []Finding{{Reason: r, Outcome: Wait, Message: fmt.Sprintf(format, args...), RetryAt: retryAt}}
}

func refuse(r Reason, format string, args ...any) []Finding {
	return []Finding{{Reason: r, Outcome: Refuse, Message: fmt.Sprintf(format, args...)}}
}

func checkMode(in Input) []Finding {
	domain := in.Runbook.Spec.Domain
	mode := ModeFor(in.Policy, domain)
	risk := Risk(in.Runbook, in.Policy)
	route := RouteFor(mode, risk)
	if route == RouteApproval && in.LastResort && mode == kur8iov1alpha1.ModeEnforce && in.Runbook.Spec.LastResort {
		route = RouteAutomatic
	}
	if route == RouteApproval && mode == kur8iov1alpha1.ModeEnforce && AutoApproved(in.Policy, in.Runbook.Name) {
		route = RouteAutomatic
	}
	switch route {
	case RouteRecord:
		return refuse(ReasonModeObserve, "domain %s is in %s mode", domain, mode)
	case RouteApproval:
		switch in.Approval {
		case kur8iov1alpha1.ApprovalApproved:
			return nil
		case kur8iov1alpha1.ApprovalRejected:
			return refuse(ReasonRejected, "rejected by a human")
		default:
			return wait(ReasonAwaitingApproval, time.Time{},
				"needs approval: domain %s is in %s mode and the runbook risk is %s", domain, mode, risk)
		}
	}
	if in.Approval == kur8iov1alpha1.ApprovalRejected {
		return refuse(ReasonRejected, "rejected by a human")
	}
	return nil
}

func paused(meta metav1.ObjectMeta) bool {
	return meta.Annotations[kur8iov1alpha1.PauseAnnotation] == "true"
}

func checkPause(in Input) []Finding {
	var fs []Finding
	if in.Policy != nil && (in.Policy.Spec.Paused || paused(in.Policy.ObjectMeta)) {
		fs = append(fs, wait(ReasonPaused, time.Time{}, "the cluster is paused")...)
	}
	if in.Node != nil && paused(in.Node.ObjectMeta) {
		fs = append(fs, wait(ReasonPaused, time.Time{}, "node %s is paused", in.Node.Name)...)
	}
	if in.Namespace != nil && paused(in.Namespace.ObjectMeta) {
		fs = append(fs, wait(ReasonPaused, time.Time{}, "namespace %s is paused", in.Namespace.Name)...)
	}
	return fs
}

// checkMaintenance waits while any window is open. A window opens at each
// time its schedule matches (UTC) and stays open for its duration.
func checkMaintenance(in Input) []Finding {
	if in.Policy == nil {
		return nil
	}
	var fs []Finding
	for _, w := range in.Policy.Spec.MaintenanceWindows {
		open, end, err := WindowOpen(w, in.Now)
		switch {
		case err != nil:
			fs = append(fs, wait(ReasonInvalidPolicy, time.Time{}, "maintenance window %s: %v", w.Name, err)...)
		case open:
			fs = append(fs, wait(ReasonMaintenance, end, "maintenance window %s is open until %s",
				w.Name, end.Format(time.RFC3339))...)
		}
	}
	return fs
}

// WindowOpen reports whether w is open at now and, if so, when it closes. The
// Policy controller also uses it to validate schedules.
func WindowOpen(w kur8iov1alpha1.MaintenanceWindow, now time.Time) (bool, time.Time, error) {
	sched, err := cron.ParseStandard(w.Schedule)
	if err != nil {
		return false, time.Time{}, fmt.Errorf("parsing schedule %q: %w", w.Schedule, err)
	}
	d := w.Duration.Duration
	if d <= 0 {
		return false, time.Time{}, fmt.Errorf("duration %s is not positive", d)
	}
	now = now.UTC()
	// The first start after now-d is the only one whose window can still be
	// open at now.
	start := sched.Next(now.Add(-d))
	if start.IsZero() || start.After(now) {
		return false, time.Time{}, nil
	}
	return true, start.Add(d), nil
}

func checkExclusions(in Input) []Finding {
	if in.Policy == nil {
		return nil
	}
	ex := in.Policy.Spec.Exclusions
	var fs []Finding
	if in.Node != nil && ex.NodeSelector != nil {
		sel, err := metav1.LabelSelectorAsSelector(ex.NodeSelector)
		switch {
		case err != nil:
			fs = append(fs, wait(ReasonInvalidPolicy, time.Time{}, "exclusions.nodeSelector: %v", err)...)
		case !sel.Empty() && sel.Matches(labels.Set(in.Node.Labels)):
			fs = append(fs, refuse(ReasonExcluded, "node %s is excluded by the Policy", in.Node.Name)...)
		}
	}
	if in.Target.Namespace != "" && slices.Contains(ex.Namespaces, in.Target.Namespace) {
		fs = append(fs, refuse(ReasonExcluded, "namespace %s is excluded by the Policy", in.Target.Namespace)...)
	}
	return fs
}

// TargetKey is how a target is named in the circuit-breaker status.
func TargetKey(t kur8iov1alpha1.Target) string {
	return t.Kind + "/" + t.Namespace + "/" + t.Name
}

func checkCircuitBreaker(in Input) []Finding {
	limit := int32(DefaultCircuitBreakerFailures)
	if in.Policy != nil && in.Policy.Spec.RateLimits.CircuitBreakerFailures > 0 {
		limit = in.Policy.Spec.RateLimits.CircuitBreakerFailures
	}
	key := TargetKey(in.Target)
	for _, b := range in.Runbook.Status.Breakers {
		if b.Target == key && (b.Open || b.Failures >= limit) {
			return refuse(ReasonCircuitOpen, "runbook %s is disabled for %s after %d failed verifications",
				in.Runbook.Name, key, b.Failures)
		}
	}
	return nil
}

func checkCooldown(in Input) []Finding {
	if in.History.LastRun.IsZero() {
		return nil
	}
	cooldown := in.Runbook.Spec.Cooldown.Duration
	if cooldown <= 0 {
		cooldown = DefaultCooldown
	}
	until := in.History.LastRun.Add(cooldown)
	if in.Now.Before(until) {
		return wait(ReasonCooldown, until, "runbook %s ran on this target at %s; cooldown is %s",
			in.Runbook.Name, in.History.LastRun.Format(time.RFC3339), cooldown)
	}
	return nil
}

// Backoff returns the wait after n consecutive failures: base doubled for
// each failure after the first, capped at max.
func Backoff(n int32, base, maxWait time.Duration) time.Duration {
	if n <= 0 {
		return 0
	}
	d := base
	for i := int32(1); i < n; i++ {
		if d >= maxWait/2 {
			return maxWait
		}
		d *= 2
	}
	return min(d, maxWait)
}

func checkBackoff(in Input) []Finding {
	h := in.History
	if h.ConsecutiveFailures <= 0 || h.LastFailure.IsZero() {
		return nil
	}
	base, maxWait := DefaultBackoffBase, DefaultBackoffMax
	if in.Policy != nil {
		if d := in.Policy.Spec.RateLimits.BackoffBase.Duration; d > 0 {
			base = d
		}
		if d := in.Policy.Spec.RateLimits.BackoffMax.Duration; d > 0 {
			maxWait = d
		}
	}
	until := h.LastFailure.Add(Backoff(h.ConsecutiveFailures, base, maxWait))
	if in.Now.Before(until) {
		return wait(ReasonBackoff, until, "%d failed remediations in a row on this target", h.ConsecutiveFailures)
	}
	return nil
}

func checkRateLimit(in Input) []Finding {
	limit := DefaultMaxActionsPerHour
	if in.Policy != nil && in.Policy.Spec.RateLimits.MaxActionsPerHour > 0 {
		limit = int(in.Policy.Spec.RateLimits.MaxActionsPerHour)
	}
	hourAgo := in.Now.Add(-time.Hour)
	var recent []time.Time
	for _, t := range in.History.StartsLastHour {
		if t.After(hourAgo) {
			recent = append(recent, t)
		}
	}
	if len(recent) < limit {
		return nil
	}
	// The limit frees up when enough of the oldest starts leave the hour.
	slices.SortFunc(recent, func(a, b time.Time) int { return a.Compare(b) })
	retry := recent[len(recent)-limit].Add(time.Hour)
	return wait(ReasonRateLimit, retry, "%d remediations started in the last hour; the limit is %d", len(recent), limit)
}

// changesDesiredState reports whether an action writes to an object's spec.
// Restarting a pod or a systemd unit does not: the pod's controller and the
// unit file stay as they are. A plugin action acts on its node, like the
// other node-side actions; the admin lists it in the Policy, and its risk is
// the plugin's.
func changesDesiredState(a kur8iov1alpha1.ActionType) bool {
	switch a {
	case kur8iov1alpha1.ActionRestartPod, kur8iov1alpha1.ActionRestartSystemdUnit,
		kur8iov1alpha1.ActionFreeMemory, kur8iov1alpha1.ActionRebootNode, kur8iov1alpha1.ActionRestartStaticPod,
		kur8iov1alpha1.ActionEtcdDefragment, kur8iov1alpha1.ActionReleaseStaleIPs, kur8iov1alpha1.ActionPlugin,
		// Deletes the Service's pods, like RestartPod; approves a CSR, which
		// no GitOps tool or operator manages.
		kur8iov1alpha1.ActionRestartServicePods, kur8iov1alpha1.ActionApproveKubeletServingCSR,
		// Deletes a provisioner's leader pod, like RestartPod; deletes the
		// VolumeAttachment of a Node that is gone: no one declares it, the
		// attach-detach controller makes it for a node.
		kur8iov1alpha1.ActionRestartProvisioner, kur8iov1alpha1.ActionDeleteVolumeAttachment:
		return false
	default:
		// RolloutRestart, Cordon, Drain and any action added later.
		return true
	}
}

// ManagedBy returns who else manages an object, or "" if nobody does: a
// controlling owner reference, Argo CD or Flux.
func ManagedBy(meta *metav1.ObjectMeta) string {
	if ref := metav1.GetControllerOfNoCopy(meta); ref != nil {
		return fmt.Sprintf("controller %s %s", ref.Kind, ref.Name)
	}
	switch {
	case meta.Labels["argocd.argoproj.io/instance"] != "":
		return "Argo CD application " + meta.Labels["argocd.argoproj.io/instance"]
	case meta.Annotations["argocd.argoproj.io/tracking-id"] != "":
		return "Argo CD (" + meta.Annotations["argocd.argoproj.io/tracking-id"] + ")"
	case meta.Labels["kustomize.toolkit.fluxcd.io/name"] != "":
		return "Flux Kustomization " + meta.Labels["kustomize.toolkit.fluxcd.io/name"]
	case meta.Labels["helm.toolkit.fluxcd.io/name"] != "":
		return "Flux HelmRelease " + meta.Labels["helm.toolkit.fluxcd.io/name"]
	}
	return ""
}

func checkOwnership(in Input) []Finding {
	var fs []Finding
	for _, s := range in.Steps {
		if !changesDesiredState(s.Action) {
			continue
		}
		if s.Object == nil {
			fs = append(fs, refuse(ReasonManagedElsewhere,
				"%s would change an object whose owner could not be checked", s.Action)...)
			continue
		}
		// The max-size annotation is the owner's consent to grow a claim;
		// ExpandPVC itself never grows a managed claim past it.
		if s.Action == kur8iov1alpha1.ActionExpandPVC && s.Object.Annotations[kur8iov1alpha1.MaxSizeAnnotation] != "" {
			continue
		}
		if by := ManagedBy(s.Object); by != "" {
			fs = append(fs, refuse(ReasonManagedElsewhere, "%s would change %s, which is managed by %s",
				s.Action, s.Object.Name, by)...)
		}
	}
	return fs
}

// needsQuorum reports whether a step on a control-plane node must keep
// quorum: node-side actions do, and so do pod actions on a control-plane
// component. Restarting another pod there, such as CoreDNS or a CNI agent,
// does not take the node out of the control plane.
func needsQuorum(s StepTarget) bool {
	switch s.Action {
	case kur8iov1alpha1.ActionRestartPod, kur8iov1alpha1.ActionRolloutRestart:
		return s.ControlPlanePod
	case kur8iov1alpha1.ActionFreeMemory:
		// Never kills static pods or kube-system, so no control-plane
		// component.
		return false
	default:
		// RestartSystemdUnit, Cordon, Drain and any action added later.
		return true
	}
}

// checkAgent holds what cannot be done, or not safely, without the node agent.
// The quorum rule counts members with a faulty etcd incident as down, and
// only the agent makes those: without it a control-plane component's pod is
// left alone.
func checkAgent(in Input) []Finding {
	if !in.NoAgent {
		return nil
	}
	var fs []Finding
	if i := slices.IndexFunc(in.Steps, func(s StepTarget) bool { return s.NodeSide }); i >= 0 {
		fs = append(fs, refuse(ReasonNoAgent, "%s needs the node agent, which is turned off", in.Steps[i].Action)...)
	}
	if in.ControlPlane != nil && slices.ContainsFunc(in.Steps, func(s StepTarget) bool { return s.ControlPlanePod }) {
		fs = append(fs, wait(ReasonQuorum, time.Time{},
			"without the node agent the health of the etcd members is not known, so quorum is not either")...)
	}
	return fs
}

func checkBlastRadius(in Input) []Finding {
	if in.Node == nil {
		return nil
	}
	var fs []Finding
	others := slices.DeleteFunc(slices.Clone(in.History.ActiveNodes), func(n string) bool { return n == in.Node.Name })
	if len(others) > 0 {
		fs = append(fs, wait(ReasonBlastRadius, time.Time{},
			"a remediation is already running on node %s; one node at a time", others[0])...)
	}
	if q := in.ControlPlane; q != nil && slices.ContainsFunc(in.Steps, needsQuorum) {
		need := q.Members/2 + 1
		if q.HealthyOthers < need {
			fs = append(fs, wait(ReasonQuorum, time.Time{},
				"node %s is a control-plane member; without it %d of %d members are healthy and quorum needs %d",
				in.Node.Name, q.HealthyOthers, q.Members, need)...)
		}
	}
	return fs
}
