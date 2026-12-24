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
	"flag"
	"fmt"
	"math/rand/v2"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/go-logr/logr"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/mnorrsken/kur8io/internal/agent/mesh"
	"github.com/mnorrsken/kur8io/internal/fence"
)

// The simulation runs the real agents and the real tracker on a cluster of
// made-up machines, API server and network, one second at a time.

var simRuns = flag.Int("sim-runs", 60, "how many random clusters TestSimulation tries")

const (
	second = time.Second
	// deletedPod is the UID of a pod that is being deleted.
	deletedPod = "deleted"
)

var simStart = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

type simNode struct {
	name string
	// on is false while the machine is off or starts.
	on     bool
	boot   int
	onAt   time.Time
	podUID types.UID
	dir    string

	agent *Fence
	// startAt is when a stopped agent starts again; zero for never.
	startAt time.Time
	phase   time.Duration

	// The watchdog device, which outlives the agent.
	armed   bool
	fed     time.Time
	timeout time.Duration
	open    bool
	// feedAt is a feeding that was decided and is not done yet: a stall.
	feedAt time.Time

	// What the network does.
	api, refused, flaky bool
	// unanswered: what the node writes arrives, the answers do not.
	unanswered bool
	side       int

	// status is the boot that the kubelet last reported.
	status int
	resets int
}

type sim struct {
	t       *testing.T
	rnd     *rand.Rand
	now     time.Time
	clock   *clocktesting.FakePassiveClock
	nodes   []*simNode
	timeout time.Duration
	apiUp   bool

	version int
	leases  map[string]*coordinationv1.Lease
	pods    map[string]types.UID
	late    []lateWrite
	tracker *fence.Tracker
	deaf    time.Time
	log     []string
	proofs  int
	// uninstall leaves deleted pods to the test.
	uninstall bool
}

type lateWrite struct {
	at      time.Time
	name    string
	version string
	rec     fence.Record
}

func newSim(t *testing.T, seed uint64, nodes int, timeout time.Duration) *sim {
	s := &sim{t: t, rnd: rand.New(rand.NewPCG(seed, 1)), now: simStart, timeout: timeout, apiUp: true,
		clock: clocktesting.NewFakePassiveClock(simStart), leases: map[string]*coordinationv1.Lease{}, pods: map[string]types.UID{}}
	s.newTracker()
	for i := range nodes {
		n := &simNode{name: fmt.Sprintf("n%d", i), on: true, boot: 1, status: 1, api: true, dir: t.TempDir(),
			phase: time.Duration(s.rnd.IntN(10)) * second, startAt: s.now}
		s.nodes = append(s.nodes, n)
		s.newPod(n)
	}
	return s
}

func (s *sim) newTracker() {
	s.tracker = &fence.Tracker{Reader: simReader{s: s}, Clock: s.clock}
}

func (s *sim) note(format string, args ...any) {
	s.log = append(s.log, fmt.Sprintf("%6s ", s.now.Sub(simStart))+fmt.Sprintf(format, args...))
}

func (s *sim) newPod(n *simNode) {
	s.version++
	n.podUID = types.UID("pod-" + strconv.Itoa(s.version))
	s.pods["agent-"+n.name] = n.podUID
}

// simReader reads pods for the tracker.
type simReader struct {
	client.Reader
	s *sim
}

func (r simReader) Get(_ context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	uid, ok := r.s.pods[key.Name]
	if !ok {
		return apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, key.Name)
	}
	obj.SetUID(uid)
	return nil
}

// simLeases is the API as one agent sees it.
type simLeases struct {
	s *sim
	n *simNode
}

