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

// Package incidentgroup puts incidents whose faults began at about the same
// time in one group. It only decides: it reads and writes no API objects.
//
// Groups are for humans. Nothing else in Kuratio may read them to decide
// what to do, and no notice may be left out because of one: two faults at the
// same time can be unrelated.
package incidentgroup

import (
	"cmp"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	// Window is how far from the faults of a group another may begin and
	// still belong to it. Checks run up to 5 minutes apart.
	Window = 5 * time.Minute
	// MaxSpan is how long after its first fault a group takes others.
	// Without it, a busy cluster would have one group that never ends.
	MaxSpan = 30 * time.Minute
	// NewCheck is the least time that a check counts as new. An upgrade adds
	// checks before all agents that can run them are up.
	NewCheck = 10 * time.Minute
	// MaxListed is how many incidents a group lists, as in the CRD.
	MaxListed = 100
)

// IsNew reports whether a fault seen at t may be older than the check that
// found it: nobody knows when it began. Two runs of the check must have
// passed.
func IsNew(chk *kur8iov1alpha1.KuratioCheck, t time.Time) bool {
	return t.Before(chk.CreationTimestamp.Add(max(NewCheck, 2*chk.Spec.Interval.Duration)))
}

// span is when the faults of a group began.
type span struct {
	name        string
	first, last time.Time
	// closed groups take no other incident.
	closed bool
}

// Assign gives every incident whose present fault has no group yet its
// place, by the incident's name. incidents and groups are all there are;
// checks are by name, and a fault of a check that is gone counts as any
// other. A fault never changes its group, and groups are never merged.
func Assign(incidents []kur8iov1alpha1.KuratioIncident, groups []kur8iov1alpha1.KuratioIncidentGroup,
	checks map[string]*kur8iov1alpha1.KuratioCheck) map[string]kur8iov1alpha1.IncidentGroupRef {
	known := map[string]*span{}
	add := func(name string, first, last time.Time, closed bool) {
		s, ok := known[name]
		if !ok {
			known[name] = &span{name, first, last, closed}
			return
		}
		if first.Before(s.first) {
			s.first = first
		}
		if last.After(s.last) {
			s.last = last
		}
		s.closed = s.closed || closed
	}
	isNew := func(inc *kur8iov1alpha1.KuratioIncident, t time.Time) bool {
		chk := checks[inc.Spec.CheckRef]
		return chk != nil && IsNew(chk, t)
	}

	for i := range groups {
		if st := &groups[i].Status; st.StartTime != nil && st.LastStartTime != nil {
			add(groups[i].Name, st.StartTime.Time, st.LastStartTime.Time, false)
		}
	}
	var todo []*kur8iov1alpha1.KuratioIncident
	for i := range incidents {
		inc := &incidents[i]
		switch g := inc.Status.Group; {
		case needsPlace(&inc.Status):
			todo = append(todo, inc)
		case g != nil:
			add(g.Name, g.StartTime.Time, g.StartTime.Time, isNew(inc, g.StartTime.Time))
		}
	}
	slices.SortFunc(todo, func(a, b *kur8iov1alpha1.KuratioIncident) int {
		return cmp.Or(began(&a.Status).Compare(began(&b.Status).Time), cmp.Compare(a.Name, b.Name))
	})

	out := make(map[string]kur8iov1alpha1.IncidentGroupRef, len(todo))
	for _, inc := range todo {
		t := began(&inc.Status)
		alone := isNew(inc, t.Time)
		var best *span
		if !alone {
			for _, s := range known {
				if s.takes(t.Time) && (best == nil || s.nearer(best, t.Time)) {
					best = s
				}
			}
		}
		name := newName(inc, t.Time)
		if best != nil {
			name = best.name
		}
		add(name, t.Time, t.Time, alone)
		out[inc.Name] = kur8iov1alpha1.IncidentGroupRef{Name: name, FaultSince: *inc.Status.FaultSince, StartTime: t}
	}
	return out
}

// needsPlace reports whether the incident sees a fault that has no group.
func needsPlace(st *kur8iov1alpha1.IncidentStatus) bool {
	return st.FaultSince != nil && (st.Group == nil || !st.Group.FaultSince.Equal(st.FaultSince))
}

// began is when the present fault began, as far as Kuratio can tell.
func began(st *kur8iov1alpha1.IncidentStatus) metav1.Time {
	if st.FaultStartTime != nil {
		return *st.FaultStartTime
	}
	return *st.FaultSince
}

// takes reports whether a fault that began at t belongs to the group. An
// agent that could not reach the API reports faults late, so t can be before
// the group's first.
func (s *span) takes(t time.Time) bool {
	return !s.closed && !t.Before(s.first.Add(-Window)) && !t.After(s.last.Add(Window)) &&
		!t.After(s.first.Add(MaxSpan))
}

// nearer reports whether t is closer to s than to o. The names decide a
// draw, so the answer does not depend on the order.
func (s *span) nearer(o *span, t time.Time) bool {
	return cmp.Or(cmp.Compare(s.distance(t), o.distance(t)), cmp.Compare(s.name, o.name)) < 0
}

