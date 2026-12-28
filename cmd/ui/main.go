// Command kur8io-ui serves a web UI for Kuratio.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/mnorrsken/kur8io-ui/internal/api"
	"github.com/mnorrsken/kur8io-ui/internal/auth"
	"github.com/mnorrsken/kur8io-ui/internal/fixture"
	"github.com/mnorrsken/kur8io-ui/internal/kube"
	"github.com/mnorrsken/kur8io-ui/internal/model"
	"github.com/mnorrsken/kur8io-ui/internal/version"
	"github.com/mnorrsken/kur8io-ui/internal/web"
)

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

func run() error {
	listen := flag.String("listen", env("LISTEN_ADDR", ":8080"), "HTTP listen address (env LISTEN_ADDR)")
	kubeconfig := flag.String("kubeconfig", env("KUBECONFIG", ""), "kubeconfig path; in-cluster config when empty and available (env KUBECONFIG)")
	useFixture := flag.Bool("fixture", false, "serve a made-up cluster instead of a real one")
	logLevel := flag.String("log-level", env("LOG_LEVEL", "info"), "debug, info, warn or error (env LOG_LEVEL)")
	showVersion := flag.Bool("version", false, "print version and exit")
	oidcIssuer := flag.String("oidc-issuer-url", env("OIDC_ISSUER_URL", ""), "OIDC issuer; enables login when set (env OIDC_ISSUER_URL)")
	oidcClientID := flag.String("oidc-client-id", env("OIDC_CLIENT_ID", ""), "OIDC client ID (env OIDC_CLIENT_ID)")
	oidcRedirect := flag.String("oidc-redirect-url", env("OIDC_REDIRECT_URL", ""), "external URL of /auth/callback (env OIDC_REDIRECT_URL)")
	oidcScopes := flag.String("oidc-scopes", env("OIDC_SCOPES", "openid profile email"), "space separated scopes (env OIDC_SCOPES)")
	oidcGroupsClaim := flag.String("oidc-groups-claim", env("OIDC_GROUPS_CLAIM", "groups"), "ID token claim with group names (env OIDC_GROUPS_CLAIM)")
	oidcGroups := flag.String("oidc-allowed-groups", env("OIDC_ALLOWED_GROUPS", ""), "comma separated groups allowed in; empty allows all (env OIDC_ALLOWED_GROUPS)")
	oidcEmails := flag.String("oidc-allowed-emails", env("OIDC_ALLOWED_EMAILS", ""), "comma separated emails allowed in (env OIDC_ALLOWED_EMAILS)")
	approvals := flag.Bool("oidc-approvals", env("OIDC_APPROVALS", "") == "true",
		"let signed-in users approve remediations with their own Kubernetes rights; the API server must trust the OIDC issuer and client ID (env OIDC_APPROVALS)")
	editing := flag.Bool("oidc-editing", env("OIDC_EDITING", "") == "true",
		"let signed-in users change checks, runbooks and policies with their own Kubernetes rights; needs the same as -oidc-approvals (env OIDC_EDITING)")
	flag.Parse()

	if *showVersion {
		fmt.Printf("kur8io-ui %s (%s)\n", version.Version, version.Commit)
		return nil
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(*logLevel)); err != nil {
		return fmt.Errorf("parsing log level: %w", err)
	}
	writes := *approvals || *editing
	if writes && *oidcIssuer == "" && !*useFixture {
		return errors.New("-oidc-approvals and -oidc-editing need OIDC login")
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var (
		idx     *model.Index
		hub     *api.Hub
		backend api.Backend
		start   func(context.Context) error
		asUser  interface {
			api.Approver
			api.Editor
		}
	)
	if *useFixture {
		src, err := fixture.New(time.Now())
		if err != nil {
			return err
		}
		src.OnChange = func() {
			idx.Invalidate()
			hub.Notify()
		}
		backend, asUser = src, src
		slog.Warn("fixture mode: serving a made-up cluster")
	} else {
		cfg, err := kube.RestConfig(*kubeconfig)
		if err != nil {
			return err
		}
		cache, err := kube.New(cfg, func() {
			idx.Invalidate()
			hub.Notify()
		})
		if err != nil {
			return err
		}
		backend, start = cache, cache.Start
		asUser = kube.NewAsUser(cfg)
	}
	idx = model.NewIndex(backend)
	hub = api.NewHub(idx.Generation, time.Second)

	mux := http.NewServeMux()
	srv := api.New(idx, backend, hub, *useFixture)
	srv.Register(mux)
	if *useFixture {
		srv.EnableApprovals(fixture.Token, asUser)
		srv.EnableEditing(fixture.Token, asUser)
	}
	mux.Handle("/", web.Handler())
	var handler http.Handler = mux
	if *oidcIssuer != "" {
		// Secrets come only from the environment, never from flags (they
		// would show in the process list).
		a, err := auth.New(ctx, auth.Config{
			IssuerURL:     *oidcIssuer,
			ClientID:      *oidcClientID,
			ClientSecret:  os.Getenv("OIDC_CLIENT_SECRET"),
			RedirectURL:   *oidcRedirect,
			Scopes:        strings.Fields(strings.ReplaceAll(*oidcScopes, ",", " ")),
			GroupsClaim:   *oidcGroupsClaim,
			AllowedGroups: splitList(*oidcGroups),
			AllowedEmails: splitList(*oidcEmails),
			SessionKey:    []byte(os.Getenv("SESSION_KEY")),
			KeepToken:     writes && !*useFixture,
		})
		if err != nil {
			return err
		}
		a.Register(mux)
		handler = a.Middleware(mux)
		if *approvals && !*useFixture {
			srv.EnableApprovals(a.Token, asUser)
			slog.Info("approvals enabled: users act with their own Kubernetes rights")
		}
		if *editing && !*useFixture {
			srv.EnableEditing(a.Token, asUser)
			slog.Info("editing enabled: users act with their own Kubernetes rights")
		}
		slog.Info("oidc login enabled", "issuer", *oidcIssuer)
	}

	// Requests (SSE streams in particular) end when the process is stopping.
	httpSrv := &http.Server{
		Addr: *listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	errc := make(chan error, 2)
	go func() {
		slog.Info("listening", "addr", httpSrv.Addr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- fmt.Errorf("serving %s: %w", httpSrv.Addr, err)
		}
	}()
	if start != nil {
		go func() {
			t := time.Now()
			if err := start(ctx); err != nil {
				if ctx.Err() == nil {
					errc <- fmt.Errorf("starting cache: %w", err)
				}
				return
			}
			slog.Info("caches synced", "took", time.Since(t).Round(time.Millisecond), "kuratio", backend.Installed())
		}()
	}
	slog.Info("starting kur8io-ui", "version", version.Version, "commit", version.Commit)

	select {
	case <-ctx.Done():
	case err := <-errc:
		stop()
		return err
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutCtx); err != nil {
		slog.Warn("shutting down", "err", err)
	}
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
