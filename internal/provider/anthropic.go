package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/xzwache/loom/internal/llm"
)

const (
	AnthropicName = "anthropic"
	// AnthropicKeyVariable wins over a saved key.
	AnthropicKeyVariable = "ANTHROPIC_API_KEY"
)

// AnthropicClient is an Anthropic API client with a key.
type AnthropicClient interface {
	llm.Model
	ModelIDs(ctx context.Context) ([]string, error)
}

var _ AnthropicClient = (*llm.Anthropic)(nil)

type AnthropicOptions struct {
	EnvironmentKey string // the value of ANTHROPIC_API_KEY
	Credentials    Credentials
	Secrets        *Secrets
	NewClient      func(apiKey string) AnthropicClient
}

// Anthropic is the Anthropic API, paid with a Console API key.
type Anthropic struct {
	options AnthropicOptions
}

var _ Provider = (*Anthropic)(nil)

func NewAnthropic(options AnthropicOptions) *Anthropic {
	options.Secrets.Add(options.EnvironmentKey)
	return &Anthropic{options: options}
}

type anthropicCredential struct {
	APIKey string `json:"api_key"`
}

func (a *Anthropic) Name() string  { return AnthropicName }
func (a *Anthropic) Title() string { return "Anthropic API key" }

func (a *Anthropic) Status(context.Context) (Status, error) {
	saved, err := a.savedKey()
	if a.options.EnvironmentKey != "" {
		status := Status{SignedIn: true, Account: AnthropicKeyVariable}
		switch {
		case err != nil:
			status.Detail = err.Error()
		case saved != "":
			status.Detail = "the saved key is not used"
		}
		return status, nil
	}
	if err != nil {
		return Status{}, err
	}
	if saved == "" {
		return Status{Detail: noKey}, nil
	}
	return Status{SignedIn: true, Account: "saved key"}, nil
}

const noKey = AnthropicKeyVariable + " is not set and no key is saved; run `loom login " + AnthropicName + "`"

// SignIn saves the key only after the API took it.
func (a *Anthropic) SignIn(ctx context.Context, terminal Terminal) error {
	terminal.Say("Create a key at https://platform.claude.com/settings/keys")
	answer, err := terminal.AskSecret("Anthropic API key (not shown): ")
	if err != nil {
		return err
	}
	key := strings.TrimSpace(answer)
	if err := checkKey(key); err != nil {
		return err
	}
	a.options.Secrets.Add(key)
	if err := a.tryKey(ctx, key); err != nil {
		return fmt.Errorf("key not saved: %w", err)
	}
	if err := a.options.Credentials.Save(AnthropicName, anthropicCredential{APIKey: key}); err != nil {
		return err
	}
	if a.options.EnvironmentKey != "" {
		terminal.Say("Saved, but " + AnthropicKeyVariable + " is set and wins over the saved key.")
		return nil
	}
	terminal.Say("Saved.")
	return nil
}

func (a *Anthropic) tryKey(ctx context.Context, key string) error {
	_, err := a.options.NewClient(key).ModelIDs(ctx)
	var apiError *llm.APIError
	if errors.As(err, &apiError) && apiError.StatusCode == http.StatusUnauthorized {
		return errors.New("the API does not accept it")
	}
	return err
}

// checkKey catches a bad paste before it is sent anywhere.
func checkKey(key string) error {
	if key == "" {
		return errors.New("no key given")
	}
	for _, r := range key {
		if r > unicode.MaxASCII || !unicode.IsGraphic(r) || unicode.IsSpace(r) {
			return errors.New("that is not an API key: it has spaces or special characters")
		}
	}
	return nil
}

func (a *Anthropic) SignOut(context.Context) error {
	err := a.options.Credentials.Delete(AnthropicName)
	if isNotSavedError(err) {
		return ErrNotSignedIn
	}
	return err
}

func (a *Anthropic) ModelIDs(ctx context.Context) ([]string, error) {
	client, err := a.client()
	if err != nil {
		return nil, err
	}
	return client.ModelIDs(ctx)
}

func (a *Anthropic) NewModel(context.Context) (llm.Model, error) {
	return a.client()
}

// client reads the saved key even when it is not used, so that the trace hides
// it too. Status shows the error when that key cannot be read.
func (a *Anthropic) client() (AnthropicClient, error) {
	saved, err := a.savedKey()
	key := a.options.EnvironmentKey
	if key == "" {
		if err != nil {
			return nil, err
		}
		key = saved
	}
	if key == "" {
		return nil, fmt.Errorf("%w: %s", ErrNotSignedIn, noKey)
	}
	return a.options.NewClient(key), nil
}

// savedKey is "" when no key is saved.
func (a *Anthropic) savedKey() (string, error) {
	var saved anthropicCredential
	err := a.options.Credentials.Load(AnthropicName, &saved)
	if isNotSavedError(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	a.options.Secrets.Add(saved.APIKey)
	return saved.APIKey, nil
}
