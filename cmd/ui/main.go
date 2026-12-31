// Command ui serves a web UI for Kuratio.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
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

	"k8s.io/client-go/rest"

	"github.com/mnorrsken/kur8io/internal/ui/api"
	"github.com/mnorrsken/kur8io/internal/ui/auth"
	"github.com/mnorrsken/kur8io/internal/ui/fixture"
	"github.com/mnorrsken/kur8io/internal/ui/kube"
	"github.com/mnorrsken/kur8io/internal/ui/model"
	"github.com/mnorrsken/kur8io/internal/ui/web"
	"github.com/mnorrsken/kur8io/internal/version"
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
	workloads := flag.Bool("workloads", env("WORKLOADS", "") == "true",
		"show Kuratio Workloads: each user sees the namespaces that Kubernetes lets them read; needs a login (env WORKLOADS)")
	namespace := flag.String("namespace", env("POD_NAMESPACE", ""), "with -workloads: the namespace that Kuratio Workloads runs in (env POD_NAMESPACE)")
	var osLogin openShiftLogin
	flag.StringVar(&osLogin.clientID, "openshift-client-id", env("OPENSHIFT_CLIENT_ID", ""),
		"with -workloads: name of the OAuthClient; enables the login with OpenShift's own OAuth server (env OPENSHIFT_CLIENT_ID)")
	flag.StringVar(&osLogin.redirectURL, "openshift-redirect-url", env("OPENSHIFT_REDIRECT_URL", ""), "external URL of /auth/callback (env OPENSHIFT_REDIRECT_URL)")
	flag.StringVar(&osLogin.caFile, "openshift-ca-file", env("OPENSHIFT_CA_FILE", ""),
		"file with more CA certificates to trust for the OAuth server (env OPENSHIFT_CA_FILE)")
	flag.Parse()

	if *showVersion {
		fmt.Println("Kuratio UI", version.String())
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
	if err := checkWorkloads(*workloads, *useFixture, *namespace, *oidcIssuer, osLogin.clientID, *editing); err != nil {
		return err
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var (
		idx *model.Index
		hub *api.Hub
	)
	src, err := open(*useFixture, *workloads, *kubeconfig, *namespace, func() {
		idx.Invalidate()
		hub.Notify()
	})
	if err != nil {
		return err
	}
	backend, asUser := src.backend, src.asUser
	idx = src.idx
	hub = api.NewHub(idx.Generation, time.Second)

	mux := http.NewServeMux()
	srv := api.New(idx, backend, hub, *useFixture)
	var handler http.Handler = mux
	switch {
	case *useFixture && *workloads:
		srv.EnableTenants(fixture.UserToken, asUser, asUser)
		src.made.RegisterLogin(mux)
	case *useFixture:
		srv.EnableApprovals(fixture.Token, asUser)
		srv.EnableEditing(fixture.Token, asUser)
	}
	if osLogin.clientID != "" && !*useFixture {
		a, err := osLogin.auth(ctx, src)
		if err != nil {
			return err
		}
		a.Register(mux)
		handler = a.Middleware(mux)
		srv.EnableTenants(a.Token, asUser, asUser)
		slog.Info("openshift login enabled", "client", osLogin.clientID)
	}
	if *oidcIssuer != "" && (!*workloads || !*useFixture) {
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
			TokenForAll:   *workloads,
		})
		if err != nil {
			return err
		}
		a.Register(mux)
		handler = a.Middleware(mux)
		if *workloads {
			srv.EnableTenants(a.Token, asUser, asUser)
		}
		if *approvals && !*workloads && !*useFixture {
			srv.EnableApprovals(a.Token, asUser)
			slog.Info("approvals enabled: users act with their own Kubernetes rights")
		}
		if *editing && !*useFixture {
			srv.EnableEditing(a.Token, asUser)
			slog.Info("editing enabled: users act with their own Kubernetes rights")
		}
		slog.Info("oidc login enabled", "issuer", *oidcIssuer)
	}
	srv.Register(mux)
	mux.Handle("/", web.Handler())
	slog.Info("starting Kuratio UI", "version", version.Version, "commit", version.Commit)
	return serve(ctx, *listen, handler, src)
}

