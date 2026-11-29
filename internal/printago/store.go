package printago

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"sync"
	"time"
)

const (
	printJobsEntity        = "print_jobs"
	printersEntity         = "printers"
	printerSlotsEntity     = "printer_slots"
	materialsEntity        = "materials"
	materialVariantsEntity = "material_variants"
	partAssignmentsEntity  = "part_material_assignments"
	applyIdleWait          = 200 * time.Millisecond
)

// Store holds rows applied from entity messages.
type Store struct {
	jobs        map[string]PrintJob
	printers    map[string]Printer
	slots       map[string]PrinterSlot
	materials   map[string]Material
	variants    map[string]MaterialVariant
	assignments map[string]PartMaterialAssignment
	mqttAt      map[string]time.Time
	restAt      map[string]time.Time
	partBuildAt time.Time
	paused      bool
	generation  uint64
	queue       []queuedMessage
	idleWait    time.Duration
	onChange    func()
	wake        chan struct{}
	inner       ClientInterface
	now         func() time.Time
	mu          sync.Mutex
}

type queuedMessage struct {
	topic   string
	payload []byte
}

type fieldChange struct {
	New json.RawMessage `json:"new"`
}

type entityMessage struct {
	Action     string                            `json:"action"`
	EntityType string                            `json:"entityType"`
	Entities   map[string]json.RawMessage        `json:"entities"`
	Changes    map[string]map[string]fieldChange `json:"changes"`
}

// NewStore returns an empty store that reads snapshots from inner.
// The apply loop stays paused until Connected stores a snapshot.
func NewStore(inner ClientInterface) *Store {
	s := &Store{
		jobs:        map[string]PrintJob{},
		printers:    map[string]Printer{},
		slots:       map[string]PrinterSlot{},
		materials:   map[string]Material{},
		variants:    map[string]MaterialVariant{},
		assignments: map[string]PartMaterialAssignment{},
		mqttAt:      map[string]time.Time{},
		restAt:      map[string]time.Time{},
		paused:      true,
		idleWait:    applyIdleWait,
		wake:        make(chan struct{}, 1),
		inner:       inner,
		now:         time.Now,
	}
	go s.runApply()
	return s
}

// Connected pauses apply, reads each collection outside the lock, and stores
// every read that succeeded when this call's generation is still current.
func (s *Store) Connected(ctx context.Context) {
	s.mu.Lock()
	s.paused = true
	s.generation++
	gen := s.generation
	s.signal()
	s.mu.Unlock()

	printers, printersErr := s.inner.GetPrinters(ctx)
	slots, slotsErr := s.inner.GetPrinterSlots(ctx)
	materials, materialsErr := s.inner.GetMaterials(ctx)
	variants, variantsErr := s.inner.GetMaterialVariants(ctx)
	jobs, jobsErr := s.inner.GetPrintJobs(ctx)

	var partIDs []string
	if jobsErr != nil {
		partIDs = s.storedPartIDs()
	} else {
		partIDs = partIDsFromJobs(jobs)
	}
	assignments, assignmentsErr := s.readAssignments(ctx, partIDs)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation != gen {
		return
	}
	now := s.now()
	if printersErr == nil {
		s.printers = indexByID(printers, func(row Printer) string { return row.ID })
		s.restAt[printersEntity] = now
	}
	if slotsErr == nil {
		s.slots = indexByID(slots, func(row PrinterSlot) string { return row.ID })
		s.restAt[printerSlotsEntity] = now
	}
	if materialsErr == nil {
		s.materials = indexByID(materials, func(row Material) string { return row.ID })
		s.restAt[materialsEntity] = now
	}
	if variantsErr == nil {
		s.variants = indexByID(variants, func(row MaterialVariant) string { return row.ID })
		s.restAt[materialVariantsEntity] = now
	}
	if jobsErr == nil {
		s.jobs = indexByID(jobs, func(row PrintJob) string { return row.ID })
		s.restAt[printJobsEntity] = now
		s.partBuildAt = now
	}
	if assignmentsErr == nil {
		s.assignments = indexByID(assignments, func(row PartMaterialAssignment) string { return row.ID })
		s.restAt[partAssignmentsEntity] = now
	}
	s.paused = false
	s.signal()
}

// ConnectionLost pauses apply and discards an in-flight snapshot.
func (s *Store) ConnectionLost() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = true
	s.generation++
	s.signal()
}

