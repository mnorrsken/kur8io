package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// OpenShift says how to reach a cluster's own OAuth server.
type OpenShift struct {
	// APIURL is the address of the Kubernetes API server, which names the OAuth
	// server.
	APIURL string
	// API is a client for the API server.
	API *http.Client
	// OAuth is a client for the OAuth server. That is a route, with the
	// certificate of the cluster's router.
	OAuth *http.Client
	// WhoAmI asks the API server whose token this is.
	WhoAmI func(ctx context.Context, token string) (string, error)
}

// scopeFull lets the token do all that the user may. The narrower scopes of
// OpenShift cannot read or approve a Remediation.
const scopeFull = "user:full"

// NewOpenShift returns a login with OpenShift's own OAuth server. The client must
// be an OAuthClient object with grantMethod auto: a ServiceAccount as a client
// cannot get the scope user:full. The user's access token is what the API uses,
// so cfg.TokenForAll counts here too; issuer, scopes, groups and emails do not:
// Kubernetes decides what each user may see.
func NewOpenShift(ctx context.Context, cfg Config, o OpenShift) (*Auth, error) {
	if cfg.ClientID == "" || cfg.ClientSecret == "" || cfg.RedirectURL == "" {
		return nil, errors.New("openshift login needs client ID, client secret and redirect URL")
	}
	endpoint, err := discoverOpenShift(ctx, o)
	if err != nil {
		return nil, err
	}
	cfg.AllowedGroups, cfg.AllowedEmails = nil, nil
	a, err := newAuth(cfg)
	if err != nil {
		return nil, err
	}
	a.http = o.OAuth
	a.oauth = oauth2.Config{ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, Endpoint: endpoint,
		RedirectURL: cfg.RedirectURL, Scopes: []string{scopeFull}}
	a.identify = func(ctx context.Context, tok *oauth2.Token, _ flow) (identity, error) {
		if tok.Expiry.IsZero() {
			// A cluster can be set up so that tokens never end.
			tok.Expiry = time.Now().Add(a.cfg.SessionTTL)
		}
		// OpenShift gives fewer rights than asked for when the OAuthClient does
		// not allow them. Nothing would work, and the errors would not say why.
		if s, ok := tok.Extra("scope").(string); ok && !strings.Contains(" "+s+" ", " "+scopeFull+" ") {
			slog.Warn("openshift gave a limited token", "scope", s)
			return identity{}, errors.New("login failed: OpenShift gave a limited token")
		}
		name, err := o.WhoAmI(ctx, tok.AccessToken)
		if err != nil {
			slog.Warn("asking who signed in", "err", err)
			return identity{}, errors.New("login failed: the Kubernetes API server does not accept the token")
		}
		return identity{Subject: name, Name: name, token: tok.AccessToken, expiry: tok.Expiry}, nil
	}
	return a, nil
}

func discoverOpenShift(ctx context.Context, o OpenShift) (oauth2.Endpoint, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimSuffix(o.APIURL, "/")+"/.well-known/oauth-authorization-server", nil)
	if err != nil {
		return oauth2.Endpoint{}, fmt.Errorf("asking for the oauth server: %w", err)
	}
	res, err := o.API.Do(req)
	if err != nil {
		return oauth2.Endpoint{}, fmt.Errorf("asking for the oauth server: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return oauth2.Endpoint{}, fmt.Errorf("asking for the oauth server: %s; is this OpenShift, with its own login?", res.Status)
	}
	var meta struct {
		Authorize string `json:"authorization_endpoint"`
		Token     string `json:"token_endpoint"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&meta); err != nil {
		return oauth2.Endpoint{}, fmt.Errorf("decoding the oauth server's address: %w", err)
	}
	if meta.Authorize == "" || meta.Token == "" {
		return oauth2.Endpoint{}, errors.New("the API server names no oauth server")
	}
	return oauth2.Endpoint{AuthURL: meta.Authorize, TokenURL: meta.Token, AuthStyle: oauth2.AuthStyleInHeader}, nil
}
