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

package incidentgroup

import (
	"bufio"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	checkName = "kubelet-healthz"
	newCheck  = "new-check"
)

var t0 = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func at(d time.Duration) *metav1.Time { return &metav1.Time{Time: t0.Add(d)} }

// fault is an incident whose fault has been there since d.
func fault(name string, d time.Duration) kur8iov1alpha1.KuratioIncident {
	inc := kur8iov1alpha1.KuratioIncident{Name: name}
	inc.Spec = kur8iov1alpha1.IncidentSpec{CheckRef: checkName, Domain: "node", Fingerprint: fmt.Sprintf("%x0123456789abcdef", name)[:16],
		Target: kur8iov1alpha1.Target{Kind: "Node", Name: name}, NodeName: name}
	inc.Status = kur8iov1alpha1.IncidentStatus{FaultPresent: true, FaultSince: at(d), LastCheckedTime: at(d),
		Severity: kur8iov1alpha1.SeverityWarning}
	return inc
}

func checks() map[string]*kur8iov1alpha1.KuratioCheck {
	old, added := &kur8iov1alpha1.KuratioCheck{}, &kur8iov1alpha1.KuratioCheck{}
	old.CreationTimestamp, added.CreationTimestamp = *at(-24 * time.Hour), *at(0)
	added.Spec.Interval.Duration = time.Minute
	return map[string]*kur8iov1alpha1.KuratioCheck{checkName: old, newCheck: added}
}

// assign runs Assign and writes the result to the incidents, as the
// controller does.
func assign(incs []kur8iov1alpha1.KuratioIncident, groups []kur8iov1alpha1.KuratioIncidentGroup,
	chks map[string]*kur8iov1alpha1.KuratioCheck) {
	places := Assign(incs, groups, chks)
	for i := range incs {
		if ref, ok := places[incs[i].Name]; ok {
			incs[i].Status.Group = &ref
		}
	}
}

func clear(inc *kur8iov1alpha1.KuratioIncident, d time.Duration) {
	inc.Status.FaultPresent, inc.Status.FaultSince, inc.Status.FaultStartTime = false, nil, nil
	inc.Status.LastCheckedTime = at(d)
}

func TestAssign(t *testing.T) {
	late := func(inc kur8iov1alpha1.KuratioIncident, began time.Duration) kur8iov1alpha1.KuratioIncident {
		inc.Status.FaultStartTime = at(began)
		return inc
	}
	ofNewCheck := func(inc kur8iov1alpha1.KuratioIncident) kur8iov1alpha1.KuratioIncident {
		inc.Spec.CheckRef = newCheck
		return inc
	}
	ofGoneCheck := func(inc kur8iov1alpha1.KuratioIncident) kur8iov1alpha1.KuratioIncident {
		inc.Spec.CheckRef = "gone"
		return inc
	}
	chain := make([]kur8iov1alpha1.KuratioIncident, 0, 9)
	for i := range cap(chain) {
		chain = append(chain, fault(string(rune('a'+i)), time.Duration(i)*4*time.Minute))
	}
	for _, tt := range []struct {
		name string
		incs []kur8iov1alpha1.KuratioIncident
		// want is the incidents of each group, by the first letters of
		// their names.
		want string
	}{
		{"same second", []kur8iov1alpha1.KuratioIncident{fault("a", 0), fault("b", 0)}, "ab"},
		{"at the edge of the window", []kur8iov1alpha1.KuratioIncident{fault("a", 0), fault("b", Window)}, "ab"},
		{"past the window", []kur8iov1alpha1.KuratioIncident{fault("a", 0), fault("b", Window+time.Second)}, "a b"},
		{"through one in between, in any order",
			[]kur8iov1alpha1.KuratioIncident{fault("a", 0), fault("b", 8*time.Minute), fault("c", 4*time.Minute)}, "abc"},
		{"no longer than the span", chain, "abcdefgh i"},
		{"a new check's fault stays alone",
			[]kur8iov1alpha1.KuratioIncident{fault("a", time.Minute), ofNewCheck(fault("b", time.Minute)), fault("c", 2*time.Minute)}, "ac b"},
		{"nothing joins a new check's fault",
			[]kur8iov1alpha1.KuratioIncident{ofNewCheck(fault("a", time.Minute)), ofNewCheck(fault("b", 2*time.Minute)), fault("c", 3*time.Minute)}, "a b c"},
		{"a check is not new for long", []kur8iov1alpha1.KuratioIncident{ofNewCheck(fault("a", NewCheck)), fault("b", NewCheck)}, "ab"},
		{"a check that is gone", []kur8iov1alpha1.KuratioIncident{ofGoneCheck(fault("a", 0)), fault("b", 0)}, "ab"},
		{"by when the agent saw it, not when the API took it",
			[]kur8iov1alpha1.KuratioIncident{fault("a", 0), late(fault("b", time.Hour), time.Minute), fault("c", time.Hour)}, "ab c"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assign(tt.incs, nil, checks())
			by, order := map[string]string{}, []string{}
			for _, inc := range tt.incs {
				g := inc.Status.Group.Name
				if by[g] == "" {
					order = append(order, g)
				}
				by[g] += inc.Name
			}
			got := make([]string, len(order))
			for i, g := range order {
				got[i] = by[g]
			}
			if strings.Join(got, " ") != tt.want {
				t.Errorf("groups %q, want %q", got, tt.want)
			}
			if again := Assign(tt.incs, nil, checks()); len(again) != 0 {
				t.Errorf("a second pass moved %v", again)
			}
		})
	}
}

