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
*/

package probe

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/mnorrsken/kur8io/internal/agent/timesync"
)

// maxClockServers bounds the API servers whose clock is read.
const maxClockServers = 5

// timeSync finds the node's time synchronization service and compares the
// node's clock with those of the API servers on other nodes, by the Date
// header they answer with. It adds:
//
//	unit           string  the service (see timesync.Find), empty without one
//	unitState      string  its active state
//	synchronized   bool    whether the kernel says the clock is synchronized;
//	                       chrony tells it only with rtcsync
//	servers        int     how many API servers on other nodes answered
//	offsetSeconds  double  how far the node's clock is ahead of most clocks
//	                       (its own and the servers'), to about a second; 0
//	                       without a server
//
// With one server there is no majority, and the node is taken to be wrong.
// The probe fails only when systemd cannot be asked, and then adds none.
func timeSync(ctx context.Context, env *Env, r Result) {
	if env.Units == nil {
		r.fail(errors.New("systemd is not available"))
		return
	}
	unit, st, err := timesync.Find(ctx, env.Units)
	if err != nil {
		r.fail(err)
		return
	}
	var eps []string
	if env.DirectEndpoints != nil {
		eps = env.DirectEndpoints()
	}
	offsets := clockOffsets(ctx, env, otherNodes(eps))
	r["unit"], r["unitState"], r["synchronized"] = unit, st.ActiveState, clockSynchronized()
	r["servers"], r["offsetSeconds"] = int64(len(offsets)), majorityOffset(offsets).Seconds()
}

// majorityOffset is the middle one of the offsets and the node's own, 0. Of
// two middle ones it is the larger, so that with one server the node counts
// as the one that is wrong.
func majorityOffset(offsets []time.Duration) time.Duration {
	all := append([]time.Duration{0}, offsets...)
	slices.Sort(all)
	hi := all[len(all)/2]
	if len(all)%2 == 1 {
		return hi
	}
	if lo := all[len(all)/2-1]; lo.Abs() > hi.Abs() {
		return lo
	}
	return hi
}

// otherNodes drops the endpoints on this node: they have its clock.
func otherNodes(eps []string) []string {
	own := map[string]bool{}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok {
				own[n.IP.String()] = true
			}
		}
	}
	var out []string
	for _, ep := range eps {
		host, _, err := net.SplitHostPort(ep)
		if err != nil {
			continue
		}
		if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || own[ip.String()]) {
			continue
		}
		out = append(out, ep)
	}
	return out[:min(len(out), maxClockServers)]
}

// clockOffsets asks each API server for the time. Those that do not answer
// are left out.
func clockOffsets(ctx context.Context, env *Env, eps []string) []time.Duration {
	if len(eps) == 0 {
		return nil
	}
	dir := env.ServiceAccountDir
	if dir == "" {
		dir = DefaultServiceAccountDir
	}
	pool := x509.NewCertPool()
	if ca, err := os.ReadFile(filepath.Join(dir, "ca.crt")); err != nil || !pool.AppendCertsFromPEM(ca) {
		return nil
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12,
			// Checked below, but not by the date: a clock that is far off
			// would fail the check it is to be found with. The request
			// carries no token.
			InsecureSkipVerify:    true, //nolint:gosec // verified in VerifyPeerCertificate
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error { return verifyAnyTime(pool, raw) },
		}}}
	var out []time.Duration
	for _, ep := range eps {
		if d, err := clockOffset(ctx, client, ep); err == nil {
			out = append(out, d)
		}
	}
	return out
}

// verifyAnyTime checks that the cluster CA signed the certificate, whatever
// its dates.
func verifyAnyTime(pool *x509.CertPool, raw [][]byte) error {
	if len(raw) == 0 {
		return errors.New("no certificate")
	}
	leaf, err := x509.ParseCertificate(raw[0])
	if err != nil {
		return err
	}
	between := x509.NewCertPool()
	for _, b := range raw[1:] {
		if c, err := x509.ParseCertificate(b); err == nil {
			between.AddCert(c)
		}
	}
	_, err = leaf.Verify(x509.VerifyOptions{Roots: pool, Intermediates: between,
		CurrentTime: leaf.NotBefore.Add(time.Second)})
	return err
}

// clockOffset is how far this node's clock is ahead of the server's. Any
// answer has a Date, also a 401.
func clockOffset(ctx context.Context, client *http.Client, ep string) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+ep+"/version", nil)
	if err != nil {
		return 0, err
	}
	before := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	took := time.Since(before)
	_ = resp.Body.Close()
	at, err := http.ParseTime(resp.Header.Get("Date"))
	if err != nil {
		return 0, fmt.Errorf("the API server's Date: %w", err)
	}
	// The header is cut to the second: on average half a second later.
	return before.Add(took / 2).Round(0).Sub(at.Add(500 * time.Millisecond)), nil
}
