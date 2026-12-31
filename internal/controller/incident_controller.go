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
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/actions"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/metrics"
	"github.com/mnorrsken/kur8io/pkg/decision"
)

// Defaults for reopen handling.
const (
	// DefaultReopenWindow: a fault that returns within this time of a
	// verified fix counts as a reopen.
	DefaultReopenWindow = time.Hour
	// DefaultMaxReopens: this many reopens in a row make the incident
	// Undiagnosed.
	DefaultMaxReopens = 3
)

// DefaultIncidentRetention is how long a resolved incident is kept without a
// Policy that says otherwise.
const DefaultIncidentRetention = 30 * 24 * time.Hour

// LabelIncident is set on Remediations the controller creates.
const LabelIncident = "kur8io.nlforge.se/incident"

// IncidentReconciler moves Incidents through their phases:
//
//	Detected -> Diagnosed -> Remediating -> Verifying -> Resolved
//	                \-> Undiagnosed (no match, conflict, failed fix, reopens)
//
// The check (controller or node agent) writes the observations: faultPresent,
// evidence and times. This reconciler writes the phase, the diagnosis and the
// remediation reference, and creates the Remediation.
type IncidentReconciler struct {
	client.Client
	Scheme       *runtime.Scheme
	Engine       *engine.Engine
	Clock        clock.PassiveClock
	Recorder     events.EventRecorder
	ReopenWindow time.Duration
	MaxReopens   int32
	// APIReader reads claims and StorageClasses for the expansion variable
	// without a cache; nil means Client.
	APIReader client.Reader
	// NoAgent is set when Kuratio runs without the node agent. An incident
	// whose runbook needs it is then left to a human.
	NoAgent bool
	Tenancy Tenancy
}

// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioincidents,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratiochecks,verbs=get;list;watch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioincidents/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioremediations,verbs=get;list;watch;create
// Setting an incident as the remediation's controller owner needs update on
// incidents/finalizers where OwnerReferencesPermissionEnforcement is on.
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioincidents/finalizers,verbs=update

