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

// Package cnpg is the plugin for PostgreSQL clusters run by CloudNativePG.
// It reads the Cluster objects, the instances' pods and logs, and what each
// instance manager says about its server. It has no database password.
//
// It acts on replicas only, and only while the primary is healthy: it
// restarts one that does not get on, and asks the CloudNativePG operator to
// make one again whose data is of no use.
package cnpg

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/version"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

// Name of the plugin.
const Name = "cnpg"

// The plugin's actions.
const (
	ActionRestartReplica  = "RestartReplica"
	ActionRecreateReplica = "RecreateReplica"
	// ParamReason is what RecreateReplica must find again before it acts:
	// one of the classes.
	ParamReason = "reason"
)

// Timeout bounds each API call of the plugin's clients.
const Timeout = 8 * time.Second

const (
	// unrecoverable is CloudNativePG's own request to make a replica again:
	// its operator deletes the pod and its volumes and copies the primary.
	unrecoverable = "alpha.cnpg.io/unrecoverable"
	// minVersion is the first CloudNativePG that does so for a pod that is
	// not ready. An older one would ignore the annotation, and act on it
	// after an upgrade.
	minVersion = "1.28.2"

	clusterLabel = "cnpg.io/cluster"
	roleLabel    = "cnpg.io/podRole"
	container    = "postgres"
	crashLoop    = "CrashLoopBackOff"
	kindPod      = "Pod"
	kindCluster  = "Cluster"

	// probeGap is the time between two looks at a replica that gets no WAL
	// from the primary, to see whether it gets on by itself (from the WAL
	// archive), and actGap the same before an action.
	probeGap = 10 * time.Second
	actGap   = 30 * time.Second
	// recentCrash is how long after its last exit a container counts as
	// crashing, unless it has run for steadyAfter.
	recentCrash = 10 * time.Minute
	steadyAfter = 2 * time.Minute
	// minRestarts is how often the server must have stopped before the
	// reason counts as lasting.
	minRestarts = 2
	// takeUp is how long RecreateReplica waits for the operator.
	takeUp     = 2 * time.Minute
	takeUpPoll = 2 * time.Second
	// settled is how long a new primary must have been one before the move
	// counts as over.
	settled = 5 * time.Minute
	// parallel caps the replicas looked at in detail at the same time.
	parallel = 64

	keyTargets, keyKind, keyNamespace, keyName, keyDetail = "targets", "kind", "namespace", "name", "detail"
)

// States of a replica.
const (
	stateHealthy     = "streaming"
	stateFenced      = "fenced"
	stateDiverged    = "diverged"
	stateCreating    = "creating"
	stateRecovering  = "recovering"
	stateNotStarted  = "not-started"
	stateTerminating = "terminating"
	stateStuck       = "not-streaming"
	stateStarting    = "starting"
	stateCrashing    = "crashing"
	stateUnreachable = "unreachable"
)

const (
	phaseHealthy = "Cluster in healthy state"
	phaseWaiting = "Waiting for the instances to become active"
	// These can outlast what they name, see (*view).over.
	phaseFailover   = "Failing over"
	phaseSwitchover = "Switchover in progress"
	phaseCreating   = "Creating a new replica"
)

// humanPhases are the phases CloudNativePG does not leave by itself.
var humanPhases = []string{
	"Cluster is unrecoverable and needs manual intervention",
	"Not enough disk space",
	"Waiting for user action",
	"Cluster cannot proceed to reconciliation due to an unknown plugin being required",
	"Cluster cannot proceed to reconciliation due to an error while interacting with plugins",
	"Cluster has incomplete or invalid image catalog",
	"Cluster cannot execute instance online upgrade due to missing architecture binary",
	"Unable to create required cluster objects",
	"Invalid cluster definition",
}

var clusters = schema.GroupVersionResource{Group: "postgresql.cnpg.io", Version: "v1", Resource: "clusters"}

// Plugin watches the CloudNativePG clusters.
type Plugin struct {
	// Namespaces to look in; empty means all.
	Namespaces []string
	Kube       kubernetes.Interface
	Dynamic    dynamic.Interface
	// Node and NodeIP are where the plugin runs, to say from where an
	// instance does not answer.
	Node, NodeIP string

	// For tests; nil and zero mean the real ones.
	Now       func() time.Time
	StatusURL func(*corev1.Pod) string
	Logs      func(ctx context.Context, pod *corev1.Pod, previous bool) (io.ReadCloser, error)
	// ProbeGap, ActGap, TakeUp and TakeUpPoll replace the constants.
	ProbeGap, ActGap, TakeUp, TakeUpPoll time.Duration
}

