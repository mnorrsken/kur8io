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
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/actions"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/metrics"
	"github.com/mnorrsken/kur8io/internal/pluginclient"
	"github.com/mnorrsken/kur8io/internal/safety"
	"github.com/mnorrsken/kur8io/pkg/decision"
)

// Reasons of the Progressing condition, besides the safety-gate reasons.
const (
	ReasonStarted   = "Started"
	ReasonRunning   = "Running"
	ReasonVerifying = "Verifying"
	ReasonSucceeded = "Succeeded"
	ReasonFailed    = "Failed"
	ReasonSkipped   = "Skipped"
	ReasonRejected  = "Rejected"
	ReasonBlocked   = "Blocked"
)

// Defaults when a field is unset.
const (
	defaultVerificationDelay = 30 * time.Second
	defaultCheckInterval     = 30 * time.Second
	// waitRetry is how often a remediation that waits with no known end
	// (pause, blast radius, quorum) looks again.
	waitRetry = time.Minute
	// podPoll is how often a running RestartPod or Drain looks again.
	podPoll = 5 * time.Second
	// maxBreakers matches the CRD's maxItems on status.breakers.
	maxBreakers = 256
)

// Node labels that mark a control-plane or etcd member, on kubeadm and k3s.
var controlPlaneLabels = []string{
	"node-role.kubernetes.io/control-plane",
	"node-role.kubernetes.io/master",
	"node-role.kubernetes.io/etcd",
}

// RemediationReconciler runs Remediations: the safety gate, then the steps
// in order, then verification. Steps that act on the node itself are left
// for the node agent, which reports back through the step status.
type RemediationReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// APIReader reads remediations for the safety gate's history uncached,
	// so two remediations cannot both pass on a stale view.
	APIReader client.Reader
	Engine    *engine.Engine
	Actions   *actions.Executor
	Clock     clock.PassiveClock
	Recorder  events.EventRecorder
	// Plugins calls the cluster plugins on this controller's node, for
	// Plugin steps with scope Cluster. Nil calls none.
	Plugins *pluginclient.Registry
	// NoAgent is set when Kuratio runs without the node agent: node-side
	// steps are refused.
	NoAgent bool
	Tenancy Tenancy
}

// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioremediations,verbs=get;list;watch;delete
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioremediations/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratiorunbooks/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratiochecks,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;delete
// +kubebuilder:rbac:groups="",resources=pods/eviction,verbs=create
// +kubebuilder:rbac:groups=apps,resources=deployments;daemonsets;statefulsets,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=certificates.k8s.io,resources=certificatesigningrequests/approval,verbs=update
// +kubebuilder:rbac:groups=storage.k8s.io,resources=volumeattachments,verbs=get;list;watch;delete
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;list;watch
// +kubebuilder:rbac:groups=certificates.k8s.io,resources=signers,resourceNames=kubernetes.io/kubelet-serving,verbs=approve

// Reconcile advances one Remediation.
func (r *RemediationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var rem kur8iov1alpha1.KuratioRemediation
	if err := r.Get(ctx, req.NamespacedName, &rem); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if terminal(rem.Status.Phase) {
		return ctrl.Result{}, r.finished(ctx, &rem)
	}
	base := rem.DeepCopy()
	if err := r.noteIncidents(ctx, &rem); err != nil {
		return ctrl.Result{}, err
	}
	res, err := r.step(ctx, &rem, r.Clock.Now())
	if err != nil {
		return ctrl.Result{}, err
	}
	if !equality.Semantic.DeepEqual(base.Status, rem.Status) {
		// The node agent writes step status too; the lock keeps both writes.
		if err := r.Status().Patch(ctx, &rem, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			if apierrors.IsNotFound(err) {
				return ctrl.Result{}, nil
			}
			return ctrl.Result{}, err
		}
		r.recordPhase(base, &rem)
	}
	if terminal(rem.Status.Phase) {
		return ctrl.Result{}, r.finished(ctx, &rem)
	}
	return res, nil
}

// maxIncidents matches the CRD's maxItems on status.incidents.
const maxIncidents = 32

// noteIncidents lists the incidents that wait for the remediation, so that
// whoever approves it sees them all. Before the start one whose fault cleared
// leaves the list; afterwards the list only grows.
func (r *RemediationReconciler) noteIncidents(ctx context.Context, rem *kur8iov1alpha1.KuratioRemediation) error {
	var list kur8iov1alpha1.KuratioIncidentList
	if err := r.List(ctx, &list, client.InNamespace(rem.Namespace)); err != nil {
		return fmt.Errorf("listing incidents: %w", err)
	}
	var joined []string
	if rem.Status.StartTime != nil {
		joined = slices.Clone(rem.Status.Incidents)
	}
	for i := range list.Items {
		inc := &list.Items[i]
		if inc.Status.RemediationRef == rem.Name && inc.Status.Phase != kur8iov1alpha1.IncidentResolved {
			joined = append(joined, inc.Name)
		}
	}
	joined = slices.DeleteFunc(joined, func(n string) bool { return n == rem.Spec.IncidentRef })
	slices.Sort(joined)
	all := append([]string{rem.Spec.IncidentRef}, slices.Compact(joined)...)
	rem.Status.Incidents = all[:min(len(all), maxIncidents)]
	return nil
}

// finished records a finished remediation for the circuit breaker and prunes
// the incident's old ones. Both are safe to repeat.
func (r *RemediationReconciler) finished(ctx context.Context, rem *kur8iov1alpha1.KuratioRemediation) error {
	if r.Tenancy.on() {
		// The Runbook is shared, so its status must not name a team's objects.
		// See withBreaker.
		return r.prune(ctx, rem)
	}
	if err := r.recordBreaker(ctx, rem); err != nil {
		return err
	}
	return r.prune(ctx, rem)
}

