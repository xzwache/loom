package chat

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	sdk "github.com/coder/acp-go-sdk"
)

// block is one entry of the transcript.
type block interface {
	render(width int, expanded bool) string
}

type textKind int

const (
	userText textKind = iota + 1
	agentText
	thoughtText
	noticeText
)

// textBlock is a message; chunks of the same kind in a row are one block.
type textBlock struct {
	kind textKind
	text string
}

type toolBlock struct {
	title  string
	status sdk.ToolCallStatus
	output string
	diffs  []sdk.ToolCallContentDiff
}

var textStyles = map[textKind]lipgloss.Style{
	userText:    lipgloss.NewStyle().Foreground(lipgloss.Color("12")).Bold(true),
	agentText:   lipgloss.NewStyle(),
	thoughtText: lipgloss.NewStyle().Foreground(lipgloss.Color("8")).Italic(true),
	noticeText:  lipgloss.NewStyle().Foreground(lipgloss.Color("11")),
}

var (
	outputStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("8")).PaddingLeft(2)
	addedStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	removedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
)

var statusMarks = map[sdk.ToolCallStatus]string{
	sdk.ToolCallStatusPending:    "○",
	sdk.ToolCallStatusInProgress: "◐",
	sdk.ToolCallStatusCompleted:  "●",
	sdk.ToolCallStatusFailed:     "✗",
}

func (b textBlock) render(width int, _ bool) string {
	text := b.text
	if b.kind == userText {
		text = "> " + text
	}
	return textStyles[b.kind].Width(width).Render(text)
}

// Collapsed, a tool call is one line; expanded, it shows its output too.
// Diffs always show: an edit is what the user most needs to see.
func (b *toolBlock) render(width int, expanded bool) string {
	lines := []string{fmt.Sprintf("%s %s", statusMarks[b.status], b.title)}
	if expanded && b.output != "" {
		lines = append(lines, outputStyle.Width(width).Render(lastLines(b.output, maxOutputLines)))
	}
	for _, diff := range b.diffs {
		lines = append(lines, renderDiff(diff))
	}
	return strings.Join(lines, "\n")
}

func (b *toolBlock) apply(update sdk.SessionToolCallUpdate) {
	if update.Title != nil {
		b.title = *update.Title
	}
	if update.Status != nil {
		b.status = *update.Status
	}
	if update.Content != nil {
		b.setContent(update.Content)
	}
}

// setContent replaces what the call showed, as ACP says content does.
func (b *toolBlock) setContent(content []sdk.ToolCallContent) {
	var texts []string
	b.diffs = nil
	for _, item := range content {
		switch {
		case item.Content != nil && item.Content.Content.Text != nil:
			texts = append(texts, item.Content.Content.Text.Text)
		case item.Diff != nil:
			b.diffs = append(b.diffs, *item.Diff)
		}
	}
	b.output = strings.Join(texts, "\n")
}

const (
	maxOutputLines = 20
	maxDiffLines   = 40
	diffContext    = 2
)

func lastLines(text string, limit int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) <= limit {
		return strings.Join(lines, "\n")
	}
	return fmt.Sprintf("… %d lines above\n%s", len(lines)-limit, strings.Join(lines[len(lines)-limit:], "\n"))
}

// renderDiff shows the changed region of a file: the lines between the
// common start and the common end, with a little context. One edit changes
// one region, so this needs no general diff algorithm.
func renderDiff(diff sdk.ToolCallContentDiff) string {
	var before []string
	if diff.OldText != nil {
		before = strings.Split(*diff.OldText, "\n")
	}
	after := strings.Split(diff.NewText, "\n")

	start := 0
	for start < len(before) && start < len(after) && before[start] == after[start] {
		start++
	}
	end := 0
	for end < len(before)-start && end < len(after)-start && before[len(before)-1-end] == after[len(after)-1-end] {
		end++
	}

	lines := []string{diff.Path}
	from := max(start-diffContext, 0)
	for _, line := range before[from:start] {
		lines = append(lines, "  "+line)
	}
	for _, line := range before[start : len(before)-end] {
		lines = append(lines, removedStyle.Render("- "+line))
	}
	for _, line := range after[start : len(after)-end] {
		lines = append(lines, addedStyle.Render("+ "+line))
	}
	for _, line := range after[len(after)-end : min(len(after)-end+diffContext, len(after))] {
		lines = append(lines, "  "+line)
	}
	if len(lines) > maxDiffLines+1 {
		hidden := len(lines) - 1 - maxDiffLines
		lines = append(lines[:maxDiffLines+1], fmt.Sprintf("  … %d more lines", hidden))
	}
	return strings.Join(lines, "\n")
}
