package handlers

import (
	"fmt"
	"slices"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

// KeyPolicyModels keeps the models the request's client key may use under its
// access.key-policies entry: models matching its globs, and with a provider allowlist, only
// those a permitted provider serves. Keys without a policy see every model.
func (h *BaseAPIHandler) KeyPolicyModels(c *gin.Context, models []map[string]any) []map[string]any {
	if h == nil || c == nil {
		return models
	}
	key, _ := c.Get("userApiKey")
	policy := h.CurrentConfig().KeyPolicy(fmt.Sprint(key))
	if key == nil || policy == nil {
		return models
	}
	modelRegistry := registry.GetGlobalRegistry()
	out := make([]map[string]any, 0, len(models))
	for _, model := range models {
		id := listedModelID(model)
		if !policy.AllowsModel(id) {
			continue
		}
		if len(policy.Providers) > 0 && !slices.ContainsFunc(modelRegistry.GetModelProviders(id), policy.AllowsProvider) {
			continue
		}
		out = append(out, model)
	}
	return out
}
