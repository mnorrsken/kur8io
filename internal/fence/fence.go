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

// Package fence proves that a node that nobody can reach no longer runs
// anything, so that its pods and volumes may move to other nodes.
//
// Each node agent (package internal/agent/fence) renews a Lease and feeds the
// kernel's watchdog. It stops feeding when its node is cut off, and the
// watchdog then resets the machine. The controller (Tracker) watches the Leases
// and works out when that must have happened.
//
// An agent feeds the watchdog only while it has evidence, at most FreshFor
// old, of one of two things:
//
//  1. It renewed its Lease.
//  2. More than half of its group (itself and the witnesses that its Lease
//     names) have not renewed theirs for QuietFor. Then the API is down, and
//     not only this node's way to it: an outage must not reset the cluster.
//
// The controller holds a node for dead when, for all of WaitFor, its Lease did
// not change and more than half of its group did renew theirs. Two majorities
// of one group share a member. That member cannot have been quiet and have
// renewed, so the agent had neither kind of evidence, its last feeding is
// longer ago than the watchdog's timeout, and the machine has been reset.
//
// All times are measured on one machine each; clocks are never compared.
package fence

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

const (
	// RenewEvery is how often an agent renews its Lease and asks its
	// witnesses.
	RenewEvery = 10 * time.Second
	// PollEvery is how often the controller reads the Leases, and maxPoll the
	// longest time between two reads after which what it saw still counts.
	PollEvery = 5 * time.Second
	maxPoll   = 20 * time.Second
	// FreshFor is how old the evidence may be on which an agent feeds the
	// watchdog. It is longer than QuietFor, so that in an outage of the API
	// the witnesses say so before an agent's own evidence is too old.
	FreshFor = 150 * time.Second
	// QuietFor is how long an agent has not renewed its Lease before it says
	// so to others. It is more than 2*MaxGap+maxPoll, the longest time that an
	// agent which the controller counts as renewing can be without a renewal.
	QuietFor = 2 * time.Minute
	// MaxGap is the longest time between two renewals of an agent that the
	// controller counts as renewing.
	MaxGap = 40 * time.Second
	// margin is for a machine that stalls between looking at its evidence and
	// feeding, and for the reset itself.
	margin = time.Minute

	// MinTimeout and MaxTimeout bound the watchdog's timeout. The runbook's
	// step waits 30 minutes, which is more than WaitFor(MaxTimeout).
	MinTimeout = 30 * time.Second
	MaxTimeout = 15 * time.Minute

	// MinWitnesses is the least that makes a majority without the node
	// itself; MaxWitnesses is enough for any cluster. An agent names an even
	// number: with an odd one, the group could be split in halves.
	MinWitnesses = 2
	MaxWitnesses = 10
)

// WaitFor is how long the controller must have seen a node silent, and its
// witnesses not, before the node's watchdog with this timeout has reset it:
// the evidence grows old, the timeout runs out, and the look back at what the
// witnesses did when they were asked.
func WaitFor(timeout time.Duration) time.Duration {
	return FreshFor + timeout + QuietFor + margin
}

// Label is on the Leases, and annotations hold the rest of the Record.
const (
	Label = "kur8io.nlforge.se/fence"

	leasePrefix = "kur8io-fence-"

	annArmed     = "kur8io.nlforge.se/fence-armed"
	annBoot      = "kur8io.nlforge.se/fence-boot-id"
	annPod       = "kur8io.nlforge.se/fence-pod"
	annPodUID    = "kur8io.nlforge.se/fence-pod-uid"
	annTimeout   = "kur8io.nlforge.se/fence-timeout"
	annWitnesses = "kur8io.nlforge.se/fence-witnesses"
	annConfirmed = "kur8io.nlforge.se/fence-confirmed"
)

// LeaseName is the name of a node's Lease.
func LeaseName(node string) string { return leasePrefix + node }