// Enqueue appends one entity message. It does not apply it.
func (s *Store) Enqueue(topic string, payload []byte) {
	s.mu.Lock()
	s.queue = append(s.queue, queuedMessage{topic: topic, payload: payload})
	s.mu.Unlock()
	s.signal()
}

// SetIdleWait sets how long the apply loop stays idle before OnChange.
func (s *Store) SetIdleWait(d time.Duration) {
	s.mu.Lock()
	s.idleWait = d
	s.mu.Unlock()
}

// SetOnChange sets the function called once an apply burst has been idle.
func (s *Store) SetOnChange(fn func()) {
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

func (s *Store) runApply() {
	for {
		s.applyQueued(s.waitBatch())
		if s.coalesce() {
			s.fireOnChange()
		}
	}
}

func (s *Store) waitBatch() []queuedMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.paused || len(s.queue) == 0 {
		s.mu.Unlock()
		<-s.wake
		s.mu.Lock()
	}
	batch := s.queue
	s.queue = nil
	return batch
}

func (s *Store) applyQueued(batch []queuedMessage) {
	for _, item := range batch {
		_ = s.Apply(item.topic, item.payload)
	}
}

// coalesce reports whether this burst stayed unpaused and quiet for idleWait.
// More queued messages make it return false so the caller applies them first.
func (s *Store) coalesce() bool {
	s.mu.Lock()
	deadline := time.Now().Add(s.idleWait)
	s.mu.Unlock()
	for {
		s.mu.Lock()
		paused := s.paused
		pending := len(s.queue) > 0
		remaining := time.Until(deadline)
		s.mu.Unlock()
		if paused || pending {
			return false
		}
		if remaining <= 0 {
			return true
		}
		timer := time.NewTimer(remaining)
		select {
		case <-timer.C:
		case <-s.wake:
		}
		timer.Stop()
	}
}

func (s *Store) fireOnChange() {
	s.mu.Lock()
	fn := s.onChange
	paused := s.paused
	pending := len(s.queue) > 0
	s.mu.Unlock()
	if paused || pending || fn == nil {
		return
	}
	fn()
}

func (s *Store) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// RESTAt returns the last time that collection was stored from REST.
func (s *Store) RESTAt(collection string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restAt[collection]
}

// PartBuildAt returns the last time print jobs were stored from REST.
func (s *Store) PartBuildAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.partBuildAt
}

// ApplyPaused reports whether apply is paused.
func (s *Store) ApplyPaused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paused
}

func (s *Store) storedPartIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	jobs := make([]PrintJob, 0, len(s.jobs))
	for _, job := range s.jobs {
		jobs = append(jobs, job)
	}
	return partIDsFromJobs(jobs)
}

