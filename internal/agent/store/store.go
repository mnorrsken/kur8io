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
*/ // Package store keeps the node agent's copy of what it needs to probe: the
// Checks with a Node source and its own Node. It is written to disk on every
// change, so an agent that restarts while the API server is down can still
// probe.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// FileName of the snapshot in the state directory.
const FileName = "snapshot.json"

// Snapshot is what is kept.
type Snapshot struct {
	Checks []kur8iov1alpha1.KuratioCheck `json:"checks"`
	// Node is the agent's node, trimmed to what checks read.
	Node *corev1.Node `json:"node,omitempty"`
	// APIEndpoints are the API servers (host:port) of the kubernetes
	// EndpointSlice, so the agent can reach them after a restart while the
	// Service or the API is down.
	APIEndpoints []string `json:"apiEndpoints,omitempty"`
	// Runbooks are the runbooks the agent may run while the API is
	// unreachable (spec.offline), with their status (circuit breakers).
	Runbooks []kur8iov1alpha1.KuratioRunbook `json:"runbooks,omitempty"`
	// Policy is the cluster Policy, status included (the soak).
	Policy *kur8iov1alpha1.KuratioPolicy `json:"policy,omitempty"`
	// OfflineRuns is when the agent last ran each runbook on its own.
	OfflineRuns map[string]time.Time `json:"offlineRuns,omitempty"`
	// OfflineReports are the offline runs not yet reported as Events. They
	// are kept here, not in memory, because a run may reboot the node.
	OfflineReports []OfflineReport `json:"offlineReports,omitempty"`
}

// OfflineReport is one runbook the agent ran without the API.
type OfflineReport struct {
	ID      string    `json:"id"`
	Time    time.Time `json:"time"`
	Check   string    `json:"check"`
	Runbook string    `json:"runbook"`
	Message string    `json:"message"`
	Failed  bool      `json:"failed,omitempty"`
}

// Store is a Snapshot in memory and on disk.
type Store struct {
	mu   sync.RWMutex
	path string
	snap Snapshot
}

// Open loads the snapshot in dir, if there is one.
func Open(dir string) (*Store, error) {
	s := &Store{path: filepath.Join(dir, FileName)}
	data, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("reading snapshot: %w", err)
	}
	if err := json.Unmarshal(data, &s.snap); err != nil {
		// A damaged snapshot is replaced by the next one from the API.
		return s, fmt.Errorf("parsing snapshot %s: %w", s.path, err)
	}
	return s, nil
}

// Get returns a copy of the snapshot.
func (s *Store) Get() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := Snapshot{Checks: make([]kur8iov1alpha1.KuratioCheck, len(s.snap.Checks))}
	for i := range s.snap.Checks {
		s.snap.Checks[i].DeepCopyInto(&out.Checks[i])
	}
	if s.snap.Node != nil {
		out.Node = s.snap.Node.DeepCopy()
	}
	out.APIEndpoints = slices.Clone(s.snap.APIEndpoints)
	for i := range s.snap.Runbooks {
		out.Runbooks = append(out.Runbooks, *s.snap.Runbooks[i].DeepCopy())
	}
	if s.snap.Policy != nil {
		out.Policy = s.snap.Policy.DeepCopy()
	}
	out.OfflineRuns = maps.Clone(s.snap.OfflineRuns)
	out.OfflineReports = slices.Clone(s.snap.OfflineReports)
	return out
}

// SetRunbooks keeps the offline runbooks, trimmed to metadata, spec and
// status.
func (s *Store) SetRunbooks(all []kur8iov1alpha1.KuratioRunbook) error {
	var rbs []kur8iov1alpha1.KuratioRunbook
	for i := range all {
		rb := &all[i]
		if !rb.Spec.Offline {
			continue
		}
		rbs = append(rbs, kur8iov1alpha1.KuratioRunbook{
			TypeMeta: rb.TypeMeta,
			Name:     rb.Name, UID: rb.UID, Generation: rb.Generation,
			Spec:   *rb.Spec.DeepCopy(),
			Status: *rb.Status.DeepCopy(),
		})
	}
	slices.SortFunc(rbs, func(a, b kur8iov1alpha1.KuratioRunbook) int { return strings.Compare(a.Name, b.Name) })
	s.mu.Lock()
	defer s.mu.Unlock()
	if equality.Semantic.DeepEqual(s.snap.Runbooks, rbs) {
		return nil
	}
	s.snap.Runbooks = rbs
	return s.save()
}

