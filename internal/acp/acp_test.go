package acp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	sdk "github.com/coder/acp-go-sdk"
	"github.com/google/go-cmp/cmp"

	"github.com/xzwache/loom/internal/app"
	"github.com/xzwache/loom/internal/config"
	"github.com/xzwache/loom/internal/frontend"
	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/llm/llmtest"
	"github.com/xzwache/loom/internal/provider/providertest"
)

type scriptedClient struct {
	mu         sync.Mutex
	updates    []sdk.SessionUpdate
	extensions []string // loom's extension notifications, by method
	asked      []sdk.RequestPermissionRequest
	answer     func(ctx context.Context) sdk.RequestPermissionOutcome
	extras     bool // say in initialize that the client reads loom's extensions
}

func (c *scriptedClient) HandleExtensionMethod(_ context.Context, method string, _ json.RawMessage) (any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.extensions = append(c.extensions, method)
	return nil, nil
}

func (c *scriptedClient) SessionUpdate(_ context.Context, notification sdk.SessionNotification) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.updates = append(c.updates, notification.Update)
	return nil
}

func (c *scriptedClient) RequestPermission(ctx context.Context, request sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	c.mu.Lock()
	c.asked = append(c.asked, request)
	c.mu.Unlock()
	return sdk.RequestPermissionResponse{Outcome: c.answer(ctx)}, nil
}

var errNotUsed = errors.New("not used by loom")

func (c *scriptedClient) ReadTextFile(context.Context, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	return sdk.ReadTextFileResponse{}, errNotUsed
}

func (c *scriptedClient) WriteTextFile(context.Context, sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	return sdk.WriteTextFileResponse{}, errNotUsed
}

func (c *scriptedClient) CreateTerminal(context.Context, sdk.CreateTerminalRequest) (sdk.CreateTerminalResponse, error) {
	return sdk.CreateTerminalResponse{}, errNotUsed
}

func (c *scriptedClient) KillTerminal(context.Context, sdk.KillTerminalRequest) (sdk.KillTerminalResponse, error) {
	return sdk.KillTerminalResponse{}, errNotUsed
}

func (c *scriptedClient) TerminalOutput(context.Context, sdk.TerminalOutputRequest) (sdk.TerminalOutputResponse, error) {
	return sdk.TerminalOutputResponse{}, errNotUsed
}

func (c *scriptedClient) ReleaseTerminal(context.Context, sdk.ReleaseTerminalRequest) (sdk.ReleaseTerminalResponse, error) {
	return sdk.ReleaseTerminalResponse{}, errNotUsed
}

func (c *scriptedClient) WaitForTerminalExit(context.Context, sdk.WaitForTerminalExitRequest) (sdk.WaitForTerminalExitResponse, error) {
	return sdk.WaitForTerminalExitResponse{}, errNotUsed
}

func (c *scriptedClient) kinds() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, update := range c.updates {
		switch {
		case update.AgentMessageChunk != nil:
			out = append(out, "message")
		case update.AgentThoughtChunk != nil:
			out = append(out, "thought")
		case update.ToolCall != nil:
			out = append(out, "tool_call:"+string(update.ToolCall.Status))
		case update.ToolCallUpdate != nil:
			out = append(out, "tool_call_update:"+string(*update.ToolCallUpdate.Status))
		case update.Plan != nil:
			out = append(out, "plan")
		case update.UsageUpdate != nil:
			out = append(out, "usage")
		case update.AvailableCommandsUpdate != nil:
			out = append(out, "commands")
		case update.UserMessageChunk != nil:
			out = append(out, "user")
		case update.CurrentModeUpdate != nil:
			out = append(out, "mode")
		case update.ConfigOptionUpdate != nil:
			out = append(out, "options")
		default:
			out = append(out, "other")
		}
	}
	return out
}

func (c *scriptedClient) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var text strings.Builder
	for _, update := range c.updates {
		if update.AgentMessageChunk != nil {
			text.WriteString(update.AgentMessageChunk.Content.Text.Text)
		}
	}
	return text.String()
}

func (c *scriptedClient) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.updates, c.asked = nil, nil
}

func allowWith(option string) func(context.Context) sdk.RequestPermissionOutcome {
	return func(context.Context) sdk.RequestPermissionOutcome {
		return sdk.NewRequestPermissionOutcomeSelected(sdk.PermissionOptionId(option))
	}
}

type testHarness struct {
	connection *sdk.ClientSideConnection
	model      *llmtest.Replay
	workdir    string
}

