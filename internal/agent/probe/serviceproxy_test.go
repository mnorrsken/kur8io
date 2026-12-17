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

package probe

import (
	"context"
	"net"
	"strings"
	"testing"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

func TestServiceProxy(t *testing.T) {
	listen := func() string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		return l.Addr().String()
	}
	closed := func() string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		_ = l.Close()
		return addr
	}
	up, down, apiserver := listen(), closed(), listen()

	tests := []struct {
		name      string
		service   string
		endpoints []string
		ok        bool
		endpoint  string
		errSub    string
	}{
		{name: "proxy works", service: up, endpoints: []string{apiserver}, ok: true, endpoint: apiserver},
		{name: "proxy broken, API server up", service: down, endpoints: []string{down, apiserver},
			endpoint: apiserver, errSub: "the kubernetes Service"},
		{name: "API servers down", service: down, endpoints: []string{down}, errSub: "the kubernetes Service"},
		{name: "not in a pod", endpoints: []string{apiserver}, endpoint: apiserver, errSub: "not running in a pod"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := &Env{ServiceAddress: tt.service, DirectEndpoints: func() []string { return tt.endpoints }}
			r := Run(context.Background(), env, &kur8iov1alpha1.NodeSource{Probe: kur8iov1alpha1.ProbeServiceProxy})
			if r["ok"] != tt.ok || r["endpoint"] != tt.endpoint || r["endpointReachable"] != (tt.endpoint != "") ||
				!strings.Contains(r["error"].(string), tt.errSub) {
				t.Fatalf("result %v", r)
			}
		})
	}
}
