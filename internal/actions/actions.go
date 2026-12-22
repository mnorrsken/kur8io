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

// Package actions runs the typed remediation actions that act through the
// Kubernetes API: RestartPod, RestartServicePods, RolloutRestart, Cordon,
// Drain, ApproveKubeletServingCSR, DeleteVolumeAttachment and
// RestartProvisioner. Each one has a
// dry run that sends the same writes with server-side dry run, so admission
// and RBAC are checked but nothing changes. RestartSystemdUnit runs on the
// node and belongs to the node agent.
package actions

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// RestartedAtAnnotation is what `kubectl rollout restart` sets.
const RestartedAtAnnotation = "kubectl.kubernetes.io/restartedAt"

// MaxPods caps how many pods one RestartPod step deletes.
const MaxPods = 50

// ErrNodeSide is returned for actions the node agent runs.
var ErrNodeSide = errors.New("this action runs on the node")

// Executor runs actions.
type Executor struct {
	// Client writes. Reader lists pods straight from the API server, so the
	// controller keeps no cache of every pod in the cluster.
	Client client.Client
	Reader client.Reader
}

// Result of one call.
type Result struct {
	// Done is false while a RestartPod or Drain is still waiting for pods to
	// go; call again later.
	Done    bool
	Message string
}

// Request is one step to run.
type Request struct {
	Action   kur8iov1alpha1.Action
	Target   kur8iov1alpha1.Target
	NodeName string
	DryRun   bool
	Now      time.Time
	// Started is when the step started. Pods created later are replacements.
	Started time.Time
	// Policy is the cluster Policy, or nil: ExpandPVC reads its cap.
	Policy *kur8iov1alpha1.Policy
}

// Default step timeouts.
const (
	DefaultStepTimeout  = 5 * time.Minute
	DefaultDrainTimeout = 10 * time.Minute
)

// StepTimeout is how long a step may run: its own timeout, or for a Drain the
// drain timeout, as a drain is expected to take longer.
func StepTimeout(s *kur8iov1alpha1.Step) time.Duration {
	if s.Action.Type == kur8iov1alpha1.ActionDrain {
		if s.Action.Drain != nil && s.Action.Drain.Timeout.Duration > 0 {
			return s.Action.Drain.Timeout.Duration
		}
		return DefaultDrainTimeout
	}
	if s.Timeout.Duration > 0 {
		return s.Timeout.Duration
	}
	return DefaultStepTimeout
}

// NodeSide reports whether the node agent runs the action. A plugin action
// with scope Cluster runs in the controller.
func NodeSide(a kur8iov1alpha1.Action) bool {
	if a.Type == kur8iov1alpha1.ActionPlugin && a.Plugin != nil && a.Plugin.Scope == kur8iov1alpha1.PluginScopeCluster {
		return false
	}
	switch a.Type {
	case kur8iov1alpha1.ActionRestartSystemdUnit, kur8iov1alpha1.ActionFreeMemory, kur8iov1alpha1.ActionRebootNode,
		kur8iov1alpha1.ActionRestartStaticPod, kur8iov1alpha1.ActionEtcdDefragment,
		kur8iov1alpha1.ActionReleaseStaleIPs, kur8iov1alpha1.ActionPlugin:
		return true
	}
	return false
}

// NeedsAgent reports whether the node agent runs any of the runbook's steps.
func NeedsAgent(rb *kur8iov1alpha1.Runbook) bool {
	return slices.ContainsFunc(rb.Spec.Steps, func(s kur8iov1alpha1.Step) bool { return NodeSide(s.Action) })
}

