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
*/ // Package agent is the node agent: it runs the node probes of Checks and
// writes their results to Incidents, and it runs the node-side steps of
// Remediations for its own node. It talks to the controller only through API
// objects.
package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/clock"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent/journal"
	"github.com/mnorrsken/kur8io/internal/agent/nodeops"
	"github.com/mnorrsken/kur8io/internal/agent/probe"
	"github.com/mnorrsken/kur8io/internal/agent/store"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/metrics"
	"github.com/mnorrsken/kur8io/internal/pluginclient"
)

// syncState is whether the last write to the API worked.
type syncState int

const (
	syncUnknown syncState = iota
	syncOK
	syncFailed
)

// kindNode is the kind of a target that is a node.
const kindNode = "Node"

// defaultInterval applies when a check sets none.
const defaultInterval = 30 * time.Second

// writeTimeout bounds writing one check's result to the API.
const writeTimeout = 30 * time.Second

// Runner runs the node checks on their intervals. It works from the Store,
// not the API, so it keeps probing while the API server is unreachable; the
// results then go to the journal only, and the next run after the API
// returns writes the current state.
type Runner struct {
	NodeName string
	Store    *store.Store
	Engine   *engine.Engine
	Env      *probe.Env
	// Ops runs node actions offline.
	Ops *nodeops.Ops
	// Plugins calls the plugin probes of checks with a Plugin source.
	Plugins *pluginclient.Registry
	Journal *journal.Journal
	Clock   clock.PassiveClock

	mu      sync.Mutex
	client  client.Client
	last    map[string]time.Time
	running map[string]bool
	fault   map[string]bool
	// since is when each fault that a check still sees began, by check and
	// target.
	since map[string]map[kur8iov1alpha1.Target]time.Time
	// failed are the checks whose last run had no answer.
	failed map[string]noAnswer
	// results are what the checks last saw, for the NodeCheckReport.
	results map[string]nodeResult
	sync    syncState
	beat    time.Time

	off offlineState
}

// SetClient sets the API client; nil while the API is not available.
func (r *Runner) SetClient(c client.Client) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.client = c
	switch {
	case c != nil:
		r.off.lostSince = time.Time{}
	case r.off.lostSince.IsZero():
		r.off.lostSince = r.Clock.Now()
	}
}

// Heartbeat is when the loop last ran, for the liveness probe.
func (r *Runner) Heartbeat() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.beat
}

