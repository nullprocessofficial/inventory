package auth

import (
	"sync"
	"time"
)

// RateLimiter enforces a maximum number of attempts per (IP, account) pair
// within a sliding window.
type RateLimiter struct {
	mu       sync.Mutex
	attempts map[string][]time.Time
	max      int
	window   time.Duration
}

// NewRateLimiter creates a new RateLimiter.
// max is the maximum allowed attempts within window duration.
func NewRateLimiter(max int, window time.Duration) *RateLimiter {
	rl := &RateLimiter{
		attempts: make(map[string][]time.Time),
		max:      max,
		window:   window,
	}
	go rl.sweep()
	return rl
}

// Allow returns true if the key (e.g. "ip:email") is not rate-limited,
// and records the attempt.
func (rl *RateLimiter) Allow(key string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-rl.window)

	// Prune old attempts
	var fresh []time.Time
	for _, t := range rl.attempts[key] {
		if t.After(cutoff) {
			fresh = append(fresh, t)
		}
	}

	if len(fresh) >= rl.max {
		rl.attempts[key] = fresh
		return false
	}

	rl.attempts[key] = append(fresh, now)
	return true
}

// Reset clears the attempt history for a key (call on successful login).
func (rl *RateLimiter) Reset(key string) {
	rl.mu.Lock()
	delete(rl.attempts, key)
	rl.mu.Unlock()
}

// RemainingWait returns the duration until the oldest attempt expires,
// i.e. the minimum wait time before Allow might return true again.
func (rl *RateLimiter) RemainingWait(key string) time.Duration {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-rl.window)
	var oldest time.Time
	for _, t := range rl.attempts[key] {
		if t.After(cutoff) && (oldest.IsZero() || t.Before(oldest)) {
			oldest = t
		}
	}
	if oldest.IsZero() {
		return 0
	}
	return oldest.Add(rl.window).Sub(now)
}

// sweep periodically removes expired entries to prevent unbounded memory growth.
func (rl *RateLimiter) sweep() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		rl.mu.Lock()
		now := time.Now()
		cutoff := now.Add(-rl.window)
		for key, times := range rl.attempts {
			var fresh []time.Time
			for _, t := range times {
				if t.After(cutoff) {
					fresh = append(fresh, t)
				}
			}
			if len(fresh) == 0 {
				delete(rl.attempts, key)
			} else {
				rl.attempts[key] = fresh
			}
		}
		rl.mu.Unlock()
	}
}
