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

package engine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// Names used in many cases below.
const (
	faultExpr = "!result.ok"
	varNode   = "node"
	varObject = "object"
	varResult = "result"
)

func newEngine(t *testing.T, opts ...Option) *Engine {
	t.Helper()
	e, err := New(opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return e
}

func TestCompile(t *testing.T) {
	e := newEngine(t)
	tests := []struct {
		name    string
		kind    Kind
		expr    string
		wantErr string
	}{
		{"node probe", KindCheckNode, faultExpr, ""},
		{"node object", KindCheckNode, "node.metadata.name.startsWith('worker')", ""},
		{"kubernetes object with optional fields", KindCheckKubernetes, "object.?status.?phase.orValue('') == 'Failed'", ""},
		{"kubernetes library function", KindCheckKubernetes, "url(object.spec.url).getHost() == 'x'", ""},
		{"diagnosis evidence", KindDiagnosis, "evidence['error'].contains('connection refused')", ""},
		{"precondition", KindPrecondition, "target.kind == 'Node' && incident.status.reopenCount < 3", ""},
		{"object is not a node variable", KindCheckNode, "object.ok", "undeclared reference to 'object'"},
		{"result is not a kubernetes variable", KindCheckKubernetes, "result.ok", "undeclared reference to 'result'"},
		{"evidence values are strings", KindDiagnosis, "evidence['x'] > 3", "no matching overload"},
		{"syntax error", KindCheckNode, "result.ok &&", "Syntax error"},
		{"unknown kind", Kind(99), "true", "unknown expression kind"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := e.Compile(tt.kind, tt.expr)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Compile(%q) = %v, want nil", tt.expr, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Compile(%q) = %v, want error containing %q", tt.expr, err, tt.wantErr)
			}
		})
	}
}

func TestEvalBool(t *testing.T) {
	e := newEngine(t)
	pod := map[string]any{
		"metadata": map[string]any{"name": "coredns-1", "namespace": "kube-system"},
		"status": map[string]any{
			"phase":             "Running",
			"containerStatuses": []any{map[string]any{"restartCount": int64(7)}},
		},
	}
	tests := []struct {
		name    string
		kind    Kind
		expr    string
		vars    map[string]any
		want    bool
		wantErr string
	}{
		{"probe failed", KindCheckNode, faultExpr,
			map[string]any{varResult: map[string]any{"ok": false}, varNode: map[string]any{}}, true, ""},
		{"probe passed", KindCheckNode, faultExpr,
			map[string]any{varResult: map[string]any{"ok": true}, varNode: map[string]any{}}, false, ""},
		{"restart count", KindCheckKubernetes, "object.status.containerStatuses.exists(c, c.restartCount > 5)",
			map[string]any{varObject: pod}, true, ""},
		{"missing field with optional", KindCheckKubernetes, "object.?status.?reason.orValue('') == 'Evicted'",
			map[string]any{varObject: pod}, false, ""},
		{"missing field without optional", KindCheckKubernetes, "object.status.reason == 'Evicted'",
			map[string]any{varObject: pod}, false, "no such key"},
		{"not a bool", KindCheckKubernetes, "object.metadata.name",
			map[string]any{varObject: pod}, false, ErrNotBool.Error()},
		{"diagnosis", KindDiagnosis, "evidence['error'].contains('refused')",
			map[string]any{"incident": map[string]any{}, "evidence": map[string]string{"error": "dial tcp: connection refused"}}, true, ""},
		{"unbound variable", KindCheckNode, "result.ok",
			map[string]any{}, false, "no such attribute"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := e.EvalBool(context.Background(), tt.kind, tt.expr, tt.vars)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("EvalBool(%q) error = %v, want containing %q", tt.expr, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("EvalBool(%q): %v", tt.expr, err)
			}
			if got != tt.want {
				t.Fatalf("EvalBool(%q) = %v, want %v", tt.expr, got, tt.want)
			}
		})
	}
}

func TestEvalBoolNotBoolIsErrNotBool(t *testing.T) {
	e := newEngine(t)
	_, err := e.EvalBool(context.Background(), KindCheckNode, "1 + 1", map[string]any{varResult: nil, varNode: nil})
	if !errors.Is(err, ErrNotBool) {
		t.Fatalf("error = %v, want ErrNotBool", err)
	}
}

