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

// Package pluginclient finds plugin sockets in a directory and calls
// them: the node agent its node's plugins, the controller the cluster
// plugins on its node. Only plugins the Policy lists are called, and only their listed
// actions run. A plugin that is missing, fails or times out gives an error,
// never a result: a broken plugin says nothing about the node.
package pluginclient

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/metrics"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
	pb "github.com/mnorrsken/kur8io/pkg/plugin/v1alpha1"
)

// describeTimeout bounds a Describe call.
const describeTimeout = 5 * time.Second

// startGrace is how long a plugin that cannot be reached counts as starting:
// an update pulls its image and starts it, which takes a while on a small
// node.
const startGrace = time.Minute

// ErrStarting is returned for a plugin that has not been reachable for less
// than startGrace. The caller should try again, not warn.
var ErrStarting = errors.New("the plugin may still be starting")

// ErrPlugin is returned when the plugin itself cannot be used: it does not
// run here, does not answer or is another one. Without it an error is about
// what the plugin was asked.
var ErrPlugin = errors.New("the plugin cannot be used")

// ErrNotListed is returned for a plugin that the Policy does not list: the
// admin has not turned it on, so nobody misses its answer.
var ErrNotListed = errors.New("is not in the Policy's spec.plugins")

// down marks an error as one of the plugin itself. The message stays.
type down struct{ error }

func (d down) Unwrap() []error { return []error{ErrPlugin, d.error} }

// Registry holds a connection to each plugin socket found in Dir.
type Registry struct {
	// Dir holds the sockets; empty means sdk.DefaultSocketDir.
	Dir string
	// NodeName is the node the caller runs on.
	NodeName string
	// Scope is Cluster for the controller's registry: calls then name no
	// node, and Scan reports the plugins with that scope. Empty means Node.
	Scope kur8iov1alpha1.PluginScope
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu      sync.Mutex
	plugins map[string]*plugin
	// unreachable is since when a plugin cannot be reached.
	unreachable map[string]time.Time
}

type plugin struct {
	client pb.PluginClient
	conn   *grpc.ClientConn
	// sock is the socket file. A plugin makes a new one when it starts.
	sock fs.FileInfo
	// desc is nil until Describe answers, and again after a call fails, so
	// a restarted plugin is described anew.
	desc *pb.DescribeResponse
	err  error
}

// node is the node a call is for: none for a cluster plugin.
func (r *Registry) node() string {
	if r.Scope == kur8iov1alpha1.PluginScopeCluster {
		return ""
	}
	return r.NodeName
}

func (r *Registry) scope() kur8iov1alpha1.PluginScope {
	if r.Scope == "" {
		return kur8iov1alpha1.PluginScopeNode
	}
	return r.Scope
}

func (r *Registry) dir() string {
	if r.Dir == "" {
		return sdk.DefaultSocketDir
	}
	return r.Dir
}

// Close closes every connection.
func (r *Registry) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, p := range r.plugins {
		_ = p.conn.Close()
		delete(r.plugins, name)
	}
}

// sameSocket reports whether a and b are the same socket file. A new file
// can get the inode of the one it replaces, but not its time.
func sameSocket(a, b fs.FileInfo) bool {
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime())
}

// notReached marks err, for a plugin that cannot be reached, with ErrStarting
// during the first startGrace. The caller holds the lock.
func (r *Registry) notReached(name string, err error) error {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	since, ok := r.unreachable[name]
	if !ok {
		if r.unreachable == nil {
			r.unreachable = map[string]time.Time{}
		}
		since = now()
		r.unreachable[name] = since
	}
	if now().Sub(since) < startGrace {
		return fmt.Errorf("%w: %w", ErrStarting, err)
	}
	return err
}

// get returns the plugin's connection and description, describing it if
// needed. It errs with ErrPlugin when there is no socket or the plugin does
// not answer.
func (r *Registry) get(ctx context.Context, name string) (*plugin, *pb.DescribeResponse, error) {
	p, desc, err := r.describe(ctx, name)
	if err != nil {
		return nil, nil, down{err}
	}
	return p, desc, nil
}

