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

// Package mesh lets the node agents test the network between their nodes.
// Every agent answers small UDP packets on its node's own address, and sends
// such packets, small and as large as its link allows, to the agents of the
// other nodes. It needs no pod network, no Service and no DNS.
//
// The listener is no use to anyone else: it takes packets of the cluster's
// nodes only, does nothing but answer, and an answer is never larger than
// the packet it is for.
package mesh

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/go-logr/logr"
)

const (
	// MaxPeers is how many nodes one agent tests: the ones after its own in
	// the order of names. So every node is tested by as many others.
	MaxPeers = 50

	// minPacket is the payload of a small packet. An answer fits in it.
	minPacket = 64
	// maxPacket is the largest IP packet sent, a jumbo frame's.
	maxPacket = 9000

	headerSize = 20
	answerSize = headerSize + 4

	kindAsk    = 1
	kindAnswer = 2
	// The same for the question whether the agent has lost the API, for
	// fencing. After the header the question has the name that the asker knows
	// the node by, as a hash, and the answer one byte.
	kindAskQuiet    = 3
	kindAnswerQuiet = 4

	// tries is how often a packet is sent before it counts as lost.
	tries = 3
	// freshFor is how long a result is given out again: several checks read
	// the same one.
	freshFor = 30 * time.Second
	// heardFor is how long a node counts as heard after its last packet.
	// The agents test each other every minute.
	heardFor = 3 * time.Minute
)

// magic starts every packet; the last byte is the version.
var magic = [8]byte{'k', 'u', 'r', '8', 'i', 'o', 'm', 1}

// Peer is another node.
type Peer struct {
	Node string
	Addr netip.Addr
	// KubeletPort tells a node that is gone from one without an agent.
	KubeletPort uint16
}

// State of the way to a peer.
type State string

const (
	// StateOK: packets of every size get there and back.
	StateOK State = "ok"
	// StateSilent: nothing comes back, neither from the agent nor from the
	// kubelet's port.
	StateSilent State = "silent"
	// StateNoAgent: the node is there, but no agent answers: it does not
	// run, or a firewall drops the packets to its port.
	StateNoAgent State = "noAgent"
	// StateMTU: small packets arrive, but ones as large as the link allows
	// are lost, and no router said that they are too large.
	StateMTU State = "mtu"
)

// Result is the way to one peer.
type Result struct {
	Peer
	State State
	// Heard says that the peer's own packets arrived here lately. With
	// StateSilent, it is then this node's packets that get lost.
	Heard bool
	// MTU is the packet size this node's link and route allow; 0 when not
	// known.
	MTU int
	// PathMTU is the largest packet that got through, of the sizes tried.
	PathMTU int
}

// Mesh answers other agents and tests the way to them.
type Mesh struct {
	Port uint16
	Log  logr.Logger
	// Quiet says whether this agent has lost the API, for the agents that ask
	// (package fence). Nil gives no answer. Set it before Serve.
	Quiet func() bool

	mu   sync.Mutex
	self Peer
	// server is the node to answer as: self, or the one of Seed.
	server Peer
	peers  []Peer
	known  map[netip.Addr]bool
	heard  map[netip.Addr]time.Time

	// testing is held during a test; last and at are its result.
	testing sync.Mutex
	last    []Result
	at      time.Time

	// For tests: how long to wait for an answer, another port per peer, and
	// what the kernel says about a connection's packet size.
	wait     time.Duration
	peerPort func(Peer) uint16
	mtu      func(*net.UDPConn) int
}