func (p *Plugin) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// SDK returns the plugin's description for sdk.ServeGroup.
func (p *Plugin) SDK(v string) *sdk.Plugin {
	return &sdk.Plugin{Name: Name, Version: v, Probes: []sdk.Probe{
		{
			Name: "Replicas",
			Description: "The replicas that get no WAL from their primary and do not get on by themselves, one " +
				"target each: the instance's Pod. Values: cluster, broken, state, reason (damaged, outdated, " +
				"diverged or empty: why the data is of no use), detail, safe (the primary and the cluster allow a " +
				"repair), unsafeReason, waiting (other broken replicas of the cluster whose repair has to wait). " +
				"Without broken there is unknown (why nobody can say) or later (what its repair waits for).",
			Run: p.replicas,
		},
		{
			Name: "Clusters",
			Description: "Every Cluster that is not hibernated, one target each. Values: phase, phaseReason, " +
				"blocked (needs a human), primary, primaryProblem, instances, readyInstances, archivingProblem, " +
				"backupProblem.",
			Run: p.clusterStates,
		},
	}, Actions: []sdk.Action{
		{
			Name: ActionRestartReplica,
			Description: "Deletes the pod of a replica whose server runs but gets no WAL and does not get on, " +
				"while the primary is healthy. Its volumes stay.",
			Risk: sdk.RiskLow, DryRun: true,
			Run: p.restart,
		},
		{
			Name: ActionRecreateReplica,
			Description: "Asks the CloudNativePG operator to delete a replica with its volumes and to copy the " +
				"primary again. Only while the primary is healthy, and only if the replica's data is of no use " +
				"for the given reason. Needs CloudNativePG " + minVersion + ".",
			Params: []sdk.Param{{Name: ParamReason, Required: true,
				Description: "damaged, outdated or diverged: what must be wrong with the data"}},
			Risk: sdk.RiskHigh, DryRun: true,
			Run: p.recreate,
		},
	}}
}

// namespaces to list, "" for all.
func (p *Plugin) namespaces() []string {
	if len(p.Namespaces) == 0 {
		return []string{metav1.NamespaceAll}
	}
	return p.Namespaces
}

// view is one cluster with its instances' pods by name.
type view struct {
	*cluster
	pods map[string]*corev1.Pod
	now  time.Time
}

// instancePods lists the instances' pods by namespace/cluster and pod name.
func (p *Plugin) instancePods(ctx context.Context, ns string) (map[string]map[string]*corev1.Pod, error) {
	list, err := p.Kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: roleLabel + "=instance"})
	if err != nil {
		return nil, fmt.Errorf("listing the instances' pods: %w", err)
	}
	out := map[string]map[string]*corev1.Pod{}
	for i := range list.Items {
		pod := &list.Items[i]
		key := pod.Namespace + "/" + pod.Labels[clusterLabel]
		if out[key] == nil {
			out[key] = map[string]*corev1.Pod{}
		}
		out[key][pod.Name] = pod
	}
	return out, nil
}

// views lists the clusters somebody expects to work.
func (p *Plugin) views(ctx context.Context) ([]*view, error) {
	var out []*view
	for _, ns := range p.namespaces() {
		list, err := p.Dynamic.Resource(clusters).Namespace(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("listing Clusters: %w", err)
		}
		pods, err := p.instancePods(ctx, ns)
		if err != nil {
			return nil, err
		}
		for i := range list.Items {
			c, err := toCluster(list.Items[i].Object)
			if err != nil {
				return nil, err
			}
			if c.off() == "" {
				out = append(out, &view{cluster: c, pods: pods[c.Namespace+"/"+c.Name], now: p.now()})
			}
		}
	}
	return out, nil
}

func podReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// primaryProblem says why the cluster has no healthy primary, as far as the
// API server knows.
func (v *view) primaryProblem() string {
	s := v.Status
	switch {
	case s.CurrentPrimary == "":
		return "the cluster has no primary"
	case s.CurrentPrimary != s.TargetPrimary:
		return fmt.Sprintf("the primary moves from %s to %s", s.CurrentPrimary, s.TargetPrimary)
	}
	pod := v.pods[s.CurrentPrimary]
	switch {
	case pod == nil:
		return "the primary " + s.CurrentPrimary + " has no pod"
	case pod.DeletionTimestamp != nil:
		return "the primary " + s.CurrentPrimary + " is being deleted"
	case !podReady(pod):
		return "the primary " + s.CurrentPrimary + " is not ready"
	}
	return ""
}