// Run runs one action, or one round of a RestartPod or Drain.
func (e *Executor) Run(ctx context.Context, req Request) (Result, error) {
	a := req.Action
	switch a.Type {
	case kur8iov1alpha1.ActionRestartPod:
		return e.restartPod(ctx, req)
	case kur8iov1alpha1.ActionRolloutRestart:
		if a.RolloutRestart == nil {
			return Result{}, errors.New("rolloutRestart parameters are missing")
		}
		return e.rolloutRestart(ctx, req)
	case kur8iov1alpha1.ActionRestartServicePods:
		return e.restartServicePods(ctx, req)
	case kur8iov1alpha1.ActionApproveKubeletServingCSR:
		return e.approveKubeletServingCSR(ctx, req)
	case kur8iov1alpha1.ActionCordon:
		return e.cordon(ctx, req)
	case kur8iov1alpha1.ActionDrain:
		return e.drain(ctx, req)
	case kur8iov1alpha1.ActionDeleteVolumeAttachment:
		return e.deleteVolumeAttachment(ctx, req)
	case kur8iov1alpha1.ActionRestartProvisioner:
		return e.restartProvisioner(ctx, req)
	case kur8iov1alpha1.ActionExpandPVC:
		return e.expandPVC(ctx, req)
	case kur8iov1alpha1.ActionRestartSystemdUnit, kur8iov1alpha1.ActionFreeMemory, kur8iov1alpha1.ActionRebootNode,
		kur8iov1alpha1.ActionRestartStaticPod, kur8iov1alpha1.ActionEtcdDefragment,
		kur8iov1alpha1.ActionReleaseStaleIPs, kur8iov1alpha1.ActionPlugin:
		return Result{}, ErrNodeSide
	default:
		return Result{}, fmt.Errorf("unknown action %q", a.Type)
	}
}

func dryRun(on bool) []string {
	if on {
		return []string{metav1.DryRunAll}
	}
	return nil
}

func prefix(dry bool) string {
	if dry {
		return "dry run: "
	}
	return ""
}

// restartPod deletes the matching pods so their controller recreates them,
// one at a time: a pod is deleted only when the one before it is gone. Pods
// created after the step started are the replacements and are left alone.
// Pods without a controller are refused: deleting one would not restart it.
// A dry run sends every delete at once, as nothing goes away.
// RestartPodTargets returns the pods a RestartPod action in req acts on:
// those in its namespace that its selector matches, on the incident's node
// unless onIncidentNode is false, and only the incident's pod with
// targetOnly. Without parameters it is the incident's target, which must be
// a Pod; none once that pod is gone.
func (e *Executor) RestartPodTargets(ctx context.Context, req Request) ([]corev1.Pod, error) {
	p := req.Action.RestartPod
	if p == nil {
		t := req.Target
		if t.Kind != "Pod" {
			return nil, fmt.Errorf("restartPod without parameters needs a Pod target; the incident's target is %s %s/%s",
				t.Kind, t.Namespace, t.Name)
		}
		var pod corev1.Pod
		err := e.Reader.Get(ctx, client.ObjectKey{Namespace: t.Namespace, Name: t.Name}, &pod)
		switch {
		case apierrors.IsNotFound(err):
			return nil, nil
		case err != nil:
			return nil, fmt.Errorf("reading pod %s/%s: %w", t.Namespace, t.Name, err)
		}
		return []corev1.Pod{pod}, nil
	}
	onNode := p.OnIncidentNode == nil || *p.OnIncidentNode
	if onNode && req.NodeName == "" {
		return nil, errors.New("onIncidentNode is set but the incident has no node")
	}
	sel, err := metav1.LabelSelectorAsSelector(&p.LabelSelector)
	if err != nil {
		return nil, fmt.Errorf("labelSelector: %w", err)
	}
	if sel.Empty() {
		return nil, errors.New("labelSelector is empty; refusing to restart every pod in the namespace")
	}
	opts := []client.ListOption{client.InNamespace(p.Namespace), client.MatchingLabelsSelector{Selector: sel}}
	if onNode {
		opts = append(opts, client.MatchingFieldsSelector{Selector: fields.OneTermEqualSelector("spec.nodeName", req.NodeName)})
	}
	if p.TargetOnly && (req.Target.Kind != "Pod" || req.Target.Namespace != p.Namespace) {
		return nil, fmt.Errorf("targetOnly needs a Pod target in namespace %s; the incident's target is %s %s/%s",
			p.Namespace, req.Target.Kind, req.Target.Namespace, req.Target.Name)
	}
	var pods corev1.PodList
	if err := e.Reader.List(ctx, &pods, opts...); err != nil {
		return nil, fmt.Errorf("listing pods: %w", err)
	}
	if p.TargetOnly {
		pods.Items = slices.DeleteFunc(pods.Items, func(pod corev1.Pod) bool { return pod.Name != req.Target.Name })
	}
	return pods.Items, nil
}

// ControlPlaneComponent reports whether labels in namespace mark a pod of a
// control-plane component, as kubeadm labels its static pods.
func ControlPlaneComponent(namespace string, labels map[string]string) bool {
	if namespace != metav1.NamespaceSystem {
		return false
	}
	if labels["tier"] == "control-plane" {
		return true
	}
	switch labels["component"] {
	case "kube-apiserver", "etcd", "kube-scheduler", "kube-controller-manager":
		return true
	}
	return false
}

