package secret

import (
	"slices"
	"strings"
	"sync"
)

// Redactor collects every credential the providers read, so that the trace can
// hide them, also those that arrive during a run. Safe for concurrent use.
type Redactor struct {
	mu     sync.RWMutex
	values []string
}

func (r *Redactor) Add(value string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if value != "" && !slices.Contains(r.values, value) {
		r.values = append(r.values, value)
	}
}

func (r *Redactor) Redact(text string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, value := range r.values {
		text = strings.ReplaceAll(text, value, Placeholder)
	}
	return text
}
