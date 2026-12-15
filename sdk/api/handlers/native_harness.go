package handlers

import (
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

// NativeHarnessModels keeps the models that at least one of their providers may serve through
// one of the endpoint's inbound formats (routing.native-harness), so a client's model picker
// only offers what the endpoint will accept. Models with no known provider are kept.
func (h *BaseAPIHandler) NativeHarnessModels(models []map[string]any, formats ...string) []map[string]any {
	if h == nil || h.AuthManager == nil {
		return models
	}
	modelRegistry := registry.GetGlobalRegistry()
	out := make([]map[string]any, 0, len(models))
	for _, model := range models {
		providers := modelRegistry.GetModelProviders(listedModelID(model))
		if len(providers) == 0 || h.anyEntryFormatAllowed(providers, formats) {
			out = append(out, model)
		}
	}
	return out
}

func (h *BaseAPIHandler) anyEntryFormatAllowed(providers, formats []string) bool {
	for _, provider := range providers {
		for _, format := range formats {
			if h.AuthManager.EntryFormatAllowed(provider, format) {
				return true
			}
		}
	}
	return false
}

// listedModelID reads a model list entry's registry ID: "id" in OpenAI and Claude lists,
// "name" (optionally prefixed with "models/") in Gemini lists.
func listedModelID(model map[string]any) string {
	if id, _ := model["id"].(string); id != "" {
		return id
	}
	name, _ := model["name"].(string)
	return strings.TrimPrefix(name, "models/")
}
