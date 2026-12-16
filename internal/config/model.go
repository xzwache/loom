package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xzwache/loom/internal/atomicfile"
	"github.com/xzwache/loom/internal/llm"
)

// ModelSetting is a config setting that names a model.
type ModelSetting string

const (
	SettingModel         ModelSetting = "model"
	SettingSubagentModel ModelSetting = "subagent.model"
	SettingSummaryModel  ModelSetting = "compaction.summary_model"
	SettingMemoryModel   ModelSetting = "memory.model"
)

// ListedModel is one entry of "models".
type ListedModel struct {
	Provider        string       `json:"provider"`
	ID              string       `json:"id"`
	ContextWindow   int          `json:"context_window"`
	MaxOutputTokens int          `json:"max_output_tokens"`
	Efforts         []llm.Effort `json:"efforts,omitempty"`
}

func defaultModels() []ListedModel {
	var models []ListedModel
	for _, id := range []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"} {
		models = append(models, ListedModel{
			Provider: "anthropic", ID: id, ContextWindow: 1_000_000, MaxOutputTokens: 128_000, Efforts: llm.AllEfforts(),
		})
	}
	for _, id := range []string{"gpt-6.3-astra", "gpt-6-luna"} {
		models = append(models, ListedModel{
			Provider: "openai", ID: id, ContextWindow: 1_050_000, MaxOutputTokens: 128_000, Efforts: llm.AllEfforts(),
		})
	}
	// Claude Code's own names; a plan may not have the 1M context window.
	for _, id := range []string{"opus", "sonnet", "haiku"} {
		models = append(models, ListedModel{
			Provider: "claude-code", ID: id, ContextWindow: 200_000, MaxOutputTokens: 64_000, Efforts: llm.AllEfforts(),
		})
	}
	return models
}

// UnmarshalJSON also reads a plain id, which stands for a model that is
// listed already (see mergeModels).
func (m *ListedModel) UnmarshalJSON(data []byte) error {
	var id string
	if json.Unmarshal(data, &id) == nil {
		*m = ListedModel{ID: id}
		return nil
	}
	type entry ListedModel
	var read entry
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&read); err != nil {
		return err
	}
	if read.Provider == "" {
		return fmt.Errorf("models: %q needs a provider", read.ID)
	}
	*m = ListedModel(read)
	return nil
}

func (m ListedModel) validate() error {
	switch {
	case m.ID == "":
		return errors.New("an entry has no id")
	case m.ContextWindow <= 0:
		return fmt.Errorf("%s: context_window must be positive", m.ID)
	case m.MaxOutputTokens <= 0:
		return fmt.Errorf("%s: max_output_tokens must be positive", m.ID)
	}
	for _, effort := range m.Efforts {
		if err := effort.Validate(); err != nil || effort == "" {
			return fmt.Errorf("%s: efforts must be some of %v", m.ID, llm.AllEfforts())
		}
	}
	return nil
}

// mergeModels adds the entries of one file. An entry replaces the one with
// the same provider and id.
func mergeModels(listed, added []ListedModel) ([]ListedModel, error) {
	merged := slices.Clone(listed)
	for _, model := range added {
		if model.Provider == "" {
			if !slices.ContainsFunc(merged, func(m ListedModel) bool { return m.ID == model.ID }) {
				return nil, fmt.Errorf("loom does not know %q; write it as %s, with the model's own numbers", model.ID,
					`{"provider": "anthropic", "id": "`+model.ID+`", "context_window": 200000, "max_output_tokens": 64000}`)
			}
			continue
		}
		if err := model.validate(); err != nil {
			return nil, err
		}
		same := func(m ListedModel) bool { return m.Provider == model.Provider && m.ID == model.ID }
		if i := slices.IndexFunc(merged, same); i >= 0 {
			merged[i] = model
		} else {
			merged = append(merged, model)
		}
	}
	return merged, nil
}

func (c Config) ModelsByProvider() map[string][]llm.ModelInfo {
	models := map[string][]llm.ModelInfo{}
	for _, m := range c.Models {
		info := llm.ModelInfo{ID: m.ID, ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxOutputTokens, Efforts: m.Efforts}
		models[m.Provider] = append(models[m.Provider], info)
	}
	return models
}

