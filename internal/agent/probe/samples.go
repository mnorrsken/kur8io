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
	mu   sync.Mutex
	last map[string]sample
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
