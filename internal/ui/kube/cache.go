// Package kube watches Kuratio's API objects in informer caches and reads
// the Events about them on demand.
package kube

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"

	workloadsv1alpha1 "github.com/mnorrsken/kur8io/api/workloads/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/ui/edit"
	"github.com/mnorrsken/kur8io/internal/ui/model"
)

// Group and Version of Kuratio's API.
const (
	Group   = "kur8io.nlforge.se"
	Version = "v1alpha1"
)

// WorkloadsGroup is the API group of Kuratio Workloads, of the same version.
var WorkloadsGroup = workloadsv1alpha1.GroupVersion.Group

// prefix is what the API's resource names of a group have before the model's:
// kuratiochecks and kuratioappchecks are checks there.
func prefix(group string) string {
	if group == WorkloadsGroup {
		return "kuratioapp"
	}
	return "kuratio"
}

// RestConfig returns the in-cluster config, or the kubeconfig at path (or
// the default loading rules when path is empty) outside a cluster.
func RestConfig(path string) (*rest.Config, error) {
	if path == "" {
		if cfg, err := rest.InClusterConfig(); err == nil {
			return cfg, nil
		}
	}
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if path != "" {
		rules.ExplicitPath = path
	}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, nil).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("loading kubeconfig: %w", err)
	}
	return cfg, nil
}

// Cache holds one informer per Kuratio resource the API server serves.
type Cache struct {
	dyn      dynamic.Interface
	core     kubernetes.Interface
	onChange func()
	group    string
	// resources to watch.
	resources []string
	// rules is the only namespace to read Checks and Runbooks from; empty for
	// all.
	rules string

	mu        sync.RWMutex
	informers map[string]cache.SharedIndexInformer
	synced    bool
}

// New creates a cache. onChange is called after every add, update or
// delete of a watched object; it must be cheap.
func New(cfg *rest.Config, onChange func()) (*Cache, error) {
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating dynamic client: %w", err)
	}
	core, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating clientset: %w", err)
	}
	return &Cache{dyn: dyn, core: core, onChange: onChange, group: Group, resources: model.Resources,
		informers: map[string]cache.SharedIndexInformer{}}, nil
}

// NewWorkloads creates a cache for Kuratio Workloads: its objects in all
// namespaces, but Checks and Runbooks only in its own.
func NewWorkloads(cfg *rest.Config, own string, onChange func()) (*Cache, error) {
	c, err := New(cfg, onChange)
	if err != nil {
		return nil, err
	}
	c.group, c.resources, c.rules = WorkloadsGroup, model.WorkloadResources, own
	return c, nil
}

// Start discovers Kuratio's resources, starts their informers and waits for
// the first sync. Kuratio not being installed is not an error: the UI shows
// that, and discovery runs again every minute until all resources are there.
func (c *Cache) Start(ctx context.Context) error {
	if err := c.discover(ctx); err != nil {
		slog.Warn("kuratio resources not available yet", "err", err)
	}
	c.mu.RLock()
	fns := make([]cache.InformerSynced, 0, len(c.informers))
	for res, inf := range c.informers {
		// Older roles do not allow reading these. The UI works without them.
		if !slices.Contains(model.Optional, res) {
			fns = append(fns, inf.HasSynced)
		}
	}
	c.mu.RUnlock()
	if !cache.WaitForCacheSync(ctx.Done(), fns...) {
		return ctx.Err()
	}
	c.mu.Lock()
	c.synced = true
	c.mu.Unlock()
	c.onChange()
	go c.rediscover(ctx)
	return nil
}

