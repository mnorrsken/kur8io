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

// Package plugintest serves a plugin on a temporary socket, for tests of a
// plugin and of the agent that calls it.
package plugintest

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
	pb "github.com/mnorrsken/kur8io/pkg/plugin/v1alpha1"
)

// Serve serves p in a new temporary directory until the test ends, and
// returns the directory and a client connected to the plugin. The
// directory is short: a Unix socket path has a small length limit.
func Serve(t testing.TB, p *sdk.Plugin) (string, pb.PluginClient) {
	t.Helper()
	dir, err := os.MkdirTemp("", "kp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sdk.Serve(ctx, p, dir) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serving %s: %v", p.Name, err)
		}
	})
	path := sdk.SocketPath(dir, p.Name)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the plugin did not make %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
	client, conn, err := sdk.Dial(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return dir, client
}
