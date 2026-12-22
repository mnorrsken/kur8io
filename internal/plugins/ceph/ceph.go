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

// Package ceph is the plugin for a Ceph cluster run by Rook. It reads the
// CephCluster object and the active Ceph mgr's metrics, and needs no Ceph
// key. Its one action restarts the pod of an OSD or monitor that has crashed,
// and only while every placement group serves without it.
package ceph

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

// Name of the plugin.
const Name = "ceph"

// ActionRestartDaemon is the plugin's only action.
const ActionRestartDaemon = "RestartDaemon"

const (
	// DefaultNamespace is where Rook runs a cluster by default.
	DefaultNamespace = "rook-ceph"
	// mgrService is the Service of the active mgr's metrics, and mgrPort
	// its port's name.
	mgrService = "rook-ceph-mgr"
	mgrPort    = "http-metrics"
	// maxMetrics caps the mgr's answer.
	maxMetrics = 32 << 20
	// maxListed caps the health checks listed, and maxMessage each one's
	// length.
	maxListed  = 10
	maxMessage = 200
	// mgrTimeout bounds one request to the mgr.
	mgrTimeout = 5 * time.Second
	// recentCrash is how long after its last exit a daemon that Ceph has
	// down still counts as crashed: between two crashes its container runs
	// for a moment.
	recentCrash = 10 * time.Minute
	// steadyAfter is how long a daemon must run after a crash to be back.
	steadyAfter = 2 * time.Minute
	// settle is how long RestartDaemon waits until a crashed daemon's
	// container does not run and Ceph has the daemon down, and settlePoll
	// how often it looks.
	settle     = 2 * time.Minute
	settlePoll = 3 * time.Second
	crashLoop  = "CrashLoopBackOff"

	keyTargets, keyKind, keyNamespace, keyName = "targets", "kind", "namespace", "name"

	kindDeployment  = "Deployment"
	kindCephCluster = "CephCluster"
	// KindPool is the target kind of a pool.
	KindPool = "CephPool"

	typeOSD = "osd"
	typeMon = "mon"

	appLabel    = "app"
	idLabel     = "ceph_daemon_id"
	canaryLabel = "mon_canary"
	appOSD      = "rook-ceph-osd"
	appMon      = "rook-ceph-mon"
	poolIDLabel = "pool_id"
)

var cephClusters = schema.GroupVersionResource{Group: "ceph.rook.io", Version: "v1", Resource: "cephclusters"}

// Plugin watches the Rook-Ceph cluster in one namespace.
type Plugin struct {
	// Namespace of the CephCluster and its daemons.
	Namespace string
	Kube      kubernetes.Interface
	Dynamic   dynamic.Interface
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Settle and SettlePoll replace settle and settlePoll in tests.
	Settle, SettlePoll time.Duration
}

func (p *Plugin) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// SDK returns the plugin's description for sdk.ServeGroup.
func (p *Plugin) SDK(version string) *sdk.Plugin {
	return &sdk.Plugin{Name: Name, Version: version, Probes: []sdk.Probe{
		{
			Name: "Health",
			Description: "Ceph's health: ok when HEALTH_OK. One target, the CephCluster. Values: health, " +
				"checks (names of the active health checks), messages.",
			Run: p.health,
		},
		{
			Name: "Daemons",
			Description: "The OSDs that are down, the monitors out of quorum, and those that are back only for a " +
				"moment between two crashes (flapping), one target each: the daemon's Deployment. Values: daemon, " +
				"type, up, flapping, in, pod, podState, crashed, safe (Ceph does without the daemon), unsafeReason.",
			Run: p.daemons,
		},
		{
			Name: "Pools",
			Description: "Every pool, one target each. Values: percentUsed, pgTotal, pgActive, pgStale, pgClean, " +
				"pgUndersized, pgDegraded.",
			Run: p.pools,
		},
	}, Actions: []sdk.Action{{
		Name: ActionRestartDaemon,
		Description: "Deletes the pod of the incident's OSD or monitor Deployment, only while Ceph has the " +
			"daemon down, its container has crashed and every placement group is active without it; a monitor " +
			"also only while the others keep quorum.",
		Risk: sdk.RiskLow, DryRun: true,
		Run: p.restartDaemon,
	}}}
}

