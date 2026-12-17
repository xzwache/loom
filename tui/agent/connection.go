// Package agent runs an ACP agent and speaks to it as the client, for one
// session. Everything the agent says arrives as an Event on one channel, in
// the order it happened:
//
//	connection, err := agent.Start(ctx, []string{"loom", "acp"}, options)
//	connection.Send("fix the test")
//	for event := range connection.Events() { ... } // ends after Disconnected or Close
package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	sdk "github.com/coder/acp-go-sdk"
)

type Event interface{ event() }

// Update is one session/update from the agent.
type Update struct{ sdk.SessionUpdate }

// PermissionAsked waits for Choose or Dismiss; the agent's tool call waits
// with it. Only the first answer counts.
type PermissionAsked struct {
	Request sdk.RequestPermissionRequest
	answer  chan<- sdk.RequestPermissionOutcome
}

// TurnDone ends a Send. Err is set when the prompt request itself failed.
type TurnDone struct {
	Stop sdk.StopReason
	Err  error
}

// Notice is a message from loom that is not part of the conversation, such
// as a budget warning. Only agents that speak loom's extension send it.
type Notice struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// Disconnected means the agent is gone; the channel closes after it. Stderr
// is the end of what the agent wrote there, when it runs as a process.
type Disconnected struct{ Stderr string }

func (Update) event()          {}
func (PermissionAsked) event() {}
func (TurnDone) event()        {}
func (Notice) event()          {}
func (Disconnected) event()    {}

// Choose and Dismiss never block: the first answer is taken, later ones
// are dropped.
func (p PermissionAsked) Choose(option sdk.PermissionOptionId) {
	p.reply(sdk.NewRequestPermissionOutcomeSelected(option))
}
func (p PermissionAsked) Dismiss() { p.reply(sdk.NewRequestPermissionOutcomeCancelled()) }

func (p PermissionAsked) reply(outcome sdk.RequestPermissionOutcome) {
	select {
	case p.answer <- outcome:
	default:
	}
}

type Options struct {
	Workdir string // absolute
	Version string // the TUI's, sent in initialize
	// Stderr gets the agent's stderr when it runs as a process, since the
	// terminal belongs to the TUI.
	Stderr io.Writer
	Log    *slog.Logger
}

type Connection struct {
	// Name, ConfigOptions and Modes are what the agent said when the session
	// opened; later changes come as updates.
	Name          string
	ConfigOptions []sdk.SessionConfigOption
	Modes         *sdk.SessionModeState

	peer      *sdk.ClientSideConnection
	sessionID sdk.SessionId
	toAgent   io.Closer
	fromAgent io.Closer
	process   *exec.Cmd   // nil when connected over pipes
	stderr    *stderrTail // nil when connected over pipes
	workdir   string
	version   string
	log       *slog.Logger

	queue     queue
	events    chan Event
	closed    chan struct{}
	closeOnce sync.Once
	// background runs the queue's delivery, the disconnect watcher and the
	// turns; Close waits for all of them.
	background sync.WaitGroup
}

// Start runs command as an ACP agent in options.Workdir and opens a session.
func Start(ctx context.Context, command []string, options Options) (*Connection, error) {
	if len(command) == 0 {
		return nil, errors.New("no agent command")
	}
	// Not CommandContext: Close ends the agent, so it can save its session.
	process := exec.Command(command[0], command[1:]...) //nolint:gosec // G204: the user names the agent to run
	process.Dir = options.Workdir
	tail := &stderrTail{}
	process.Stderr = tail
	if options.Stderr != nil {
		process.Stderr = io.MultiWriter(options.Stderr, tail)
	}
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
	connection := newConnection(toAgent, fromAgent, process, tail, options)
	if err := connection.open(ctx); err != nil {
		_ = connection.Close()
		if said := tail.String(); said != "" {
			err = fmt.Errorf("%w\nthe agent wrote:\n%s", err, said)
		}
		return nil, err
	}
	return connection, nil
}

// Connect opens a session with an agent already running at the other end of
// the pipes.
func Connect(ctx context.Context, toAgent io.WriteCloser, fromAgent io.ReadCloser, options Options) (*Connection, error) {
	connection := newConnection(toAgent, fromAgent, nil, nil, options)
	if err := connection.open(ctx); err != nil {
		_ = connection.Close()
		return nil, err
	}
	return connection, nil
}

