package auth

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/keyquota"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// quotaFixtureExecutor answers usage polls from fixtures instead of the upstream.
type quotaFixtureExecutor struct {
	id      string
	body    func() string            // HttpRequest response body
	signals func() map[string]string // Refresh quota signals
	urls    []string
}

func (e *quotaFixtureExecutor) Identifier() string { return e.id }
func (e *quotaFixtureExecutor) Execute(context.Context, *Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	return cliproxyexecutor.Response{}, nil
}
func (e *quotaFixtureExecutor) ExecuteStream(context.Context, *Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	return nil, nil
}
func (e *quotaFixtureExecutor) CountTokens(context.Context, *Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	return cliproxyexecutor.Response{}, nil
}
func (e *quotaFixtureExecutor) Refresh(_ context.Context, auth *Auth) (*Auth, error) {
	auth.Quota.Signals = e.signals()
	return auth, nil
}
func (e *quotaFixtureExecutor) HttpRequest(_ context.Context, _ *Auth, req *http.Request) (*http.Response, error) {
	e.urls = append(e.urls, req.URL.String())
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(e.body()))}, nil
}

func TestKeyQuotaPollAttributesAntigravityGroupsAndDevinDaily(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	ledger := keyquota.New("", func() time.Time { return now })
	previous := keyquota.Default()
	keyquota.SetDefault(ledger)
	t.Cleanup(func() { keyquota.SetDefault(previous) })

	geminiRemaining, devinRemaining := "0.9", "95%"
	antigravity := &quotaFixtureExecutor{id: "antigravity", body: func() string {
		return `{"groups":[
			{"displayName":"Gemini Models","buckets":[{"window":"weekly","remainingFraction":` + geminiRemaining + `,"resetTime":"2026-12-27T00:00:00Z"}]},
			{"displayName":"Claude and GPT Models","buckets":[{"window":"weekly","remainingFraction":0.5,"resetTime":"2026-12-27T00:00:00Z"}]}]}`
	}}
	devin := &quotaFixtureExecutor{id: "devin", signals: func() map[string]string {
		return map[string]string{"daily_quota_remaining_percent": devinRemaining, "daily_quota_reset_at": "2026-12-22T00:00:00Z"}
	}}
	weeklyCap, dailyCap := 30.0, 50.0
	m := NewManager(nil, nil, nil)
	m.SetConfig(&internalconfig.Config{SDKConfig: internalconfig.SDKConfig{
		APIKeys: []string{"sk-friend"},
		KeyPolicies: []internalconfig.KeyPolicy{{Key: "sk-friend", Quota: map[string]internalconfig.QuotaCaps{
			keyquota.PoolAntigravityGemini: {Weekly: &weeklyCap},
			"devin":                        {Daily: &dailyCap},
		}}},
	}})
	m.RegisterExecutor(antigravity)
	m.RegisterExecutor(devin)
	for _, auth := range []*Auth{
		{ID: "ag.json", Provider: "antigravity", Status: StatusActive, Metadata: map[string]any{"project_id": "proj-1"}},
		{ID: "devin.json", Provider: "devin", Status: StatusActive},
	} {
		if _, err := m.Register(context.Background(), auth); err != nil {
			t.Fatal(err)
		}
	}

	m.pollKeyQuota(context.Background()) // baseline
	if len(antigravity.urls) != 1 || !strings.Contains(antigravity.urls[0], "retrieveUserQuotaSummary") {
		t.Fatalf("antigravity polled %v, want one summary call that already includes Gemini", antigravity.urls)
	}
	ledger.AddTokens(keyquota.PoolFor("antigravity", "gemini-3-pro-high"), "ag.json", "sk-friend", 1000)
	ledger.AddTokens(keyquota.PoolFor("antigravity", "claude-sonnet-4-5"), "ag.json", "sk-friend", 1000)
	ledger.AddTokens("devin", "devin.json", "sk-friend", 1000)
	geminiRemaining, devinRemaining = "0.55", "40%"
	m.pollKeyQuota(context.Background())

	snap := ledger.Snapshot(&m.runtimeConfigSnapshot().SDKConfig, nil)
	usage := snap.Keys[0].Usage
	if got := usage[keyquota.PoolAntigravityGemini]["weekly"].Consumed; got != 35 {
		t.Fatalf("antigravity/gemini weekly consumed = %v, want 35", got)
	}
	if got := usage[keyquota.PoolAntigravityClaudeGPT]["weekly"].Consumed; got != 0 {
		t.Fatalf("antigravity/claude-gpt weekly consumed = %v, want 0 (its utilization did not rise)", got)
	}
	if got := usage["devin"]["daily"].Consumed; got != 55 {
		t.Fatalf("devin daily consumed = %v, want 55", got)
	}

	policy := &m.runtimeConfigSnapshot().KeyPolicies[0]
	if _, err := m.restrictProvidersToKeyQuota(policy, []string{"antigravity"}, "gemini-3-pro-high", "openai"); err == nil {
		t.Fatal("a Gemini model was routed past its exceeded antigravity/gemini cap")
	}
	if allowed, err := m.restrictProvidersToKeyQuota(policy, []string{"antigravity"}, "claude-sonnet-4-5", "openai"); err != nil || len(allowed) != 1 {
		t.Fatalf("a Claude model on Antigravity = %v %v, want routed: its pool is uncapped", allowed, err)
	}

	// An alias is charged to its upstream model's pool, as its usage records are.
	m.SetOAuthModelAlias(map[string][]internalconfig.OAuthModelAlias{"antigravity": {{Name: "gemini-3-pro-high", Alias: "fast"}}})
	if _, err := m.restrictProvidersToKeyQuota(policy, []string{"antigravity"}, "fast", "openai"); err == nil {
		t.Fatal("an alias for a Gemini model was routed past its exceeded antigravity/gemini cap")
	}
}

func TestKeyQuotaPollRunsBeforeAnyCap(t *testing.T) {
	antigravity := &quotaFixtureExecutor{id: "antigravity", body: func() string { return `{}` }}
	m := NewManager(nil, nil, nil)
	m.SetConfig(&internalconfig.Config{SDKConfig: internalconfig.SDKConfig{APIKeys: []string{"sk-friend"}}})
	m.RegisterExecutor(antigravity)
	if _, err := m.Register(context.Background(), &Auth{ID: "ag.json", Provider: "antigravity", Status: StatusActive, Metadata: map[string]any{"project_id": "p"}}); err != nil {
		t.Fatal(err)
	}
	m.pollKeyQuota(context.Background())
	if len(antigravity.urls) == 0 {
		t.Fatal("no usage endpoint polled without caps; the panel needs reported windows to offer cap inputs")
	}
}
