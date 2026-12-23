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

package ovn

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

func TestMultus(t *testing.T) {
	dir, err := os.MkdirTemp("", "mu")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	listen := func(name string, h http.HandlerFunc) string {
		path := filepath.Join(dir, name)
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: h, ReadHeaderTimeout: time.Second}
		go func() { _ = srv.Serve(l) }()
		t.Cleanup(func() { _ = srv.Close() })
		return path
	}
	release := make(chan struct{})
	defer close(release)
	dead := filepath.Join(dir, "dead")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: dead, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	_ = l.Close()

	for name, tc := range map[string]struct {
		socket        string
		ok, installed bool
	}{
		"answers": {listen("a", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/healthz" {
				http.NotFound(w, r)
			}
		}), true, true},
		"an error":   {listen("b", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }), false, true},
		"hangs":      {listen("c", func(http.ResponseWriter, *http.Request) { <-release }), false, true},
		"no process": {dead, false, true},
		"no Multus":  {filepath.Join(dir, "none"), true, false},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		res, err := (&Plugin{MultusSocket: tc.socket}).multus(ctx, sdk.ProbeRequest{})
		cancel()
		if err != nil || res.OK != tc.ok || res.Values["installed"] != tc.installed || (res.Error == "") != tc.ok {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}
}
