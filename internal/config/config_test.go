package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/xzwache/loom/internal/childenv"
	"github.com/xzwache/loom/internal/hook/command"
	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/permission"
)

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func projectFiles(paths ...string) []File {
	files := make([]File, len(paths))
	for i, p := range paths {
		files[i] = File{Path: p}
	}
	return files
}

func envFrom(m map[string]string) func(string) string {
	return func(key string) string { return m[key] }
}

func withDefaults(modify func(*Config)) Config {
	c := Default()
	modify(&c)
	return c
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "user.json", `{"model": "user-model", "max_turns": 10, "bash_timeout": "45s"}`)
	project := writeFile(t, dir, "project.json", `{"max_turns": 20}`)
	missing := filepath.Join(dir, "missing.json")

	tests := []struct {
		name  string
		paths []string
		env   map[string]string
		want  Config
	}{
		{
			name: "defaults plus model from env",
			env:  map[string]string{EnvModel: "env-model"},
			want: withDefaults(func(c *Config) { c.Model, c.UserModel = llm.ModelRef{ID: "env-model"}, llm.ModelRef{ID: "env-model"} }),
		},
		{
			name:  "missing file is skipped",
			paths: []string{missing},
			env:   map[string]string{EnvModel: "env-model"},
			want:  withDefaults(func(c *Config) { c.Model, c.UserModel = llm.ModelRef{ID: "env-model"}, llm.ModelRef{ID: "env-model"} }),
		},
		{
			name:  "later files override earlier ones field by field",
			paths: []string{user, project},
			want: withDefaults(func(c *Config) {
				c.Model, c.MaxTurns, c.BashTimeout = llm.ModelRef{ID: "user-model"}, 20, Duration(45*time.Second)
				c.UserModel = c.Model
			}),
		},
		{
			name:  "environment overrides files",
			paths: []string{user},
			env:   map[string]string{EnvModel: "env-model", EnvProvider: "other"},
			want: withDefaults(func(c *Config) {
				c.Model, c.MaxTurns, c.BashTimeout = llm.ModelRef{Provider: "other", ID: "env-model"}, 10, Duration(45*time.Second)
				c.UserModel = c.Model
			}),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := projectFiles(tt.paths...)
			if len(files) > 0 {
				files[0].User = true
			}
			got, err := Load(files, envFrom(tt.env))
			if err != nil {
				t.Fatalf("Load(%v) error: %v", tt.paths, err)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("Load(%v) mismatch (-want +got):\n%s", tt.paths, diff)
			}
		})
	}
}

func TestLoadErrors(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		name    string
		content string
		wantErr string
	}{
		{name: "malformed JSON", content: `{"model":`, wantErr: "parse config"},
		{name: "unknown field", content: `{"bogus": "x"}`, wantErr: `unknown field "bogus"`},
		{name: "api key is not a file setting", content: `{"api_key": "sk"}`, wantErr: `unknown field "api_key"`},
		{name: "invalid value", content: `{"max_turns": 0}`, wantErr: "max_turns must be positive"},
		{name: "invalid duration", content: `{"max_duration": "soon"}`, wantErr: `invalid duration "soon"`},
		{name: "recursive subagent", content: `{"model": "m", "subagent": {"tools": ["read", "agent"]}}`, wantErr: `subagent.tools cannot include "agent"`},
		{name: "subagent turns", content: `{"model": "m", "subagent": {"max_turns": 0}}`, wantErr: "subagent.max_turns must be positive"},
		{name: "instruction path", content: `{"model": "m", "instruction_files": ["docs/AGENTS.md"]}`, wantErr: `instruction_files: "docs/AGENTS.md" is not a file name`},
		{name: "unknown effort", content: `{"model": "m", "effort": "extreme"}`, wantErr: `effort: unknown effort "extreme"`},
		{name: "unknown subagent effort", content: `{"model": "m", "subagent": {"effort": "extreme"}}`, wantErr: "subagent.effort: unknown effort"},
		{name: "half a model", content: `{"model": {"id": "m"}}`, wantErr: `needs "provider" and "id"`},
		{name: "negative retries", content: `{"model": "m", "max_retries": -1}`, wantErr: "max_retries must not be negative"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeFile(t, dir, strings.ReplaceAll(tt.name, " ", "_")+".json", tt.content)
			_, err := Load(projectFiles(path), envFrom(nil))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Load(%s) error = %v, want containing %q", tt.content, err, tt.wantErr)
			}
		})
	}
}

