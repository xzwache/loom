package chat

import (
	"encoding/json"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

var (
	inputStyle    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("8"))
	approvalStyle = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("11")).Padding(0, 1)
	statusStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
)

const maxApprovalInputLines = 12

func (m Model) View() tea.View {
	view := tea.NewView(lipgloss.JoinVertical(lipgloss.Left, m.transcript.View(), m.bottom(), m.statusLine()))
	view.AltScreen = true
	return view
}

// layout gives the transcript what the bottom part leaves, and keeps it
// following the end unless the user scrolled up.
func (m *Model) layout() {
	following := m.transcript.AtBottom()
	m.transcript.SetWidth(m.width)
	m.transcript.SetHeight(max(m.height-lipgloss.Height(m.bottom())-1, 1))
	rendered := make([]string, 0, len(m.blocks))
	for _, entry := range m.blocks {
		rendered = append(rendered, entry.render(m.width, m.expanded))
	}
	m.transcript.SetContent(strings.Join(rendered, "\n\n"))
	if following {
		m.transcript.GotoBottom()
	}
}

// bottom is the approval prompt while the agent waits for one, else the input.
func (m Model) bottom() string {
	if len(m.asked) == 0 {
		return inputStyle.Render(m.input.View())
	}
	request := m.asked[0].Request
	title := string(request.ToolCall.ToolCallId)
	if request.ToolCall.Title != nil {
		title = *request.ToolCall.Title
	}
	lines := []string{"Allow " + title + "?"}
	if len(m.asked) > 1 {
		lines[0] += fmt.Sprintf(" (%d more waiting)", len(m.asked)-1)
	}
	if request.ToolCall.RawInput != nil {
		if input, err := json.MarshalIndent(request.ToolCall.RawInput, "", "  "); err == nil {
			lines = append(lines, statusStyle.Render(firstLines(string(input), maxApprovalInputLines)))
		}
	}
	choices := make([]string, 0, len(request.Options))
	for i, option := range request.Options {
		choices = append(choices, fmt.Sprintf("%d %s", i+1, option.Name))
	}
	lines = append(lines, strings.Join(choices, "   ")+"   esc cancel the turn")
	return approvalStyle.Width(m.width).Render(strings.Join(lines, "\n"))
}

func firstLines(text string, limit int) string {
	lines := strings.Split(text, "\n")
	if len(lines) <= limit {
		return text
	}
	return fmt.Sprintf("%s\n… %d more lines", strings.Join(lines[:limit], "\n"), len(lines)-limit)
}

func (m Model) statusLine() string {
	parts := []string{m.status.agent, m.status.model, m.status.mode}
	if m.status.size > 0 {
		parts = append(parts, fmt.Sprintf("context %s/%s", tokens(m.status.used), tokens(m.status.size)))
	}
	if m.status.tokens > 0 {
		parts = append(parts, "tokens "+tokens(m.status.tokens))
	}
	if m.status.cost != nil {
		parts = append(parts, fmt.Sprintf("%.2f %s", m.status.cost.Amount, m.status.cost.Currency))
	}
	if len(m.queue) > 0 {
		parts = append(parts, fmt.Sprintf("%d queued", len(m.queue)))
	}
	if m.busy {
		parts = append(parts, "working · esc cancels")
	}
	parts = append(parts, "ctrl+o output · ctrl+c quit")
	var shown []string
	for _, part := range parts {
		if part != "" {
			shown = append(shown, part)
		}
	}
	return statusStyle.Width(m.width).MaxHeight(1).Render(strings.Join(shown, " · "))
}

func tokens(count int) string {
	switch {
	case count < 1000:
		return fmt.Sprint(count)
	case count < 10000:
		return fmt.Sprintf("%.1fk", float64(count)/1000)
	default:
		return fmt.Sprintf("%dk", count/1000)
	}
}
