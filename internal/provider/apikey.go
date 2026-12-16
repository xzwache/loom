package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/secret"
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
	// Credentials are the key files. With a Keychain they are only read, for a
	// key saved before, until `loom login` moves it.
	Credentials Credentials
	// Keychain, when set, is where keys are saved.
	Keychain  *Keychain
	Redactor  *secret.Redactor
	NewClient func(apiKey string) APIClient
}

// APIKey is an API paid with an API key.
type APIKey struct {
	options APIKeyOptions
}

var _ Provider = (*APIKey)(nil)

func NewAPIKey(options APIKeyOptions) *APIKey {
	options.Redactor.Add(options.EnvironmentKey)
	return &APIKey{options: options}
}

type apiKeyCredential struct {
	APIKey string `json:"api_key"`
}

// credentialStore is Credentials or a Keychain.
type credentialStore interface {
	Load(providerName string, credential any) error
	Save(providerName string, credential any) error
	Delete(providerName string) error
}

func (a *APIKey) store() credentialStore {
	if a.options.Keychain != nil {
		return *a.options.Keychain
	}
	return a.options.Credentials
}

func (a *APIKey) Name() string  { return a.options.Service.Name }
func (a *APIKey) Title() string { return a.options.Service.Title }

func (a *APIKey) Status(context.Context) (Status, error) {
	saved, inFile, err := a.savedKey()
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
	status := Status{SignedIn: true, Account: "saved key"}
	if inFile {
		status.Detail = "saved in a file; `loom login " + a.options.Service.Name + "` moves it to the Keychain"
	}
	return status, nil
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
	a.options.Redactor.Add(key)
	if err := a.tryAuthorizeKey(ctx, key); err != nil {
		return fmt.Errorf("key not saved: %w", err)
	}
	if err := a.store().Save(a.options.Service.Name, apiKeyCredential{APIKey: key}); err != nil {
		return err
	}
	saved, err := a.deleteOldFile()
	if err != nil {
		return err
	}
	if a.options.EnvironmentKey != "" {
		saved += " " + a.options.Service.KeyVariable + " is set and wins over the saved key."
	}
	terminal.Say(saved)
	return nil
}

// deleteOldFile deletes the key file once the key is in the Keychain, and says
// where the key was saved.
func (a *APIKey) deleteOldFile() (string, error) {
	if a.options.Keychain == nil {
		return "Saved.", nil
	}
	err := a.options.Credentials.Delete(a.options.Service.Name)
	switch {
	case isNotSavedError(err):
		return "Saved in the Keychain.", nil
	case err != nil:
		return "", fmt.Errorf("saved in the Keychain, but the old key file is still there: %w", err)
	}
	return "Saved in the Keychain; the old key file is deleted.", nil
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

// SignOut deletes the key file too, so that an old key does not come back.
func (a *APIKey) SignOut(context.Context) error {
	stores := []credentialStore{a.options.Credentials}
	if a.options.Keychain != nil {
		stores = append(stores, *a.options.Keychain)
	}
	deleted := false
	var errs []error
	for _, store := range stores {
		err := store.Delete(a.options.Service.Name)
		switch {
		case err == nil:
			deleted = true
		case !isNotSavedError(err):
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if !deleted {
		return ErrNotSignedIn
	}
	return nil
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
	saved, _, err := a.savedKey()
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

// savedKey is "" when no key is saved. The bool is true for a key in a file
// while keys are saved in the Keychain.
func (a *APIKey) savedKey() (string, bool, error) {
	key, err := a.load(a.store())
	if a.options.Keychain == nil || key != "" || err != nil {
		return key, false, err
	}
	key, err = a.load(a.options.Credentials)
	return key, key != "", err
}

func (a *APIKey) load(store credentialStore) (string, error) {
	var saved apiKeyCredential
	err := store.Load(a.options.Service.Name, &saved)
	if isNotSavedError(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	a.options.Redactor.Add(saved.APIKey)
	return saved.APIKey, nil
}
