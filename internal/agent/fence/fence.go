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

// Package fence is the node agent's part of fencing: it renews the node's
// Lease, asks other agents whether they have lost the API too, and says when
// the watchdog may be fed. Package internal/fence has the rules and says why
// they are safe.
package fence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	"github.com/mnorrsken/kur8io/internal/agent/mesh"
	"github.com/mnorrsken/kur8io/internal/fence"
)

const (
	// FileName of the state in the agent's state directory.
	FileName = "fence.json"

	renewTimeout = 5 * time.Second
	// stopTimeout is for the last renewal, of an agent that is told to stop.
	stopTimeout = 3 * time.Second
	// answeredFor is how long after its last answer an agent can be a witness.
	answeredFor = time.Minute
	// spares is how many agents more than the witnesses are asked, so that
	// there is one to take the place of a witness that is gone.
	spares = 4
)

// Leases writes the node's Lease and returns its new resource version.
type Leases interface {
	Renew(ctx context.Context, rec fence.Record) (string, error)
}

// Asker asks other agents whether they have lost the API (mesh.Mesh).
type Asker interface {
	AskQuiet(ctx context.Context, peers []mesh.Peer) map[string]bool
}

// state is what must outlive the agent's process: the watchdog runs on
// without it, and what the Lease promises stays in the API.
type state struct {
	// Boot is the boot that the rest is about, but for the nodes.
	Boot string `json:"boot"`
	// Bound is true while the Lease may say that the watchdog is armed. The
	// watchdog is then fed only with evidence.
	Bound bool `json:"bound"`
	// Timeout is the watchdog's, as the Lease has it.
	Timeout time.Duration `json:"timeout,omitempty"`
	// Groups are the witnesses that the Lease may name: those of the last
	// renewal that worked, and of the ones tried since.
	Groups [][]string `json:"groups,omitempty"`
	// Released is true when the agent stopped the watchdog although the Lease
	// says that it runs: the API refused the agent, as in an uninstall.
	Released bool `json:"released,omitempty"`

	// Self, Peers and Known are the nodes, for an agent that starts while the
	// API is down.
	Self  mesh.Peer            `json:"self"`
	Peers map[string]mesh.Peer `json:"peers,omitempty"`
	Known []netip.Addr         `json:"known,omitempty"`
}

// Config of a Fence.
type Config struct {
	Node, Pod string
	PodUID    types.UID
	// Boot is the machine's boot ID, as the kubelet reports it.
	Boot string
	// StateDir is on the host.
	StateDir string
	Leases   Leases
	Asker    Asker
	Log      logr.Logger
	// Now is time.Now, but for tests.
	Now func() time.Time
}

// Fence decides when the watchdog may be fed.
type Fence struct {
	cfg     Config
	started time.Time

	// renewing lets one renewal run at a time.
	renewing sync.Mutex

	mu sync.Mutex
	st state
	// timeout is the one of the running watchdog; 0 while it does not run or
	// cannot be used.
	timeout time.Duration
	// confirmed names the last renewal that worked, which began at began and
	// was answered at answered.
	confirmed       string
	began, answered time.Time
	// unsure is true while a renewal was tried after the last one that worked.
	unsure bool
	// heard is when each agent last answered, and quiet when it was asked
	// what it answered with: it has lost the API.
	heard, quiet map[string]time.Time
	failing      bool
}

// New reads what an earlier process of the agent left behind.
func New(cfg Config) (*Fence, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Boot == "" {
		return nil, errors.New("the machine's boot ID is not known")
	}
	f := &Fence{cfg: cfg, started: cfg.Now(), heard: map[string]time.Time{}, quiet: map[string]time.Time{}}
	data, err := os.ReadFile(f.path())
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("reading the state of fencing: %w", err)
	default:
		if err := json.Unmarshal(data, &f.st); err != nil {
			// It may have said that the Lease promises something. The first
			// renewal that works settles it.
			cfg.Log.Error(err, "The state of fencing is damaged", "file", f.path())
			f.st = state{Boot: cfg.Boot, Bound: true}
		}
	}
	if f.st.Boot != cfg.Boot {
		f.st = state{Boot: cfg.Boot, Self: f.st.Self, Peers: f.st.Peers, Known: f.st.Known}
	}
	return f, nil
}

func (f *Fence) path() string { return filepath.Join(f.cfg.StateDir, FileName) }

// save replaces the state, on disk first.
func (f *Fence) save(st state) error {
	data, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encoding the state of fencing: %w", err)
	}
	tmp := f.path() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("writing the state of fencing: %w", err)
	}
	if err := os.Rename(tmp, f.path()); err != nil {
		return fmt.Errorf("writing the state of fencing: %w", err)
	}
	f.st = st
	return nil
}

// Nodes are the own node and the addresses of all nodes from the last run.
func (f *Fence) Nodes() (mesh.Peer, []netip.Addr) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st.Self, slices.Clone(f.st.Known)
}

