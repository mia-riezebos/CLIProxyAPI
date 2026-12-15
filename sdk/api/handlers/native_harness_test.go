package handlers_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/claude"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/gemini"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers/openai"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

const (
	harnessClaudeModel = "claude-harness-test"
	harnessGeminiAlias = "gemini-4-neon"
	harnessGeminiModel = "gemini-4-neon-xhigh"
	harnessCodexModel  = "gpt-harness-test"
)

var seedNativeHarness = map[string][]string{
	"claude":      {"claude"},
	"antigravity": {"gemini"},
	"gemini-cli":  {"gemini"},
}

// harnessExecutor records which upstream models it was asked to serve.
type harnessExecutor struct {
	id     string
	mu     sync.Mutex
	models []string
}

func (e *harnessExecutor) Identifier() string { return e.id }

func (e *harnessExecutor) record(model string) []byte {
	e.mu.Lock()
	e.models = append(e.models, model)
	e.mu.Unlock()
	return []byte(`{"model":"` + model + `"}`)
}

func (e *harnessExecutor) calls() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.models)
}

func (e *harnessExecutor) Execute(_ context.Context, _ *coreauth.Auth, req coreexecutor.Request, _ coreexecutor.Options) (coreexecutor.Response, error) {
	return coreexecutor.Response{Payload: e.record(req.Model)}, nil
}

func (e *harnessExecutor) ExecuteStream(_ context.Context, _ *coreauth.Auth, req coreexecutor.Request, _ coreexecutor.Options) (*coreexecutor.StreamResult, error) {
	chunks := make(chan coreexecutor.StreamChunk, 1)
	chunks <- coreexecutor.StreamChunk{Payload: e.record(req.Model)}
	close(chunks)
	return &coreexecutor.StreamResult{Chunks: chunks}, nil
}

func (e *harnessExecutor) CountTokens(_ context.Context, _ *coreauth.Auth, req coreexecutor.Request, _ coreexecutor.Options) (coreexecutor.Response, error) {
	return coreexecutor.Response{Payload: e.record(req.Model)}, nil
}

func (e *harnessExecutor) Refresh(_ context.Context, auth *coreauth.Auth) (*coreauth.Auth, error) {
	return auth, nil
}

func (e *harnessExecutor) HttpRequest(context.Context, *coreauth.Auth, *http.Request) (*http.Response, error) {
	return nil, nil
}

// newHarnessHandler wires Claude, Antigravity (with a forked alias) and Codex credentials
// behind one handler, with routing.native-harness set to harness.
func newHarnessHandler(t *testing.T, harness map[string][]string) (*handlers.BaseAPIHandler, map[string]*harnessExecutor) {
	t.Helper()
	manager := coreauth.NewManager(nil, nil, nil)
	manager.SetConfig(&internalconfig.Config{Routing: internalconfig.RoutingConfig{NativeHarness: harness}})
	manager.SetOAuthModelAlias(map[string][]internalconfig.OAuthModelAlias{
		"antigravity": {{Name: harnessGeminiModel, Alias: harnessGeminiAlias, Fork: true}},
	})
	reg := registry.GetGlobalRegistry()
	executors := map[string]*harnessExecutor{}
	for provider, models := range map[string][]string{
		"claude":      {harnessClaudeModel},
		"antigravity": {harnessGeminiAlias, harnessGeminiModel},
		"codex":       {harnessCodexModel},
	} {
		executors[provider] = &harnessExecutor{id: provider}
		manager.RegisterExecutor(executors[provider])
		authID := "native-harness-" + provider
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
	return handlers.NewBaseAPIHandlers(&sdkconfig.SDKConfig{}, manager), executors
}

func TestNativeHarnessRoutesEachModelOnlyFromItsOwnFormat(t *testing.T) {
	for _, tc := range []struct {
		name, format, model, provider, upstream string
		allowed                                 bool
	}{
		{"claude via messages", "claude", harnessClaudeModel, "claude", harnessClaudeModel, true},
		{"claude via responses", "openai-response", harnessClaudeModel, "claude", "", false},
		{"claude via chat", "openai", harnessClaudeModel, "claude", "", false},
		{"gemini alias via gemini", "gemini", harnessGeminiAlias, "antigravity", harnessGeminiModel, true},
		{"gemini alias via responses", "openai-response", harnessGeminiAlias, "antigravity", "", false},
		{"gemini alias via chat", "openai", harnessGeminiAlias, "antigravity", "", false},
		{"gemini alias via messages", "claude", harnessGeminiAlias, "antigravity", "", false},
		{"gemini upstream name via responses", "openai-response", harnessGeminiModel, "antigravity", "", false},
		{"prefixless thinking suffix via responses", "openai-response", harnessGeminiAlias + "(high)", "antigravity", "", false},
		{"unlisted provider via responses", "openai-response", harnessCodexModel, "codex", harnessCodexModel, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, executors := newHarnessHandler(t, seedNativeHarness)
			body := []byte(`{"model":"` + tc.model + `"}`)
			_, _, errMsg := h.ExecuteWithAuthManager(context.Background(), tc.format, tc.model, body, "")
			calls := executors[tc.provider].calls()
			if tc.allowed {
				if errMsg != nil {
					t.Fatalf("error = %v, want success", errMsg.Error)
				}
				if len(calls) != 1 || !strings.HasPrefix(calls[0], tc.upstream) {
					t.Fatalf("upstream calls = %v, want one call for %s", calls, tc.upstream)
				}
				return
			}
			requireHarnessRefusal(t, errMsg, tc.model)
			for provider, executor := range executors {
				if got := executor.calls(); len(got) != 0 {
					t.Fatalf("%s served a refused request: %v", provider, got)
				}
			}
		})
	}
}

