package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xzwache/loom/internal/llm"
)

// fake runs the test program as claude with one of the scripts in fake_test.go.
type fake struct {
	model *Model
	log   string
}

func newFake(t *testing.T, script string) fake {
	t.Helper()
	log := filepath.Join(t.TempDir(), "starts")
	environ := append(os.Environ(),
		"LOOM_FAKE_CLAUDE="+script,
		"LOOM_FAKE_LOG="+log,
		"ANTHROPIC_API_KEY=sk-would-bill-the-api",
	)
	model := New(Options{Program: os.Args[0], Environment: environ})
	t.Cleanup(func() { _ = model.Close() })
	return fake{model: model, log: log}
}

// starts are the arguments of each claude the model started.
func (f fake) starts(t *testing.T) [][]string {
	t.Helper()
	data, err := os.ReadFile(f.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var starts [][]string
	for line := range strings.Lines(string(data)) {
		fields := strings.SplitN(strings.TrimSpace(line), " ", 3)
		var args []string
		if err := json.Unmarshal([]byte(fields[2]), &args); err != nil {
			t.Fatal(err)
		}
		starts = append(starts, append([]string{fields[1]}, args...))
	}
	return starts
}

func request(messages ...llm.Message) llm.Request {
	return llm.Request{Model: "sonnet", System: "You are loom.", Messages: messages}
}

func user(text string) llm.Message {
	return llm.Message{Role: llm.RoleUser, Content: []llm.Block{llm.UserText(text)}}
}

func send(t *testing.T, model *Model, req llm.Request) llm.Response {
	t.Helper()
	response, err := llm.Send(t.Context(), model, req)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func replyText(response llm.Response) string {
	var text []string
	for _, block := range response.Content {
		if part, ok := block.(llm.Text); ok {
			text = append(text, part.Text)
		}
	}
	return strings.Join(text, "")
}

func TestANewPromptGoesOnInTheSameProcess(t *testing.T) {
	f := newFake(t, "echo")
	first := request(user("one"))
	response := send(t, f.model, first)
	if got := replyText(response); got != "heard: one key:unset" {
		t.Fatalf("first reply %q; want the prompt, and no API key in claude's environment", got)
	}
	if response.StopReason != llm.StopEndTurn || response.Usage.InputTokens != 10 || response.Usage.OutputTokens != 5 {
		t.Errorf("stop %q, usage %+v", response.StopReason, response.Usage)
	}

	second := request(first.Messages[0], llm.Message{Role: llm.RoleAssistant, Content: response.Content}, user("two"))
	if got := replyText(send(t, f.model, second)); got != "heard: two key:unset" {
		t.Errorf("second reply %q", got)
	}
	if starts := f.starts(t); len(starts) != 1 {
		t.Errorf("started claude %d times, want once", len(starts))
	}
}

func TestClaudeGetsLoomsSystemPromptAndNoneOfItsOwnTools(t *testing.T) {
	f := newFake(t, "echo")
	send(t, f.model, request(user("one")))
	args := f.starts(t)[0][1:]
	for name, want := range map[string]string{"--system-prompt": "You are loom.", "--model": "sonnet", "--tools": "", "--setting-sources": ""} {
		if got := argument(args, name); got != want {
			t.Errorf("%s %q, want %q", name, got, want)
		}
	}
	for _, flag := range []string{"--strict-mcp-config", "--disable-slash-commands", "--no-session-persistence"} {
		if !slices.Contains(args, flag) {
			t.Errorf("no %s in %q", flag, args)
		}
	}
	if slices.Contains(args, "--bare") {
		t.Error("--bare skips the plan's sign-in")
	}
}

func TestAChangedHistoryStartsAgainWithTheConversationAsText(t *testing.T) {
	f := newFake(t, "echo")
	first := request(user("one"))
	response := send(t, f.model, first)

	edited := request(user("one, edited"), llm.Message{Role: llm.RoleAssistant, Content: response.Content}, user("two"))
	got := replyText(send(t, f.model, edited))
	for _, want := range []string{"started earlier", "<user>\none, edited\n</user>", "<assistant>\nheard: one", "two\n</user>"} {
		if !strings.Contains(got, want) {
			t.Errorf("the new claude got no %q in:\n%s", want, got)
		}
	}
	if starts := f.starts(t); len(starts) != 2 {
		t.Errorf("started claude %d times, want twice", len(starts))
	}
}

func TestAToolCallWaitsForLoomsResult(t *testing.T) {
	f := newFake(t, "tools")
	shout := llm.ToolSpec{Name: "shout", Description: "Shouts.", InputSchema: json.RawMessage(`{"type":"object"}`)}
	first := request(user("shout hi"))
	first.Tools = []llm.ToolSpec{shout}
	response := send(t, f.model, first)
	if response.StopReason != llm.StopToolUse || len(response.Content) != 1 {
		t.Fatalf("stop %q, content %v; want one tool call", response.StopReason, response.Content)
	}
	use := response.Content[0].(llm.ToolUse)
	if use.ID != "toolu_1" || use.Name != "shout" || !sameJSON(use.Input, json.RawMessage(`{"text":"hi"}`)) {
		t.Fatalf("tool call %+v", use)
	}

	second := first
	second.Messages = append(slices.Clone(first.Messages),
		llm.Message{Role: llm.RoleAssistant, Content: response.Content},
		llm.Message{Role: llm.RoleUser, Content: []llm.Block{
			llm.ToolResult{ToolUseID: "toolu_1", Content: "HI"},
			llm.SystemText(llm.KindHookContext, "a hook note"),
		}},
	)
	got := replyText(send(t, f.model, second))
	if !strings.HasPrefix(got, "got: HI\n\n") || !strings.Contains(got, "a hook note") {
		t.Errorf("reply %q; want loom's result with the note at its end", got)
	}
	if starts := f.starts(t); len(starts) != 1 {
		t.Errorf("started claude %d times, want once", len(starts))
	}
}

func TestClaudeGoingOnWithoutLoomIsAnError(t *testing.T) {
	f := newFake(t, "rogue")
	req := request(user("shout hi"))
	req.Tools = []llm.ToolSpec{{Name: "shout", InputSchema: json.RawMessage(`{"type":"object"}`)}}
	response := send(t, f.model, req)
	req.Messages = append(req.Messages,
		llm.Message{Role: llm.RoleAssistant, Content: response.Content},
		llm.Message{Role: llm.RoleUser, Content: []llm.Block{llm.ToolResult{ToolUseID: "toolu_1", Content: "HI"}}},
	)
	_, err := llm.Send(t.Context(), f.model, req)
	if !errors.Is(err, llm.ErrUnexpectedResponse) || !strings.Contains(err.Error(), "without asking loom") {
		t.Errorf("error %v", err)
	}
}

func TestClaudesErrorIsReported(t *testing.T) {
	f := newFake(t, "error")
	_, err := llm.Send(t.Context(), f.model, request(user("one")))
	if err == nil || !strings.Contains(err.Error(), "Not logged in") {
		t.Errorf("error %v", err)
	}
}

func TestCancelStopsClaude(t *testing.T) {
	f := newFake(t, "hang")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := llm.Send(ctx, f.model, request(user("one")))
		done <- err
	}()
	pid := waitForStart(t, f)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
	if running(pid) {
		t.Errorf("claude %d still runs", pid)
	}
}

func TestCloseStopsWaitingProcesses(t *testing.T) {
	f := newFake(t, "echo")
	send(t, f.model, request(user("one")))
	pid := waitForStart(t, f)
	if err := f.model.Close(); err != nil {
		t.Fatal(err)
	}
	if running(pid) {
		t.Errorf("claude %d still runs", pid)
	}
}

func TestAnIdleProcessIsStopped(t *testing.T) {
	f := newFake(t, "echo")
	f.model.options.IdleTimeout = time.Millisecond
	send(t, f.model, request(user("one")))
	pid := waitForStart(t, f)
	deadline := time.Now().Add(5 * time.Second)
	for running(pid) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if running(pid) {
		t.Errorf("idle claude %d still runs", pid)
	}
}

func waitForStart(t *testing.T, f fake) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if starts := f.starts(t); len(starts) > 0 {
			pid, err := strconv.Atoi(starts[0][0])
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("claude did not start")
	return 0
}

// running is false once the process is gone and reaped.
func running(pid int) bool {
	process, err := os.FindProcess(pid)
	return err == nil && process.Signal(syscall.Signal(0)) == nil
}

func TestTheBridgeMatchesCallsByNameAndInput(t *testing.T) {
	b := &bridge{server: &http.Server{}, changed: make(chan struct{}), closed: make(chan struct{})}
	call := func(input string) <-chan string {
		answer := make(chan string, 1)
		go func() {
			params := &sdk.CallToolParamsRaw{Name: "shout", Arguments: json.RawMessage(input)}
			result, err := b.handle(t.Context(), &sdk.CallToolRequest{Params: params})
			if err != nil {
				answer <- "error: " + err.Error()
				return
			}
			answer <- result.Content[0].(*sdk.TextContent).Text
		}()
		return answer
	}
	early := call(`{"text": "ho"}`) // before claude's reply is read
	b.expect([]llm.ToolUse{
		{ID: "a", Name: "shout", Input: json.RawMessage(`{"text":"hi"}`)},
		{ID: "b", Name: "shout", Input: json.RawMessage(`{"text":"ho"}`)},
	})
	late := call(`{"text":"hi"}`)
	if err := b.nextReply(); err == nil {
		t.Error("nextReply before every call was asked for: no error")
	}
	b.answer([]llm.ToolResult{{ToolUseID: "a", Content: "HI"}, {ToolUseID: "b", Content: "HO"}})
	if got := <-early; got != "HO" {
		t.Errorf("early call got %q", got)
	}
	if got := <-late; got != "HI" {
		t.Errorf("late call got %q", got)
	}
	if got := <-call(`{"text":"hi"}`); !strings.Contains(got, "no tool call shout") {
		t.Errorf("a third call got %q", got)
	}
	if err := b.nextReply(); err != nil {
		t.Error(err)
	}
}

func TestVersions(t *testing.T) {
	for version, want := range map[string]bool{"2.1.346": true, "2.1.347": false, "2.2.0": false, "10.0.0": false, "2.0.999": true} {
		older, err := isOlder(version, MinimumVersion)
		if err != nil || older != want {
			t.Errorf("isOlder(%s) = %v, %v", version, older, err)
		}
	}
	if _, err := isOlder("2.1.x", MinimumVersion); err == nil {
		t.Error("2.1.x: no error")
	}
	t.Setenv("LOOM_FAKE_CLAUDE", "echo")
	version, err := Version(t.Context(), os.Args[0])
	if err != nil || version != MinimumVersion {
		t.Errorf("Version = %q, %v", version, err)
	}
}

func TestTheEnvironmentLeavesOutWhatWouldBillAnotherAccount(t *testing.T) {
	got := environment([]string{"PATH=/bin", "ANTHROPIC_API_KEY=k", "ANTHROPIC_AUTH_TOKEN=t", "CLAUDE_CODE_USE_BEDROCK=1", "CLAUDECODE=1", "CLAUDE_CODE_OAUTH_TOKEN=o"})
	want := []string{"PATH=/bin", "CLAUDE_CODE_OAUTH_TOKEN=o", toolTimeout}
	if !slices.Equal(got, want) {
		t.Errorf("environment %q, want %q", got, want)
	}
}
