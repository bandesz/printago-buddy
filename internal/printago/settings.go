package printago

import "context"

type settingsRead struct {
	generation uint64
	done       chan struct{}
	settings   StoreSettings
	err        error
}

// ProcessLowPriority reports the last successful setting without doing I/O.
// Until the first successful read, low jobs remain ineligible.
func ProcessLowPriority(client ClientInterface) bool {
	reader, ok := client.(interface{ LowPriorityEnabled() bool })
	return ok && reader.LowPriorityEnabled()
}

func (s *Store) LowPriorityEnabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lowPriority
}

// GetStoreSettings always requires a fresh response for the enable-time
// merging snapshot. Only low-priority eligibility survives a failed refresh.
func (s *Store) GetStoreSettings(ctx context.Context) (StoreSettings, error) {
	s.mu.Lock()
	return s.readSettingsLocked(ctx)
}

// readSettingsLocked releases mu before waiting or issuing a request.
func (s *Store) readSettingsLocked(ctx context.Context) (StoreSettings, error) {
	if r := s.settingsRead; r != nil && r.generation == s.generation {
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return StoreSettings{}, ctx.Err()
		case <-r.done:
			return r.settings, r.err
		}
	}
	r := &settingsRead{generation: s.generation, done: make(chan struct{})}
	s.settingsRead = r
	s.mu.Unlock()
	settings, err := s.inner.GetStoreSettings(ctx)
	s.mu.Lock()
	if s.settingsRead != r || s.generation != r.generation {
		err = context.Canceled
	} else if ctx.Err() != nil {
		err = ctx.Err()
	}
	if s.settingsRead == r {
		s.settingsRead = nil
		if r.generation == s.generation {
			s.recordRefresh("settings", err != nil)
		}
	}
	changed := false
	if err == nil {
		r.settings = settings
		changed = !s.lowKnown || s.lowPriority != settings.ProcessLowPriorityJobs
		s.lowKnown = true
		s.lowPriority = settings.ProcessLowPriorityJobs
		s.restAt["settings"] = s.now()
		if changed {
			s.publish(SettingsChanged)
		}
	}
	r.err = err
	close(r.done)
	notify := s.onChange
	paused := s.paused
	s.mu.Unlock()
	if changed && !paused && notify != nil {
		notify()
	}
	return r.settings, err
}

func (s *Store) UpdateStoreSettings(ctx context.Context, update StoreSettingsUpdate) error {
	err := s.inner.UpdateStoreSettings(ctx, update)
	// Even an uncertain PATCH outcome invalidates reads started before it.
	s.mu.Lock()
	s.settingsRead = nil
	if err != nil {
		s.mu.Unlock()
		return err
	}
	// A failed follow-up GET must not turn an accepted PATCH into a retry.
	_, _ = s.readSettingsLocked(ctx)
	return nil
}
