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
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/safety"
)

// PolicyReconciler validates the Policy: maintenance-window schedules and
// the exclusion selector, which the CRD schema cannot check. The safety gate
// fails closed on an invalid Policy; the Ready condition says why. It also
// tracks each domain's soak in status.domains: enforce takes effect only
// after the soak period in suggest without a failed or rejected remediation.
type PolicyReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Clock    clock.PassiveClock
	Recorder events.EventRecorder
}

// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=policies,verbs=get;list;watch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=policies/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=incidents;remediations,verbs=get;list;watch

// Reconcile sets the Policy's Ready condition.
func (r *PolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var p kur8iov1alpha1.Policy
	if err := r.Get(ctx, req.NamespacedName, &p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	problems := validatePolicy(&p.Spec, r.Clock)

	base := p.DeepCopy()
	changed := setReady(&p.Status.Conditions, p.Generation, problems)
	domains, after, err := r.soak(ctx, &p, r.Clock.Now())
	if err != nil {
		return ctrl.Result{}, err
	}
	p.Status.Domains = domains
	if !changed && p.Status.ObservedGeneration == p.Generation && equality.Semantic.DeepEqual(base.Status, p.Status) {
		return ctrl.Result{RequeueAfter: after}, nil
	}
	p.Status.ObservedGeneration = p.Generation
	if err := r.Status().Patch(ctx, &p, client.MergeFrom(base)); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if changed {
		recordValidity(r.Recorder, &p, problems)
	}
	return ctrl.Result{RequeueAfter: after}, nil
}

// soakRecheck is how often a soaking domain is looked at again, to pick up
// failed or rejected remediations before its soak would end.
const soakRecheck = time.Hour

// soak computes status.domains: when each domain set to suggest or enforce
// left observe, its last problem, and whether enforce is in effect. It
// returns when to look again.
func (r *PolicyReconciler) soak(ctx context.Context, p *kur8iov1alpha1.Policy,
	now time.Time) ([]kur8iov1alpha1.DomainStatus, time.Duration, error) {
	period := safety.SoakPeriod(p)
	type want struct {
		key  string
		mode kur8iov1alpha1.Mode
	}
	var wants []want
	for _, d := range p.Spec.Domains {
		if d.Mode == kur8iov1alpha1.ModeSuggest || d.Mode == kur8iov1alpha1.ModeEnforce {
			wants = append(wants, want{string(d.Name), d.Mode})
		}
	}
	if m := p.Spec.DefaultMode; m == kur8iov1alpha1.ModeSuggest || m == kur8iov1alpha1.ModeEnforce {
		wants = append(wants, want{safety.SoakAll, m})
	}
	if len(wants) == 0 {
		return nil, 0, nil
	}
	prev := map[string]kur8iov1alpha1.DomainStatus{}
	for _, d := range p.Status.Domains {
		prev[d.Name] = d
	}
	last, err := r.problems(ctx, p)
	if err != nil {
		return nil, 0, err
	}
	var after time.Duration
	out := make([]kur8iov1alpha1.DomainStatus, 0, len(wants))
	for _, w := range wants {
		d, ok := prev[w.key]
		if !ok {
			d = kur8iov1alpha1.DomainStatus{Name: w.key, SinceTime: metav1.NewTime(now)}
		}
		if w.mode == kur8iov1alpha1.ModeSuggest {
			d.Mode, d.EnforceTime = kur8iov1alpha1.ModeSuggest, nil
		}
		if d.EnforceTime == nil {
			if pr, ok := last[w.key]; ok && pr.Status.CompletionTime.After(d.SinceTime.Time) &&
				(d.LastProblemTime == nil || pr.Status.CompletionTime.After(d.LastProblemTime.Time)) {
				d.LastProblemTime, d.LastProblem = pr.Status.CompletionTime.DeepCopy(), pr.Name
			}
		}
		if w.mode == kur8iov1alpha1.ModeEnforce && d.EnforceTime == nil {
			start := d.SinceTime.Time
			if d.LastProblemTime != nil && d.LastProblemTime.After(start) {
				start = d.LastProblemTime.Time
			}
			if end := start.Add(period); now.Before(end) {
				d.Mode = kur8iov1alpha1.ModeSuggest
				wait := min(end.Sub(now), soakRecheck)
				if after == 0 || wait < after {
					after = wait
				}
			} else {
				t := metav1.NewTime(now)
				d.Mode, d.EnforceTime = kur8iov1alpha1.ModeEnforce, &t
			}
		}
		out = append(out, d)
	}
	return out, after, nil
}

// problems returns the latest failed or rejected remediation per soak key.
// Dry runs do not count.
func (r *PolicyReconciler) problems(ctx context.Context,
	p *kur8iov1alpha1.Policy) (map[string]*kur8iov1alpha1.Remediation, error) {
	var rems kur8iov1alpha1.RemediationList
	if err := r.List(ctx, &rems); err != nil {
		return nil, fmt.Errorf("listing remediations: %w", err)
	}
	var incs kur8iov1alpha1.IncidentList
	if err := r.List(ctx, &incs); err != nil {
		return nil, fmt.Errorf("listing incidents: %w", err)
	}
	domain := make(map[string]kur8iov1alpha1.Domain, len(incs.Items))
	for _, inc := range incs.Items {
		domain[inc.Name] = inc.Spec.Domain
	}
	last := map[string]*kur8iov1alpha1.Remediation{}
	for i := range rems.Items {
		rem := &rems.Items[i]
		ph := rem.Status.Phase
		if rem.Spec.DryRun || rem.Status.CompletionTime == nil ||
			(ph != kur8iov1alpha1.RemediationFailed && ph != kur8iov1alpha1.RemediationRejected) {
			continue
		}
		d, ok := domain[rem.Spec.IncidentRef]
		if !ok {
			continue
		}
		key := safety.SoakKey(p, d)
		if cur := last[key]; cur == nil || rem.Status.CompletionTime.After(cur.Status.CompletionTime.Time) {
			last[key] = rem
		}
	}
	return last, nil
}

func validatePolicy(spec *kur8iov1alpha1.PolicySpec, clk clock.PassiveClock) []string {
	var problems []string
	for _, w := range spec.MaintenanceWindows {
		if _, _, err := safety.WindowOpen(w, clk.Now()); err != nil {
			problems = append(problems, problemf("maintenance window %s: %v", w.Name, err))
		}
	}
	if sel := spec.Exclusions.NodeSelector; sel != nil {
		if _, err := metav1.LabelSelectorAsSelector(sel); err != nil {
			problems = append(problems, problemf("exclusions.nodeSelector: %v", err))
		}
	}
	return problems
}

// SetupWithManager sets up the controller with the Manager.
func (r *PolicyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kur8iov1alpha1.Policy{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Named("policy").
		Complete(r)
}
