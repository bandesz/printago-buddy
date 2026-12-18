package printago

import (
	"context"
	"maps"
	"slices"
)

// Change is a set of collections changed since the last notification.
type Change uint16

const (
	PendingChanged Change = 1 << iota
	ActiveChanged
	PrintersChanged
	SlotsChanged
	MaterialsChanged
	VariantsChanged
	AssignmentsChanged
	HealthChanged
	SettingsChanged
)

var collectionChange = map[string]Change{
	printJobsEntity: PendingChanged, activePrintJobsEntity: ActiveChanged, printersEntity: PrintersChanged,
	printerSlotsEntity: SlotsChanged, materialsEntity: MaterialsChanged, materialVariantsEntity: VariantsChanged, partAssignmentsEntity: AssignmentsChanged,
}

// Snapshot is a point-in-time copy. All maps, pointers and slices belong to the caller.
type Snapshot struct {
	Generation, Revision  uint64
	RevisionDone          <-chan struct{} `json:"-"` // Closed when the snapshot becomes obsolete.
	Revisions             map[Change]uint64
	Ready, FilamentReady  bool
	Failed                map[string]bool
	LowKnown, LowPriority bool
	Pending, Active       []PrintJob
	Printers              map[string]Printer
	Slots                 map[string]PrinterSlot
	Materials             map[string]Material
	Variants              map[string]MaterialVariant
	Assignments           map[string]PartMaterialAssignment
}

func (s *Store) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	ready := s.readyLocked(QueueAutomation)
	failed := map[string]bool{}
	for name, state := range s.refreshes {
		if state.delay > 0 {
			failed[name] = true
		}
	}
	return Snapshot{RevisionDone: s.watchRevision(), Failed: failed, Generation: s.generation, Revision: s.revision, Revisions: maps.Clone(s.revisions),
		LowKnown: s.lowKnown, LowPriority: s.lowPriority, Ready: ready, FilamentReady: s.readyLocked(FilamentAutomation),
		Pending: sortedPrintJobCopies(s.jobs), Active: sortedPrintJobCopies(s.activeJobs),
		Printers: cloneRows(s.printers, copyPrinter), Slots: cloneRows(s.slots, copySlot),
		Materials: maps.Clone(s.materials), Variants: cloneRows(s.variants, copyVariant), Assignments: maps.Clone(s.assignments)}
}

func cloneRows[T any](rows map[string]T, clone func(T) T) map[string]T {
	out := make(map[string]T, len(rows))
	for id, row := range rows {
		out[id] = clone(row)
	}
	return out
}

func copyPrinter(p Printer) Printer {
	p.Tags = slices.Clone(p.Tags)
	p.PrintingJobID = copyStringPtr(p.PrintingJobID)
	return p
}

func copySlot(p PrinterSlot) PrinterSlot {
	p.MaterialID = copyStringPtr(p.MaterialID)
	p.VariantID = copyStringPtr(p.VariantID)
	p.InstanceID = copyStringPtr(p.InstanceID)
	return p
}

func copyVariant(v MaterialVariant) MaterialVariant { v.Color = copyStringPtr(v.Color); return v }

// SubscribeChanges coalesces notifications without blocking the stream.
// The subscriber should take a fresh Snapshot on receipt.
func (s *Store) SubscribeChanges() (<-chan Change, func()) {
	ch := make(chan Change, 1)
	s.mu.Lock()
	s.listeners[ch] = true
	s.mu.Unlock()
	return ch, func() { s.mu.Lock(); delete(s.listeners, ch); s.mu.Unlock() }
}

func (s *Store) publish(change Change) {
	// A recovered collection permits new passes only. Cancel the affected
	// epochs before waking subscribers, including on malformed MQTT events.
	if change&HealthChanged != 0 {
		for kind, epoch := range s.automation {
			if epoch.cancel != nil && !s.readyLocked(AutomationKind(kind)) {
				epoch.cancel()
				s.automation[kind] = automationEpoch{}
			}
		}
	}
	if s.revisionDone != nil {
		close(s.revisionDone)
		s.revisionDone = nil
	}
	s.revision++
	s.revisions[change]++
	for ch := range s.listeners {
		changed := change
		select {
		case prev := <-ch:
			changed |= prev
		default:
		}
		ch <- changed
	}
}

