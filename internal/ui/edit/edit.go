// Package edit turns Kuratio's rules into YAML that a person can change, and
// that YAML back into the object to save.
package edit

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	yamlv3 "go.yaml.in/yaml/v3"
	"k8s.io/apimachinery/pkg/runtime"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/mnorrsken/kur8io/internal/ui/model"
)

// LastApplied is the annotation kubectl apply writes; it repeats the spec.
const LastApplied = "kubectl.kubernetes.io/last-applied-configuration"

// Kinds are the resources that can be edited. Incidents and remediations are
// not: Kuratio writes them, and a remediation's approval has its own way.
var Kinds = map[string]string{model.Checks: "KuratioCheck", model.Runbooks: "KuratioRunbook", model.Policies: "KuratioPolicy"}

// InputError is something the user must fix in the YAML.
type InputError struct{ msg string }

func (e *InputError) Error() string { return e.msg }

func inputErrorf(format string, args ...any) error {
	return &InputError{msg: fmt.Sprintf(format, args...)}
}

// Form returns the part of an object that a person can change, and what says
// which object it is. It shares nothing that a caller could change by accident.
func Form(o map[string]any) map[string]any {
	md, _ := o["metadata"].(map[string]any)
	meta := map[string]any{"name": md["name"]}
	if labels, ok := md["labels"].(map[string]any); ok && len(labels) > 0 {
		meta["labels"] = runtime.DeepCopyJSON(labels)
	}
	if ann, ok := md["annotations"].(map[string]any); ok {
		ann = maps.Clone(ann)
		delete(ann, LastApplied)
		if len(ann) > 0 {
			meta["annotations"] = ann
		}
	}
	out := map[string]any{"apiVersion": o["apiVersion"], "kind": o["kind"], "metadata": meta}
	if spec, ok := o["spec"]; ok {
		out["spec"] = runtime.DeepCopyJSONValue(spec)
	}
	return out
}

