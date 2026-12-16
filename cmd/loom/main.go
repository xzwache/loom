// Command loom is a coding agent that works in the current directory.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/xzwache/loom/internal/app"
	"github.com/xzwache/loom/internal/config"
	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/permission"
	"github.com/xzwache/loom/internal/provider"
)

var version = "dev"

const (
	exitOK          = 0
	exitError       = 1
	exitUsage       = 2
	exitIncomplete  = 3
	exitInterrupted = 130
)

type env struct {
	stdin        io.Reader
	stdout       io.Writer
	stderr       io.Writer
	getenv       func(string) string
	workdir      string
	newAnthropic func(llm.AnthropicOptions) provider.APIClient
	newOpenAI    func(llm.OpenAIOptions) provider.APIClient
	openTerminal func(context.Context) (provider.Terminal, bool)
	// keychain is nil where keys are saved in files.
	keychain *provider.Keychain
}

func main() {
	workdir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "loom: %v\n", err)
		os.Exit(exitError)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], env{
		stdin:        os.Stdin,
		stdout:       os.Stdout,
		stderr:       os.Stderr,
		getenv:       os.Getenv,
		workdir:      workdir,
		newAnthropic: func(options llm.AnthropicOptions) provider.APIClient { return llm.NewAnthropic(options) },
		newOpenAI:    func(options llm.OpenAIOptions) provider.APIClient { return llm.NewOpenAI(options) },
		openTerminal: func(ctx context.Context) (provider.Terminal, bool) { return openTerminal(ctx, os.Stdin, os.Stderr) },
		keychain:     systemKeychain(),
	})
	stop()
	os.Exit(code)
}

func systemKeychain() *provider.Keychain {
	if runtime.GOOS != "darwin" {
		return nil
	}
	return &provider.Keychain{Program: provider.KeychainProgram}
}

func run(ctx context.Context, args []string, e env) int {
	if len(args) > 0 {
		switch args[0] {
		case "login":
			return runLogin(ctx, args[1:], e)
		case "logout":
			return runLogout(ctx, args[1:], e)
		}
	}
	serveACP := len(args) > 0 && args[0] == "acp"
	if serveACP {
		args = args[1:]
	}
	fs := flag.NewFlagSet("loom", flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	showVersion := fs.Bool("version", false, "print the version and exit")
	printConfig := fs.Bool("print-config", false, "print the effective configuration as JSON and exit")
	configPath := fs.String("config", "", "additional config file, applied after the default ones")
	task := fs.String("p", "", "run this task without interaction and print the result")
	jsonOut := fs.Bool("json", false, "with -p, print the result as JSON")
	quiet := fs.Bool("quiet", false, "log only warnings and errors")
	traceRun := fs.Bool("trace", false, "with -p, record every event to .loom/runs/<run-id>.jsonl")
	resume := fs.String("resume", "", "with -p, continue the session with this id")
	latest := fs.Bool("continue", false, "with -p, continue the most recent session")
	permissionMode := fs.String("permission-mode", "", "default, acceptEdits, plan or bypassPermissions; overrides the config")
	taskList := fs.String("tasks", "", "use this named task list, shared by sessions of the workspace; overrides the config")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}

	if *showVersion {
		fmt.Fprintf(e.stdout, "loom %s\n", version)
		return exitOK
	}

	if serveACP && (*task != "" || *jsonOut || *resume != "" || *latest || *printConfig) {
		fmt.Fprintln(e.stderr, "loom: loom acp takes no task, -json, -resume, -continue or -print-config")
		return exitUsage
	}
	if *task == "" && !*printConfig && !serveACP {
		fmt.Fprintln(e.stderr, `loom: no task given; run loom -p "<task>"`)
		return exitUsage
	}

	// loadConfig reads the config for a workspace, with the flags on top.
	loadConfig := func(workdir string) (config.Config, error) {
		paths := config.DefaultPaths(app.UserDirs(e.getenv).User, workdir)
		if *configPath != "" {
			paths = append(paths, config.File{Path: *configPath, User: true})
		}
		cfg, err := config.Load(paths, e.getenv)
		if err != nil || (*permissionMode == "" && *taskList == "") {
			return cfg, err
		}
		if *permissionMode != "" {
			cfg.Permissions.Mode = permission.Mode(*permissionMode)
		}
		if *taskList != "" {
			cfg.Tasks.List = *taskList
		}
		return cfg, cfg.Validate()
	}

	level := slog.LevelInfo
	if *quiet {
		level = slog.LevelWarn
	}
	log := slog.New(slog.NewTextHandler(e.stderr, &slog.HandlerOptions{Level: level}))
	if serveACP {
		runACP(ctx, loadConfig, *traceRun, log, e)
		return exitOK
	}

	cfg, err := loadConfig(e.workdir)
	if err != nil {
		fmt.Fprintf(e.stderr, "loom: %v\n", err)
		return exitError
	}

	if *printConfig {
		enc := json.NewEncoder(e.stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(cfg); err != nil {
			fmt.Fprintf(e.stderr, "loom: %v\n", err)
			return exitError
		}
		return exitOK
	}

	return runHeadless(ctx, cfg, headlessOptions{task: *task, jsonOut: *jsonOut, trace: *traceRun, resume: *resume, latest: *latest}, log, e)
}
