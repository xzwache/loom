package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/xzwache/loom/internal/app"
	"github.com/xzwache/loom/internal/claudecode"
	"github.com/xzwache/loom/internal/config"
	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/provider"
)

// modelAccess is what a conversation needs to reach its models.
type modelAccess struct {
	catalog *provider.Catalog
	redact  func(string) string
}

func newModelAccess(cfg config.Config, log *slog.Logger, e env) (modelAccess, error) {
	secrets := &provider.Secrets{}
	catalog, err := provider.NewCatalog(newProviders(cfg, secrets, log, e), cfg.ModelsByProvider())
	if err != nil {
		return modelAccess{}, err
	}
	return modelAccess{catalog: catalog, redact: secrets.Redact}, nil
}

func newProviders(cfg config.Config, secrets *provider.Secrets, log *slog.Logger, e env) provider.List {
	credentials := provider.Credentials{Dir: provider.CredentialsDir(app.UserDirs(e.getenv).State)}
	return provider.List{
		provider.NewAPIKey(provider.APIKeyOptions{
			Service:        provider.AnthropicAPI,
			EnvironmentKey: e.getenv(provider.AnthropicAPI.KeyVariable),
			Credentials:    credentials,
			Secrets:        secrets,
			NewClient: func(apiKey string) provider.APIClient {
				return e.newAnthropic(llm.AnthropicOptions{
					APIKey:     apiKey,
					Timeout:    cfg.RequestTimeout.Std(),
					MaxRetries: cfg.MaxRetries,
				})
			},
		}),
		provider.NewAPIKey(provider.APIKeyOptions{
			Service:        provider.OpenAIAPI,
			EnvironmentKey: e.getenv(provider.OpenAIAPI.KeyVariable),
			Credentials:    credentials,
			Secrets:        secrets,
			NewClient: func(apiKey string) provider.APIClient {
				return e.newOpenAI(llm.OpenAIOptions{
					APIKey:     apiKey,
					Timeout:    cfg.RequestTimeout.Std(),
					MaxRetries: cfg.MaxRetries,
				})
			},
		}),
		provider.NewClaudeCode(provider.ClaudeCodeOptions{
			Credentials: credentials,
			Version: func(ctx context.Context) (string, error) {
				return claudecode.Version(ctx, claudeProgram)
			},
			NewModel: func() llm.Model {
				return claudecode.New(claudecode.Options{Program: claudeProgram, Environment: os.Environ(), Log: log})
			},
		}),
	}
}

// claudeProgram is found on PATH.
const claudeProgram = "claude"
