package fixture

import (
	"context"
	"testing"
	"time"

	"github.com/mnorrsken/kur8io-ui/internal/model"
)

func TestNewMovesTimes(t *testing.T) {
	now := time.Date(2030, 6, 1, 8, 0, 0, 0, time.UTC)
	s, err := New(now)
	if err != nil {
		t.Fatal(err)
	}
	for _, res := range model.Resources {
		if len(s.List(res)) == 0 {
			t.Errorf("no %s in fixture", res)
		}
	}
	for _, o := range s.List(model.Incidents) {
		md := o["metadata"].(map[string]any)
		if md["name"] != "kubelet-worker-2-a91" {
			continue
		}
		// Written as 5 minutes before the anchor.
		if got := md["creationTimestamp"]; got != "2030-06-01T07:55:00Z" {
			t.Errorf("creationTimestamp = %v", got)
		}
	}
	ev, err := s.Events(context.Background(), "inc-kubelet")
	if err != nil || len(ev) != 2 {
		t.Fatalf("events = %v, %v", ev, err)
	}
	if !ev[0].Time.After(ev[1].Time) || ev[0].Time.After(now) {
		t.Errorf("events not newest first or in the future: %v", ev)
	}
}