// SetNodes sets the own node and the ones to test. known are the addresses
// of all nodes, whose packets are answered.
func (m *Mesh) SetNodes(self Peer, peers []Peer, known []netip.Addr) {
	byName := func(a, b Peer) int { return cmp.Compare(a.Node, b.Node) }
	peers = slices.Clone(peers)
	slices.SortFunc(peers, byName)
	if len(peers) > MaxPeers {
		i, _ := slices.BinarySearchFunc(peers, self, byName)
		peers = slices.Concat(peers[i:], peers[:i])[:MaxPeers]
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.self, m.server, m.peers = self, self, peers
	m.setKnown(known)
}

// Seed says which node this is and whom to answer until SetNodes does. An
// agent that starts while the API is down knows it from its last run.
func (m *Mesh) Seed(self Peer, known []netip.Addr) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.server.Addr.IsValid() {
		return
	}
	m.server = self
	m.setKnown(known)
}

func (m *Mesh) setKnown(known []netip.Addr) {
	m.known = make(map[netip.Addr]bool, len(known))
	for _, a := range known {
		m.known[a] = true
	}
	for a := range m.heard {
		if !m.known[a] {
			delete(m.heard, a)
		}
	}
}

func (m *Mesh) serveAs() Peer {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.server
}

func (m *Mesh) nodes() (self Peer, peers []Peer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.self, slices.Clone(m.peers)
}

// hears notes a packet of addr. It returns false when addr is not a node.
func (m *Mesh) hears(addr netip.Addr, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.known[addr] {
		return false
	}
	if m.heard == nil {
		m.heard = map[netip.Addr]time.Time{}
	}
	m.heard[addr] = now
	return true
}

func (m *Mesh) heardLately(addr netip.Addr, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.heard[addr]
	return ok && now.Sub(at) < heardFor
}

// Serve answers other agents until ctx ends. It listens on the node's own
// address only, so it waits until that is known, and again when it changes.
func (m *Mesh) Serve(ctx context.Context) {
	logged := ""
	for ctx.Err() == nil {
		if self := m.serveAs(); self.Addr.IsValid() {
			err := m.serveOn(ctx, self.Addr)
			if err != nil && err.Error() != logged {
				logged = err.Error()
				m.Log.Error(err, "Cannot answer the agents of other nodes", "address", self.Addr, "port", m.Port)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func (m *Mesh) serveOn(ctx context.Context, addr netip.Addr) error {
	conn, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.AddrPortFrom(addr, m.Port)))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	buf := make([]byte, maxPacket)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		n, from, err := conn.ReadFromUDPAddrPort(buf)
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, net.ErrClosed):
			return err
		case err != nil:
			// The deadline, or an ICMP error about an earlier answer.
			if m.serveAs().Addr != addr {
				return nil
			}
			continue
		}
		if id, ok := parse(buf[:n], kindAskQuiet); ok {
			m.answerQuiet(conn, from, id, buf[:n])
			continue
		}
		id, ok := parse(buf[:n], kindAsk)
		if !ok || n < minPacket || !m.hears(from.Addr().Unmap(), time.Now()) {
			continue
		}
		_, _ = conn.WriteToUDPAddrPort(packet(kindAnswer, id, answerSize, n), from)
	}
}

// answerQuiet tells another agent whether this one has lost the API. It says
// nothing to one that takes this node for another: an address can move.
func (m *Mesh) answerQuiet(conn *net.UDPConn, from netip.AddrPort, id uint64, b []byte) {
	if m.Quiet == nil || len(b) < minPacket || !m.hears(from.Addr().Unmap(), time.Now()) ||
		binary.BigEndian.Uint64(b[headerSize:]) != nameHash(m.serveAs().Node) {
		return
	}
	a := packet(kindAnswerQuiet, id, answerSize, 0)
	if m.Quiet() {
		a[headerSize] = 1
	}
	_, _ = conn.WriteToUDPAddrPort(a, from)
}

func nameHash(node string) uint64 {
	sum := sha256.Sum256([]byte(node))
	return binary.BigEndian.Uint64(sum[:])
}

