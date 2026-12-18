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

// Command testserver is the fault tests' admission webhook and aggregated
// API: it allows every AdmissionReview on /validate and serves discovery for
// one empty API group, over TLS from /tls. The fault tests freeze its process
// to make both fail. Standard library only, so the image stays small.
package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"time"
)

// group is the API group the server serves for the APIService.
const group = "kur8io-fault.example.com"

// Fields of the objects the server answers with.
const (
	apiVersion = "apiVersion"
	kind       = "kind"
)

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("writing the answer: %v", err)
	}
}

// validate allows every request.
func validate(w http.ResponseWriter, r *http.Request) {
	var review struct {
		Request struct {
			UID string `json:"uid"`
		} `json:"request"`
	}
	if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{
		apiVersion: "admission.k8s.io/v1",
		kind:       "AdmissionReview",
		"response": map[string]any{"uid": review.Request.UID, "allowed": true},
	})
}

func main() {
	gv := group + "/v1"
	version := map[string]any{"groupVersion": gv, "version": "v1"}
	apiGroup := map[string]any{kind: "APIGroup", apiVersion: "v1", "name": group,
		"versions": []any{version}, "preferredVersion": version}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /validate", validate)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("GET /apis", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{kind: "APIGroupList", apiVersion: "v1", "groups": []any{apiGroup}})
	})
	mux.HandleFunc("GET /apis/"+group, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, apiGroup) })
	mux.HandleFunc("GET /apis/"+gv, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{kind: "APIResourceList", apiVersion: "v1", "groupVersion": gv, "resources": []any{}})
	})
	srv := &http.Server{Addr: ":8443", Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Printf("serving on %s", srv.Addr)
	if err := srv.ListenAndServeTLS("/tls/tls.crt", "/tls/tls.key"); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}
