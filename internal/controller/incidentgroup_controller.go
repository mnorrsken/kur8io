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
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/incidentgroup"
)

// groupsMissingRetry is how often to look again for the IncidentGroup CRD.
const groupsMissingRetry = 10 * time.Minute

// IncidentGroupReconciler puts incidents that began together in one
// IncidentGroup. It writes only status.group of the incidents and the group
// objects; nothing Kuratio does waits for it, except that a first notice
// gives it a few seconds (GroupWait).
//
// Every event leads to the same single request, and a pass looks at all
// incidents: two faults in the same second must not start two groups.
type IncidentGroupReconciler struct {
	client.Client
	// APIReader reads incidents and groups without a cache. A pass builds on
	// what the one before wrote, which a cache may not have yet. It also
	// means no watch on IncidentGroups: the controller must start when an
	// upgrade forgot the CRD.
	APIReader client.Reader
	Clock     clock.PassiveClock
}

// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioincidentgroups,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioincidentgroups/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioincidents,verbs=get;list;watch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioincidents/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratiochecks;kuratiopolicies,verbs=get;list;watch

// Reconcile brings all groups up to date.
func (r *IncidentGroupReconciler) Reconcile(ctx context.Context, _ ctrl.Request) (ctrl.Result, error) {
	var groups kur8iov1alpha1.KuratioIncidentGroupList
	if err := r.APIReader.List(ctx, &groups); err != nil {
		if meta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
			logf.FromContext(ctx).Info("Incidents are not grouped: the IncidentGroup CRD is not installed. Apply the CRDs of this version")
			return ctrl.Result{RequeueAfter: groupsMissingRetry}, nil
		}
		return ctrl.Result{}, fmt.Errorf("listing incident groups: %w", err)
	}
	var incidents kur8iov1alpha1.KuratioIncidentList
	if err := r.APIReader.List(ctx, &incidents); err != nil {
		return ctrl.Result{}, fmt.Errorf("listing incidents: %w", err)
	}
	var list kur8iov1alpha1.KuratioCheckList
	if err := r.List(ctx, &list); err != nil {
		return ctrl.Result{}, fmt.Errorf("listing checks: %w", err)
	}
	checks := make(map[string]*kur8iov1alpha1.KuratioCheck, len(list.Items))
	for i := range list.Items {
		checks[list.Items[i].Name] = &list.Items[i]
	}
	policy, err := getPolicy(ctx, r.Client)
	if err != nil {
		return ctrl.Result{}, err
	}
	keep := incidentRetention(policy)
	now := r.Clock.Now()

	var errs []error
	places := incidentgroup.Assign(incidents.Items, groups.Items, checks)
	for i := range incidents.Items {
		inc := &incidents.Items[i]
		ref, ok := places[inc.Name]
		if !ok {
			continue
		}
		// No optimistic lock: nobody else writes status.group.
		base := inc.DeepCopy()
		inc.Status.Group = &ref
		if err := r.Status().Patch(ctx, inc, client.MergeFrom(base)); client.IgnoreNotFound(err) != nil {
			errs = append(errs, fmt.Errorf("grouping incident %s: %w", inc.Name, err))
		}
	}
	if len(errs) > 0 {
		// The group objects follow from the incidents, so those come first.
		return ctrl.Result{}, errors.Join(errs...)
	}

	objects := make(map[string]*kur8iov1alpha1.KuratioIncidentGroup, len(groups.Items))
	for i := range groups.Items {
		objects[groups.Items[i].Name] = &groups.Items[i]
	}
	names := make(map[string]bool, len(objects))
	for name := range objects {
		names[name] = true
	}
	for i := range incidents.Items {
		if g := incidents.Items[i].Status.Group; g != nil {
			names[g.Name] = true
		}
	}
	var after time.Duration
	for name := range names {
		left, err := r.sync(ctx, name, objects[name], incidents.Items, keep, now)
		if err != nil {
			errs = append(errs, err)
		}
		if left > 0 && (after == 0 || left < after) {
			after = left
		}
	}
	if len(errs) > 0 {
		return ctrl.Result{}, errors.Join(errs...)
	}
	return ctrl.Result{RequeueAfter: after}, nil
}

// sync creates, updates or deletes the object of one group; obj is nil when
// there is none. It returns when the group's retention ends, 0 if it does
// not.
func (r *IncidentGroupReconciler) sync(ctx context.Context, name string, obj *kur8iov1alpha1.KuratioIncidentGroup,
	incidents []kur8iov1alpha1.KuratioIncident, keep time.Duration, now time.Time) (time.Duration, error) {
	var prev *kur8iov1alpha1.IncidentGroupStatus
	if obj != nil {
		prev = &obj.Status
	}
	st := incidentgroup.Status(name, prev, incidents, now)
	if st == nil {
		return 0, nil
	}
	var left time.Duration
	if st.EndTime != nil && keep > 0 {
		if left = st.EndTime.Add(keep).Sub(now); left <= 0 {
			// Its incidents can outlive it by a little: without obj, do not
			// create it again for them.
			if obj == nil {
				return 0, nil
			}
			if err := r.Delete(ctx, obj, client.Preconditions{UID: &obj.UID}); client.IgnoreNotFound(err) != nil {
				return 0, fmt.Errorf("deleting old incident group %s: %w", name, err)
			}
			return 0, nil
		}
	}
	if obj == nil {
		obj = &kur8iov1alpha1.KuratioIncidentGroup{Name: name}
		if err := r.Create(ctx, obj); err != nil {
			return 0, fmt.Errorf("creating incident group %s: %w", name, err)
		}
	}
	if equality.Semantic.DeepEqual(obj.Status, *st) {
		return left, nil
	}
	obj.Status = *st
	if err := r.Status().Update(ctx, obj); client.IgnoreNotFound(err) != nil {
		return 0, fmt.Errorf("updating incident group %s: %w", name, err)
	}
	return left, nil
}

// SetupWithManager watches the incidents, and the Policy for its retention.
func (r *IncidentGroupReconciler) SetupWithManager(mgr ctrl.Manager) error {
	all := handler.EnqueueRequestsFromMapFunc(func(context.Context, client.Object) []reconcile.Request {
		return []reconcile.Request{{Name: "all"}}
	})
	return ctrl.NewControllerManagedBy(mgr).
		Watches(&kur8iov1alpha1.KuratioIncident{}, all, builder.WithPredicates(predicate.Funcs{UpdateFunc: groupMayChange})).
		Watches(&kur8iov1alpha1.KuratioPolicy{}, all, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Named("incidentgroup").
		Complete(r)
}

// groupMayChange leaves out most updates of an incident: a check writes one
// at every run that sees the fault.
func groupMayChange(e event.UpdateEvent) bool {
	was, ok1 := e.ObjectOld.(*kur8iov1alpha1.KuratioIncident)
	is, ok2 := e.ObjectNew.(*kur8iov1alpha1.KuratioIncident)
	if !ok1 || !ok2 {
		return true
	}
	return was.Status.FaultPresent != is.Status.FaultPresent || was.Status.Severity != is.Status.Severity ||
		!was.Status.FaultSince.Equal(is.Status.FaultSince)
}