func (l simLeases) Renew(_ context.Context, rec fence.Record) (string, error) {
	s, n := l.s, l.n
	if !s.apiUp || !n.api {
		return "", errors.New("no way to the API")
	}
	if n.refused {
		return "", apierrors.NewForbidden(schema.GroupResource{Resource: "leases"}, rec.Node, errors.New("refused"))
	}
	version := ""
	if cur := s.leases[rec.Node]; cur != nil {
		version = cur.ResourceVersion
	}
	if n.flaky {
		switch s.rnd.IntN(6) {
		case 0:
			return "", errors.New("lost")
		case 1:
			_, _ = s.write(rec, version)
			return "", errors.New("the answer is lost")
		case 2:
			s.late = append(s.late, lateWrite{at: s.now.Add(time.Duration(s.rnd.IntN(90)) * second), name: rec.Node, version: version, rec: rec})
			return "", errors.New("late")
		}
	}
	if n.unanswered {
		_, _ = s.write(rec, version)
		return "", errors.New("no answer")
	}
	return s.write(rec, version)
}

// write does what the API server does with an update of that version.
func (s *sim) write(rec fence.Record, version string) (string, error) {
	cur := s.leases[rec.Node]
	if cur == nil {
		cur = &coordinationv1.Lease{Name: fence.LeaseName(rec.Node), UID: types.UID(rec.Node)}
	}
	if cur.ResourceVersion != version {
		return "", errors.New("conflict")
	}
	next := cur.DeepCopy()
	rec.Apply(next, s.now)
	s.version++
	next.ResourceVersion = strconv.Itoa(s.version)
	s.leases[rec.Node] = next
	return next.ResourceVersion, nil
}

// simMesh is the network between the nodes as one agent sees it.
type simMesh struct {
	s *sim
	n *simNode
}

func (m simMesh) AskQuiet(_ context.Context, peers []mesh.Peer) map[string]bool {
	out := map[string]bool{}
	for _, o := range m.s.nodes {
		asked := slices.ContainsFunc(peers, func(p mesh.Peer) bool { return p.Node == o.name })
		if asked && o.on && o.agent != nil && o.side == m.n.side && (!m.n.flaky || m.s.rnd.IntN(3) > 0) {
			out[o.name] = o.agent.Quiet()
		}
	}
	return out
}

func (s *sim) startAgent(n *simNode) {
	f, err := New(Config{Node: n.name, Pod: "agent-" + n.name, PodUID: n.podUID, Boot: strconv.Itoa(n.boot), StateDir: n.dir,
		Leases: simLeases{s, n}, Asker: simMesh{s, n}, Log: logr.Discard(), Now: func() time.Time { return s.now }})
	if err != nil {
		s.t.Fatal(err)
	}
	n.agent, n.startAt, n.open, n.feedAt = f, time.Time{}, false, time.Time{}
}

// stopAgent ends the agent's process: killed, or told to stop.
func (s *sim) stopAgent(n *simNode, orderly bool) {
	if n.agent == nil {
		return
	}
	if orderly && n.open && n.agent.MayDisarm() {
		n.armed = false
	}
	n.agent = nil
}

func (s *sim) powerOff(n *simNode, back time.Duration) {
	n.on, n.agent, n.armed, n.open, n.startAt, n.onAt = false, nil, false, false, time.Time{}, time.Time{}
	if back > 0 {
		n.onAt = s.now.Add(back)
	}
}

func (s *sim) tick() {
	s.now = s.now.Add(second)
	s.clock.SetTime(s.now)
	s.late = slices.DeleteFunc(s.late, func(w lateWrite) bool {
		if w.at.After(s.now) {
			return false
		}
		if cur := s.leases[w.name]; (cur == nil && w.version == "") || (cur != nil && cur.ResourceVersion == w.version) {
			_, _ = s.write(w.rec, w.version)
		}
		return true
	})
	since := s.now.Sub(simStart)
	for _, n := range s.nodes {
		if n.armed && s.now.Sub(n.fed) >= n.timeout {
			s.note("%s is reset by its watchdog", n.name)
			n.resets++
			s.powerOff(n, 40*second)
		}
		if !n.on && !n.onAt.IsZero() && !s.now.Before(n.onAt) {
			n.on, n.boot, n.startAt = true, n.boot+1, s.now.Add(10*second)
		}
		if !n.on {
			continue
		}
		reaches := s.apiUp && n.api
		if reaches {
			n.status = n.boot
			if s.pods["agent-"+n.name] == deletedPod && !s.uninstall {
				s.stopAgent(n, true)
				delete(s.pods, "agent-"+n.name)
			}
			if s.pods["agent-"+n.name] == "" && n.agent == nil {
				s.newPod(n)
				n.startAt = s.now.Add(5 * second)
			}
		}
		if n.agent == nil && !n.startAt.IsZero() && !s.now.Before(n.startAt) {
			s.startAgent(n)
		}
		if n.agent != nil {
			s.runAgent(n, since, reaches)
		}
	}
	s.control(since)
}

