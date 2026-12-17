// Package agenttest runs a scripted ACP agent, so the TUI can be tested
// without a real agent: on pipes in the test's process (Connect), or as a
// process of its own (Serve):
//
//	connection := agenttest.Connect(t, &agenttest.Agent{Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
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
	"time"

	sdk "github.com/coder/acp-go-sdk"

	"github.com/xzwache/loom/tui/agent"
)

// Agent answers every prompt by running Turn. Name and ConfigOptions are what
// it says when a session opens; Opening are updates it sends before it
// answers session/new, as loom does with its commands.
type Agent struct {
	Name          string
	ConfigOptions []sdk.SessionConfigOption
	Opening       []sdk.SessionUpdate
	Turn          func(ctx context.Context, turn Turn) sdk.StopReason

	// Serve sets connection and hangup, then closes ready: the SDK may call
	// handlers before it has them.
	ready      chan struct{}
	connection *sdk.AgentSideConnection
	hangup     func()

	mu      sync.Mutex
	prompts []string
}

func (a *Agent) peer() *sdk.AgentSideConnection {
	<-a.ready
	return a.connection
}

const SessionID sdk.SessionId = "session-1"

// Turn is one prompt being answered.
type Turn struct {
	Prompt string
	agent  *Agent
}

func (t Turn) Send(ctx context.Context, update sdk.SessionUpdate) {
	_ = t.agent.peer().SessionUpdate(ctx, sdk.SessionNotification{SessionId: SessionID, Update: update})
}

func (t Turn) Say(ctx context.Context, text string) { t.Send(ctx, sdk.UpdateAgentMessageText(text)) }

// Notify sends one of loom's extension notifications, such as
// "_dev.loom/notice".
func (t Turn) Notify(ctx context.Context, method string, params map[string]any) {
	_ = t.agent.peer().NotifyExtension(ctx, method, params)
}

// Ask requests permission with the given options and returns the outcome.
func (t Turn) Ask(ctx context.Context, call sdk.ToolCallUpdate, options ...sdk.PermissionOption) (sdk.RequestPermissionOutcome, error) {
	response, err := t.agent.peer().RequestPermission(ctx, sdk.RequestPermissionRequest{SessionId: SessionID, ToolCall: call, Options: options})
	return response.Outcome, err
}

// Hangup closes the agent's output, as an agent that crashes does.
func (t Turn) Hangup() {
	<-t.agent.ready
	t.agent.hangup()
}

const connectTimeout = 5 * time.Second

// Connect opens a session with a on pipes. The connection closes with the
// test.
func Connect(t *testing.T, a *Agent) *agent.Connection {
	t.Helper()
	agentIn, clientOut := io.Pipe()
	clientIn, agentOut := io.Pipe()
	go Serve(a, agentIn, agentOut)

	ctx, cancel := context.WithTimeout(t.Context(), connectTimeout)
	defer cancel()
	connection, err := agent.Connect(ctx, clientOut, clientIn, agent.Options{Workdir: "/work", Version: "test"})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() {
		if err := connection.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return connection
}

// Serve answers ACP on in and out until the client goes away, then closes
// out, like a process that exits when its input closes.
func Serve(a *Agent, in io.Reader, out io.WriteCloser) {
	a.ready = make(chan struct{})
	connection := sdk.NewAgentSideConnection(server{a}, out, in)
	connection.SetLogger(slog.New(slog.DiscardHandler))
	a.connection, a.hangup = connection, func() { _ = out.Close() }
	close(a.ready)
	<-connection.Done()
	_ = out.Close()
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

func (s server) NewSession(ctx context.Context, _ sdk.NewSessionRequest) (sdk.NewSessionResponse, error) {
	turn := Turn{agent: s.agent}
	for _, update := range s.agent.Opening {
		turn.Send(ctx, update)
	}
	return sdk.NewSessionResponse{SessionId: SessionID, ConfigOptions: s.agent.ConfigOptions}, nil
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
