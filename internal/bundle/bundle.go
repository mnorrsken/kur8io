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
*/ // Package bundle collects the evidence bundle of an Undiagnosed incident:
// the target's metadata and status, the newest Events about it and the
// runbooks that name its check. Everything is redacted and bounded, so the
// bundle can be stored in the Incident and sent in a notification.
package bundle

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
)

// Limits, matching the CRD.
const (
	MaxTargetBytes  = 8192
	MaxEvents       = 20
	MaxMessageBytes = 512
	MaxRunbooks     = 16
	MaxErrors       = 8
	// eventsToRead bounds the Events listed before the newest are picked.
	eventsToRead = 500
)

// wellKnown are the target kinds whose group the bundle knows when the check
// does not name them: those of Node, Endpoints, Admission, NetworkPolicy and
// Webhooks checks, of Events and of the plugins' Pods and Deployments. The
// controller needs get on each.
var wellKnown = map[string]schema.GroupVersion{
	"Node":                           corev1.SchemeGroupVersion,
	"Pod":                            corev1.SchemeGroupVersion,
	"Service":                        corev1.SchemeGroupVersion,
	"PersistentVolumeClaim":          corev1.SchemeGroupVersion,
	"Deployment":                     appsv1.SchemeGroupVersion,
	"ValidatingWebhookConfiguration": admissionregistrationv1.SchemeGroupVersion,
	"MutatingWebhookConfiguration":   admissionregistrationv1.SchemeGroupVersion,
	"CustomResourceDefinition":       {Group: "apiextensions.k8s.io", Version: "v1"},
	"NetworkPolicy":                  networkingv1.SchemeGroupVersion,
	"AdminNetworkPolicy":             {Group: "policy.networking.k8s.io", Version: "v1alpha1"},
	"BaselineAdminNetworkPolicy":     {Group: "policy.networking.k8s.io", Version: "v1alpha1"},
}

// pluginKinds are the target kinds of the built-in plugins that are custom
// resources, by plugin: a kind such as Cluster has another group elsewhere.
var pluginKinds = map[kur8iov1alpha1.PluginName]map[string]schema.GroupVersion{
	"ceph": {"CephCluster": {Group: "ceph.rook.io", Version: "v1"}},
	"cnpg": {"Cluster": {Group: "postgresql.cnpg.io", Version: "v1"}},
}

// notObjects are the target kinds that name no API object, so there is
// nothing to read: an address without a pod, a webhook that is not found, a
// plugin and a pool in Ceph.
var notObjects = map[string]bool{"Endpoint": true, "Webhook": true, "Plugin": true, "CephPool": true}

// Collector reads what a bundle needs. Reader should be uncached (the API
// reader): Events and arbitrary target kinds are not in the cache.
type Collector struct {
	Reader client.Reader
	// Rules is the namespace of the Checks and Runbooks, empty where they are
	// cluster-scoped.
	Rules string
}

// Collect builds the bundle for inc. It never fails: what cannot be read is
// listed in Errors.
func (c *Collector) Collect(ctx context.Context, inc *kur8iov1alpha1.KuratioIncident, now time.Time) *kur8iov1alpha1.EvidenceBundle {
	b := &kur8iov1alpha1.EvidenceBundle{CollectedTime: metav1.NewTime(now)}
	fail := func(format string, args ...any) {
		if len(b.Errors) < MaxErrors {
			b.Errors = append(b.Errors, cut(fmt.Sprintf(format, args...), MaxMessageBytes))
		}
	}

	gvk, err := c.targetKind(ctx, inc)
	if err != nil {
		fail("target: %v", err)
	} else if !gvk.Empty() {
		if b.Target, err = c.target(ctx, gvk, inc.Spec.Target); err != nil {
			fail("target: %v", err)
		}
	}

	if evs, err := c.events(ctx, inc.Spec.Target); err != nil {
		fail("events: %v", err)
	} else {
		b.Events = evs
	}

	var rbs kur8iov1alpha1.KuratioRunbookList
	if err := c.Reader.List(ctx, &rbs, client.InNamespace(c.Rules)); err != nil {
		fail("runbooks: %v", err)
	}
	for _, rb := range rbs.Items {
		if rb.Spec.Domain == inc.Spec.Domain && slices.Contains(rb.Spec.Diagnosis.Checks, inc.Spec.CheckRef) {
			b.Runbooks = append(b.Runbooks, rb.Name)
		}
	}
	slices.Sort(b.Runbooks)
	if len(b.Runbooks) > MaxRunbooks {
		b.Runbooks = b.Runbooks[:MaxRunbooks]
	}
	return b
}