func (r *Registry) describe(ctx context.Context, name string) (*plugin, *pb.DescribeResponse, error) {
	path := sdk.SocketPath(r.dir(), name)
	r.mu.Lock()
	if r.plugins == nil {
		r.plugins = map[string]*plugin{}
	}
	p := r.plugins[name]
	fi, err := os.Stat(path)
	found := err == nil && fi.Mode().Type() == fs.ModeSocket
	if p != nil && (!found || !sameSocket(p.sock, fi)) {
		// It stopped, or restarted, maybe with another version.
		_ = p.conn.Close()
		delete(r.plugins, name)
		p = nil
	}
	if !found {
		err = r.notReached(name, fmt.Errorf("no socket %s: the plugin does not run on node %s", path, r.NodeName))
		r.mu.Unlock()
		return nil, nil, err
	}
	if p == nil {
		client, conn, err := sdk.Dial(path)
		if err != nil {
			r.mu.Unlock()
			return nil, nil, fmt.Errorf("connecting to %s: %w", path, err)
		}
		p = &plugin{client: client, conn: conn, sock: fi}
		r.plugins[name] = p
	}
	desc := p.desc
	r.mu.Unlock()
	if desc != nil {
		return p, desc, nil
	}

	dctx, cancel := context.WithTimeout(ctx, describeTimeout)
	defer cancel()
	desc, err = p.client.Describe(dctx, &pb.DescribeRequest{})
	count(name, "Describe", err)
	unreachable := status.Code(err) == codes.Unavailable
	switch {
	case err != nil:
		err = fmt.Errorf("describing plugin %s: %s", name, message(err))
	case desc.GetApiVersion() != sdk.APIVersion:
		err = fmt.Errorf("plugin %s speaks interface %q; this agent knows %s", name, desc.GetApiVersion(), sdk.APIVersion)
	case desc.GetName() != name:
		err = fmt.Errorf("the socket %s.sock serves a plugin named %q", name, desc.GetName())
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if unreachable {
		err = r.notReached(name, err)
	} else {
		delete(r.unreachable, name)
	}
	if err != nil {
		p.desc, p.err = nil, err
		return nil, nil, err
	}
	p.desc, p.err = desc, nil
	return p, desc, nil
}

// forget drops a plugin's description after a failed call.
func (r *Registry) forget(name string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p := r.plugins[name]; p != nil {
		p.desc, p.err = nil, err
	}
}

func count(name, rpc string, err error) {
	result := "ok"
	if err != nil {
		result = "error"
	}
	metrics.PluginCalls.WithLabelValues(name, rpc, result).Inc()
}

// message is a gRPC error's message without the code prefix.
func message(err error) string {
	if s, ok := status.FromError(err); ok {
		return s.Message()
	}
	return err.Error()
}

// listed returns the Policy's entry for a plugin.
func listed(pol *kur8iov1alpha1.KuratioPolicy, name kur8iov1alpha1.PluginName) (kur8iov1alpha1.PluginPolicy, error) {
	if pol != nil {
		for _, p := range pol.Spec.Plugins {
			if p.Name == name {
				return p, nil
			}
		}
	}
	return kur8iov1alpha1.PluginPolicy{}, fmt.Errorf("plugin %s %w", name, ErrNotListed)
}

func params(p kur8iov1alpha1.PluginParams) map[string]string {
	out := make(map[string]string, len(p))
	for k, v := range p {
		out[k] = string(v)
	}
	return out
}

// Probe calls a plugin probe and returns its result in the shape of a node
// probe's: the plugin's values, then ok, error and latencyMs.
func (r *Registry) Probe(ctx context.Context, pol *kur8iov1alpha1.KuratioPolicy, src *kur8iov1alpha1.PluginSource) (map[string]any, error) {
	name := string(src.Plugin)
	if _, err := listed(pol, src.Plugin); err != nil {
		return nil, err
	}
	p, desc, err := r.get(ctx, name)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(desc.GetProbes(), func(x *pb.ProbeInfo) bool { return x.GetName() == string(src.Probe) }) {
		return nil, fmt.Errorf("plugin %s %s has no probe %s", name, desc.GetVersion(), src.Probe)
	}
	timeout := src.Timeout.Duration
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	resp, err := p.client.Probe(cctx, &pb.ProbeRequest{Probe: string(src.Probe), Params: params(src.Params), Node: r.node()})
	count(name, "Probe", err)
	if err != nil {
		err = fmt.Errorf("plugin %s probe %s: %s", name, src.Probe, engine.Redact(message(err)))
		r.forget(name, err)
		return nil, err
	}
	res := resp.GetValues().AsMap()
	res["ok"] = resp.GetOk()
	res["error"] = engine.Redact(resp.GetError())
	res["latencyMs"] = time.Since(start).Milliseconds()
	return res, nil
}

// ErrNotAllowed is returned for an action the Policy does not list.
var ErrNotAllowed = errors.New("not allowed")

// Act runs a plugin action. It refuses an action the Policy does not list
// and one without dry-run support.
func (r *Registry) Act(ctx context.Context, pol *kur8iov1alpha1.KuratioPolicy, a *kur8iov1alpha1.PluginAction,
	target kur8iov1alpha1.Target, remediation, step string, dryRun bool) (string, error) {
	name := string(a.Plugin)
	entry, err := listed(pol, a.Plugin)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNotAllowed, err)
	}
	if !slices.Contains(entry.Actions, a.Action) {
		return "", fmt.Errorf("%w: the Policy does not list action %s of plugin %s", ErrNotAllowed, a.Action, name)
	}
	p, desc, err := r.get(ctx, name)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(desc.GetActions(), func(x *pb.ActionInfo) bool { return x.GetName() == string(a.Action) })
	switch {
	case i < 0:
		return "", fmt.Errorf("plugin %s %s has no action %s", name, desc.GetVersion(), a.Action)
	case !desc.GetActions()[i].GetDryRun():
		return "", fmt.Errorf("%w: action %s of plugin %s does not support dry run", ErrNotAllowed, a.Action, name)
	}
	resp, err := p.client.Act(ctx, &pb.ActRequest{Action: string(a.Action), Params: params(a.Params), Node: r.node(),
		Target:      &pb.Target{Kind: target.Kind, Namespace: target.Namespace, Name: target.Name},
		Remediation: remediation, Step: step, DryRun: dryRun})
	count(name, "Act", err)
	if err != nil {
		r.forget(name, nil)
		return "", fmt.Errorf("plugin %s action %s: %s", name, a.Action, engine.Redact(message(err)))
	}
	return engine.Redact(resp.GetMessage()), nil
}

