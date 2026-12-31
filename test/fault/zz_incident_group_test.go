//go:build fault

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

package fault

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/incidentgroup"
)

// TestIncidentGroup: two workers lose the API servers, and their kubelets
// stop. Both agents can only report it once the API is back. The two
// incidents must be in one group that says when the faults really began, and
// the group must end when both are over.
//
// The file name makes it run last: it leaves both workers with a repair of
// their kubelet, which the kubelet tests would take for theirs.
func TestIncidentGroup(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	workers := []string{env.Cluster + "-worker", env.Cluster + "-worker2"}
	defer dump(t)

	// The faults of a check that was just installed are not grouped.
	eventually(t, "the check is not new", incidentgroup.NewCheck+time.Minute, func() (bool, string) {
		var chk kur8iov1alpha1.KuratioCheck
		if err := env.Client.Get(ctx, client.ObjectKey{Name: kubeletCheck}, &chk); err != nil {
			return false, err.Error()
		}
		return !incidentgroup.IsNew(&chk, time.Now()), "created " + chk.CreationTimestamp.String()
	})

	unblock := func() {
		for _, w := range workers {
			_, _ = onNode(w, "sh", "-c", strings.ReplaceAll(blockAPI, "%s", "-D"))
		}
	}
	startKubelets := func() {
		for _, w := range workers {
			_, _ = onNode(w, "systemctl", "start", "kubelet")
		}
	}
	t.Cleanup(func() {
		unblock()
		startKubelets()
		eventually(t, "workers ready again", 3*time.Minute, func() (bool, string) {
			ok := nodeReady(ctx, workers[0]) && nodeReady(ctx, workers[1])
			return ok, readyWord(ok)
		})
	})
	stopped := time.Now().Truncate(time.Second)
	for _, w := range workers {
		nodeExec(t, w, "sh", "-c", strings.ReplaceAll(blockAPI, "%s", "-I"))
		nodeExec(t, w, "systemctl", "stop", "kubelet")
	}
	// Less than the time after which an agent repairs its node alone.
	time.Sleep(90 * time.Second)
	unblock()
	back := time.Now()

	var name string
	eventually(t, "both incidents in one group", 2*time.Minute, func() (bool, string) {
		var names []string
		for _, w := range workers {
			inc := incidentFor(ctx, kubeletCheck, w)
			if inc == nil || inc.Status.Group == nil || inc.Status.Group.StartTime.Time.Before(stopped) {
				return false, "no group for the fault on " + w
			}
			if began := inc.Status.Group.StartTime.Time; !began.Before(back.Add(-time.Minute)) {
				t.Fatalf("the fault on %s began at %s, when the API was back (%s)", w, began, back)
			}
			names = append(names, inc.Status.Group.Name)
		}
		name = names[0]
		return names[0] == names[1], strings.Join(names, ", ")
	})

	// Kuratio may do it first; the cooldown of an earlier repair may hold it.
	startKubelets()
	get := func() (*kur8iov1alpha1.KuratioIncidentGroup, error) {
		var g kur8iov1alpha1.KuratioIncidentGroup
		return &g, env.Client.Get(ctx, client.ObjectKey{Name: name}, &g)
	}
	eventually(t, "group ended", 8*time.Minute, func() (bool, string) {
		g, err := get()
		if err != nil {
			return false, err.Error()
		}
		var in []string
		for _, i := range g.Status.Incidents {
			in = append(in, fmt.Sprintf("%s %s %s to %v", i.CheckRef, i.NodeName, i.StartTime.UTC().Format(time.TimeOnly), i.EndTime))
		}
		return g.Status.EndTime != nil && g.Status.IncidentCount >= 2, strings.Join(in, "; ")
	})
}
