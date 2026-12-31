//go:build fault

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

package fault

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const namespaceStuckCheck = "api-machinery-namespace-stuck-terminating"

// TestNamespaceStuckTerminating deletes a namespace that holds a ConfigMap
// with a finalizer nobody removes.
func TestNamespaceStuckTerminating(t *testing.T) {
	if env.Topology != "basic" && env.Topology != topologyK3s {
		t.Skipf("runs on the basic and k3s topologies; this run is %s", env.Topology)
	}
	ctx := context.Background()
	defer dump(t)
	const name, finalizer = "kur8io-fault-stuck", "kur8io.nlforge.se/fault-test"
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if err := env.Client.Create(ctx, ns); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: name, Name: "kept", Finalizers: []string{finalizer}}}
	if err := env.Client.Create(ctx, cm); err != nil {
		t.Fatal(err)
	}
	release := func() {
		var now corev1.ConfigMap
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(cm), &now); err == nil && len(now.Finalizers) > 0 {
			now.Finalizers = nil
			_ = env.Client.Update(ctx, &now)
		}
	}
	t.Cleanup(func() {
		release()
		_ = env.Client.Delete(ctx, ns)
	})
	if err := env.Client.Delete(ctx, ns); err != nil {
		t.Fatal(err)
	}
	deleted := time.Now()

	find := func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, namespaceStuckCheck, name) }
	inc := waitUndiagnosed(t, find, deleted, 14*time.Minute)
	if !strings.Contains(evidence(inc, "conditions"), finalizer) {
		t.Fatalf("conditions evidence %q does not name the finalizer", evidence(inc, "conditions"))
	}

	release()
	eventually(t, "namespace gone", 2*time.Minute, func() (bool, string) {
		err := env.Client.Get(ctx, client.ObjectKeyFromObject(ns), &corev1.Namespace{})
		return apierrors.IsNotFound(err), "still there"
	})
	waitCleared(t, find, 3*time.Minute)
}