// AutomationStatusText follows the queue gate, independent of optional display reads.
func (s *Store) AutomationStatusText() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.outage != nil || (s.connection != nil && s.connection.Err() != nil):
		return "Connection lost · Automation paused"
	case s.paused || s.draining || s.recoveringJobs > 0 || s.connection == nil:
		return "Synchronizing data"
	case !s.readyLocked(QueueAutomation):
		return "Incomplete data · Automation paused"
	default:
		return ""
	}
}

func (s *Store) readyLocked(kind AutomationKind) bool {
	if s.paused || s.draining || s.recoveringJobs > 0 || !s.queueReady || s.connection == nil || s.connection.Err() != nil {
		return false
	}
	for collection := range s.repair {
		if collection == partAssignmentsEntity {
			continue
		}
		if kind == QueueAutomation && (collection == materialsEntity || collection == materialVariantsEntity) {
			continue
		}
		return false
	}
	for name, state := range s.refreshes {
		if state.delay == 0 || name == "settings" || name == partAssignmentsEntity {
			continue
		}
		if kind == QueueAutomation && (name == materialsEntity || name == materialVariantsEntity) {
			continue
		}
		return false
	}
	return true
}

// Malformed stream events invalidate only the affected collection. The two
// job indexes share one topic and both need reconciliation.
func (s *Store) scheduleRepair(collection string) {
	if s.connection == nil || s.connection.Err() != nil {
		return
	}
	if collection == printJobsEntity {
		s.scheduleRepair(activePrintJobsEntity)
	}
	s.repairSequence++
	s.repair[collection] = s.repairSequence
	// Only events after this trigger can override its repair. In-flight
	// reads keep their own touched rows until their responses arrive.
	s.repairEvents[collection] = map[string]map[string]fieldChange{}
	s.publish(HealthChanged)
	s.startRefresh(s.connection, collection)
}

type repairTargetKey struct{}

// Another refresh may complete a repair before its worker even begins.
func (s *Store) staleRepair(ctx context.Context, collection string, started uint64) bool {
	target, worker := ctx.Value(repairTargetKey{}).(uint64)
	return started != s.repair[collection] || worker && started != target
}

func (s *Store) repaired(collection string, target uint64) {
	if target != 0 && s.repair[collection] == target {
		// Rows returned by this repair already consumed their patches. Omitted
		// IDs must not replay old fields onto a later, unrelated baseline.
		if collection != partAssignmentsEntity {
			clear(s.pendingRows[collection])
		}
		delete(s.repair, collection)
		delete(s.repairEvents, collection)
		s.publish(HealthChanged)
	}
}

// Caller holds s.mu.
func (s *Store) watchRevision() <-chan struct{} {
	if s.revisionDone == nil {
		s.revisionDone = make(chan struct{})
	}
	return s.revisionDone
}

// ApplyReservation records confirmed tags before another scheduling pass
// can retry them. Intervening changes end the pass, but only lifecycle or
// tag changes prevent merging confirmed tags into the latest pending job.
func (s *Store) ApplyReservation(revision uint64, tags map[string]map[string]string, write func() error) (uint64, <-chan struct{}, error) {
	s.mu.Lock()
	if revision != s.revision || !s.readyLocked(QueueAutomation) {
		s.mu.Unlock()
		return revision, nil, context.Canceled
	}
	read := s.trackJobs()
	read.scope = jobReservation
	s.mu.Unlock()
	err := write()
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.jobReads, read)
	if err != nil || s.staleRead(read.stamp) {
		return revision, nil, err
	}
	current := revision == s.revision
	for id, desired := range tags {
		job, ok := s.jobs[id]
		if !ok || read.touched[id] {
			continue
		}
		job.RequiredPrinterTags = desired
		s.writeJob(nil, id, job)
	}
	if !current {
		return revision, nil, nil
	}
	return s.revision, s.watchRevision(), nil
}
