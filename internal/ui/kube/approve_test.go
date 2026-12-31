package kube

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/rest"

	"github.com/mnorrsken/kur8io/internal/ui/model"
)

// TestApproveActsAsTheUser checks what reaches the API server: the user's
// token and never the UI's own, and a patch of spec.approval alone.
func TestApproveActsAsTheUser(t *testing.T) {
	var patch, query, contentType string
	status := http.StatusOK
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, code int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
	mux.HandleFunc("POST /apis/authentication.k8s.io/v1/selfsubjectreviews", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 201, `{"kind":"SelfSubjectReview","apiVersion":"authentication.k8s.io/v1","status":{"userInfo":{"username":"jane"}}}`)
	})
	mux.HandleFunc("POST /apis/authorization.k8s.io/v1/selfsubjectaccessreviews", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Spec struct {
				ResourceAttributes map[string]string `json:"resourceAttributes"`
			} `json:"spec"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		a := in.Spec.ResourceAttributes
		if a["verb"] != "patch" || a["resource"] != "kuratioremediations" || a["group"] != Group || a["name"] != "rem-1" {
			t.Errorf("asked about %v", a)
		}
		reply(w, 201, `{"kind":"SelfSubjectAccessReview","apiVersion":"authorization.k8s.io/v1","status":{"allowed":true}}`)
	})
	mux.HandleFunc("PATCH /apis/"+Group+"/"+Version+"/kuratioremediations/rem-1", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		patch, query, contentType = string(b), r.URL.Query().Get("fieldManager"), r.Header.Get("Content-Type")
		if status != http.StatusOK {
			reply(w, status, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Conflict","code":409}`)
			return
		}
		reply(w, 200, `{"kind":"KuratioRemediation","apiVersion":"`+Group+"/"+Version+`","metadata":{"name":"rem-1"}}`)
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer user-token" {
			t.Errorf("%s %s: Authorization %q", r.Method, r.URL.Path, got)
		}
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()

	a := NewAsUser(&rest.Config{Host: srv.URL, BearerToken: "own-token", BearerTokenFile: "/nope", Username: "own", Password: "own",
		ContentType: "application/json"})
	ctx := context.Background()
	acc, err := a.Access(ctx, "user-token", model.Ask{Verb: "patch", Resource: model.Remediations, Name: "rem-1"})
	if err != nil || acc != (model.Access{User: "jane", Allowed: true}) {
		t.Errorf("Access = %+v, %v", acc, err)
	}
	d := model.Decision{Name: "rem-1", UID: "u-1", Approval: "Approved", User: "jane"}
	if err := a.Approve(ctx, "user-token", d); err != nil {
		t.Fatal(err)
	}
	if patch != `{"metadata":{"uid":"u-1"},"spec":{"approval":"Approved"}}` {
		t.Errorf("patch = %s", patch)
	}
	if query != "kur8io-ui:jane" || contentType != "application/merge-patch+json" {
		t.Errorf("fieldManager = %q, content type %q", query, contentType)
	}
	status = http.StatusConflict
	if err := a.Approve(ctx, "user-token", d); !apierrors.IsConflict(err) {
		t.Errorf("conflict became %v", err)
	}

	// Without a user there is no call at all.
	patch = ""
	if err := a.Approve(ctx, "", d); err == nil || patch != "" {
		t.Errorf("no token: err %v, patch %q", err, patch)
	}
	if _, err := a.Access(ctx, "", model.Ask{Verb: "patch", Resource: model.Remediations, Name: "rem-1"}); err == nil {
		t.Error("no token: Access gave no error")
	}
}

func TestFieldManager(t *testing.T) {
	if got := fieldManager("https://sso.example.com#jane"); got != "kur8io-ui:https://sso.example.com#jane" {
		t.Errorf("got %q", got)
	}
	if got := fieldManager("a\nb\x00c"); got != "kur8io-ui:a_b_c" {
		t.Errorf("got %q", got)
	}
	got := fieldManager(strings.Repeat("å", 200))
	if len(got) > maxFieldManager || len(got) < maxFieldManager-1 || !strings.HasSuffix(got, "å") {
		t.Errorf("%d bytes: %q", len(got), got)
	}
}

