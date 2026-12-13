package provider

import (
	"slices"
	"strings"
	"sync"
)

const redacted = "[REDACTED]"

// Secrets collects every credential the providers read, so that the trace can
// hide them, also those that arrive during a run. Safe for concurrent use.
type Secrets struct {
	mu     sync.RWMutex
	values []string
}

func (s *Secrets) Add(value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if value != "" && !slices.Contains(s.values, value) {
		s.values = append(s.values, value)
	}
}

func (s *Secrets) Redact(text string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, value := range s.values {
		text = strings.ReplaceAll(text, value, redacted)
	}
	return text
}
