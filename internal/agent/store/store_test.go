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
*/package store

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

func nodeCheck(name string) kur8iov1alpha1.KuratioCheck {
	return kur8iov1alpha1.KuratioCheck{
		Name: name, Generation: 1,
		Spec: kur8iov1alpha1.CheckSpec{
			Domain:    "node",
			Source:    kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceNode, Node: &kur8iov1alpha1.NodeSource{Probe: kur8iov1alpha1.ProbeKubeletHealthz}},
			FaultWhen: "!result.ok",
		},
	}
}

func TestStore(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if snap := s.Get(); len(snap.Checks) != 0 || snap.Node != nil {
		t.Fatalf("new store is not empty: %+v", snap)
	}

	kube := kur8iov1alpha1.KuratioCheck{Name: "pods",
		Spec: kur8iov1alpha1.CheckSpec{Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceKubernetes}}}
	if err := s.SetChecks([]kur8iov1alpha1.KuratioCheck{nodeCheck("b"), kube, nodeCheck("a")}); err != nil {
		t.Fatal(err)
	}
	node := &corev1.Node{
		Name: "worker-1", Labels: map[string]string{"role": "worker"},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue,
				LastHeartbeatTime: metav1.Now()}},
			Images: []corev1.ContainerImage{{Names: []string{"big"}}},
		},
	}
	if err := s.SetNode(node); err != nil {
		t.Fatal(err)
	}

	// A heartbeat alone does not rewrite the file.
	path := filepath.Join(dir, FileName)
	before, _ := os.Stat(path)
	time.Sleep(10 * time.Millisecond)
	node.Status.Conditions[0].LastHeartbeatTime = metav1.NewTime(time.Now().Add(time.Minute))
	if err := s.SetNode(node); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(path); !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("a heartbeat rewrote the snapshot")
	}

	// A new store reads it back: node checks only, sorted, node trimmed.
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	snap := s2.Get()
	if len(snap.Checks) != 2 || snap.Checks[0].Name != "a" || snap.Checks[1].Name != "b" {
		t.Fatalf("checks = %+v", snap.Checks)
	}
	if snap.Node == nil || snap.Node.Labels["role"] != "worker" || len(snap.Node.Status.Images) != 0 ||
		snap.Node.Status.Conditions[0].Status != corev1.ConditionTrue {
		t.Fatalf("node = %+v", snap.Node)
	}

	// Get returns a copy.
	snap.Checks[0].Name = "changed"
	if s2.Get().Checks[0].Name != "a" {
		t.Fatal("Get returned shared memory")
	}
}

func TestAPIEndpoints(t *testing.T) {
	const second = "10.0.0.2:6443"
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetAPIEndpoints([]string{second, "10.0.0.1:6443", second}); err != nil {
		t.Fatal(err)
	}
	// An empty list keeps what was learned.
	if err := s.SetAPIEndpoints(nil); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := s2.Get().APIEndpoints; !slices.Equal(got, []string{"10.0.0.1:6443", second}) {
		t.Fatalf("endpoints = %v", got)
	}
}

func TestOpenDamaged(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err == nil {
		t.Fatal("a damaged snapshot gave no error")
	}
	if s == nil {
		t.Fatal("a damaged snapshot gave no store to start over with")
	}
	if err := s.SetChecks([]kur8iov1alpha1.KuratioCheck{nodeCheck("a")}); err != nil {
		t.Fatal(err)
	}
}
