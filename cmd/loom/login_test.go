package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/llm/llmtest"
	"github.com/xzwache/loom/internal/provider/providertest"
)

func newLoginEnv(t *testing.T, vars map[string]string, answers ...string) *testEnv {
	t.Helper()
	te := newTestEnv(t, vars)
	te.terminal = &providertest.ScriptedTerminal{Answers: answers}
	return te
}

func savedKeyFile(te *testEnv) string {
	return filepath.Join(te.getenv("HOME"), ".local", "state", "loom", "credentials", "anthropic.json")
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestLoginSavesAKeyThatRunsAPrompt(t *testing.T) {
	te := newLoginEnv(t, map[string]string{}, "1", "sk-saved", "2", "y")
	before := readFile(t, userConfig(te.getenv("HOME")))
	if code := run(context.Background(), []string{"login"}, te.env); code != exitOK {
		t.Fatalf("login = %d; stderr: %s", code, te.stderr)
	}
	output := te.terminal.Output.String()
	for _, want := range []string{"Anthropic API key", "not signed in", "model: (not set) -> claude-sonnet-5-5 (anthropic)"} {
		if !strings.Contains(output, want) {
			t.Errorf("login output lacks %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, "claude-unknown") {
		t.Errorf("login offers a model that is not in the config:\n%s", output)
	}
	want := "{\n  \"model\": {\"provider\":\"anthropic\",\"id\":\"claude-sonnet-5-5\"}," + strings.TrimPrefix(before, "{")
	if got := readFile(t, userConfig(te.getenv("HOME"))); got != want {
		t.Errorf("config = %s, want %s", got, want)
	}

	te.keys = nil
	te.model = llmtest.NewReplay(
		llmtest.ToolUseReply(llm.ToolUse{ID: "t1", Name: "bash", Input: json.RawMessage(`{"command":"echo sk-saved"}`)}),
		llmtest.TextReply("done"),
	)
	if code := run(context.Background(), []string{"-p", "hi", "-trace", "-quiet"}, te.env); code != exitOK {
		t.Fatalf("run = %d; stderr: %s", code, te.stderr)
	}
	if !slices.Equal(te.keys, []string{"sk-saved"}) || te.model.Requests()[0].Model != "claude-sonnet-5-5" {
		t.Errorf("keys %v, model %q; want the saved key and the chosen model", te.keys, te.model.Requests()[0].Model)
	}
	traces, err := filepath.Glob(filepath.Join(te.workdir, ".loom", "runs", "*.jsonl"))
	if err != nil || len(traces) != 1 {
		t.Fatalf("trace files = %v, %v; want one", traces, err)
	}
	if trace := readFile(t, traces[0]); strings.Contains(trace, "sk-saved") || !strings.Contains(trace, "echo [REDACTED]") {
		t.Errorf("the trace does not hide the saved key:\n%s", trace)
	}
}

func TestLoginChangesTheModelOnlyAfterAYes(t *testing.T) {
	const before = `{"model": "old-model", "memory": {"enabled": false}}`
	tests := []struct {
		name    string
		answers []string
		want    string
	}{
		{name: "enter keeps it", answers: []string{"sk-a", ""}, want: before},
		{name: "no", answers: []string{"sk-a", "1", "n"}, want: before},
		{name: "enter is no", answers: []string{"sk-a", "1", ""}, want: before},
		{name: "yes", answers: []string{"sk-a", "1", "yes"}, want: strings.Replace(before, `"old-model"`, `{"provider":"anthropic","id":"claude-opus-5-5"}`, 1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			te := newLoginEnv(t, map[string]string{}, tt.answers...)
			path := userConfig(te.getenv("HOME"))
			writeFile(t, path, before)
			if code := run(context.Background(), []string{"login", "anthropic"}, te.env); code != exitOK {
				t.Fatalf("login = %d; stderr: %s", code, te.stderr)
			}
			if got := readFile(t, path); got != tt.want {
				t.Errorf("config = %s, want %s", got, tt.want)
			}
			if len(te.terminal.Answers) != 0 {
				t.Errorf("answers left: %q", te.terminal.Answers)
			}
		})
	}
}

func TestLoginAsksAgainAfterATypo(t *testing.T) {
	te := newLoginEnv(t, map[string]string{}, "7", "1", "sk-a", "one", "99", "2", "y")
	if code := run(context.Background(), []string{"login"}, te.env); code != exitOK {
		t.Fatalf("login = %d; stderr: %s", code, te.stderr)
	}
	for _, typo := range []string{`"7"`, `"one"`, `"99"`} {
		if output := te.terminal.Output.String(); !strings.Contains(output, typo+" is not in the menu") {
			t.Errorf("output does not mention %s:\n%s", typo, output)
		}
	}
	if got := readFile(t, userConfig(te.getenv("HOME"))); !strings.Contains(got, "claude-sonnet-5-5") {
		t.Errorf("config lacks the chosen model: %s", got)
	}
}

func TestLoginWarnsWhenAnotherModelWins(t *testing.T) {
	te := newLoginEnv(t, map[string]string{"LOOM_MODEL": "env-model"}, "sk-a", "1", "y")
	if code := run(context.Background(), []string{"login", "anthropic"}, te.env); code != exitOK {
		t.Fatalf("login = %d; stderr: %s", code, te.stderr)
	}
	if output := te.terminal.Output.String(); !strings.Contains(output, "LOOM_MODEL sets a model too, and wins") {
		t.Errorf("output lacks the warning:\n%s", output)
	}

	te = newLoginEnv(t, map[string]string{}, "sk-a", "1", "y")
	project := filepath.Join(te.workdir, ".loom", "config.json")
	writeFile(t, project, `{"model": "project-model"}`)
	if code := run(context.Background(), []string{"login", "anthropic"}, te.env); code != exitOK {
		t.Fatalf("login = %d; stderr: %s", code, te.stderr)
	}
	if output := te.terminal.Output.String(); !strings.Contains(output, project+" sets a model too, and wins") {
		t.Errorf("output lacks the warning:\n%s", output)
	}
}

func TestABrokenProjectConfigDoesNotStopLoginAndLogout(t *testing.T) {
	ctx := context.Background()
	te := newLoginEnv(t, map[string]string{}, "sk-a", "1", "y")
	writeFile(t, filepath.Join(te.workdir, ".loom", "config.json"), `{"model": `)
	if code := run(ctx, []string{"login", "anthropic"}, te.env); code != exitOK {
		t.Fatalf("login = %d; stderr: %s", code, te.stderr)
	}
	if output := te.terminal.Output.String(); !strings.Contains(output, "Could not check whether a project config sets a model too") {
		t.Errorf("output lacks the broken project config:\n%s", output)
	}
	if code := run(ctx, []string{"logout", "anthropic"}, te.env); code != exitOK {
		t.Fatalf("logout = %d; stderr: %s", code, te.stderr)
	}
}

func TestLoginErrors(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		noTerminal bool
		answers    []string
		wantCode   int
		wantStderr string
	}{
		{name: "no terminal", args: []string{"login"}, noTerminal: true, wantCode: exitError, wantStderr: "needs a terminal; providers: anthropic"},
		{name: "unknown provider", args: []string{"login", "nope"}, wantCode: exitError, wantStderr: `unknown provider "nope"; loom has: anthropic`},
		{name: "no choice", args: []string{"login"}, answers: []string{""}, wantCode: exitError, wantStderr: "no provider chosen"},
		{name: "empty key", args: []string{"login", "anthropic"}, answers: []string{""}, wantCode: exitError, wantStderr: "no key given"},
		{name: "two providers", args: []string{"login", "a", "b"}, wantCode: exitUsage, wantStderr: "usage: loom login"},
		{name: "list takes no provider", args: []string{"login", "-list", "anthropic"}, wantCode: exitUsage, wantStderr: "usage: loom login"},
		{name: "logout of nothing", args: []string{"logout"}, wantCode: exitUsage, wantStderr: "loom logout <provider>; loom has: anthropic"},
		{name: "logout of an unknown provider", args: []string{"logout", "nope"}, wantCode: exitError, wantStderr: `unknown provider "nope"`},
		{name: "logout when not signed in", args: []string{"logout", "anthropic"}, wantCode: exitError, wantStderr: "not signed in"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			te := newLoginEnv(t, map[string]string{}, tt.answers...)
			if tt.noTerminal {
				te.terminal = nil
			}
			if code := run(context.Background(), tt.args, te.env); code != tt.wantCode {
				t.Errorf("run(%q) = %d, want %d", tt.args, code, tt.wantCode)
			}
			if !strings.Contains(te.stderr.String(), tt.wantStderr) {
				t.Errorf("run(%q) stderr = %q, want containing %q", tt.args, te.stderr, tt.wantStderr)
			}
			if _, err := os.Stat(savedKeyFile(te)); err == nil {
				t.Errorf("run(%q) saved a key", tt.args)
			}
		})
	}
}

func TestLoginListAndLogout(t *testing.T) {
	ctx := context.Background()
	te := newLoginEnv(t, map[string]string{"ANTHROPIC_API_KEY": "sk-environment"}, "sk-saved", "")
	if code := run(ctx, []string{"login", "anthropic"}, te.env); code != exitOK {
		t.Fatalf("login = %d; stderr: %s", code, te.stderr)
	}

	te.terminal = nil // -list and logout ask nothing
	if code := run(ctx, []string{"login", "-list"}, te.env); code != exitOK {
		t.Fatalf("login -list = %d; stderr: %s", code, te.stderr)
	}
	if got, want := te.stdout.String(), "anthropic\tsigned in\tANTHROPIC_API_KEY\tthe saved key is not used\n"+
		"openai\tnot signed in\t\tOPENAI_API_KEY is not set and no key is saved; run `loom login openai`\n"+
		"claude-code\tnot signed in\t\toff; run `loom login claude-code`\n"; got != want {
		t.Errorf("login -list = %q, want %q", got, want)
	}

	te.stdout.Reset()
	if code := run(ctx, []string{"logout", "anthropic"}, te.env); code != exitOK {
		t.Fatalf("logout = %d; stderr: %s", code, te.stderr)
	}
	if got := te.stdout.String(); !strings.Contains(got, "Signed out") || !strings.Contains(got, "ANTHROPIC_API_KEY is set") {
		t.Errorf("logout = %q, want it to say that the environment key is still there", got)
	}
	if _, err := os.Stat(savedKeyFile(te)); err == nil {
		t.Error("logout left the saved key")
	}
}

func TestAProjectCannotChooseTheFirstModel(t *testing.T) {
	te := newTestEnv(t, map[string]string{"ANTHROPIC_API_KEY": "sk-secret"})
	project := filepath.Join(te.workdir, ".loom", "config.json")
	writeFile(t, project, `{"model": "claude-opus-5-5"}`)
	if code := run(context.Background(), []string{"-p", "hi", "-quiet"}, te.env); code != exitError {
		t.Errorf("run = %d, want %d", code, exitError)
	}
	if stderr := te.stderr.String(); !strings.Contains(stderr, project+": model:") || !strings.Contains(stderr, "run `loom login`") {
		t.Errorf("stderr = %q, want the project's model refused", stderr)
	}
}