const (
	// keepRemediations is how many finished Remediations each incident keeps.
	keepRemediations = 10
	// pruneAge is how long a finished Remediation is kept at least: the gate
	// counts the last hour's starts for its rate limit.
	pruneAge = time.Hour
)

// prune deletes the incident's finished Remediations beyond the newest
// keepRemediations, if they finished more than pruneAge ago.
func (r *RemediationReconciler) prune(ctx context.Context, rem *kur8iov1alpha1.KuratioRemediation) error {
	inc := rem.Labels[LabelIncident]
	if inc == "" {
		return nil
	}
	var list kur8iov1alpha1.KuratioRemediationList
	if err := r.List(ctx, &list, client.InNamespace(rem.Namespace), client.MatchingLabels{LabelIncident: inc}); err != nil {
		return fmt.Errorf("listing remediations of incident %s: %w", inc, err)
	}
	var done []*kur8iov1alpha1.KuratioRemediation
	for i := range list.Items {
		if o := &list.Items[i]; terminal(o.Status.Phase) && o.Status.CompletionTime != nil {
			done = append(done, o)
		}
	}
	if len(done) <= keepRemediations {
		return nil
	}
	slices.SortFunc(done, func(a, b *kur8iov1alpha1.KuratioRemediation) int {
		return b.Status.CompletionTime.Compare(a.Status.CompletionTime.Time)
	})
	cutoff := r.Clock.Now().Add(-pruneAge)
	for _, o := range done[keepRemediations:] {
		if !o.Status.CompletionTime.Time.Before(cutoff) {
			continue
		}
		if err := r.Delete(ctx, o, client.Preconditions{UID: &o.UID}); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("deleting old remediation %s: %w", o.Name, err)
		}
	}
	return nil
}

func terminal(p kur8iov1alpha1.RemediationPhase) bool {
	switch p {
	case kur8iov1alpha1.RemediationSucceeded, kur8iov1alpha1.RemediationFailed,
		kur8iov1alpha1.RemediationRejected, kur8iov1alpha1.RemediationSkipped:
		return true
	}
	return false
}

// run holds what one reconcile reads.
type run struct {
	rem    *kur8iov1alpha1.KuratioRemediation
	inc    *kur8iov1alpha1.KuratioIncident
	rb     *kur8iov1alpha1.KuratioRunbook
	policy *kur8iov1alpha1.KuratioPolicy
	now    time.Time
}

