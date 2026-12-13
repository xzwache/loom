package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/xzwache/loom/internal/llm"
)

// FoundModel is a model the catalog has, with its provider filled in.
type FoundModel struct {
	Ref  llm.ModelRef
	Info llm.ModelInfo
}

// Catalog knows which provider has which model. It never tries another
// provider when one fails.
type Catalog struct {
	providers   List
	models      map[string][]llm.ModelInfo // provider -> its models
	providersOf map[string][]string        // model -> providers that have it
}

// NewCatalog fails when models names a provider loom does not have.
func NewCatalog(providers List, models map[string][]llm.ModelInfo) (*Catalog, error) {
	for name := range models {
		if _, err := providers.Find(name); err != nil {
			return nil, fmt.Errorf("models: %w", err)
		}
	}
	c := &Catalog{providers: providers, models: models, providersOf: map[string][]string{}}
	for _, ref := range c.Models() {
		c.providersOf[ref.ID] = append(c.providersOf[ref.ID], ref.Provider)
	}
	return c, nil
}

// Models lists every model, in the order of the providers.
func (c *Catalog) Models() []llm.ModelRef {
	var refs []llm.ModelRef
	for _, name := range c.providers.Names() {
		for _, info := range c.models[name] {
			refs = append(refs, llm.ModelRef{Provider: name, ID: info.ID})
		}
	}
	return refs
}

// Find fills in the provider of a plain name. It fails when no provider has
// the model, or several do.
func (c *Catalog) Find(ref llm.ModelRef) (FoundModel, error) {
	if ref.Provider == "" {
		names := c.providersOf[ref.ID]
		switch len(names) {
		case 0:
			return FoundModel{}, fmt.Errorf(`no provider has model %q; add it to "models" in the user config`, ref.ID)
		case 1:
			ref.Provider = names[0]
		default:
			return FoundModel{}, fmt.Errorf(`model %q comes from several providers: %s; write {"provider": "%s", "id": "%s"}`,
				ref.ID, strings.Join(names, ", "), names[0], ref.ID)
		}
	}
	if _, err := c.providers.Find(ref.Provider); err != nil {
		return FoundModel{}, err
	}
	for _, info := range c.models[ref.Provider] {
		if info.ID == ref.ID {
			return FoundModel{Ref: ref, Info: info}, nil
		}
	}
	return FoundModel{}, fmt.Errorf(`provider %s has no model %q; add it to "models" in the user config`, ref.Provider, ref.ID)
}

// FindWithin is Find for a model that must come from this one provider.
func (c *Catalog) FindWithin(providerName string, ref llm.ModelRef) (FoundModel, error) {
	if ref.Provider != "" && ref.Provider != providerName {
		return FoundModel{}, fmt.Errorf("model %s is not from %s, the provider you use", ref, providerName)
	}
	return c.Find(llm.ModelRef{Provider: providerName, ID: ref.ID})
}

// NewModel makes the client that runs the model. It fails with ErrNotSignedIn
// when the provider is not signed in.
func (c *Catalog) NewModel(ctx context.Context, found FoundModel) (llm.Model, error) {
	p, err := c.providers.Find(found.Ref.Provider)
	if err != nil {
		return nil, err
	}
	model, err := p.NewModel(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.Title(), err)
	}
	return model, nil
}
