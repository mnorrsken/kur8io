package fixture

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/mnorrsken/kur8io/internal/ui/edit"
	"github.com/mnorrsken/kur8io/internal/ui/kube"
)

var update = flag.Bool("update", false, "write schemas.json from the CRDs")

// TestSchemas compares schemas.json with the CRDs in config/crd/bases.
func TestSchemas(t *testing.T) {
	all := map[string]any{}
	for resource := range edit.Kinds {
		b, err := os.ReadFile(filepath.Join("../../../config/crd/bases", kube.Group+"_kuratio"+resource+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		var crd struct {
			Spec struct {
				Versions []struct {
					Schema struct {
						OpenAPIV3Schema struct {
							Properties map[string]any `json:"properties"`
						} `json:"openAPIV3Schema"`
					} `json:"schema"`
				} `json:"versions"`
			} `json:"spec"`
		}
		if err := yaml.Unmarshal(b, &crd); err != nil {
			t.Fatal(err)
		}
		all[resource] = crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"]
		if all[resource] == nil {
			t.Fatalf("%s: no spec in the CRD", resource)
		}
	}
	want, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if *update {
		if err := os.WriteFile("schemas.json", want, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !bytes.Equal(want, schemasJSON) {
		t.Error("schemas.json is old: run make helm-sync")
	}
}
