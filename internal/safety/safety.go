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
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/robfig/cron/v3"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/pkg/decision"
)

// Defaults used when there is no Policy, or a field is unset. They match the
// CRD defaults.
const (
	DefaultMaxActionsPerHour      = 6
	DefaultBackoffBase            = time.Minute
	DefaultBackoffMax             = time.Hour
	DefaultCircuitBreakerFailures = 3
	DefaultCooldown               = 30 * time.Minute
)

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
type Reason = decision.Reason

const (
	ReasonModeObserve             = decision.ReasonModeObserve
	ReasonAwaitingApproval        = decision.ReasonAwaitingApproval
	ReasonNoAgent                 = decision.ReasonNoAgent
	ReasonPluginNotAllowed        = decision.ReasonPluginNotAllowed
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
	// The next ones are only for Kuratio Workloads.
	ReasonOtherNamespace Reason = "OtherNamespace"
	ReasonNoRight        Reason = "NoRightToRepair"
	ReasonNamespaceBusy  Reason = "NamespaceBusy"
	ReasonPlatformLimit  Reason = "PlatformRateLimit"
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
	// for RolloutRestart, the node for Cordon, Drain and the out-of-service
	// taint. nil when it could not
	// be read; steps that change desired state are then refused.
	Object *metav1.ObjectMeta
	// ControlPlanePod is set when a pod the step acts on is a control-plane
	// component (kube-apiserver, etcd, kube-scheduler,
	// kube-controller-manager), or when that could not be ruled out.
	ControlPlanePod bool
}

// History is what has happened before, gathered by the caller.
type History struct {
	// LastRun is when this runbook, or another one that does the same (see
	// SameActions), last started on this target. Zero if never.
	LastRun time.Time
	// LastRunbook is the name of the one that ran.
	LastRunbook string
	// StartsLastHour are the start times of all remediations in the cluster
	// within the last hour, dry runs excluded.
	StartsLastHour []time.Time
	// ConsecutiveFailures counts failed remediations in a row on this target,
	// any runbook.
	ConsecutiveFailures int32
	// RunbookFailures counts failed remediations in a row on this target by
	// this runbook. Only for Kuratio Workloads: see Tenant.
	RunbookFailures int32
	// LastFailure is when the last of those in ConsecutiveFailures failed.
	LastFailure time.Time
	// ActiveNodes are the nodes with a remediation running right now, this
	// one excluded.
	ActiveNodes []string
}

// Tenant is what the gate must know in Kuratio Workloads.
type Tenant struct {
	// Namespace of the remediation, the only one it may act in.
	Namespace string
	// CanRepair says that a RoleBinding there gives Kuratio the right to.
	CanRepair bool
	// Active is another remediation that runs in the namespace now, if any.
	Active string
	// PlatformStarts are the start times of the remediations of all namespaces
	// within the last hour, and PlatformLimit how many there may be.
	PlatformStarts []time.Time
	PlatformLimit  int
}

