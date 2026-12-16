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

func next(t *testing.T, session *agent.Session) agent.Event {
	t.Helper()
	select {
	case event := <-session.Events():
		return event
	case <-time.After(5 * time.Second):
		t.Fatal("no event from the agent")
		return nil
	}
}

func TestSendDeliversUpdatesBeforeTurnDone(t *testing.T) {
	session := agenttest.Connect(t, &agenttest.Agent{Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
		turn.Say(ctx, "hel")
		turn.Say(ctx, "lo")
		return sdk.StopReasonEndTurn
	}})

	session.Send("hi")
	var got []string
	for {
		switch event := next(t, session).(type) {
		case agent.Update:
			got = append(got, event.AgentMessageChunk.Content.Text.Text)
			continue
		case agent.TurnDone:
			if event.Err != nil || event.Stop != sdk.StopReasonEndTurn {
				t.Errorf("TurnDone = %+v, want end_turn and no error", event)
			}
		default:
			t.Fatalf("unexpected event %T", event)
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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			session := agenttest.Connect(t, &agenttest.Agent{Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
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

			session.Send("go")
			asked, ok := next(t, session).(agent.PermissionAsked)
			if !ok {
				t.Fatal("first event is not a permission request")
			}
			if diff := cmp.Diff(options, asked.Request.Options); diff != "" {
				t.Errorf("options (-want +got):\n%s", diff)
			}
			tt.answer(asked)
			update, ok := next(t, session).(agent.Update)
			if !ok {
				t.Fatal("no update after the answer")
			}
			if got := update.AgentMessageChunk.Content.Text.Text; got != tt.want {
				t.Errorf("the agent got %q, want %q", got, tt.want)
			}
			if _, ok := next(t, session).(agent.TurnDone); !ok {
				t.Error("no TurnDone after the answer")
			}
		})
	}
}

func TestCancelEndsTheTurn(t *testing.T) {
	session := agenttest.Connect(t, &agenttest.Agent{Turn: func(ctx context.Context, turn agenttest.Turn) sdk.StopReason {
		turn.Say(ctx, "working")
		<-ctx.Done()
		return sdk.StopReasonCancelled
	}})

	session.Send("go")
	if _, ok := next(t, session).(agent.Update); !ok {
		t.Fatal("first event is not an update")
	}
	if err := session.Cancel(t.Context()); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	done, ok := next(t, session).(agent.TurnDone)
	if !ok {
		t.Fatal("no TurnDone after Cancel")
	}
	if done.Stop != sdk.StopReasonCancelled {
		t.Errorf("Stop = %q, want %q", done.Stop, sdk.StopReasonCancelled)
	}
}
