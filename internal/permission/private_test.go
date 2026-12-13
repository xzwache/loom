package permission

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xzwache/loom/internal/hook"
)

func TestFloorKeepsFileToolsOutOfPrivateDirs(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".local", "state", "loom")
	private := filepath.Join(state, "credentials")
	if err := os.MkdirAll(private, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(private, filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	policy, err := New(Settings{
		Mode:  ModeBypass,
		Allow: []string{"Read", "Edit", "Write"},
		Floor: FloorRules{PrivateDirs: []string{private}},
	}, home, home)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		path string
		want hook.Decision
	}{
		{filepath.Join(private, "anthropic.json"), hook.Deny},
		{".local/state/loom/credentials/anthropic.json", hook.Deny},
		{"src/../.local/state/loom/credentials/new.json", hook.Deny},
		{".local/state/Loom/CREDENTIALS/anthropic.json", hook.Deny},
		{"link/anthropic.json", hook.Deny},
		{private, hook.Deny},
		{private + "-notes/a.txt", hook.Allow},
		{".local/state/loom/sessions/a.json", hook.Allow},
	}
	for _, tt := range tests {
		for _, tool := range []string{"read", "edit", "write"} {
			got := policy.Decide(tool, file(tt.path))
			if got.Decision != tt.want {
				t.Errorf("%s %s = %+v, want %s", tool, tt.path, got, tt.want)
			}
			if tt.want == hook.Deny && !strings.Contains(got.Reason, "never allowed") {
				t.Errorf("%s %s reason = %q, want the floor", tool, tt.path, got.Reason)
			}
		}
	}
}
