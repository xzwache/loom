package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	sdk "github.com/coder/acp-go-sdk"

	"github.com/xzwache/loom/internal/agent"
	"github.com/xzwache/loom/internal/event"
	"github.com/xzwache/loom/internal/frontend"
	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/tool"
)

// ui turns one session's updates into ACP messages.
type ui struct {
	connection *sdk.AgentSideConnection
	log        *slog.Logger
	workdir    string
	extras     bool // the client reads loom's extensions

	// mu guards the fields set by start. Updates sent while the session
	// opens wait in early until the client knows the session's id.
	mu      sync.Mutex
	started bool
	early   []frontend.Update
	id      sdk.SessionId
	session *frontend.Session

	// Touched only from Update, which frontend calls one at a time.
	edits map[string]edit // by tool call id: the file before an edit
	total llm.Usage       // the session's usage, subagents included
}

// edit is a file as it was before an edit or write call ran.
type edit struct {
	path    string
	before  string
	existed bool
}

func newUI(connection *sdk.AgentSideConnection, log *slog.Logger, workdir string, extras bool) *ui {
	return &ui{connection: connection, log: log, workdir: workdir, extras: extras, edits: map[string]edit{}}
}

// start sets the session's id and sends what waited for it.
func (u *ui) start(id sdk.SessionId, frontendSession *frontend.Session) {
	u.mu.Lock()
	u.started, u.id, u.session = true, id, frontendSession
	early := u.early
	u.early = nil
	u.mu.Unlock()
	for _, update := range early {
		u.handle(update)
	}
}

func (u *ui) Update(update frontend.Update) {
	u.mu.Lock()
	if !u.started {
		u.early = append(u.early, update)
		u.mu.Unlock()
		return
	}
	u.mu.Unlock()
	u.handle(update)
}

func (u *ui) handle(update frontend.Update) {
	main := update.Agent.ID == ""
	switch body := update.Body.(type) {
	case frontend.TextDelta:
		if main {
			u.send(sdk.UpdateAgentMessageText(body.Text))
		} else {
			u.extension("agent_message", map[string]any{"agent": agentInfo(update.Agent), "text": body.Text})
		}
	case frontend.ThinkingDelta:
		if main {
			u.send(sdk.UpdateAgentThoughtText(body.Thinking))
		} else {
			u.extension("agent_thought", map[string]any{"agent": agentInfo(update.Agent), "text": body.Thinking})
		}
	case frontend.ToolPending:
		// tool.Kind values are ACP's tool kinds, so they convert directly.
		title, kind := u.session.DescribeTool(body.Name, nil)
		call := sdk.StartToolCall(sdk.ToolCallId(body.ID), title, sdk.WithStartKind(sdk.ToolKind(kind)), sdk.WithStartStatus(sdk.ToolCallStatusPending))
		if !main {
			call.ToolCall.Meta = map[string]any{extensionKey + "/agent": agentInfo(update.Agent)}
		}
		u.send(call)
	case frontend.ToolStarted:
		u.toolStarted(body)
	case frontend.ToolFinished:
		u.toolFinished(body)
	case frontend.PlanChanged:
		entries := make([]sdk.PlanEntry, 0, len(body.Items))
		for _, item := range body.Items {
			entries = append(entries, sdk.PlanEntry{Content: item.Content, Status: sdk.PlanEntryStatus(item.Status), Priority: sdk.PlanEntryPriorityMedium})
		}
		u.send(sdk.UpdatePlan(entries...))
	case frontend.Usage:
		u.total = u.total.Add(body.Usage)
		if main {
			used := body.Usage.InputTokens + body.Usage.CacheReadTokens + body.Usage.CacheWriteTokens + body.Usage.OutputTokens
			u.send(sdk.SessionUpdate{UsageUpdate: &sdk.SessionUsageUpdate{
				Used: used, Size: u.session.ContextWindow(),
				Meta: map[string]any{extensionKey + "/usage": u.total},
			}})
		}
	case frontend.Notice:
		u.notice(body)
	case frontend.SubagentStarted:
		u.extension("subagent", map[string]any{"agent": map[string]string{"id": body.ID, "type": body.Type}, "state": "started"})
	case frontend.SubagentStopped:
		u.extension("subagent", map[string]any{"agent": map[string]string{"id": body.ID, "type": body.Type}, "state": "stopped"})
	case frontend.TaskChanged:
		u.extension("task", map[string]any{"id": body.ID, "subject": body.Subject, "action": body.Action, "owner": body.Owner})
	case frontend.MemoryChanged:
		u.extension("memory", map[string]any{"path": body.Path, "action": body.Action, "by": body.By})
	case frontend.Compacted:
		u.extension("compacted", map[string]any{"tokens_before": body.TokensBefore, "tokens_after": body.TokensAfter})
	case frontend.TurnDone:
		if _, exact := stopReason(body.Stop); !exact {
			u.notice(frontend.Notice{Kind: "stop", Message: fmt.Sprintf("loom stopped: %s", body.Stop)})
		}
	}
}