func (s *span) distance(t time.Time) time.Duration {
	return max(s.first.Sub(t), t.Sub(s.last), 0)
}

// newName names the group that starts with inc: when it began, and part of
// the fingerprint, since two groups can start in the same second.
func newName(inc *kur8iov1alpha1.KuratioIncident, t time.Time) string {
	return t.UTC().Format("20060102-150405") + "-" + inc.Spec.Fingerprint[:min(8, len(inc.Spec.Fingerprint))]
}

// Status returns what a group is now, or nil for one that needs no object: a
// single incident. prev is what its object says, nil if there is none;
// incidents are all there are. An incident that was in the group and has
// since seen another fault, or is gone, stays in it.
func Status(name string, prev *kur8iov1alpha1.IncidentGroupStatus, incidents []kur8iov1alpha1.KuratioIncident,
	now time.Time) *kur8iov1alpha1.IncidentGroupStatus {
	st := &kur8iov1alpha1.IncidentGroupStatus{}
	if prev != nil {
		st = prev.DeepCopy()
	}
	listed := make(map[string]int, len(st.Incidents))
	for i, m := range st.Incidents {
		listed[m.Name] = i
	}
	here := map[string]bool{}
	for i := range incidents {
		inc := &incidents[i]
		if g := inc.Status.Group; g == nil || g.Name != name {
			continue
		}
		here[inc.Name] = true
		start := &inc.Status.Group.StartTime
		if st.LastStartTime == nil || st.LastStartTime.Before(start) {
			st.LastStartTime = start.DeepCopy()
		}
		if at, ok := listed[inc.Name]; ok {
			update(&st.Incidents[at], inc, now)
			continue
		}
		m := kur8iov1alpha1.GroupedIncident{
			Name:      inc.Name,
			CheckRef:  inc.Spec.CheckRef,
			Domain:    inc.Spec.Domain,
			Target:    inc.Spec.Target,
			NodeName:  inc.Spec.NodeName,
			StartTime: *start,
		}
		update(&m, inc, now)
		st.Incidents = append(st.Incidents, m)
	}
	if prev == nil && len(st.Incidents) < 2 {
		return nil
	}

	// Those that left while their fault lasted: another fault followed so
	// soon that nobody saw this one end, or the incident was deleted.
	for i := range st.Incidents {
		if m := &st.Incidents[i]; m.EndTime == nil && !here[m.Name] {
			m.EndTime = &metav1.Time{Time: now}
		}
	}

	st.EndTime = nil
	open := false
	for i := range st.Incidents {
		m := &st.Incidents[i]
		if st.StartTime == nil || m.StartTime.Before(st.StartTime) {
			st.StartTime = m.StartTime.DeepCopy()
		}
		st.Severity = Worse(st.Severity, m.Severity)
		switch {
		case m.EndTime == nil:
			open = true
		case st.EndTime == nil || st.EndTime.Before(m.EndTime):
			st.EndTime = m.EndTime.DeepCopy()
		}
	}
	if open {
		st.EndTime = nil
	}

	slices.SortStableFunc(st.Incidents, func(a, b kur8iov1alpha1.GroupedIncident) int {
		return cmp.Or(a.StartTime.Compare(b.StartTime.Time), cmp.Compare(a.Name, b.Name))
	})
	// More than the list holds are counted while their incidents say so.
	st.IncidentCount = max(st.IncidentCount, int32(len(st.Incidents)))
	if len(st.Incidents) > MaxListed {
		st.Incidents = st.Incidents[:MaxListed]
	}
	return st
}

// update brings a listed incident up to date with its Incident.
func update(m *kur8iov1alpha1.GroupedIncident, inc *kur8iov1alpha1.KuratioIncident, now time.Time) {
	st := &inc.Status
	m.Severity = Worse(m.Severity, st.Severity.OrDefault())
	if st.Group.StartTime.Before(&m.StartTime) {
		m.StartTime = st.Group.StartTime
	}
	since := st.Group.FaultSince
	if st.FaultPresent && st.FaultSince != nil && st.FaultSince.Equal(&since) {
		m.EndTime = nil
		return
	}
	if m.EndTime != nil && !m.EndTime.Before(&since) {
		return
	}
	end := metav1.NewTime(now)
	if t := st.LastCheckedTime; t != nil && !t.Before(&since) {
		end = *t
	}
	m.EndTime = &end
}

var ranks = map[kur8iov1alpha1.Severity]int{
	kur8iov1alpha1.SeverityInfo:     1,
	kur8iov1alpha1.SeverityWarning:  2,
	kur8iov1alpha1.SeverityCritical: 3,
}

// Worse returns the higher of two severities.
func Worse(a, b kur8iov1alpha1.Severity) kur8iov1alpha1.Severity {
	if ranks[b] > ranks[a] {
		return b
	}
	return a
}
