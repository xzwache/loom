// Package acp serves loom over the Agent Client Protocol, so editors and the
// TUI can drive it (docs/acp.md). Each ACP session is one frontend.Session.
package acp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	sdk "github.com/coder/acp-go-sdk"

	"github.com/xzwache/loom/internal/agent"
	"github.com/xzwache/loom/internal/app"
	"github.com/xzwache/loom/internal/frontend"
	"github.com/xzwache/loom/internal/mcp"
	"github.com/xzwache/loom/internal/permission"
)

// OpenRequest is what a session is opened with.
type OpenRequest struct {
	Workdir string
	// ResumeSessionID is a saved session to continue; empty starts a new one.
	ResumeSessionID string
	// MCPServers come from the client and win over configured servers.
	MCPServers map[string]mcp.ServerConfig
}

// Backend is how the server reaches loom.
type Backend struct {
	// Open opens a session that sends its updates to ui.
	Open func(ctx context.Context, request OpenRequest, ui frontend.UI) (*frontend.Session, error)
	// Sessions lists the saved sessions of a workspace, newest first.
	Sessions func(ctx context.Context, workdir string) ([]app.SessionInfo, error)
}

// extensionKey marks loom's own data in _meta, and names its
// notifications (_dev.loom/...).
const extensionKey = "dev.loom"

type server struct {
	backend         Backend
	version         string
	log             *slog.Logger
	agentConnection *sdk.AgentSideConnection
	connectionReady chan struct{} // closed once agentConnection is set

	mu       sync.Mutex
	sessions map[sdk.SessionId]*sessionEntry
	// extras: the client said it reads loom's extensions.
	extras bool
}

// sessionEntry is one open session and the ui its updates go through.
type sessionEntry struct {
	frontendSession *frontend.Session
	ui              *ui
}

// Serve answers ACP requests read from in, writing to out, until the client
// disconnects or ctx is done. Then it ends every session.
func Serve(ctx context.Context, in io.Reader, out io.Writer, backend Backend, version string, log *slog.Logger) {
	s := &server{backend: backend, version: version, log: log, connectionReady: make(chan struct{}), sessions: map[sdk.SessionId]*sessionEntry{}}
	s.agentConnection = sdk.NewAgentSideConnection(s, out, in)
	s.agentConnection.SetLogger(log)
	close(s.connectionReady)
	select {
	case <-s.agentConnection.Done():
	case <-ctx.Done():
	}
	s.mu.Lock()
	sessions := s.sessions
	s.sessions = nil
	s.mu.Unlock()
	for _, entry := range sessions {
		entry.frontendSession.Close(context.WithoutCancel(ctx), frontend.EndOther)
	}
}

var (
	_ sdk.Agent       = (*server)(nil)
	_ sdk.AgentLoader = (*server)(nil)
)

func (s *server) Initialize(_ context.Context, request sdk.InitializeRequest) (sdk.InitializeResponse, error) {
	_, extras := request.ClientCapabilities.Meta[extensionKey]
	s.mu.Lock()
	s.extras = extras
	s.mu.Unlock()
	return sdk.InitializeResponse{
		ProtocolVersion: sdk.ProtocolVersionNumber,
		AgentInfo:       &sdk.Implementation{Name: "loom", Version: s.version},
		AgentCapabilities: sdk.AgentCapabilities{
			Meta:            map[string]any{extensionKey: map[string]any{"version": 1}},
			LoadSession:     true,
			McpCapabilities: sdk.McpCapabilities{Http: true},
			SessionCapabilities: sdk.SessionCapabilities{
				Close:  &sdk.SessionCloseCapabilities{},
				List:   &sdk.SessionListCapabilities{},
				Resume: &sdk.SessionResumeCapabilities{},
			},
		},
		AuthMethods: []sdk.AuthMethod{},
	}, nil
}

// loom reads its API key from its own config.
func (s *server) Authenticate(context.Context, sdk.AuthenticateRequest) (sdk.AuthenticateResponse, error) {
	return sdk.AuthenticateResponse{}, nil
}