func (r *RemediationReconciler) step(ctx context.Context, rem *kur8iov1alpha1.KuratioRemediation, now time.Time) (ctrl.Result, error) {
	st := &rem.Status
	if st.Phase == "" {
		st.Phase = kur8iov1alpha1.RemediationPending
	}
	ru := &run{rem: rem, now: now}

	if r.Tenancy.on() && rem.Spec.Target.Namespace != rem.Namespace {
		// Before anything is read: a dry run does not pass the gate.
		finish(rem, now, kur8iov1alpha1.RemediationSkipped, ReasonSkipped, "the target is not in the remediation's own namespace")
		return ctrl.Result{}, nil
	}

	var inc kur8iov1alpha1.KuratioIncident
	if err := r.Get(ctx, client.ObjectKey{Namespace: rem.Namespace, Name: rem.Spec.IncidentRef}, &inc); err != nil {
		if apierrors.IsNotFound(err) {
			finish(rem, now, kur8iov1alpha1.RemediationSkipped, ReasonSkipped, "incident "+rem.Spec.IncidentRef+" does not exist")
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("reading incident: %w", err)
	}
	ru.inc = &inc
	var rb kur8iov1alpha1.KuratioRunbook
	if err := r.Get(ctx, r.Tenancy.rule(rem.Spec.RunbookRef), &rb); err != nil {
		if apierrors.IsNotFound(err) {
			finish(rem, now, kur8iov1alpha1.RemediationSkipped, ReasonSkipped, "runbook "+rem.Spec.RunbookRef+" does not exist")
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("reading runbook: %w", err)
	}
	ru.rb = &rb
	if rb.Generation != rem.Spec.RunbookGeneration {
		finish(rem, now, kur8iov1alpha1.RemediationSkipped, ReasonSkipped, fmt.Sprintf(
			"runbook %s changed after this remediation was created (generation %d, now %d)",
			rb.Name, rem.Spec.RunbookGeneration, rb.Generation))
		return ctrl.Result{}, nil
	}
	if !isReady(rb.Status.Conditions, rb.Generation) {
		// The Runbook reconciler may not have looked at it yet.
		setProgress(st, rem.Generation, metav1.ConditionFalse, ReasonBlocked, "runbook "+rb.Name+" is not Ready")
		return ctrl.Result{RequeueAfter: waitRetry}, nil
	}
	policy, err := r.Tenancy.policy(ctx, r.Client, rem.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	ru.policy = policy

	switch st.Phase {
	case kur8iov1alpha1.RemediationPending, kur8iov1alpha1.RemediationAwaitingApproval:
		return r.start(ctx, ru)
	case kur8iov1alpha1.RemediationRunning:
		return r.runSteps(ctx, ru)
	case kur8iov1alpha1.RemediationVerifying:
		return r.verify(ctx, ru)
	}
	return ctrl.Result{}, nil
}

// start passes the safety gate and moves to Running.
func (r *RemediationReconciler) start(ctx context.Context, ru *run) (ctrl.Result, error) {
	rem, st, now := ru.rem, &ru.rem.Status, ru.now
	if rem.Spec.Approval == kur8iov1alpha1.ApprovalRejected {
		finish(rem, now, kur8iov1alpha1.RemediationRejected, ReasonRejected, "rejected by a human")
		return ctrl.Result{}, nil
	}
	if !rem.Spec.DryRun && !ru.inc.Status.FaultPresent {
		finish(rem, now, kur8iov1alpha1.RemediationSkipped, ReasonSkipped, "the fault cleared before the remediation started")
		return ctrl.Result{}, nil
	}
	v, err := r.gate(ctx, ru)
	if err != nil {
		return ctrl.Result{}, err
	}
	gateMsg := ""
	switch {
	case rem.Spec.DryRun:
		// A dry run changes nothing, so the gate only reports what a real
		// run would meet.
		if v.Outcome != safety.Proceed {
			gateMsg = "; a real run would " + strings.ToLower(v.Outcome.String()) + ": " + findings(v)
		}
	case v.Outcome == safety.Refuse:
		finish(rem, now, kur8iov1alpha1.RemediationSkipped, string(firstReason(v, safety.Refuse)), findings(v))
		return ctrl.Result{}, nil
	case v.Outcome == safety.Wait:
		if slices.ContainsFunc(v.Findings, func(f safety.Finding) bool { return f.Reason == safety.ReasonAwaitingApproval }) {
			st.Phase = kur8iov1alpha1.RemediationAwaitingApproval
		}
		setProgress(st, rem.Generation, metav1.ConditionFalse, string(firstReason(v, safety.Wait)), findings(v))
		return ctrl.Result{RequeueAfter: retryAfter(v, now)}, nil
	}

	t := metav1.NewTime(now)
	st.Phase = kur8iov1alpha1.RemediationRunning
	st.StartTime = &t
	st.Steps = make([]kur8iov1alpha1.StepStatus, len(ru.rb.Spec.Steps))
	for i, s := range ru.rb.Spec.Steps {
		st.Steps[i] = kur8iov1alpha1.StepStatus{Name: s.Name, Phase: kur8iov1alpha1.StepPending}
	}
	setProgress(st, rem.Generation, metav1.ConditionTrue, ReasonStarted, "the safety gate passed"+gateMsg)
	return r.runSteps(ctx, ru)
}

// runSteps runs the steps in order, as far as they get in this reconcile.
func (r *RemediationReconciler) runSteps(ctx context.Context, ru *run) (ctrl.Result, error) {
	rem, st, now := ru.rem, &ru.rem.Status, ru.now
	for i := range st.Steps {
		s := &st.Steps[i]
		spec := findStep(ru.rb, s.Name)
		if spec == nil {
			finish(rem, now, kur8iov1alpha1.RemediationFailed, ReasonFailed, "step "+string(s.Name)+" is not in the runbook")
			return ctrl.Result{}, nil
		}
		switch s.Phase {
		case kur8iov1alpha1.StepSucceeded, kur8iov1alpha1.StepSkipped:
			continue
		case kur8iov1alpha1.StepFailed:
			finish(rem, now, kur8iov1alpha1.RemediationFailed, ReasonFailed, "step "+string(s.Name)+" failed: "+s.Message)
			return ctrl.Result{}, nil
		case kur8iov1alpha1.StepPending:
			if res, stop, err := r.beginStep(ctx, ru, s, spec); stop || err != nil {
				return res, err
			}
			if s.Phase == kur8iov1alpha1.StepSkipped {
				continue
			}
		}
		res, done := r.continueStep(ctx, ru, s, spec)
		if !done {
			return res, nil
		}
		if s.Phase == kur8iov1alpha1.StepFailed {
			finish(rem, now, kur8iov1alpha1.RemediationFailed, ReasonFailed, "step "+string(s.Name)+" failed: "+s.Message)
			return ctrl.Result{}, nil
		}
	}

	if rem.Spec.DryRun {
		finish(rem, now, kur8iov1alpha1.RemediationSucceeded, ReasonSucceeded, "dry run complete; nothing was changed")
		return ctrl.Result{}, nil
	}
	st.Phase = kur8iov1alpha1.RemediationVerifying
	setProgress(st, rem.Generation, metav1.ConditionTrue, ReasonVerifying, "all steps done; waiting for the check to pass")
	return r.verify(ctx, ru)
}

// beginStep re-checks the gate and the preconditions before a step starts.
// stop is true when the remediation must not go on in this reconcile.
func (r *RemediationReconciler) beginStep(ctx context.Context, ru *run, s *kur8iov1alpha1.StepStatus,
	spec *kur8iov1alpha1.Step) (ctrl.Result, bool, error) {
	rem, st, now := ru.rem, &ru.rem.Status, ru.now
	if !rem.Spec.DryRun {
		// A pause or maintenance window that began mid-run stops the next step.
		v, err := r.gate(ctx, ru)
		if err != nil {
			return ctrl.Result{}, true, err
		}
		switch v.Outcome {
		case safety.Refuse:
			finish(rem, now, kur8iov1alpha1.RemediationSkipped, string(firstReason(v, safety.Refuse)),
				"stopped before step "+string(s.Name)+": "+findings(v))
			return ctrl.Result{}, true, nil
		case safety.Wait:
			setProgress(st, rem.Generation, metav1.ConditionFalse, string(firstReason(v, safety.Wait)),
				"waiting before step "+string(s.Name)+": "+findings(v))
			return ctrl.Result{RequeueAfter: retryAfter(v, now)}, true, nil
		}
	}
	t := metav1.NewTime(now)
	ok, msg, err := r.preconditions(ctx, ru, spec)
	if err != nil {
		s.Phase, s.Message, s.StartTime, s.CompletionTime = kur8iov1alpha1.StepFailed, cut(err.Error(), 1024), &t, &t
		countStep(spec, s, rem.Spec.DryRun)
		return ctrl.Result{}, false, nil
	}
	if !ok {
		s.Phase, s.Message, s.CompletionTime = kur8iov1alpha1.StepSkipped, msg, &t
		countStep(spec, s, rem.Spec.DryRun)
		return ctrl.Result{}, false, nil
	}
	s.Phase, s.StartTime, s.Message = kur8iov1alpha1.StepRunning, &t, ""
	setProgress(st, rem.Generation, metav1.ConditionTrue, ReasonRunning, "running step "+string(s.Name))
	return ctrl.Result{}, false, nil
}

// preconditions evaluates a step's preconditions. A false one skips the step.
func (r *RemediationReconciler) preconditions(ctx context.Context, ru *run, spec *kur8iov1alpha1.Step) (bool, string, error) {
	if len(spec.Preconditions) == 0 {
		return true, "", nil
	}
	inc, err := runtime.DefaultUnstructuredConverter.ToUnstructured(ru.inc)
	if err != nil {
		return false, "", fmt.Errorf("converting incident: %w", err)
	}
	target, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&ru.rem.Spec.Target)
	if err != nil {
		return false, "", fmt.Errorf("converting target: %w", err)
	}
	others, err := r.nodeIncidents(ctx, ru.inc)
	if err != nil {
		return false, "", err
	}
	obj, err := r.targetObject(ctx, ru.rem.Spec.Target)
	if err != nil {
		return false, "", err
	}
	vars := map[string]any{"incident": inc, "target": target, "targetObject": obj, "nodeIncidents": others}
	for i, expr := range spec.Preconditions {
		ok, err := r.Engine.EvalBool(ctx, engine.KindPrecondition, string(expr), vars)
		if err != nil {
			return false, "", fmt.Errorf("precondition %d: %w", i, err)
		}
		if !ok {
			return false, fmt.Sprintf("precondition %d is false: %s", i, expr), nil
		}
	}
	return true, "", nil
}

// targetObject reads the incident's target for preconditions: the live Pod
// or Node, uncached. Other kinds, and a target that is gone, give an empty
// map.
func (r *RemediationReconciler) targetObject(ctx context.Context, t kur8iov1alpha1.Target) (map[string]any, error) {
	var obj client.Object
	switch t.Kind {
	case kindPod:
		obj = &corev1.Pod{}
	case kindNode:
		obj = &corev1.Node{}
	default:
		return map[string]any{}, nil
	}
	err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: t.Namespace, Name: t.Name}, obj)
	switch {
	case apierrors.IsNotFound(err):
		return map[string]any{}, nil
	case err != nil:
		return nil, fmt.Errorf("reading %s %s/%s: %w", t.Kind, t.Namespace, t.Name, err)
	}
	return runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
}

