package chat

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	sdk "github.com/coder/acp-go-sdk"
	"github.com/google/go-cmp/cmp"

	"github.com/xzwache/loom/tui/agent"
	"github.com/xzwache/loom/tui/agent/agenttest"
)

// harness drives a Model the way Bubble Tea does, reading the agent's events
// itself instead of through waitForEvent.
type harness struct {
	t          *testing.T
	connection *agent.Connection
	model      Model
}

func start(t *testing.T, scripted *agenttest.Agent) *harness {
	t.Helper()
	connection := agenttest.Connect(t, scripted)
	h := &harness{t: t, connection: connection, model: New(connection)}
	h.update(tea.WindowSizeMsg{Width: 80, Height: 24})
	return h
}

func (h *harness) update(msg tea.Msg) tea.Cmd {
	h.t.Helper()
	next, command := h.model.Update(msg)
	h.model = next.(Model)
	return command
}

func (h *harness) press(keys ...tea.KeyPressMsg) tea.Cmd {
	h.t.Helper()
	var command tea.Cmd
	for _, key := range keys {
		command = h.update(key)
	}
	return command
}

func (h *harness) prompt(text string) {
	h.t.Helper()
	h.model.input.SetValue(text)
	h.press(enter)
}

// next applies the agent's next event and returns it.
func (h *harness) next() agent.Event {
	h.t.Helper()
	select {
	case event, ok := <-h.connection.Events():
		if !ok {
			h.t.Fatal("events closed")
		}
		h.update(event)
		return event
	case <-time.After(5 * time.Second):
		h.t.Fatal("no event from the agent")
		return nil
	}
}

func (h *harness) untilTurnDone() {
	h.t.Helper()
	for {
		if _, done := h.next().(agent.TurnDone); done {
			return
		}
	}
}

// texts lists the text blocks as kind:text, and tool calls as tool:status.
func (h *harness) texts() []string {
	var out []string
	for _, entry := range h.model.blocks {
		switch entry := entry.(type) {
		case textBlock:
			out = append(out, []string{"", "user", "agent", "thought", "notice"}[entry.kind]+":"+entry.text)
		case *toolBlock:
			out = append(out, "tool:"+string(entry.status))
		}
	}
	return out
}

var (
	enter  = tea.KeyPressMsg{Code: tea.KeyEnter}
	escape = tea.KeyPressMsg{Code: tea.KeyEscape}
)

func digit(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }

func TestStreamedTextIsOneBlock(t *testing.T) {
	h := start(t, &agenttest.Agent{Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
		turn.Send(ctx, sdk.UpdateAgentThoughtText("thinking"))
		turn.Say(ctx, "Hel")
		turn.Say(ctx, "lo")
		return sdk.StopReasonEndTurn
	}})

	h.prompt("hi")
	if !h.model.busy {
		t.Error("not busy after a prompt")
	}
	h.untilTurnDone()

	want := []string{"user:hi", "thought:thinking", "agent:Hello"}
	if diff := cmp.Diff(want, h.texts()); diff != "" {
		t.Errorf("blocks (-want +got):\n%s", diff)
	}
	if h.model.busy {
		t.Error("still busy after TurnDone")
	}
}

func TestToolCallFollowsItsUpdates(t *testing.T) {
	h := start(t, &agenttest.Agent{Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
		turn.Send(ctx, sdk.StartToolCall("call-1", "Edit main.go", sdk.WithStartStatus(sdk.ToolCallStatusPending)))
		turn.Send(ctx, sdk.UpdateToolCall("call-1", sdk.WithUpdateStatus(sdk.ToolCallStatusInProgress)))
		turn.Send(ctx, sdk.UpdateToolCall("call-1", sdk.WithUpdateStatus(sdk.ToolCallStatusCompleted), sdk.WithUpdateContent([]sdk.ToolCallContent{
			sdk.ToolContent(sdk.TextBlock("edited")),
			sdk.ToolDiffContent("main.go", "a\nB\nc", "a\nb\nc"),
		})))
		return sdk.StopReasonEndTurn
	}})

	h.prompt("edit it")
	h.untilTurnDone()

	tool := h.model.tools["call-1"]
	if tool == nil {
		t.Fatal("no tool block for call-1")
	}
	if tool.status != sdk.ToolCallStatusCompleted || tool.output != "edited" || len(tool.diffs) != 1 {
		t.Errorf("tool = status %q, output %q, %d diffs; want completed, %q, 1 diff", tool.status, tool.output, len(tool.diffs), "edited")
	}
	if diff := cmp.Diff([]string{"user:edit it", "tool:completed"}, h.texts()); diff != "" {
		t.Errorf("blocks (-want +got):\n%s", diff)
	}
}

