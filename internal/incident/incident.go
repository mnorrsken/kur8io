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

// Package incident turns check observations into Incident objects. The
// controller uses it for Kubernetes-source checks and the node agent for node
// probes, so both write incidents the same way.
package incident

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// Labels on every Incident.
const (
	LabelCheck       = "kur8io.nlforge.se/check"
	LabelFingerprint = "kur8io.nlforge.se/fingerprint"
	// LabelNode is set when the incident has a node. The node agent caches
	// only its own node's incidents by this label.
	LabelNode = "kur8io.nlforge.se/node"
)

// maxHistory matches the CRD's maxItems on status.history.
const maxHistory = 50

// Fingerprint is a stable hash of a check and a target. There is one
// Incident per fingerprint; a fault that comes back reuses it.
func Fingerprint(check string, t kur8iov1alpha1.Target) string {
	sum := sha256.Sum256([]byte(check + "\x00" + t.Kind + "\x00" + t.Namespace + "\x00" + t.Name))
	return hex.EncodeToString(sum[:8])
}

// Name is the Incident's object name: the check name and the fingerprint.
func Name(check, fingerprint string) string {
	const maxName = 253
	prefix := check
	if len(prefix) > maxName-len(fingerprint)-1 {
		prefix = prefix[:maxName-len(fingerprint)-1]
	}
	return prefix + "-" + fingerprint
}