// nodeIncidents lists the other incidents on inc's node whose fault is
// present, for preconditions such as "the node's CNI is healthy".
func (r *RemediationReconciler) nodeIncidents(ctx context.Context, inc *kur8iov1alpha1.KuratioIncident) ([]any, error) {
	out := []any{}
	if inc.Spec.NodeName == "" {
		return out, nil
	}
	var list kur8iov1alpha1.KuratioIncidentList
	if err := r.List(ctx, &list, client.MatchingLabels{incident.LabelNode: inc.Spec.NodeName}); err != nil {
		return nil, fmt.Errorf("listing the incidents of node %s: %w", inc.Spec.NodeName, err)
	}
	for _, o := range list.Items {
		if o.Name == inc.Name || !o.Status.FaultPresent || o.Spec.NodeName != inc.Spec.NodeName {
			continue
		}
		out = append(out, map[string]any{"name": o.Name, "checkRef": o.Spec.CheckRef,
			"domain": string(o.Spec.Domain), "phase": string(o.Status.Phase)})
	}
	return out, nil
}

// continueStep runs or waits on a Running step. done is true when the step
// ended (Succeeded or Failed).
func (r *RemediationReconciler) continueStep(ctx context.Context, ru *run, s *kur8iov1alpha1.StepStatus,
	spec *kur8iov1alpha1.Step) (ctrl.Result, bool) {
	rem, now := ru.rem, ru.now
	t := metav1.NewTime(now)
	deadline := s.StartTime.Add(actions.StepTimeout(spec))
	if !now.Before(deadline) {
		s.Phase, s.CompletionTime = kur8iov1alpha1.StepFailed, &t
		s.Message = cut(fmt.Sprintf("timed out after %s; last: %s", actions.StepTimeout(spec), s.Message), 1024)
		countStep(spec, s, rem.Spec.DryRun)
		return ctrl.Result{}, true
	}
	if decision.NodeSide(spec.Action) && r.NoAgent {
		// A dry run, or a step that began before the agent was turned off.
		s.Phase, s.CompletionTime = kur8iov1alpha1.StepFailed, &t
		s.Message = "the node agent, which runs this step, is turned off"
		countStep(spec, s, rem.Spec.DryRun)
		return ctrl.Result{}, true
	}
	if decision.NodeSide(spec.Action) {
		// The node agent runs it and sets the step's phase.
		s.Message = "waiting for the node agent on node " + rem.Spec.NodeName
		return ctrl.Result{RequeueAfter: deadline.Sub(now)}, false
	}
	if spec.Action.Type == kur8iov1alpha1.ActionPlugin {
		msg, err := r.clusterPluginStep(ctx, rem, s, spec, deadline.Sub(now))
		s.Phase, s.Message, s.CompletionTime = kur8iov1alpha1.StepSucceeded, cut(msg, 1024), &t
		if err != nil {
			s.Phase, s.Message = kur8iov1alpha1.StepFailed, cut(err.Error(), 1024)
		}
		countStep(spec, s, rem.Spec.DryRun)
		return ctrl.Result{}, true
	}
	res, err := r.Tenancy.executor(r.Actions, rem.Namespace).Run(ctx, actions.Request{
		Action:   spec.Action,
		Target:   rem.Spec.Target,
		NodeName: rem.Spec.NodeName,
		DryRun:   rem.Spec.DryRun,
		Now:      now,
		Started:  s.StartTime.Time,
		Policy:   ru.policy,
		Approved: rem.Spec.Approval == kur8iov1alpha1.ApprovalApproved,
	})
	if err != nil {
		s.Phase, s.Message, s.CompletionTime = kur8iov1alpha1.StepFailed, cut(err.Error(), 1024), &t
		countStep(spec, s, rem.Spec.DryRun)
		return ctrl.Result{}, true
	}
	s.Message = cut(res.Message, 1024)
	if !res.Done {
		return ctrl.Result{RequeueAfter: min(podPoll, deadline.Sub(now))}, false
	}
	s.Phase, s.CompletionTime = kur8iov1alpha1.StepSucceeded, &t
	countStep(spec, s, rem.Spec.DryRun)
	return ctrl.Result{}, true
}

