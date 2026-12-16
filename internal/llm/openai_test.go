package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// fakeOpenAI answers every request with one status and body, and keeps
// what it was sent. With hold, a stream stays open until the client goes.
type fakeOpenAI struct {
	t        *testing.T
	status   int
	body     string
	hold     bool
	requests []sentRequest
}

type sentRequest struct {
	path          string
	authorization string
	body          string
}

func (f *fakeOpenAI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		f.t.Errorf("read request body: %v", err)
	}
	f.requests = append(f.requests, sentRequest{path: r.URL.Path, authorization: r.Header.Get("Authorization"), body: string(body)})
	w.Header().Set("X-Request-Id", "req_openai")
	if f.status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(f.status)
		_, _ = io.WriteString(w, f.body)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/responses") {
		w.Header().Set("Content-Type", "text/event-stream")
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	_, _ = io.WriteString(w, f.body)
	if f.hold {
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
}

func newOpenAITest(t *testing.T, api *fakeOpenAI) *OpenAI {
	t.Helper()
	api.t = t
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	return NewOpenAI(OpenAIOptions{APIKey: "sk-test", BaseURL: server.URL + "/v1/"})
}

// openAIStream writes events the way the API streams them; each names its
// type in a "type" field.
func openAIStream(t *testing.T, events ...string) string {
	t.Helper()
	var stream strings.Builder
	for _, event := range events {
		var head struct{ Type string }
		if err := json.Unmarshal([]byte(event), &head); err != nil {
			t.Fatalf("bad test event %s: %v", event, err)
		}
		fmt.Fprintf(&stream, "event: %s\ndata: %s\n\n", head.Type, event)
	}
	return stream.String()
}

// openAIToolCallEvents is a whole reply: reasoning in two summary parts, text
// and a tool call, each in pieces.
var openAIToolCallEvents = []string{
	`{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","status":"in_progress","output":[]}}`,
	`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[]}}`,
	`{"type":"response.reasoning_summary_part.added","sequence_number":2,"item_id":"rs_1","output_index":0,"summary_index":0,"part":{"type":"summary_text","text":""}}`,
	`{"type":"response.reasoning_summary_text.delta","sequence_number":3,"item_id":"rs_1","output_index":0,"summary_index":0,"delta":"check "}`,
	`{"type":"response.reasoning_summary_text.delta","sequence_number":4,"item_id":"rs_1","output_index":0,"summary_index":0,"delta":"files"}`,
	`{"type":"response.reasoning_summary_part.added","sequence_number":5,"item_id":"rs_1","output_index":0,"summary_index":1,"part":{"type":"summary_text","text":""}}`,
	`{"type":"response.reasoning_summary_text.delta","sequence_number":6,"item_id":"rs_1","output_index":0,"summary_index":1,"delta":"then list"}`,
	`{"type":"response.output_item.done","sequence_number":7,"output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"gAAA-secret"}}`,
	`{"type":"response.output_item.added","sequence_number":8,"output_index":1,"item":{"type":"message","id":"msg_1","role":"assistant","status":"in_progress","content":[]}}`,
	`{"type":"response.content_part.added","sequence_number":9,"item_id":"msg_1","output_index":1,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`,
	`{"type":"response.output_text.delta","sequence_number":10,"item_id":"msg_1","output_index":1,"content_index":0,"delta":"Listing ","logprobs":[]}`,
	`{"type":"response.output_text.delta","sequence_number":11,"item_id":"msg_1","output_index":1,"content_index":0,"delta":"files.","logprobs":[]}`,
	`{"type":"response.output_text.done","sequence_number":12,"item_id":"msg_1","output_index":1,"content_index":0,"text":"Listing files.","logprobs":[]}`,
	`{"type":"response.output_item.done","sequence_number":13,"output_index":1,"item":{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[]}}`,
	`{"type":"response.output_item.added","sequence_number":14,"output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"bash","arguments":""}}`,
	`{"type":"response.function_call_arguments.delta","sequence_number":15,"item_id":"fc_1","output_index":2,"delta":"{\"command\": "}`,
	`{"type":"response.function_call_arguments.delta","sequence_number":16,"item_id":"fc_1","output_index":2,"delta":"\"ls\"}"}`,
	`{"type":"response.output_item.done","sequence_number":17,"output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"bash","arguments":"{\"command\": \"ls\"}"}}`,
	`{"type":"response.completed","sequence_number":18,"response":{"id":"resp_1","status":"completed","output":[],"usage":{"input_tokens":20,"input_tokens_details":{"cached_tokens":5,"cache_write_tokens":3},"output_tokens":7,"output_tokens_details":{"reasoning_tokens":4},"total_tokens":27}}}`,
}

