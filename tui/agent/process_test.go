//go:build unix

package agent_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/xzwache/loom/tui/agent"
	"github.com/xzwache/loom/tui/agent/agenttest"
)

// The test binary runs itself as the agent when this variable names a file
// for its process id.
const helperPIDFile = "LOOM_TUI_TEST_AGENT_PID_FILE"

func TestMain(m *testing.M) {
	if path := os.Getenv(helperPIDFile); path != "" {
		if err := os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			os.Exit(2)
		}
		agenttest.Serve(&agenttest.Agent{Name: "helper", Turn: say("pong")}, os.Stdin, os.Stdout)
		return
	}
	os.Exit(m.Run())
}

func TestCloseLeavesNoAgentProcess(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	t.Setenv(helperPIDFile, pidFile)
	connection, err := agent.Start(t.Context(), []string{os.Args[0]}, agent.Options{Workdir: t.TempDir(), Stderr: io.Discard})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	connection.Send("ping")
	if update, ok := next(t, connection).(agent.Update); !ok || update.AgentMessageChunk.Content.Text.Text != "pong" {
		t.Fatalf("first event = %+v, want the reply pong", update)
	}
	if err := connection.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}

	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read the agent's pid: %v", err)
	}
	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatalf("pid %q: %v", data, err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("signal 0 to the agent (pid %d) after Close = %v, want ESRCH: it still runs", pid, err)
	}
}

func TestStartFailsClearly(t *testing.T) {
	tests := []struct {
		name    string
		command []string
		want    string
	}{
		{"no such program", []string{filepath.Join(t.TempDir(), "missing-agent")}, "start agent"},
		{"exits at once", []string{"sh", "-c", "echo no API key >&2; exit 3"}, "no API key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			connection, err := agent.Start(t.Context(), tt.command, agent.Options{Workdir: t.TempDir()})
			if err == nil {
				_ = connection.Close()
				t.Fatal("Start succeeded")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Start(%q) error = %q, want it to contain %q", tt.command, err, tt.want)
			}
		})
	}
}
