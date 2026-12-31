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
	"maps"
	"net"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/metrics"
	"github.com/mnorrsken/kur8io/internal/pluginclient"
)

// DefaultMaxObjects caps how many objects one Kubernetes-source check
// evaluates per run.
const DefaultMaxObjects = 5000

// EventEvaluationFailed is emitted when faultWhen fails on some objects.
const EventEvaluationFailed = "EvaluationFailed"

// CheckReconciler validates Checks and runs them on their interval. Checks
// with a Node source are run by the node agent.
type CheckReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// APIReader reads the checked objects straight from the API server, so
	// no informer is started for every kind a check names.
	APIReader  client.Reader
	RESTMapper meta.RESTMapper
	Engine     *engine.Engine
	Clock      clock.PassiveClock
	Recorder   events.EventRecorder
	MaxObjects int
	// ProbeEndpoint runs the probe of an Endpoints-source check on one
	// endpoint. Nil uses endpointprobe.
	ProbeEndpoint func(ctx context.Context, address string, udp bool, src *kur8iov1alpha1.EndpointsSource) map[string]any
	// Namespace is the controller's own, where Admission-source checks
	// create their objects with dry run.
	Namespace string
	// Admit creates an object with dry run for an Admission-source check.
	// Nil uses the client.
	Admit func(ctx context.Context, obj client.Object) error
	// Dial connects to a webhook's Service for a Webhooks-source check. Nil
	// uses net.Dialer.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// Plugins calls the cluster plugins on this controller's node, for
	// Plugin-source checks with scope Cluster. Nil calls none.
	Plugins *pluginclient.Registry
}

// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratiochecks,verbs=get;list;watch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratiochecks/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioincidents,verbs=get;list;watch;create
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioincidents/status,verbs=get;update;patch

// Read access for the objects that milestone 1 checks observe. Secrets and
// ConfigMaps are deliberately not here.
// +kubebuilder:rbac:groups="",resources=nodes;pods;namespaces;services;endpoints;events,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=deployments;daemonsets;statefulsets;replicasets,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims;persistentvolumes,verbs=get;list;watch
// +kubebuilder:rbac:groups=storage.k8s.io,resources=volumeattachments;csidrivers;csinodes;storageclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=discovery.k8s.io,resources=endpointslices,verbs=get;list;watch
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;list;watch
// +kubebuilder:rbac:groups=apiregistration.k8s.io,resources=apiservices,verbs=get;list;watch
// +kubebuilder:rbac:groups=admissionregistration.k8s.io,resources=validatingwebhookconfigurations;mutatingwebhookconfigurations,verbs=get;list;watch
// +kubebuilder:rbac:groups=certificates.k8s.io,resources=certificatesigningrequests,verbs=get;list;watch
// +kubebuilder:rbac:groups=policy,resources=poddisruptionbudgets,verbs=get;list;watch
// Not bgppeers: their spec can hold a password.
// +kubebuilder:rbac:groups=metallb.io,resources=ipaddresspools;servicel2statuses;servicebgpstatuses;configurationstates,verbs=get;list;watch
// FRR-K8s masks the passwords in the configuration that an FRRNodeState shows.
// +kubebuilder:rbac:groups=frrk8s.metallb.io,resources=bgpsessionstates;frrnodestates,verbs=get;list;watch
// +kubebuilder:rbac:groups=gateway.networking.k8s.io,resources=gateways;httproutes,verbs=get;list;watch
// +kubebuilder:rbac:groups=cert-manager.io,resources=certificates;issuers;clusterissuers,verbs=get;list;watch
// +kubebuilder:rbac:groups=acme.cert-manager.io,resources=orders;challenges,verbs=get;list;watch
// +kubebuilder:rbac:groups=argoproj.io,resources=applications,verbs=get;list;watch
// +kubebuilder:rbac:groups=k8up.io,resources=schedules;backups;checks;prunes;archives,verbs=get;list;watch
// +kubebuilder:rbac:groups=velero.io,resources=schedules;backups;backupstoragelocations;backuprepositories,verbs=get;list;watch
// +kubebuilder:rbac:groups=k8s.ovn.org,resources=egressips;egressservices;egressfirewalls;egressqoses;adminpolicybasedexternalroutes;userdefinednetworks;clusteruserdefinednetworks,verbs=get;list;watch
// +kubebuilder:rbac:groups=policy.networking.k8s.io,resources=adminnetworkpolicies;baselineadminnetworkpolicies,verbs=get;list;watch
// +kubebuilder:rbac:groups=route.openshift.io,resources=routes,verbs=get;list;watch

