package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/xzwache/loom/internal/llm"
)

const ClaudeCodeName = "claude-code"

type ClaudeCodeOptions struct {
	Credentials Credentials
	// Version runs `claude --version`. It fails when claude is missing or too
	// old.
	Version  func(ctx context.Context) (string, error)
	NewModel func() llm.Model
}

// ClaudeCode is a Claude plan, through the user's own signed-in claude program.
// loom never sees that sign-in: it only runs claude, and only after the user
// turned this on. Saving the choice is all SignIn does.
type ClaudeCode struct {
	options ClaudeCodeOptions
}

var _ Provider = (*ClaudeCode)(nil)

func NewClaudeCode(options ClaudeCodeOptions) *ClaudeCode {
	return &ClaudeCode{options: options}
}

type claudeCodeChoice struct {
	On bool `json:"on"`
}

func (c *ClaudeCode) Name() string  { return ClaudeCodeName }
func (c *ClaudeCode) Title() string { return "Claude plan, through Claude Code" }

const claudeCodeOff = "off; run `loom login " + ClaudeCodeName + "`"

func (c *ClaudeCode) Status(ctx context.Context) (Status, error) {
	on, err := c.isOn()
	if err != nil || !on {
		return Status{Detail: claudeCodeOff}, err
	}
	version, err := c.options.Version(ctx)
	if err != nil {
		return Status{Detail: err.Error()}, nil
	}
	return Status{SignedIn: true, Account: "claude " + version, Detail: "the account claude is signed in to"}, nil
}

func (c *ClaudeCode) SignIn(ctx context.Context, terminal Terminal) error {
	version, err := c.options.Version(ctx)
	if err != nil {
		return err
	}
	terminal.Say("loom will run your own claude program (" + version + "), so your Claude plan pays for its models.")
	terminal.Say("Anthropic's terms let you use the unmodified Claude Code with your own plan; Anthropic has not approved loom.")
	answer, err := terminal.Ask("Turn it on? [y/N] ")
	if err != nil {
		return err
	}
	if !strings.EqualFold(strings.TrimSpace(answer), "y") && !strings.EqualFold(strings.TrimSpace(answer), "yes") {
		return errors.New("not turned on")
	}
	if err := c.options.Credentials.Save(ClaudeCodeName, claudeCodeChoice{On: true}); err != nil {
		return err
	}
	terminal.Say("On. If claude is not signed in, run `claude` and sign in there. Turn it off with `loom logout " + ClaudeCodeName + "`.")
	return nil
}

// SignOut turns it off; claude stays signed in.
func (c *ClaudeCode) SignOut(context.Context) error {
	err := c.options.Credentials.Delete(ClaudeCodeName)
	if isNotSavedError(err) {
		return ErrNotSignedIn
	}
	return err
}

// GetModelIDs gives Claude Code's own names, which always mean its latest models.
func (c *ClaudeCode) GetModelIDs(context.Context) ([]string, error) {
	return []string{"opus", "sonnet", "haiku"}, nil
}

func (c *ClaudeCode) NewModel(ctx context.Context) (llm.Model, error) {
	on, err := c.isOn()
	if err != nil {
		return nil, err
	}
	if !on {
		return nil, fmt.Errorf("%w: %s", ErrNotSignedIn, claudeCodeOff)
	}
	if _, err := c.options.Version(ctx); err != nil {
		return nil, err
	}
	return c.options.NewModel(), nil
}

func (c *ClaudeCode) isOn() (bool, error) {
	var choice claudeCodeChoice
	err := c.options.Credentials.Load(ClaudeCodeName, &choice)
	if isNotSavedError(err) {
		return false, nil
	}
	return choice.On, err
}
