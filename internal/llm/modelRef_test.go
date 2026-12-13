package llm

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestModelRefJSON(t *testing.T) {
	tests := []struct {
		name string
		json string
		want ModelRef
	}{
		{name: "plain name", json: `"claude-x"`, want: ModelRef{ID: "claude-x"}},
		{name: "a name is never taken apart", json: `"chatgpt/x"`, want: ModelRef{ID: "chatgpt/x"}},
		{name: "pair", json: `{"provider":"anthropic","id":"claude-x"}`, want: ModelRef{Provider: "anthropic", ID: "claude-x"}},
		{name: "none", json: `""`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ModelRef{Provider: "other", ID: "other"}
			if err := json.Unmarshal([]byte(tt.json), &got); err != nil || got != tt.want {
				t.Fatalf("Unmarshal(%s) = %+v, %v; want %+v", tt.json, got, err, tt.want)
			}
			if data, err := json.Marshal(got); err != nil || string(data) != tt.json {
				t.Errorf("Marshal(%+v) = %s, %v; want %s", got, data, err, tt.json)
			}
		})
	}
}

func TestModelRefJSONErrors(t *testing.T) {
	for _, data := range []string{`{"provider":"anthropic"}`, `{"id":"x"}`, `{}`, `{"provider":"a","id":"x","idd":"y"}`, `7`} {
		got := ModelRef{ID: "before"}
		if err := json.Unmarshal([]byte(data), &got); err == nil || got.ID != "before" {
			t.Errorf("Unmarshal(%s) = %+v, %v; want an error and no change", data, got, err)
		}
	}
}

func TestCheckEffort(t *testing.T) {
	two := ModelInfo{ID: "two", Efforts: []Effort{EffortLow, EffortHigh}}
	none := ModelInfo{ID: "none"}
	tests := []struct {
		info   ModelInfo
		effort Effort
		want   string
	}{
		{info: two, effort: EffortHigh},
		{info: two},
		{info: none},
		{info: two, effort: EffortMax, want: `two does not take effort "max"; it takes [low high]`},
		{info: none, effort: EffortLow, want: "none has no effort setting"},
	}
	for _, tt := range tests {
		err := tt.info.CheckEffort(tt.effort)
		if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
			t.Errorf("%s: CheckEffort(%q) = %v, want %q", tt.info.ID, tt.effort, err, tt.want)
		}
	}
}