// Reconcile validates a Check and, when it is due, runs it.
func (r *CheckReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var chk kur8iov1alpha1.KuratioCheck
	if err := r.Get(ctx, req.NamespacedName, &chk); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	base := chk.DeepCopy()
	problems := validateCheck(r.Engine, &chk.Spec)
	var gvk schema.GroupVersionKind
	if src := chk.Spec.Source.Kubernetes; src != nil && chk.Spec.Source.Type == kur8iov1alpha1.SourceKubernetes {
		var err error
		if gvk, err = r.resolve(src); src.Optional && notServed(err) {
			gvk = schema.GroupVersionKind{}
		} else if err != nil {
			problems = append(problems, err.Error())
		}
	}
	readyChanged := setReady(&chk.Status.Conditions, chk.Generation, problems)
	if calls := checkPluginCalls(&chk.Spec); len(calls) > 0 || meta.FindStatusCondition(chk.Status.Conditions, kur8iov1alpha1.ConditionPlugins) != nil {
		pol, err := getPolicy(ctx, r.Client)
		if err != nil {
			return ctrl.Result{}, err
		}
		setPlugins(&chk.Status.Conditions, chk.Generation, pol, calls)
	}
	generationChanged := chk.Status.ObservedGeneration != chk.Generation
	chk.Status.ObservedGeneration = chk.Generation

	var result ctrl.Result
	var runErr error
	// Node and Plugin sources run in the node agents, except cluster plugins.
	if len(problems) == 0 && !runByAgents(&chk.Spec.Source) {
		now := r.Clock.Now()
		interval := chk.Spec.Interval.Duration
		if interval <= 0 {
			interval = 30 * time.Second
		}
		due := generationChanged || chk.Status.LastRunTime == nil || !now.Before(chk.Status.LastRunTime.Add(interval))
		if !due {
			return ctrl.Result{RequeueAfter: chk.Status.LastRunTime.Add(interval).Sub(now)}, nil
		}
		res, err := r.runSource(ctx, &chk, gvk, now)
		switch {
		case errors.Is(err, pluginclient.ErrStarting):
			// Not a run: the last result stays.
			result.RequeueAfter = min(interval, pluginRetry)
		case err != nil:
			metrics.CheckRuns.WithLabelValues(chk.Name, string(kur8iov1alpha1.CheckError)).Inc()
			// The time and generation of the last run stay, so that the next
			// try is not held back.
			chk.Status.ObservedGeneration = base.Status.ObservedGeneration
			chk.Status.LastResult = kur8iov1alpha1.CheckError
			setAnswering(&chk.Status.Conditions, chk.Generation, now, err)
			runErr = err
		default:
			metrics.CheckRuns.WithLabelValues(chk.Name, string(res.result)).Inc()
			t := metav1.NewTime(now)
			chk.Status.LastRunTime = &t
			chk.Status.LastResult = res.result
			setAnswering(&chk.Status.Conditions, chk.Generation, now, res.noAnswer)
			result.RequeueAfter = interval
		}
	} else if err := r.agentsAnswer(ctx, &chk, len(problems) == 0); err != nil {
		return ctrl.Result{}, err
	}

	if err := r.Status().Patch(ctx, &chk, client.MergeFrom(base)); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, errors.Join(runErr, err)
	}
	if readyChanged {
		recordValidity(r.Recorder, &chk, problems)
	}
	return result, runErr
}

