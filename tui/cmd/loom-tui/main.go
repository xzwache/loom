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

	"github.com/xzwache/loom/tui/agent"
	"github.com/xzwache/loom/tui/app"
)

const startTimeout = 30 * time.Second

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

	ctx, stop := context.WithTimeout(context.Background(), startTimeout)
	defer stop()
	session, err := agent.Start(ctx, strings.Fields(*command), absolute, logFile, log)
	if err != nil {
		return fmt.Errorf("%w (the agent's output is in %s)", err, *logPath)
	}
	_, runErr := tea.NewProgram(app.New(session)).Run()
	return errors.Join(runErr, session.Close())
}
