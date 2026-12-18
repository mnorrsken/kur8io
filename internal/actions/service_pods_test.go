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
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

func apiService(name, svcNamespace, svcName string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}}}
	u.SetAPIVersion("apiregistration.k8s.io/v1")
	u.SetKind(KindAPIService)
	u.SetName(name)
	if svcName != "" {
		u.Object["spec"] = map[string]any{"service": map[string]any{"namespace": svcNamespace, "name": svcName}}
	}
	return u
}

func TestRestartServicePods(t *testing.T) {
	ctx := context.Background()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	gvk := schema.GroupVersionKind{Group: "apiregistration.k8s.io", Version: "v1", Kind: KindAPIService}
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(gvk, meta.RESTScopeRoot)
	for _, gv := range s.PrioritizedVersionsAllGroups() {
		for kind := range s.KnownTypes(gv) {
			mapper.Add(gv.WithKind(kind), meta.RESTScopeNamespace)
		}
	}
	svc := &corev1.Service{Name: "webhook", Namespace: ns, Spec: corev1.ServiceSpec{Selector: pod("x", node1, nil).Labels}}
	bare := &corev1.Service{Name: "bare", Namespace: ns}
	c := fake.NewClientBuilder().WithScheme(s).WithRESTMapper(mapper).WithObjects(svc, bare,
		pod("a", node1, controller("ReplicaSet")), pod("b", node2, controller("ReplicaSet")),
		apiService("v1.metrics.example.com", ns, "webhook"), apiService("v1.local", "", "")).Build()
	e := &Executor{Client: c, Reader: c}
	req := Request{Action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartServicePods},
		Target: kur8iov1alpha1.Target{Kind: KindService, Namespace: ns, Name: "webhook"}, Now: t0, Started: t0}

	res, err := e.Run(ctx, req)
	if err != nil || res.Done || !strings.Contains(res.Message, "1 left to restart") {
		t.Fatalf("res = %+v, err = %v", res, err)
	}

	// An APIService's Service is found through spec.service.
	pods, err := e.ServicePods(ctx, kur8iov1alpha1.Target{Kind: KindAPIService, Name: "v1.metrics.example.com"})
	if err != nil || len(pods) != 1 {
		t.Fatalf("pods = %v, err = %v", pods, err)
	}

	for _, tc := range []struct {
		target kur8iov1alpha1.Target
		want   string
	}{
		{kur8iov1alpha1.Target{Kind: KindAPIService, Name: "v1.local"}, "served by the API server itself"},
		{kur8iov1alpha1.Target{Kind: KindService, Namespace: ns, Name: "bare"}, "has no selector"},
		{kur8iov1alpha1.Target{Kind: KindCSR, Name: node1}, "needs a Service or an APIService"},
	} {
		req.Target = tc.target
		if _, err := e.Run(ctx, req); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err = %v; want %q", tc.target, err, tc.want)
		}
	}
	var left corev1.PodList
	if err := c.List(ctx, &left, client.InNamespace(ns)); err != nil || len(left.Items) != 1 {
		t.Fatalf("pods left = %d, err = %v", len(left.Items), err)
	}
}
