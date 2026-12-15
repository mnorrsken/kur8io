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

package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/actions"
	"github.com/mnorrsken/kur8io/internal/agent/journal"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/safety"
)

// OfflineAfter is how long the agent must have been without any API server
// before it runs a runbook on its own.
const OfflineAfter = 5 * time.Minute

// controlPlaneLabels mark a control-plane or etcd node, as for the
// controller's quorum rule.
var controlPlaneLabels = []string{
	"node-role.kubernetes.io/control-plane",
	"node-role.kubernetes.io/master",
	"node-role.kubernetes.io/etcd",
}

// offlineState is the runner's memory for acting without the API.
type offlineState struct {
	// lostSince is when the runner lost its API client; zero while it has
	// one.
	lostSince time.Time
	// faultSince is when each check's current run of faults began.
	faultSince map[string]time.Time
	// noted is the last offline journal message per check, so a hold is
	// journaled once, not on every run.
	noted map[string]string
	// pending are the actions taken offline, reported as Events once the API
	// is back.
	pending []offlineAction
}

type offlineAction struct {
	at      time.Time
	check   string
	runbook string
	message string
	failed  bool
}

// trackAPI notes when the API became unreachable: a write that failed
// without an answer from an API server. An answer, even a refusal, means the
// API is there; so does a write that succeeded (wrote). A run that made no
// call proves nothing either way.
func (r *Runner) trackAPI(err error, wrote bool) {
	var status apierrors.APIStatus
	answered := errors.As(err, &status)
	reachable := answered || (err == nil && wrote)
	unreachable := err != nil && !answered
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case reachable && r.client != nil:
		r.off.lostSince = time.Time{}
	case unreachable && r.off.lostSince.IsZero():
		r.off.lostSince = r.Clock.Now()
	}
}

func (r *Runner) trackFault(check string, fault bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.off.faultSince == nil {
		r.off.faultSince = map[string]time.Time{}
	}
	switch {
	case !fault:
		delete(r.off.faultSince, check)
	case r.off.faultSince[check].IsZero():
		r.off.faultSince[check] = r.Clock.Now()
	}
}

// actOffline runs the one offline runbook for a fault while the API is
// unreachable, if the safety gate, fed from the snapshot, lets it.
func (r *Runner) actOffline(ctx context.Context, c *kur8iov1alpha1.Check, o incident.Observation) {
	now := r.Clock.Now()
	r.mu.Lock()
	lost, since := r.off.lostSince, r.off.faultSince[c.Name]
	r.mu.Unlock()
	if !o.Fault || lost.IsZero() || now.Sub(lost) < OfflineAfter || since.IsZero() ||
		now.Sub(since) < c.Spec.For.Duration {
		return
	}
	snap := r.Store.Get()
	rb, msg := r.offlineRunbook(ctx, c, o, snap.Runbooks)
	if rb == nil {
		r.noteOffline(c.Name, msg)
		return
	}
	in := safety.Input{
		Now:     now,
		Policy:  snap.Policy,
		Runbook: rb,
		Target:  o.Target,
		Node:    snap.Node,
		History: safety.History{LastRun: snap.OfflineRuns[rb.Name]},
	}
	for _, s := range rb.Spec.Steps {
		in.Steps = append(in.Steps, safety.StepTarget{Action: s.Action.Type})
	}
	if snap.Node != nil && slices.ContainsFunc(controlPlaneLabels, func(l string) bool {
		_, ok := snap.Node.Labels[l]
		return ok
	}) {
		// Quorum cannot be checked without the API: assume the worst.
		in.ControlPlane = &safety.Quorum{Members: 1}
	}
	if v := safety.Check(in); v.Outcome != safety.Proceed {
		r.noteOffline(c.Name, fmt.Sprintf("runbook %s held: %s", rb.Name, gateFindings(v)))
		return
	}

	if err := r.Store.SetOfflineRun(rb.Name, now); err != nil {
		r.noteOffline(c.Name, "not run: the snapshot cannot be written: "+err.Error())
		return
	}
	uid := "offline-" + rb.Name + "-" + strconv.FormatInt(now.Unix(), 10)
	var failed bool
	var done []string
	for i := range rb.Spec.Steps {
		s := &rb.Spec.Steps[i]
		err := r.offlineStep(ctx, uid, rb.Name, s)
		if err != nil {
			failed = true
			done = append(done, fmt.Sprintf("step %s failed: %v", s.Name, err))
			break
		}
		done = append(done, fmt.Sprintf("step %s: restarted %s", s.Name, s.Action.RestartSystemdUnit.Unit))
	}
	msg = fmt.Sprintf("ran runbook %s without the API (lost %s ago): %s", rb.Name,
		now.Sub(lost).Round(time.Second), strings.Join(done, "; "))
	logf.FromContext(ctx).Info("Offline remediation", "check", c.Name, "runbook", rb.Name, "failed", failed)
	r.noteOffline(c.Name, msg)
	r.mu.Lock()
	r.off.pending = append(r.off.pending, offlineAction{at: now, check: c.Name, runbook: rb.Name, message: msg, failed: failed})
	r.mu.Unlock()
}

