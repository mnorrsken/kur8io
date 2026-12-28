package fixture

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"

	kv1 "github.com/mnorrsken/kur8io/api/v1alpha1"

	"github.com/mnorrsken/kur8io-ui/internal/kube"
	"github.com/mnorrsken/kur8io-ui/internal/model"
)

// schemasJSON has the spec schemas of the pinned Kuratio's CRDs. A real cluster
// gives its own. After a new pin: go test ./internal/fixture -update
//
//go:embed schemas.json
var schemasJSON []byte

// Schema returns the schema of a resource's spec.
func (s *Source) Schema(_ context.Context, resource string) (json.RawMessage, error) {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(schemasJSON, &all); err != nil {
		return nil, fmt.Errorf("decoding fixture schemas: %w", err)
	}
	if all[resource] == nil {
		return nil, fmt.Errorf("no schema for %s", resource)
	}
	return all[resource], nil
}

// Get returns a copy of an object.
func (s *Source) Get(_ context.Context, _, resource, n string) (map[string]any, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, o := range s.objs[resource] {
		if name(o) == n {
			return normal(o)
		}
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{Group: kube.Group, Resource: resource}, n)
}

// normal returns a copy with the number types that the API machinery uses.
func normal(o map[string]any) (map[string]any, error) {
	u, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&o)
	if err != nil {
		return nil, fmt.Errorf("copying: %w", err)
	}
	return u, nil
}

// Update changes an object in memory. Of the API server's checks it has only
// the one for fields that do not exist.
func (s *Source) Update(_ context.Context, _, resource string, o map[string]any, _ string, dryRun bool) (map[string]any, error) {
	into := map[string]any{model.Checks: &kv1.Check{}, model.Runbooks: &kv1.Runbook{}, model.Policies: &kv1.Policy{}}[resource]
	b, err := yaml.Marshal(o)
	if err != nil {
		return nil, fmt.Errorf("encoding: %w", err)
	}
	if err := yaml.UnmarshalStrict(b, into); err != nil {
		return nil, apierrors.NewBadRequest(err.Error())
	}
	if dryRun {
		return o, nil
	}
	s.mu.Lock()
	for i, old := range s.objs[resource] {
		if name(old) == name(o) {
			s.objs[resource][i] = o
		}
	}
	s.mu.Unlock()
	if s.OnChange != nil {
		s.OnChange()
	}
	return o, nil
}
