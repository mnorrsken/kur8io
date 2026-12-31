package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/mnorrsken/kur8io/internal/ui/auth"
	"github.com/mnorrsken/kur8io/internal/ui/edit"
	"github.com/mnorrsken/kur8io/internal/ui/fixture"
	"github.com/mnorrsken/kur8io/internal/ui/model"
)

const editDisk = auth.TokenPath + "edit/checks/disk"

type update struct {
	o           map[string]any
	token, user string
	resource    string
	dryRun      bool
}

// fakeEditor holds one check and behaves like an API server about conflicts.
type fakeEditor struct {
	access    model.Access
	accessErr error
	asked     string
	live      map[string]any
	// onGet runs after each read, to change the object in between.
	onGet     func(n int)
	gets      int
	updateErr error
	saved     []update
}

func (f *fakeEditor) Access(_ context.Context, _ string, ask model.Ask) (model.Access, error) {
	f.asked = ask.Verb + " " + ask.Resource + "/" + ask.Name
	return f.access, f.accessErr
}

func (f *fakeEditor) Get(context.Context, string, string, string) (map[string]any, error) {
	o := runtime.DeepCopyJSON(f.live)
	f.gets++
	if f.onGet != nil {
		f.onGet(f.gets)
	}
	return o, nil
}

var gr = schema.GroupResource{Group: "kur8io.nlforge.se", Resource: "kuratiochecks"}

func meta(o map[string]any) map[string]any { return o["metadata"].(map[string]any) }

func (f *fakeEditor) Update(_ context.Context, token, resource string, o map[string]any, user string, dryRun bool) (map[string]any, error) {
	if f.updateErr != nil {
		return nil, f.updateErr
	}
	if meta(o)["resourceVersion"] != meta(f.live)["resourceVersion"] {
		return nil, apierrors.NewConflict(gr, "disk", errors.New("the object has been modified"))
	}
	f.saved = append(f.saved, update{o: o, token: token, user: user, resource: resource, dryRun: dryRun})
	return o, nil
}

func disk() map[string]any {
	return map[string]any{
		"apiVersion": "kur8io.nlforge.se/v1alpha1", "kind": "KuratioCheck",
		"metadata": map[string]any{"name": "disk", "uid": "u-1", "resourceVersion": "1"},
		"spec":     map[string]any{"domain": "node", "faultWhen": "result.percent > 90"},
	}
}

func editServer(t *testing.T, token func(*http.Request) (string, error), e Editor) http.Handler {
	t.Helper()
	src, err := fixture.New(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	idx := model.NewIndex(src)
	mux := http.NewServeMux()
	s := New(idx, src, NewHub(idx.Generation, time.Second), false)
	s.Register(mux)
	if e != nil {
		s.EnableEditing(token, e)
	}
	return mux
}

func editBody(t *testing.T, o map[string]any, from, to string, dryRun bool) string {
	t.Helper()
	text, err := edit.YAML(edit.Form(o))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]any{"yaml": strings.Replace(text, from, to, 1), "version": edit.Version(o), "dryRun": dryRun})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var jane = model.Access{User: "jane", Allowed: true}

func TestEdit(t *testing.T) {
	for _, dryRun := range []bool{true, false} {
		f := &fakeEditor{access: jane, live: disk()}
		w := send(editServer(t, userToken, f), editDisk, editBody(t, disk(), "> 90", "> 80", dryRun))
		var res EditResult
		_ = json.NewDecoder(w.Body).Decode(&res)
		if w.Code != 200 || !strings.Contains(res.Before, "> 90") || !strings.Contains(res.After, "> 80") {
			t.Errorf("dry run %v: %d %+v", dryRun, w.Code, res)
		}
		if len(f.saved) != 1 {
			t.Fatalf("dry run %v: %d writes", dryRun, len(f.saved))
		}
		if u := f.saved[0]; u.dryRun != dryRun || u.token != "user-token" || u.user != "jane" || u.resource != "checks" ||
			u.o["spec"].(map[string]any)["faultWhen"] != "result.percent > 80" {
			t.Errorf("wrote %+v", u)
		}
		if f.asked != "update checks/disk" {
			t.Errorf("asked for the right to %s", f.asked)
		}
	}
}

