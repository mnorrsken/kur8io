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
	"fmt"
	"sync"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/clock"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

// Tracker watches the Leases of the node agents, for the controller's leader.
// What it saw is only in memory: a new leader starts to wait anew.
type Tracker struct {
	// Reader reads from the API server, not from a cache.
	Reader    client.Reader
	Namespace string
	Clock     clock.PassiveClock

	mu    sync.Mutex
	nodes map[string]*sight
	// read is when the last read of the Leases began.
	read time.Time
}

// sight is what the Tracker saw of one Lease.
type sight struct {
	uid     types.UID
	version string
	rec     Record
	err     error
	// changed is when a change of the Lease was last seen.
	changed time.Time
	// confirmed is when a new confirmed renewal was last seen, and since is
	// from when on they came without a gap. Zero until the first.
	confirmed, since time.Time
}

// Start reads the Leases until ctx ends. Only the leader runs it.
func (t *Tracker) Start(ctx context.Context) error {
	log := logf.FromContext(ctx).WithName("fence")
	tick := time.NewTicker(PollEvery)
	defer tick.Stop()
	failed := false
	for {
		err := t.poll(ctx)
		if err != nil && !failed && ctx.Err() == nil {
			log.Error(err, "Cannot read the Leases of the node agents")
		}
		failed = err != nil
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func (t *Tracker) poll(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, PollEvery)
	defer cancel()
	began := t.Clock.Now()
	var leases coordinationv1.LeaseList
	if err := t.Reader.List(ctx, &leases, client.InNamespace(t.Namespace), client.HasLabels{Label}); err != nil {
		return fmt.Errorf("listing the Leases of the node agents: %w", err)
	}
	t.Observe(leases.Items, began, t.Clock.Now())
	return nil
}

// Observe takes in the Leases as a read between began and ended returned them.
// Of the two times, each use takes the one that makes the wait longer.
func (t *Tracker) Observe(leases []coordinationv1.Lease, began, ended time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ended.Sub(t.read) > maxPoll {
		// What happened in between is not known. The API may have been down,
		// and then the agents fed their watchdogs.
		t.nodes = nil
	}
	t.read = began
	was := t.nodes
	t.nodes = make(map[string]*sight, len(leases))
	for i := range leases {
		l := &leases[i]
		rec, err := Read(l)
		if l.Name != LeaseName(rec.Node) {
			continue
		}
		s := was[rec.Node]
		switch {
		case s == nil || s.uid != l.UID:
			s = &sight{changed: ended}
		case s.version != l.ResourceVersion:
			s.changed = ended
			if rec.Confirmed != "" && rec.Confirmed != s.rec.Confirmed {
				if s.confirmed.IsZero() || ended.Sub(s.confirmed) > MaxGap {
					s.since = ended
				}
				s.confirmed = began
			}
		}
		s.uid, s.version, s.rec, s.err = l.UID, l.ResourceVersion, rec, err
		t.nodes[rec.Node] = s
	}
}

// Proof is the answer about one node.
type Proof struct {
	// Dead is true when the node's watchdog has reset it.
	Dead bool
	// Never is true when waiting longer does not help.
	Never bool
	// Why says it in words.
	Why string
	// Record is the one that the answer rests on.
	Record Record
}

// Prove says whether the watchdog has reset the node, as just read from the
// API: its boot is compared with the Lease's.
func (t *Tracker) Prove(ctx context.Context, node *corev1.Node) Proof {
	p := t.prove(node)
	if !p.Dead {
		return p
	}
	// An agent that stops for good may have stopped the watchdog too, and one
	// without fencing may have taken its place. That needs its pod deleted,
	// which stays visible: a pod that is there now was there all the time.
	var pod corev1.Pod
	err := t.Reader.Get(ctx, client.ObjectKey{Namespace: t.Namespace, Name: p.Record.Pod}, &pod)
	switch {
	case err != nil && !apierrors.IsNotFound(err):
		return Proof{Why: fmt.Sprintf("reading the pod of its agent: %v", err), Record: p.Record}
	case err != nil || pod.UID != p.Record.PodUID || pod.DeletionTimestamp != nil:
		return Proof{Never: true, Why: "the pod of its agent has been deleted, which may have stopped the watchdog", Record: p.Record}
	}
	return p
}

func (t *Tracker) prove(node *corev1.Node) Proof {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.Clock.Now()
	if t.read.IsZero() || now.Sub(t.read) > maxPoll {
		return Proof{Why: "the Leases of the node agents have not been read lately"}
	}
	s := t.nodes[node.Name]
	if s == nil {
		return Proof{Never: true, Why: "its agent has no Lease: fencing was not on there"}
	}
	p := Proof{Record: s.rec}
	err := s.err
	if err == nil {
		err = s.rec.check(node)
	}
	if err != nil {
		p.Never, p.Why = true, err.Error()
		return p
	}
	wait := WaitFor(s.rec.Timeout)
	if silent := t.read.Sub(s.changed); silent < wait {
		p.Why = fmt.Sprintf("its agent has been silent for %s; its watchdog has reset it for certain after %s",
			max(silent, 0).Round(time.Second), wait)
		return p
	}
	var seen, unseen []string
	for _, w := range s.rec.Witnesses {
		o := t.nodes[w]
		if o != nil && !o.since.IsZero() && now.Sub(o.confirmed) <= MaxGap && t.read.Sub(o.since) >= wait {
			seen = append(seen, w)
		} else {
			unseen = append(unseen, w)
		}
	}
	if !Majority(len(seen), s.rec.Witnesses) {
		p.Why = fmt.Sprintf("only %d of its %d witnesses renewed their Leases all of the last %s (not: %s), so it may have taken "+
			"this for an outage of the API and still run", len(seen), len(s.rec.Witnesses), wait, sorted(unseen))
		return p
	}
	p.Dead = true
	p.Why = fmt.Sprintf("its agent has been silent for %s, its watchdog resets it after %s, and %s saw the API all that time",
		t.read.Sub(s.changed).Round(time.Second), s.rec.Timeout, sorted(seen))
	return p
}
