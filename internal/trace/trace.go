// Package trace records every event of a run as one JSON line.
package trace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/xzwache/loom/internal/event"
	"github.com/xzwache/loom/internal/hook"
)

type record struct {
	V     int       `json:"v"`
	Seq   int       `json:"seq"`
	Time  time.Time `json:"time"`
	RunID string    `json:"run_id"`
	// AgentID is set for events from a subagent.
	AgentID string      `json:"agent_id,omitempty"`
	Event   event.Name  `json:"event"`
	Data    event.Event `json:"data"`
}

// Recorder is a hook that writes each event it sees and never changes the outcome.
type Recorder struct {
	mu     sync.Mutex
	w      io.Writer
	runID  string
	seq    int
	redact func(string) string
	now    func() time.Time
}

var _ hook.Hook = (*Recorder)(nil)

// New returns a Recorder that passes every line through redact, which hides
// the secrets loom knows of at that moment.
func New(w io.Writer, runID string, redact func(string) string) *Recorder {
	return &Recorder{w: w, runID: runID, redact: redact, now: time.Now}
}

func (r *Recorder) Handle(ctx context.Context, e event.Event) (hook.Outcome, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	sub, _ := event.AgentFrom(ctx)
	line, err := json.Marshal(record{
		AgentID: sub.ID,
		V:       event.SchemaVersion,
		Seq:     r.seq,
		Time:    r.now().UTC(),
		RunID:   r.runID,
		Event:   e.Name(),
		Data:    e,
	})
	if err != nil {
		return hook.Outcome{}, fmt.Errorf("trace: %w", err)
	}
	if _, err := io.WriteString(r.w, r.redact(string(line))+"\n"); err != nil {
		return hook.Outcome{}, fmt.Errorf("trace: %w", err)
	}
	return hook.Outcome{}, nil
}

func NewRunID(now time.Time) string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return now.UTC().Format("20060102T150405") + "-" + hex.EncodeToString(b)
}

// Create creates dir/<runID>.jsonl, readable only by the owner.
func Create(dir, runID string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("trace: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(dir, runID+".jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: the path is built by loom, not taken from input
	if err != nil {
		return nil, fmt.Errorf("trace: %w", err)
	}
	return f, nil
}