// TestAssignLater: what came before is known only from the incidents and the
// objects, as after a restart.
func TestAssignLater(t *testing.T) {
	incs := make([]kur8iov1alpha1.KuratioIncident, 0, 3)
	incs = append(incs, fault("a", 0), fault("b", time.Minute))
	assign(incs, nil, checks())
	name := incs[0].Status.Group.Name
	if name != "20261214-120000-61012345" {
		t.Fatalf("name = %q", name)
	}

	// Late news of a fault from before the first one: it joins, and nobody
	// else moves.
	early := fault("early", 2*time.Hour)
	early.Status.FaultStartTime = at(-2 * time.Minute)
	incs = append(incs, early)
	assign(incs, nil, checks())
	if g := incs[2].Status.Group; g.Name != name || !g.StartTime.Equal(at(-2*time.Minute)) {
		t.Fatalf("early is in %+v, want %s", g, name)
	}

	// a's fault comes back. Within the window it is the same group, known
	// from b; later it is another one.
	clear(&incs[0], 2*time.Minute)
	incs[0].Status.FaultSince, incs[0].Status.FaultPresent = at(4*time.Minute), true
	assign(incs, nil, checks())
	if g := incs[0].Status.Group; g.Name != name || !g.FaultSince.Equal(at(4*time.Minute)) {
		t.Fatalf("a came back in %+v, want %s", g, name)
	}
	incs[0].Status.FaultSince = at(3 * time.Hour)
	assign(incs, nil, checks())
	if g := incs[0].Status.Group; g.Name == name {
		t.Fatal("a is in the old group three hours later")
	}

	// The incidents have moved on, but the object still knows the group.
	group := kur8iov1alpha1.KuratioIncidentGroup{Name: name,
		Status: kur8iov1alpha1.IncidentGroupStatus{StartTime: at(0), LastStartTime: at(time.Minute)}}
	c := []kur8iov1alpha1.KuratioIncident{fault("c", 5*time.Minute)}
	assign(c, []kur8iov1alpha1.KuratioIncidentGroup{group}, checks())
	if g := c[0].Status.Group; g.Name != name {
		t.Fatalf("c is in %s, want %s", g.Name, name)
	}
}

func TestStatus(t *testing.T) {
	const minute = time.Minute
	incs := []kur8iov1alpha1.KuratioIncident{fault("b", minute), fault("a", 0), fault("other", time.Hour)}
	incs[0].Status.Severity = kur8iov1alpha1.SeverityCritical
	assign(incs[1:2], nil, checks())
	name := incs[1].Status.Group.Name
	if Status(name, nil, incs, t0) != nil {
		t.Fatal("one incident needs no object")
	}
	assign(incs, nil, checks())
	st := Status(name, nil, incs, t0.Add(minute))
	if st == nil || st.IncidentCount != 2 || st.Incidents[0].Name != "a" || st.Incidents[1].Name != "b" ||
		st.Severity != kur8iov1alpha1.SeverityCritical || st.EndTime != nil ||
		!st.StartTime.Equal(at(0)) || !st.LastStartTime.Equal(at(minute)) {
		t.Fatalf("status = %+v", st)
	}

	// One ends, then the other. A verifying incident is checked again and
	// again; the end stays.
	clear(&incs[1], 2*minute)
	st = Status(name, st, incs, t0.Add(3*minute))
	if st.EndTime != nil || !st.Incidents[0].EndTime.Equal(at(2*minute)) {
		t.Fatalf("after a ended: %+v", st)
	}
	clear(&incs[1], 9*minute)
	clear(&incs[0], 4*minute)
	st = Status(name, st, incs, t0.Add(9*minute))
	if !st.EndTime.Equal(at(4*minute)) || !st.Incidents[0].EndTime.Equal(at(2*minute)) {
		t.Fatalf("after both ended: %+v", st)
	}

	// a comes back in the group: it is open again.
	incs[1].Status.FaultPresent, incs[1].Status.FaultSince = true, at(5*minute)
	assign(incs, []kur8iov1alpha1.KuratioIncidentGroup{{Name: name, Status: *st}}, checks())
	back := Status(name, st, incs, t0.Add(5*minute))
	if back.EndTime != nil || back.Incidents[0].EndTime != nil || !back.Incidents[0].StartTime.Equal(at(0)) ||
		!back.LastStartTime.Equal(at(5*minute)) || back.IncidentCount != 2 {
		t.Fatalf("after a came back: %+v", back)
	}

	// a sees another fault much later, and b is deleted: both stay listed,
	// and the group has ended.
	incs[1].Status.FaultSince = at(3 * time.Hour)
	assign(incs, nil, checks())
	gone := Status(name, back, incs[1:], t0.Add(3*time.Hour))
	if gone.IncidentCount != 2 || len(gone.Incidents) != 2 || !gone.EndTime.Equal(at(3*time.Hour)) {
		t.Fatalf("after both left: %+v", gone)
	}
}

