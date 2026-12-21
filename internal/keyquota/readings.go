package keyquota

import (
	"strconv"
	"strings"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Antigravity meters Gemini models and Claude/GPT models as separate pools.
const (
	PoolAntigravityGemini    = "antigravity/gemini"
	PoolAntigravityClaudeGPT = "antigravity/claude-gpt"
)

// PoolFor returns the quota pool a request for model on provider draws from.
func PoolFor(provider, model string) string {
	if provider != "antigravity" {
		return provider
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "gemini") {
		return PoolAntigravityGemini
	}
	return PoolAntigravityClaudeGPT
}

// windowForSeconds names a window by its length.
func windowForSeconds(seconds int64) string {
	switch seconds {
	case 5 * 60 * 60:
		return config.QuotaWindow5h
	case 24 * 60 * 60:
		return config.QuotaWindowDaily
	case 7 * 24 * 60 * 60:
		return config.QuotaWindowWeekly
	}
	return ""
}

// ParseClaudeUsage reads GET https://api.anthropic.com/api/oauth/usage: five_hour and
// seven_day each carry utilization in percent and an RFC 3339 resets_at.
func ParseClaudeUsage(body []byte) []Reading {
	doc := ojson.ParseBytes(body)
	var out []Reading
	for field, name := range map[string]string{"five_hour": config.QuotaWindow5h, "seven_day": config.QuotaWindowWeekly} {
		w := doc.Get(field)
		used, reset := w.Get("utilization"), parseTime(w.Get("resets_at").String())
		if used.Type == ojson.Number && !reset.IsZero() {
			out = append(out, Reading{Pool: "claude", Window: name, Utilization: used.Float(), ResetsAt: reset})
		}
	}
	return out
}

// ParseCodexUsage reads GET https://chatgpt.com/backend-api/wham/usage: rate_limit's
// primary_window and secondary_window carry used_percent, limit_window_seconds and a Unix
// reset_at (or reset_after_seconds); the window length, not the slot, names the window.
func ParseCodexUsage(body []byte, now time.Time) []Reading {
	doc := ojson.ParseBytes(body)
	var out []Reading
	for _, slot := range []string{"primary_window", "secondary_window"} {
		w := doc.Get("rate_limit." + slot)
		name := windowForSeconds(w.Get("limit_window_seconds").Int())
		used := w.Get("used_percent")
		if name == "" || used.Type != ojson.Number {
			continue
		}
		var reset time.Time
		if at := w.Get("reset_at").Int(); at > 0 {
			reset = time.Unix(at, 0).UTC()
		} else if after := w.Get("reset_after_seconds"); after.Type == ojson.Number {
			reset = now.Add(time.Duration(after.Int()) * time.Second).UTC().Truncate(time.Second)
		} else {
			continue
		}
		out = append(out, Reading{Pool: "codex", Window: name, Utilization: used.Float(), ResetsAt: reset})
	}
	return out
}

// ParseAntigravityQuotaSummary reads POST v1internal:retrieveUserQuotaSummary: groups of
// models ("Gemini Models", "Claude and GPT Models"), each with buckets carrying a window,
// remainingFraction (0–1) and an RFC 3339 resetTime. A bucket with a reset but no fraction
// is exhausted: proto3 omits zero values.
func ParseAntigravityQuotaSummary(body []byte) []Reading {
	var out []Reading
	for _, group := range ojson.ParseBytes(body).Get("groups").Array() {
		pool := antigravityGroupPool(firstString(group, "displayName", "display_name"))
		if pool == "" {
			continue
		}
		for _, bucket := range group.Get("buckets").Array() {
			name := antigravityWindow(firstString(bucket, "window"), firstString(bucket, "displayName", "display_name"))
			reset := parseTime(firstString(bucket, "resetTime", "reset_time"))
			if name == "" || reset.IsZero() {
				continue
			}
			remaining := 0.0
			if fraction := firstResult(bucket, "remainingFraction", "remaining_fraction"); fraction.Exists() {
				value, err := strconv.ParseFloat(strings.TrimSpace(fraction.String()), 64)
				if err != nil || value < 0 || value > 1 {
					continue
				}
				remaining = value
			}
			out = append(out, Reading{Pool: pool, Window: name, Utilization: (1 - remaining) * 100, ResetsAt: reset})
		}
	}
	return out
}

func antigravityGroupPool(label string) string {
	label = strings.ToLower(label)
	switch {
	case strings.Contains(label, "gemini"):
		return PoolAntigravityGemini
	case strings.Contains(label, "claude"), strings.Contains(label, "gpt"):
		return PoolAntigravityClaudeGPT
	}
	return ""
}

// antigravityWindow normalises a bucket's window field, falling back to its label
// ("Weekly Limit Remaining", "5 Hour Limit").
func antigravityWindow(window, label string) string {
	for _, text := range []string{window, label} {
		text = strings.ToLower(text)
		switch {
		case text == "":
		case strings.Contains(text, "week"):
			return config.QuotaWindowWeekly
		case strings.Contains(text, "day"), strings.Contains(text, "daily"):
			return config.QuotaWindowDaily
		case strings.Contains(text, "5h"), strings.Contains(text, "5 hour"), strings.Contains(text, "5-hour"),
			strings.Contains(text, "five"):
			return config.QuotaWindow5h
		}
	}
	return ""
}

// ParseDevinSignals reads the quota signals Devin's GetUserStatus refresh stores on an
// account: daily and weekly remaining percent ("93%") and RFC 3339 reset times.
func ParseDevinSignals(signals map[string]string) []Reading {
	var out []Reading
	for _, name := range []string{config.QuotaWindowDaily, config.QuotaWindowWeekly} {
		remaining, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(signals[name+"_quota_remaining_percent"]), "%"), 64)
		reset := parseTime(signals[name+"_quota_reset_at"])
		if err != nil || remaining < 0 || remaining > 100 || reset.IsZero() {
			continue
		}
		out = append(out, Reading{Pool: "devin", Window: name, Utilization: 100 - remaining, ResetsAt: reset})
	}
	return out
}

func parseTime(raw string) time.Time {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(raw))
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

func firstResult(object ojson.Result, paths ...string) ojson.Result {
	for _, path := range paths {
		if value := object.Get(path); value.Exists() {
			return value
		}
	}
	return ojson.Result{}
}

func firstString(object ojson.Result, paths ...string) string {
	return strings.TrimSpace(firstResult(object, paths...).String())
}
