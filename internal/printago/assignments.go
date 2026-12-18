package printago

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sort"
	"time"
)

// A row from MQTT establishes membership but cannot establish completeness.
// assignmentLoaded has no entry for unknown parts, false for failed reads and
// true after a successful list (including an empty one).
func (s *Store) indexAssignment(row PartMaterialAssignment) {
	if s.assignmentIDs[row.PartID] == nil {
		s.assignmentIDs[row.PartID] = map[string]bool{}
	}
	s.assignmentIDs[row.PartID][row.ID] = true
}

func (s *Store) unindexAssignment(id string) {
	part := s.assignments[id].PartID
	ids := s.assignmentIDs[part]
	delete(ids, id)
	if len(ids) == 0 {
		delete(s.assignmentIDs, part)
	}
}

func (s *Store) partAssignments(part string) []PartMaterialAssignment {
	ids := s.assignmentIDs[part]
	rows := make([]PartMaterialAssignment, 0, len(ids))
	for id := range ids {
		rows = append(rows, s.assignments[id])
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	return rows
}

// Both pending and active job indexes are maintained through writeJob.
func (s *Store) updatePartReferences(old, next *string) {
	if old != nil && next != nil && *old == *next {
		return
	}
	if next != nil && *next != "" {
		s.partReferences[*next]++
		if !s.paused && s.partReferences[*next] == 1 {
			s.signalPartDemand()
		}
	}
	if old == nil || *old == "" {
		return
	}
	part := *old
	s.partReferences[part]--
	if s.partReferences[part] > 0 {
		return
	}
	delete(s.partReferences, part)
	delete(s.assignmentLoaded, part)
	delete(s.assignmentReads, part)
	for id := range s.assignmentIDs[part] {
		delete(s.assignments, id)
	}
	if len(s.assignmentIDs[part]) > 0 {
		s.publish(AssignmentsChanged)
	}
	delete(s.assignmentIDs, part)
	for w := range s.rowReads {
		if w.collection != partAssignmentsEntity {
			continue
		}
		if w.retiredParts == nil {
			w.retiredParts = map[string]bool{}
		}
		w.retiredParts[part] = true
	}
}

func (s *Store) signalPartDemand() {
	select {
	case s.partDemand <- struct{}{}:
	default:
	}
}

// Coalesce job bursts into one pass. The startup batch and retry worker own
// all parts with a known result, including failures and empty lists.
func (s *Store) loadMissingParts(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.partDemand:
		}
		s.mu.Lock()
		if s.paused {
			s.mu.Unlock()
			continue
		}
		parent := s.connection
		var parts []string
		for part := range s.partReferences {
			if _, known := s.assignmentLoaded[part]; !known {
				parts = append(parts, part)
			}
		}
		for _, part := range parts {
			if ctx.Err() != nil || parent.Err() != nil {
				break
			}
			if _, known := s.assignmentLoaded[part]; known || s.partReferences[part] == 0 {
				continue
			}
			s.mu.Unlock()
			readCtx, cancel := context.WithTimeout(parent, pendingReadTimeout)
			_, _ = s.GetPartMaterialAssignments(readCtx, part)
			cancel()
			s.mu.Lock()
		}
		s.mu.Unlock()
	}
}

func (s *Store) keepAssignment(part string) bool {
	return s.partReferences[part] > 0 || s.restAt[printJobsEntity].IsZero()
}

// A successful part list is authoritative only for that part. A patch
// without a part ID can still belong to a job we haven't seen yet.
func (s *Store) expireAssignmentPatches(loaded map[string]bool) {
	for id, fields := range s.pendingRows[partAssignmentsEntity] {
		var part string
		if field, ok := fields["partId"]; ok && json.Unmarshal(field.New, &part) == nil && loaded[part] {
			delete(s.pendingRows[partAssignmentsEntity], id)
		}
	}
}

type assignmentRead struct {
	rows []PartMaterialAssignment
	done chan struct{}
	err  error
}

// GetPartMaterialAssignments joins a current lookup, including snapshot reads.
// Failed reads return last known rows with an error and remain retryable.
func (s *Store) GetPartMaterialAssignments(ctx context.Context, part string) ([]PartMaterialAssignment, error) {
	s.mu.Lock()
	for !s.assignmentLoaded[part] {
		var batch chan struct{}
		for window := range s.rowReads {
			if window.assignmentsDone != nil && !s.staleRead(window.stamp) {
				batch = window.assignmentsDone
				break
			}
		}
		if batch == nil {
			break
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-batch:
		}
		s.mu.Lock()
	}
	if s.assignmentLoaded[part] {
		rows := s.partAssignments(part)
		s.mu.Unlock()
		return rows, nil
	}
	if call := s.assignmentReads[part]; call != nil {
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-call.done:
		}
		return slices.Clone(call.rows), call.err
	}
	call := &assignmentRead{done: make(chan struct{})}
	s.assignmentReads[part] = call
	window := s.trackRows(partAssignmentsEntity)
	s.mu.Unlock()
	rows, err := s.readPart(ctx, part)
	s.mu.Lock()
	delete(s.rowReads, window)
	if s.assignmentReads[part] == call {
		delete(s.assignmentReads, part)
	}
	cached := true
	switch {
	case window.retiredParts[part] || s.staleRead(window.stamp) || window.superseded || window.repair != s.repair[partAssignmentsEntity]:
		err = context.Canceled
	case !s.keepAssignment(part):
		// The requesting view may have outlived its job.
		cached = false
		if err == nil && rows == nil {
			rows = []PartMaterialAssignment{}
		}
	case err != nil:
		s.assignmentLoaded[part] = false
		if s.refreshes[partAssignmentsEntity].delay == 0 {
			s.recordRefresh(partAssignmentsEntity, true)
		}
	default:
		touched := window.touched[partAssignmentsEntity]
		for id := range s.assignmentIDs[part] {
			if !touched[id] {
				s.unindexAssignment(id)
				delete(s.assignments, id)
			}
		}
		for _, row := range rows {
			if !touched[row.ID] {
				s.unindexAssignment(row.ID)
				row = s.mergePending(partAssignmentsEntity, row.ID, row)
				if !s.keepAssignment(row.PartID) {
					delete(s.assignments, row.ID)
					continue
				}
				s.assignments[row.ID] = row
				s.indexAssignment(row)
			}
		}
		s.expireAssignmentPatches(map[string]bool{part: true})
		s.assignmentLoaded[part] = true
		s.publish(AssignmentsChanged)
	}
	if cached {
		rows = s.partAssignments(part)
	}
	call.rows, call.err = rows, err
	close(call.done)
	s.mu.Unlock()
	if cached && err == nil {
		s.assignmentArrived()
	}
	return slices.Clone(rows), err
}

