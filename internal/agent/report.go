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
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
)

const (
	// reportTick is how often the agent looks for changed results, and so
	// the least time between two writes of its report.
	reportTick = 10 * time.Second
	// reportRetry is the wait after a write that failed, such as without the
	// CRD.
	reportRetry = time.Minute
	// maxReportMessage is the API's limit, in characters; here in bytes.
	maxReportMessage = 256
)

// nodeResult is what a check last saw on this node.
type nodeResult struct {
	result kur8iov1alpha1.CheckResult
	since  time.Time
	// seen: the result changed while this agent ran, so since is the real
	// time. Else since is the check's first run after the agent's start.
	seen    bool
	message string
}

// setResult records a check's result for the report. why is why the run, or
// one of its targets, had no answer.
func (r *Runner) setResult(check string, result kur8iov1alpha1.CheckResult, why error) {
	n := nodeResult{result: result, since: r.Clock.Now()}
	if why != nil {
		n.message = cutMessage(engine.Redact(why.Error()))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if was, ok := r.results[check]; ok {
		n.seen = true
		if was.result == result {
			n.since, n.seen = was.since, was.seen
		}
	}
	if r.results == nil {
		r.results = map[string]nodeResult{}
	}
	r.results[check] = n
}

// setWaiting records a run in which a plugin judged no fault but put off a
// target: a fault seen before may still be there, so the result stays.
func (r *Runner) setWaiting(check string) {
	r.mu.Lock()
	was, ok := r.results[check]
	r.mu.Unlock()
	if !ok || was.result == kur8iov1alpha1.CheckError {
		r.setResult(check, kur8iov1alpha1.CheckPass, nil)
	}
}

func cutMessage(s string) string {
	if len(s) <= maxReportMessage {
		return s
	}
	const marker = "…"
	i := maxReportMessage - len(marker)
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i] + marker
}

// reporter writes the NodeCheckReport of this node. It writes when a result
// changed and else every NodeCheckReportInterval, never on every run: with
// all nodes that would be several writes per second.
type reporter struct {
	node   string
	runner *Runner
	client client.Client
	// reader reads without a cache: a cache would watch the kind, and the
	// agent must run when an upgrade forgot its CRD.
	reader client.Reader

	written map[string]kur8iov1alpha1.CheckResult
	at      time.Time
	retryAt time.Time
	lastErr string
}

// run ends with ctx. It waits before the first pass, so that most checks have
// run once.
func (r *reporter) run(ctx context.Context) {
	t := time.NewTicker(reportTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.pass(ctx)
		}
	}
}

// pass writes the report if it is due.
func (r *reporter) pass(ctx context.Context) {
	now := r.runner.Clock.Now()
	node := r.runner.Store.Get().Node
	if node == nil || now.Before(r.retryAt) {
		return
	}
	r.runner.mu.Lock()
	results := maps.Clone(r.runner.results)
	r.runner.mu.Unlock()
	is := make(map[string]kur8iov1alpha1.CheckResult, len(results))
	for name, n := range results {
		is[name] = n.result
	}
	if maps.Equal(is, r.written) && now.Sub(r.at) < kur8iov1alpha1.NodeCheckReportInterval {
		return
	}
	log := logf.FromContext(ctx).WithName("report")
	if err := r.write(ctx, node, results, now); err != nil {
		r.retryAt = now.Add(reportRetry)
		if s := err.Error(); s != r.lastErr {
			r.lastErr = s
			log.Error(err, "Writing the results of the node's checks. Without the NodeCheckReport CRD, apply the CRDs of this version")
		}
		return
	}
	r.written, r.at, r.lastErr = is, now, ""
}

func (r *reporter) write(ctx context.Context, node *corev1.Node, results map[string]nodeResult, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	var obj kur8iov1alpha1.KuratioNodeCheckReport
	err := r.reader.Get(ctx, client.ObjectKey{Name: r.node}, &obj)
	if apierrors.IsNotFound(err) {
		// Kubernetes deletes the report with its node.
		obj = kur8iov1alpha1.KuratioNodeCheckReport{Name: r.node, OwnerReferences: []metav1.OwnerReference{{
			APIVersion: corev1.SchemeGroupVersion.String(), Kind: kindNode, Name: node.Name, UID: node.UID}}}
		err = r.client.Create(ctx, &obj)
	}
	if err != nil {
		return fmt.Errorf("node check report: %w", err)
	}
	obj.Status = reportStatus(results, obj.Status.Checks, now)
	if err := r.client.Status().Update(ctx, &obj); err != nil {
		return fmt.Errorf("updating the node check report: %w", err)
	}
	return nil
}

// reportStatus is the report of results. prev are the checks of the report
// before: a result that is the same since the agent's start keeps its time.
func reportStatus(results map[string]nodeResult, prev []kur8iov1alpha1.NodeCheckResult, now time.Time) kur8iov1alpha1.NodeCheckReportStatus {
	before := make(map[string]kur8iov1alpha1.NodeCheckResult, len(prev))
	for _, p := range prev {
		before[p.Name] = p
	}
	st := kur8iov1alpha1.NodeCheckReportStatus{ReportTime: new(metav1.NewTime(now)), CheckCount: int32(len(results))}
	for name, n := range results {
		c := kur8iov1alpha1.NodeCheckResult{Name: name, Result: n.result,
			LastTransitionTime: metav1.NewTime(n.since), Message: n.message}
		if p, ok := before[name]; ok && !n.seen && p.Result == n.result && p.LastTransitionTime.Before(&c.LastTransitionTime) {
			c.LastTransitionTime = p.LastTransitionTime
		}
		switch n.result {
		case kur8iov1alpha1.CheckFault:
			st.FaultCount++
		case kur8iov1alpha1.CheckError:
			st.ErrorCount++
		}
		st.Checks = append(st.Checks, c)
	}
	slices.SortFunc(st.Checks, func(a, b kur8iov1alpha1.NodeCheckResult) int { return cmp.Compare(a.Name, b.Name) })
	if len(st.Checks) > kur8iov1alpha1.MaxNodeCheckResults {
		st.Checks = st.Checks[:kur8iov1alpha1.MaxNodeCheckResults]
	}
	return st
}
