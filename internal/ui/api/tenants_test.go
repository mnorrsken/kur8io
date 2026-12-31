package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mnorrsken/kur8io/internal/ui/auth"
	"github.com/mnorrsken/kur8io/internal/ui/fixture"
	"github.com/mnorrsken/kur8io/internal/ui/model"
)

const userHeader = "Test-User"

// userOf is the login of these tests: the user's name in a header is the token.
func userOf(r *http.Request) (string, error) {
	if u := r.Header.Get(userHeader); u != "" {
		return u, nil
	}
	return "", auth.ErrSignIn
}

type tenantServer struct {
	http.Handler
	api *Server
	src *fixture.Source
}

func newTenantServer(t *testing.T, wrap func(Reader) Reader) tenantServer {
	t.Helper()
	src, err := fixture.NewWorkloads(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	idx := model.NewTenantIndex(src, fixture.WorkloadsNamespace)
	src.OnChange = idx.Invalidate
	var r Reader = src
	if wrap != nil {
		r = wrap(src)
	}
	s := New(idx, src, NewHub(idx.Generation, time.Second), true)
	s.EnableTenants(userOf, r, src)
	mux := http.NewServeMux()
	s.Register(mux)
	return tenantServer{mux, s, src}
}

func (s tenantServer) get(user, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	if user != "" {
		r.Header.Set(userHeader, user)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func into[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if err := json.NewDecoder(w.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// namesOf are the namespaces of the fixture, and the names of what is in them.
var namesOf = map[string][]string{
	"shop":        {"shop", "web-5f6b8", "cart-6d8f4", "api-7c9d5"},
	"billing":     {"billing", "invoice", "api-59b7c"},
	"search":      {"search", "indexer"},
	"legacy":      {"legacy", "old-1"},
	"kube-system": {"kube-system", "proxy"},
}

var tenantUsers = []struct {
	user string
	sees []string
}{
	{fixture.Anna, []string{"shop"}},
	{fixture.Bo, []string{"billing", "shop"}},
	{fixture.Root, []string{"billing", "search", "shop"}},
	{fixture.Eve, nil},
}

// Each user gets the namespaces they may read in one list, and no answer has a
// word of another one, whatever they ask for.
func TestTenantsSeeTheirOwn(t *testing.T) {
	s := newTenantServer(t, nil)
	paths := []string{"overview", "overview?namespace=shop&namespace=billing&namespace=search&namespace=legacy", "incidents", "remediations",
		"checks", "runbooks", "policies", "catalog", "checks/workload-crash-loop", "checks/workload-rollout-stuck", "checks/workload-pod-not-ready",
		"runbooks/workload-restart-not-ready-pod"}
	for _, u := range tenantUsers {
		for _, p := range paths {
			w := s.get(u.user, "/api/v1/"+p)
			if w.Code != 200 {
				t.Errorf("%s %s: %d %s", u.user, p, w.Code, w.Body)
			}
			for ns, names := range namesOf {
				if slices.Contains(u.sees, ns) {
					continue
				}
				for _, n := range names {
					if strings.Contains(w.Body.String(), n) {
						t.Errorf("%s %s names %q of namespace %s", u.user, p, n, ns)
					}
				}
			}
		}

		rows := into[[]model.IncidentRow](t, s.get(u.user, "/api/v1/incidents"))
		var got []string
		for _, r := range rows {
			got = append(got, r.Namespace)
		}
		slices.Sort(got)
		if got = slices.Compact(got); !slices.Equal(got, u.sees) {
			t.Errorf("%s sees incidents of %v, want %v", u.user, got, u.sees)
		}
	}
}

// The lists are sorted over all namespaces, not one namespace after the other.
func TestTenantsJoinedLists(t *testing.T) {
	s := newTenantServer(t, nil)
	var got []string
	for _, r := range into[[]model.IncidentRow](t, s.get(fixture.Bo, "/api/v1/incidents")) {
		got = append(got, r.Namespace+"/"+r.Name)
	}
	want := []string{"billing/workload-crash-loop-api-3f1", "shop/workload-crash-loop-api-3f1",
		"shop/workload-pod-not-ready-web-a10", "billing/workload-pod-not-ready-invoice-c42", "shop/workload-pod-not-ready-cart-77c"}
	if !slices.Equal(got, want) {
		t.Errorf("incidents = %v\nwant %v", got, want)
	}

	type overview struct {
		model.Overview
		AllNamespaces []string `json:"allNamespaces"`
	}
	o := into[overview](t, s.get(fixture.Bo, "/api/v1/overview"))
	if o.Counts.Open != 4 || o.Counts.Incidents != 5 || o.Counts.Critical != 2 || len(o.AwaitingApproval) != 1 || len(o.Held) != 1 ||
		o.Counts.Checks != 3 || len(o.Namespaces) != 2 || len(o.Recent) != 1 {
		t.Errorf("overview = %+v", o)
	}
	if b := o.Namespaces[0]; b.Name != "billing" || b.Mode != "suggest" || b.CanRepair == nil || b.CanRepair.Status != "False" || b.Open != 2 {
		// The team asks for enforce; the platform allows suggest.
		t.Errorf("billing = %+v", b)
	}
	o = into[overview](t, s.get(fixture.Bo, "/api/v1/overview?namespace=shop"))
	if o.Counts.Open != 2 || len(o.Namespaces) != 1 || !slices.Equal(o.AllNamespaces, []string{"billing", "shop"}) {
		t.Errorf("filtered overview = %+v", o)
	}

	c := into[Detail](t, s.get(fixture.Root, "/api/v1/checks/workload-crash-loop"))
	if len(c.Incidents) != 2 || c.Check.OpenIncidents != 2 || len(c.Namespaces) != 3 || c.Mode != "" {
		t.Errorf("shared check = %+v", c)
	}
	rb := into[Detail](t, s.get(fixture.Anna, "/api/v1/runbooks/workload-restart-not-ready-pod"))
	if rb.Runbook.Next.Next != "Approval" || rb.Mode != "suggest" || len(rb.Remediations) != 2 {
		t.Errorf("shared runbook for one team = %+v", rb.Runbook)
	}
	rb = into[Detail](t, s.get(fixture.Root, "/api/v1/runbooks/workload-restart-not-ready-pod"))
	if rb.Runbook.Next.Next != model.NextVaries || len(rb.Namespaces) != 3 || rb.Namespaces[1].Next.Next != "Record" {
		t.Errorf("shared runbook for all = %+v, %+v", rb.Runbook, rb.Namespaces)
	}
}

// A page of a namespace that the user may not see looks the same as one of a
// namespace, or an object, that does not exist.
func TestTenantsHidden(t *testing.T) {
	s := newTenantServer(t, nil)
	for _, tt := range []struct{ hidden, missing string }{
		{"ns/billing/incidents/workload-crash-loop-api-3f1", "ns/nowhere/incidents/workload-crash-loop-api-3f1"},
		{"ns/legacy/incidents/workload-crash-loop-old-111", "ns/shop/incidents/nope"},
		{"ns/kube-system/incidents/workload-crash-loop-proxy-222", "ns/shop/incidents/nope"},
		{"ns/billing/remediations/workload-pod-not-ready-invoice-c42-1", "ns/nowhere/remediations/nope"},
		{"ns/billing/policies/default", "ns/nowhere/policies/default"},
		{"ns/kur8io-workloads/policies/platform", "ns/nowhere/policies/platform"},
	} {
		h, m := s.get(fixture.Anna, "/api/v1/"+tt.hidden), s.get(fixture.Anna, "/api/v1/"+tt.missing)
		if h.Code != 404 || m.Code != 404 || h.Body.String() != m.Body.String() {
			t.Errorf("%s: %d %s; missing: %d %s", tt.hidden, h.Code, h.Body, m.Code, m.Body)
		}
	}
	// The cluster version's pages are not there at all.
	for _, p := range []string{"nodes", "groups", "incidents/workload-crash-loop-api-3f1", "policies/cluster",
		"schemas/checks", "me/edit/policies/default"} {
		if w := s.get(fixture.Root, "/api/v1/"+p); w.Code != 404 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

func TestTenantDetails(t *testing.T) {
	s := newTenantServer(t, nil)
	i := into[Detail](t, s.get(fixture.Bo, "/api/v1/ns/billing/incidents/workload-crash-loop-api-3f1"))
	if len(i.Events) != 1 || !strings.Contains(i.Events[0].Message, "api-59b7c") || i.Mode != "suggest" || i.Check == nil ||
		i.CheckDescription == "" {
		t.Errorf("incident of billing = %+v", i)
	}
	p := into[Detail](t, s.get(fixture.Root, "/api/v1/ns/search/policies/default"))
	if !p.Paused || len(p.Domains) != 1 || p.Domains[0].Mode != "observe" {
		t.Errorf("policy of search = %+v", p)
	}
}

// The list of Policies is the list of namespaces that Kuratio looks at, of those
// that the user may see.
func TestTenantPolicies(t *testing.T) {
	s := newTenantServer(t, nil)
	for _, u := range tenantUsers {
		w := s.get(u.user, "/api/v1/policies")
		got := []string{}
		for _, r := range into[[]model.PolicyRow](t, w) {
			got = append(got, r.Name)
		}
		if !slices.Equal(got, u.sees) {
			t.Errorf("%s sees the Policies of %v, want %v", u.user, got, u.sees)
		}
		if strings.Contains(w.Body.String(), "null") {
			t.Errorf("%s: a list is null, which the page cannot loop over", u.user)
		}
	}
	rows := into[[]model.PolicyRow](t, s.get(fixture.Root, "/api/v1/policies"))
	billing, search := rows[0], rows[1]
	// The team asks for enforce; the platform allows suggest.
	if billing.Asked != "enforce" || billing.Mode != "suggest" || billing.CanRepair == nil || billing.CanRepair.Status != "False" ||
		billing.Ready == nil || billing.Ready.Status != "True" || billing.MaxActionsPerHour != 6 ||
		!slices.Equal(billing.Windows, []string{"nightly"}) || billing.Created.IsZero() || billing.Open != 2 {
		t.Errorf("billing = %+v", billing)
	}
	if !search.Paused || search.Mode != "observe" {
		t.Errorf("search = %+v", search)
	}
}

// The catalog has what Kuratio Workloads can do, not what Kuratio for the cluster
// can, and names the shared rules.
func TestTenantCatalog(t *testing.T) {
	s := newTenantServer(t, nil)
	c := into[model.Catalog](t, s.get(fixture.Eve, "/api/v1/catalog"))
	if len(c.Entries) != 2 || len(c.Expressions) != 3 {
		t.Fatalf("catalog = %+v", c)
	}
	source, action := c.Entries[0], c.Entries[1]
	if source.Name != "Kubernetes" || !source.Known || len(source.Checks) != 3 || source.Runbooks == nil {
		t.Errorf("source = %+v", source)
	}
	if action.Name != "RestartPod" || !action.Known || len(action.Params) != 0 ||
		!slices.Equal(action.Runbooks, []string{"workload-restart-not-ready-pod"}) {
		t.Errorf("action = %+v", action)
	}
}

func TestTenantApproval(t *testing.T) {
	const path = "ns/shop/remediations/workload-pod-not-ready-web-a10-1"
	body := `{"approval":"Approved","uid":"rem-shop-web"}`
	post := func(s tenantServer, user, path string) int {
		r := httptest.NewRequest("POST", "/api/v1/me/"+path+"/approval", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(userHeader, user)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Code
	}
	s := newTenantServer(t, nil)
	for _, tt := range []struct {
		user, path string
		want       int
	}{
		{fixture.Bo, path, 403},  // only view in shop
		{fixture.Eve, path, 404}, // not even that
		{fixture.Anna, strings.Replace(path, "shop", "billing", 1), 404},
		{fixture.Anna, path, 204},
		{fixture.Anna, path, 409}, // answered
	} {
		if got := post(s, tt.user, tt.path); got != tt.want {
			t.Errorf("%s %s: %d, want %d", tt.user, tt.path, got, tt.want)
		}
	}
	d := into[RemediationDetail](t, s.get(fixture.Bo, "/api/v1/"+path))
	if d.ApprovedBy == nil || d.ApprovedBy.User != fixture.Anna {
		t.Errorf("approved by %+v", d.ApprovedBy)
	}
	st := into[UserState](t, s.get(fixture.Bo, "/api/v1/me/"+path+"/approval"))
	if st.State != "denied" || st.User != fixture.Bo {
		t.Errorf("state = %+v", st)
	}
}

// Without a login that Kubernetes accepts nothing is shown, and the page does not
// start a login by itself, as it does after a 401.
func TestTenantsNeedALogin(t *testing.T) {
	s := newTenantServer(t, nil)
	for _, user := range []string{"", "nobody@example.com"} {
		for _, p := range []string{"overview", "incidents", "remediations", "checks", "runbooks", "policies", "catalog", "checks/workload-crash-loop",
			"runbooks/workload-restart-not-ready-pod", "ns/shop/incidents/workload-crash-loop-api-3f1", "ns/shop/policies/default"} {
			w := s.get(user, "/api/v1/"+p)
			if w.Code != 403 || !strings.Contains(w.Body.String(), `"signin":true`) || strings.Contains(w.Body.String(), "crash") {
				t.Errorf("user %q, %s: %d %s", user, p, w.Code, w.Body)
			}
		}
	}
}

// countingReader counts the questions, and can fail.
type countingReader struct {
	Reader
	asked atomic.Int32
	fail  atomic.Pointer[string]
}

func (c *countingReader) MayRead(ctx context.Context, token, ns string) (bool, error) {
	c.asked.Add(1)
	if f := c.fail.Load(); f != nil && *f == ns {
		return false, errors.New("timeout")
	}
	return c.Reader.MayRead(ctx, token, ns)
}

// Answers are kept for a minute, per user, and then asked again.
func TestTenantsForget(t *testing.T) {
	var c *countingReader
	s := newTenantServer(t, func(r Reader) Reader { c = &countingReader{Reader: r}; return c })
	now := time.Now()
	s.api.tenants.now = func() time.Time { return now }
	seen := func(user string) int { return len(into[[]model.IncidentRow](t, s.get(user, "/api/v1/incidents"))) }

	if n := seen(fixture.Bo); n != 5 || c.asked.Load() != 4 {
		t.Errorf("%d incidents after %d questions, want 5 after 4 (all, and three namespaces)", n, c.asked.Load())
	}
	s.src.SetRole(fixture.Bo, "billing", "")
	now = now.Add(grantTTL - time.Second)
	if n := seen(fixture.Bo); n != 5 || c.asked.Load() != 4 {
		t.Errorf("%d incidents after %d questions within the minute", n, c.asked.Load())
	}
	if n := seen(fixture.Anna); n != 3 {
		t.Errorf("anna got %d incidents: another user's answers", n)
	}
	now = now.Add(time.Second)
	if n := seen(fixture.Bo); n != 3 {
		t.Errorf("%d incidents after access was lost, want 3", n)
	}
	now = now.Add(grantTTL)
	c.asked.Store(0)
	if n := seen(fixture.Root); n != 6 || c.asked.Load() != 1 || len(s.api.tenants.users) != 1 {
		t.Errorf("admin: %d incidents, %d questions, %d users kept", n, c.asked.Load(), len(s.api.tenants.users))
	}
}

// When a question has no answer, the list is not shown as if it were complete,
// and the failure is not kept.
func TestTenantsAskingFails(t *testing.T) {
	var c *countingReader
	s := newTenantServer(t, func(r Reader) Reader { c = &countingReader{Reader: r}; return c })
	for _, ns := range []string{"", "shop"} {
		c.fail.Store(&ns)
		if w := s.get(fixture.Bo, "/api/v1/incidents"); w.Code != 502 {
			t.Errorf("failing for %q: %d %s", ns, w.Code, w.Body)
		}
	}
	c.fail.Store(nil)
	if w := s.get(fixture.Bo, "/api/v1/incidents"); w.Code != 200 {
		t.Errorf("after the failure: %d %s", w.Code, w.Body)
	}
}
