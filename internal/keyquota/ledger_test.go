package keyquota

import (
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

var (
	start       = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	weeklyReset = time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	fiveHReset  = time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func approx(t *testing.T, label string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
}

func pct(v float64) *float64 { return &v }

func readingsByPoolWindow(readings []Reading) map[string]Reading {
	out := map[string]Reading{}
	for _, r := range readings {
		out[r.Pool+" "+r.Window] = r
	}
	return out
}

func requireReading(t *testing.T, got map[string]Reading, pool, window string, used float64, reset time.Time) {
	t.Helper()
	r, ok := got[pool+" "+window]
	if !ok {
		t.Fatalf("no %s %s reading in %v", pool, window, got)
	}
	approx(t, pool+" "+window+" utilization", r.Utilization, used)
	if !r.ResetsAt.Equal(reset) {
		t.Fatalf("%s %s reset = %v, want %v", pool, window, r.ResetsAt, reset)
	}
}

func TestParseAntigravityQuotaSummaryGroupsModels(t *testing.T) {
	fixture := []byte(`{"groups":[
		{"displayName":"Gemini Models","description":"Models within this group: Gemini 3 Pro, Gemini 3 Flash","buckets":[
			{"bucketId":"gemini-5h","window":"5h","displayName":"Five Hour Limit Remaining","remainingFraction":0.75,"resetTime":"2026-12-21T15:00:00Z"},
			{"bucketId":"gemini-weekly","displayName":"Weekly Limit Remaining","remainingFraction":0.4,"resetTime":"2026-12-27T00:00:00Z"}]},
		{"displayName":"Claude and GPT Models","buckets":[
			{"bucketId":"claude-gpt-weekly","window":"weekly","resetTime":"2026-12-27T00:00:00Z"}]},
		{"displayName":"Image Models","buckets":[{"window":"weekly","remainingFraction":0.5,"resetTime":"2026-12-27T00:00:00Z"}]}]}`)
	got := readingsByPoolWindow(ParseAntigravityQuotaSummary(fixture))
	if len(got) != 3 {
		t.Fatalf("readings = %v, want three", got)
	}
	requireReading(t, got, PoolAntigravityGemini, config.QuotaWindow5h, 25, fiveHReset)
	requireReading(t, got, PoolAntigravityGemini, config.QuotaWindowWeekly, 60, weeklyReset)
	// proto3 omits a zero remainingFraction: the bucket is exhausted.
	requireReading(t, got, PoolAntigravityClaudeGPT, config.QuotaWindowWeekly, 100, weeklyReset)

	if PoolFor("antigravity", "gemini-3-pro-high") != PoolAntigravityGemini || PoolFor("antigravity", "claude-sonnet-4-5") != PoolAntigravityClaudeGPT || PoolFor("codex", "gpt-6.2-sol") != "codex" {
		t.Fatal("PoolFor maps models to the wrong pools")
	}
}

func TestParseDevinSignalsReportsDailyAndWeekly(t *testing.T) {
	// The signals Devin's GetUserStatus refresh stores on an account.
	got := readingsByPoolWindow(ParseDevinSignals(map[string]string{
		"plan":                           "Pro",
		"daily_quota_remaining_percent":  "93%",
		"daily_quota_reset_at":           "2026-12-22T00:00:00Z",
		"weekly_quota_remaining_percent": "70%",
		"weekly_quota_reset_at":          "2026-12-27T00:00:00Z",
	}))
	requireReading(t, got, "devin", config.QuotaWindowDaily, 7, time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC))
	requireReading(t, got, "devin", config.QuotaWindowWeekly, 30, weeklyReset)
}

func TestParseClaudeAndCodexUsage(t *testing.T) {
	claude := readingsByPoolWindow(ParseClaudeUsage([]byte(`{"five_hour":{"utilization":12,"resets_at":"2026-12-21T15:00:00+00:00"},"seven_day":{"utilization":30.5,"resets_at":"2026-12-27T00:00:00Z"},"seven_day_opus":null}`)))
	requireReading(t, claude, "claude", config.QuotaWindow5h, 12, fiveHReset)
	requireReading(t, claude, "claude", config.QuotaWindowWeekly, 30.5, weeklyReset)

	codex := readingsByPoolWindow(ParseCodexUsage([]byte(`{"rate_limit":{"allowed":true,
		"primary_window":{"used_percent":41,"limit_window_seconds":18000,"reset_after_seconds":10800},
		"secondary_window":{"used_percent":63,"limit_window_seconds":604800,"reset_at":1798329600}}}`), start))
	requireReading(t, codex, "codex", config.QuotaWindow5h, 41, fiveHReset)
	requireReading(t, codex, "codex", config.QuotaWindowWeekly, 63, weeklyReset)
}

func weekly(pool string, used float64) []Reading {
	return []Reading{{Pool: pool, Window: config.QuotaWindowWeekly, Utilization: used, ResetsAt: weeklyReset}}
}

func TestLedgerSplitsAWeeklyRiseByTokenShare(t *testing.T) {
	l := New("", (&clock{now: start}).Now)
	l.Observe("codex-a.json", weekly("codex", 40)) // first poll: baseline
	l.AddTokens("codex", "codex-a.json", "sk-friend", 3000)
	l.AddTokens("codex", "codex-a.json", "sk-mia", 1000)
	l.Observe("codex-a.json", weekly("codex", 46)) // +6 points across 3000 friend and 1000 mia tokens

	cfg := &config.SDKConfig{APIKeys: []string{"sk-friend", "sk-mia"}, KeyPolicies: []config.KeyPolicy{{Key: "sk-friend", Name: "friend"}}}
	snap := l.Snapshot(cfg, nil)
	approx(t, "friend weekly consumed", snap.Keys[0].Usage["codex"][config.QuotaWindowWeekly].Consumed, 4.5)
	approx(t, "mia weekly consumed", snap.Keys[1].Usage["codex"][config.QuotaWindowWeekly].Consumed, 1.5)
	if snap.Keys[1].HasPolicy || snap.Keys[1].Name != snap.Keys[1].KeyMasked {
		t.Fatalf("key without policy = %+v", snap.Keys[1])
	}

	// A second account halves each key's share of the pool.
	l.Observe("codex-b.json", weekly("codex", 0))
	snap = l.Snapshot(cfg, nil)
	approx(t, "friend weekly consumed over two accounts", snap.Keys[0].Usage["codex"][config.QuotaWindowWeekly].Consumed, 2.25)
	approx(t, "pool weekly utilization", snap.Pools["codex"].Windows[config.QuotaWindowWeekly].PoolUtilization, 23)
	if got := *snap.Pools["codex"].Accounts; got != 2 {
		t.Fatalf("codex accounts = %d, want 2", got)
	}
}

func TestLedgerKeepsTokensPendingUntilUtilizationRises(t *testing.T) {
	l := New("", (&clock{now: start}).Now)
	l.Observe("dev.json", weekly("devin", 10))
	l.AddTokens("devin", "dev.json", "sk-friend", 900)
	l.Observe("dev.json", weekly("devin", 10)) // providers report whole percents
	l.AddTokens("devin", "dev.json", "sk-mia", 100)
	l.Observe("dev.json", weekly("devin", 11))

	snap := l.Snapshot(&config.SDKConfig{APIKeys: []string{"sk-friend", "sk-mia"}}, nil)
	approx(t, "friend consumed", snap.Keys[0].Usage["devin"][config.QuotaWindowWeekly].Consumed, 0.9)
	approx(t, "mia consumed", snap.Keys[1].Usage["devin"][config.QuotaWindowWeekly].Consumed, 0.1)
}

func TestLedgerZeroesConsumptionAtReset(t *testing.T) {
	clk := &clock{now: start}
	l := New("", clk.Now)
	friend := &config.KeyPolicy{Key: "sk-friend", Quota: map[string]config.QuotaCaps{"codex": {Weekly: pct(20)}}}
	l.Observe("codex-a.json", weekly("codex", 10))
	l.AddTokens("codex", "codex-a.json", "sk-friend", 1000)
	l.Observe("codex-a.json", weekly("codex", 35))

	window, resetsAt, exceeded := l.Exceeded(friend, "codex")
	if !exceeded || window != config.QuotaWindowWeekly || !resetsAt.Equal(weeklyReset) {
		t.Fatalf("Exceeded = %q %v %v, want weekly until %v", window, resetsAt, exceeded, weeklyReset)
	}
	if _, _, exceeded = l.Exceeded(friend, PoolAntigravityGemini); exceeded {
		t.Fatal("a codex cap exceeded an uncapped pool")
	}

	clk.now = weeklyReset.Add(time.Second)
	if _, _, exceeded = l.Exceeded(friend, "codex"); exceeded {
		t.Fatal("still exceeded after the weekly reset")
	}
}

func TestLedgerDropsPreResetTokensAtReset(t *testing.T) {
	clk := &clock{now: start}
	l := New("", clk.Now)
	l.Observe("codex-a.json", weekly("codex", 50))
	l.AddTokens("codex", "codex-a.json", "sk-old", 1000)
	l.Observe("codex-a.json", weekly("codex", 50)) // flat before the reset: tokens stay pending

	clk.now = weeklyReset.Add(time.Minute)
	next := weeklyReset.Add(7 * 24 * time.Hour)
	l.AddTokens("codex", "codex-a.json", "sk-new", 500) // after the reset, before a poll confirms it
	l.Observe("codex-a.json", []Reading{{Pool: "codex", Window: config.QuotaWindowWeekly, Utilization: 0, ResetsAt: next}})
	l.Observe("codex-a.json", []Reading{{Pool: "codex", Window: config.QuotaWindowWeekly, Utilization: 3, ResetsAt: next}})

	snap := l.Snapshot(&config.SDKConfig{APIKeys: []string{"sk-old", "sk-new"}}, nil)
	approx(t, "old key consumed in new window", snap.Keys[0].Usage["codex"][config.QuotaWindowWeekly].Consumed, 0)
	approx(t, "new key consumed in new window", snap.Keys[1].Usage["codex"][config.QuotaWindowWeekly].Consumed, 3)
}

func TestLedgerSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), LedgerFile)
	clk := &clock{now: start}
	l := New(path, clk.Now)
	l.Observe("claude-a.json", weekly("claude", 30))
	l.AddTokens("claude", "claude-a.json", "sk-friend", 800)
	l.Observe("claude-a.json", weekly("claude", 34))
	l.AddTokens("claude", "claude-a.json", "sk-friend", 200)
	if err := l.Save(); err != nil {
		t.Fatal(err)
	}

	restarted := New(path, clk.Now)
	cfg := &config.SDKConfig{APIKeys: []string{"sk-friend"}}
	approx(t, "consumed after restart", restarted.Snapshot(cfg, nil).Keys[0].Usage["claude"][config.QuotaWindowWeekly].Consumed, 4)

	// Pending tokens survive too: the next rise is attributed to the 200 tokens sent before the restart.
	restarted.Observe("claude-a.json", weekly("claude", 35))
	approx(t, "consumed after a post-restart rise", restarted.Snapshot(cfg, nil).Keys[0].Usage["claude"][config.QuotaWindowWeekly].Consumed, 5)
}
