package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/xzwache/loom/internal/app"
	"github.com/xzwache/loom/internal/config"
	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/provider"
	"github.com/xzwache/loom/internal/secret"
)

// login is what loom login and loom logout work with.
type login struct {
	providers provider.List
	models    map[string][]llm.ModelInfo // provider -> the models in the config
	files     []config.File
	getenv    func(string) string
}

func newLogin(e env) (login, error) {
	l := login{files: config.DefaultPaths(app.UserDirs(e.getenv).User, e.workdir), getenv: e.getenv}
	// A broken project config must not lock anyone out of signing in or out.
	cfg, err := config.Read([]config.File{{Path: l.userFile(), User: true}}, e.getenv)
	if err != nil {
		return login{}, err
	}
	l.providers = newProviders(cfg, &secret.Redactor{}, slog.New(slog.DiscardHandler), e)
	l.models = cfg.ModelsByProvider()
	return l, nil
}

func runLogin(ctx context.Context, args []string, e env) int {
	flags := flag.NewFlagSet("loom login", flag.ContinueOnError)
	flags.SetOutput(e.stderr)
	list := flags.Bool("list", false, "print each provider and its status, and ask nothing")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if flags.NArg() > 1 || (*list && flags.NArg() > 0) {
		fmt.Fprintln(e.stderr, "loom: usage: loom login [-list] or loom login <provider>")
		return exitUsage
	}

	l, err := newLogin(e)
	if err != nil {
		return fail(e, err)
	}
	if *list {
		l.list(ctx, e.stdout)
		return exitOK
	}
	if err := l.signIn(ctx, flags.Arg(0), e); err != nil {
		return fail(e, err)
	}
	return exitOK
}

func runLogout(ctx context.Context, args []string, e env) int {
	l, err := newLogin(e)
	if err != nil {
		return fail(e, err)
	}
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintf(e.stderr, "loom: usage: loom logout <provider>; loom has: %s\n", strings.Join(l.providers.Names(), ", "))
		return exitUsage
	}
	if err := l.signOut(ctx, args[0], e.stdout); err != nil {
		return fail(e, err)
	}
	return exitOK
}

func fail(e env, err error) int {
	fmt.Fprintf(e.stderr, "loom: %v\n", err)
	if errors.Is(err, errInterrupted) {
		return exitInterrupted
	}
	return exitError
}

// list prints one line per provider: name, state, account and detail, with
// tabs between them.
func (l login) list(ctx context.Context, out io.Writer) {
	for _, p := range l.providers {
		status, err := p.Status(ctx)
		state := "not signed in"
		switch {
		case err != nil:
			state, status.Detail = "error", err.Error()
		case status.SignedIn:
			state = "signed in"
		}
		fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", p.Name(), state, status.Account, status.Detail)
	}
}

// signIn shows the menu when name is empty.
func (l login) signIn(ctx context.Context, name string, e env) error {
	var chosen provider.Provider
	if name != "" {
		found, err := l.providers.Find(name)
		if err != nil {
			return err
		}
		chosen = found
	}
	terminal, ok := e.openTerminal(ctx)
	if !ok {
		return fmt.Errorf("loom login needs a terminal; providers: %s", strings.Join(l.providers.Names(), ", "))
	}
	if chosen == nil {
		found, err := l.askProvider(ctx, terminal)
		if err != nil {
			return err
		}
		chosen = found
	}
	if err := chosen.SignIn(ctx, terminal); err != nil {
		return fmt.Errorf("%s: %w", chosen.Title(), err)
	}
	return l.askDefaultModel(ctx, chosen, terminal)
}

func (l login) askProvider(ctx context.Context, terminal provider.Terminal) (provider.Provider, error) {
	terminal.Say("\n  How should loom reach a model?\n")
	for i, p := range l.providers {
		terminal.Say(fmt.Sprintf("  %d  %-20s  %s", i+1, p.Title(), menuStatus(ctx, p)))
	}
	terminal.Say("")
	number, err := askNumber(terminal, fmt.Sprintf("  Choose %s: ", numbers(len(l.providers))), len(l.providers))
	if err != nil {
		return nil, err
	}
	if number == 0 {
		return nil, errors.New("no provider chosen")
	}
	return l.providers[number-1], nil
}

