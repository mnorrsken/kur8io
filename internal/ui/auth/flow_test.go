package auth

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

// fakeProvider is a minimal OIDC provider: discovery, JWKS, an authorize
// endpoint that approves at once, and a token endpoint.
type fakeProvider struct {
	srv    *httptest.Server
	key    *rsa.PrivateKey
	email  string
	groups []string
	nonce  string
	sub    string // u1 when empty
	// signedOut answers a login that may not ask the user with an error.
	signedOut bool
	prompt    string // of the last login
}

func newFakeProvider(t *testing.T) *fakeProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeProvider{key: key, email: "user@example.com"}
	mux := http.NewServeMux()
	p.srv = httptest.NewServer(mux)
	iss := p.srv.URL
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": iss, "authorization_endpoint": iss + "/authorize", "token_endpoint": iss + "/token",
			"jwks_uri": iss + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code_challenge") == "" {
			http.Error(w, "missing pkce", http.StatusBadRequest)
			return
		}
		p.nonce, p.prompt = q.Get("nonce"), q.Get("prompt")
		if p.signedOut && p.prompt == "none" {
			http.Redirect(w, r, q.Get("redirect_uri")+"?error=login_required&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
			return
		}
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=c&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("code_verifier") == "" {
			http.Error(w, "missing verifier", http.StatusBadRequest)
			return
		}
		signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "k"))
		claims, _ := json.Marshal(map[string]any{
			"iss": iss, "sub": cmp.Or(p.sub, "u1"), "aud": "kur8io-ui", "exp": time.Now().Add(time.Hour).Unix(),
			"iat": time.Now().Unix(), "nonce": p.nonce, "email": p.email, "name": "User", "groups": p.groups,
		})
		jws, _ := signer.Sign(claims)
		tok, _ := jws.CompactSerialize()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "a", "token_type": "Bearer", "id_token": tok, "expires_in": 3600})
	})
	t.Cleanup(p.srv.Close)
	return p
}

func TestLoginFlow(t *testing.T) {
	tests := []struct {
		name   string
		groups []string
		allow  []string
		want   int
	}{
		{"no restriction", nil, nil, http.StatusTeapot},
		{"allowed group", []string{"ops"}, []string{"ops"}, http.StatusTeapot},
		{"denied group", []string{"dev"}, []string{"ops"}, http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newFakeProvider(t)
			p.groups = tt.groups
			mux := http.NewServeMux()
			app := httptest.NewServer(nil)
			defer app.Close()
			a, err := New(context.Background(), Config{
				IssuerURL: p.srv.URL, ClientID: "kur8io-ui", ClientSecret: "s",
				RedirectURL: app.URL + "/auth/callback", AllowedGroups: tt.allow,
			})
			if err != nil {
				t.Fatal(err)
			}
			a.Register(mux)
			mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
			app.Config.Handler = a.Middleware(mux)

			jar, _ := cookiejar.New(nil)
			c := &http.Client{Jar: jar}
			res, err := c.Get(app.URL + "/vulnerabilities?q=sev:high")
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if res.StatusCode != tt.want {
				t.Fatalf("final status %d, want %d", res.StatusCode, tt.want)
			}
			if tt.want == http.StatusTeapot {
				if got := res.Request.URL.RequestURI(); got != "/vulnerabilities?q=sev:high" {
					t.Errorf("landed on %q, want the original page", got)
				}
				me, _ := c.Get(app.URL + "/auth/me")
				var u User
				if err := json.NewDecoder(me.Body).Decode(&u); err != nil {
					t.Fatal(err)
				}
				_ = me.Body.Close()
				if u.Email != p.email || u.Groups != nil {
					t.Errorf("/auth/me = %+v", u)
				}
				// Sign out clears the session.
				out, _ := c.Get(app.URL + "/auth/logout")
				_ = out.Body.Close()
				api, _ := c.Get(app.URL + "/api/v1/summary")
				_ = api.Body.Close()
				if api.StatusCode != http.StatusUnauthorized {
					t.Errorf("after logout: %d, want 401", api.StatusCode)
				}
			}
		})
	}
}