// SetNodes sets the nodes, as MeshNodes returns them.
func (f *Fence) SetNodes(self mesh.Peer, peers []mesh.Peer, known []netip.Addr) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.st
	st.Self, st.Known = self, slices.Clone(known)
	slices.SortFunc(st.Known, netip.Addr.Compare)
	st.Peers = make(map[string]mesh.Peer, len(peers))
	for _, p := range peers {
		st.Peers[p.Node] = p
	}
	// peers has only Ready nodes. The witnesses must be asked all the same.
	for _, g := range st.Groups {
		for _, w := range g {
			if p, ok := f.st.Peers[w]; ok && st.Peers[w].Node == "" {
				st.Peers[w] = p
			}
		}
	}
	if st.Self == f.st.Self && slices.Equal(st.Known, f.st.Known) && maps.Equal(st.Peers, f.st.Peers) {
		return
	}
	if err := f.save(st); err != nil {
		f.cfg.Log.Error(err, "Cannot keep the nodes")
		f.st = st
	}
}

// Run renews the Lease and asks the other agents until ctx ends.
func (f *Fence) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, do := range []func(context.Context){f.Renew, f.Ask} {
		wg.Go(func() {
			t := time.NewTicker(fence.RenewEvery)
			defer t.Stop()
			for ctx.Err() == nil {
				do(ctx)
				select {
				case <-ctx.Done():
				case <-t.C:
				}
			}
		})
	}
	wg.Wait()
}

// MayOpen says whether the watchdog device may be opened now, and the timeout
// it must then get: 0 leaves it to the caller. Opening a device that runs is
// like feeding it.
func (f *Fence) MayOpen() (time.Duration, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.st.Bound {
		return 0, true
	}
	// Released: it does not run. Better late than not at all.
	return f.st.Timeout, f.st.Released || f.evidence(f.cfg.Now())
}

// Opened says that the watchdog runs. A timeout of 0 means that nothing can be
// promised about it.
func (f *Fence) Opened(timeout time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.timeout = timeout
	if f.st.Released {
		st := f.st
		st.Released = false
		if err := f.save(st); err != nil {
			f.cfg.Log.Error(err, "Cannot keep that the watchdog runs")
		}
	}
}

// MayFeed says whether the watchdog may be fed now.
func (f *Fence) MayFeed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.st.Bound || f.evidence(f.cfg.Now())
}

// evidence reports whether the controller cannot hold this node for dead: the
// Lease was renewed, or more than half of every group that the Lease may name
// has lost the API.
func (f *Fence) evidence(now time.Time) bool {
	fresh := func(t time.Time) bool { return !t.IsZero() && now.Sub(t) <= fence.FreshFor }
	if fresh(f.began) {
		return true
	}
	for _, g := range f.st.Groups {
		n := 1 // This node.
		for _, w := range g {
			if fresh(f.quiet[w]) {
				n++
			}
		}
		if !fence.Majority(n, g) {
			return false
		}
	}
	return len(f.st.Groups) > 0
}

// Quiet says to other agents whether this one has lost the API.
func (f *Fence) Quiet() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	since := f.started
	if f.answered.After(since) {
		since = f.answered
	}
	return f.cfg.Now().Sub(since) >= fence.QuietFor
}

// Ask asks the witnesses, and those that could become one, whether they have
// lost the API.
func (f *Fence) Ask(ctx context.Context) {
	f.mu.Lock()
	began := f.cfg.Now()
	var ask []mesh.Peer
	add := func(names []string) {
		for _, n := range names {
			if p, ok := f.st.Peers[n]; ok && !slices.Contains(ask, p) {
				ask = append(ask, p)
			}
		}
	}
	for _, g := range f.st.Groups {
		add(g)
	}
	ring := f.ring()
	add(ring[:min(len(ring), fence.MaxWitnesses+spares)])
	f.mu.Unlock()

	answers := f.cfg.Asker.AskQuiet(ctx, ask)

	f.mu.Lock()
	defer f.mu.Unlock()
	for n, quiet := range answers {
		f.heard[n] = began
		if quiet {
			f.quiet[n] = began
		}
	}
	for _, m := range []map[string]time.Time{f.heard, f.quiet} {
		maps.DeleteFunc(m, func(_ string, t time.Time) bool { return began.Sub(t) > fence.FreshFor })
	}
}

// ring is the other nodes in the order of their names, from the own one on, so
// that the nodes do not all choose the same witnesses.
func (f *Fence) ring() []string {
	names := slices.Sorted(maps.Keys(f.st.Peers))
	i, _ := slices.BinarySearch(names, f.cfg.Node)
	return slices.Concat(names[i:], names[:i])
}