// later is an error that passes by itself, or that another check reports: the
// replica is not judged now, on purpose.
type later struct{ error }

// primary asks the primary, and fails unless it is one and works.
func (p *Plugin) primary(ctx context.Context, v *view) (*pgStatus, error) {
	if why := v.primaryProblem(); why != "" {
		// The probe Clusters reports it.
		return nil, later{errors.New(why)}
	}
	s, err := p.status(ctx, v.pods[v.Status.CurrentPrimary])
	switch {
	case err != nil:
		return nil, err
	case !s.IsPrimary:
		return nil, fmt.Errorf("instance %s says it is no primary", v.Status.CurrentPrimary)
	case s.CurrentLSN == "" || s.SystemID == "":
		return nil, fmt.Errorf("instance %s does not say where its WAL is", v.Status.CurrentPrimary)
	}
	return s, nil
}

// postgres returns the state of the server's container.
func postgres(pod *corev1.Pod) *corev1.ContainerStatus {
	for i := range pod.Status.ContainerStatuses {
		if pod.Status.ContainerStatuses[i].Name == container {
			return &pod.Status.ContainerStatuses[i]
		}
	}
	return nil
}

// notStarted describes a pod whose server has never started: a copy is
// being made, or something is in the way.
func notStarted(pod *corev1.Pod) (state, detail string) {
	for _, c := range pod.Status.InitContainerStatuses {
		if c.State.Running != nil {
			return stateCreating, ""
		}
		if w := c.State.Waiting; w != nil && w.Reason != "PodInitializing" {
			return stateNotStarted, text(c.Name+":", w.Reason, w.Message)
		}
		if t := c.State.Terminated; t != nil && t.ExitCode != 0 {
			return stateNotStarted, text(c.Name+":", t.Reason, t.Message)
		}
	}
	if c := postgres(pod); c != nil && c.State.Waiting != nil && c.State.Waiting.Reason != "PodInitializing" {
		return stateNotStarted, text(c.State.Waiting.Reason, c.State.Waiting.Message)
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
			return stateNotStarted, text(c.Reason, c.Message)
		}
	}
	return stateNotStarted, "pod " + string(pod.Status.Phase)
}

// crashing: the server's container is down, or was a moment ago and has not
// run steadily since.
func crashing(c *corev1.ContainerStatus, now time.Time) bool {
	if c.State.Running == nil {
		return true
	}
	t := c.LastTerminationState.Terminated
	return t != nil && c.RestartCount >= minRestarts && now.Sub(t.FinishedAt.Time) < recentCrash &&
		now.Sub(c.State.Running.StartedAt.Time) < steadyAfter
}

// replica is what is wrong with one.
type replica struct {
	state string
	// broken: it gets no WAL from the primary and does not get on.
	broken bool
	// class says why its data is of no use, if that is proven.
	class, detail string
	// systemID and paused are only known of a server that runs.
	systemID string
	paused   bool
}

