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

// Package workloads puts Kuratio Workloads together: Kuratio for the teams'
// own workloads, with everything in the namespaces where it happens. It runs
// the reconcilers of Kuratio for the cluster, and leaves out what is about
// nodes: the agent, the plugins and incident groups.
package workloads

import (
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	workloadsv1alpha1 "github.com/mnorrsken/kur8io/api/workloads/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/actions"
	"github.com/mnorrsken/kur8io/internal/bundle"
	"github.com/mnorrsken/kur8io/internal/controller"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/notify"
)

// Scheme has Kubernetes' own types and those of Kuratio Workloads.
func Scheme() (*runtime.Scheme, error) {
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		return nil, err
	}
	return s, workloadsv1alpha1.AddToScheme(s)
}

// Cache keeps the rules of one namespace only: a Check or Runbook that a team
// makes is never read.
func Cache(namespace string) cache.Options {
	own := cache.ByObject{Namespaces: map[string]cache.Config{namespace: {}}}
	return cache.Options{ByObject: map[client.Object]cache.ByObject{
		&kur8iov1alpha1.KuratioCheck{}:   own,
		&kur8iov1alpha1.KuratioRunbook{}: own,
	}}
}

// Options are what Setup needs besides the manager.
type Options struct {
	// Namespace is Kuratio Workloads' own, with the shared rules and the
	// platform's Policy.
	Namespace string
	Clock     clock.PassiveClock
	Recorder  events.EventRecorder
}

// Setup adds the controllers to mgr.
func Setup(mgr ctrl.Manager, o Options) error {
	parts, err := reconcilers(mgr.GetClient(), mgr.GetAPIReader(), mgr.GetScheme(), mgr.GetRESTMapper(), o)
	if err != nil {
		return err
	}
	for _, p := range parts {
		if err := p.SetupWithManager(mgr); err != nil {
			return fmt.Errorf("creating controller %s: %w", p.name, err)
		}
	}
	return nil
}

// part is one controller.
type part struct {
	name string
	kind client.ObjectList
	controllerPart
}

type controllerPart interface {
	reconcile.Reconciler
	SetupWithManager(mgr ctrl.Manager) error
}

// reconcilers makes the controllers, each with the kind it reconciles.
func reconcilers(c client.Client, reader client.Reader, scheme *runtime.Scheme, mapper meta.RESTMapper, o Options) ([]part, error) {
	if o.Namespace == "" {
		return nil, errors.New("the own namespace is not set")
	}
	eng, err := engine.New()
	if err != nil {
		return nil, fmt.Errorf("building the CEL engine: %w", err)
	}
	ten := controller.Tenancy{Shared: o.Namespace}
	return []part{
		{"check", &kur8iov1alpha1.KuratioCheckList{}, &controller.WorkloadCheckReconciler{Client: c, Scheme: scheme, APIReader: reader,
			RESTMapper: mapper, Engine: eng, Clock: o.Clock, Recorder: o.Recorder, Namespace: o.Namespace, Tenancy: ten}},
		{"runbook", &kur8iov1alpha1.KuratioRunbookList{}, &controller.RunbookReconciler{Client: c, Scheme: scheme, Engine: eng,
			Recorder: o.Recorder, Tenancy: ten}},
		{"policy", &kur8iov1alpha1.KuratioPolicyList{}, &controller.WorkloadPolicyReconciler{Client: c, Scheme: scheme, Clock: o.Clock,
			Recorder: o.Recorder, NoAgent: true, Tenancy: ten}},
		{"incident", &kur8iov1alpha1.KuratioIncidentList{}, &controller.IncidentReconciler{Client: c, APIReader: reader, Scheme: scheme,
			Engine: eng, Clock: o.Clock, Recorder: o.Recorder, NoAgent: true, Tenancy: ten}},
		{"remediation", &kur8iov1alpha1.KuratioRemediationList{}, &controller.RemediationReconciler{Client: c, Scheme: scheme,
			APIReader: reader, Engine: eng, Actions: &actions.Executor{Client: c, Reader: reader}, Clock: o.Clock,
			Recorder: o.Recorder, NoAgent: true, Tenancy: ten}},
		{"notification", &kur8iov1alpha1.KuratioIncidentList{}, &controller.NotificationReconciler{Client: c, APIReader: reader,
			Clock: o.Clock, Recorder: o.Recorder, Namespace: o.Namespace, Sender: &notify.Sender{Client: notify.NewHTTPClient(reader)},
			Collector: &bundle.Collector{Reader: reader, Rules: o.Namespace}, Tenancy: ten}},
	}, nil
}
