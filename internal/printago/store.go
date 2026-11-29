package printago

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"time"
)

const (
	printJobsEntity        = "print_jobs"
	printersEntity         = "printers"
	printerSlotsEntity     = "printer_slots"
	materialsEntity        = "materials"
	materialVariantsEntity = "material_variants"
	partAssignmentsEntity  = "part_material_assignments"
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
	now         func() time.Time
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

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{
		jobs:        map[string]PrintJob{},
		printers:    map[string]Printer{},
		slots:       map[string]PrinterSlot{},
		materials:   map[string]Material{},
		variants:    map[string]MaterialVariant{},
		assignments: map[string]PartMaterialAssignment{},
		mqttAt:      map[string]time.Time{},
		now:         time.Now,
	}
}

// Apply stores one entity message. The topic suffix selects the collection.
func (s *Store) Apply(topic string, payload []byte) error {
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
