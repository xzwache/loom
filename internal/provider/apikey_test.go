package provider_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/llm/llmtest"
	"github.com/xzwache/loom/internal/provider"
	"github.com/xzwache/loom/internal/provider/providertest"
	"github.com/xzwache/loom/internal/secret"
)

// client is an API as one key sees it.
type client struct {
	*llmtest.Replay
	err error
}

func (c client) GetModelIDs(context.Context) ([]string, error) { return []string{"claude-a"}, c.err }

type apiKeyFixture struct {
	*provider.APIKey
	options provider.APIKeyOptions
	usedKey *string
	// apiError fails every request when set.
	apiError *error
}

func newAPIKey(t *testing.T, service provider.APIService, dir, environmentKey string) apiKeyFixture {
	t.Helper()
	usedKey := ""
	var apiError error
	options := provider.APIKeyOptions{
		Service:        service,
		EnvironmentKey: environmentKey,
		Credentials:    provider.Credentials{Dir: dir},
		Redactor:       &secret.Redactor{},
		NewClient: func(apiKey string) provider.APIClient {
			usedKey = apiKey
			return client{Replay: llmtest.NewReplay(), err: apiError}
		},
	}
	return apiKeyFixture{APIKey: provider.NewAPIKey(options), options: options, usedKey: &usedKey, apiError: &apiError}
}

func signIn(t *testing.T, p provider.Provider, answer string) (*providertest.ScriptedTerminal, error) {
	t.Helper()
	terminal := &providertest.ScriptedTerminal{Answers: []string{answer}}
	err := p.SignIn(context.Background(), terminal)
	return terminal, err
}

func TestAnthropicSignInThenOut(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "loom", "credentials")
	p := newAPIKey(t, provider.AnthropicAPI, dir, "")
	if status, err := p.Status(ctx); err != nil || status.SignedIn || !strings.Contains(status.Detail, "loom login anthropic") {
		t.Errorf("status before = %+v, %v; want not signed in, pointing to loom login", status, err)
	}

	terminal, err := signIn(t, p, "  sk-saved \n")
	if err != nil {
		t.Fatalf("SignIn error: %v", err)
	}
	if terminal.Secrets != 1 || strings.Contains(terminal.Output.String(), "sk-saved") {
		t.Errorf("the key was not asked as a secret, or was shown:\n%s", terminal.Output.String())
	}

	// Another loom process finds the key.
	next := newAPIKey(t, provider.AnthropicAPI, dir, "")
	want := provider.Status{SignedIn: true, Account: "saved key"}
	if status, err := next.Status(ctx); err != nil || status != want {
		t.Errorf("status after = %+v, %v; want %+v", status, err, want)
	}
	if _, err := next.NewModel(ctx); err != nil || *next.usedKey != "sk-saved" {
		t.Errorf("model key = %q, %v; want the saved key", *next.usedKey, err)
	}
	if got := next.options.Redactor.Redact("key=sk-saved"); got != "key=[REDACTED]" {
		t.Errorf("Redact = %q, want the saved key hidden", got)
	}

	if err := next.SignOut(ctx); err != nil {
		t.Fatalf("SignOut error: %v", err)
	}
	if _, err := next.NewModel(ctx); !errors.Is(err, provider.ErrNotSignedIn) || !strings.Contains(err.Error(), "loom login anthropic") {
		t.Errorf("NewModel after sign-out = %v, want ErrNotSignedIn, pointing to loom login", err)
	}
	if err := next.SignOut(ctx); !errors.Is(err, provider.ErrNotSignedIn) {
		t.Errorf("second SignOut = %v, want ErrNotSignedIn", err)
	}
}

func TestAnthropicEnvironmentKeyWins(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := newAPIKey(t, provider.AnthropicAPI, dir, "sk-environment")
	terminal, err := signIn(t, p, "sk-saved")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(terminal.Output.String(), "ANTHROPIC_API_KEY is set and wins") {
		t.Errorf("sign-in says %q, want that the environment wins", terminal.Output.String())
	}

	p = newAPIKey(t, provider.AnthropicAPI, dir, "sk-environment")
	want := provider.Status{SignedIn: true, Account: "ANTHROPIC_API_KEY", Detail: "the saved key is not used"}
	if status, err := p.Status(ctx); err != nil || status != want {
		t.Errorf("status = %+v, %v; want %+v", status, err, want)
	}
	if _, err := p.NewModel(ctx); err != nil || *p.usedKey != "sk-environment" {
		t.Errorf("model key = %q, %v; want the one from the environment", *p.usedKey, err)
	}
	if got := p.options.Redactor.Redact("sk-environment sk-saved"); got != "[REDACTED] [REDACTED]" {
		t.Errorf("Redact = %q, want both keys hidden", got)
	}
}

