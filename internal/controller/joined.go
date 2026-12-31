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
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/safety"
	"github.com/mnorrsken/kur8io/pkg/decision"
)

// One stopped unit often gives several incidents, such as the kubelet, the
// container runtime and etcd on a k3s server, and all their runbooks restart
// that unit. An incident then joins the Remediation that is there already, so
// a human approves once and the unit restarts once.
//
// Joining never makes anything run. The gate judges the Remediation by the
// incident it was made for. If that one no longer needs it, it is skipped, and
// a joined incident gets its own, with its own mode, risk and approval.

// joinable returns the name of another incident's Remediation that does for
// inc what a new one of rb would do, or "". own is the name a new one would
// get, and d what the Policy says about it.
func (r *IncidentReconciler) joinable(ctx context.Context, inc *kur8iov1alpha1.KuratioIncident, rb *kur8iov1alpha1.KuratioRunbook,
	policy *kur8iov1alpha1.KuratioPolicy, d decision.Decision, own string) (string, error) {
	if d.Next != decision.Run && d.Next != decision.Approval {
		return "", nil
	}
	// Uncached: the incidents of one fault are diagnosed within the same
	// second, and the cache may not have the first one's Remediation yet.
	reader := r.APIReader
	if reader == nil {
		reader = r.Client
	}
	var list kur8iov1alpha1.KuratioRemediationList
	if err := reader.List(ctx, &list, client.InNamespace(inc.Namespace)); err != nil {
		return "", fmt.Errorf("listing remediations: %w", err)
	}
	if slices.ContainsFunc(list.Items, func(o kur8iov1alpha1.KuratioRemediation) bool { return o.Name == own }) {
		// Made in an earlier try that could not write the incident.
		return "", nil
	}
	// Those that run come first, then the oldest.
	slices.SortFunc(list.Items, func(a, b kur8iov1alpha1.KuratioRemediation) int {
		waits := func(o *kur8iov1alpha1.KuratioRemediation) int {
			if o.Status.StartTime != nil {
				return 0
			}
			return 1
		}
		return cmp.Or(waits(&a)-waits(&b), a.CreationTimestamp.Compare(b.CreationTimestamp.Time), cmp.Compare(a.Name, b.Name))
	})
	for i := range list.Items {
		o := &list.Items[i]
		if o.Spec.DryRun || o.Spec.Target != inc.Spec.Target || o.Spec.NodeName != inc.Spec.NodeName ||
			!inTime(o, &inc.Status) {
			continue
		}
		var orb kur8iov1alpha1.KuratioRunbook
		if err := r.Get(ctx, r.Tenancy.rule(o.Spec.RunbookRef), &orb); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return "", fmt.Errorf("reading runbook %s: %w", o.Spec.RunbookRef, err)
		}
		if orb.Generation != o.Spec.RunbookGeneration || !sameRepair(rb, &orb) {
			continue
		}
		// A repair that may run by itself does not wait for a human because
		// the other incident's domain asks one.
		if o.Status.StartTime == nil && d.Next == decision.Run && o.Spec.Approval != kur8iov1alpha1.ApprovalApproved &&
			decision.Decide(decision.Input{Policy: policy, Runbook: &orb, NoAgent: r.NoAgent}).Next != decision.Run {
			continue
		}
		return o.Name, nil
	}
	return "", nil
}

// sameRepair reports whether a Remediation of one runbook stands in for one of
// the other. A step with preconditions is judged by the incident that the
// Remediation was made for, so those are never shared.
func sameRepair(a, b *kur8iov1alpha1.KuratioRunbook) bool {
	conditional := func(s kur8iov1alpha1.Step) bool { return len(s.Preconditions) > 0 }
	return safety.SameActions(a, b) &&
		!slices.ContainsFunc(a.Spec.Steps, conditional) && !slices.ContainsFunc(b.Spec.Steps, conditional)
}

// inTime reports whether the Remediation's actions can still fix the
// incident's fault: they are not done yet, or were done after it began.
func inTime(rem *kur8iov1alpha1.KuratioRemediation, st *kur8iov1alpha1.IncidentStatus) bool {
	switch rem.Status.Phase {
	case "", kur8iov1alpha1.RemediationPending, kur8iov1alpha1.RemediationAwaitingApproval:
		return rem.Spec.Approval != kur8iov1alpha1.ApprovalRejected
	case kur8iov1alpha1.RemediationRunning:
		return true
	case kur8iov1alpha1.RemediationVerifying:
		since := st.FaultStartTime
		if since == nil {
			since = st.FaultSince
		}
		return since != nil && !since.After(stepsDone(&rem.Status))
	}
	return false
}

