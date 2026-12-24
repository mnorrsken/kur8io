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

package fence

import (
	"context"
	"fmt"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coordinationclient "k8s.io/client-go/kubernetes/typed/coordination/v1"
	"k8s.io/client-go/rest"

	"github.com/mnorrsken/kur8io/internal/fence"
)

type leaseClient struct {
	coordinationclient.LeaseInterface
}

// NewLeases writes the Lease in namespace. It has its own client: the agent's
// other requests cannot hold a renewal up.
func NewLeases(cfg *rest.Config, namespace string) (Leases, error) {
	c, err := coordinationclient.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("making the client for the Lease: %w", err)
	}
	return leaseClient{c.Leases(namespace)}, nil
}

// Renew writes the Lease on top of what it read, so a renewal that was given
// up can never arrive after a later one.
func (c leaseClient) Renew(ctx context.Context, rec fence.Record) (string, error) {
	l, err := c.Get(ctx, fence.LeaseName(rec.Node), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		l = &coordinationv1.Lease{Name: fence.LeaseName(rec.Node)}
		rec.Apply(l, time.Now())
		if l, err = c.Create(ctx, l, metav1.CreateOptions{}); err != nil {
			return "", fmt.Errorf("creating the Lease: %w", err)
		}
		return l.ResourceVersion, nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the Lease: %w", err)
	}
	rec.Apply(l, time.Now())
	if l, err = c.Update(ctx, l, metav1.UpdateOptions{}); err != nil {
		return "", fmt.Errorf("writing the Lease: %w", err)
	}
	return l.ResourceVersion, nil
}