// Reconcile advances one Incident.
func (r *IncidentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var inc kur8iov1alpha1.KuratioIncident
	if err := r.Get(ctx, req.NamespacedName, &inc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	base := inc.DeepCopy()
	now := r.Clock.Now()

	after, err := r.step(ctx, &inc, now)
	if err != nil {
		return ctrl.Result{}, err
	}
	if equality.Semantic.DeepEqual(base.Status, inc.Status) {
		if after > 0 {
			return ctrl.Result{RequeueAfter: after}, nil
		}
		return r.expire(ctx, &inc, now)
	}
	// The optimistic lock makes this fail, and retry, if a check wrote an
	// observation in between.
	if err := r.Status().Patch(ctx, &inc, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	r.recordPhase(base, &inc)
	return ctrl.Result{RequeueAfter: after}, nil
}

// expire deletes an incident that has been resolved for the Policy's
// incidentRetention; the garbage collector then deletes its remediations. An
// incident that is not that old yet comes back when it is. One whose notices
// are not all sent waits for the NotificationReconciler, which clears them.
func (r *IncidentReconciler) expire(ctx context.Context, inc *kur8iov1alpha1.KuratioIncident, now time.Time) (ctrl.Result, error) {
	st := &inc.Status
	if st.Phase != kur8iov1alpha1.IncidentResolved || st.FaultPresent || st.Notification != nil ||
		!inc.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	policy, err := r.Tenancy.policy(ctx, r.Client, inc.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	keep := incidentRetention(policy)
	if keep <= 0 {
		return ctrl.Result{}, nil
	}
	since := lastChange(st)
	if t := st.LastSeenTime; t != nil && t.After(since) {
		since = t.Time
	}
	if since.IsZero() {
		since = inc.CreationTimestamp.Time
	}
	if left := since.Add(keep).Sub(now); left > 0 {
		return ctrl.Result{RequeueAfter: left}, nil
	}
	// The resourceVersion makes this fail, and retry, if a check saw the
	// fault again in between.
	err = r.Delete(ctx, inc, client.Preconditions{UID: &inc.UID, ResourceVersion: &inc.ResourceVersion})
	if client.IgnoreNotFound(err) != nil {
		return ctrl.Result{}, fmt.Errorf("deleting old incident %s: %w", inc.Name, err)
	}
	logf.FromContext(ctx).Info("deleted a resolved incident past its retention", "resolvedSince", since)
	return ctrl.Result{}, nil
}

// incidentRetention is how long resolved incidents, and groups of them, are
// kept; 0 keeps all.
func incidentRetention(policy *kur8iov1alpha1.KuratioPolicy) time.Duration {
	if policy != nil && policy.Spec.IncidentRetention != nil {
		return policy.Spec.IncidentRetention.Duration
	}
	return DefaultIncidentRetention
}

// step computes the next status. It may create a Remediation. It returns when
// to come back if nothing changes before.
func (r *IncidentReconciler) step(ctx context.Context, inc *kur8iov1alpha1.KuratioIncident, now time.Time) (time.Duration, error) {
	st := &inc.Status
	switch st.Phase {
	case kur8iov1alpha1.IncidentResolved:
		if !st.FaultPresent {
			return 0, nil
		}
		if wait, err := r.pending(ctx, inc, now); err != nil || wait {
			return 0, err
		}
		if !r.reopen(inc, now) {
			return 0, nil
		}
		return 0, r.diagnose(ctx, inc, now)

	case kur8iov1alpha1.IncidentDetected:
		if !st.FaultPresent {
			resolve(st, now, "the fault cleared before diagnosis")
			return 0, nil
		}
		if wait, err := r.pending(ctx, inc, now); err != nil || wait {
			return 0, err
		}
		return 0, r.diagnose(ctx, inc, now)

	case kur8iov1alpha1.IncidentDiagnosed, kur8iov1alpha1.IncidentRemediating, kur8iov1alpha1.IncidentVerifying:
		if st.RemediationRef != "" {
			return r.follow(ctx, inc, now)
		}
		if !st.FaultPresent {
			resolve(st, now, "the fault cleared")
			return 0, nil
		}
		return 0, r.remediate(ctx, inc, now)

	case kur8iov1alpha1.IncidentUndiagnosed:
		// Waits for a human. Only the fault going away ends it.
		if !st.FaultPresent {
			resolve(st, now, "the fault cleared")
		}
	}
	return 0, nil
}

// pending reports whether the fault has not yet lasted the check's `for`.
// The next observation reconciles the incident again. A check that is gone
// has no `for`.
func (r *IncidentReconciler) pending(ctx context.Context, inc *kur8iov1alpha1.KuratioIncident, now time.Time) (bool, error) {
	since := inc.Status.FaultSince
	if since == nil {
		return false, nil
	}
	var chk kur8iov1alpha1.KuratioCheck
	if err := r.Get(ctx, r.Tenancy.rule(inc.Spec.CheckRef), &chk); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("reading check %s: %w", inc.Spec.CheckRef, err)
	}
	return now.Before(since.Add(chk.Spec.For.Duration)), nil
}

// reopen starts a new episode of a fault that came back. It reports whether
// the incident should be diagnosed again.
func (r *IncidentReconciler) reopen(inc *kur8iov1alpha1.KuratioIncident, now time.Time) bool {
	st := &inc.Status
	window := r.ReopenWindow
	if window <= 0 {
		window = DefaultReopenWindow
	}
	maxReopens := r.MaxReopens
	if maxReopens <= 0 {
		maxReopens = DefaultMaxReopens
	}
	if st.ResolvedTime != nil && now.Sub(st.ResolvedTime.Time) < window {
		st.ReopenCount++
	} else {
		st.ReopenCount = 0
	}
	st.Diagnosis = nil
	st.RemediationRef = ""
	st.UndiagnosedReason = ""
	if st.ReopenCount >= maxReopens {
		undiagnosed(st, now, kur8iov1alpha1.UndiagnosedReopened,
			fmt.Sprintf("the fault came back %d times in a row, each within %s of a verified fix", st.ReopenCount, window))
		return false
	}
	incident.SetPhase(st, now, kur8iov1alpha1.IncidentDetected, "the fault came back")
	return true
}

// diagnose matches the incident against the Ready runbooks for its check.
func (r *IncidentReconciler) diagnose(ctx context.Context, inc *kur8iov1alpha1.KuratioIncident, now time.Time) error {
	var list kur8iov1alpha1.KuratioRunbookList
	if err := r.List(ctx, &list, r.Tenancy.rules()); err != nil {
		return fmt.Errorf("listing runbooks: %w", err)
	}
	matches, evalErrs, err := r.match(ctx, inc, list.Items, false)
	if err != nil {
		return err
	}

	st := &inc.Status
	switch len(matches) {
	case 0:
		msg := "no runbook matches"
		// Say why a claim cannot grow, such as its opt-out annotation.
		if inc.Spec.Target.Kind == actions.KindPVC {
			if vars, err := r.diagnosisVars(ctx, inc); err == nil {
				if why, _ := vars["expansion"].(map[string]any)["reason"].(string); why != "" {
					msg += "; " + why
				}
			}
		}
		if len(evalErrs) > 0 {
			msg += "; diagnosis failed for " + strings.Join(evalErrs, "; ")
		}
		undiagnosed(st, now, kur8iov1alpha1.UndiagnosedNoMatch, msg)
		return nil
	case 1:
		rb := matches[0]
		st.Diagnosis = &kur8iov1alpha1.DiagnosisResult{Name: rb.Spec.Diagnosis.Name, RunbookRef: rb.Name}
		incident.SetPhase(st, now, kur8iov1alpha1.IncidentDiagnosed,
			fmt.Sprintf("diagnosed as %s, runbook %s", rb.Spec.Diagnosis.Name, rb.Name))
		return r.remediate(ctx, inc, now)
	default:
		names := make([]string, len(matches))
		for i, rb := range matches {
			names[i] = rb.Name
		}
		slices.Sort(names)
		undiagnosed(st, now, kur8iov1alpha1.UndiagnosedConflict, "more than one runbook matches: "+strings.Join(names, ", "))
		return nil
	}
}

// match returns the Ready runbooks whose diagnosis matches the incident:
// the first choices, or with lastResort the last resorts only.
func (r *IncidentReconciler) match(ctx context.Context, inc *kur8iov1alpha1.KuratioIncident, all []kur8iov1alpha1.KuratioRunbook,
	lastResort bool) ([]*kur8iov1alpha1.KuratioRunbook, []string, error) {
	vars, err := r.diagnosisVars(ctx, inc)
	if err != nil {
		return nil, nil, err
	}
	var matches []*kur8iov1alpha1.KuratioRunbook
	var evalErrs []string
	for i := range all {
		rb := &all[i]
		if rb.Spec.LastResort != lastResort || rb.Spec.Domain != inc.Spec.Domain ||
			!slices.Contains(rb.Spec.Diagnosis.Checks, inc.Spec.CheckRef) || !isReady(rb.Status.Conditions, rb.Generation) {
			continue
		}
		if rb.Spec.Diagnosis.When != "" {
			ok, err := r.Engine.EvalBool(ctx, engine.KindDiagnosis, string(rb.Spec.Diagnosis.When), vars)
			if err != nil {
				evalErrs = append(evalErrs, fmt.Sprintf("runbook %s: %v", rb.Name, err))
				continue
			}
			if !ok {
				continue
			}
		}
		matches = append(matches, rb)
	}
	return matches, evalErrs, nil
}

// escalate moves an incident whose remediation failed to its last-resort
// runbook, if exactly one matches and the failed one was not a last resort
// itself. It reports whether it did.
func (r *IncidentReconciler) escalate(ctx context.Context, inc *kur8iov1alpha1.KuratioIncident, failed *kur8iov1alpha1.KuratioRemediation,
	now time.Time) (bool, error) {
	st := &inc.Status
	if !st.FaultPresent {
		return false, nil
	}
	// The incident's own runbook: the remediation may be another incident's,
	// whose runbook does the same.
	name := failed.Spec.RunbookRef
	if st.Diagnosis != nil {
		name = st.Diagnosis.RunbookRef
	}
	var failedRb kur8iov1alpha1.KuratioRunbook
	if err := r.Get(ctx, r.Tenancy.rule(name), &failedRb); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("reading runbook %s: %w", name, err)
	}
	if failedRb.Spec.LastResort {
		return false, nil
	}
	var list kur8iov1alpha1.KuratioRunbookList
	if err := r.List(ctx, &list, r.Tenancy.rules()); err != nil {
		return false, fmt.Errorf("listing runbooks: %w", err)
	}
	matches, _, err := r.match(ctx, inc, list.Items, true)
	if err != nil || len(matches) != 1 {
		return false, err
	}
	rb := matches[0]
	if r.NoAgent && decision.NeedsAgent(rb) {
		return false, nil
	}
	st.Diagnosis = &kur8iov1alpha1.DiagnosisResult{Name: rb.Spec.Diagnosis.Name, RunbookRef: rb.Name}
	st.RemediationRef = ""
	incident.SetPhase(st, now, kur8iov1alpha1.IncidentDiagnosed,
		fmt.Sprintf("remediation %s failed; escalated to the last-resort runbook %s", failed.Name, rb.Name))
	return true, r.remediate(ctx, inc, now)
}

// +kubebuilder:rbac:groups=storage.k8s.io,resources=storageclasses,verbs=get

// diagnosisVars are the CEL variables of diagnosis.when. expansion says what
// ExpandPVC would do to a claim that is the incident's target, and is empty
// for other targets.
func (r *IncidentReconciler) diagnosisVars(ctx context.Context, inc *kur8iov1alpha1.KuratioIncident) (map[string]any, error) {
	expansion := map[string]any{}
	if t := inc.Spec.Target; t.Kind == actions.KindPVC && !r.Tenancy.on() {
		reader := r.APIReader
		if reader == nil {
			reader = r.Client
		}
		var pvc corev1.PersistentVolumeClaim
		err := reader.Get(ctx, client.ObjectKey{Namespace: t.Namespace, Name: t.Name}, &pvc)
		switch {
		case apierrors.IsNotFound(err):
			expansion = actions.Expansion{Reason: "claim " + t.Namespace + "/" + t.Name + " is gone"}.Vars()
		case err != nil:
			return nil, fmt.Errorf("reading claim %s/%s: %w", t.Namespace, t.Name, err)
		default:
			pol, err := r.Tenancy.policy(ctx, r.Client, inc.Namespace)
			if err != nil {
				return nil, err
			}
			x, err := actions.PlanExpansion(ctx, reader, pol, &pvc)
			if err != nil {
				return nil, err
			}
			expansion = x.Vars()
		}
	}
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(inc)
	if err != nil {
		return nil, fmt.Errorf("converting incident %s: %w", inc.Name, err)
	}
	evidence := make(map[string]string, len(inc.Status.Evidence))
	for _, e := range inc.Status.Evidence {
		evidence[string(e.Name)] = e.Value
	}
	return map[string]any{"incident": obj, "evidence": evidence, "expansion": expansion}, nil
}

// remediate creates the Remediation for a diagnosed incident, or joins one of
// another incident that does the same on the same target, unless the
// domain's mode only records. A runbook that needs the node agent when there
// is none makes the incident Undiagnosed, so a human is told.
func (r *IncidentReconciler) remediate(ctx context.Context, inc *kur8iov1alpha1.KuratioIncident, now time.Time) error {
	st := &inc.Status
	if st.Diagnosis == nil {
		return nil
	}
	var rb kur8iov1alpha1.KuratioRunbook
	if err := r.Get(ctx, r.Tenancy.rule(st.Diagnosis.RunbookRef), &rb); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("reading runbook %s: %w", st.Diagnosis.RunbookRef, err)
	}
	policy, err := r.Tenancy.policy(ctx, r.Client, inc.Namespace)
	if err != nil {
		return err
	}
	d := decision.Decide(decision.Input{Policy: policy, Runbook: &rb, NoAgent: r.NoAgent})
	switch d.Next {
	case decision.Record:
		return nil
	case decision.Report:
		undiagnosed(st, now, kur8iov1alpha1.UndiagnosedNoMatch, d.Message)
		return nil
	}

	name := remediationName(inc, now)
	if rb.Spec.LastResort {
		name += "-lr"
	}
	other, err := r.joinable(ctx, inc, &rb, policy, d, name)
	if err != nil {
		return err
	}
	if other != "" {
		st.RemediationRef = other
		return nil
	}
	rem := &kur8iov1alpha1.KuratioRemediation{
		Namespace: inc.Namespace,
		Name:      name,
		Labels:    map[string]string{LabelIncident: inc.Name},
		Spec: kur8iov1alpha1.RemediationSpec{
			IncidentRef:       inc.Name,
			RunbookRef:        rb.Name,
			RunbookGeneration: rb.Generation,
			Risk:              d.Risk,
			Target:            inc.Spec.Target,
			NodeName:          inc.Spec.NodeName,
		},
	}
	if err := controllerutil.SetControllerReference(inc, rem, r.Scheme); err != nil {
		return fmt.Errorf("owning remediation %s: %w", rem.Name, err)
	}
	if err := r.Create(ctx, rem); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating remediation %s: %w", rem.Name, err)
	}
	st.RemediationRef = rem.Name
	return nil
}

