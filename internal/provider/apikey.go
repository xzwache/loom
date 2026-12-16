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

// APIService is an API that loom reaches with a key.
type APIService struct {
	Name  string
	Title string
	// KeyVariable wins over a saved key.
	KeyVariable string
	KeyPage     string
}

var (
	AnthropicAPI = APIService{
		Name:        "anthropic",
		Title:       "Anthropic API key",
		KeyVariable: "ANTHROPIC_API_KEY",
		KeyPage:     "https://platform.claude.com/settings/keys",
	}
	OpenAIAPI = APIService{
		Name:        "openai",
		Title:       "OpenAI API key",
		KeyVariable: "OPENAI_API_KEY",
		KeyPage:     "https://platform.openai.com/api-keys",
	}
)

// APIClient is an API client with a key.
type APIClient interface {
	llm.Model
	GetModelIDs(ctx context.Context) ([]string, error)
}

var (
	_ APIClient = (*llm.Anthropic)(nil)
	_ APIClient = (*llm.OpenAI)(nil)
)

type APIKeyOptions struct {
	Service        APIService
	EnvironmentKey string // the value of Service.KeyVariable
	Credentials    Credentials
	Secrets        *Secrets
	NewClient      func(apiKey string) APIClient
}

// APIKey is an API paid with an API key.
type APIKey struct {
	options APIKeyOptions
}

var _ Provider = (*APIKey)(nil)

func NewAPIKey(options APIKeyOptions) *APIKey {
	options.Secrets.Add(options.EnvironmentKey)
	return &APIKey{options: options}
}

type apiKeyCredential struct {
	APIKey string `json:"api_key"`
}

func (a *APIKey) Name() string  { return a.options.Service.Name }
func (a *APIKey) Title() string { return a.options.Service.Title }

func (a *APIKey) Status(context.Context) (Status, error) {
	saved, err := a.savedKey()
	if a.options.EnvironmentKey != "" {
		status := Status{SignedIn: true, Account: a.options.Service.KeyVariable}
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
		return Status{Detail: a.noKey()}, nil
	}
	return Status{SignedIn: true, Account: "saved key"}, nil
}

func (a *APIKey) noKey() string {
	return a.options.Service.KeyVariable + " is not set and no key is saved; run `loom login " + a.options.Service.Name + "`"
}

// SignIn saves the key only after the API took it.
func (a *APIKey) SignIn(ctx context.Context, terminal Terminal) error {
	terminal.Say("Create a key at " + a.options.Service.KeyPage)
	answer, err := terminal.AskSecret(a.options.Service.Title + " (not shown): ")
	if err != nil {
		return err
	}
	key := strings.TrimSpace(answer)
	if err := validateKey(key); err != nil {
		return err
	}
	a.options.Secrets.Add(key)
	if err := a.tryAuthorizeKey(ctx, key); err != nil {
		return fmt.Errorf("key not saved: %w", err)
	}
	if err := a.options.Credentials.Save(a.options.Service.Name, apiKeyCredential{APIKey: key}); err != nil {
		return err
	}
	if a.options.EnvironmentKey != "" {
		terminal.Say("Saved, but " + a.options.Service.KeyVariable + " is set and wins over the saved key.")
		return nil
	}
	terminal.Say("Saved.")
	return nil
}

func (a *APIKey) tryAuthorizeKey(ctx context.Context, key string) error {
	_, err := a.options.NewClient(key).GetModelIDs(ctx)
	var apiError *llm.APIError
	if errors.As(err, &apiError) && apiError.StatusCode == http.StatusUnauthorized {
		return errors.New("the API does not accept it")
	}
	return err
}

// validateKey catches a bad paste before it is sent anywhere.
func validateKey(key string) error {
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

func (a *APIKey) SignOut(context.Context) error {
	err := a.options.Credentials.Delete(a.options.Service.Name)
	if isNotSavedError(err) {
		return ErrNotSignedIn
	}
	return err
}

func (a *APIKey) GetModelIDs(ctx context.Context) ([]string, error) {
	client, err := a.client()
	if err != nil {
		return nil, err
	}
	return client.GetModelIDs(ctx)
}

func (a *APIKey) NewModel(context.Context) (llm.Model, error) {
	return a.client()
}

// client reads the saved key even when it is not used, so that the trace hides
// it too. Status shows the error when that key cannot be read.
func (a *APIKey) client() (APIClient, error) {
	saved, err := a.savedKey()
	key := a.options.EnvironmentKey
	if key == "" {
		if err != nil {
			return nil, err
		}
		key = saved
	}
	if key == "" {
		return nil, fmt.Errorf("%w: %s", ErrNotSignedIn, a.noKey())
	}
	return a.options.NewClient(key), nil
}

// savedKey is "" when no key is saved.
func (a *APIKey) savedKey() (string, error) {
	var saved apiKeyCredential
	err := a.options.Credentials.Load(a.options.Service.Name, &saved)
	if isNotSavedError(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	a.options.Secrets.Add(saved.APIKey)
	return saved.APIKey, nil
}
