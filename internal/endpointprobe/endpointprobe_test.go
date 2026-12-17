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

package endpointprobe

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// server answers on UDP and TCP at the same port. answer returns the rcode
// and answer count for a name; drop leaves UDP queries without a reply.
type server struct {
	addr   string
	answer func(name string) (rcode, answers int)
	drop   bool
}

func newServer(t *testing.T, answer func(string) (int, int), drop bool) *server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pc, err := net.ListenPacket("udp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close(); _ = pc.Close() })
	s := &server{addr: ln.Addr().String(), answer: answer, drop: drop}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if !s.drop {
				_, _ = pc.WriteTo(s.reply(buf[:n]), from)
			}
		}
	}()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				var n [2]byte
				if _, err := io.ReadFull(conn, n[:]); err != nil {
					return
				}
				q := make([]byte, binary.BigEndian.Uint16(n[:]))
				if _, err := io.ReadFull(conn, q); err != nil {
					return
				}
				r := s.reply(q)
				_, _ = conn.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(r))), r...))
			}()
		}
	}()
	return s
}

// reply copies the query's header and question, sets QR and the rcode and
// claims the answer count; the records themselves are not read.
func (s *server) reply(q []byte) []byte {
	var labels []string
	for i := 12; i < len(q) && q[i] != 0; i += int(q[i]) + 1 {
		labels = append(labels, string(q[i+1:i+1+int(q[i])]))
	}
	name := strings.Join(labels, ".") + "."
	rcode, answers := s.answer(name)
	r := append([]byte(nil), q...)
	r[2] |= 0x80
	r[3] = byte(rcode)
	binary.BigEndian.PutUint16(r[6:], uint16(answers))
	return r
}

const clusterName = "kubernetes.default.svc.cluster.local."

func TestDNS(t *testing.T) {
	answer := func(name string) (int, int) {
		switch name {
		case clusterName:
			return 0, 1
		case ".":
			return 0, 0
		case "down.example.":
			return 2, 0
		}
		return 3, 0
	}
	names := []string{clusterName, "down.example.", "."}
	for _, udp := range []bool{true, false} {
		s := newServer(t, answer, false)
		r := DNS(context.Background(), s.addr, udp, names, time.Second)
		if r["reachable"] != true || r["ok"] != false {
			t.Fatalf("udp=%v: %v", udp, r)
		}
		ls := r["lookups"].([]any)
		want := []struct {
			rcode string
			ok    bool
		}{{"NOERROR", true}, {"SERVFAIL", false}, {"NOERROR", false}}
		for i, w := range want {
			l := ls[i].(map[string]any)
			if l["answered"] != true || l["rcode"] != w.rcode || l["ok"] != w.ok {
				t.Errorf("udp=%v %s: %v", udp, names[i], l)
			}
		}
		if !strings.Contains(r["error"].(string), "down.example.: SERVFAIL") {
			t.Errorf("error = %q", r["error"])
		}
	}
}

// A server that takes the connection but sends no DNS reply: reachable,
// not answered.
func TestDNSNoReply(t *testing.T) {
	s := newServer(t, func(string) (int, int) { return 0, 1 }, true)
	r := DNS(context.Background(), s.addr, true, []string{clusterName}, 200*time.Millisecond)
	l := r["lookups"].([]any)[0].(map[string]any)
	if r["reachable"] != true || l["answered"] != false || l["rcode"] != "" {
		t.Fatalf("%v", r)
	}
	if !strings.Contains(l["error"].(string), "no reply before the timeout") {
		t.Fatalf("error = %q", l["error"])
	}
}

// Nothing listens: neither reachable nor answered.
func TestDNSNothingListens(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	r := DNS(context.Background(), addr, false, []string{"."}, 200*time.Millisecond)
	l := r["lookups"].([]any)[0].(map[string]any)
	if r["reachable"] != false || l["answered"] != false || !strings.HasPrefix(r["error"].(string), "tcp connect") {
		t.Fatalf("%v", r)
	}
}
