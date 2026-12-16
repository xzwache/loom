// Package agenttest runs a scripted ACP agent over pipes, so the TUI can be
// tested without a real agent:
//
//	session := agenttest.Connect(t, &agenttest.Agent{Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
//		turn.Say(ctx, "hello")
//		return sdk.StopReasonEndTurn
//	}})
package agenttest

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"

	sdk "github.com/coder/acp-go-sdk"

	"github.com/xzwache/loom/tui/agent"
)

// Agent answers every prompt by running Turn. Name and Options are what it
// says when a session opens.
type Agent struct {
	Name    string
	Options []sdk.SessionConfigOption
	Turn    func(ctx context.Context, turn Turn) sdk.StopReason

	connection *sdk.AgentSideConnection

	mu      sync.Mutex
	prompts []string
}

const SessionID sdk.SessionId = "session-1"

// Turn is one prompt being answered.
type Turn struct {
	Prompt string
	agent  *Agent
}

func (t Turn) Send(ctx context.Context, update sdk.SessionUpdate) {
	_ = t.agent.connection.SessionUpdate(ctx, sdk.SessionNotification{SessionId: SessionID, Update: update})
}

func (t Turn) Say(ctx context.Context, text string) { t.Send(ctx, sdk.UpdateAgentMessageText(text)) }

// Ask requests permission with the given options and returns the outcome.
func (t Turn) Ask(ctx context.Context, call sdk.ToolCallUpdate, options ...sdk.PermissionOption) (sdk.RequestPermissionOutcome, error) {
	response, err := t.agent.connection.RequestPermission(ctx, sdk.RequestPermissionRequest{SessionId: SessionID, ToolCall: call, Options: options})
	return response.Outcome, err
}

// Connect opens a session with a on pipes. The session closes with the test.
func Connect(t *testing.T, a *Agent) *agent.Session {
	t.Helper()
	agentIn, clientOut := io.Pipe()
	clientIn, agentOut := io.Pipe()
	log := slog.New(slog.DiscardHandler)
	a.connection = sdk.NewAgentSideConnection(server{a}, agentOut, agentIn)
	a.connection.SetLogger(log)
	// Like a process that exits when its stdin closes.
	go func() {
		<-a.connection.Done()
		_ = agentOut.Close()
	}()

	session, err := agent.Connect(t.Context(), clientOut, clientIn, "/work", log)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() {
		if err := session.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return session
}

// Prompts are the prompts the agent got, in order.
func (a *Agent) Prompts() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.prompts...)
}

// server is the agent's side of ACP; only what the TUI calls does anything.
type server struct{ agent *Agent }

var _ sdk.Agent = server{}

func (s server) Initialize(context.Context, sdk.InitializeRequest) (sdk.InitializeResponse, error) {
	return sdk.InitializeResponse{
		ProtocolVersion: sdk.ProtocolVersionNumber,
		AgentInfo:       &sdk.Implementation{Name: s.agent.Name, Version: "test"},
		AuthMethods:     []sdk.AuthMethod{},
	}, nil
}

func (s server) NewSession(context.Context, sdk.NewSessionRequest) (sdk.NewSessionResponse, error) {
	return sdk.NewSessionResponse{SessionId: SessionID, ConfigOptions: s.agent.Options}, nil
}

func (s server) Prompt(ctx context.Context, request sdk.PromptRequest) (sdk.PromptResponse, error) {
	var text string
	for _, block := range request.Prompt {
		if block.Text != nil {
			text += block.Text.Text
		}
	}
	s.agent.mu.Lock()
	s.agent.prompts = append(s.agent.prompts, text)
	s.agent.mu.Unlock()
	return sdk.PromptResponse{StopReason: s.agent.Turn(ctx, Turn{Prompt: text, agent: s.agent})}, nil
}

// Cancel needs nothing here: the SDK cancels the prompt's context.
func (server) Cancel(context.Context, sdk.CancelNotification) error { return nil }

func (server) Authenticate(context.Context, sdk.AuthenticateRequest) (sdk.AuthenticateResponse, error) {
	return sdk.AuthenticateResponse{}, nil
}

func (server) Logout(context.Context, sdk.LogoutRequest) (sdk.LogoutResponse, error) {
	return sdk.LogoutResponse{}, nil
}

func (server) CloseSession(context.Context, sdk.CloseSessionRequest) (sdk.CloseSessionResponse, error) {
	return sdk.CloseSessionResponse{}, nil
}

func (server) ListSessions(context.Context, sdk.ListSessionsRequest) (sdk.ListSessionsResponse, error) {
	return sdk.ListSessionsResponse{Sessions: []sdk.SessionInfo{}}, nil
}

func (server) ResumeSession(context.Context, sdk.ResumeSessionRequest) (sdk.ResumeSessionResponse, error) {
	return sdk.ResumeSessionResponse{}, sdk.NewMethodNotFound("session/resume")
}

func (server) SetSessionConfigOption(context.Context, sdk.SetSessionConfigOptionRequest) (sdk.SetSessionConfigOptionResponse, error) {
	return sdk.SetSessionConfigOptionResponse{}, sdk.NewMethodNotFound("session/set_config_option")
}

func (server) SetSessionMode(context.Context, sdk.SetSessionModeRequest) (sdk.SetSessionModeResponse, error) {
	return sdk.SetSessionModeResponse{}, sdk.NewMethodNotFound("session/set_mode")
}
