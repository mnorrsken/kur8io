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

// Package metrics defines Kuratio's Prometheus metrics. They are registered
// in controller-runtime's registry, so they are served on the manager's
// existing /metrics endpoint next to the controller-runtime metrics.
//
// Counters count events as they happen in the leader. Gauges of current
// state (incidents by phase, open breakers, ...) come from State, which reads
// the informer cache at scrape time and reports only on the leader, so
// summing over replicas does not double them.
package metrics

import (
	"cmp"
	"context"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const namespace = "kur8io"

// Label names used by more than one metric.
const (
	labelResult  = "result"
	labelCheck   = "check"
	labelPhase   = "phase"
	labelRunbook = "runbook"
	labelDryRun  = "dry_run"
	labelReason  = "reason"
)

var (
	// CheckRuns counts runs of Kubernetes-source checks by result (Pass,
	// Fault, Error).
	CheckRuns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "check_runs_total",
		Help: "Runs of Kubernetes-source checks by check and result.",
	}, []string{labelCheck, labelResult})

	// CheckEvaluationErrors counts objects on which faultWhen failed.
	CheckEvaluationErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "check_evaluation_errors_total",
		Help: "Objects on which a check's faultWhen could not be evaluated.",
	}, []string{labelCheck})

	// CELEvaluations times every CEL evaluation by where the expression is
	// used and the result (ok, error, timeout).
	CELEvaluations = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Name: "cel_evaluation_duration_seconds",
		Help: "Time of CEL evaluations by expression kind and result.",
		// Up to the default 100 ms limit.
		Buckets: []float64{0.0001, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1},
	}, []string{"kind", labelResult})

	// IncidentTransitions counts phase changes. reason is the Undiagnosed
	// reason, empty for other phases.
	IncidentTransitions = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "incident_transitions_total",
		Help: "Incident phase changes by domain, new phase and Undiagnosed reason.",
	}, []string{"domain", labelPhase, labelReason})

	// GateVerdicts counts safety-gate decisions by outcome.
	GateVerdicts = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "safety_gate_verdicts_total",
		Help: "Safety-gate decisions by outcome (Proceed, Wait, Refuse). A waiting remediation is counted each time it is checked again.",
	}, []string{"outcome"})

	// GateFindings counts the rules that blocked a remediation.
	GateFindings = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "safety_gate_findings_total",
		Help: "Safety-gate findings by reason and outcome.",
	}, []string{labelReason, "outcome"})

	// Steps counts finished remediation steps.
	Steps = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "remediation_steps_total",
		Help: "Finished remediation steps by action, phase (Succeeded, Failed, Skipped) and dry run.",
	}, []string{"action", labelPhase, labelDryRun})

	// Verifications counts verification runs by result (pass, fail).
	Verifications = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "verification_runs_total",
		Help: "Verification runs by runbook and result (pass, fail).",
	}, []string{labelRunbook, labelResult})

	// Remediations counts remediations that reached a final phase.
	Remediations = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "remediations_finished_total",
		Help: "Remediations that reached a final phase, by runbook, phase and dry run.",
	}, []string{labelRunbook, labelPhase, labelDryRun})

	// BreakersOpened counts circuit breakers that opened.
	BreakersOpened = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "circuit_breakers_opened_total",
		Help: "Circuit breakers opened, by runbook.",
	}, []string{labelRunbook})

	// Notifications counts notices about Undiagnosed incidents.
	Notifications = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "notifications_total",
		Help: "Notices about Undiagnosed incidents, by channel (webhook, alertmanager), status (undiagnosed, resolved) and result (ok, error).",
	}, []string{"channel", "status", labelResult})
)

// Node agent metrics, served on the agent's own port.
var (
	// AgentCheckRuns counts the agent's node-check runs by result (Pass,
	// Fault, Error).
	AgentCheckRuns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Subsystem: "agent", Name: "check_runs_total",
		Help: "Node-check runs of the agent by check and result.",
	}, []string{labelCheck, labelResult})

	// AgentSyncs counts writes of check results to the API by result (ok,
	// failed). Failures mean the agent works from its snapshot and journal.
	AgentSyncs = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Subsystem: "agent", Name: "api_syncs_total",
		Help: "Writes of node-check results to the API server by result.",
	}, []string{labelResult})

	// PluginCalls counts the agent's calls to plugins by plugin, RPC
	// (Describe, Probe, Act) and result (ok, error).
	PluginCalls = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: "plugin_calls_total",
		Help: "Calls of the node agent to plugins by plugin, RPC and result.",
	}, []string{"plugin", "rpc", labelResult})
)

func init() {
	crmetrics.Registry.MustRegister(CheckRuns, CheckEvaluationErrors, CELEvaluations, IncidentTransitions,
		GateVerdicts, GateFindings, Steps, Verifications, Remediations, BreakersOpened, Notifications,
		AgentCheckRuns, AgentSyncs, PluginCalls)
}

// Bool is a label value for a bool.
func Bool(b bool) string { return strconv.FormatBool(b) }

