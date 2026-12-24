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

package mesh

import (
	"context"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/go-logr/logr"
)

var local = netip.MustParseAddr("127.0.0.1")

const (
	testWait = 100 * time.Millisecond
	peerName = "peer"
)

// listen opens a UDP port on localhost.
func listen(t *testing.T) (*net.UDPConn, uint16) {
	t.Helper()
	conn, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.AddrPortFrom(local, 0)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, conn.LocalAddr().(*net.UDPAddr).AddrPort().Port()
}

// serve runs a Mesh that knows the addresses, and returns its port.
func serve(t *testing.T, known ...netip.Addr) (*Mesh, uint16) {
	t.Helper()
	conn, port := listen(t)
	_ = conn.Close()
	m := &Mesh{Port: port, Log: logr.Discard()}
	m.SetNodes(Peer{Node: "server", Addr: local}, nil, known)
	go m.Serve(t.Context())
	waitListens(t, port)
	return m, port
}

func waitListens(t *testing.T, port uint16) {
	t.Helper()
	// Long enough for a second try of the server, 5 seconds later: the probe
	// can hold the port just when it starts.
	for range 1500 {
		time.Sleep(10 * time.Millisecond)
		probe, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.AddrPortFrom(local, port)))
		if err != nil {
			return // Taken: it listens.
		}
		_ = probe.Close()
	}
	t.Fatal("the server does not listen")
}

// relay answers as an agent does, but loses packets larger than limit.
func relay(t *testing.T, limit int) uint16 {
	t.Helper()
	conn, port := listen(t)
	go func() {
		buf := make([]byte, maxPacket)
		for {
			n, from, err := conn.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			if id, ok := parse(buf[:n], kindAsk); ok && n <= limit {
				_, _ = conn.WriteToUDPAddrPort(packet(kindAnswer, id, answerSize, n), from)
			}
		}
	}()
	return port
}

func testOne(t *testing.T, port uint16, addr netip.Addr, mtus ...int) Result {
	t.Helper()
	m := &Mesh{Port: port, wait: testWait, mtu: func(*net.UDPConn) int {
		mtu := mtus[0]
		if len(mtus) > 1 {
			mtus = mtus[1:]
		}
		return mtu
	}}
	// Nobody listens on TCP port 1.
	m.SetNodes(Peer{Node: "me", Addr: local}, []Peer{{Node: peerName, Addr: addr, KubeletPort: 1}}, []netip.Addr{addr})
	got, ok := m.Test(t.Context())
	if !ok || len(got) != 1 {
		t.Fatalf("got %v, %t", got, ok)
	}
	return got[0]
}

func TestWayToAPeer(t *testing.T) {
	_, port := serve(t, local)
	if r := testOne(t, port, local, 1500); r.State != StateOK || r.MTU != 1500 || r.PathMTU != 1500 {
		t.Errorf("a good way: %+v", r)
	}
	if r := testOne(t, port, local, 0); r.State != StateOK || r.MTU != 0 {
		t.Errorf("without a known MTU: %+v", r)
	}
	// 1400 bytes with the IPv4 and UDP headers.
	small := relay(t, 1400-28)
	if r := testOne(t, small, local, 1500); r.State != StateMTU || r.MTU != 1500 || r.PathMTU != 1400 {
		t.Errorf("large packets are lost: %+v", r)
	}
	// A router tells the kernel after the first packet: no fault.
	if r := testOne(t, small, local, 1500, 1400); r.State != StateOK || r.MTU != 1400 || r.PathMTU != 1400 {
		t.Errorf("a router names the smaller size: %+v", r)
	}
	if r := testOne(t, relay(t, minPacket), local, 1500); r.State != StateMTU || r.PathMTU != minPacket+28 {
		t.Errorf("only the smallest packets arrive: %+v", r)
	}
}

func TestSilentPeer(t *testing.T) {
	// The node is there, as the refused TCP connection shows, but the agent
	// says nothing (a firewall, or a hung agent).
	_, quiet := listen(t)
	if r := testOne(t, quiet, local, 1500); r.State != StateNoAgent {
		t.Errorf("a silent agent on a node that answers: %+v", r)
	}
	conn, closed := listen(t)
	_ = conn.Close()
	if r := testOne(t, closed, local, 1500); r.State != StateNoAgent {
		t.Errorf("a node without an agent: %+v", r)
	}
	// An address for documentation: nothing comes back.
	gone := netip.MustParseAddr("192.0.2.1")
	if r := testOne(t, quiet, gone, 1500); r.State != StateSilent || r.Heard {
		t.Errorf("a node that is gone: %+v", r)
	}
	m := &Mesh{Port: quiet, wait: testWait}
	m.SetNodes(Peer{Node: "me", Addr: local}, []Peer{{Node: peerName, Addr: gone, KubeletPort: 1}}, []netip.Addr{gone})
	m.hears(gone, time.Now().Add(-time.Minute))
	if got, _ := m.Test(t.Context()); got[0].State != StateSilent || !got[0].Heard {
		t.Errorf("a node whose own packets arrive: %+v", got)
	}
	m.at = time.Time{}
	m.hears(gone, time.Now().Add(-2*heardFor))
	if got, _ := m.Test(t.Context()); got[0].Heard {
		t.Errorf("a node last heard long ago: %+v", got)
	}
}

