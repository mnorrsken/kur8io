// Package auth adds optional login with OpenID Connect, or with OpenShift's own
// OAuth server, in front of the UI and API. Sessions are stateless signed cookies, so the app stays a single
// replica without storage.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Config holds the OIDC settings.
type Config struct {
	IssuerURL     string
	ClientID      string
	ClientSecret  string
	RedirectURL   string // https://host/auth/callback
	Scopes        []string
	GroupsClaim   string
	AllowedGroups []string
	AllowedEmails []string
	// SessionKey signs cookies. Empty means a random key per process, so
	// sessions end when the pod restarts.
	SessionKey []byte
	SessionTTL time.Duration
	// KeepToken keeps the user's ID token, encrypted in cookies, so that the
	// API can act as the user in Kubernetes.
	KeepToken bool
	// TokenForAll is for Kuratio Workloads, where the API needs the user's token
	// for every request: it is sent to all of the API, the session ends with it,
	// and a login that cannot keep it fails. It implies KeepToken.
	TokenForAll bool
}

// Auth is the login handler and middleware.
type Auth struct {
	cfg   Config
	oauth oauth2.Config
	// identify says who signed in, from the provider's answer.
	identify func(ctx context.Context, tok *oauth2.Token, f flow) (identity, error)
	// http is the client for the provider; nil is the default one.
	http   *http.Client
	key    []byte
	secure bool
}

// identity is a user who signed in, with the token that Kubernetes knows them by.
type identity struct {
	User
	token  string
	expiry time.Time
}

// User is what the session cookie stores.
type User struct {
	Subject string   `json:"sub"`
	Email   string   `json:"email,omitempty"`
	Name    string   `json:"name,omitempty"`
	Groups  []string `json:"groups,omitempty"`
	Expires int64    `json:"exp"`
}

const (
	sessionCookie = "kur8io_ui_session"
	flowCookie    = "kur8io_ui_flow"
)

// New discovers the provider and returns the handler.
func New(ctx context.Context, cfg Config) (*Auth, error) {
	if cfg.IssuerURL == "" || cfg.ClientID == "" || cfg.RedirectURL == "" {
		return nil, errors.New("oidc needs issuer URL, client ID and redirect URL")
	}
	provider, err := oidc.NewProvider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("discovering oidc provider: %w", err)
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{oidc.ScopeOpenID, "profile", "email"}
	}
	if !slices.Contains(cfg.Scopes, oidc.ScopeOpenID) {
		cfg.Scopes = append([]string{oidc.ScopeOpenID}, cfg.Scopes...)
	}
	if cfg.GroupsClaim == "" {
		cfg.GroupsClaim = "groups"
	}
	a, err := newAuth(cfg)
	if err != nil {
		return nil, err
	}
	a.oauth = oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		Endpoint:     provider.Endpoint(),
		RedirectURL:  cfg.RedirectURL,
		Scopes:       cfg.Scopes,
	}
	a.identify = a.fromIDToken(provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}))
	return a, nil
}

// newAuth sets up what does not depend on the provider.
func newAuth(cfg Config) (*Auth, error) {
	if cfg.SessionTTL == 0 {
		cfg.SessionTTL = 12 * time.Hour
	}
	key := cfg.SessionKey
	if len(key) == 0 {
		key = make([]byte, 32)
		_, _ = rand.Read(key)
		slog.Warn("no session key set; sessions end when kur8io-ui restarts")
	} else if len(key) < 32 {
		return nil, errors.New("session key must be at least 32 bytes")
	}
	cfg.KeepToken = cfg.KeepToken || cfg.TokenForAll
	u, err := url.Parse(cfg.RedirectURL)
	if err != nil {
		return nil, fmt.Errorf("parsing redirect URL: %w", err)
	}
	return &Auth{cfg: cfg, key: key, secure: u.Scheme == "https"}, nil
}

// fromIDToken identifies the user by the ID token of an OIDC provider.
func (a *Auth) fromIDToken(verifier *oidc.IDTokenVerifier) func(context.Context, *oauth2.Token, flow) (identity, error) {
	return func(ctx context.Context, tok *oauth2.Token, f flow) (identity, error) {
		raw, ok := tok.Extra("id_token").(string)
		if !ok {
			return identity{}, errors.New("provider returned no id_token")
		}
		idt, err := verifier.Verify(ctx, raw)
		if err != nil || idt.Nonce != f.Nonce {
			slog.Warn("oidc token verification failed", "err", err)
			return identity{}, errors.New("login failed")
		}
		var claims map[string]any
		if err := idt.Claims(&claims); err != nil {
			return identity{}, errors.New("reading claims failed")
		}
		u := User{
			Subject: idt.Subject,
			Email:   str(claims["email"]),
			Name:    str(claims["name"]),
			Groups:  strs(claims[a.cfg.GroupsClaim]),
		}
		if u.Name == "" {
			u.Name = str(claims["preferred_username"])
		}
		return identity{User: u, token: raw, expiry: idt.Expiry}, nil
	}
}

