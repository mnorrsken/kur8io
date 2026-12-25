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

package incident

import (
	"errors"
	"fmt"
	"maps"
	"testing"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

const (
	fKind = "kind"
	fNode = "node"
)

func TestTargets(t *testing.T) {
	whole := kur8iov1alpha1.Target{Kind: "Plugin", Name: "store"}
	base := map[string]any{"ok": true, "error": "", "latencyMs": int64(3)}
	with := func(targets any) map[string]any {
		m := map[string]any{"targets": targets}
		maps.Copy(m, base)
		return m
	}
	item := func(kind, name string) map[string]any { return map[string]any{fKind: kind, "name": name} }

	got, complete, err := Targets(base, whole, "plugin store")
	if err != nil || !complete || len(got) != 1 || got[0].Target != whole {
		t.Fatalf("no targets: %+v %v %v", got, complete, err)
	}
	got, _, err = Targets(with([]any{map[string]any{fKind: "Deployment", "namespace": "ns", "name": "a",
		fNode: "w1", "ok": false}}), whole, "plugin store")
	if err != nil || len(got) != 1 || got[0].Node != "w1" || got[0].Result["ok"] != false ||
		got[0].Result["latencyMs"] != int64(3) {
		t.Fatalf("one target: %+v %v", got, err)
	}
	many := make([]any, MaxTargets+1)
	for i := range many {
		many[i] = item("Deployment", fmt.Sprintf("d-%d", i))
	}
	if got, complete, err = Targets(with(many), whole, "plugin store"); err != nil || complete || len(got) != MaxTargets {
		t.Fatalf("cut: %d %v %v", len(got), complete, err)
	}
	for name, bad := range map[string]any{
		"not a list":    "x",
		"not a map":     []any{"x"},
		"no name":       []any{map[string]any{fKind: "Deployment"}},
		"twice":         []any{item("Deployment", "a"), item("Deployment", "a")},
		"kind too long": []any{item(string(make([]byte, 64)), "a")},
	} {
		if _, _, err := Targets(with(bad), whole, "plugin store"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestUnjudged(t *testing.T) {
	for _, c := range []struct {
		name   string
		result map[string]any
		want   string
		later  bool
	}{
		{name: "judged", result: map[string]any{"up": true}},
		{name: "empty", result: map[string]any{sdk.Unknown: "", sdk.Later: ""}},
		{name: "a field of another kind", result: map[string]any{sdk.Unknown: true, sdk.Later: 3.0}},
		{name: "unknown", result: map[string]any{sdk.Unknown: "no answer"}, want: "no answer"},
		{name: "later", result: map[string]any{sdk.Later: "a copy runs"}, want: "not judged now: a copy runs", later: true},
		{name: "a password", result: map[string]any{sdk.Unknown: "password=hunter2 refused"}, want: "password=[REDACTED] refused"},
	} {
		err := Unjudged(c.result)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != c.want || errors.Is(err, ErrLater) != c.later {
			t.Errorf("%s: got %q, later %v", c.name, got, errors.Is(err, ErrLater))
		}
	}
}
