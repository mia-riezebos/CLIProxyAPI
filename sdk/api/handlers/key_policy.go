package handlers

import (
	"fmt"
	"slices"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

// KeyPolicyModels keeps the models the request's client key may use under its
// access.key-policies entry: models matching its globs, and with a provider allowlist, only
// those a provider serves that is both permitted for the key and reachable through one of
// formats (routing.native-harness). Keys without a policy see every model.
func (h *BaseAPIHandler) KeyPolicyModels(c *gin.Context, models []map[string]any, formats ...string) []map[string]any {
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
		usable := func(provider string) bool {
			if !policy.AllowsProvider(provider) {
				return false
			}
			return h.AuthManager == nil || len(formats) == 0 || h.anyEntryFormatAllowed([]string{provider}, formats)
		}
		if len(policy.Providers) > 0 && !slices.ContainsFunc(modelRegistry.GetModelProviders(id), usable) {
			continue
		}
		out = append(out, model)
	}
	return out
}