func TestCallbackRejectsBadState(t *testing.T) {
	p := newFakeProvider(t)
	a, err := New(context.Background(), Config{IssuerURL: p.srv.URL, ClientID: "kur8io-ui", RedirectURL: "http://x/auth/callback"})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/auth/callback?code=c&state=wrong", nil)
	r.AddCookie(&http.Cookie{Name: flowCookie, Value: a.sign(flow{State: "right", Expires: time.Now().Add(time.Minute).Unix()})})
	w := httptest.NewRecorder()
	a.callback(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "state") {
		t.Errorf("code %d body %q", w.Code, w.Body.String())
	}
}

func TestSilentLogin(t *testing.T) {
	tests := []struct {
		name      string
		sub       string
		signedOut bool
		groups    []string
		renewed   bool
	}{
		{name: "signed in at the provider", groups: []string{"ops"}, renewed: true},
		{name: "signed out at the provider", groups: []string{"ops"}, signedOut: true},
		{name: "another user at the provider", groups: []string{"ops"}, sub: "u2"},
		{name: "no longer allowed", groups: []string{"dev"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newFakeProvider(t)
			p.groups = []string{"ops"}
			app := httptest.NewServer(nil)
			defer app.Close()
			a, err := New(context.Background(), Config{
				IssuerURL: p.srv.URL, ClientID: "kur8io-ui", RedirectURL: app.URL + "/auth/callback",
				AllowedGroups: []string{"ops"}, KeepToken: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			var tokenErr error
			mux := http.NewServeMux()
			a.Register(mux)
			mux.HandleFunc("/", func(_ http.ResponseWriter, r *http.Request) { _, tokenErr = a.Token(r) })
			app.Config.Handler = a.Middleware(mux)
			jar, _ := cookiejar.New(nil)
			c := &http.Client{Jar: jar}
			visit := func(path, want string) {
				t.Helper()
				res, err := c.Get(app.URL + path)
				if err != nil {
					t.Fatal(err)
				}
				_ = res.Body.Close()
				if got := res.Request.URL.RequestURI(); got != want || res.StatusCode != http.StatusOK {
					t.Errorf("landed on %q with %d, want %q", got, res.StatusCode, want)
				}
			}

			visit("/", "/")
			if p.prompt != "" {
				t.Errorf("a normal login asked for prompt %q", p.prompt)
			}
			// The token ends before the session.
			appURL, _ := url.Parse(app.URL + TokenPath)
			jar.SetCookies(appURL, []*http.Cookie{{Name: tokenCookie + "0", Path: TokenPath, MaxAge: -1}})
			visit(TokenPath+"x", TokenPath+"x")
			if !errors.Is(tokenErr, ErrSignIn) {
				t.Fatalf("token error %v, want ErrSignIn", tokenErr)
			}

			p.sub, p.signedOut, p.groups = tt.sub, tt.signedOut, tt.groups
			visit("/auth/login?silent=1&rd=/remediations/x", "/remediations/x")
			if p.prompt != "none" {
				t.Errorf("a silent login asked for prompt %q, want none", p.prompt)
			}
			visit(TokenPath+"x", TokenPath+"x")
			if tt.renewed != (tokenErr == nil) {
				t.Errorf("renewed: token error %v, want renewed %v", tokenErr, tt.renewed)
			}
			r := httptest.NewRequest("GET", "/", nil)
			for _, k := range jar.Cookies(appURL) {
				if strings.HasPrefix(k.Name, flowCookie) {
					t.Errorf("cookie %s is left", k.Name)
				}
				r.AddCookie(k)
			}
			if u, ok := a.session(r); !ok || u.Subject != "u1" {
				t.Errorf("session of %q, %v; want that of u1", u.Subject, ok)
			}
		})
	}
}

// A silent login starts by itself, so a login in another tab must survive it.
func TestSilentLoginNextToAnother(t *testing.T) {
	a := testAuth(Config{})
	start := func(query string) *http.Cookie {
		w := httptest.NewRecorder()
		a.login(w, httptest.NewRequest("GET", "/auth/login"+query, nil))
		return w.Result().Cookies()[0]
	}
	names := map[string]bool{start("").Name: true, start("?silent=1").Name: true, start("?silent=1").Name: true}
	if len(names) != 3 || !names[flowCookie] {
		t.Errorf("logins share a cookie: %v", names)
	}
}
