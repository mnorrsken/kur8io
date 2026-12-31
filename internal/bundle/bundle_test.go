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
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	coredns        = "coredns"
	kindDeployment = "Deployment"
)

func TestCollectKubernetesTarget(t *testing.T) {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = kur8iov1alpha1.AddToScheme(s)
	chk := &kur8iov1alpha1.KuratioCheck{
		Name: "coredns-available",
		Spec: kur8iov1alpha1.CheckSpec{Domain: "dns", Source: kur8iov1alpha1.CheckSource{
			Type:       kur8iov1alpha1.SourceKubernetes,
			Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "apps/v1", Kind: kindDeployment}}},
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

	inc := &kur8iov1alpha1.KuratioIncident{Spec: kur8iov1alpha1.IncidentSpec{Domain: "dns", CheckRef: chk.Name,
		Target: kur8iov1alpha1.Target{Kind: kindDeployment, Namespace: "kube-system", Name: coredns}}}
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

// An Argo CD Application repeats its sources in its status, with Helm values
// that can hold a password in any form.
func TestCollectApplication(t *testing.T) {
	s := runtime.NewScheme()
	_ = kur8iov1alpha1.AddToScheme(s)
	_ = corev1.AddToScheme(s)
	app := &unstructured.Unstructured{}
	if err := yaml.Unmarshal([]byte(`
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: web, namespace: argocd}
spec: {source: {helm: {values: "admin: hunter2"}}}
operation: {sync: {source: {helm: {values: "admin: hunter2"}}}}
status:
  conditions: [{type: SyncError, message: denied by a webhook}]
  history: [{id: 1, source: {helm: {values: "admin: hunter2"}}}]
  sync: {status: OutOfSync, comparedTo: {sources: [{helm: {values: "admin: hunter2"}}]}}
  sourceHydrator: {currentOperation: {sourceHydrator: {drySource: {helm: {values: "admin: hunter2"}}}}}
  operationState:
    phase: Failed
    operation: {sync: {source: {helm: {parameters: [{name: admin, value: hunter2}]}}}}
    syncResult: {revision: abc, source: {helm: {values: "admin: hunter2"}}, sources: [{helm: {values: "admin: hunter2"}}]}
`), &app.Object); err != nil {
		t.Fatal(err)
	}
	chk := &kur8iov1alpha1.KuratioCheck{Name: "app", Spec: kur8iov1alpha1.CheckSpec{Domain: "gitops", Source: kur8iov1alpha1.CheckSource{
		Type: kur8iov1alpha1.SourceKubernetes, Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "argoproj.io/v1alpha1", Kind: "Application"}}}}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(chk, app).
		WithIndex(&corev1.Event{}, "involvedObject.kind", func(o client.Object) []string { return []string{o.(*corev1.Event).InvolvedObject.Kind} }).
		WithIndex(&corev1.Event{}, "involvedObject.name", func(o client.Object) []string { return []string{o.(*corev1.Event).InvolvedObject.Name} }).
		Build()
	b := (&Collector{Reader: c}).Collect(context.Background(), &kur8iov1alpha1.KuratioIncident{Spec: kur8iov1alpha1.IncidentSpec{Domain: "gitops",
		CheckRef: chk.Name, Target: kur8iov1alpha1.Target{Kind: "Application", Namespace: "argocd", Name: "web"}}}, time.Now())
	if strings.Contains(b.Target, "hunter2") {
		t.Errorf("target leaks a Helm value: %s", b.Target)
	}
	for _, want := range []string{"denied by a webhook", `"phase":"Failed"`, `"revision":"abc"`, "OutOfSync"} {
		if !strings.Contains(b.Target, want) {
			t.Errorf("target lacks %s: %s, errors %v", want, b.Target, b.Errors)
		}
	}
}

