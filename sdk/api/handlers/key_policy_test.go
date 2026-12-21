package handlers_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/keyquota"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/openai"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

const (
	friendKey = "sk-friend-f3a9"
	miaKey    = "sk-mia-0001"
)

var policyModels = map[string][]string{
	"codex":  {"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6-astra"},
	"claude": {"claude-opus-5-5"},
}

// newKeyPolicyHandler serves policyModels from one Codex and one Claude credential, with
// routing.native-harness and the given policy for friendKey; miaKey has no policy.
func newKeyPolicyHandler(t *testing.T, policy internalconfig.KeyPolicy) (*handlers.BaseAPIHandler, map[string]*harnessExecutor) {
	t.Helper()
	policy.Key = friendKey
	sdkCfg := internalconfig.SDKConfig{APIKeys: []string{friendKey, miaKey}, KeyPolicies: []internalconfig.KeyPolicy{policy}}
	manager := coreauth.NewManager(nil, nil, nil)
	manager.SetConfig(&internalconfig.Config{SDKConfig: sdkCfg, Routing: internalconfig.RoutingConfig{NativeHarness: seedNativeHarness}})
	reg := registry.GetGlobalRegistry()
	executors := map[string]*harnessExecutor{}
	for provider, models := range policyModels {
		executors[provider] = &harnessExecutor{id: provider}
		manager.RegisterExecutor(executors[provider])
		authID := "key-policy-" + provider
		if _, err := manager.Register(context.Background(), &coreauth.Auth{ID: authID, Provider: provider, Status: coreauth.StatusActive}); err != nil {
			t.Fatal(err)
		}
		infos := make([]*registry.ModelInfo, 0, len(models))
		for _, model := range models {
			infos = append(infos, &registry.ModelInfo{ID: model, Object: "model", OwnedBy: provider})
		}
		reg.RegisterClient(authID, provider, infos)
		t.Cleanup(func() { reg.UnregisterClient(authID) })
		manager.RefreshSchedulerEntry(authID)
	}
	cfg := sdkconfig.SDKConfig(sdkCfg)
	return handlers.NewBaseAPIHandlers(&cfg, manager), executors
}

// respond sends a Responses API request as key and returns the recorded response.
func respond(h *handlers.BaseAPIHandler, key, model string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"`+model+`","input":"hi"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("userApiKey", key)
	openai.NewOpenAIResponsesAPIHandler(h).Responses(c)
	return recorder
}

func listModels(h *handlers.BaseAPIHandler, key string) []string {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set("userApiKey", key)
	openai.NewOpenAIAPIHandler(h).OpenAIModels(c)
	var ids []string
	for _, entry := range ojson.Get(recorder.Body.String(), "data").Array() {
		ids = append(ids, entry.Get("id").String())
	}
	return ids
}

func requireRefusal(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status || ojson.Get(rec.Body.String(), "error.code").String() != code {
		t.Fatalf("response = %d %s, want %d %s", rec.Code, rec.Body.String(), status, code)
	}
}

func TestKeyPolicyModelAllowlist(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h, executors := newKeyPolicyHandler(t, internalconfig.KeyPolicy{Name: "spacedouut", Models: []string{"gpt-6.2-*"}})

	refused := respond(h, friendKey, "claude-opus-5-5")
	requireRefusal(t, refused, http.StatusForbidden, coreauth.KeyPolicyModelNotAllowed)
	if message := ojson.Get(refused.Body.String(), "error.message").String(); !strings.Contains(message, "spacedouut") {
		t.Errorf("refusal %q does not name the key", message)
	}
	if rec := respond(h, friendKey, "gpt-6.2-sol"); rec.Code != http.StatusOK {
		t.Fatalf("gpt-6.2-sol: %d %s, want 200", rec.Code, rec.Body.String())
	}
	if calls := executors["claude"].calls(); len(calls) != 0 {
		t.Fatalf("claude served a refused request: %v", calls)
	}

	listed := listModels(h, friendKey)
	slices.Sort(listed)
	if want := []string{"gpt-6.2-astra", "gpt-6.2-sol"}; !slices.Equal(listed, want) {
		t.Fatalf("friend lists %v, want %v", listed, want)
	}
}

