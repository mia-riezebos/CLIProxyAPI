package keyquota

import (
	"math"
	"slices"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Snapshot is the body of GET /v8/management/key-quota.
type Snapshot struct {
	Providers map[string]ProviderQuota `json:"providers"`
	Keys      []KeyQuota               `json:"keys"`
}

// ProviderQuota describes one provider's pool. Uncappable providers carry only a Reason.
type ProviderQuota struct {
	Cappable bool `json:"cappable"`
	// Accounts counts the accounts with a current reading, the divisor of every key's share.
	Accounts *int                  `json:"accounts,omitempty"`
	Windows  map[string]PoolWindow `json:"windows,omitempty"`
	Reason   string                `json:"reason,omitempty"`
}

// PoolWindow is a provider window's mean utilization across its accounts, in percent.
type PoolWindow struct {
	PoolUtilization float64    `json:"pool_utilization"`
	ResetsAt        *time.Time `json:"resets_at"`
}

// KeyQuota is one client key's consumption. Keys without a policy are named by their
// masked key.
type KeyQuota struct {
	Name      string                          `json:"name"`
	KeyMasked string                          `json:"key_masked"`
	HasPolicy bool                            `json:"has_policy"`
	Usage     map[string]map[string]KeyWindow `json:"usage"`
}

// KeyWindow is a key's share of a provider window, in percent of the pool. Cap is nil when
// the window is uncapped.
type KeyWindow struct {
	Consumed float64    `json:"consumed"`
	Cap      *float64   `json:"cap"`
	ResetsAt *time.Time `json:"resets_at"`
}

const uncappableReason = "no utilization signal"

// Snapshot reports every pool and every key in cfg.APIKeys. providers names the providers
// with registered credentials, so uncappable ones are listed too.
func (l *Ledger) Snapshot(cfg *config.SDKConfig, providers []string) Snapshot {
	if cfg == nil {
		cfg = &config.SDKConfig{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	out := Snapshot{Providers: map[string]ProviderQuota{}, Keys: []KeyQuota{}}
	for _, provider := range providers {
		if !isCappable(provider) {
			out.Providers[provider] = ProviderQuota{Reason: uncappableReason}
		}
	}
	var observed []string
	for _, provider := range config.CappableProviders {
		quota := ProviderQuota{Cappable: true, Accounts: new(int), Windows: map[string]PoolWindow{}}
		for _, name := range config.QuotaWindows {
			p, _ := l.poolLocked(provider, name, now)
			quota.Windows[name] = PoolWindow{PoolUtilization: round(p.Utilization), ResetsAt: timePtr(p.ResetsAt)}
			*quota.Accounts = max(*quota.Accounts, p.Accounts)
		}
		if *quota.Accounts > 0 {
			observed = append(observed, provider)
		}
		out.Providers[provider] = quota
	}
	for _, key := range cfg.APIKeys {
		policy := cfg.KeyPolicy(key)
		entry := KeyQuota{Name: config.MaskKey(key), KeyMasked: config.MaskKey(key), HasPolicy: policy != nil, Usage: map[string]map[string]KeyWindow{}}
		if policy != nil {
			entry.Name = policy.DisplayName()
		}
		for _, provider := range config.CappableProviders {
			caps, capped := QuotaCaps(policy, provider)
			if !capped && !slices.Contains(observed, provider) {
				continue
			}
			windows := map[string]KeyWindow{}
			for _, name := range config.QuotaWindows {
				u := l.usageLocked(key, provider, name, now)
				windows[name] = KeyWindow{Consumed: round(u.Consumed), Cap: caps.Cap(name), ResetsAt: timePtr(u.ResetsAt)}
			}
			entry.Usage[provider] = windows
		}
		out.Keys = append(out.Keys, entry)
	}
	return out
}

// QuotaCaps returns the policy's caps for provider and whether it sets any.
func QuotaCaps(policy *config.KeyPolicy, provider string) (config.QuotaCaps, bool) {
	if policy == nil {
		return config.QuotaCaps{}, false
	}
	caps, ok := policy.Quota[provider]
	return caps, ok
}

func round(v float64) float64 { return math.Round(v*100) / 100 }

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
