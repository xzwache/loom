package agent_test

import (
	"context"
	"testing"
	"time"

	sdk "github.com/coder/acp-go-sdk"
	"github.com/google/go-cmp/cmp"

	"github.com/xzwache/loom/tui/agent"
	"github.com/xzwache/loom/tui/agent/agenttest"
)

func next(t *testing.T, connection *agent.Connection) agent.Event {
	t.Helper()
	select {
	case event, ok := <-connection.Events():
		if !ok {
			t.Fatal("events closed")
		}
		return event
	case <-time.After(5 * time.Second):
		t.Fatal("no event from the agent")
		return nil
	}
}

func say(text string) func(context.Context, agenttest.Turn) sdk.StopReason {
	return func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
		turn.Say(ctx, text)
		return sdk.StopReasonEndTurn
	}
}

// loom sends its commands before it answers session/new; the first version
// of the TUI waited for the UI to take them, and the UI waited for the answer.
func TestUpdatesBeforeTheSessionOpensDoNotBlockIt(t *testing.T) {
	commands := sdk.SessionUpdate{AvailableCommandsUpdate: &sdk.SessionAvailableCommandsUpdate{
		AvailableCommands: []sdk.AvailableCommand{{Name: "compact", Description: "compact the history"}},
	}}
	connection := agenttest.Connect(t, &agenttest.Agent{Opening: []sdk.SessionUpdate{commands, commands}, Turn: say("hi")})

	for range 2 {
		update, ok := next(t, connection).(agent.Update)
		if !ok || update.AvailableCommandsUpdate == nil {
			t.Fatalf("event = %+v, want the commands update", update)
		}
	}
}

func TestSendDeliversUpdatesBeforeTurnDone(t *testing.T) {
	connection := agenttest.Connect(t, &agenttest.Agent{Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
		turn.Say(ctx, "hel")
		turn.Say(ctx, "lo")
		return sdk.StopReasonEndTurn
	}})

	connection.Send("hi")
	var got []string
	for {
		event := next(t, connection)
		if update, ok := event.(agent.Update); ok {
			got = append(got, update.AgentMessageChunk.Content.Text.Text)
			continue
		}
		done, ok := event.(agent.TurnDone)
		if !ok {
			t.Fatalf("unexpected event %T", event)
		}
		if done.Err != nil || done.Stop != sdk.StopReasonEndTurn {
			t.Errorf("TurnDone = %+v, want end_turn and no error", done)
		}
		break
	}
	if diff := cmp.Diff([]string{"hel", "lo"}, got); diff != "" {
		t.Errorf("text chunks (-want +got):\n%s", diff)
	}
}

func TestPermissionAnswerReachesTheAgent(t *testing.T) {
	options := []sdk.PermissionOption{
		{Kind: sdk.PermissionOptionKindAllowOnce, Name: "Allow", OptionId: "allow"},
		{Kind: sdk.PermissionOptionKindRejectOnce, Name: "Deny", OptionId: "deny"},
	}
	tests := []struct {
		name   string
		answer func(agent.PermissionAsked)
		want   string
	}{
		{"chosen", func(asked agent.PermissionAsked) { asked.Choose("deny") }, "deny"},
		{"dismissed", func(asked agent.PermissionAsked) { asked.Dismiss() }, "cancelled"},
		// A second answer must neither block nor change the first.
		{"answered twice", func(asked agent.PermissionAsked) { asked.Choose("allow"); asked.Dismiss() }, "allow"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			connection := agenttest.Connect(t, &agenttest.Agent{Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
				outcome, err := turn.Ask(ctx, sdk.ToolCallUpdate{ToolCallId: "call-1"}, options...)
				switch {
				case err != nil:
					turn.Say(ctx, err.Error())
				case outcome.Selected != nil:
					turn.Say(ctx, string(outcome.Selected.OptionId))
				default:
					turn.Say(ctx, "cancelled")
				}
				return sdk.StopReasonEndTurn
			}})

			connection.Send("go")
			asked, ok := next(t, connection).(agent.PermissionAsked)
			if !ok {
				t.Fatal("first event is not a permission request")
			}
			if diff := cmp.Diff(options, asked.Request.Options); diff != "" {
				t.Errorf("options (-want +got):\n%s", diff)
			}
			tt.answer(asked)
			update, ok := next(t, connection).(agent.Update)
			if !ok {
				t.Fatal("no update after the answer")
			}
			if got := update.AgentMessageChunk.Content.Text.Text; got != tt.want {
				t.Errorf("the agent got %q, want %q", got, tt.want)
			}
			if _, ok := next(t, connection).(agent.TurnDone); !ok {
				t.Error("no TurnDone after the answer")
			}
		})
	}
}

