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
*/package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/actions"
	"github.com/mnorrsken/kur8io/internal/agent/journal"
	"github.com/mnorrsken/kur8io/internal/agent/nodeops"
	"github.com/mnorrsken/kur8io/internal/metrics"
	"github.com/mnorrsken/kur8io/internal/pluginclient"
	"github.com/mnorrsken/kur8io/pkg/decision"
)

// maxStepMessage matches the step message limit used by the controller.
const maxStepMessage = 1024

// Executor runs the node-side steps (RestartSystemdUnit, FreeMemory,
// RebootNode, ..., and plugin actions) of the Remediations for its node. The controller has already passed the safety gate and set
// the step to Running; the executor runs it and sets Succeeded or Failed.
//
// Every action is written to the journal before it runs and after it ends.
// A step whose start is in the journal is never run again: if the end is
// there too, its result is reported; if not, the agent stopped during the
// action, and the step fails rather than risk a second restart.
type Executor struct {
	client.Client
	NodeName string
	Ops      *nodeops.Ops
	Plugins  *pluginclient.Registry
	Journal  *journal.Journal
	Clock    clock.PassiveClock
	Recorder events.EventRecorder
}

// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratiochecks;kuratiorunbooks;kuratiopolicies,verbs=get;list;watch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratiopolicies/status,verbs=get;patch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioremediations,verbs=get;list;watch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioremediations/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioincidents,verbs=get;list;watch;create
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kuratioincidents/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kurationodecheckreports,verbs=get;create
// +kubebuilder:rbac:groups=kur8io.nlforge.se,resources=kurationodecheckreports/status,verbs=get;update
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=nodes/stats,verbs=get
// +kubebuilder:rbac:groups="",resources=services,verbs=list
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=discovery.k8s.io,resources=endpointslices,verbs=get;list;watch
// +kubebuilder:rbac:urls=/metrics,verbs=get

// Reconcile runs the node-side step of one Remediation, if it has one
// running.
func (x *Executor) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var rem kur8iov1alpha1.KuratioRemediation
	if err := x.Get(ctx, req.NamespacedName, &rem); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if rem.Spec.NodeName != x.NodeName || rem.Status.Phase != kur8iov1alpha1.RemediationRunning {
		return ctrl.Result{}, nil
	}
	var rb kur8iov1alpha1.KuratioRunbook
	if err := x.Get(ctx, client.ObjectKey{Name: rem.Spec.RunbookRef}, &rb); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if rb.Generation != rem.Spec.RunbookGeneration {
		// The controller skips it.
		return ctrl.Result{}, nil
	}

	base := rem.DeepCopy()
	for i := range rem.Status.Steps {
		s := &rem.Status.Steps[i]
		if s.Phase != kur8iov1alpha1.StepRunning {
			continue
		}
		spec := findStep(&rb, s.Name)
		if spec == nil || !decision.NodeSide(spec.Action) {
			return ctrl.Result{}, nil
		}
		if err := x.runStep(ctx, &rem, s, spec); err != nil {
			return ctrl.Result{}, err
		}
		break
	}
	if equalSteps(base.Status.Steps, rem.Status.Steps) {
		return ctrl.Result{}, nil
	}
	err := x.Status().Patch(ctx, &rem, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
	if apierrors.IsNotFound(err) {
		return ctrl.Result{}, nil
	}
	// On a conflict the step is retried, and the journal answers for it.
	return ctrl.Result{}, err
}

