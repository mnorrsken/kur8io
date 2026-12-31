package fixture

import (
	"context"
	_ "embed"
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/mnorrsken/kur8io/internal/ui/model"
)

//go:embed workloads.yaml
var workloadsYAML string

// WorkloadsNamespace is Kuratio Workloads' own namespace in the fixture.
const WorkloadsNamespace = "kur8io-workloads"

// The users of the fixture of Kuratio Workloads.
const (
	// Anna has edit in the namespace shop.
	Anna = "anna@example.com"
	// Bo has view in shop and edit in billing.
	Bo = "bo@example.com"
	// Root is cluster admin.
	Root = "root@example.com"
	// Eve has no namespace at all.
	Eve = "eve@example.com"
)

// rights are a user's role by namespace, view or edit. The namespace * is all of
// them.
type rights map[string]string

func (r rights) may(verb, namespace string) bool {
	role := r["*"]
	if role == "" && namespace != "" {
		role = r[namespace]
	}
	return role == "edit" || role == "view" && (verb == "list" || verb == "get")
}

// NewWorkloads loads the fixture of Kuratio Workloads: a few teams, and users
// with different rights.
func NewWorkloads(now time.Time) (*Source, error) {
	s, err := load(workloadsYAML, now)
	if err != nil {
		return nil, err
	}
	s.users = map[string]rights{
		Anna: {"shop": "edit"},
		Bo:   {"shop": "view", "billing": "edit"},
		Root: {"*": "edit"},
		Eve:  {},
	}
	return s, nil
}

// SetRole changes a user's role in a namespace; an empty one takes it away.
func (s *Source) SetRole(user, namespace, role string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := maps.Clone(s.users[user])
	r[namespace] = role
	s.users[user] = r
}

// MayRead reports whether a user may see a namespace.
func (s *Source) MayRead(_ context.Context, token, namespace string) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.users[token]
	if !ok {
		return false, apierrors.NewUnauthorized("unknown token")
	}
	return r.may("list", namespace), nil
}

// EventsAs returns the events about an object, if the user may see its namespace.
func (s *Source) EventsAs(ctx context.Context, token, namespace, uid string) ([]model.Event, error) {
	if ok, err := s.MayRead(ctx, token, namespace); err != nil || !ok {
		return nil, fmt.Errorf("events of namespace %s are forbidden", namespace)
	}
	return s.Events(ctx, uid)
}

const userCookie = "kur8io_ui_fixture_user"

// UserToken returns the user that the browser chose, and Bo before that. The
// name stands in for the token.
func UserToken(r *http.Request) (string, error) {
	if c, err := r.Cookie(userCookie); err == nil {
		return url.QueryUnescape(c.Value)
	}
	return Bo, nil
}

// RegisterLogin adds a login without passwords, to look at the made-up cluster as
// each of its users.
func (s *Source) RegisterLogin(mux *http.ServeMux) {
	mux.HandleFunc("GET /auth/login", func(w http.ResponseWriter, r *http.Request) {
		if user := r.URL.Query().Get("user"); s.users[user] != nil {
			http.SetCookie(w, &http.Cookie{Name: userCookie, Value: url.QueryEscape(user), Path: "/", HttpOnly: true,
				SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		var b strings.Builder
		b.WriteString(`<!doctype html><meta charset="utf-8"><title>Sign in</title><p>Sign in to the made-up cluster as:<ul>`)
		for _, u := range slices.Sorted(maps.Keys(s.users)) {
			fmt.Fprintf(&b, `<li><a href="/auth/login?user=%s">%s</a>`, url.QueryEscape(u), html.EscapeString(u))
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(b.String()))
	})
	mux.HandleFunc("GET /auth/logout", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/auth/login", http.StatusFound)
	})
	mux.HandleFunc("GET /auth/me", func(w http.ResponseWriter, r *http.Request) {
		user, _ := UserToken(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, "{\"name\":%q}\n", user)
	})
}