// clusterPluginStep runs a cluster plugin's action on this controller's
// node, once: a plugin action answers when it is done. It runs only if the
// Policy, read right now, lists it.
func (r *RemediationReconciler) clusterPluginStep(ctx context.Context, rem *kur8iov1alpha1.KuratioRemediation,
	s *kur8iov1alpha1.StepStatus, spec *kur8iov1alpha1.Step, timeout time.Duration) (string, error) {
	if r.Plugins == nil || spec.Action.Plugin == nil {
		return "", errors.New("this controller calls no cluster plugins")
	}
	pol, err := r.Tenancy.policy(ctx, r.Client, rem.Namespace)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return r.Plugins.Act(ctx, pol, spec.Action.Plugin, rem.Spec.Target, rem.Name, string(s.Name), rem.Spec.DryRun)
}

// verify waits for the check to look at the target again after the fix.
// Each new observation is one verification run; the first after the delay,
// then up to retries more.
func (r *RemediationReconciler) verify(ctx context.Context, ru *run) (ctrl.Result, error) {
	rem, st, now, inc := ru.rem, &ru.rem.Status, ru.now, ru.inc
	ver := ru.rb.Spec.Verification
	delay := ver.Delay.Duration
	if delay <= 0 {
		delay = defaultVerificationDelay
	}
	first := stepsDone(st).Add(delay)
	if now.Before(first) {
		return ctrl.Result{RequeueAfter: first.Sub(now)}, nil
	}
	interval, err := checkInterval(ctx, r.Client, r.Tenancy.rule(inc.Spec.CheckRef))
	if err != nil {
		return ctrl.Result{}, err
	}

	obs := inc.Status.LastCheckedTime
	counted := st.LastVerificationTime
	if obs != nil && !obs.Time.Before(first) && (counted == nil || obs.After(counted.Time)) {
		st.LastVerificationTime = obs.DeepCopy()
		st.VerificationAttempts++
		result := "pass"
		if inc.Status.FaultPresent {
			result = "fail"
		}
		metrics.Verifications.WithLabelValues(rem.Spec.RunbookRef, result).Inc()
		if !inc.Status.FaultPresent {
			finish(rem, now, kur8iov1alpha1.RemediationSucceeded, ReasonSucceeded,
				fmt.Sprintf("verification passed on run %d", st.VerificationAttempts))
			return ctrl.Result{}, nil
		}
		if st.VerificationAttempts > ver.Retries {
			finish(rem, now, kur8iov1alpha1.RemediationFailed, ReasonFailed,
				fmt.Sprintf("verification failed %d times; the fault is still present", st.VerificationAttempts))
			return ctrl.Result{}, nil
		}
		setProgress(st, rem.Generation, metav1.ConditionTrue, ReasonVerifying,
			fmt.Sprintf("verification run %d saw the fault; %d retries left", st.VerificationAttempts,
				ver.Retries-st.VerificationAttempts+1))
	}
	// Every run should have happened by now, with one interval to spare.
	deadline := first.Add(time.Duration(ver.Retries+2) * interval)
	if !now.Before(deadline) {
		finish(rem, now, kur8iov1alpha1.RemediationFailed, ReasonFailed, fmt.Sprintf(
			"verification got %d of %d check results by %s; is check %s running?",
			st.VerificationAttempts, ver.Retries+1, deadline.Format(time.RFC3339), inc.Spec.CheckRef))
		return ctrl.Result{}, nil
	}
	return ctrl.Result{RequeueAfter: min(interval, deadline.Sub(now))}, nil
}

// checkInterval is how often a check runs, or the default when it is gone.
func checkInterval(ctx context.Context, cl client.Reader, key client.ObjectKey) (time.Duration, error) {
	var c kur8iov1alpha1.KuratioCheck
	if err := cl.Get(ctx, key, &c); err != nil {
		if apierrors.IsNotFound(err) {
			return defaultCheckInterval, nil
		}
		return 0, fmt.Errorf("reading check %s: %w", key.Name, err)
	}
	if c.Spec.Interval.Duration <= 0 {
		return defaultCheckInterval, nil
	}
	return c.Spec.Interval.Duration, nil
}