func (s *server) Logout(context.Context, sdk.LogoutRequest) (sdk.LogoutResponse, error) {
	return sdk.LogoutResponse{}, nil
}

func (s *server) NewSession(ctx context.Context, request sdk.NewSessionRequest) (sdk.NewSessionResponse, error) {
	entry, id, err := s.openSession(ctx, request.Cwd, "", request.McpServers)
	if err != nil {
		return sdk.NewSessionResponse{}, err
	}
	return sdk.NewSessionResponse{SessionId: id, Modes: modes(entry.frontendSession), ConfigOptions: configOptions(entry.frontendSession)}, nil
}

// LoadSession continues a saved session and sends its history as updates.
func (s *server) LoadSession(ctx context.Context, request sdk.LoadSessionRequest) (sdk.LoadSessionResponse, error) {
	entry, _, err := s.openSession(ctx, request.Cwd, string(request.SessionId), request.McpServers)
	if err != nil {
		return sdk.LoadSessionResponse{}, err
	}
	history, err := entry.frontendSession.History()
	if err != nil {
		return sdk.LoadSessionResponse{}, err
	}
	entry.ui.replay(ctx, history)
	return sdk.LoadSessionResponse{Modes: modes(entry.frontendSession), ConfigOptions: configOptions(entry.frontendSession)}, nil
}

// ResumeSession continues a saved session without sending its history.
func (s *server) ResumeSession(ctx context.Context, request sdk.ResumeSessionRequest) (sdk.ResumeSessionResponse, error) {
	entry, _, err := s.openSession(ctx, request.Cwd, string(request.SessionId), request.McpServers)
	if err != nil {
		return sdk.ResumeSessionResponse{}, err
	}
	return sdk.ResumeSessionResponse{Modes: modes(entry.frontendSession), ConfigOptions: configOptions(entry.frontendSession)}, nil
}

// openSession opens a session under loom's session id, so a client can load
// it again by the id it got.
func (s *server) openSession(ctx context.Context, workdir, resume string, servers []sdk.McpServer) (*sessionEntry, sdk.SessionId, error) {
	<-s.connectionReady
	if !filepath.IsAbs(workdir) {
		return nil, "", sdk.NewInvalidParams(map[string]any{"error": "cwd must be an absolute path"})
	}
	if resume != "" {
		s.mu.Lock()
		_, open := s.sessions[sdk.SessionId(resume)]
		s.mu.Unlock()
		if open {
			return nil, "", sdk.NewInvalidRequest(map[string]any{"error": fmt.Sprintf("session %q is already open", resume)})
		}
	}
	clientMCP, err := mcpServers(servers)
	if err != nil {
		return nil, "", err
	}
	s.mu.Lock()
	sessionUI := newUI(s.agentConnection, s.log, workdir, s.extras)
	s.mu.Unlock()
	// The session outlives this request: MCP servers it starts must keep running.
	frontendSession, err := s.backend.Open(context.WithoutCancel(ctx), OpenRequest{Workdir: workdir, ResumeSessionID: resume, MCPServers: clientMCP}, sessionUI)
	if err != nil {
		return nil, "", err
	}
	loomID, err := frontendSession.ID()
	if err != nil {
		frontendSession.Close(context.WithoutCancel(ctx), frontend.EndOther)
		return nil, "", err
	}
	id := sdk.SessionId(loomID)
	sessionUI.start(id, frontendSession) //nolint:contextcheck // it sends updates that came through Update, which has no context
	entry := &sessionEntry{frontendSession: frontendSession, ui: sessionUI}
	s.mu.Lock()
	s.sessions[id] = entry
	s.mu.Unlock()
	sessionUI.sendCommands(ctx, frontendSession.Commands())
	return entry, id, nil
}

