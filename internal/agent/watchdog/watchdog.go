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

// Package watchdog arms the kernel's watchdog (/dev/watchdog, from a
// hardware timer or the softdog module) and feeds it while the agent's probe
// loop runs. When the node hangs so hard that the agent stops, nothing feeds
// it and the kernel reboots the node: the last tool when no other works.
package watchdog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
)

// Device is an open watchdog device.
type Device interface {
	io.WriteCloser
}

// Watchdog feeds a device while Alive is recent.
type Watchdog struct {
	dev     Device
	timeout time.Duration
	// Alive is when the agent last showed it works (the runner's heartbeat).
	alive func() time.Time
	now   func() time.Time
	log   logr.Logger

	// Allow, if set, must also agree before the device is fed, and MayDisarm
	// before Close disarms it: fencing (package internal/agent/fence) sets
	// both. Set them before Run.
	Allow     func() bool
	MayDisarm func() bool
	// Survives says that the device keeps running when the agent dies without
	// disarming it.
	Survives bool

	stopped atomic.Bool
	mu      sync.Mutex
	closed  bool
}

// Open arms the watchdog at path with timeout. It fails on a container node,
// where the watchdog would reboot the machine the containers run on.
func Open(path string, timeout time.Duration, inContainer bool, alive func() time.Time,
	log logr.Logger) (*Watchdog, error) {
	if inContainer {
		return nil, errors.New("the node is a container (kind); the watchdog is not armed")
	}
	if timeout < 30*time.Second {
		return nil, fmt.Errorf("watchdog timeout %s is under 30s", timeout)
	}
	dev, got, survives, err := openDevice(path, timeout)
	if err != nil {
		return nil, err
	}
	w := New(dev, got, alive, time.Now, log)
	w.Survives = survives
	return w, nil
}

// New feeds an open device.
func New(dev Device, timeout time.Duration, alive, now func() time.Time, log logr.Logger) *Watchdog {
	return &Watchdog{dev: dev, timeout: timeout, alive: alive, now: now, log: log}
}

// Timeout is the device's timeout.
func (w *Watchdog) Timeout() time.Duration { return w.timeout }

// Stop stops feeding for good: the reboot that follows happens even if the
// orderly one hangs.
func (w *Watchdog) Stop() {
	if !w.stopped.Swap(true) {
		w.log.Info("Watchdog no longer fed: a reboot was requested", "timeout", w.timeout)
	}
}

// Feed writes to the device if the agent is alive and Allow agrees. It
// reports whether it did.
func (w *Watchdog) Feed() bool {
	if w.stopped.Load() || w.stuck() {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	// Allow last: what it says must still be true when the device is fed.
	if w.closed || (w.Allow != nil && !w.Allow()) {
		return false
	}
	if _, err := w.dev.Write([]byte{0}); err != nil {
		w.log.Error(err, "Feeding the watchdog")
		return false
	}
	return true
}

func (w *Watchdog) stuck() bool { return w.now().Sub(w.alive()) > w.timeout/2 }

// Run feeds the device until ctx ends, then disarms it with the magic close,
// unless Stop was called.
func (w *Watchdog) Run(ctx context.Context) {
	t := time.NewTicker(max(w.timeout/10, time.Second))
	defer t.Stop()
	fed := true
	for {
		select {
		case <-ctx.Done():
			w.Close()
			return
		case <-t.C:
			ok := w.Feed()
			if ok != fed && !w.stopped.Load() {
				switch {
				case ok:
					w.log.Info("Watchdog fed again")
				case !w.stuck():
					w.log.Info("Watchdog not fed: this node is cut off from the cluster; it resets unless that ends",
						"timeout", w.timeout)
				default:
					w.log.Info("Watchdog not fed: the probe loop is stuck", "heartbeat", w.alive(), "timeout", w.timeout)
				}
			}
			fed = ok
		}
	}
}

// Close disarms the watchdog with the magic character 'V', unless Stop was
// called or MayDisarm says no: then it closes without it and the timer runs on.
func (w *Watchdog) Close() {
	disarm := !w.stopped.Load() && (w.MayDisarm == nil || w.MayDisarm())
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.closed = true
	if disarm {
		if _, err := w.dev.Write([]byte("V")); err != nil {
			w.log.Error(err, "Disarming the watchdog")
		}
	}
	_ = w.dev.Close()
}
