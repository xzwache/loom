// Package agent runs an ACP agent and speaks to it as the client, for one
// session. Everything the agent says arrives as an Event on one channel, in
// the order it happened:
//
//	session, err := agent.Start(ctx, []string{"loom", "acp"}, workdir, stderr, log)
//	session.Send("fix the test")
//	for event := range session.Events() { ... } // Update, PermissionAsked, TurnDone, Disconnected
package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"sync"
	"time"

	sdk "github.com/coder/acp-go-sdk"
)

type Event interface{ event() }

// Update is one session/update from the agent.
type Update struct{ sdk.SessionUpdate }

// PermissionAsked waits for Choose or Dismiss; the agent's tool call waits
// with it.
type PermissionAsked struct {
	Request sdk.RequestPermissionRequest
	answer  chan<- sdk.RequestPermissionOutcome
}

// TurnDone ends a Send. Err is set when the prompt request itself failed.
type TurnDone struct {
	Stop sdk.StopReason
	Err  error
}

// Disconnected means the agent is gone; no more events follow.
type Disconnected struct{}

func (Update) event()          {}
func (PermissionAsked) event() {}
func (TurnDone) event()        {}
func (Disconnected) event()    {}

func (p PermissionAsked) Choose(option sdk.PermissionOptionId) {
	p.answer <- sdk.NewRequestPermissionOutcomeSelected(option)
}
func (p PermissionAsked) Dismiss() { p.answer <- sdk.NewRequestPermissionOutcomeCancelled() }

type Session struct {
	// Name, Options and Modes are what the agent said when the session
	// opened; later changes come as updates.
	Name    string
	Options []sdk.SessionConfigOption
	Modes   *sdk.SessionModeState

	connection *sdk.ClientSideConnection
	id         sdk.SessionId
	toAgent    io.Closer
	process    *exec.Cmd // nil when connected over pipes

	events    chan Event
	closed    chan struct{}
	closeOnce sync.Once
	turns     sync.WaitGroup // running Sends
}

// Start runs command as an ACP agent in workdir. Its stderr goes to stderr,
// since the terminal belongs to the TUI.
func Start(ctx context.Context, command []string, workdir string, stderr io.Writer, log *slog.Logger) (*Session, error) {
	if len(command) == 0 {
		return nil, errors.New("no agent command")
	}
	// Not CommandContext: Close ends the agent, so it can save its session.
	process := exec.Command(command[0], command[1:]...) //nolint:gosec // G204: the user names the agent to run
	process.Dir = workdir
	process.Stderr = stderr
	toAgent, err := process.StdinPipe()
	if err != nil {
		return nil, err
	}
	fromAgent, err := process.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := process.Start(); err != nil {
		return nil, fmt.Errorf("start agent %q: %w", command[0], err)
	}
	session, err := Connect(ctx, toAgent, fromAgent, workdir, log)
	if err != nil {
		_ = process.Process.Kill()
		_ = process.Wait()
		return nil, err
	}
	session.process = process
	return session, nil
}

// Connect opens a session with an agent already running at the other end of
// the pipes.
func Connect(ctx context.Context, toAgent io.WriteCloser, fromAgent io.Reader, workdir string, log *slog.Logger) (*Session, error) {
	session := &Session{toAgent: toAgent, events: make(chan Event), closed: make(chan struct{})}
	session.connection = sdk.NewClientSideConnection(client{session}, toAgent, fromAgent)
	session.connection.SetLogger(log)

	initialized, err := session.connection.Initialize(ctx, sdk.InitializeRequest{
		ProtocolVersion: sdk.ProtocolVersionNumber,
		ClientInfo:      &sdk.Implementation{Name: "loom-tui", Version: "0"},
	})
	if err != nil {
		_ = toAgent.Close()
		return nil, fmt.Errorf("initialize: %w", err)
	}
	if initialized.AgentInfo != nil {
		session.Name = initialized.AgentInfo.Name
	}
	opened, err := session.connection.NewSession(ctx, sdk.NewSessionRequest{Cwd: workdir, McpServers: []sdk.McpServer{}})
	if err != nil {
		_ = toAgent.Close()
		return nil, fmt.Errorf("new session: %w", err)
	}
	session.id, session.Options, session.Modes = opened.SessionId, opened.ConfigOptions, opened.Modes

	go func() {
		select {
		case <-session.connection.Done():
			session.post(Disconnected{})
		case <-session.closed:
		}
	}()
	return session, nil
}

// Events delivers until Close. The agent waits while an event is unread.
func (s *Session) Events() <-chan Event { return s.events }

// Send starts a turn. Its updates come as events, then one TurnDone.
func (s *Session) Send(text string) {
	s.turns.Go(func() {
		// Not cancelled by a context: Cancel ends the turn by protocol, and
		// Close ends the connection, which ends the request.
		response, err := s.connection.Prompt(context.Background(), sdk.PromptRequest{
			SessionId: s.id,
			Prompt:    []sdk.ContentBlock{sdk.TextBlock(text)},
		})
		s.post(TurnDone{Stop: response.StopReason, Err: err})
	})
}

// Cancel asks the agent to stop the running turn; its TurnDone follows.
func (s *Session) Cancel(ctx context.Context) error {
	return s.connection.Cancel(ctx, sdk.CancelNotification{SessionId: s.id})
}

const exitWait = 5 * time.Second

// Close ends the agent: it closes its stdin, so the agent can save and exit,
// and kills it after exitWait.
func (s *Session) Close() error {
	var err error
	s.closeOnce.Do(func() {
		close(s.closed)
		err = s.toAgent.Close()
		if s.process != nil {
			timer := time.AfterFunc(exitWait, func() { _ = s.process.Process.Kill() })
			_ = s.process.Wait() // a nonzero exit after a closed stdin is not a failure here
			timer.Stop()
		}
		s.turns.Wait()
	})
	return err
}

// post delivers an event unless the session is closed.
func (s *Session) post(event Event) bool {
	select {
	case s.events <- event:
		return true
	case <-s.closed:
		return false
	}
}