// gate reads what the safety gate needs and runs it.
func (r *RemediationReconciler) gate(ctx context.Context, ru *run) (safety.Verdict, error) {
	rem := ru.rem
	in := safety.Input{
		Now:      ru.now,
		Policy:   ru.policy,
		Runbook:  ru.rb,
		Target:   rem.Spec.Target,
		Approval: rem.Spec.Approval,
		NoAgent:  r.NoAgent,
	}
	if rem.Spec.NodeName != "" {
		var node corev1.Node
		err := r.Get(ctx, client.ObjectKey{Name: rem.Spec.NodeName}, &node)
		switch {
		case err == nil:
			in.Node = &node
		case !apierrors.IsNotFound(err):
			return safety.Verdict{}, fmt.Errorf("reading node %s: %w", rem.Spec.NodeName, err)
		}
	}
	if ns := rem.Spec.Target.Namespace; ns != "" {
		var n corev1.Namespace
		err := r.Get(ctx, client.ObjectKey{Name: ns}, &n)
		switch {
		case err == nil:
			in.Namespace = &n
		case !apierrors.IsNotFound(err):
			return safety.Verdict{}, fmt.Errorf("reading namespace %s: %w", ns, err)
		}
	}
	if in.Node != nil && isControlPlane(in.Node) {
		q, err := r.quorum(ctx, in.Node.Name)
		if err != nil {
			return safety.Verdict{}, err
		}
		in.ControlPlane = q
	}
	for _, s := range ru.rb.Spec.Steps {
		obj := r.stepObject(ctx, s.Action, rem.Spec.Target, in.Node)
		in.Steps = append(in.Steps, safety.StepTarget{Action: s.Action.Type, Object: obj,
			ControlPlanePod: in.ControlPlane != nil && r.controlPlanePod(ctx, rem, s.Action, obj)})
	}
	h, err := r.history(ctx, rem, ru.rb, ru.now)
	if err != nil {
		return safety.Verdict{}, err
	}
	in.History = h
	if r.Tenancy.on() {
		if in.Tenant, err = r.tenant(ctx, rem); err != nil {
			return safety.Verdict{}, err
		}
		in.Runbook = withBreaker(ru.rb, rem.Spec.Target, h.RunbookFailures)
	}
	v := safety.Check(in)
	if !rem.Spec.DryRun {
		metrics.GateVerdicts.WithLabelValues(v.Outcome.String()).Inc()
		for _, f := range v.Findings {
			metrics.GateFindings.WithLabelValues(string(f.Reason), f.Outcome.String()).Inc()
		}
	}
	return v, nil
}

func isControlPlane(n *corev1.Node) bool {
	return slices.ContainsFunc(controlPlaneLabels, func(l string) bool { _, ok := n.Labels[l]; return ok })
}

// etcdDomain is the domain of the etcd rules. A control-plane node with a
// faulty incident there does not count as healthy for quorum: a Ready node
// can have a broken etcd member.
const etcdDomain = "etcd"

// quorum counts the control-plane members and how many others are healthy:
// Ready, and without a faulty etcd incident.
func (r *RemediationReconciler) quorum(ctx context.Context, self string) (*safety.Quorum, error) {
	var nodes corev1.NodeList
	if err := r.List(ctx, &nodes); err != nil {
		return nil, fmt.Errorf("listing nodes: %w", err)
	}
	var incs kur8iov1alpha1.KuratioIncidentList
	if err := r.List(ctx, &incs); err != nil {
		return nil, fmt.Errorf("listing incidents: %w", err)
	}
	etcdFaulty := map[string]bool{}
	for i := range incs.Items {
		if inc := &incs.Items[i]; inc.Spec.Domain == etcdDomain && inc.Status.FaultPresent {
			etcdFaulty[inc.Spec.NodeName] = true
		}
	}
	q := &safety.Quorum{}
	for i := range nodes.Items {
		n := &nodes.Items[i]
		if !isControlPlane(n) {
			continue
		}
		q.Members++
		if n.Name != self && nodeReady(n) && !etcdFaulty[n.Name] {
			q.HealthyOthers++
		}
	}
	return q, nil
}

func nodeReady(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// controlPlanePod reports whether a pod action may hit a control-plane
// component. It answers true when it cannot tell, so the quorum rule applies.
func (r *RemediationReconciler) controlPlanePod(ctx context.Context, rem *kur8iov1alpha1.KuratioRemediation,
	a kur8iov1alpha1.Action, obj *metav1.ObjectMeta) bool {
	switch a.Type {
	case kur8iov1alpha1.ActionRestartPod:
		if r.Actions == nil {
			return true
		}
		pods, err := r.Actions.RestartPodTargets(ctx, actions.Request{Action: a, Target: rem.Spec.Target, NodeName: rem.Spec.NodeName})
		if err != nil {
			return true
		}
		return slices.ContainsFunc(pods, func(p corev1.Pod) bool { return actions.ControlPlaneComponent(p.Namespace, p.Labels) })
	case kur8iov1alpha1.ActionRestartServicePods:
		if r.Actions == nil {
			return true
		}
		pods, err := r.Actions.ServicePods(ctx, rem.Spec.Target)
		if err != nil {
			return true
		}
		return slices.ContainsFunc(pods, func(p corev1.Pod) bool { return actions.ControlPlaneComponent(p.Namespace, p.Labels) })
	case kur8iov1alpha1.ActionRolloutRestart:
		if obj == nil {
			return true
		}
		return actions.ControlPlaneComponent(obj.Namespace, obj.Labels) ||
			actions.ControlPlaneComponent(obj.Namespace, map[string]string{"component": obj.Name})
	}
	return false
}

// stepObject returns the metadata of the object a step writes to, for the
// ownership rule. nil means it could not be read.
func (r *RemediationReconciler) stepObject(ctx context.Context, a kur8iov1alpha1.Action, target kur8iov1alpha1.Target,
	node *corev1.Node) *metav1.ObjectMeta {
	switch a.Type {
	case kur8iov1alpha1.ActionExpandPVC:
		if target.Kind != actions.KindPVC {
			return nil
		}
		obj := &metav1.PartialObjectMetadata{}
		obj.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind(actions.KindPVC))
		if err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: target.Namespace, Name: target.Name}, obj); err != nil {
			return nil
		}
		return &obj.ObjectMeta
	case kur8iov1alpha1.ActionCordon, kur8iov1alpha1.ActionDrain,
		kur8iov1alpha1.ActionMarkNodeOutOfService, kur8iov1alpha1.ActionRemoveOutOfServiceTaint:
		if node == nil {
			return nil
		}
		return &node.ObjectMeta
	case kur8iov1alpha1.ActionRolloutRestart:
		if a.RolloutRestart == nil {
			return nil
		}
		obj := &metav1.PartialObjectMetadata{}
		obj.SetGroupVersionKind(appsv1.SchemeGroupVersion.WithKind(string(a.RolloutRestart.Kind)))
		if err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: a.RolloutRestart.Namespace, Name: a.RolloutRestart.Name}, obj); err != nil {
			return nil
		}
		return &obj.ObjectMeta
	}
	return nil
}