func (e *Executor) restartPod(ctx context.Context, req Request) (Result, error) {
	pods, err := e.RestartPodTargets(ctx, req)
	if err != nil {
		return Result{}, err
	}
	return e.restartPods(ctx, req, pods)
}

// restartPods deletes pods, one per round, as restartPod describes.
func (e *Executor) restartPods(ctx context.Context, req Request, pods []corev1.Pod) (Result, error) {
	var old []*corev1.Pod
	terminating := ""
	for i := range pods {
		pod := &pods[i]
		switch {
		case pod.DeletionTimestamp != nil:
			terminating = pod.Name
		case pod.CreationTimestamp.Time.Before(req.Started):
			old = append(old, pod)
		}
	}
	if req.Started.IsZero() {
		return Result{}, errors.New("the step has no start time")
	}
	// The first round runs in the same instant the step starts.
	if req.Now.Equal(req.Started) && len(old) == 0 {
		return Result{}, errors.New("no pod matches")
	}
	if len(old) > MaxPods {
		return Result{}, fmt.Errorf("%d pods match; the limit is %d", len(old), MaxPods)
	}
	for _, pod := range old {
		if metav1.GetControllerOfNoCopy(pod) == nil {
			return Result{}, fmt.Errorf("pod %s has no controller; deleting it would not restart it", pod.Name)
		}
	}
	if terminating != "" && !req.DryRun {
		return Result{Message: fmt.Sprintf("waiting for pod %s to go; %d left to restart", terminating, len(old))}, nil
	}
	if len(old) == 0 {
		return Result{Done: true, Message: "all matching pods restarted"}, nil
	}
	batch := old[:1]
	if req.DryRun {
		batch = old
	}
	names := make([]string, 0, len(batch))
	for _, pod := range batch {
		err := e.Client.Delete(ctx, pod, &client.DeleteOptions{
			DryRun:        dryRun(req.DryRun),
			Preconditions: &metav1.Preconditions{UID: &pod.UID},
		})
		if err != nil && !apierrors.IsNotFound(err) {
			return Result{}, fmt.Errorf("deleting pod %s: %w", pod.Name, err)
		}
		names = append(names, pod.Name)
	}
	if req.DryRun {
		return Result{Done: true, Message: "dry run: would delete pods " + strings.Join(names, ", ")}, nil
	}
	return Result{Message: fmt.Sprintf("deleted pod %s; %d left to restart", names[0], len(old)-1)}, nil
}