// diagnose looks at one replica, twice with gap between if it runs without
// the primary's WAL. An error means nobody can say.
func (p *Plugin) diagnose(ctx context.Context, v *view, prim *pgStatus, pod *corev1.Pod, gap time.Duration) (replica, error) {
	if pod.DeletionTimestamp != nil {
		// The timestamp is when the pod should have been gone.
		return replica{state: stateTerminating, broken: p.now().After(pod.DeletionTimestamp.Time)}, nil
	}
	if d, ok := v.Status.DivergedInstances[pod.Name]; ok {
		return replica{state: stateDiverged, broken: true, class: ClassDiverged, detail: fmt.Sprintf(
			"CloudNativePG: it replayed up to %s on timeline %d, the primary's timeline %d left at %s",
			d.ReplayLSN, d.TimelineID, d.PrimaryTimelineID, d.ForkLSN)}, nil
	}
	if one, _ := v.fenced(pod.Name); one {
		return replica{state: stateFenced}, nil
	}
	c := postgres(pod)
	if c == nil || (c.State.Running == nil && c.State.Terminated == nil && c.LastTerminationState.Terminated == nil) {
		state, detail := notStarted(pod)
		return replica{state: state, broken: state != stateCreating, detail: detail}, nil
	}
	crash := crashing(c, p.now())
	if prim.follower(pod.Name) && !crash {
		return replica{state: stateHealthy}, nil
	}
	r := replica{state: stateCrashing, broken: true}
	if !crash {
		first, err := p.status(ctx, pod)
		var down *downError
		switch {
		case errors.As(err, &down):
			r.state = stateStarting
		case err != nil:
			return replica{state: stateUnreachable, broken: true, detail: short(err.Error(), maxUnknown)}, nil
		default:
			if first.IsPrimary {
				return replica{}, fmt.Errorf("instance %s says it is a primary", pod.Name)
			}
			moves, err := p.moves(ctx, v, pod, first, gap)
			if err != nil {
				return replica{}, err
			}
			if moves {
				return replica{state: stateRecovering}, nil
			}
			r.state, r.systemID, r.paused = stateStuck, first.SystemID, first.Paused
			if d := first.Divergence; d != nil {
				r.class = ClassDiverged
				r.detail = fmt.Sprintf("it replayed up to %s, the primary's timeline left at %s", d.ReplayLSN, d.ForkLSN)
				return r, nil
			}
		}
	}
	return p.readReason(ctx, prim, pod, c, r)
}

// moves reports whether a replica without the primary's WAL gets on: it
// connects, or replays more WAL.
func (p *Plugin) moves(ctx context.Context, v *view, pod *corev1.Pod, first *pgStatus, gap time.Duration) (bool, error) {
	if first.Rewinding || first.MightBeUnavailable || first.Upgrading {
		return true, nil
	}
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-time.After(gap):
	}
	second, err := p.status(ctx, pod)
	if err != nil {
		return false, err
	}
	prim, err := p.primary(ctx, v)
	if err != nil {
		return false, err
	}
	return prim.follower(pod.Name) || second.ReplayLSN != first.ReplayLSN || second.ReceivedLSN != first.ReceivedLSN, nil
}

// readReason looks in the log for the reason the data is of no use.
func (p *Plugin) readReason(ctx context.Context, prim *pgStatus, pod *corev1.Pod, c *corev1.ContainerStatus,
	r replica) (replica, error) {
	l, err := p.readLog(ctx, pod, false)
	if err != nil {
		// The replica is broken all the same; only the reason is unknown.
		r.detail = text(err.Error())
		return r, nil
	}
	if r.state == stateCrashing && l.stopped.class == "" && l.stopped.detail == "" && c.RestartCount > 0 &&
		c.State.Running != nil {
		// It has just started again: the log before this one has the reason.
		if l, err = p.readLog(ctx, pod, true); err != nil {
			r.detail = text(err.Error())
			return r, nil
		}
	}
	if r.state == stateStarting && l.recovering {
		return replica{state: stateRecovering}, nil
	}
	f := l.running
	if r.state == stateCrashing {
		f = l.stopped
		if c.RestartCount < minRestarts {
			f.class = ""
		}
	}
	if f.lsn != "" && !past(prim.CurrentLSN, f.lsn) {
		f.class = ""
	}
	r.class, r.detail = f.class, cmp.Or(f.detail, l.receiver)
	return r, nil
}

func (p *Plugin) readLog(ctx context.Context, pod *corev1.Pod, previous bool) (logs, error) {
	open := p.Logs
	if open == nil {
		open = func(ctx context.Context, pod *corev1.Pod, previous bool) (io.ReadCloser, error) {
			return p.Kube.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, &corev1.PodLogOptions{Container: container,
				Previous: previous, TailLines: new(int64(logTail))}).Stream(ctx)
		}
	}
	rd, err := open(ctx, pod, previous)
	if err != nil {
		return logs{}, fmt.Errorf("reading the log of %s: %w", pod.Name, err)
	}
	defer func() { _ = rd.Close() }()
	return readLogs(rd, p.now())
}

// over reports whether the work that the cluster's phase names is done. The
// operator sets the phase back only when every instance is ready, so one
// broken replica can keep an old phase for good.
func (v *view) over() bool {
	switch v.Status.Phase {
	case phaseHealthy, phaseWaiting:
		return true
	case phaseFailover, phaseSwitchover:
		since, err := time.Parse(time.RFC3339, v.Status.CurrentPrimaryTimestamp)
		return err == nil && v.primaryProblem() == "" && v.now.Sub(since) >= settled
	case phaseCreating:
		// refuse looks for one that is still being copied.
		return len(v.pods) >= v.Spec.Instances
	}
	return false
}

