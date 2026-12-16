// Package provider connects loom to the services that run its models. Each
// Provider does two jobs: it signs the user in, and it makes the llm.Model that
// uses that sign-in.
//
// A model is named by an llm.ModelRef, the pair of provider and model id. The
// Catalog finds its provider; the agent loop gets an llm.Model and never learns
// which provider is behind it.
package provider

import (
	"context"
	"errors"

	"github.com/xzwache/loom/internal/llm"
)

type Provider interface {
	Name() string  // "chatgpt": in the config, and the login argument
	Title() string // "ChatGPT plan": what the menu shows

	// Status is for showing to the user; NewModel does its own check.
	Status(ctx context.Context) (Status, error)
	SignIn(ctx context.Context, terminal Terminal) error
	// SignOut fails with ErrNotSignedIn when there is nothing to remove.
	SignOut(ctx context.Context) error

	// GetModelIDs asks the service which models this sign-in may use.
	GetModelIDs(ctx context.Context) ([]string, error)
	// NewModel makes a client for all models of this provider. It fails with
	// ErrNotSignedIn, but does not ask the service whether the sign-in still
	// works.
	NewModel(ctx context.Context) (llm.Model, error)
}

var ErrNotSignedIn = errors.New("not signed in")

type Status struct {
	SignedIn bool
	Account  string // "you@example.com", or where the key comes from
	Detail   string // what to do to sign in, or a note
}

// Terminal is how a sign-in talks to the person. Tests and the TUI have their own.
type Terminal interface {
	Say(text string)
	Ask(question string) (string, error)
	AskSecret(question string) (string, error)
	OpenBrowser(url string) error
}
