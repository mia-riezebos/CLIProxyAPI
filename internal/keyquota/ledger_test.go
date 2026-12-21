package keyquota

import (
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

var (
	start       = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	weeklyReset = time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	fiveHReset  = time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
)

// codexHeaders mirrors a recorded Codex response: the weekly window in the primary slot
// with an absolute reset, the 5h window in the secondary slot with a relative one.
func codexHeaders(weeklyUsed, fiveHourUsed string, now time.Time) http.Header {
	return http.Header{
		"X-Codex-Primary-Used-Percent":          {weeklyUsed},
		"X-Codex-Primary-Window-Minutes":        {"10080"},
		"X-Codex-Primary-Reset-At":              {"1798329600"}, // 2026-12-27T00:00:00Z
		"X-Codex-Secondary-Used-Percent":        {fiveHourUsed},
		"X-Codex-Secondary-Window-Minutes":      {"300"},
		"X-Codex-Secondary-Reset-After-Seconds": {secondsUntil(fiveHReset, now)},
	}
}

func secondsUntil(t, now time.Time) string {
	return strconv.FormatInt(int64(t.Sub(now).Seconds()), 10)
}

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func approx(t *testing.T, label string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
}

func pct(v float64) *float64 { return &v }

func TestParseReadingsFromRecordedHeaders(t *testing.T) {
	codex := ParseReadings("codex", codexHeaders("63", "41.5", start), start)
	want := map[string]Reading{
		config.QuotaWindowWeekly: {Window: config.QuotaWindowWeekly, Utilization: 63, ResetsAt: weeklyReset},
		config.QuotaWindow5h:     {Window: config.QuotaWindow5h, Utilization: 41.5, ResetsAt: fiveHReset},
	}
	if len(codex) != 2 {
		t.Fatalf("codex readings = %+v", codex)
	}
	for _, r := range codex {
		if r != want[r.Window] {
			t.Errorf("codex %s reading = %+v, want %+v", r.Window, r, want[r.Window])
		}
	}

	claude := ParseReadings("claude", http.Header{
		"Anthropic-Ratelimit-Unified-5h-Utilization": {"0.12"},
		"Anthropic-Ratelimit-Unified-5h-Reset":       {"1797865200"}, // 2026-12-21T15:00:00Z
		"Anthropic-Ratelimit-Unified-7d-Utilization": {"0.30"},
		"Anthropic-Ratelimit-Unified-7d-Reset":       {"1798329600"},
		"Anthropic-Ratelimit-Unified-Status":         {"allowed"},
	}, start)
	if len(claude) != 2 {
		t.Fatalf("claude readings = %+v", claude)
	}
	for _, r := range claude {
		wantUse, wantReset := 12.0, fiveHReset
		if r.Window == config.QuotaWindowWeekly {
			wantUse, wantReset = 30.0, weeklyReset
		}
		approx(t, "claude "+r.Window+" utilization", r.Utilization, wantUse)
		if !r.ResetsAt.Equal(wantReset) {
			t.Errorf("claude %s reset = %v, want %v", r.Window, r.ResetsAt, wantReset)
		}
	}

	if got := ParseReadings("antigravity", codexHeaders("63", "41.5", start), start); got != nil {
		t.Fatalf("antigravity readings = %+v, want none", got)
	}
}

func TestLedgerSplitsAWeeklyRiseByTokenShare(t *testing.T) {
	clk := &clock{now: start}
	l := New("", clk.Now)
	friend := &config.KeyPolicy{Key: "sk-friend", Quota: map[string]config.QuotaCaps{"codex": {Weekly: pct(100)}}}
	record := func(key string, tokens int64, weekly string) {
		l.Record("codex", "codex-a.json", key, tokens, ParseReadings("codex", codexHeaders(weekly, "10", clk.now), clk.now))
	}

	record("sk-friend", 3000, "40") // baseline reading; friend's tokens are pending
	record("sk-mia", 1000, "40")    // no rise yet
	record("sk-friend", 500, "46")  // +6 points across 3000 friend and 1000 mia tokens

	snap := l.Snapshot(&config.SDKConfig{APIKeys: []string{"sk-friend", "sk-mia"}, KeyPolicies: []config.KeyPolicy{*friend}}, []string{"codex"})
	weekly := func(i int) KeyWindow { return snap.Keys[i].Usage["codex"][config.QuotaWindowWeekly] }
	approx(t, "friend weekly consumed", weekly(0).Consumed, 4.5)
	approx(t, "mia weekly consumed", weekly(1).Consumed, 1.5)
	if snap.Keys[1].HasPolicy || snap.Keys[1].Name != snap.Keys[1].KeyMasked {
		t.Fatalf("key without policy = %+v", snap.Keys[1])
	}

	// A second account halves each key's share of the pool.
	l.Record("codex", "codex-b.json", "", 0, ParseReadings("codex", codexHeaders("0", "0", clk.now), clk.now))
	snap = l.Snapshot(&config.SDKConfig{APIKeys: []string{"sk-friend"}}, nil)
	approx(t, "friend weekly consumed over two accounts", snap.Keys[0].Usage["codex"][config.QuotaWindowWeekly].Consumed, 2.25)
	approx(t, "pool weekly utilization", snap.Providers["codex"].Windows[config.QuotaWindowWeekly].PoolUtilization, 23)
	if got := *snap.Providers["codex"].Accounts; got != 2 {
		t.Fatalf("codex accounts = %d, want 2", got)
	}
}

func TestLedgerZeroesConsumptionAtReset(t *testing.T) {
	clk := &clock{now: start}
	l := New("", clk.Now)
	friend := &config.KeyPolicy{Key: "sk-friend", Quota: map[string]config.QuotaCaps{"codex": {Weekly: pct(20)}}}
	l.Record("codex", "codex-a.json", "sk-friend", 1000, ParseReadings("codex", codexHeaders("10", "0", clk.now), clk.now))
	l.Record("codex", "codex-a.json", "sk-friend", 1000, ParseReadings("codex", codexHeaders("35", "0", clk.now), clk.now))

	window, resetsAt, exceeded := l.Exceeded(friend, "codex")
	if !exceeded || window != config.QuotaWindowWeekly || !resetsAt.Equal(weeklyReset) {
		t.Fatalf("Exceeded = %q %v %v, want weekly until %v", window, resetsAt, exceeded, weeklyReset)
	}

	clk.now = weeklyReset.Add(time.Second)
	if _, _, exceeded = l.Exceeded(friend, "codex"); exceeded {
		t.Fatal("still exceeded after the weekly reset")
	}
}

func TestLedgerSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), LedgerFile)
	clk := &clock{now: start}
	l := New(path, clk.Now)
	l.Record("claude", "claude-a.json", "sk-friend", 800, []Reading{{Window: config.QuotaWindowWeekly, Utilization: 30, ResetsAt: weeklyReset}})
	l.Record("claude", "claude-a.json", "sk-friend", 200, []Reading{{Window: config.QuotaWindowWeekly, Utilization: 34, ResetsAt: weeklyReset}})

	restarted := New(path, clk.Now)
	cfg := &config.SDKConfig{APIKeys: []string{"sk-friend"}}
	approx(t, "consumed after restart", restarted.Snapshot(cfg, nil).Keys[0].Usage["claude"][config.QuotaWindowWeekly].Consumed, 4)

	// Pending tokens survive too: the next rise is attributed to the 200 tokens sent before the restart.
	restarted.Record("claude", "claude-a.json", "", 0, []Reading{{Window: config.QuotaWindowWeekly, Utilization: 35, ResetsAt: weeklyReset}})
	approx(t, "consumed after a post-restart rise", restarted.Snapshot(cfg, nil).Keys[0].Usage["claude"][config.QuotaWindowWeekly].Consumed, 5)
}