// pool is what the mgr reports about one pool. A number it does not report
// is missing, not 0.
type pool struct {
	name string
	// n holds the pool's metrics by name.
	n map[string]float64
}

// The pool metrics. An active placement group serves reads and writes, so
// it has at least min_size copies. A stale one has no OSD left that reports
// it; Ceph still counts it by its last state, such as active.
const (
	poolPercent  = "ceph_pool_percent_used"
	pgTotal      = "ceph_pg_total"
	pgActive     = "ceph_pg_active"
	pgStale      = "ceph_pg_stale"
	pgClean      = "ceph_pg_clean"
	pgUndersized = "ceph_pg_undersized"
	pgDegraded   = "ceph_pg_degraded"
)

var poolMetrics = []string{poolPercent, pgTotal, pgActive, pgStale, pgClean, pgUndersized, pgDegraded}

// missing names a metric the mgr did not report for the pool, or "".
func (x *pool) missing() string {
	for _, m := range poolMetrics {
		if _, ok := x.n[m]; !ok {
			return m
		}
	}
	return ""
}

type daemonState struct{ up, in bool }

// state is one reading of the mgr's metrics.
type state struct {
	health float64
	// checks are the active health checks, name to severity.
	checks map[string]string
	// osds and mons are by daemon id: "0", "a". A monitor's up is being in
	// quorum.
	osds, mons map[string]daemonState
	pools      []*pool
}

// parse reads the mgr's metrics. An answer without health, monitors or OSDs
// (a standby mgr, or one that has just started) is an error: a daemon it
// leaves out is not a healthy one.
func parse(r io.Reader) (*state, error) {
	parser := expfmt.NewTextParser(model.UTF8Validation)
	fams, err := parser.TextToMetricFamilies(r)
	if err != nil {
		return nil, fmt.Errorf("reading the mgr's metrics: %w", err)
	}
	each := func(name string, fn func(l map[string]string, v float64)) {
		for _, m := range fams[name].GetMetric() {
			l := map[string]string{}
			for _, p := range m.GetLabel() {
				l[p.GetName()] = p.GetValue()
			}
			fn(l, value(m))
		}
	}
	s := &state{health: -1, checks: map[string]string{}, osds: map[string]daemonState{}, mons: map[string]daemonState{}}
	each("ceph_health_status", func(_ map[string]string, v float64) { s.health = v })
	if s.health < 0 {
		return nil, errors.New("the mgr gave no Ceph metrics (ceph_health_status)")
	}
	each("ceph_health_detail", func(l map[string]string, v float64) {
		if v > 0 {
			s.checks[l[keyName]] = l["severity"]
		}
	})
	id := func(l map[string]string, typ string) string { return strings.TrimPrefix(l["ceph_daemon"], typ+".") }
	each("ceph_osd_up", func(l map[string]string, v float64) {
		s.osds[id(l, typeOSD)] = daemonState{up: v > 0}
	})
	each("ceph_osd_in", func(l map[string]string, v float64) {
		if d, ok := s.osds[id(l, typeOSD)]; ok {
			d.in = v > 0
			s.osds[id(l, typeOSD)] = d
		}
	})
	each("ceph_mon_quorum_status", func(l map[string]string, v float64) {
		s.mons[id(l, typeMon)] = daemonState{up: v > 0, in: v > 0}
	})
	if len(s.mons) == 0 || len(s.osds) == 0 {
		return nil, fmt.Errorf("the mgr reports %d monitors and %d OSDs", len(s.mons), len(s.osds))
	}
	byID := map[string]*pool{}
	each("ceph_pool_metadata", func(l map[string]string, _ float64) {
		x := &pool{name: l[keyName], n: map[string]float64{}}
		byID[l[poolIDLabel]] = x
		s.pools = append(s.pools, x)
	})
	for _, metric := range poolMetrics {
		each(metric, func(l map[string]string, v float64) {
			if x := byID[l[poolIDLabel]]; x != nil {
				x.n[metric] = v
			}
		})
	}
	slices.SortFunc(s.pools, func(a, b *pool) int { return strings.Compare(a.name, b.name) })
	return s, nil
}