func TestApprovalIsAnsweredByNumber(t *testing.T) {
	h := start(t, &agenttest.Agent{Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
		outcome, err := turn.Ask(ctx, sdk.ToolCallUpdate{ToolCallId: "call-1", Title: sdk.Ptr("Run go test")},
			sdk.PermissionOption{Kind: sdk.PermissionOptionKindAllowOnce, Name: "Allow", OptionId: "allow"},
			sdk.PermissionOption{Kind: sdk.PermissionOptionKindRejectOnce, Name: "Deny", OptionId: "deny"},
		)
		if err != nil || outcome.Selected == nil {
			turn.Say(ctx, "no answer")
			return sdk.StopReasonEndTurn
		}
		turn.Say(ctx, string(outcome.Selected.OptionId))
		return sdk.StopReasonEndTurn
	}})

	h.prompt("test it")
	if _, ok := h.next().(agent.PermissionAsked); !ok {
		t.Fatal("first event is not a permission request")
	}
	bottom := ansi.Strip(h.model.bottom())
	for _, want := range []string{"Allow Run go test?", "1 Allow", "2 Deny"} {
		if !strings.Contains(bottom, want) {
			t.Errorf("approval prompt %q does not contain %q", bottom, want)
		}
	}
	h.press(digit('3')) // no such option: ignored
	if len(h.model.asked) != 1 {
		t.Fatal("an unknown option answered the request")
	}
	h.press(digit('2'))
	h.untilTurnDone()

	if diff := cmp.Diff([]string{"user:test it", "agent:deny"}, h.texts()); diff != "" {
		t.Errorf("blocks (-want +got):\n%s", diff)
	}
}

func TestEscapeCancelsTheTurn(t *testing.T) {
	h := start(t, &agenttest.Agent{Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
		turn.Say(ctx, "working")
		<-ctx.Done()
		return sdk.StopReasonCancelled
	}})

	h.prompt("go")
	h.next()
	cancel := h.press(escape)
	if cancel == nil {
		t.Fatal("Esc during a turn gave no command")
	}
	if msg := cancel(); msg != nil {
		t.Fatalf("cancel: %v", msg)
	}
	h.untilTurnDone()

	want := []string{"user:go", "agent:working", "notice:stopped: cancelled"}
	if diff := cmp.Diff(want, h.texts()); diff != "" {
		t.Errorf("blocks (-want +got):\n%s", diff)
	}
}

func TestPromptsTypedDuringATurnAreQueued(t *testing.T) {
	release := make(chan struct{})
	scripted := &agenttest.Agent{Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
		if turn.Prompt == "first" {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		turn.Say(ctx, "done "+turn.Prompt)
		return sdk.StopReasonEndTurn
	}}
	h := start(t, scripted)

	h.prompt("first")
	h.prompt("second")
	if diff := cmp.Diff([]string{"second"}, h.model.queue); diff != "" {
		t.Errorf("queue (-want +got):\n%s", diff)
	}
	close(release)
	h.untilTurnDone()
	if !h.model.busy || len(h.model.queue) != 0 {
		t.Errorf("after the first turn: busy %v, queue %v; want busy and an empty queue", h.model.busy, h.model.queue)
	}
	h.untilTurnDone()

	if diff := cmp.Diff([]string{"first", "second"}, scripted.Prompts()); diff != "" {
		t.Errorf("prompts (-want +got):\n%s", diff)
	}
	want := []string{"user:first", "agent:done first", "user:second", "agent:done second"}
	if diff := cmp.Diff(want, h.texts()); diff != "" {
		t.Errorf("blocks (-want +got):\n%s", diff)
	}
}

