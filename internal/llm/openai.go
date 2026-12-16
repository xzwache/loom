package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/responses"
	"github.com/openai/openai-go/v4/shared"
)

type OpenAIOptions struct {
	APIKey     string
	BaseURL    string
	Timeout    time.Duration
	MaxRetries int
}

// OpenAI is OpenAI's Responses API. Nothing is stored at OpenAI between
// requests: each one sends the whole conversation, with the model's
// encrypted reasoning from earlier replies.
type OpenAI struct {
	client openai.Client
}

var _ Model = (*OpenAI)(nil)

func NewOpenAI(options OpenAIOptions) *OpenAI {
	requestOptions := []option.RequestOption{
		option.WithAPIKey(options.APIKey),
		option.WithMaxRetries(options.MaxRetries),
	}
	if options.BaseURL != "" {
		// The SDK still sends a key over plain HTTP only to this machine, such
		// as a local proxy or a test server.
		requestOptions = append(requestOptions, option.WithBaseURL(options.BaseURL), option.WithUnsafeAllowHTTP())
	}
	if options.Timeout > 0 {
		requestOptions = append(requestOptions, option.WithRequestTimeout(options.Timeout))
	}
	return &OpenAI{client: openai.NewClient(requestOptions...)}
}

func (o *OpenAI) Stream(ctx context.Context, request Request) iter.Seq2[StreamEvent, error] {
	return func(yield func(StreamEvent, error) bool) {
		params, err := openAIParams(request)
		if err != nil {
			yield(nil, err)
			return
		}
		stream := o.client.Responses.NewStreaming(ctx, params)
		defer stream.Close()

		reader := openAIReader{blocks: map[int64]int{}}
		for stream.Next() {
			events, err := reader.read(stream.Current())
			if err != nil {
				yield(nil, err)
				return
			}
			for _, event := range events {
				if !yield(event, nil) {
					return
				}
			}
		}
		if err := stream.Err(); err != nil {
			yield(nil, openAIError("stream response", err))
			return
		}
		// A cancel can close the stream like a normal end; it must not look
		// like a reply that stopped halfway.
		if err := ctx.Err(); err != nil && !reader.finished {
			yield(nil, err)
		}
	}
}

// GetModelIDs asks the API which models the key may use.
func (o *OpenAI) GetModelIDs(ctx context.Context) ([]string, error) {
	var ids []string
	models := o.client.Models.ListAutoPaging(ctx)
	for models.Next() {
		ids = append(ids, models.Current().ID)
	}
	if err := models.Err(); err != nil {
		return nil, openAIError("list models", err)
	}
	return ids, nil
}

func openAIError(action string, err error) error {
	var apiError *openai.Error
	if errors.As(err, &apiError) {
		var requestID string
		if apiError.Response != nil {
			requestID = apiError.Response.Header.Get("X-Request-Id")
		}
		return &APIError{
			StatusCode: apiError.StatusCode,
			Type:       apiError.Type,
			RequestID:  requestID,
			Message:    apiError.Message,
		}
	}
	return fmt.Errorf("%s: %w", action, err)
}

// openAIReasoning is what loom keeps of a reasoning item, as the Signature of
// its Thinking block: OpenAI needs both values back unchanged.
type openAIReasoning struct {
	ID               string `json:"openai_reasoning_id"`
	EncryptedContent string `json:"encrypted_content,omitempty"`
}

// readOpenAIReasoning reports false for thinking another provider wrote.
func readOpenAIReasoning(signature string) (openAIReasoning, bool) {
	var reasoning openAIReasoning
	if json.Unmarshal([]byte(signature), &reasoning) != nil || reasoning.ID == "" {
		return openAIReasoning{}, false
	}
	return reasoning, true
}

// openAIReader turns the Responses API's stream events into StreamEvents.
// Each output item is one content block.
type openAIReader struct {
	blocks   map[int64]int // output index -> block index
	open     []int         // blocks started and not stopped, in order
	toolUse  bool
	refusal  bool
	finished bool
}