// rolloutRestart does what `kubectl rollout restart` does.
func (e *Executor) rolloutRestart(ctx context.Context, req Request) (Result, error) {
	p := req.Action.RolloutRestart
	var obj client.Object
	switch p.Kind {
	case "Deployment":
		obj = &appsv1.Deployment{}
	case "DaemonSet":
		obj = &appsv1.DaemonSet{}
	case "StatefulSet":
		obj = &appsv1.StatefulSet{}
	default:
		return Result{}, fmt.Errorf("unknown workload kind %q", p.Kind)
	}
	obj.SetNamespace(p.Namespace)
	obj.SetName(p.Name)
	patch := fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{%q:%q}}}}}`,
		RestartedAtAnnotation, req.Now.UTC().Format(time.RFC3339))
	if err := e.Client.Patch(ctx, obj, client.RawPatch(types.MergePatchType, []byte(patch)),
		&client.PatchOptions{DryRun: dryRun(req.DryRun)}); err != nil {
		return Result{}, fmt.Errorf("restarting %s %s/%s: %w", p.Kind, p.Namespace, p.Name, err)
	}
	return Result{Done: true, Message: fmt.Sprintf("%srestarted %s %s/%s", prefix(req.DryRun), p.Kind, p.Namespace, p.Name)}, nil
}

func (e *Executor) cordon(ctx context.Context, req Request) (Result, error) {
	if req.NodeName == "" {
		return Result{}, errors.New("the incident has no node to cordon")
	}
	var node corev1.Node
	if err := e.Client.Get(ctx, client.ObjectKey{Name: req.NodeName}, &node); err != nil {
		return Result{}, fmt.Errorf("reading node %s: %w", req.NodeName, err)
	}
	if node.Spec.Unschedulable {
		return Result{Done: true, Message: "node " + node.Name + " was already cordoned"}, nil
	}
	patch := []byte(`{"spec":{"unschedulable":true}}`)
	if err := e.Client.Patch(ctx, &node, client.RawPatch(types.MergePatchType, patch),
		&client.PatchOptions{DryRun: dryRun(req.DryRun)}); err != nil {
		return Result{}, fmt.Errorf("cordoning node %s: %w", node.Name, err)
	}
	return Result{Done: true, Message: prefix(req.DryRun) + "cordoned node " + node.Name}, nil
}

// drain cordons the node and evicts its pods through the Eviction API, so
// PodDisruptionBudgets hold. Each call evicts what it can and reports Done
// once no evictable pod is left. Like `kubectl drain` without --force, it
// refuses pods that have no controller, and pods with emptyDir data unless
// deleteEmptyDirData is set. DaemonSet pods, mirror pods and finished pods
// stay.
func (e *Executor) drain(ctx context.Context, req Request) (Result, error) {
	if _, err := e.cordon(ctx, req); err != nil {
		return Result{}, err
	}
	deleteEmptyDir := req.Action.Drain != nil && req.Action.Drain.DeleteEmptyDirData
	var pods corev1.PodList
	if err := e.Reader.List(ctx, &pods,
		client.MatchingFieldsSelector{Selector: fields.OneTermEqualSelector("spec.nodeName", req.NodeName)}); err != nil {
		return Result{}, fmt.Errorf("listing pods on node %s: %w", req.NodeName, err)
	}
	var evict []*corev1.Pod
	for i := range pods.Items {
		pod := &pods.Items[i]
		switch {
		case pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed:
			continue
		case pod.Annotations[corev1.MirrorPodAnnotationKey] != "":
			continue
		case ownedBy(pod, "DaemonSet"):
			continue
		case metav1.GetControllerOfNoCopy(pod) == nil:
			return Result{}, fmt.Errorf("pod %s/%s has no controller; drain will not delete it", pod.Namespace, pod.Name)
		case !deleteEmptyDir && hasEmptyDir(pod):
			return Result{}, fmt.Errorf("pod %s/%s has emptyDir data and deleteEmptyDirData is not set", pod.Namespace, pod.Name)
		}
		evict = append(evict, pod)
	}
	if len(evict) == 0 {
		return Result{Done: true, Message: prefix(req.DryRun) + "drained node " + req.NodeName}, nil
	}

	var blocked []string
	for _, pod := range evict {
		if pod.DeletionTimestamp != nil {
			blocked = append(blocked, pod.Namespace+"/"+pod.Name+" (terminating)")
			continue
		}
		ev := &policyv1.Eviction{
			Name: pod.Name, Namespace: pod.Namespace,
			DeleteOptions: &metav1.DeleteOptions{DryRun: dryRun(req.DryRun)},
		}
		err := e.Client.SubResource("eviction").Create(ctx, pod, ev,
			&client.SubResourceCreateOptions{DryRun: dryRun(req.DryRun)})
		switch {
		case err == nil, apierrors.IsNotFound(err):
		case apierrors.IsTooManyRequests(err):
			// A PodDisruptionBudget does not allow it yet.
			blocked = append(blocked, pod.Namespace+"/"+pod.Name+" (disruption budget)")
		default:
			return Result{}, fmt.Errorf("evicting pod %s/%s: %w", pod.Namespace, pod.Name, err)
		}
	}
	if req.DryRun {
		// Nothing leaves in a dry run, so one round is all there is.
		msg := fmt.Sprintf("dry run: would evict %d pods from node %s", len(evict), req.NodeName)
		if len(blocked) > 0 {
			msg += "; blocked now: " + strings.Join(blocked, ", ")
		}
		return Result{Done: true, Message: msg}, nil
	}
	msg := fmt.Sprintf("waiting for %d pods to leave node %s", len(evict), req.NodeName)
	if len(blocked) > 0 {
		msg += "; blocked: " + strings.Join(blocked, ", ")
	}
	return Result{Message: msg}, nil
}

func ownedBy(pod *corev1.Pod, kind string) bool {
	ref := metav1.GetControllerOfNoCopy(pod)
	return ref != nil && ref.Kind == kind
}

func hasEmptyDir(pod *corev1.Pod) bool {
	return slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool { return v.EmptyDir != nil })
}
