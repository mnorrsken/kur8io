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

// Package engine compiles and evaluates the CEL expressions in Checks and
// Runbooks. It uses the Kubernetes CEL base environment, so rule authors get
// the same functions as in CRD validation rules, and it bounds every
// evaluation by cost and time.
package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
	"k8s.io/apimachinery/pkg/util/version"
	"k8s.io/apiserver/pkg/cel/environment"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/metrics"
)

// Kind says where an expression is used, which decides the variables it sees.
type Kind int

const (
	// KindCheckKubernetes is faultWhen, an evidence rule or nodeName of a
	// Check with a Kubernetes source. Variables: object, now (timestamp of
	// the run), nodeNames (names of the Nodes that exist), cordonedNodes, infraNamespaces
	// (the infrastructure namespaces, see the Policy), related (lists of
	// related objects by name), involved (the live
	// object an Event is about, with getInvolvedObject; else an empty map).
	KindCheckKubernetes Kind = iota
	// KindCheckNode is faultWhen or an evidence rule of a Check with a Node
	// or Plugin source. Variables: result, node, maintenanceNodes (names of
	// the nodes in maintenance).
	KindCheckNode
	// KindDiagnosis is a Runbook's diagnosis.when. Variables: incident,
	// evidence (map of string to string), expansion (for a claim as
	// target, what ExpandPVC would do: size, cap, withinCap, next,
	// pastCap, past, reason; else an empty map).
	KindDiagnosis
	// KindPrecondition is a Runbook step precondition. Variables: incident,
	// target, targetObject (the live target if it is a Pod or Node, else an
	// empty map), nodeIncidents (the other incidents on the incident's node
	// whose fault is present: name, checkRef, domain, phase).
	KindPrecondition
	// KindCheckEndpoints is faultWhen or an evidence rule of a Check with an
	// Endpoints source. Variables: result, the probe result of one endpoint.
	KindCheckEndpoints
	// KindCheckAggregate is faultWhen, an evidence rule or nodeName of a
	// Check with a Kubernetes source that aggregates. Variables: objects
	// (every matching object), now.
	KindCheckAggregate
	// KindCheckAdmission is faultWhen or an evidence rule of a Check with an
	// Admission source. Variables: result, one failed webhook call.
	KindCheckAdmission
	// KindCheckNetworkPolicy is faultWhen or an evidence rule of a Check with
	// a NetworkPolicy source. Variables: result, one policy that blocks.
	KindCheckNetworkPolicy
	// KindCheckWebhooks is faultWhen or an evidence rule of a Check with a
	// Webhooks source. Variables: result, one webhook Service.
	KindCheckWebhooks
	// KindCheckWorkload is faultWhen or an evidence rule of a Check in Kuratio
	// Workloads. Variables: object, now, related and involved, as for
	// KindCheckKubernetes. It says nothing about the cluster.
	KindCheckWorkload
)

func (k Kind) String() string {
	switch k {
	case KindCheckKubernetes:
		return "check (Kubernetes source)"
	case KindCheckNode:
		return "check (Node source)"
	case KindDiagnosis:
		return "diagnosis"
	case KindPrecondition:
		return "precondition"
	case KindCheckEndpoints:
		return "check (Endpoints source)"
	case KindCheckAggregate:
		return "check (Kubernetes source, aggregate)"
	case KindCheckAdmission:
		return "check (Admission source)"
	case KindCheckNetworkPolicy:
		return "check (NetworkPolicy source)"
	case KindCheckWebhooks:
		return "check (Webhooks source)"
	case KindCheckWorkload:
		return "check (workload)"
	}
	return fmt.Sprintf("Kind(%d)", int(k))
}