// remediationName is unique per episode of the fault and the same on every
// try, so a retried reconcile finds the Remediation it created before.
func remediationName(inc *kur8iov1alpha1.KuratioIncident, now time.Time) string {
	start := now
	for _, v := range slices.Backward(inc.Status.History) {
		if v.Phase == kur8iov1alpha1.IncidentDetected {
			start = v.Time.Time
			break
		}
	}
	suffix := "-" + strconv.FormatInt(start.Unix(), 36)
	return cut(inc.Name, 253-len(suffix)-3) + suffix
}

// follow mirrors the Remediation's phase on the incident. When the
// Remediation is another incident's, its success or failure says nothing yet
// about this one: judgeJoined does. It returns when to come back.
func (r *IncidentReconciler) follow(ctx context.Context, inc *kur8iov1alpha1.KuratioIncident, now time.Time) (time.Duration, error) {
	st := &inc.Status
	var rem kur8iov1alpha1.KuratioRemediation
	if err := r.Get(ctx, client.ObjectKey{Namespace: inc.Namespace, Name: st.RemediationRef}, &rem); err != nil {
		if !apierrors.IsNotFound(err) {
			return 0, fmt.Errorf("reading remediation %s: %w", st.RemediationRef, err)
		}
		// Deleted by a human: a new one may be created.
		st.RemediationRef = ""
		incident.SetPhase(st, now, kur8iov1alpha1.IncidentDiagnosed, "the remediation was deleted")
		return 0, nil
	}
	name := rem.Name
	if rem.Spec.IncidentRef != inc.Name {
		switch rem.Status.Phase {
		case kur8iov1alpha1.RemediationSucceeded, kur8iov1alpha1.RemediationFailed:
			return r.judgeJoined(ctx, inc, &rem, now)
		case kur8iov1alpha1.RemediationSkipped:
			if !st.FaultPresent {
				break
			}
			// Such as because the other incident's fault cleared, or its
			// runbook may not run. This one now gets its own, with its own
			// gate and approval.
			st.RemediationRef = ""
			incident.SetPhase(st, now, kur8iov1alpha1.IncidentDiagnosed, "remediation "+name+", made for another incident, was skipped")
			return 0, r.remediate(ctx, inc, now)
		}
	}
	switch rem.Status.Phase {
	case kur8iov1alpha1.RemediationRunning:
		incident.SetPhase(st, now, kur8iov1alpha1.IncidentRemediating, "remediation "+name+" is running")
	case kur8iov1alpha1.RemediationVerifying:
		incident.SetPhase(st, now, kur8iov1alpha1.IncidentVerifying, "remediation "+name+" is verifying")
	case kur8iov1alpha1.RemediationSucceeded:
		t := metav1.NewTime(now)
		st.ResolvedTime = &t
		resolve(st, now, "remediation "+name+" succeeded and verification passed")
	case kur8iov1alpha1.RemediationFailed:
		if ok, err := r.escalate(ctx, inc, &rem, now); err != nil || ok {
			return 0, err
		}
		undiagnosed(st, now, kur8iov1alpha1.UndiagnosedVerificationFailed,
			"remediation "+name+" failed: "+phaseMessage(rem.Status.Conditions))
	default:
		// Pending, AwaitingApproval, Rejected or Skipped: nothing has run.
		// The incident stays Diagnosed and ends if the fault goes away.
		if !st.FaultPresent {
			resolve(st, now, "the fault cleared")
			return 0, nil
		}
		incident.SetPhase(st, now, kur8iov1alpha1.IncidentDiagnosed, "remediation "+name+" is "+string(rem.Status.Phase))
	}
	return 0, nil
}

