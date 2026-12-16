// Package secret keeps credentials out of what loom prints, logs and saves.
package secret

import (
	"log/slog"
	"strings"
)

// Placeholder stands where a secret was.
const Placeholder = "[REDACTED]"

// Secret holds a sensitive string such as an API key. Formatting, logging and
// JSON encoding print the placeholder; only Reveal returns the value.
type Secret string

var _ slog.LogValuer = Secret("")

func (s Secret) Reveal() string               { return string(s) }
func (s Secret) String() string               { return s.mask() }
func (s Secret) GoString() string             { return s.mask() }
func (s Secret) LogValue() slog.Value         { return slog.StringValue(s.mask()) }
func (s Secret) MarshalText() ([]byte, error) { return []byte(s.mask()), nil }

// Redact replaces every occurrence of the secret in text.
func (s Secret) Redact(text string) string {
	if s == "" {
		return text
	}
	return strings.ReplaceAll(text, string(s), Placeholder)
}

func (s Secret) mask() string {
	if s == "" {
		return ""
	}
	return Placeholder
}
