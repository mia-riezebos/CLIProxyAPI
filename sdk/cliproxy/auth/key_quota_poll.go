package auth

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/MoeForge/moego/json"
	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/keyquota"
	log "github.com/sirupsen/logrus"
)

const keyQuotaPollTimeout = 30 * time.Second

// quotaSource reads one account's quota windows from its provider's usage endpoint.
type quotaSource func(ctx context.Context, m *Manager, auth *Auth, now time.Time) ([]keyquota.Reading, error)

// quotaSources are the providers whose pools can be capped (internalconfig.CappablePools).
var quotaSources = map[string]quotaSource{
	"antigravity": pollAntigravityQuota,
	"claude":      pollClaudeQuota,
	"codex":       pollCodexQuota,
	"devin":       pollDevinQuota,
}

// antigravityQuotaURLs are tried in order, like the management panel: daily hosts can
// answer with a partial Claude/GPT-only summary, so polling continues until a Gemini
// pool appears.
var antigravityQuotaURLs = []string{
	"https://daily-cloudcode-pa.googleapis.com/v1internal:retrieveUserQuotaSummary",
	"https://daily-cloudcode-pa.sandbox.googleapis.com/v1internal:retrieveUserQuotaSummary",
	"https://cloudcode-pa.googleapis.com/v1internal:retrieveUserQuotaSummary",
}

// StartKeyQuotaPolling polls every account's usage endpoint each access.quota-poll-interval
// until ctx ends, attributing utilization to client keys. It polls even before any cap
// exists: the management panel offers cap inputs only for pool windows it has seen reported.
// Each round also refreshes every Codex account's access programs (Daybreak).
func (m *Manager) StartKeyQuotaPolling(ctx context.Context) {
	go func() {
		for {
			m.pollKeyQuota(ctx)
			m.pollCodexAccessPrograms(ctx)
			interval := internalconfig.DefaultQuotaPollInterval
			if cfg := m.runtimeConfigSnapshot(); cfg != nil {
				interval = cfg.QuotaPoll()
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(interval):
			}
		}
	}()
}

// pollKeyQuota polls each account once, then saves the ledger.
func (m *Manager) pollKeyQuota(ctx context.Context) {
	ledger := keyquota.Default()
	for _, auth := range m.List() {
		source := quotaSources[auth.Provider]
		if source == nil || auth.Disabled || auth.AuthKind() == AuthKindAPIKey {
			continue
		}
		pollCtx, cancel := context.WithTimeout(ctx, keyQuotaPollTimeout)
		readings, err := source(pollCtx, m, auth, ledger.Now())
		cancel()
		if err != nil {
			log.Debugf("key quota: poll %s %s: %v", auth.Provider, auth.ID, err)
			continue
		}
		ledger.Observe(auth.ID, readings)
	}
	if err := ledger.Save(); err != nil {
		log.Warnf("key quota: save ledger: %v", err)
	}
}

// pollJSON sends one request with the account's credentials and returns a 2xx body of at
// most 1 MiB.
func (m *Manager) pollJSON(ctx context.Context, auth *Auth, method, url string, body []byte, headers map[string]string) ([]byte, error) {
	return m.pollJSONLimit(ctx, auth, method, url, body, headers, 1<<20)
}

// pollJSONLimit is pollJSON with a body limit of limit bytes.
func (m *Manager) pollJSONLimit(ctx context.Context, auth *Auth, method, url string, body []byte, headers map[string]string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := m.HttpRequest(ctx, auth, req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s %s returned HTTP %d", method, url, resp.StatusCode)
	}
	return raw, nil
}

func pollClaudeQuota(ctx context.Context, m *Manager, auth *Auth, _ time.Time) ([]keyquota.Reading, error) {
	body, err := m.pollJSON(ctx, auth, http.MethodGet, "https://api.anthropic.com/api/oauth/usage", nil, map[string]string{
		"Accept": "application/json", "Content-Type": "application/json", "anthropic-beta": "oauth-2025-04-20",
	})
	if err != nil {
		return nil, err
	}
	return keyquota.ParseClaudeUsage(body), nil
}

func pollCodexQuota(ctx context.Context, m *Manager, auth *Auth, now time.Time) ([]keyquota.Reading, error) {
	headers := map[string]string{"Accept": "application/json", "Content-Type": "application/json"}
	if accountID, _ := auth.Metadata["account_id"].(string); accountID != "" {
		headers["Chatgpt-Account-Id"] = accountID
	}
	body, err := m.pollJSON(ctx, auth, http.MethodGet, codexQuotaBaseURL+"/usage", nil, headers)
	if err != nil {
		return nil, err
	}
	return keyquota.ParseCodexUsage(body, now), nil
}

func pollAntigravityQuota(ctx context.Context, m *Manager, auth *Auth, _ time.Time) ([]keyquota.Reading, error) {
	projectID, _ := auth.Metadata["project_id"].(string)
	if projectID == "" {
		return nil, fmt.Errorf("antigravity account has no project_id")
	}
	payload, _ := json.Marshal(map[string]string{"project": projectID})
	var readings []keyquota.Reading
	var lastErr error
	for _, url := range antigravityQuotaURLs {
		body, err := m.pollJSON(ctx, auth, http.MethodPost, url, payload, map[string]string{"Content-Type": "application/json"})
		if err != nil {
			lastErr = err
			continue
		}
		readings = mergeReadings(readings, keyquota.ParseAntigravityQuotaSummary(body))
		if hasPool(readings, keyquota.PoolAntigravityGemini) {
			break
		}
	}
	if len(readings) == 0 {
		return nil, lastErr
	}
	return readings, nil
}

// pollDevinQuota reuses the Devin executor's refresh, which calls GetUserStatus and returns
// the account's daily and weekly quota as signals. The refreshed copy is discarded.
func pollDevinQuota(ctx context.Context, m *Manager, auth *Auth, _ time.Time) ([]keyquota.Reading, error) {
	executor := m.executorFor("devin")
	if executor == nil {
		return nil, fmt.Errorf("devin executor not registered")
	}
	refreshed, err := executor.Refresh(ctx, auth.Clone())
	if err != nil {
		return nil, err
	}
	return keyquota.ParseDevinSignals(refreshed.Quota.Signals), nil
}

// mergeReadings adds readings for pool windows not already present.
func mergeReadings(dst, src []keyquota.Reading) []keyquota.Reading {
	for _, r := range src {
		if !slices.ContainsFunc(dst, func(existing keyquota.Reading) bool { return existing.Pool == r.Pool && existing.Window == r.Window }) {
			dst = append(dst, r)
		}
	}
	return dst
}

func hasPool(readings []keyquota.Reading, pool string) bool {
	return slices.ContainsFunc(readings, func(r keyquota.Reading) bool { return r.Pool == pool })
}