func TestEditRefuses(t *testing.T) {
	signIn := func(*http.Request) (string, error) { return "", auth.ErrSignIn }
	good := editBody(t, disk(), "> 90", "> 80", false)
	helm := disk()
	meta(helm)["labels"] = map[string]any{"app.kubernetes.io/managed-by": "Helm"}
	newer := disk()
	newer["spec"].(map[string]any)["domain"] = "storage"
	replaced := disk()
	meta(replaced)["uid"] = "u-2"
	tests := []struct {
		name   string
		token  func(*http.Request) (string, error)
		f      fakeEditor
		path   string
		body   string
		header []string
		want   int
	}{
		{"other site", userToken, fakeEditor{access: jane}, editDisk, good, []string{"Sec-Fetch-Site", "cross-site"}, 403},
		{"other origin", userToken, fakeEditor{access: jane}, editDisk, good, []string{"Origin", "https://evil.example"}, 403},
		{"plain form", userToken, fakeEditor{access: jane}, editDisk, good, []string{"Content-Type", "text/plain"}, 415},
		{"dry run not said", userToken, fakeEditor{access: jane}, editDisk, strings.Replace(good, `"dryRun":false,`, "", 1), nil, 400},
		{"dry run null", userToken, fakeEditor{access: jane}, editDisk, strings.Replace(good, `"dryRun":false`, `"dryRun":null`, 1), nil, 400},
		{"no version", userToken, fakeEditor{access: jane}, editDisk, `{"yaml":"a: b","dryRun":false}`, nil, 400},
		{"too large", userToken, fakeEditor{access: jane}, editDisk, `{"yaml":"` + strings.Repeat("a", maxEdit) + `"}`, nil, 400},
		{"remediation", userToken, fakeEditor{access: jane}, auth.TokenPath + "edit/remediations/etcd-cp-2-c47-1", good, nil, 404},
		{"incident", userToken, fakeEditor{access: jane}, auth.TokenPath + "edit/incidents/x", good, nil, 404},
		{"not signed in", signIn, fakeEditor{access: jane}, editDisk, good, nil, 403},
		{"no right", userToken, fakeEditor{access: model.Access{User: "jane"}}, editDisk, good, nil, 403},
		{"right not known", userToken, fakeEditor{accessErr: errors.New("timeout")}, editDisk, good, nil, 403},
		{"status", userToken, fakeEditor{access: jane}, editDisk, editBody(t, disk(), "spec:", "status: {}\nspec:", false), nil, 422},
		{"Helm's object", userToken, fakeEditor{access: jane, live: helm}, editDisk, editBody(t, helm, "> 90", "> 80", false), nil, 403},
		{"changed meanwhile", userToken, fakeEditor{access: jane, live: newer}, editDisk, good, nil, 409},
		{"replaced meanwhile", userToken, fakeEditor{access: jane, live: replaced}, editDisk, good, nil, 409},
	}
	for _, tt := range tests {
		if tt.f.live == nil {
			tt.f.live = disk()
		}
		w := send(editServer(t, tt.token, &tt.f), tt.path, tt.body, tt.header...)
		if w.Code != tt.want || len(tt.f.saved) != 0 {
			t.Errorf("%s: %d %s, want %d; wrote %+v", tt.name, w.Code, w.Body, tt.want, tt.f.saved)
		}
	}
	if w := send(editServer(t, nil, nil), editDisk, good); w.Code != 403 {
		t.Errorf("editing off: %d", w.Code)
	}
}

// Kuratio writes the status between our read and our write: that must not stop
// an edit. A change of the rule at that moment must.
func TestEditConflicts(t *testing.T) {
	f := &fakeEditor{access: jane, live: disk()}
	f.onGet = func(n int) {
		if n < 3 {
			meta(f.live)["resourceVersion"] = "1" + strings.Repeat("0", n)
			f.live["status"] = map[string]any{"n": int64(n)}
		}
	}
	if w := send(editServer(t, userToken, f), editDisk, editBody(t, disk(), "> 90", "> 80", false)); w.Code != 200 || len(f.saved) != 1 {
		t.Fatalf("status written meanwhile: %d %s", w.Code, w.Body)
	}
	if st, _ := f.saved[0].o["status"].(map[string]any); st["n"] != int64(2) {
		t.Errorf("wrote an old status: %v", st)
	}

	f = &fakeEditor{access: jane, live: disk()}
	f.onGet = func(int) {
		meta(f.live)["resourceVersion"] = "2"
		f.live["spec"].(map[string]any)["domain"] = "storage"
	}
	if w := send(editServer(t, userToken, f), editDisk, editBody(t, disk(), "> 90", "> 80", false)); w.Code != 409 || len(f.saved) != 0 {
		t.Errorf("rule changed meanwhile: %d %s, %d writes", w.Code, w.Body, len(f.saved))
	}
}

func TestEditErrors(t *testing.T) {
	tests := []struct {
		err  error
		want int
	}{
		{apierrors.NewForbidden(gr, "disk", errors.New("no")), 403},
		{apierrors.NewUnauthorized("no"), 403},
		{apierrors.NewNotFound(gr, "disk"), 404},
		{apierrors.NewInvalid(schema.GroupKind{Kind: "KuratioCheck"}, "disk", nil), 422},
		{apierrors.NewBadRequest(`unknown field "spec.x"`), 422},
		{errors.New("connection refused"), 502},
	}
	for _, tt := range tests {
		f := &fakeEditor{access: jane, live: disk(), updateErr: tt.err}
		if w := send(editServer(t, userToken, f), editDisk, editBody(t, disk(), "> 90", "> 80", true)); w.Code != tt.want {
			t.Errorf("%v: %d, want %d", tt.err, w.Code, tt.want)
		}
	}
}

