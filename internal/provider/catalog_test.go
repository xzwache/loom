package provider_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/llm/llmtest"
	"github.com/xzwache/loom/internal/provider"
	"github.com/xzwache/loom/internal/provider/providertest"
)

// twoProviders share the model "both".
func twoProviders(t *testing.T) (catalog *provider.Catalog, anthropic, other *providertest.Provider) {
	t.Helper()
	anthropic = &providertest.Provider{ProviderName: "anthropic", Model: llmtest.NewReplay()}
	other = &providertest.Provider{ProviderName: "other", Model: llmtest.NewReplay()}
	small := llm.ModelInfo{ID: "small", ContextWindow: 1000, MaxOutputTokens: 100}
	catalog, err := provider.NewCatalog(provider.List{anthropic, other}, map[string][]llm.ModelInfo{
		"other":     {providertest.Info("both"), small},
		"anthropic": {providertest.Info("claude-x"), providertest.Info("both")},
	})
	if err != nil {
		t.Fatal(err)
	}
	return catalog, anthropic, other
}

func wantError(t *testing.T, what string, err error, want string) {
	t.Helper()
	if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
		t.Errorf("%s error = %v, want %q", what, err, want)
	}
}

func TestFind(t *testing.T) {
	catalog, _, _ := twoProviders(t)
	tests := []struct {
		name string
		ref  llm.ModelRef
		want llm.ModelRef
		err  string
	}{
		{name: "one provider has it", ref: llm.ModelRef{ID: "small"}, want: llm.ModelRef{Provider: "other", ID: "small"}},
		{name: "pair", ref: llm.ModelRef{Provider: "other", ID: "both"}, want: llm.ModelRef{Provider: "other", ID: "both"}},
		{name: "several have it", ref: llm.ModelRef{ID: "both"}, err: `several providers: anthropic, other; write {"provider": "anthropic", "id": "both"}`},
		{name: "none has it", ref: llm.ModelRef{ID: "nope"}, err: `no provider has model "nope"`},
		{name: "not from that provider", ref: llm.ModelRef{Provider: "other", ID: "claude-x"}, err: `provider other has no model "claude-x"`},
		{name: "unknown provider", ref: llm.ModelRef{Provider: "nope", ID: "both"}, err: `unknown provider "nope"; loom has: anthropic, other`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := catalog.Find(tt.ref)
			wantError(t, "Find", err, tt.err)
			if tt.err == "" && got.Ref != tt.want {
				t.Errorf("Find(%v) = %v, want %v", tt.ref, got.Ref, tt.want)
			}
		})
	}
}

func TestFindWithin(t *testing.T) {
	catalog, _, _ := twoProviders(t)
	tests := []struct {
		name string
		ref  llm.ModelRef
		err  string
	}{
		{name: "a shared name stays with the provider", ref: llm.ModelRef{ID: "both"}},
		{name: "pair", ref: llm.ModelRef{Provider: "other", ID: "small"}},
		{name: "another provider", ref: llm.ModelRef{Provider: "anthropic", ID: "both"}, err: "both (anthropic) is not from other"},
		{name: "a name only another provider has", ref: llm.ModelRef{ID: "claude-x"}, err: `provider other has no model "claude-x"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := catalog.FindWithin("other", tt.ref)
			wantError(t, "FindWithin", err, tt.err)
			if tt.err == "" && got.Ref != (llm.ModelRef{Provider: "other", ID: tt.ref.ID}) {
				t.Errorf("FindWithin(%v) = %v", tt.ref, got.Ref)
			}
		})
	}
}

func TestNewModel(t *testing.T) {
	ctx := context.Background()
	catalog, anthropic, other := twoProviders(t)
	small, err := catalog.Find(llm.ModelRef{ID: "small"})
	if err != nil || small.Info.ContextWindow != 1000 {
		t.Fatalf("Find = %+v, %v; want the small model's own numbers", small, err)
	}
	if model, err := catalog.NewModel(ctx, small); err != nil || model != other.Model {
		t.Errorf("NewModel = %v, %v; want the other provider's model", model, err)
	}

	other.Err = provider.ErrNotSignedIn
	_, err = catalog.NewModel(ctx, small)
	if !errors.Is(err, provider.ErrNotSignedIn) || !strings.Contains(err.Error(), "Test other") {
		t.Errorf("NewModel error = %v, want ErrNotSignedIn with the provider's title", err)
	}
	if anthropic.Asked != 0 {
		t.Error("anthropic was asked too: loom never changes provider by itself")
	}
}

func TestModelsKeepTheOrderOfTheProviders(t *testing.T) {
	catalog, _, _ := twoProviders(t)
	want := []llm.ModelRef{
		{Provider: "anthropic", ID: "claude-x"},
		{Provider: "anthropic", ID: "both"},
		{Provider: "other", ID: "both"},
		{Provider: "other", ID: "small"},
	}
	if got := catalog.Models(); !slices.Equal(got, want) {
		t.Errorf("Models() = %v, want %v", got, want)
	}
}

func TestNewCatalogRefusesAnUnknownProvider(t *testing.T) {
	_, err := provider.NewCatalog(provider.List{}, map[string][]llm.ModelInfo{"nope": {providertest.Info("x")}})
	wantError(t, "NewCatalog", err, `unknown provider "nope"`)
}
