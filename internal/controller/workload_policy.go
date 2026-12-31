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
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	workloadsv1alpha1 "github.com/mnorrsken/kur8io/api/workloads/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/tenancy"
)

// Reasons of the CanRepair condition.
const (
	ReasonRightGiven   = "RoleBinding"
	ReasonRightMissing = "NoRoleBinding"
)

// rightRecheck is how often the right to repair is asked for again: a new or
// deleted RoleBinding tells Kuratio nothing.
const rightRecheck = 2 * time.Minute

// WorkloadPolicyReconciler validates the Policies of Kuratio Workloads, counts
// the soak of a team's domains, and says on its Policy whether Kuratio may
// repair there.
type WorkloadPolicyReconciler struct {
	PolicyReconciler
	Tenancy Tenancy
}

// Reconcile sets a Policy's status.
func (r *WorkloadPolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var p kur8iov1alpha1.KuratioPolicy
	if err := r.Get(ctx, req.NamespacedName, &p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	base := p.DeepCopy()
	problems := validatePolicy(&p.Spec, r.Clock)
	platform := p.Name == workloadsv1alpha1.PlatformPolicyName && p.Namespace == r.Tenancy.Shared
	joined := tenancy.Joined(&p, r.Tenancy.Shared)
	switch {
	case platform || joined || !p.DeletionTimestamp.IsZero():
	case p.Name == workloadsv1alpha1.PlatformPolicyName:
		problems = append(problems, "a Policy named platform counts only in Kuratio's own namespace; name it default")
	default:
		problems = append(problems, "Kuratio Workloads does not look at this namespace: it belongs to the platform")
	}

	var after time.Duration
	if joined {
		// The soak counts for what the platform allows, so a domain does not
		// get old enough for enforce while the platform keeps it in observe.
		pol, err := r.Tenancy.policy(ctx, r.Client, p.Namespace)
		if err != nil || pol == nil {
			return ctrl.Result{}, err
		}
		if p.Status.Domains, after, err = r.soak(ctx, pol, r.Clock.Now()); err != nil {
			return ctrl.Result{}, err
		}
		can, err := r.Tenancy.canRepair(ctx, r.Client, p.Namespace)
		if err != nil {
			return ctrl.Result{}, err
		}
		setCanRepair(&p.Status.Conditions, p.Generation, can)
		if after == 0 || after > rightRecheck {
			after = rightRecheck
		}
	} else {
		p.Status.Domains = nil
		meta.RemoveStatusCondition(&p.Status.Conditions, workloadsv1alpha1.ConditionCanRepair)
	}
	changed := setReady(&p.Status.Conditions, p.Generation, problems)
	p.Status.ObservedGeneration = p.Generation
	if !equality.Semantic.DeepEqual(base.Status, p.Status) {
		if err := r.Status().Patch(ctx, &p, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
	}
	if changed {
		recordValidity(r.Recorder, &p, problems)
	}
	return ctrl.Result{RequeueAfter: after}, nil
}

func setCanRepair(conds *[]metav1.Condition, generation int64, can bool) {
	c := metav1.Condition{Type: workloadsv1alpha1.ConditionCanRepair, Status: metav1.ConditionTrue, Reason: ReasonRightGiven,
		Message: "Kuratio may delete pods in this namespace", ObservedGeneration: generation}
	if !can {
		c.Status, c.Reason = metav1.ConditionFalse, ReasonRightMissing
		c.Message = "Kuratio only reads here. To let it repair, bind the ClusterRole for repairs to its ServiceAccount"
	}
	meta.SetStatusCondition(conds, c)
}

// SetupWithManager sets up the controller with the Manager. The platform's
// Policy changes what counts for every team.
func (r *WorkloadPolicyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kur8iov1alpha1.KuratioPolicy{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&kur8iov1alpha1.KuratioPolicy{}, handler.EnqueueRequestsFromMapFunc(r.teams),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Named("policy").
		Complete(r)
}

// teams are all Policies, when o is the platform's.
func (r *WorkloadPolicyReconciler) teams(ctx context.Context, o client.Object) []reconcile.Request {
	if o.GetNamespace() != r.Tenancy.Shared {
		return nil
	}
	var list kur8iov1alpha1.KuratioPolicyList
	if err := r.List(ctx, &list); err != nil {
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(list.Items))
	for i := range list.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
	}
	return reqs
}
