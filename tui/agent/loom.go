package agent

import (
	"context"
	"encoding/json"
	"fmt"

	sdk "github.com/coder/acp-go-sdk"
)

// loom's extensions, which it sends once initialize says loomExtension (see
// loom's docs/acp.md). Other agents send none of them.
const (
	noticeMethod = "_" + loomExtension + "/notice"
	usageKey     = loomExtension + "/usage"
)

// HandleExtensionMethod shows loom's notices. loom's other notifications
// (subagent text, tasks, memory) have no panel yet and are dropped.
func (c client) HandleExtensionMethod(_ context.Context, method string, params json.RawMessage) (any, error) {
	if method != noticeMethod {
		return nil, nil
	}
	var notice Notice
	if err := json.Unmarshal(params, &notice); err != nil {
		return nil, fmt.Errorf("%s: %w", noticeMethod, err)
	}
	c.connection.post(notice)
	return nil, nil
}

// Usage is the tokens of the whole session, subagents included.
type Usage struct {
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	CacheReadTokens  int `json:"cache_read_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens"`
}

func (u Usage) Total() int {
	return u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

// SessionUsage reads loom's session usage from a usage_update; found is
// false when the agent sent none.
func SessionUsage(update sdk.SessionUsageUpdate) (usage Usage, found bool, err error) {
	value, found := update.Meta[usageKey]
	if !found {
		return Usage{}, false, nil
	}
	// _meta arrives decoded as plain maps; JSON is the way back to the type.
	data, err := json.Marshal(value)
	if err == nil {
		err = json.Unmarshal(data, &usage)
	}
	if err != nil {
		return Usage{}, true, fmt.Errorf("%s: %w", usageKey, err)
	}
	return usage, true, nil
}
