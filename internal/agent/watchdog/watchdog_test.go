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

package watchdog

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/go-logr/logr"
)

type fakeDev struct {
	bytes.Buffer
	closed bool
}

func (f *fakeDev) Close() error { f.closed = true; return nil }

func TestWatchdog(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	now, beat := t0, t0
	dev := &fakeDev{}
	w := New(dev, 5*time.Minute, func() time.Time { return beat }, func() time.Time { return now }, logr.Discard())

	if !w.Feed() || dev.String() != "\x00" {
		t.Fatalf("fresh heartbeat: wrote %q", dev.String())
	}
	now = t0.Add(3 * time.Minute)
	if w.Feed() {
		t.Fatal("fed with a heartbeat older than half the timeout")
	}
	beat = now
	if !w.Feed() {
		t.Fatal("not fed once the heartbeat is fresh again")
	}
	w.Close()
	if !dev.closed || dev.String() != "\x00\x00V" {
		t.Fatalf("close wrote %q, closed %v; want the magic V", dev.String(), dev.closed)
	}
	if w.Feed() {
		t.Fatal("fed after close")
	}

	// After Stop: never fed, and closed without disarming.
	dev = &fakeDev{}
	w = New(dev, 5*time.Minute, func() time.Time { return beat }, func() time.Time { return now }, logr.Discard())
	w.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w.Run(ctx)
	if dev.String() != "" || !dev.closed {
		t.Fatalf("after Stop: wrote %q, closed %v", dev.String(), dev.closed)
	}
}

// TestFencing: the device is fed and disarmed only when fencing agrees.
func TestFencing(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	dev := &fakeDev{}
	allowed := false
	w := New(dev, 5*time.Minute, clock, clock, logr.Discard())
	w.Allow = func() bool { return allowed }
	if w.Feed() || dev.String() != "" {
		t.Fatalf("fed while the node is cut off: %q", dev.String())
	}
	allowed = true
	if !w.Feed() || dev.String() != "\x00" {
		t.Fatalf("not fed: %q", dev.String())
	}

	for _, may := range []bool{false, true} {
		dev := &fakeDev{}
		w := New(dev, 5*time.Minute, clock, clock, logr.Discard())
		w.MayDisarm = func() bool { return may }
		w.Close()
		if disarmed := dev.String() == "V"; disarmed != may || !dev.closed {
			t.Errorf("may disarm %t: wrote %q, closed %t", may, dev.String(), dev.closed)
		}
	}
}

func TestOpenRefuses(t *testing.T) {
	if _, err := Open("/dev/null", 5*time.Minute, true, time.Now, logr.Discard()); err == nil {
		t.Fatal("armed on a container node")
	}
	if _, err := Open("/dev/null", 10*time.Second, false, time.Now, logr.Discard()); err == nil {
		t.Fatal("armed with a 10s timeout")
	}
}
