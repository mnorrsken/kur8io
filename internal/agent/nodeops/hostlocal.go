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

package nodeops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mnorrsken/kur8io/internal/agent/hostlocal"
)

// ReleaseStaleIPs removes the host-local allocations on this node that
// belong to no pod sandbox and are older than hostlocal.MinAge. It refuses
// when the runtime lists no sandbox at all: a runtime that answers with an
// empty list by mistake would otherwise release every address.
func (o *Ops) ReleaseStaleIPs(ctx context.Context, now time.Time, dryRun bool) (string, error) {
	nets, err := hostlocal.Discover(o.HostRoot, o.Distro.CNIConfDirs)
	if err != nil {
		return "", fmt.Errorf("reading the allocations: %w", err)
	}
	rs, done, err := o.runtime(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	sandboxes, err := hostlocal.Sandboxes(ctx, rs)
	if err != nil {
		return "", err
	}
	if len(sandboxes) == 0 {
		return "", errors.New("the container runtime lists no pod sandbox; not releasing anything")
	}
	var released []string
	var errs []error
	for _, n := range nets {
		for _, a := range hostlocal.Stale(n, sandboxes, now) {
			if !dryRun {
				if err := hostlocal.Release(a); err != nil {
					errs = append(errs, fmt.Errorf("%s (%s): %w", a.IP, n.Name, err))
					continue
				}
			}
			released = append(released, fmt.Sprintf("%s (%s, container %s)", a.IP, n.Name, short(a.ContainerID)))
		}
	}
	verb := "released"
	if dryRun {
		verb = "would release"
	}
	msg := fmt.Sprintf("%s %d stale allocations", verb, len(released))
	if len(released) > 0 {
		msg += ": " + strings.Join(released, ", ")
	}
	return msg, errors.Join(errs...)
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