// SetPolicy keeps the Policy's spec and status, without the plugins every
// agent found: many nodes' entries, none of which the agent needs. Nil when
// there is none.
func (s *Store) SetPolicy(p *kur8iov1alpha1.KuratioPolicy) error {
	var t *kur8iov1alpha1.KuratioPolicy
	if p != nil {
		t = &kur8iov1alpha1.KuratioPolicy{TypeMeta: p.TypeMeta, Name: p.Name, Generation: p.Generation,
			Spec: *p.Spec.DeepCopy(), Status: *p.Status.DeepCopy()}
		t.Status.Plugins = nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if equality.Semantic.DeepEqual(s.snap.Policy, t) {
		return nil
	}
	s.snap.Policy = t
	return s.save()
}

// SetOfflineRun records that the agent ran a runbook on its own at t.
func (s *Store) SetOfflineRun(runbook string, t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snap.OfflineRuns == nil {
		s.snap.OfflineRuns = map[string]time.Time{}
	}
	s.snap.OfflineRuns[runbook] = t
	return s.save()
}

// SetAPIEndpoints keeps the API server endpoints, sorted. An empty list
// keeps the old one: an outage must not erase what the agent learned.
func (s *Store) SetAPIEndpoints(eps []string) error {
	if len(eps) == 0 {
		return nil
	}
	eps = slices.Clone(eps)
	slices.Sort(eps)
	eps = slices.Compact(eps)
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.Equal(s.snap.APIEndpoints, eps) {
		return nil
	}
	s.snap.APIEndpoints = eps
	return s.save()
}

// SetChecks keeps the checks the agent runs, those with a Node or Plugin
// source, trimmed to metadata and spec. It writes to disk only when something changed.
func (s *Store) SetChecks(all []kur8iov1alpha1.KuratioCheck) error {
	var checks []kur8iov1alpha1.KuratioCheck
	for i := range all {
		c := &all[i]
		src := c.Spec.Source
		if (src.Type != kur8iov1alpha1.SourceNode || src.Node == nil) &&
			(src.Type != kur8iov1alpha1.SourcePlugin || src.Plugin == nil) {
			continue
		}
		checks = append(checks, kur8iov1alpha1.KuratioCheck{
			TypeMeta: c.TypeMeta,
			Name:     c.Name, UID: c.UID, Generation: c.Generation,
			Labels: c.Labels,
			Spec:   *c.Spec.DeepCopy(),
			Status: kur8iov1alpha1.CheckStatus{Conditions: c.Status.Conditions},
		})
	}
	slices.SortFunc(checks, func(a, b kur8iov1alpha1.KuratioCheck) int { return strings.Compare(a.Name, b.Name) })

	s.mu.Lock()
	defer s.mu.Unlock()
	if equality.Semantic.DeepEqual(s.snap.Checks, checks) {
		return nil
	}
	s.snap.Checks = checks
	return s.save()
}

// SetNode keeps the node's metadata, spec, conditions and system info.
// Condition times are dropped, so heartbeats do not rewrite the file.
func (s *Store) SetNode(n *corev1.Node) error {
	t := &corev1.Node{
		TypeMeta: n.TypeMeta,
		Name:     n.Name, UID: n.UID, Labels: n.Labels,
		Annotations: n.Annotations,
		Spec:        *n.Spec.DeepCopy(),
		Status:      corev1.NodeStatus{NodeInfo: n.Status.NodeInfo},
	}
	for _, c := range n.Status.Conditions {
		t.Status.Conditions = append(t.Status.Conditions, corev1.NodeCondition{
			Type: c.Type, Status: c.Status, Reason: c.Reason, Message: c.Message})
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if equality.Semantic.DeepEqual(s.snap.Node, t) {
		return nil
	}
	s.snap.Node = t
	return s.save()
}

// save writes the snapshot atomically: a crash leaves the old or the new
// file, never half of one.
func (s *Store) save() error {
	data, err := json.Marshal(s.snap)
	if err != nil {
		return fmt.Errorf("encoding snapshot: %w", err)
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("writing snapshot: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return fmt.Errorf("replacing snapshot: %w", err)
	}
	return nil
}

// PutOfflineReport adds a report, or replaces the one with the same ID.
func (s *Store) PutOfflineReport(r OfflineReport) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.IndexFunc(s.snap.OfflineReports, func(o OfflineReport) bool { return o.ID == r.ID }); i >= 0 {
		s.snap.OfflineReports[i] = r
	} else {
		s.snap.OfflineReports = append(s.snap.OfflineReports, r)
	}
	return s.save()
}

// DropOfflineReport removes a reported report.
func (s *Store) DropOfflineReport(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snap.OfflineReports = slices.DeleteFunc(s.snap.OfflineReports, func(o OfflineReport) bool { return o.ID == id })
	return s.save()
}
