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

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

// MaxTargets caps how many targets one probe run may name.
const MaxTargets = 256

// Item is one target of a probe that names its targets.
type Item struct {
	Target kur8iov1alpha1.Target
	// Node is the node the item names, if any.
	Node string
	// Result is what CEL sees as result: the item's fields, plus ok, error
	// and latencyMs of the call where the item has none.
	Result map[string]any
}

// ErrLater marks a target that a plugin does not judge now, on purpose. It is
// no fault of Kuratio's, so nobody needs to hear of it.
var ErrLater = errors.New("not judged now")

// Unjudged returns why a plugin did not judge a target, or nil if it did. The
// incident of such a target stays as it is, whatever the check's faultWhen
// makes of the fields.
func Unjudged(result map[string]any) error {
	if why, _ := result[sdk.Later].(string); why != "" {
		return fmt.Errorf("%w: %s", ErrLater, engine.Redact(why))
	}
	if why, _ := result[sdk.Unknown].(string); why != "" {
		return errors.New(engine.Redact(why))
	}
	return nil
}

// Targets splits a probe's result into its targets. Each item of the
// result's `targets` (kind, namespace, name, node) is a target of its own.
// Without `targets` the whole result is one target, whole. complete is
// false when the list was cut at MaxTargets. source names the probe in
// errors, such as "plugin ceph".
func Targets(res map[string]any, whole kur8iov1alpha1.Target, source string) ([]Item, bool, error) {
	raw, ok := res["targets"]
	if !ok {
		return []Item{{Target: whole, Result: res}}, true, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, false, fmt.Errorf("%s: targets is a %T, not a list", source, raw)
	}
	complete := len(list) <= MaxTargets
	if !complete {
		list = list[:MaxTargets]
	}
	out := make([]Item, 0, len(list))
	seen := map[kur8iov1alpha1.Target]bool{}
	for i, x := range list {
		m, ok := x.(map[string]any)
		if !ok {
			return nil, false, fmt.Errorf("%s: targets[%d] is a %T, not a map", source, i, x)
		}
		kind, _ := m["kind"].(string)
		ns, _ := m["namespace"].(string)
		name, _ := m["name"].(string)
		node, _ := m["node"].(string)
		t := kur8iov1alpha1.Target{Kind: kind, Namespace: ns, Name: name}
		switch {
		case kind == "" || name == "":
			return nil, false, fmt.Errorf("%s: targets[%d] needs a kind and a name", source, i)
		case len(kind) > 63 || len(ns) > 63 || len(name) > 253 || len(node) > 253:
			return nil, false, fmt.Errorf("%s: targets[%d] has a kind, namespace, name or node too long", source, i)
		case seen[t]:
			return nil, false, fmt.Errorf("%s: targets[%d] names %s %s/%s twice", source, i, kind, ns, name)
		}
		seen[t] = true
		result := maps.Clone(m)
		for _, k := range []string{"ok", "error", "latencyMs"} {
			if _, has := result[k]; !has {
				result[k] = res[k]
			}
		}
		out = append(out, Item{Target: t, Node: node, Result: result})
	}
	return out, complete, nil
}
