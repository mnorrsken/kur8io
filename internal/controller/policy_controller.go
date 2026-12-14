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
// fails closed on an invalid Policy; the Ready condition says why.
type PolicyReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Clock    clock.PassiveClock
	Recorder events.EventRecorder
}

// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=policies,verbs=get;list;watch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=policies/status,verbs=get;update;patch

// Reconcile sets the Policy's Ready condition.
func (r *PolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var p kur8iov1alpha1.Policy
	if err := r.Get(ctx, req.NamespacedName, &p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	problems := validatePolicy(&p.Spec, r.Clock)

	base := p.DeepCopy()
	if !setReady(&p.Status.Conditions, p.Generation, problems) && p.Status.ObservedGeneration == p.Generation {
		return ctrl.Result{}, nil
	}
	p.Status.ObservedGeneration = p.Generation
	if err := r.Status().Patch(ctx, &p, client.MergeFrom(base)); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	recordValidity(r.Recorder, &p, problems)
	return ctrl.Result{}, nil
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