// toolStarted names the call now that its input is known; a file tool adds
// where it works, and an edit keeps the file as it was for the diff.
func (u *ui) toolStarted(started frontend.ToolStarted) {
	title, kind := u.session.DescribeTool(started.Name, started.Input)
	options := []sdk.ToolCallUpdateOpt{
		sdk.WithUpdateTitle(title), sdk.WithUpdateKind(sdk.ToolKind(kind)),
		sdk.WithUpdateStatus(sdk.ToolCallStatusInProgress), sdk.WithUpdateRawInput(started.Input),
	}
	if path := u.filePath(started.Name, started.Input); path != "" {
		options = append(options, sdk.WithUpdateLocations([]sdk.ToolCallLocation{{Path: path}}))
		if started.Name == tool.Edit || started.Name == tool.Write {
			before, err := readSmall(path)
			u.edits[started.ID] = edit{path: path, before: before, existed: err == nil}
		}
	}
	u.send(sdk.UpdateToolCall(sdk.ToolCallId(started.ID), options...))
}

func (u *ui) toolFinished(finished frontend.ToolFinished) {
	status := sdk.ToolCallStatusFailed
	if finished.Status == frontend.StatusDone {
		status = sdk.ToolCallStatusCompleted
	}
	content := []sdk.ToolCallContent{sdk.ToolContent(sdk.TextBlock(finished.Output))}
	if pending, ok := u.edits[finished.ID]; ok {
		delete(u.edits, finished.ID)
		if diff, ok := pending.diff(status); ok {
			content = append(content, diff)
		}
	}
	u.send(sdk.UpdateToolCall(sdk.ToolCallId(finished.ID), sdk.WithUpdateStatus(status), sdk.WithUpdateContent(content)))
}

// diff is the whole file before and after a completed edit, as ACP wants it.
func (e edit) diff(status sdk.ToolCallStatus) (sdk.ToolCallContent, bool) {
	if status != sdk.ToolCallStatusCompleted {
		return sdk.ToolCallContent{}, false
	}
	after, err := readSmall(e.path)
	if err != nil {
		return sdk.ToolCallContent{}, false
	}
	if !e.existed {
		return sdk.ToolDiffContent(e.path, after), true
	}
	return sdk.ToolDiffContent(e.path, after, e.before), true
}

// maxDiffFile is the largest file sent whole in a diff.
const maxDiffFile = 1 << 20

var errTooBig = errors.New("file too big for a diff")

func readSmall(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.Size() > maxDiffFile {
		return "", errTooBig
	}
	data, err := os.ReadFile(path) //nolint:gosec // G304: the file a tool call just read or edited
	return string(data), err
}

// filePath is the absolute path a read, edit or write call works on.
func (u *ui) filePath(name string, input json.RawMessage) string {
	if name != tool.Read && name != tool.Edit && name != tool.Write {
		return ""
	}
	var parsed struct {
		Path string `json:"file_path"`
	}
	if json.Unmarshal(input, &parsed) != nil || parsed.Path == "" {
		return ""
	}
	if filepath.IsAbs(parsed.Path) {
		return filepath.Clean(parsed.Path)
	}
	return filepath.Join(u.workdir, parsed.Path)
}

// notice shows what a command printed as message text. Other notices go to a
// client that reads loom's extensions as their own message, and to others as
// text, so nobody misses them.
func (u *ui) notice(notice frontend.Notice) {
	if notice.Kind == frontend.NoticeCommand {
		u.send(sdk.UpdateAgentMessageText(notice.Message + "\n"))
		return
	}
	if u.extras {
		u.extension("notice", map[string]any{"kind": notice.Kind, "message": notice.Message})
		return
	}
	u.send(sdk.UpdateAgentMessageText(fmt.Sprintf("\n%s: %s\n", notice.Kind, notice.Message)))
}

// replay sends a saved session's history, so a client that loads it shows
// the conversation so far.
func (u *ui) replay(ctx context.Context, history []llm.Message) {
	for _, message := range history {
		for _, block := range message.Content {
			switch block := block.(type) {
			case llm.Text:
				switch {
				case block.Origin == llm.OriginUser:
					u.sendWith(ctx, sdk.UpdateUserMessageText(block.Text))
				case message.Role == llm.RoleAssistant:
					u.sendWith(ctx, sdk.UpdateAgentMessageText(block.Text))
				}
			case llm.Thinking:
				u.sendWith(ctx, sdk.UpdateAgentThoughtText(block.Thinking))
			case llm.ToolUse:
				title, kind := u.session.DescribeTool(block.Name, block.Input)
				u.sendWith(ctx, sdk.StartToolCall(sdk.ToolCallId(block.ID), title, sdk.WithStartKind(sdk.ToolKind(kind)),
					sdk.WithStartStatus(sdk.ToolCallStatusPending), sdk.WithStartRawInput(block.Input)))
			case llm.ToolResult:
				status := sdk.ToolCallStatusCompleted
				if block.IsError {
					status = sdk.ToolCallStatusFailed
				}
				u.sendWith(ctx, sdk.UpdateToolCall(sdk.ToolCallId(block.ToolUseID), sdk.WithUpdateStatus(status),
					sdk.WithUpdateContent([]sdk.ToolCallContent{sdk.ToolContent(sdk.TextBlock(block.Content))})))
			}
		}
	}
}

