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
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/metrics"
)

// +kubebuilder:rbac:groups=apiextensions.k8s.io,resources=customresourcedefinitions,verbs=get;list

const (
	kindValidating = "ValidatingWebhookConfiguration"
	kindMutating   = "MutatingWebhookConfiguration"
	kindCRD        = "CustomResourceDefinition"

	// The stages at which a webhook fails, in the order they are tried.
	stageService     = "service"
	stageEndpoints   = "endpoints"
	stageConnect     = "connect"
	stageTLS         = "tls"
	stageCertificate = "certificate"

	// crdPage is how many CustomResourceDefinitions are read at a time:
	// their schemas are large, and only the conversion is kept.
	crdPage = 20
	// webhookDials is how many Services are tried at the same time.
	webhookDials = 8
	// defaultWebhookTimeout applies when the Check sets none.
	defaultWebhookTimeout = 10 * time.Second
)

// webhookBackend is a Service as a webhook names it.
type webhookBackend struct {
	namespace, name string
	port            int32
	ca              string
}

// webhookUse is one webhook that the API server calls through a Service.
type webhookUse struct {
	kind, config string
	// name is empty for a conversion webhook.
	name       string
	failClosed bool
	backend    webhookBackend
}

// runWebhooks connects to the Service of every webhook, and writes an
// observation for each Service, or for the configuration that names a
// Service that is gone.
func (r *CheckReconciler) runWebhooks(ctx context.Context, chk *kur8iov1alpha1.Check,
	now time.Time) (kur8iov1alpha1.CheckResult, error) {
	uses, err := r.webhookUses(ctx)
	if err != nil {
		return kur8iov1alpha1.CheckError, err
	}
	timeout := chk.Spec.Source.Webhooks.Timeout.Duration
	if timeout <= 0 {
		timeout = defaultWebhookTimeout
	}
	answers, err := r.tryBackends(ctx, uses, timeout)
	if err != nil {
		return kur8iov1alpha1.CheckError, err
	}
	obs := []incident.Observation{}
	for _, res := range byBackend(uses, answers) {
		o := incident.Observation{Target: res.target}
		judge(ctx, r.Engine, chk, engine.KindCheckWebhooks, map[string]any{varResult: res.values}, &o)
		if o.Err != nil {
			metrics.CheckEvaluationErrors.WithLabelValues(chk.Name).Inc()
		}
		obs = append(obs, o)
	}
	if err := incident.Apply(ctx, r.Client, now, chk, obs, true); err != nil {
		return kur8iov1alpha1.CheckError, err
	}
	return summarize(obs), nil
}

// webhookUses lists the webhooks that name a Service.
func (r *CheckReconciler) webhookUses(ctx context.Context) ([]webhookUse, error) {
	var uses []webhookUse
	add := func(kind, config, name string, policy *admissionregistrationv1.FailurePolicyType,
		cc admissionregistrationv1.WebhookClientConfig) {
		if cc.Service == nil {
			return
		}
		b := webhookBackend{namespace: cc.Service.Namespace, name: cc.Service.Name, port: 443, ca: string(cc.CABundle)}
		if cc.Service.Port != nil {
			b.port = *cc.Service.Port
		}
		uses = append(uses, webhookUse{kind: kind, config: config, name: name, backend: b,
			failClosed: policy == nil || *policy == admissionregistrationv1.Fail})
	}
	var vs admissionregistrationv1.ValidatingWebhookConfigurationList
	if err := r.APIReader.List(ctx, &vs); err != nil {
		return nil, fmt.Errorf("listing validating webhook configurations: %w", err)
	}
	for _, c := range vs.Items {
		for _, w := range c.Webhooks {
			add(kindValidating, c.Name, w.Name, w.FailurePolicy, w.ClientConfig)
		}
	}
	var ms admissionregistrationv1.MutatingWebhookConfigurationList
	if err := r.APIReader.List(ctx, &ms); err != nil {
		return nil, fmt.Errorf("listing mutating webhook configurations: %w", err)
	}
	for _, c := range ms.Items {
		for _, w := range c.Webhooks {
			add(kindMutating, c.Name, w.Name, w.FailurePolicy, w.ClientConfig)
		}
	}
	crds := &unstructured.UnstructuredList{}
	for {
		next := crds.GetContinue()
		crds = &unstructured.UnstructuredList{}
		crds.SetGroupVersionKind(schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: kindCRD + "List"})
		if err := r.APIReader.List(ctx, crds, client.Limit(crdPage), client.Continue(next)); err != nil {
			return nil, fmt.Errorf("listing custom resource definitions: %w", err)
		}
		for i := range crds.Items {
			if b, ok := conversionBackend(&crds.Items[i]); ok {
				uses = append(uses, webhookUse{kind: kindCRD, config: crds.Items[i].GetName(), failClosed: true, backend: b})
			}
		}
		if crds.GetContinue() == "" {
			return uses, nil
		}
	}
}

