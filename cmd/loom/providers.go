package main

import (
	"github.com/xzwache/loom/internal/app"
	"github.com/xzwache/loom/internal/config"
	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/provider"
)

// modelAccess is what a conversation needs to reach its models.
type modelAccess struct {
	catalog *provider.Catalog
	redact  func(string) string
}

func newModelAccess(cfg config.Config, e env) (modelAccess, error) {
	secrets := &provider.Secrets{}
	catalog, err := provider.NewCatalog(newProviders(cfg, secrets, e), cfg.ModelsByProvider())
	if err != nil {
		return modelAccess{}, err
	}
	return modelAccess{catalog: catalog, redact: secrets.Redact}, nil
}

func newProviders(cfg config.Config, secrets *provider.Secrets, e env) provider.List {
	credentials := provider.Credentials{Dir: provider.CredentialsDir(app.UserDirs(e.getenv).State)}
	return provider.List{
		provider.NewAnthropic(provider.AnthropicOptions{
			EnvironmentKey: e.getenv(provider.AnthropicKeyVariable),
			Credentials:    credentials,
			Secrets:        secrets,
			NewClient: func(apiKey string) provider.AnthropicClient {
				return e.newAnthropic(llm.AnthropicOptions{
					APIKey:     apiKey,
					Timeout:    cfg.RequestTimeout.Std(),
					MaxRetries: cfg.MaxRetries,
				})
			},
		}),
	}
}
