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

// Package endpointprobe probes one endpoint of a Service from the
// controller: the probes of Checks with an Endpoints source.
//
// The DNS probe sends its own queries and reads the reply's header, so it
// can tell a server that does not answer from one that answers with an
// error (the resolver in the standard library hides the rcode).
package endpointprobe

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

// Result is what `result` holds in CEL. The keys are listed on the
// EndpointsSource API type.
type Result map[string]any

// DNS opens a TCP connection to address and sends a type A query for each
// name, over UDP when udp is set and over TCP otherwise.
func DNS(ctx context.Context, address string, udp bool, names []string, timeout time.Duration) Result {
	r := Result{"address": address, "ok": true, "error": "", "reachable": false}
	fail := func(err error) {
		r["ok"] = false
		if r["error"] == "" {
			r["error"] = err.Error()
		}
	}

	if err := dial(ctx, address, timeout); err != nil {
		fail(fmt.Errorf("tcp connect: %w", err))
	} else {
		r["reachable"] = true
	}

	lookups := make([]any, 0, len(names))
	for _, name := range names {
		l := map[string]any{"name": name, "answered": false, "rcode": "", "answers": int64(0), "ok": false, "error": ""}
		rcode, answers, err := query(ctx, address, udp, name, timeout)
		switch {
		case err != nil:
			l["error"] = err.Error()
			fail(fmt.Errorf("%s: %w", name, err))
		default:
			l["answered"], l["rcode"], l["answers"] = true, rcodeName(rcode), int64(answers)
			l["ok"] = rcode == 0 && answers > 0
			if rcode != 0 {
				fail(fmt.Errorf("%s: %s", name, rcodeName(rcode)))
			} else if answers == 0 {
				fail(fmt.Errorf("%s: no answer records", name))
			}
		}
		lookups = append(lookups, l)
	}
	r["lookups"] = lookups
	return r
}

func dial(ctx context.Context, address string, timeout time.Duration) error {
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	return conn.Close()
}

// query sends one type A, class IN query with recursion desired and returns
// the reply's rcode and answer count.
func query(ctx context.Context, address string, udp bool, name string, timeout time.Duration) (int, int, error) {
	msg, id, err := message(name)
	if err != nil {
		return 0, 0, err
	}
	network := "tcp"
	if udp {
		network = "udp"
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, network, address)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = conn.Close() }()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	if !udp {
		framed := binary.BigEndian.AppendUint16(nil, uint16(len(msg)))
		if _, err := conn.Write(append(framed, msg...)); err != nil {
			return 0, 0, err
		}
		var n [2]byte
		if _, err := io.ReadFull(conn, n[:]); err != nil {
			return 0, 0, noReply(err)
		}
		reply := make([]byte, binary.BigEndian.Uint16(n[:]))
		if _, err := io.ReadFull(conn, reply); err != nil {
			return 0, 0, noReply(err)
		}
		return header(reply, id)
	}

	if _, err := conn.Write(msg); err != nil {
		return 0, 0, err
	}
	buf := make([]byte, 1500)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			return 0, 0, noReply(err)
		}
		// A late reply to an earlier query on a reused port: wait for ours.
		if rcode, answers, err := header(buf[:n], id); err == nil {
			return rcode, answers, nil
		}
	}
}

// noReply names a timeout plainly; other errors (connection refused) pass.
func noReply(err error) error {
	if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
		return errors.New("no reply before the timeout")
	}
	return err
}

// message builds the query and returns it with its id.
func message(name string) ([]byte, uint16, error) {
	var idb [2]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return nil, 0, err
	}
	id := binary.BigEndian.Uint16(idb[:])
	// Header: id, flags (RD), QDCOUNT 1, ANCOUNT, NSCOUNT, ARCOUNT 0.
	msg := binary.BigEndian.AppendUint16(nil, id)
	msg = append(msg, 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, 0)
	if name != "." {
		for label := range strings.SplitSeq(strings.TrimSuffix(name, "."), ".") {
			if label == "" || len(label) > 63 {
				return nil, 0, fmt.Errorf("bad name %q", name)
			}
			msg = append(msg, byte(len(label)))
			msg = append(msg, label...)
		}
	}
	msg = append(msg, 0)          // root
	msg = append(msg, 0, 1, 0, 1) // type A, class IN
	return msg, id, nil
}

// header reads the rcode and answer count of a reply to query id.
func header(reply []byte, id uint16) (int, int, error) {
	if len(reply) < 12 {
		return 0, 0, errors.New("reply shorter than a DNS header")
	}
	if binary.BigEndian.Uint16(reply) != id || reply[2]&0x80 == 0 {
		return 0, 0, errors.New("not a reply to the query")
	}
	return int(reply[3] & 0x0f), int(binary.BigEndian.Uint16(reply[6:])), nil
}

var rcodes = []string{"NOERROR", "FORMERR", "SERVFAIL", "NXDOMAIN", "NOTIMP", "REFUSED"}

func rcodeName(rc int) string {
	if rc < len(rcodes) {
		return rcodes[rc]
	}
	return fmt.Sprintf("RCODE%d", rc)
}
