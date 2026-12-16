package claudecode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/xzwache/loom/internal/llm"
)

type Options struct {
	Program string // "claude", or its path
	// Environment is passed on without the variables that would bill another
	// account (see removedVariables).
	Environment []string
	// IdleTimeout stops a process nobody has asked anything for that long; zero
	// means an hour. It must be longer than the longest subagent run: a parent
	// waits for its subagents.
	IdleTimeout time.Duration
	Log         *slog.Logger // nil logs nothing
}

// Model runs requests on claude processes. A process stays open after a
// reply: the next request goes on in it when it continues the same
// conversation, so claude keeps its own history and its cache. Otherwise a new
// process starts and gets the conversation so far as text.
//
// Request.MaxTokens is not passed on: claude decides it.
type Model struct {
	options Options
	mu      sync.Mutex
	parked  []*process // waiting for their next request
	closed  bool
}

var _ llm.Model = (*Model)(nil)

func New(options Options) *Model {
	if options.IdleTimeout == 0 {
		options.IdleTimeout = time.Hour
	}
	if options.Log == nil {
		options.Log = slog.New(slog.DiscardHandler)
	}
	return &Model{options: options}
}

func (m *Model) Stream(ctx context.Context, request llm.Request) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		if len(request.Messages) == 0 || request.Messages[len(request.Messages)-1].Role != llm.RoleUser {
			yield(nil, errors.New("claude: the conversation must end with a user message"))
			return
		}
		p, err := m.continueOrStart(ctx, request)
		if err != nil {
			yield(nil, err)
			return
		}
		m.reply(ctx, p, request.Messages, yield)
	}
}

func (m *Model) continueOrStart(ctx context.Context, request llm.Request) (*process, error) {
	p, reason := m.take(request)
	last := request.Messages[len(request.Messages)-1]
	if p != nil {
		if len(p.waiting) > 0 {
			p.bridge.answer(resultsWithNotes(last))
			return p, nil
		}
		if err := p.send(userText(last)); err != nil {
			p.close()
			return nil, err
		}
		return p, nil
	}
	m.options.Log.Info("starting claude", "model", request.Model, "reason", reason)
	p, err := startProcess(ctx, m.options.Program, m.options.Environment, request)
	if err != nil {
		return nil, err
	}
	if err := p.send(firstMessage(request.Messages)); err != nil {
		p.close()
		return nil, err
	}
	return p, nil
}

// take finds the process this request continues, and removes it from the
// parked ones. Without one, it says why a new process is needed.
func (m *Model) take(request llm.Request) (*process, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := requestKey(request)
	reason := "no claude process has this conversation"
	for i, p := range m.parked {
		why := cannotContinue(p, key, request.Messages)
		if why == "" {
			p.idle.Stop() // if it fired already, drop finds p gone
			m.parked = slices.Delete(m.parked, i, i+1)
			return p, ""
		}
		if p.key == key {
			reason = why
		}
	}
	return nil, reason
}

// cannotContinue says why p cannot take these messages, or "" when it can:
// they must be its history and one user message that answers its tool calls,
// or, after a final reply, brings a new prompt.
func cannotContinue(p *process, key string, messages []llm.Message) string {
	if p.key != key {
		return "the model, system prompt or tools changed"
	}
	seen := len(p.history)
	if len(messages) != seen+1 || !reflect.DeepEqual(messages[:seen], p.history) {
		return "the history changed"
	}
	var answered []string
	for _, block := range messages[seen].Content {
		if result, ok := block.(llm.ToolResult); ok {
			answered = append(answered, result.ToolUseID)
		}
	}
	var asked []string
	for _, use := range p.waiting {
		asked = append(asked, use.ID)
	}
	slices.Sort(answered)
	slices.Sort(asked)
	if !slices.Equal(answered, asked) {
		return "the tool results do not answer its tool calls"
	}
	return ""
}

// reply streams claude's next reply. A process that ends its reply is parked;
// one that fails or is cancelled is stopped.
func (m *Model) reply(ctx context.Context, p *process, messages []llm.Message, yield func(llm.StreamEvent, error) bool) {
	var (
		reader replyReader
		events []llm.StreamEvent
		final  *llm.MessageStop // a final reply waits for claude's result line
	)
	fail := func(err error) {
		p.close()
		yield(nil, err)
	}
	for {
		var next outputLine
		var open bool
		select {
		case next, open = <-p.output:
		case <-ctx.Done():
			fail(ctx.Err())
			return
		}
		if !open {
			fail(p.exitedError())
			return
		}
		if next.err != nil {
			fail(next.err)
			return
		}
		l := next.line
		switch {
		case l.Type == "system" && l.Subtype == "init" && !p.started:
			if err := p.checkStarted(l); err != nil {
				fail(err)
				return
			}
		case l.Type == "stream_event" && l.ParentToolUseID == nil:
			var event apiEvent
			if err := json.Unmarshal(l.Event, &event); err != nil {
				fail(fmt.Errorf("%w: claude stream event: %w", llm.ErrUnexpectedResponse, err))
				return
			}
			if event.Type == "message_start" {
				if err := m.startReply(p, final); err != nil {
					fail(err)
					return
				}
			}
			streamEvent, err := reader.read(event)
			if err != nil {
				fail(err)
				return
			}
			if streamEvent == nil {
				continue
			}
			stop, isStop := streamEvent.(llm.MessageStop)
			if isStop && stop.StopReason != llm.StopToolUse {
				final = &stop
				continue
			}
			events = append(events, streamEvent)
			if !isStop {
				if !yield(streamEvent, nil) {
					p.close()
					return
				}
				continue
			}
			if err := m.park(p, messages, events); err != nil {
				fail(err)
				return
			}
			yield(stop, nil)
			return
		case l.Type == "result":
			if l.IsError {
				fail(fmt.Errorf("claude: %s (%s)", l.Result, l.Subtype))
				return
			}
			if final == nil {
				fail(fmt.Errorf("%w: claude ended its turn without a reply (%s)", llm.ErrUnexpectedResponse, l.Subtype))
				return
			}
			events = append(events, *final)
			if err := m.park(p, messages, events); err != nil {
				fail(err)
				return
			}
			yield(*final, nil)
			return
		}
	}
}

