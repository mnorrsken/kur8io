package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// TestOpenShiftLogin goes the whole way with a made-up API server and OAuth
// server.
func TestOpenShiftLogin(t *testing.T) {
	tests := []struct {
		name, scope string
		refused     bool // the API server does not accept the token
		want        int
	}{
		{"full rights", scopeFull, false, http.StatusTeapot},
		{"limited token", "user:info", false, http.StatusUnauthorized},
		{"token refused", scopeFull, true, http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var asked url.Values
			mux := http.NewServeMux()
			srv := httptest.NewServer(mux)
			defer srv.Close()
			mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"issuer": srv.URL, "authorization_endpoint": srv.URL + "/oauth/authorize",
					"token_endpoint": srv.URL + "/oauth/token"})
			})
			mux.HandleFunc("/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
				asked = r.URL.Query()
				http.Redirect(w, r, asked.Get("redirect_uri")+"?code=c&state="+url.QueryEscape(asked.Get("state")), http.StatusFound)
			})
			mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
				id, secret, _ := r.BasicAuth()
				if id != "kur8io-ui" || secret != "s3cret" || r.FormValue("code_verifier") == "" {
					http.Error(w, "no", http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "sha256~abc", "token_type": "Bearer", "expires_in": 3600,
					"scope": tt.scope})
			})

			app := httptest.NewServer(nil)
			defer app.Close()
			a, err := NewOpenShift(context.Background(), Config{ClientID: "kur8io-ui", ClientSecret: "s3cret",
				RedirectURL: app.URL + "/auth/callback", TokenForAll: true},
				OpenShift{APIURL: srv.URL, API: srv.Client(), OAuth: srv.Client(), WhoAmI: func(_ context.Context, token string) (string, error) {
					if tt.refused || token != "sha256~abc" {
						return "", errors.New("unauthorized")
					}
					return "anna", nil
				}})
			if err != nil {
				t.Fatal(err)
			}
			amux := http.NewServeMux()
			a.Register(amux)
			amux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
			amux.HandleFunc("/api/x", func(w http.ResponseWriter, r *http.Request) {
				u, _ := a.session(r)
				tok, err := a.Token(r)
				if u.Name != "anna" || tok != "sha256~abc" || err != nil || u.Expires > time.Now().Add(time.Hour).Unix() {
					t.Errorf("user %+v, token %q, %v", u, tok, err)
				}
			})
			app.Config.Handler = a.Middleware(amux)
			jar, _ := cookiejar.New(nil)
			c := &http.Client{Jar: jar}
			get := func(path string) int {
				res, err := c.Get(app.URL + path)
				if err != nil {
					t.Fatal(err)
				}
				_ = res.Body.Close()
				return res.StatusCode
			}
			if code := get("/incidents"); code != tt.want {
				t.Fatalf("login ended with %d, want %d", code, tt.want)
			}
			if asked.Get("scope") != scopeFull || asked.Get("code_challenge_method") != "S256" {
				t.Errorf("asked for %v", asked)
			}
			want := http.StatusUnauthorized
			if tt.want == http.StatusTeapot {
				want = http.StatusOK
			}
			if code := get("/api/x"); code != want {
				t.Errorf("API after the login: %d, want %d", code, want)
			}
		})
	}
}

func TestOpenShiftNotThere(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	cfg := Config{ClientID: "c", ClientSecret: "s", RedirectURL: "https://ui.example.com/auth/callback", TokenForAll: true}
	if _, err := NewOpenShift(context.Background(), cfg, OpenShift{APIURL: srv.URL, API: srv.Client()}); err == nil {
		t.Error("no error for a cluster without an OAuth server")
	}
	cfg.ClientSecret = ""
	if _, err := NewOpenShift(context.Background(), cfg, OpenShift{APIURL: srv.URL, API: srv.Client()}); err == nil {
		t.Error("no error without a secret")
	}
}
