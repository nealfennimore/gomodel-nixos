package smartroute

import (
	"sync"
	"time"
)

// Tier is a quality tier.
type Tier string

// The two tiers.
const (
	TierEasy Tier = "easy"
	TierHard Tier = "hard"
)

func parseTier(value string) (Tier, bool) {
	switch Tier(value) {
	case TierEasy, TierHard:
		return Tier(value), true
	}
	return "", false
}

type pin struct {
	tier    Tier
	expires time.Time
}

// pins holds escalation-only tier pins per routed alias and session, each
// with a sliding lifetime.
type pins struct {
	ttl       time.Duration
	mu        sync.Mutex
	entries   map[string]pin
	lastSweep time.Time
}

func newPins(ttl time.Duration) *pins {
	return &pins{ttl: ttl, entries: map[string]pin{}}
}

func pinKey(alias, session string) string {
	return alias + "\x00" + session
}

// get returns the live pin for alias and session, and extends its lifetime.
func (p *pins) get(alias, session string, now time.Time) (Tier, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := pinKey(alias, session)
	entry, ok := p.entries[key]
	if !ok {
		return "", false
	}
	if !now.Before(entry.expires) {
		delete(p.entries, key)
		return "", false
	}
	entry.expires = now.Add(p.ttl)
	p.entries[key] = entry
	return entry.tier, true
}

// escalate records tier for alias and session unless a harder pin is live.
// It returns the tier now in effect and whether it moved from easy to hard.
func (p *pins) escalate(alias, session string, tier Tier, now time.Time) (Tier, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sweepLocked(now)
	key := pinKey(alias, session)
	entry, ok := p.entries[key]
	live := ok && now.Before(entry.expires)
	escalated := false
	switch {
	case !live:
		entry.tier = tier
	case entry.tier == TierEasy && tier == TierHard:
		entry.tier = TierHard
		escalated = true
	}
	entry.expires = now.Add(p.ttl)
	p.entries[key] = entry
	return entry.tier, escalated
}

// size returns the number of stored pins, expired ones included.
func (p *pins) size() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}

// sweepLocked drops expired pins at most once per lifetime.
func (p *pins) sweepLocked(now time.Time) {
	if now.Sub(p.lastSweep) < p.ttl {
		return
	}
	p.lastSweep = now
	for key, entry := range p.entries {
		if !now.Before(entry.expires) {
			delete(p.entries, key)
		}
	}
}
