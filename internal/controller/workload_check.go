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
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/metrics"
	"github.com/mnorrsken/kur8io/internal/tenancy"
)

const (
	// namespacesAtOnce is in how many namespaces one check looks at a time.
	namespacesAtOnce = 8
	// checksAtOnce is how many checks run at a time.
	checksAtOnce = 4
	// defaultWorkloadInterval is the CRD's default.
	defaultWorkloadInterval = time.Minute
)

// WorkloadCheckReconciler validates the shared Checks of Kuratio Workloads and
// runs each of them in every namespace that joined, one namespace apart from
// the other: an error, or too many objects, in one says nothing about the
// rest. The Check's status names no namespace and no object, since everybody
// can read it; the log does.
type WorkloadCheckReconciler struct {
	CheckReconciler
	Tenancy Tenancy
}

// Reconcile validates a Check and, when it is due, runs it.
func (r *WorkloadCheckReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var chk kur8iov1alpha1.KuratioCheck
	if req.Namespace != r.Tenancy.Shared {
		return ctrl.Result{}, nil
	}
	if err := r.Get(ctx, req.NamespacedName, &chk); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	base := chk.DeepCopy()
	gvk, problems := r.validate(&chk)
	readyChanged := setReady(&chk.Status.Conditions, chk.Generation, problems)
	fresh := chk.Status.ObservedGeneration != chk.Generation
	chk.Status.ObservedGeneration = chk.Generation

	var result ctrl.Result
	if len(problems) == 0 {
		now := r.Clock.Now()
		interval := chk.Spec.Interval.Duration
		if interval <= 0 {
			interval = defaultWorkloadInterval
		}
		if last := chk.Status.LastRunTime; !fresh && last != nil && now.Before(last.Add(interval)) {
			return ctrl.Result{RequeueAfter: last.Add(interval).Sub(now)}, nil
		}
		failed, total, err := r.runEverywhere(ctx, &chk, gvk, now)
		if err != nil {
			return ctrl.Result{}, err
		}
		var noAnswer error
		if failed > 0 {
			noAnswer = fmt.Errorf("the last run failed in %d of %d namespaces; Kuratio's log says why", failed, total)
		}
		setAnswering(&chk.Status.Conditions, chk.Generation, now, noAnswer)
		t := metav1.NewTime(now)
		chk.Status.LastRunTime = &t
		result.RequeueAfter = interval
	} else {
		meta.RemoveStatusCondition(&chk.Status.Conditions, kur8iov1alpha1.ConditionAnswering)
	}

	if err := r.Status().Patch(ctx, &chk, client.MergeFrom(base)); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if readyChanged {
		recordValidity(r.Recorder, &chk, problems)
	}
	return result, nil
}

// validate returns the kind the check looks at, empty when it is optional and
// not served, and what is wrong with the check. The CRD does not let most of
// it through; this holds for an object that got in some other way.
func (r *WorkloadCheckReconciler) validate(chk *kur8iov1alpha1.KuratioCheck) (schema.GroupVersionKind, []string) {
	src := chk.Spec.Source.Kubernetes
	if src == nil || chk.Spec.Source.Type != kur8iov1alpha1.SourceKubernetes {
		return schema.GroupVersionKind{}, []string{"a check of workloads needs a Kubernetes source"}
	}
	var problems []string
	if src.Aggregate != nil || src.Namespace != "" || src.InfraNamespaces || src.NodeName != "" {
		problems = append(problems, "aggregate, namespace, infraNamespaces and nodeName are not for workloads")
	}
	problems = append(problems, validateCheckAs(r.Engine, engine.KindCheckWorkload, &chk.Spec)...)
	gvk, err := r.resolveNamespaced(src)
	if src.Optional && notServed(err) {
		gvk = schema.GroupVersionKind{}
	} else if err != nil {
		problems = append(problems, err.Error())
	}
	for i := range src.Related {
		rel := &src.Related[i]
		if rel.Namespace != "" || rel.InfraNamespaces {
			problems = append(problems, problemf("related %s: namespace and infraNamespaces are not for workloads", rel.Name))
		}
		if _, err := r.resolveNamespaced(&kur8iov1alpha1.KubernetesSource{APIVersion: rel.APIVersion, Kind: rel.Kind}); err != nil &&
			!notServed(err) {
			problems = append(problems, problemf("related %s: %v", rel.Name, err))
		}
	}
	return gvk, problems
}

// resolveNamespaced is resolve for a kind that must have a namespace.
func (r *WorkloadCheckReconciler) resolveNamespaced(src *kur8iov1alpha1.KubernetesSource) (schema.GroupVersionKind, error) {
	gvk, err := r.resolve(src)
	if err != nil {
		return gvk, err
	}
	m, err := r.RESTMapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil {
		return gvk, err
	}
	if m.Scope.Name() != meta.RESTScopeNameNamespace {
		return gvk, fmt.Errorf("source.kubernetes: %s has no namespace", gvk.Kind)
	}
	return gvk, nil
}

