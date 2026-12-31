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

package catalog

import (
	"slices"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// Workloads returns the catalog of Kuratio Workloads, whose Checks and Runbooks
// can do less: they read objects of the namespace, and restart the pod that the
// incident is about. The caller owns the result.
func Workloads() Catalog {
	return Catalog{
		Sources: []Source{{
			Type: kur8iov1alpha1.SourceKubernetes, RunsIn: []Runner{Controller}, Field: "kubernetes",
			Description: "Reads API objects of one kind, Events too, in every namespace that has a Policy. Each namespace is " +
				"looked at on its own.",
			Target: "The object. With involvedObject the one the Event is about.",
			Params: []Param{
				{Name: "apiVersion", Type: tString, Required: true, Description: "of the objects, such as v1 or apps/v1"},
				{Name: "kind", Type: tString, Required: true, Description: "of the objects; a kind that lives in namespaces"},
				{Name: "labelSelector", Type: tSelector, Description: "only objects with these labels"},
				{Name: "fieldSelector", Type: tString, Description: "only objects with these fields, such as " +
					"status.phase=Pending; only fields that the API server supports for the kind"},
				{Name: "optional", Type: tBool, Description: "not every cluster has the kind, such as OpenShift's Route: " +
					"without it the check passes instead of being invalid"},
				{Name: "related", Type: tList, Description: "up to 4 other kinds of the same namespace to compare with, each " +
					"with name, apiVersion, kind, and as you need labelSelector; expressions see them as related.<name>"},
				{Name: "involvedObject", Type: tBool, Description: "for kind Event: the incident is about the object " +
					"that the Event is about"},
				{Name: "getInvolvedObject", Type: tBool, Description: "with involvedObject: also read that object, as " +
					"involved; at most 100 of them for each namespace and run"},
			},
			Example: `source:
  type: Kubernetes
  kubernetes:
    apiVersion: apps/v1
    kind: StatefulSet
faultWhen: >-
  has(object.status.readyReplicas) && object.status.readyReplicas < object.spec.replicas
`,
		}},
		Actions: []Action{action(kur8iov1alpha1.ActionRestartPod, Controller, low, "", Action{
			Description: "Deletes the pod, so that its controller makes a new one.",
			Target:      "The incident's target, a Pod.",
			Limits: []string{
				"Refuses a pod without a controller, since nothing would start it again.",
				"Only in a namespace where a RoleBinding gives Kuratio the right to repair.",
			},
		})},
		Expressions: workloadsExpressions(),
	}
}

// workloadsExpressions are the expressions without what is about nodes, the
// infrastructure, volume claims and aggregate.
func workloadsExpressions() []Expression {
	names := map[string][]string{
		"Check faultWhen and evidence": {"object", "now", "related", "involved", "variables"},
		"Runbook diagnosis.when":       {"incident", "evidence"},
		"Runbook step preconditions":   {"incident", "target", "targetObject"},
	}
	var out []Expression
	for _, e := range expressions() {
		if len(e.Sources) > 0 && !slices.Contains(e.Sources, kur8iov1alpha1.SourceKubernetes) || names[e.Where] == nil {
			continue
		}
		e.Variables = slices.DeleteFunc(e.Variables, func(f Field) bool { return !slices.Contains(names[e.Where], f.Name) })
		out = append(out, e)
	}
	return out
}
