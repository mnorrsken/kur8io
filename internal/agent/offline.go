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
	"maps"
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
	"github.com/mnorrsken/kur8io/internal/agent/store"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/safety"
	"github.com/mnorrsken/kur8io/pkg/decision"
)

// OfflineAfter is how long the agent must have been without any API server
// before it runs a runbook on its own.
const OfflineAfter = 5 * time.Minute

// offlineState is the runner's memory for acting without the API.
type offlineState struct {
	// lostSince is when the runner lost its API client; zero while it has
	// one.
	lostSince time.Time
	// faultSince is when each check's current run of faults began.
	faultSince map[string]time.Time
	// running are the offline runs this process is in the middle of; a
	// report still "started" that is not here was cut off by a restart.
	running map[string]bool
	// evidence is the run of faults, by its start, whose evidence each check
	// has journaled.
	evidence map[string]time.Time
	// noted is the last offline journal message per check, so a hold is
	// journaled once, not on every run.
	noted map[string]string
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

// noteEvidence journals a fault's evidence when no incident could be written
// for it, once in a run of faults and after the check's for: it may be all
// that tells a human why the only API server is down.
func (r *Runner) noteEvidence(c *kur8iov1alpha1.KuratioCheck, o incident.Observation) {
	r.mu.Lock()
	since := r.off.faultSince[c.Name]
	r.mu.Unlock()
	if !o.Fault || len(o.Evidence) == 0 || since.IsZero() || r.Clock.Now().Sub(since) < c.Spec.For.Duration {
		return
	}
	var parts []string
	for _, e := range o.Evidence {
		if e.Value != "" {
			parts = append(parts, string(e.Name)+": "+e.Value)
		}
	}
	r.note(func() bool {
		if r.off.evidence == nil {
			r.off.evidence = map[string]time.Time{}
		}
		was := r.off.evidence[c.Name]
		r.off.evidence[c.Name] = since
		return !was.Equal(since)
	}, journal.Entry{Kind: journal.KindEvidence, Check: c.Name, Message: strings.Join(parts, "; ")})
}

// actOffline runs an offline runbook for a fault while the API is
// unreachable, if the safety gate, fed from the snapshot, lets it. The first
// choice goes first; the last resort follows once the first choice has run
// and the fault outlasted its verification window.
func (r *Runner) actOffline(ctx context.Context, c *kur8iov1alpha1.KuratioCheck, o incident.Observation) {
	now := r.Clock.Now()
	r.mu.Lock()
	lost, since := r.off.lostSince, r.off.faultSince[c.Name]
	r.mu.Unlock()
	if !o.Fault || lost.IsZero() || now.Sub(lost) < OfflineAfter || since.IsZero() ||
		now.Sub(since) < c.Spec.For.Duration {
		return
	}
	snap := r.Store.Get()
	first, last, msg := r.offlineRunbooks(ctx, c, o, snap.Runbooks)
	if first == nil {
		r.noteOffline(c.Name, msg)
		return
	}
	rb, lastResort := first, false
	// The first choice ran during this run of faults and did not end it.
	if tried, ran := lastOfflineRun(snap, first); last != nil && !tried.IsZero() && !tried.Before(since) {
		if wait := tried.Add(escalateAfter(first)); now.Before(wait) {
			r.noteOffline(c.Name, fmt.Sprintf("runbook %s ran at %s; the last resort %s may follow at %s",
				ran, tried.UTC().Format(time.RFC3339), last.Name, wait.UTC().Format(time.RFC3339)))
			return
		}
		rb, lastResort = last, true
	}
	lastRun, lastRunbook := lastOfflineRun(snap, rb)
	in := safety.Input{
		Now:     now,
		Policy:  snap.Policy,
		Runbook: rb,
		Target:  o.Target,
		// Its own node only, so the quorum is not asked: it cannot be read
		// without the API, and the node is down for the cluster already.
		Node:       snap.Node,
		History:    safety.History{LastRun: lastRun, LastRunbook: lastRunbook},
		LastResort: lastResort,
	}
	for _, s := range rb.Spec.Steps {
		in.Steps = append(in.Steps, safety.StepTarget{Action: s.Action.Type})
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
	head := fmt.Sprintf("ran runbook %s without the API (lost %s ago)", rb.Name, now.Sub(lost).Round(time.Second))
	if lastResort {
		head = fmt.Sprintf("ran the last resort %s without the API (lost %s ago; %s did not fix it)", rb.Name,
			now.Sub(lost).Round(time.Second), first.Name)
	}
	report := store.OfflineReport{ID: uid, Time: now, Check: c.Name, Runbook: rb.Name, Message: head + startedSuffix}
	// Written before the steps: a reboot may end the agent before it can
	// write anything else.
	r.mu.Lock()
	if r.off.running == nil {
		r.off.running = map[string]bool{}
	}
	r.off.running[uid] = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.off.running, uid)
		r.mu.Unlock()
	}()
	_ = r.Store.PutOfflineReport(report)
	var done []string
	for i := range rb.Spec.Steps {
		s := &rb.Spec.Steps[i]
		out, err := r.offlineStep(ctx, uid, rb.Name, s)
		if err != nil {
			report.Failed = true
			done = append(done, fmt.Sprintf("step %s failed: %v", s.Name, err))
			break
		}
		done = append(done, fmt.Sprintf("step %s: %s", s.Name, out))
	}
	report.Message = head + ": " + strings.Join(done, "; ")
	logf.FromContext(ctx).Info("Offline remediation", "check", c.Name, "runbook", rb.Name,
		"lastResort", lastResort, "failed", report.Failed)
	r.noteOffline(c.Name, report.Message)
	_ = r.Store.PutOfflineReport(report)
}