// runSource runs a check that is due. gvk is the kind a Kubernetes source
// names.
func (r *CheckReconciler) runSource(ctx context.Context, chk *kur8iov1alpha1.KuratioCheck, gvk schema.GroupVersionKind,
	now time.Time) (outcome, error) {
	switch chk.Spec.Source.Type {
	case kur8iov1alpha1.SourceKubernetes:
		return r.run(ctx, chk, gvk, now)
	case kur8iov1alpha1.SourceEndpoints:
		return r.runEndpoints(ctx, chk, now)
	case kur8iov1alpha1.SourceAdmission:
		return r.runAdmission(ctx, chk, now)
	case kur8iov1alpha1.SourceNetworkPolicy:
		return r.runNetworkPolicy(ctx, chk, now)
	case kur8iov1alpha1.SourceWebhooks:
		return r.runWebhooks(ctx, chk, now)
	case kur8iov1alpha1.SourcePlugin:
		return r.runPlugin(ctx, chk, now)
	}
	return outcome{}, fmt.Errorf("unknown source %q", chk.Spec.Source.Type)
}

// resolve checks that the source names a kind the API server serves.
func (r *CheckReconciler) resolve(src *kur8iov1alpha1.KubernetesSource) (schema.GroupVersionKind, error) {
	gv, err := schema.ParseGroupVersion(src.APIVersion)
	if err != nil {
		return schema.GroupVersionKind{}, fmt.Errorf("source.kubernetes.apiVersion: %w", err)
	}
	gvk := gv.WithKind(src.Kind)
	if _, err := r.RESTMapper.RESTMapping(gvk.GroupKind(), gvk.Version); err != nil {
		return schema.GroupVersionKind{}, fmt.Errorf("source.kubernetes: %s is not served: %w", gvk, err)
	}
	return gvk, nil
}

// notServed says that the API server does not serve a kind. The RESTMapper
// still knows a kind whose CRD was deleted; listing it is then not found.
func notServed(err error) bool { return meta.IsNoMatchError(err) || apierrors.IsNotFound(err) }

// validateCheck returns what is wrong with a check that the CRD schema cannot
// check: CEL expressions that do not compile for the check's source.
func validateCheck(e *engine.Engine, spec *kur8iov1alpha1.CheckSpec) []string {
	return validateCheckAs(e, exprKind(&spec.Source), spec)
}

// validateCheckAs is validateCheck for expressions of a kind.
func validateCheckAs(e *engine.Engine, kind engine.Kind, spec *kur8iov1alpha1.CheckSpec) []string {
	var problems []string
	if k := spec.Source.Kubernetes; k != nil && k.FieldSelector != "" {
		if _, err := fields.ParseSelector(k.FieldSelector); err != nil {
			problems = append(problems, problemf("source.kubernetes.fieldSelector: %v", err))
		}
	}
	vars := spec.Variables
	for i, v := range vars {
		if err := e.CompileWith(kind, vars[:i], string(v.Expression)); err != nil {
			// The others cannot compile without it.
			return append(problems, problemf("variable %s: %v", v.Name, err))
		}
	}
	if err := e.CompileWith(kind, vars, string(spec.FaultWhen)); err != nil {
		problems = append(problems, problemf("faultWhen: %v", err))
	}
	for _, ev := range spec.Evidence {
		if err := e.CompileWith(kind, vars, string(ev.Expression)); err != nil {
			problems = append(problems, problemf("evidence %s: %v", ev.Name, err))
		}
	}
	if k := spec.Source.Kubernetes; k != nil && k.NodeName != "" {
		if err := e.CompileWith(kind, vars, string(k.NodeName)); err != nil {
			problems = append(problems, problemf("source.kubernetes.nodeName: %v", err))
		}
	}
	if k := spec.Source.Kubernetes; k != nil && k.Aggregate != nil && k.Aggregate.Where != "" {
		if err := e.Compile(engine.KindCheckKubernetes, string(k.Aggregate.Where)); err != nil {
			problems = append(problems, problemf("source.kubernetes.aggregate.where: %v", err))
		}
	}
	return problems
}