// The web change callback renders both pages synchronously and may discover
// more missing parts. Fold those arrivals into one follow-up render.
func (s *Store) assignmentArrived() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.notifyingAssignments {
		s.assignmentsDirty = true
		return
	}
	s.notifyingAssignments = true
	for {
		s.assignmentsDirty = false
		s.mu.Unlock()
		s.changed()
		s.mu.Lock()
		if !s.assignmentsDirty {
			break
		}
	}
	s.notifyingAssignments = false
}

func (s *Store) readPart(ctx context.Context, part string) ([]PartMaterialAssignment, error) {
	rows, err := s.inner.GetPartMaterialAssignments(ctx, part)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.ID == "" || row.PartID != part {
			return nil, errors.New("invalid assignment identity")
		}
	}
	return rows, ctx.Err()
}

type assignmentBatch struct {
	loaded map[string]bool
	rows   map[string]PartMaterialAssignment
}

func (s *Store) readAssignments(ctx context.Context, parts []string, pending map[string]*assignmentRead) assignmentBatch {
	b := assignmentBatch{loaded: map[string]bool{}, rows: map[string]PartMaterialAssignment{}}
	for _, part := range parts {
		var rows []PartMaterialAssignment
		var err error
		if call := pending[part]; call != nil {
			select {
			case <-ctx.Done():
				return b
			case <-call.done:
				rows, err = call.rows, call.err
			}
		} else {
			rows, err = s.readPart(ctx, part)
		}
		b.loaded[part] = err == nil
		if err != nil {
			continue
		}
		for _, row := range rows {
			b.rows[row.ID] = row
		}
	}
	return b
}

func (s *Store) saveAssignments(window *rowRead, b assignmentBatch, now time.Time) {
	for part := range window.retiredParts {
		delete(b.loaded, part)
	}
	for id, row := range b.rows {
		if window.retiredParts[row.PartID] {
			delete(b.rows, id)
		}
	}
	complete := true
	for part, loaded := range b.loaded {
		if loaded {
			continue
		}
		complete = false
		for id := range s.assignmentIDs[part] {
			if _, moved := b.rows[id]; !moved {
				b.rows[id] = s.assignments[id]
			}
		}
	}
	before := s.revision
	s.saveRows(window, partAssignmentsEntity, b.rows, &s.assignments)
	s.expireAssignmentPatches(b.loaded)
	clear(s.assignmentIDs)
	for id, row := range s.assignments {
		if !s.keepAssignment(row.PartID) {
			delete(s.assignments, id)
			continue
		}
		s.indexAssignment(row)
	}
	if before == s.revision {
		for part, ok := range b.loaded {
			if ok && !s.assignmentLoaded[part] {
				s.publish(AssignmentsChanged)
				break
			}
		}
	}
	s.assignmentLoaded = b.loaded
	s.recordRefresh(partAssignmentsEntity, !complete)
	if complete {
		s.restAt[partAssignmentsEntity] = now
		s.repaired(partAssignmentsEntity, window.repair)
	}
}

// RefreshPartAssignments reconciles current pending and active parts.
func (s *Store) RefreshPartAssignments(ctx context.Context) {
	s.mu.Lock()
	window := s.trackRows(partAssignmentsEntity)
	window.assignmentsDone = make(chan struct{})
	pending := maps.Clone(s.assignmentReads)
	s.mu.Unlock()
	b := s.readAssignments(ctx, s.storedPartIDs(), pending)
	s.mu.Lock()
	delete(s.rowReads, window)
	close(window.assignmentsDone)
	if s.staleRead(window.stamp) || ctx.Err() != nil || window.superseded || s.staleRepair(ctx, partAssignmentsEntity, window.repair) {
		s.mu.Unlock()
		return
	}
	before := s.revisions[AssignmentsChanged]
	s.saveAssignments(window, b, s.now())
	changed := s.revisions[AssignmentsChanged] != before
	s.mu.Unlock()
	if changed {
		s.changed()
	}
}
