package providertest

import (
	"context"

	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/provider"
)

// Provider is always signed in and answers with Model. Methods it does not
// define panic.
type Provider struct {
	provider.Provider
	ProviderName string
	Model        llm.Model
	// Err fails NewModel.
	Err error
	// Asked counts the calls of NewModel.
	Asked int
}

func (p *Provider) Name() string  { return p.ProviderName }
func (p *Provider) Title() string { return "Test " + p.ProviderName }

func (p *Provider) NewModel(context.Context) (llm.Model, error) {
	p.Asked++
	if p.Err != nil {
		return nil, p.Err
	}
	return p.Model, nil
}

// Info is a model as large as today's, with every effort.
func Info(id string) llm.ModelInfo {
	return llm.ModelInfo{ID: id, ContextWindow: 1_000_000, MaxOutputTokens: 128_000, Efforts: llm.AllEfforts()}
}

// Catalog has one provider, "test", whose models all answer with model.
func Catalog(model llm.Model, ids ...string) *provider.Catalog {
	infos := make([]llm.ModelInfo, 0, len(ids))
	for _, id := range ids {
		infos = append(infos, Info(id))
	}
	test := &Provider{ProviderName: "test", Model: model}
	catalog, err := provider.NewCatalog(provider.List{test}, map[string][]llm.ModelInfo{"test": infos})
	if err != nil {
		panic(err) // the only provider is the one it has
	}
	return catalog
}