// Version changes when the object is replaced by another one or when something
// in its Form changes. The resourceVersion cannot be used for this: Kuratio
// writes the status of every check each time it runs.
func Version(o map[string]any) string {
	md, _ := o["metadata"].(map[string]any)
	b, err := json.Marshal([]any{md["uid"], Form(o)})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Apply returns the live object with the changes of the YAML text. Everything
// the Form leaves out stays as it is in the live object.
func Apply(live map[string]any, text string) (map[string]any, error) {
	in, err := parse(text)
	if err != nil {
		return nil, err
	}
	for k := range in {
		if !slices.Contains([]string{"apiVersion", "kind", "metadata", "spec"}, k) {
			return nil, inputErrorf("%s cannot be changed here: remove it", k)
		}
	}
	for _, k := range []string{"apiVersion", "kind"} {
		if in[k] != live[k] {
			return nil, inputErrorf("%s must stay %v", k, live[k])
		}
	}
	md, ok := in["metadata"].(map[string]any)
	if !ok {
		return nil, inputErrorf("metadata is missing")
	}
	for k := range md {
		if !slices.Contains([]string{"name", "labels", "annotations"}, k) {
			return nil, inputErrorf("metadata.%s cannot be changed here: remove it", k)
		}
	}
	liveMD, _ := live["metadata"].(map[string]any)
	if md["name"] != liveMD["name"] {
		return nil, inputErrorf("metadata.name must stay %v: a rename would be another object", liveMD["name"])
	}

	out := runtime.DeepCopyJSON(live)
	outMD, _ := out["metadata"].(map[string]any)
	labels, err := stringMap(md, "labels")
	if err != nil {
		return nil, err
	}
	ann, err := stringMap(md, "annotations")
	if err != nil {
		return nil, err
	}
	delete(ann, LastApplied)
	if liveAnn, ok := liveMD["annotations"].(map[string]any); ok {
		if v, ok := liveAnn[LastApplied]; ok {
			ann[LastApplied] = v
		}
	}
	set(outMD, "labels", labels)
	set(outMD, "annotations", ann)
	if spec, ok := in["spec"]; ok && spec != nil {
		out["spec"] = spec
	} else {
		delete(out, "spec")
	}
	return out, nil
}

func set(md map[string]any, key string, m map[string]any) {
	if len(m) == 0 {
		delete(md, key)
		return
	}
	md[key] = m
}

func stringMap(md map[string]any, key string) (map[string]any, error) {
	v, ok := md[key]
	if !ok || v == nil {
		return map[string]any{}, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, inputErrorf("metadata.%s must be a map", key)
	}
	for k, v := range m {
		if _, ok := v.(string); !ok {
			return nil, inputErrorf("metadata.%s: the value of %s must be a string, in quotes", key, k)
		}
	}
	return m, nil
}

// parse reads one YAML document. A second one is an error: it would be dropped
// without a word.
func parse(text string) (map[string]any, error) {
	docs := utilyaml.NewYAMLReader(bufio.NewReader(strings.NewReader(text)))
	var doc []byte
	for {
		b, err := docs.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, inputErrorf("reading YAML: %v", err)
		}
		var node yamlv3.Node
		if yamlv3.Unmarshal(b, &node) == nil && node.IsZero() {
			continue // only comments
		}
		if doc != nil {
			return nil, inputErrorf("the text holds more than one object: remove the part after ---")
		}
		doc = b
	}
	if doc == nil {
		return nil, inputErrorf("the text is empty")
	}
	b, err := yaml.YAMLToJSONStrict(doc)
	if err != nil {
		return nil, inputErrorf("%s", strings.TrimPrefix(err.Error(), "yaml: "))
	}
	// This keeps whole numbers whole, as the API machinery needs them.
	var v any
	if err := utiljson.Unmarshal(b, &v); err != nil {
		return nil, inputErrorf("reading YAML: %v", err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, inputErrorf("the text must be an object that starts with apiVersion")
	}
	return m, nil
}

// longString is from where a text of more than one word is easier to read as a
// block.
const longString = 60

// YAML writes an object for people: expressions, which are long and full of
// quotes, become blocks instead of quoted strings with every quote doubled.
func YAML(o map[string]any) (string, error) {
	plain, err := yaml.Marshal(o)
	if err != nil {
		return "", fmt.Errorf("encoding YAML: %w", err)
	}
	// The text is also what gets saved, so it must mean exactly the same.
	if text, err := withBlocks(plain); err == nil && sameYAML(plain, text) {
		return string(text), nil
	}
	return string(plain), nil
}

func sameYAML(a, b []byte) bool {
	x, err := yaml.YAMLToJSONStrict(a)
	if err != nil {
		return false
	}
	y, err := yaml.YAMLToJSONStrict(b)
	return err == nil && bytes.Equal(x, y)
}

func withBlocks(text []byte) ([]byte, error) {
	var doc yamlv3.Node
	if err := yamlv3.Unmarshal(text, &doc); err != nil {
		return nil, err
	}
	blocks(&doc)
	var out bytes.Buffer
	enc := yamlv3.NewEncoder(&out)
	enc.SetIndent(2)
	enc.CompactSeqIndent()
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func blocks(n *yamlv3.Node) {
	for i, c := range n.Content {
		if n.Kind == yamlv3.MappingNode && i%2 == 0 {
			continue // a key
		}
		blocks(c)
	}
	if n.Kind != yamlv3.ScalarNode || n.Tag != "!!str" {
		return
	}
	quoted := n.Style&(yamlv3.SingleQuotedStyle|yamlv3.DoubleQuotedStyle) != 0
	if len(n.Value) > longString && strings.Contains(n.Value, " ") || quoted && strings.Contains(n.Value, "'") {
		n.Style = yamlv3.LiteralStyle
	}
}

// ManagedBy finds the tool that writes the object, or nil. It needs the live
// object: a cached one has no managed fields.
func ManagedBy(o map[string]any) *model.ManagedBy {
	md, _ := o["metadata"].(map[string]any)
	ann, _ := md["annotations"].(map[string]any)
	labels, _ := md["labels"].(map[string]any)
	str := func(m map[string]any, k string) string { s, _ := m[k].(string); return s }

	// Argo CD first: it also deploys Helm charts, whose objects look like Helm's.
	if id := str(ann, "argocd.argoproj.io/tracking-id"); id != "" {
		app, _, _ := strings.Cut(id, ":")
		return &model.ManagedBy{Tool: model.ArgoCD, Name: app}
	}
	fields, _ := md["managedFields"].([]any)
	for _, f := range fields {
		if m, ok := f.(map[string]any); ok && str(m, "manager") == "argocd-controller" {
			return &model.ManagedBy{Tool: model.ArgoCD}
		}
	}
	for _, k := range []string{"kustomize.toolkit.fluxcd.io/name", "helm.toolkit.fluxcd.io/name"} {
		if n := str(labels, k); n != "" {
			return &model.ManagedBy{Tool: "Flux", Name: n}
		}
	}
	release := str(ann, "meta.helm.sh/release-name")
	if release != "" || str(labels, "app.kubernetes.io/managed-by") == "Helm" {
		return &model.ManagedBy{Tool: "Helm", Name: release}
	}
	return nil
}