// AskQuiet asks the agents of peers whether they have lost the API. Those that
// do not answer are missing in the result.
func (m *Mesh) AskQuiet(ctx context.Context, peers []Peer) map[string]bool {
	var mu sync.Mutex
	var wg sync.WaitGroup
	out := map[string]bool{}
	for _, p := range peers {
		wg.Go(func() {
			quiet, ok := m.askQuiet(ctx, p)
			if !ok {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			out[p.Node] = quiet
		})
	}
	wg.Wait()
	return out
}

func (m *Mesh) askQuiet(ctx context.Context, p Peer) (quiet, ok bool) {
	port := m.Port
	if m.peerPort != nil {
		port = m.peerPort(p)
	}
	d := net.Dialer{}
	if self := m.serveAs(); self.Addr.IsValid() {
		d.LocalAddr = &net.UDPAddr{IP: self.Addr.AsSlice()}
	}
	conn, err := d.DialContext(ctx, "udp", netip.AddrPortFrom(p.Addr, port).String())
	if err != nil {
		return false, false
	}
	defer func() { _ = conn.Close() }()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	buf := make([]byte, minPacket)
	for range tries {
		id := newID()
		b := packet(kindAskQuiet, id, minPacket, 0)
		binary.BigEndian.PutUint64(b[headerSize:], nameHash(p.Node))
		if _, err := conn.Write(b); err != nil {
			continue
		}
		_ = conn.SetReadDeadline(time.Now().Add(cmp.Or(m.wait, 700*time.Millisecond)))
		for {
			n, err := conn.Read(buf)
			if err != nil {
				break
			}
			if got, ok := parse(buf[:n], kindAnswerQuiet); ok && got == id && n >= answerSize {
				return buf[headerSize] == 1, true
			}
		}
	}
	return false, false
}

// newID makes the number that ties an answer to its question. Nobody else can
// guess it.
func newID() uint64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return binary.BigEndian.Uint64(b[:])
}

// packet makes a packet of size bytes. An answer says in got how large the
// packet was that arrived.
func packet(kind byte, id uint64, size, got int) []byte {
	b := make([]byte, size)
	copy(b, magic[:])
	b[8] = kind
	binary.BigEndian.PutUint64(b[12:], id)
	if kind == kindAnswer {
		binary.BigEndian.PutUint32(b[headerSize:], uint32(got)) //nolint:gosec // At most maxPacket.
	}
	return b
}

func parse(b []byte, kind byte) (id uint64, ok bool) {
	if len(b) < headerSize || [8]byte(b[:8]) != magic || b[8] != kind {
		return 0, false
	}
	return binary.BigEndian.Uint64(b[12:]), true
}

// Test tests the way to every peer. The second value is false when there is
// nothing to test yet: the agent has not read the nodes from the API.
func (m *Mesh) Test(ctx context.Context) ([]Result, bool) {
	m.testing.Lock()
	defer m.testing.Unlock()
	if m.last != nil && time.Since(m.at) < freshFor {
		return m.last, true
	}
	self, peers := m.nodes()
	if !self.Addr.IsValid() {
		return nil, false
	}
	out := make([]Result, len(peers))
	var wg sync.WaitGroup
	for i, p := range peers {
		wg.Go(func() { out[i] = m.test(ctx, self.Addr, p) })
	}
	wg.Wait()
	if ctx.Err() != nil {
		// Cut short: what is missing here says nothing about the network.
		return nil, false
	}
	m.last, m.at = out, time.Now()
	return out, true
}

