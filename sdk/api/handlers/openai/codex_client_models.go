package openai

import (
	"slices"

	codexmodels "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/models"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	responsesclaude "github.com/router-for-me/CLIProxyAPI/v8/internal/translator/claude/openai/responses"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func (h *OpenAIAPIHandler) codexClientModelsResponse(clientVersion ...string) map[string]any {
	version := ""
	if len(clientVersion) > 0 {
		version = clientVersion[0]
	}
	return h.codexClientModelsResponseFor(h.Models(), version)
}

// codexClientModelsResponseFor builds the Codex client catalog from models, the handler's
// model list after any per-key filtering.
func (h *OpenAIAPIHandler) codexClientModelsResponseFor(models []map[string]any, version string) map[string]any {
	optimizeMultiAgentV2 := false
	var applyPatchCapabilityForModel codexmodels.ApplyPatchCapabilityForModelFunc
	if h != nil {
		if cfg := h.CurrentConfig(); cfg != nil {
			optimizeMultiAgentV2 = cfg.Client.Codex.OptimizeMultiAgentV2
			if cfg.Client.Codex.EnableApplyPatch {
				applyPatchCapabilityForModel = h.SupportsApplyPatchModel
			}
		}
	}
	var toolSearchCapabilityForModel codexmodels.ToolSearchCapabilityForModelFunc
	if h != nil && responsesclaude.ClientToolSearchEnabled() {
		toolSearchCapabilityForModel = h.SupportsNativeToolSearchModel
	}
	modelRegistry := registry.GetGlobalRegistry()
	return codexmodels.BuildResponseForClientWithToolCapabilities(models, modelRegistry.GetModelProviders, modelRegistry.GetResponsesWebSearchCapability, applyPatchCapabilityForModel, toolSearchCapabilityForModel, optimizeMultiAgentV2, version)
}

// applyCodexAccessPrograms sets each Codex catalog entry's available_access_programs to what
// the upstream Codex accounts report for its model (programs). Entries no account reports,
// such as models served by other providers, carry none, so Codex sends no access_programs
// for them. Without daybreak, the key sees only the standard program.
func applyCodexAccessPrograms(catalog map[string]any, programs func(model string) (coreauth.CodexAccessPrograms, bool), daybreak bool) {
	models, _ := catalog["models"].([]map[string]any)
	for _, entry := range models {
		slug, _ := entry["slug"].(string)
		reported, ok := programs(slug)
		if !ok {
			delete(entry, "available_access_programs")
			continue
		}
		if !daybreak {
			reported.Cyber = slices.DeleteFunc(slices.Clone(reported.Cyber), func(program string) bool {
				return program != coreauth.CyberProgramStandard
			})
			if reported.DaybreakAvailability == coreauth.DaybreakAvailable {
				reported.DaybreakAvailability = coreauth.DaybreakEnrollmentRequired
			}
		}
		entry["available_access_programs"] = reported
	}
}

// CodexClientModelsResponse builds a Codex client model response.
func CodexClientModelsResponse(models []map[string]any) map[string]any {
	return codexmodels.BuildResponse(models, nil, false)
}

// CodexClientModelsResponseWithMultiAgentV2 builds a Codex client model response
// and advertises multi-agent v2 for synthesized models when enabled.
func CodexClientModelsResponseWithMultiAgentV2(models []map[string]any, enabled bool) map[string]any {
	return codexmodels.BuildResponse(models, nil, enabled)
}

// CodexClientModelsResponseForClient builds a Codex client model response
// tailored for a specific client version.
func CodexClientModelsResponseForClient(models []map[string]any, clientVersion string, enabled bool) map[string]any {
	return codexmodels.BuildResponseForClient(models, nil, enabled, clientVersion)
}