func exprKind(src *kur8iov1alpha1.CheckSource) engine.Kind {
	switch src.Type {
	case kur8iov1alpha1.SourceNode, kur8iov1alpha1.SourcePlugin:
		return engine.KindCheckNode
	case kur8iov1alpha1.SourceEndpoints:
		return engine.KindCheckEndpoints
	case kur8iov1alpha1.SourceAdmission:
		return engine.KindCheckAdmission
	case kur8iov1alpha1.SourceNetworkPolicy:
		return engine.KindCheckNetworkPolicy
	case kur8iov1alpha1.SourceWebhooks:
		return engine.KindCheckWebhooks
	}
	if src.Kubernetes != nil && src.Kubernetes.Aggregate != nil {
		return engine.KindCheckAggregate
	}
	return engine.KindCheckKubernetes
}

// maxObjects is how many objects a check looks at in one run.
func (r *CheckReconciler) maxObjects() int {
	if r.MaxObjects <= 0 {
		return DefaultMaxObjects
	}
	return r.MaxObjects
}

// list reads the objects src selects, at most maxObjects. With more, complete
// is false: the run is partial and cannot tell which targets are gone.
func (r *CheckReconciler) list(ctx context.Context, src *kur8iov1alpha1.KubernetesSource, gvk schema.GroupVersionKind,
	infra []string) (list *unstructured.UnstructuredList, complete bool, err error) {
	var opts []client.ListOption
	if src.LabelSelector != nil {
		sel, err := metav1.LabelSelectorAsSelector(src.LabelSelector)
		if err != nil {
			return nil, false, fmt.Errorf("source.kubernetes.labelSelector: %w", err)
		}
		opts = append(opts, client.MatchingLabelsSelector{Selector: sel})
	}
	if src.FieldSelector != "" {
		sel, err := fields.ParseSelector(src.FieldSelector)
		if err != nil {
			return nil, false, fmt.Errorf("source.kubernetes.fieldSelector: %w", err)
		}
		opts = append(opts, client.MatchingFieldsSelector{Selector: sel})
	}
	namespaces := []string{src.Namespace}
	if src.InfraNamespaces {
		namespaces = infra
	}
	list, complete = &unstructured.UnstructuredList{}, true
	for _, ns := range namespaces {
		left := r.maxObjects() - len(list.Items)
		if left <= 0 {
			return list, false, nil
		}
		part := &unstructured.UnstructuredList{}
		part.SetGroupVersionKind(gvk.GroupVersion().WithKind(gvk.Kind + "List"))
		if err := r.APIReader.List(ctx, part, slices.Concat(opts,
			[]client.ListOption{client.InNamespace(ns), client.Limit(int64(left))})...); err != nil {
			return nil, false, fmt.Errorf("listing %s: %w", gvk, err)
		}
		list.Items = append(list.Items, part.Items...)
		complete = complete && part.GetContinue() == ""
	}
	return list, complete, nil
}

// clusterVars reads what faultWhen sees besides the object: the nodes, the
// infrastructure namespaces and, when there is an object to compare them
// with, the related objects.
func (r *CheckReconciler) clusterVars(ctx context.Context, src *kur8iov1alpha1.KubernetesSource, infra []string,
	compare bool) (map[string]any, error) {
	var nodes corev1.NodeList
	if err := r.List(ctx, &nodes); err != nil {
		return nil, fmt.Errorf("listing nodes: %w", err)
	}
	nodeNames, cordoned := make([]string, len(nodes.Items)), []string{}
	for i := range nodes.Items {
		nodeNames[i] = nodes.Items[i].Name
		if nodes.Items[i].Spec.Unschedulable {
			cordoned = append(cordoned, nodes.Items[i].Name)
		}
	}
	related := map[string]any{}
	if compare {
		var err error
		if related, err = r.related(ctx, src, infra); err != nil {
			return nil, err
		}
	}
	return map[string]any{"nodeNames": nodeNames, "cordonedNodes": cordoned, "infraNamespaces": infra,
		"related": related}, nil
}