func TestOpenAIStreamsAReply(t *testing.T) {
	model := newOpenAITest(t, &fakeOpenAI{body: openAIStream(t, openAIToolCallEvents...)})
	var deltas []string

	got, err := Collect(model.Stream(context.Background(), Request{
		Model:    "gpt-test",
		Messages: []Message{{Role: RoleUser, Content: []Block{UserText("list files")}}},
	}), func(event StreamEvent) {
		switch event := event.(type) {
		case TextDelta:
			deltas = append(deltas, "text:"+event.Text)
		case ThinkingDelta:
			deltas = append(deltas, "thinking:"+event.Thinking)
		case ToolInputDelta:
			deltas = append(deltas, "input:"+event.JSON)
		}
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}

	want := Response{
		Content: []Block{
			Thinking{Thinking: "check files\n\nthen list", Signature: `{"openai_reasoning_id":"rs_1","encrypted_content":"gAAA-secret"}`},
			ModelText("Listing files."),
			ToolUse{ID: "call_1", Name: "bash", Input: json.RawMessage(`{"command": "ls"}`)},
		},
		StopReason: StopToolUse,
		Usage:      Usage{InputTokens: 12, OutputTokens: 7, CacheReadTokens: 5, CacheWriteTokens: 3},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("response mismatch (-want +got):\n%s", diff)
	}
	wantDeltas := []string{"thinking:check ", "thinking:files", "thinking:\n\n", "thinking:then list", "text:Listing ", "text:files.", `input:{"command": `, `input:"ls"}`}
	if diff := cmp.Diff(wantDeltas, deltas); diff != "" {
		t.Errorf("deltas mismatch (-want +got):\n%s", diff)
	}
}

func TestOpenAIRequest(t *testing.T) {
	api := &fakeOpenAI{body: openAIStream(t, openAIToolCallEvents...)}
	model := newOpenAITest(t, api)

	request := Request{
		Model:     "gpt-test",
		System:    "You are loom.",
		MaxTokens: 100,
		Effort:    EffortHigh,
		Tools: []ToolSpec{{
			Name:        "bash",
			Description: "Run a command",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}`),
		}},
		Messages: []Message{
			{Role: RoleUser, Content: []Block{UserText("list files"), SystemText(KindMemoryHint, "read tests-need-db")}},
			{Role: RoleAssistant, Content: []Block{
				Thinking{Thinking: "an Anthropic thought", Signature: "anthropic-signature"},
				RedactedThinking{Data: "opaque"},
				Thinking{Thinking: "check files", Signature: `{"openai_reasoning_id":"rs_1","encrypted_content":"gAAA-secret"}`},
				ModelText("Listing files."),
				ToolUse{ID: "call_1", Name: "bash", Input: json.RawMessage(`{"command":"ls"}`)},
				ToolUse{ID: "call_2", Name: "bash"},
			}},
			{Role: RoleUser, Content: []Block{
				ToolResult{ToolUseID: "call_1", Content: "a.go"},
				ToolResult{ToolUseID: "call_2", Content: "boom", IsError: true},
				SystemText(KindHookContext, "tests pass"),
			}},
		},
	}
	if _, err := Send(context.Background(), model, request); err != nil {
		t.Fatalf("Send: %v", err)
	}

	if len(api.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(api.requests))
	}
	sent := api.requests[0]
	if sent.path != "/v1/responses" || sent.authorization != "Bearer sk-test" {
		t.Errorf("request = %s with authorization %q", sent.path, sent.authorization)
	}
	const want = `{
		"model": "gpt-test",
		"instructions": "You are loom.",
		"max_output_tokens": 100,
		"store": false,
		"stream": true,
		"include": ["reasoning.encrypted_content"],
		"reasoning": {"effort": "high", "summary": "auto"},
		"tools": [{
			"type": "function",
			"name": "bash",
			"description": "Run a command",
			"strict": false,
			"parameters": {"type": "object", "properties": {"command": {"type": "string"}}, "required": ["command"]}
		}],
		"input": [
			{"role": "user", "content": "list files\n\n<loom-note kind=\"memory_hint\">\nread tests-need-db\n</loom-note>"},
			{"type": "reasoning", "id": "rs_1", "summary": [{"type": "summary_text", "text": "check files"}], "encrypted_content": "gAAA-secret"},
			{"role": "assistant", "content": "Listing files."},
			{"type": "function_call", "call_id": "call_1", "name": "bash", "arguments": "{\"command\":\"ls\"}"},
			{"type": "function_call", "call_id": "call_2", "name": "bash", "arguments": "{}"},
			{"type": "function_call_output", "call_id": "call_1", "output": "a.go"},
			{"type": "function_call_output", "call_id": "call_2", "output": "boom"},
			{"role": "user", "content": "<loom-note kind=\"hook_context\">\ntests pass\n</loom-note>"}
		]
	}`
	if diff := cmp.Diff(jsonValue(t, want), jsonValue(t, sent.body)); diff != "" {
		t.Errorf("request body mismatch (-want +got):\n%s", diff)
	}
}

func TestOpenAICutOffReplyClosesItsBlocks(t *testing.T) {
	events := []string{
		`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"write","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","sequence_number":2,"item_id":"fc_1","output_index":0,"delta":"{\"content\": \"long"}`,
		`{"type":"response.incomplete","sequence_number":3,"response":{"id":"resp_1","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[],"usage":{"input_tokens":3,"output_tokens":100}}}`,
	}
	got, err := Send(context.Background(), newOpenAITest(t, &fakeOpenAI{body: openAIStream(t, events...)}), Request{
		Model: "gpt-test", Messages: []Message{{Role: RoleUser, Content: []Block{UserText("write it")}}},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	want := Response{
		Content:    []Block{ToolUse{ID: "call_1", Name: "write", Input: json.RawMessage("{}")}},
		StopReason: StopMaxTokens,
		Usage:      Usage{InputTokens: 3, OutputTokens: 100},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("response mismatch (-want +got):\n%s", diff)
	}
}

func TestOpenAIStopsWhenCancelled(t *testing.T) {
	// The server sends the start of a reply, then keeps the stream open.
	api := &fakeOpenAI{body: openAIStream(t, openAIToolCallEvents[:2]...), hold: true}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var events int
	var last error
	for _, err := range newOpenAITest(t, api).Stream(ctx, Request{
		Model: "gpt-test", Messages: []Message{{Role: RoleUser, Content: []Block{UserText("hi")}}},
	}) {
		if err != nil {
			last = err
			break
		}
		events++
		cancel()
	}
	if events != 1 || !errors.Is(last, context.Canceled) {
		t.Errorf("got %d events, then %v; want 1 event, then context.Canceled", events, last)
	}
}

func TestOpenAIRefusal(t *testing.T) {
	events := []string{
		`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","content":[]}}`,
		`{"type":"response.refusal.delta","sequence_number":2,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"I can't help with that."}`,
		`{"type":"response.output_item.done","sequence_number":3,"output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","content":[]}}`,
		`{"type":"response.completed","sequence_number":4,"response":{"id":"resp_1","status":"completed","output":[],"usage":{"input_tokens":3,"output_tokens":6}}}`,
	}
	got, err := Send(context.Background(), newOpenAITest(t, &fakeOpenAI{body: openAIStream(t, events...)}), Request{
		Model: "gpt-test", Messages: []Message{{Role: RoleUser, Content: []Block{UserText("hi")}}},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got.StopReason != StopRefusal || len(got.Content) != 1 {
		t.Errorf("response = %+v, want one text block and a refusal", got)
	}
}

func TestOpenAIErrors(t *testing.T) {
	request := Request{Model: "gpt-test", Messages: []Message{{Role: RoleUser, Content: []Block{UserText("hi")}}}}
	tests := []struct {
		name    string
		api     *fakeOpenAI
		check   func(error) bool
		wantErr string
	}{
		{
			name: "rejected key",
			api:  &fakeOpenAI{status: http.StatusUnauthorized, body: `{"error":{"message":"Incorrect API key provided","type":"invalid_request_error","code":"invalid_api_key","param":null}}`},
			check: func(err error) bool {
				var apiError *APIError
				return errors.As(err, &apiError) && apiError.StatusCode == 401 && apiError.RequestID == "req_openai"
			},
			wantErr: "Incorrect API key provided",
		},
		{
			name:    "failed response",
			api:     &fakeOpenAI{body: openAIStream(t, `{"type":"response.failed","sequence_number":1,"response":{"id":"resp_1","status":"failed","output":[],"error":{"code":"server_error","message":"try again"}}}`)},
			check:   func(err error) bool { return err != nil },
			wantErr: "response failed: server_error: try again",
		},
		{
			name:    "unknown event",
			api:     &fakeOpenAI{body: openAIStream(t, `{"type":"response.something_new","sequence_number":1}`)},
			check:   func(err error) bool { return errors.Is(err, ErrUnexpectedResponse) },
			wantErr: "response.something_new",
		},
		{
			name: "text from an item that never started",
			api: &fakeOpenAI{body: openAIStream(t,
				`{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_1","output_index":4,"content_index":0,"delta":"hi","logprobs":[]}`)},
			check:   func(err error) bool { return errors.Is(err, ErrUnexpectedResponse) },
			wantErr: "output item 4",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Send(context.Background(), newOpenAITest(t, tt.api), request)
			if !tt.check(err) || err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want one with %q", err, tt.wantErr)
			}
		})
	}
}

func TestOpenAIGetModelIDs(t *testing.T) {
	api := &fakeOpenAI{body: `{"object":"list","data":[{"id":"gpt-a","object":"model","created":1,"owned_by":"openai"},{"id":"gpt-b","object":"model","created":2,"owned_by":"openai"}]}`}
	got, err := newOpenAITest(t, api).GetModelIDs(context.Background())
	if err != nil {
		t.Fatalf("GetModelIDs: %v", err)
	}
	if diff := cmp.Diff([]string{"gpt-a", "gpt-b"}, got); diff != "" {
		t.Errorf("ids mismatch (-want +got):\n%s", diff)
	}
	if path := api.requests[0].path; path != "/v1/models" {
		t.Errorf("path = %s, want /v1/models", path)
	}
}

func jsonValue(t *testing.T, text string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, text)
	}
	return value
}
