// Command loom-tui is a terminal UI for any ACP agent, loom by default.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"

	"github.com/xzwache/loom/tui/agent"
	"github.com/xzwache/loom/tui/chat"
)

// version is set at build time (see the Makefile).
var version = "dev"

// startTimeout is longer than loom's default MCP startup timeout (30s), which
// a new session may spend waiting for slow servers.
const startTimeout = 2 * time.Minute

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "loom-tui:", err)
		os.Exit(1)
	}
}

func run() error {
	command := flag.String("agent", "loom acp", "the ACP agent to run, with its arguments")
	workdir := flag.String("cwd", "", "the agent's working directory (default: the current one)")
	logPath := flag.String("log", filepath.Join(os.TempDir(), "loom-tui.log"), "where the TUI's log and the agent's stderr go")
	flag.Parse()

	if !term.IsTerminal(os.Stdin.Fd()) || !term.IsTerminal(os.Stdout.Fd()) {
		return errors.New("loom-tui needs a terminal; for scripts, use `loom -p`")
	}
	if *workdir == "" {
		current, err := os.Getwd()
		if err != nil {
			return err
		}
		*workdir = current
	}
	absolute, err := filepath.Abs(*workdir)
	if err != nil {
		return err
	}
	logFile, err := os.OpenFile(*logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open log: %w", err)
	}
	defer logFile.Close()
	log := slog.New(slog.NewTextHandler(logFile, nil))

	fmt.Fprintf(os.Stderr, "Starting %s…\n", *command)
	ctx, stop := context.WithTimeout(context.Background(), startTimeout)
	defer stop()
	connection, err := agent.Start(ctx, strings.Fields(*command), agent.Options{
		Workdir: absolute, Version: version, Stderr: logFile, Log: log,
	})
	if err != nil {
		return fmt.Errorf("%w\n(the agent's whole output is in %s)", err, *logPath)
	}
	_, runErr := tea.NewProgram(chat.New(connection)).Run()
	return errors.Join(runErr, connection.Close())
}
