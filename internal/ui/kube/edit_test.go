package kube

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"k8s.io/client-go/rest"
)

func TestUpdateActsAsTheUser(t *testing.T) {
	const reply = `{"kind":"KuratioCheck","apiVersion":"` + Group + "/" + Version + `","metadata":{"name":"disk","uid":"u-1","resourceVersion":"7"}}`
	var puts []string
	mux := http.NewServeMux()
	path := "/apis/" + Group + "/" + Version + "/kuratiochecks/disk"
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
	})
	mux.HandleFunc("PUT "+path, func(w http.ResponseWriter, r *http.Request) {
		var o map[string]any
		_ = json.NewDecoder(r.Body).Decode(&o)
		if md := o["metadata"].(map[string]any); md["resourceVersion"] != "7" || md["uid"] != "u-1" {
			t.Errorf("wrote without a lock: %v", md)
		}
		q := r.URL.Query()
		puts = append(puts, q.Get("fieldManager")+" "+q.Get("fieldValidation")+" "+q.Get("dryRun"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer user-token" {
			t.Errorf("%s: Authorization %q", r.Method, got)
		}
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()

	a := NewAsUser(&rest.Config{Host: srv.URL, BearerToken: "own-token"})
	ctx := context.Background()
	o, err := a.Get(ctx, "user-token", "checks", "disk")
	if err != nil {
		t.Fatal(err)
	}
	for _, dryRun := range []bool{true, false} {
		if _, err := a.Update(ctx, "user-token", "checks", o, "jane", dryRun); err != nil {
			t.Fatal(err)
		}
	}
	if len(puts) != 2 || puts[0] != "kur8io-ui:jane Strict All" || puts[1] != "kur8io-ui:jane Strict " {
		t.Errorf("puts = %q", puts)
	}

	// None of these may reach the API server.
	if _, err := a.Get(ctx, "", "checks", "disk"); err == nil {
		t.Error("no token: Get gave no error")
	}
	if _, err := a.Update(ctx, "", "checks", o, "jane", false); err == nil {
		t.Error("no token: Update gave no error")
	}
	delete(o["metadata"].(map[string]any), "resourceVersion")
	if _, err := a.Update(ctx, "user-token", "checks", o, "jane", false); err == nil {
		t.Error("no resourceVersion: Update gave no error")
	}
	if len(puts) != 2 {
		t.Errorf("%d writes", len(puts))
	}
}

func TestSpecSchema(t *testing.T) {
	doc := []byte(`{"components":{"schemas":{
		"a.v1alpha1.CheckList":{"properties":{"items":{}}},
		"a.v1alpha1.Check":{"properties":{"spec":{"type":"object"},"status":{}}},
		"a.v1.Check":{"properties":{"spec":{"type":"old"}}}}}}`)
	if got, err := specSchema(doc, "Check"); err != nil || string(got) != `{"type":"object"}` {
		t.Errorf("%s, %v", got, err)
	}
	if _, err := specSchema(doc, "Runbook"); err == nil {
		t.Error("no error for a kind that is not there")
	}
}