// Record is what an agent says about its node in the Lease.
type Record struct {
	Node string
	// Armed says that the watchdog runs and that the agent feeds it by the
	// rules above.
	Armed bool
	// Boot is the boot of the machine, and Pod and PodUID the agent's pod,
	// that this is true for.
	Boot, Pod string
	PodUID    types.UID
	// Timeout of the watchdog.
	Timeout time.Duration
	// Witnesses are the names of the other nodes in the group.
	Witnesses []string
	// Confirmed names the last renewal that the agent knows to have worked. A
	// renewal can reach the API while its answer is lost: then the Lease
	// changes, but the agent counts as quiet. So a witness counts as renewing
	// only when this changes. Empty keeps what the Lease has.
	Confirmed string
}

// Apply writes the Record to a Lease.
func (r Record) Apply(l *coordinationv1.Lease, now time.Time) {
	if l.Labels == nil {
		l.Labels = map[string]string{}
	}
	l.Labels[Label] = "true"
	confirmed := r.Confirmed
	if confirmed == "" {
		confirmed = l.Annotations[annConfirmed]
	}
	if l.Annotations == nil {
		l.Annotations = map[string]string{}
	}
	maps.Copy(l.Annotations, map[string]string{
		annArmed:     strconv.FormatBool(r.Armed),
		annBoot:      r.Boot,
		annPod:       r.Pod,
		annPodUID:    string(r.PodUID),
		annTimeout:   r.Timeout.String(),
		annWitnesses: strings.Join(r.Witnesses, ","),
		annConfirmed: confirmed,
	})
	// Gone with the pod, so an uninstall leaves nothing behind.
	l.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: r.Pod, UID: r.PodUID}}
	l.Spec.HolderIdentity = &r.Node
	l.Spec.LeaseDurationSeconds = new(int32(MaxGap / time.Second))
	l.Spec.RenewTime = &metav1.MicroTime{Time: now}
}

// Read reads the Record of a Lease.
func Read(l *coordinationv1.Lease) (Record, error) {
	r := Record{
		Node:      strings.TrimPrefix(l.Name, leasePrefix),
		Armed:     l.Annotations[annArmed] == "true",
		Boot:      l.Annotations[annBoot],
		Pod:       l.Annotations[annPod],
		PodUID:    types.UID(l.Annotations[annPodUID]),
		Confirmed: l.Annotations[annConfirmed],
	}
	if w := l.Annotations[annWitnesses]; w != "" {
		r.Witnesses = strings.Split(w, ",")
	}
	d, err := time.ParseDuration(l.Annotations[annTimeout])
	if err != nil {
		return r, fmt.Errorf("lease %s: the timeout: %w", l.Name, err)
	}
	r.Timeout = d
	return r, nil
}

// check says why a Record cannot prove anything about node.
func (r Record) check(node *corev1.Node) error {
	seen := map[string]bool{r.Node: true}
	for _, w := range r.Witnesses {
		if seen[w] {
			return fmt.Errorf("its witnesses are not valid: %v", r.Witnesses)
		}
		seen[w] = true
	}
	switch {
	case !r.Armed:
		return errors.New("its agent did not have the watchdog armed")
	case r.Boot == "" || r.Boot != node.Status.NodeInfo.BootID:
		return errors.New("the watchdog was armed in another boot of the node")
	case r.Timeout < MinTimeout || r.Timeout > MaxTimeout:
		return fmt.Errorf("the watchdog's timeout %s is not between %s and %s", r.Timeout, MinTimeout, MaxTimeout)
	case len(r.Witnesses) < MinWitnesses:
		return fmt.Errorf("it has %d witnesses; %d are needed", len(r.Witnesses), MinWitnesses)
	}
	return nil
}

// Majority reports whether n members are more than half of a group of a node
// and its witnesses.
func Majority(n int, witnesses []string) bool { return 2*n > len(witnesses)+1 }

// sorted is for messages.
func sorted(names []string) string {
	names = slices.Clone(names)
	slices.Sort(names)
	return strings.Join(names, ", ")
}
