// Package app puts loom together from its config: the workspace, tools, hooks,
// permission policy, skills, subagents, prompts and session. Headless mode and
// the interactive UI both build a Conversation, so they behave the same.
//
// Build runs named steps in a fixed order (see Build); each step adds one part
// and may use the parts before it.
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/xzwache/loom/internal/agent"
	"github.com/xzwache/loom/internal/config"
	"github.com/xzwache/loom/internal/event"
	"github.com/xzwache/loom/internal/hook"
	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/mcp"
	"github.com/xzwache/loom/internal/permission"
	"github.com/xzwache/loom/internal/provider"
	"github.com/xzwache/loom/internal/session"
	"github.com/xzwache/loom/internal/tool"
)

type Options struct {
	Version string // loom's version, sent to MCP servers
	Workdir string
	Dirs    Dirs
	Catalog *provider.Catalog
	Log     *slog.Logger
	// Trace records every event to .loom/runs/<run-id>.jsonl.
	Trace bool
	// Resume is a session id to continue; Latest continues the most recent one.
	Resume string
	Latest bool
	// Observe sees every event from the start of Build on.
	Observe hook.Observer
	// Approve asks the user about tool calls the policy asks about; nil
	// denies them, as headless mode does.
	Approve agent.Approver
	// ClientMCP are MCP servers from the UI; they win over configured
	// servers of the same name.
	ClientMCP map[string]mcp.ServerConfig
	// Redact hides credentials in the trace and the archived tool output.
	Redact func(string) string
}

// Conversation is one session and the agent that works in it.
type Conversation struct {
	Session session.Session
	agent   *agent.Agent
	policy  *permission.Policy
	hooks   *hook.Pipeline
	store   session.Store
	log     *slog.Logger
	closers []func()
	memory  *appMemory
	opts    Options
	model   runnableModel
	effort  llm.Effort
	limits  modelLimits
	// lastStop is how the last run ended.
	lastStop agent.StopReason
}

// Build puts a Conversation together. Close releases it.
func Build(ctx context.Context, cfg config.Config, opts Options) (*Conversation, error) {
	return newBuilder(cfg, opts).build(ctx)
}

func (b *builder) build(ctx context.Context) (*Conversation, error) {
	steps := []func(context.Context) error{
		b.openWorkspace,
		b.prepareModels,
		b.addTools,
		b.openSession,
		b.startTrace,
		b.addHooks,
		b.addSkills,
		b.loadPrompts,
		b.addMemory,
		b.addTasks,
		b.startSession,
		b.addMCP,
		b.setLimits,
		b.addSubagents,
		b.newAgent,
	}

	for _, step := range steps {
		if err := step(ctx); err != nil {
			b.app.Close()
			return nil, err
		}
	}

	return b.app, nil
}

// Run gives the agent one prompt in the session and saves the session after,
// even when the run fails or stops early.
func (c *Conversation) Run(ctx context.Context, prompt string) (agent.Result, error) {
	notes, spent := c.memoryHint(ctx, prompt)
	c.Session.History.AddPrompt(prompt, notes...)
	res, err := c.agent.RunAfter(ctx, c.Session.History.Messages(), spent)
	c.lastStop = res.Stop
	// A compaction may have rebuilt the prompt; the next run goes on with it.
	if res.System != "" {
		c.agent.System = res.System
	}
	if err := saveSession(context.WithoutCancel(ctx), c.store, &c.Session, res); err != nil {
		c.log.Warn("session not saved", "error", err)
	}
	return res, err
}

// Compact compacts the history now and saves it. The bool reports whether
// the history changed.
func (c *Conversation) Compact(ctx context.Context) (agent.Result, bool, error) {
	res, changed, err := c.agent.Compact(ctx, c.Session.History.Messages())
	if err != nil || !changed {
		return res, changed, err
	}
	if res.System != "" {
		c.agent.System = res.System
	}
	if err := saveSession(context.WithoutCancel(ctx), c.store, &c.Session, res); err != nil {
		c.log.Warn("session not saved", "error", err)
	}
	return res, true, nil
}

// End saves memories from the session and cleans them up, as configured,
// then reports that the session is over. It returns the tokens that took;
// they are added to the session's usage.
func (c *Conversation) End(ctx context.Context, reason string) llm.Usage {
	used := c.endMemory(ctx)
	if used.Total() > 0 {
		c.Session.Usage, c.Session.Updated = c.Session.Usage.Add(used), time.Now()
		if err := c.store.Save(ctx, c.Session); err != nil {
			c.log.Warn("session not saved", "error", err)
		}
	}
	c.hooks.Notify(ctx, event.SessionEnd{Reason: reason})
	return used
}

func (c *Conversation) Mode() permission.Mode { return c.policy.Mode() }

func (c *Conversation) SetMode(m permission.Mode) error { return c.policy.SetMode(m) }

func (c *Conversation) Model() llm.ModelRef { return c.model.Ref }

// ContextWindow is the current model's, as compaction uses it.
func (c *Conversation) ContextWindow() int { return c.limits.contextWindow(c.model) }

// SetModel may be blocked by a PreModelSwitch hook. Not safe while a run is
// going.
func (c *Conversation) SetModel(ctx context.Context, ref llm.ModelRef) error {
	from := c.model.Ref
	found, err := c.opts.Catalog.Find(ref)
	if err != nil || found.Ref == from {
		return err
	}
	if err := found.Info.CheckEffort(c.effort); err != nil {
		return err
	}
	client, err := c.opts.Catalog.NewModel(ctx, found)
	if err != nil {
		return err
	}
	to := found.Ref
	out, err := c.hooks.Fire(ctx, event.PreModelSwitch{FromProvider: from.Provider, From: from.ID, ToProvider: to.Provider, To: to.ID})
	if err != nil {
		c.log.Warn("hook failed", "event", "PreModelSwitch", "error", err)
	}
	if out.Block || out.Halt {
		return fmt.Errorf("model switch blocked by a hook: %s", out.Reason)
	}
	c.closeWhenDone(client)
	model := runnableModel{FoundModel: found, client: client}
	if err := c.limits.apply(c.agent, model, c.effort); err != nil {
		return err
	}
	c.model, c.Session.Model = model, to
	if err := c.store.Save(context.WithoutCancel(ctx), c.Session); err != nil {
		c.log.Warn("session not saved", "error", err)
	}
	c.hooks.Notify(ctx, event.PostModelSwitch{FromProvider: from.Provider, From: from.ID, ToProvider: to.Provider, To: to.ID})
	return nil
}

func (c *Conversation) DescribeTool(name string, input json.RawMessage) (string, tool.Kind) {
	t, ok := c.agent.Tools.Get(name)
	if !ok {
		return name, tool.KindOther
	}
	return tool.Describe(t, input)
}

// Close releases what Build opened, in reverse order.
func (c *Conversation) Close() {
	for i := len(c.closers) - 1; i >= 0; i-- {
		c.closers[i]()
	}
	c.closers = nil
}
