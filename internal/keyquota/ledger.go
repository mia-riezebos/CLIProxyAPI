// Package keyquota attributes pooled subscription utilization to client API keys and
// enforces the caps in access.key-policies.
//
// Each Claude or Codex response reports how much of the account's 5h and weekly windows
// is used. When an account's utilization rises from u0 to u1, the rise is split across
// client keys in proportion to the tokens each key used on that account since the last
// rise. A key's consumption of a provider window is the sum of its points across the
// provider's accounts divided by the number of accounts, so a 20% cap means 20% of the
// pool. An account's points are dropped when its window resets.
package keyquota

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	log "github.com/sirupsen/logrus"
)

// LedgerFile is the ledger's file name in the data dir, beside the auth dir.
const LedgerFile = "key-quota.json"

// resetJitter absorbs the drift of reset times derived from Reset-After-Seconds; a reset
// time that moves later by more than this starts a new window.
const resetJitter = time.Minute

// Ledger holds per-account window readings and each key's attributed consumption.
// It is safe for concurrent use.
type Ledger struct {
	mu       sync.Mutex
	path     string
	now      func() time.Time
	accounts map[string]*account
}

type account struct {
	Provider string             `json:"provider"`
	Windows  map[string]*window `json:"windows"`
}

type window struct {
	// Utilization and ResetsAt are the last reading; a zero ResetsAt means no reading yet.
	Utilization float64   `json:"utilization"`
	ResetsAt    time.Time `json:"resets_at"`
	// Pending counts each key's tokens since utilization last rose.
	Pending map[string]int64 `json:"pending,omitempty"`
	// Consumed holds each key's attributed percentage points in the current window.
	Consumed map[string]float64 `json:"consumed,omitempty"`
}

// New returns a ledger persisted at path, loading any state already saved there.
// An empty path keeps the ledger in memory. A nil now uses time.Now.
func New(path string, now func() time.Time) *Ledger {
	if now == nil {
		now = time.Now
	}
	l := &Ledger{path: path, now: now, accounts: map[string]*account{}}
	if path == "" {
		return l
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Warnf("key quota: read ledger %s: %v", path, err)
		}
		return l
	}
	if err = json.Unmarshal(data, &l.accounts); err != nil {
		log.Warnf("key quota: ledger %s is unreadable, starting empty: %v", path, err)
		l.accounts = map[string]*account{}
	}
	return l
}

var (
	defaultMu     sync.RWMutex
	defaultLedger = New("", nil)
)

// Default returns the process-wide ledger fed by usage records.
func Default() *Ledger {
	defaultMu.RLock()
	defer defaultMu.RUnlock()
	return defaultLedger
}

// SetDefault replaces the process-wide ledger, e.g. with one persisted in the data dir.
func SetDefault(l *Ledger) {
	defaultMu.Lock()
	defaultLedger = l
	defaultMu.Unlock()
}

// Record applies one response from an upstream account: the utilization its headers
// report, then the tokens the client key used. Headers report utilization from before the
// request, so its own tokens count towards the next rise.
func (l *Ledger) Record(provider, authID, key string, tokens int64, readings []Reading) {
	if !isCappable(provider) || authID == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	id := provider + "/" + authID
	acct := l.accounts[id]
	if acct == nil {
		if len(readings) == 0 {
			return
		}
		acct = &account{Provider: provider, Windows: map[string]*window{}}
		l.accounts[id] = acct
	}
	now := l.now()
	for _, r := range readings {
		w := acct.Windows[r.Window]
		if w == nil {
			w = &window{}
			acct.Windows[r.Window] = w
		}
		w.observe(r, now)
	}
	if key != "" && tokens > 0 {
		for _, w := range acct.Windows {
			if w.Pending == nil {
				w.Pending = map[string]int64{}
			}
			w.Pending[key] += tokens
		}
	}
	l.saveLocked()
}