func TestNativeHarnessRefusesStreamsAndTokenCounts(t *testing.T) {
	h, executors := newHarnessHandler(t, seedNativeHarness)
	body := []byte(`{"model":"` + harnessGeminiAlias + `"}`)

	dataChan, _, errChan := h.ExecuteStreamWithAuthManager(context.Background(), "openai-response", harnessGeminiAlias, body, "")
	if dataChan != nil {
		t.Fatal("refused stream returned a data channel")
	}
	requireHarnessRefusal(t, <-errChan, harnessGeminiAlias)

	_, _, errMsg := h.ExecuteCountWithAuthManager(context.Background(), "claude", harnessGeminiAlias, body, "")
	requireHarnessRefusal(t, errMsg, harnessGeminiAlias)

	if calls := executors["antigravity"].calls(); len(calls) != 0 {
		t.Fatalf("antigravity served a refused request: %v", calls)
	}
}

func TestNativeHarnessOffMatchesUpstream(t *testing.T) {
	h, executors := newHarnessHandler(t, nil)
	for _, tc := range []struct{ format, model, provider string }{
		{"openai-response", harnessClaudeModel, "claude"},
		{"openai", harnessGeminiAlias, "antigravity"},
	} {
		if _, _, errMsg := h.ExecuteWithAuthManager(context.Background(), tc.format, tc.model, []byte(`{"model":"`+tc.model+`"}`), ""); errMsg != nil {
			t.Fatalf("%s via %s: error = %v, want success", tc.model, tc.format, errMsg.Error)
		}
		if len(executors[tc.provider].calls()) != 1 {
			t.Fatalf("%s via %s did not reach %s", tc.model, tc.format, tc.provider)
		}
	}
}

func requireHarnessRefusal(t *testing.T, errMsg *interfaces.ErrorMessage, model string) {
	t.Helper()
	if errMsg == nil {
		t.Fatal("request succeeded, want a native harness refusal")
	}
	var refusal *coreauth.NativeHarnessError
	if errMsg.StatusCode != http.StatusForbidden || !errors.As(errMsg.Error, &refusal) || !errMsg.DirectResponse {
		t.Fatalf("error = %d %v, want a direct 403 native harness refusal", errMsg.StatusCode, errMsg.Error)
	}
	if !strings.Contains(refusal.Error(), model) {
		t.Fatalf("refusal %q does not name model %q", refusal.Error(), model)
	}
}

