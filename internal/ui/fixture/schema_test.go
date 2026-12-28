package fixture

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/mnorrsken/kur8io-ui/internal/edit"
	"github.com/mnorrsken/kur8io-ui/internal/kube"
)

var update = flag.Bool("update", false, "write schemas.json from the pinned Kuratio")

// TestSchemas compares schemas.json with the CRDs of the Kuratio version in go.mod.
func TestSchemas(t *testing.T) {
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/mnorrsken/kur8io").Output()
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]any{}
	for resource := range edit.Kinds {
		b, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "config/crd/bases", kube.Group+"_"+resource+".yaml"))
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
		t.Error("schemas.json is not from the Kuratio version in go.mod: run go test ./internal/fixture -update")
	}
}