func (m *Mesh) test(ctx context.Context, self netip.Addr, p Peer) Result {
	r := Result{Peer: p}
	port := m.Port
	if m.peerPort != nil {
		port = m.peerPort(p)
	}
	a := &asker{wait: cmp.Or(m.wait, 700*time.Millisecond)}
	d := net.Dialer{LocalAddr: &net.UDPAddr{IP: self.AsSlice()}, Control: dontFragment}
	conn, err := d.DialContext(ctx, "udp", netip.AddrPortFrom(p.Addr, port).String())
	if err == nil {
		defer func() { _ = conn.Close() }()
		defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
		a.conn = conn.(*net.UDPConn)
	}
	answered := false
	for range tries {
		if answered = a.ask(minPacket) == minPacket; answered || a.refused {
			break
		}
	}
	if !answered {
		r.Heard = m.heardLately(p.Addr, time.Now())
		r.State = StateSilent
		if a.refused || kubeletThere(ctx, p, a.wait*3) {
			r.State = StateNoAgent
		}
		return r
	}
	r.State = StateOK
	mtu := m.mtu
	if mtu == nil {
		mtu = pathMTU
	}
	overhead := 28 // IPv4 and UDP headers.
	if p.Addr.Is6() {
		overhead = 48
	}
	if r.MTU = min(mtu(a.conn), maxPacket); r.MTU <= minPacket+overhead {
		return r // Not known.
	}
	for left := tries; left > 0; left-- {
		if a.ask(r.MTU-overhead) == r.MTU-overhead {
			r.PathMTU = r.MTU
			return r
		}
		// A router may have said that the packet is too large for the way.
		// Then everyone who sends learns it too, and nothing is wrong.
		if now := min(mtu(a.conn), maxPacket); now > minPacket+overhead && now < r.MTU {
			r.MTU, left = now, tries+1
		}
	}
	sizes := []int{minPacket}
	for _, s := range commonMTUs {
		if s < r.MTU {
			sizes = append(sizes, s-overhead)
		}
	}
	largest := 0
	for range tries {
		largest = max(largest, a.ask(sizes...))
	}
	if largest == 0 {
		// The way broke during the test; the next one says more.
		r.State, r.Heard = StateSilent, m.heardLately(p.Addr, time.Now())
		return r
	}
	r.State, r.PathMTU = StateMTU, largest+overhead
	return r
}

// commonMTUs are the packet sizes tried to find what does get through:
// Ethernet and jumbo frames with nothing, a VLAN, PPPoE, GRE, VXLAN,
// WireGuard or IPsec around them, and the least IPv6 and IPv4 allow.
var commonMTUs = []int{576, 1000, 1280, 1300, 1350, 1370, 1400, 1420, 1440, 1450, 1460, 1476, 1480, 1492, 1496, 1500,
	4000, 8000, 8900, 8950}

// kubeletThere reports whether the node answers on the kubelet's port, with a
// connection or a refusal.
func kubeletThere(ctx context.Context, p Peer, wait time.Duration) bool {
	d := net.Dialer{Timeout: wait}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(p.Addr.String(), strconv.Itoa(int(p.KubeletPort))))
	if err != nil {
		return errors.Is(err, syscall.ECONNREFUSED)
	}
	_ = conn.Close()
	return true
}

// asker sends packets to one peer.
type asker struct {
	conn    *net.UDPConn
	wait    time.Duration
	refused bool
}

// ask sends one packet of each size and returns the largest that arrived; 0
// when none did. refused is set when the peer's node says that nobody
// listens.
func (a *asker) ask(sizes ...int) int {
	if a.conn == nil {
		return 0
	}
	sent := map[uint64]int{}
	for _, size := range sizes {
		id := newID()
		if _, err := a.conn.Write(packet(kindAsk, id, size, 0)); err != nil {
			a.refused = a.refused || errors.Is(err, syscall.ECONNREFUSED)
			continue
		}
		sent[id] = size
	}
	largest := 0
	buf := make([]byte, minPacket)
	_ = a.conn.SetReadDeadline(time.Now().Add(a.wait))
	for len(sent) > 0 {
		n, err := a.conn.Read(buf)
		if errors.Is(err, syscall.EMSGSIZE) {
			continue // About the packet, not about the answers.
		} else if err != nil {
			a.refused = a.refused || errors.Is(err, syscall.ECONNREFUSED)
			break
		}
		id, ok := parse(buf[:n], kindAnswer)
		size, mine := sent[id]
		if !ok || !mine || n < answerSize || int(binary.BigEndian.Uint32(buf[headerSize:])) != size {
			continue
		}
		delete(sent, id)
		largest = max(largest, size)
	}
	return largest
}
