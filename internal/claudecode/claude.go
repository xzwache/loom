// Package claudecode runs the user's own, unmodified `claude` program as a
// model, so their Claude plan pays for it. claude does no work of its own: it
// gets no tools but loom's, which it reaches through a small MCP server, and
// loom runs every call after its own permission checks.
package claudecode

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/xzwache/loom/internal/llm"
)

// MinimumVersion is the oldest claude loom was tried with. The docs do not say
// when most of the options loom passes first appeared.
const MinimumVersion = "2.1.347"

// toolPrefix is how claude names the tools of loom's MCP server.
const toolPrefix = "mcp__loom__"

// removedVariables would make claude bill the API or a cloud account instead
// of the plan; CLAUDECODE makes it refuse to start inside a Claude Code session.
var removedVariables = []string{
	"ANTHROPIC_API_KEY",
	"ANTHROPIC_AUTH_TOKEN",
	"CLAUDE_CODE_USE_BEDROCK",
	"CLAUDE_CODE_USE_VERTEX",
	"CLAUDE_CODE_USE_FOUNDRY",
	"CLAUDECODE",
}

// toolTimeout keeps claude waiting while loom asks the user about a tool call.
// loom's own idle timeout stops a process that waits too long.
const toolTimeout = "MCP_TOOL_TIMEOUT=86400000"

// Version runs `claude --version`. It fails when claude is missing or older
// than MinimumVersion.
func Version(ctx context.Context, program string) (string, error) {
	output, err := exec.CommandContext(ctx, program, "--version").Output() //nolint:gosec // G702: the user's own claude
	if err != nil {
		return "", fmt.Errorf("run %s --version: %w", program, err)
	}
	version, _, _ := strings.Cut(strings.TrimSpace(string(output)), " ")
	older, err := isOlder(version, MinimumVersion)
	if err != nil {
		return "", fmt.Errorf("claude --version: %w", err)
	}
	if older {
		return "", fmt.Errorf("claude %s is too old; loom needs %s or newer: run `claude update`", version, MinimumVersion)
	}
	return version, nil
}

func isOlder(version, minimum string) (bool, error) {
	have, err := versionNumbers(version)
	if err != nil {
		return false, err
	}
	want, err := versionNumbers(minimum)
	if err != nil {
		return false, err
	}
	return slices.Compare(have, want) < 0, nil
}

func versionNumbers(version string) ([]int, error) {
	parts := strings.Split(version, ".")
	numbers := make([]int, len(parts))
	for i, part := range parts {
		number, err := strconv.Atoi(part)
		if err != nil {
			return nil, fmt.Errorf("version %q does not look like %s", version, MinimumVersion)
		}
		numbers[i] = number
	}
	return numbers, nil
}

func environment(environ []string) []string {
	kept := slices.DeleteFunc(slices.Clone(environ), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		return slices.Contains(removedVariables, name)
	})
	return append(kept, toolTimeout)
}

// arguments turn off everything claude would do on its own: its tools, the
// user's MCP servers, settings, hooks, slash commands and session files.
// --bare is left out on purpose: it skips the plan's sign-in.
func arguments(request llm.Request, mcpConfig string) []string {
	args := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		"--model", request.Model,
		"--system-prompt", request.System,
		"--tools", "",
		"--strict-mcp-config",
		"--setting-sources", "",
		"--settings", `{"disableAllHooks":true}`,
		"--disable-slash-commands",
		"--no-session-persistence",
	}
	if mcpConfig != "" {
		args = append(args, "--mcp-config", mcpConfig, "--allowedTools", "mcp__loom")
	}
	if request.Effort != "" {
		args = append(args, "--effort", string(request.Effort))
	}
	return args
}

func mcpConfig(url, token string) (string, error) {
	config := map[string]any{"mcpServers": map[string]any{"loom": map[string]any{
		"type":    "http",
		"url":     url,
		"headers": map[string]string{"Authorization": "Bearer " + token},
	}}}
	data, err := json.Marshal(config)
	return string(data), err
}
