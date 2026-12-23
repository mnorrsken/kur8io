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

// Package conntrack finds and deletes stale entries in the node's connection
// tracking table: UDP packets to a Service that the kernel still sends to a
// pod that is gone. A client that keeps using the same port, such as a syslog
// sender, renews its entry with every packet, so it never reaches a new pod.
// kube-proxy deletes such entries itself, unless it was down or hung when the
// pod went away.
package conntrack

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

const (
	// maxPairs is how many pairs of Service address and backend one run looks
	// up in the API, the ones with the most entries first.
	maxPairs = 100
	// maxDelete is how many entries one run deletes.
	maxDelete = 10000

	protoUDP = 17
)

// Attributes of a connection tracking message, from the kernel's
// nfnetlink_conntrack.h.
const (
	ctaTupleOrig  = 1
	ctaTupleReply = 2
	ctaID         = 12
	ctaZone       = 18

	ctaTupleIP    = 1
	ctaTupleProto = 2

	ctaIPv4Src = 1
	ctaIPv4Dst = 2
	ctaIPv6Src = 3
	ctaIPv6Dst = 4

	ctaProtoNum     = 1
	ctaProtoSrcPort = 2
	ctaProtoDstPort = 3

	attrTypeMask = 0x3fff
	attrHeader   = 4
)

// Pair is where clients send packets, and where the kernel sends them.
type Pair struct {
	Service netip.AddrPort
	Backend netip.Addr
}

// entry is one UDP entry whose destination the node rewrites.
type entry struct {
	Pair
	// key names exactly this entry in a delete request: its addresses, its
	// ID and its zone, as the kernel gave them.
	key []byte
}

// Service is what the API says about a Service address.
type Service struct {
	// Name is namespace/name.
	Name string
	// Endpoints are the addresses of all its endpoints, ready or not.
	Endpoints []netip.Addr
	// Ready is how many of them are ready.
	Ready int
}

// Stale is a pair whose backend is no longer an endpoint of the Service.
type Stale struct {
	Pair
	Name    string
	Entries int
}

func (s Stale) String() string {
	return fmt.Sprintf("%s (%s) to %s: %d", s.Name, s.Service, s.Backend, s.Entries)
}

// Table is the node's connection tracking table.
type Table struct {
	// Lookup finds the Service that has a UDP port at an address; nil when
	// none has. It asks the API.
	Lookup func(context.Context, netip.AddrPort) (*Service, error)

	// For tests; nil means the kernel's.
	walk   func(context.Context, func([]byte)) error
	delete func([][]byte) (int, error)
}

func (t *Table) entries(ctx context.Context, each func(entry)) error {
	walk := t.walk
	if walk == nil {
		walk = walkKernel
	}
	return walk(ctx, func(msg []byte) {
		if e, ok := parseEntry(msg); ok {
			each(e)
		}
	})
}

// Stale returns the stale pairs. A Service without a ready endpoint has none:
// its clients have nowhere else to go, and its EndpointSlices may be what is
// wrong.
func (t *Table) Stale(ctx context.Context) ([]Stale, error) {
	count := map[Pair]int{}
	if err := t.entries(ctx, func(e entry) { count[e.Pair]++ }); err != nil {
		return nil, fmt.Errorf("reading the connection tracking table: %w", err)
	}
	pairs := make([]Stale, 0, len(count))
	for p, n := range count {
		pairs = append(pairs, Stale{Pair: p, Entries: n})
	}
	slices.SortFunc(pairs, func(a, b Stale) int {
		return cmp.Or(b.Entries-a.Entries, a.Service.Compare(b.Service), a.Backend.Compare(b.Backend))
	})
	services := map[netip.AddrPort]*Service{}
	var out []Stale
	for _, p := range pairs[:min(len(pairs), maxPairs)] {
		svc, known := services[p.Service]
		if !known {
			var err error
			if svc, err = t.Lookup(ctx, p.Service); err != nil {
				return nil, fmt.Errorf("looking up the Service at %s: %w", p.Service, err)
			}
			services[p.Service] = svc
		}
		if svc == nil || svc.Ready == 0 || slices.Contains(svc.Endpoints, p.Backend) {
			continue
		}
		p.Name = svc.Name
		out = append(out, p)
	}
	return out, nil
}

