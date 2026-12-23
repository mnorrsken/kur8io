/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/ // Package apiserver connects the controller and the node agent straight to
// API server endpoints, not through the kubernetes Service. The Service needs
// kube-proxy (or the CNI's replacement), and Kuratio must keep working when
// those are what is broken.
//
// The endpoints are tried in order for every new connection, so a local API
// server is used while it answers and the next endpoint when it does not. One
// that hangs still takes connections, because the kernel accepts them: when a
// connection ends without a byte from the server, its endpoint goes last for
// a while.
// TLS is checked against the name kubernetes.default.svc, which every API
// server certificate carries, so the endpoints can be plain IP addresses.
package apiserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/client-go/rest"
)

// ServerName is the name the API server certificate is checked against.
const ServerName = "kubernetes.default.svc"

// Local stands, in an endpoint list, for the endpoints on the node itself.
const Local = "local"

// DefaultDialTimeout bounds the connection attempt to each endpoint.
const DefaultDialTimeout = 3 * time.Second

// silentFor is how long an endpoint that took a connection and said nothing
// is tried after the others.
const silentFor = time.Minute

// Parse splits a comma-separated endpoint list and replaces Local with the
// local endpoints. Each endpoint is host:port. Duplicates are dropped.
func Parse(list string, local []string) ([]string, error) {
	var out []string
	for ep := range strings.SplitSeq(list, ",") {
		ep = strings.TrimSpace(ep)
		if ep == "" {
			continue
		}
		eps := []string{ep}
		if ep == Local {
			eps = local
		}
		for _, e := range eps {
			if _, port, err := net.SplitHostPort(e); err != nil || port == "" {
				return nil, fmt.Errorf("API server endpoint %q is not host:port", e)
			}
			if !slices.Contains(out, e) {
				out = append(out, e)
			}
		}
	}
	return out, nil
}

// Config returns a copy of base that connects through d. Credentials and the
// CA stay those of base.
func Config(base *rest.Config, d *Dialer) *rest.Config {
	cfg := rest.CopyConfig(base)
	cfg.Host = "https://" + ServerName
	cfg.APIPath = ""
	cfg.ServerName = ServerName
	cfg.Dial = d.DialContext
	// No proxy: Kuratio must not depend on one.
	cfg.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	return cfg
}

// Dialer connects to the first endpoint that accepts a connection: the
// configured Endpoints first, then the learned ones (SetLearned), then
// Fallback.
type Dialer struct {
	Endpoints []string
	// Fallback is tried last: the kubernetes Service, so an agent that has
	// learned nothing yet, such as a new kubeadm worker, can still connect.
	Fallback string
	// Timeout per endpoint; DefaultDialTimeout when zero.
	Timeout time.Duration
	// Log, if set, gets a line whenever the endpoint in use changes.
	Log logr.Logger

	mu      sync.Mutex
	last    string
	learned []string
	// silent has the endpoints that said nothing, and until when they go last.
	silent map[string]time.Time
}

// SetLearned sets the endpoints tried after Endpoints, such as the API
// servers listed in the kubernetes EndpointSlice.
func (d *Dialer) SetLearned(eps []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.learned = slices.Clone(eps)
}

// all is Endpoints followed by the learned endpoints not among them.
func (d *Dialer) all() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := slices.Clone(d.Endpoints)
	for _, ep := range append(slices.Clone(d.learned), d.Fallback) {
		if ep != "" && !slices.Contains(out, ep) {
			out = append(out, ep)
		}
	}
	return out
}

// Direct lists the endpoints tried before Fallback: the configured and the
// learned ones, which do not go through the kubernetes Service.
func (d *Dialer) Direct() []string {
	all := d.all()
	if d.Fallback != "" {
		all = slices.DeleteFunc(all, func(ep string) bool { return ep == d.Fallback })
	}
	return all
}

// HostPort returns host:port of a rest.Config's Host URL, with the scheme's
// default port, or "" if it has none.
func HostPort(host string) string {
	u, err := url.Parse(host)
	if err != nil || u.Host == "" {
		return ""
	}
	if u.Port() != "" {
		return u.Host
	}
	if u.Scheme == "http" {
		return net.JoinHostPort(u.Hostname(), "80")
	}
	return net.JoinHostPort(u.Hostname(), "443")
}

// order is all, with the silent endpoints last.
func (d *Dialer) order() []string {
	eps := d.all()
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	slices.SortStableFunc(eps, func(a, b string) int {
		as, bs := now.Before(d.silent[a]), now.Before(d.silent[b])
		switch {
		case as == bs:
			return 0
		case as:
			return 1
		}
		return -1
	})
	return eps
}

// heard records whether an endpoint said anything on a connection.
func (d *Dialer) heard(ep string, any bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if any {
		delete(d.silent, ep)
		return
	}
	if d.silent == nil {
		d.silent = map[string]time.Time{}
	}
	d.silent[ep] = time.Now().Add(silentFor)
}

// heardConn tells the Dialer whether the server said anything before the
// connection ended.
type heardConn struct {
	net.Conn
	report func(any bool)
	// once is for the first of: a byte from the server, or the end.
	once sync.Once
}

func (c *heardConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.once.Do(func() { c.report(true) })
	}
	return n, err
}

func (c *heardConn) Close() error {
	c.once.Do(func() { c.report(false) })
	return c.Conn.Close()
}

// DialContext ignores addr and dials the endpoints in order.
func (d *Dialer) DialContext(ctx context.Context, network, _ string) (net.Conn, error) {
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = DefaultDialTimeout
	}
	var errs []error
	for _, ep := range d.order() {
		var nd net.Dialer
		dctx, cancel := context.WithTimeout(ctx, timeout)
		conn, err := nd.DialContext(dctx, network, ep)
		cancel()
		if err == nil {
			d.use(ep)
			return &heardConn{Conn: conn, report: func(any bool) { d.heard(ep, any) }}, nil
		}
		errs = append(errs, err)
		if ctx.Err() != nil {
			break
		}
	}
	if len(errs) == 0 {
		return nil, errors.New("no API server endpoints are configured")
	}
	return nil, fmt.Errorf("no API server endpoint answers: %w", errors.Join(errs...))
}

// Current is the endpoint of the last connection, empty before the first.
func (d *Dialer) Current() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.last
}

func (d *Dialer) use(ep string) {
	d.mu.Lock()
	changed := d.last != ep
	prev := d.last
	d.last = ep
	d.mu.Unlock()
	if changed && d.Log.GetSink() != nil {
		d.Log.Info("Connecting to the API server", "endpoint", ep, "previous", prev)
	}
}
