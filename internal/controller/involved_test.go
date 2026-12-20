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

package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// TestInvolvedObjects: Events about more objects than the cap read only the
// objects of the most recent Events, once each, and say the run is partial.
func TestInvolvedObjects(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	event := func(pod string, age time.Duration) unstructured.Unstructured {
		return unstructured.Unstructured{Object: map[string]any{
			"involvedObject": map[string]any{"apiVersion": "v1", keyKind: kindPod, "namespace": "ns", "name": pod},
			"lastTimestamp":  t0.Add(-age).Format(time.RFC3339),
		}}
	}
	// pod-0 is the oldest; pod-1 has two Events.
	events := make([]unstructured.Unstructured, 0, kur8iov1alpha1.MaxInvolvedObjects+2)
	for i := range kur8iov1alpha1.MaxInvolvedObjects + 1 {
		events = append(events, event(fmt.Sprintf("pod-%d", i), time.Duration(kur8iov1alpha1.MaxInvolvedObjects+1-i)*time.Minute))
	}
	events = append(events, event("pod-1", 0))
	r := &CheckReconciler{APIReader: fake.NewClientBuilder().Build()}

	live, all := r.involvedObjects(context.Background(), events)
	if all || len(live) != kur8iov1alpha1.MaxInvolvedObjects {
		t.Fatalf("read %d objects, all %v; want %d, false", len(live), all, kur8iov1alpha1.MaxInvolvedObjects)
	}
	if _, read := live["v1/Pod/ns/pod-0"]; read {
		t.Error("the oldest Event's pod was read")
	}
	if got, read := live["v1/Pod/ns/pod-1"]; !read || got.err != nil || len(got.obj.Object) != 0 {
		t.Errorf("pod-1: %+v, read %v; want an empty object (gone)", got, read)
	}

	live, all = r.involvedObjects(context.Background(), events[1:])
	if !all || len(live) != kur8iov1alpha1.MaxInvolvedObjects {
		t.Fatalf("at the cap: read %d, all %v", len(live), all)
	}
}
