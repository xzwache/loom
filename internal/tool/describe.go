package tool

import (
	"encoding/json"
	"strings"
)

// Kind is what a tool call does, so a UI can pick an icon.
type Kind string

const (
	KindRead    Kind = "read"
	KindEdit    Kind = "edit"
	KindSearch  Kind = "search"
	KindExecute Kind = "execute"
	KindThink   Kind = "think"
	KindOther   Kind = "other"
)

// Describer is a tool that names its calls for a UI, such as "Read main.go".
// input may be nil while the call is still streaming.
type Describer interface {
	Describe(input json.RawMessage) (title string, kind Kind)
}

// Describe names a call to t. A tool without a Describer is named by its
// name; an MCP tool as "server: tool".
func Describe(t Tool, input json.RawMessage) (string, Kind) {
	if d, ok := t.(Describer); ok {
		return d.Describe(input)
	}
	name := t.Spec().Name
	if rest, ok := strings.CutPrefix(name, MCPPrefix); ok {
		if server, tool, ok := strings.Cut(rest, "__"); ok {
			return server + ": " + tool, KindOther
		}
	}
	return name, KindOther
}

// DescribeField is title followed by the input's string field, or title
// alone when the field is missing.
func DescribeField(title string, input json.RawMessage, field string) string {
	var in map[string]any
	_ = json.Unmarshal(input, &in) // nil or partial input names the tool alone
	if v, ok := in[field].(string); ok && v != "" {
		return title + " " + v
	}
	return title
}
