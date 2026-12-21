package management

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/keyquota"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestGetKeyQuotaReportsPoolsAndKeys(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	fiveHour, weekly := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC), time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	ledger := keyquota.New("", func() time.Time { return now })
	previous := keyquota.Default()
	keyquota.SetDefault(ledger)
	t.Cleanup(func() { keyquota.SetDefault(previous) })

	codex := func(fh, wk float64) []keyquota.Reading {
		return []keyquota.Reading{{Window: config.QuotaWindow5h, Utilization: fh, ResetsAt: fiveHour}, {Window: config.QuotaWindowWeekly, Utilization: wk, ResetsAt: weekly}}
	}
	ledger.Record("codex", "codex-a.json", "sk-friend-f3a9", 4000, codex(30, 50))
	ledger.Record("codex", "codex-a.json", "sk-mia-0001", 1000, codex(30, 50))
	ledger.Record("codex", "codex-a.json", "", 0, codex(38, 60))
	ledger.Record("codex", "codex-b.json", "", 0, codex(45, 66))

	manager := coreauth.NewManager(nil, nil, nil)
	for _, auth := range []*coreauth.Auth{{ID: "codex-a.json", Provider: "codex"}, {ID: "codex-b.json", Provider: "codex"}, {ID: "ag.json", Provider: "antigravity"}} {
		if _, err := manager.Register(context.Background(), auth); err != nil {
			t.Fatal(err)
		}
	}
	fiveHourCap, weeklyCap := 50.0, 20.0
	cfg := &config.Config{SDKConfig: config.SDKConfig{
		APIKeys: []string{"sk-friend-f3a9", "sk-mia-0001"},
		KeyPolicies: []config.KeyPolicy{{Key: "sk-friend-f3a9", Name: "spacedouut", Quota: map[string]config.QuotaCaps{
			"codex": {FiveHour: &fiveHourCap, Weekly: &weeklyCap},
		}}},
	}}
	h := &Handler{cfg: cfg, authManager: manager}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v8/management/key-quota", nil)
	h.GetKeyQuota(c)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	t.Logf("GET /v8/management/key-quota: %s", body)

	for path, want := range map[string]string{
		"providers.codex.cappable":                        "true",
		"providers.codex.accounts":                        "2",
		"providers.codex.windows.5h.pool_utilization":     "41.5",
		"providers.codex.windows.5h.resets_at":            "2026-12-22T03:00:00Z",
		"providers.codex.windows.weekly.pool_utilization": "63",
		"providers.claude.cappable":                       "true",
		"providers.claude.accounts":                       "0",
		"providers.antigravity.cappable":                  "false",
		"providers.antigravity.reason":                    "no utilization signal",
		"keys.0.name":                                     "spacedouut",
		"keys.0.key_masked":                               "sk-…f3a9",
		"keys.0.has_policy":                               "true",
		"keys.0.usage.codex.5h.consumed":                  "3.2",
		"keys.0.usage.codex.5h.cap":                       "50",
		"keys.0.usage.codex.weekly.consumed":              "4",
		"keys.0.usage.codex.weekly.cap":                   "20",
		"keys.0.usage.codex.weekly.resets_at":             "2026-12-27T00:00:00Z",
		"keys.1.name":                                     "sk-…0001",
		"keys.1.has_policy":                               "false",
		"keys.1.usage.codex.weekly.consumed":              "1",
		"keys.1.usage.codex.weekly.cap":                   "",
	} {
		if got := ojson.Get(body, path).String(); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if ojson.Get(body, "keys.1.usage.claude").Exists() {
		t.Error("usage lists claude, which has no observed accounts and no cap")
	}
}