var (
	incidentsDesc = prometheus.NewDesc(namespace+"_incidents",
		"Incidents by domain and phase.", []string{"domain", labelPhase}, nil)
	activeDesc = prometheus.NewDesc(namespace+"_remediations_active",
		"Remediations not yet in a final phase, by phase.", []string{labelPhase}, nil)
	blockedDesc = prometheus.NewDesc(namespace+"_remediations_blocked",
		"Remediations not yet in a final phase that are waiting, by the reason of their Progressing condition.",
		[]string{labelReason}, nil)
	breakersDesc = prometheus.NewDesc(namespace+"_circuit_breakers_open",
		"Open circuit breakers, by runbook.", []string{labelRunbook}, nil)
	invalidDesc = prometheus.NewDesc(namespace+"_invalid_objects",
		"Checks, Runbooks and Policies whose Ready condition is False.", []string{"kind"}, nil)
	pausedDesc = prometheus.NewDesc(namespace+"_paused",
		"1 when the cluster Policy pauses all actions.", nil, nil)
)

// State is a collector of gauges read from the informer cache at scrape
// time. It reports nothing until this replica is the leader.
type State struct {
	Reader client.Reader
	// Leader reports whether this replica leads. nil means always.
	Leader func() bool
	// PolicyName is the Policy whose pause counts for all. Empty means the
	// cluster Policy.
	PolicyName string
}

// Describe implements prometheus.Collector.
func (s *State) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{incidentsDesc, activeDesc, blockedDesc, breakersDesc, invalidDesc, pausedDesc} {
		ch <- d
	}
}

// Collect implements prometheus.Collector.
func (s *State) Collect(ch chan<- prometheus.Metric) {
	if s.Leader != nil && !s.Leader() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var incs kur8iov1alpha1.KuratioIncidentList
	if err := s.Reader.List(ctx, &incs); err != nil {
		ch <- prometheus.NewInvalidMetric(incidentsDesc, err)
	} else {
		type key struct{ domain, phase string }
		n := map[key]float64{}
		for _, inc := range incs.Items {
			n[key{string(inc.Spec.Domain), string(inc.Status.Phase)}]++
		}
		for k, v := range n {
			ch <- prometheus.MustNewConstMetric(incidentsDesc, prometheus.GaugeValue, v, k.domain, k.phase)
		}
	}

	var rems kur8iov1alpha1.KuratioRemediationList
	if err := s.Reader.List(ctx, &rems); err != nil {
		ch <- prometheus.NewInvalidMetric(activeDesc, err)
	} else {
		active, blocked := map[string]float64{}, map[string]float64{}
		for _, r := range rems.Items {
			switch r.Status.Phase {
			case kur8iov1alpha1.RemediationSucceeded, kur8iov1alpha1.RemediationFailed,
				kur8iov1alpha1.RemediationRejected, kur8iov1alpha1.RemediationSkipped:
				continue
			}
			active[string(r.Status.Phase)]++
			if c := meta.FindStatusCondition(r.Status.Conditions, kur8iov1alpha1.ConditionProgressing); c != nil && c.Status == metav1.ConditionFalse {
				blocked[c.Reason]++
			}
		}
		for p, v := range active {
			ch <- prometheus.MustNewConstMetric(activeDesc, prometheus.GaugeValue, v, p)
		}
		for r, v := range blocked {
			ch <- prometheus.MustNewConstMetric(blockedDesc, prometheus.GaugeValue, v, r)
		}
	}

	var rbs kur8iov1alpha1.KuratioRunbookList
	invalid := map[string]float64{}
	if err := s.Reader.List(ctx, &rbs); err != nil {
		ch <- prometheus.NewInvalidMetric(breakersDesc, err)
	} else {
		for _, rb := range rbs.Items {
			open := 0.0
			for _, b := range rb.Status.Breakers {
				if b.Open {
					open++
				}
			}
			if open > 0 {
				ch <- prometheus.MustNewConstMetric(breakersDesc, prometheus.GaugeValue, open, rb.Name)
			}
			if notReady(rb.Status.Conditions) {
				invalid["Runbook"]++
			}
		}
	}
	var checks kur8iov1alpha1.KuratioCheckList
	if err := s.Reader.List(ctx, &checks); err == nil {
		for _, c := range checks.Items {
			if notReady(c.Status.Conditions) {
				invalid["Check"]++
			}
		}
	}
	var policies kur8iov1alpha1.KuratioPolicyList
	paused := 0.0
	name := cmp.Or(s.PolicyName, kur8iov1alpha1.PolicyName)
	if err := s.Reader.List(ctx, &policies); err == nil {
		for _, p := range policies.Items {
			if notReady(p.Status.Conditions) {
				invalid["Policy"]++
			}
			if p.Name == name &&
				(p.Spec.Paused || p.Annotations[kur8iov1alpha1.PauseAnnotation] == "true") {
				paused = 1
			}
		}
	}
	for _, kind := range []string{"Check", "Runbook", "Policy"} {
		ch <- prometheus.MustNewConstMetric(invalidDesc, prometheus.GaugeValue, invalid[kind], kind)
	}
	ch <- prometheus.MustNewConstMetric(pausedDesc, prometheus.GaugeValue, paused)
}

func notReady(conds []metav1.Condition) bool {
	c := meta.FindStatusCondition(conds, kur8iov1alpha1.ConditionReady)
	return c != nil && c.Status == metav1.ConditionFalse
}