func (w *window) observe(r Reading, now time.Time) {
	switch {
	case w.ResetsAt.IsZero():
		// First reading: a baseline with nothing to attribute.
	case !now.Before(w.ResetsAt) || r.ResetsAt.Sub(w.ResetsAt) > resetJitter:
		// The window reset since the last reading; this reading's use is all new.
		w.Consumed = nil
		w.attribute(r.Utilization)
	case r.Utilization > w.Utilization:
		w.attribute(r.Utilization - w.Utilization)
	}
	w.Utilization = r.Utilization
	w.ResetsAt = r.ResetsAt
}

// attribute splits a utilization rise across the keys with pending tokens. A rise with no
// pending tokens came from outside CPA and is attributed to no key.
func (w *window) attribute(rise float64) {
	var total int64
	for _, tokens := range w.Pending {
		total += tokens
	}
	if total == 0 || rise <= 0 {
		return
	}
	if w.Consumed == nil {
		w.Consumed = map[string]float64{}
	}
	for key, tokens := range w.Pending {
		w.Consumed[key] += rise * float64(tokens) / float64(total)
	}
	w.Pending = nil
}

// usage is a key's consumption of one provider window across its active accounts.
type usage struct {
	Consumed float64
	// ResetsAt is when the key's consumption next drops: the earliest reset among the
	// accounts it consumed, or the pool's earliest reset when it consumed none.
	ResetsAt time.Time
}

// pool summarises one provider window across accounts whose reading has not expired.
type pool struct {
	Accounts    int
	Utilization float64
	ResetsAt    time.Time
}

func (l *Ledger) poolLocked(provider, windowName string, now time.Time) (pool, []*window) {
	var p pool
	var active []*window
	for _, acct := range l.accounts {
		w := acct.Windows[windowName]
		if acct.Provider != provider || w == nil || !now.Before(w.ResetsAt) {
			continue
		}
		active = append(active, w)
		p.Utilization += w.Utilization
		if p.ResetsAt.IsZero() || w.ResetsAt.Before(p.ResetsAt) {
			p.ResetsAt = w.ResetsAt
		}
	}
	if p.Accounts = len(active); p.Accounts > 0 {
		p.Utilization /= float64(p.Accounts)
	}
	return p, active
}

func (l *Ledger) usageLocked(key, provider, windowName string, now time.Time) usage {
	p, active := l.poolLocked(provider, windowName, now)
	u := usage{ResetsAt: p.ResetsAt}
	var resets time.Time
	for _, w := range active {
		if points := w.Consumed[key]; points > 0 {
			u.Consumed += points
			if resets.IsZero() || w.ResetsAt.Before(resets) {
				resets = w.ResetsAt
			}
		}
	}
	if p.Accounts > 0 {
		u.Consumed /= float64(p.Accounts)
	}
	if !resets.IsZero() {
		u.ResetsAt = resets
	}
	return u
}

// Exceeded reports the first window of provider in which the policy's key is at or over
// its cap, and when that window resets. A zero reset time means none is known.
func (l *Ledger) Exceeded(policy *config.KeyPolicy, provider string) (windowName string, resetsAt time.Time, exceeded bool) {
	if policy == nil {
		return "", time.Time{}, false
	}
	caps, ok := policy.Quota[provider]
	if !ok {
		return "", time.Time{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for _, name := range config.QuotaWindows {
		limit := caps.Cap(name)
		if limit == nil {
			continue
		}
		if u := l.usageLocked(policy.Key, provider, name, now); u.Consumed >= *limit {
			return name, u.ResetsAt, true
		}
	}
	return "", time.Time{}, false
}

// Now returns the ledger's clock reading.
func (l *Ledger) Now() time.Time { return l.now() }

func (l *Ledger) saveLocked() {
	if l.path == "" {
		return
	}
	data, err := json.Marshal(l.accounts)
	if err == nil {
		err = writeFileAtomic(l.path, data)
	}
	if err != nil {
		log.Warnf("key quota: save ledger %s: %v", l.path, err)
	}
}

// writeFileAtomic replaces path with data through a temp file and rename, so a crash
// leaves either the old ledger or the new one.
func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}

func isCappable(provider string) bool { return slices.Contains(config.CappableProviders, provider) }