// Input is everything the gate needs. The caller reads it from the API.
type Input struct {
	Now time.Time

	// Policy is the cluster Policy, or nil if there is none.
	Policy *kur8iov1alpha1.KuratioPolicy
	// Runbook to run. Its status carries the circuit-breaker state.
	Runbook *kur8iov1alpha1.KuratioRunbook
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

	// Tenant is set in Kuratio Workloads, where the remediation belongs to a
	// team's namespace. nil in Kuratio for the cluster.
	Tenant *Tenant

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
	checkDecision,
	checkPause,
	checkMaintenance,
	checkExclusions,
	checkCircuitBreaker,
	checkCooldown,
	checkBackoff,
	checkRateLimit,
	checkOwnership,
	checkBlastRadius,
	checkEtcdUnknown,
	checkTenant,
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

// checkDecision applies what the Policy and the Runbook settle by themselves:
// mode, risk, approval, the node agent and the plugin actions.
func checkDecision(in Input) []Finding {
	d := decision.Decide(decision.Input{Policy: in.Policy, Runbook: in.Runbook, NoAgent: in.NoAgent, LastResort: in.LastResort})
	switch d.Next {
	case decision.Run, decision.Approval:
	default:
		return refuse(d.Reason, "%s", d.Message)
	}
	switch {
	case in.Approval == kur8iov1alpha1.ApprovalRejected:
		return refuse(ReasonRejected, "rejected by a human")
	case d.Next == decision.Approval && in.Approval != kur8iov1alpha1.ApprovalApproved:
		return wait(d.Reason, time.Time{}, "%s", d.Message)
	}
	return nil
}

func paused(meta metav1.ObjectMeta) bool {
	return meta.Annotations[kur8iov1alpha1.PauseAnnotation] == "true"
}

func checkPause(in Input) []Finding {
	var fs []Finding
	if in.Policy != nil && (in.Policy.Spec.Paused || paused(in.Policy.ObjectMeta)) {
		what := "the cluster is"
		if in.Tenant != nil {
			what = "repairs are"
		}
		fs = append(fs, wait(ReasonPaused, time.Time{}, "%s paused", what)...)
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

// SameActions reports whether two runbooks do the same: the same actions with
// the same parameters, in the same order. Names, timeouts, preconditions and
// risk may differ.
func SameActions(a, b *kur8iov1alpha1.KuratioRunbook) bool {
	return slices.EqualFunc(a.Spec.Steps, b.Spec.Steps, func(x, y kur8iov1alpha1.Step) bool {
		return equality.Semantic.DeepEqual(x.Action, y.Action)
	})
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
		if b := in.History.LastRunbook; b != "" && b != in.Runbook.Name {
			return wait(ReasonCooldown, until, "runbook %s, which does the same as %s, ran on this target at %s; cooldown is %s",
				b, in.Runbook.Name, in.History.LastRun.Format(time.RFC3339), cooldown)
		}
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
	n, retry := overLimit(in.History.StartsLastHour, limit, in.Now)
	if n == 0 {
		return nil
	}
	return wait(ReasonRateLimit, retry, "%d remediations started in the last hour; the limit is %d", n, limit)
}

// overLimit returns how many of the starts are in the last hour if that is
// the limit or more, and when there is room again. Else it returns 0.
func overLimit(starts []time.Time, limit int, now time.Time) (int, time.Time) {
	hourAgo := now.Add(-time.Hour)
	var recent []time.Time
	for _, t := range starts {
		if t.After(hourAgo) {
			recent = append(recent, t)
		}
	}
	if len(recent) < limit {
		return 0, time.Time{}
	}
	// The limit frees up when enough of the oldest starts leave the hour.
	slices.SortFunc(recent, func(a, b time.Time) int { return a.Compare(b) })
	return len(recent), recent[len(recent)-limit].Add(time.Hour)
}

// checkTenant holds the rules of Kuratio Workloads: a remediation stays in its
// own namespace and needs a right that the team gave, one runs at a time in a
// namespace, and all namespaces together have a limit too. When something that
// all teams use breaks, such as DNS, every team's pods look sick at once.
func checkTenant(in Input) []Finding {
	t := in.Tenant
	if t == nil {
		return nil
	}
	var fs []Finding
	if t.Namespace == "" || in.Target.Namespace != t.Namespace {
		fs = append(fs, refuse(ReasonOtherNamespace, "the target is not in the remediation's own namespace")...)
	}
	for _, s := range in.Steps {
		// The other actions name their own objects, or act on nodes.
		if s.Action != kur8iov1alpha1.ActionRestartPod {
			fs = append(fs, refuse(ReasonOtherNamespace, "%s is not an action for workloads", s.Action)...)
		}
	}
	if !t.CanRepair {
		fs = append(fs, wait(ReasonNoRight, time.Time{},
			"Kuratio has no right to repair in namespace %s: a RoleBinding is missing", t.Namespace)...)
	}
	if t.Active != "" {
		fs = append(fs, wait(ReasonNamespaceBusy, time.Time{},
			"remediation %s is still running in this namespace; one at a time", t.Active)...)
	}
	// The message has no count: it would tell a team about the others.
	if n, retry := overLimit(t.PlatformStarts, t.PlatformLimit, in.Now); n > 0 {
		fs = append(fs, wait(ReasonPlatformLimit, retry,
			"the platform's limit of remediations per hour, for all namespaces together, is reached")...)
	}
	return fs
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
		kur8iov1alpha1.ActionEtcdDefragment, kur8iov1alpha1.ActionReleaseStaleIPs, kur8iov1alpha1.ActionRemoveUnusedImages,
		kur8iov1alpha1.ActionVacuumJournal, kur8iov1alpha1.ActionRestartTimeSync, kur8iov1alpha1.ActionPlugin,
		kur8iov1alpha1.ActionFlushStaleConntrack,
		// Deletes the Service's pods, like RestartPod; approves a CSR, which
		// no GitOps tool or operator manages.
		kur8iov1alpha1.ActionRestartServicePods, kur8iov1alpha1.ActionApproveKubeletServingCSR,
		// Deletes a provisioner's leader pod, like RestartPod; deletes the
		// VolumeAttachment of a Node that is gone: no one declares it, the
		// attach-detach controller makes it for a node.
		kur8iov1alpha1.ActionRestartProvisioner, kur8iov1alpha1.ActionDeleteVolumeAttachment,
		// Deletes pods that have ended and been replaced.
		kur8iov1alpha1.ActionRemoveFailedPods:
		return false
	default:
		// RolloutRestart, Cordon, Drain, the out-of-service taint and any
		// action added later.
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
	case kur8iov1alpha1.ActionRemoveOutOfServiceTaint:
		// Gives the node back.
		return false
	default:
		// RestartSystemdUnit, Cordon, Drain, MarkNodeOutOfService and any
		// action added later.
		return true
	}
}

// checkEtcdUnknown holds steps on a control-plane component's pod when there is
// no node agent. The quorum rule counts members with a faulty etcd incident as
// down, and only the agent makes those.
func checkEtcdUnknown(in Input) []Finding {
	if !in.NoAgent || in.ControlPlane == nil ||
		!slices.ContainsFunc(in.Steps, func(s StepTarget) bool { return s.ControlPlanePod }) {
		return nil
	}
	return wait(ReasonQuorum, time.Time{},
		"without the node agent the health of the etcd members is not known, so quorum is not either")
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