// lastOfflineRun is when the agent last ran rb on its own, or another runbook
// that does the same: two checks that see the same fault restart a unit once.
func lastOfflineRun(snap store.Snapshot, rb *kur8iov1alpha1.KuratioRunbook) (last time.Time, name string) {
	last, name = snap.OfflineRuns[rb.Name], rb.Name
	for i := range snap.Runbooks {
		o := &snap.Runbooks[i]
		if t := snap.OfflineRuns[o.Name]; t.After(last) && safety.SameActions(o, rb) {
			last, name = t, o.Name
		}
	}
	return last, name
}

// escalateAfter is how long the first choice gets to fix the fault before
// the last resort: its verification window, at least a minute.
func escalateAfter(rb *kur8iov1alpha1.KuratioRunbook) time.Duration {
	v := rb.Spec.Verification
	delay := v.Delay.Duration
	if delay <= 0 {
		delay = 30 * time.Second
	}
	return max(delay*time.Duration(v.Retries+1), time.Minute)
}

// offlineRunbooks returns the one matching first-choice offline runbook and
// the one matching last resort (nil if none), or why there is no first
// choice.
func (r *Runner) offlineRunbooks(ctx context.Context, c *kur8iov1alpha1.KuratioCheck, o incident.Observation,
	rbs []kur8iov1alpha1.KuratioRunbook) (first, last *kur8iov1alpha1.KuratioRunbook, why string) {
	evidence := make(map[string]string, len(o.Evidence))
	for _, e := range o.Evidence {
		evidence[string(e.Name)] = e.Value
	}
	vars := map[string]any{"evidence": evidence, "incident": map[string]any{}}
	var firsts, lasts []*kur8iov1alpha1.KuratioRunbook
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
		if rb.Spec.LastResort {
			lasts = append(lasts, rb)
		} else {
			firsts = append(firsts, rb)
		}
	}
	switch {
	case len(firsts) == 0 && len(lasts) > 0:
		return nil, nil, "only a last-resort runbook matches; it needs a first choice to fail first; waiting for the API"
	case len(firsts) == 0:
		return nil, nil, "no offline runbook matches; waiting for the API"
	case len(firsts) > 1:
		return nil, nil, "offline runbooks disagree (" + names(firsts) + "); waiting for the API"
	}
	if len(lasts) == 1 {
		last = lasts[0]
	}
	// Two last resorts disagree: the first choice still runs, nothing after.
	return firsts[0], last, ""
}

func names(rbs []*kur8iov1alpha1.KuratioRunbook) string {
	out := make([]string, len(rbs))
	for i, rb := range rbs {
		out[i] = rb.Name
	}
	return strings.Join(out, ", ")
}