// SetPhase moves an incident to a phase and records it in the history,
// dropping the oldest entries beyond the limit. It does nothing if the phase
// does not change.
func SetPhase(st *kur8iov1alpha1.IncidentStatus, now time.Time, phase kur8iov1alpha1.IncidentPhase, msg string) bool {
	if st.Phase == phase {
		return false
	}
	st.Phase = phase
	st.History = append(st.History, kur8iov1alpha1.HistoryEntry{
		Time:    metav1.NewTime(now),
		Phase:   phase,
		Message: cut(msg, 512),
	})
	if n := len(st.History) - maxHistory; n > 0 {
		st.History = st.History[n:]
	}
	return true
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// Observation is what one check run saw on one target.
type Observation struct {
	Target   kur8iov1alpha1.Target
	NodeName string
	Fault    bool
	Evidence []kur8iov1alpha1.EvidenceEntry
	// Err is set when faultWhen could not be evaluated. The target counts as
	// seen, but its incident is left as it is: an error is not an answer.
	Err error
	// Since is when the observer first saw the fault that it still sees, if
	// it keeps track: the node agent does, also while the API is away.
	Since time.Time
}

// startSlack is how much earlier than faultSince a fault must have been seen
// for the incident to say so. Less is only the time a run takes.
const startSlack = 10 * time.Second

// Apply writes one check run's observations to Incidents.
//
//   - A fault creates the incident if needed and marks it present, except
//     on a node in maintenance (Policy status.maintenance): there a fault
//     opens no incident and reopens no resolved one. An incident whose
//     fault is present is kept up to date.
//   - No fault marks an open incident as not present.
//   - When complete is true, obs covers every target of the check, and open
//     incidents of targets not in obs (deleted objects) are marked not
//     present too.
//
// Status writes are skipped when nothing would change, so a healthy target
// with a resolved incident costs no API call.
func Apply(ctx context.Context, c client.Client, now time.Time, check *kur8iov1alpha1.KuratioCheck,
	obs []Observation, complete bool) error {
	return apply(ctx, c, now, check, nil, obs, client.MatchingLabels{LabelCheck: check.Name},
		func(t kur8iov1alpha1.Target) string { return Fingerprint(check.Name, t) }, complete)
}

// ApplyInNamespace is Apply for Kuratio Workloads: obs are about the
// namespace of a team's Policy, and so are the incidents. They belong to the
// Policy, so they go when it is deleted.
func ApplyInNamespace(ctx context.Context, c client.Client, now time.Time, check *kur8iov1alpha1.KuratioCheck,
	policy *kur8iov1alpha1.KuratioPolicy, obs []Observation, complete bool) error {
	return apply(ctx, c, now, check, policy, obs, client.MatchingLabels{LabelCheck: check.Name},
		func(t kur8iov1alpha1.Target) string { return Fingerprint(check.Name, t) }, complete)
}

// ApplyOnNode writes one node agent's observations of a check whose probe
// names targets on the node, such as the node's PersistentVolumeClaims. An
// incident is per target and node: a claim seen later on another node is
// another incident, which that node's agent may write (the agent admission
// policy lets an agent write only its own node's). The node itself as
// target keeps the fingerprint Apply gives it. With complete, open
// incidents of the check on this node whose targets are not in obs are
// marked not present; other nodes' are left alone.
func ApplyOnNode(ctx context.Context, c client.Client, now time.Time, check *kur8iov1alpha1.KuratioCheck,
	obs []Observation, node string, complete bool) error {
	return apply(ctx, c, now, check, nil, obs, client.MatchingLabels{LabelCheck: check.Name, LabelNode: node},
		func(t kur8iov1alpha1.Target) string {
			if t.Kind == "Node" && t.Name == node {
				return Fingerprint(check.Name, t)
			}
			return Fingerprint(check.Name+"\x00"+node, t)
		}, complete)
}

// apply writes the incidents, in the namespace of owner if there is one.
func apply(ctx context.Context, c client.Client, now time.Time, check *kur8iov1alpha1.KuratioCheck,
	owner *kur8iov1alpha1.KuratioPolicy, obs []Observation, sel client.MatchingLabels, fingerprint func(kur8iov1alpha1.Target) string,
	complete bool) error {
	namespace := ""
	if owner != nil {
		namespace = owner.Namespace
	}
	var list kur8iov1alpha1.KuratioIncidentList
	if err := c.List(ctx, &list, client.InNamespace(namespace), sel); err != nil {
		return fmt.Errorf("listing incidents of check %s: %w", check.Name, err)
	}
	byFP := make(map[string]*kur8iov1alpha1.KuratioIncident, len(list.Items))
	for i := range list.Items {
		byFP[list.Items[i].Spec.Fingerprint] = &list.Items[i]
	}

	var maint map[string]bool
	inMaintenance := func(node string) bool {
		if node == "" {
			return false
		}
		if maint == nil {
			maint = MaintenanceNodes(ctx, c)
		}
		return maint[node]
	}

	var errs []error
	seen := make(map[string]bool, len(obs))
	for _, o := range obs {
		fp := fingerprint(o.Target)
		seen[fp] = true
		if o.Err != nil {
			continue
		}
		inc := byFP[fp]
		if o.Fault && (inc == nil || !inc.Status.FaultPresent) && inMaintenance(o.NodeName) {
			continue
		}
		if o.Fault && inc == nil {
			var err error
			if inc, err = create(ctx, c, check, owner, o, fp); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if inc == nil {
			continue
		}
		if err := observe(ctx, c, now, inc, check, o); err != nil {
			errs = append(errs, err)
		}
	}
	if complete {
		for fp, inc := range byFP {
			if !seen[fp] {
				if err := observe(ctx, c, now, inc, check, Observation{}); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}

// MaintenanceNodes returns the nodes the Policy lists as in maintenance.
// Without a Policy it returns none: Kuratio then reports every fault.
func MaintenanceNodes(ctx context.Context, c client.Reader) map[string]bool {
	var p kur8iov1alpha1.KuratioPolicy
	out := map[string]bool{}
	if err := c.Get(ctx, client.ObjectKey{Name: kur8iov1alpha1.PolicyName}, &p); err != nil {
		return out
	}
	for _, m := range p.Status.Maintenance {
		out[m.Node] = true
	}
	return out
}

// MaintenanceNames returns the names of the nodes in maintenance, for the
// CEL variable maintenanceNodes.
func MaintenanceNames(p *kur8iov1alpha1.KuratioPolicy) []string {
	out := []string{}
	if p == nil {
		return out
	}
	for _, m := range p.Status.Maintenance {
		out = append(out, m.Node)
	}
	return out
}

// InfraNamespaces returns the infrastructure namespaces, sorted:
// kube-system, Kuratio's own and those the Policy, which may be nil, names.
func InfraNamespaces(p *kur8iov1alpha1.KuratioPolicy, own string) []string {
	out := []string{metav1.NamespaceSystem}
	if own != "" {
		out = append(out, own)
	}
	if p != nil {
		out = append(out, p.Spec.InfraNamespaces...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func create(ctx context.Context, c client.Client, check *kur8iov1alpha1.KuratioCheck,
	owner *kur8iov1alpha1.KuratioPolicy, o Observation, fp string) (*kur8iov1alpha1.KuratioIncident, error) {
	inc := &kur8iov1alpha1.KuratioIncident{
		Name:   Name(check.Name, fp),
		Labels: map[string]string{LabelCheck: check.Name, LabelFingerprint: fp},
		Spec: kur8iov1alpha1.IncidentSpec{
			Fingerprint: fp,
			CheckRef:    check.Name,
			Domain:      check.Spec.Domain,
			Target:      o.Target,
			NodeName:    o.NodeName,
		},
	}
	if o.NodeName != "" {
		inc.Labels[LabelNode] = o.NodeName
	}
	if owner != nil {
		inc.Namespace = owner.Namespace
		if err := controllerutil.SetOwnerReference(owner, inc, c.Scheme()); err != nil {
			return nil, fmt.Errorf("owning incident %s: %w", inc.Name, err)
		}
	}
	err := c.Create(ctx, inc)
	if apierrors.IsAlreadyExists(err) {
		// Created by an earlier run that the cache has not caught up with.
		err = c.Get(ctx, client.ObjectKeyFromObject(inc), inc)
	}
	if err != nil {
		return nil, fmt.Errorf("creating incident %s: %w", inc.Name, err)
	}
	return inc, nil
}

// observe records one observation on an incident's status.
func observe(ctx context.Context, c client.Client, now time.Time, inc *kur8iov1alpha1.KuratioIncident,
	check *kur8iov1alpha1.KuratioCheck, o Observation) error {
	st, fault := &inc.Status, o.Fault
	if !fault && !st.FaultPresent && st.Phase == kur8iov1alpha1.IncidentResolved {
		return nil
	}
	base := inc.DeepCopy()
	t := metav1.NewTime(now)
	st.FaultPresent = fault
	st.LastCheckedTime = &t
	if !fault {
		st.FaultSince, st.FaultStartTime = nil, nil
	}
	if fault {
		st.LastSeenTime = &t
		if st.FirstSeenTime == nil {
			st.FirstSeenTime = &t
		}
		if st.FaultSince == nil {
			st.FaultSince = &t
			if !o.Since.IsZero() && now.Sub(o.Since) >= startSlack {
				since := metav1.NewTime(o.Since)
				st.FaultStartTime = &since
			}
		}
		st.Evidence = o.Evidence
		st.Severity = check.Spec.Severity.OrDefault()
		if st.Phase == "" {
			SetPhase(st, now, kur8iov1alpha1.IncidentDetected, "fault detected")
		}
	}
	// The optimistic lock makes a concurrent writer (the Incident reconciler)
	// fail with a conflict instead of losing its history entry.
	if err := c.Status().Patch(ctx, inc, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("updating incident %s: %w", inc.Name, err)
	}
	return nil
}
