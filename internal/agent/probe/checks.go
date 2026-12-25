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
	"fmt"
	"time"
)

// Unanswered is a check of the agent whose runs cannot say whether there is a
// fault.
type Unanswered struct {
	Check string
	// For is how long that has been so.
	For   time.Duration
	Error string
}

// agentChecks adds unanswered, the agent's checks without an answer.
func agentChecks(env *Env, r Result) {
	list := []any{}
	if env.Unanswered != nil {
		for _, u := range env.Unanswered() {
			list = append(list, map[string]any{"check": u.Check, "seconds": int64(u.For.Seconds()), "message": u.Error})
		}
	}
	r["unanswered"] = list
	if len(list) > 0 {
		r.fail(fmt.Errorf("%d checks have no answer", len(list)))
	}
}
