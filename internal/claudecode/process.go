package claudecode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/procgroup"
)

// process is one running claude and the conversation it has seen.
type process struct {
	stop    context.CancelFunc // kills claude and what it started
	input   io.WriteCloser
	output  <-chan outputLine // closed when claude exits
	exited  chan struct{}
	quit    chan struct{} // closed by close: nobody reads the output any more
	closing sync.Once
	// exitError and stderr may be read once exited is closed.
	exitError error
	stderr    lastBytes
	bridge    *bridge // nil when the request has no tools
	started   bool    // claude reported its init line

	key string
	// history is the conversation as loom has it, up to this process's last
	// reply; waiting are that reply's tool calls, none after a final reply.
	history []llm.Message
	waiting []llm.ToolUse
	idle    *time.Timer
}

type outputLine struct {
	line line
	err  error
}

// maxLine is the longest output line loom reads; a tool's input can be big.
const maxLine = 64 << 20

func startProcess(ctx context.Context, program string, environ []string, request llm.Request) (*process, error) {
	p := &process{key: requestKey(request), exited: make(chan struct{}), quit: make(chan struct{})}
	var config string
	if len(request.Tools) > 0 {
		b, err := startBridge(request.Tools)
		if err != nil {
			return nil, err
		}
		p.bridge = b
		if config, err = mcpConfig(b.url, b.token); err != nil {
			b.close()
			return nil, err
		}
	}
	// claude outlives the request that started it; close stops it.
	ctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	cmd := exec.CommandContext(ctx, program, arguments(request, config)...) //nolint:gosec // G204: the user's own claude, with loom's arguments
	cmd.Env = environment(environ)
	cmd.Stderr = &p.stderr
	cmd.WaitDelay = 5 * time.Second
	procgroup.KillOnCancel(cmd)
	input, inputErr := cmd.StdinPipe()
	output, outputErr := cmd.StdoutPipe()
	err := errors.Join(inputErr, outputErr)
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		stop()
		if p.bridge != nil {
			p.bridge.close()
		}
		return nil, fmt.Errorf("start claude: %w", err)
	}
	p.stop, p.input = stop, input
	lines := make(chan outputLine, 64)
	p.output = lines
	go p.read(cmd, output, lines)
	return p, nil
}

// read passes on claude's output lines, then waits for it to exit.
func (p *process) read(cmd *exec.Cmd, output io.Reader, lines chan<- outputLine) {
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 0, 64<<10), maxLine)
	for scanner.Scan() {
		var next outputLine
		if err := json.Unmarshal(scanner.Bytes(), &next.line); err != nil {
			next.err = fmt.Errorf("%w: claude wrote a line that is not JSON: %w", llm.ErrUnexpectedResponse, err)
		}
		select {
		case lines <- next:
		case <-p.quit: // read on to the end, so that Wait can return
		}
	}
	p.exitError = errors.Join(scanner.Err(), cmd.Wait())
	close(p.exited)
	close(lines)
}

// exitedError says why claude's output ended.
func (p *process) exitedError() error {
	<-p.exited
	message := "claude exited"
	if p.exitError != nil {
		message += ": " + p.exitError.Error()
	}
	if text := strings.TrimSpace(p.stderr.String()); text != "" {
		message += ": " + text
	}
	return errors.New(message)
}

// send gives claude one user message.
func (p *process) send(text string) error {
	message := map[string]any{
		"type":               "user",
		"message":            map[string]any{"role": "user", "content": text},
		"parent_tool_use_id": nil,
	}
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if _, err := p.input.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("write to claude: %w", err)
	}
	return nil
}

// checkStarted reads claude's init line: loom's MCP server must be connected.
func (p *process) checkStarted(l line) error {
	p.started = true
	if p.bridge == nil {
		return nil
	}
	for _, server := range l.MCPServers {
		if server.Name == "loom" && server.Status != "connected" {
			return fmt.Errorf("claude could not reach loom's tools: MCP server status %q", server.Status)
		}
		if server.Name == "loom" {
			return nil
		}
	}
	return errors.New("claude did not load loom's tools")
}

// close stops claude and waits until it is gone.
func (p *process) close() {
	p.closing.Do(func() {
		close(p.quit)
		p.stop()
		_ = p.input.Close() // claude is killed anyway
		if p.bridge != nil {
			p.bridge.close()
		}
	})
	<-p.exited
}

// remember records the conversation up to a reply that just ended.
func (p *process) remember(messages []llm.Message, reply llm.Message) {
	p.history = make([]llm.Message, 0, len(messages)+1)
	for _, m := range messages {
		p.history = append(p.history, llm.Message{Role: m.Role, Content: slices.Clone(m.Content)})
	}
	p.history = append(p.history, reply)
	p.waiting = nil
	for _, block := range reply.Content {
		if use, ok := block.(llm.ToolUse); ok {
			p.waiting = append(p.waiting, use)
		}
	}
}

// lastBytes keeps the end of what claude writes to stderr.
type lastBytes struct {
	mu   sync.Mutex
	data []byte
}

const keptStderr = 4 << 10

func (b *lastBytes) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, data...)
	if extra := len(b.data) - keptStderr; extra > 0 {
		b.data = b.data[extra:]
	}
	return len(data), nil
}

func (b *lastBytes) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.data)
}