// serve answers requests until ctx ends, and starts reading the source.
func serve(ctx context.Context, listen string, handler http.Handler, src *source) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	// Requests (SSE streams in particular) end when the process is stopping.
	httpSrv := &http.Server{
		Addr: listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	errc := make(chan error, 2)
	go func() {
		slog.Info("listening", "addr", httpSrv.Addr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- fmt.Errorf("serving %s: %w", httpSrv.Addr, err)
		}
	}()
	if start := src.start; start != nil {
		go func() {
			t := time.Now()
			if err := start(ctx); err != nil {
				if ctx.Err() == nil {
					errc <- fmt.Errorf("starting cache: %w", err)
				}
				return
			}
			slog.Info("caches synced", "took", time.Since(t).Round(time.Millisecond), "kuratio", src.backend.Installed())
		}()
	}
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

// source is where the objects come from: a cluster, or a made-up one.
type source struct {
	idx     *model.Index
	backend api.Backend
	asUser  interface {
		api.Approver
		api.Editor
		api.Reader
	}
	// made is the made-up cluster. The rest is only for a real one.
	made   *fixture.Source
	start  func(context.Context) error
	cfg    *rest.Config
	whoAmI func(ctx context.Context, token string) (string, error)
}

// open prepares the source; start reads it. changed is called on every change.
func open(made, workloads bool, kubeconfig, namespace string, changed func()) (*source, error) {
	var s source
	if made {
		load := fixture.New
		if workloads {
			load, namespace = fixture.NewWorkloads, fixture.WorkloadsNamespace
		}
		src, err := load(time.Now())
		if err != nil {
			return nil, err
		}
		src.OnChange = changed
		s.made, s.backend, s.asUser = src, src, src
		slog.Warn("fixture mode: serving a made-up cluster")
	} else {
		cfg, err := kube.RestConfig(kubeconfig)
		if err != nil {
			return nil, err
		}
		var cache *kube.Cache
		user := kube.NewAsUser(cfg)
		if workloads {
			user = kube.NewAsUserOfWorkloads(cfg)
			cache, err = kube.NewWorkloads(cfg, namespace, changed)
		} else {
			cache, err = kube.New(cfg, changed)
		}
		if err != nil {
			return nil, err
		}
		s.backend, s.start, s.asUser, s.cfg, s.whoAmI = cache, cache.Start, user, cfg, user.WhoAmI
	}
	s.idx = model.NewIndex(s.backend)
	if workloads {
		s.idx = model.NewTenantIndex(s.backend, namespace)
	}
	return &s, nil
}

// checkWorkloads refuses settings of Kuratio Workloads that would show a team's
// objects to others, or do nothing.
func checkWorkloads(on, made bool, namespace, oidcIssuer, openShiftClient string, editing bool) error {
	switch {
	case !on && openShiftClient != "":
		return errors.New("-openshift-client-id needs -workloads")
	case !on:
		return nil
	case editing:
		return errors.New("-oidc-editing does not work with -workloads")
	case made:
		return nil
	case namespace == "":
		return errors.New("-workloads needs -namespace")
	case oidcIssuer == "" && openShiftClient == "":
		return errors.New("-workloads needs a login: -openshift-client-id or -oidc-issuer-url")
	case oidcIssuer != "" && openShiftClient != "":
		return errors.New("set only one login: -openshift-client-id or -oidc-issuer-url")
	}
	return nil
}

// openShiftLogin is the login with OpenShift's own OAuth server.
type openShiftLogin struct {
	clientID, redirectURL, caFile string
}

func (o openShiftLogin) auth(ctx context.Context, src *source) (*auth.Auth, error) {
	client, err := rest.HTTPClientFor(src.cfg)
	if err != nil {
		return nil, fmt.Errorf("creating the api client: %w", err)
	}
	oauth, err := o.oauthClient(src.cfg)
	if err != nil {
		return nil, err
	}
	return auth.NewOpenShift(ctx, auth.Config{
		ClientID: o.clientID,
		// Secrets come only from the environment, as for OIDC.
		ClientSecret: os.Getenv("OPENSHIFT_CLIENT_SECRET"),
		RedirectURL:  o.redirectURL,
		SessionKey:   []byte(os.Getenv("SESSION_KEY")),
		TokenForAll:  true,
	}, auth.OpenShift{APIURL: src.cfg.Host, API: client, OAuth: oauth, WhoAmI: src.whoAmI})
}

// oauthClient trusts the system's CAs, those of the API server, which on
// OpenShift include that of the default router, and those in caFile.
func (o openShiftLogin) oauthClient(cfg *rest.Config) (*http.Client, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("reading the system's CAs: %w", err)
	}
	pool.AppendCertsFromPEM(cfg.CAData)
	for _, file := range []string{cfg.CAFile, o.caFile} {
		if file == "" {
			continue
		}
		pem, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("reading CA file: %w", err)
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificate in CA file %s", file)
		}
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return &http.Client{Transport: t, Timeout: 30 * time.Second}, nil
}

func splitList(s string) []string {
	var out []string
	for v := range strings.SplitSeq(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
