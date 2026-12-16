package claudecode

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"reflect"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xzwache/loom/internal/llm"
)

// bridge is the MCP server that offers loom's tools to one claude process. It
// runs nothing: a call waits for the result loom got when it ran the tool
// itself, after its permission checks.
//
// claude does not say which tool_use a call belongs to, so a call is matched
// to the reply's tool calls by its name and input.
type bridge struct {
	server *http.Server
	url    string
	token  string

	mu sync.Mutex
	// calls are the tool calls of the reply claude acts on; ready says they
	// are set. Calls that come before wait for them.
	calls   []*call
	ready   bool
	changed chan struct{} // closed when calls or ready change
	closed  chan struct{}
}

type call struct {
	use     llm.ToolUse
	claimed bool
	result  llm.ToolResult
	done    chan struct{} // closed when result is set
}

var errBridgeClosed = errors.New("loom stopped this claude process")

func startBridge(tools []llm.ToolSpec) (*bridge, error) {
	server := sdk.NewServer(&sdk.Implementation{Name: "loom", Version: "1"}, nil)
	b := &bridge{token: rand.Text(), changed: make(chan struct{}), closed: make(chan struct{})}
	for _, spec := range tools {
		server.AddTool(&sdk.Tool{Name: spec.Name, Description: spec.Description, InputSchema: spec.InputSchema}, b.handle)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("start loom's MCP server for claude: %w", err)
	}
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	b.server = &http.Server{Handler: b.checkToken(handler), ReadHeaderTimeout: 10 * time.Second}
	b.url = "http://" + listener.Addr().String()
	go func() { _ = b.server.Serve(listener) }() // returns when closed
	return b, nil
}

func (b *bridge) checkToken(next http.Handler) http.Handler {
	want := []byte("Bearer " + b.token)
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if subtle.ConstantTimeCompare([]byte(request.Header.Get("Authorization")), want) != 1 {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(writer, request)
	})
}

func (b *bridge) handle(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
	c, err := b.claim(ctx, request.Params.Name, request.Params.Arguments)
	if err != nil {
		return nil, err
	}
	select {
	case <-c.done:
		return &sdk.CallToolResult{
			Content: []sdk.Content{&sdk.TextContent{Text: c.result.Content}},
			IsError: c.result.IsError,
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-b.closed:
		return nil, errBridgeClosed
	}
}

// claim waits until the reply's tool calls are known, then takes the first
// one not yet taken with this name and input.
func (b *bridge) claim(ctx context.Context, name string, arguments json.RawMessage) (*call, error) {
	for {
		c, ready, changed := b.take(name, arguments)
		if ready {
			if c == nil {
				return nil, fmt.Errorf("loom has no tool call %s with this input in claude's last reply", name)
			}
			return c, nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-b.closed:
			return nil, errBridgeClosed
		}
	}
}

// take returns ready false, and the channel to wait on, while the calls are
// not known yet.
func (b *bridge) take(name string, arguments json.RawMessage) (*call, bool, chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.ready {
		return nil, false, b.changed
	}
	for _, c := range b.calls {
		if !c.claimed && c.use.Name == name && sameJSON(c.use.Input, arguments) {
			c.claimed = true
			return c, true, nil
		}
	}
	return nil, true, nil
}

// expect sets the tool calls of the reply that just ended.
func (b *bridge) expect(uses []llm.ToolUse) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = nil
	for _, use := range uses {
		b.calls = append(b.calls, &call{use: use, done: make(chan struct{})})
	}
	b.ready = true
	b.signal()
}

// answer hands loom's results to the calls that wait for them. Each of the
// reply's tool calls has exactly one result: Model.take made sure of that.
func (b *bridge) answer(results []llm.ToolResult) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.calls {
		for _, result := range results {
			if result.ToolUseID == c.use.ID {
				c.result = result
				close(c.done)
			}
		}
	}
}

// nextReply is called when claude starts its next reply: by then it must
// have asked for every tool call of the last one.
func (b *bridge) nextReply() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.calls {
		if !c.claimed {
			return fmt.Errorf("%w: claude went on without asking loom for tool call %s (%s)", llm.ErrUnexpectedResponse, c.use.Name, c.use.ID)
		}
	}
	b.calls, b.ready = nil, false
	b.signal()
	return nil
}

func (b *bridge) signal() {
	close(b.changed)
	b.changed = make(chan struct{})
}

func (b *bridge) close() {
	close(b.closed)
	_ = b.server.Close() // nothing is left to tell anyone
}

// sameJSON compares two JSON values by what they hold, not how they are
// written: claude writes a tool's input again before it sends it.
func sameJSON(a, b json.RawMessage) bool {
	var valueA, valueB any
	if json.Unmarshal(orEmptyObject(a), &valueA) != nil || json.Unmarshal(orEmptyObject(b), &valueB) != nil {
		return false
	}
	return reflect.DeepEqual(valueA, valueB)
}

func orEmptyObject(data json.RawMessage) json.RawMessage {
	if len(data) == 0 {
		return json.RawMessage("{}")
	}
	return data
}
