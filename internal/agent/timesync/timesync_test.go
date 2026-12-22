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

package timesync

import (
	"context"
	"errors"
	"testing"

	"github.com/mnorrsken/kur8io/internal/agent/systemd"
)

type fakeUnits map[string]systemd.State

func (f fakeUnits) State(_ context.Context, unit string) (systemd.State, error) {
	if f == nil {
		return systemd.State{}, errors.New("no systemd")
	}
	if st, ok := f[unit]; ok {
		st.LoadState = "loaded"
		return st, nil
	}
	return systemd.State{LoadState: "not-found"}, nil
}

func (fakeUnits) Restart(context.Context, string) error { return nil }

func TestFind(t *testing.T) {
	const inactive, enabled = "inactive", "enabled"
	const chrony, timesyncd = "chrony.service", "systemd-timesyncd.service"
	stopped := systemd.State{ActiveState: inactive, UnitFileState: enabled}
	running := systemd.State{ActiveState: "active", UnitFileState: enabled}
	for _, c := range []struct {
		name  string
		units fakeUnits
		want  string
	}{
		{"none installed", fakeUnits{}, ""},
		{"running", fakeUnits{timesyncd: running}, timesyncd},
		{"stopped", fakeUnits{chrony: stopped}, chrony},
		{"failed", fakeUnits{chrony: {ActiveState: "failed", UnitFileState: enabled}}, chrony},
		{"another one runs", fakeUnits{chrony: stopped, timesyncd: running}, timesyncd},
		{"not enabled", fakeUnits{chrony: {ActiveState: inactive, UnitFileState: "disabled"}}, ""},
		{"running though disabled", fakeUnits{chrony: {ActiveState: "active", UnitFileState: "disabled"}}, chrony},
		{"not for a container", fakeUnits{timesyncd: {ActiveState: inactive, UnitFileState: enabled,
			ConditionFailed: true}}, ""},
	} {
		if got, _, err := Find(context.Background(), c.units); err != nil || got != c.want {
			t.Errorf("%s: %q %v, want %q", c.name, got, err, c.want)
		}
	}
	if _, _, err := Find(context.Background(), fakeUnits(nil)); err == nil {
		t.Error("no error without systemd")
	}
}