var kindVariables = map[Kind][]cel.EnvOption{
	KindCheckKubernetes: {cel.Variable("object", cel.DynType), cel.Variable("now", cel.TimestampType),
		cel.Variable("nodeNames", cel.ListType(cel.StringType)),
		cel.Variable("cordonedNodes", cel.ListType(cel.StringType)),
		cel.Variable("infraNamespaces", cel.ListType(cel.StringType)),
		cel.Variable("related", cel.MapType(cel.StringType, cel.ListType(cel.DynType))),
		cel.Variable("involved", cel.MapType(cel.StringType, cel.DynType))},
	KindCheckNode: {cel.Variable("result", cel.DynType), cel.Variable("node", cel.DynType),
		cel.Variable("maintenanceNodes", cel.ListType(cel.StringType))},
	KindDiagnosis: {
		cel.Variable("incident", cel.DynType),
		cel.Variable("evidence", cel.MapType(cel.StringType, cel.StringType)),
		cel.Variable("expansion", cel.MapType(cel.StringType, cel.DynType)),
	},
	KindPrecondition: {cel.Variable("incident", cel.DynType), cel.Variable("target", cel.DynType),
		cel.Variable("targetObject", cel.DynType), cel.Variable("nodeIncidents", cel.ListType(cel.DynType))},
	KindCheckEndpoints:     {cel.Variable("result", cel.DynType)},
	KindCheckAggregate:     {cel.Variable("objects", cel.ListType(cel.DynType)), cel.Variable("now", cel.TimestampType)},
	KindCheckAdmission:     {cel.Variable("result", cel.DynType)},
	KindCheckNetworkPolicy: {cel.Variable("result", cel.DynType)},
	KindCheckWebhooks:      {cel.Variable("result", cel.DynType)},
	KindCheckWorkload: {cel.Variable("object", cel.DynType), cel.Variable("now", cel.TimestampType),
		cel.Variable("related", cel.MapType(cel.StringType, cel.ListType(cel.DynType))),
		cel.Variable("involved", cel.MapType(cel.StringType, cel.DynType))},
}

const (
	// DefaultCostLimit is the runtime cost limit of one evaluation, the same
	// per-call limit the API server uses for CRD validation rules.
	DefaultCostLimit uint64 = 1_000_000
	// DefaultTimeout bounds one evaluation in wall-clock time.
	DefaultTimeout = 100 * time.Millisecond
	// maxCached bounds the program cache. Expressions come from a bounded set
	// of objects, so the limit is only reached when expressions churn; the
	// cache is then cleared.
	maxCached = 4096
	// maxScoped does the same for the environments of checks with variables.
	// One takes about 80 KiB, and a check has one for each variable.
	maxScoped = 256
)

// Engine compiles and evaluates expressions. It is safe for concurrent use.
type Engine struct {
	envs      map[Kind]*cel.Env
	costLimit uint64
	timeout   time.Duration

	mu    sync.Mutex
	cache map[cacheKey]cel.Program
	// scoped holds the environments of the checks that have variables.
	scoped map[cacheKey]*cel.Env
}

// cacheKey is an expression and what it can see. As the key of an environment
// it has no expr.
type cacheKey struct {
	kind Kind
	// variables are the check's variables, all in one text.
	variables string
	expr      string
}

// Option changes an Engine's limits.
type Option func(*Engine)

// WithCostLimit sets the runtime cost limit of one evaluation.
func WithCostLimit(limit uint64) Option { return func(e *Engine) { e.costLimit = limit } }

// WithTimeout sets the wall-clock limit of one evaluation.
func WithTimeout(d time.Duration) Option { return func(e *Engine) { e.timeout = d } }

// New builds the environments for every Kind.
func New(opts ...Option) (*Engine, error) {
	e := &Engine{
		envs:      make(map[Kind]*cel.Env, len(kindVariables)),
		costLimit: DefaultCostLimit,
		timeout:   DefaultTimeout,
		cache:     make(map[cacheKey]cel.Program),
		scoped:    make(map[cacheKey]*cel.Env),
	}
	for _, o := range opts {
		o(e)
	}
	base := environment.MustBaseEnvSet(environment.DefaultCompatibilityVersion())
	for kind, vars := range kindVariables {
		set, err := base.Extend(environment.VersionedOptions{
			IntroducedVersion: version.MajorMinor(1, 0),
			EnvOptions:        vars,
		})
		if err != nil {
			return nil, fmt.Errorf("building %s environment: %w", kind, err)
		}
		e.envs[kind] = set.NewExpressionsEnv()
	}
	return e, nil
}