// Flush looks for stale pairs again and deletes their entries. The clients'
// next packets get a new entry, to a pod that is there.
func (t *Table) Flush(ctx context.Context, dryRun bool) (string, error) {
	stale, err := t.Stale(ctx)
	if err != nil {
		return "", err
	}
	if len(stale) == 0 {
		return "no stale entries", nil
	}
	names := make([]string, len(stale))
	pairs := make(map[Pair]bool, len(stale))
	for i, s := range stale {
		names[i], pairs[s.Pair] = s.String(), true
	}
	about := strings.Join(names, "; ")
	if dryRun {
		return "dry run: would delete the entries of " + about, nil
	}
	var keys [][]byte
	if err := t.entries(ctx, func(e entry) {
		if pairs[e.Pair] && len(keys) < maxDelete {
			keys = append(keys, e.key)
		}
	}); err != nil {
		return "", fmt.Errorf("reading the connection tracking table: %w", err)
	}
	del := t.delete
	if del == nil {
		del = deleteKernel
	}
	n, err := del(keys)
	if err != nil {
		return "", fmt.Errorf("deleted %d of %d entries: %w", n, len(keys), err)
	}
	return fmt.Sprintf("deleted %d entries: %s", n, about), nil
}

// attributes calls each for every attribute in b, with the whole attribute
// and its value. It returns false when b is damaged.
func attributes(b []byte, each func(kind int, whole, value []byte)) bool {
	for len(b) >= attrHeader {
		n := int(binary.NativeEndian.Uint16(b))
		if n < attrHeader || n > len(b) {
			return false
		}
		each(int(binary.NativeEndian.Uint16(b[2:]))&attrTypeMask, b[:n], b[attrHeader:n])
		b = b[min(align(n), len(b)):]
	}
	return len(b) == 0
}

func align(n int) int { return (n + 3) &^ 3 }

type tuple struct {
	src, dst         netip.Addr
	proto            byte
	srcPort, dstPort uint16
}

func parseTuple(b []byte) (t tuple, ok bool) {
	ok = attributes(b, func(kind int, _, value []byte) {
		attributes(value, func(sub int, _, v []byte) {
			switch {
			case kind == ctaTupleIP && (sub == ctaIPv4Src || sub == ctaIPv6Src):
				t.src, _ = netip.AddrFromSlice(v)
			case kind == ctaTupleIP && (sub == ctaIPv4Dst || sub == ctaIPv6Dst):
				t.dst, _ = netip.AddrFromSlice(v)
			case kind == ctaTupleProto && sub == ctaProtoNum && len(v) == 1:
				t.proto = v[0]
			case kind == ctaTupleProto && sub == ctaProtoSrcPort && len(v) == 2:
				t.srcPort = binary.BigEndian.Uint16(v)
			case kind == ctaTupleProto && sub == ctaProtoDstPort && len(v) == 2:
				t.dstPort = binary.BigEndian.Uint16(v)
			}
		})
	})
	return t, ok && t.src.IsValid() && t.dst.IsValid()
}

// parseEntry reads one entry's attributes. ok is false for anything but a UDP
// entry whose destination is rewritten.
func parseEntry(msg []byte) (e entry, ok bool) {
	var orig, reply tuple
	var origOK, replyOK, hasID bool
	whole := attributes(msg, func(kind int, attr, value []byte) {
		switch kind {
		case ctaTupleOrig:
			orig, origOK = parseTuple(value)
		case ctaTupleReply:
			reply, replyOK = parseTuple(value)
			return
		case ctaID:
			hasID = true
		case ctaZone:
		default:
			return
		}
		e.key = append(e.key, attr...)
		e.key = append(e.key, make([]byte, align(len(attr))-len(attr))...)
	})
	if !whole || !origOK || !replyOK || !hasID || orig.proto != protoUDP || orig.dst == reply.src {
		return entry{}, false
	}
	e.Pair = Pair{Service: netip.AddrPortFrom(orig.dst, orig.dstPort), Backend: reply.src}
	return e, true
}

// errNoAddresses stops a delete request that names no entry: the kernel takes
// one for "delete them all".
var errNoAddresses = errors.New("refusing to delete without the addresses and the ID of an entry")

// checkKey makes sure that a key names one entry.
func checkKey(key []byte) error {
	named, id := false, false
	ok := attributes(key, func(kind int, _, value []byte) {
		switch kind {
		case ctaTupleOrig:
			t, ok := parseTuple(value)
			named = ok && t.proto == protoUDP
		case ctaID:
			id = len(value) == 4
		}
	})
	if !ok || !named || !id {
		return errNoAddresses
	}
	return nil
}