// related reads the objects of other kinds that src compares its own with.
func (r *CheckReconciler) related(ctx context.Context, src *kur8iov1alpha1.KubernetesSource,
	infra []string) (map[string]any, error) {
	related := map[string]any{}
	for i := range src.Related {
		rel := &src.Related[i]
		sel := &kur8iov1alpha1.KubernetesSource{APIVersion: rel.APIVersion, Kind: rel.Kind, Namespace: rel.Namespace,
			InfraNamespaces: rel.InfraNamespaces, LabelSelector: rel.LabelSelector}
		gvk, err := r.resolve(sel)
		var list *unstructured.UnstructuredList
		complete := false
		if err == nil {
			list, complete, err = r.list(ctx, sel, gvk, infra)
		}
		if notServed(err) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("related %s: %w", rel.Name, err)
		}
		if !complete {
			return nil, fmt.Errorf("related %s: more than %d objects", rel.Name, r.maxObjects())
		}
		objects := make([]any, len(list.Items))
		for i := range list.Items {
			objects[i] = list.Items[i].Object
		}
		related[rel.Name] = objects
	}
	return related, nil
}

// run evaluates a Kubernetes-source check on every matching object and
// writes the observations to incidents. gvk is empty when the check's kind is
// optional and not served: then there are no objects.
func (r *CheckReconciler) run(ctx context.Context, chk *kur8iov1alpha1.KuratioCheck, gvk schema.GroupVersionKind,
	now time.Time) (outcome, error) {
	log := logf.FromContext(ctx)
	src := chk.Spec.Source.Kubernetes
	pol, err := getPolicy(ctx, r.Client)
	if err != nil {
		return outcome{}, err
	}
	infra := incident.InfraNamespaces(pol, r.Namespace)
	list, complete := &unstructured.UnstructuredList{}, true
	if !gvk.Empty() {
		list, complete, err = r.list(ctx, src, gvk, infra)
	}
	if gvk.Empty() || src.Optional && notServed(err) {
		// The add-on is not there, so nothing of it is broken.
		return outcome{result: kur8iov1alpha1.CheckPass}, incident.Apply(ctx, r.Client, now, chk, nil, true)
	} else if err != nil {
		return outcome{}, err
	}
	if !complete {
		log.Info("Check matches more objects than the cap; evaluating the first ones only",
			"check", chk.Name, "cap", r.maxObjects())
	}

	var obs []incident.Observation
	if src.Aggregate != nil {
		cluster, err := r.clusterVars(ctx, src, infra, false)
		if err != nil {
			return outcome{}, err
		}
		o := incident.Observation{Target: src.Aggregate.Target}
		var objects []any
		if objects, o.Err = where(ctx, r.Engine, src.Aggregate, list.Items, now, cluster); o.Err == nil {
			judge(ctx, r.Engine, chk, engine.KindCheckAggregate, map[string]any{"objects": objects, "now": now}, &o)
		}
		obs = append(obs, o)
	} else {
		cluster, err := r.clusterVars(ctx, src, infra, len(list.Items) > 0)
		if err != nil {
			return outcome{}, err
		}
		var all bool
		obs, all = r.evaluateAll(ctx, chk, engine.KindCheckKubernetes, list.Items, now, cluster)
		complete = complete && all
	}
	var firstErr error
	errCount := 0
	for _, o := range obs {
		if o.Err != nil {
			errCount++
			if firstErr == nil {
				firstErr = o.Err
			}
		}
	}
	if err := incident.Apply(ctx, r.Client, now, chk, obs, complete); err != nil {
		return outcome{}, err
	}
	if errCount > 0 {
		metrics.CheckEvaluationErrors.WithLabelValues(chk.Name).Add(float64(errCount))
	}
	if errCount > 0 && r.Recorder != nil {
		r.Recorder.Eventf(chk, nil, corev1.EventTypeWarning, EventEvaluationFailed, "Evaluate",
			"faultWhen failed on %d of %d objects, first: %s", errCount, len(list.Items), cut(firstErr.Error(), 512))
	}
	return summarize(obs), nil
}