func TestCostLimit(t *testing.T) {
	items := make([]any, 200)
	for i := range items {
		items[i] = int64(i)
	}
	vars := map[string]any{varObject: map[string]any{"items": items}}
	expr := "object.items.all(x, object.items.exists(y, y == x))"

	// A long timeout, so only the cost limit can stop the evaluation.
	long := WithTimeout(10 * time.Second)
	if _, err := newEngine(t, long).EvalBool(context.Background(), KindCheckKubernetes, expr, vars); err != nil {
		t.Fatalf("default limit: %v", err)
	}
	_, err := newEngine(t, long, WithCostLimit(1000)).EvalBool(context.Background(), KindCheckKubernetes, expr, vars)
	if err == nil || !strings.Contains(err.Error(), "cost limit") {
		t.Fatalf("low limit: error = %v, want cost limit exceeded", err)
	}
}

func TestTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	items := make([]any, 1000)
	for i := range items {
		items[i] = int64(i)
	}
	_, err := newEngine(t).EvalBool(ctx, KindCheckKubernetes, "object.items.all(x, x >= 0)",
		map[string]any{varObject: map[string]any{"items": items}})
	if err == nil {
		t.Fatal("evaluation with a cancelled context succeeded")
	}
}

func TestEvalEvidence(t *testing.T) {
	e := newEngine(t)
	vars := map[string]any{
		varResult: map[string]any{
			"error":    "GET https://admin:hunter2@10.0.0.1:10248/healthz: connection refused",
			"latency":  int64(5003),
			"body":     strings.Repeat("x", 3000),
			"nothing":  nil,
			"conflict": "token=abc123def",
		},
		varNode: map[string]any{},
	}
	tests := []struct {
		expr string
		want string
	}{
		{"result.error", "GET https://[REDACTED]@10.0.0.1:10248/healthz: connection refused"},
		{"result.latency", "5003"},
		{"result.latency > 5000", "true"},
		{"result.nothing", ""},
		{"result.conflict", "token=[REDACTED]"},
	}
	for _, tt := range tests {
		t.Run(tt.expr, func(t *testing.T) {
			got, err := e.EvalEvidence(context.Background(), KindCheckNode, tt.expr, vars)
			if err != nil {
				t.Fatalf("EvalEvidence(%q): %v", tt.expr, err)
			}
			if got != tt.want {
				t.Fatalf("EvalEvidence(%q) = %q, want %q", tt.expr, got, tt.want)
			}
		})
	}

	got, err := e.EvalEvidence(context.Background(), KindCheckNode, "result.body", vars)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > MaxEvidenceBytes {
		t.Fatalf("evidence is %d bytes, want at most %d", len(got), MaxEvidenceBytes)
	}
}