func newConnection(toAgent io.WriteCloser, fromAgent io.ReadCloser, process *exec.Cmd, stderr *stderrTail, options Options) *Connection {
	log := options.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	c := &Connection{
		toAgent: toAgent, fromAgent: fromAgent, process: process, stderr: stderr,
		workdir: options.Workdir, version: options.Version, log: log,
		queue: newQueue(), events: make(chan Event), closed: make(chan struct{}),
	}
	c.peer = sdk.NewClientSideConnection(client{c}, toAgent, fromAgent)
	c.peer.SetLogger(log)
	c.background.Go(c.deliver)
	c.background.Go(func() {
		select {
		case <-c.peer.Done():
			c.post(Disconnected{Stderr: c.stderr.String()})
		case <-c.closed:
		}
	})
	return c
}

// loomExtension names loom's _meta data and notifications. Saying it in
// initialize makes loom send them.
const loomExtension = "dev.loom"

func (c *Connection) open(ctx context.Context) error {
	initialized, err := c.peer.Initialize(ctx, sdk.InitializeRequest{
		ProtocolVersion:    sdk.ProtocolVersionNumber,
		ClientInfo:         &sdk.Implementation{Name: "loom-tui", Version: c.version},
		ClientCapabilities: sdk.ClientCapabilities{Meta: map[string]any{loomExtension: map[string]any{"version": 1}}},
	})
	if err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	if initialized.AgentInfo != nil {
		c.Name = initialized.AgentInfo.Name
	}
	opened, err := c.peer.NewSession(ctx, sdk.NewSessionRequest{Cwd: c.workdir, McpServers: []sdk.McpServer{}})
	if err != nil {
		return fmt.Errorf("new session: %w", err)
	}
	c.sessionID, c.ConfigOptions, c.Modes = opened.SessionId, opened.ConfigOptions, opened.Modes
	return nil
}

// Events delivers until the agent disconnects or Close; then it is closed.
func (c *Connection) Events() <-chan Event { return c.events }

// Send starts a turn. Its updates come as events, then one TurnDone.
func (c *Connection) Send(text string) {
	c.background.Go(func() {
		// Not cancelled by a context: Cancel ends the turn by protocol, and
		// Close ends the connection, which ends the request.
		response, err := c.peer.Prompt(context.Background(), sdk.PromptRequest{
			SessionId: c.sessionID,
			Prompt:    []sdk.ContentBlock{sdk.TextBlock(text)},
		})
		c.post(TurnDone{Stop: response.StopReason, Err: err})
	})
}

// Cancel asks the agent to stop the running turn; its TurnDone follows.
func (c *Connection) Cancel(ctx context.Context) error {
	return c.peer.Cancel(ctx, sdk.CancelNotification{SessionId: c.sessionID})
}

const exitWait = 5 * time.Second

// Close ends the agent: it closes the agent's input, so the agent can save
// and exit, and kills it after exitWait. Then it closes the agent's output,
// which ends requests still waiting, and waits for everything it started.
func (c *Connection) Close() error {
	var err error
	c.closeOnce.Do(func() {
		close(c.closed)
		err = c.toAgent.Close()
		if c.process != nil {
			c.stopProcess()
		}
		_ = c.fromAgent.Close() // after Wait, exec has closed it already
		c.background.Wait()
	})
	return err
}

func (c *Connection) stopProcess() {
	var killed atomic.Bool
	timer := time.AfterFunc(exitWait, func() {
		killed.Store(true)
		_ = c.process.Process.Kill()
	})
	err := c.process.Wait()
	timer.Stop()
	switch {
	case killed.Load():
		c.log.Warn("agent killed: it did not exit after its input closed", "waited", exitWait)
	case err != nil:
		c.log.Warn("agent exited with an error", "error", err, "stderr", c.stderr.String())
	}
}

// post queues an event for the UI unless the connection is closed. It never
// waits for the UI: see queue.
func (c *Connection) post(event Event) bool {
	select {
	case <-c.closed:
		return false
	default:
	}
	c.queue.push(event)
	return true
}

// deliver hands queued events to Events in order, and closes it after
// Disconnected or on Close.
func (c *Connection) deliver() {
	defer close(c.events)
	for {
		event, ok := c.queue.take(c.closed)
		if !ok {
			return
		}
		select {
		case c.events <- event:
		case <-c.closed:
			return
		}
		if _, gone := event.(Disconnected); gone {
			return
		}
	}
}
