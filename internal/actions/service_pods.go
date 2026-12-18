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

package actions

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// Target kinds RestartServicePods understands.
const (
	KindService    = "Service"
	KindAPIService = "APIService"
)

// ServicePods returns the pods behind the Service that target names: the
// target itself when it is a Service, or an APIService's spec.service.
func (e *Executor) ServicePods(ctx context.Context, target kur8iov1alpha1.Target) ([]corev1.Pod, error) {
	ns, name := target.Namespace, target.Name
	switch target.Kind {
	case KindService:
	case KindAPIService:
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("apiregistration.k8s.io/v1")
		u.SetKind(KindAPIService)
		if err := e.Reader.Get(ctx, client.ObjectKey{Name: target.Name}, u); err != nil {
			return nil, fmt.Errorf("reading APIService %s: %w", target.Name, err)
		}
		ns, _, _ = unstructured.NestedString(u.Object, "spec", "service", "namespace")
		name, _, _ = unstructured.NestedString(u.Object, "spec", "service", "name")
		if name == "" {
			return nil, fmt.Errorf("APIService %s is served by the API server itself, not by a Service", target.Name)
		}
	default:
		return nil, fmt.Errorf("the incident's target is a %s; RestartServicePods needs a Service or an APIService", target.Kind)
	}
	var svc corev1.Service
	if err := e.Reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &svc); err != nil {
		return nil, fmt.Errorf("reading Service %s/%s: %w", ns, name, err)
	}
	if len(svc.Spec.Selector) == 0 {
		return nil, errors.New("Service " + ns + "/" + name + " has no selector; its endpoints are not pods it picks")
	}
	var pods corev1.PodList
	if err := e.Reader.List(ctx, &pods, client.InNamespace(ns),
		client.MatchingLabelsSelector{Selector: labels.SelectorFromSet(svc.Spec.Selector)}); err != nil {
		return nil, fmt.Errorf("listing the pods of Service %s/%s: %w", ns, name, err)
	}
	return pods.Items, nil
}

// restartServicePods deletes the pods behind the target's Service one at a
// time, as RestartPod does.
func (e *Executor) restartServicePods(ctx context.Context, req Request) (Result, error) {
	pods, err := e.ServicePods(ctx, req.Target)
	if err != nil {
		return Result{}, err
	}
	return e.restartPods(ctx, req, pods)
}
