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

package actions

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Target kinds of the storage actions.
const (
	KindVolumeAttachment = "VolumeAttachment"
	KindPVC              = "PersistentVolumeClaim"
)

// Annotations the PV controller sets on a claim it hands to an external
// provisioner; the beta one on older clusters.
const (
	annStorageProvisioner     = "volume.kubernetes.io/storage-provisioner"
	annBetaStorageProvisioner = "volume.beta.kubernetes.io/storage-provisioner"
)

// deleteVolumeAttachment deletes the target VolumeAttachment, only while the
// Node it names does not exist. The Node is read from the API server right
// before, not from a cache.
func (e *Executor) deleteVolumeAttachment(ctx context.Context, req Request) (Result, error) {
	t := req.Target
	if t.Kind != KindVolumeAttachment {
		return Result{}, fmt.Errorf("the incident's target is a %s; DeleteVolumeAttachment needs a VolumeAttachment", t.Kind)
	}
	var va storagev1.VolumeAttachment
	err := e.Reader.Get(ctx, client.ObjectKey{Name: t.Name}, &va)
	switch {
	case apierrors.IsNotFound(err):
		return Result{Done: true, Message: "VolumeAttachment " + t.Name + " is already gone"}, nil
	case err != nil:
		return Result{}, fmt.Errorf("reading VolumeAttachment %s: %w", t.Name, err)
	case va.DeletionTimestamp != nil:
		return Result{}, fmt.Errorf("VolumeAttachment %s is already being deleted and waits on its finalizers %v; "+
			"removing them is for a human", t.Name, va.Finalizers)
	case va.Spec.NodeName == "":
		return Result{}, fmt.Errorf("VolumeAttachment %s names no node", t.Name)
	}
	var node corev1.Node
	err = e.Reader.Get(ctx, client.ObjectKey{Name: va.Spec.NodeName}, &node)
	switch {
	case err == nil:
		return Result{}, fmt.Errorf("node %s exists; VolumeAttachment %s is not stale", va.Spec.NodeName, t.Name)
	case !apierrors.IsNotFound(err):
		return Result{}, fmt.Errorf("reading node %s: %w", va.Spec.NodeName, err)
	}
	if err := e.Client.Delete(ctx, &va, &client.DeleteOptions{
		DryRun:        dryRun(req.DryRun),
		Preconditions: &metav1.Preconditions{UID: &va.UID},
	}); err != nil && !apierrors.IsNotFound(err) {
		return Result{}, fmt.Errorf("deleting VolumeAttachment %s: %w", t.Name, err)
	}
	what := fmt.Sprintf("VolumeAttachment %s of %s on node %s, which is gone", t.Name, attachedVolume(&va), va.Spec.NodeName)
	if req.DryRun {
		return Result{Done: true, Message: "dry run: would delete " + what}, nil
	}
	return Result{Done: true, Message: "deleted " + what}, nil
}

func attachedVolume(va *storagev1.VolumeAttachment) string {
	if pv := va.Spec.Source.PersistentVolumeName; pv != nil {
		return "volume " + *pv
	}
	return "an inline volume"
}

// unsafeLeaseChars are what csi-lib-utils replaces in a Lease name.
var unsafeLeaseChars = regexp.MustCompile(`[^a-zA-Z0-9-]`)

// ProvisionerLease is the name of the leader-election Lease of an external
// provisioner, as csi-lib-utils makes it from the provisioner's name.
func ProvisionerLease(provisioner string) string {
	name := unsafeLeaseChars.ReplaceAllString(strings.ReplaceAll(provisioner, "/", "-"), "-")
	if strings.HasSuffix(name, "-") {
		name += "X"
	}
	return name
}