// recordModelSettings keeps track of who decided each model setting, as a
// project may not pick from every provider.
func (c *Config) recordModelSettings(data []byte, file File) error {
	var own Config
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&own); err != nil {
		return err
	}
	if file.User && !own.Model.IsZero() {
		c.UserModel = own.Model
	}
	for setting, ref := range map[ModelSetting]llm.ModelRef{
		SettingModel:         own.Model,
		SettingSubagentModel: own.Subagent.Model,
		SettingSummaryModel:  own.Compaction.SummaryModel,
		SettingMemoryModel:   own.Memory.Model,
	} {
		switch {
		case ref.IsZero():
		case file.User:
			delete(c.ProjectModels, setting)
		default:
			if c.ProjectModels == nil {
				c.ProjectModels = map[ModelSetting]string{}
			}
			c.ProjectModels[setting] = file.Path
		}
	}
	return nil
}

func (c *Config) applyEnvironment(getenv func(string) string) error {
	ref := llm.ModelRef{Provider: getenv(EnvProvider), ID: getenv(EnvModel)}
	if ref.IsZero() {
		return nil
	}
	if ref.ID == "" {
		return fmt.Errorf("%s is set without %s", EnvProvider, EnvModel)
	}
	c.Model, c.UserModel = ref, ref
	delete(c.ProjectModels, SettingModel)
	return nil
}

// ModelIn is the model one config file sets, if any.
func ModelIn(path string) (llm.ModelRef, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: config paths are chosen by the user on purpose
	if errors.Is(err, fs.ErrNotExist) {
		return llm.ModelRef{}, nil
	}
	if err != nil {
		return llm.ModelRef{}, fmt.Errorf("read config: %w", err)
	}
	var own struct {
		Model llm.ModelRef `json:"model"`
	}
	if err := json.Unmarshal(data, &own); err != nil {
		return llm.ModelRef{}, fmt.Errorf("parse config %s: %w", path, err)
	}
	return own.Model, nil
}

// ModelOverride says what wins over the model in the user config: EnvModel or
// the path of a project file. It is "" when nothing does.
func ModelOverride(files []File, getenv func(string) string) (string, error) {
	if getenv(EnvModel) != "" {
		return EnvModel, nil
	}
	override := ""
	for _, file := range files {
		if file.User {
			continue
		}
		model, err := ModelIn(file.Path)
		if err != nil {
			return "", err
		}
		if !model.IsZero() {
			override = file.Path
		}
	}
	return override, nil
}

// SetModel changes only the model in the config file at path and keeps every
// other byte of it. It creates the file when there is none.
func SetModel(path string, model llm.ModelRef) error {
	// People link their config to a dotfiles repository: change the file the
	// link points to, not the link.
	target, err := filepath.EvalSymlinks(path)
	if err == nil {
		path = target
	} else if info, lstatErr := os.Lstat(path); lstatErr == nil && info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("save config: %s is a link to a missing file: %w", path, err)
	}
	mode := fs.FileMode(0o600)
	data, err := os.ReadFile(path) //nolint:gosec // G304: config paths are chosen by the user on purpose
	switch {
	case errors.Is(err, fs.ErrNotExist):
		data = []byte("{}\n")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return fmt.Errorf("save config: %w", err)
		}
	case err != nil:
		return fmt.Errorf("read config: %w", err)
	default:
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("read config: %w", err)
		}
		mode = info.Mode().Perm()
	}
	changed, err := withModel(data, model)
	if err != nil {
		return fmt.Errorf("change config %s: %w", path, err)
	}
	if err := atomicfile.Write(path, changed, mode); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	return nil
}

func withModel(data []byte, model llm.ModelRef) ([]byte, error) {
	if !json.Valid(data) {
		return nil, errors.New("not valid JSON")
	}
	value, err := json.Marshal(model)
	if err != nil {
		return nil, err
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	if opening, err := decoder.Token(); err != nil || opening != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	afterBrace := int(decoder.InputOffset())
	start, end, keys := 0, 0, 0
	for ; decoder.More(); keys++ {
		key, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, err
		}
		// encoding/json ignores the case of keys and the last one wins.
		if name, ok := key.(string); ok && strings.EqualFold(name, "model") {
			end = int(decoder.InputOffset())
			start = end - len(raw)
		}
	}

	if end > 0 {
		return bytes.Join([][]byte{data[:start], value, data[end:]}, nil), nil
	}
	line := []byte("\n  \"model\": " + string(value))
	if keys > 0 {
		line = append(line, ',')
		return bytes.Join([][]byte{data[:afterBrace], line, data[afterBrace:]}, nil), nil
	}
	closing := bytes.LastIndexByte(data, '}')
	return bytes.Join([][]byte{data[:afterBrace], line, []byte("\n"), data[closing:]}, nil), nil
}
