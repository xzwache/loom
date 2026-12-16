package permission

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xzwache/loom/internal/hook"
)

func TestHardLimitsKeepFileToolsOutOfPrivateDirs(t *testing.T) {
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
		Mode:       ModeBypass,
		Allow:      []string{"Read", "Edit", "Write"},
		HardLimits: HardLimits{PrivateDirs: []string{private}},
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
				t.Errorf("%s %s reason = %q, want the hard limits", tool, tt.path, got.Reason)
			}
		}
	}
}

func TestNoShellCommandMayNameAPrivateDir(t *testing.T) {
	home := t.TempDir()
	project := filepath.Join(home, "project")
	private := filepath.Join(home, ".local", "state", "loom", "credentials")
	for _, dir := range []string{private, filepath.Join(project, "src")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(private, filepath.Join(project, "link")); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		dir     string
		command string
		want    hook.Decision
	}{
		{project, "cat " + private + "/anthropic.json", hook.Deny},
		{project, "cat ~/.local/state/loom/credentials/anthropic.json", hook.Deny},
		{project, "ls ~/.local/state/loom/credentials", hook.Deny},
		{project, `cat "$HOME/.local/state/loom/credentials/anthropic.json"`, hook.Deny},
		{project, `cat "${HOME}"/.local/state/loom/credentials/anthropic.json`, hook.Deny},
		{project, "cat ~/.LOCAL/state/Loom/Credentials/anthropic.json", hook.Deny},
		{project, "cat ~//.local/./state/x/../loom/credentials/anthropic.json", hook.Deny},
		{project, "cat ../.local/state/loom/credentials/anthropic.json", hook.Deny},
		{project, "cat link/anthropic.json", hook.Deny},
		{project, "cat ~/.local/state/loom/cred*/*", hook.Deny},
		{project, "cat ~/.local/*/[!x]oom/*/anthropic.json", hook.Deny},
		{project, "cat {~/.local/state/loom/credentials/anthropic.json,/dev/null}", hook.Deny},
		{project, "grep -f$HOME/.local/state/loom/credentials/anthropic.json x", hook.Deny},
		{project, "cat < ~/.local/state/loom/credentials/anthropic.json", hook.Deny},
		{project, "echo x > ~/.local/state/loom/credentials/anthropic.json", hook.Deny},
		{project, "KEY=~/.local/state/loom/credentials/anthropic.json", hook.Deny},
		{project, `python3 -c "print(open('` + private + `/anthropic.json').read())"`, hook.Deny},
		{project, "sudo cat ~/.local/state/loom/credentials/anthropic.json", hook.Deny},
		{project, "cd ~/.local/state/loom/credentials && cat anthropic.json", hook.Deny},
		{project, "cd ~/.local/state && cd loom && cat credentials/anthropic.json", hook.Deny},
		{project, "cd && cat .local/state/loom/credentials/anthropic.json", hook.Deny},
		{project, "echo $(cat ~/.local/state/loom/credentials/anthropic.json)", hook.Deny},

		{home, "grep -r sk- .", hook.Deny},
		{home, "grep -r sk-", hook.Deny},
		{home, "grep --recursive sk- .local", hook.Deny},
		{home, "grep -r --include '*.json' sk-", hook.Deny},
		{home, "rg sk-", hook.Deny},
		{home, "diff -r . project", hook.Deny},
		{project, "grep -r sk- ~", hook.Deny},
		{project, "cd ~ && rg sk-", hook.Deny},

		{home, "grep -r TODO project", hook.Allow},
		{home, "grep TODO .bashrc", hook.Allow},
		{home, "ls -ltr ~", hook.Allow},
		{project, "grep -r credentials .", hook.Allow},
		{project, "cat credentials/anthropic.json", hook.Allow},
		{project, "cat ~/.local/state/loom/credentials-notes.txt", hook.Allow},
		{project, "cat ~/.local/state/loom/sessions/a.json", hook.Allow},
		{project, "cp -r src ~/", hook.Allow},
	}
	for _, tt := range tests {
		policy, err := New(Settings{
			Mode:       ModeBypass,
			Allow:      []string{"Bash"},
			HardLimits: HardLimits{PrivateDirs: []string{private}},
		}, tt.dir, home)
		if err != nil {
			t.Fatal(err)
		}
		got := policy.Decide("bash", bash(tt.command))
		if got.Decision != tt.want {
			t.Errorf("in %s: %s = %+v, want %s", filepath.Base(tt.dir), tt.command, got, tt.want)
		}
		if tt.want == hook.Deny {
			if rules := policy.SessionRules("bash", bash(tt.command)); rules != nil {
				t.Errorf("SessionRules(%s) = %q, want none", tt.command, rules)
			}
		}
	}
}