func TestNativeHarnessRefusalIsShapedForEachEndpoint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, path string
		serve      func(*handlers.BaseAPIHandler, *gin.Context)
		model      string
		params     gin.Params
		message    string
		check      map[string]string
	}{
		{
			name: "responses", path: "/v1/responses", model: harnessGeminiAlias,
			serve:   func(h *handlers.BaseAPIHandler, c *gin.Context) { openai.NewOpenAIResponsesAPIHandler(h).Responses(c) },
			message: "error.message",
			check:   map[string]string{"error.type": "permission_error", "error.code": "native_harness_required"},
		},
		{
			name: "chat completions", path: "/v1/chat/completions", model: harnessClaudeModel,
			serve:   func(h *handlers.BaseAPIHandler, c *gin.Context) { openai.NewOpenAIAPIHandler(h).ChatCompletions(c) },
			message: "error.message",
			check:   map[string]string{"error.type": "permission_error", "error.code": "native_harness_required"},
		},
		{
			name: "messages", path: "/v1/messages", model: harnessGeminiAlias,
			serve:   func(h *handlers.BaseAPIHandler, c *gin.Context) { claude.NewClaudeCodeAPIHandler(h).ClaudeMessages(c) },
			message: "error.message",
			check:   map[string]string{"type": "error", "error.type": "permission_error"},
		},
		{
			name: "gemini", path: "/v1beta/models/" + harnessClaudeModel + ":generateContent", model: harnessClaudeModel,
			params:  gin.Params{{Key: "action", Value: "/" + harnessClaudeModel + ":generateContent"}},
			serve:   func(h *handlers.BaseAPIHandler, c *gin.Context) { gemini.NewGeminiAPIHandler(h).GeminiHandler(c) },
			message: "error.message",
			check:   map[string]string{"error.code": "403", "error.status": "PERMISSION_DENIED"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newHarnessHandler(t, seedNativeHarness)
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			body := `{"model":"` + tc.model + `","input":"hi","messages":[{"role":"user","content":"hi"}],"contents":[{"role":"user","parts":[{"text":"hi"}]}],"max_tokens":16}`
			c.Request = httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(body))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Params = tc.params
			tc.serve(h, c)

			if recorder.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403; body=%s", recorder.Code, recorder.Body.String())
			}
			got := recorder.Body.String()
			for path, want := range tc.check {
				if value := ojson.Get(got, path).String(); value != want {
					t.Errorf("%s = %q, want %q; body=%s", path, value, want, got)
				}
			}
			message := ojson.Get(got, tc.message).String()
			if !strings.Contains(message, tc.model) || !strings.Contains(message, "may only be requested from") {
				t.Errorf("message %q does not name the model and its harness", message)
			}
		})
	}
}

func TestNativeHarnessFiltersModelLists(t *testing.T) {
	gin.SetMode(gin.TestMode)
	listIDs := func(serve func(*gin.Context), path, field string) []string {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		serve(c)
		var ids []string
		for _, entry := range ojson.Get(recorder.Body.String(), path).Array() {
			ids = append(ids, strings.TrimPrefix(entry.Get(field).String(), "models/"))
		}
		return ids
	}
	for _, tc := range []struct {
		name         string
		harness      map[string][]string
		openaiWant   []string
		claudeWant   []string
		geminiWant   []string
		openaiAbsent []string
		claudeAbsent []string
		geminiAbsent []string
	}{
		{
			name: "on", harness: seedNativeHarness,
			openaiWant: []string{harnessCodexModel}, openaiAbsent: []string{harnessClaudeModel, harnessGeminiAlias, harnessGeminiModel},
			claudeWant: []string{harnessClaudeModel, harnessCodexModel}, claudeAbsent: []string{harnessGeminiAlias, harnessGeminiModel},
			geminiWant: []string{harnessGeminiAlias, harnessGeminiModel, harnessCodexModel}, geminiAbsent: []string{harnessClaudeModel},
		},
		{
			name:       "off",
			openaiWant: []string{harnessCodexModel, harnessClaudeModel, harnessGeminiAlias},
			claudeWant: []string{harnessClaudeModel, harnessGeminiAlias},
			geminiWant: []string{harnessClaudeModel, harnessGeminiAlias},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newHarnessHandler(t, tc.harness)
			// Show real IDs instead of the Claude list's claude-fable-5-dd-* disguise.
			h.Cfg.ClaudeCode.DisableCloakingModelList = true
			lists := map[string][]string{
				"openai":    listIDs(openai.NewOpenAIAPIHandler(h).OpenAIModels, "data", "id"),
				"responses": listIDs(openai.NewOpenAIResponsesAPIHandler(h).OpenAIResponsesModels, "data", "id"),
				"claude":    listIDs(claude.NewClaudeCodeAPIHandler(h).ClaudeModels, "data", "id"),
				"gemini":    listIDs(gemini.NewGeminiAPIHandler(h).GeminiModels, "models", "name"),
			}
			for list, rule := range map[string][2][]string{
				"openai":    {tc.openaiWant, tc.openaiAbsent},
				"responses": {tc.openaiWant, tc.openaiAbsent},
				"claude":    {tc.claudeWant, tc.claudeAbsent},
				"gemini":    {tc.geminiWant, tc.geminiAbsent},
			} {
				for _, id := range rule[0] {
					if !slices.Contains(lists[list], id) {
						t.Errorf("%s list is missing %s: %v", list, id, lists[list])
					}
				}
				for _, id := range rule[1] {
					if slices.Contains(lists[list], id) {
						t.Errorf("%s list advertises %s", list, id)
					}
				}
			}
		})
	}
}
