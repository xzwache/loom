package subagent

import "github.com/xzwache/loom/internal/llm"

// Type is a kind of subagent, defined by a markdown file: front matter with
// name, description and optional tools, model, provider and effort, then the
// system prompt.
type Type struct {
	Name        string
	Description string
	// Tools limits the type to these tools; empty means every subagent tool.
	Tools []string
	// Model and Effort override the subagent's.
	Model  llm.ModelRef
	Effort llm.Effort
	Prompt string
	Path   string
}
