package smartqueue

import (
	"context"
	"log/slog"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
)

const (
	settleDelay      = 500 * time.Millisecond
	maxBurstDelay    = 2 * time.Second
	matchingInterval = 5 * time.Minute
	passRetryDelay   = 15 * time.Second
)

// Run subscribes before the initial pass. Only one pass may run, but the
// event loop continues tracking deadlines while remote calls are blocked.
func (s *Scheduler) Run(ctx context.Context) error {
	var changes <-chan printago.Change
	if source, ok := s.client.(interface {
		SubscribeChanges() (<-chan printago.Change, func())
	}); ok {
		ch, unsubscribe := source.SubscribeChanges()
		defer unsubscribe()
		changes = ch
	}

	scheduled := time.Now().Add(matchingInterval)
	var settle, limit, retry, tagRetry time.Time
	urgent := true
	var running <-chan error
	timer := time.NewTimer(0)
	defer timer.Stop()
	for ctx.Err() == nil {
		var wake <-chan time.Time
		if running == nil {
			now := time.Now()
			next := earlier(earlier(scheduled, settle), earlier(retry, tagRetry))
			if urgent || !now.Before(next) {
				if !now.Before(scheduled) {
					scheduled = now.Add(matchingInterval)
				}
				urgent = false
				settle, limit = time.Time{}, time.Time{}
				if !now.Before(retry) {
					retry = time.Time{}
				}
				if !now.Before(tagRetry) {
					tagRetry = time.Time{}
				}
				// Both single-slot channels may already be ready (for
				// example, a settings change and a switch). This pass
				// reads all changes committed before it starts.
				select {
				case <-s.kick:
				default:
				}
				select {
				case <-changes:
				default:
				}
				result := make(chan error, 1)
				running = result
				go func() { result <- s.Poll(ctx) }()
			} else {
				timer.Reset(next.Sub(now))
				wake = timer.C
			}
		}
		select {
		case <-ctx.Done():
		case <-wake:
		case <-s.kick:
			urgent = true
		case change := <-changes:
			if change&printago.HealthChanged != 0 {
				urgent = true
			} else {
				now := time.Now()
				if limit.IsZero() {
					limit = now.Add(maxBurstDelay)
				}
				settle = earlier(limit, now.Add(settleDelay))
			}
		case err := <-running:
			running = nil
			s.mu.Lock()
			hold := s.tagHold
			s.mu.Unlock()
			// A new tag rate limit supplies its own retry deadline. Failures
			// during an existing hold still need a separate pass retry.
			wait := hold.Sub(s.now())
			newHold := tagRetry.IsZero() && wait > 0
			if newHold {
				tagRetry = time.Now().Add(wait)
			}
			if err != nil && ctx.Err() == nil {
				slog.Error("smart queue pass failed", "error", err)
				if !newHold {
					retry = earlier(retry, time.Now().Add(passRetryDelay))
				}
			} else {
				retry = time.Time{}
			}
		}
	}
	if running != nil {
		if err := <-running; err != nil {
			slog.Debug("smart queue pass stopped during shutdown", "error", err)
		}
	}
	return ctx.Err()
}

func earlier(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}
