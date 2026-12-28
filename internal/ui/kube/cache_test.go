package kube

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/mnorrsken/kur8io-ui/internal/edit"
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
		{"only creation time", corev1.Event{ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(t0)}}, t0, 1, ""},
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
