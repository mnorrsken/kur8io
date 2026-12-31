package kube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/mnorrsken/kur8io/internal/ui/edit"
)

func (a *AsUser) resource(token, resource, namespace string) (dynamic.ResourceInterface, error) {
	cfg, err := a.as(token)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating dynamic client: %w", err)
	}
	return dyn.Resource(schema.GroupVersionResource{Group: a.group, Version: Version, Resource: prefix(a.group) + resource}).Namespace(namespace), nil
}

// Get reads an object from the API server, with everything the cache drops.
func (a *AsUser) Get(ctx context.Context, token, resource, name string) (map[string]any, error) {
	c, err := a.resource(token, resource, "")
	if err != nil {
		return nil, err
	}
	u, err := c.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading the object: %w", err)
	}
	return u.Object, nil
}

// Update writes an object that Get returned, with changes, and returns what the
// API server makes of it. It fails with a conflict when somebody wrote the
// object since then. A dry run goes through every check of the API server, but
// saves nothing. A field that the API does not know is an error.
func (a *AsUser) Update(ctx context.Context, token, resource string, o map[string]any, user string, dryRun bool) (map[string]any, error) {
	u := &unstructured.Unstructured{Object: o}
	if u.GetResourceVersion() == "" || u.GetUID() == "" {
		// Without them the API server would overwrite whatever is there.
		return nil, errors.New("the object has no resourceVersion or uid")
	}
	c, err := a.resource(token, resource, "")
	if err != nil {
		return nil, err
	}
	opts := metav1.UpdateOptions{FieldManager: fieldManager(user), FieldValidation: metav1.FieldValidationStrict}
	if dryRun {
		opts.DryRun = []string{metav1.DryRunAll}
	}
	res, err := c.Update(ctx, u, opts)
	if err != nil {
		return nil, fmt.Errorf("writing the object: %w", err)
	}
	return res.Object, nil
}

// Schema returns the OpenAPI schema of a resource's spec, as this cluster has it.
func (c *Cache) Schema(ctx context.Context, resource string) (json.RawMessage, error) {
	kind, ok := edit.Kinds[resource]
	if !ok {
		return nil, fmt.Errorf("no schema for %s", resource)
	}
	b, err := c.core.Discovery().RESTClient().Get().AbsPath("/openapi/v3/apis/"+Group+"/"+Version).
		SetHeader("Accept", runtime.ContentTypeJSON).Do(ctx).Raw()
	if err != nil {
		return nil, fmt.Errorf("reading the API's schema: %w", err)
	}
	return specSchema(b, kind)
}

// specSchema finds the schema of a kind's spec in an OpenAPI v3 document.
func specSchema(doc []byte, kind string) (json.RawMessage, error) {
	var d struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		return nil, fmt.Errorf("decoding the API's schema: %w", err)
	}
	for name, s := range d.Components.Schemas {
		if spec := s.Properties["spec"]; strings.HasSuffix(name, "."+Version+"."+kind) && spec != nil {
			return spec, nil
		}
	}
	return nil, fmt.Errorf("the API has no schema for %s", kind)
}
