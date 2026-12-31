package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mnorrsken/kur8io/internal/ui/fixture"
	"github.com/mnorrsken/kur8io/internal/ui/model"
)

// failingEvents is the fixture with an Events call that fails, as when
// RBAC does not allow listing Events.
type failingEvents struct{ *fixture.Source }

func (failingEvents) Events(context.Context, string) ([]model.Event, error) {
	return nil, errors.New("events is forbidden")
}

func newTestServer(t *testing.T, wrap func(*fixture.Source) Backend) *httptest.Server {
	t.Helper()
	src, err := fixture.New(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var b Backend = src
	if wrap != nil {
		b = wrap(src)
	}
	idx := model.NewIndex(b)
	mux := http.NewServeMux()
	New(idx, b, NewHub(idx.Generation, 10*time.Millisecond), true).Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func get(t *testing.T, srv *httptest.Server, path string, out any) int {
	t.Helper()
	res, err := http.Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if out != nil && res.StatusCode == http.StatusOK {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			t.Fatalf("decoding %s: %v", path, err)
		}
	}
	return res.StatusCode
}

func TestStatusCodes(t *testing.T) {
	srv := newTestServer(t, nil)
	tests := []struct {
		path string
		code int
	}{
		{"/healthz", 200},
		{"/readyz", 200},
		{"/api/v1/version", 200},
		{"/api/v1/overview", 200},
		{"/api/v1/incidents", 200},
		{"/api/v1/incidents/kubelet-worker-2-a91", 200},
		{"/api/v1/incidents/nope", 404},
		{"/api/v1/groups", 200},
		{"/api/v1/groups/20260101-115500-a91c03f2", 200},
		{"/api/v1/groups/nope", 404},
		{"/api/v1/remediations", 200},
		{"/api/v1/remediations/etcd-cp-2-c47-1", 200},
		{"/api/v1/remediations/nope", 404},
		{"/api/v1/nodes", 200},
		{"/api/v1/nodes/worker-2", 200},
		{"/api/v1/nodes/nope", 404},
		{"/api/v1/checks", 200},
		{"/api/v1/checks/kubelet-healthz", 200},
		{"/api/v1/checks/nope", 404},
		{"/api/v1/runbooks", 200},
		{"/api/v1/runbooks/restart-kubelet", 200},
		{"/api/v1/runbooks/nope", 404},
		{"/api/v1/policies/cluster", 200},
		{"/api/v1/policies/nope", 404},
		{"/api/v1/catalog", 200},
		{"/api/v1/nothing", 404},
	}
	for _, tt := range tests {
		if code := get(t, srv, tt.path, nil); code != tt.code {
			t.Errorf("GET %s = %d, want %d", tt.path, code, tt.code)
		}
	}
}

func TestIncidentDetail(t *testing.T) {
	srv := newTestServer(t, nil)
	var d Detail
	get(t, srv, "/api/v1/incidents/kubelet-worker-2-a91", &d)
	if d.Check == nil || d.Check.Name != "kubelet-healthz" {
		t.Errorf("check = %+v", d.Check)
	}
	if d.Runbook == nil || d.Runbook.Name != "restart-kubelet" {
		t.Errorf("runbook = %+v", d.Runbook)
	}
	if len(d.Remediations) != 1 || d.Mode != "enforce" || d.ModeSource != "status" {
		t.Errorf("remediations = %+v, mode = %s/%s", d.Remediations, d.Mode, d.ModeSource)
	}
	if len(d.Events) != 2 || d.EventsError != "" {
		t.Errorf("events = %+v, %q", d.Events, d.EventsError)
	}
	if !strings.Contains(d.YAML, "kind: KuratioIncident") {
		t.Errorf("yaml = %q", d.YAML)
	}
	if !strings.HasPrefix(d.CheckDescription, "The kubelet on this node") {
		t.Errorf("what is wrong = %q", d.CheckDescription)
	}
}

func TestGroups(t *testing.T) {
	srv := newTestServer(t, nil)
	var rows []model.GroupRow
	get(t, srv, "/api/v1/groups", &rows)
	if len(rows) != 2 || rows[0].Name != "20260101-115500-a91c03f2" || rows[0].Ongoing != 2 || rows[1].End == nil {
		t.Errorf("groups = %+v", rows)
	}
	var g, in, alone Detail
	get(t, srv, "/api/v1/groups/20260101-115500-a91c03f2", &g)
	if g.Group == nil || g.Group.Count != 3 || len(g.Members) != 3 || !strings.Contains(g.YAML, "kind: KuratioIncidentGroup") {
		t.Errorf("group = %+v, members = %+v", g.Group, g.Members)
	}
	get(t, srv, "/api/v1/incidents/kubelet-worker-2-a91", &in)
	if in.Group == nil || in.Group.Name != "20260101-115500-a91c03f2" {
		t.Errorf("group of the incident = %+v", in.Group)
	}
	get(t, srv, "/api/v1/incidents/etcd-cp-2-c47", &alone)
	if alone.Group != nil {
		t.Errorf("incident that is alone: group = %+v", alone.Group)
	}
}

func TestNodes(t *testing.T) {
	srv := newTestServer(t, nil)
	var rows []model.NodeRow
	get(t, srv, "/api/v1/nodes", &rows)
	if len(rows) != 7 || rows[0].Name != "worker-3" || !rows[0].Stale || rows[1].Name != "cp-2" || rows[1].Stale {
		t.Errorf("nodes = %+v", rows)
	}
	var n, c Detail
	get(t, srv, "/api/v1/nodes/worker-2", &n)
	if n.Node == nil || n.Node.Faults != 1 || len(n.Results) != 2 || n.Results[0].Check != "kubelet-healthz" ||
		len(n.Incidents) != 1 || !strings.Contains(n.YAML, "kind: KuratioNodeCheckReport") {
		t.Errorf("node = %+v, results = %+v, incidents = %+v", n.Node, n.Results, n.Incidents)
	}
	get(t, srv, "/api/v1/checks/kubelet-healthz", &c)
	if c.Check == nil || c.Check.Nodes == nil || c.Check.Nodes.Faults != 2 || c.Check.LastResult != "Fault" || len(c.Results) != 7 {
		t.Errorf("check = %+v, results = %+v", c.Check, c.Results)
	}
}

func TestIncidentMaintenance(t *testing.T) {
	srv := newTestServer(t, nil)
	var held, other Detail
	get(t, srv, "/api/v1/incidents/kubelet-worker-4-d08", &held)
	if held.Maintenance == nil || held.Maintenance.Reason != "Settling" || held.Maintenance.UntilTime == nil {
		t.Errorf("maintenance = %+v", held.Maintenance)
	}
	get(t, srv, "/api/v1/incidents/pvc-shop-data-0-e55", &other)
	if other.Maintenance != nil {
		t.Errorf("incident without a node: maintenance = %+v", other.Maintenance)
	}
}

func TestRemediationDetail(t *testing.T) {
	srv := newTestServer(t, nil)
	var d RemediationDetail
	get(t, srv, "/api/v1/remediations/etcd-cp-2-c47-1", &d)
	if d.RunbookObject == nil || d.Runbook == nil || d.Incident == nil {
		t.Fatalf("links missing: %+v", d)
	}
	if d.RunbookChanged {
		t.Error("runbook generation matches, want not changed")
	}
	if spec, _ := d.RunbookObject["spec"].(map[string]any); spec["description"] == nil || d.CheckDescription == "" {
		t.Errorf("no description of the check (%q) or the runbook", d.CheckDescription)
	}
	if d.Blocked != model.BlockedApproval {
		t.Errorf("blocked = %q", d.Blocked)
	}
	if d.Mode != "suggest" {
		t.Errorf("mode = %s", d.Mode)
	}
	if len(d.Incidents) != 1 || d.Incidents[0].Name != "etcd-no-leader-cp-2-9d2" {
		t.Errorf("incidents that share it = %+v", d.Incidents)
	}
}

func TestEventsErrorStillAnswers(t *testing.T) {
	srv := newTestServer(t, func(s *fixture.Source) Backend { return failingEvents{s} })
	var d Detail
	if code := get(t, srv, "/api/v1/checks/csi-node-ready", &d); code != 200 {
		t.Fatalf("code = %d", code)
	}
	if d.EventsError == "" || d.Events == nil || len(d.Events) != 0 {
		t.Errorf("events = %v, error = %q", d.Events, d.EventsError)
	}
}

func TestStreamSaysHello(t *testing.T) {
	srv := newTestServer(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/stream", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	sc := bufio.NewScanner(res.Body)
	for sc.Scan() {
		if sc.Text() == "event: hello" {
			return
		}
	}
	t.Fatal("no hello event")
}