// targetKind finds the group and version of the target's kind: from the check
// if its source names the kind, or else from the kinds known here. It is empty
// for a target that is not an API object.
func (c *Collector) targetKind(ctx context.Context, inc *kur8iov1alpha1.KuratioIncident) (schema.GroupVersionKind, error) {
	kind := inc.Spec.Target.Kind
	var chk kur8iov1alpha1.KuratioCheck
	readErr := c.Reader.Get(ctx, client.ObjectKey{Namespace: c.Rules, Name: inc.Spec.CheckRef}, &chk)
	if src := chk.Spec.Source.Kubernetes; readErr == nil && src != nil {
		apiVersion := ""
		switch {
		case src.Aggregate != nil && src.Aggregate.Kind == kind:
			apiVersion = src.Aggregate.APIVersion
		case src.Kind == kind:
			apiVersion = src.APIVersion
		}
		if apiVersion != "" {
			gv, err := schema.ParseGroupVersion(apiVersion)
			if err != nil {
				return schema.GroupVersionKind{}, err
			}
			return gv.WithKind(kind), nil
		}
	}
	if src := chk.Spec.Source.Plugin; readErr == nil && src != nil {
		if gv, ok := pluginKinds[src.Plugin][kind]; ok {
			return gv.WithKind(kind), nil
		}
	}
	if gv, ok := wellKnown[kind]; ok {
		return gv.WithKind(kind), nil
	}
	if notObjects[kind] {
		return schema.GroupVersionKind{}, nil
	}
	if readErr != nil {
		return schema.GroupVersionKind{}, fmt.Errorf("reading check %s: %w", inc.Spec.CheckRef, readErr)
	}
	return schema.GroupVersionKind{}, fmt.Errorf("check %s does not say which API group %s is in", chk.Name, kind)
}

// target returns the object's metadata and status as redacted JSON. Spec,
// data and annotations are left out: they hold configuration, and sometimes
// secrets, not the state of the fault.
func (c *Collector) target(ctx context.Context, gvk schema.GroupVersionKind, t kur8iov1alpha1.Target) (string, error) {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvk)
	if err := c.Reader.Get(ctx, client.ObjectKey{Namespace: t.Namespace, Name: t.Name}, u); err != nil {
		return "", err
	}
	meta := map[string]any{"name": u.GetName(), "uid": string(u.GetUID())}
	if ns := u.GetNamespace(); ns != "" {
		meta["namespace"] = ns
	}
	if l := u.GetLabels(); len(l) > 0 {
		meta["labels"] = l
	}
	if o := u.GetOwnerReferences(); len(o) > 0 {
		owners := make([]string, 0, len(o))
		for _, r := range o {
			owners = append(owners, r.Kind+"/"+r.Name)
		}
		meta["owners"] = owners
	}
	meta["creationTimestamp"] = u.GetCreationTimestamp()
	if d := u.GetDeletionTimestamp(); d != nil {
		meta["deletionTimestamp"] = d
	}
	out := map[string]any{"apiVersion": u.GetAPIVersion(), "kind": u.GetKind(), "metadata": meta}
	if st, ok := u.Object["status"]; ok {
		if m, ok := st.(map[string]any); ok {
			// Node images are long and say nothing about a fault.
			delete(m, "images")
			if gvk.Group == "argoproj.io" {
				dropSources(m)
			}
		}
		out["status"] = st
	}
	data, err := json.Marshal(out)
	if err != nil {
		return "", err
	}
	return cut(engine.Redact(string(data)), MaxTargetBytes), nil
}

// dropSources removes what an Argo CD Application's status repeats from its
// spec: the sources of each sync and comparison. Their Helm values and
// parameters can hold passwords in a form that Redact does not know. The
// lists of old syncs and of all resources are left out too: they are long.
func dropSources(v any) {
	switch x := v.(type) {
	case map[string]any:
		for _, k := range []string{"source", "sources", "comparedTo", "operation", "sourceHydrator", "history", "resources"} {
			delete(x, k)
		}
		for _, e := range x {
			dropSources(e)
		}
	case []any:
		for _, e := range x {
			dropSources(e)
		}
	}
}

// events returns the newest Events about the target. Events about
// cluster-scoped objects can be in any namespace (Node events are in
// default), so those are searched cluster-wide.
func (c *Collector) events(ctx context.Context, t kur8iov1alpha1.Target) ([]kur8iov1alpha1.BundleEvent, error) {
	var list corev1.EventList
	sel := fields.Set{"involvedObject.kind": t.Kind, "involvedObject.name": t.Name}
	opts := []client.ListOption{client.MatchingFieldsSelector{Selector: sel.AsSelector()}, client.Limit(eventsToRead)}
	if t.Namespace != "" {
		opts = append(opts, client.InNamespace(t.Namespace))
	}
	if err := c.Reader.List(ctx, &list, opts...); err != nil {
		return nil, err
	}
	evs := make([]kur8iov1alpha1.BundleEvent, 0, len(list.Items))
	for i := range list.Items {
		e := &list.Items[i]
		src := e.ReportingController
		if src == "" {
			src = e.Source.Component
		}
		evs = append(evs, kur8iov1alpha1.BundleEvent{
			Time:    metav1.NewTime(eventTime(e)),
			Type:    cut(e.Type, 32),
			Reason:  cut(e.Reason, 128),
			Message: cut(engine.Redact(e.Message), MaxMessageBytes),
			Count:   e.Count,
			Source:  cut(src, 253),
		})
	}
	slices.SortStableFunc(evs, func(a, b kur8iov1alpha1.BundleEvent) int { return cmp.Compare(b.Time.UnixNano(), a.Time.UnixNano()) })
	if len(evs) > MaxEvents {
		evs = evs[:MaxEvents]
	}
	return evs, nil
}

// eventTime is when an event was last seen, whichever field its reporter set.
func eventTime(e *corev1.Event) time.Time {
	switch {
	case e.Series != nil && !e.Series.LastObservedTime.IsZero():
		return e.Series.LastObservedTime.Time
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	case !e.EventTime.IsZero():
		return e.EventTime.Time
	case !e.FirstTimestamp.IsZero():
		return e.FirstTimestamp.Time
	}
	return e.CreationTimestamp.Time
}

// cut shortens s to at most n bytes on a rune boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const marker = "…"
	i := n - len(marker)
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i] + marker
}