func start(t *testing.T, client *scriptedClient, replies ...llmtest.Reply) (*sdk.ClientSideConnection, sdk.SessionId) {
	t.Helper()
	harness := serve(t, client, replies...)
	session, err := harness.connection.NewSession(context.Background(), sdk.NewSessionRequest{Cwd: harness.workdir, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	return harness.connection, session.SessionId
}

func serve(t *testing.T, client *scriptedClient, replies ...llmtest.Reply) *testHarness {
	t.Helper()
	model := llmtest.NewReplay(replies...)
	dirs := app.Dirs{Home: t.TempDir(), User: t.TempDir(), State: t.TempDir()}
	backend := Backend{
		Open: func(ctx context.Context, request OpenRequest, ui frontend.UI) (*frontend.Session, error) {
			cfg := config.Default()
			cfg.Model = llm.ModelRef{ID: "test-model"}
			cfg.Memory = config.Memory{}
			opts := app.Options{Workdir: request.Workdir, Dirs: dirs, Catalog: providertest.Catalog(model, "test-model", "claude-haiku-5-5"), Resume: request.ResumeSessionID, ClientMCP: request.MCPServers}
			return frontend.Open(ctx, cfg, opts, ui)
		},
		Sessions: func(ctx context.Context, workdir string) ([]app.SessionInfo, error) {
			return app.Sessions(ctx, dirs, workdir)
		},
	}
	agentIn, clientOut := io.Pipe()
	clientIn, agentOut := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		Serve(ctx, agentIn, agentOut, backend, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	t.Cleanup(func() {
		cancel()
		<-served
		_ = clientOut.Close()
		_ = agentOut.Close()
	})

	connection := sdk.NewClientSideConnection(client, clientOut, clientIn)
	request := sdk.InitializeRequest{ProtocolVersion: sdk.ProtocolVersionNumber}
	if client.extras {
		request.ClientCapabilities.Meta = map[string]any{extensionKey: map[string]any{"version": 1}}
	}
	initialized, err := connection.Initialize(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	capabilities := initialized.AgentCapabilities
	if initialized.AgentInfo == nil || initialized.AgentInfo.Name != "loom" || !capabilities.LoadSession || capabilities.SessionCapabilities.List == nil || capabilities.Meta[extensionKey] == nil {
		t.Errorf("initialize = %+v", initialized)
	}
	return &testHarness{connection: connection, model: model, workdir: t.TempDir()}
}

func prompt(t *testing.T, connection *sdk.ClientSideConnection, id sdk.SessionId, text string) sdk.PromptResponse {
	t.Helper()
	response, err := connection.Prompt(context.Background(), sdk.PromptRequest{SessionId: id, Prompt: []sdk.ContentBlock{sdk.TextBlock(text)}})
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func reply(stop llm.StopReason, content ...llm.Block) llmtest.Reply {
	return llmtest.Reply{Response: llm.Response{Content: content, StopReason: stop, Usage: llm.Usage{InputTokens: 10, OutputTokens: 2}}}
}

func todoUse() llm.ToolUse {
	return llm.ToolUse{ID: "t1", Name: "todo", Input: json.RawMessage(`{"todos":[{"content":"fix it","status":"in_progress"}]}`)}
}

// printHi is a bash call the default policy asks about.
func printHi() llm.ToolUse {
	return llm.ToolUse{ID: "t1", Name: "bash", Input: json.RawMessage(`{"command":"printf hi"}`)}
}

func TestPromptStreamsUpdates(t *testing.T) {
	client := &scriptedClient{}
	connection, id := start(t, client,
		reply(llm.StopToolUse, todoUse()),
		reply(llm.StopEndTurn, llm.Text{Text: "all done"}),
	)

	response := prompt(t, connection, id, "fix the bug")
	if response.StopReason != sdk.StopReasonEndTurn || response.Usage == nil || response.Usage.TotalTokens != 24 {
		t.Errorf("prompt response = %+v", response)
	}
	want := []string{
		"commands", "tool_call:pending", "usage", "tool_call_update:in_progress", "plan", "tool_call_update:completed",
		"message", "message", "usage",
	}
	if diff := cmp.Diff(want, client.kinds()); diff != "" {
		t.Errorf("updates (-want +got):\n%s", diff)
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if call := client.updates[1].ToolCall; call.Title != "Update todo list" || call.Kind != sdk.ToolKindThink {
		t.Errorf("tool call = %q %q, want the todo tool's description", call.Title, call.Kind)
	}
	if plan := client.updates[4].Plan; len(plan.Entries) != 1 || plan.Entries[0].Status != sdk.PlanEntryStatusInProgress {
		t.Errorf("plan = %+v", plan)
	}
	if usageUpdate := client.updates[2].UsageUpdate; usageUpdate.Used != 12 || usageUpdate.Size != config.Default().Compaction.ContextWindow {
		t.Errorf("usage update = %+v", usageUpdate)
	}
}

func TestPermissionAnswers(t *testing.T) {
	tests := []struct {
		option string
		want   []string
	}{
		{option: optionAllow, want: []string{"tool_call:pending", "usage", "tool_call_update:in_progress", "tool_call_update:completed", "message", "usage"}},
		{option: optionAllowAlways, want: []string{"tool_call:pending", "usage", "tool_call_update:in_progress", "tool_call_update:completed", "message", "usage"}},
		{option: optionDeny, want: []string{"tool_call:pending", "usage", "tool_call_update:failed", "message", "usage"}},
	}
	for _, tt := range tests {
		t.Run(tt.option, func(t *testing.T) {
			client := &scriptedClient{answer: allowWith(tt.option)}
			connection, id := start(t, client, reply(llm.StopToolUse, printHi()), reply(llm.StopEndTurn, llm.Text{Text: "ok"}))
			client.reset()

			prompt(t, connection, id, "print")
			if diff := cmp.Diff(tt.want, client.kinds()); diff != "" {
				t.Errorf("updates (-want +got):\n%s", diff)
			}
			client.mu.Lock()
			defer client.mu.Unlock()
			if len(client.asked) != 1 {
				t.Fatalf("asked %d times, want once", len(client.asked))
			}
			var names []string
			for _, option := range client.asked[0].Options {
				names = append(names, option.Name)
			}
			if want := []string{"Allow", "Always allow Bash(printf hi *)", "Deny"}; !cmp.Equal(names, want) {
				t.Errorf("options = %q, want %q", names, want)
			}
			if title := *client.asked[0].ToolCall.Title; title != "printf hi" {
				t.Errorf("permission title = %q, want the command", title)
			}
		})
	}
}

func TestCancelWhileAskingKeepsTheSession(t *testing.T) {
	client := &scriptedClient{}
	connection, id := start(t, client,
		reply(llm.StopToolUse, printHi()),
		reply(llm.StopEndTurn, llm.Text{Text: "again"}),
	)
	client.answer = func(ctx context.Context) sdk.RequestPermissionOutcome {
		if err := connection.Cancel(context.WithoutCancel(ctx), sdk.CancelNotification{SessionId: id}); err != nil {
			t.Error(err)
		}
		<-ctx.Done()
		return sdk.NewRequestPermissionOutcomeCancelled()
	}

	if response := prompt(t, connection, id, "print"); response.StopReason != sdk.StopReasonCancelled {
		t.Errorf("stop = %s, want cancelled", response.StopReason)
	}
	client.reset()
	if response := prompt(t, connection, id, "go on"); response.StopReason != sdk.StopReasonEndTurn || client.text() != "again" {
		t.Errorf("prompt after cancel: stop %s, text %q", response.StopReason, client.text())
	}
}

func TestSlashCommandOverACP(t *testing.T) {
	client := &scriptedClient{}
	connection, id := start(t, client)
	client.mu.Lock()
	commands := client.updates[0].AvailableCommandsUpdate
	client.mu.Unlock()
	if commands == nil || len(commands.AvailableCommands) != 4 || commands.AvailableCommands[0].Name != "help" {
		t.Fatalf("first update = %+v, want the commands", commands)
	}
	client.reset()

	if response := prompt(t, connection, id, "/help"); response.StopReason != sdk.StopReasonEndTurn {
		t.Errorf("stop = %s", response.StopReason)
	}
	if !strings.Contains(client.text(), "/compact") {
		t.Errorf("/help said %q, want the command list", client.text())
	}
}

func TestUnknownAndClosedSessions(t *testing.T) {
	client := &scriptedClient{}
	connection, id := start(t, client)

	if _, err := connection.Prompt(context.Background(), sdk.PromptRequest{SessionId: "nope", Prompt: []sdk.ContentBlock{sdk.TextBlock("hi")}}); err == nil {
		t.Error("prompt to an unknown session succeeded")
	}
	if _, err := connection.CloseSession(context.Background(), sdk.CloseSessionRequest{SessionId: id}); err != nil {
		t.Fatal(err)
	}
	if _, err := connection.Prompt(context.Background(), sdk.PromptRequest{SessionId: id, Prompt: []sdk.ContentBlock{sdk.TextBlock("hi")}}); err == nil {
		t.Error("prompt to a closed session succeeded")
	}
}

func TestNewSessionNeedsAnAbsoluteCwd(t *testing.T) {
	client := &scriptedClient{}
	connection, _ := start(t, client)
	if _, err := connection.NewSession(context.Background(), sdk.NewSessionRequest{Cwd: "relative", McpServers: []sdk.McpServer{}}); err == nil {
		t.Error("new session with a relative cwd succeeded")
	}
}

func TestModesAndModels(t *testing.T) {
	client := &scriptedClient{}
	harness := serve(t, client, reply(llm.StopEndTurn, llm.Text{Text: "hi"}))
	session, err := harness.connection.NewSession(context.Background(), sdk.NewSessionRequest{Cwd: harness.workdir, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if session.Modes == nil || session.Modes.CurrentModeId != "default" || len(session.Modes.AvailableModes) != 4 {
		t.Errorf("modes = %+v", session.Modes)
	}
	if got := current(session.ConfigOptions); !cmp.Equal(got, map[string]string{"mode": "default", "model": "test/test-model"}) {
		t.Errorf("options = %v", got)
	}
	client.reset()

	set := func(option, value string) []sdk.SessionConfigOption {
		t.Helper()
		response, err := harness.connection.SetSessionConfigOption(context.Background(), sdk.SetSessionConfigOptionRequest{
			ValueId: &sdk.SetSessionConfigOptionValueId{SessionId: session.SessionId, ConfigId: sdk.SessionConfigId(option), Value: sdk.SessionConfigValueId(value)},
		})
		if err != nil {
			t.Fatalf("set %s = %s: %v", option, value, err)
		}
		return response.ConfigOptions
	}
	set("mode", "plan")
	got := current(set("model", "test/claude-haiku-5-5"))
	if want := map[string]string{"mode": "plan", "model": "test/claude-haiku-5-5"}; !cmp.Equal(got, want) {
		t.Errorf("options after setting = %v, want %v", got, want)
	}
	if want := []string{"mode", "options"}; !cmp.Equal(client.kinds(), want) {
		t.Errorf("updates after setting the mode = %v, want %v", client.kinds(), want)
	}
	if _, err := harness.connection.SetSessionMode(context.Background(), sdk.SetSessionModeRequest{SessionId: session.SessionId, ModeId: "nope"}); err == nil {
		t.Error("unknown mode accepted")
	}

	_, err = harness.connection.SetSessionConfigOption(context.Background(), sdk.SetSessionConfigOptionRequest{
		ValueId: &sdk.SetSessionConfigOptionValueId{SessionId: session.SessionId, ConfigId: "model", Value: "nope/claude-haiku-5-5"},
	})
	if err == nil {
		t.Error("a model that was not offered was accepted")
	}

	prompt(t, harness.connection, session.SessionId, "hi")
	if model := harness.model.Requests()[0].Model; model != "claude-haiku-5-5" {
		t.Errorf("model used = %s, want the one set", model)
	}
}

func current(options []sdk.SessionConfigOption) map[string]string {
	out := map[string]string{}
	for _, option := range options {
		out[string(option.Select.Id)] = string(option.Select.CurrentValue)
	}
	return out
}

func TestListLoadAndResume(t *testing.T) {
	client := &scriptedClient{answer: allowWith(optionAllow)}
	harness := serve(t, client,
		reply(llm.StopToolUse, printHi()),
		reply(llm.StopEndTurn, llm.Text{Text: "printed"}),
		reply(llm.StopEndTurn, llm.Text{Text: "still here"}),
	)
	session, err := harness.connection.NewSession(context.Background(), sdk.NewSessionRequest{Cwd: harness.workdir, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	prompt(t, harness.connection, session.SessionId, "print hi\nplease")
	if _, err := harness.connection.CloseSession(context.Background(), sdk.CloseSessionRequest{SessionId: session.SessionId}); err != nil {
		t.Fatal(err)
	}

	list, err := harness.connection.ListSessions(context.Background(), sdk.ListSessionsRequest{Cwd: &harness.workdir})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Sessions) != 1 || list.Sessions[0].SessionId != session.SessionId || *list.Sessions[0].Title != "print hi" {
		t.Fatalf("sessions = %+v", list.Sessions)
	}

	client.reset()
	if _, err := harness.connection.LoadSession(context.Background(), sdk.LoadSessionRequest{SessionId: session.SessionId, Cwd: harness.workdir, McpServers: []sdk.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	want := []string{"commands", "user", "tool_call:pending", "tool_call_update:completed", "message"}
	if diff := cmp.Diff(want, client.kinds()); diff != "" {
		t.Errorf("replayed updates (-want +got):\n%s", diff)
	}
	if _, err := harness.connection.LoadSession(context.Background(), sdk.LoadSessionRequest{SessionId: session.SessionId, Cwd: harness.workdir, McpServers: []sdk.McpServer{}}); err == nil {
		t.Error("loaded a session that is already open")
	}
	prompt(t, harness.connection, session.SessionId, "go on")
	if sent := harness.model.Requests()[2].Messages; len(sent) != 5 {
		t.Errorf("the loaded session sent %d messages, want the 4 before and the new prompt", len(sent))
	}

	if _, err := harness.connection.CloseSession(context.Background(), sdk.CloseSessionRequest{SessionId: session.SessionId}); err != nil {
		t.Fatal(err)
	}
	client.reset()
	if _, err := harness.connection.ResumeSession(context.Background(), sdk.ResumeSessionRequest{SessionId: session.SessionId, Cwd: harness.workdir}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"commands"}; !cmp.Equal(client.kinds(), want) {
		t.Errorf("resume sent %v, want only the commands", client.kinds())
	}
}

func TestEditsCarryADiff(t *testing.T) {
	client := &scriptedClient{answer: allowWith(optionAllow)}
	harness := serve(t, client,
		reply(llm.StopToolUse, llm.ToolUse{ID: "w1", Name: "write", Input: json.RawMessage(`{"file_path":"a.txt","content":"one\n"}`)}),
		reply(llm.StopToolUse, llm.ToolUse{ID: "e1", Name: "edit", Input: json.RawMessage(`{"file_path":"a.txt","old_string":"one","new_string":"two"}`)}),
		reply(llm.StopEndTurn, llm.Text{Text: "done"}),
	)
	session, err := harness.connection.NewSession(context.Background(), sdk.NewSessionRequest{Cwd: harness.workdir, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	prompt(t, harness.connection, session.SessionId, "write a file")

	path := filepath.Join(harness.workdir, "a.txt")
	var diffs []sdk.ToolCallContentDiff
	var locations []string
	client.mu.Lock()
	for _, update := range client.updates {
		toolUpdate := update.ToolCallUpdate
		if toolUpdate == nil {
			continue
		}
		for _, location := range toolUpdate.Locations {
			locations = append(locations, location.Path)
		}
		for _, content := range toolUpdate.Content {
			if content.Diff != nil {
				diffs = append(diffs, *content.Diff)
			}
		}
	}
	client.mu.Unlock()
	two := "one\n"
	want := []sdk.ToolCallContentDiff{
		{Path: path, NewText: "one\n", Type: "diff"},
		{Path: path, OldText: &two, NewText: "two\n", Type: "diff"},
	}
	if diff := cmp.Diff(want, diffs); diff != "" {
		t.Errorf("diffs (-want +got):\n%s", diff)
	}
	if !cmp.Equal(locations, []string{path, path}) {
		t.Errorf("locations = %v", locations)
	}
}

func TestNoticesAndClientMCP(t *testing.T) {
	broken := []sdk.McpServer{{Stdio: &sdk.McpServerStdio{Name: "broken", Command: "/does/not/exist", Args: []string{}, Env: []sdk.EnvVariable{}}}}
	for _, extras := range []bool{false, true} {
		client := &scriptedClient{extras: extras}
		harness := serve(t, client)
		if _, err := harness.connection.NewSession(context.Background(), sdk.NewSessionRequest{Cwd: harness.workdir, McpServers: broken}); err != nil {
			t.Fatal(err)
		}
		client.mu.Lock()
		extensions := client.extensions
		client.mu.Unlock()
		text := client.text()
		if extras {
			if !cmp.Equal(extensions, []string{"_dev.loom/notice"}) || text != "" {
				t.Errorf("with extras: extensions %v, text %q; want the notice as an extension", extensions, text)
			}
			continue
		}
		if len(extensions) != 0 || !strings.Contains(text, "mcp_server_failed: broken") {
			t.Errorf("without extras: extensions %v, text %q; want the notice as text", extensions, text)
		}
	}
}
