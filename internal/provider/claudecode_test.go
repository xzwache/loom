package provider_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/llm/llmtest"
	"github.com/xzwache/loom/internal/provider"
)

func newClaudeCode(t *testing.T, versionErr error) *provider.ClaudeCode {
	t.Helper()
	return provider.NewClaudeCode(provider.ClaudeCodeOptions{
		Credentials: provider.Credentials{Dir: filepath.Join(t.TempDir(), "credentials")},
		Version: func(context.Context) (string, error) {
			return "2.1.347", versionErr
		},
		NewModel: func() llm.Model { return llmtest.NewReplay() },
	})
}

func TestClaudeCodeIsOffUntilTurnedOn(t *testing.T) {
	ctx := context.Background()
	p := newClaudeCode(t, nil)
	if _, err := p.NewModel(ctx); !errors.Is(err, provider.ErrNotSignedIn) {
		t.Fatalf("NewModel before login: %v", err)
	}

	terminal, err := signIn(t, p, "y")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(terminal.Output.String(), "has not approved loom") {
		t.Errorf("sign-in did not say where loom stands:\n%s", terminal.Output.String())
	}
	status, err := p.Status(ctx)
	if err != nil || !status.SignedIn || status.Account != "claude 2.1.347" {
		t.Errorf("status %+v, %v", status, err)
	}
	if _, err := p.NewModel(ctx); err != nil {
		t.Errorf("NewModel after login: %v", err)
	}

	if err := p.SignOut(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.SignOut(ctx); !errors.Is(err, provider.ErrNotSignedIn) {
		t.Errorf("second SignOut: %v", err)
	}
	if _, err := p.NewModel(ctx); !errors.Is(err, provider.ErrNotSignedIn) {
		t.Errorf("NewModel after logout: %v", err)
	}
}

func TestClaudeCodeStaysOffWithoutAYes(t *testing.T) {
	p := newClaudeCode(t, nil)
	if _, err := signIn(t, p, ""); err == nil {
		t.Fatal("no error")
	}
	if status, _ := p.Status(context.Background()); status.SignedIn {
		t.Error("on without a yes")
	}
}

func TestClaudeCodeNeedsAWorkingClaude(t *testing.T) {
	missing := errors.New(`exec: "claude": executable file not found in $PATH`)
	p := newClaudeCode(t, missing)
	if _, err := signIn(t, p, "y"); !errors.Is(err, missing) {
		t.Errorf("sign-in: %v", err)
	}
}
