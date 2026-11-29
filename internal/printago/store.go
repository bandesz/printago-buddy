package printago

import (
	"encoding/json"
	"fmt"
	"path"
)

const printJobsEntity = "print_jobs"

// Store holds print jobs applied from entity messages.
type Store struct {
	jobs map[string]PrintJob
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
	return &Store{jobs: map[string]PrintJob{}}
}

// Apply stores one entity message. The topic suffix selects the collection.
func (s *Store) Apply(topic string, payload []byte) error {
	if path.Base(topic) != printJobsEntity {
		return nil
	}
	var msg entityMessage
	if err := json.Unmarshal(payload, &msg); err != nil {
		return err
	}
	if msg.EntityType != printJobsEntity {
		return nil
	}
	switch msg.Action {
	case "INSERT", "UPDATE":
		return s.upsertPrintJobs(msg)
	case "DELETE":
		s.deletePrintJobs(msg)
		return nil
	default:
		return nil
	}
}

// PrintJobs returns the stored print jobs keyed by id.
func (s *Store) PrintJobs() map[string]PrintJob {
	return s.jobs
}

func (s *Store) upsertPrintJobs(msg entityMessage) error {
	for id, raw := range msg.Entities {
		if err := s.replacePrintJob(id, raw); err != nil {
			return err
		}
	}
	if msg.Action != "UPDATE" {
		return nil
	}
	for id, fields := range msg.Changes {
		if _, ok := msg.Entities[id]; ok {
			continue
		}
		if err := s.mergePrintJob(id, fields); err != nil {
			return err
		}
	}
	return nil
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

func (s *Store) mergePrintJob(id string, fields map[string]fieldChange) error {
	prev, ok := s.jobs[id]
	if !ok {
		return nil
	}
	stored, err := json.Marshal(prev)
	if err != nil {
		return err
	}
	var obj map[string]json.RawMessage
	if err = json.Unmarshal(stored, &obj); err != nil {
		return err
	}
	changed := make(map[string]json.RawMessage, len(fields))
	for name, field := range fields {
		obj[name] = field.New
		changed[name] = field.New
	}
	merged, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	var job PrintJob
	if err = json.Unmarshal(merged, &job); err != nil {
		return fmt.Errorf("print job %s: %w", id, err)
	}
	keepAbsentPrintJobFields(&job, changed, &prev)
	s.jobs[id] = job
	return nil
}

func (s *Store) deletePrintJobs(msg entityMessage) {
	ids := msg.Entities
	if len(ids) == 0 {
		for id := range msg.Changes {
			delete(s.jobs, id)
		}
		return
	}
	for id := range ids {
		delete(s.jobs, id)
	}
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
