package keyquota

import (
	"math"
	"slices"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Snapshot is the body of GET /v8/management/key-quota.
type Snapshot struct {
	Pools map[string]PoolQuota `json:"pools"`
	Keys  []KeyQuota           `json:"keys"`
}

// PoolQuota describes one quota pool. Uncappable pools carry a Reason instead of windows.
type PoolQuota struct {
	Provider string `json:"provider"`
	Cappable bool   `json:"cappable"`
	// Accounts counts the accounts with a current reading, the divisor of every key's share.
	Accounts *int                  `json:"accounts,omitempty"`
	Windows  map[string]PoolWindow `json:"windows,omitempty"`
	Reason   string                `json:"reason,omitempty"`
}

// PoolWindow is a pool window's mean utilization across its accounts, in percent.
type PoolWindow struct {
	PoolUtilization float64    `json:"pool_utilization"`
	ResetsAt        *time.Time `json:"resets_at"`
}

// KeyQuota is one client key's consumption, keyed by pool id and window. Keys without a
// policy are named by their masked key.
type KeyQuota struct {
	Name      string                          `json:"name"`
	KeyMasked string                          `json:"key_masked"`
	HasPolicy bool                            `json:"has_policy"`
	Usage     map[string]map[string]KeyWindow `json:"usage"`
}

// KeyWindow is a key's share of a pool window, in percent of the pool. Cap is nil when the
// window is uncapped.
type KeyWindow struct {
	Consumed float64    `json:"consumed"`
	Cap      *float64   `json:"cap"`
	ResetsAt *time.Time `json:"resets_at"`
}

// UncappableReasons explains, per provider, why CPA cannot cap its quota.
var UncappableReasons = map[string]string{
	"copilot": "reports a monthly allowance, not a 5h, daily or weekly window",
}

const defaultUncappableReason = "no usage endpoint polled for this provider"

// PoolProvider returns the provider a pool id belongs to.
func PoolProvider(pool string) string {
	provider, _, _ := strings.Cut(pool, "/")
	return provider
}

// Snapshot reports every pool and every key in cfg.APIKeys. providers names the providers
// with registered credentials, so uncappable ones are listed too.
func (l *Ledger) Snapshot(cfg *config.SDKConfig, providers []string) Snapshot {
	if cfg == nil {
		cfg = &config.SDKConfig{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	out := Snapshot{Pools: map[string]PoolQuota{}, Keys: []KeyQuota{}}
	for _, provider := range providers {
		if slices.ContainsFunc(config.CappablePools, func(pool string) bool { return PoolProvider(pool) == provider }) {
			continue
		}
		reason := UncappableReasons[provider]
		if reason == "" {
			reason = defaultUncappableReason
		}
		out.Pools[provider] = PoolQuota{Provider: provider, Reason: reason}
	}
	windows := l.windowsLocked()
	var observed []string
	for _, pool := range config.CappablePools {
		quota := PoolQuota{Provider: PoolProvider(pool), Cappable: true, Accounts: new(int), Windows: map[string]PoolWindow{}}
		for _, name := range windows[pool] {
			p, _ := l.poolLocked(pool, name, now)
			quota.Windows[name] = PoolWindow{PoolUtilization: round(p.Utilization), ResetsAt: timePtr(p.ResetsAt)}
			*quota.Accounts = max(*quota.Accounts, p.Accounts)
		}
		if *quota.Accounts > 0 {
			observed = append(observed, pool)
		}
		out.Pools[pool] = quota
	}
	for _, key := range cfg.APIKeys {
		policy := cfg.KeyPolicy(key)
		entry := KeyQuota{Name: config.MaskKey(key), KeyMasked: config.MaskKey(key), HasPolicy: policy != nil, Usage: map[string]map[string]KeyWindow{}}
		var caps map[string]config.QuotaCaps
		if policy != nil {
			entry.Name = policy.DisplayName()
			caps = policy.Quota
		}
		for _, pool := range config.CappablePools {
			poolCaps, capped := caps[pool]
			if !capped && !slices.Contains(observed, pool) {
				continue
			}
			usage := map[string]KeyWindow{}
			for _, name := range config.QuotaWindows {
				if !slices.Contains(windows[pool], name) && poolCaps.Cap(name) == nil {
					continue
				}
				u := l.usageLocked(key, pool, name, now)
				usage[name] = KeyWindow{Consumed: round(u.Consumed), Cap: poolCaps.Cap(name), ResetsAt: timePtr(u.ResetsAt)}
			}
			entry.Usage[pool] = usage
		}
		out.Keys = append(out.Keys, entry)
	}
	return out
}

// windowsLocked lists, per pool, the windows any account has reported, in display order.
func (l *Ledger) windowsLocked() map[string][]string {
	out := map[string][]string{}
	for _, name := range config.QuotaWindows {
		for _, acct := range l.accounts {
			if _, ok := acct.Windows[name]; ok && !slices.Contains(out[acct.Pool], name) {
				out[acct.Pool] = append(out[acct.Pool], name)
			}
		}
	}
	return out
}

func round(v float64) float64 { return math.Round(v*100) / 100 }

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
