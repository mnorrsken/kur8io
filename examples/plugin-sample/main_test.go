//go:build sample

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

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mnorrsken/kur8io/pkg/plugin/plugintest"
	pb "github.com/mnorrsken/kur8io/pkg/plugin/v1alpha1"
)

// TestSample calls the plugin over its socket, as the node agent does.
func TestSample(t *testing.T) {
	ctx := context.Background()
	marker := filepath.Join(t.TempDir(), "broken")
	_, c := plugintest.Serve(t, plugin{marker: marker}.sdk())

	probe := func(wantOK bool, wantReason string) {
		t.Helper()
		r, err := c.Probe(ctx, &pb.ProbeRequest{Probe: "Marker", Node: "n1"})
		if err != nil || r.GetOk() != wantOK || r.GetValues().AsMap()["reason"] != wantReason {
			t.Fatalf("probe: %v, %v", r, err)
		}
	}
	act := func(node string, dryRun bool) error {
		_, err := c.Act(ctx, &pb.ActRequest{Action: "RemoveMarker", Node: "n1", DryRun: dryRun,
			Target: &pb.Target{Kind: "Node", Name: node}})
		return err
	}

	probe(true, "")
	if err := os.WriteFile(marker, []byte("a test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	probe(false, "a test")
	if err := act("n2", false); err == nil {
		t.Error("acted for another node")
	}
	if err := act("n1", true); err != nil {
		t.Error(err)
	}
	probe(false, "a test") // neither call may have changed anything
	if err := act("n1", false); err != nil {
		t.Error(err)
	}
	probe(true, "")
	if err := act("n1", false); err != nil {
		t.Errorf("a second time: %v", err)
	}
}

// TestCannotSay: a file that cannot be read is an error, not a fault.
func TestCannotSay(t *testing.T) {
	_, c := plugintest.Serve(t, plugin{marker: t.TempDir()}.sdk()) // a directory
	if r, err := c.Probe(context.Background(), &pb.ProbeRequest{Probe: "Marker"}); err == nil {
		t.Errorf("got %v", r)
	}
}