func TestCancelEndsTheTurn(t *testing.T) {
	connection := agenttest.Connect(t, &agenttest.Agent{Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
		turn.Say(ctx, "working")
		<-ctx.Done()
		return sdk.StopReasonCancelled
	}})

	connection.Send("go")
	if _, ok := next(t, connection).(agent.Update); !ok {
		t.Fatal("first event is not an update")
	}
	if err := connection.Cancel(t.Context()); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	done, ok := next(t, connection).(agent.TurnDone)
	if !ok {
		t.Fatal("no TurnDone after Cancel")
	}
	if done.Stop != sdk.StopReasonCancelled {
		t.Errorf("Stop = %q, want %q", done.Stop, sdk.StopReasonCancelled)
	}
}

func TestAgentThatHangsUpEndsTheEvents(t *testing.T) {
	connection := agenttest.Connect(t, &agenttest.Agent{Turn: func(_ context.Context, turn agenttest.Turn) sdk.StopReason {
		turn.Hangup()
		return sdk.StopReasonEndTurn
	}})

	connection.Send("go")
	disconnected := false
	for event := range connection.Events() { // must end: the channel closes
		if _, ok := event.(agent.Disconnected); ok {
			disconnected = true
		}
	}
	if !disconnected {
		t.Error("no Disconnected before the events ended")
	}
}

func TestLoomExtensions(t *testing.T) {
	connection := agenttest.Connect(t, &agenttest.Agent{Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
		turn.Notify(ctx, "_dev.loom/notice", map[string]any{"kind": "budget", "message": "90% of the tokens used"})
		turn.Notify(ctx, "_dev.loom/task", map[string]any{"id": "1"}) // no panel yet: dropped
		return sdk.StopReasonEndTurn
	}})

	connection.Send("go")
	notice, ok := next(t, connection).(agent.Notice)
	if !ok {
		t.Fatal("first event is not a notice")
	}
	if want := (agent.Notice{Kind: "budget", Message: "90% of the tokens used"}); notice != want {
		t.Errorf("notice = %+v, want %+v", notice, want)
	}
	if _, ok := next(t, connection).(agent.TurnDone); !ok {
		t.Error("the task notification was not dropped")
	}
}

func TestSessionUsage(t *testing.T) {
	tests := []struct {
		name      string
		meta      map[string]any
		want      agent.Usage
		wantFound bool
		wantErr   bool
	}{
		{"none", nil, agent.Usage{}, false, false},
		{
			name:      "loom's",
			meta:      map[string]any{"dev.loom/usage": map[string]any{"input_tokens": 1000.0, "output_tokens": 200.0, "cache_read_tokens": 300.0}},
			want:      agent.Usage{InputTokens: 1000, OutputTokens: 200, CacheReadTokens: 300},
			wantFound: true,
		},
		{"malformed", map[string]any{"dev.loom/usage": "lots"}, agent.Usage{}, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, found, err := agent.SessionUsage(sdk.SessionUsageUpdate{Meta: tt.meta})
			if got != tt.want || found != tt.wantFound || (err != nil) != tt.wantErr {
				t.Errorf("SessionUsage(%v) = %+v, %v, %v; want %+v, %v, error %v", tt.meta, got, found, err, tt.want, tt.wantFound, tt.wantErr)
			}
		})
	}
}
