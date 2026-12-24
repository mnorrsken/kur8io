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
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/go-logr/logr"

	"github.com/mnorrsken/kur8io/internal/agent/mesh"
	"github.com/mnorrsken/kur8io/internal/fence"
)

// fakeAPI is the API and the other agents.
type fakeAPI struct {
	err     error
	records []fence.Record
	answers map[string]bool
}

func (a *fakeAPI) Renew(_ context.Context, rec fence.Record) (string, error) {
	a.records = append(a.records, rec)
	return "v" + string(rune('0'+len(a.records))), a.err
}

func (a *fakeAPI) AskQuiet(context.Context, []mesh.Peer) map[string]bool { return a.answers }

func peers(names ...string) (out []mesh.Peer) {
	for i, n := range names {
		out = append(out, mesh.Peer{Node: n, Addr: netip.AddrFrom4([4]byte{10, 0, 0, byte(i)})})
	}
	return out
}

func newFence(t *testing.T, dir string, a *fakeAPI, now *time.Time) *Fence {
	t.Helper()
	f, err := New(Config{Node: "a", Pod: "p", PodUID: "u", Boot: "boot", StateDir: dir, Leases: a, Asker: a,
		Log: logr.Discard(), Now: func() time.Time { return *now }})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestEvidence(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	now := simStart
	a := &fakeAPI{answers: map[string]bool{"b": false, "c": false}}
	f := newFence(t, dir, a, &now)
	f.SetNodes(mesh.Peer{Node: "a"}, peers("b", "c", "d", "e"), nil)
	last := func() fence.Record { return a.records[len(a.records)-1] }

	if _, ok := f.MayOpen(); !ok {
		t.Fatal("the first agent on a node may not open the watchdog")
	}
	f.Opened(time.Minute)
	f.Ask(ctx)
	if f.Renew(ctx); last().Armed {
		t.Fatal("armed before a renewal worked")
	}
	if f.Renew(ctx); !last().Armed || !slices.Equal(last().Witnesses, []string{"b", "c"}) || last().Confirmed != "v1" {
		t.Fatalf("got %+v", last())
	}

	// Nobody answers any more: the promise is taken back.
	now = now.Add(2 * time.Minute)
	if f.Renew(ctx); last().Armed {
		t.Fatalf("armed without witnesses that answer: %+v", last())
	}
	if now = now.Add(time.Hour); !f.MayFeed() {
		t.Fatal("not fed although the Lease promises nothing")
	}
}

// A change of the witnesses that may have reached the API counts, and so do
// the ones before.
func TestBothGroups(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	now := simStart
	a := &fakeAPI{answers: map[string]bool{"b": false, "c": false}}
	f := newFence(t, dir, a, &now)
	f.SetNodes(mesh.Peer{Node: "a"}, peers("b", "c", "d", "e"), nil)
	f.Opened(time.Minute)
	f.Ask(ctx)
	f.Renew(ctx)
	f.Renew(ctx)

	now = now.Add(2 * time.Minute)
	a.answers = map[string]bool{"d": false, "e": false}
	f.Ask(ctx)
	a.err = errors.New("lost")
	f.Renew(ctx)
	if got := a.records[len(a.records)-1].Witnesses; !slices.Equal(got, []string{"d", "e"}) {
		t.Fatalf("witnesses %v", got)
	}

	quiet := func(names ...string) {
		a.answers = map[string]bool{}
		for _, n := range names {
			a.answers[n] = true
		}
		f.Ask(ctx)
	}
	for _, g := range []*Fence{f, newFence(t, dir, a, &now)} {
		f = g
		now = now.Add(fence.FreshFor + time.Second)
		if f.MayFeed() {
			t.Fatal("fed without evidence")
		}
		if quiet("d", "e"); f.MayFeed() {
			t.Fatal("fed although the API may still name b and c")
		}
		if quiet("b"); !f.MayFeed() {
			t.Fatal("not fed although both groups have lost the API")
		}
		if _, ok := f.MayOpen(); !ok {
			t.Fatal("may not be opened")
		}
	}
}

func TestQuiet(t *testing.T) {
	now := simStart
	a := &fakeAPI{}
	f := newFence(t, t.TempDir(), a, &now)
	now = now.Add(fence.QuietFor - time.Second)
	if f.Quiet() {
		t.Fatal("quiet too early after the start")
	}
	f.Renew(context.Background())
	now = now.Add(time.Second)
	if f.Quiet() {
		t.Fatal("quiet after a renewal")
	}
	now = now.Add(fence.QuietFor)
	if !f.Quiet() {
		t.Fatal("not quiet")
	}
}

// A state that cannot be read may have said that the Lease promises something.
func TestDamagedState(t *testing.T) {
	dir, now := t.TempDir(), simStart
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &fakeAPI{}
	f := newFence(t, dir, a, &now)
	if _, ok := f.MayOpen(); ok || f.MayFeed() {
		t.Fatal("opened without evidence")
	}
	f.Renew(context.Background())
	if _, ok := f.MayOpen(); !ok || a.records[0].Armed {
		t.Fatal("a renewal that takes the promise back does not settle it")
	}
}

// A full disk must not end the renewals, or the node would be reset for it.
func TestStateNotWritable(t *testing.T) {
	ctx, dir := context.Background(), filepath.Join(t.TempDir(), "gone")
	now := simStart
	a := &fakeAPI{answers: map[string]bool{"b": false, "c": false}}
	f := newFence(t, dir, a, &now)
	f.SetNodes(mesh.Peer{Node: "a"}, peers("b", "c"), nil)
	f.Opened(time.Minute)
	f.Ask(ctx)
	for range 3 {
		f.Renew(ctx)
	}
	if len(a.records) != 3 || a.records[2].Armed || !f.MayFeed() {
		t.Fatalf("got %+v", a.records)
	}
}
