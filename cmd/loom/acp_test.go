package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	sdk "github.com/coder/acp-go-sdk"

	"github.com/xzwache/loom/internal/llm/llmtest"
)

// textClient is an ACP client that keeps the agent's message text.
type textClient struct {
	mu   sync.Mutex
	text strings.Builder
}

func (c *textClient) SessionUpdate(_ context.Context, notification sdk.SessionNotification) error {
	if notification.Update.AgentMessageChunk != nil {
		c.mu.Lock()
		c.text.WriteString(notification.Update.AgentMessageChunk.Content.Text.Text)
		c.mu.Unlock()
	}
	return nil
}

var errNotUsed = errors.New("not used")

func (c *textClient) RequestPermission(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	return sdk.RequestPermissionResponse{}, errNotUsed
}

func (c *textClient) ReadTextFile(context.Context, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	return sdk.ReadTextFileResponse{}, errNotUsed
}

func (c *textClient) WriteTextFile(context.Context, sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	return sdk.WriteTextFileResponse{}, errNotUsed
}

func (c *textClient) CreateTerminal(context.Context, sdk.CreateTerminalRequest) (sdk.CreateTerminalResponse, error) {
	return sdk.CreateTerminalResponse{}, errNotUsed
}

func (c *textClient) KillTerminal(context.Context, sdk.KillTerminalRequest) (sdk.KillTerminalResponse, error) {
	return sdk.KillTerminalResponse{}, errNotUsed
}

func (c *textClient) TerminalOutput(context.Context, sdk.TerminalOutputRequest) (sdk.TerminalOutputResponse, error) {
	return sdk.TerminalOutputResponse{}, errNotUsed
}

func (c *textClient) ReleaseTerminal(context.Context, sdk.ReleaseTerminalRequest) (sdk.ReleaseTerminalResponse, error) {
	return sdk.ReleaseTerminalResponse{}, errNotUsed
}

func (c *textClient) WaitForTerminalExit(context.Context, sdk.WaitForTerminalExitRequest) (sdk.WaitForTerminalExitResponse, error) {
	return sdk.WaitForTerminalExitResponse{}, errNotUsed
}

func TestACPServesAPrompt(t *testing.T) {
	te := newTestEnv(t, nil, llmtest.TextReply("hello from loom"))
	agentIn, clientOut := io.Pipe()
	clientIn, agentOut := io.Pipe()
	te.stdin = agentIn
	te.env.stdout = agentOut
	code := make(chan int, 1)
	go func() { code <- run(context.Background(), []string{"acp"}, te.env) }()

	client := &textClient{}
	connection := sdk.NewClientSideConnection(client, clientOut, clientIn)
	if _, err := connection.Initialize(context.Background(), sdk.InitializeRequest{ProtocolVersion: sdk.ProtocolVersionNumber}); err != nil {
		t.Fatal(err)
	}
	session, err := connection.NewSession(context.Background(), sdk.NewSessionRequest{Cwd: t.TempDir(), McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	response, err := connection.Prompt(context.Background(), sdk.PromptRequest{SessionId: session.SessionId, Prompt: []sdk.ContentBlock{sdk.TextBlock("hi")}})
	if err != nil || response.StopReason != sdk.StopReasonEndTurn {
		t.Fatalf("prompt = %+v, %v", response, err)
	}
	if got := client.text.String(); got != "hello from loom" {
		t.Errorf("message = %q", got)
	}

	_ = clientOut.Close() // the client goes away
	if c := <-code; c != exitOK {
		t.Errorf("exit code %d, want %d; stderr:\n%s", c, exitOK, te.stderr)
	}
}

func TestACPRefusesTaskFlags(t *testing.T) {
	te := newTestEnv(t, nil)
	if code := run(context.Background(), []string{"acp", "-p", "fix it"}, te.env); code != exitUsage {
		t.Errorf("exit code %d, want %d", code, exitUsage)
	}
}
