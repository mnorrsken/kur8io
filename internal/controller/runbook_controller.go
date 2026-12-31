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

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
)

// RunbookReconciler validates Runbooks: it compiles their CEL expressions and
// sets the Ready condition. Only Ready runbooks are used for diagnosis. The
// circuit-breaker part of the status is written by the Remediation
// reconciler.
type RunbookReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Engine   *engine.Engine
	Recorder events.EventRecorder
	Tenancy  Tenancy
}

// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratiorunbooks,verbs=get;list;watch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratiorunbooks/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Reconcile sets a Runbook's Ready condition.
func (r *RunbookReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var rb kur8iov1alpha1.KuratioRunbook
	if err := r.Get(ctx, req.NamespacedName, &rb); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if r.Tenancy.on() && rb.Namespace != r.Tenancy.Shared {
		return ctrl.Result{}, nil
	}
	problems := validateRunbook(r.Engine, &rb.Spec)
	if r.Tenancy.on() {
		problems = append(problems, workloadRunbookProblems(&rb.Spec)...)
	}

	base := rb.DeepCopy()
	readyChanged := setReady(&rb.Status.Conditions, rb.Generation, problems)
	pluginsChanged := false
	if calls := runbookPluginCalls(&rb.Spec); len(calls) > 0 || meta.FindStatusCondition(rb.Status.Conditions, kur8iov1alpha1.ConditionPlugins) != nil {
		pol, err := getPolicy(ctx, r.Client)
		if err != nil {
			return ctrl.Result{}, err
		}
		pluginsChanged = setPlugins(&rb.Status.Conditions, rb.Generation, pol, calls)
	}
	if !readyChanged && !pluginsChanged && rb.Status.ObservedGeneration == rb.Generation {
		return ctrl.Result{}, nil
	}
	rb.Status.ObservedGeneration = rb.Generation
	if err := r.Status().Patch(ctx, &rb, client.MergeFrom(base)); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if readyChanged {
		recordValidity(r.Recorder, &rb, problems)
	}
	return ctrl.Result{}, nil
}

// validateRunbook returns what is wrong with a runbook that the CRD schema
// cannot check: CEL expressions that do not compile.
func validateRunbook(e *engine.Engine, spec *kur8iov1alpha1.RunbookSpec) []string {
	var problems []string
	if spec.Diagnosis.When != "" {
		if err := e.Compile(engine.KindDiagnosis, string(spec.Diagnosis.When)); err != nil {
			problems = append(problems, problemf("diagnosis.when: %v", err))
		}
	}
	for _, s := range spec.Steps {
		for i, pre := range s.Preconditions {
			if err := e.Compile(engine.KindPrecondition, string(pre)); err != nil {
				problems = append(problems, problemf("step %s precondition %d: %v", s.Name, i, err))
			}
		}
	}
	return problems
}

// workloadRunbookProblems returns what a runbook of Kuratio Workloads may not
// have. The CRD does not let it through either. An action must act on the
// incident's own target: one that names an object could name another team's.
func workloadRunbookProblems(spec *kur8iov1alpha1.RunbookSpec) []string {
	var problems []string
	for _, s := range spec.Steps {
		if s.Action.Type != kur8iov1alpha1.ActionRestartPod || s.Action.RestartPod != nil {
			problems = append(problems, problemf("step %s: only RestartPod without parameters is for workloads", s.Name))
		}
	}
	if spec.Offline || spec.LastResort {
		problems = append(problems, "offline and lastResort are not for workloads")
	}
	return problems
}

// recordValidity emits an Event after the Ready condition changed.
func recordValidity(rec events.EventRecorder, obj runtime.Object, problems []string) {
	if rec == nil {
		return
	}
	if len(problems) > 0 {
		rec.Eventf(obj, nil, corev1.EventTypeWarning, EventInvalid, "Validate", "%s", cut(problems[0], maxConditionMessage))
		return
	}
	rec.Eventf(obj, nil, corev1.EventTypeNormal, EventValid, "Validate", "spec is valid")
}

// SetupWithManager sets up the controller with the Manager. Status changes
// (breakers, conditions) do not trigger a reconcile; only spec changes do.
func (r *RunbookReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kur8iov1alpha1.KuratioRunbook{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&kur8iov1alpha1.KuratioPolicy{}, handler.EnqueueRequestsFromMapFunc(onPolicy(mgr.GetClient(),
			func() *kur8iov1alpha1.KuratioRunbookList { return &kur8iov1alpha1.KuratioRunbookList{} },
			func(l *kur8iov1alpha1.KuratioRunbookList) []string {
				var out []string
				for _, rb := range l.Items {
					if len(runbookPluginCalls(&rb.Spec)) > 0 {
						out = append(out, rb.Name)
					}
				}
				return out
			}))).
		Named("runbook").
		Complete(r)
}