// witnesses chooses the group for the next renewal. Those of the last one
// stay while they answer.
func (f *Fence) witnesses(now time.Time) []string {
	ok := func(n string) bool {
		at, ok := f.heard[n]
		return ok && now.Sub(at) <= answeredFor && f.st.Peers[n].Node != ""
	}
	var out []string
	add := func(names []string) {
		for _, n := range names {
			if len(out) < fence.MaxWitnesses && ok(n) && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	if n := len(f.st.Groups); n > 0 {
		add(f.st.Groups[n-1])
	}
	add(f.ring())
	return out[:len(out)/2*2]
}

// next is the Record for the next renewal.
func (f *Fence) next(now time.Time) fence.Record {
	rec := fence.Record{Node: f.cfg.Node, Boot: f.cfg.Boot, Pod: f.cfg.Pod, PodUID: f.cfg.PodUID, Confirmed: f.confirmed}
	if f.timeout == 0 {
		return rec
	}
	w := []string{}
	switch {
	case !f.unsure && !f.began.IsZero():
		w = f.witnesses(now)
	case f.st.Bound && len(f.st.Groups) > 0:
		// Every other group tried would be one more to ask.
		w = f.st.Groups[len(f.st.Groups)-1]
	}
	if len(w) >= fence.MinWitnesses {
		rec.Armed, rec.Timeout, rec.Witnesses = true, f.timeout, w
	}
	return rec
}

// Renew renews the Lease once.
func (f *Fence) Renew(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, renewTimeout)
	defer cancel()
	err := f.renew(ctx, false)
	f.mu.Lock()
	defer f.mu.Unlock()
	if failing := err != nil; failing != f.failing && ctx.Err() == nil {
		f.failing = failing
		if failing {
			f.cfg.Log.Error(err, "Cannot renew the Lease for fencing")
		} else {
			f.cfg.Log.Info("The Lease for fencing is renewed again")
		}
	}
}

func (f *Fence) renew(ctx context.Context, stop bool) error {
	f.renewing.Lock()
	defer f.renewing.Unlock()

	f.mu.Lock()
	began := f.cfg.Now()
	if stop {
		f.timeout = 0
	}
	rec := f.next(began)
	kept := f.st.Bound && f.st.Timeout == rec.Timeout
	if rec.Armed && (!kept || !contains(f.st.Groups, rec.Witnesses)) {
		// Before the API can have it: an agent that starts again must know.
		st := f.st
		st.Bound, st.Timeout = true, rec.Timeout
		st.Groups = append(slices.Clone(st.Groups), rec.Witnesses)
		if err := f.save(st); err != nil {
			// A full disk must not end the renewals: go on with what is kept.
			f.cfg.Log.Error(err, "Cannot keep the new witnesses")
			rec.Armed = kept && len(f.st.Groups) > 0
			rec.Witnesses = nil
			if rec.Armed {
				rec.Witnesses = f.st.Groups[len(f.st.Groups)-1]
			}
		}
	}
	f.unsure = true
	f.mu.Unlock()

	version, err := f.cfg.Leases.Renew(ctx, rec)
	if err != nil {
		return err
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.confirmed, f.began, f.answered, f.unsure = version, began, f.cfg.Now(), false
	st := f.st
	st.Bound, st.Groups, st.Released = rec.Armed, nil, false
	if rec.Armed {
		st.Groups = [][]string{rec.Witnesses}
	}
	if st.Bound == f.st.Bound && len(st.Groups) == len(f.st.Groups) && st.Released == f.st.Released {
		return nil
	}
	if st.Bound != f.st.Bound || !rec.Armed {
		f.cfg.Log.Info("Fencing", "armed", rec.Armed, "witnesses", strings.Join(rec.Witnesses, ","))
	}
	if err := f.save(st); err != nil {
		// What is kept is stricter.
		f.cfg.Log.Error(err, "Cannot keep what the Lease says")
	}
	return nil
}

func contains(groups [][]string, g []string) bool {
	return slices.ContainsFunc(groups, func(o []string) bool { return slices.Equal(o, g) })
}

// MayDisarm says, for an agent that is told to stop, whether it may stop the
// watchdog too. It takes the promise in the Lease back first.
func (f *Fence) MayDisarm() bool {
	f.mu.Lock()
	bound := f.st.Bound
	f.mu.Unlock()
	if !bound {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	err := f.renew(ctx, true)
	if err == nil {
		return true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.st.Bound {
		return true
	}
	// An uninstall takes the agent's rights away before the agent stops. That
	// must not reset the node. The agent's pod is being deleted then, and the
	// controller proves nothing about a node whose agent was deleted. If only
	// the container starts again, the new process opens the watchdog at once
	// (Released), long before the controller's wait is over.
	refused := apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) || apierrors.IsNotFound(err)
	if refused && !f.began.IsZero() && f.cfg.Now().Sub(f.began) <= fence.FreshFor {
		st := f.st
		st.Released = true
		if err := f.save(st); err == nil {
			f.cfg.Log.Info("The API refuses this agent; the watchdog is stopped")
			return true
		}
	}
	f.cfg.Log.Error(err, "The Lease still says that the watchdog runs; it is left running and resets the node "+
		"unless the agent starts again", "timeout", f.st.Timeout)
	return false
}
