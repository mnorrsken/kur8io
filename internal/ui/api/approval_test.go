package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/mnorrsken/kur8io/internal/ui/auth"
	"github.com/mnorrsken/kur8io/internal/ui/fixture"
	"github.com/mnorrsken/kur8io/internal/ui/model"
)

// The fixture's remediation that waits for approval.
const (
	waiting    = "/api/v1/remediations/etcd-cp-2-c47-1"
	waitingUID = "rem-etcd"
)

type fakeApprover struct {
	access     model.Access
	accessErr  error
	approveErr error
	got        []model.Decision
	token      string
}

func (f *fakeApprover) Access(context.Context, string, model.Ask) (model.Access, error) {
	return f.access, f.accessErr
}

func (f *fakeApprover) Approve(_ context.Context, token string, d model.Decision) error {
	f.token = token
	f.got = append(f.got, d)
	return f.approveErr
}

func approvalServer(t *testing.T, token func(*http.Request) (string, error), a Approver) http.Handler {
	t.Helper()
	src, err := fixture.New(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	idx := model.NewIndex(src)
	mux := http.NewServeMux()
	s := New(idx, src, NewHub(idx.Generation, time.Second), false)
	s.Register(mux)
	if a != nil {
		s.EnableApprovals(token, a)
	}
	return mux
}

func userToken(*http.Request) (string, error) { return "user-token", nil }

// approvalOf returns where a remediation is answered.
func approvalOf(remediation string) string {
	return strings.Replace(remediation, "/api/v1/", auth.TokenPath, 1) + "/approval"
}

func answer(h http.Handler, path, body string, header ...string) *httptest.ResponseRecorder {
	return send(h, approvalOf(path), body, header...)
}

func send(h http.Handler, path, body string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestApprove(t *testing.T) {
	for _, approval := range []string{"Approved", "Rejected"} {
		f := &fakeApprover{access: model.Access{User: "jane", Allowed: true}}
		w := answer(approvalServer(t, userToken, f), waiting, `{"approval":"`+approval+`","uid":"`+waitingUID+`"}`,
			"Sec-Fetch-Site", "same-origin")
		want := model.Decision{Name: "etcd-cp-2-c47-1", UID: waitingUID, Approval: approval, User: "jane"}
		if w.Code != http.StatusNoContent || len(f.got) != 1 || f.got[0] != want || f.token != "user-token" {
			t.Errorf("%s: %d %s, got %+v with token %q", approval, w.Code, w.Body, f.got, f.token)
		}
	}
}

// Nothing may reach the cluster in these cases.
func TestApproveRefuses(t *testing.T) {
	good := `{"approval":"Approved","uid":"` + waitingUID + `"}`
	ok := model.Access{User: "jane", Allowed: true}
	unauthorized := apierrors.NewUnauthorized("no")
	signIn := func(*http.Request) (string, error) { return "", auth.ErrSignIn }
	tests := []struct {
		name   string
		token  func(*http.Request) (string, error)
		f      fakeApprover
		path   string
		body   string
		header []string
		want   int
	}{
		{"other site", userToken, fakeApprover{access: ok}, waiting, good, []string{"Sec-Fetch-Site", "cross-site"}, 403},
		{"sibling site", userToken, fakeApprover{access: ok}, waiting, good, []string{"Sec-Fetch-Site", "same-site"}, 403},
		{"other origin", userToken, fakeApprover{access: ok}, waiting, good, []string{"Origin", "https://evil.example"}, 403},
		{"plain form", userToken, fakeApprover{access: ok}, waiting, good, []string{"Content-Type", "text/plain"}, 415},
		{"unknown answer", userToken, fakeApprover{access: ok}, waiting, `{"approval":"approved","uid":"rem-etcd"}`, nil, 400},
		{"empty answer", userToken, fakeApprover{access: ok}, waiting, `{"approval":"","uid":"rem-etcd"}`, nil, 400},
		{"extra field", userToken, fakeApprover{access: ok}, waiting, `{"approval":"Approved","uid":"rem-etcd","risk":"low"}`, nil, 400},
		{"no uid", userToken, fakeApprover{access: ok}, waiting, `{"approval":"Approved"}`, nil, 400},
		{"another uid", userToken, fakeApprover{access: ok}, waiting, `{"approval":"Approved","uid":"old"}`, nil, 409},
		{"does not wait", userToken, fakeApprover{access: ok}, "/api/v1/remediations/etcd-cp-3-8k2", `{"approval":"Approved","uid":"rem-etcd-old"}`, nil, 409},
		{"unknown", userToken, fakeApprover{access: ok}, "/api/v1/remediations/nope", good, nil, 404},
		{"not signed in", signIn, fakeApprover{access: ok}, waiting, good, nil, 403},
		{"no right", userToken, fakeApprover{access: model.Access{User: "jane"}}, waiting, good, nil, 403},
		{"login not accepted", userToken, fakeApprover{accessErr: unauthorized}, waiting, good, nil, 403},
		{"right not known", userToken, fakeApprover{accessErr: errors.New("timeout")}, waiting, good, nil, 403},
	}
	for _, tt := range tests {
		w := answer(approvalServer(t, tt.token, &tt.f), tt.path, tt.body, tt.header...)
		if w.Code != tt.want || len(tt.f.got) != 0 {
			t.Errorf("%s: %d %s, want %d; sent %+v", tt.name, w.Code, w.Body, tt.want, tt.f.got)
		}
	}
	if w := answer(approvalServer(t, nil, nil), waiting, good); w.Code != 403 {
		t.Errorf("approvals off: %d", w.Code)
	}
}

func TestApproveErrors(t *testing.T) {
	gr := schema.GroupResource{Group: "kur8io.nlforge.se", Resource: "kuratioremediations"}
	tests := []struct {
		err  error
		want int
	}{
		{apierrors.NewForbidden(gr, "x", errors.New("no")), 403},
		{apierrors.NewUnauthorized("no"), 403},
		{apierrors.NewNotFound(gr, "x"), 404},
		{apierrors.NewConflict(gr, "x", errors.New("uid")), 409},
		{apierrors.NewInvalid(schema.GroupKind{Kind: "KuratioRemediation"}, "x", nil), 409},
		{errors.New("connection refused"), 502},
	}
	for _, tt := range tests {
		f := &fakeApprover{access: model.Access{User: "jane", Allowed: true}, approveErr: tt.err}
		w := answer(approvalServer(t, userToken, f), waiting, `{"approval":"Approved","uid":"`+waitingUID+`"}`)
		if w.Code != tt.want {
			t.Errorf("%v: %d, want %d", tt.err, w.Code, tt.want)
		}
	}
}

func TestApprovalState(t *testing.T) {
	signIn := func(*http.Request) (string, error) { return "", auth.ErrSignIn }
	tests := []struct {
		name  string
		token func(*http.Request) (string, error)
		a     Approver
		want  string
	}{
		{"off", nil, nil, "off"},
		{"signin", signIn, &fakeApprover{}, "signin"},
		{"denied", userToken, &fakeApprover{access: model.Access{User: "jane"}}, "denied"},
		{"not accepted", userToken, &fakeApprover{accessErr: apierrors.NewUnauthorized("no")}, "denied"},
		{"ok", userToken, &fakeApprover{access: model.Access{User: "jane", Allowed: true}}, "ok"},
	}
	for _, tt := range tests {
		w := httptest.NewRecorder()
		approvalServer(t, tt.token, tt.a).ServeHTTP(w, httptest.NewRequest("GET", approvalOf(waiting), nil))
		var st UserState
		_ = json.NewDecoder(w.Body).Decode(&st)
		if w.Code != 200 || st.State != tt.want || strings.Contains(w.Body.String(), "user-token") {
			t.Errorf("%s: %d %+v", tt.name, w.Code, st)
		}
	}
}

// The whole way in fixture mode: approve, then see who did it.
func TestFixtureApproval(t *testing.T) {
	src, err := fixture.New(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	idx := model.NewIndex(src)
	src.OnChange = idx.Invalidate
	mux := http.NewServeMux()
	s := New(idx, src, NewHub(idx.Generation, time.Second), true)
	s.Register(mux)
	s.EnableApprovals(fixture.Token, src)
	body := `{"approval":"Approved","uid":"` + waitingUID + `"}`
	if w := answer(mux, waiting, body); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", waiting, nil))
	var d RemediationDetail
	if err := json.NewDecoder(w.Body).Decode(&d); err != nil {
		t.Fatal(err)
	}
	if d.ApprovedBy == nil || d.ApprovedBy.User != fixture.User || d.Blocked == model.BlockedApproval {
		t.Errorf("approvedBy = %+v, blocked = %q", d.ApprovedBy, d.Blocked)
	}
	if w := answer(mux, waiting, body); w.Code != 409 {
		t.Errorf("second answer: %d, want 409", w.Code)
	}
}