// refusal is why a replica must be left alone; the zero value allows a
// repair. later: this passes by itself, so the repair only has to wait.
type refusal struct {
	why   string
	later bool
}

// refuse says why the replica must be left alone now. Everything it cannot
// read refuses.
func (v *view) refuse(prim *pgStatus, pod *corev1.Pod, r replica) refusal {
	if why := v.off(); why != "" {
		return refusal{why: why}
	}
	if _, all := v.fenced(pod.Name); all {
		return refusal{why: "the whole cluster is fenced"}
	}
	switch s := v.Status; {
	case v.follows():
		return refusal{why: "the cluster is a replica of another cluster"}
	case v.Spec.Instances < 2:
		return refusal{why: "the cluster has a single instance"}
	case !v.over():
		return refusal{why: fmt.Sprintf("the cluster is in phase %q", s.Phase), later: !slices.Contains(humanPhases, s.Phase)}
	case v.primaryProblem() != "":
		return refusal{why: v.primaryProblem(), later: true}
	case pod.Name == s.CurrentPrimary || pod.Name == s.TargetPrimary:
		return refusal{why: pod.Name + " is the primary"}
	case !prim.IsPrimary || prim.MightBeUnavailable || prim.Upgrading:
		return refusal{why: "the primary is not steady", later: true}
	case prim.SystemID != s.SystemID:
		return refusal{why: "the primary's system ID is not the cluster's"}
	case r.systemID != "" && r.systemID != s.SystemID:
		return refusal{why: "the replica's system ID is not the cluster's"}
	case r.paused:
		return refusal{why: "somebody paused the replay of WAL"}
	}
	if pod.Annotations[unrecoverable] != "" {
		return refusal{why: "it is already marked to be made again", later: true}
	}
	for _, name := range names(v.pods) {
		x := v.pods[name]
		if name == pod.Name || name == v.Status.CurrentPrimary {
			continue
		}
		if x.DeletionTimestamp != nil || x.Annotations[unrecoverable] != "" || x.Status.Phase == corev1.PodPending {
			return refusal{why: "instance " + name + " is being replaced", later: true}
		}
	}
	return refusal{}
}

// refuseRecreate is refuse for RecreateReplica, which needs more of the
// operator.
func (v *view) refuseRecreate(prim *pgStatus, pod *corev1.Pod, r replica) refusal {
	if no := v.refuse(prim, pod, r); no.why != "" {
		return no
	}
	have, err := version.ParseGeneric(prim.Version)
	if err != nil {
		return refusal{why: fmt.Sprintf("the version of CloudNativePG is unknown (%q)", prim.Version)}
	}
	if have.LessThan(version.MustParseGeneric(minVersion)) {
		return refusal{why: fmt.Sprintf("CloudNativePG %s cannot do it; it needs %s", prim.Version, minVersion)}
	}
	return refusal{}
}

// repairs orders the replicas with a repair, the least drastic first.
var repairs = []string{"", ClassDamaged, ClassOutdated, ClassDiverged}

// repairable reports whether an action exists for what is wrong.
func (r replica) repairable() bool { return r.class != "" || r.state == stateStuck }