func TestNoticesAreShown(t *testing.T) {
	h := start(t, &agenttest.Agent{Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
		turn.Notify(ctx, "_dev.loom/notice", map[string]any{"kind": "budget", "message": "90% used"})
		return sdk.StopReasonEndTurn
	}})

	h.prompt("go")
	h.untilTurnDone()

	if diff := cmp.Diff([]string{"user:go", "notice:budget: 90% used"}, h.texts()); diff != "" {
		t.Errorf("blocks (-want +got):\n%s", diff)
	}
}

// When the agent goes away mid-turn, the SDK fails the prompt at once, so a
// TurnDone with an error may come before or after Disconnected, or not at all.
func TestAnAgentThatExitsMidTurnIsShown(t *testing.T) {
	h := start(t, &agenttest.Agent{Turn: func(_ context.Context, turn agenttest.Turn) sdk.StopReason {
		turn.Hangup()
		return sdk.StopReasonEndTurn
	}})

	h.prompt("go")
	for {
		if _, gone := h.next().(agent.Disconnected); gone {
			break
		}
	}

	texts := h.texts()
	if last := texts[len(texts)-1]; !strings.HasPrefix(last, "notice:The agent has exited.") {
		t.Errorf("last block = %q, want the exit notice", last)
	}
	if h.model.busy || !h.model.gone {
		t.Errorf("busy %v, gone %v; want not busy and gone", h.model.busy, h.model.gone)
	}
}

func TestStatusLineShowsModelModeAndContext(t *testing.T) {
	models := sdk.SessionConfigSelectOptionsUngrouped{{Value: "anthropic/claude-haiku-5-5", Name: "claude-haiku-5-5"}}
	model := sdk.NewSessionConfigOptionSelect("anthropic/claude-haiku-5-5", sdk.SessionConfigSelectOptions{Ungrouped: &models})
	model.Select.Id, model.Select.Name, model.Select.Category = "model", "Model", sdk.Ptr(sdk.SessionConfigOptionCategoryModel)
	modes := sdk.SessionConfigSelectOptionsUngrouped{{Value: "default", Name: "Default"}}
	mode := sdk.NewSessionConfigOptionSelect("default", sdk.SessionConfigSelectOptions{Ungrouped: &modes})
	mode.Select.Id, mode.Select.Name, mode.Select.Category = "mode", "Mode", sdk.Ptr(sdk.SessionConfigOptionCategoryMode)

	h := start(t, &agenttest.Agent{
		Name:          "loom",
		ConfigOptions: []sdk.SessionConfigOption{model, mode},
		Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
			turn.Send(ctx, sdk.SessionUpdate{UsageUpdate: &sdk.SessionUsageUpdate{
				Used: 1500, Size: 200000,
				Meta: map[string]any{"dev.loom/usage": map[string]any{"input_tokens": 40000, "output_tokens": 2500}},
			}})
			return sdk.StopReasonEndTurn
		},
	})
	h.prompt("hi")
	h.untilTurnDone()

	status := ansi.Strip(h.model.statusLine())
	for _, want := range []string{"loom", "claude-haiku-5-5", "Default", "context 1.5k/200k", "tokens 42k"} {
		if !strings.Contains(status, want) {
			t.Errorf("status line %q does not contain %q", status, want)
		}
	}
}

func TestRenderDiffShowsTheChangedLines(t *testing.T) {
	tests := []struct {
		name   string
		before *string
		after  string
		want   []string
	}{
		{
			name:   "one line changed",
			before: sdk.Ptr("a\nb\nc\nd\ne\nf"),
			after:  "a\nb\nc\nD\ne\nf",
			want:   []string{"main.go", "  b", "  c", "- d", "+ D", "  e", "  f"},
		},
		{
			name:  "new file",
			after: "x\ny",
			want:  []string{"main.go", "+ x", "+ y"},
		},
		{
			name:   "line added at the end",
			before: sdk.Ptr("a"),
			after:  "a\nb",
			want:   []string{"main.go", "  a", "+ b"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := strings.Split(ansi.Strip(renderDiff(sdk.ToolCallContentDiff{Path: "main.go", OldText: tt.before, NewText: tt.after})), "\n")
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("renderDiff (-want +got):\n%s", diff)
			}
		})
	}
}
