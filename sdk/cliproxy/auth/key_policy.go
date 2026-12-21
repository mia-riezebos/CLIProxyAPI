package auth

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/MoeForge/moego/json"
	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/keyquota"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// Key policy refusal codes, reported in OpenAI-format error bodies.
const (
	KeyPolicyModelNotAllowed    = "model_not_allowed"
	KeyPolicyProviderNotAllowed = "provider_not_allowed"
	KeyPolicyQuotaExceeded      = "key_quota_exceeded"
	KeyPolicyDaybreakNotAllowed = "daybreak_not_allowed"
	// DaybreakRequiresCodex refuses a Daybreak request from any client but Codex.
	DaybreakRequiresCodex = "daybreak_requires_codex"
)

// keyPolicy returns the access.key-policies entry for the request's client key, or nil.
func (m *Manager) keyPolicy(ctx context.Context) *internalconfig.KeyPolicy {
	cfg := m.runtimeConfigSnapshot()
	if cfg == nil || len(cfg.KeyPolicies) == 0 {
		return nil
	}
	return cfg.KeyPolicy(coreusage.APIKeyFromContext(ctx))
}

// restrictProvidersToKeyPolicy refuses a model outside the key's allowlist and drops
// providers the key may not use. It refuses the request when no provider remains.
func restrictProvidersToKeyPolicy(policy *internalconfig.KeyPolicy, providers []string, model, format string) ([]string, error) {
	if policy == nil {
		return providers, nil
	}
	if !policy.AllowsModel(model) {
		return nil, &KeyPolicyError{Code: KeyPolicyModelNotAllowed, Format: format, status: http.StatusForbidden,
			message: fmt.Sprintf("API key %s may not use model %q", policy.DisplayName(), model)}
	}
	allowed := make([]string, 0, len(providers))
	for _, provider := range providers {
		if policy.AllowsProvider(provider) {
			allowed = append(allowed, provider)
		}
	}
	if len(allowed) == 0 && len(providers) > 0 {
		return nil, &KeyPolicyError{Code: KeyPolicyProviderNotAllowed, Format: format, status: http.StatusForbidden,
			message: fmt.Sprintf("API key %s may not use model %q: it is served only by %s", policy.DisplayName(), model, strings.Join(providers, ", "))}
	}
	return allowed, nil
}

// restrictProvidersToKeyQuota drops providers whose pool for model the key has used up to
// its cap. When every provider is dropped the request is refused until the first window
// resets.
func (m *Manager) restrictProvidersToKeyQuota(policy *internalconfig.KeyPolicy, providers []string, model, format string) ([]string, error) {
	if policy == nil || len(policy.Quota) == 0 {
		return providers, nil
	}
	ledger := keyquota.Default()
	allowed := make([]string, 0, len(providers))
	var refusal *KeyPolicyError
	for _, provider := range providers {
		pool := keyquota.PoolFor(provider, m.upstreamModel(provider, model))
		window, resetsAt, exceeded := ledger.Exceeded(policy, pool)
		if !exceeded {
			allowed = append(allowed, provider)
			continue
		}
		if refusal == nil || (!resetsAt.IsZero() && (refusal.ResetsAt.IsZero() || resetsAt.Before(refusal.ResetsAt))) {
			refusal = &KeyPolicyError{Code: KeyPolicyQuotaExceeded, Format: format, status: http.StatusTooManyRequests,
				ResetsAt: resetsAt, now: ledger.Now(),
				message: fmt.Sprintf("API key %s has used its %s share of the %s quota", policy.DisplayName(), window, pool)}
		}
	}
	if len(allowed) == 0 && refusal != nil {
		return nil, refusal
	}
	return allowed, nil
}

// upstreamModel resolves a configured OAuth model alias to the model the provider runs.
// Usage records carry the upstream model, so the quota gate must pick its pool the same way.
func (m *Manager) upstreamModel(provider, model string) string {
	channel := OAuthModelAliasChannel(provider, "")
	if resolved := resolveUpstreamModelFromAliasTable(m, &Auth{Provider: provider}, model, channel).UpstreamModel; resolved != "" {
		return resolved
	}
	return model
}

// KeyPolicyError refuses a request under the client key's access.key-policies entry. It is
// written to the client verbatim, shaped like a native harness refusal for the endpoint.
type KeyPolicyError struct {
	Code   string
	Format string
	// ResetsAt is when a quota refusal lifts; zero when unknown or not a quota refusal.
	ResetsAt time.Time
	status   int
	message  string
	now      time.Time
}

func (e *KeyPolicyError) Error() string { return e.message }

// StatusCode reports 403 for allowlist refusals and 429 for quota refusals.
func (e *KeyPolicyError) StatusCode() int { return e.status }

// DirectResponse makes handlers write ResponseBody unchanged.
func (e *KeyPolicyError) DirectResponse() bool { return true }

// Headers carries Retry-After, in seconds until the window resets, on quota refusals.
func (e *KeyPolicyError) Headers() http.Header {
	if e.ResetsAt.IsZero() {
		return nil
	}
	seconds := max(1, int64(math.Ceil(e.ResetsAt.Sub(e.now).Seconds())))
	return http.Header{"Retry-After": []string{strconv.FormatInt(seconds, 10)}}
}

// ResponseBody renders the refusal in the inbound endpoint's error shape.
func (e *KeyPolicyError) ResponseBody() []byte {
	return refusalBody(e.Format, e.status, e.Code, e.message)
}

// refusalBody renders a local routing refusal in the inbound endpoint's error shape:
// a Claude error, a Gemini status error, or an OpenAI error carrying code.
func refusalBody(format string, status int, code, message string) []byte {
	claudeType, geminiStatus, openAIType := "permission_error", "PERMISSION_DENIED", "permission_error"
	if status == http.StatusTooManyRequests {
		claudeType, geminiStatus, openAIType = "rate_limit_error", "RESOURCE_EXHAUSTED", "rate_limit_error"
	}
	var body any
	switch strings.ToLower(format) {
	case "claude":
		body = map[string]any{"type": "error", "error": map[string]any{"type": claudeType, "message": message}}
	case "gemini", "interactions":
		body = map[string]any{"error": map[string]any{"code": status, "message": message, "status": geminiStatus}}
	default:
		body = map[string]any{"error": map[string]any{"message": message, "type": openAIType, "code": code}}
	}
	out, _ := json.Marshal(body)
	return out
}