func TestAnthropicRefusesABadKey(t *testing.T) {
	for _, key := range []string{"", "   ", "sk one two", "sk-\x1b[200~x", "ключ"} {
		dir := t.TempDir()
		if _, err := signIn(t, newAPIKey(t, provider.AnthropicAPI, dir, ""), key); err == nil {
			t.Errorf("SignIn with %q: error = nil, want error", key)
		} else if strings.TrimSpace(key) != "" && strings.Contains(err.Error(), key) {
			t.Errorf("SignIn with %q: error %q repeats the answer", key, err)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("SignIn with %q saved %v, want nothing", key, entries)
		}
	}
}

func TestAnthropicDamagedFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "anthropic.json"), []byte(`sk-in-the-wrong-place`), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := newAPIKey(t, provider.AnthropicAPI, dir, "").Status(ctx)
	if err == nil || !strings.Contains(err.Error(), "is damaged") || strings.Contains(err.Error(), "sk-in") {
		t.Errorf("Status error = %v, want it to name the file and not quote it", err)
	}
	status, err := newAPIKey(t, provider.AnthropicAPI, dir, "sk-environment").Status(ctx)
	if err != nil || !status.SignedIn || !strings.Contains(status.Detail, "is damaged") {
		t.Errorf("status with an environment key = %+v, %v; want signed in, with the problem in Detail", status, err)
	}
}

func TestAnthropicTriesTheKeyBeforeSavingIt(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "refused", err: &llm.APIError{StatusCode: http.StatusUnauthorized}, want: "key not saved: the API does not accept it"},
		{name: "no network", err: errors.New("no route to host"), want: "key not saved: no route to host"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			p := newAPIKey(t, provider.AnthropicAPI, dir, "sk-environment")
			*p.apiError = tt.err
			_, err := signIn(t, p, "sk-typed")
			wantError(t, "SignIn", err, tt.want)
			if *p.usedKey != "sk-typed" {
				t.Errorf("tried key %q, want the typed one", *p.usedKey)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("saved %v, want nothing", entries)
			}
		})
	}
}

func TestNewModelHidesASavedKeyItDoesNotUse(t *testing.T) {
	dir := t.TempDir()
	if _, err := signIn(t, newAPIKey(t, provider.AnthropicAPI, dir, ""), "sk-saved"); err != nil {
		t.Fatal(err)
	}

	next := newAPIKey(t, provider.AnthropicAPI, dir, "sk-environment")
	if _, err := next.NewModel(context.Background()); err != nil || *next.usedKey != "sk-environment" {
		t.Fatalf("NewModel used key %q, error %v; want the environment's", *next.usedKey, err)
	}
	if got := next.options.Redactor.Redact("sk-environment sk-saved"); got != "[REDACTED] [REDACTED]" {
		t.Errorf("Redact = %q, want both keys hidden", got)
	}
}

func TestOpenAIKeepsItsOwnKey(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	openAI := newAPIKey(t, provider.OpenAIAPI, dir, "")
	if status, err := openAI.Status(ctx); err != nil || !strings.Contains(status.Detail, "OPENAI_API_KEY is not set") || !strings.Contains(status.Detail, "loom login openai") {
		t.Errorf("status before = %+v, %v; want OpenAI's variable and login", status, err)
	}
	terminal, err := signIn(t, openAI, "sk-openai")
	if err != nil {
		t.Fatalf("SignIn error: %v", err)
	}
	if output := terminal.Output.String(); !strings.Contains(output, "platform.openai.com/api-keys") || !strings.Contains(output, "OpenAI API key (not shown)") {
		t.Errorf("sign-in says %q, want OpenAI's key page and title", output)
	}
	if _, err := os.Stat(filepath.Join(dir, "openai.json")); err != nil {
		t.Errorf("no openai.json: %v", err)
	}
	if status, err := newAPIKey(t, provider.AnthropicAPI, dir, "").Status(ctx); err != nil || status.SignedIn {
		t.Errorf("Anthropic status = %+v, %v; want it apart from OpenAI's key", status, err)
	}
	environment := newAPIKey(t, provider.OpenAIAPI, dir, "sk-environment")
	if status, err := environment.Status(ctx); err != nil || status.Account != "OPENAI_API_KEY" {
		t.Errorf("status with OPENAI_API_KEY = %+v, %v; want it to win", status, err)
	}
}

func TestAKeySavedBeforeStillWorks(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "anthropic.json"), []byte(`{"api_key":"sk-old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := newAPIKey(t, provider.AnthropicAPI, dir, "")
	if _, err := p.NewModel(context.Background()); err != nil || *p.usedKey != "sk-old" {
		t.Errorf("model key = %q, %v; want the key saved before", *p.usedKey, err)
	}
}