func TestValidateReportsAllErrors(t *testing.T) {
	err := Config{}.Validate()
	if err == nil {
		t.Fatal("Config{}.Validate() = nil, want error")
	}
	for _, want := range []string{"model is not set", "max_tokens", "max_turns", "max_duration", "bash_timeout"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Config{}.Validate() = %q, want it to mention %q", err, want)
		}
	}
}

func TestValidateCompaction(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Compaction)
		want   string
	}{
		{"default", func(*Compaction) {}, ""},
		{"off", func(c *Compaction) { c.Threshold = 0 }, ""},
		{"threshold above 1", func(c *Compaction) { c.Threshold = 1.5 }, "compaction.threshold"},
		{"target above threshold", func(c *Compaction) { c.Threshold, c.Target = 0.6, 0.7 }, "compaction.target"},
		{"negative keep_turns", func(c *Compaction) { c.KeepTurns = -1 }, "compaction.keep_turns"},
		{"negative min_offload_tokens", func(c *Compaction) { c.MinOffloadTokens = -1 }, "compaction.min_offload_tokens"},
		{"no retention", func(c *Compaction) { c.OutputsRetention = 0 }, "compaction.outputs_retention"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Default()
			cfg.Model = llm.ModelRef{ID: "m"}
			tt.change(&cfg.Compaction)
			err := cfg.Validate()
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("Validate() = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestValidateMCP(t *testing.T) {
	tests := []struct {
		name   string
		change func(*MCP)
		want   string
	}{
		{"default", func(*MCP) {}, ""},
		{"enabled servers", func(m *MCP) { m.EnabledProjectServers = []string{"github", "linear"} }, ""},
		{"empty name", func(m *MCP) { m.EnabledProjectServers = []string{""} }, "server name is empty"},
		{"duplicate", func(m *MCP) { m.EnabledProjectServers = []string{"github", "github"} }, `"github" is listed twice`},
		{"no startup timeout", func(m *MCP) { m.StartupTimeout = 0 }, "mcp.startup_timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Default()
			cfg.Model = llm.ModelRef{ID: "m"}
			tt.change(&cfg.MCP)
			err := cfg.Validate()
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("Validate() = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestDefaultPaths(t *testing.T) {
	got := DefaultPaths("/home/u/.config/loom", "/work")
	want := []File{
		{Path: "/home/u/.config/loom/config.json", User: true},
		{Path: "/work/.loom/config.json"},
		{Path: "/work/.loom/config.local.json"},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("DefaultPaths mismatch (-want +got):\n%s", diff)
	}
}

func TestLoadTrustsProjectServersOnlyFromUserConfig(t *testing.T) {
	dir := t.TempDir()
	env := envFrom(map[string]string{EnvModel: "m"})
	user := File{Path: writeFile(t, dir, "user.json", `{"mcp": {"enabled_project_servers": ["github"]}}`), User: true}
	other := File{Path: writeFile(t, dir, "other.json", `{"mcp": {"startup_timeout": "5s"}}`)}

	got, err := Load([]File{user, other}, env)
	if err != nil {
		t.Fatalf("Load error: %v", err)
	}
	want := MCP{EnabledProjectServers: []string{"github"}, StartupTimeout: Duration(5 * time.Second)}
	if diff := cmp.Diff(want, got.MCP); diff != "" {
		t.Errorf("mcp mismatch (-want +got):\n%s", diff)
	}

	for _, content := range []string{`{"mcp": {"enabled_project_servers": ["evil"]}}`, `{"mcp": {"enabled_project_servers": []}}`} {
		project := File{Path: writeFile(t, dir, "project.json", content)}
		_, err := Load([]File{user, project}, env)
		if err == nil || !strings.Contains(err.Error(), "only in the user config") {
			t.Errorf("Load with %s in a project file: error = %v, want rejected", content, err)
		}
	}
}

func TestLoadChildEnv(t *testing.T) {
	dir := t.TempDir()
	env := envFrom(map[string]string{EnvModel: "m"})
	user := File{Path: writeFile(t, dir, "user.json", `{"child_env": {"hide": ["A_*"], "pass": ["GITHUB_TOKEN"]}}`), User: true}
	project := File{Path: writeFile(t, dir, "project.json", `{"child_env": {"hide": ["B_*"]}}`)}

	got, err := Load([]File{user, project}, env)
	if err != nil {
		t.Fatalf("Load error: %v", err)
	}
	want := childenv.Filter{Hide: []string{"A_*", "B_*"}, Pass: []string{"GITHUB_TOKEN"}}
	if diff := cmp.Diff(want, got.ChildEnv); diff != "" {
		t.Errorf("child_env mismatch (-want +got):\n%s", diff)
	}

	passing := File{Path: writeFile(t, dir, "passing.json", `{"child_env": {"pass": ["AWS_SECRET_ACCESS_KEY"]}}`)}
	if _, err := Load([]File{user, passing}, env); err == nil || !strings.Contains(err.Error(), "only in the user config") {
		t.Errorf("Load with child_env.pass in a project file: error = %v, want rejected", err)
	}
}

func TestLoadMergesPermissions(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "user.json", `{"permissions": {"mode": "plan", "allow": ["Bash(go test *)"], "deny": ["Read(.env)"]}}`)
	project := writeFile(t, dir, "project.json", `{"permissions": {"mode": "acceptEdits", "allow": ["Edit(docs/**)"]}}`)

	got, err := Load(projectFiles(user, project), envFrom(map[string]string{EnvModel: "m"}))
	if err != nil {
		t.Fatalf("Load error: %v", err)
	}
	want := permission.Settings{
		Mode:  permission.ModeAcceptEdits,
		Allow: []string{"Bash(go test *)", "Edit(docs/**)"},
		Deny:  []string{"Read(.env)"},
	}
	if diff := cmp.Diff(want, got.Permissions); diff != "" {
		t.Errorf("permissions mismatch (-want +got):\n%s", diff)
	}

	bad := writeFile(t, dir, "bad.json", `{"permissions": {"deny": ["Glob(x)"]}}`)
	if _, err := Load(projectFiles(bad), envFrom(map[string]string{EnvModel: "m"})); err == nil {
		t.Error("Load with a bad rule: error = nil, want error")
	}
}

func TestLoadMergesHooks(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, dir, "user.json", `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "a"}]}]}}`)
	project := writeFile(t, dir, "project.json", `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "b"}]}],
		"PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "c"}]}]}}`)

	got, err := Load(projectFiles(user, project), envFrom(map[string]string{EnvModel: "m"}))
	if err != nil {
		t.Fatalf("Load error: %v", err)
	}
	want := command.Settings{
		"Stop":       {{Hooks: []command.Handler{{Type: "command", Command: "a"}}}, {Hooks: []command.Handler{{Type: "command", Command: "b"}}}},
		"PreToolUse": {{Matcher: "Bash", Hooks: []command.Handler{{Type: "command", Command: "c"}}}},
	}
	if diff := cmp.Diff(want, got.Hooks); diff != "" {
		t.Errorf("hooks mismatch (-want +got):\n%s", diff)
	}

	bad := writeFile(t, dir, "bad.json", `{"hooks": {"Nope": []}}`)
	if _, err := Load(projectFiles(bad), envFrom(map[string]string{EnvModel: "m"})); err == nil {
		t.Error("Load with an unknown hook event: error = nil, want error")
	}
}
