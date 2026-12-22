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

// Package timesync finds the node's time synchronization service.
package timesync

import (
	"context"
	"strings"

	"github.com/mnorrsken/kur8io/internal/agent/systemd"
)

// Units are the services that keep a node's clock right. The agent restarts
// no other for it.
var Units = []string{"chronyd.service", "chrony.service", "systemd-timesyncd.service", "ntpd.service", "ntp.service",
	"ntpsec.service", "openntpd.service"}

// Find returns the node's time synchronization service: the one that is
// active, or else one that is enabled and does not run. The name is empty
// without any, as on a virtual machine that gets its time from the host. A
// disabled service, and one systemd skips because it does not fit the node,
// are no fault and are not returned.
func Find(ctx context.Context, units systemd.Units) (string, systemd.State, error) {
	name, found := "", systemd.State{}
	for _, u := range Units {
		st, err := units.State(ctx, u)
		if err != nil {
			return "", systemd.State{}, err
		}
		if st.LoadState != "loaded" {
			continue
		}
		if st.ActiveState == "active" {
			return u, st, nil
		}
		if name == "" && strings.HasPrefix(st.UnitFileState, "enabled") && !st.ConditionFailed {
			name, found = u, st
		}
	}
	return name, found, nil
}
