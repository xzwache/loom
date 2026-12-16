package claudecode

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xzwache/loom/internal/llm"
)

// line is one line of claude's stream-json output, with only the fields loom
// reads. The reply comes from the stream_event lines, which carry the API's
// own streaming events; the assistant and user lines repeat them whole.
type line struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`

	// system, subtype init
	MCPServers []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"mcp_servers"`

	// stream_event; a parent is set inside claude's own subagents
	Event           json.RawMessage `json:"event"`
	ParentToolUseID *string         `json:"parent_tool_use_id"`

	// result
	IsError bool   `json:"is_error"`
	Result  string `json:"result"`
}

// apiEvent is one event of the Anthropic streaming API.
type apiEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message struct {
		Usage apiUsage `json:"usage"`
	} `json:"message"`
	ContentBlock struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
		Data string `json:"data"`
	} `json:"content_block"`
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage apiUsage `json:"usage"`
}

type apiUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

// replyReader turns the API events of one reply into loom's stream events.
type replyReader struct {
	stop  llm.StopReason
	usage llm.Usage
}

// read returns nil for events loom has no use for.
func (r *replyReader) read(event apiEvent) (llm.StreamEvent, error) {
	switch event.Type {
	case "message_start":
		r.add(event.Message.Usage)
		return nil, nil
	case "content_block_start":
		block, err := startBlock(event)
		return llm.BlockStart{Index: event.Index, Block: block}, err
	case "content_block_delta":
		return blockDelta(event)
	case "content_block_stop":
		return llm.BlockStop{Index: event.Index}, nil
	case "message_delta":
		r.stop = llm.StopReason(event.Delta.StopReason)
		r.add(event.Usage)
		return nil, nil
	case "message_stop":
		return llm.MessageStop{StopReason: r.stop, Usage: r.usage}, nil
	case "ping":
		return nil, nil
	default:
		return nil, fmt.Errorf("%w: stream event %q", llm.ErrUnexpectedResponse, event.Type)
	}
}

// add keeps the counts it is given: message_delta repeats them, and may leave
// the input ones out.
func (r *replyReader) add(usage apiUsage) {
	if usage.InputTokens > 0 {
		r.usage.InputTokens = usage.InputTokens
	}
	if usage.OutputTokens > 0 {
		r.usage.OutputTokens = usage.OutputTokens
	}
	if usage.CacheReadInputTokens > 0 {
		r.usage.CacheReadTokens = usage.CacheReadInputTokens
	}
	if usage.CacheCreationInputTokens > 0 {
		r.usage.CacheWriteTokens = usage.CacheCreationInputTokens
	}
}

func startBlock(event apiEvent) (llm.Block, error) {
	block := event.ContentBlock
	switch block.Type {
	case "text":
		return llm.Text{}, nil
	case "thinking":
		return llm.Thinking{}, nil
	case "redacted_thinking":
		return llm.RedactedThinking{Data: block.Data}, nil
	case "tool_use":
		name, ok := strings.CutPrefix(block.Name, toolPrefix)
		if !ok {
			return nil, fmt.Errorf("%w: claude called its own tool %q", llm.ErrUnexpectedResponse, block.Name)
		}
		return llm.ToolUse{ID: block.ID, Name: name}, nil
	default:
		return nil, fmt.Errorf("%w: content block %q", llm.ErrUnexpectedResponse, block.Type)
	}
}

func blockDelta(event apiEvent) (llm.StreamEvent, error) {
	index, delta := event.Index, event.Delta
	switch delta.Type {
	case "text_delta":
		return llm.TextDelta{Index: index, Text: delta.Text}, nil
	case "thinking_delta":
		return llm.ThinkingDelta{Index: index, Thinking: delta.Thinking}, nil
	case "signature_delta":
		return llm.SignatureDelta{Index: index, Signature: delta.Signature}, nil
	case "input_json_delta":
		return llm.ToolInputDelta{Index: index, JSON: delta.PartialJSON}, nil
	default:
		return nil, fmt.Errorf("%w: content delta %q", llm.ErrUnexpectedResponse, delta.Type)
	}
}