func TestKeyPolicyProviderAllowlist(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h, _ := newKeyPolicyHandler(t, internalconfig.KeyPolicy{Providers: []string{"codex"}})

	requireRefusal(t, respond(h, friendKey, "claude-opus-5-5"), http.StatusForbidden, coreauth.KeyPolicyProviderNotAllowed)
	if listed := listModels(h, friendKey); slices.Contains(listed, "claude-opus-5-5") || !slices.Contains(listed, "gpt-6-astra") {
		t.Fatalf("friend lists %v, want Codex models only", listed)
	}
}

// A model both providers serve is listed only when one provider passes both the key's
// provider allowlist and routing.native-harness for the endpoint.
func TestKeyPolicyListsOnlyModelsOneProviderCanServe(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h, _ := newKeyPolicyHandler(t, internalconfig.KeyPolicy{Providers: []string{"claude"}})
	reg := registry.GetGlobalRegistry()
	for _, provider := range []string{"claude", "codex"} {
		clientID := "key-policy-shared-" + provider
		reg.RegisterClient(clientID, provider, []*registry.ModelInfo{{ID: "shared", Object: "model", OwnedBy: provider}})
		t.Cleanup(func() { reg.UnregisterClient(clientID) })
	}

	// Claude is allowed for the key but reachable only over the Claude API; Codex is
	// reachable over OpenAI but not allowed for the key.
	if listed := listModels(h, friendKey); slices.Contains(listed, "shared") {
		t.Fatalf("friend's OpenAI list %v offers a model no permitted provider serves there", listed)
	}
}

func TestKeyPolicyQuotaRefusesUntilReset(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	reset := now.Add(3 * 24 * time.Hour)
	ledger := keyquota.New("", func() time.Time { return now })
	previous := keyquota.Default()
	keyquota.SetDefault(ledger)
	t.Cleanup(func() { keyquota.SetDefault(previous) })
	weekly := 20.0
	h, _ := newKeyPolicyHandler(t, internalconfig.KeyPolicy{Quota: map[string]internalconfig.QuotaCaps{"codex": {Weekly: &weekly}}})

	poll := func(used float64) {
		ledger.Observe("key-policy-codex", []keyquota.Reading{{Pool: "codex", Window: internalconfig.QuotaWindowWeekly, Utilization: used, ResetsAt: reset}})
	}
	poll(10)
	ledger.AddTokens("codex", "key-policy-codex", friendKey, 5000)
	poll(35) // friend used 25 points

	refused := respond(h, friendKey, "gpt-6.2-sol")
	requireRefusal(t, refused, http.StatusTooManyRequests, coreauth.KeyPolicyQuotaExceeded)
	if got, want := refused.Header().Get("Retry-After"), "259200"; got != want {
		t.Fatalf("Retry-After = %q, want %q", got, want)
	}
	if rec := respond(h, miaKey, "gpt-6.2-sol"); rec.Code != http.StatusOK {
		t.Fatalf("key without a policy: %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := respond(h, friendKey, "claude-opus-5-5"); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "native_harness_required") {
		t.Fatalf("native harness refusal changed: %d %s", rec.Code, rec.Body.String())
	}

	now = reset.Add(time.Second)
	if rec := respond(h, friendKey, "gpt-6.2-sol"); rec.Code != http.StatusOK {
		t.Fatalf("after reset: %d %s, want 200", rec.Code, rec.Body.String())
	}
}

func TestKeyWithoutPolicyIsUnrestricted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h, _ := newKeyPolicyHandler(t, internalconfig.KeyPolicy{Models: []string{"gpt-6.2-*"}, Providers: []string{"codex"}})
	if rec := respond(h, miaKey, "gpt-6-astra"); rec.Code != http.StatusOK {
		t.Fatalf("gpt-6-astra: %d %s, want 200", rec.Code, rec.Body.String())
	}
	if listed := listModels(h, miaKey); !slices.Contains(listed, "gpt-6-astra") {
		t.Fatalf("key without a policy lists %v", listed)
	}
}