func names(pods map[string]*corev1.Pod) []string {
	out := make([]string, 0, len(pods))
	for n := range pods {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// found is one replica that is broken, or that nobody can judge (err).
type found struct {
	pod *corev1.Pod
	replica
	no  refusal
	err error
}

// look judges the replicas of one cluster, all at the same time.
func (p *Plugin) look(ctx context.Context, v *view, slots chan struct{}) []*found {
	slots <- struct{}{}
	prim, primErr := p.primary(ctx, v)
	<-slots
	var (
		wg  sync.WaitGroup
		all []*found
	)
	for _, name := range names(v.pods) {
		if name == v.Status.CurrentPrimary || name == v.Status.TargetPrimary {
			continue
		}
		f := &found{pod: v.pods[name], err: primErr}
		all = append(all, f)
		if primErr != nil {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if f.replica, f.err = p.diagnose(ctx, v, prim, f.pod, cmp.Or(p.ProbeGap, probeGap)); f.err != nil || !f.broken {
				return
			}
			f.no = v.refuse(prim, f.pod, f.replica)
			if f.class != "" {
				f.no = v.refuseRecreate(prim, f.pod, f.replica)
			}
		})
	}
	wg.Wait()
	return slices.DeleteFunc(all, func(f *found) bool { return f.err == nil && !f.broken })
}

// inTurn lets only one replica of a cluster be repaired at a time: an
// incident is judged once, so one whose repair must wait is held back, as
// if nobody could judge it. It returns the names of those that wait.
func inTurn(all []*found) (waiting []string) {
	var ready []*found
	for _, f := range all {
		if f.err != nil || !f.repairable() {
			continue
		}
		switch {
		case f.no.later:
			f.err = later{fmt.Errorf("its repair waits: %s", f.no.why)}
			waiting = append(waiting, f.pod.Name)
		case f.no.why == "":
			ready = append(ready, f)
		}
	}
	slices.SortStableFunc(ready, func(a, b *found) int {
		return cmp.Compare(slices.Index(repairs, a.class), slices.Index(repairs, b.class))
	})
	for i, f := range ready {
		if i > 0 {
			f.err = later{fmt.Errorf("its repair waits until %s is repaired", ready[0].pod.Name)}
			waiting = append(waiting, f.pod.Name)
		}
	}
	slices.Sort(waiting)
	return waiting
}

// replicas lists the broken replicas, and those nobody can judge. The
// healthy ones are left out, which ends their incidents.
func (p *Plugin) replicas(ctx context.Context, _ sdk.ProbeRequest) (sdk.Result, error) {
	views, err := p.views(ctx)
	if err != nil {
		return sdk.Result{}, err
	}
	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		slots  = make(chan struct{}, parallel)
		known  []any
		unsure []map[string]any
		broken []string
	)
	for _, v := range views {
		if v.follows() {
			// Its instances follow another cluster; the operator reports it.
			continue
		}
		wg.Go(func() {
			all := p.look(ctx, v, slots)
			waiting := strings.Join(inTurn(all), ", ")
			mu.Lock()
			defer mu.Unlock()
			for _, f := range all {
				t := map[string]any{keyKind: kindPod, keyNamespace: f.pod.Namespace, keyName: f.pod.Name,
					"node": f.pod.Spec.NodeName, "cluster": v.Name}
				if f.err != nil {
					key := sdk.Unknown
					if errors.As(f.err, new(later)) {
						key = sdk.Later
					}
					t[key] = short(f.err.Error(), maxUnknown)
					unsure = append(unsure, t)
					continue
				}
				t["broken"], t["state"], t["reason"], t[keyDetail] = true, f.state, f.class, f.detail
				t["safe"], t["unsafeReason"], t["waiting"] = f.no.why == "", f.no.why, waiting
				known = append(known, t)
				broken = append(broken, f.pod.Namespace+"/"+f.pod.Name)
			}
		})
	}
	wg.Wait()
	// Those known to be broken first: the controller takes a limited number.
	targets := append([]any{}, known...)
	slices.SortFunc(unsure, func(a, b map[string]any) int {
		return cmp.Or(cmp.Compare(a[keyNamespace].(string), b[keyNamespace].(string)),
			cmp.Compare(a[keyName].(string), b[keyName].(string)))
	})
	for i, t := range unsure {
		if why, _ := t[sdk.Unknown].(string); i >= maxExplained && why != "" {
			t[sdk.Unknown] = short(why, maxUnexplained)
		}
		targets = append(targets, t)
	}
	res := sdk.Result{OK: len(broken) == 0, Values: map[string]any{keyTargets: targets}}
	if !res.OK {
		slices.Sort(broken)
		res.Error = "broken: " + strings.Join(broken[:min(len(broken), 10)], ", ")
	}
	return res, nil
}

