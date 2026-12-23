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

package conntrack

import (
	"context"
	"encoding/binary"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

const protoTCP = 6

func attr(kind int, value ...[]byte) []byte {
	v := slices.Concat(value...)
	b := make([]byte, attrHeader, align(attrHeader+len(v)))
	binary.NativeEndian.PutUint16(b, uint16(attrHeader+len(v)))
	// As the kernel does: the top bits say nested and network byte order.
	binary.NativeEndian.PutUint16(b[2:], uint16(kind)|0x8000)
	b = append(b, v...)
	return append(b, make([]byte, align(len(b))-len(b))...)
}

func port(p uint16) []byte { return binary.BigEndian.AppendUint16(nil, p) }

func tupleOf(kind int, proto byte, src, dst string, srcPort, dstPort uint16) []byte {
	s, d := netip.MustParseAddr(src), netip.MustParseAddr(dst)
	srcAttr, dstAttr := ctaIPv4Src, ctaIPv4Dst
	if s.Is6() {
		srcAttr, dstAttr = ctaIPv6Src, ctaIPv6Dst
	}
	return attr(kind, attr(ctaTupleIP, attr(srcAttr, s.AsSlice()), attr(dstAttr, d.AsSlice())),
		attr(ctaTupleProto, attr(ctaProtoNum, []byte{proto}), attr(ctaProtoSrcPort, port(srcPort)), attr(ctaProtoDstPort, port(dstPort))))
}

// message is an entry: client sends to service, the answers come from backend.
func message(proto byte, client, service, backend string, clientPort uint16, id byte) []byte {
	return slices.Concat(
		tupleOf(ctaTupleOrig, proto, client, service, clientPort, 53),
		tupleOf(ctaTupleReply, proto, backend, client, 53, clientPort),
		attr(3, []byte{0, 0, 0, 14}), // Status, of no interest here.
		attr(ctaID, []byte{0, 0, 0, id}))
}

const (
	dnsIP = "10.96.0.10"
	oldIP = "10.244.1.5"
	newIP = "10.244.2.6"
)

func table(msgs [][]byte, services map[string]*Service) (*Table, *[][]byte) {
	var deleted [][]byte
	return &Table{
		Lookup: func(_ context.Context, a netip.AddrPort) (*Service, error) { return services[a.String()], nil },
		walk: func(_ context.Context, each func([]byte)) error {
			for _, m := range msgs {
				each(m)
			}
			return nil
		},
		delete: func(keys [][]byte) (int, error) {
			deleted = append(deleted, keys...)
			return len(keys), nil
		},
	}, &deleted
}

func service(ready int, endpoints ...string) *Service {
	s := &Service{Name: "kube-system/kube-dns", Ready: ready}
	for _, e := range endpoints {
		s.Endpoints = append(s.Endpoints, netip.MustParseAddr(e))
	}
	return s
}

func TestFlush(t *testing.T) {
	stale := message(protoUDP, "10.244.1.9", dnsIP, oldIP, 40000, 1)
	msgs := [][]byte{
		stale,
		message(protoUDP, "10.244.1.9", dnsIP, newIP, 40001, 2),        // To a pod that is there.
		message(protoTCP, "10.244.1.9", dnsIP, oldIP, 40002, 3),        // TCP is left alone.
		message(protoUDP, "10.244.1.9", "10.96.0.99", oldIP, 40003, 4), // No Service of the cluster.
		message(protoUDP, "10.244.1.9", "8.8.8.8", "8.8.8.8", 40004, 5),
		stale[:len(stale)-6], // Damaged.
		{},
	}
	services := map[string]*Service{dnsIP + ":53": service(1, newIP)}
	tb, deleted := table(msgs, services)
	got, err := tb.Stale(t.Context())
	if err != nil || len(got) != 1 || got[0].String() != "kube-system/kube-dns (10.96.0.10:53) to 10.244.1.5: 1" {
		t.Fatalf("stale: %v, %v", got, err)
	}

	if msg, err := tb.Flush(t.Context(), true); err != nil || !strings.HasPrefix(msg, "dry run: would delete") || len(*deleted) != 0 {
		t.Fatalf("dry run: %q, %v; deleted %d", msg, err, len(*deleted))
	}
	if msg, err := tb.Flush(t.Context(), false); err != nil || !strings.HasPrefix(msg, "deleted 1 entries: kube-system/kube-dns") {
		t.Fatalf("flush: %q, %v", msg, err)
	}
	if len(*deleted) != 1 {
		t.Fatalf("deleted %d entries; want 1", len(*deleted))
	}
	want := slices.Concat(tupleOf(ctaTupleOrig, protoUDP, "10.244.1.9", dnsIP, 40000, 53), attr(ctaID, []byte{0, 0, 0, 1}))
	if !slices.Equal((*deleted)[0], want) {
		t.Errorf("the key is not the entry's addresses and ID: %x", (*deleted)[0])
	}
	if err := checkKey((*deleted)[0]); err != nil {
		t.Error(err)
	}
}

func TestNotStale(t *testing.T) {
	msgs := [][]byte{message(protoUDP, "10.244.1.9", dnsIP, oldIP, 40000, 1)}
	for name, s := range map[string]*Service{
		"the pod ends, but is still an endpoint": service(1, newIP, oldIP),
		"no endpoint is ready":                   service(0, newIP),
		"the Service has no endpoints":           service(0),
		"no such Service":                        nil,
	} {
		tb, deleted := table(msgs, map[string]*Service{dnsIP + ":53": s})
		if got, err := tb.Stale(t.Context()); err != nil || len(got) != 0 {
			t.Errorf("%s: %v, %v", name, got, err)
		}
		if msg, err := tb.Flush(t.Context(), false); err != nil || msg != "no stale entries" || len(*deleted) != 0 {
			t.Errorf("%s: %q, %v; deleted %d", name, msg, err, len(*deleted))
		}
	}
	tb, deleted := table(msgs, nil)
	tb.Lookup = func(context.Context, netip.AddrPort) (*Service, error) { return nil, errors.New("the API is down") }
	if _, err := tb.Flush(t.Context(), false); err == nil || len(*deleted) != 0 {
		t.Errorf("without the API: %v; deleted %d", err, len(*deleted))
	}
}

func TestIPv6AndZone(t *testing.T) {
	msg := slices.Concat(message(protoUDP, "fd00::9", "fd00:1::a", "fd00::5", 40000, 1), attr(ctaZone, []byte{0, 7}))
	e, ok := parseEntry(msg)
	if !ok || e.Service.String() != "[fd00:1::a]:53" || e.Backend.String() != "fd00::5" {
		t.Fatalf("%+v, %t", e.Pair, ok)
	}
	// A delete without the zone would look in another one.
	if !slices.Equal(e.key[len(e.key)-8:], attr(ctaZone, []byte{0, 7})) || checkKey(e.key) != nil {
		t.Errorf("key %x", e.key)
	}
}

// TestKeyMustNameAnEntry: the kernel empties the whole table for a delete
// request without addresses.
func TestKeyMustNameAnEntry(t *testing.T) {
	orig := tupleOf(ctaTupleOrig, protoUDP, "10.244.1.9", dnsIP, 40000, 53)
	id := attr(ctaID, []byte{0, 0, 0, 1})
	for name, key := range map[string][]byte{
		"empty":             nil,
		"only an ID":        id,
		"no ID":             orig,
		"the answer's side": slices.Concat(tupleOf(ctaTupleReply, protoUDP, oldIP, dnsIP, 53, 1), id),
		"no addresses":      slices.Concat(attr(ctaTupleOrig), id),
		"a TCP entry":       slices.Concat(tupleOf(ctaTupleOrig, protoTCP, "10.244.1.9", dnsIP, 1, 53), id),
		"cut off":           slices.Concat(id, orig[:10]),
	} {
		if err := checkKey(key); !errors.Is(err, errNoAddresses) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := checkKey(slices.Concat(orig, id)); err != nil {
		t.Errorf("a good key: %v", err)
	}
}
