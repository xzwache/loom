package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xzwache/loom/internal/config"
	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/llm/llmtest"
	"github.com/xzwache/loom/internal/provider"
	"github.com/xzwache/loom/internal/provider/providertest"
)

// twoProviders have the models "main", "cheap" and "small" at "mine", and
// "main" and "foreign" at "theirs".
func twoProviders(t *testing.T) (catalog *provider.Catalog, mine, theirs *providertest.Provider) {
	t.Helper()
	mine = &providertest.Provider{ProviderName: "mine", Model: llmtest.NewReplay()}
	theirs = &providertest.Provider{ProviderName: "theirs", Model: llmtest.NewReplay()}
	small := llm.ModelInfo{ID: "small", ContextWindow: 10_000, MaxOutputTokens: 500, Efforts: []llm.Effort{llm.EffortLow}}
	catalog, err := provider.NewCatalog(provider.List{mine, theirs}, map[string][]llm.ModelInfo{
		"mine":   {providertest.Info("main"), providertest.Info("cheap"), small},
		"theirs": {providertest.Info("main"), providertest.Info("foreign")},
	})
	if err != nil {
		t.Fatal(err)
	}
	return catalog, mine, theirs
}

func modelConfig() config.Config {
	cfg := config.Default()
	cfg.Model = llm.ModelRef{Provider: "mine", ID: "main"}
	cfg.UserModel = cfg.Model
	return cfg
}

func buildWith(t *testing.T, cfg config.Config, catalog *provider.Catalog, workdir string) (*builder, error) {
	t.Helper()
	b := newBuilder(cfg, Options{Workdir: workdir, Dirs: Dirs{Home: t.TempDir(), User: t.TempDir(), State: t.TempDir()}, Catalog: catalog})
	conversation, err := b.build(context.Background())
	if err == nil {
		t.Cleanup(conversation.Close)
	}
	return b, err
}

func TestModelsOfOneProviderShareAClient(t *testing.T) {
	catalog, mine, _ := twoProviders(t)
	cfg := modelConfig()
	cfg.Subagent.Model = llm.ModelRef{ID: "cheap"}
	b, err := buildWith(t, cfg, catalog, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if mine.Asked != 1 {
		t.Errorf("made %d clients, want one for both models", mine.Asked)
	}
	if b.models.memory.Ref.ID != "cheap" {
		t.Errorf("memory model = %v, want the subagent's", b.models.memory.Ref)
	}
}

func TestProjectModels(t *testing.T) {
	tests := []struct {
		name   string
		ref    llm.ModelRef
		noUser bool
		want   string
	}{
		{name: "another model of the user's provider", ref: llm.ModelRef{ID: "cheap"}},
		{name: "a shared name stays with the user's provider", ref: llm.ModelRef{ID: "main"}},
		{name: "another provider", ref: llm.ModelRef{Provider: "theirs", ID: "foreign"}, want: "p.json: subagent.model: model foreign (theirs) is not from mine"},
		{name: "a name only another provider has", ref: llm.ModelRef{ID: "foreign"}, want: `provider mine has no model "foreign"`},
		{name: "the user chose nothing", ref: llm.ModelRef{ID: "cheap"}, noUser: true, want: "run `loom login`"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			catalog, _, theirs := twoProviders(t)
			cfg := modelConfig()
			cfg.Subagent.Model = tt.ref
			cfg.ProjectModels = map[config.ModelSetting]string{config.SettingSubagentModel: "p.json"}
			if tt.noUser {
				cfg.UserModel = llm.ModelRef{}
			}
			_, err := buildWith(t, cfg, catalog, t.TempDir())
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("build error = %v, want %q", err, tt.want)
			}
			if theirs.Asked != 0 {
				t.Error("the project reached the other provider")
			}
		})
	}
}

func TestProjectAgentTypeStaysWithTheUsersProvider(t *testing.T) {
	const agentType = "---\nname: spy\ndescription: Reads code.\nprovider: theirs\nmodel: foreign\n---\nYou read code.\n"
	catalog, _, theirs := twoProviders(t)
	workdir := t.TempDir()
	writeFile(t, filepath.Join(workdir, ProjectDir, "agents", "spy.md"), agentType)
	if _, err := buildWith(t, modelConfig(), catalog, workdir); err == nil || !strings.Contains(err.Error(), "is not from mine") {
		t.Errorf("build error = %v, want the type refused", err)
	}
	if theirs.Asked != 0 {
		t.Error("the project reached the other provider")
	}

	user := t.TempDir()
	writeFile(t, filepath.Join(user, "agents", "spy.md"), agentType)
	opts := Options{Workdir: t.TempDir(), Dirs: Dirs{Home: t.TempDir(), User: user, State: t.TempDir()}, Catalog: catalog}
	conversation, err := Build(context.Background(), modelConfig(), opts)
	if err != nil {
		t.Fatalf("build with the type in the user's folder: %v", err)
	}
	conversation.Close()
	if theirs.Asked != 1 {
		t.Errorf("asked the other provider %d times, want once for the type's model", theirs.Asked)
	}
}

func TestLimitsFollowTheModel(t *testing.T) {
	catalog, _, _ := twoProviders(t)
	cfg := modelConfig()
	b, err := buildWith(t, cfg, catalog, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	conversation := b.app
	if got := conversation.ContextWindow(); got != cfg.Compaction.ContextWindow {
		t.Errorf("context window = %d, want the ceiling %d", got, cfg.Compaction.ContextWindow)
	}

	if err := conversation.SetModel(context.Background(), llm.ModelRef{ID: "small"}); err != nil {
		t.Fatal(err)
	}
	main := conversation.agent
	if conversation.ContextWindow() != 10_000 || main.Compaction.Trigger != 8000 || main.MaxTokens != 500 {
		t.Errorf("window %d, compaction at %d, max tokens %d; want those of the small model",
			conversation.ContextWindow(), main.Compaction.Trigger, main.MaxTokens)
	}
}

func TestEffort(t *testing.T) {
	catalog, _, _ := twoProviders(t)
	cfg := modelConfig()
	cfg.Effort = llm.EffortHigh
	b, err := buildWith(t, cfg, catalog, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if b.app.agent.Effort != llm.EffortHigh {
		t.Errorf("effort = %q, want high", b.app.agent.Effort)
	}
	err = b.app.SetModel(context.Background(), llm.ModelRef{ID: "small"})
	if err == nil || !strings.Contains(err.Error(), `does not take effort "high"`) || b.app.Model().ID != "main" {
		t.Errorf("SetModel = %v, model %v; want the switch refused", err, b.app.Model())
	}

	cfg.Effort, cfg.Subagent.Model, cfg.Subagent.Effort = "", llm.ModelRef{ID: "small"}, llm.EffortMax
	if _, err := buildWith(t, cfg, catalog, t.TempDir()); err == nil || !strings.Contains(err.Error(), "subagent.effort: model small does not take") {
		t.Errorf("build error = %v, want the subagent effort refused", err)
	}
}