// runAgent is one second of an agent: its loops for the Lease and for the
// watchdog.
func (s *sim) runAgent(n *simNode, since time.Duration, reaches bool) {
	ctx := context.Background()
	if (since+n.phase)%fence.RenewEvery == 0 {
		if reaches {
			var peers []mesh.Peer
			for i, o := range s.nodes {
				if o != n {
					peers = append(peers, mesh.Peer{Node: o.name, Addr: netip.AddrFrom4([4]byte{10, 0, 0, byte(i)})})
				}
			}
			n.agent.SetNodes(mesh.Peer{Node: n.name}, peers, nil)
		}
		n.agent.Renew(ctx)
		n.agent.Ask(ctx)
	}
	if !n.feedAt.IsZero() && !s.now.Before(n.feedAt) {
		n.fed, n.feedAt = s.now, time.Time{}
	}
	if !n.open {
		if t, ok := n.agent.MayOpen(); ok {
			if t == 0 {
				t = s.timeout
			}
			n.open, n.armed, n.fed, n.timeout = true, true, s.now, t
			n.agent.Opened(t)
		}
	} else if since%(n.timeout/10) == 0 && n.agent.MayFeed() {
		n.fed = s.now
		if s.rnd.IntN(200) == 0 {
			n.feedAt = s.now.Add(time.Duration(s.rnd.IntN(45)) * second)
		}
	}
}

// control is the controller, and the check of what must stay true.
func (s *sim) control(since time.Duration) {
	if !s.apiUp || s.now.Before(s.deaf) {
		return
	}
	if since%fence.PollEvery == 0 {
		leases := make([]coordinationv1.Lease, 0, len(s.leases))
		for _, l := range s.leases {
			leases = append(leases, *l)
		}
		s.tracker.Observe(leases, s.now, s.now)
	}
	for _, n := range s.nodes {
		p := s.tracker.Prove(context.Background(), &corev1.Node{Name: n.name,
			Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{BootID: strconv.Itoa(n.status)}}})
		if !p.Dead {
			continue
		}
		s.proofs++
		if n.on && strconv.Itoa(n.boot) == p.Record.Boot {
			for _, l := range s.log {
				s.t.Log(l)
			}
			s.t.Fatalf("%s: %s is held for dead and runs: %s", s.now.Sub(simStart), n.name, p.Why)
		}
	}
}

func (s *sim) run(d time.Duration) {
	for range int(d / second) {
		s.tick()
	}
}

func (s *sim) resets() (sum int) {
	for _, n := range s.nodes {
		sum += n.resets
	}
	return sum
}

// disturb does one random bad or good thing.
func (s *sim) disturb() {
	n := s.nodes[s.rnd.IntN(len(s.nodes))]
	switch s.rnd.IntN(17) {
	case 0:
		n.api = false
	case 1, 2:
		n.api, n.refused, n.flaky, n.unanswered, n.side = true, false, false, false, 0
	case 3:
		s.apiUp = false
	case 4, 5:
		s.apiUp = true
	case 6:
		for _, o := range s.nodes {
			o.side = s.rnd.IntN(2)
		}
	case 7:
		n.side = 2 + s.rnd.IntN(3)
	case 8:
		for _, o := range s.nodes {
			o.api, o.refused, o.unanswered, o.side = true, false, false, 0
		}
	case 9:
		n.flaky = !n.flaky
	case 10:
		// The kubelet starts the container again.
		s.stopAgent(n, s.rnd.IntN(2) == 0)
		if n.on {
			n.startAt = s.now.Add(time.Duration(1+s.rnd.IntN(60)) * second)
		}
	case 11:
		// The pod is deleted: the kubelet stops it if it hears of that.
		delete(s.pods, "agent-"+n.name)
		if s.apiUp && n.api {
			s.stopAgent(n, true)
		} else {
			s.pods["agent-"+n.name] = deletedPod
		}
	case 12:
		s.powerOff(n, time.Duration(s.rnd.IntN(3))*10*time.Minute)
	case 13:
		n.api, n.side = false, 9
	case 14:
		s.newTracker()
	case 15:
		s.deaf = s.now.Add(time.Duration(s.rnd.IntN(90)) * second)
	case 16:
		n.unanswered = true
	}
	s.note("%s api=%t refused=%t flaky=%t side=%d on=%t agent=%t, api up=%t", n.name, n.api, n.refused, n.flaky, n.side, n.on, n.agent != nil, s.apiUp)
}

