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

package engine

import (
	"regexp"
	"unicode/utf8"
)

// MaxEvidenceBytes is the longest evidence value stored in an Incident. It
// matches the CRD's maxLength, which counts characters, so a value cut at
// this many bytes always fits.
const MaxEvidenceBytes = 1024

const redacted = "[REDACTED]"

// redactions run in order. Each replaces a secret-shaped part of the text and
// keeps enough around it to show what was there.
var redactions = []struct {
	re   *regexp.Regexp
	repl string
}{
	// PEM blocks: certificates and private keys.
	{regexp.MustCompile(`-----BEGIN [A-Z0-9 ]+-----[\s\S]*?-----END [A-Z0-9 ]+-----`), "[REDACTED PEM]"},
	// JSON Web Tokens, including Kubernetes ServiceAccount tokens.
	{regexp.MustCompile(`eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`), "[REDACTED JWT]"},
	// Credentials in URLs: scheme://user:password@host.
	{regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://)[^/\s:@]+:[^/\s@]+@`), "${1}" + redacted + "@"},
	// Authorization header values.
	{regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`), "${1} " + redacted},
	// key=value and key: value pairs whose key names a secret.
	{
		regexp.MustCompile(`(?i)\b([a-z0-9_.-]*(?:password|passwd|secret|token|apikey|api_key|api-key|access_key|private_key|credential)[a-z0-9_.-]*)("?\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;}]+)`),
		"${1}${2}" + redacted,
	},
}

// Redact removes secret-shaped text from an evidence value: PEM blocks,
// tokens, URL credentials and values of secret-named keys. It is a safety
// net, not a guarantee; evidence rules should not select secrets at all.
func Redact(s string) string {
	for _, r := range redactions {
		s = r.re.ReplaceAllString(s, r.repl)
	}
	return s
}

// Truncate cuts s to at most MaxEvidenceBytes on a rune boundary.
func Truncate(s string) string {
	if len(s) <= MaxEvidenceBytes {
		return s
	}
	const marker = "…"
	cut := MaxEvidenceBytes - len(marker)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + marker
}