// evaluateAll evaluates a check that does not aggregate on each object. vars
// are the variables that are the same for all of them. all is false when the
// objects are Events about more objects than one run reads.
func (r *CheckReconciler) evaluateAll(ctx context.Context, chk *kur8iov1alpha1.KuratioCheck, kind engine.Kind,
	items []unstructured.Unstructured, now time.Time, vars map[string]any) (obs []incident.Observation, all bool) {
	src := chk.Spec.Source.Kubernetes
	obs, all = make([]incident.Observation, 0, len(items)), true
	var live map[string]involvedObject
	if src.GetInvolvedObject {
		live, all = r.involvedObjects(ctx, items)
		if !all {
			logf.FromContext(ctx).Info("Check's Events are about more objects than it reads in one run; the others wait",
				"check", chk.Name, "cap", kur8iov1alpha1.MaxInvolvedObjects)
		}
	}
	for i := range items {
		involved := map[string]any{}
		if src.GetInvolvedObject {
			inv, read := live[involvedKey(&items[i])]
			if !read {
				continue
			}
			if inv.err != nil {
				obs = append(obs, incident.Observation{Target: involvedTarget(&items[i]), Err: inv.err})
				continue
			}
			if uid, _, _ := unstructured.NestedString(items[i].Object, "involvedObject", "uid"); uid == "" ||
				uid == string(inv.obj.GetUID()) {
				involved = inv.obj.Object
			}
		}
		obs = append(obs, evaluate(ctx, r.Engine, chk, kind, &items[i], now, vars, involved))
	}
	if src.InvolvedObject {
		obs = mergeByTarget(obs)
	}
	return obs, all
}

// where returns the objects that agg.Where keeps, all of them without one.
func where(ctx context.Context, e *engine.Engine, agg *kur8iov1alpha1.AggregateTarget, items []unstructured.Unstructured,
	now time.Time, cluster map[string]any) ([]any, error) {
	objects := make([]any, 0, len(items))
	vars := maps.Clone(cluster)
	vars["now"], vars["involved"] = now, map[string]any{}
	for i := range items {
		if agg.Where != "" {
			vars["object"] = items[i].Object
			keep, err := e.EvalBool(ctx, engine.KindCheckKubernetes, string(agg.Where), vars)
			if err != nil {
				return nil, fmt.Errorf("aggregate.where on %s/%s: %w", items[i].GetNamespace(), items[i].GetName(), err)
			}
			if !keep {
				continue
			}
		}
		objects = append(objects, items[i].Object)
	}
	return objects, nil
}

// involvedObject is the live object an Event is about: empty when it is gone.
type involvedObject struct {
	obj *unstructured.Unstructured
	err error
}

// involvedKey names the object an Event is about.
func involvedKey(ev *unstructured.Unstructured) string {
	inv, _, _ := unstructured.NestedStringMap(ev.Object, "involvedObject")
	return inv["apiVersion"] + "/" + inv["kind"] + "/" + inv["namespace"] + "/" + inv["name"]
}

// involvedTarget is the incident target of an Event about an object.
func involvedTarget(ev *unstructured.Unstructured) kur8iov1alpha1.Target {
	inv, _, _ := unstructured.NestedStringMap(ev.Object, "involvedObject")
	return kur8iov1alpha1.Target{Kind: inv["kind"], Namespace: inv["namespace"], Name: inv["name"]}
}