// conversionBackend is the Service of a CustomResourceDefinition's
// conversion webhook.
func conversionBackend(crd *unstructured.Unstructured) (webhookBackend, bool) {
	conv, _, _ := unstructured.NestedMap(crd.Object, "spec", "conversion")
	if s, _, _ := unstructured.NestedString(conv, "strategy"); s != "Webhook" {
		return webhookBackend{}, false
	}
	cc, _, _ := unstructured.NestedMap(conv, "webhook", "clientConfig")
	svc, found, _ := unstructured.NestedMap(cc, "service")
	if !found {
		return webhookBackend{}, false
	}
	b := webhookBackend{port: 443}
	b.namespace, _, _ = unstructured.NestedString(svc, "namespace")
	b.name, _, _ = unstructured.NestedString(svc, "name")
	if p, ok, _ := unstructured.NestedInt64(svc, "port"); ok {
		b.port = int32(p) //nolint:gosec // The API server allows 1 to 65535.
	}
	if ca, _, _ := unstructured.NestedString(cc, "caBundle"); ca != "" {
		if pem, err := base64.StdEncoding.DecodeString(ca); err == nil {
			b.ca = string(pem)
		}
	}
	return b, true
}

// backendAnswer says at which stage a Service failed, and how.
type backendAnswer struct {
	stage, msg string
}

// tryBackends tries each Service that uses name once.
func (r *CheckReconciler) tryBackends(ctx context.Context, uses []webhookUse,
	timeout time.Duration) (map[webhookBackend]backendAnswer, error) {
	answers := map[webhookBackend]backendAnswer{}
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		first error
	)
	slots := make(chan struct{}, webhookDials)
	tried := map[webhookBackend]bool{}
	for _, u := range uses {
		if tried[u.backend] {
			continue
		}
		tried[u.backend] = true
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			a, err := r.tryBackend(ctx, u.backend, timeout)
			mu.Lock()
			defer mu.Unlock()
			answers[u.backend] = a
			if err != nil && first == nil {
				first = err
			}
		})
	}
	wg.Wait()
	return answers, first
}

// tryBackend connects to a Service as the API server does for a webhook. An
// error means that the API could not be read.
func (r *CheckReconciler) tryBackend(ctx context.Context, b webhookBackend, timeout time.Duration) (backendAnswer, error) {
	var svc corev1.Service
	key := client.ObjectKey{Namespace: b.namespace, Name: b.name}
	if err := r.APIReader.Get(ctx, key, &svc); apierrors.IsNotFound(err) {
		return backendAnswer{stageService, fmt.Sprintf("Service %s does not exist", key)}, nil
	} else if err != nil {
		return backendAnswer{}, fmt.Errorf("reading Service %s: %w", key, err)
	}
	if svc.Spec.Type == corev1.ServiceTypeExternalName {
		return backendAnswer{}, nil
	}
	i := slices.IndexFunc(svc.Spec.Ports, func(p corev1.ServicePort) bool { return p.Port == b.port })
	if i < 0 {
		return backendAnswer{stageService, fmt.Sprintf("Service %s has no port %d", key, b.port)}, nil
	}
	ready, err := r.readyAddress(ctx, key, svc.Spec.Ports[i].Name)
	if err != nil {
		return backendAnswer{}, err
	}
	if ready == "" {
		return backendAnswer{stageEndpoints, fmt.Sprintf("Service %s has no ready endpoint", key)}, nil
	}
	address := ready
	if ip := svc.Spec.ClusterIP; ip != "" && ip != corev1.ClusterIPNone {
		address = net.JoinHostPort(ip, strconv.Itoa(int(b.port)))
	}
	return r.tryTLS(ctx, address, b, timeout), nil
}

