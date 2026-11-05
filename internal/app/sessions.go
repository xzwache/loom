package app

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/session"
)

// SessionInfo is a saved session as a picker shows it.
type SessionInfo struct {
	ID      string
	Title   string // the first prompt, cut to one line
	Updated time.Time
}

// Sessions lists the saved sessions of the workspace cwd, newest first.
func Sessions(ctx context.Context, dirs Dirs, cwd string) ([]SessionInfo, error) {
	all, err := session.NewFileStore(filepath.Join(dirs.State, "sessions")).List(ctx)
	if err != nil {
		return nil, err
	}
	var out []SessionInfo
	for _, s := range all {
		if s.Cwd == filepath.Clean(cwd) {
			out = append(out, SessionInfo{ID: s.ID, Title: title(s.History.Messages()), Updated: s.Updated})
		}
	}
	return out, nil
}

const titleLimit = 80

func title(messages []llm.Message) string {
	for _, m := range messages {
		if m.Role != llm.RoleUser {
			continue
		}
		for _, b := range m.Content {
			if t, ok := b.(llm.Text); ok && t.Origin == llm.OriginUser {
				line, _, _ := strings.Cut(strings.TrimSpace(t.Text), "\n")
				if len(line) > titleLimit {
					line = line[:titleLimit] + "…"
				}
				return line
			}
		}
	}
	return ""
}
