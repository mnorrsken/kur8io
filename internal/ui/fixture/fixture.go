// Package fixture serves a small made-up cluster from memory, for fixture
// mode (-fixture) and tests.
package fixture

import (
	"context"
	_ "embed"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"

	"github.com/mnorrsken/kur8io/internal/ui/kube"
	"github.com/mnorrsken/kur8io/internal/ui/model"
)

//go:embed cluster.yaml
var clusterYAML string

// Anchor is the "now" the fixture times are written against.
var Anchor = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

var resources = map[string]string{
	"Check": model.Checks, "Runbook": model.Runbooks, "Incident": model.Incidents,
	"Remediation": model.Remediations, "Policy": model.Policies, "IncidentGroup": model.Groups,
	"NodeCheckReport": model.Reports,
}

// Source implements the API backend over the fixture objects.
type Source struct {
	// OnChange is called after an approval or an edit, if set.
	OnChange func()

	now      time.Time
	mu       sync.RWMutex
	objs     map[string][]map[string]any
	events   map[string][]model.Event     // by involved object UID
	approved map[string]*model.ApprovedBy // by namespace/name of the remediation
	// users is set in the fixture of Kuratio Workloads.
	users map[string]rights
}

// New loads the fixture with its times moved so that Anchor becomes now.
func New(now time.Time) (*Source, error) { return load(clusterYAML, now) }

func load(docs string, now time.Time) (*Source, error) {
	s := &Source{now: now, objs: map[string][]map[string]any{}, events: map[string][]model.Event{}, approved: map[string]*model.ApprovedBy{}}
	shift := now.Sub(Anchor)
	for i, doc := range regexp.MustCompile(`(?m)^---\s*$`).Split(docs, -1) {
		if strings.TrimSpace(doc) == "" {
			continue
		}
		var o map[string]any
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			return nil, fmt.Errorf("parsing fixture document %d: %w", i, err)
		}
		if o == nil {
			continue
		}
		o = shiftTimes(o, shift).(map[string]any)
		kind, _ := o["kind"].(string)
		if kind == "Event" {
			b, err := yaml.Marshal(o)
			if err != nil {
				return nil, fmt.Errorf("encoding fixture event: %w", err)
			}
			var e corev1.Event
			if err := yaml.Unmarshal(b, &e); err != nil {
				return nil, fmt.Errorf("decoding fixture event: %w", err)
			}
			uid := string(e.InvolvedObject.UID)
			s.events[uid] = append(s.events[uid], kube.ToEvent(&e))
			continue
		}
		res, ok := resources[strings.TrimPrefix(strings.TrimPrefix(kind, "Kuratio"), "App")]
		if !ok {
			return nil, fmt.Errorf("fixture document %d: unknown kind %q", i, kind)
		}
		if by := kube.ApprovalSetBy(o); by != nil {
			s.approved[key(o)] = by
		}
		kube.TrimObject(o)
		s.objs[res] = append(s.objs[res], o)
	}
	for _, ev := range s.events {
		slices.SortStableFunc(ev, func(a, b model.Event) int { return b.Time.Compare(a.Time) })
	}
	return s, nil
}

// shiftTimes moves every RFC 3339 time string by d.
func shiftTimes(v any, d time.Duration) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = shiftTimes(e, d)
		}
	case []any:
		for i, e := range x {
			x[i] = shiftTimes(e, d)
		}
	case string:
		if len(x) >= 20 && x[4] == '-' && x[10] == 'T' {
			if t, err := time.Parse(time.RFC3339, x); err == nil {
				return t.Add(d).UTC().Format(time.RFC3339)
			}
		}
	}
	return v
}

// Now is when the fixture was loaded: its reports do not get old.
func (s *Source) Now() time.Time { return s.now }

// List returns the fixture objects of a resource.
func (s *Source) List(resource string) []map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.objs[resource])
}

func name(o map[string]any) string {
	md, _ := o["metadata"].(map[string]any)
	n, _ := md["name"].(string)
	return n
}

// key is an object's namespace, which is empty in the cluster version, and name.
func key(o map[string]any) string {
	md, _ := o["metadata"].(map[string]any)
	ns, _ := md["namespace"].(string)
	return ns + "/" + name(o)
}

// User is who the fixture says is signed in.
const User = "jane@example.com"

// Token stands in for the login: fixture mode has none.
func Token(*http.Request) (string, error) { return "fixture", nil }

// Access lets everybody do everything in the made-up cluster. In that of Kuratio
// Workloads it depends on the user.
func (s *Source) Access(_ context.Context, token string, ask model.Ask) (model.Access, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.users != nil {
		return model.Access{User: token, Allowed: s.users[token].may(ask.Verb, ask.Namespace)}, nil
	}
	return model.Access{User: User, Allowed: true}, nil
}

// Approve sets the approval in memory. No Kuratio acts on it.
func (s *Source) Approve(_ context.Context, _ string, d model.Decision) error {
	s.mu.Lock()
	for i, o := range s.objs[model.Remediations] {
		if key(o) != d.Namespace+"/"+d.Name {
			continue
		}
		// Readers hold the old maps, so change copies.
		o = maps.Clone(o)
		spec, _ := o["spec"].(map[string]any)
		spec = maps.Clone(spec)
		spec["approval"] = d.Approval
		o["spec"] = spec
		s.objs[model.Remediations][i] = o
		now := time.Now()
		s.approved[key(o)] = &model.ApprovedBy{User: d.User, Program: "kur8io-ui", Time: &now}
	}
	s.mu.Unlock()
	if s.OnChange != nil {
		s.OnChange()
	}
	return nil
}

// ApprovedBy returns who set the approval of a remediation.
func (s *Source) ApprovedBy(_ context.Context, namespace, name string) (*model.ApprovedBy, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.approved[namespace+"/"+name], nil
}

// Synced is always true.
func (s *Source) Synced() bool { return true }

// Installed is always true.
func (s *Source) Installed() bool { return true }

// Events returns the fixture events about an object.
func (s *Source) Events(_ context.Context, uid string) ([]model.Event, error) {
	return s.events[uid], nil
}
