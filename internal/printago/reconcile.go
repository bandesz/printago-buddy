package printago

import (
	"context"
	"time"
)

type refreshState struct {
	at    time.Time
	delay time.Duration
}

func timedRead[T any](parent context.Context, read func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(parent, pendingReadTimeout)
	defer cancel()
	value, err := read(ctx)
	if ctx.Err() != nil {
		return value, ctx.Err()
	}
	return value, err
}

// Use elapsed time independently of the display clock. Callers hold mu.
func (s *Store) recordRefresh(name string, failed bool) {
	previous := s.refreshes[name]
	state := refreshState{at: time.Now()}
	if failed {
		state.delay = min(time.Minute, max(time.Second, previous.delay*2))
	}
	s.refreshes[name] = state
	if failed != (previous.delay > 0) {
		s.publish(HealthChanged)
	}
}

func (s *Store) reconcile(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	parent := s.connection
	if s.paused {
		parent = s.outage
	}
	if ctx.Err() != nil || parent == nil || parent.Err() != nil {
		return
	}
	for name, state := range s.refreshes {
		interval := state.delay
		if interval == 0 {
			switch name {
			case printJobsEntity:
				interval = s.shortEvery
			case activePrintJobsEntity:
				interval = 15 * time.Minute
			case printersEntity, printerSlotsEntity:
				interval = 30 * time.Minute
			case materialsEntity, materialVariantsEntity:
				interval = 6 * time.Hour
			case "settings":
				interval = time.Minute
			default:
				continue
			}
		}
		if time.Since(state.at) >= interval {
			s.startRefresh(parent, name)
		}
	}
}

// Periodic reads and MQTT repairs share one worker per collection and generation.
func (s *Store) startRefresh(parent context.Context, name string) {
	if s.stopApply || s.repairing[name] {
		return
	}
	s.repairing[name] = true
	gen, scheduled := s.generation, s.refreshes[name]
	s.workers.Go(func() { s.runRefresh(parent, gen, name, scheduled) })
}

func (s *Store) runRefresh(parent context.Context, gen uint64, name string, scheduled refreshState) {
	refresh := map[string]func(context.Context){
		printJobsEntity: s.RefreshPrintJobs, activePrintJobsEntity: s.RefreshActivePrintJobs,
		printersEntity: s.RefreshPrinters, printerSlotsEntity: s.RefreshPrinterSlots,
		materialsEntity: s.RefreshMaterials, materialVariantsEntity: s.RefreshMaterialVariants,
		partAssignmentsEntity: s.RefreshPartAssignments,
		"settings":            func(ctx context.Context) { _, _ = s.GetStoreSettings(ctx) },
	}[name]
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.generation == gen && parent.Err() == nil {
		target, state := s.repair[name], s.refreshes[name]
		if target == 0 && state != scheduled {
			delete(s.repairing, name)
			return
		}
		if name == partAssignmentsEntity && target == 0 {
			s.retryFailedParts(parent, gen)
			if gen != s.generation {
				return
			}
			if s.repair[name] != 0 {
				continue
			}
			delete(s.repairing, name)
			return
		}
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(parent, pendingReadTimeout)
		if target != 0 {
			ctx = context.WithValue(ctx, recoveryRequest, true)
		}
		if state.delay > 0 {
			ctx = WithRetry(ctx)
		}
		refresh(context.WithValue(ctx, repairTargetKey{}, target))
		timedOut := ctx.Err() == context.DeadlineExceeded
		cancel()
		s.mu.Lock()
		if s.generation != gen {
			return
		}
		if current := s.repair[name]; current != 0 && current != target {
			continue
		}
		if timedOut && s.refreshes[name] == state {
			s.recordRefresh(name, true)
		}
		delete(s.repairing, name)
		return
	}
}

// Retry only parts whose initial list failed, joining any on-demand reads.
// Caller holds mu. A concurrent repair supersedes the individual lookups.
func (s *Store) retryFailedParts(parent context.Context, gen uint64) {
	ctx, cancel := context.WithTimeout(WithRetry(parent), pendingReadTimeout)
	defer cancel()
	var parts []string
	for part, loaded := range s.assignmentLoaded {
		if !loaded {
			parts = append(parts, part)
		}
	}
	failed := false
	for _, part := range parts {
		if gen != s.generation || s.repair[partAssignmentsEntity] != 0 {
			return
		}
		if loaded, exists := s.assignmentLoaded[part]; !exists || loaded {
			continue
		}
		if ctx.Err() != nil {
			failed = true
			break
		}
		s.mu.Unlock()
		_, err := s.GetPartMaterialAssignments(ctx, part)
		s.mu.Lock()
		failed = failed || err != nil
	}
	if gen == s.generation {
		// A newly referenced part may have failed while this retry was in flight.
		for _, loaded := range s.assignmentLoaded {
			failed = failed || !loaded
		}
		s.recordRefresh(partAssignmentsEntity, failed)
	}
}
