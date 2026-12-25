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

// Package sdk helps write a Kuratio plugin and call one. A plugin lists its
// probes and actions as Go functions and serves them on its Unix socket
// with Serve. The node agent calls it with Dial.
//
// A plugin only observes and acts when asked; it never decides. Probes
// report a broken component as a Result with OK false; an error from a
// probe means it could not run at all. Actions must support dry run, or the
// agent refuses them.
package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

	pb "github.com/mnorrsken/kur8io/pkg/plugin/v1alpha1"
)

const (
	// APIVersion is the version of the interface this package speaks.
	APIVersion = "v1alpha1"
	// DefaultSocketDir is where node plugins put their sockets on the node.
	DefaultSocketDir = "/run/kur8io/plugins"
	// ClusterSocketDir is where cluster plugins, which the controller calls,
	// put their sockets on the control-plane nodes.
	ClusterSocketDir = "/run/kur8io/cluster-plugins"
	// MaxMessage caps every request and response.
	MaxMessage = 64 << 10
	// Unknown is the field of a target that the probe cannot judge: it says
	// why, such as an address that does not answer. The check then has no
	// answer for this target, and Kuratio reports that after a while.
	Unknown = "unknown"
	// Later is the field of a target that the probe does not judge now, on
	// purpose, because something else must end first: it says what. Kuratio
	// does not report that.
	Later = "later"
	// stopGrace is how long Serve waits for calls in flight when it stops.
	stopGrace = 10 * time.Second
)

// SocketPath is the socket of plugin name in dir.
func SocketPath(dir, name string) string {
	return filepath.Join(dir, name+".sock")
}

// Param is one parameter of a probe or action.
type Param struct {
	Name        string
	Description string
	Required    bool
}

// Risk is the least risk of a runbook step that runs an action.
type Risk int

const (
	RiskHigh Risk = iota
	RiskLow
)

// Result is what a probe found.
type Result struct {
	OK bool
	// Error says why not OK.
	Error string
	// Values are the probe's own fields, as JSON would encode them.
	Values map[string]any
}

// ProbeRequest is one probe call.
type ProbeRequest struct {
	Params map[string]string
	// Node is the plugin's node, as the agent knows it.
	Node string
}

// Target is the incident's target of an action.
type Target struct {
	APIVersion, Kind, Namespace, Name string
}

// ActRequest is one action call.
type ActRequest struct {
	Params map[string]string
	Target Target
	Node   string
	// Remediation and Step name the call; the agent makes at most one call
	// for each pair.
	Remediation, Step string
	DryRun            bool
}

// Probe is one probe a plugin offers.
type Probe struct {
	Name        string
	Description string
	Params      []Param
	Run         func(ctx context.Context, req ProbeRequest) (Result, error)
}

// Action is one action a plugin offers.
type Action struct {
	Name        string
	Description string
	Params      []Param
	Risk        Risk
	// DryRun says Run handles req.DryRun by only saying what it would do.
	DryRun bool
	// Run returns what it did.
	Run func(ctx context.Context, req ActRequest) (string, error)
}

// Plugin is a plugin's name, version, probes and actions.
type Plugin struct {
	Name    string
	Version string
	Probes  []Probe
	Actions []Action
}

// Server returns p as a gRPC service.
func (p *Plugin) Server() pb.PluginServer {
	return &server{p: p}
}

type server struct {
	pb.UnimplementedPluginServer
	p *Plugin
}

func params(ps []Param) []*pb.Param {
	out := make([]*pb.Param, 0, len(ps))
	for _, x := range ps {
		out = append(out, &pb.Param{Name: x.Name, Description: x.Description, Required: x.Required})
	}
	return out
}

func (s *server) Describe(context.Context, *pb.DescribeRequest) (*pb.DescribeResponse, error) {
	resp := &pb.DescribeResponse{Name: s.p.Name, Version: s.p.Version, ApiVersion: APIVersion}
	for _, x := range s.p.Probes {
		resp.Probes = append(resp.Probes, &pb.ProbeInfo{Name: x.Name, Description: x.Description, Params: params(x.Params)})
	}
	for _, x := range s.p.Actions {
		risk := pb.Risk_RISK_HIGH
		if x.Risk == RiskLow {
			risk = pb.Risk_RISK_LOW
		}
		resp.Actions = append(resp.Actions, &pb.ActionInfo{Name: x.Name, Description: x.Description,
			Params: params(x.Params), Risk: risk, DryRun: x.DryRun})
	}
	return resp, nil
}

// checkParams refuses unknown and missing parameters.
func checkParams(declared []Param, given map[string]string) error {
	for k := range given {
		if !slices.ContainsFunc(declared, func(p Param) bool { return p.Name == k }) {
			return status.Errorf(codes.InvalidArgument, "unknown parameter %q", k)
		}
	}
	for _, p := range declared {
		if _, ok := given[p.Name]; p.Required && !ok {
			return status.Errorf(codes.InvalidArgument, "parameter %q is required", p.Name)
		}
	}
	return nil
}