func resolve(st *kur8iov1alpha1.IncidentStatus, now time.Time, msg string) {
	st.UndiagnosedReason = ""
	incident.SetPhase(st, now, kur8iov1alpha1.IncidentResolved, msg)
}

func undiagnosed(st *kur8iov1alpha1.IncidentStatus, now time.Time, reason kur8iov1alpha1.UndiagnosedReason, msg string) {
	st.UndiagnosedReason = reason
	incident.SetPhase(st, now, kur8iov1alpha1.IncidentUndiagnosed, msg)
}

// recordPhase counts a phase change and emits an Event for it.
func (r *IncidentReconciler) recordPhase(before, after *kur8iov1alpha1.KuratioIncident) {
	if before.Status.Phase == after.Status.Phase {
		return
	}
	metrics.IncidentTransitions.WithLabelValues(string(after.Spec.Domain), string(after.Status.Phase),
		string(after.Status.UndiagnosedReason)).Inc()
	if r.Recorder == nil {
		return
	}
	h := after.Status.History
	msg := ""
	if len(h) > 0 {
		msg = h[len(h)-1].Message
	}
	typ := corev1.EventTypeNormal
	if after.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed {
		typ = corev1.EventTypeWarning
	}
	r.Recorder.Eventf(after, nil, typ, string(after.Status.Phase), "Phase", "%s", msg)
}

