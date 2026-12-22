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

package systemd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	godbus "github.com/godbus/dbus/v5"
)

// fakeSystemd answers on a private socket: every unit is active. hang makes
// it accept connections and say nothing.
func fakeSystemd(t *testing.T, hang bool) string {
	t.Helper()
	// Not t.TempDir: a socket's path may only be about 100 bytes long.
	dir, err := os.MkdirTemp("/tmp", "kur8io")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "private")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close(); _ = os.RemoveAll(dir) })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			if !hang {
				go answer(c)
			}
		}
	}()
	return path
}

func answer(c net.Conn) {
	defer func() { _ = c.Close() }()
	in := bufio.NewReader(c)
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		reply := "ERROR"
		switch line = strings.Trim(line, "\x00\r\n"); {
		case line == "BEGIN":
			reply = ""
		case line == "AUTH":
			reply = "REJECTED EXTERNAL"
		case strings.HasPrefix(line, "AUTH EXTERNAL"):
			reply = "OK 0123456789abcdef0123456789abcdef"
		}
		if reply == "" {
			break
		}
		if _, err := c.Write([]byte(reply + "\r\n")); err != nil {
			return
		}
	}
	for serial := uint32(1); ; serial++ {
		msg, err := godbus.DecodeMessage(in)
		if err != nil {
			return
		}
		out := &godbus.Message{Type: godbus.TypeMethodReply, Headers: map[godbus.HeaderField]godbus.Variant{
			godbus.FieldReplySerial: godbus.MakeVariant(msg.Serial())}}
		if member, _ := msg.Headers[godbus.FieldMember].Value().(string); member == "GetAll" {
			props := map[string]godbus.Variant{"LoadState": godbus.MakeVariant("loaded"),
				"ActiveState": godbus.MakeVariant("active")}
			out.Headers[godbus.FieldSignature] = godbus.MakeVariant(godbus.SignatureOf(props))
			out.Body = []any{props}
		}
		var buf bytes.Buffer
		if err := out.EncodeTo(&buf, binary.LittleEndian); err != nil {
			return
		}
		// The library keeps the serial to itself: bytes 8 to 11.
		binary.LittleEndian.PutUint32(buf.Bytes()[8:], serial)
		if _, err := c.Write(buf.Bytes()); err != nil {
			return
		}
	}
}

// The connection stays open after the check that opened it is done, since
// others use it at the same time.
func TestConnectionOutlivesItsFirstCall(t *testing.T) {
	c := &Client{PrivateSocket: fakeSystemd(t, false)}
	t.Cleanup(func() { _ = c.Close() })
	first, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	if st, err := c.State(first, "kubelet.service"); err != nil || st.ActiveState != "active" || st.LoadState != "loaded" {
		t.Fatalf("%+v %v", st, err)
	}
	conn := c.conn
	done()
	time.Sleep(100 * time.Millisecond)
	if !conn.Connected() {
		t.Fatal("the connection closed with the first call's context")
	}
	if _, err := c.State(context.Background(), "kubelet.service"); err != nil || c.conn != conn {
		t.Fatalf("second call: %v, same connection: %v", err, c.conn == conn)
	}
}

// A systemd that hangs holds a check only until its timeout.
func TestConnectingIsBounded(t *testing.T) {
	c := &Client{PrivateSocket: fakeSystemd(t, true)}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.State(ctx, "kubelet.service"); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("after %s: %v", time.Since(start), err)
	}
	if c.conn != nil {
		t.Fatal("a connection that was never made is kept")
	}
}
