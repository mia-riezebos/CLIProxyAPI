// Package keyquota attributes pooled subscription utilization to client API keys and
// enforces the caps in access.key-policies.
//
// A quota pool is a provider, or provider/group where the provider meters model groups
// separately (antigravity/gemini). CPA polls each account's usage endpoint on an interval.
// When a poll shows an account's window rising from u0 to u1, the rise is split across
// client keys in proportion to the tokens each key sent to that account's pool since the
// last rise. A key's consumption of a pool window is the sum of its points across the
// pool's accounts divided by the number of accounts, so a 20% cap means 20% of the pool.
// An account's points are dropped when its window resets.
package keyquota

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	log "github.com/sirupsen/logrus"
)

// LedgerFile is the ledger's file name in the data dir, beside the auth dir.
const LedgerFile = "key-quota.json"

// resetJitter absorbs the drift of reset times derived from relative reset offsets; a reset
// time that moves later by more than this starts a new window.
const resetJitter = time.Minute

// Reading is one account's reported utilization of a pool window.
type Reading struct {
	Pool   string
	Window string
	// Utilization is the percent of the window the account has used, 0–100.
	Utilization float64
	ResetsAt    time.Time
}

// Ledger holds per-account window readings and each key's attributed consumption.
// It is safe for concurrent use. Only Save touches the disk.
type Ledger struct {
	mu       sync.Mutex
	path     string
	now      func() time.Time
	accounts map[string]*account
}

// account is one upstream account's view of one pool.
type account struct {
	Pool    string             `json:"pool"`
	AuthID  string             `json:"auth_id"`
	Windows map[string]*window `json:"windows"`
}

type window struct {
	// Utilization and ResetsAt are the last reading.
	Utilization float64   `json:"utilization"`
	ResetsAt    time.Time `json:"resets_at"`
	// Pending counts each key's tokens since utilization last rose.
	Pending map[string]int64 `json:"pending,omitempty"`
	// NextWindow counts tokens sent after ResetsAt passed but before a poll confirmed the
	// reset. They belong to the new window and become its Pending tokens.
	NextWindow map[string]int64 `json:"next_window,omitempty"`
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

// Default returns the process-wide ledger.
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

func accountID(pool, authID string) string { return pool + "|" + authID }

// AddTokens counts tokens a client key sent to an account's pool. It only touches memory.
// Tokens sent before the account's first poll have no baseline and are not counted.
func (l *Ledger) AddTokens(pool, authID, key string, tokens int64) {
	if key == "" || tokens <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	acct := l.accounts[accountID(pool, authID)]
	if acct == nil {
		return
	}
	now := l.now()
	for _, w := range acct.Windows {
		counts := &w.Pending
		if !now.Before(w.ResetsAt) {
			counts = &w.NextWindow
		}
		if *counts == nil {
			*counts = map[string]int64{}
		}
		(*counts)[key] += tokens
	}
}

// Observe applies one poll of an account: each reading's rise since the previous poll is
// attributed to the keys with pending tokens on that pool.
func (l *Ledger) Observe(authID string, readings []Reading) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for _, r := range readings {
		id := accountID(r.Pool, authID)
		acct := l.accounts[id]
		if acct == nil {
			acct = &account{Pool: r.Pool, AuthID: authID, Windows: map[string]*window{}}
			l.accounts[id] = acct
		}
		w := acct.Windows[r.Window]
		if w == nil {
			// First reading: a baseline with nothing to attribute.
			acct.Windows[r.Window] = &window{Utilization: r.Utilization, ResetsAt: r.ResetsAt}
			continue
		}
		w.observe(r, now)
	}
}

func (w *window) observe(r Reading, now time.Time) {
	switch {
	case !now.Before(w.ResetsAt) || r.ResetsAt.Sub(w.ResetsAt) > resetJitter:
		// The window reset since the last poll; this reading's use is all new. Only tokens
		// sent after the old window ended can have caused it, so drop the rest.
		w.Consumed = nil
		w.Pending, w.NextWindow = w.NextWindow, nil
		w.attribute(r.Utilization)
	case r.Utilization > w.Utilization:
		w.attribute(r.Utilization - w.Utilization)
	}
	w.Utilization = r.Utilization
	w.ResetsAt = r.ResetsAt
}

// attribute splits a utilization rise across the keys with pending tokens. A rise with no
// pending tokens came from outside CPA and is attributed to no key. Without a rise the
// tokens stay pending, because providers report utilization in coarse steps.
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

// usage is a key's consumption of one pool window across its active accounts.
type usage struct {
	Consumed float64
	// ResetsAt is when the key's consumption next drops: the earliest reset among the
	// accounts it consumed, or the pool's earliest reset when it consumed none.
	ResetsAt time.Time
}

// poolWindow summarises one pool window across accounts whose reading has not expired.
type poolWindow struct {
	Accounts    int
	Utilization float64
	ResetsAt    time.Time
}

func (l *Ledger) poolLocked(pool, windowName string, now time.Time) (poolWindow, []*window) {
	var p poolWindow
	var active []*window
	for _, acct := range l.accounts {
		w := acct.Windows[windowName]
		if acct.Pool != pool || w == nil || !now.Before(w.ResetsAt) {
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

func (l *Ledger) usageLocked(key, pool, windowName string, now time.Time) usage {
	p, active := l.poolLocked(pool, windowName, now)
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

// Exceeded reports the first window of pool in which the policy's key is at or over its
// cap, and when that window resets. A zero reset time means none is known.
func (l *Ledger) Exceeded(policy *config.KeyPolicy, pool string) (windowName string, resetsAt time.Time, exceeded bool) {
	if policy == nil {
		return "", time.Time{}, false
	}
	caps, ok := policy.Quota[pool]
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
		if u := l.usageLocked(policy.Key, pool, name, now); u.Consumed >= *limit {
			return name, u.ResetsAt, true
		}
	}
	return "", time.Time{}, false
}

// Now returns the ledger's clock reading.
func (l *Ledger) Now() time.Time { return l.now() }

// Save persists the ledger atomically. It is a no-op for an in-memory ledger.
func (l *Ledger) Save() error {
	if l.path == "" {
		return nil
	}
	l.mu.Lock()
	data, err := json.Marshal(l.accounts)
	l.mu.Unlock()
	if err != nil {
		return err
	}
	return writeFileAtomic(l.path, data)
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