// offlineStep runs one node action, journaled before and after like a step
// from a Remediation.
func (r *Runner) offlineStep(ctx context.Context, uid, runbook string, s *kur8iov1alpha1.Step) (string, error) {
	if !decision.NodeSide(s.Action) {
		return "", fmt.Errorf("type %s cannot run offline", s.Action.Type)
	}
	ctx, cancel := context.WithTimeout(ctx, actions.StepTimeout(s))
	defer cancel()
	entry := journal.Entry{Remediation: runbook, RemediationUID: uid, Step: string(s.Name),
		Action: string(s.Action.Type), Unit: unitOf(s.Action)}
	entry.Kind, entry.Time = journal.KindActionStart, r.Clock.Now()
	if err := r.Journal.Append(entry); err != nil {
		return "", fmt.Errorf("not run: the journal cannot be written: %w", err)
	}
	msg, err := r.Ops.Run(ctx, s.Action, false)
	entry.Kind, entry.Time, entry.Message = journal.KindActionEnd, r.Clock.Now(), msg
	if err != nil {
		entry.Error = err.Error()
	}
	_ = r.Journal.Append(entry)
	return msg, err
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

// reportOffline posts an Event on the node for each runbook run offline,
// once the API is back. A run still going is left for later; one cut off by
// a restart (the reboot it ran) is completed from the journal.
func (r *Runner) reportOffline(ctx context.Context, cl client.Client) {
	r.mu.Lock()
	r.off.noted = nil
	running := maps.Clone(r.off.running)
	r.mu.Unlock()
	for _, rep := range r.Store.Get().OfflineReports {
		if strings.HasSuffix(rep.Message, startedSuffix) {
			if running[rep.ID] {
				continue
			}
			rep = r.cutOff(rep)
		}
		typ := corev1.EventTypeNormal
		if rep.Failed {
			typ = corev1.EventTypeWarning
		}
		ev := &eventsv1.Event{
			Namespace:           metav1.NamespaceDefault,
			Name:                fmt.Sprintf("%s.kur8io-offline.%d", r.NodeName, rep.Time.UnixNano()),
			EventTime:           metav1.NewMicroTime(rep.Time),
			ReportingController: "kur8io.nlforge.se/agent",
			ReportingInstance:   r.NodeName,
			Action:              "OfflineRemediation",
			Reason:              "OfflineRemediation",
			Type:                typ,
			Regarding:           corev1.ObjectReference{APIVersion: "v1", Kind: kindNode, Name: r.NodeName},
			Note:                fmt.Sprintf("check %s: %s", rep.Check, rep.Message),
		}
		if len(ev.Note) > 1024 {
			ev.Note = ev.Note[:1024]
		}
		if err := cl.Create(ctx, ev); err != nil && !apierrors.IsAlreadyExists(err) {
			// The rest waits for the next time.
			return
		}
		_ = r.Store.DropOfflineReport(rep.ID)
	}
}

// startedSuffix ends the report of a run whose steps have not finished.
const startedSuffix = ": started"

// cutOff completes the report of a run the agent did not finish, from the
// journal's record of its steps.
func (r *Runner) cutOff(rep store.OfflineReport) store.OfflineReport {
	acts, _ := r.Journal.Actions()
	var keys []string
	for k := range acts {
		if strings.HasPrefix(k, rep.ID+"/") {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	var done []string
	for _, k := range keys {
		a, step := acts[k], strings.TrimPrefix(k, rep.ID+"/")
		switch {
		case a.Error != "":
			rep.Failed = true
			done = append(done, fmt.Sprintf("step %s failed: %s", step, a.Error))
		case a.Ended:
			done = append(done, fmt.Sprintf("step %s: %s", step, a.Message))
		case a.Type == string(kur8iov1alpha1.ActionRebootNode):
			done = append(done, fmt.Sprintf("step %s: the node went down for the reboot", step))
		default:
			rep.Failed = true
			done = append(done, fmt.Sprintf("step %s: the agent stopped during it; whether it ran is unknown", step))
		}
	}
	if len(done) == 0 {
		rep.Failed = true
		done = append(done, "the agent stopped before any step")
	}
	rep.Message = strings.TrimSuffix(rep.Message, startedSuffix) + ": " + strings.Join(done, "; ") +
		" (the agent restarted before it finished the report)"
	return rep
}

func gateFindings(v safety.Verdict) string {
	parts := make([]string, len(v.Findings))
	for i, f := range v.Findings {
		parts[i] = string(f.Reason) + ": " + f.Message
	}
	return strings.Join(parts, "; ")
}
