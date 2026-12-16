package httpapi

import (
	"sync"
	"time"
)

// RateLimitConfig controls both rate-limiting tiers on the public endpoint.
type RateLimitConfig struct {
	PairBurst        int
	PairRefill       time.Duration
	IPMaxDistinctIDs int
	IPMaxRequests    int
	IPWindow         time.Duration
}

type pairBucket struct {
	tokens     float64
	lastRefill time.Time
}

type ipWindowState struct {
	requests []time.Time
	distinct map[string]time.Time
	lastSeen time.Time
}

// PublicRateLimiter enforces:
// 1. A strict per-(IP, student_id) token bucket to prevent refresh spamming.
// 2. A per-IP sliding window limiting total requests and distinct student_ids to block ID enumeration.
type PublicRateLimiter struct {
	cfg       RateLimitConfig
	mu        sync.Mutex
	pairs     map[string]*pairBucket
	ips       map[string]*ipWindowState
	nowFn     func() time.Time
	lastPrune time.Time
}

func NewPublicRateLimiter(cfg RateLimitConfig) *PublicRateLimiter {
	if cfg.PairBurst <= 0 {
		cfg.PairBurst = 3
	}
	if cfg.PairRefill <= 0 {
		cfg.PairRefill = 2 * time.Minute
	}
	if cfg.IPMaxDistinctIDs <= 0 {
		cfg.IPMaxDistinctIDs = 15
	}
	if cfg.IPMaxRequests <= 0 {
		cfg.IPMaxRequests = 40
	}
	if cfg.IPWindow <= 0 {
		cfg.IPWindow = 15 * time.Minute
	}
	return &PublicRateLimiter{
		cfg:       cfg,
		pairs:     make(map[string]*pairBucket),
		ips:       make(map[string]*ipWindowState),
		nowFn:     time.Now,
		lastPrune: time.Now(),
	}
}

// SetClock overrides the clock (used in tests).
func (l *PublicRateLimiter) SetClock(fn func() time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.nowFn = fn
}

// Allow checks whether (ip, studentID) may proceed.
// If denied, retryAfter indicates how long the caller should wait.
func (l *PublicRateLimiter) Allow(ip, studentID string) (allowed bool, retryAfter time.Duration, reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.nowFn()
	if now.Sub(l.lastPrune) >= 5*time.Minute {
		l.pruneLocked(now)
		l.lastPrune = now
	}

	// --- Tier 2: Per-IP sliding window (total requests & distinct student IDs) ---
	ipState := l.ips[ip]
	if ipState == nil {
		ipState = &ipWindowState{
			distinct: make(map[string]time.Time),
		}
		l.ips[ip] = ipState
	}
	ipState.lastSeen = now

	cutoff := now.Add(-l.cfg.IPWindow)
	// Prune old timestamps for this IP
	validIdx := 0
	for validIdx < len(ipState.requests) && ipState.requests[validIdx].Before(cutoff) {
		validIdx++
	}
	if validIdx > 0 {
		ipState.requests = append(ipState.requests[:0], ipState.requests[validIdx:]...)
	}
	for id, ts := range ipState.distinct {
		if ts.Before(cutoff) {
			delete(ipState.distinct, id)
		}
	}

	if len(ipState.requests) >= l.cfg.IPMaxRequests {
		wait := ipState.requests[0].Add(l.cfg.IPWindow).Sub(now)
		if wait < time.Second {
			wait = time.Second
		}
		return false, wait, "ip_request_limit"
	}

	if studentID != "" {
		if _, known := ipState.distinct[studentID]; !known && len(ipState.distinct) >= l.cfg.IPMaxDistinctIDs {
			var oldest time.Time
			for _, ts := range ipState.distinct {
				if oldest.IsZero() || ts.Before(oldest) {
					oldest = ts
				}
			}
			wait := oldest.Add(l.cfg.IPWindow).Sub(now)
			if wait < time.Second {
				wait = time.Second
			}
			return false, wait, "ip_distinct_id_limit"
		}
	}

	// --- Tier 1: Per-(IP, student_id) strict token bucket ---
	pairKey := ip + "|" + studentID
	pb := l.pairs[pairKey]
	if pb == nil {
		pb = &pairBucket{
			tokens:     float64(l.cfg.PairBurst),
			lastRefill: now,
		}
		l.pairs[pairKey] = pb
	} else {
		elapsed := now.Sub(pb.lastRefill)
		if elapsed > 0 {
			added := elapsed.Seconds() / l.cfg.PairRefill.Seconds()
			pb.tokens += added
			if pb.tokens > float64(l.cfg.PairBurst) {
				pb.tokens = float64(l.cfg.PairBurst)
			}
			pb.lastRefill = now
		}
	}

	if pb.tokens < 1.0 {
		needed := 1.0 - pb.tokens
		wait := time.Duration(needed * float64(l.cfg.PairRefill))
		if wait < time.Second {
			wait = time.Second
		}
		return false, wait, "student_rate_limit"
	}

	// Consume both tiers
	pb.tokens -= 1.0
	ipState.requests = append(ipState.requests, now)
	if studentID != "" {
		ipState.distinct[studentID] = now
	}
	return true, 0, ""
}

func (l *PublicRateLimiter) pruneLocked(now time.Time) {
	ipCutoff := now.Add(-l.cfg.IPWindow * 2)
	for ip, st := range l.ips {
		if st.lastSeen.Before(ipCutoff) {
			delete(l.ips, ip)
		}
	}
	pairTTL := l.cfg.PairRefill * time.Duration(l.cfg.PairBurst+2)
	if pairTTL < 10*time.Minute {
		pairTTL = 10 * time.Minute
	}
	pairCutoff := now.Add(-pairTTL)
	for key, pb := range l.pairs {
		if pb.lastRefill.Before(pairCutoff) {
			delete(l.pairs, key)
		}
	}
}