func (x *Executor) runStep(ctx context.Context, rem *kur8iov1alpha1.KuratioRemediation, s *kur8iov1alpha1.StepStatus,
	spec *kur8iov1alpha1.Step) error {
	now := x.Clock.Now()
	key := journal.ActionKey(string(rem.UID), string(s.Name))
	done, err := x.Journal.Actions()
	if err != nil {
		return fmt.Errorf("reading the journal: %w", err)
	}
	if a, ok := done[key]; ok {
		switch {
		case !a.Ended && a.Type == string(kur8iov1alpha1.ActionRebootNode):
			// The reboot took the agent down before it could write the end.
			x.end(s, now, spec, rem.Spec.DryRun, nil, "the node went down for the reboot")
		case !a.Ended:
			x.end(s, now, spec, rem.Spec.DryRun, errors.New(
				"the agent stopped during this action; whether it ran is unknown, so it is not repeated"), "")
		case a.Error != "":
			x.end(s, now, spec, rem.Spec.DryRun, errors.New(a.Error), "")
		default:
			x.end(s, now, spec, rem.Spec.DryRun, nil, a.Message)
		}
		return nil
	}

	if s.StartTime == nil {
		return nil
	}
	deadline := s.StartTime.Add(actions.StepTimeout(spec))
	if !now.Before(deadline) {
		// The controller times it out.
		return nil
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	entry := journal.Entry{Remediation: rem.Name, RemediationUID: string(rem.UID), Step: string(s.Name),
		Action: string(spec.Action.Type), Unit: unitOf(spec.Action), DryRun: rem.Spec.DryRun}
	if rem.Spec.DryRun {
		msg, err := x.run(ctx, rem, s, spec, true)
		entry.Kind, entry.Message, entry.Time = journal.KindActionEnd, msg, now
		if err != nil {
			entry.Error = err.Error()
		}
		if jerr := x.Journal.Append(entry); jerr != nil {
			return fmt.Errorf("writing the journal: %w", jerr)
		}
		x.end(s, now, spec, true, err, msg)
		return nil
	}

	// Nothing runs that the journal does not know about.
	entry.Kind, entry.Time = journal.KindActionStart, now
	if err := x.Journal.Append(entry); err != nil {
		x.end(s, now, spec, false, fmt.Errorf("not run: the journal cannot be written: %w", err), "")
		return nil
	}
	msg, runErr := x.run(ctx, rem, s, spec, false)
	end := x.Clock.Now()
	entry.Kind, entry.Time, entry.Message = journal.KindActionEnd, end, msg
	if runErr != nil {
		entry.Error = runErr.Error()
	}
	if err := x.Journal.Append(entry); err != nil {
		// The status still gets the result; only a crash right now would
		// leave the step unknown.
		_ = err
	}
	x.end(s, end, spec, false, runErr, msg)
	if x.Recorder != nil {
		typ, note := corev1.EventTypeNormal, msg
		reason := string(spec.Action.Type) + "Done"
		if runErr != nil {
			typ, reason, note = corev1.EventTypeWarning, string(spec.Action.Type)+"Failed", runErr.Error()
		}
		x.Recorder.Eventf(rem, nil, typ, reason, string(spec.Action.Type), "node %s: %s", x.NodeName, note)
	}
	return nil
}

// run runs one node-side action: a plugin's through the plugin, the others
// through the node operations. A plugin action runs only if the Policy, read
// right now, lists it.
func (x *Executor) run(ctx context.Context, rem *kur8iov1alpha1.KuratioRemediation, s *kur8iov1alpha1.StepStatus,
	spec *kur8iov1alpha1.Step, dryRun bool) (string, error) {
	if spec.Action.Type != kur8iov1alpha1.ActionPlugin {
		return x.Ops.Run(ctx, spec.Action, dryRun)
	}
	if x.Plugins == nil || spec.Action.Plugin == nil {
		return "", errors.New("this agent calls no plugins")
	}
	var pol kur8iov1alpha1.KuratioPolicy
	if err := x.Get(ctx, client.ObjectKey{Name: kur8iov1alpha1.PolicyName}, &pol); err != nil {
		return "", fmt.Errorf("reading the Policy: %w", err)
	}
	return x.Plugins.Act(ctx, &pol, spec.Action.Plugin, rem.Spec.Target, rem.Name, string(s.Name), dryRun)
}

// unitOf is the unit a RestartSystemdUnit action names, for the journal.
func unitOf(a kur8iov1alpha1.Action) string {
	if a.RestartSystemdUnit != nil {
		return a.RestartSystemdUnit.Unit
	}
	return ""
}

// end sets a step's final phase.
func (x *Executor) end(s *kur8iov1alpha1.StepStatus, at time.Time, spec *kur8iov1alpha1.Step, dryRun bool,
	err error, msg string) {
	t := metav1.NewTime(at)
	s.CompletionTime = &t
	s.Phase, s.Message = kur8iov1alpha1.StepSucceeded, msg
	if err != nil {
		s.Phase, s.Message = kur8iov1alpha1.StepFailed, err.Error()
	}
	if len(s.Message) > maxStepMessage {
		s.Message = s.Message[:maxStepMessage]
	}
	metrics.Steps.WithLabelValues(string(spec.Action.Type), string(s.Phase), metrics.Bool(dryRun)).Inc()
}

func findStep(rb *kur8iov1alpha1.KuratioRunbook, name kur8iov1alpha1.RuleName) *kur8iov1alpha1.Step {
	for i := range rb.Spec.Steps {
		if rb.Spec.Steps[i].Name == name {
			return &rb.Spec.Steps[i]
		}
	}
	return nil
}

func equalSteps(a, b []kur8iov1alpha1.StepStatus) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Phase != b[i].Phase || a[i].Message != b[i].Message {
			return false
		}
	}
	return true
}

// SetupWithManager registers the executor. The manager's cache holds only
// this node's Remediations.
func (x *Executor) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kur8iov1alpha1.KuratioRemediation{}).
		Named("agent-remediation").
		Complete(x)
}
