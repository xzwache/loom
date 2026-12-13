package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// ModelRef names a model: the provider, and the id that provider knows it by.
// Provider is empty when only a plain name was written; provider.Catalog
// fills it in.
type ModelRef struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
}

func (r ModelRef) IsZero() bool { return r == ModelRef{} }

func (r ModelRef) String() string {
	if r.Provider == "" {
		return r.ID
	}
	return r.ID + " (" + r.Provider + ")"
}

// MarshalJSON writes a ref without a provider as the plain name it came from.
func (r ModelRef) MarshalJSON() ([]byte, error) {
	if r.Provider == "" {
		return json.Marshal(r.ID)
	}
	type pair ModelRef
	return json.Marshal(pair(r))
}

// UnmarshalJSON reads "id" or {"provider": ..., "id": ...}. The pair replaces
// r as a whole, so one config file cannot change only half of another's.
func (r *ModelRef) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	var name string
	if json.Unmarshal(data, &name) == nil {
		*r = ModelRef{ID: name}
		return nil
	}
	type pair ModelRef
	var read pair
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&read); err != nil {
		return fmt.Errorf(`a model is "<id>" or {"provider": "<provider>", "id": "<id>"}: %w`, err)
	}
	if read.Provider == "" || read.ID == "" {
		return errors.New(`a model written as an object needs "provider" and "id"`)
	}
	*r = ModelRef(read)
	return nil
}

// ModelInfo is what loom has to know about a model to use it.
type ModelInfo struct {
	ID              string
	ContextWindow   int
	MaxOutputTokens int
	// Efforts are the levels the model takes; none means it has no such
	// setting.
	Efforts []Effort
}

// Effort is how much work a model puts into a reply. Empty leaves it to the
// model's own default.
type Effort string

const (
	EffortLow    Effort = "low"
	EffortMedium Effort = "medium"
	EffortHigh   Effort = "high"
	EffortXHigh  Effort = "xhigh"
	EffortMax    Effort = "max"
)

func AllEfforts() []Effort {
	return []Effort{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}
}

// Validate accepts the empty effort.
func (e Effort) Validate() error {
	if e != "" && !slices.Contains(AllEfforts(), e) {
		return fmt.Errorf("unknown effort %q; use one of %v", e, AllEfforts())
	}
	return nil
}

// CheckEffort fails when the model does not take this effort.
func (i ModelInfo) CheckEffort(effort Effort) error {
	switch {
	case effort == "" || slices.Contains(i.Efforts, effort):
		return nil
	case len(i.Efforts) == 0:
		return fmt.Errorf("model %s has no effort setting, got %q", i.ID, effort)
	default:
		return fmt.Errorf("model %s does not take effort %q; it takes %v", i.ID, effort, i.Efforts)
	}
}
