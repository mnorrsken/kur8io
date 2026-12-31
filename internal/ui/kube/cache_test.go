package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/mnorrsken/kur8io/internal/ui/edit"
	"github.com/mnorrsken/kur8io/internal/ui/model"
)

func TestTrimObject(t *testing.T) {
	o := map[string]any{"metadata": map[string]any{
		"name":          "a",
		"managedFields": []any{map[string]any{"manager": "kubectl"}},
		"annotations":   map[string]any{edit.LastApplied: "{}"},
	}}
	TrimObject(o)
	md := o["metadata"].(map[string]any)
	if _, ok := md["managedFields"]; ok {
		t.Error("managedFields kept")
	}
	if _, ok := md["annotations"]; ok {
		t.Error("empty annotations kept")
	}

	o = map[string]any{"metadata": map[string]any{"annotations": map[string]any{edit.LastApplied: "{}", "keep": "x"}}}
	TrimObject(o)
	if ann := o["metadata"].(map[string]any)["annotations"].(map[string]any); len(ann) != 1 || ann["keep"] != "x" {
		t.Errorf("annotations = %v", ann)
	}
	TrimObject(map[string]any{}) // no metadata: no panic
}

func TestToEvent(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		ev    corev1.Event
		time  time.Time
		count int32
		src   string
	}{
		{"core v1", corev1.Event{LastTimestamp: metav1.NewTime(t0), Count: 3, Source: corev1.EventSource{Component: "kubelet"}}, t0, 3, "kubelet"},
		{"events v1 with series", corev1.Event{
			EventTime: metav1.NewMicroTime(t0.Add(-time.Hour)), ReportingController: "kur8io",
			Series: &corev1.EventSeries{Count: 5, LastObservedTime: metav1.NewMicroTime(t0)},
		}, t0, 5, "kur8io"},
		{"events v1 single", corev1.Event{EventTime: metav1.NewMicroTime(t0), ReportingController: "kur8io"}, t0, 1, "kur8io"},
		{"only creation time", corev1.Event{CreationTimestamp: metav1.NewTime(t0)}, t0, 1, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := ToEvent(&tt.ev)
			if !e.Time.Equal(tt.time) || e.Count != tt.count || e.Source != tt.src {
				t.Errorf("ToEvent = %+v", e)
			}
		})
	}
}

// TestDiscover checks that the cache finds the kinds under the names that the
// API has for them, and gives them to the model under its own.
func TestDiscover(t *testing.T) {
	for group, c := range map[string]struct {
		prefix string
		names  []string
		start  func(*rest.Config) (*Cache, error)
	}{
		Group: {"kuratio", model.Resources, func(cfg *rest.Config) (*Cache, error) { return New(cfg, func() {}) }},
		WorkloadsGroup: {"kuratioapp", model.WorkloadResources, func(cfg *rest.Config) (*Cache, error) {
			return NewWorkloads(cfg, "own", func() {})
		}},
	} {
		t.Run(group, func(t *testing.T) {
			// Another program's resource without the prefix must not count.
			served := []metav1.APIResource{{Name: model.Policies, Kind: "Policy", Verbs: metav1.Verbs{"list", "watch"}}}
			for _, n := range c.names {
				served = append(served, metav1.APIResource{Name: c.prefix + n, Kind: "X", Verbs: metav1.Verbs{"list", "watch"}})
			}
			base := "/apis/" + group + "/" + Version
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				resource := path.Base(r.URL.Path)
				switch {
				case r.URL.Path == base:
					_ = json.NewEncoder(w).Encode(metav1.APIResourceList{Kind: "APIResourceList", APIVersion: "v1", GroupVersion: group + "/" + Version, APIResources: served})
				case r.URL.Query().Get("sendInitialEvents") != "": // it does not stream lists
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Invalid","code":422}`)
				case r.URL.Query().Get("watch") != "":
					<-r.Context().Done()
				default:
					_, _ = fmt.Fprintf(w, `{"kind":"XList","apiVersion":"%s/%s","metadata":{"resourceVersion":"1"},"items":[{"kind":"X","apiVersion":"%s/%s","metadata":{"name":"%s"}}]}`,
						group, Version, group, Version, resource)
				}
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cache, err := c.start(&rest.Config{Host: srv.URL})
			if err != nil {
				t.Fatal(err)
			}
			if err := cache.Start(ctx); err != nil {
				t.Fatal(err)
			}
			for _, n := range c.names {
				for len(cache.List(n)) == 0 && ctx.Err() == nil {
					time.Sleep(5 * time.Millisecond)
				}
				got := cache.List(n)
				if len(got) != 1 || got[0]["metadata"].(map[string]any)["name"] != c.prefix+n {
					t.Errorf("%s = %v", n, got)
				}
			}
			if len(cache.informers) != len(c.names) {
				t.Errorf("%d informers, want %d", len(cache.informers), len(c.names))
			}
			cancel()
			srv.CloseClientConnections()
		})
	}
}
