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

package sdk_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/mnorrsken/kur8io/pkg/plugin/plugintest"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
	pb "github.com/mnorrsken/kur8io/pkg/plugin/v1alpha1"
)

const (
	probeHealth = "Health"
	paramSocket = "socket"
	actionFix   = "Fix"
	actionWipe  = "Wipe"
)

func testPlugin() *sdk.Plugin {
	return &sdk.Plugin{
		Name: "demo", Version: "1.2.3",
		Probes: []sdk.Probe{{
			Name:   probeHealth,
			Params: []sdk.Param{{Name: paramSocket, Required: true}, {Name: "verbose"}},
			Run: func(_ context.Context, req sdk.ProbeRequest) (sdk.Result, error) {
				if req.Params[paramSocket] == "gone" {
					return sdk.Result{}, errors.New("no socket")
				}
				return sdk.Result{OK: false, Error: "agent not ready", Values: map[string]any{
					"node": req.Node, "used": 7, "names": []string{"a", "b"}}}, nil
			},
		}},
		Actions: []sdk.Action{
			{Name: actionFix, Risk: sdk.RiskLow, DryRun: true,
				Run: func(_ context.Context, req sdk.ActRequest) (string, error) {
					if req.DryRun {
						return "would fix " + req.Target.Name, nil
					}
					return "fixed " + req.Target.Name + " for " + req.Remediation + "/" + req.Step, nil
				}},
			{Name: actionWipe, Run: func(context.Context, sdk.ActRequest) (string, error) { return "", errors.New("refused") }},
		},
	}
}

func TestPlugin(t *testing.T) {
	ctx := context.Background()
	_, c := plugintest.Serve(t, testPlugin())

	d, err := c.Describe(ctx, &pb.DescribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if d.GetName() != "demo" || d.GetApiVersion() != sdk.APIVersion || len(d.GetProbes()) != 1 ||
		len(d.GetActions()) != 2 {
		t.Fatalf("describe: %v", d)
	}
	if a := d.GetActions(); a[0].GetRisk() != pb.Risk_RISK_LOW || !a[0].GetDryRun() ||
		a[1].GetRisk() != pb.Risk_RISK_HIGH || a[1].GetDryRun() {
		t.Fatalf("actions: %v", a)
	}

	r, err := c.Probe(ctx, &pb.ProbeRequest{Probe: probeHealth, Node: "n1", Params: map[string]string{paramSocket: "/x"}})
	if err != nil {
		t.Fatal(err)
	}
	v := r.GetValues().AsMap()
	if r.GetOk() || r.GetError() != "agent not ready" || v["node"] != "n1" || v["used"] != 7.0 ||
		len(v["names"].([]any)) != 2 {
		t.Fatalf("probe: %v %v", r, v)
	}

	for _, tt := range []struct {
		name string
		call func() error
		code codes.Code
	}{
		{"unknown probe", func() error {
			_, err := c.Probe(ctx, &pb.ProbeRequest{Probe: "Nope"})
			return err
		}, codes.NotFound},
		{"missing param", func() error {
			_, err := c.Probe(ctx, &pb.ProbeRequest{Probe: probeHealth})
			return err
		}, codes.InvalidArgument},
		{"unknown param", func() error {
			_, err := c.Probe(ctx, &pb.ProbeRequest{Probe: probeHealth, Params: map[string]string{paramSocket: "x", "y": "z"}})
			return err
		}, codes.InvalidArgument},
		{"probe cannot run", func() error {
			_, err := c.Probe(ctx, &pb.ProbeRequest{Probe: probeHealth, Params: map[string]string{paramSocket: "gone"}})
			return err
		}, codes.Unavailable},
		{"dry run not supported", func() error {
			_, err := c.Act(ctx, &pb.ActRequest{Action: actionWipe, DryRun: true})
			return err
		}, codes.FailedPrecondition},
		{"action fails", func() error {
			_, err := c.Act(ctx, &pb.ActRequest{Action: actionWipe})
			return err
		}, codes.Aborted},
	} {
		if got := status.Code(tt.call()); got != tt.code {
			t.Errorf("%s: code %v, want %v", tt.name, got, tt.code)
		}
	}

	node := &pb.Target{Kind: "Node", Name: "n1"}
	a, err := c.Act(ctx, &pb.ActRequest{Action: actionFix, Target: node, DryRun: true})
	if err != nil || a.GetMessage() != "would fix n1" {
		t.Fatalf("dry run: %v %v", a, err)
	}
	a, err = c.Act(ctx, &pb.ActRequest{Action: actionFix, Target: node, Remediation: "r", Step: "s"})
	if err != nil || a.GetMessage() != "fixed n1 for r/s" {
		t.Fatalf("act: %v %v", a, err)
	}
}

func TestServeGroup(t *testing.T) {
	dir, err := os.MkdirTemp("", "kg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockets := filepath.Join(dir, "s")
	gid := os.Getgid()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sdk.ServeGroup(ctx, testPlugin(), sockets, gid) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	path := sdk.SocketPath(sockets, "demo")
	deadline := time.Now().Add(5 * time.Second)
	var fi os.FileInfo
	for {
		if fi, err = os.Stat(path); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no socket: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if fi.Mode().Perm() != 0o660 || fi.Sys().(*syscall.Stat_t).Gid != uint32(gid) {
		t.Fatalf("socket: %v gid %d", fi.Mode(), fi.Sys().(*syscall.Stat_t).Gid)
	}
	di, err := os.Stat(sockets)
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o750 || di.Sys().(*syscall.Stat_t).Gid != uint32(gid) {
		t.Fatalf("directory: %v gid %d", di.Mode(), di.Sys().(*syscall.Stat_t).Gid)
	}
}