func value(m *dto.Metric) float64 {
	switch {
	case m.Gauge != nil:
		return m.GetGauge().GetValue()
	case m.Counter != nil:
		return m.GetCounter().GetValue()
	default:
		return m.GetUntyped().GetValue()
	}
}

// read asks the active mgr, found through its Service's EndpointSlices so
// that cluster DNS and kube-proxy are not needed.
func (p *Plugin) read(ctx context.Context) (*state, error) {
	list, err := p.Kube.DiscoveryV1().EndpointSlices(p.Namespace).List(ctx,
		metav1.ListOptions{LabelSelector: discoveryv1.LabelServiceName + "=" + mgrService})
	if err != nil {
		return nil, fmt.Errorf("listing the endpoints of Service %s/%s: %w", p.Namespace, mgrService, err)
	}
	var urls []string
	for _, es := range list.Items {
		for _, port := range es.Ports {
			if port.Name == nil || *port.Name != mgrPort || port.Port == nil {
				continue
			}
			for _, ep := range es.Endpoints {
				if ep.Conditions.Ready != nil && !*ep.Conditions.Ready {
					continue
				}
				for _, a := range ep.Addresses {
					urls = append(urls, "http://"+net.JoinHostPort(a, strconv.Itoa(int(*port.Port)))+"/metrics")
				}
			}
		}
	}
	if len(urls) == 0 {
		return nil, fmt.Errorf("no ready mgr behind Service %s/%s", p.Namespace, mgrService)
	}
	client := &http.Client{Timeout: mgrTimeout, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	var errs []error
	for _, u := range urls {
		s, err := get(ctx, client, u)
		if err == nil {
			return s, nil
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

func get(ctx context.Context, client *http.Client, url string) (*state, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the mgr answered status %d", resp.StatusCode)
	}
	return parse(io.LimitReader(resp.Body, maxMetrics))
}

func healthName(v float64) string {
	switch v {
	case 0:
		return "HEALTH_OK"
	case 1:
		return "HEALTH_WARN"
	default:
		return "HEALTH_ERR"
	}
}

// health reports Ceph's health. The messages of the checks come from the
// CephCluster's status, which Rook refreshes about once a minute.
func (p *Plugin) health(ctx context.Context, _ sdk.ProbeRequest) (sdk.Result, error) {
	s, err := p.read(ctx)
	if err != nil {
		return sdk.Result{}, err
	}
	clusters, err := p.Dynamic.Resource(cephClusters).Namespace(p.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return sdk.Result{}, fmt.Errorf("listing CephClusters in %s: %w", p.Namespace, err)
	}
	if len(clusters.Items) == 0 {
		return sdk.Result{}, fmt.Errorf("no CephCluster in %s", p.Namespace)
	}
	c := &clusters.Items[0]
	names := make([]string, 0, len(s.checks))
	for n := range s.checks {
		names = append(names, n)
	}
	slices.Sort(names)
	names = names[:min(len(names), maxListed)]
	messages := make([]string, 0, len(names))
	for _, n := range names {
		msg, _, _ := unstructured.NestedString(c.Object, "status", "ceph", "details", n, "message")
		if len(msg) > maxMessage {
			msg = msg[:maxMessage]
		}
		messages = append(messages, strings.TrimSpace(s.checks[n]+" "+n+": "+msg))
	}
	health := healthName(s.health)
	res := sdk.Result{OK: s.health == 0, Values: map[string]any{keyTargets: []any{map[string]any{
		keyKind: kindCephCluster, keyNamespace: p.Namespace, keyName: c.GetName(),
		"health": health, "checks": names, "messages": messages,
	}}}}
	if !res.OK {
		res.Error = health + ": " + strings.Join(names, ", ")
	}
	return res, nil
}

// allActive says why some placement group would not serve without a daemon
// that is already down: an inactive one has fewer copies than its pool's
// min_size.
func allActive(s *state) string {
	if len(s.pools) == 0 {
		return "the mgr reports no pools"
	}
	for _, x := range s.pools {
		if m := x.missing(); m != "" {
			return "the mgr does not report " + m + " for pool " + x.name
		}
		if x.n[pgActive] < x.n[pgTotal] {
			return fmt.Sprintf("pool %s has %.0f of %.0f placement groups active", x.name, x.n[pgActive], x.n[pgTotal])
		}
		if x.n[pgStale] > 0 {
			return fmt.Sprintf("pool %s has %.0f placement groups that no OSD reports", x.name, x.n[pgStale])
		}
	}
	return ""
}

// needed says why Ceph cannot do without the daemon, or "": every placement
// group must be active, and the other monitors in quorum a majority. While
// an OSD is up its placement groups are counted with it, so for the decision
// to restart it the answer holds only once Ceph has it down.
func needed(s *state, typ, id string) string {
	q := 0
	for i, m := range s.mons {
		if m.up && (typ != typeMon || i != id) {
			q++
		}
	}
	if n := len(s.mons); q < n/2+1 {
		return fmt.Sprintf("only %d of %d monitors are in quorum", q, n)
	}
	return allActive(s)
}

// daemonPods are the OSD and monitor pods by "osd.0" and "mon.a": of
// several (one on its way out, evicted ones), the newest. Rook's canary
// pods, which only try out a monitor's place, carry a monitor's labels but
// are none.
func (p *Plugin) daemonPods(ctx context.Context) (map[string]*corev1.Pod, error) {
	list, err := p.Kube.CoreV1().Pods(p.Namespace).List(ctx,
		metav1.ListOptions{LabelSelector: appLabel + " in (" + appOSD + "," + appMon + "),!" + canaryLabel})
	if err != nil {
		return nil, fmt.Errorf("listing daemon pods in %s: %w", p.Namespace, err)
	}
	out := map[string]*corev1.Pod{}
	for i := range list.Items {
		pod := &list.Items[i]
		key := strings.TrimPrefix(pod.Labels[appLabel], "rook-ceph-") + "." + pod.Labels[idLabel]
		if old, ok := out[key]; !ok || newer(pod, old) {
			out[key] = pod
		}
	}
	return out, nil
}

func newer(a, b *corev1.Pod) bool {
	if x, y := a.DeletionTimestamp != nil, b.DeletionTimestamp != nil; x != y {
		return y
	}
	return b.CreationTimestamp.Before(&a.CreationTimestamp)
}

// podNode is the node a daemon's pod runs on or, while it waits for one,
// the node Rook ties it to: a drained node's OSD has no pod on it, and the
// controller must still see that its node is in maintenance.
func podNode(pod *corev1.Pod) string {
	if pod == nil {
		return ""
	}
	if pod.Spec.NodeName != "" {
		return pod.Spec.NodeName
	}
	return pod.Spec.NodeSelector[corev1.LabelHostname]
}

// podState describes a daemon's pod. crashed: the daemon's own container or
// an init container is in a crash loop, or exited in the last 10 minutes.
// running: the daemon's container runs right now, as it does for a moment
// between two crashes. A pod being deleted, or one that waits to start for
// another reason, has not crashed.
func podState(pod *corev1.Pod, typ string, now time.Time) (state string, crashed, running bool) {
	switch {
	case pod == nil:
		return "Missing", false, false
	case pod.DeletionTimestamp != nil:
		return "Terminating", false, false
	}
	state = string(pod.Status.Phase)
	recent := func(t *corev1.ContainerStateTerminated) bool {
		return t != nil && now.Sub(t.FinishedAt.Time) < recentCrash
	}
	for _, c := range pod.Status.InitContainerStatuses {
		failed := func(t *corev1.ContainerStateTerminated) bool { return recent(t) && t.ExitCode != 0 }
		if w := c.State.Waiting; (w != nil && w.Reason == crashLoop) || failed(c.State.Terminated) ||
			(!c.Ready && failed(c.LastTerminationState.Terminated)) {
			state, crashed = "Init:"+crashLoop, true
		}
	}
	for _, c := range pod.Status.ContainerStatuses {
		if c.Name != typ {
			continue
		}
		running = c.State.Running != nil
		switch {
		case c.State.Waiting != nil && c.State.Waiting.Reason == crashLoop:
			state, crashed = crashLoop, true
		case c.State.Terminated != nil:
			state, crashed = "Terminated:"+c.State.Terminated.Reason, true
		case recent(c.LastTerminationState.Terminated):
			state, crashed = "Restarted:"+c.LastTerminationState.Terminated.Reason, true
		}
	}
	return state, crashed, running
}

// flapping: the daemon crashed and has not run steadily since. Ceph may
// have it up all the same: a crashing monitor joins the quorum for some
// seconds at every start.
func flapping(pod *corev1.Pod, typ string, now time.Time) bool {
	_, crashed, running := podState(pod, typ, now)
	if !crashed || !running {
		return crashed
	}
	for _, c := range pod.Status.ContainerStatuses {
		if c.Name == typ && now.Sub(c.State.Running.StartedAt.Time) < steadyAfter {
			return true
		}
	}
	return false
}

// daemons lists the daemons that are down or flapping.
func (p *Plugin) daemons(ctx context.Context, _ sdk.ProbeRequest) (sdk.Result, error) {
	s, err := p.read(ctx)
	if err != nil {
		return sdk.Result{}, err
	}
	pods, err := p.daemonPods(ctx)
	if err != nil {
		return sdk.Result{}, err
	}
	targets, down := []any{}, []string{}
	for _, group := range []struct {
		typ string
		all map[string]daemonState
	}{{typeMon, s.mons}, {typeOSD, s.osds}} {
		ids := make([]string, 0, len(group.all))
		for id, d := range group.all {
			if !d.up || flapping(pods[group.typ+"."+id], group.typ, p.now()) {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		for _, id := range ids {
			daemon := group.typ + "." + id
			pod := pods[daemon]
			state, crashed, _ := podState(pod, group.typ, p.now())
			name := ""
			if pod != nil {
				name = pod.Name
			}
			why, up := needed(s, group.typ, id), group.all[id].up
			targets = append(targets, map[string]any{
				keyKind: kindDeployment, keyNamespace: p.Namespace, keyName: "rook-ceph-" + group.typ + "-" + id,
				"node": podNode(pod), "daemon": daemon, "type": group.typ, "up": up, "flapping": up,
				"in": group.all[id].in, "pod": name, "podState": state, "crashed": crashed, "safe": why == "", "unsafeReason": why,
			})
			down = append(down, daemon)
		}
	}
	res := sdk.Result{OK: len(down) == 0, Values: map[string]any{keyTargets: targets}}
	if !res.OK {
		res.Error = "down or crashing: " + strings.Join(down, ", ")
	}
	return res, nil
}

// pools reports every pool. Should one lack a number (a pool made a moment
// ago), the run fails: leaving the pool out would resolve its incidents.
func (p *Plugin) pools(ctx context.Context, _ sdk.ProbeRequest) (sdk.Result, error) {
	s, err := p.read(ctx)
	if err != nil {
		return sdk.Result{}, err
	}
	targets := make([]any, 0, len(s.pools))
	for _, x := range s.pools {
		if m := x.missing(); m != "" {
			return sdk.Result{}, fmt.Errorf("the mgr does not report %s for pool %s", m, x.name)
		}
		targets = append(targets, map[string]any{
			keyKind: KindPool, keyNamespace: p.Namespace, keyName: x.name,
			"percentUsed": x.n[poolPercent] * 100, "pgTotal": int64(x.n[pgTotal]), "pgActive": int64(x.n[pgActive]),
			"pgStale": int64(x.n[pgStale]), "pgClean": int64(x.n[pgClean]), "pgUndersized": int64(x.n[pgUndersized]), "pgDegraded": int64(x.n[pgDegraded]),
		})
	}
	return sdk.Result{OK: true, Values: map[string]any{keyTargets: targets}}, nil
}

// crashedPod returns the daemon's pod once its container does not run and
// Ceph has the daemon down and does without it. The mgr's metrics are some
// seconds old, so of a container that runs nobody can say yet whether the
// daemon is back, and one that just crashed may still be up to Ceph: both
// are waited for, for a while. Every other reason refuses at once.
func (p *Plugin) crashedPod(ctx context.Context, typ, id string) (*corev1.Pod, error) {
	wait, poll := settle, settlePoll
	if p.Settle > 0 {
		wait, poll = p.Settle, p.SettlePoll
	}
	daemon := typ + "." + id
	for deadline := time.Now().Add(wait); ; {
		pods, err := p.daemonPods(ctx)
		if err != nil {
			return nil, err
		}
		pod := pods[daemon]
		podNow, crashed, running := podState(pod, typ, p.now())
		if !crashed {
			return nil, fmt.Errorf("the pod of %s has not crashed (%s)", daemon, podNow)
		}
		why := "its container is running again; it may be starting"
		if !running {
			// Ceph is read last, so what decides is as fresh as it can be.
			s, err := p.read(ctx)
			if err != nil {
				return nil, err
			}
			all := s.osds
			if typ == typeMon {
				all = s.mons
			}
			d, ok := all[id]
			if !ok {
				return nil, fmt.Errorf("not restarting %s: Ceph does not report it", daemon)
			}
			if !d.up {
				if why := needed(s, typ, id); why != "" {
					return nil, fmt.Errorf("not restarting %s: %s", daemon, why)
				}
				return pod, nil
			}
			why = "it is not down"
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("not restarting %s: %s", daemon, why)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(poll):
		}
	}
}

// restartDaemon deletes a crashed daemon's pod. Everything is read again
// here, right before acting, and in dry run too.
func (p *Plugin) restartDaemon(ctx context.Context, req sdk.ActRequest) (string, error) {
	t := req.Target
	if t.Kind != kindDeployment || t.Namespace != p.Namespace {
		return "", fmt.Errorf("the target %s %s/%s is not a daemon Deployment in %s", t.Kind, t.Namespace, t.Name,
			p.Namespace)
	}
	typ, id := "", ""
	for _, x := range []string{typeOSD, typeMon} {
		if rest, ok := strings.CutPrefix(t.Name, "rook-ceph-"+x+"-"); ok {
			typ, id = x, rest
		}
	}
	if typ == "" {
		return "", fmt.Errorf("the target %s is not an OSD or a monitor", t.Name)
	}
	daemon := typ + "." + id
	pod, err := p.crashedPod(ctx, typ, id)
	if err != nil {
		return "", err
	}
	// The resourceVersion makes the delete fail if the pod changed since it
	// was read, such as its container starting.
	opts := metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &pod.UID, ResourceVersion: &pod.ResourceVersion}}
	msg := fmt.Sprintf("restarted %s: deleted pod %s", daemon, pod.Name)
	if req.DryRun {
		opts.DryRun = []string{metav1.DryRunAll}
		msg = fmt.Sprintf("would restart %s by deleting pod %s", daemon, pod.Name)
	}
	if err := p.Kube.CoreV1().Pods(p.Namespace).Delete(ctx, pod.Name, opts); err != nil && !apierrors.IsNotFound(err) {
		return "", fmt.Errorf("deleting pod %s: %w", pod.Name, err)
	}
	return msg, nil
}

// Timeout bounds each API call of the plugin's clients.
const Timeout = 8 * time.Second