func TestCollectAggregateTarget(t *testing.T) {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = coordinationv1.AddToScheme(s)
	_ = kur8iov1alpha1.AddToScheme(s)
	target := kur8iov1alpha1.Target{Kind: "Lease", Namespace: metav1.NamespaceSystem, Name: "kube-scheduler"}
	chk := &kur8iov1alpha1.KuratioCheck{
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
	inc := &kur8iov1alpha1.KuratioIncident{Spec: kur8iov1alpha1.IncidentSpec{Domain: "control-plane", CheckRef: chk.Name, Target: target}}
	b := (&Collector{Reader: c}).Collect(context.Background(), inc, time.Now())
	if len(b.Errors) > 0 || !strings.Contains(b.Target, `"apiVersion":"coordination.k8s.io/v1"`) {
		t.Fatalf("bundle = %+v", b)
	}
}

// Checks other than Kubernetes ones do not name the kind of their targets.
func TestTargetKind(t *testing.T) {
	s := runtime.NewScheme()
	_ = kur8iov1alpha1.AddToScheme(s)
	kube := func(apiVersion, kind string) kur8iov1alpha1.CheckSource {
		return kur8iov1alpha1.CheckSource{Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: apiVersion, Kind: kind}}
	}
	plugin := func(name kur8iov1alpha1.PluginName) kur8iov1alpha1.CheckSource {
		return kur8iov1alpha1.CheckSource{Plugin: &kur8iov1alpha1.PluginSource{Plugin: name}}
	}
	none := kur8iov1alpha1.CheckSource{}
	for _, tc := range []struct {
		name, kind string
		source     kur8iov1alpha1.CheckSource
		want       string // group/version, empty for no object
		err        bool
	}{
		{"webhooks", "CustomResourceDefinition", none, "apiextensions.k8s.io/v1", false},
		{"network-policy", "NetworkPolicy", none, "networking.k8s.io/v1", false},
		{"admin-policy", "AdminNetworkPolicy", none, "policy.networking.k8s.io/v1alpha1", false},
		{"event", "PersistentVolumeClaim", kube("v1", "Event"), "v1", false},
		{"calico", "NetworkPolicy", kube("crd.projectcalico.org/v1", "NetworkPolicy"), "crd.projectcalico.org/v1", false},
		{"ceph", "CephCluster", plugin("ceph"), "ceph.rook.io/v1", false},
		{"ceph-osd", kindDeployment, plugin("ceph"), "apps/v1", false},
		{"ceph-pool", "CephPool", plugin("ceph"), "", false},
		{"cnpg", "Cluster", plugin("cnpg"), "postgresql.cnpg.io/v1", false},
		{"other", "Cluster", plugin("other"), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chk := &kur8iov1alpha1.KuratioCheck{Name: tc.name, Spec: kur8iov1alpha1.CheckSpec{Source: tc.source}}
			c := &Collector{Reader: fake.NewClientBuilder().WithScheme(s).WithObjects(chk).Build()}
			gvk, err := c.targetKind(context.Background(), &kur8iov1alpha1.KuratioIncident{Spec: kur8iov1alpha1.IncidentSpec{
				CheckRef: tc.name, Target: kur8iov1alpha1.Target{Kind: tc.kind, Name: "x"}}})
			if (err != nil) != tc.err || gvk.GroupVersion().String() != tc.want {
				t.Fatalf("got %s, %v", gvk, err)
			}
		})
	}
	// The check is gone: a known kind is still found.
	c := &Collector{Reader: fake.NewClientBuilder().WithScheme(s).Build()}
	if gvk, err := c.targetKind(context.Background(), &kur8iov1alpha1.KuratioIncident{Spec: kur8iov1alpha1.IncidentSpec{
		CheckRef: "gone", Target: kur8iov1alpha1.Target{Kind: "Node", Name: "x"}}}); err != nil || gvk.Version != "v1" {
		t.Fatalf("got %s, %v", gvk, err)
	}
}

// The controller's role must let the bundle read every kind it knows.
func TestRoleAllowsTargets(t *testing.T) {
	data, err := os.ReadFile("../../config/rbac/role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var role rbacv1.ClusterRole
	if err := yaml.Unmarshal(data, &role); err != nil {
		t.Fatal(err)
	}
	for _, m := range append(slices.Collect(maps.Values(pluginKinds)), wellKnown) {
		for kind, gv := range m {
			res, _ := meta.UnsafeGuessKindToResource(gv.WithKind(kind))
			if !slices.ContainsFunc(role.Rules, func(r rbacv1.PolicyRule) bool {
				return slices.Contains(r.APIGroups, gv.Group) && slices.Contains(r.Resources, res.Resource) && slices.Contains(r.Verbs, "get")
			}) {
				t.Errorf("the controller may not get %s", res.GroupResource())
			}
		}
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