func (s *server) ListSessions(ctx context.Context, request sdk.ListSessionsRequest) (sdk.ListSessionsResponse, error) {
	if request.Cwd == nil || !filepath.IsAbs(*request.Cwd) {
		return sdk.ListSessionsResponse{}, sdk.NewInvalidParams(map[string]any{"error": "loom lists the sessions of one cwd, an absolute path"})
	}
	found, err := s.backend.Sessions(ctx, *request.Cwd)
	if err != nil {
		return sdk.ListSessionsResponse{}, err
	}
	out := sdk.ListSessionsResponse{Sessions: []sdk.SessionInfo{}}
	for _, saved := range found {
		info := sdk.SessionInfo{SessionId: sdk.SessionId(saved.ID), Cwd: *request.Cwd, UpdatedAt: sdk.Ptr(saved.Updated.UTC().Format(time.RFC3339))}
		if saved.Title != "" {
			info.Title = sdk.Ptr(saved.Title)
		}
		out.Sessions = append(out.Sessions, info)
	}
	return out, nil
}

func (s *server) Prompt(ctx context.Context, request sdk.PromptRequest) (sdk.PromptResponse, error) {
	entry, err := s.session(request.SessionId)
	if err != nil {
		return sdk.PromptResponse{}, err
	}
	text, err := promptText(request.Prompt)
	if err != nil {
		return sdk.PromptResponse{}, err
	}
	result, err := entry.frontendSession.Prompt(ctx, text)
	switch {
	case errors.Is(err, frontend.ErrBusy), errors.Is(err, frontend.ErrClosed):
		return sdk.PromptResponse{}, sdk.NewInvalidRequest(map[string]any{"error": err.Error()})
	case err != nil:
		return sdk.PromptResponse{}, err
	}
	reason, exact := stopReason(result.Stop)
	response := sdk.PromptResponse{StopReason: reason, Usage: usage(result.Usage)}
	if !exact {
		response.Meta = map[string]any{extensionKey + "/stop": string(result.Stop)}
	}
	return response, nil
}

// Cancel stops the session's prompt. The SDK has already cancelled its
// context; this covers a prompt still starting.
func (s *server) Cancel(_ context.Context, request sdk.CancelNotification) error {
	if entry, err := s.session(request.SessionId); err == nil {
		entry.frontendSession.Cancel()
	}
	return nil
}

func (s *server) CloseSession(ctx context.Context, request sdk.CloseSessionRequest) (sdk.CloseSessionResponse, error) {
	s.mu.Lock()
	entry, ok := s.sessions[request.SessionId]
	delete(s.sessions, request.SessionId)
	s.mu.Unlock()
	if !ok {
		return sdk.CloseSessionResponse{}, unknownSession(request.SessionId)
	}
	entry.frontendSession.Close(context.WithoutCancel(ctx), frontend.EndOther)
	return sdk.CloseSessionResponse{}, nil
}

func (s *server) SetSessionConfigOption(ctx context.Context, request sdk.SetSessionConfigOptionRequest) (sdk.SetSessionConfigOptionResponse, error) {
	value := request.ValueId
	if value == nil {
		return sdk.SetSessionConfigOptionResponse{}, sdk.NewInvalidParams(map[string]any{"error": "loom's options take a value id"})
	}
	entry, err := s.session(value.SessionId)
	if err != nil {
		return sdk.SetSessionConfigOptionResponse{}, err
	}
	switch value.ConfigId {
	case optionMode:
		err = setMode(ctx, entry, string(value.Value))
	case optionModel:
		err = entry.frontendSession.SetModel(ctx, string(value.Value))
	default:
		err = sdk.NewInvalidParams(map[string]any{"error": fmt.Sprintf("unknown option %q", value.ConfigId)})
	}
	if err != nil {
		return sdk.SetSessionConfigOptionResponse{}, err
	}
	return sdk.SetSessionConfigOptionResponse{ConfigOptions: configOptions(entry.frontendSession)}, nil
}

