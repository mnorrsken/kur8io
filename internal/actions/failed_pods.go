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
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// MaxFailedPods caps how many pods one RemoveFailedPods step deletes.
	MaxFailedPods = 200
	// defaultFailedFor matches the CRD's default.
	defaultFailedFor = time.Hour
	// maxPodsNamed bounds the pods named in a step's message.
	maxPodsNamed = 5
)

// FailedAt is when a pod ended: the last time one of its containers
// finished or one of its conditions changed (an evicted pod that never
// started has only those), or else when it was made.
func FailedAt(pod *corev1.Pod) time.Time {
	at := pod.CreationTimestamp.Time
	for _, c := range pod.Status.Conditions {
		if c.LastTransitionTime.After(at) {
			at = c.LastTransitionTime.Time
		}
	}
	for _, c := range slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses) {
		if t := c.State.Terminated; t != nil && t.FinishedAt.After(at) {
			at = t.FinishedAt.Time
		}
	}
	return at
}

// removeFailedPods deletes the Failed pods of ReplicaSets that ended a while
// ago, oldest first. A failed pod never runs again, so this stops nothing:
// the ReplicaSet does not count it. DaemonSets and StatefulSets delete
// theirs, and a Job's failed pods are its record.
func (e *Executor) removeFailedPods(ctx context.Context, req Request) (Result, error) {
	olderThan := defaultFailedFor
	if p := req.Action.RemoveFailedPods; p != nil && p.OlderThan.Duration > 0 {
		olderThan = p.OlderThan.Duration
	}
	var list corev1.PodList
	if err := e.Reader.List(ctx, &list, client.MatchingFieldsSelector{
		Selector: fields.OneTermEqualSelector("status.phase", string(corev1.PodFailed))}); err != nil {
		return Result{}, fmt.Errorf("listing failed pods: %w", err)
	}
	pods := slices.DeleteFunc(list.Items, func(p corev1.Pod) bool {
		return p.Status.Phase != corev1.PodFailed || p.DeletionTimestamp != nil || !ownedBy(&p, "ReplicaSet") ||
			req.Now.Sub(FailedAt(&p)) < olderThan
	})
	if len(pods) == 0 {
		return Result{Done: true, Message: fmt.Sprintf("no failed pod of a ReplicaSet is older than %s", olderThan)}, nil
	}
	slices.SortStableFunc(pods, func(a, b corev1.Pod) int { return FailedAt(&a).Compare(FailedAt(&b)) })
	left := max(len(pods)-MaxFailedPods, 0)
	pods = pods[:len(pods)-left]
	names := make([]string, 0, maxPodsNamed)
	for i := range pods {
		p := &pods[i]
		// The resourceVersion too: nothing about the pod changed since.
		err := e.Client.Delete(ctx, p, &client.DeleteOptions{DryRun: dryRun(req.DryRun),
			Preconditions: &metav1.Preconditions{UID: &p.UID, ResourceVersion: &p.ResourceVersion}})
		if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
			return Result{}, fmt.Errorf("deleting pod %s/%s (%d deleted before it): %w", p.Namespace, p.Name, i, err)
		}
		if len(names) < maxPodsNamed {
			names = append(names, p.Namespace+"/"+p.Name)
		}
	}
	verb := "deleted"
	if req.DryRun {
		verb = "dry run: would delete"
	}
	msg := fmt.Sprintf("%s %d failed pods: %s", verb, len(pods), strings.Join(names, ", "))
	if more := len(pods) - len(names); more > 0 {
		msg += fmt.Sprintf(" and %d more", more)
	}
	if left > 0 {
		msg += fmt.Sprintf("; %d left for the next run", left)
	}
	return Result{Done: true, Message: msg}, nil
}