// clusterStates reports every cluster.
func (p *Plugin) clusterStates(ctx context.Context, _ sdk.ProbeRequest) (sdk.Result, error) {
	views, err := p.views(ctx)
	if err != nil {
		return sdk.Result{}, err
	}
	targets := make([]any, 0, len(views))
	for _, v := range views {
		s := v.Status
		blocked := slices.Contains(humanPhases, s.Phase)
		reason := text(s.PhaseReason)
		if c := v.condition("NoPromotableInstance"); c != nil && c.Status == metav1.ConditionTrue {
			blocked, reason = true, text(c.Message)
		}
		if c := v.condition("ConsistentSystemID"); c != nil && c.Status == metav1.ConditionFalse &&
			c.Reason == "Mismatch" {
			blocked, reason = true, text(c.Message)
		}
		failing := func(typ string) string {
			if c := v.condition(typ); c != nil && c.Status == metav1.ConditionFalse {
				return text(c.Reason+":", c.Message)
			}
			return ""
		}
		targets = append(targets, map[string]any{
			keyKind: kindCluster, keyNamespace: v.Namespace, keyName: v.Name,
			"phase": s.Phase, "phaseReason": reason, "blocked": blocked,
			"primary": s.CurrentPrimary, "primaryProblem": v.primaryProblem(),
			"instances": v.Spec.Instances, "readyInstances": s.ReadyInstances,
			"archivingProblem": failing("ContinuousArchiving"), "backupProblem": failing("LastBackupSucceeded"),
		})
	}
	return sdk.Result{OK: true, Values: map[string]any{keyTargets: targets}}, nil
}

// load reads the target's cluster and pods again.
func (p *Plugin) load(ctx context.Context, t sdk.Target) (*view, *corev1.Pod, error) {
	if t.Kind != kindPod {
		return nil, nil, fmt.Errorf("the target %s %s/%s is not a Pod", t.Kind, t.Namespace, t.Name)
	}
	if len(p.Namespaces) > 0 && !slices.Contains(p.Namespaces, t.Namespace) {
		return nil, nil, fmt.Errorf("the plugin does not look after namespace %s", t.Namespace)
	}
	all, err := p.instancePods(ctx, t.Namespace)
	if err != nil {
		return nil, nil, err
	}
	for _, pods := range all {
		pod := pods[t.Name]
		if pod == nil {
			continue
		}
		owner := metav1.GetControllerOf(pod)
		if owner == nil || owner.Kind != kindCluster || owner.Name != pod.Labels[clusterLabel] ||
			!strings.HasPrefix(owner.APIVersion, clusters.Group+"/") {
			return nil, nil, fmt.Errorf("pod %s/%s does not belong to a CloudNativePG Cluster", t.Namespace, t.Name)
		}
		obj, err := p.Dynamic.Resource(clusters).Namespace(t.Namespace).Get(ctx, owner.Name, metav1.GetOptions{})
		if err != nil {
			return nil, nil, fmt.Errorf("reading Cluster %s/%s: %w", t.Namespace, owner.Name, err)
		}
		c, err := toCluster(obj.Object)
		if err != nil {
			return nil, nil, err
		}
		return &view{cluster: c, pods: pods, now: p.now()}, pod, nil
	}
	return nil, nil, fmt.Errorf("no instance %s/%s", t.Namespace, t.Name)
}

// check looks at the replica again right before an action: first at the
// replica itself, which takes a while, then at everything that forbids a
// repair, so that this is as fresh as it can be.
func (p *Plugin) check(ctx context.Context, t sdk.Target,
	refuse func(*view, *pgStatus, *corev1.Pod, replica) refusal) (*corev1.Pod, replica, error) {
	fail := func(format string, args ...any) (*corev1.Pod, replica, error) {
		return nil, replica{}, fmt.Errorf("leaving "+t.Name+" alone: "+format, args...)
	}
	v, pod, err := p.load(ctx, t)
	if err != nil {
		return fail("%w", err)
	}
	if t.Name == v.Status.CurrentPrimary || t.Name == v.Status.TargetPrimary {
		return fail("it is the primary")
	}
	prim, err := p.primary(ctx, v)
	if err != nil {
		return fail("%w", err)
	}
	r, err := p.diagnose(ctx, v, prim, pod, cmp.Or(p.ActGap, actGap))
	if err != nil {
		return fail("%w", err)
	}
	if !r.broken {
		return fail("it is not broken (%s)", r.state)
	}
	v, again, err := p.load(ctx, t)
	if err != nil {
		return fail("%w", err)
	}
	if again.UID != pod.UID || again.DeletionTimestamp != nil {
		return fail("its pod was replaced")
	}
	if prim, err = p.primary(ctx, v); err != nil {
		return fail("%w", err)
	}
	if prim.follower(t.Name) && r.state != stateCrashing {
		return fail("it gets WAL from the primary again")
	}
	if no := refuse(v, prim, again, r); no.why != "" {
		return fail("%s", no.why)
	}
	return again, r, nil
}

