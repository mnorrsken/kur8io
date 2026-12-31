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
	"bufio"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

// Every built-in rule of both charts says in plain words what is wrong, or what
// it does. The CRDs allow 500 characters.
func TestRuleDescriptions(t *testing.T) {
	for _, chart := range []string{"kur8io", "kur8io-workloads"} {
		texts := map[string]string{}
		err := filepath.WalkDir(filepath.Join("..", "..", "charts", chart, "rules"), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".yaml" {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rd := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(data)))
			for {
				b, err := rd.Read()
				if errors.Is(err, io.EOF) {
					return nil
				} else if err != nil {
					return err
				}
				var o struct {
					Kind     string            `json:"kind"`
					Metadata metav1.ObjectMeta `json:"metadata"`
					Spec     struct {
						Description string `json:"description"`
					} `json:"spec"`
				}
				if err := yaml.Unmarshal(b, &o); err != nil {
					return err
				}
				if o.Kind == "" {
					continue
				}
				name, text := o.Kind+" "+o.Metadata.Name, o.Spec.Description
				if len(text) > 500 || !strings.HasSuffix(text, ".") || strings.Contains(text, "\n") {
					t.Errorf("%s: want a spec.description of whole sentences, at most 500 characters: %q", name, text)
				}
				if other := texts[text]; other != "" && text != "" {
					t.Errorf("%s has the same description as %s", name, other)
				}
				texts[text] = name
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(texts) < 10 {
			t.Errorf("chart %s: only %d rules found", chart, len(texts))
		}
	}
}
