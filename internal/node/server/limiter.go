package server

import (
	"sync"
	"time"
)

// RateLimiter mirrors the firmware Limiter: max allows per sliding window, and a nil limiter never blocks.
type RateLimiter struct {
	mu     sync.Mutex
	stamps []time.Time
	max    int
	window time.Duration
}

func NewRateLimiter(max int, window time.Duration) *RateLimiter {
	return &RateLimiter{max: max, window: window}
}

func (l *RateLimiter) Allow() bool {
	if l == nil {
		return true
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := l.stamps[:0]
	for _, t := range l.stamps {
		if now.Sub(t) < l.window {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.max {
		l.stamps = kept
		return false
	}
	l.stamps = append(kept, now)
	return true
}