func (c *Cache) discover(ctx context.Context) error {
	list, err := c.core.Discovery().ServerResourcesForGroupVersion(c.group + "/" + Version)
	if err != nil {
		return fmt.Errorf("discovering %s/%s: %w", c.group, Version, err)
	}
	for _, r := range list.APIResources {
		name, ours := strings.CutPrefix(r.Name, prefix(c.group))
		if !ours || !slices.Contains(c.resources, name) {
			continue
		}
		c.mu.RLock()
		_, ok := c.informers[name]
		c.mu.RUnlock()
		if ok {
			continue
		}
		gvr := schema.GroupVersionResource{Group: c.group, Version: Version, Resource: r.Name}
		namespace := metav1.NamespaceAll
		if name == model.Checks || name == model.Runbooks {
			namespace = c.rules
		}
		inf := dynamicinformer.NewFilteredDynamicInformer(c.dyn, gvr, namespace, 30*time.Minute,
			cache.Indexers{}, nil).Informer()
		if err := inf.SetTransform(trim); err != nil {
			return fmt.Errorf("setting transform: %w", err)
		}
		if _, err := inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    func(any) { c.onChange() },
			UpdateFunc: func(any, any) { c.onChange() },
			DeleteFunc: func(any) { c.onChange() },
		}); err != nil {
			return fmt.Errorf("adding handler: %w", err)
		}
		c.mu.Lock()
		c.informers[name] = inf
		c.mu.Unlock()
		go inf.Run(ctx.Done())
	}
	return nil
}

func (c *Cache) rediscover(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.mu.RLock()
			n := len(c.informers)
			c.mu.RUnlock()
			if n == len(c.resources) {
				return
			}
			if err := c.discover(ctx); err != nil {
				slog.Debug("rediscovering kuratio resources", "err", err)
			}
		}
	}
}

// trim drops what the UI never shows from cached objects: managed fields
// and the last-applied annotation.
func trim(obj any) (any, error) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return obj, nil
	}
	TrimObject(u.Object)
	return u, nil
}

// TrimObject removes managed fields and the last-applied annotation from a
// raw object in place.
func TrimObject(o map[string]any) {
	md, ok := o["metadata"].(map[string]any)
	if !ok {
		return
	}
	delete(md, "managedFields")
	if ann, ok := md["annotations"].(map[string]any); ok {
		delete(ann, edit.LastApplied)
		if len(ann) == 0 {
			delete(md, "annotations")
		}
	}
}

// List returns the cached objects of a resource. Callers must not change
// them.
func (c *Cache) List(resource string) []map[string]any {
	c.mu.RLock()
	inf, ok := c.informers[resource]
	c.mu.RUnlock()
	if !ok {
		return nil
	}
	items := inf.GetStore().List()
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		if u, ok := it.(*unstructured.Unstructured); ok {
			out = append(out, u.Object)
		}
	}
	return out
}

// Synced reports whether the first sync is done.
func (c *Cache) Synced() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.synced
}

// Installed reports whether the API server serves Kuratio's resources.
func (c *Cache) Installed() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.informers) > 0
}

// Events lists the Events about the object with this UID, newest first.
func (c *Cache) Events(ctx context.Context, uid string) ([]model.Event, error) {
	return listEvents(ctx, c.core, metav1.NamespaceAll, uid)
}

func listEvents(ctx context.Context, core kubernetes.Interface, namespace, uid string) ([]model.Event, error) {
	list, err := core.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("involvedObject.uid", uid).String(),
	})
	if err != nil {
		return nil, fmt.Errorf("listing events: %w", err)
	}
	out := make([]model.Event, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, ToEvent(&list.Items[i]))
	}
	slices.SortStableFunc(out, func(a, b model.Event) int { return b.Time.Compare(a.Time) })
	return out, nil
}

// ToEvent converts a core Event, written by either Events API.
func ToEvent(e *corev1.Event) model.Event {
	t := e.LastTimestamp.Time
	if e.Series != nil && !e.Series.LastObservedTime.IsZero() {
		t = e.Series.LastObservedTime.Time
	}
	if t.IsZero() {
		t = e.EventTime.Time
	}
	if t.IsZero() {
		t = e.CreationTimestamp.Time
	}
	count := e.Count
	if e.Series != nil && e.Series.Count > count {
		count = e.Series.Count
	}
	if count == 0 {
		count = 1
	}
	src := e.ReportingController
	if src == "" {
		src = e.Source.Component
	}
	return model.Event{Time: t, Type: e.Type, Reason: e.Reason, Action: e.Action, Message: e.Message, Count: count, Source: src}
}