// Scan describes every socket in Dir and returns what it found, for the
// Policy's status: one entry per plugin, sorted by name.
func (r *Registry) Scan(ctx context.Context, pol *kur8iov1alpha1.KuratioPolicy) []kur8iov1alpha1.PluginStatus {
	entries, _ := os.ReadDir(r.dir())
	var out []kur8iov1alpha1.PluginStatus
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".sock")
		if !ok || e.Type() != fs.ModeSocket {
			continue
		}
		st := kur8iov1alpha1.PluginStatus{Name: kur8iov1alpha1.PluginName(name), Node: r.NodeName, Scope: r.scope()}
		if _, err := listed(pol, st.Name); err != nil {
			st.Error = err.Error()
			out = append(out, st)
			continue
		}
		_, desc, err := r.get(ctx, name)
		if err != nil {
			st.Error = cut(err.Error(), 1024)
			out = append(out, st)
			continue
		}
		st.Version, st.APIVersion = cut(desc.GetVersion(), 64), desc.GetApiVersion()
		for _, x := range desc.GetProbes() {
			st.Probes = append(st.Probes, kur8iov1alpha1.PluginCall(x.GetName()))
		}
		for _, x := range desc.GetActions() {
			risk := kur8iov1alpha1.RiskHigh
			if x.GetRisk() == pb.Risk_RISK_LOW {
				risk = kur8iov1alpha1.RiskLow
			}
			st.Actions = append(st.Actions, kur8iov1alpha1.PluginActionStatus{
				Name: kur8iov1alpha1.PluginCall(x.GetName()), Risk: risk, DryRun: x.GetDryRun()})
		}
		out = append(out, st)
	}
	return out
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