func partIDsFromJobs(jobs []PrintJob) []string {
	seen := make(map[string]struct{})
	ids := make([]string, 0)
	for _, job := range jobs {
		if job.PartID == nil || *job.PartID == "" {
			continue
		}
		id := *job.PartID
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids
}

func (s *Store) readAssignments(ctx context.Context, partIDs []string) ([]PartMaterialAssignment, error) {
	assignments := make([]PartMaterialAssignment, 0)
	for _, id := range partIDs {
		rows, err := s.inner.GetPartMaterialAssignments(ctx, id)
		if err != nil {
			return nil, err
		}
		assignments = append(assignments, rows...)
	}
	return assignments, nil
}

func indexByID[T any](rows []T, id func(T) string) map[string]T {
	indexed := make(map[string]T, len(rows))
	for _, row := range rows {
		indexed[id(row)] = row
	}
	return indexed
}

// Apply stores one entity message. The topic suffix selects the collection.
func (s *Store) Apply(topic string, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	suffix := path.Base(topic)
	switch suffix {
	case printJobsEntity, printersEntity, printerSlotsEntity, materialsEntity, materialVariantsEntity, partAssignmentsEntity:
	default:
		return nil
	}
	msg, ok := decodeEntity(topic, payload, suffix)
	if !ok {
		return nil
	}
	if suffix == printJobsEntity {
		return s.applyPrintJobs(msg)
	}
	return s.applyRows(suffix, msg)
}

func decodeEntity(topic string, payload []byte, suffix string) (entityMessage, bool) {
	if len(payload) == 0 {
		dropEntity(topic, "empty payload")
		return entityMessage{}, false
	}
	var msg entityMessage
	if err := json.Unmarshal(payload, &msg); err != nil {
		dropEntity(topic, "invalid json")
		return entityMessage{}, false
	}
	if msg.EntityType != suffix {
		dropEntity(topic, "entity type does not match topic")
		return entityMessage{}, false
	}
	switch msg.Action {
	case "INSERT", "UPDATE", "DELETE":
		return msg, true
	default:
		dropEntity(topic, "unknown action")
		return entityMessage{}, false
	}
}

func dropEntity(topic, reason string) {
	slog.Warn("mqtt: dropped message", "topic", topic, "reason", reason)
}

func (s *Store) applyPrintJobs(msg entityMessage) error {
	switch msg.Action {
	case "INSERT", "UPDATE":
		changed, err := s.upsertPrintJobs(msg)
		if err != nil {
			return err
		}
		if changed {
			s.touch(printJobsEntity)
		}
		return nil
	case "DELETE":
		if s.deletePrintJobs(msg) {
			s.touch(printJobsEntity)
		}
		return nil
	default:
		return nil
	}
}

func (s *Store) applyRows(suffix string, msg entityMessage) error {
	switch msg.Action {
	case "INSERT", "UPDATE":
		changed, err := s.upsertRows(suffix, msg)
		if err != nil {
			return err
		}
		if changed {
			s.touch(suffix)
		}
		return nil
	case "DELETE":
		if s.deleteRows(suffix, msg) {
			s.touch(suffix)
		}
		return nil
	default:
		return nil
	}
}

// PrintJobs returns the stored print jobs keyed by id.
func (s *Store) PrintJobs() map[string]PrintJob {
	return s.jobs
}

// Printers returns the stored printers keyed by id.
func (s *Store) Printers() map[string]Printer {
	return s.printers
}

// PrinterSlots returns the stored printer slots keyed by id.
func (s *Store) PrinterSlots() map[string]PrinterSlot {
	return s.slots
}

// Materials returns the stored materials keyed by id.
func (s *Store) Materials() map[string]Material {
	return s.materials
}

// MaterialVariants returns the stored material variants keyed by id.
func (s *Store) MaterialVariants() map[string]MaterialVariant {
	return s.variants
}

// PartMaterialAssignments returns the stored part assignments keyed by assignment id.
func (s *Store) PartMaterialAssignments() map[string]PartMaterialAssignment {
	return s.assignments
}

// SetNow injects the clock Apply reads when a message changes a collection.
func (s *Store) SetNow(now func() time.Time) {
	s.now = now
}

// MQTTAt returns the last time a message changed that collection.
func (s *Store) MQTTAt(collection string) time.Time {
	return s.mqttAt[collection]
}

func (s *Store) touch(collection string) {
	s.mqttAt[collection] = s.now()
}

func (s *Store) upsertPrintJobs(msg entityMessage) (bool, error) {
	changed := false
	for id, raw := range msg.Entities {
		if err := s.replacePrintJob(id, raw); err != nil {
			return changed, err
		}
		changed = true
	}
	if msg.Action != "UPDATE" {
		return changed, nil
	}
	for id, fields := range msg.Changes {
		if _, ok := msg.Entities[id]; ok {
			continue
		}
		wrote, err := s.mergePrintJob(id, fields)
		if err != nil {
			return changed, err
		}
		if wrote {
			changed = true
		}
	}
	return changed, nil
}

func (s *Store) replacePrintJob(id string, raw json.RawMessage) error {
	keys, job, err := decodePrintJob(id, raw)
	if err != nil {
		return err
	}
	if prev, ok := s.jobs[id]; ok {
		keepAbsentPrintJobFields(&job, keys, &prev)
	}
	s.jobs[id] = job
	return nil
}

func (s *Store) mergePrintJob(id string, fields map[string]fieldChange) (bool, error) {
	prev, ok := s.jobs[id]
	if !ok {
		return false, nil
	}
	stored, err := json.Marshal(prev)
	if err != nil {
		return false, err
	}
	var obj map[string]json.RawMessage
	if err = json.Unmarshal(stored, &obj); err != nil {
		return false, err
	}
	changed := make(map[string]json.RawMessage, len(fields))
	for name, field := range fields {
		obj[name] = field.New
		changed[name] = field.New
	}
	merged, err := json.Marshal(obj)
	if err != nil {
		return false, err
	}
	var job PrintJob
	if err = json.Unmarshal(merged, &job); err != nil {
		return false, fmt.Errorf("print job %s: %w", id, err)
	}
	keepAbsentPrintJobFields(&job, changed, &prev)
	s.jobs[id] = job
	return true, nil
}

func (s *Store) deletePrintJobs(msg entityMessage) bool {
	return deleteIDs(s.jobs, msg)
}

func (s *Store) upsertRows(suffix string, msg entityMessage) (bool, error) {
	switch suffix {
	case printersEntity:
		return upsertMap(s.printers, msg, nil)
	case printerSlotsEntity:
		return upsertMap(s.slots, msg, nil)
	case materialsEntity:
		return upsertMap(s.materials, msg, nil)
	case materialVariantsEntity:
		return upsertMap(s.variants, msg, nil)
	case partAssignmentsEntity:
		return upsertMap(s.assignments, msg, func(row PartMaterialAssignment) bool {
			return row.PartID != ""
		})
	default:
		return false, nil
	}
}

func (s *Store) deleteRows(suffix string, msg entityMessage) bool {
	switch suffix {
	case printersEntity:
		return deleteIDs(s.printers, msg)
	case printerSlotsEntity:
		return deleteIDs(s.slots, msg)
	case materialsEntity:
		return deleteIDs(s.materials, msg)
	case materialVariantsEntity:
		return deleteIDs(s.variants, msg)
	case partAssignmentsEntity:
		return deleteIDs(s.assignments, msg)
	default:
		return false
	}
}

func upsertMap[T any](rows map[string]T, msg entityMessage, accept func(T) bool) (bool, error) {
	changed := false
	for id, raw := range msg.Entities {
		var row T
		if err := json.Unmarshal(raw, &row); err != nil {
			return changed, fmt.Errorf("%s: %w", id, err)
		}
		if accept != nil && !accept(row) {
			continue
		}
		rows[id] = row
		changed = true
	}
	if msg.Action != "UPDATE" {
		return changed, nil
	}
	for id, fields := range msg.Changes {
		if _, ok := msg.Entities[id]; ok {
			continue
		}
		prev, ok := rows[id]
		if !ok {
			continue
		}
		row, err := mergeRow(prev, id, fields)
		if err != nil {
			return changed, err
		}
		if accept != nil && !accept(row) {
			continue
		}
		rows[id] = row
		changed = true
	}
	return changed, nil
}

func mergeRow[T any](prev T, id string, fields map[string]fieldChange) (T, error) {
	var zero T
	stored, err := json.Marshal(prev)
	if err != nil {
		return zero, err
	}
	var obj map[string]json.RawMessage
	if err = json.Unmarshal(stored, &obj); err != nil {
		return zero, err
	}
	for name, field := range fields {
		obj[name] = field.New
	}
	merged, err := json.Marshal(obj)
	if err != nil {
		return zero, err
	}
	var row T
	if err = json.Unmarshal(merged, &row); err != nil {
		return zero, fmt.Errorf("%s: %w", id, err)
	}
	return row, nil
}

func deleteIDs[T any](rows map[string]T, msg entityMessage) bool {
	changed := false
	remove := func(id string) {
		if _, ok := rows[id]; !ok {
			return
		}
		delete(rows, id)
		changed = true
	}
	if len(msg.Entities) == 0 {
		for id := range msg.Changes {
			remove(id)
		}
		return changed
	}
	for id := range msg.Entities {
		remove(id)
	}
	return changed
}

func decodePrintJob(id string, raw json.RawMessage) (map[string]json.RawMessage, PrintJob, error) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return nil, PrintJob{}, fmt.Errorf("print job %s: %w", id, err)
	}
	var job PrintJob
	if err := json.Unmarshal(raw, &job); err != nil {
		return nil, PrintJob{}, fmt.Errorf("print job %s: %w", id, err)
	}
	return keys, job, nil
}

// keepAbsentPrintJobFields copies partBuild and the thumbnail URIs from prev
// when present does not contain that key. A present key, including null, stays
// as it was decoded.
func keepAbsentPrintJobFields(job *PrintJob, present map[string]json.RawMessage, prev *PrintJob) {
	if _, ok := present["partBuild"]; !ok {
		job.PartBuild = prev.PartBuild
	}
	if _, ok := present["buildThumbnailUri"]; !ok {
		job.BuildThumbnailURI = prev.BuildThumbnailURI
	}
	if _, ok := present["thumbnailUri"]; !ok {
		job.ThumbnailURI = prev.ThumbnailURI
	}
}