// Run ticks every second until ctx ends and starts the checks that are due.
func (r *Runner) Run(ctx context.Context) error {
	r.mu.Lock()
	if r.client == nil && r.off.lostSince.IsZero() {
		r.off.lostSince = r.Clock.Now()
	}
	r.mu.Unlock()
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		r.tick(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (r *Runner) tick(ctx context.Context) {
	now := r.Clock.Now()
	snap := r.Store.Get()
	r.mu.Lock()
	r.beat = now
	if r.last == nil {
		r.last, r.running = map[string]time.Time{}, map[string]bool{}
		r.fault, r.failed = map[string]bool{}, map[string]noAnswer{}
	}
	var due []kur8iov1alpha1.KuratioCheck
	here := map[string]bool{}
	for _, c := range snap.Checks {
		if !applies(&c, snap.Node, snap.Policy) {
			continue
		}
		here[c.Name] = true
		if r.running[c.Name] {
			continue
		}
		interval := c.Spec.Interval.Duration
		if interval <= 0 {
			interval = defaultInterval
		}
		if last, ok := r.last[c.Name]; ok && now.Before(last.Add(interval)) {
			continue
		}
		r.last[c.Name] = now
		r.running[c.Name] = true
		due = append(due, c)
	}
	// Nobody waits for the answer of a check that is gone.
	maps.DeleteFunc(r.failed, func(name string, _ noAnswer) bool { return !here[name] })
	maps.DeleteFunc(r.results, func(name string, _ nodeResult) bool { return !here[name] })
	maps.DeleteFunc(r.since, func(name string, _ map[kur8iov1alpha1.Target]time.Time) bool { return !here[name] })
	r.mu.Unlock()

	for _, c := range due {
		go func() {
			defer func() {
				r.mu.Lock()
				delete(r.running, c.Name)
				r.mu.Unlock()
			}()
			r.RunCheck(ctx, &c, snap.Node)
		}()
	}
}

// applies reports whether a check runs on this node: it is not marked
// invalid by the controller, its node selector matches, and a plugin it
// calls is listed in the Policy. A plugin the admin has not listed is not
// an error here: the cluster may run another CNI, and the check's Plugins
// condition says why it does not run.
func applies(c *kur8iov1alpha1.KuratioCheck, node *corev1.Node, pol *kur8iov1alpha1.KuratioPolicy) bool {
	if cond := meta.FindStatusCondition(c.Status.Conditions, kur8iov1alpha1.ConditionReady); cond != nil &&
		cond.Status == metav1.ConditionFalse {
		return false
	}
	var sel *metav1.LabelSelector
	switch src := c.Spec.Source; {
	case src.Node != nil:
		sel = src.Node.NodeSelector
	case src.Plugin != nil && src.Plugin.Scope == kur8iov1alpha1.PluginScopeCluster:
		// The controller runs it.
		return false
	case src.Plugin != nil:
		if pol == nil || !slices.ContainsFunc(pol.Spec.Plugins, func(p kur8iov1alpha1.PluginPolicy) bool {
			return p.Name == src.Plugin.Plugin
		}) {
			return false
		}
		sel = src.Plugin.NodeSelector
	default:
		return false
	}
	if sel == nil {
		return true
	}
	s, err := metav1.LabelSelectorAsSelector(sel)
	if err != nil || node == nil {
		return false
	}
	return s.Matches(labels.Set(node.Labels))
}

// RunCheck probes once, evaluates the check and records the result.
func (r *Runner) RunCheck(ctx context.Context, c *kur8iov1alpha1.KuratioCheck, node *corev1.Node) {
	log := logf.FromContext(ctx).WithValues("check", c.Name)
	// During an upgrade the new Checks reach the API before the new agents
	// run. A probe this agent does not have says nothing about the node: it
	// is an error, like an expression that cannot be evaluated, not a fault.
	var res probe.Result
	switch src := c.Spec.Source; {
	case src.Plugin != nil:
		// A plugin that is missing or fails says nothing about the node
		// either.
		if r.Plugins == nil {
			r.noResult(log, c.Name, fmt.Errorf("this agent calls no plugins"))
			return
		}
		out, err := r.Plugins.Probe(ctx, r.Store.Get().Policy, src.Plugin)
		if errors.Is(err, pluginclient.ErrStarting) {
			log.Info("Check waits for its plugin", "reason", err.Error())
			return
		}
		if err != nil {
			r.noResult(log, c.Name, err)
			return
		}
		res = probe.Result(out)
	case src.Node != nil && !probe.Known(src.Node.Probe):
		r.noResult(log, c.Name, fmt.Errorf("unknown probe %q: the agent is older than the check", src.Node.Probe))
		return
	case src.Node != nil:
		res = probe.Run(probe.WithCheck(ctx, c.Name), r.Env, src.Node)
	default:
		return
	}
	nodeVar := map[string]any{"metadata": map[string]any{"name": r.NodeName}}
	if node != nil {
		if u, err := runtime.DefaultUnstructuredConverter.ToUnstructured(node); err == nil {
			nodeVar = u
		}
	}
	// A probe may name targets on the node, such as its claims: each is
	// judged on its own. Otherwise the node is the target.
	nodeTarget := kur8iov1alpha1.Target{Kind: kindNode, Name: r.NodeName}
	items, complete, err := incident.Targets(res, nodeTarget, "check "+c.Name)
	if err != nil {
		r.noResult(log, c.Name, err)
		return
	}
	obs, fault, unknown, err := r.judge(ctx, c, items, res, nodeVar)
	if err != nil {
		r.noResult(log, c.Name, err)
		return
	}
	r.trackSince(c.Name, obs)
	result := kur8iov1alpha1.CheckPass
	if fault {
		result = kur8iov1alpha1.CheckFault
	}
	if unknown != nil {
		r.checkError(log, c.Name, unknown)
	} else {
		metrics.AgentCheckRuns.WithLabelValues(c.Name, string(result)).Inc()
		r.mu.Lock()
		delete(r.failed, c.Name)
		r.mu.Unlock()
	}
	// Without an answer for every target there is no telling that the fault
	// is gone.
	certain := fault || !slices.ContainsFunc(obs, func(o incident.Observation) bool { return o.Err != nil })
	switch {
	case certain:
		r.setResult(c.Name, result, unknown)
	case unknown != nil:
		r.setResult(c.Name, kur8iov1alpha1.CheckError, unknown)
	default:
		r.setWaiting(c.Name)
	}

	// The journal records changes, not every run.
	kind := journal.KindClear
	if fault {
		kind = journal.KindFault
	}
	r.note(func() bool {
		if !certain {
			return false
		}
		was, known := r.fault[c.Name]
		r.fault[c.Name] = fault
		return was != fault && (known || fault)
	}, journal.Entry{Kind: kind, Check: c.Name, Message: fmt.Sprint(res["error"])})

	r.mu.Lock()
	cl := r.client
	r.mu.Unlock()
	if certain {
		r.trackFault(c.Name, fault)
	}
	err = fmt.Errorf("the API server is not available")
	if cl != nil {
		// Bounded, so an API server that drops packets cannot hold the check
		// (and its offline action) for minutes.
		wctx, cancel := context.WithTimeout(ctx, writeTimeout)
		if _, named := res["targets"]; named {
			// Targets gone from the node are resolved, unless the list
			// was cut.
			err = incident.ApplyOnNode(wctx, cl, r.Clock.Now(), c, obs, r.NodeName, complete)
		} else {
			err = incident.Apply(wctx, cl, r.Clock.Now(), c, obs, false)
		}
		cancel()
	}
	// Only a fault is always written; a healthy run often makes no call.
	r.trackAPI(err, cl != nil && fault)
	// Offline runbooks act on the node itself, never on a target it named.
	for _, o := range obs {
		if o.Target == nodeTarget {
			if err != nil {
				r.noteEvidence(c, o)
			}
			r.actOffline(ctx, c, o)
		}
	}
	if err != nil {
		metrics.AgentSyncs.WithLabelValues("failed").Inc()
		r.note(func() bool { was := r.sync; r.sync = syncFailed; return was != syncFailed },
			journal.Entry{Kind: journal.KindSyncFailed, Check: c.Name, Error: err.Error()})
		return
	}
	metrics.AgentSyncs.WithLabelValues("ok").Inc()
	r.reportOffline(ctx, cl)
	r.note(func() bool { was := r.sync; r.sync = syncOK; return was != syncOK },
		journal.Entry{Kind: journal.KindSynced, Check: c.Name})
}

// judge evaluates the check for each target of res, the result of its probe,
// and says whether one has the fault. unknown is why a plugin could not judge
// one; the others count all the same. err is an expression that failed: then
// none do.
func (r *Runner) judge(ctx context.Context, c *kur8iov1alpha1.KuratioCheck, items []incident.Item, res probe.Result,
	nodeVar map[string]any) (obs []incident.Observation, fault bool, unknown, err error) {
	maint := incident.MaintenanceNames(r.Store.Get().Policy)
	obs = make([]incident.Observation, 0, len(items))
	for _, it := range items {
		vars := map[string]any{"result": it.Result, "node": nodeVar, "maintenanceNodes": maint}
		o := incident.Observation{Target: it.Target, NodeName: r.NodeName}
		if c.Spec.Source.Plugin != nil {
			if o.Err = incident.Unjudged(it.Result); o.Err != nil {
				if unknown == nil && !errors.Is(o.Err, incident.ErrLater) {
					unknown = fmt.Errorf("%s %s: %w", o.Target.Kind, o.Target.Name, o.Err)
				}
				obs = append(obs, o)
				continue
			}
		}
		scope := r.Engine.Scope(ctx, engine.KindCheckNode, c.Spec.Variables, vars)
		if o.Fault, err = scope.EvalBool(ctx, string(c.Spec.FaultWhen)); err != nil {
			if res["ok"] == false {
				err = fmt.Errorf("%w (the probe failed: %v)", err, res["error"])
			}
			return nil, false, nil, err
		}
		if o.Fault {
			fault = true
			for _, ev := range c.Spec.Evidence {
				val, err := scope.EvalEvidence(ctx, string(ev.Expression))
				if err != nil {
					val = engine.Truncate("<error: " + err.Error() + ">")
				}
				o.Evidence = append(o.Evidence, kur8iov1alpha1.EvidenceEntry{Name: ev.Name, Value: val})
			}
		}
		obs = append(obs, o)
	}
	return obs, fault, unknown, nil
}

// trackSince sets on each fault in obs, a run's observations, when it began.
// A target that could not be judged keeps its time; one that is not in obs
// loses it.
func (r *Runner) trackSince(check string, obs []incident.Observation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	was, is := r.since[check], map[kur8iov1alpha1.Target]time.Time{}
	for i := range obs {
		o := &obs[i]
		t, known := was[o.Target]
		if o.Fault && !known {
			t, known = r.Clock.Now(), true
		}
		if known && (o.Fault || o.Err != nil) {
			is[o.Target], o.Since = t, t
		}
	}
	if r.since == nil {
		r.since = map[string]map[kur8iov1alpha1.Target]time.Time{}
	}
	r.since[check] = is
}

// noAnswer is a check whose runs cannot say whether there is a fault.
type noAnswer struct {
	since time.Time
	err   error
}

// Unanswered lists the checks without an answer on this node, for the probe
// AgentChecks. A plugin that does not run or answer is left out: it may not
// be meant for this node, and the controller sees its pod and the Policy's
// status.
func (r *Runner) Unanswered() []probe.Unanswered {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.Clock.Now()
	var out []probe.Unanswered
	for name, f := range r.failed {
		if !errors.Is(f.err, pluginclient.ErrPlugin) {
			out = append(out, probe.Unanswered{Check: name, For: now.Sub(f.since), Error: engine.Redact(f.err.Error())})
		}
	}
	slices.SortFunc(out, func(a, b probe.Unanswered) int { return cmp.Compare(a.Check, b.Check) })
	return out
}

// checkError records a run that has no answer: journaled once, logged and
// counted. No incident is written here; the probe AgentChecks sees it.
func (r *Runner) checkError(log logr.Logger, check string, err error) {
	r.note(func() bool {
		was, known := r.failed[check]
		if !known {
			was.since = r.Clock.Now()
		}
		r.failed[check] = noAnswer{since: was.since, err: err}
		return !known
	},
		journal.Entry{Kind: journal.KindProbeError, Check: check, Error: err.Error()})
	log.Error(err, "Check could not be evaluated")
	metrics.AgentCheckRuns.WithLabelValues(check, string(kur8iov1alpha1.CheckError)).Inc()
}

// noResult is checkError for a run that says nothing about any target.
func (r *Runner) noResult(log logr.Logger, check string, err error) {
	r.setResult(check, kur8iov1alpha1.CheckError, err)
	r.checkError(log, check, err)
}

// note appends e to the journal when changed reports a change. changed runs
// under the lock.
func (r *Runner) note(changed func() bool, e journal.Entry) {
	r.mu.Lock()
	if r.fault == nil {
		r.fault, r.failed = map[string]bool{}, map[string]noAnswer{}
	}
	ok := changed()
	r.mu.Unlock()
	if !ok || r.Journal == nil {
		return
	}
	e.Time = r.Clock.Now()
	_ = r.Journal.Append(e)
}