func TestStatusText(t *testing.T) {
	invalid := apierrors.NewInvalid(schema.GroupKind{Kind: "KuratioCheck"}, "disk", field.ErrorList{
		field.Required(field.NewPath("spec", "domain"), ""),
		field.Invalid(nil, nil, "some validation rules were not checked"),
	})
	tests := map[string]*apierrors.StatusError{
		"spec.domain: Required value": invalid,
		"unknown field \"spec.x\"\nunknown field \"spec.y\"": apierrors.NewBadRequest(
			`Check in version "v1alpha1" cannot be handled as a Check: strict decoding error: unknown field "spec.x", unknown field "spec.y"`),
		"no": apierrors.NewBadRequest("no"),
	}
	for want, err := range tests {
		if got := statusText(err.Status()); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func read(h http.Handler, path string, into any) int {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	_ = json.NewDecoder(w.Body).Decode(into)
	return w.Code
}

func TestEditable(t *testing.T) {
	signIn := func(*http.Request) (string, error) { return "", auth.ErrSignIn }
	argo, helm := disk(), disk()
	meta(argo)["annotations"] = map[string]any{"argocd.argoproj.io/tracking-id": "rules:x"}
	meta(helm)["annotations"] = map[string]any{"meta.helm.sh/release-name": "kuratio"}
	tests := []struct {
		name    string
		token   func(*http.Request) (string, error)
		e       Editor
		state   string
		tool    string
		hasYAML bool
	}{
		{"off", nil, nil, "off", "", false},
		{"signed out", signIn, &fakeEditor{access: jane, live: disk()}, "signin", "", false},
		{"no right", userToken, &fakeEditor{live: disk()}, "denied", "", false},
		{"ok", userToken, &fakeEditor{access: jane, live: disk()}, "ok", "", true},
		{"Argo CD", userToken, &fakeEditor{access: jane, live: argo}, "ok", "Argo CD", true},
		{"Helm", userToken, &fakeEditor{access: jane, live: helm}, "denied", "Helm", true},
	}
	for _, tt := range tests {
		var got Editable
		code := read(editServer(t, tt.token, tt.e), editDisk, &got)
		tool := ""
		if got.ManagedBy != nil {
			tool = got.ManagedBy.Tool
		}
		if code != 200 || got.State != tt.state || tool != tt.tool || (got.YAML != "") != tt.hasYAML || (got.Version != "") != tt.hasYAML {
			t.Errorf("%s: %d %+v", tt.name, code, got)
		}
	}
	if code := read(editServer(t, userToken, &fakeEditor{access: jane}), auth.TokenPath+"edit/remediations/x", new(any)); code != 404 {
		t.Errorf("remediation: %d", code)
	}
}

// The whole way in fixture mode, with the version that the first answer gives.
func TestFixtureEdit(t *testing.T) {
	src, err := fixture.New(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	idx := model.NewIndex(src)
	src.OnChange = idx.Invalidate
	mux := http.NewServeMux()
	s := New(idx, src, NewHub(idx.Generation, time.Second), true)
	s.Register(mux)
	s.EnableEditing(fixture.Token, src)
	const path = auth.TokenPath + "edit/policies/cluster"
	var e Editable
	if code := read(mux, path, &e); code != 200 || e.State != "ok" {
		t.Fatalf("%d %+v", code, e)
	}
	paused := func() bool {
		var d Detail
		read(mux, "/api/v1/policies/cluster", &d)
		return d.Paused
	}
	body := func(text string, dryRun bool) string {
		b, _ := json.Marshal(map[string]any{"yaml": text, "version": e.Version, "dryRun": dryRun})
		return string(b)
	}
	text := strings.Replace(e.YAML, "spec:\n", "spec:\n  paused: true\n", 1)
	if w := send(mux, path, body(text, true)); w.Code != 200 || paused() {
		t.Fatalf("dry run: %d %s, paused %v", w.Code, w.Body, paused())
	}
	if w := send(mux, path, body(strings.Replace(text, "paused", "pausd", 1), false)); w.Code != 422 || paused() {
		t.Errorf("unknown field: %d %s", w.Code, w.Body)
	}
	if w := send(mux, path, body(text, false)); w.Code != 200 || !paused() {
		t.Fatalf("save: %d %s, paused %v", w.Code, w.Body, paused())
	}
	if w := send(mux, path, body(text, false)); w.Code != 409 {
		t.Errorf("same version again: %d %s", w.Code, w.Body)
	}

	for resource := range edit.Kinds {
		var got struct{ Properties map[string]any }
		if code := read(mux, "/api/v1/schemas/"+resource, &got); code != 200 || len(got.Properties) == 0 {
			t.Errorf("schema of %s: %d %v", resource, code, got)
		}
	}
	if code := read(mux, "/api/v1/schemas/remediations", new(any)); code != 404 {
		t.Errorf("schema of remediations: %d", code)
	}
}
