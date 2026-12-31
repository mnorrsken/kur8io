package controller

import (
	"context"

	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// Tenancy says where the rules and the Policy are that count for an object.
//
// The zero value is Kuratio for the cluster: every object is cluster-scoped,
// so all namespaces here are empty.
type Tenancy struct {
	// Shared is the namespace of the Checks and Runbooks that count for every
	// team, and of the platform's Policy: Kuratio's own.
	Shared string
}

// rule is the key of a Check or Runbook.
func (t Tenancy) rule(name string) client.ObjectKey {
	return client.ObjectKey{Namespace: t.Shared, Name: name}
}

// rules limits a list of Checks or Runbooks to those that count.
func (t Tenancy) rules() client.ListOption { return client.InNamespace(t.Shared) }

// policy returns the Policy that counts in a namespace, or nil if there is
// none.
func (t Tenancy) policy(ctx context.Context, c client.Reader, _ string) (*kur8iov1alpha1.Policy, error) {
	return getPolicy(ctx, c)
}