func menuStatus(ctx context.Context, p provider.Provider) string {
	status, err := p.Status(ctx)
	switch {
	case err != nil:
		return "error: " + err.Error()
	case !status.SignedIn:
		return "not signed in"
	default:
		return "signed in (" + status.Account + ")"
	}
}

// usableModels are the models in the config that this sign-in may use.
func (l login) usableModels(ctx context.Context, p provider.Provider) ([]llm.ModelRef, error) {
	ids, err := p.GetModelIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.Title(), err)
	}
	var usable []llm.ModelRef
	for _, info := range l.models[p.Name()] {
		if slices.Contains(ids, info.ID) {
			usable = append(usable, llm.ModelRef{Provider: p.Name(), ID: info.ID})
		}
	}
	return usable, nil
}

// askDefaultModel offers the provider's models for the model line of the
// user config, and changes it only after a yes.
func (l login) askDefaultModel(ctx context.Context, p provider.Provider, terminal provider.Terminal) error {
	models, err := l.usableModels(ctx, p)
	if err != nil {
		return err
	}
	if len(models) == 0 {
		terminal.Say(`This sign-in has none of the models loom knows. Add one to "models" in ` + l.userFile() + ".")
		return nil
	}
	path := l.userFile()
	current, err := config.ModelIn(path)
	if err != nil {
		return err
	}

	terminal.Say("\n  Which model should loom start with?\n")
	for i, model := range models {
		terminal.Say(fmt.Sprintf("  %d  %s", i+1, model.ID))
	}
	terminal.Say("")
	question := fmt.Sprintf("  Choose %s, or Enter to keep %s: ", numbers(len(models)), describeModel(current))
	number, err := askNumber(terminal, question, len(models))
	if err != nil || number == 0 {
		return err
	}
	model := models[number-1]
	if model != current {
		terminal.Say(fmt.Sprintf("\n  %s\n    model: %s -> %s", path, describeModel(current), describeModel(model)))
		answer, err := terminal.Ask("  Change it? [y/N] ")
		if err != nil {
			return err
		}
		if !isYes(answer) {
			terminal.Say("Not changed.")
			return nil
		}
		if err := config.SetModel(path, model); err != nil {
			return err
		}
	}
	terminal.Say("loom starts with " + describeModel(model) + ".")
	l.warnOverride(terminal)
	return nil
}

// warnOverride runs after the model is saved, so a broken project config is
// told, not returned as a failed login.
func (l login) warnOverride(terminal provider.Terminal) {
	override, err := config.ModelOverride(l.files, l.getenv)
	switch {
	case err != nil:
		terminal.Say("Could not check whether a project config sets a model too: " + err.Error())
	case override != "":
		terminal.Say("But not here: " + override + " sets a model too, and wins.")
	}
}

func (l login) userFile() string {
	i := slices.IndexFunc(l.files, func(file config.File) bool { return file.User })
	return l.files[i].Path
}

func (l login) signOut(ctx context.Context, name string, out io.Writer) error {
	p, err := l.providers.Find(name)
	if err != nil {
		return err
	}
	if err := p.SignOut(ctx); err != nil {
		return fmt.Errorf("%s: %w", p.Title(), err)
	}
	fmt.Fprintf(out, "Signed out of %s.\n", p.Title())
	status, err := p.Status(ctx)
	if err != nil {
		return err
	}
	if status.SignedIn {
		fmt.Fprintf(out, "loom can still use it: %s is set.\n", status.Account)
	}
	return nil
}

func describeModel(model llm.ModelRef) string {
	if model.IsZero() {
		return "(not set)"
	}
	return model.String()
}

func numbers(count int) string {
	if count == 1 {
		return "1"
	}
	return fmt.Sprintf("1-%d", count)
}

// askNumber asks until the answer is a number of the menu. Enter gives 0.
func askNumber(terminal provider.Terminal, question string, count int) (int, error) {
	for {
		answer, err := terminal.Ask(question)
		if err != nil {
			return 0, err
		}
		answer = strings.TrimSpace(answer)
		if answer == "" {
			return 0, nil
		}
		number, err := strconv.Atoi(answer)
		if err == nil && number >= 1 && number <= count {
			return number, nil
		}
		terminal.Say(fmt.Sprintf("  %q is not in the menu.", answer))
	}
}

func isYes(answer string) bool {
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes"
}