func TestStatusManyIncidents(t *testing.T) {
	incs := make([]kur8iov1alpha1.KuratioIncident, 0, MaxListed+20)
	for i := range cap(incs) {
		incs = append(incs, fault(fmt.Sprintf("inc-%03d", i), time.Duration(i)*time.Second))
	}
	assign(incs, nil, checks())
	name := incs[0].Status.Group.Name
	st := Status(name, nil, incs, t0.Add(time.Hour))
	if len(st.Incidents) != MaxListed || st.IncidentCount != MaxListed+20 || st.Incidents[0].Name != "inc-000" {
		t.Fatalf("%d listed of %d, first %s", len(st.Incidents), st.IncidentCount, st.Incidents[0].Name)
	}
	for i := range MaxListed {
		clear(&incs[i], 10*time.Minute)
	}
	if st = Status(name, st, incs, t0.Add(time.Hour)); st.EndTime != nil {
		t.Fatal("ended while incidents beyond the list see their fault")
	}
	for i := range incs {
		clear(&incs[i], 20*time.Minute)
	}
	st = Status(name, st, incs, t0.Add(time.Hour))
	if !st.EndTime.Equal(at(20*time.Minute)) || st.IncidentCount != MaxListed+20 {
		t.Fatalf("end %v, %d incidents", st.EndTime, st.IncidentCount)
	}
}

// TestRealFaults replays the faults of a real cluster, one by one as the
// controller sees them. The groups are the ones the rules were chosen for.
func TestRealFaults(t *testing.T) {
	f, err := os.Open("testdata/episodes.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	var incs []kur8iov1alpha1.KuratioIncident
	groups := map[string]*kur8iov1alpha1.IncidentGroupStatus{}
	single := map[string]bool{}
	chks := map[string]*kur8iov1alpha1.KuratioCheck{}
	for sc := bufio.NewScanner(f); sc.Scan(); {
		if strings.HasPrefix(sc.Text(), "#") {
			continue
		}
		var secs, age int
		var chk, name, node string
		if _, err := fmt.Sscan(sc.Text(), &secs, &age, &chk, &name, &node); err != nil {
			t.Fatalf("%q: %v", sc.Text(), err)
		}
		d := time.Duration(secs) * time.Second
		if chks[chk] == nil {
			chks[chk] = &kur8iov1alpha1.KuratioCheck{}
			chks[chk].CreationTimestamp = *at(d - time.Duration(age)*time.Second)
		}
		// The fault of the last one is over, or this is a new incident.
		i := 0
		for i < len(incs) && incs[i].Name != name {
			i++
		}
		inc := fault(name, d)
		inc.Spec.CheckRef = chk
		inc.Spec.Fingerprint = fmt.Sprintf("%016x", i)
		if i < len(incs) {
			inc.Status.Group = incs[i].Status.Group
			incs[i] = inc
		} else {
			incs = append(incs, inc)
		}
		objs := make([]kur8iov1alpha1.KuratioIncidentGroup, 0, len(groups))
		for n, st := range groups {
			objs = append(objs, kur8iov1alpha1.KuratioIncidentGroup{Name: n, Status: *st})
		}
		assign(incs, objs, chks)
		g := incs[i].Status.Group.Name
		if st := Status(g, groups[g], incs, t0.Add(d)); st != nil {
			groups[g] = st
			delete(single, g)
		} else {
			single[g] = true
		}
	}

	sizes := make([]int32, 0, len(groups))
	names := make([]string, 0, len(groups))
	for n := range groups {
		names = append(names, n)
	}
	// The names begin with the time.
	for _, n := range slices.Sorted(slices.Values(names)) {
		sizes = append(sizes, groups[n].IncidentCount)
	}
	if got := fmt.Sprint(sizes); got != "[3 14 2 24 5]" || len(single) != 10 {
		t.Errorf("groups of %s and %d single faults, want [3 14 2 24 5] and 10", got, len(single))
	}
}