// ErrNotBool is returned when a condition does not evaluate to a bool.
var ErrNotBool = errors.New("expression did not evaluate to a bool")

// Compile checks that expr compiles for kind and caches the program. The
// controllers call it to report errors in an object's Ready condition.
func (e *Engine) Compile(kind Kind, expr string) error {
	_, err := e.program(kind, nil, expr)
	return err
}

// CompileWith is Compile for an expression of a Check that has variables. The
// error of a variable is not repeated for each expression: compile a variable
// with those before it.
func (e *Engine) CompileWith(kind Kind, variables []kur8iov1alpha1.CheckVariable, expr string) error {
	_, err := e.program(kind, variables, expr)
	return err
}

// EvalBool evaluates a condition: faultWhen, diagnosis.when or a step
// precondition.
func (e *Engine) EvalBool(ctx context.Context, kind Kind, expr string, vars map[string]any) (bool, error) {
	return e.evalBool(ctx, kind, nil, expr, vars)
}

func (e *Engine) evalBool(ctx context.Context, kind Kind, variables []kur8iov1alpha1.CheckVariable, expr string,
	vars map[string]any) (bool, error) {
	val, err := e.eval(ctx, kind, variables, expr, vars)
	if err != nil {
		return false, err
	}
	b, ok := val.(types.Bool)
	if !ok {
		return false, fmt.Errorf("%w: got %s", ErrNotBool, val.Type().TypeName())
	}
	return bool(b), nil
}

// EvalEvidence evaluates an evidence rule and returns its value as a redacted
// string of at most MaxEvidenceBytes.
func (e *Engine) EvalEvidence(ctx context.Context, kind Kind, expr string, vars map[string]any) (string, error) {
	return e.evalEvidence(ctx, kind, nil, expr, vars)
}

func (e *Engine) evalEvidence(ctx context.Context, kind Kind, variables []kur8iov1alpha1.CheckVariable, expr string,
	vars map[string]any) (string, error) {
	val, err := e.eval(ctx, kind, variables, expr, vars)
	if err != nil {
		return "", err
	}
	return Truncate(Redact(format(val))), nil
}

// Scope evaluates the expressions of one Check about one target. It is for
// one goroutine.
type Scope struct {
	engine    *Engine
	kind      Kind
	variables []kur8iov1alpha1.CheckVariable
	vars      map[string]any
}

// Scope adds the check's variables to vars, which it leaves as it is. A
// variable is evaluated when an expression first reads it, and once: the
// others get the same value, or the same error. It has a cost limit and a
// time limit of its own, and its time also counts for the expression that
// waits for it.
func (e *Engine) Scope(ctx context.Context, kind Kind, variables []kur8iov1alpha1.CheckVariable,
	vars map[string]any) *Scope {
	s := &Scope{engine: e, kind: kind, variables: variables, vars: vars}
	if len(variables) == 0 {
		return s
	}
	s.vars = maps.Clone(vars)
	for i, v := range variables {
		s.vars[variablePrefix+string(v.Name)] = sync.OnceValue(func() ref.Val {
			val, err := e.eval(ctx, kind, variables[:i], string(v.Expression), s.vars)
			if err != nil {
				return types.WrapErr(fmt.Errorf("variable %s: %w", v.Name, err))
			}
			return val
		})
	}
	return s
}

// EvalBool is Engine.EvalBool with the scope's variables.
func (s *Scope) EvalBool(ctx context.Context, expr string) (bool, error) {
	return s.engine.evalBool(ctx, s.kind, s.variables, expr, s.vars)
}

// EvalEvidence is Engine.EvalEvidence with the scope's variables.
func (s *Scope) EvalEvidence(ctx context.Context, expr string) (string, error) {
	return s.engine.evalEvidence(ctx, s.kind, s.variables, expr, s.vars)
}

func (e *Engine) eval(ctx context.Context, kind Kind, variables []kur8iov1alpha1.CheckVariable, expr string,
	vars map[string]any) (ref.Val, error) {
	prg, err := e.program(kind, variables, expr)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	start := time.Now()
	val, _, err := prg.ContextEval(ctx, vars)
	result := "ok"
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		result = "timeout"
	case err != nil:
		result = "error"
	}
	metrics.CELEvaluations.WithLabelValues(kind.label(), result).Observe(time.Since(start).Seconds())
	if err != nil {
		return nil, fmt.Errorf("evaluating %s expression: %w", kind, err)
	}
	return val, nil
}

