package market

import (
	"context"
	"sync"
	"time"
)

// rateLimiter is a minimal fixed-window limiter: at most maxPerWindow calls
// to Wait return within any given window duration.
type rateLimiter struct {
	mu           sync.Mutex
	maxPerWindow int
	window       time.Duration
	windowStart  time.Time
	count        int
}

func newRateLimiter(maxPerWindow int, window time.Duration) *rateLimiter {
	return &rateLimiter{
		maxPerWindow: maxPerWindow,
		window:       window,
		windowStart:  time.Now(),
	}
}

func (r *rateLimiter) Wait(ctx context.Context) error {
	for {
		r.mu.Lock()
		now := time.Now()
		if now.Sub(r.windowStart) >= r.window {
			r.windowStart = now
			r.count = 0
		}
		if r.count < r.maxPerWindow {
			r.count++
			r.mu.Unlock()
			return nil
		}
		sleepFor := r.window - now.Sub(r.windowStart)
		r.mu.Unlock()

		timer := time.NewTimer(sleepFor)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