// offlineRunbook returns the only offline runbook whose diagnosis matches, or
// why there is none.
func (r *Runner) offlineRunbook(ctx context.Context, c *kur8iov1alpha1.Check, o incident.Observation,
	rbs []kur8iov1alpha1.Runbook) (*kur8iov1alpha1.Runbook, string) {
	evidence := make(map[string]string, len(o.Evidence))
	for _, e := range o.Evidence {
		evidence[string(e.Name)] = e.Value
	}
	vars := map[string]any{"evidence": evidence, "incident": map[string]any{}}
	var matches []*kur8iov1alpha1.Runbook
	for i := range rbs {
		rb := &rbs[i]
		if !rb.Spec.Offline || rb.Spec.Domain != c.Spec.Domain || !slices.Contains(rb.Spec.Diagnosis.Checks, c.Name) {
			continue
		}
		if w := rb.Spec.Diagnosis.When; w != "" {
			ok, err := r.Engine.EvalBool(ctx, engine.KindDiagnosis, string(w), vars)
			if err != nil || !ok {
				continue
			}
		}
		matches = append(matches, rb)
	}
	switch len(matches) {
	case 0:
		return nil, "no offline runbook matches; waiting for the API"
	case 1:
		return matches[0], ""
	}
	names := make([]string, len(matches))
	for i, rb := range matches {
		names[i] = rb.Name
	}
	return nil, "offline runbooks disagree (" + strings.Join(names, ", ") + "); waiting for the API"
}

// offlineStep restarts one unit, journaled before and after like a step
// from a Remediation.
func (r *Runner) offlineStep(ctx context.Context, uid, runbook string, s *kur8iov1alpha1.Step) error {
	a := s.Action.RestartSystemdUnit
	if s.Action.Type != kur8iov1alpha1.ActionRestartSystemdUnit || a == nil {
		return fmt.Errorf("type %s cannot run offline", s.Action.Type)
	}
	if !r.Env.Distro.Allowed(a.Unit) {
		return fmt.Errorf("unit %s may not be restarted on %s", a.Unit, r.Env.Distro.Name)
	}
	ctx, cancel := context.WithTimeout(ctx, actions.StepTimeout(s))
	defer cancel()
	entry := journal.Entry{Remediation: runbook, RemediationUID: uid, Step: string(s.Name), Unit: a.Unit}
	entry.Kind, entry.Time = journal.KindActionStart, r.Clock.Now()
	if err := r.Journal.Append(entry); err != nil {
		return fmt.Errorf("not run: the journal cannot be written: %w", err)
	}
	err := r.Env.Units.Restart(ctx, a.Unit)
	entry.Kind, entry.Time, entry.Message = journal.KindActionEnd, r.Clock.Now(), "restarted "+a.Unit
	if err != nil {
		entry.Message, entry.Error = "", err.Error()
	}
	_ = r.Journal.Append(entry)
	return err
}

func (r *Runner) noteOffline(check, msg string) {
	r.note(func() bool {
		if r.off.noted == nil {
			r.off.noted = map[string]string{}
		}
		was := r.off.noted[check]
		r.off.noted[check] = msg
		return was != msg
	}, journal.Entry{Kind: journal.KindOffline, Check: check, Message: msg})
}

// reportOffline posts an Event on the node for each action taken offline,
// once the API is back.
func (r *Runner) reportOffline(ctx context.Context, cl client.Client) {
	r.mu.Lock()
	pending := r.off.pending
	r.off.pending = nil
	r.off.noted = nil
	r.mu.Unlock()
	for i, a := range pending {
		typ := corev1.EventTypeNormal
		if a.failed {
			typ = corev1.EventTypeWarning
		}
		ev := &eventsv1.Event{
			Namespace:           metav1.NamespaceDefault,
			Name:                fmt.Sprintf("%s.kur8io-offline.%d", r.NodeName, a.at.UnixNano()),
			EventTime:           metav1.NewMicroTime(a.at),
			ReportingController: "kur8io.nlforge.se/agent",
			ReportingInstance:   r.NodeName,
			Action:              "OfflineRemediation",
			Reason:              "OfflineRemediation",
			Type:                typ,
			Regarding:           corev1.ObjectReference{APIVersion: "v1", Kind: "Node", Name: r.NodeName},
			Note:                fmt.Sprintf("check %s: %s", a.check, a.message),
		}
		if len(ev.Note) > 1024 {
			ev.Note = ev.Note[:1024]
		}
		if err := cl.Create(ctx, ev); err != nil && !apierrors.IsAlreadyExists(err) {
			// Keep the rest for the next time.
			r.mu.Lock()
			r.off.pending = append(pending[i:], r.off.pending...)
			r.mu.Unlock()
			return
		}
	}
}

func gateFindings(v safety.Verdict) string {
	parts := make([]string, len(v.Findings))
	for i, f := range v.Findings {
		parts[i] = string(f.Reason) + ": " + f.Message
	}
	return strings.Join(parts, "; ")
}