// restartProvisioner restarts the leader pod of the provisioner the target
// claim waits on, as RestartPod does: one round deletes it, later rounds
// wait for it to go. A claim that is no longer Pending needs nothing.
func (e *Executor) restartProvisioner(ctx context.Context, req Request) (Result, error) {
	t := req.Target
	if t.Kind != KindPVC {
		return Result{}, fmt.Errorf("the incident's target is a %s; RestartProvisioner needs a PersistentVolumeClaim", t.Kind)
	}
	var pvc corev1.PersistentVolumeClaim
	err := e.Reader.Get(ctx, client.ObjectKey{Namespace: t.Namespace, Name: t.Name}, &pvc)
	first := req.Now.Equal(req.Started)
	switch {
	case apierrors.IsNotFound(err):
		return Result{Done: true, Message: "claim " + t.Namespace + "/" + t.Name + " is gone"}, nil
	case err != nil:
		return Result{}, fmt.Errorf("reading claim %s/%s: %w", t.Namespace, t.Name, err)
	case pvc.Status.Phase != corev1.ClaimPending && first:
		return Result{Done: true, Message: "claim " + t.Namespace + "/" + t.Name + " is " + string(pvc.Status.Phase) +
			"; nothing to do"}, nil
	}
	// Only before restarting: a new leader may fail once while its driver
	// registers again, and that is no reason to fail the step.
	if first {
		if msg, err := e.recentProvisioningError(ctx, &pvc, req.Now); err != nil {
			return Result{}, err
		} else if msg != "" {
			return Result{}, fmt.Errorf("the provisioner answered with an error in the last %s, so it is not hung: %s",
				provisioningErrorWindow, msg)
		}
	}
	provisioner := pvc.Annotations[annStorageProvisioner]
	if provisioner == "" {
		provisioner = pvc.Annotations[annBetaStorageProvisioner]
	}
	if provisioner == "" {
		return Result{}, fmt.Errorf("claim %s/%s names no external provisioner", t.Namespace, t.Name)
	}
	pods, err := e.provisionerLeader(ctx, provisioner)
	if err != nil {
		return Result{}, err
	}
	if len(pods) == 0 && !first {
		// The leader pod went; its replacement has not taken the Lease yet.
		return Result{Done: true, Message: "the old leader pod of provisioner " + provisioner + " is gone"}, nil
	}
	return e.restartPods(ctx, req, pods)
}

// provisioningErrorWindow is how recent a ProvisioningFailed Event must be
// to show that the provisioner answers.
const provisioningErrorWindow = 10 * time.Minute

// recentProvisioningError returns the message of a ProvisioningFailed Event
// about the claim from the last provisioningErrorWindow, or "".
func (e *Executor) recentProvisioningError(ctx context.Context, pvc *corev1.PersistentVolumeClaim,
	now time.Time) (string, error) {
	var events corev1.EventList
	if err := e.Reader.List(ctx, &events, client.InNamespace(pvc.Namespace),
		client.MatchingFieldsSelector{Selector: fields.OneTermEqualSelector("involvedObject.uid", string(pvc.UID))}); err != nil {
		return "", fmt.Errorf("listing the Events of claim %s/%s: %w", pvc.Namespace, pvc.Name, err)
	}
	for _, ev := range events.Items {
		if ev.Reason != "ProvisioningFailed" {
			continue
		}
		last := ev.LastTimestamp.Time
		if last.IsZero() {
			last = ev.EventTime.Time
		}
		if now.Sub(last) < provisioningErrorWindow {
			return ev.Message, nil
		}
	}
	return "", nil
}

// provisionerLeader finds the pod that holds the provisioner's Lease. The
// holder is the pod's name, or for a provisioner on the host network the
// node's: then it is the pod with a csi-provisioner container on that node,
// in the Lease's namespace. A holder pod that is gone gives none.
func (e *Executor) provisionerLeader(ctx context.Context, provisioner string) ([]corev1.Pod, error) {
	name := ProvisionerLease(provisioner)
	var leases coordinationv1.LeaseList
	if err := e.Reader.List(ctx, &leases,
		client.MatchingFieldsSelector{Selector: fields.OneTermEqualSelector("metadata.name", name)}); err != nil {
		return nil, fmt.Errorf("listing Leases named %s: %w", name, err)
	}
	switch len(leases.Items) {
	case 0:
		return nil, fmt.Errorf("no Lease %s: provisioner %s does not use leader election, or runs elsewhere", name, provisioner)
	case 1:
	default:
		return nil, fmt.Errorf("%d Leases are named %s, in more than one namespace", len(leases.Items), name)
	}
	lease := &leases.Items[0]
	holder := ""
	if lease.Spec.HolderIdentity != nil {
		holder = *lease.Spec.HolderIdentity
	}
	if holder == "" {
		return nil, fmt.Errorf("lease %s/%s has no holder", lease.Namespace, name)
	}
	var pod corev1.Pod
	err := e.Reader.Get(ctx, client.ObjectKey{Namespace: lease.Namespace, Name: holder}, &pod)
	switch {
	case err == nil:
		return []corev1.Pod{pod}, nil
	case !apierrors.IsNotFound(err):
		return nil, fmt.Errorf("reading pod %s/%s: %w", lease.Namespace, holder, err)
	}
	var onNode corev1.PodList
	if err := e.Reader.List(ctx, &onNode, client.InNamespace(lease.Namespace),
		client.MatchingFieldsSelector{Selector: fields.OneTermEqualSelector("spec.nodeName", holder)}); err != nil {
		return nil, fmt.Errorf("listing pods on %s: %w", holder, err)
	}
	var out []corev1.Pod
	for _, p := range onNode.Items {
		for _, c := range p.Spec.Containers {
			if strings.Contains(c.Image, "csi-provisioner") {
				out = append(out, p)
				break
			}
		}
	}
	if len(out) > 1 {
		return nil, errors.New("more than one csi-provisioner pod on node " + holder + " in namespace " + lease.Namespace)
	}
	return out, nil
}