func (r *openAIReader) read(event responses.ResponseStreamEventUnion) ([]StreamEvent, error) {
	switch event.Type {
	case "response.created", "response.in_progress", "response.queued",
		"response.content_part.added", "response.content_part.done",
		"response.output_text.done", "response.output_text.annotation.added", "response.refusal.done",
		"response.reasoning_summary_part.done", "response.reasoning_summary_text.done",
		"response.function_call_arguments.done",
		// Raw reasoning text only comes from open-weight models, next to the
		// summary loom shows.
		"response.reasoning_text.delta", "response.reasoning_text.done":
		return nil, nil
	case "response.output_item.added":
		added := event.AsResponseOutputItemAdded()
		return r.start(added.OutputIndex, added.Item)
	case "response.output_item.done":
		done := event.AsResponseOutputItemDone()
		return r.stop(done.OutputIndex, done.Item)
	case "response.output_text.delta":
		delta := event.AsResponseOutputTextDelta()
		return r.delta(delta.OutputIndex, func(index int) StreamEvent { return TextDelta{Index: index, Text: delta.Delta} })
	case "response.refusal.delta":
		delta := event.AsResponseRefusalDelta()
		r.refusal = true
		return r.delta(delta.OutputIndex, func(index int) StreamEvent { return TextDelta{Index: index, Text: delta.Delta} })
	case "response.reasoning_summary_part.added":
		part := event.AsResponseReasoningSummaryPartAdded()
		if part.SummaryIndex == 0 {
			return nil, nil
		}
		return r.delta(part.OutputIndex, func(index int) StreamEvent { return ThinkingDelta{Index: index, Thinking: "\n\n"} })
	case "response.reasoning_summary_text.delta":
		delta := event.AsResponseReasoningSummaryTextDelta()
		return r.delta(delta.OutputIndex, func(index int) StreamEvent { return ThinkingDelta{Index: index, Thinking: delta.Delta} })
	case "response.function_call_arguments.delta":
		delta := event.AsResponseFunctionCallArgumentsDelta()
		return r.delta(delta.OutputIndex, func(index int) StreamEvent { return ToolInputDelta{Index: index, JSON: delta.Delta} })
	case "response.completed":
		response := event.AsResponseCompleted().Response
		stop := StopEndTurn
		switch {
		case r.refusal:
			stop = StopRefusal
		case r.toolUse:
			stop = StopToolUse
		}
		return r.finish(stop, response.Usage)
	case "response.incomplete":
		response := event.AsResponseIncomplete().Response
		switch response.IncompleteDetails.Reason {
		case "max_output_tokens":
			return r.finish(StopMaxTokens, response.Usage)
		case "content_filter":
			return r.finish(StopRefusal, response.Usage)
		default:
			return nil, fmt.Errorf("%w: response incomplete: %q", ErrUnexpectedResponse, response.IncompleteDetails.Reason)
		}
	case "response.failed":
		failure := event.AsResponseFailed().Response.Error
		return nil, fmt.Errorf("response failed: %s: %s", failure.Code, failure.Message)
	case "error":
		failure := event.AsError()
		return nil, fmt.Errorf("response error: %s: %s", failure.Code, failure.Message)
	default:
		return nil, fmt.Errorf("%w: stream event %q", ErrUnexpectedResponse, event.Type)
	}
}

func (r *openAIReader) start(outputIndex int64, item responses.ResponseOutputItemUnion) ([]StreamEvent, error) {
	var block Block
	switch item.Type {
	case "message":
		block = Text{}
	case "reasoning":
		block = Thinking{}
	case "function_call":
		block = ToolUse{ID: item.CallID, Name: item.Name}
		r.toolUse = true
	default:
		return nil, fmt.Errorf("%w: output item %q", ErrUnexpectedResponse, item.Type)
	}
	index := len(r.blocks)
	r.blocks[outputIndex] = index
	r.open = append(r.open, index)
	return []StreamEvent{BlockStart{Index: index, Block: block}}, nil
}

func (r *openAIReader) stop(outputIndex int64, item responses.ResponseOutputItemUnion) ([]StreamEvent, error) {
	index, ok := r.blocks[outputIndex]
	if !ok {
		return nil, fmt.Errorf("%w: output item %d ended before it started", ErrUnexpectedResponse, outputIndex)
	}
	var events []StreamEvent
	if item.Type == "reasoning" {
		signature, err := json.Marshal(openAIReasoning{ID: item.ID, EncryptedContent: item.EncryptedContent})
		if err != nil {
			return nil, err
		}
		events = append(events, SignatureDelta{Index: index, Signature: string(signature)})
	}
	r.open = slices.DeleteFunc(r.open, func(open int) bool { return open == index })
	return append(events, BlockStop{Index: index}), nil
}

func (r *openAIReader) delta(outputIndex int64, event func(index int) StreamEvent) ([]StreamEvent, error) {
	index, ok := r.blocks[outputIndex]
	if !ok {
		return nil, fmt.Errorf("%w: delta for output item %d, which has not started", ErrUnexpectedResponse, outputIndex)
	}
	return []StreamEvent{event(index)}, nil
}

// finish stops the blocks a cut-off reply left open, then the message.
func (r *openAIReader) finish(stop StopReason, usage responses.ResponseUsage) ([]StreamEvent, error) {
	if r.finished {
		return nil, fmt.Errorf("%w: the response ended twice", ErrUnexpectedResponse)
	}
	r.finished = true
	var events []StreamEvent
	for _, index := range r.open {
		events = append(events, BlockStop{Index: index})
	}
	r.open = nil
	return append(events, MessageStop{StopReason: stop, Usage: openAIUsage(usage)}), nil
}

