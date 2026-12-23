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

package ovn

import (
	"context"
	"errors"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

// What can be wrong with a pod's port.
const (
	portMissing = "missing"
	portStale   = "stale"
)

// ports compares the pods on this node with the ports OVN has for them.
func (p *Plugin) ports(ctx context.Context, _ sdk.ProbeRequest) (sdk.Result, error) {
	wrong, checked, err := p.lookTwice(ctx, p.wrongPorts)
	if err != nil {
		return sdk.Result{}, err
	}
	pods := map[string]map[string]bool{portMissing: {}, portStale: {}}
	for _, w := range wrong {
		pods[w.part][w.pod] = true
	}
	missing, stale := sorted(pods[portMissing]), sorted(pods[portStale])
	v := map[string]any{"checked": checked, "missingCount": len(missing), "missing": first(missing),
		"staleCount": len(stale), "stale": first(stale)}
	if len(wrong) == 0 {
		return sdk.Result{OK: true, Values: v}, nil
	}
	return sdk.Result{Error: fmt.Sprintf("OVN on this node has no port for %d running pods, and ports for %d pods that are gone",
		len(missing), len(stale)), Values: v}, nil
}

func (p *Plugin) wrongPorts(ctx context.Context) ([]finding, int, error) {
	if p.Kube == nil {
		return nil, 0, errors.New("no access to the API")
	}
	pods, err := p.pods(ctx, metav1.NamespaceAll, p.Node)
	if err != nil {
		return nil, 0, err
	}
	rows, err := readRows(ctx, p.Northbound, table{name: "Logical_Switch_Port",
		where:   []any{[]any{columnIDs, "includes", []any{"map", []any{[]any{"pod", "true"}}}}},
		columns: []string{"name", columnIDs}})
	if err != nil {
		return nil, 0, err
	}
	// A pod's port on the default network is called namespace_name. Neither
	// part can have a "_". Ports on other networks have a prefix.
	ports := map[string]string{}
	for _, r := range rows[0] {
		name, ns := r.text("name"), r.pairs(columnIDs)["namespace"]
		if len(name) > len(ns)+1 && ns != "" && name[:len(ns)+1] == ns+"_" {
			ports[name] = ns + "/" + name[len(ns)+1:]
		}
	}
	if len(ports) == 0 && slices.ContainsFunc(pods, func(pod corev1.Pod) bool { return p.onNetwork(&pod) }) {
		// Every node has some. A database without any is not this node's, or
		// has another layout; it says nothing about single pods.
		return nil, 0, errors.New("the northbound database has no port of any pod")
	}
	var out []finding
	known, checked := map[string]bool{}, 0
	for i := range pods {
		pod := &pods[i]
		name := pod.Namespace + "_" + pod.Name
		known[name] = true
		if !p.onNetwork(pod) {
			continue
		}
		checked++
		if _, ok := ports[name]; !ok {
			out = append(out, finding{pod: pod.Namespace + "/" + pod.Name, part: portMissing})
		}
	}
	for name, pod := range ports {
		if !known[name] {
			out = append(out, finding{pod: pod, part: portStale})
		}
	}
	return out, checked, nil
}
