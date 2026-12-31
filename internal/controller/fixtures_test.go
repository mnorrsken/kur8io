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
*/package controller

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	testDomain = "node"
	testNode   = "worker-1"
	nodeKind   = "Node"
	otherName  = "other"
)

// The valid* helpers return the smallest object of each kind that the API
// server accepts. Tests change one field to check one validation rule.

func validCheck(name string) *kur8iov1alpha1.KuratioCheck {
	return &kur8iov1alpha1.KuratioCheck{
		Name: name,
		Spec: kur8iov1alpha1.CheckSpec{
			Domain: testDomain,
			Source: kur8iov1alpha1.CheckSource{
				Type: kur8iov1alpha1.SourceNode,
				Node: &kur8iov1alpha1.NodeSource{Probe: kur8iov1alpha1.ProbeKubeletHealthz},
			},
			FaultWhen: "!result.ok",
		},
	}
}

func validRunbook(name string) *kur8iov1alpha1.KuratioRunbook {
	return &kur8iov1alpha1.KuratioRunbook{
		Name: name,
		Spec: kur8iov1alpha1.RunbookSpec{
			Domain: testDomain,
			Diagnosis: kur8iov1alpha1.Diagnosis{
				Name:   "kubelet-unresponsive",
				Checks: []string{"kubelet-healthz"},
			},
			Risk: kur8iov1alpha1.RiskLow,
			Steps: []kur8iov1alpha1.Step{{
				Name: "restart-kubelet",
				Action: kur8iov1alpha1.Action{
					Type:               kur8iov1alpha1.ActionRestartSystemdUnit,
					RestartSystemdUnit: &kur8iov1alpha1.RestartSystemdUnitAction{Unit: "kubelet.service"},
				},
			}},
		},
	}
}

func validIncident(name string) *kur8iov1alpha1.KuratioIncident {
	return &kur8iov1alpha1.KuratioIncident{
		Name: name,
		Spec: kur8iov1alpha1.IncidentSpec{
			Fingerprint: "3f2a9c1b7e6d5a40",
			CheckRef:    "kubelet-healthz",
			Domain:      testDomain,
			Target:      kur8iov1alpha1.Target{Kind: nodeKind, Name: testNode},
			NodeName:    testNode,
		},
	}
}

func validRemediation(name string) *kur8iov1alpha1.KuratioRemediation {
	return &kur8iov1alpha1.KuratioRemediation{
		Name: name,
		Spec: kur8iov1alpha1.RemediationSpec{
			IncidentRef:       "kubelet-healthz-worker-1",
			RunbookRef:        "restart-kubelet",
			RunbookGeneration: 1,
			Risk:              kur8iov1alpha1.RiskLow,
			Target:            kur8iov1alpha1.Target{Kind: nodeKind, Name: testNode},
			NodeName:          testNode,
		},
	}
}

func validPolicy() *kur8iov1alpha1.KuratioPolicy {
	// No soak: specs that set enforce mean it. The soak has its own specs.
	return &kur8iov1alpha1.KuratioPolicy{
		Name: kur8iov1alpha1.PolicyName,
		Spec: kur8iov1alpha1.PolicySpec{SoakPeriod: &metav1.Duration{}},
	}
}

func dur(d time.Duration) metav1.Duration { return metav1.Duration{Duration: d} }
