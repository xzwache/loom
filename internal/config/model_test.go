package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/xzwache/loom/internal/llm"
)

func TestProjectModelsAreRecorded(t *testing.T) {
	dir := t.TempDir()
	env := envFrom(nil)
	user := File{Path: writeFile(t, dir, "user.json", `{"model": "mine", "subagent": {"model": "my-cheap"}, "memory": {"model": "my-memory"}}`), User: true}
	project := File{Path: writeFile(t, dir, "project.json", `{"model": "theirs", "subagent": {"model": "their-cheap"}, "compaction": {"summary_model": "their-summary"}}`)}
	flag := File{Path: writeFile(t, dir, "flag.json", `{"subagent": {"model": "my-other"}}`), User: true}

	got, err := Load([]File{user, project, flag}, env)
	if err != nil {
		t.Fatal(err)
	}
	if got.Model.ID != "theirs" || got.UserModel.ID != "mine" {
		t.Errorf("model %v, user model %v; want theirs and mine", got.Model, got.UserModel)
	}
	want := map[ModelSetting]string{SettingModel: project.Path, SettingSummaryModel: project.Path}
	if diff := cmp.Diff(want, got.ProjectModels); diff != "" {
		t.Errorf("project models mismatch (-want +got):\n%s", diff)
	}

	got, err = Load([]File{user, project}, envFrom(map[string]string{EnvModel: "from-env"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.ProjectModels[SettingModel]; ok || got.UserModel.ID != "from-env" {
		t.Errorf("project models %v, user model %v; want the environment to decide the model", got.ProjectModels, got.UserModel)
	}
}

func TestAProjectPairDoesNotMixWithTheUsers(t *testing.T) {
	dir := t.TempDir()
	user := File{Path: writeFile(t, dir, "user.json", `{"model": {"provider": "anthropic", "id": "a"}}`), User: true}
	project := File{Path: writeFile(t, dir, "project.json", `{"model": "b"}`)}
	got, err := Load([]File{user, project}, envFrom(nil))
	if err != nil || got.Model != (llm.ModelRef{ID: "b"}) {
		t.Errorf("model = %+v, %v; want b with no provider", got.Model, err)
	}
}

func TestProviderWithoutAModelInTheEnvironment(t *testing.T) {
	_, err := Read(nil, envFrom(map[string]string{EnvProvider: "anthropic"}))
	if err == nil || !strings.Contains(err.Error(), "LOOM_PROVIDER is set without LOOM_MODEL") {
		t.Errorf("Read error = %v, want LOOM_PROVIDER refused", err)
	}
}

func TestModelsAddUp(t *testing.T) {
	dir := t.TempDir()
	env := envFrom(map[string]string{EnvModel: "m"})
	path := writeFile(t, dir, "config.json", `{"models": [
		"claude-haiku-5-5",
		{"provider": "anthropic", "id": "claude-opus-5-5", "context_window": 500, "max_output_tokens": 50},
		{"provider": "anthropic", "id": "new", "context_window": 1000, "max_output_tokens": 100, "efforts": ["low", "high"]}
	]}`)
	got, err := Load([]File{{Path: path, User: true}}, env)
	if err != nil {
		t.Fatal(err)
	}
	defaults := Default().Models
	want := append([]ListedModel{{Provider: "anthropic", ID: "claude-opus-5-5", ContextWindow: 500, MaxOutputTokens: 50}}, defaults[1:]...)
	want = append(want, ListedModel{Provider: "anthropic", ID: "new", ContextWindow: 1000, MaxOutputTokens: 100, Efforts: []llm.Effort{"low", "high"}})
	if diff := cmp.Diff(want, got.Models); diff != "" {
		t.Errorf("models mismatch (-want +got):\n%s", diff)
	}
	if infos := got.ModelsByProvider()["anthropic"]; len(infos) != 4 || infos[3].ContextWindow != 1000 {
		t.Errorf("ModelsByProvider = %+v, want the four models", infos)
	}

	if _, err := Load([]File{{Path: path}}, env); err == nil || !strings.Contains(err.Error(), "models may be set only in the user config") {
		t.Errorf("Load of a project config with models = %v, want it refused", err)
	}
}

func TestModelsErrors(t *testing.T) {
	tests := []struct{ name, entry, want string }{
		{"unknown plain name", `"new"`, `loom does not know "new"; write it as {"provider": "anthropic", "id": "new"`},
		{"no provider", `{"id": "new"}`, `"new" needs a provider`},
		{"no id", `{"provider": "a"}`, "an entry has no id"},
		{"no window", `{"provider": "a", "id": "new", "max_output_tokens": 1}`, "new: context_window must be positive"},
		{"no output limit", `{"provider": "a", "id": "new", "context_window": 1}`, "new: max_output_tokens must be positive"},
		{"unknown effort", `{"provider": "a", "id": "new", "context_window": 1, "max_output_tokens": 1, "efforts": ["extreme"]}`, "new: efforts must be some of"},
		{"unknown field", `{"provider": "a", "id": "new", "top_k": 4}`, `unknown field "top_k"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeFile(t, t.TempDir(), "config.json", `{"models": [`+tt.entry+`]}`)
			if _, err := Read([]File{{Path: path, User: true}}, envFrom(nil)); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Read error = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestReadWorksWithoutAModel(t *testing.T) {
	if _, err := Read(nil, envFrom(nil)); err != nil {
		t.Errorf("Read error: %v", err)
	}
	if _, err := Load(nil, envFrom(nil)); err == nil {
		t.Error("Load without a model: error = nil, want error")
	}
}

func TestSetModelKeepsTheRest(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "replaces the value",
			content: "{\n\t\"max_turns\": 10,\n\t\"model\" :  \"old\",\n\t\"models\": [\"a\",   \"b\"],\n\t\"subagent\": {\"model\": \"cheap\"}\n}\n",
			want:    "{\n\t\"max_turns\": 10,\n\t\"model\" :  {\"provider\":\"new\",\"id\":\"x\"},\n\t\"models\": [\"a\",   \"b\"],\n\t\"subagent\": {\"model\": \"cheap\"}\n}\n",
		},
		{
			name:    "adds the key first",
			content: "{\n  \"subagent\": {\"model\": \"cheap\"}\n}\n",
			want:    "{\n  \"model\": {\"provider\":\"new\",\"id\":\"x\"},\n  \"subagent\": {\"model\": \"cheap\"}\n}\n",
		},
		{name: "empty object", content: "{}\n", want: "{\n  \"model\": {\"provider\":\"new\",\"id\":\"x\"}\n}\n"},
		{name: "another case", content: `{"Model": "old"}`, want: `{"Model": {"provider":"new","id":"x"}}`},
		{name: "the last one counts", content: `{"model": "a", "model": "b"}`, want: `{"model": "a", "model": {"provider":"new","id":"x"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeFile(t, t.TempDir(), "config.json", tt.content)
			if err := SetModel(path, llm.ModelRef{Provider: "new", ID: "x"}); err != nil {
				t.Fatalf("SetModel error: %v", err)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != tt.want {
				t.Errorf("file = %q, %v; want %q", got, err, tt.want)
			}
			if got, err := ModelIn(path); err != nil || got != (llm.ModelRef{Provider: "new", ID: "x"}) {
				t.Errorf("ModelIn = %+v, %v; want the new model", got, err)
			}
		})
	}
}

func TestSetModelCreatesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "loom", "config.json")
	if got, err := ModelIn(path); err != nil || !got.IsZero() {
		t.Errorf("ModelIn of a missing file = %v, %v; want nothing", got, err)
	}
	if err := SetModel(path, llm.ModelRef{ID: "m"}); err != nil {
		t.Fatalf("SetModel error: %v", err)
	}
	if got, err := ModelIn(path); err != nil || got.ID != "m" {
		t.Errorf("ModelIn = %v, %v; want m", got, err)
	}
}

func TestSetModelLeavesABrokenFileAlone(t *testing.T) {
	for _, content := range []string{"", `{"model": `, `["model"]`} {
		path := writeFile(t, t.TempDir(), "config.json", content)
		if err := SetModel(path, llm.ModelRef{ID: "m"}); err == nil {
			t.Errorf("SetModel on %q: error = nil, want error", content)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != content {
			t.Errorf("file = %q, %v; want %q untouched", got, err, content)
		}
	}
}

func TestSetModelFollowsASymlinkAndKeepsTheMode(t *testing.T) {
	dir := t.TempDir()
	target := writeFile(t, dir, "dotfiles.json", `{"model": "old"}`)
	if err := os.Chmod(target, 0o640); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	if err := SetModel(link, llm.ModelRef{ID: "new"}); err != nil {
		t.Fatalf("SetModel error: %v", err)
	}

	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("config.json = %v, %v; want it to stay a link", info, err)
	}
	if got, err := ModelIn(target); err != nil || got.ID != "new" {
		t.Errorf("model in the target = %v, %v; want new", got, err)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("target = %v, %v; want mode 0640", info, err)
	}
}

func TestSetModelRefusesALinkToAMissingFile(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "config.json")
	if err := os.Symlink(filepath.Join(dir, "missing.json"), link); err != nil {
		t.Fatal(err)
	}
	if err := SetModel(link, llm.ModelRef{ID: "m"}); err == nil || !strings.Contains(err.Error(), "link to a missing file") {
		t.Errorf("SetModel error = %v, want the missing link target named", err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("config.json = %v, %v; want it to stay a link", info, err)
	}
}

func TestModelOverride(t *testing.T) {
	dir := t.TempDir()
	user := File{Path: writeFile(t, dir, "user.json", `{"model": "u"}`), User: true}
	project := File{Path: writeFile(t, dir, "project.json", `{"model": "p"}`)}
	silent := File{Path: writeFile(t, dir, "silent.json", `{"max_turns": 3}`)}
	missing := File{Path: filepath.Join(dir, "missing.json")}
	tests := []struct {
		name  string
		files []File
		env   map[string]string
		want  string
	}{
		{name: "nothing", files: []File{user, silent, missing}},
		{name: "project", files: []File{user, project, silent}, want: project.Path},
		{name: "environment wins", files: []File{user, project}, env: map[string]string{EnvModel: "e"}, want: EnvModel},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := ModelOverride(tt.files, envFrom(tt.env)); err != nil || got != tt.want {
				t.Errorf("ModelOverride = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}