// SetSessionMode is the older way to set the mode; ACP keeps it for clients
// that do not know config options.
func (s *server) SetSessionMode(ctx context.Context, request sdk.SetSessionModeRequest) (sdk.SetSessionModeResponse, error) {
	entry, err := s.session(request.SessionId)
	if err != nil {
		return sdk.SetSessionModeResponse{}, err
	}
	return sdk.SetSessionModeResponse{}, setMode(ctx, entry, string(request.ModeId))
}

// setMode switches the mode and tells the client, for clients that show the
// mode from updates.
func setMode(ctx context.Context, entry *sessionEntry, mode string) error {
	if !validMode(mode) {
		return sdk.NewInvalidParams(map[string]any{"error": fmt.Sprintf("unknown mode %q", mode)})
	}
	if err := entry.frontendSession.SetMode(permission.Mode(mode)); err != nil {
		return err
	}
	entry.ui.sendWith(ctx, sdk.SessionUpdate{CurrentModeUpdate: &sdk.SessionCurrentModeUpdate{CurrentModeId: sdk.SessionModeId(mode)}})
	entry.ui.sendWith(ctx, sdk.SessionUpdate{ConfigOptionUpdate: &sdk.SessionConfigOptionUpdate{ConfigOptions: configOptions(entry.frontendSession)}})
	return nil
}

func (s *server) session(id sdk.SessionId) (*sessionEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.sessions[id]
	if !ok {
		return nil, unknownSession(id)
	}
	return entry, nil
}

func unknownSession(id sdk.SessionId) error {
	return sdk.NewInvalidParams(map[string]any{"error": fmt.Sprintf("unknown session %q", id)})
}

// mcpServers turns the client's servers into loom's config. loom speaks
// stdio and http, as it says in initialize.
func mcpServers(servers []sdk.McpServer) (map[string]mcp.ServerConfig, error) {
	if len(servers) == 0 {
		return nil, nil
	}
	out := map[string]mcp.ServerConfig{}
	for _, clientServer := range servers {
		switch {
		case clientServer.Stdio != nil:
			env := map[string]string{}
			for _, variable := range clientServer.Stdio.Env {
				env[variable.Name] = variable.Value
			}
			out[clientServer.Stdio.Name] = mcp.ServerConfig{Command: clientServer.Stdio.Command, Args: clientServer.Stdio.Args, Env: env}
		case clientServer.Http != nil:
			headers := map[string]string{}
			for _, header := range clientServer.Http.Headers {
				headers[header.Name] = header.Value
			}
			out[clientServer.Http.Name] = mcp.ServerConfig{Type: mcp.HTTP, URL: clientServer.Http.Url, Headers: headers}
		default:
			return nil, sdk.NewInvalidParams(map[string]any{"error": "loom takes stdio and http MCP servers"})
		}
	}
	return out, nil
}

// promptText joins the prompt's text; a resource link becomes its URI.
// loom says it takes text only, so other blocks are refused.
func promptText(blocks []sdk.ContentBlock) (string, error) {
	var parts []string
	for _, block := range blocks {
		switch {
		case block.Text != nil:
			parts = append(parts, block.Text.Text)
		case block.ResourceLink != nil:
			parts = append(parts, block.ResourceLink.Uri)
		default:
			return "", sdk.NewInvalidParams(map[string]any{"error": "loom takes text and resource links only"})
		}
	}
	return strings.Join(parts, "\n"), nil
}

// stopReason maps loom's stop to ACP's; false means ACP has none for it, so
// the reply says end_turn and carries loom's reason in _meta.
func stopReason(stop agent.StopReason) (sdk.StopReason, bool) {
	switch stop {
	case agent.StopDone:
		return sdk.StopReasonEndTurn, true
	case agent.StopCancelled:
		return sdk.StopReasonCancelled, true
	case agent.StopMaxTurns:
		return sdk.StopReasonMaxTurnRequests, true
	case agent.StopTruncated:
		return sdk.StopReasonMaxTokens, true
	case agent.StopRefusal:
		return sdk.StopReasonRefusal, true
	default:
		return sdk.StopReasonEndTurn, false
	}
}
