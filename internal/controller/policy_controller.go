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
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/safety"
	"github.com/mnorrsken/kur8io/pkg/decision"
)

// Reasons of the Policy's NodeAgent condition.
const (
	ReasonAgentInstalled = "Installed"
	ReasonAgentOff       = "TurnedOff"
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
	// NoAgent is set when Kuratio runs without the node agent. The NodeAgent
	// condition tells readers of the API.
	NoAgent bool
}

// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratiopolicies,verbs=get;list;watch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratiopolicies/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioincidents;kuratioremediations,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch

// Reconcile sets the Policy's Ready condition.
func (r *PolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var p kur8iov1alpha1.KuratioPolicy
	if err := r.Get(ctx, req.NamespacedName, &p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	problems := validatePolicy(&p.Spec, r.Clock)

	base := p.DeepCopy()
	changed := setReady(&p.Status.Conditions, p.Generation, problems)
	setNodeAgent(&p.Status.Conditions, p.Generation, r.NoAgent)
	domains, after, err := r.soak(ctx, &p, r.Clock.Now())
	if err != nil {
		return ctrl.Result{}, err
	}
	p.Status.Domains = domains
	maint, settles, err := r.maintenance(ctx, &p, r.Clock.Now())
	if err != nil {
		return ctrl.Result{}, err
	}
	p.Status.Maintenance = maint
	if settles > 0 && (after == 0 || settles < after) {
		after = settles
	}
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

// setNodeAgent sets the NodeAgent condition: whether the node agent is
// installed, as the controller was told.
func setNodeAgent(conds *[]metav1.Condition, generation int64, noAgent bool) {
	c := metav1.Condition{Type: kur8iov1alpha1.ConditionNodeAgent, Status: metav1.ConditionTrue,
		Reason: ReasonAgentInstalled, Message: "the node agent is installed", ObservedGeneration: generation}
	if noAgent {
		c.Status, c.Reason = metav1.ConditionFalse, ReasonAgentOff
		c.Message = "the node agent is turned off: no node checks, and no repair that needs it"
	}
	meta.SetStatusCondition(conds, c)
}

// soakRecheck is how often a soaking domain is looked at again, to pick up
// failed or rejected remediations before its soak would end.
const soakRecheck = time.Hour

// soak computes status.domains: when each domain set to suggest or enforce
// left observe, its last problem, and whether enforce is in effect. It
// returns when to look again.
func (r *PolicyReconciler) soak(ctx context.Context, p *kur8iov1alpha1.KuratioPolicy,
	now time.Time) ([]kur8iov1alpha1.DomainStatus, time.Duration, error) {
	period := decision.SoakPeriod(p)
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
		wants = append(wants, want{decision.SoakAll, m})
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

// problems returns the latest failed or rejected remediation per soak key. It
// counts for the domains of all incidents that waited for it. One that worked
// for the incident it was made for counts for a joined one that it did not
// fix. Dry runs do not count.
func (r *PolicyReconciler) problems(ctx context.Context,
	p *kur8iov1alpha1.KuratioPolicy) (map[string]*kur8iov1alpha1.KuratioRemediation, error) {
	var rems kur8iov1alpha1.KuratioRemediationList
	if err := r.List(ctx, &rems, client.InNamespace(p.Namespace)); err != nil {
		return nil, fmt.Errorf("listing remediations: %w", err)
	}
	var incs kur8iov1alpha1.KuratioIncidentList
	if err := r.List(ctx, &incs, client.InNamespace(p.Namespace)); err != nil {
		return nil, fmt.Errorf("listing incidents: %w", err)
	}
	byName := make(map[string]*kur8iov1alpha1.KuratioIncident, len(incs.Items))
	for i := range incs.Items {
		byName[incs.Items[i].Name] = &incs.Items[i]
	}
	last := map[string]*kur8iov1alpha1.KuratioRemediation{}
	for i := range rems.Items {
		rem := &rems.Items[i]
		ph := rem.Status.Phase
		if rem.Spec.DryRun || rem.Status.CompletionTime == nil {
			continue
		}
		bad := ph == kur8iov1alpha1.RemediationFailed || ph == kur8iov1alpha1.RemediationRejected
		for _, name := range append([]string{rem.Spec.IncidentRef}, rem.Status.Incidents...) {
			inc := byName[name]
			if inc == nil || (!bad && !notFixedBy(inc, rem)) {
				continue
			}
			key := decision.SoakKey(p, inc.Spec.Domain)
			if cur := last[key]; cur == nil || rem.Status.CompletionTime.After(cur.Status.CompletionTime.Time) {
				last[key] = rem
			}
		}
	}
	return last, nil
}

// notFixedBy reports whether a joined incident's fault outlasted a remediation
// that succeeded for another one.
func notFixedBy(inc *kur8iov1alpha1.KuratioIncident, rem *kur8iov1alpha1.KuratioRemediation) bool {
	return rem.Status.Phase == kur8iov1alpha1.RemediationSucceeded && inc.Status.RemediationRef == rem.Name &&
		inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed &&
		inc.Status.UndiagnosedReason == kur8iov1alpha1.UndiagnosedVerificationFailed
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

// DefaultSettle is how long a node that became Ready again stays in
// maintenance when the Policy does not say, while its pods (CNI agent,
// kube-proxy) start.
const DefaultSettle = 5 * time.Minute

// maintenance lists the nodes in maintenance: cordoned, or Ready for less
// than the Policy's settlePeriod. A node that is not Ready is not in
// maintenance on that account: a crashed node or a stopped kubelet is what
// Kuratio repairs. It returns when the first Settling node leaves.
func (r *PolicyReconciler) maintenance(ctx context.Context, p *kur8iov1alpha1.KuratioPolicy,
	now time.Time) ([]kur8iov1alpha1.NodeMaintenance, time.Duration, error) {
	settle := DefaultSettle
	if p.Spec.SettlePeriod != nil {
		settle = p.Spec.SettlePeriod.Duration
	}
	var nodes corev1.NodeList
	if err := r.List(ctx, &nodes); err != nil {
		return nil, 0, fmt.Errorf("listing nodes: %w", err)
	}
	var out []kur8iov1alpha1.NodeMaintenance
	var after time.Duration
	for _, n := range nodes.Items {
		if n.Spec.Unschedulable {
			out = append(out, kur8iov1alpha1.NodeMaintenance{Node: n.Name, Reason: kur8iov1alpha1.MaintenanceCordoned})
			continue
		}
		for _, c := range n.Status.Conditions {
			if c.Type != corev1.NodeReady || c.Status != corev1.ConditionTrue {
				continue
			}
			until := c.LastTransitionTime.Add(settle)
			if left := until.Sub(now); left > 0 {
				t := metav1.NewTime(until)
				out = append(out, kur8iov1alpha1.NodeMaintenance{Node: n.Name,
					Reason: kur8iov1alpha1.MaintenanceSettling, UntilTime: &t})
				if after == 0 || left < after {
					after = left
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b kur8iov1alpha1.NodeMaintenance) int { return strings.Compare(a.Node, b.Node) })
	return out, after, nil
}

// nodeMaintenanceChanged passes node events that can change the
// maintenance list: a node added or removed, cordoned or uncordoned, or
// turning Ready.
func nodeMaintenanceChanged() predicate.Funcs {
	ready := func(n *corev1.Node) time.Time {
		for _, c := range n.Status.Conditions {
			if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
				return c.LastTransitionTime.Time
			}
		}
		return time.Time{}
	}
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			o, ok1 := e.ObjectOld.(*corev1.Node)
			n, ok2 := e.ObjectNew.(*corev1.Node)
			return !ok1 || !ok2 || o.Spec.Unschedulable != n.Spec.Unschedulable || !ready(o).Equal(ready(n))
		},
		GenericFunc: func(event.GenericEvent) bool { return false },
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *PolicyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	toPolicy := handler.EnqueueRequestsFromMapFunc(func(context.Context, client.Object) []reconcile.Request {
		return []reconcile.Request{{Name: kur8iov1alpha1.PolicyName}}
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&kur8iov1alpha1.KuratioPolicy{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&corev1.Node{}, toPolicy, builder.WithPredicates(nodeMaintenanceChanged())).
		Named("policy").
		Complete(r)
}
