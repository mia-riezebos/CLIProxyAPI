package config

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// Quota windows, normalised across providers (Claude's 7d window is Weekly).
const (
	QuotaWindow5h     = "5h"
	QuotaWindowWeekly = "weekly"
)

// QuotaWindows lists every quota window in display order.
var QuotaWindows = []string{QuotaWindow5h, QuotaWindowWeekly}

// CappableProviders are the providers whose responses report subscription utilization,
// so a key's share of their pool can be measured and capped.
var CappableProviders = []string{"claude", "codex"}

// KeyPolicy limits one client API key (an access.api-keys entry). Keys without a policy
// are unrestricted.
type KeyPolicy struct {
	// Key is the client API key the policy applies to.
	Key string `yaml:"key" json:"key"`
	// Name labels the key in the management panel and in refusals.
	Name string `yaml:"name,omitempty" json:"name,omitempty"`
	// Providers are the upstream providers the key may be routed to. Absent or empty allows
	// every provider.
	Providers []string `yaml:"providers,omitempty" json:"providers,omitempty"`
	// Models are glob patterns (path.Match syntax) of the models the key may request.
	// Absent or empty allows every model.
	Models []string `yaml:"models,omitempty" json:"models,omitempty"`
	// Quota caps the key's share of each provider's pooled subscription, in percent.
	Quota map[string]QuotaCaps `yaml:"quota,omitempty" json:"quota,omitempty"`
}

// QuotaCaps holds a key's caps for one provider's quota windows, in percent of the pool.
// A nil cap leaves that window uncapped.
type QuotaCaps struct {
	FiveHour *float64 `yaml:"5h,omitempty" json:"5h,omitempty"`
	Weekly   *float64 `yaml:"weekly,omitempty" json:"weekly,omitempty"`
}

// Cap returns the cap for window, or nil when the window is uncapped.
func (q QuotaCaps) Cap(window string) *float64 {
	switch window {
	case QuotaWindow5h:
		return q.FiveHour
	case QuotaWindowWeekly:
		return q.Weekly
	}
	return nil
}

// KeyPolicy returns the policy for the client API key, or nil when it has none.
func (c *SDKConfig) KeyPolicy(key string) *KeyPolicy {
	if c == nil || key == "" {
		return nil
	}
	for i := range c.KeyPolicies {
		if c.KeyPolicies[i].Key == key {
			return &c.KeyPolicies[i]
		}
	}
	return nil
}

// AllowsModel reports whether the policy lets its key request model. Matching ignores case.
func (p *KeyPolicy) AllowsModel(model string) bool {
	if p == nil || len(p.Models) == 0 {
		return true
	}
	model = strings.ToLower(strings.TrimSpace(model))
	for _, pattern := range p.Models {
		if ok, _ := path.Match(strings.ToLower(strings.TrimSpace(pattern)), model); ok {
			return true
		}
	}
	return false
}

// AllowsProvider reports whether the policy lets its key be routed to provider.
func (p *KeyPolicy) AllowsProvider(provider string) bool {
	if p == nil || len(p.Providers) == 0 {
		return true
	}
	provider = strings.ToLower(strings.TrimSpace(provider))
	return slices.ContainsFunc(p.Providers, func(allowed string) bool {
		return strings.ToLower(strings.TrimSpace(allowed)) == provider
	})
}

// builtinProviders are the provider identifiers of CPA's own executors. OpenAI-compatible
// providers add "openai-compatible-<name>" for each openai-compatibility entry.
var builtinProviders = []string{
	"aistudio", "antigravity", "claude", "codex", "devin", "gemini", "gemini-cli",
	"gemini-interactions", "kimi", "kimi-ai", "meta", "vertex", "xai",
}

// knownProvider reports whether provider names a built-in or configured OpenAI-compatible
// provider.
func (cfg *Config) knownProvider(provider string) bool {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if slices.Contains(builtinProviders, provider) {
		return true
	}
	return slices.ContainsFunc(cfg.OpenAICompatibility, func(compat OpenAICompatibility) bool {
		name := strings.ToLower(strings.TrimSpace(compat.Name))
		return name != "" && (provider == name || provider == "openai-compatible-"+name)
	})
}

// DisplayName is the policy's name, or the masked key when it has none.
func (p *KeyPolicy) DisplayName() string {
	if p.Name != "" {
		return p.Name
	}
	return MaskKey(p.Key)
}

// MaskKey shortens a client API key to its prefix and last four characters, e.g. "sk-…f3a9".
func MaskKey(key string) string {
	const tail = 4
	if len(key) <= tail {
		return "…"
	}
	prefix := ""
	if i := strings.Index(key, "-"); i >= 0 && i < len(key)-tail {
		prefix = key[:i+1]
	}
	return prefix + "…" + key[len(key)-tail:]
}

// validateKeyPolicies rejects policies for unknown keys, duplicate keys, unknown providers,
// malformed model globs, caps for providers that cannot be capped, and caps outside 0–100.
func (c *Config) validateKeyPolicies() error {
	seen := make(map[string]bool, len(c.KeyPolicies))
	for _, policy := range c.KeyPolicies {
		label := policy.DisplayName()
		if !slices.Contains(c.APIKeys, policy.Key) {
			return fmt.Errorf("access.key-policies: key %s is not in access.api-keys", label)
		}
		if seen[policy.Key] {
			return fmt.Errorf("access.key-policies: key %s has more than one policy", label)
		}
		seen[policy.Key] = true
		for _, provider := range policy.Providers {
			if !c.knownProvider(provider) {
				return fmt.Errorf("access.key-policies: %s: unknown provider %q", label, provider)
			}
		}
		for _, pattern := range policy.Models {
			if _, err := path.Match(pattern, ""); err != nil || strings.TrimSpace(pattern) == "" {
				return fmt.Errorf("access.key-policies: %s: invalid model pattern %q", label, pattern)
			}
		}
		for provider, caps := range policy.Quota {
			if !slices.Contains(CappableProviders, provider) {
				return fmt.Errorf("access.key-policies: %s: provider %q cannot be capped (cappable: %s)", label, provider, strings.Join(CappableProviders, ", "))
			}
			for _, window := range QuotaWindows {
				if limit := caps.Cap(window); limit != nil && (*limit < 0 || *limit > 100) {
					return fmt.Errorf("access.key-policies: %s: %s %s cap %v is outside 0-100", label, provider, window, *limit)
				}
			}
		}
	}
	return nil
}
