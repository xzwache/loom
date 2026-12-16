// Package app is the Bubble Tea program of the TUI: a transcript of the
// session, an input box, an approval prompt and a status line, over one
// agent.Session.
//
// Events from the agent come in as messages, one at a time: waitForEvent reads
// one from the session and is started again after each.
package app

import (
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	sdk "github.com/coder/acp-go-sdk"

	"github.com/xzwache/loom/tui/agent"
)

type Model struct {
	session *agent.Session

	blocks []block
	tools  map[sdk.ToolCallId]*toolBlock
	// expanded shows the output of every tool call.
	expanded bool

	busy  bool     // a turn is running
	queue []string // prompts typed during a turn, sent in order after it
	// asked are approvals the agent waits for, first shown first; while
	// there are any, keys answer them.
	asked []agent.PermissionAsked
	// gone: the agent disconnected, nothing can be sent.
	gone bool

	status status

	input      textarea.Model
	transcript viewport.Model
	width      int
	height     int
}

// status is what the status line shows.
type status struct {
	agent string
	model string
	mode  string
	modes []sdk.SessionMode
	// used and size are the context window, as the agent reports it.
	used, size int
	cost       *sdk.Cost
}

const inputHeight = 3

func New(session *agent.Session) Model {
	input := textarea.New()
	input.Placeholder = "Ask anything. Enter sends, Alt+Enter adds a line."
	input.ShowLineNumbers = false
	input.SetHeight(inputHeight)
	input.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("alt+enter", "ctrl+j"))
	input.Focus()

	model := Model{
		session:    session,
		tools:      map[sdk.ToolCallId]*toolBlock{},
		input:      input,
		transcript: viewport.New(),
		status:     status{agent: session.Name},
	}
	model.status.setOptions(session.Options)
	if session.Modes != nil {
		model.status.modes = session.Modes.AvailableModes
		model.status.setMode(session.Modes.CurrentModeId)
	}
	return model
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(textarea.Blink, waitForEvent(m.session))
}

func waitForEvent(session *agent.Session) tea.Cmd {
	return func() tea.Msg { return <-session.Events() }
}

// setOptions reads the model and mode from the agent's config options.
func (s *status) setOptions(options []sdk.SessionConfigOption) {
	for _, option := range options {
		if option.Select == nil || option.Select.Category == nil {
			continue
		}
		name := currentName(*option.Select)
		switch *option.Select.Category {
		case sdk.SessionConfigOptionCategoryModel:
			s.model = name
		case sdk.SessionConfigOptionCategoryMode:
			s.mode = name
		default: // other options are not in the status line
		}
	}
}

func currentName(option sdk.SessionConfigOptionSelect) string {
	if option.Options.Ungrouped != nil {
		for _, choice := range *option.Options.Ungrouped {
			if choice.Value == option.CurrentValue {
				return choice.Name
			}
		}
	}
	return string(option.CurrentValue)
}

func (s *status) setMode(id sdk.SessionModeId) {
	s.mode = string(id)
	for _, mode := range s.modes {
		if mode.Id == id {
			s.mode = mode.Name
		}
	}
}