// judgeJoined ends an incident whose repair was another incident's
// Remediation, now Succeeded or Failed. It uses the verification of the
// incident's own runbook: a look of its check after the delay that sees no
// fault resolves it, and one that still sees it after the retries counts like
// a failed remediation of its own. It returns when to come back.
func (r *IncidentReconciler) judgeJoined(ctx context.Context, inc *kur8iov1alpha1.KuratioIncident, rem *kur8iov1alpha1.KuratioRemediation,
	now time.Time) (time.Duration, error) {
	st := &inc.Status
	var ver kur8iov1alpha1.Verification
	if st.Diagnosis != nil {
		var rb kur8iov1alpha1.KuratioRunbook
		if err := r.Get(ctx, r.Tenancy.rule(st.Diagnosis.RunbookRef), &rb); err == nil {
			ver = rb.Spec.Verification
		} else if !apierrors.IsNotFound(err) {
			return 0, fmt.Errorf("reading runbook %s: %w", st.Diagnosis.RunbookRef, err)
		}
	}
	delay := ver.Delay.Duration
	if delay <= 0 {
		delay = defaultVerificationDelay
	}
	interval, err := checkInterval(ctx, r.Client, r.Tenancy.rule(inc.Spec.CheckRef))
	if err != nil {
		return 0, err
	}
	first := stepsDone(&rem.Status).Add(delay)
	last := first.Add(time.Duration(ver.Retries) * interval)
	deadline := last.Add(2 * interval)
	seen := st.LastCheckedTime != nil && !st.LastCheckedTime.Time.Before(first)

	var why string
	switch {
	case !stepsSucceeded(rem):
		// The repair itself failed: there is nothing to wait for.
		if !st.FaultPresent {
			resolve(st, now, "the fault cleared")
			return 0, nil
		}
		why = "failed: " + phaseMessage(rem.Status.Conditions)
	case seen && !st.FaultPresent:
		t := metav1.NewTime(now)
		st.ResolvedTime = &t
		resolve(st, now, "remediation "+rem.Name+", made for incident "+rem.Spec.IncidentRef+", fixed this too")
		return 0, nil
	case seen && !st.LastCheckedTime.Time.Before(last):
		why = "ran, but the fault is still present"
	case !now.Before(deadline):
		why = "ran, but check " + inc.Spec.CheckRef + " gave no result in time; is it running?"
	default:
		incident.SetPhase(st, now, kur8iov1alpha1.IncidentVerifying,
			"remediation "+rem.Name+" is done; waiting for check "+inc.Spec.CheckRef)
		return deadline.Sub(now), nil
	}
	if ok, err := r.escalate(ctx, inc, rem, now); err != nil || ok {
		return 0, err
	}
	undiagnosed(st, now, kur8iov1alpha1.UndiagnosedVerificationFailed,
		"remediation "+rem.Name+", made for incident "+rem.Spec.IncidentRef+", "+why)
	return 0, nil
}

// stepsSucceeded reports whether all steps ran, or were skipped by a
// precondition.
func stepsSucceeded(rem *kur8iov1alpha1.KuratioRemediation) bool {
	return len(rem.Status.Steps) > 0 && !slices.ContainsFunc(rem.Status.Steps, func(s kur8iov1alpha1.StepStatus) bool {
		return s.Phase != kur8iov1alpha1.StepSucceeded && s.Phase != kur8iov1alpha1.StepSkipped
	})
}

// joinedIncidents are the incidents that wait for a Remediation. Owns only
// requeues the one it was made for.
func (r *IncidentReconciler) joinedIncidents(ctx context.Context, o client.Object) []reconcile.Request {
	var list kur8iov1alpha1.KuratioIncidentList
	if err := r.List(ctx, &list, client.InNamespace(o.GetNamespace())); err != nil {
		return nil
	}
	var reqs []reconcile.Request
	for i := range list.Items {
		if inc := &list.Items[i]; inc.Status.RemediationRef == o.GetName() && inc.Status.Phase != kur8iov1alpha1.IncidentResolved {
			reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(inc)})
		}
	}
	return reqs
}
