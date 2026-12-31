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
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	workloadsv1alpha1 "github.com/mnorrsken/kur8io/api/workloads/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/actions"
	"github.com/mnorrsken/kur8io/internal/safety"
	"github.com/mnorrsken/kur8io/internal/tenancy"
)

// Tenancy says where the rules and the Policy are that count for an object.
//
// The zero value is Kuratio for the cluster: every object is cluster-scoped,
// so all namespaces here are empty. With Shared set it is Kuratio Workloads:
// an Incident, its Remediations and their target are in one namespace, a
// team's, and nothing done for them may read or touch another one.
type Tenancy struct {
	// Shared is the namespace of the Checks and Runbooks that count for every
	// team, and of the platform's Policy: Kuratio's own.
	Shared string
	// CanRepair reports whether Kuratio has the right to repair in a
	// namespace. Nil asks the API server.
	CanRepair func(ctx context.Context, namespace string) (bool, error)
}

// on reports whether this is Kuratio Workloads.
func (t Tenancy) on() bool { return t.Shared != "" }

// rule is the key of a Check or Runbook.
func (t Tenancy) rule(name string) client.ObjectKey {
	return client.ObjectKey{Namespace: t.Shared, Name: name}
}

// rules limits a list of Checks or Runbooks to those that count.
func (t Tenancy) rules() client.ListOption { return client.InNamespace(t.Shared) }

// policy returns the Policy that counts in a namespace, or nil if there is
// none.
func (t Tenancy) policy(ctx context.Context, c client.Reader, namespace string) (*kur8iov1alpha1.KuratioPolicy, error) {
	if !t.on() {
		return getPolicy(ctx, c)
	}
	team, err := readPolicy(ctx, c, client.ObjectKey{Namespace: namespace, Name: workloadsv1alpha1.TeamPolicyName})
	if err != nil || !tenancy.Joined(team, t.Shared) {
		return nil, err
	}
	platform, err := t.platform(ctx, c)
	if err != nil {
		return nil, err
	}
	return tenancy.Effective(platform, team), nil
}

// platform returns the platform's Policy, or nil if there is none.
func (t Tenancy) platform(ctx context.Context, c client.Reader) (*kur8iov1alpha1.KuratioPolicy, error) {
	return readPolicy(ctx, c, client.ObjectKey{Namespace: t.Shared, Name: workloadsv1alpha1.PlatformPolicyName})
}

// policyScope limits a list to the objects that a changed Policy counts for:
// all of them for the cluster's and the platform's.
func (t Tenancy) policyScope(policy client.Object) client.ListOption {
	if policy.GetNamespace() == t.Shared {
		return client.InNamespace("")
	}
	return client.InNamespace(policy.GetNamespace())
}

func readPolicy(ctx context.Context, c client.Reader, key client.ObjectKey) (*kur8iov1alpha1.KuratioPolicy, error) {
	var p kur8iov1alpha1.KuratioPolicy
	if err := c.Get(ctx, key, &p); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading policy: %w", err)
	}
	return &p, nil
}

// canRepair asks whether Kuratio may do what its runbooks do in a namespace:
// delete pods. A team gives that right with a RoleBinding.
func (t Tenancy) canRepair(ctx context.Context, c client.Client, namespace string) (bool, error) {
	if t.CanRepair != nil {
		return t.CanRepair(ctx, namespace)
	}
	rev := &authorizationv1.SelfSubjectAccessReview{Spec: authorizationv1.SelfSubjectAccessReviewSpec{
		ResourceAttributes: &authorizationv1.ResourceAttributes{Namespace: namespace, Verb: "delete", Resource: "pods"}}}
	if err := c.Create(ctx, rev); err != nil {
		return false, fmt.Errorf("asking for the right to repair in namespace %s: %w", namespace, err)
	}
	return rev.Status.Allowed, nil
}

// tenant gathers what the gate must know about the namespaces: read uncached,
// like the history, so that two repairs cannot both pass on a stale view.
func (r *RemediationReconciler) tenant(ctx context.Context, self *kur8iov1alpha1.KuratioRemediation) (*safety.Tenant, error) {
	t := &safety.Tenant{Namespace: self.Namespace}
	var list kur8iov1alpha1.KuratioRemediationList
	if err := r.APIReader.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("listing remediations of all namespaces: %w", err)
	}
	now := r.Clock.Now()
	for i := range list.Items {
		o := &list.Items[i]
		if o.UID == self.UID || o.Spec.DryRun {
			continue
		}
		if s := o.Status.StartTime; s != nil && now.Sub(s.Time) < time.Hour {
			t.PlatformStarts = append(t.PlatformStarts, s.Time)
		}
		if p := o.Status.Phase; o.Namespace == self.Namespace &&
			(p == kur8iov1alpha1.RemediationRunning || p == kur8iov1alpha1.RemediationVerifying) {
			t.Active = o.Name
		}
	}
	platform, err := r.Tenancy.platform(ctx, r.Client)
	if err != nil {
		return nil, err
	}
	t.PlatformLimit = tenancy.PlatformActionsPerHour(platform)
	t.CanRepair, err = r.Tenancy.canRepair(ctx, r.Client, self.Namespace)
	return t, err
}

// withBreaker returns rb with the state of its circuit breaker for target,
// counted from the remediations in the team's namespace. The cluster version
// keeps that state in the Runbook's status, which here every team can read.
func withBreaker(rb *kur8iov1alpha1.KuratioRunbook, target kur8iov1alpha1.Target, failures int32) *kur8iov1alpha1.KuratioRunbook {
	out := rb.DeepCopy()
	out.Status.Breakers = nil
	if failures > 0 {
		out.Status.Breakers = []kur8iov1alpha1.Breaker{{Target: safety.TargetKey(target), Failures: failures}}
	}
	return out
}

// executor returns the executor for a remediation in namespace. In Kuratio
// Workloads it can read and write only there, whatever the runbook says.
func (t Tenancy) executor(e *actions.Executor, namespace string) *actions.Executor {
	if !t.on() || e == nil {
		return e
	}
	return &actions.Executor{Client: client.NewNamespacedClient(e.Client, namespace),
		Reader: namespacedReader{e.Reader, namespace}}
}

// errOtherNamespace is returned for a read outside a team's namespace.
var errOtherNamespace = errors.New("outside of the team's namespace")

// namespacedReader reads only in one namespace. client.NewNamespacedClient
// does it for a client; the API reader is only a reader.
type namespacedReader struct {
	client.Reader
	namespace string
}

func (r namespacedReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if key.Namespace != r.namespace || r.namespace == "" {
		return fmt.Errorf("reading %s: %w %s", key, errOtherNamespace, r.namespace)
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

func (r namespacedReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	var o client.ListOptions
	o.ApplyOptions(opts)
	if r.namespace == "" || o.Namespace != "" && o.Namespace != r.namespace {
		return fmt.Errorf("listing in namespace %q: %w %s", o.Namespace, errOtherNamespace, r.namespace)
	}
	o.Namespace = r.namespace
	return r.Reader.List(ctx, list, &o)
}