// runEverywhere runs a check in every namespace that joined. It returns in how
// many it could not tell about all objects, out of how many.
func (r *WorkloadCheckReconciler) runEverywhere(ctx context.Context, chk *kur8iov1alpha1.KuratioCheck, gvk schema.GroupVersionKind,
	now time.Time) (failed, total int, err error) {
	var policies kur8iov1alpha1.KuratioPolicyList
	if err := r.List(ctx, &policies); err != nil {
		return 0, 0, fmt.Errorf("listing policies: %w", err)
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		slot = make(chan struct{}, namespacesAtOnce)
		sum  = kur8iov1alpha1.CheckPass
	)
	for i := range policies.Items {
		pol := &policies.Items[i]
		if !tenancy.Joined(pol, r.Tenancy.Shared) {
			continue
		}
		total++
		slot <- struct{}{}
		wg.Go(func() {
			defer func() { <-slot }()
			out, err := r.runIn(ctx, chk, gvk, pol, now)
			if err == nil {
				err = out.noAnswer
			}
			if err != nil {
				logf.FromContext(ctx).Error(err, "Check failed in a namespace", "check", chk.Name, "namespace", pol.Namespace)
			}
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
				failed++
				metrics.CheckEvaluationErrors.WithLabelValues(chk.Name).Inc()
			case out.result == kur8iov1alpha1.CheckFault:
				sum = kur8iov1alpha1.CheckFault
			}
		})
	}
	wg.Wait()
	if failed > 0 && sum == kur8iov1alpha1.CheckPass {
		sum = kur8iov1alpha1.CheckError
	}
	metrics.CheckRuns.WithLabelValues(chk.Name, string(sum)).Inc()
	return failed, total, nil
}

// runIn runs a check in the namespace of a team's Policy. Everything it reads
// comes from there, and so do the incidents it writes.
func (r *WorkloadCheckReconciler) runIn(ctx context.Context, chk *kur8iov1alpha1.KuratioCheck, gvk schema.GroupVersionKind,
	pol *kur8iov1alpha1.KuratioPolicy, now time.Time) (outcome, error) {
	var ns corev1.Namespace
	if err := r.Get(ctx, client.ObjectKey{Name: pol.Namespace}, &ns); apierrors.IsNotFound(err) ||
		err == nil && !ns.DeletionTimestamp.IsZero() {
		return outcome{result: kur8iov1alpha1.CheckPass}, nil
	} else if err != nil {
		return outcome{}, fmt.Errorf("reading namespace %s: %w", pol.Namespace, err)
	}
	src := chk.Spec.Source.Kubernetes
	in := r.CheckReconciler
	in.APIReader = namespacedReader{r.APIReader, pol.Namespace}
	if gvk.Empty() {
		return outcome{result: kur8iov1alpha1.CheckPass}, incident.ApplyInNamespace(ctx, r.Client, now, chk, pol, nil, true)
	}
	list, complete, err := in.list(ctx, src, gvk, nil)
	if src.Optional && notServed(err) {
		return outcome{result: kur8iov1alpha1.CheckPass}, incident.ApplyInNamespace(ctx, r.Client, now, chk, pol, nil, true)
	} else if err != nil {
		return outcome{}, err
	}
	vars := map[string]any{"related": map[string]any{}}
	if len(list.Items) > 0 {
		if vars["related"], err = in.related(ctx, src, nil); err != nil {
			return outcome{}, err
		}
	}
	obs, all := in.evaluateAll(ctx, chk, engine.KindCheckWorkload, list.Items, now, vars)
	for i := range obs {
		// A node is nothing a team can repair, and the node rules of the gate
		// are for the cluster.
		obs[i].NodeName = ""
		if obs[i].Target.Namespace != pol.Namespace {
			obs[i].Err = errOtherNamespace
		}
	}
	if err := incident.ApplyInNamespace(ctx, r.Client, now, chk, pol, obs, complete && all); err != nil {
		return outcome{}, err
	}
	out := summarize(obs)
	if !complete {
		out.noAnswer = errors.Join(out.noAnswer, fmt.Errorf("more than %d objects; only the first ones were looked at", r.maxObjects()))
	}
	return out, nil
}

// SetupWithManager sets up the controller with the Manager. Only spec changes
// trigger a reconcile; the run schedule comes from RequeueAfter.
func (r *WorkloadCheckReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kur8iov1alpha1.KuratioCheck{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		WithOptions(controller.Options{MaxConcurrentReconciles: checksAtOnce}).
		Named("check").
		Complete(r)
}