// Register adds /auth/login, /auth/callback, /auth/logout and /auth/me.
func (a *Auth) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /auth/login", a.login)
	mux.HandleFunc("GET /auth/callback", a.callback)
	mux.HandleFunc("GET /auth/logout", a.logout)
	mux.HandleFunc("GET /auth/me", a.me)
	mux.HandleFunc("GET /auth/signed-out", signedOut)
}

func signedOut(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(`<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">` +
		`<title>Signed out · kur8io-ui</title><style>body{font:15px system-ui,sans-serif;display:grid;place-items:center;height:100vh;margin:0;background:#f9f9f7;color:#0b0b0b}` +
		`@media(prefers-color-scheme:dark){body{background:#0d0d0d;color:#f0efec}a{color:#86b6ef}}</style>` +
		`<p>You are signed out. <a href="/auth/login">Sign in again</a></p>`))
}

// Middleware lets through health checks and the auth endpoints; anything
// else needs a session. API calls get 401, pages a redirect to login.
func (a *Auth) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/healthz" || p == "/readyz" || strings.HasPrefix(p, "/auth/") {
			next.ServeHTTP(w, r)
			return
		}
		if _, ok := a.session(r); ok {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(p, "/api/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"login required"}` + "\n"))
			return
		}
		http.Redirect(w, r, "/auth/login?rd="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
	})
}

// flow is the state kept across the redirect to the provider.
type flow struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Redirect string `json:"r"`
	Silent   bool   `json:"q,omitempty"`
	Expires  int64  `json:"exp"`
}

// flowCookieName gives a silent login a cookie of its own: it starts by itself,
// and must not break a login in another tab.
func flowCookieName(silent bool, state string) string {
	if silent {
		return flowCookie + "_" + state
	}
	return flowCookie
}

// login starts a login. With silent=1 the provider must not ask the user
// anything: it answers with a login if the user is still signed in there, and
// with an error if not.
func (a *Auth) login(w http.ResponseWriter, r *http.Request) {
	f := flow{
		State:    randString(),
		Nonce:    randString(),
		Verifier: oauth2.GenerateVerifier(),
		Redirect: safeRedirect(r.URL.Query().Get("rd")),
		Silent:   r.URL.Query().Get("silent") == "1",
		Expires:  time.Now().Add(10 * time.Minute).Unix(),
	}
	opts := []oauth2.AuthCodeOption{oidc.Nonce(f.Nonce), oauth2.S256ChallengeOption(f.Verifier)}
	if f.Silent {
		opts = append(opts, oauth2.SetAuthURLParam("prompt", "none"))
	}
	a.setCookie(w, flowCookieName(f.Silent, f.State), f, 10*time.Minute)
	http.Redirect(w, r, a.oauth.AuthCodeURL(f.State, opts...), http.StatusFound)
}

func (a *Auth) callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var f flow
	if !a.readCookie(r, flowCookieName(true, q.Get("state")), &f) && !a.readCookie(r, flowCookie, &f) || f.Expires < time.Now().Unix() {
		http.Error(w, "login expired, start again", http.StatusBadRequest)
		return
	}
	a.clearCookie(w, flowCookieName(f.Silent, f.State))
	fail := func(msg string, code int) {
		if f.Silent {
			// Nobody asked for this login: go back, where the page offers a
			// normal one.
			slog.Info("silent login failed", "reason", msg)
			http.Redirect(w, r, f.Redirect, http.StatusFound)
			return
		}
		http.Error(w, msg, code)
	}
	if e := q.Get("error"); e != "" {
		fail("login failed: "+e+" "+q.Get("error_description"), http.StatusUnauthorized)
		return
	}
	if q.Get("state") != f.State {
		fail("login state mismatch", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	if a.http != nil {
		ctx = context.WithValue(ctx, oauth2.HTTPClient, a.http)
	}
	tok, err := a.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(f.Verifier))
	if err != nil {
		slog.Warn("code exchange failed", "err", err)
		fail("login failed", http.StatusUnauthorized)
		return
	}
	id, err := a.identify(ctx, tok, f)
	if err != nil {
		fail(err.Error(), http.StatusUnauthorized)
		return
	}
	u := id.User
	u.Expires = time.Now().Add(a.cfg.SessionTTL).Unix()
	if !a.allowed(u) {
		slog.Info("login denied", "sub", u.Subject, "email", u.Email)
		fail("you are not allowed to use this app", http.StatusForbidden)
		return
	}
	// A silent login only renews: it never changes who is signed in here.
	if old, ok := a.session(r); f.Silent && (!ok || old.Subject != u.Subject) {
		fail("another user is signed in at the provider", http.StatusForbidden)
		return
	}
	// Groups were only needed for the check; long group lists would not
	// fit in a cookie.
	u.Groups = nil
	if err := a.signIn(w, u, id.token, id.expiry); err != nil {
		fail(err.Error(), http.StatusUnauthorized)
		return
	}
	http.Redirect(w, r, f.Redirect, http.StatusFound)
}

