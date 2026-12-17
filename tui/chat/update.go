package chat

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	sdk "github.com/coder/acp-go-sdk"

	"github.com/xzwache/loom/tui/agent"
)

// cancelFailed reports a cancel the agent never got.
type cancelFailed struct{ err error }

const cancelTimeout = 5 * time.Second

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var command tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.input.SetWidth(msg.Width - 2)
	case tea.KeyPressMsg:
		m, command = m.key(msg)
	case agent.Update:
		m.apply(msg.SessionUpdate)
		command = waitForEvent(m.connection)
	case agent.PermissionAsked:
		m.asked = append(m.asked, msg)
		command = waitForEvent(m.connection)
	case agent.TurnDone:
		m = m.turnDone(msg)
		command = waitForEvent(m.connection)
	case agent.Notice:
		m.notice(msg.Kind + ": " + msg.Message)
		command = waitForEvent(m.connection)
	case agent.Disconnected:
		m.gone, m.busy, m.asked = true, false, nil
		text := "The agent has exited. Ctrl+C quits."
		if msg.Stderr != "" {
			text += "\nIt wrote:\n" + msg.Stderr
		}
		m.notice(text)
	case cancelFailed:
		m.notice("cancel not sent: " + msg.err.Error())
	default:
		m.input, command = m.input.Update(msg)
	}
	m.layout()
	return m, command
}

func (m Model) key(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "ctrl+o":
		m.expanded = !m.expanded
		return m, nil
	case "pgup":
		m.transcript.PageUp()
		return m, nil
	case "pgdown":
		m.transcript.PageDown()
		return m, nil
	}
	if len(m.asked) > 0 {
		return m.answer(msg)
	}
	switch msg.String() {
	case "esc":
		if m.busy {
			return m, m.cancel()
		}
		return m, nil
	case "enter":
		text := strings.TrimSpace(m.input.Value())
		if text == "" || m.gone {
			return m, nil
		}
		m.input.Reset()
		if m.busy {
			m.queue = append(m.queue, text)
			return m, nil
		}
		return m.send(text), nil
	}
	var command tea.Cmd
	m.input, command = m.input.Update(msg)
	return m, command
}

// answer takes the number of an option for the first request; Esc dismisses
// every request and cancels the turn, as ACP asks of a client.
func (m Model) answer(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	if msg.String() == "esc" {
		for _, asked := range m.asked {
			asked.Dismiss()
		}
		m.asked = nil
		return m, m.cancel()
	}
	first := m.asked[0]
	choice, err := strconv.Atoi(msg.String())
	if err != nil || choice < 1 || choice > len(first.Request.Options) {
		return m, nil
	}
	first.Choose(first.Request.Options[choice-1].OptionId)
	m.asked = m.asked[1:]
	return m, nil
}

func (m Model) cancel() tea.Cmd {
	connection := m.connection
	return func() tea.Msg {
		ctx, stop := context.WithTimeout(context.Background(), cancelTimeout)
		defer stop()
		if err := connection.Cancel(ctx); err != nil {
			return cancelFailed{err}
		}
		return nil
	}
}

func (m Model) send(text string) Model {
	m.blocks = append(m.blocks, textBlock{userText, text})
	m.busy = true
	m.connection.Send(text)
	return m
}

func (m Model) turnDone(done agent.TurnDone) Model {
	m.busy = false
	// Requests still open were withdrawn with the turn.
	m.asked = nil
	switch {
	case done.Err != nil:
		m.notice("error: " + done.Err.Error())
	case done.Stop != sdk.StopReasonEndTurn:
		m.notice(fmt.Sprintf("stopped: %s", done.Stop))
	}
	if len(m.queue) > 0 && !m.gone {
		next := m.queue[0]
		m.queue = m.queue[1:]
		m = m.send(next)
	}
	return m
}

func (m *Model) apply(update sdk.SessionUpdate) {
	switch {
	case update.AgentMessageChunk != nil:
		m.appendText(agentText, update.AgentMessageChunk.Content)
	case update.AgentThoughtChunk != nil:
		m.appendText(thoughtText, update.AgentThoughtChunk.Content)
	case update.UserMessageChunk != nil:
		m.appendText(userText, update.UserMessageChunk.Content)
	case update.ToolCall != nil:
		call := update.ToolCall
		tool := &toolBlock{title: call.Title, status: call.Status}
		if tool.status == "" {
			tool.status = sdk.ToolCallStatusPending // ACP's default
		}
		tool.setContent(call.Content)
		m.tools[call.ToolCallId] = tool
		m.blocks = append(m.blocks, tool)
	case update.ToolCallUpdate != nil:
		m.toolUpdate(*update.ToolCallUpdate)
	case update.UsageUpdate != nil:
		m.usage(*update.UsageUpdate)
	case update.CurrentModeUpdate != nil:
		m.status.setMode(update.CurrentModeUpdate.CurrentModeId)
	case update.ConfigOptionUpdate != nil:
		m.status.setOptions(update.ConfigOptionUpdate.ConfigOptions)
	}
}

func (m *Model) usage(update sdk.SessionUsageUpdate) {
	m.status.used, m.status.size = update.Used, update.Size
	if update.Cost != nil {
		m.status.cost = update.Cost
	}
	session, found, err := agent.SessionUsage(update)
	switch {
	case err != nil:
		m.notice("session usage not read: " + err.Error())
	case found:
		m.status.tokens = session.Total()
	}
}

// appendText adds a chunk to the last block when it is of the same kind,
// so a streamed message stays one block.
func (m *Model) appendText(kind textKind, content sdk.ContentBlock) {
	if content.Text == nil {
		return
	}
	if last := len(m.blocks) - 1; last >= 0 {
		if previous, ok := m.blocks[last].(textBlock); ok && previous.kind == kind {
			m.blocks[last] = textBlock{kind, previous.text + content.Text.Text}
			return
		}
	}
	m.blocks = append(m.blocks, textBlock{kind, content.Text.Text})
}

func (m *Model) notice(text string) {
	m.blocks = append(m.blocks, textBlock{noticeText, text})
}

// toolUpdate changes a known call. An update for a call never started
// starts it, so nothing the agent did goes unseen.
func (m *Model) toolUpdate(update sdk.SessionToolCallUpdate) {
	tool, ok := m.tools[update.ToolCallId]
	if !ok {
		tool = &toolBlock{title: string(update.ToolCallId), status: sdk.ToolCallStatusPending}
		m.tools[update.ToolCallId] = tool
		m.blocks = append(m.blocks, tool)
	}
	tool.apply(update)
}