// Whatever happens, a node that runs is never held for dead.
func TestSimulation(t *testing.T) {
	proofs, resets := 0, 0
	base := uint64(1)
	if v, err := strconv.ParseUint(os.Getenv("SIM_SEED"), 10, 64); err == nil {
		base = v
	}
	for i := range *simRuns {
		seed := base + uint64(i)
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 2))
			s := newSim(t, seed, 3+r.IntN(5), []time.Duration{30 * second, time.Minute, 5 * time.Minute}[r.IntN(3)])
			s.run(2 * time.Minute)
			for range 40 {
				s.disturb()
				s.run(time.Duration(r.IntN(600)) * second)
			}
			proofs += s.proofs
			resets += s.resets()
		})
	}
	t.Logf("%d proofs, %d resets", proofs, resets)
	// Else it proves nothing.
	if proofs == 0 || resets == 0 {
		t.Fatalf("%d proofs, %d resets", proofs, resets)
	}
}

func armedNodes(s *sim) (n int) {
	for _, l := range s.leases {
		if r, err := fence.Read(l); err == nil && r.Armed {
			n++
		}
	}
	return n
}

// An outage of the API for everybody resets nobody, also when agents start
// again during it and when nodes come back one by one.
func TestOutageResetsNobody(t *testing.T) {
	for _, nodes := range []int{3, 4, 5, 12} {
		for _, timeout := range []time.Duration{30 * second, time.Minute, 5 * time.Minute} {
			t.Run(fmt.Sprintf("%d nodes, %s", nodes, timeout), func(t *testing.T) {
				s := newSim(t, 7, nodes, timeout)
				s.run(3 * time.Minute)
				if got := armedNodes(s); got != nodes {
					t.Fatalf("%d of %d nodes are armed", got, nodes)
				}
				s.apiUp = false
				s.run(20 * time.Minute)
				// One control-plane node is off all the time.
				if nodes > 3 {
					s.powerOff(s.nodes[0], 0)
				}
				s.run(20 * time.Minute)
				s.stopAgent(s.nodes[1], false)
				s.nodes[1].startAt = s.now.Add(10 * second)
				s.run(20 * time.Minute)
				for _, n := range s.nodes {
					n.api = false
				}
				s.apiUp = true
				for _, n := range s.nodes {
					n.api = true
					s.run(5 * second)
				}
				s.run(20 * time.Minute)
				if s.resets() != 0 {
					t.Fatalf("%d nodes were reset", s.resets())
				}
			})
		}
	}
}

// A node that is cut off is reset, and then held for dead, in the time that
// the documentation gives.
func TestCutOffNode(t *testing.T) {
	for _, timeout := range []time.Duration{30 * second, 5 * time.Minute, fence.MaxTimeout} {
		s := newSim(t, 3, 3, timeout)
		s.run(3 * time.Minute)
		n := s.nodes[1]
		n.api, n.side = false, 1
		s.run(fence.FreshFor + timeout + timeout/10 + 10*second)
		if n.resets != 1 {
			t.Fatalf("%s: reset %d times", timeout, n.resets)
		}
		if s.proofs != 0 {
			t.Fatalf("%s: held for dead too early", timeout)
		}
		s.run(fence.WaitFor(timeout) - fence.FreshFor - timeout)
		if s.proofs == 0 {
			t.Fatalf("%s: never held for dead", timeout)
		}
		// Still cut off, it runs on: its new boot promises nothing.
		s.run(time.Hour)
		if n.resets != 1 || s.resets() != 1 {
			t.Fatalf("%s: reset %d times, all nodes %d times", timeout, n.resets, s.resets())
		}
	}
}