// history gathers the other remediations' record for the gate. Dry runs do
// not count.
func (r *RemediationReconciler) history(ctx context.Context, self *kur8iov1alpha1.KuratioRemediation, rb *kur8iov1alpha1.KuratioRunbook,
	now time.Time) (safety.History, error) {
	var list kur8iov1alpha1.KuratioRemediationList
	if err := r.APIReader.List(ctx, &list, client.InNamespace(self.Namespace)); err != nil {
		return safety.History{}, fmt.Errorf("listing remediations: %w", err)
	}
	var rbs kur8iov1alpha1.KuratioRunbookList
	if err := r.List(ctx, &rbs, r.Tenancy.rules()); err != nil {
		return safety.History{}, fmt.Errorf("listing runbooks: %w", err)
	}
	same := map[string]bool{self.Spec.RunbookRef: true}
	for i := range rbs.Items {
		if safety.SameActions(&rbs.Items[i], rb) {
			same[rbs.Items[i].Name] = true
		}
	}
	var h safety.History
	key := safety.TargetKey(self.Spec.Target)
	var finished []*kur8iov1alpha1.KuratioRemediation
	for i := range list.Items {
		o := &list.Items[i]
		if o.Name == self.Name || o.Spec.DryRun {
			continue
		}
		sameTarget := safety.TargetKey(o.Spec.Target) == key
		if start := o.Status.StartTime; start != nil {
			if now.Sub(start.Time) < time.Hour {
				h.StartsLastHour = append(h.StartsLastHour, start.Time)
			}
			if sameTarget && same[o.Spec.RunbookRef] && start.After(h.LastRun) {
				h.LastRun, h.LastRunbook = start.Time, o.Spec.RunbookRef
			}
		}
		switch o.Status.Phase {
		case kur8iov1alpha1.RemediationRunning, kur8iov1alpha1.RemediationVerifying:
			if o.Spec.NodeName != "" && !slices.Contains(h.ActiveNodes, o.Spec.NodeName) {
				h.ActiveNodes = append(h.ActiveNodes, o.Spec.NodeName)
			}
		case kur8iov1alpha1.RemediationSucceeded, kur8iov1alpha1.RemediationFailed:
			if sameTarget && o.Status.CompletionTime != nil {
				finished = append(finished, o)
			}
		}
	}
	// Failures in a row: newest first, until a success.
	slices.SortFunc(finished, func(a, b *kur8iov1alpha1.KuratioRemediation) int {
		return b.Status.CompletionTime.Compare(a.Status.CompletionTime.Time)
	})
	for _, o := range finished {
		if o.Spec.RunbookRef != self.Spec.RunbookRef {
			continue
		}
		if o.Status.Phase != kur8iov1alpha1.RemediationFailed {
			break
		}
		h.RunbookFailures++
	}
	for _, o := range finished {
		if o.Status.Phase != kur8iov1alpha1.RemediationFailed {
			break
		}
		if h.ConsecutiveFailures == 0 {
			h.LastFailure = o.Status.CompletionTime.Time
		}
		h.ConsecutiveFailures++
	}
	return h, nil
}

// recordBreaker updates the runbook's circuit breaker for a finished
// remediation. It is safe to call again: a failure is counted once, by its
// completion time, and a success only clears failures older than itself.
func (r *RemediationReconciler) recordBreaker(ctx context.Context, rem *kur8iov1alpha1.KuratioRemediation) error {
	done := rem.Status.CompletionTime
	failed := rem.Status.Phase == kur8iov1alpha1.RemediationFailed
	if rem.Spec.DryRun || done == nil || (!failed && rem.Status.Phase != kur8iov1alpha1.RemediationSucceeded) {
		return nil
	}
	key := safety.TargetKey(rem.Spec.Target)
	opened := false
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var rb kur8iov1alpha1.KuratioRunbook
		if err := r.APIReader.Get(ctx, r.Tenancy.rule(rem.Spec.RunbookRef), &rb); err != nil {
			return client.IgnoreNotFound(err)
		}
		policy, err := r.Tenancy.policy(ctx, r.APIReader, rem.Namespace)
		if err != nil {
			return err
		}
		limit := int32(safety.DefaultCircuitBreakerFailures)
		if policy != nil && policy.Spec.RateLimits.CircuitBreakerFailures > 0 {
			limit = policy.Spec.RateLimits.CircuitBreakerFailures
		}
		bs := rb.Status.Breakers
		i := slices.IndexFunc(bs, func(b kur8iov1alpha1.Breaker) bool { return b.Target == key })
		switch {
		case failed:
			if i >= 0 && bs[i].LastFailureTime != nil && !bs[i].LastFailureTime.Before(done) {
				return nil
			}
			if i < 0 {
				bs = append(bs, kur8iov1alpha1.Breaker{Target: key})
				i = len(bs) - 1
			}
			bs[i].Failures++
			bs[i].LastFailureTime = done.DeepCopy()
			opened = !bs[i].Open && bs[i].Failures >= limit
			if opened {
				metrics.BreakersOpened.WithLabelValues(rb.Name).Inc()
			}
			bs[i].Open = bs[i].Open || opened
			bs = trimBreakers(bs)
		default:
			if i < 0 || (bs[i].LastFailureTime != nil && bs[i].LastFailureTime.After(done.Time)) {
				return nil
			}
			bs = slices.Delete(bs, i, i+1)
		}
		rb.Status.Breakers = bs
		if err := r.Status().Update(ctx, &rb); err != nil {
			return err
		}
		if opened && r.Recorder != nil {
			r.Recorder.Eventf(&rb, rem, corev1.EventTypeWarning, string(safety.ReasonCircuitOpen), "Disable",
				"runbook disabled for %s after %d failed remediations", key, bs[i].Failures)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("updating the circuit breaker of runbook %s: %w", rem.Spec.RunbookRef, err)
	}
	return nil
}

