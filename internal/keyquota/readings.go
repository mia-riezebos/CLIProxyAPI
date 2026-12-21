package keyquota

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Reading is one upstream account's reported utilization of a quota window.
type Reading struct {
	Window string
	// Utilization is the percent of the window the account has used, 0–100.
	Utilization float64
	ResetsAt    time.Time
}

const (
	codexFiveHourMinutes = 5 * 60
	codexWeeklyMinutes   = 7 * 24 * 60
)

// ParseReadings extracts quota-window readings from an upstream response's headers.
// Claude reports Anthropic-Ratelimit-Unified-{5h,7d}-Utilization as a 0–1 fraction with a
// Unix reset time. Codex reports X-Codex-{Primary,Secondary}-Used-Percent with the window's
// length in minutes; the length, not the primary/secondary slot, identifies the window.
func ParseReadings(provider string, headers http.Header, now time.Time) []Reading {
	if len(headers) == 0 {
		return nil
	}
	var out []Reading
	switch provider {
	case "claude":
		for window, name := range map[string]string{config.QuotaWindow5h: "5h", config.QuotaWindowWeekly: "7d"} {
			prefix := "Anthropic-Ratelimit-Unified-" + name + "-"
			fraction, okUsed := headerFloat(headers, prefix+"Utilization")
			reset, okReset := headerFloat(headers, prefix+"Reset")
			if okUsed && okReset && fraction >= 0 && reset > 0 {
				out = append(out, Reading{Window: window, Utilization: fraction * 100, ResetsAt: time.Unix(int64(reset), 0).UTC()})
			}
		}
	case "codex":
		for _, slot := range []string{"Primary", "Secondary"} {
			prefix := "X-Codex-" + slot + "-"
			used, okUsed := headerFloat(headers, prefix+"Used-Percent")
			minutes, okMinutes := headerFloat(headers, prefix+"Window-Minutes")
			if !okUsed || !okMinutes || used < 0 {
				continue
			}
			window := ""
			switch int(minutes) {
			case codexFiveHourMinutes:
				window = config.QuotaWindow5h
			case codexWeeklyMinutes:
				window = config.QuotaWindowWeekly
			default:
				continue
			}
			var resetsAt time.Time
			if at, ok := headerFloat(headers, prefix+"Reset-At"); ok && at > 0 {
				resetsAt = time.Unix(int64(at), 0).UTC()
			} else if after, ok := headerFloat(headers, prefix+"Reset-After-Seconds"); ok && after >= 0 {
				resetsAt = now.Add(time.Duration(after) * time.Second).UTC().Truncate(time.Second)
			} else {
				continue
			}
			out = append(out, Reading{Window: window, Utilization: used, ResetsAt: resetsAt})
		}
	}
	return out
}

func headerFloat(headers http.Header, name string) (float64, bool) {
	value, err := strconv.ParseFloat(strings.TrimSpace(headers.Get(name)), 64)
	return value, err == nil
}
