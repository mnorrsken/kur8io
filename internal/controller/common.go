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

package controller

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// Reasons of the Ready condition.
const (
	ReasonValid   = "Valid"
	ReasonInvalid = "Invalid"
)

// Event reasons.
const (
	EventInvalid = "Invalid"
	EventValid   = "Valid"
)

// maxConditionMessage keeps condition messages readable in kubectl output.
// The API allows 32768 bytes.
const maxConditionMessage = 1024

// setReady sets the Ready condition from a list of problems with the spec and
// reports whether the condition changed.
func setReady(conds *[]metav1.Condition, generation int64, problems []string) bool {
	c := metav1.Condition{
		Type:               kur8iov1alpha1.ConditionReady,
		Status:             metav1.ConditionTrue,
		Reason:             ReasonValid,
		Message:            "spec is valid",
		ObservedGeneration: generation,
	}
	if len(problems) > 0 {
		c.Status = metav1.ConditionFalse
		c.Reason = ReasonInvalid
		c.Message = cut(strings.Join(problems, "; "), maxConditionMessage)
	}
	return meta.SetStatusCondition(conds, c)
}

// isReady reports whether an object's Ready condition is True for its
// current generation.
func isReady(conds []metav1.Condition, generation int64) bool {
	c := meta.FindStatusCondition(conds, kur8iov1alpha1.ConditionReady)
	return c != nil && c.Status == metav1.ConditionTrue && c.ObservedGeneration == generation
}

// cut shortens s to at most n bytes on a rune boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := n - 3
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i] + "..."
}

func problemf(format string, args ...any) string { return fmt.Sprintf(format, args...) }