// eventTime is when an Event was last seen: lastTimestamp, the series' last
// observation, or eventTime. Zero when it has none.
func eventTime(ev *unstructured.Unstructured) time.Time {
	for _, path := range [][]string{{"lastTimestamp"}, {"series", "lastObservedTime"}, {"eventTime"}} {
		if s, _, _ := unstructured.NestedString(ev.Object, path...); s != "" {
			if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}

// involvedObjects reads, uncached, the objects the Events are about, those
// of the most recent Events first, at most MaxInvolvedObjects of them. all
// is false when there were more.
func (r *CheckReconciler) involvedObjects(ctx context.Context,
	evs []unstructured.Unstructured) (live map[string]involvedObject, all bool) {
	order := make([]int, len(evs))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return eventTime(&evs[b]).Compare(eventTime(&evs[a])) })
	live = map[string]involvedObject{}
	for _, i := range order {
		key := involvedKey(&evs[i])
		if _, seen := live[key]; seen {
			continue
		}
		if len(live) == kur8iov1alpha1.MaxInvolvedObjects {
			return live, false
		}
		inv, _, _ := unstructured.NestedStringMap(evs[i].Object, "involvedObject")
		obj := &unstructured.Unstructured{}
		obj.SetAPIVersion(inv["apiVersion"])
		obj.SetKind(inv["kind"])
		err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: inv["namespace"], Name: inv["name"]}, obj)
		switch {
		case apierrors.IsNotFound(err):
			live[key] = involvedObject{obj: &unstructured.Unstructured{Object: map[string]any{}}}
		case err != nil:
			live[key] = involvedObject{err: fmt.Errorf("reading %s %s/%s: %w", inv["kind"], inv["namespace"], inv["name"], err)}
		default:
			live[key] = involvedObject{obj: obj}
		}
	}
	return live, true
}

// evaluate runs faultWhen, and the evidence rules if there is a fault, on one
// object. cluster holds the variables about the cluster; involved is the live object an
// Event is about, for getInvolvedObject.
func evaluate(ctx context.Context, e *engine.Engine, chk *kur8iov1alpha1.KuratioCheck, kind engine.Kind,
	obj *unstructured.Unstructured, now time.Time, cluster, involved map[string]any) incident.Observation {
	o := incident.Observation{
		Target: kur8iov1alpha1.Target{Kind: obj.GetKind(), Namespace: obj.GetNamespace(), Name: obj.GetName()},
	}
	if o.Target.Kind == "" {
		o.Target.Kind = chk.Spec.Source.Kubernetes.Kind
	}
	switch {
	case chk.Spec.Source.Kubernetes.InvolvedObject:
		// An Event: the object it is about, on the node that reported it.
		inv, _, _ := unstructured.NestedStringMap(obj.Object, "involvedObject")
		o.Target = kur8iov1alpha1.Target{Kind: inv["kind"], Namespace: inv["namespace"], Name: inv["name"]}
		o.NodeName, _, _ = unstructured.NestedString(obj.Object, "source", "host")
		if o.Target.Kind == kindNode {
			o.NodeName = o.Target.Name
		}
	case o.Target.Kind == kindNode:
		o.NodeName = obj.GetName()
	case o.Target.Kind == kindPod:
		o.NodeName, _, _ = unstructured.NestedString(obj.Object, "spec", "nodeName")
	}
	vars := maps.Clone(cluster)
	vars["object"], vars["now"], vars["involved"] = obj.Object, now, involved
	judge(ctx, e, chk, kind, vars, &o)
	return o
}