func (s *server) Probe(ctx context.Context, req *pb.ProbeRequest) (*pb.ProbeResponse, error) {
	i := slices.IndexFunc(s.p.Probes, func(x Probe) bool { return x.Name == req.GetProbe() })
	if i < 0 {
		return nil, status.Errorf(codes.NotFound, "no probe %q", req.GetProbe())
	}
	x := s.p.Probes[i]
	if err := checkParams(x.Params, req.GetParams()); err != nil {
		return nil, err
	}
	res, err := x.Run(ctx, ProbeRequest{Params: req.GetParams(), Node: req.GetNode()})
	if err != nil {
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	values, err := toStruct(res.Values)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "encoding the values: %v", err)
	}
	return &pb.ProbeResponse{Ok: res.OK, Error: res.Error, Values: values}, nil
}

// toStruct goes through JSON, so any value JSON can encode works.
func toStruct(v map[string]any) (*structpb.Struct, error) {
	if len(v) == 0 {
		return nil, nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return structpb.NewStruct(m)
}

func (s *server) Act(ctx context.Context, req *pb.ActRequest) (*pb.ActResponse, error) {
	i := slices.IndexFunc(s.p.Actions, func(x Action) bool { return x.Name == req.GetAction() })
	if i < 0 {
		return nil, status.Errorf(codes.NotFound, "no action %q", req.GetAction())
	}
	x := s.p.Actions[i]
	if req.GetDryRun() && !x.DryRun {
		return nil, status.Errorf(codes.FailedPrecondition, "action %q does not support dry run", x.Name)
	}
	if err := checkParams(x.Params, req.GetParams()); err != nil {
		return nil, err
	}
	t := req.GetTarget()
	msg, err := x.Run(ctx, ActRequest{Params: req.GetParams(), Node: req.GetNode(),
		Target:      Target{APIVersion: t.GetApiVersion(), Kind: t.GetKind(), Namespace: t.GetNamespace(), Name: t.GetName()},
		Remediation: req.GetRemediation(), Step: req.GetStep(), DryRun: req.GetDryRun()})
	if err != nil {
		return nil, status.Error(codes.Aborted, err.Error())
	}
	return &pb.ActResponse{Message: msg}, nil
}

// Serve serves p on its socket in dir until ctx ends. The directory is
// made with mode 0700 and the socket with 0600: only root on the node,
// which the agent is, can call the plugin.
func Serve(ctx context.Context, p *Plugin, dir string) error {
	return ServeGroup(ctx, p, dir, -1)
}

// ServeGroup is Serve for a caller that is not root, such as the
// controller: with gid 0 or more, the directory gets that group and mode
// 0750 and the socket mode 0660, so members of the group can call the
// plugin. The plugin needs no capability for it when it runs as root with
// gid as its group: the owner of a file may give it a group it is in.
func ServeGroup(ctx context.Context, p *Plugin, dir string, gid int) error {
	dirMode, sockMode := os.FileMode(0o700), os.FileMode(0o600)
	if gid >= 0 {
		dirMode, sockMode = 0o750, 0o660
	}
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("making %s: %w", dir, err)
	}
	// A hostPath of type DirectoryOrCreate is made with 0755.
	if err := os.Chmod(dir, dirMode); err != nil {
		return fmt.Errorf("chmod %s: %w", dir, err)
	}
	if gid >= 0 {
		if err := os.Chown(dir, -1, gid); err != nil {
			return fmt.Errorf("chown %s to group %d: %w", dir, gid, err)
		}
	}
	path := SocketPath(dir, p.Name)
	// A socket left by an earlier run would make Listen fail.
	if fi, err := os.Lstat(path); err == nil && fi.Mode().Type() == fs.ModeSocket {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("removing the old socket: %w", err)
		}
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", path, err)
	}
	defer func() { _ = os.Remove(path) }()
	if err := os.Chmod(path, sockMode); err != nil {
		_ = l.Close()
		return fmt.Errorf("chmod %s: %w", path, err)
	}
	if gid >= 0 {
		if err := os.Chown(path, -1, gid); err != nil {
			_ = l.Close()
			return fmt.Errorf("chown %s to group %d: %w", path, gid, err)
		}
	}
	srv := grpc.NewServer(grpc.MaxRecvMsgSize(MaxMessage), grpc.MaxSendMsgSize(MaxMessage))
	pb.RegisterPluginServer(srv, p.Server())
	go func() {
		<-ctx.Done()
		done := make(chan struct{})
		go func() { srv.GracefulStop(); close(done) }()
		select {
		case <-done:
		case <-time.After(stopGrace):
			srv.Stop()
		}
	}()
	if err := srv.Serve(l); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return err
	}
	return nil
}

// Dial connects to the plugin socket at path. The connection is made on
// the first call, and again after the plugin restarts.
func Dial(path string) (pb.PluginClient, *grpc.ClientConn, error) {
	conn, err := grpc.NewClient("unix://"+path,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(MaxMessage), grpc.MaxCallSendMsgSize(MaxMessage)))
	if err != nil {
		return nil, nil, err
	}
	return pb.NewPluginClient(conn), conn, nil
}
