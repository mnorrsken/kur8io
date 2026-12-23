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

package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/metrics"
)

const (
	// admissionProbeName prefixes the objects an Admission check creates
	// with dry run.
	admissionProbeName = "kur8io-admission-probe-"
	// admissionProbeImage is the dry-run Pod's image; it is never pulled.
	admissionProbeImage = "registry.k8s.io/pause:3.10"
	// admissionTimeout bounds one dry-run create: the API server waits at
	// most 30 s for a webhook.
	admissionTimeout = 35 * time.Second
	kindService      = "Service"
)

// webhookCallFailed is how the API server reports a webhook it could not call.
var webhookCallFailed = regexp.MustCompile(`failed calling webhook "([^"]+)"`)

// The controller's right to create Pods and ConfigMaps in its own namespace,
// for the dry runs, is a Role in the chart (admission-probe), not a marker:
// the manager's ClusterRole file holds one object.

// admissionObject is the small object of kind that an Admission check
// creates with dry run in namespace.
func admissionObject(kind kur8iov1alpha1.AdmissionKind, namespace string) client.Object {
	meta := metav1.ObjectMeta{GenerateName: admissionProbeName, Namespace: namespace,
		Labels: map[string]string{"app.kubernetes.io/name": "kur8io-admission-probe"}}
	if kind == kur8iov1alpha1.AdmissionPod {
		return &corev1.Pod{ObjectMeta: meta, Spec: corev1.PodSpec{
			AutomountServiceAccountToken: new(false),
			Containers:                   []corev1.Container{{Name: "probe", Image: admissionProbeImage}},
		}}
	}
	return &corev1.ConfigMap{ObjectMeta: meta, Data: map[string]string{"probe": "dry run"}}
}

// admit creates obj with dry run.
func (r *CheckReconciler) admit(ctx context.Context, obj client.Object) error {
	if r.Admit != nil {
		return r.Admit(ctx, obj)
	}
	ctx, cancel := context.WithTimeout(ctx, admissionTimeout)
	defer cancel()
	return r.Create(ctx, obj, client.DryRunAll)
}

// runAdmission creates one object of each kind with dry run and writes an
// observation for each webhook that could not be called.
func (r *CheckReconciler) runAdmission(ctx context.Context, chk *kur8iov1alpha1.Check,
	now time.Time) (kur8iov1alpha1.CheckResult, error) {
	if r.Namespace == "" {
		return kur8iov1alpha1.CheckError, errors.New("the controller does not know its own namespace")
	}
	var obs []incident.Observation
	seen := map[kur8iov1alpha1.Target]bool{}
	for _, kind := range chk.Spec.Source.Admission.Kinds {
		createErr := r.admit(ctx, admissionObject(kind, r.Namespace))
		if createErr == nil {
			continue
		}
		m := webhookCallFailed.FindStringSubmatch(createErr.Error())
		if m == nil {
			// A webhook or the API server answered: a denial or an invalid
			// object means admission works.
			var s apierrors.APIStatus
			if errors.As(createErr, &s) && s.Status().Code < http.StatusInternalServerError {
				continue
			}
			return kur8iov1alpha1.CheckError, fmt.Errorf("creating a %s with dry run: %w", kind, createErr)
		}
		res, target, err := r.webhook(ctx, m[1])
		if err != nil {
			return kur8iov1alpha1.CheckError, err
		}
		if seen[target] {
			continue
		}
		seen[target] = true
		res["kind"] = string(kind)
		res["ok"] = false
		res["error"] = cut(createErr.Error(), 1024)
		o := incident.Observation{Target: target}
		judge(ctx, r.Engine, chk, engine.KindCheckAdmission, map[string]any{varResult: res}, &o)
		obs = append(obs, o)
	}
	if err := incident.Apply(ctx, r.Client, now, chk, obs, true); err != nil {
		return kur8iov1alpha1.CheckError, err
	}
	errCount := 0
	for _, o := range obs {
		if o.Err != nil {
			errCount++
		}
	}
	if errCount > 0 {
		metrics.CheckEvaluationErrors.WithLabelValues(chk.Name).Add(float64(errCount))
	}
	return summarize(obs), nil
}

// webhook finds the webhook named name in the webhook configurations and
// returns its part of the result and the incident's target: its Service,
// its configuration when it is called by URL, or a "Webhook" of that name
// when no configuration has it any more.
func (r *CheckReconciler) webhook(ctx context.Context, name string) (map[string]any, kur8iov1alpha1.Target, error) {
	res := map[string]any{"webhook": name, "configuration": "", "configurationKind": "", "service": ""}
	target := kur8iov1alpha1.Target{Kind: "Webhook", Name: name}
	found := func(kind, config string, svc *admissionregistrationv1.ServiceReference) {
		res["configuration"], res["configurationKind"] = config, kind
		target = kur8iov1alpha1.Target{Kind: kind, Name: config}
		if svc != nil {
			res["service"] = svc.Namespace + "/" + svc.Name
			target = kur8iov1alpha1.Target{Kind: kindService, Namespace: svc.Namespace, Name: svc.Name}
		}
	}
	var vs admissionregistrationv1.ValidatingWebhookConfigurationList
	if err := r.APIReader.List(ctx, &vs); err != nil {
		return nil, target, fmt.Errorf("listing validating webhook configurations: %w", err)
	}
	for _, c := range vs.Items {
		for _, w := range c.Webhooks {
			if w.Name == name {
				found("ValidatingWebhookConfiguration", c.Name, w.ClientConfig.Service)
				return res, target, nil
			}
		}
	}
	var ms admissionregistrationv1.MutatingWebhookConfigurationList
	if err := r.APIReader.List(ctx, &ms); err != nil {
		return nil, target, fmt.Errorf("listing mutating webhook configurations: %w", err)
	}
	for _, c := range ms.Items {
		for _, w := range c.Webhooks {
			if w.Name == name {
				found("MutatingWebhookConfiguration", c.Name, w.ClientConfig.Service)
				return res, target, nil
			}
		}
	}
	return res, target, nil
}
