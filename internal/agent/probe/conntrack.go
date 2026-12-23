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
	"fmt"
)

// staleConntrack looks for UDP entries in the node's connection tracking
// table that send a Service's packets to an address that is no longer one of
// its endpoints:
//
//	stale    int, how many entries
//	entries  list of strings: the Service, the old address and the number of
//	         entries
//
// Without these fields nothing was looked at: the probe is turned off, the
// table cannot be read or the API is down.
func staleConntrack(ctx context.Context, env *Env, r Result) {
	if env.StaleConntrack == nil {
		return
	}
	stale, err := env.StaleConntrack(ctx)
	if err != nil {
		r.fail(err)
		return
	}
	total, names := 0, make([]any, len(stale))
	for i, s := range stale {
		total += s.Entries
		names[i] = s.String()
	}
	r["stale"], r["entries"] = int64(total), names
	if total > 0 {
		r.fail(fmt.Errorf("%d stale connection tracking entries", total))
	}
}