// getPolicy returns the cluster Policy, or nil if there is none.
func getPolicy(ctx context.Context, c client.Reader) (*kur8iov1alpha1.KuratioPolicy, error) {
	return readPolicy(ctx, c, client.ObjectKey{Name: kur8iov1alpha1.PolicyName})
}

// SetupWithManager sets up the controller with the Manager. Incidents are
// reconciled on every change, status included, because the check writes the
// observations to status. A Policy change requeues the diagnosed incidents, so
// a domain moved out of observe gets its remediations, and the resolved ones,
// for a new incidentRetention.
func (r *IncidentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kur8iov1alpha1.KuratioIncident{}).
		Owns(&kur8iov1alpha1.KuratioRemediation{}).
		Watches(&kur8iov1alpha1.KuratioRemediation{}, handler.EnqueueRequestsFromMapFunc(r.joinedIncidents)).
		Watches(&kur8iov1alpha1.KuratioPolicy{}, handler.EnqueueRequestsFromMapFunc(r.policyIncidents)).
		Named("incident").
		Complete(r)
}

func (r *IncidentReconciler) policyIncidents(ctx context.Context, o client.Object) []reconcile.Request {
	var list kur8iov1alpha1.KuratioIncidentList
	if err := r.List(ctx, &list, r.Tenancy.policyScope(o)); err != nil {
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list.Items))
	for _, inc := range list.Items {
		if p := inc.Status.Phase; p == kur8iov1alpha1.IncidentDiagnosed || p == kur8iov1alpha1.IncidentResolved {
			reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&inc)})
		}
	}
	return reqs
}