// startReply checks the start of a reply: claude must have asked for every
// tool call of the last one, and must not reply twice in one turn.
func (m *Model) startReply(p *process, final *llm.MessageStop) error {
	if final != nil {
		return fmt.Errorf("%w: claude began another reply on its own", llm.ErrUnexpectedResponse)
	}
	if p.bridge == nil {
		return nil
	}
	return p.bridge.nextReply()
}

// park keeps p for the next request. Of the processes that ended with a final
// reply, one is kept per model, system prompt and tools: a subagent that is
// done would otherwise keep its claude until the timeout.
func (m *Model) park(p *process, messages []llm.Message, events []llm.StreamEvent) error {
	response, err := llm.Collect(replay(events), nil)
	if err != nil {
		return err
	}
	p.remember(messages, llm.Message{Role: llm.RoleAssistant, Content: response.Content})
	if len(p.waiting) > 0 {
		if p.bridge == nil {
			return fmt.Errorf("%w: claude called a tool, but the request has none", llm.ErrUnexpectedResponse)
		}
		p.bridge.expect(p.waiting)
	}

	m.mu.Lock()
	var stopped []*process
	if m.closed {
		stopped = append(stopped, p)
	} else {
		if len(p.waiting) == 0 {
			m.parked = slices.DeleteFunc(m.parked, func(other *process) bool {
				replaced := other.key == p.key && len(other.waiting) == 0
				if replaced {
					other.idle.Stop()
					stopped = append(stopped, other)
				}
				return replaced
			})
		}
		p.idle = time.AfterFunc(m.options.IdleTimeout, func() { m.drop(p) })
		m.parked = append(m.parked, p)
	}
	m.mu.Unlock()
	for _, other := range stopped {
		other.close()
	}
	return nil
}

func (m *Model) drop(p *process) {
	m.mu.Lock()
	index := slices.Index(m.parked, p)
	if index >= 0 {
		m.parked = slices.Delete(m.parked, index, index+1)
	}
	m.mu.Unlock()
	if index >= 0 {
		m.options.Log.Info("stopping claude", "reason", "nobody asked it anything for "+m.options.IdleTimeout.String())
		p.close()
	}
}

// Close stops every claude process and waits until they are gone. A request
// still running stops its process when it ends.
func (m *Model) Close() error {
	m.mu.Lock()
	m.closed = true
	parked := m.parked
	m.parked = nil
	m.mu.Unlock()
	for _, p := range parked {
		p.idle.Stop()
		p.close()
	}
	return nil
}

// requestKey is what a process cannot change once started.
func requestKey(request llm.Request) string {
	hash := sha256.New()
	parts := []string{request.Model, request.System, string(request.Effort)}
	for _, tool := range request.Tools {
		parts = append(parts, tool.Name, tool.Description, string(tool.InputSchema))
	}
	for _, part := range parts {
		fmt.Fprintf(hash, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func replay(events []llm.StreamEvent) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		for _, event := range events {
			if !yield(event, nil) {
				return
			}
		}
	}
}

// userText is a user message as claude gets it.
func userText(message llm.Message) string {
	var parts []string
	for _, block := range message.Content {
		if text, ok := block.(llm.Text); ok {
			parts = append(parts, text.Sent())
		}
	}
	return strings.Join(parts, "\n\n")
}

// resultsWithNotes puts the notes loom adds next to tool results (hooks,
// reminders) at the end of the last result: an MCP answer holds only a result.
func resultsWithNotes(message llm.Message) []llm.ToolResult {
	var results []llm.ToolResult
	for _, block := range message.Content {
		if result, ok := block.(llm.ToolResult); ok {
			results = append(results, result)
		}
	}
	if notes := userText(message); notes != "" {
		results[len(results)-1].Content += "\n\n" + notes
	}
	return results
}

// firstMessage is what a new process gets: the prompt alone, or the whole
// conversation as text when there is more.
func firstMessage(messages []llm.Message) string {
	if len(messages) == 1 && !slices.ContainsFunc(messages[0].Content, isToolResult) {
		return userText(messages[0])
	}
	var text strings.Builder
	text.WriteString("This conversation was started earlier. Below is all of it so far: the tool calls in it already ran, and their results are given. Go on from the last message.\n")
	for _, message := range messages {
		fmt.Fprintf(&text, "\n<%s>\n", message.Role)
		for _, block := range message.Content {
			writeBlock(&text, block)
		}
		fmt.Fprintf(&text, "</%s>\n", message.Role)
	}
	return text.String()
}

func writeBlock(text *strings.Builder, block llm.Block) {
	switch block := block.(type) {
	case llm.Text:
		text.WriteString(block.Sent() + "\n")
	case llm.ToolUse:
		fmt.Fprintf(text, "<tool_call id=%q name=%q>%s</tool_call>\n", block.ID, block.Name, orEmptyObject(block.Input))
	case llm.ToolResult:
		fmt.Fprintf(text, "<tool_result id=%q error=\"%t\">\n%s\n</tool_result>\n", block.ToolUseID, block.IsError, block.Content)
	}
	// Thinking is left out: claude cannot check another session's signatures.
}

func isToolResult(block llm.Block) bool {
	_, ok := block.(llm.ToolResult)
	return ok
}
