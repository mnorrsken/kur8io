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
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// TestStoredObjectsLarge fills a namespace with large ConfigMaps, as a
// scanner does with its reports, until they pass the rule's limit for the
// memory of the control-plane node.
func TestStoredObjectsLarge(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	const name, check = "kur8io-fault-reports", "control-plane-stored-objects-large"
	quickCheck(t, check)
	node := env.ControlPlanes[0]
	var n corev1.Node
	if err := env.Client.Get(ctx, client.ObjectKey{Name: node}, &n); err != nil {
		t.Fatal(err)
	}
	ns := &corev1.Namespace{Name: name}
	if err := env.Client.Create(ctx, ns); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(ctx, ns) })
	raw := make([]byte, 660<<10)
	_, _ = rand.Read(raw)
	report := base64.StdEncoding.EncodeToString(raw)
	// A quarter more than the limit.
	count := int(max(100<<20, n.Status.Capacity.Memory().Value()/100)*5/4)/len(report) + 1
	t.Logf("%d ConfigMaps of %d KiB", count, len(report)>>10)
	next := make(chan int)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range next {
				cm := &corev1.ConfigMap{Name: fmt.Sprintf("report-%d", i), Namespace: name, Data: map[string]string{"report": report}}
				if err := env.Client.Create(ctx, cm); err != nil {
					t.Error(err)
				}
			}
		})
	}
	for i := range count {
		next <- i
	}
	close(next)
	wg.Wait()

	inc := waitUndiagnosed(t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, check, node) }, time.Now(), 6*time.Minute)
	if !hasEvidence(inc, "largest", "configmaps ") {
		t.Fatalf("evidence %v", inc.Status.Evidence)
	}
}
