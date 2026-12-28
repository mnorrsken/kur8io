package kube

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/rest"

	"github.com/mnorrsken/kur8io-ui/internal/model"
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
		if a["verb"] != "patch" || a["resource"] != "remediations" || a["group"] != Group || a["name"] != "rem-1" {
			t.Errorf("asked about %v", a)
		}
		reply(w, 201, `{"kind":"SelfSubjectAccessReview","apiVersion":"authorization.k8s.io/v1","status":{"allowed":true}}`)
	})
	mux.HandleFunc("PATCH /apis/"+Group+"/"+Version+"/remediations/rem-1", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		patch, query, contentType = string(b), r.URL.Query().Get("fieldManager"), r.Header.Get("Content-Type")
		if status != http.StatusOK {
			reply(w, status, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Conflict","code":409}`)
			return
		}
		reply(w, 200, `{"kind":"Remediation","apiVersion":"`+Group+"/"+Version+`","metadata":{"name":"rem-1"}}`)
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer user-token" {
			t.Errorf("%s %s: Authorization %q", r.Method, r.URL.Path, got)
		}
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()

	a := NewAsUser(&rest.Config{Host: srv.URL, BearerToken: "own-token", BearerTokenFile: "/nope", Username: "own", Password: "own",
		ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	ctx := context.Background()
	acc, err := a.Access(ctx, "user-token", "patch", model.Remediations, "rem-1")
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
	if _, err := a.Access(ctx, "", "patch", model.Remediations, "rem-1"); err == nil {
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