func TestAnswersNodesOnly(t *testing.T) {
	ask := func(port uint16, b []byte) int {
		t.Helper()
		conn, err := net.Dial("udp", netip.AddrPortFrom(local, port).String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		if _, err := conn.Write(b); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(testWait))
		n, _ := conn.Read(make([]byte, maxPacket))
		return n
	}
	good := packet(kindAsk, 7, minPacket, 0)
	m, port := serve(t, local)
	if n := ask(port, good); n != answerSize || n > len(good) {
		t.Errorf("the answer has %d bytes; want %d, not more than the question", n, answerSize)
	}
	if !m.heardLately(local, time.Now()) {
		t.Error("the sender was not noted")
	}
	other := append([]byte{}, good...)
	other[7]++ // Another version.
	for name, b := range map[string][]byte{
		"too small":        packet(kindAsk, 7, minPacket-1, 0),
		"an answer":        packet(kindAnswer, 7, minPacket, 0),
		"another version":  other,
		"not our protocol": make([]byte, 100),
		"empty":            {},
	} {
		if n := ask(port, b); n != 0 {
			t.Errorf("%s: answered with %d bytes", name, n)
		}
	}
	stranger, port := serve(t, netip.MustParseAddr("10.0.0.1"))
	if n := ask(port, good); n != 0 {
		t.Errorf("answered a stranger with %d bytes", n)
	}
	if stranger.heardLately(local, time.Now()) {
		t.Error("a stranger was noted")
	}
}

func TestSetNodes(t *testing.T) {
	var peers []Peer
	for i := range 120 {
		if i != 100 {
			peers = append(peers, Peer{Node: fmt.Sprintf("n%03d", i)})
		}
	}
	m := &Mesh{}
	m.SetNodes(Peer{Node: "n100"}, peers, nil)
	_, got := m.nodes()
	// The ones after it, then from the start.
	if len(got) != MaxPeers || got[0].Node != "n101" || got[18].Node != "n119" || got[19].Node != "n000" {
		t.Errorf("%d peers: %v", len(got), got)
	}
	// A node that left is forgotten.
	m.SetNodes(Peer{Node: "me"}, nil, []netip.Addr{local})
	m.hears(local, time.Now())
	m.SetNodes(Peer{Node: "me"}, nil, nil)
	if m.heardLately(local, time.Now()) {
		t.Error("a node that left still counts as heard")
	}
}

func TestNothingToTest(t *testing.T) {
	if _, ok := (&Mesh{}).Test(t.Context()); ok {
		t.Error("a result before the nodes are known")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	m := &Mesh{Port: 1, wait: testWait}
	m.SetNodes(Peer{Node: "me", Addr: local}, []Peer{{Node: peerName, Addr: local, KubeletPort: 1}}, nil)
	if _, ok := m.Test(ctx); ok || m.last != nil {
		t.Error("a test that was cut short gave a result")
	}
	// One node alone: a result without peers.
	m.SetNodes(Peer{Node: "me", Addr: local}, nil, nil)
	if got, ok := m.Test(t.Context()); !ok || len(got) != 0 {
		t.Errorf("one node alone: %v, %t", got, ok)
	}
}

// serveQuiet runs an agent that knows the addresses and has lost the API.
func serveQuiet(t *testing.T, m *Mesh, set func(m *Mesh)) uint16 {
	t.Helper()
	conn, port := listen(t)
	_ = conn.Close()
	m.Port, m.Log = port, logr.Discard()
	set(m)
	go m.Serve(t.Context())
	waitListens(t, port)
	return port
}

func TestQuiet(t *testing.T) {
	server := Peer{Node: "server", Addr: local}
	yes, no := func() bool { return true }, func() bool { return false }
	nodes := func(known ...netip.Addr) func(*Mesh) { return func(m *Mesh) { m.SetNodes(server, nil, known) } }
	for name, tc := range map[string]struct {
		quiet func() bool
		set   func(*Mesh)
		ask   string
		want  map[string]bool
	}{
		"has lost the API": {yes, nodes(local), server.Node, map[string]bool{server.Node: true}},
		"has the API":      {no, nodes(local), server.Node, map[string]bool{server.Node: false}},
		"a node that knows its peers only from its last run": {yes,
			func(m *Mesh) { m.Seed(server, []netip.Addr{local}) }, server.Node, map[string]bool{server.Node: true}},
		"another node has the address now": {yes, nodes(local), "old", map[string]bool{}},
		"an address that is no node's":     {yes, nodes(), server.Node, map[string]bool{}},
		"an agent without fencing":         {nil, nodes(local), server.Node, map[string]bool{}},
	} {
		t.Run(name, func(t *testing.T) {
			m := &Mesh{Port: serveQuiet(t, &Mesh{Quiet: tc.quiet}, tc.set), wait: testWait}
			got := m.AskQuiet(t.Context(), []Peer{{Node: tc.ask, Addr: local}})
			if !maps.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSeedDoesNotReplaceNodes(t *testing.T) {
	m := &Mesh{}
	m.SetNodes(Peer{Node: "now", Addr: local}, nil, []netip.Addr{local})
	m.Seed(Peer{Node: "before", Addr: local}, nil)
	if got := m.serveAs().Node; got != "now" || !m.known[local] {
		t.Errorf("serves as %s, knows %v", got, m.known)
	}
}