// openAIUsage counts cached tokens apart, as Usage does: OpenAI's input
// count includes them.
func openAIUsage(usage responses.ResponseUsage) Usage {
	cacheRead := int(usage.InputTokensDetails.CachedTokens)
	cacheWrite := int(usage.InputTokensDetails.CacheWriteTokens)
	return Usage{
		InputTokens:      max(int(usage.InputTokens)-cacheRead-cacheWrite, 0),
		OutputTokens:     int(usage.OutputTokens),
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: cacheWrite,
	}
}

func openAIParams(request Request) (responses.ResponseNewParams, error) {
	params := responses.ResponseNewParams{
		Model: request.Model,
		Store: openai.Bool(false),
		// Without it, a stateless request cannot carry the reasoning on.
		Include: []responses.ResponseIncludable{responses.ResponseIncludableReasoningEncryptedContent},
		Reasoning: shared.ReasoningParam{
			Effort:  shared.ReasoningEffort(request.Effort),
			Summary: shared.ReasoningSummaryAuto,
		},
	}
	if request.System != "" {
		params.Instructions = openai.String(request.System)
	}
	if request.MaxTokens > 0 {
		params.MaxOutputTokens = openai.Int(int64(request.MaxTokens))
	}
	var items responses.ResponseInputParam
	for _, message := range request.Messages {
		messageItems, err := openAIInput(message)
		if err != nil {
			return responses.ResponseNewParams{}, err
		}
		items = append(items, messageItems...)
	}
	params.Input = responses.ResponseNewParamsInputUnion{OfInputItemList: items}
	for _, spec := range request.Tools {
		tool, err := openAITool(spec)
		if err != nil {
			return responses.ResponseNewParams{}, err
		}
		params.Tools = append(params.Tools, responses.ToolUnionParam{OfFunction: &tool})
	}
	return params, nil
}

// openAIInput turns one message into input items, in block order: text
// becomes a message, tool calls and results become items of their own.
// Thinking another provider wrote cannot be sent, and is left out.
func openAIInput(message Message) ([]responses.ResponseInputItemUnionParam, error) {
	var role responses.EasyInputMessageRole
	switch message.Role {
	case RoleUser:
		role = responses.EasyInputMessageRoleUser
	case RoleAssistant:
		role = responses.EasyInputMessageRoleAssistant
	default:
		return nil, fmt.Errorf("unsupported role %q", message.Role)
	}
	var items []responses.ResponseInputItemUnionParam
	var text []string
	flushText := func() {
		if len(text) > 0 {
			items = append(items, responses.ResponseInputItemParamOfMessage(strings.Join(text, "\n\n"), role))
			text = nil
		}
	}
	for _, block := range message.Content {
		switch block := block.(type) {
		case Text:
			text = append(text, block.Sent())
			continue
		case ToolUse:
			flushText()
			input := string(block.Input)
			if input == "" {
				input = "{}"
			}
			items = append(items, responses.ResponseInputItemParamOfFunctionCall(input, block.ID, block.Name))
		case ToolResult:
			flushText()
			result := responses.ResponseInputItemParamOfFunctionCallOutput(block.Content)
			result.OfFunctionCallOutput.CallID = openai.String(block.ToolUseID)
			items = append(items, result)
		case Thinking:
			flushText()
			reasoning, ok := readOpenAIReasoning(block.Signature)
			if !ok {
				continue
			}
			// The summary is required, even when empty.
			summary := []responses.ResponseReasoningItemSummaryParam{}
			if block.Thinking != "" {
				summary = []responses.ResponseReasoningItemSummaryParam{{Text: block.Thinking}}
			}
			item := responses.ResponseInputItemParamOfReasoning(reasoning.ID, summary)
			if reasoning.EncryptedContent != "" {
				item.OfReasoning.EncryptedContent = openai.String(reasoning.EncryptedContent)
			}
			items = append(items, item)
		case RedactedThinking:
			continue
		default:
			return nil, fmt.Errorf("unsupported block type %T", block)
		}
	}
	flushText()
	return items, nil
}

func openAITool(spec ToolSpec) (responses.FunctionToolParam, error) {
	var schema map[string]any
	if err := json.Unmarshal(spec.InputSchema, &schema); err != nil {
		return responses.FunctionToolParam{}, fmt.Errorf("tool %s: parse input schema: %w", spec.Name, err)
	}
	return responses.FunctionToolParam{
		Name:        spec.Name,
		Description: openai.String(spec.Description),
		Parameters:  schema,
		// loom's schemas are not written for strict mode.
		Strict: openai.Bool(false),
	}, nil
}