// readyAddress returns a ready endpoint of a Service's port, or nothing.
func (r *CheckReconciler) readyAddress(ctx context.Context, svc client.ObjectKey, port string) (string, error) {
	var list discoveryv1.EndpointSliceList
	if err := r.APIReader.List(ctx, &list, client.InNamespace(svc.Namespace),
		client.MatchingLabels{discoveryv1.LabelServiceName: svc.Name}); err != nil {
		return "", fmt.Errorf("listing the EndpointSlices of %s: %w", svc, err)
	}
	for _, s := range list.Items {
		i := slices.IndexFunc(s.Ports, func(p discoveryv1.EndpointPort) bool {
			return p.Port != nil && (p.Name == nil && port == "" || p.Name != nil && *p.Name == port)
		})
		if i < 0 {
			continue
		}
		for _, e := range s.Endpoints {
			if (e.Conditions.Ready == nil || *e.Conditions.Ready) && len(e.Addresses) > 0 {
				return net.JoinHostPort(e.Addresses[0], strconv.Itoa(int(*s.Ports[i].Port))), nil
			}
		}
	}
	return "", nil
}

// tryTLS makes a TLS connection to address and closes it again.
func (r *CheckReconciler) tryTLS(ctx context.Context, address string, b webhookBackend, timeout time.Duration) backendAnswer {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	dial := r.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	raw, err := dial(ctx, "tcp", address)
	if err != nil {
		return backendAnswer{stageConnect, err.Error()}
	}
	defer func() { _ = raw.Close() }()
	trusted := false
	conf := &tls.Config{ServerName: b.name + "." + b.namespace + ".svc", MinVersion: tls.VersionTLS12,
		// Without a caBundle the API server trusts what its own host
		// trusts, which the controller does not know. No data is sent.
		InsecureSkipVerify: b.ca == "", //nolint:gosec // See above.
		VerifyConnection:   func(tls.ConnectionState) error { trusted = true; return nil }}
	if b.ca != "" {
		conf.RootCAs = x509.NewCertPool()
		if !conf.RootCAs.AppendCertsFromPEM([]byte(b.ca)) {
			return backendAnswer{stageCertificate, "the caBundle holds no certificate"}
		}
	}
	err = tls.Client(raw, conf).HandshakeContext(ctx)
	var untrusted *tls.CertificateVerificationError
	switch {
	case err == nil || trusted:
		// A webhook that wants a certificate of the API server ends the
		// connection after its own was accepted: it answers.
		return backendAnswer{}
	case errors.As(err, &untrusted):
		return backendAnswer{stageCertificate, untrusted.Err.Error()}
	}
	return backendAnswer{stageTLS, "no TLS answer: " + err.Error()}
}

type backendResult struct {
	target kur8iov1alpha1.Target
	values map[string]any
}

// byBackend makes one result per Service, and per configuration that names a
// Service that is gone.
func byBackend(uses []webhookUse, answers map[webhookBackend]backendAnswer) []backendResult {
	type group struct {
		backend                 webhookBackend
		answer                  backendAnswer
		configs, failing, names []string
		failClosed              bool
	}
	groups, order := map[kur8iov1alpha1.Target]*group{}, []kur8iov1alpha1.Target{}
	for _, u := range uses {
		a := answers[u.backend]
		target := kur8iov1alpha1.Target{Kind: kindService, Namespace: u.backend.namespace, Name: u.backend.name}
		if a.stage == stageService {
			target = kur8iov1alpha1.Target{Kind: u.kind, Name: u.config}
		}
		g := groups[target]
		if g == nil {
			g = &group{backend: u.backend}
			groups[target] = g
			order = append(order, target)
		}
		config := u.kind + "/" + u.config
		g.configs = append(g.configs, config)
		if a.stage == "" {
			continue
		}
		if len(g.failing) == 0 {
			g.answer, g.backend = a, u.backend
		}
		g.failClosed = g.failClosed || u.failClosed
		g.failing = append(g.failing, config)
		if u.name != "" {
			g.names = append(g.names, u.name)
		}
	}
	out := make([]backendResult, 0, len(order))
	for _, target := range order {
		g := groups[target]
		configs := g.configs
		if len(g.failing) > 0 {
			configs = g.failing
		}
		slices.Sort(configs)
		slices.Sort(g.names)
		names := slices.Compact(g.names)
		out = append(out, backendResult{target: target, values: map[string]any{
			"service":        g.backend.namespace + "/" + g.backend.name,
			"configurations": slices.Compact(configs),
			"webhooks":       append([]string{}, names[:min(len(names), maxNamed)]...),
			"failClosed":     g.failClosed,
			"stage":          g.answer.stage,
			"ok":             len(g.failing) == 0,
			"error":          cut(strings.TrimSpace(g.answer.msg), 1024),
		}})
	}
	return out
}
