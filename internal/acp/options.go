package acp

import (
	sdk "github.com/coder/acp-go-sdk"

	"github.com/xzwache/loom/internal/frontend"
	"github.com/xzwache/loom/internal/llm"
	"github.com/xzwache/loom/internal/permission"
)

const (
	optionMode  sdk.SessionConfigId = "mode"
	optionModel sdk.SessionConfigId = "model"
)

// permissionModes are the modes in the order a client lists them.
var permissionModes = []struct {
	mode        permission.Mode
	name        string
	description string
}{
	{permission.ModeDefault, "Default", "ask before edits and commands no rule allows"},
	{permission.ModeAcceptEdits, "Accept edits", "edit files without asking; ask before commands"},
	{permission.ModePlan, "Plan", "read only: no edits, no commands that change anything"},
	{permission.ModeBypass, "Bypass permissions", "run everything except deny rules and the hard limits"},
}

func validMode(id string) bool {
	for _, mode := range permissionModes {
		if string(mode.mode) == id {
			return true
		}
	}
	return false
}

// modes is the mode list for clients that only know session modes.
func modes(session *frontend.Session) *sdk.SessionModeState {
	state := &sdk.SessionModeState{CurrentModeId: sdk.SessionModeId(session.Mode())}
	for _, mode := range permissionModes {
		state.AvailableModes = append(state.AvailableModes, sdk.SessionMode{Id: sdk.SessionModeId(mode.mode), Name: mode.name, Description: sdk.Ptr(mode.description)})
	}
	return state
}

// modelChoice is the one string ACP has for a model. It is never taken apart:
// findModel compares it with the choices on offer.
func modelChoice(model llm.ModelRef) sdk.SessionConfigValueId {
	return sdk.SessionConfigValueId(model.Provider + "/" + model.ID)
}

func findModel(session *frontend.Session, choice sdk.SessionConfigValueId) (llm.ModelRef, bool) {
	for _, model := range session.Models() {
		if modelChoice(model) == choice {
			return model, true
		}
	}
	return llm.ModelRef{}, false
}

func configOptions(session *frontend.Session) []sdk.SessionConfigOption {
	var modeChoices sdk.SessionConfigSelectOptionsUngrouped
	for _, choice := range permissionModes {
		modeChoices = append(modeChoices, sdk.SessionConfigSelectOption{Value: sdk.SessionConfigValueId(choice.mode), Name: choice.name, Description: sdk.Ptr(choice.description)})
	}
	var modelChoices sdk.SessionConfigSelectOptionsUngrouped
	for _, choice := range session.Models() {
		modelChoices = append(modelChoices, sdk.SessionConfigSelectOption{Value: modelChoice(choice), Name: choice.ID, Description: sdk.Ptr(choice.Provider)})
	}
	mode := sdk.NewSessionConfigOptionSelect(sdk.SessionConfigValueId(session.Mode()), sdk.SessionConfigSelectOptions{Ungrouped: &modeChoices})
	mode.Select.Id, mode.Select.Name, mode.Select.Category = optionMode, "Permission mode", sdk.Ptr(sdk.SessionConfigOptionCategoryMode)
	model := sdk.NewSessionConfigOptionSelect(modelChoice(session.Model()), sdk.SessionConfigSelectOptions{Ungrouped: &modelChoices})
	model.Select.Id, model.Select.Name, model.Select.Category = optionModel, "Model", sdk.Ptr(sdk.SessionConfigOptionCategoryModel)
	return []sdk.SessionConfigOption{mode, model}
}
