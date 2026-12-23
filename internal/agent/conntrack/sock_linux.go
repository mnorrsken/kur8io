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
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

const (
	msgGet    = unix.NFNL_SUBSYS_CTNETLINK<<8 | 1 // IPCTNL_MSG_CT_GET
	msgDelete = unix.NFNL_SUBSYS_CTNETLINK<<8 | 2 // IPCTNL_MSG_CT_DELETE

	netlinkHeader  = unix.SizeofNlMsghdr
	netfilterBytes = 4 // struct nfgenmsg: family, version, resource.
)

// socket opens a netfilter socket. It needs CAP_NET_ADMIN, for reading too.
func socket() (int, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_NETFILTER)
	if err != nil {
		return -1, os.NewSyscallError("socket", err)
	}
	// So a kernel that does not answer cannot hang the agent.
	tv := unix.Timeval{Sec: 5}
	if err := errors.Join(unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv),
		unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK})); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

func request(kind, flags int, seq uint32, family byte, attrs []byte) []byte {
	b := make([]byte, netlinkHeader+netfilterBytes, netlinkHeader+netfilterBytes+len(attrs))
	b = append(b, attrs...)
	binary.NativeEndian.PutUint32(b, uint32(len(b))) //nolint:gosec // One entry's attributes.
	binary.NativeEndian.PutUint16(b[4:], uint16(kind))
	binary.NativeEndian.PutUint16(b[6:], uint16(flags|unix.NLM_F_REQUEST)) //nolint:gosec // Flags are 16 bits.
	binary.NativeEndian.PutUint32(b[8:], seq)
	b[netlinkHeader] = family
	return b
}

// receive reads the messages of one answer. each gets those of kind get. It
// returns when the kernel says that it is done, or with its error.
func receive(ctx context.Context, fd int, seq uint32, buf []byte, each func([]byte)) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, _, err := unix.Recvfrom(fd, buf, 0)
		if errors.Is(err, unix.EINTR) {
			continue
		} else if err != nil {
			return os.NewSyscallError("recvfrom", err)
		}
		for b := buf[:n]; len(b) >= netlinkHeader; {
			size := int(binary.NativeEndian.Uint32(b))
			if size < netlinkHeader || size > len(b) {
				return errors.New("damaged netlink message")
			}
			msg, kind := b[netlinkHeader:size], int(binary.NativeEndian.Uint16(b[4:]))
			mine := binary.NativeEndian.Uint32(b[8:]) == seq
			b = b[min(align(size), len(b)):]
			switch {
			case !mine:
			case kind == unix.NLMSG_DONE:
				return nil
			case kind == unix.NLMSG_ERROR:
				if len(msg) < 4 {
					return errors.New("damaged netlink error")
				}
				if code := int32(binary.NativeEndian.Uint32(msg)); code != 0 { //nolint:gosec // The kernel's -errno.
					return unix.Errno(-code)
				}
				return nil
			case len(msg) >= netfilterBytes && each != nil:
				each(msg[netfilterBytes:])
			}
		}
	}
}

// walkKernel calls each with the attributes of every entry in the table. It
// keeps none of them: a busy node has hundreds of thousands.
func walkKernel(ctx context.Context, each func([]byte)) error {
	fd, err := socket()
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	buf := make([]byte, 64<<10)
	for i, family := range []byte{unix.AF_INET, unix.AF_INET6} {
		seq := uint32(i + 1) //nolint:gosec // 1 or 2.
		if err := unix.Sendto(fd, request(msgGet, unix.NLM_F_DUMP, seq, family, nil), 0,
			&unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
			return os.NewSyscallError("sendto", err)
		}
		if err := receive(ctx, fd, seq, buf, each); err != nil {
			return err
		}
	}
	return nil
}

// deleteKernel deletes the entries that keys name and returns how many. One
// that is gone already, or was replaced by a new one, is no error.
func deleteKernel(keys [][]byte) (int, error) {
	fd, err := socket()
	if err != nil {
		return 0, err
	}
	defer func() { _ = unix.Close(fd) }()
	buf := make([]byte, 64<<10)
	deleted := 0
	for i, key := range keys {
		if err := checkKey(key); err != nil {
			return deleted, err
		}
		family := byte(unix.AF_INET)
		if e, ok := familyOf(key); ok && e {
			family = unix.AF_INET6
		}
		seq := uint32(i + 1) //nolint:gosec // At most maxDelete.
		if err := unix.Sendto(fd, request(msgDelete, unix.NLM_F_ACK, seq, family, key), 0,
			&unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
			return deleted, os.NewSyscallError("sendto", err)
		}
		switch err := receive(context.Background(), fd, seq, buf, nil); {
		case errors.Is(err, unix.ENOENT):
		case err != nil:
			return deleted, fmt.Errorf("the kernel refused: %w", err)
		default:
			deleted++
		}
	}
	return deleted, nil
}

// familyOf reports whether a key's addresses are IPv6.
func familyOf(key []byte) (v6, ok bool) {
	attributes(key, func(kind int, _, value []byte) {
		if kind == ctaTupleOrig {
			var t tuple
			t, ok = parseTuple(value)
			v6 = t.dst.Is6()
		}
	})
	return v6, ok
}
