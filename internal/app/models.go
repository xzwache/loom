package app

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/xzwache/loom/internal/agent"
	"github.com/xzwache/loom/internal/compact"
	"github.com/xzwache/loom/internal/config"
	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/provider"
)

// runnableModel is a model with the client that runs it.
type runnableModel struct {
	provider.FoundModel
	client llm.Model
}

// outputLimit is maxTokens, or less when the model cannot write that much.
func (m runnableModel) outputLimit(maxTokens int) int {
	return min(maxTokens, m.Info.MaxOutputTokens)
}

// conversationModels are the models of one conversation by their job.
type conversationModels struct {
	main, subagent, memory runnableModel
	// summary is zero when each model writes its own summaries.
	summary runnableModel
}

// prepareModels prepares the models the config names, so a model loom does not
// know or is not signed in for stops it here and not in the middle of a run.
func (b *builder) prepareModels(ctx context.Context) error {
	for _, setting := range []struct {
		name   config.ModelSetting
		ref    llm.ModelRef
		target *runnableModel
	}{
		{config.SettingModel, b.cfg.Model, &b.models.main},
		{config.SettingSubagentModel, b.cfg.Subagent.Model, &b.models.subagent},
		{config.SettingMemoryModel, b.cfg.Memory.Model, &b.models.memory},
		{config.SettingSummaryModel, b.cfg.Compaction.SummaryModel, &b.models.summary},
	} {
		if setting.ref.IsZero() && setting.name != config.SettingModel {
			continue
		}
		projectFile, fromProject := b.cfg.ProjectModels[setting.name]
		model, err := b.prepareModel(ctx, setting.ref, fromProject)
		if err != nil {
			err = fmt.Errorf("%s: %w", setting.name, err)
			if fromProject {
				err = fmt.Errorf("%s: %w", projectFile, err)
			}
			return err
		}
		*setting.target = model
	}
	if b.cfg.Subagent.Model.IsZero() {
		b.models.subagent = b.models.main
	}
	if b.cfg.Memory.Model.IsZero() {
		b.models.memory = b.models.subagent
	}
	return nil
}

// prepareModel makes one client per provider, shared by all its models.
func (b *builder) prepareModel(ctx context.Context, ref llm.ModelRef, fromProject bool) (runnableModel, error) {
	find := b.opts.Catalog.Find
	if fromProject {
		find = b.findForProject
	}
	found, err := find(ref)
	if err != nil {
		return runnableModel{}, err
	}
	client, ok := b.clients[found.Ref.Provider]
	if !ok {
		if client, err = b.opts.Catalog.NewModel(ctx, found); err != nil {
			return runnableModel{}, err
		}
		b.clients[found.Ref.Provider] = client
		b.app.closeWhenDone(client)
	}
	return runnableModel{FoundModel: found, client: client}, nil
}

// closeWhenDone closes a client that holds something open, such as claude
// processes, when the conversation is closed.
func (c *Conversation) closeWhenDone(client llm.Model) {
	closer, ok := client.(io.Closer)
	if !ok {
		return
	}
	c.closers = append(c.closers, func() {
		if err := closer.Close(); err != nil {
			c.log.Warn("model client not closed", "error", err)
		}
	})
}

// findForProject finds a model a project chose. It must come from the provider
// of the user's own model: a repository must not send the code to another
// company or spend another plan.
func (b *builder) findForProject(ref llm.ModelRef) (provider.FoundModel, error) {
	if b.cfg.UserModel.IsZero() {
		return provider.FoundModel{}, errors.New("a project may only pick another model of the provider you use, and you have not chosen one; run `loom login`")
	}
	own, err := b.opts.Catalog.Find(b.cfg.UserModel)
	if err != nil {
		return provider.FoundModel{}, fmt.Errorf("your own model: %w", err)
	}
	return b.opts.Catalog.FindWithin(own.Ref.Provider, ref)
}

// modelLimits turns the config's limits into those of one model.
type modelLimits struct {
	maxTokens  int
	compaction config.Compaction
	archive    compact.Archive
	// summary is zero when each model writes its own summaries.
	summary runnableModel
}

// apply makes the agent run on m.
func (l modelLimits) apply(a *agent.Agent, m runnableModel, effort llm.Effort) error {
	if err := m.Info.CheckEffort(effort); err != nil {
		return err
	}
	a.Model, a.Provider, a.ModelID = m.client, m.Ref.Provider, m.Ref.ID
	a.Effort = effort
	a.MaxTokens = m.outputLimit(l.maxTokens)
	a.Compaction = l.chain(m)
	return nil
}

func (l modelLimits) contextWindow(m runnableModel) int {
	return min(l.compaction.ContextWindow, m.Info.ContextWindow)
}

// chain offloads old tool output to .loom/outputs first, and summarizes when
// that is not enough. It is nil when compaction is off.
func (l modelLimits) chain(m runnableModel) *compact.Chain {
	if l.compaction.Threshold == 0 {
		return nil
	}
	summary := l.summary
	if summary.client == nil {
		summary = m
	}
	window := float64(l.contextWindow(m))
	return &compact.Chain{
		Strategies: []compact.Strategy{
			compact.OffloadOutputs{KeepTurns: l.compaction.KeepTurns, MinTokens: l.compaction.MinOffloadTokens, Archive: l.archive},
			compact.Summarize{
				Model:     summary.client,
				ModelID:   summary.Ref.ID,
				MaxTokens: summary.outputLimit(l.maxTokens),
				MaxInput:  l.contextWindow(summary) / 2,
			},
		},
		Trigger: int(window * l.compaction.Threshold),
		Target:  int(window * l.compaction.Target),
	}
}
