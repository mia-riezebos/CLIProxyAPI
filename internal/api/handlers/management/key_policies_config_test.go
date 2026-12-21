package management

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func newKeyPolicyConfigRouter(t *testing.T) (*gin.Engine, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	path := filepath.Join(t.TempDir(), "config.yaml")
	seed := "config-version: 8\nserver: {port: 8317}\naccess:\n  api-keys: [sk-friend-f3a9, sk-mia-0001]\n"
	if err := os.WriteFile(path, []byte(seed), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{cfg: cfg, configFilePath: path}
	router := gin.New()
	router.Handle(http.MethodGet, "/v8/management/config/*path", h.ConfigV8)
	router.Handle(http.MethodPut, "/v8/management/config/*path", h.ConfigV8)
	return router, path
}

func serveKeyPolicies(router *gin.Engine, method, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, "/v8/management/config/access/key-policies", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	return rec
}

func TestConfigV8KeyPoliciesRoundTrip(t *testing.T) {
	router, path := newKeyPolicyConfigRouter(t)
	body := `[{"key":"sk-friend-f3a9","name":"spacedouut","providers":["codex"],"models":["gpt-6.2-*"],"daybreak":true,"quota":{"codex":{"5h":50,"weekly":20},"claude":{"weekly":10},"antigravity/gemini":{"weekly":30},"devin":{"daily":50}}}]`
	if rec := serveKeyPolicies(router, http.MethodPut, body); rec.Code != http.StatusOK {
		t.Fatalf("PUT key-policies: status=%d body=%s", rec.Code, rec.Body.String())
	}

	saved, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	policy := saved.KeyPolicy("sk-friend-f3a9")
	if policy == nil || policy.Name != "spacedouut" || !policy.AllowsModel("gpt-6.2-sol") || policy.AllowsModel("claude-opus-5-5") || !policy.AllowsProvider("codex") || policy.AllowsProvider("claude") || !policy.Daybreak {
		t.Fatalf("saved policy = %+v", policy)
	}
	if caps := policy.Quota["codex"]; caps.FiveHour == nil || *caps.FiveHour != 50 || caps.Weekly == nil || *caps.Weekly != 20 {
		t.Fatalf("saved codex caps = %+v", caps)
	}
	if caps := policy.Quota["claude"]; caps.FiveHour != nil || caps.Weekly == nil || *caps.Weekly != 10 {
		t.Fatalf("saved claude caps = %+v", caps)
	}
	if caps := policy.Quota["devin"]; caps.Daily == nil || *caps.Daily != 50 {
		t.Fatalf("saved devin caps = %+v", caps)
	}
	if caps := policy.Quota["antigravity/gemini"]; caps.Weekly == nil || *caps.Weekly != 30 {
		t.Fatalf("saved antigravity/gemini caps = %+v", caps)
	}
	if saved.KeyPolicy("sk-mia-0001") != nil {
		t.Fatal("a key without a policy gained one")
	}

	rec := serveKeyPolicies(router, http.MethodGet, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET key-policies: status=%d body=%s", rec.Code, rec.Body.String())
	}
	got := rec.Body.String()
	for path, want := range map[string]string{"0.key": "sk-friend-f3a9", "0.name": "spacedouut", "0.providers.0": "codex", "0.models.0": "gpt-6.2-*", "0.quota.codex.5h": "50", "0.quota.codex.weekly": "20", "0.quota.claude.weekly": "10", "0.daybreak": "true"} {
		if value := ojson.Get(got, path).String(); value != want {
			t.Errorf("GET %s = %q, want %q; body=%s", path, value, want, got)
		}
	}
}

func TestConfigV8KeyPoliciesRejectInvalidWrites(t *testing.T) {
	for name, body := range map[string]string{
		"unknown key":       `[{"key":"sk-stranger-0000"}]`,
		"duplicate key":     `[{"key":"sk-friend-f3a9"},{"key":"sk-friend-f3a9"}]`,
		"unknown provider":  `[{"key":"sk-friend-f3a9","providers":["codx"]}]`,
		"bad glob":          `[{"key":"sk-friend-f3a9","models":["gpt-[6"]}]`,
		"cap above 100":     `[{"key":"sk-friend-f3a9","quota":{"codex":{"weekly":120}}}]`,
		"negative cap":      `[{"key":"sk-friend-f3a9","quota":{"claude":{"5h":-1}}}]`,
		"uncappable pool":   `[{"key":"sk-friend-f3a9","quota":{"kimi":{"weekly":10}}}]`,
		"ungrouped pool":    `[{"key":"sk-friend-f3a9","quota":{"antigravity":{"weekly":10}}}]`,
		"unknown window":    `[{"key":"sk-friend-f3a9","quota":{"codex":{"7d":10}}}]`,
		"daybreak no codex": `[{"key":"sk-friend-f3a9","providers":["claude"],"daybreak":true}]`,
	} {
		t.Run(name, func(t *testing.T) {
			router, path := newKeyPolicyConfigRouter(t)
			before, _ := os.ReadFile(path)
			rec := serveKeyPolicies(router, http.MethodPut, body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s, want 400", rec.Code, rec.Body.String())
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Fatalf("rejected write changed config:\n%s", after)
			}
		})
	}
}