func TestApprovalSetBy(t *testing.T) {
	obj := func(manager string, spec map[string]any) map[string]any {
		return map[string]any{"metadata": map[string]any{"managedFields": []any{
			map[string]any{"manager": "manager", "operation": "Update", "fieldsV1": map[string]any{"f:spec": map[string]any{"f:risk": map[string]any{}}}},
			map[string]any{"manager": manager, "operation": "Update", "time": "2026-01-01T12:00:00Z", "fieldsV1": map[string]any{"f:spec": spec}},
		}}}
	}
	approval := map[string]any{"f:approval": map[string]any{}}
	if by := ApprovalSetBy(obj("kur8io-ui:jane", approval)); by == nil || by.User != "jane" || by.Program != "kur8io-ui" || by.Time == nil {
		t.Errorf("from the UI: %+v", by)
	}
	if by := ApprovalSetBy(obj("kubectl-edit", approval)); by == nil || by.User != "" || by.Program != "kubectl-edit" {
		t.Errorf("from kubectl: %+v", by)
	}
	if by := ApprovalSetBy(obj("kubectl-edit", map[string]any{})); by != nil {
		t.Errorf("not answered: %+v", by)
	}
	if by := ApprovalSetBy(map[string]any{}); by != nil {
		t.Errorf("no metadata: %+v", by)
	}
}

// TestWorkloads checks what Kuratio Workloads asks the API server: always as the
// user, and always about the namespace.
func TestWorkloads(t *testing.T) {
	var asked []string
	var patched string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /apis/authorization.k8s.io/v1/selfsubjectaccessreviews", func(w http.ResponseWriter, r *http.Request) {
		var in authorizationv1.SelfSubjectAccessReview
		_ = json.NewDecoder(r.Body).Decode(&in)
		a := in.Spec.ResourceAttributes
		asked = append(asked, a.Verb+" "+a.Group+"/"+a.Resource+" in "+a.Namespace)
		w.Header().Set("Content-Type", "application/json")
		in.Kind, in.APIVersion = "SelfSubjectAccessReview", "authorization.k8s.io/v1"
		in.Status.Allowed = a.Namespace == "shop" || a.Namespace == "half" && a.Resource == "kuratioappincidents"
		_ = json.NewEncoder(w).Encode(in)
	})
	mux.HandleFunc("PATCH /apis/"+WorkloadsGroup+"/v1alpha1/namespaces/shop/kuratioappremediations/rem-1", func(w http.ResponseWriter, r *http.Request) {
		patched = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"kind":"KuratioAppRemediation","apiVersion":"`+WorkloadsGroup+`/v1alpha1","metadata":{"name":"rem-1"}}`)
	})
	mux.HandleFunc("GET /api/v1/namespaces/shop/events", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("fieldSelector"); got != "involvedObject.uid=u-1" {
			t.Errorf("events with %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"kind":"EventList","apiVersion":"v1","items":[{"reason":"X"}]}`)
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer user-token" {
			t.Errorf("%s %s: Authorization %q", r.Method, r.URL.Path, got)
		}
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()
	a := NewAsUserOfWorkloads(&rest.Config{Host: srv.URL, BearerToken: "own-token", ContentType: "application/json"})
	ctx := context.Background()

	for ns, want := range map[string]struct {
		may bool
		// The rights to all three kinds are asked, until one is missing.
		questions int
	}{"shop": {true, 3}, "half": {false, 2}, "other": {false, 1}, "": {false, 1}} {
		asked = nil
		if may, err := a.MayRead(ctx, "user-token", ns); err != nil || may != want.may || len(asked) != want.questions ||
			asked[0] != "list "+WorkloadsGroup+"/kuratioappincidents in "+ns {
			t.Errorf("MayRead(%q) = %v, %v after %q", ns, may, err, asked)
		}
	}
	d := model.Decision{Namespace: "shop", Name: "rem-1", UID: "u-1", Approval: "Approved", User: "anna"}
	if err := a.Approve(ctx, "user-token", d); err != nil || patched == "" {
		t.Errorf("Approve: %v, patched %q", err, patched)
	}
	if ev, err := a.EventsAs(ctx, "user-token", "shop", "u-1"); err != nil || len(ev) != 1 {
		t.Errorf("EventsAs = %v, %v", ev, err)
	}
	if _, err := a.MayRead(ctx, "", "shop"); err == nil {
		t.Error("no token: MayRead gave no error")
	}
}