// restart deletes the pod of a replica that runs and does not get on.
func (p *Plugin) restart(ctx context.Context, req sdk.ActRequest) (string, error) {
	pod, r, err := p.check(ctx, req.Target, (*view).refuse)
	if err != nil {
		return "", err
	}
	if r.state != stateStuck {
		return "", fmt.Errorf("leaving %s alone: a restart does not help an instance that is %s", pod.Name, r.state)
	}
	if r.class != "" {
		return "", fmt.Errorf("leaving %s alone: a restart does not help, its data is %s: %s", pod.Name, r.class, r.detail)
	}
	opts := metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &pod.UID}}
	msg := "restarted replica " + pod.Name + ": deleted its pod"
	if req.DryRun {
		opts.DryRun = []string{metav1.DryRunAll}
		msg = "would restart replica " + pod.Name + " by deleting its pod"
	}
	if err := p.Kube.CoreV1().Pods(pod.Namespace).Delete(ctx, pod.Name, opts); err != nil && !apierrors.IsNotFound(err) {
		return "", fmt.Errorf("deleting pod %s: %w", pod.Name, err)
	}
	return msg, nil
}

// mark sets the annotation on this very pod, or with "" removes it.
func (p *Plugin) mark(ctx context.Context, pod *corev1.Pod, value string, dryRun bool) error {
	val := "null"
	if value != "" {
		val = `"` + value + `"`
	}
	opts := metav1.PatchOptions{}
	if dryRun {
		opts.DryRun = []string{metav1.DryRunAll}
	}
	patch := fmt.Sprintf(`{"metadata":{"uid":%q,"annotations":{%q:%s}}}`, pod.UID, unrecoverable, val)
	_, err := p.Kube.CoreV1().Pods(pod.Namespace).Patch(ctx, pod.Name, types.MergePatchType, []byte(patch), opts)
	return err
}

// recreate marks the replica as unrecoverable and waits until the
// CloudNativePG operator has taken that up. The operator deletes the pod
// and its volumes; the plugin has no right to delete a volume.
func (p *Plugin) recreate(ctx context.Context, req sdk.ActRequest) (string, error) {
	want := req.Params[ParamReason]
	if !slices.Contains([]string{ClassDamaged, ClassOutdated, ClassDiverged}, want) {
		return "", fmt.Errorf("%s is %q; use %s, %s or %s", ParamReason, want, ClassDamaged, ClassOutdated, ClassDiverged)
	}
	pod, r, err := p.check(ctx, req.Target, (*view).refuseRecreate)
	if err != nil {
		return "", err
	}
	if r.class != want {
		return "", fmt.Errorf("leaving %s alone: its data is not %s (state %s, reason %q)", pod.Name, want, r.state, r.class)
	}
	if err := p.mark(ctx, pod, "true", req.DryRun); err != nil {
		return "", fmt.Errorf("marking pod %s: %w", pod.Name, err)
	}
	if req.DryRun {
		return fmt.Sprintf("would have CloudNativePG make replica %s again, its data is %s: %s", pod.Name, r.class, r.detail), nil
	}
	if err := p.takenUp(ctx, pod); err != nil {
		// Left in place, the mark could take effect any time later. The step
		// may have run out of time, so this has its own.
		undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), Timeout)
		defer cancel()
		if undoErr := p.mark(undo, pod, "", false); undoErr != nil && !apierrors.IsNotFound(undoErr) &&
			!apierrors.IsConflict(undoErr) {
			return "", fmt.Errorf("%w; its annotation %s is still there and must be removed: %w", err, unrecoverable, undoErr)
		}
		return "", err
	}
	return fmt.Sprintf("CloudNativePG makes replica %s again, its data was %s: %s", pod.Name, r.class, r.detail), nil
}

// takenUp waits until the operator deletes the pod.
func (p *Plugin) takenUp(ctx context.Context, pod *corev1.Pod) error {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(p.TakeUp, takeUp))
	defer cancel()
	for {
		now, err := p.Kube.CoreV1().Pods(pod.Namespace).Get(ctx, pod.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) || (err == nil && (now.UID != pod.UID || now.DeletionTimestamp != nil)) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the CloudNativePG operator did not take up the request to make %s again", pod.Name)
		case <-time.After(cmp.Or(p.TakeUpPoll, takeUpPoll)):
		}
	}
}
