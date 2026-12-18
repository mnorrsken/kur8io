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
*/package bundle

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const coredns = "coredns"

func TestCollectKubernetesTarget(t *testing.T) {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = kur8iov1alpha1.AddToScheme(s)
	chk := &kur8iov1alpha1.Check{
		Name: "coredns-available",
		Spec: kur8iov1alpha1.CheckSpec{Domain: "dns", Source: kur8iov1alpha1.CheckSource{
			Type:       kur8iov1alpha1.SourceKubernetes,
			Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "apps/v1", Kind: "Deployment"}}},
	}
	dep := &appsv1.Deployment{
		Name: coredns, Namespace: "kube-system",
		Annotations: map[string]string{"note": "password=hunter2"},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: coredns, Env: []corev1.EnvVar{{Name: "API_TOKEN", Value: "spec-secret"}}}}}}},
		Status: appsv1.DeploymentStatus{UnavailableReplicas: 2, Conditions: []appsv1.DeploymentCondition{{
			Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse,
			Message: "pull with Authorization: Bearer abcdefghijklmnop failed"}}},
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(chk, dep).
		WithIndex(&corev1.Event{}, "involvedObject.kind", func(o client.Object) []string { return []string{o.(*corev1.Event).InvolvedObject.Kind} }).
		WithIndex(&corev1.Event{}, "involvedObject.name", func(o client.Object) []string { return []string{o.(*corev1.Event).InvolvedObject.Name} }).
		Build()

	inc := &kur8iov1alpha1.Incident{Spec: kur8iov1alpha1.IncidentSpec{Domain: "dns", CheckRef: chk.Name,
		Target: kur8iov1alpha1.Target{Kind: "Deployment", Namespace: "kube-system", Name: coredns}}}
	b := (&Collector{Reader: c}).Collect(context.Background(), inc, time.Now())
	for _, want := range []string{`"apiVersion":"apps/v1"`, `"unavailableReplicas":2`, `"namespace":"kube-system"`} {
		if !strings.Contains(b.Target, want) {
			t.Errorf("target lacks %s: %s", want, b.Target)
		}
	}
	for _, leak := range []string{"spec-secret", "hunter2", "abcdefghijklmnop", "API_TOKEN"} {
		if strings.Contains(b.Target, leak) {
			t.Errorf("target leaks %q: %s", leak, b.Target)
		}
	}

	// A check that does not name the kind cannot place the target.
	inc.Spec.Target.Kind = "StatefulSet"
	b = (&Collector{Reader: c}).Collect(context.Background(), inc, time.Now())
	if b.Target != "" || len(b.Errors) == 0 || !strings.Contains(b.Errors[0], "does not say which API group") {
		t.Fatalf("bundle = %+v", b)
	}
}

func TestCollectAggregateTarget(t *testing.T) {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = coordinationv1.AddToScheme(s)
	_ = kur8iov1alpha1.AddToScheme(s)
	target := kur8iov1alpha1.Target{Kind: "Lease", Namespace: metav1.NamespaceSystem, Name: "kube-scheduler"}
	chk := &kur8iov1alpha1.Check{
		Name: "pods-not-scheduled",
		Spec: kur8iov1alpha1.CheckSpec{Domain: "control-plane", Source: kur8iov1alpha1.CheckSource{
			Type: kur8iov1alpha1.SourceKubernetes,
			Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: "Pod",
				Aggregate: &kur8iov1alpha1.AggregateTarget{APIVersion: "coordination.k8s.io/v1", Target: target}}}},
	}
	holder := "cp1_x"
	lease := &coordinationv1.Lease{Name: target.Name, Namespace: target.Namespace,
		Spec: coordinationv1.LeaseSpec{HolderIdentity: &holder}}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(chk, lease).
		WithIndex(&corev1.Event{}, "involvedObject.kind", func(o client.Object) []string { return []string{o.(*corev1.Event).InvolvedObject.Kind} }).
		WithIndex(&corev1.Event{}, "involvedObject.name", func(o client.Object) []string { return []string{o.(*corev1.Event).InvolvedObject.Name} }).
		Build()
	inc := &kur8iov1alpha1.Incident{Spec: kur8iov1alpha1.IncidentSpec{Domain: "control-plane", CheckRef: chk.Name, Target: target}}
	b := (&Collector{Reader: c}).Collect(context.Background(), inc, time.Now())
	if len(b.Errors) > 0 || !strings.Contains(b.Target, `"apiVersion":"coordination.k8s.io/v1"`) {
		t.Fatalf("bundle = %+v", b)
	}
}

func TestCut(t *testing.T) {
	long := strings.Repeat("å", 600)
	got := cut(long, MaxMessageBytes)
	if len(got) > MaxMessageBytes || !strings.HasSuffix(got, "…") {
		t.Fatalf("len %d", len(got))
	}
	if cut("short", 10) != "short" {
		t.Fatal("cut a short string")
	}
}
