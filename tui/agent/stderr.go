package agent

import (
	"strings"
	"sync"
)

// stderrTail keeps the end of what the agent wrote to stderr, to show when
// it fails.
type stderrTail struct {
	mu   sync.Mutex
	data []byte
}

const stderrTailSize = 2048

func (t *stderrTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if extra := len(t.data) - stderrTailSize; extra > 0 {
		t.data = t.data[extra:]
	}
	return len(p), nil
}

// String is empty for an agent on pipes, which has no stderr here.
func (t *stderrTail) String() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.data))
}
