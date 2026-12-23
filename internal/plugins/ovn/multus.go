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

package ovn

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

// DefaultMultusSocket is where OKD's Multus daemon listens. The CNI plugin
// that the container runtime starts for each pod only passes the call on to it.
const DefaultMultusSocket = "/run/multus/socket/multus.sock"

// multus asks the Multus daemon for its health. The daemon has no probe of
// its own on OKD, so nothing else sees that it hangs.
func (p *Plugin) multus(ctx context.Context, _ sdk.ProbeRequest) (sdk.Result, error) {
	if _, err := os.Stat(p.MultusSocket); errors.Is(err, fs.ErrNotExist) {
		return sdk.Result{OK: true, Values: map[string]any{"installed": false}}, nil
	} else if err != nil {
		return sdk.Result{}, fmt.Errorf("looking for the Multus socket: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, maxWait)
	defer cancel()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", p.MultusSocket)
		}}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://multus/healthz", nil)
	if err != nil {
		return sdk.Result{}, err
	}
	v := map[string]any{"installed": true}
	resp, err := client.Do(req)
	if errors.Is(err, fs.ErrPermission) {
		return sdk.Result{}, fmt.Errorf("asking Multus: %w", err)
	} else if err != nil {
		return sdk.Result{Error: "the Multus daemon does not answer: " + err.Error(), Values: v}, nil
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
	if resp.StatusCode != http.StatusOK {
		return sdk.Result{Error: "the Multus daemon answers " + resp.Status, Values: v}, nil
	}
	return sdk.Result{OK: true, Values: v}, nil
}