// label is the kind's metric label value.
func (k Kind) label() string {
	switch k {
	case KindCheckKubernetes:
		return "check_kubernetes"
	case KindCheckNode:
		return "check_node"
	case KindDiagnosis:
		return "diagnosis"
	case KindPrecondition:
		return "precondition"
	case KindCheckEndpoints:
		return "check_endpoints"
	case KindCheckAggregate:
		return "check_aggregate"
	case KindCheckAdmission:
		return "check_admission"
	case KindCheckNetworkPolicy:
		return "check_network_policy"
	case KindCheckWebhooks:
		return "check_webhooks"
	case KindCheckWorkload:
		return "check_workload"
	}
	return "unknown"
}

// variablePrefix is what the name of a check's variable starts with in an
// expression.
const variablePrefix = "variables."

// env is the environment for kind with the check's variables, each of the
// type that its expression has.
func (e *Engine) env(kind Kind, variables []kur8iov1alpha1.CheckVariable) (*cel.Env, error) {
	env, ok := e.envs[kind]
	if !ok {
		return nil, fmt.Errorf("unknown expression kind %d", int(kind))
	}
	if len(variables) == 0 {
		return env, nil
	}
	key := cacheKey{kind: kind, variables: joined(variables)}
	e.mu.Lock()
	scoped, ok := e.scoped[key]
	e.mu.Unlock()
	if ok {
		return scoped, nil
	}

	options := make([]cel.EnvOption, 0, len(variables))
	for i, v := range variables {
		before, err := e.env(kind, variables[:i])
		if err != nil {
			return nil, err
		}
		ast, iss := before.Compile(string(v.Expression))
		if iss.Err() != nil {
			return nil, fmt.Errorf("compiling variable %s: %w", v.Name, iss.Err())
		}
		options = append(options, cel.Variable(variablePrefix+string(v.Name), ast.OutputType()))
	}
	scoped, err := env.Extend(options...)
	if err != nil {
		return nil, fmt.Errorf("building %s environment: %w", kind, err)
	}
	e.mu.Lock()
	if len(e.scoped) >= maxScoped {
		clear(e.scoped)
	}
	e.scoped[key] = scoped
	e.mu.Unlock()
	return scoped, nil
}

// joined is one text for the variables: different ones never give the same,
// because a name has no NUL and each length is there.
func joined(variables []kur8iov1alpha1.CheckVariable) string {
	var b strings.Builder
	for _, v := range variables {
		fmt.Fprintf(&b, "%s\x00%d\x00%s", v.Name, len(v.Expression), v.Expression)
	}
	return b.String()
}

func (e *Engine) program(kind Kind, variables []kur8iov1alpha1.CheckVariable, expr string) (cel.Program, error) {
	key := cacheKey{kind: kind, variables: joined(variables), expr: expr}
	e.mu.Lock()
	prg, ok := e.cache[key]
	e.mu.Unlock()
	if ok {
		return prg, nil
	}

	env, err := e.env(kind, variables)
	if err != nil {
		return nil, err
	}
	ast, iss := env.Compile(expr)
	if iss.Err() != nil {
		return nil, fmt.Errorf("compiling %s expression: %w", kind, iss.Err())
	}
	prg, err = env.Program(ast,
		cel.CostLimit(e.costLimit),
		cel.InterruptCheckFrequency(100),
	)
	if err != nil {
		return nil, fmt.Errorf("building %s program: %w", kind, err)
	}

	e.mu.Lock()
	if len(e.cache) >= maxCached {
		clear(e.cache)
	}
	e.cache[key] = prg
	e.mu.Unlock()
	return prg, nil
}

// format renders a CEL value for evidence. Strings are used as they are;
// everything else goes through its native Go value.
func format(val ref.Val) string {
	if s, ok := val.(types.String); ok {
		return string(s)
	}
	if val == types.NullValue {
		return ""
	}
	return fmt.Sprint(val.Value())
}
