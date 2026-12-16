package claudecode

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The test program plays claude when LOOM_FAKE_CLAUDE names a script:
//
//	echo   answers each message with "heard: <message> key:<set|unset>"
//	tools  calls loom's shout tool, then answers with "got: <result>"
//	rogue  asks for a tool call but goes on without calling it
//	error  fails as claude does when it is not signed in
//	hang   never answers
//
// It appends "start <pid> <arguments as JSON>" to LOOM_FAKE_LOG.
func TestMain(m *testing.M) {
	if script := os.Getenv("LOOM_FAKE_CLAUDE"); script != "" {
		os.Exit(fakeClaude(script))
	}
	os.Exit(m.Run())
}

func fakeClaude(script string) int {
	args := os.Args[1:]
	if slices.Contains(args, "--version") {
		fmt.Println(MinimumVersion + " (Claude Code)")
		return 0
	}
	arguments, _ := json.Marshal(args)
	if log, err := os.OpenFile(os.Getenv("LOOM_FAKE_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintf(log, "start %d %s\n", os.Getpid(), arguments)
		_ = log.Close()
	}
	config := argument(args, "--mcp-config")
	input := bufio.NewScanner(os.Stdin)
	input.Buffer(nil, 1<<20)
	first := true
	for input.Scan() {
		var message struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(input.Bytes(), &message); err != nil {
			return 2
		}
		if first {
			servers := []map[string]string{}
			if config != "" {
				servers = append(servers, map[string]string{"name": "loom", "status": "connected"})
			}
			emit(map[string]any{"type": "system", "subtype": "init", "mcp_servers": servers})
		}
		switch {
		case script == "error":
			emit(map[string]any{"type": "result", "subtype": "success", "is_error": true, "result": "Not logged in · Please run /login"})
		case script == "hang":
		case script == "tools" && first:
			toolReply(`{"text":"hi"}`)
			result, err := callShout(config)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 3
			}
			textReply("got: " + result)
		case script == "rogue":
			toolReply(`{"text":"hi"}`)
			textReply("went on alone")
		default:
			key := "unset"
			if os.Getenv("ANTHROPIC_API_KEY") != "" {
				key = "set"
			}
			textReply("heard: " + message.Message.Content + " key:" + key)
		}
		first = false
	}
	return 0
}

func argument(args []string, name string) string {
	index := slices.Index(args, name)
	if index < 0 || index+1 >= len(args) {
		return ""
	}
	return args[index+1]
}

func emit(value any) {
	data, _ := json.Marshal(value)
	_, _ = os.Stdout.Write(append(data, '\n'))
}

func apiEventLine(event map[string]any) {
	emit(map[string]any{"type": "stream_event", "event": event, "parent_tool_use_id": nil})
}

func textReply(text string) {
	apiEventLine(map[string]any{"type": "message_start", "message": map[string]any{"usage": map[string]int{"input_tokens": 10}}})
	apiEventLine(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]string{"type": "text", "text": ""}})
	apiEventLine(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]string{"type": "text_delta", "text": text}})
	apiEventLine(map[string]any{"type": "content_block_stop", "index": 0})
	apiEventLine(map[string]any{"type": "message_delta", "delta": map[string]string{"stop_reason": "end_turn"}, "usage": map[string]int{"output_tokens": 5}})
	apiEventLine(map[string]any{"type": "message_stop"})
	emit(map[string]any{"type": "assistant", "message": map[string]any{"content": []map[string]string{{"type": "text", "text": text}}}})
	emit(map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": text})
}

func toolReply(input string) {
	apiEventLine(map[string]any{"type": "message_start", "message": map[string]any{"usage": map[string]int{"input_tokens": 10}}})
	apiEventLine(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": "toolu_1", "name": toolPrefix + "shout", "input": map[string]any{}}})
	half := len(input) / 2
	for _, piece := range []string{input[:half], input[half:]} {
		apiEventLine(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]string{"type": "input_json_delta", "partial_json": piece}})
	}
	apiEventLine(map[string]any{"type": "content_block_stop", "index": 0})
	apiEventLine(map[string]any{"type": "message_delta", "delta": map[string]string{"stop_reason": "tool_use"}, "usage": map[string]int{"output_tokens": 5}})
	apiEventLine(map[string]any{"type": "message_stop"})
}

// callShout calls loom's shout tool the way claude does, through the MCP
// server in --mcp-config.
func callShout(config string) (string, error) {
	var parsed struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(config), &parsed); err != nil {
		return "", err
	}
	server := parsed.MCPServers["loom"]
	ctx := context.Background()
	client := sdk.NewClient(&sdk.Implementation{Name: "fake-claude", Version: "1"}, nil)
	transport := &sdk.StreamableClientTransport{
		Endpoint:   server.URL,
		HTTPClient: &http.Client{Transport: headers{values: server.Headers}},
	}
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = session.Close() }()
	result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "shout", Arguments: map[string]any{"text": "hi"}})
	if err != nil {
		return "", err
	}
	var text []string
	for _, content := range result.Content {
		if part, ok := content.(*sdk.TextContent); ok {
			text = append(text, part.Text)
		}
	}
	return strings.Join(text, ""), nil
}

type headers struct{ values map[string]string }

func (h headers) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	for name, value := range h.values {
		request.Header.Set(name, value)
	}
	return http.DefaultTransport.RoundTrip(request)
}
