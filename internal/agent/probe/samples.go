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

package probe

import (
	"context"
	"sync"
	"time"
)

type checkKey struct{}

// WithCheck names the check a probe runs for, which keeps its samples apart
// from other checks' runs of the same probe.
func WithCheck(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, checkKey{}, name)
}

// Samples keeps the counters a probe read on its last run, so the next run
// can turn them into rates. It is kept per check (WithCheck), so each check's
// window is its own interval: the Etcd probe runs every 15 seconds for one
// check and every minute for another. The agent keeps it in memory; after a
// restart the first run of each check has nothing to compare with.
type Samples struct {
	mu     sync.Mutex
	last   map[string]sample
	trends map[string]*trend
}

type sample struct {
	at     time.Time
	values map[string]float64
}

// NewSamples returns an empty store.
func NewSamples() *Samples { return &Samples{last: map[string]sample{}} }

// swap stores values as key's sample at now and returns the one before. ok
// is false without one, or when a counter went down (the component
// restarted and its counters began again at zero).
func (s *Samples) swap(ctx context.Context, key string, now time.Time,
	values map[string]float64) (prev map[string]float64, elapsed time.Duration, ok bool) {
	if s == nil {
		return nil, 0, false
	}
	if check, _ := ctx.Value(checkKey{}).(string); check != "" {
		key = check + "/" + key
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, had := s.last[key]
	s.last[key] = sample{at: now, values: values}
	if !had || !now.After(p.at) {
		return nil, 0, false
	}
	for k, v := range p.values {
		if values[k] < v {
			return nil, 0, false
		}
	}
	return p.values, now.Sub(p.at), true
}

// trendWindow is how old the older of a trend's two baselines grows before
// it moves up: rates cover between trendWindow and twice that.
const trendWindow = 30 * time.Minute

// minTrend is the shortest time a rate is computed over: a burst of
// writes in one minute says little about the next day.
const minTrend = 10 * time.Minute

// trend is a value's two baselines.
type trend struct{ old, cur sample }

// rate returns how fast key's value grew per second, over the last 30 to
// 60 minutes. ok is false until 10 minutes are covered, and the baselines
// begin again when the value goes down (files were deleted).
func (s *Samples) rate(ctx context.Context, key string, now time.Time, v float64) (float64, bool) {
	if s == nil {
		return 0, false
	}
	if check, _ := ctx.Value(checkKey{}).(string); check != "" {
		key = check + "/" + key
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.trends == nil {
		s.trends = map[string]*trend{}
	}
	here := sample{at: now, values: map[string]float64{"": v}}
	t, had := s.trends[key]
	if !had || v < t.cur.values[""] || !now.After(t.cur.at) {
		s.trends[key] = &trend{old: here, cur: here}
		return 0, false
	}
	if now.Sub(t.cur.at) >= trendWindow {
		t.old, t.cur = t.cur, here
	}
	if v < t.old.values[""] {
		t.old = t.cur
	}
	span := now.Sub(t.old.at)
	if span < minTrend {
		return 0, false
	}
	return (v - t.old.values[""]) / span.Seconds(), true
}

// forgetTrends drops the trends of keys not seen since before, such as
// claims that left the node.
func (s *Samples) forgetTrends(before time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, t := range s.trends {
		if t.cur.at.Before(before) {
			delete(s.trends, k)
		}
	}
}
