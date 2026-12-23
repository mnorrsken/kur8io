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
	"sync"
	"time"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
	"k8s.io/apimachinery/pkg/util/version"
	"k8s.io/apiserver/pkg/cel/environment"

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
)

// Engine compiles and evaluates expressions. It is safe for concurrent use.
type Engine struct {
	envs      map[Kind]*cel.Env
	costLimit uint64
	timeout   time.Duration

	mu    sync.Mutex
	cache map[cacheKey]cel.Program
}

type cacheKey struct {
	kind Kind
	expr string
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
	_, err := e.program(kind, expr)
	return err
}

// EvalBool evaluates a condition: faultWhen, diagnosis.when or a step
// precondition.
func (e *Engine) EvalBool(ctx context.Context, kind Kind, expr string, vars map[string]any) (bool, error) {
	val, err := e.eval(ctx, kind, expr, vars)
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
	val, err := e.eval(ctx, kind, expr, vars)
	if err != nil {
		return "", err
	}
	return Truncate(Redact(format(val))), nil
}

func (e *Engine) eval(ctx context.Context, kind Kind, expr string, vars map[string]any) (ref.Val, error) {
	prg, err := e.program(kind, expr)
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
	}
	return "unknown"
}

func (e *Engine) program(kind Kind, expr string) (cel.Program, error) {
	key := cacheKey{kind, expr}
	e.mu.Lock()
	prg, ok := e.cache[key]
	e.mu.Unlock()
	if ok {
		return prg, nil
	}

	env, ok := e.envs[kind]
	if !ok {
		return nil, fmt.Errorf("unknown expression kind %d", int(kind))
	}
	ast, iss := env.Compile(expr)
	if iss.Err() != nil {
		return nil, fmt.Errorf("compiling %s expression: %w", kind, iss.Err())
	}
	prg, err := env.Program(ast,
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