// mergeByTarget makes one observation per target, in first-seen order: the
// first fault if any object of the target has one, else the first error,
// else a pass. Events about one object share a target.
func mergeByTarget(obs []incident.Observation) []incident.Observation {
	out := make([]incident.Observation, 0, len(obs))
	at := map[kur8iov1alpha1.Target]int{}
	for _, o := range obs {
		i, seen := at[o.Target]
		switch {
		case o.Target.Name == "":
			continue
		case !seen:
			at[o.Target] = len(out)
			out = append(out, o)
		case o.Fault && !out[i].Fault, o.Err != nil && !out[i].Fault && out[i].Err == nil:
			out[i] = o
		}
	}
	return out
}

// judge runs faultWhen on vars and, if there is a fault, nodeName and the
// evidence rules, into o.
func judge(ctx context.Context, e *engine.Engine, chk *kur8iov1alpha1.KuratioCheck, kind engine.Kind,
	vars map[string]any, o *incident.Observation) {
	scope := e.Scope(ctx, kind, chk.Spec.Variables, vars)
	o.Fault, o.Err = scope.EvalBool(ctx, string(chk.Spec.FaultWhen))
	if o.Err != nil || !o.Fault {
		return
	}
	if k := chk.Spec.Source.Kubernetes; k != nil && k.NodeName != "" {
		name, err := scope.EvalEvidence(ctx, string(k.NodeName))
		if err != nil {
			o.Err = fmt.Errorf("nodeName: %w", err)
			return
		}
		o.NodeName = name
	}
	for _, ev := range chk.Spec.Evidence {
		val, err := scope.EvalEvidence(ctx, string(ev.Expression))
		if err != nil {
			val = engine.Truncate("<error: " + err.Error() + ">")
		}
		o.Evidence = append(o.Evidence, kur8iov1alpha1.EvidenceEntry{Name: ev.Name, Value: val})
	}
}

// outcome is what one run of a check found.
type outcome struct {
	result kur8iov1alpha1.CheckResult
	// noAnswer is why the run cannot say whether there is a fault, for some
	// target or for all; nil when it can. A target that a plugin leaves for
	// later on purpose does not count.
	noAnswer error
}

// summarize is Fault if any target is faulty, else Error if any failed to
// evaluate, else Pass.
func summarize(obs []incident.Observation) outcome {
	out := outcome{result: kur8iov1alpha1.CheckPass}
	var first *incident.Observation
	unanswered := 0
	for i := range obs {
		o := &obs[i]
		switch {
		case o.Err == nil && o.Fault:
			out.result = kur8iov1alpha1.CheckFault
		case o.Err != nil && out.result == kur8iov1alpha1.CheckPass:
			out.result = kur8iov1alpha1.CheckError
		}
		if o.Err != nil && !errors.Is(o.Err, incident.ErrLater) {
			unanswered++
			if first == nil {
				first = o
			}
		}
	}
	if first == nil {
		return out
	}
	t := first.Target
	name := t.Name
	if t.Namespace != "" {
		name = t.Namespace + "/" + name
	}
	out.noAnswer = fmt.Errorf("%s %s: %w", t.Kind, name, first.Err)
	if unanswered > 1 {
		out.noAnswer = fmt.Errorf("%d of %d targets, first %w", unanswered, len(obs), out.noAnswer)
	}
	return out
}

// SetupWithManager sets up the controller with the Manager. Only spec changes
// trigger a reconcile; the run schedule comes from RequeueAfter.
func (r *CheckReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kur8iov1alpha1.KuratioCheck{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&kur8iov1alpha1.KuratioPolicy{}, handler.EnqueueRequestsFromMapFunc(onPolicy(mgr.GetClient(),
			func() *kur8iov1alpha1.KuratioCheckList { return &kur8iov1alpha1.KuratioCheckList{} },
			func(l *kur8iov1alpha1.KuratioCheckList) []string {
				var out []string
				for _, c := range l.Items {
					if len(checkPluginCalls(&c.Spec)) > 0 {
						out = append(out, c.Name)
					}
				}
				return out
			}))).
		Named("check").
		Complete(r)
}
