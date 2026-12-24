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

package fence

import (
	"context"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const testNS = "kur8io-system"

// board renews Leases as agents do.
type board struct {
	t       *testing.T
	now     time.Time
	clock   *clocktesting.FakePassiveClock
	c       client.Client
	tracker *Tracker
	renews  map[string]bool
	records map[string]Record
	n       int
}

func newBoard(t *testing.T) *board {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	b := &board{t: t, now: t0, clock: clocktesting.NewFakePassiveClock(t0), c: fake.NewClientBuilder().WithScheme(s).Build(),
		renews: map[string]bool{}, records: map[string]Record{}}
	b.tracker = &Tracker{Reader: b.c, Namespace: testNS, Clock: b.clock}
	names := []string{"a", "b", "c"}
	for i, n := range names {
		pod := &corev1.Pod{Name: "agent-" + n, Namespace: testNS, UID: "u"}
		if err := b.c.Create(t.Context(), pod); err != nil {
			t.Fatal(err)
		}
		b.records[n] = Record{Node: n, Armed: true, Boot: "boot", Pod: pod.Name, PodUID: "u", Timeout: time.Minute,
			Witnesses: []string{names[(i+1)%3], names[(i+2)%3]}}
		b.renews[n] = true
	}
	return b
}

func (b *board) run(d time.Duration) {
	b.t.Helper()
	for end := b.now.Add(d); b.now.Before(end); {
		b.n++
		for n, on := range b.renews {
			if !on {
				continue
			}
			rec := b.records[n]
			rec.Confirmed = b.now.String()
			l := &coordinationv1.Lease{}
			err := b.c.Get(b.t.Context(), client.ObjectKey{Namespace: testNS, Name: LeaseName(n)}, l)
			if err != nil {
				l = &coordinationv1.Lease{Namespace: testNS, Name: LeaseName(n), UID: "l"}
				rec.Apply(l, b.now)
				err = b.c.Create(b.t.Context(), l)
			} else {
				rec.Apply(l, b.now)
				err = b.c.Update(b.t.Context(), l)
			}
			if err != nil {
				b.t.Fatal(err)
			}
		}
		if err := b.tracker.poll(b.t.Context()); err != nil {
			b.t.Fatal(err)
		}
		b.now = b.now.Add(RenewEvery)
		b.clock.SetTime(b.now)
	}
}

func (b *board) prove(boot string) Proof {
	return b.tracker.Prove(context.Background(), &corev1.Node{Name: "a",
		Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{BootID: boot}}})
}

func (b *board) want(dead, never bool, why string) {
	b.t.Helper()
	if p := b.prove("boot"); p.Dead != dead || p.Never != never || !strings.Contains(p.Why, why) {
		b.t.Fatalf("got %+v; want dead %t, never %t, %q", p, dead, never, why)
	}
}

func TestTracker(t *testing.T) {
	silent := func(t *testing.T, change func(*board)) *board {
		b := newBoard(t)
		if change != nil {
			change(b)
		}
		b.run(time.Minute)
		b.renews["a"] = false
		return b
	}
	set := func(f func(*Record)) func(*board) {
		return func(b *board) { r := b.records["a"]; f(&r); b.records["a"] = r }
	}
	all := WaitFor(time.Minute) + 30*time.Second

	t.Run("dead after the wait", func(t *testing.T) {
		b := silent(t, nil)
		b.run(WaitFor(time.Minute) - 30*time.Second)
		b.want(false, false, "has been silent for")
		b.run(time.Minute)
		b.want(true, false, "b, c saw the API all that time")
		if p := b.prove("other"); p.Dead || !p.Never {
			t.Fatalf("another boot: %+v", p)
		}
	})
	t.Run("never without a promise", func(t *testing.T) {
		b := newBoard(t)
		b.renews["a"] = false
		b.run(all)
		b.want(false, true, "has no Lease")
		for why, f := range map[string]func(*Record){
			"did not have the watchdog armed": func(r *Record) { r.Armed = false },
			"is not between":                  func(r *Record) { r.Timeout = time.Hour },
			"1 witnesses; 2 are needed":       func(r *Record) { r.Witnesses = r.Witnesses[:1] },
			"witnesses are not valid":         func(r *Record) { r.Witnesses = []string{"b", "b"} },
			"another boot":                    func(r *Record) { r.Boot = "" },
		} {
			b := silent(t, set(f))
			b.run(all)
			b.want(false, true, why)
		}
	})
	t.Run("a witness that was silent too", func(t *testing.T) {
		b := silent(t, nil)
		b.run(time.Minute)
		b.renews["b"] = false
		b.run(MaxGap + RenewEvery)
		b.renews["b"] = true
		b.run(all - 2*time.Minute)
		b.want(false, false, "only 1 of its 2 witnesses")
		b.run(all)
		b.want(true, false, "")
	})
	t.Run("the controller did not look for a while", func(t *testing.T) {
		b := silent(t, nil)
		b.run(all)
		b.now = b.now.Add(maxPoll + time.Second)
		b.clock.SetTime(b.now)
		b.want(false, false, "not been read lately")
		b.run(all - time.Minute)
		b.want(false, false, "has been silent for")
	})
	t.Run("the agent's pod is gone", func(t *testing.T) {
		b := silent(t, nil)
		b.run(all)
		if err := b.c.Delete(t.Context(), &corev1.Pod{Name: "agent-a", Namespace: testNS}); err != nil {
			t.Fatal(err)
		}
		b.want(false, true, "has been deleted")
	})
}