func TestScope(t *testing.T) {
	const items, readsY = "items", "variables.y == 1"
	ctx := context.Background()
	variables := func(nameAndExpr ...string) []kur8iov1alpha1.CheckVariable {
		var out []kur8iov1alpha1.CheckVariable
		for i := 0; i < len(nameAndExpr); i += 2 {
			out = append(out, kur8iov1alpha1.CheckVariable{Name: kur8iov1alpha1.VariableName(nameAndExpr[i]),
				Expression: kur8iov1alpha1.CELExpression(nameAndExpr[i+1])})
		}
		return out
	}
	vars := func() map[string]any {
		return map[string]any{varResult: map[string]any{"ok": false, items: []any{int64(1), int64(2), int64(3)}},
			varNode: map[string]any{}}
	}
	tests := []struct {
		name      string
		variables []kur8iov1alpha1.CheckVariable
		expr      string
		want      bool
		wantErr   string
	}{
		{"a list", variables("big", "result.items.filter(i, i > 1)"), "size(variables.big) == 2", true, ""},
		{"one that reads another", variables("big", "result.items.filter(i, i > 1)", "n", "variables.big.size()"), "variables.n == 2", true, ""},
		{"inside a loop", variables("two", "2"), "result.items.exists(two, two == variables.two)", true, ""},
		{"a field of one", variables("r", "result"), "!variables.r.ok", true, ""},
		{"an error", variables("x", "result.nope"), "variables.x == 1", false, "variable x: evaluating check (Node source) expression: no such key: nope"},
		{"an error through another", variables("x", "result.nope", "y", "variables.x"), readsY, false, "variable y"},
		{"an error that is not read", variables("x", "result.nope"), "!result.ok || variables.x == 1", true, ""},
		{"unknown", variables("x", "1"), readsY, false, "undeclared reference to 'variables'"},
		{"none", nil, readsY, false, "undeclared reference to 'variables'"},
		{"one that reads a later one", variables("x", "variables.y", "y", "1"), "variables.x == 1", false, "compiling variable x"},
		{"the type is known", variables("x", "'text'"), "variables.x > 1", false, "no matching overload"},
	}
	e := newEngine(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := e.Scope(ctx, KindCheckNode, tt.variables, vars()).EvalBool(ctx, tt.expr)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got %v, %v; want %v", got, err, tt.want)
			}
		})
	}

	t.Run("the same name in two checks", func(t *testing.T) {
		for _, want := range []string{"1", "2"} {
			got, err := e.Scope(ctx, KindCheckNode, variables("x", want), vars()).EvalEvidence(ctx, "variables.x")
			if err != nil || got != want {
				t.Fatalf("got %q, %v; want %q", got, err, want)
			}
		}
	})
	t.Run("one value for each scope, worked out once", func(t *testing.T) {
		in, defs := vars(), variables("n", "size(result.items)")
		s := e.Scope(ctx, KindCheckNode, defs, in)
		if got, err := s.EvalEvidence(ctx, "variables.n"); err != nil || got != "3" {
			t.Fatalf("got %q, %v", got, err)
		}
		if len(in) != 2 {
			t.Fatalf("the caller's variables were changed: %v", in)
		}
		in[varResult].(map[string]any)[items] = []any{}
		if got, err := s.EvalEvidence(ctx, "variables.n"); err != nil || got != "3" {
			t.Fatalf("second read: got %q, %v", got, err)
		}
		if got, err := e.Scope(ctx, KindCheckNode, defs, in).EvalEvidence(ctx, "variables.n"); err != nil || got != "0" {
			t.Fatalf("next scope: got %q, %v", got, err)
		}
	})
	t.Run("the limits hold for a variable", func(t *testing.T) {
		big := make([]any, 200)
		for i := range big {
			big[i] = int64(i)
		}
		in := map[string]any{varResult: map[string]any{items: big}, varNode: map[string]any{}}
		slow := variables("x", "result.items.all(x, result.items.exists(y, y == x))")
		_, err := newEngine(t, WithTimeout(10*time.Second), WithCostLimit(1000)).Scope(ctx, KindCheckNode, slow, in).EvalBool(ctx, "variables.x")
		if err == nil || !strings.Contains(err.Error(), "cost limit") {
			t.Fatalf("error = %v, want cost limit exceeded", err)
		}
		_, err = newEngine(t, WithTimeout(time.Microsecond)).Scope(ctx, KindCheckNode, slow, in).EvalBool(ctx, "variables.x")
		if err == nil {
			t.Fatal("a variable that took too long gave a value")
		}
	})
	t.Run("evidence is still cut and redacted", func(t *testing.T) {
		got, err := e.Scope(ctx, KindCheckNode, variables("x", "'token=abc123def'"), vars()).EvalEvidence(ctx, "variables.x")
		if err != nil || got != "token=[REDACTED]" {
			t.Fatalf("got %q, %v", got, err)
		}
	})
}

func TestConcurrentUse(t *testing.T) {
	e := newEngine(t)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			vars := map[string]any{varResult: map[string]any{"ok": i%2 == 0}, varNode: map[string]any{}}
			got, err := e.EvalBool(context.Background(), KindCheckNode, "result.ok", vars)
			if err != nil || got != (i%2 == 0) {
				t.Errorf("goroutine %d: got %v, %v", i, got, err)
			}
		})
	}
	wg.Wait()
}

func TestRedact(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"plain text untouched", "kubelet is not ready: PLEG is not healthy", "kubelet is not ready: PLEG is not healthy"},
		{"jwt", "token eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.c2lnbmF0dXJl rejected",
			"token [REDACTED JWT] rejected"},
		{"bearer", "Authorization: Bearer abcdefgh12345678", "Authorization: Bearer [REDACTED]"},
		{"url credentials", "postgres://app:s3cret@db:5432/app", "postgres://[REDACTED]@db:5432/app"},
		{"password pair", `password: "hunter2", user: bob`, `password: [REDACTED], user: bob`},
		{"secret-named key", "AWS_SECRET_ACCESS_KEY=AKIAxyz next", "AWS_SECRET_ACCESS_KEY=[REDACTED] next"},
		{"json key", `{"apiKey":"abc","n":1}`, `{"apiKey":[REDACTED],"n":1}`},
		{"pem", "cert:\n-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\nok",
			"cert:\n[REDACTED PEM]\nok"},
		{"private key", "-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----", "[REDACTED PEM]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Redact(tt.in); got != tt.want {
				t.Fatalf("Redact(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestTruncate(t *testing.T) {
	short := "short"
	if got := Truncate(short); got != short {
		t.Fatalf("Truncate(%q) = %q", short, got)
	}
	// Multi-byte runes across the cut must not be split.
	long := strings.Repeat("å", MaxEvidenceBytes)
	got := Truncate(long)
	if len(got) > MaxEvidenceBytes {
		t.Fatalf("len = %d, want at most %d", len(got), MaxEvidenceBytes)
	}
	if !utf8.ValidString(got) {
		t.Fatal("truncated string is not valid UTF-8")
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatal("truncated string has no marker")
	}
}