// trimBreakers keeps the list within the CRD limit by dropping the closed
// entries with the oldest failures.
func trimBreakers(bs []kur8iov1alpha1.Breaker) []kur8iov1alpha1.Breaker {
	for len(bs) > maxBreakers {
		oldest := -1
		for i, b := range bs {
			if b.Open {
				continue
			}
			if oldest < 0 || b.LastFailureTime.Before(bs[oldest].LastFailureTime) {
				oldest = i
			}
		}
		if oldest < 0 {
			return bs[len(bs)-maxBreakers:]
		}
		bs = slices.Delete(bs, oldest, oldest+1)
	}
	return bs
}

// countStep counts a step that the controller ended. Steps the node agent
// ends are counted by the agent.
func countStep(spec *kur8iov1alpha1.Step, s *kur8iov1alpha1.StepStatus, dryRun bool) {
	metrics.Steps.WithLabelValues(string(spec.Action.Type), string(s.Phase), metrics.Bool(dryRun)).Inc()
}

func findStep(rb *kur8iov1alpha1.KuratioRunbook, name kur8iov1alpha1.RuleName) *kur8iov1alpha1.Step {
	for i := range rb.Spec.Steps {
		if rb.Spec.Steps[i].Name == name {
			return &rb.Spec.Steps[i]
		}
	}
	return nil
}

// stepsDone is when the last step ended.
func stepsDone(st *kur8iov1alpha1.RemediationStatus) time.Time {
	var t time.Time
	if st.StartTime != nil {
		t = st.StartTime.Time
	}
	for _, s := range st.Steps {
		if s.CompletionTime != nil && s.CompletionTime.After(t) {
			t = s.CompletionTime.Time
		}
	}
	return t
}

func finish(rem *kur8iov1alpha1.KuratioRemediation, now time.Time, phase kur8iov1alpha1.RemediationPhase, reason, msg string) {
	t := metav1.NewTime(now)
	rem.Status.Phase = phase
	rem.Status.CompletionTime = &t
	setProgress(&rem.Status, rem.Generation, metav1.ConditionFalse, reason, msg)
}

func setProgress(st *kur8iov1alpha1.RemediationStatus, gen int64, status metav1.ConditionStatus, reason, msg string) {
	if reason == "" {
		reason = ReasonBlocked
	}
	meta.SetStatusCondition(&st.Conditions, metav1.Condition{
		Type:               kur8iov1alpha1.ConditionProgressing,
		Status:             status,
		Reason:             reason,
		Message:            cut(msg, maxConditionMessage),
		ObservedGeneration: gen,
	})
}

// phaseMessage is the Progressing message, for the incident's history.
func phaseMessage(conds []metav1.Condition) string {
	if c := meta.FindStatusCondition(conds, kur8iov1alpha1.ConditionProgressing); c != nil {
		return c.Message
	}
	return ""
}

func findings(v safety.Verdict) string {
	parts := make([]string, 0, len(v.Findings))
	for _, f := range v.Findings {
		parts = append(parts, f.Message)
	}
	return strings.Join(parts, "; ")
}

func firstReason(v safety.Verdict, o safety.Outcome) safety.Reason {
	for _, f := range v.Findings {
		if f.Outcome == o {
			return f.Reason
		}
	}
	return ReasonBlocked
}

func retryAfter(v safety.Verdict, now time.Time) time.Duration {
	if v.RetryAt.IsZero() {
		return waitRetry
	}
	return max(v.RetryAt.Sub(now), time.Second)
}

// recordPhase counts a phase change and emits an Event for it.
func (r *RemediationReconciler) recordPhase(before, after *kur8iov1alpha1.KuratioRemediation) {
	if before.Status.Phase == after.Status.Phase {
		return
	}
	if terminal(after.Status.Phase) {
		metrics.Remediations.WithLabelValues(after.Spec.RunbookRef, string(after.Status.Phase),
			metrics.Bool(after.Spec.DryRun)).Inc()
	}
	if r.Recorder == nil {
		return
	}
	typ := corev1.EventTypeNormal
	if after.Status.Phase == kur8iov1alpha1.RemediationFailed {
		typ = corev1.EventTypeWarning
	}
	r.Recorder.Eventf(after, nil, typ, string(after.Status.Phase), "Phase", "%s", phaseMessage(after.Status.Conditions))
}

// SetupWithManager sets up the controller with the Manager. A change to an
// incident's observations requeues its remediation, for verification.
func (r *RemediationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kur8iov1alpha1.KuratioRemediation{}).
		Watches(&kur8iov1alpha1.KuratioIncident{}, handler.EnqueueRequestsFromMapFunc(
			func(_ context.Context, o client.Object) []reconcile.Request {
				inc, ok := o.(*kur8iov1alpha1.KuratioIncident)
				if !ok || inc.Status.RemediationRef == "" {
					return nil
				}
				return []reconcile.Request{{Namespace: inc.Namespace, Name: inc.Status.RemediationRef}}
			})).
		Named("remediation").
		Complete(r)
}
