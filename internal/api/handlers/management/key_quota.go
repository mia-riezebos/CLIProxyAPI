package management

import (
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/keyquota"
)

// GetKeyQuota reports each provider's pooled utilization and each client key's share of
// it, against the caps in access.key-policies.
func (h *Handler) GetKeyQuota(c *gin.Context) {
	h.mu.Lock()
	cfg, manager := h.cfg, h.authManager
	h.mu.Unlock()
	var providers []string
	if manager != nil {
		for _, auth := range manager.List() {
			if provider := strings.ToLower(strings.TrimSpace(auth.Provider)); provider != "" && !slices.Contains(providers, provider) {
				providers = append(providers, provider)
			}
		}
	}
	var sdkCfg *config.SDKConfig
	if cfg != nil {
		sdkCfg = &cfg.SDKConfig
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, keyquota.Default().Snapshot(sdkCfg, providers))
}
