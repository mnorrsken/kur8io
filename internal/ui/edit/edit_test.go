package edit

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

const liveYAML = `
apiVersion: kur8io.nlforge.se/v1alpha1
kind: KuratioCheck
metadata:
  name: disk
  uid: u-1
  resourceVersion: "7"
  generation: 2
  finalizers: [keep]
  labels: {a: b}
  annotations:
    kubectl.kubernetes.io/last-applied-configuration: "{}"
    note: x
  managedFields:
  - manager: kubectl
spec:
  domain: node
  faultWhen: result.percent > 90
status:
  lastResult: Pass
`

func object(t *testing.T, text string) map[string]any {
	t.Helper()
	o, err := parse(text)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func form(t *testing.T, o map[string]any) string {
	t.Helper()
	s, err := YAML(Form(o))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestFormHidesWhatIsNotTheUsers(t *testing.T) {
	want := `apiVersion: kur8io.nlforge.se/v1alpha1
kind: KuratioCheck
metadata:
  annotations:
    note: x
  labels:
    a: b
  name: disk
spec:
  domain: node
  faultWhen: result.percent > 90
`
	if got := form(t, object(t, liveYAML)); got != want {
		t.Errorf("got\n%s", got)
	}
}

func TestApplyWithoutChanges(t *testing.T) {
	live := object(t, liveYAML)
	got, err := Apply(live, form(t, live))
	if err != nil || !reflect.DeepEqual(got, live) {
		t.Errorf("%v: %v", err, got)
	}
}

func TestApplyKeepsTheRest(t *testing.T) {
	live := object(t, liveYAML)
	text := strings.NewReplacer("> 90", "> 80 # lower", "    note: x\n", "    note: z\n", "  labels:\n    a: b\n", "").Replace(form(t, live))
	got, err := Apply(live, text)
	if err != nil {
		t.Fatal(err)
	}
	want := object(t, strings.NewReplacer("> 90", "> 80", "note: x", "note: z", "  labels: {a: b}\n", "").Replace(liveYAML))
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	if !reflect.DeepEqual(live, object(t, liveYAML)) {
		t.Error("the live object was changed")
	}
}

func TestApplyRefuses(t *testing.T) {
	live := object(t, liveYAML)
	good := form(t, live)
	tests := map[string]string{
		"another name":       strings.Replace(good, "name: disk", "name: other", 1),
		"another kind":       strings.Replace(good, "kind: KuratioCheck", "kind: KuratioPolicy", 1),
		"another version":    strings.Replace(good, "v1alpha1", "v1", 1),
		"status":             good + "status: {}\n",
		"unknown top field":  good + "sepc: {}\n",
		"uid":                strings.Replace(good, "metadata:\n", "metadata:\n  uid: u-2\n", 1),
		"no metadata":        "apiVersion: kur8io.nlforge.se/v1alpha1\nkind: KuratioCheck\n",
		"key twice":          good + "spec: {}\n",
		"nested key twice":   good + "  domain: etcd\n",
		"second object":      good + "---\n" + good,
		"label not a string": strings.Replace(good, "a: b", "a: true", 1),
		"labels not a map":   strings.Replace(good, "  labels:\n    a: b\n", "  labels: x\n", 1),
		"empty":              "",
		"only a comment":     "# x\n",
		"a list":             "- a\n",
		"broken":             good + "  x: 'open\n",
	}
	for name, text := range tests {
		o, err := Apply(live, text)
		if _, ok := err.(*InputError); !ok || o != nil {
			t.Errorf("%s: %v, %v", name, o, err)
		}
	}
	// These are one object, whatever is around it.
	for _, text := range []string{"---\n" + good, "# comment\n---\n" + good + "---\n", good + "---\n# end\n"} {
		if _, err := Apply(live, text); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestVersion(t *testing.T) {
	v := Version(object(t, liveYAML))
	same := strings.NewReplacer(`"7"`, `"8"`, "Pass", "Fault", "manager: kubectl", "manager: x")
	if got := Version(object(t, same.Replace(liveYAML))); got != v {
		t.Error("a new status made a new version")
	}
	for _, change := range [][2]string{{"u-1", "u-2"}, {"> 90", "> 91"}, {"a: b", "a: c"}, {"note: x", "note: y"}} {
		if Version(object(t, strings.Replace(liveYAML, change[0], change[1], 1))) == v {
			t.Errorf("%v made no new version", change)
		}
	}
}

// Whatever YAML writes must be read back as the same values.
func TestYAMLRoundTrip(t *testing.T) {
	long := strings.Repeat("object.spec.x == 'a' && ", 10)
	values := []any{
		int64(3), 0.5, true, nil, []any{long, "it's", map[string]any{"k": long, "a": map[string]any{}}}, map[string]any{long: "a 'key'"},
	}
	for _, s := range []string{
		"", " ", "yes", "on", "~", "null", "1", "1e3", "0o7", "0777", "1:20", "=", "<<", "2001-01-01", ".5", "- a", "a: b", "#x", "'", `"`,
		"!has(x) && x == 'y'", long, long + "\n", long + "\n\n", "\n" + long, "  " + long, long + " ", "a\n  b\nc '", "tab\t'" + long, "cr\r'" + long,
		"é'" + long, "\x00'", "%'", long + "\n---\n" + long, "\u2028'" + long, "\ufeff'" + long,
	} {
		values = append(values, s, map[string]any{"spec": map[string]any{"x": s}})
	}
	for _, v := range values {
		text, err := YAML(map[string]any{"v": v})
		if err != nil {
			t.Fatal(err)
		}
		b, err := yaml.YAMLToJSONStrict([]byte(text))
		if err != nil {
			t.Errorf("%q: %v\n%s", v, err, text)
			continue
		}
		var got, want any
		wantJSON, _ := json.Marshal(map[string]any{"v": v})
		_ = json.Unmarshal(b, &got)
		_ = json.Unmarshal(wantJSON, &want)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %q", want, got)
		}
	}
}

func TestYAMLWritesExpressionsAsBlocks(t *testing.T) {
	got, err := YAML(map[string]any{"when": "!has(a) && b == 'c'", "size": "3Gi"})
	if want := "size: 3Gi\nwhen: |-\n  !has(a) && b == 'c'\n"; err != nil || got != want {
		t.Errorf("%v:\n%s", err, got)
	}
}

func TestManagedBy(t *testing.T) {
	tests := []struct {
		metadata string
		want     string
		editable bool
	}{
		{`{}`, "", true},
		{`{"labels":{"app.kubernetes.io/managed-by":"kustomize"}}`, "", true},
		{`{"annotations":{"argocd.argoproj.io/tracking-id":"rules:kur8io.nlforge.se/Check:/disk"}}`, "Argo CD rules", true},
		{`{"annotations":{"argocd.argoproj.io/tracking-id":"rules:x"},"labels":{"app.kubernetes.io/managed-by":"Helm"}}`, "Argo CD rules", true},
		{`{"managedFields":[{"manager":"x"},{"manager":"argocd-controller"}]}`, "Argo CD ", true},
		{`{"annotations":{"meta.helm.sh/release-name":"kuratio"}}`, "Helm kuratio", false},
		{`{"labels":{"app.kubernetes.io/managed-by":"Helm"}}`, "Helm ", false},
		{`{"labels":{"kustomize.toolkit.fluxcd.io/name":"rules"}}`, "Flux rules", false},
	}
	for _, tt := range tests {
		var md map[string]any
		if err := json.Unmarshal([]byte(tt.metadata), &md); err != nil {
			t.Fatal(err)
		}
		m := ManagedBy(map[string]any{"metadata": md})
		got := ""
		if m != nil {
			got = m.Tool + " " + m.Name
		}
		if got != tt.want || m.Editable() != tt.editable {
			t.Errorf("%s: %q, editable %v", tt.metadata, got, m.Editable())
		}
	}
}
