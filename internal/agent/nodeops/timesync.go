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

	"github.com/mnorrsken/kur8io/internal/agent/timesync"
)

// RestartTimeSync restarts the node's time synchronization service. On its
// start it asks its time servers anew and, as distributions configure it,
// sets a clock that is far off at once.
func (o *Ops) RestartTimeSync(ctx context.Context, dryRun bool) (string, error) {
	if o.Units == nil {
		return "", errors.New("systemd is not available")
	}
	unit, st, err := timesync.Find(ctx, o.Units)
	if err != nil {
		return "", err
	}
	if unit == "" {
		return "", errors.New("the node has no time synchronization service that is enabled")
	}
	if dryRun {
		return fmt.Sprintf("dry run: would restart %s, now %s (%s)", unit, st.ActiveState, st.SubState), nil
	}
	if err := o.Units.Restart(ctx, unit); err != nil {
		return "", err
	}
	return "restarted " + unit, nil
}
