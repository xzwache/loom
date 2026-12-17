package agent

import (
	"context"
	"errors"

	sdk "github.com/coder/acp-go-sdk"
)

// client answers the agent's requests by turning them into events.
type client struct{ connection *Connection }

var (
	_ sdk.Client                 = client{}
	_ sdk.ExtensionMethodHandler = client{}
)

func (c client) SessionUpdate(_ context.Context, notification sdk.SessionNotification) error {
	c.connection.post(Update{notification.Update})
	return nil
}

// RequestPermission waits for the user. A closed connection or a request the
// agent withdrew counts as cancelled, as ACP asks.
func (c client) RequestPermission(ctx context.Context, request sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	cancelled := sdk.RequestPermissionResponse{Outcome: sdk.NewRequestPermissionOutcomeCancelled()}
	// Size 1, so the UI never blocks on an answer nobody waits for anymore.
	answerChannel := make(chan sdk.RequestPermissionOutcome, 1)
	if !c.connection.post(PermissionAsked{Request: request, answer: answerChannel}) {
		return cancelled, nil
	}
	select {
	case outcome := <-answerChannel:
		return sdk.RequestPermissionResponse{Outcome: outcome}, nil
	case <-ctx.Done():
		return cancelled, nil
	case <-c.connection.closed:
		return cancelled, nil
	}
}

// The TUI says in initialize that it offers no files or terminals.
var errNotOffered = errors.New("the TUI does not offer this")

func (client) ReadTextFile(context.Context, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	return sdk.ReadTextFileResponse{}, errNotOffered
}

func (client) WriteTextFile(context.Context, sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	return sdk.WriteTextFileResponse{}, errNotOffered
}

func (client) CreateTerminal(context.Context, sdk.CreateTerminalRequest) (sdk.CreateTerminalResponse, error) {
	return sdk.CreateTerminalResponse{}, errNotOffered
}

func (client) KillTerminal(context.Context, sdk.KillTerminalRequest) (sdk.KillTerminalResponse, error) {
	return sdk.KillTerminalResponse{}, errNotOffered
}

func (client) TerminalOutput(context.Context, sdk.TerminalOutputRequest) (sdk.TerminalOutputResponse, error) {
	return sdk.TerminalOutputResponse{}, errNotOffered
}

func (client) ReleaseTerminal(context.Context, sdk.ReleaseTerminalRequest) (sdk.ReleaseTerminalResponse, error) {
	return sdk.ReleaseTerminalResponse{}, errNotOffered
}

func (client) WaitForTerminalExit(context.Context, sdk.WaitForTerminalExitRequest) (sdk.WaitForTerminalExitResponse, error) {
	return sdk.WaitForTerminalExitResponse{}, errNotOffered
}
