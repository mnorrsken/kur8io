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

package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent/store"
)

// reported is what a report says, one check per line: name, result, seconds
// since t0, message.
func reported(t *testing.T, c client.Client) string {
	t.Helper()
	var rep kur8iov1alpha1.KuratioNodeCheckReport
	if err := c.Get(context.Background(), client.ObjectKey{Name: nodeName}, &rep); err != nil {
		t.Fatal(err)
	}
	st := rep.Status
	out := make([]string, 0, 1+len(st.Checks))
	out = append(out, fmt.Sprintf("%d/%d/%d at %d", st.CheckCount, st.FaultCount, st.ErrorCount, int(st.ReportTime.Sub(t0).Seconds())))
	for _, x := range st.Checks {
		out = append(out, strings.TrimSpace(fmt.Sprintf("%s %s %d %s", x.Name, x.Result, int(x.LastTransitionTime.Sub(t0).Seconds()), x.Message)))
	}
	return strings.Join(out, "; ")
}

func TestReport(t *testing.T) {
	const pass, fault, noAnswer = kur8iov1alpha1.CheckPass, kur8iov1alpha1.CheckFault, kur8iov1alpha1.CheckError
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clk := clocktesting.NewFakePassiveClock(t0)
	writes, down := 0, error(nil)
	c := interceptor.NewClient(newClient(t).(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if down != nil {
				return down
			}
			return cl.Get(ctx, key, obj, opts...)
		},
		SubResourceUpdate: func(ctx context.Context, cl client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			writes++
			return cl.SubResource(sub).Update(ctx, obj, opts...)
		},
	})
	run := &Runner{NodeName: nodeName, Store: st, Clock: clk}
	rep := &reporter{node: nodeName, runner: run, client: c, reader: c}
	at := func(after time.Duration) { clk.SetTime(t0.Add(after)) }
	expect := func(step string, wantWrites int, want string) {
		t.Helper()
		rep.pass(ctx)
		if writes != wantWrites {
			t.Fatalf("%s: %d writes, want %d", step, writes, wantWrites)
		}
		if want != "" {
			if got := reported(t, c); got != want {
				t.Fatalf("%s:\n got %s\nwant %s", step, got, want)
			}
		}
	}

	run.setResult("b", pass, nil)
	run.setResult("a", pass, nil)
	expect("the node is not known yet", 0, "")
	if err := st.SetNode(&corev1.Node{Name: nodeName, UID: "node-uid"}); err != nil {
		t.Fatal(err)
	}
	at(10 * time.Second)
	expect("first report", 1, "2/0/0 at 10; a Pass 0; b Pass 0")
	var obj kur8iov1alpha1.KuratioNodeCheckReport
	if err := c.Get(ctx, client.ObjectKey{Name: nodeName}, &obj); err != nil {
		t.Fatal(err)
	}
	if o := obj.OwnerReferences; len(o) != 1 || o[0].Kind != kindNode || o[0].Name != nodeName || o[0].UID != "node-uid" {
		t.Errorf("owner references %+v: Kubernetes would not delete the report with its node", o)
	}

	// Runs without a change write nothing for 5 minutes.
	for s := 20; s < 310; s += 10 {
		at(time.Duration(s) * time.Second)
		run.setResult("a", pass, nil)
		expect("no change", 1, "")
	}
	at(310 * time.Second)
	expect("sign of life", 2, "2/0/0 at 310; a Pass 0; b Pass 0")

	at(315 * time.Second)
	run.setResult("a", fault, nil)
	run.setResult("b", noAnswer, errors.New("password=hunter2 "+strings.Repeat("ö", 300)))
	at(320 * time.Second)
	rep.pass(ctx)
	if err := c.Get(ctx, client.ObjectKey{Name: nodeName}, &obj); err != nil {
		t.Fatal(err)
	}
	if m := obj.Status.Checks[1].Message; len(m) > 256 || !strings.HasSuffix(m, "…") || strings.Contains(m, "hunter2") {
		t.Errorf("message %q", m)
	}
	// Another reason for the same result is not worth a write of its own.
	run.setResult("b", noAnswer, errors.New("no socket"))
	expect("another reason", 3, "")

	// A restart: results that are the same keep their time, and one that
	// changed after it does not get an old one back.
	at(400 * time.Second)
	run = &Runner{NodeName: nodeName, Store: st, Clock: clk}
	rep = &reporter{node: nodeName, runner: run, client: c, reader: c}
	run.setResult("a", fault, nil)
	run.setResult("b", pass, nil)
	at(405 * time.Second)
	run.setResult("b", noAnswer, errors.New("no socket"))
	at(410 * time.Second)
	expect("restart", 4, "2/1/1 at 410; a Fault 315; b Error 405 no socket")

	// The CRD is missing, or the API is down: try again after a minute.
	down = &meta.NoKindMatchError{GroupKind: schema.GroupKind{Kind: "NodeCheckReport"}}
	at(420 * time.Second)
	run.setResult("a", pass, nil)
	expect("no CRD", 4, "")
	down = nil
	at(470 * time.Second)
	expect("too early", 4, "")
	at(480 * time.Second)
	expect("the CRD is there", 5, "2/0/1 at 480; a Pass 420; b Error 405 no socket")

	// Somebody deleted the report.
	if err := c.Delete(ctx, &kur8iov1alpha1.KuratioNodeCheckReport{Name: nodeName}); err != nil {
		t.Fatal(err)
	}
	at(500 * time.Second)
	run.setResult("b", pass, nil)
	expect("deleted", 6, "2/0/0 at 500; a Pass 420; b Pass 500")

	// Checks that do not run here any more: the store has none.
	run.tick(ctx)
	at(510 * time.Second)
	expect("no checks", 7, "0/0/0 at 510")
}

// TestSetWaiting: a plugin that puts off a target does not hide a fault that
// may still be there.
func TestSetWaiting(t *testing.T) {
	r := &Runner{Clock: clocktesting.NewFakePassiveClock(t0)}
	for _, tt := range []struct{ was, want kur8iov1alpha1.CheckResult }{
		{"", kur8iov1alpha1.CheckPass},
		{kur8iov1alpha1.CheckPass, kur8iov1alpha1.CheckPass},
		{kur8iov1alpha1.CheckFault, kur8iov1alpha1.CheckFault},
		{kur8iov1alpha1.CheckError, kur8iov1alpha1.CheckPass},
	} {
		r.results = nil
		if tt.was != "" {
			r.setResult("c", tt.was, nil)
		}
		r.setWaiting("c")
		if got := r.results["c"].result; got != tt.want {
			t.Errorf("after %q: %s, want %s", tt.was, got, tt.want)
		}
	}
}
