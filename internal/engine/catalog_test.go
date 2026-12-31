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

package engine

import (
	"slices"
	"testing"

	"github.com/google/cel-go/common/decls"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/pkg/catalog"
)

// The catalog tells rule authors which variables an expression sees.
func TestCatalogHasTheVariables(t *testing.T) {
	e, err := New()
	if err != nil {
		t.Fatal(err)
	}
	// What two kinds without a variable in common share comes from the
	// Kubernetes library.
	var library []string
	for _, v := range e.envs[KindCheckEndpoints].Variables() {
		if v.Name() != "result" {
			library = append(library, v.Name())
		}
	}
	kinds := map[string][]Kind{
		"Check faultWhen and evidence, with aggregate": {KindCheckAggregate},
		"Runbook diagnosis.when":                       {KindDiagnosis},
		"Runbook step preconditions":                   {KindPrecondition},
	}
	bySource := map[kur8iov1alpha1.SourceType]Kind{
		kur8iov1alpha1.SourceKubernetes: KindCheckKubernetes, kur8iov1alpha1.SourceNode: KindCheckNode,
		kur8iov1alpha1.SourcePlugin: KindCheckNode, kur8iov1alpha1.SourceEndpoints: KindCheckEndpoints,
		kur8iov1alpha1.SourceAdmission: KindCheckAdmission, kur8iov1alpha1.SourceNetworkPolicy: KindCheckNetworkPolicy,
		kur8iov1alpha1.SourceWebhooks: KindCheckWebhooks,
	}
	seen := map[Kind]bool{}
	for _, x := range catalog.All().Expressions {
		of, ok := kinds[x.Where]
		if !ok {
			for _, s := range x.Sources {
				of = append(of, bySource[s])
			}
		}
		if len(of) == 0 {
			t.Errorf("%s: this test does not know it", x.Where)
		}
		var got []string
		own := false
		for _, v := range x.Variables {
			if v.Name == "variables" {
				own = true // of the check, not of its kind
				continue
			}
			got = append(got, v.Name)
		}
		if own != (len(x.Sources) > 0) {
			t.Errorf("%s: a Check has variables of its own, a Runbook has none", x.Where)
		}
		slices.Sort(got)
		for _, k := range of {
			seen[k] = true
			var want []string
			for _, v := range e.envs[k].Variables() {
				if !slices.Contains(library, v.Name()) {
					want = append(want, v.Name())
				}
			}
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%s, %s: the catalog has %v, the engine %v", x.Where, k, got, want)
			}
		}
	}
	// The catalog is for rules of the cluster. A check of workloads sees
	// nothing that those do not see too, in the same meaning.
	for _, v := range e.envs[KindCheckWorkload].Variables() {
		if !slices.ContainsFunc(e.envs[KindCheckKubernetes].Variables(), func(o *decls.VariableDecl) bool { return o.Name() == v.Name() }) {
			t.Errorf("a check of workloads sees %s, which the catalog does not know", v.Name())
		}
	}
	for k := range kindVariables {
		if !seen[k] && k != KindCheckWorkload {
			t.Errorf("the catalog has no expression of kind %s", k)
		}
	}
}