// signIn writes the cookies of a login. expiry is when the token ends.
func (a *Auth) signIn(w http.ResponseWriter, u User, token string, expiry time.Time) error {
	ttl := a.cfg.SessionTTL
	if a.cfg.TokenForAll {
		ttl = min(ttl, time.Until(expiry))
		u.Expires = time.Now().Add(ttl).Unix()
	}
	if a.cfg.KeepToken {
		if err := a.setToken(w, u.Subject, token, expiry); err != nil {
			slog.Warn("cannot keep the login for changes", "err", err)
			if a.cfg.TokenForAll {
				return errors.New("login failed: the login does not fit in cookies")
			}
			// Without it the user can still read.
		}
	}
	a.setCookie(w, sessionCookie, u, ttl)
	return nil
}

func (a *Auth) allowed(u User) bool {
	if len(a.cfg.AllowedGroups) == 0 && len(a.cfg.AllowedEmails) == 0 {
		return true
	}
	for _, e := range a.cfg.AllowedEmails {
		if strings.EqualFold(e, u.Email) {
			return true
		}
	}
	for _, g := range u.Groups {
		if slices.Contains(a.cfg.AllowedGroups, g) {
			return true
		}
	}
	return false
}

func (a *Auth) logout(w http.ResponseWriter, r *http.Request) {
	a.clearCookie(w, sessionCookie)
	a.clearToken(w)
	http.Redirect(w, r, "/auth/signed-out", http.StatusFound)
}

func (a *Auth) me(w http.ResponseWriter, r *http.Request) {
	u, ok := a.session(r)
	w.Header().Set("Content-Type", "application/json")
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"login required"}` + "\n"))
		return
	}
	_ = json.NewEncoder(w).Encode(u)
}

func (a *Auth) session(r *http.Request) (User, bool) {
	var u User
	if !a.readCookie(r, sessionCookie, &u) || u.Expires < time.Now().Unix() {
		return User{}, false
	}
	return u, true
}

// Cookies hold base64(json) + "." + base64(hmac).

func (a *Auth) sign(v any) string {
	data, _ := json.Marshal(v)
	payload := base64.RawURLEncoding.EncodeToString(data)
	mac := hmac.New(sha256.New, a.key)
	mac.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *Auth) verify(s string, v any) bool {
	payload, sig, ok := strings.Cut(s, ".")
	if !ok {
		return false
	}
	want, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, a.key)
	mac.Write([]byte(payload))
	if !hmac.Equal(mac.Sum(nil), want) {
		return false
	}
	data, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return false
	}
	return json.Unmarshal(data, v) == nil
}

func (a *Auth) setCookie(w http.ResponseWriter, name string, v any, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: a.sign(v), Path: "/", MaxAge: int(ttl.Seconds()),
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode,
	})
}

func (a *Auth) clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode})
}

func (a *Auth) readCookie(r *http.Request, name string, v any) bool {
	c, err := r.Cookie(name)
	if err != nil {
		return false
	}
	return a.verify(c.Value, v)
}

func randString() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// safeRedirect allows only local paths, so login cannot be abused as an
// open redirect.
func safeRedirect(rd string) string {
	if rd == "" || !strings.HasPrefix(rd, "/") || strings.HasPrefix(rd, "//") || strings.HasPrefix(rd, "/\\") {
		return "/"
	}
	return rd
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func strs(v any) []string {
	switch t := v.(type) {
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		return []string{t}
	}
	return nil
}