// An uninstall takes the rights of the agents away and then stops them.
func TestUninstallResetsNobody(t *testing.T) {
	for _, after := range []time.Duration{0, 8 * second, 40 * second} {
		s := newSim(t, 5, 5, time.Minute)
		s.run(3 * time.Minute)
		s.uninstall = true
		for _, n := range s.nodes {
			n.refused = true
			s.pods["agent-"+n.name] = deletedPod
		}
		s.run(after)
		for _, n := range s.nodes {
			s.stopAgent(n, true)
		}
		s.run(time.Hour)
		if s.resets() != 0 || s.proofs != 0 {
			t.Fatalf("after %s: %d nodes were reset, %d proofs", after, s.resets(), s.proofs)
		}
	}
}

// An agent that is refused, stops and starts again in the same pod must not
// leave the node without the watchdog that its Lease promises.
func TestRefusedThenRestarted(t *testing.T) {
	s := newSim(t, 6, 3, time.Minute)
	s.run(3 * time.Minute)
	n := s.nodes[0]
	n.refused = true
	s.run(20 * second)
	s.stopAgent(n, true)
	if n.armed {
		t.Fatal("the watchdog was not stopped")
	}
	n.startAt = s.now.Add(30 * second)
	n.side = 1
	s.run(time.Hour)
	if n.resets != 1 {
		t.Fatalf("reset %d times", n.resets)
	}
}

// neverDead runs on for two hours; control fails the test when a node that
// runs is held for dead.
func neverDead(t *testing.T, s *sim, resets int) {
	t.Helper()
	s.run(2 * time.Hour)
	if s.resets() != resets || s.proofs != 0 {
		t.Fatalf("%d resets, %d proofs; want %d and none", s.resets(), s.proofs, resets)
	}
}

// Witnesses whose renewals arrive but are not answered say that they have lost
// the API, so the controller must not count them as renewing.
func TestUnansweredWitnesses(t *testing.T) {
	s := newSim(t, 8, 3, time.Minute)
	s.run(3 * time.Minute)
	s.nodes[0].api = false
	s.nodes[1].unanswered, s.nodes[2].unanswered = true, true
	neverDead(t, s, 0)
}

// The Lease of an earlier boot says nothing about this one.
func TestRebootedWithoutAgent(t *testing.T) {
	s := newSim(t, 9, 3, time.Minute)
	s.run(3 * time.Minute)
	n := s.nodes[0]
	s.powerOff(n, time.Minute)
	s.run(65 * second)
	n.startAt = time.Time{}
	s.run(time.Minute)
	n.api, n.side = false, 1
	neverDead(t, s, 0)
}

// The pod of one agent is deleted while the API refuses it: it stops the
// watchdog, although the Lease says otherwise.
func TestDeletedPod(t *testing.T) {
	s := newSim(t, 10, 3, time.Minute)
	s.run(3 * time.Minute)
	s.uninstall = true
	n := s.nodes[0]
	n.refused = true
	s.pods["agent-"+n.name] = deletedPod
	s.run(5 * second)
	s.stopAgent(n, true)
	n.api, n.side = false, 1
	neverDead(t, s, 0)
}

// An agent that is told to stop while the API is away leaves the watchdog
// running: the Lease still says that it does.
func TestStopWithoutAPI(t *testing.T) {
	s := newSim(t, 11, 3, time.Minute)
	s.run(3 * time.Minute)
	n := s.nodes[0]
	n.api, n.side = false, 1
	s.stopAgent(n, true)
	s.run(2 * time.Minute)
	if n.resets != 1 {
		t.Fatalf("reset %d times", n.resets)
	}
}