func (u *ui) sendCommands(ctx context.Context, commands []frontend.Command) {
	list := make([]sdk.AvailableCommand, 0, len(commands))
	for _, command := range commands {
		list = append(list, sdk.AvailableCommand{Name: command.Name, Description: command.Description})
	}
	u.sendWith(ctx, sdk.SessionUpdate{AvailableCommandsUpdate: &sdk.SessionAvailableCommandsUpdate{AvailableCommands: list}})
}

// send writes one update from Update, which has no context.
func (u *ui) send(update sdk.SessionUpdate) { u.sendWith(context.Background(), update) }

// sendWith writes one update. A failed write means the client is gone, so it
// is logged.
func (u *ui) sendWith(ctx context.Context, update sdk.SessionUpdate) {
	if err := u.connection.SessionUpdate(ctx, sdk.SessionNotification{SessionId: u.id, Update: update}); err != nil {
		u.log.Warn("acp: update not sent", "session", u.id, "error", err)
	}
}

// extension sends _dev.loom/<name> to a client that reads loom's extensions.
func (u *ui) extension(name string, params map[string]any) {
	if !u.extras {
		return
	}
	params["sessionId"] = u.id
	if err := u.connection.NotifyExtension(context.Background(), "_"+extensionKey+"/"+name, params); err != nil {
		u.log.Warn("acp: extension not sent", "session", u.id, "method", name, "error", err)
	}
}

func agentInfo(a event.Agent) map[string]string {
	return map[string]string{"id": a.ID, "type": a.Type}
}

const (
	optionAllow       = "allow"
	optionAllowAlways = "allow-always"
	optionDeny        = "deny"
)

// Approve asks the client with session/request_permission.
func (u *ui) Approve(ctx context.Context, approval agent.Approval) (agent.Answer, error) {
	title, kind := u.session.DescribeTool(approval.Call.ToolName, approval.Call.ToolInput)
	options := []sdk.PermissionOption{{Kind: sdk.PermissionOptionKindAllowOnce, Name: "Allow", OptionId: optionAllow}}
	if len(approval.Always) > 0 {
		options = append(options, sdk.PermissionOption{
			Kind: sdk.PermissionOptionKindAllowAlways, Name: "Always allow " + strings.Join(approval.Always, ", "), OptionId: optionAllowAlways,
		})
	}
	options = append(options, sdk.PermissionOption{Kind: sdk.PermissionOptionKindRejectOnce, Name: "Deny", OptionId: optionDeny})

	call := sdk.ToolCallUpdate{
		ToolCallId: sdk.ToolCallId(approval.Call.ToolUseID),
		Title:      &title,
		Kind:       sdk.Ptr(sdk.ToolKind(kind)),
		Status:     sdk.Ptr(sdk.ToolCallStatusPending),
		RawInput:   approval.Call.ToolInput,
	}
	if path := u.filePath(approval.Call.ToolName, approval.Call.ToolInput); path != "" {
		call.Locations = []sdk.ToolCallLocation{{Path: path}}
	}
	response, err := u.connection.RequestPermission(ctx, sdk.RequestPermissionRequest{SessionId: u.id, ToolCall: call, Options: options})
	if err != nil {
		return "", err
	}
	if response.Outcome.Selected == nil {
		return "", errors.New("the client cancelled the request")
	}
	switch response.Outcome.Selected.OptionId {
	case optionAllow:
		return agent.AllowOnce, nil
	case optionAllowAlways:
		return agent.AllowAlways, nil
	case optionDeny:
		return agent.Deny, nil
	default:
		return "", fmt.Errorf("unknown permission option %q", response.Outcome.Selected.OptionId)
	}
}

func usage(tokens llm.Usage) *sdk.Usage {
	return &sdk.Usage{
		InputTokens:       tokens.InputTokens,
		OutputTokens:      tokens.OutputTokens,
		CachedReadTokens:  sdk.Ptr(tokens.CacheReadTokens),
		CachedWriteTokens: sdk.Ptr(tokens.CacheWriteTokens),
		TotalTokens:       tokens.Total(),
	}
}
