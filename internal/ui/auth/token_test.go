package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// withToken returns a request of a signed-in user, with the cookies that
// setToken gave to u1.
func withToken(t *testing.T, a *Auth, user, token string, expires time.Time) *http.Request {
	t.Helper()
	w := httptest.NewRecorder()
	if err := a.setToken(w, "u1", token, expires); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", TokenPath+"x/approval", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: a.sign(User{Subject: user, Expires: time.Now().Add(time.Hour).Unix()})})
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 {
			continue
		}
		if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != TokenPath || len(c.Value) > 4000 {
			t.Errorf("cookie %s: HttpOnly %v, SameSite %v, Path %q, %d bytes", c.Name, c.HttpOnly, c.SameSite, c.Path, len(c.Value))
		}
		if strings.Contains(c.Value, token) {
			t.Errorf("cookie %s shows the token", c.Name)
		}
		r.AddCookie(c)
	}
	return r
}

func TestToken(t *testing.T) {
	a := testAuth(Config{})
	later := time.Now().Add(time.Hour)
	for _, token := range []string{"short", strings.Repeat("long.", 1500)} {
		got, err := a.Token(withToken(t, a, "u1", token, later))
		if err != nil || got != token {
			t.Errorf("Token = %d bytes, %v; want %d bytes", len(got), err, len(token))
		}
	}

	long := strings.Repeat("long.", 1500)
	noSession := withToken(t, a, "u1", "tok", later)
	cookies := noSession.Cookies()
	noSession.Header.Del("Cookie")
	for _, c := range cookies {
		if c.Name != sessionCookie {
			noSession.AddCookie(c)
		}
	}
	change := func(f func(*http.Cookie) bool) *http.Request {
		r := withToken(t, a, "u1", long, later)
		cookies := r.Cookies()
		r.Header.Del("Cookie")
		for _, c := range cookies {
			if f(c) {
				r.AddCookie(c)
			}
		}
		return r
	}
	tests := map[string]*http.Request{
		"no session":     noSession,
		"another user":   withToken(t, a, "u2", "tok", later),
		"expired":        withToken(t, a, "u1", "tok", time.Now().Add(-time.Second)),
		"a part missing": change(func(c *http.Cookie) bool { return c.Name != tokenCookie+"1" }),
		"changed": change(func(c *http.Cookie) bool {
			if c.Name == tokenCookie+"1" {
				c.Value = "AAAA" + c.Value[4:]
			}
			return true
		}),
		"bad count": change(func(c *http.Cookie) bool {
			if c.Name == tokenCookie+"0" {
				c.Value = "999999999" + c.Value[1:]
			}
			return true
		}),
	}
	for name, r := range tests {
		if got, err := a.Token(r); !errors.Is(err, ErrSignIn) || got != "" {
			t.Errorf("%s: Token = %q, %v; want ErrSignIn", name, got, err)
		}
	}

	other := &Auth{key: []byte("another key that is long enough!!")}
	r := withToken(t, a, "u1", "tok", later)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: other.sign(User{Subject: "u1", Expires: later.Unix()})})
	if _, err := other.Token(r); !errors.Is(err, ErrSignIn) {
		t.Errorf("another key: %v, want ErrSignIn", err)
	}

	if err := a.setToken(httptest.NewRecorder(), "u1", strings.Repeat("x", 20000), later); err == nil {
		t.Error("a token too large for cookies was accepted")
	}
}

func TestLoginKeepsToken(t *testing.T) {
	for _, keep := range []bool{true, false} {
		p := newFakeProvider(t)
		app := httptest.NewServer(nil)
		defer app.Close()
		a, err := New(context.Background(), Config{
			IssuerURL: p.srv.URL, ClientID: "kur8io-ui", RedirectURL: app.URL + "/auth/callback", KeepToken: keep,
		})
		if err != nil {
			t.Fatal(err)
		}
		var token string
		var tokenErr error
		mux := http.NewServeMux()
		a.Register(mux)
		mux.HandleFunc("/", func(_ http.ResponseWriter, r *http.Request) { token, tokenErr = a.Token(r) })
		app.Config.Handler = a.Middleware(mux)
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar}
		visit := func(path string) {
			t.Helper()
			res, err := c.Get(app.URL + path)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
		}

		visit("/")
		if token != "" {
			t.Errorf("keep %v: the browser sent the token to a page that does not need it", keep)
		}
		visit(TokenPath + "x/approval")
		if keep && (tokenErr != nil || strings.Count(token, ".") != 2) {
			t.Errorf("token = %q, %v; want the ID token", token, tokenErr)
		}
		if !keep && !errors.Is(tokenErr, ErrSignIn) {
			t.Errorf("token kept although KeepToken is off: %v", tokenErr)
		}
	}
}

// In Kuratio Workloads every API call has the token, and the session does not
// outlive it.
func TestTokenForAll(t *testing.T) {
	a := testAuth(Config{TokenForAll: true, KeepToken: true, SessionTTL: 12 * time.Hour})
	expiry := time.Now().Add(time.Hour)
	w := httptest.NewRecorder()
	if err := a.signIn(w, User{Subject: "u1", Expires: time.Now().Add(12 * time.Hour).Unix()}, "tok", expiry); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	for _, c := range w.Result().Cookies() {
		if strings.HasPrefix(c.Name, tokenCookie) && c.Path != "/api/" {
			t.Errorf("%s has the path %s", c.Name, c.Path)
		}
		if c.MaxAge > 0 {
			r.AddCookie(c)
		}
	}
	if u, ok := a.session(r); !ok || u.Expires > expiry.Unix() {
		t.Errorf("session = %+v, %v; it ends after the token", u, ok)
	}
	if tok, err := a.Token(r); err != nil || tok != "tok" {
		t.Errorf("token = %q, %v", tok, err)
	}

	// A session without a token would show nothing but errors.
	w = httptest.NewRecorder()
	if err := a.signIn(w, User{Subject: "u1"}, strings.Repeat("x", 20000), expiry); err == nil {
		t.Error("a token too large for cookies was accepted")
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie {
			t.Error("signed in without a token")
		}
	}
}

func TestLogoutClearsToken(t *testing.T) {
	w := httptest.NewRecorder()
	testAuth(Config{}).logout(w, httptest.NewRequest("GET", "/auth/logout", nil))
	cleared := map[string]bool{}
	for _, c := range w.Result().Cookies() {
		cleared[c.Name] = c.MaxAge < 0 && (c.Name == sessionCookie || c.Path == TokenPath)
	}
	for _, n := range []string{sessionCookie, tokenCookie + "0", tokenCookie + "4"} {
		if !cleared[n] {
			t.Errorf("%s not cleared", n)
		}
	}
}
