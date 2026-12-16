package secret

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestSecretNeverPrints(t *testing.T) {
	const value = "sk-ant-very-secret"
	s := Secret(value)

	var logs bytes.Buffer
	slog.New(slog.NewTextHandler(&logs, nil)).Info("start", "key", s)
	jsonOut, err := json.Marshal(struct{ Key Secret }{s})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}

	outputs := map[string]string{
		"%v":   fmt.Sprintf("%v", s),
		"%#v":  fmt.Sprintf("%#v", s),
		"slog": logs.String(),
		"json": string(jsonOut),
	}
	for name, out := range outputs {
		if strings.Contains(out, value) {
			t.Errorf("%s output leaks the secret: %s", name, out)
		}
	}
	if got := s.Reveal(); got != value {
		t.Errorf("Reveal() = %q, want %q", got, value)
	}
}

func TestEmptySecretPrintsEmpty(t *testing.T) {
	if got := Secret("").String(); got != "" {
		t.Errorf(`Secret("").String() = %q, want ""`, got)
	}
}

func TestSecretRedact(t *testing.T) {
	if got := Secret("sk-1").Redact("key sk-1, again sk-1"); got != "key [REDACTED], again [REDACTED]" {
		t.Errorf("Redact = %q", got)
	}
	if got := Secret("").Redact("text"); got != "text" {
		t.Errorf("empty secret Redact = %q, want the text unchanged", got)
	}
}

func TestRedactorHidesEveryValueAdded(t *testing.T) {
	var redactor Redactor
	redactor.Add("sk-one")
	redactor.Add("")
	redactor.Add("sk-two")
	redactor.Add("sk-one")
	if got := redactor.Redact("sk-one and sk-two, not sk-three"); got != "[REDACTED] and [REDACTED], not sk-three" {
		t.Errorf("Redact = %q", got)
	}
}
