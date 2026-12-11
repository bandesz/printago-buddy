package printago

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"sort"
	"sync"
	"time"
)

const (
	printJobsEntity        = "print_jobs"
	activePrintJobsEntity  = "active_print_jobs"
	printersEntity         = "printers"
	printerSlotsEntity     = "printer_slots"
	materialsEntity        = "materials"
	materialVariantsEntity = "material_variants"
	partAssignmentsEntity  = "part_material_assignments"
	applyIdleWait          = 200 * time.Millisecond
	refreshShortInterval   = time.Minute
	refreshLongInterval    = 5 * time.Minute
	refreshStatusInterval  = time.Second
	dataStaleText          = "Data is stale"
)

// Not-loaded getter errors. Poll treats these as a skipped read.
var (
	// ErrPrintJobsNotLoaded is returned when print jobs have not been loaded.
	ErrPrintJobsNotLoaded = errors.New("print jobs not loaded")
	// ErrPrintersNotLoaded is returned when printers have not been loaded.
	ErrPrintersNotLoaded = errors.New("printers not loaded")
	// ErrPrinterSlotsNotLoaded is returned when printer slots have not been loaded.
	ErrPrinterSlotsNotLoaded = errors.New("printer slots not loaded")
	// ErrMaterialsNotLoaded is returned when materials have not been loaded.
	ErrMaterialsNotLoaded = errors.New("materials not loaded")
	// ErrMaterialVariantsNotLoaded is returned when material variants have not been loaded.
	ErrMaterialVariantsNotLoaded = errors.New("material variants not loaded")
	// ErrActivePrintJobsNotLoaded is returned when active print jobs have not been loaded.
	ErrActivePrintJobsNotLoaded = errors.New("active print jobs not loaded")
)

var notLoadedError = map[string]error{
	printJobsEntity:        ErrPrintJobsNotLoaded,
	printersEntity:         ErrPrintersNotLoaded,
	printerSlotsEntity:     ErrPrinterSlotsNotLoaded,
	materialsEntity:        ErrMaterialsNotLoaded,
	materialVariantsEntity: ErrMaterialVariantsNotLoaded,
}

// readStamp is the generation and snapshot epoch at the start of a refresh read.
type readStamp struct {
	generation uint64
	epoch      uint64
}

// Store holds rows applied from entity messages.
type Store struct {
	jobs          map[string]PrintJob
	activeJobs    map[string]PrintJob
	telemetry     map[string]PrintTelemetry
	activeKnown   bool
	printers      map[string]Printer
	slots         map[string]PrinterSlot
	materials     map[string]Material
	variants      map[string]MaterialVariant
	assignments   map[string]PartMaterialAssignment
	mqttAt        map[string]time.Time
	restAt        map[string]time.Time
	loadErr       map[string]error
	partBuildAt   time.Time
	paused        bool
	generation    uint64
	epoch         uint64
	queue         []queuedMessage
	idleWait      time.Duration
	onChange      func()
	shortEvery    time.Duration
	longEvery     time.Duration
	statusEvery   time.Duration
	announced     string
	wake          chan struct{}
	touched       map[string]map[string]struct{}
	readyHold     map[string]bool
	jobStatusHold map[string]string
	inner         ClientInterface
	now           func() time.Time
	mu            sync.Mutex
}

var _ ClientInterface = (*Store)(nil)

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
		jobs:          map[string]PrintJob{},
		activeJobs:    map[string]PrintJob{},
		telemetry:     map[string]PrintTelemetry{},
		printers:      map[string]Printer{},
		slots:         map[string]PrinterSlot{},
		materials:     map[string]Material{},
		variants:      map[string]MaterialVariant{},
		assignments:   map[string]PartMaterialAssignment{},
		mqttAt:        map[string]time.Time{},
		restAt:        map[string]time.Time{},
		loadErr:       map[string]error{},
		paused:        true,
		idleWait:      applyIdleWait,
		shortEvery:    refreshShortInterval,
		longEvery:     refreshLongInterval,
		statusEvery:   refreshStatusInterval,
		wake:          make(chan struct{}, 1),
		touched:       map[string]map[string]struct{}{},
		readyHold:     map[string]bool{},
		jobStatusHold: map[string]string{},
		inner:         inner,
		now:           time.Now,
	}
	go s.runApply()
	return s
}

func (s *Store) GetPrinters(context.Context) ([]Printer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.gatingError(printersEntity); err != nil {
		return nil, err
	}
	out := make([]Printer, 0, len(s.printers))
	for _, row := range s.printers {
		if row.Tags != nil {
			tags := make([]string, len(row.Tags))
			copy(tags, row.Tags)
			row.Tags = tags
		}
		out = append(out, row)
	}
	return out, nil
}

func (s *Store) GetPrinterSlots(context.Context) ([]PrinterSlot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.gatingError(printerSlotsEntity); err != nil {
		return nil, err
	}
	out := make([]PrinterSlot, 0, len(s.slots))
	for _, row := range s.slots {
		out = append(out, row)
	}
	return out, nil
}

func (s *Store) GetMaterials(context.Context) ([]Material, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.gatingError(materialsEntity); err != nil {
		return nil, err
	}
	out := make([]Material, 0, len(s.materials))
	for _, row := range s.materials {
		out = append(out, row)
	}
	return out, nil
}

func (s *Store) GetMaterialVariants(context.Context) ([]MaterialVariant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.gatingError(materialVariantsEntity); err != nil {
		return nil, err
	}
	out := make([]MaterialVariant, 0, len(s.variants))
	for _, row := range s.variants {
		out = append(out, row)
	}
	return out, nil
}

func (s *Store) UpdatePrinterTags(ctx context.Context, printerID string, tags []string) error {
	return s.inner.UpdatePrinterTags(ctx, printerID, tags)
}

func (s *Store) ConfirmPrinterReady(ctx context.Context, printerID string, ready bool) error {
	if err := s.inner.ConfirmPrinterReady(ctx, printerID, ready); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.printers[printerID]
	if !ok {
		return nil
	}
	row.ConfirmedReady = ready
	s.printers[printerID] = row
	s.readyHold[printerID] = ready
	return nil
}

func (s *Store) GetPrintJobs(context.Context) ([]PrintJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.gatingError(printJobsEntity); err != nil {
		return nil, err
	}
	return sortedPrintJobCopies(s.jobs), nil
}

// GetPrintJob returns the active row when that id is active, otherwise the
// pending row. A miss returns an error and does not call REST.
func (s *Store) GetPrintJob(_ context.Context, id string) (PrintJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if job, ok := s.activeJobs[id]; ok {
		return copyPrintJob(job), nil
	}
	if job, ok := s.jobs[id]; ok {
		return copyPrintJob(job), nil
	}
	return PrintJob{}, errors.New("print job not found")
}

func (s *Store) GetPrintJobsByStatus(ctx context.Context, status string) ([]PrintJob, error) {
	return s.inner.GetPrintJobsByStatus(ctx, status)
}

// GetPrintJobTelemetry returns the cached sample for id. A missing id returns
// the zero value and a nil error. It does not call REST.
func (s *Store) GetPrintJobTelemetry(_ context.Context, id string) (PrintTelemetry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sample, ok := s.telemetry[id]
	if !ok {
		return PrintTelemetry{}, nil
	}
	return copyPrintTelemetry(sample), nil
}

// GetActivePrintJobs returns copies of the active map, ordered by queueOrder
// then id. It does not call REST. MQTT rows are returned once an active status
// has been stored. Before the first REST attempt the error is
// ErrActivePrintJobsNotLoaded. After a failed first attempt the error is that
// REST error. After the first successful fill the map is returned, including
// when it is empty.
func (s *Store) GetActivePrintJobs(context.Context) ([]PrintJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeKnown || !s.restAt[activePrintJobsEntity].IsZero() {
		return sortedPrintJobCopies(s.activeJobs), nil
	}
	if err := s.loadErr[activePrintJobsEntity]; err != nil {
		return nil, err
	}
	return nil, ErrActivePrintJobsNotLoaded
}

func (s *Store) GetPartMaterialAssignments(_ context.Context, partID string) ([]PartMaterialAssignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PartMaterialAssignment, 0)
	for _, row := range s.assignments {
		if row.PartID == partID {
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *Store) CancelPrintJob(ctx context.Context, jobID string) error {
	if err := s.inner.CancelPrintJob(ctx, jobID); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.jobs, jobID)
	s.dropActiveJob(jobID)
	s.mu.Unlock()
	return nil
}

func (s *Store) PausePrintJob(ctx context.Context, jobID string) error {
	if err := s.inner.PausePrintJob(ctx, jobID); err != nil {
		return err
	}
	s.holdActiveStatus(jobID, "paused")
	return nil
}

func (s *Store) ResumePrintJob(ctx context.Context, jobID string) error {
	if err := s.inner.ResumePrintJob(ctx, jobID); err != nil {
		return err
	}
	s.holdActiveStatus(jobID, "printing")
	return nil
}

func (s *Store) SendPrinterCommand(ctx context.Context, printerID, command string) error {
	return s.inner.SendPrinterCommand(ctx, printerID, command)
}

func (s *Store) SetChamberLight(ctx context.Context, printerID string, on bool) error {
	return s.inner.SetChamberLight(ctx, printerID, on)
}

// holdActiveStatus records status for an id already in the active map.
// The caller does not hold s.mu. An id that is not active does not create a row.
func (s *Store) holdActiveStatus(jobID, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.activeJobs[jobID]
	if !ok {
		return
	}
	job.Status = status
	s.activeJobs[jobID] = job
	s.jobStatusHold[jobID] = status
}

func (s *Store) PrioritizePrintJob(ctx context.Context, jobID string) error {
	return s.inner.PrioritizePrintJob(ctx, jobID)
}

func (s *Store) UpdatePrintJobTags(ctx context.Context, jobID string, tags map[string]string) error {
	return s.inner.UpdatePrintJobTags(ctx, jobID, tags)
}

func (s *Store) SetPrintJobUserTags(ctx context.Context, printJobIDs, add, remove []string) error {
	return s.inner.SetPrintJobUserTags(ctx, printJobIDs, add, remove)
}

func (s *Store) GetStoreSettings(ctx context.Context) (StoreSettings, error) {
	return s.inner.GetStoreSettings(ctx)
}

func (s *Store) UpdateStoreSettings(ctx context.Context, update StoreSettingsUpdate) error {
	return s.inner.UpdateStoreSettings(ctx, update)
}

func (s *Store) GroupMatching(ctx context.Context, printJobIDs []string) (GroupMatchingResult, error) {
	return s.inner.GroupMatching(ctx, printJobIDs)
}

func (s *Store) MatchingTroubleshoot(ctx context.Context, printJobID string) (MatchingTroubleshootResult, error) {
	return s.inner.MatchingTroubleshoot(ctx, printJobID)
}

func (s *Store) RunQueue(ctx context.Context) error {
	return s.inner.RunQueue(ctx)
}

func (s *Store) gatingError(collection string) error {
	if !s.restAt[collection].IsZero() {
		return nil
	}
	if err := s.loadErr[collection]; err != nil {
		return err
	}
	return notLoadedError[collection]
}

// staleRead reports whether this refresh started before the current generation
// or before Connected committed that generation. The caller holds s.mu.
func (s *Store) staleRead(stamp readStamp) bool {
	return s.generation != stamp.generation || s.epoch != stamp.epoch
}

// rememberRead keeps the first REST error for a collection that has never succeeded.
// A nil error clears that memory. The caller holds s.mu.
func (s *Store) rememberRead(collection string, err error) {
	if err == nil {
		delete(s.loadErr, collection)
		return
	}
	if !s.restAt[collection].IsZero() {
		return
	}
	if _, ok := s.loadErr[collection]; ok {
		return
	}
	s.loadErr[collection] = err
}

func sortedPrintJobCopies(jobs map[string]PrintJob) []PrintJob {
	out := make([]PrintJob, 0, len(jobs))
	for _, job := range jobs {
		out = append(out, copyPrintJob(job))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].QueueOrder != out[j].QueueOrder {
			return out[i].QueueOrder < out[j].QueueOrder
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func copyPrintJob(job PrintJob) PrintJob {
	job.ParentJobID = copyStringPtr(job.ParentJobID)
	job.GroupID = copyStringPtr(job.GroupID)
	job.PartID = copyStringPtr(job.PartID)
	job.ThumbnailURI = copyStringPtr(job.ThumbnailURI)
	job.BuildThumbnailURI = copyStringPtr(job.BuildThumbnailURI)
	job.AssignedPrinterID = copyStringPtr(job.AssignedPrinterID)
	job.ErrorMessage = copyStringPtr(job.ErrorMessage)
	job.PrintingStartedAt = copyStringPtr(job.PrintingStartedAt)
	job.RequiredPrinterTags = copyStringMap(job.RequiredPrinterTags)
	job.MaterialAssignments = copyMaterialAssignments(job.MaterialAssignments)
	job.Extensions = copyExtensions(job.Extensions)
	job.PartBuild = copyPartBuild(job.PartBuild)
	return job
}

func copyPartBuild(in *PartBuild) *PartBuild {
	if in == nil {
		return nil
	}
	build := *in
	build.MaterialAssignments = copyMaterialAssignments(in.MaterialAssignments)
	build.PartCopy = copyPartCopy(in.PartCopy)
	return &build
}

func copyPartCopy(in *PartCopy) *PartCopy {
	if in == nil {
		return nil
	}
	out := *in
	out.Metadata = copyPartMetadata(in.Metadata)
	return &out
}

func copyPartMetadata(in *PartMetadata) *PartMetadata {
	if in == nil {
		return nil
	}
	out := *in
	if in.Plates != nil {
		out.Plates = make([]PartPlate, len(in.Plates))
		for i, plate := range in.Plates {
			plate.FilamentIDs = append([]string(nil), plate.FilamentIDs...)
			out.Plates[i] = plate
		}
	}
	return &out
}

func copyExtensions(in *PrintJobExtensions) *PrintJobExtensions {
	if in == nil {
		return nil
	}
	out := *in
	if in.ThreeMF != nil {
		plate := *in.ThreeMF
		out.ThreeMF = &plate
	}
	return &out
}

func copyStringPtr(in *string) *string {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

func copyStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func copyMaterialAssignments(in MaterialAssignments) MaterialAssignments {
	if in == nil {
		return nil
	}
	out := make(MaterialAssignments, len(in))
	for key, specs := range in {
		copied := make([]MaterialSpec, len(specs))
		copy(copied, specs)
		out[key] = copied
	}
	return out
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

	activePrinters := printers
	if printersErr != nil {
		activePrinters = s.storedPrinters()
	}
	activeJobs, activeErr := s.readActivePrintJobs(ctx, activePrinters)
	var fetched map[string]telemetryResult
	if activeErr == nil {
		fetched = s.fetchTelemetry(ctx, activeJobs)
	}

	var partIDs []string
	switch {
	case jobsErr != nil:
		partIDs = s.storedPartIDs()
	case activeErr != nil:
		partIDs = unionPartIDs(partIDsFromJobs(jobs), s.storedActivePartIDs())
	default:
		partIDs = unionPartIDs(partIDsFromJobs(jobs), partIDsFromJobs(activeJobs))
	}
	assignments, assignmentsErr := s.readAssignments(ctx, partIDs)

	s.mu.Lock()
	if s.generation != gen {
		s.mu.Unlock()
		return
	}
	now := s.now()
	if printersErr == nil {
		s.replacePrinters(indexByID(printers, func(row Printer) string { return row.ID }))
		s.restAt[printersEntity] = now
	}
	s.rememberRead(printersEntity, printersErr)
	if slotsErr == nil {
		s.slots = indexByID(slots, func(row PrinterSlot) string { return row.ID })
		s.restAt[printerSlotsEntity] = now
	}
	s.rememberRead(printerSlotsEntity, slotsErr)
	if materialsErr == nil {
		s.materials = indexByID(materials, func(row Material) string { return row.ID })
		s.restAt[materialsEntity] = now
	}
	s.rememberRead(materialsEntity, materialsErr)
	if variantsErr == nil {
		s.variants = indexByID(variants, func(row MaterialVariant) string { return row.ID })
		s.restAt[materialVariantsEntity] = now
	}
	s.rememberRead(materialVariantsEntity, variantsErr)
	if jobsErr == nil {
		s.jobs = indexByID(jobs, func(row PrintJob) string { return row.ID })
		s.restAt[printJobsEntity] = now
		s.partBuildAt = now
	}
	s.rememberRead(printJobsEntity, jobsErr)
	if activeErr == nil {
		s.activeJobs = s.applyActiveHolds(mergeJobMap(s.activeJobs, activeJobs, map[string]struct{}{}), nil)
		s.restAt[activePrintJobsEntity] = now
		s.activeKnown = true
		s.storeTelemetry(s.activeJobs, fetched)
	}
	s.rememberRead(activePrintJobsEntity, activeErr)
	if assignmentsErr == nil {
		s.assignments = indexByID(assignments, func(row PartMaterialAssignment) string { return row.ID })
		s.restAt[partAssignmentsEntity] = now
	}
	s.epoch++
	s.paused = false
	var notify func()
	if len(s.queue) == 0 {
		notify = s.onChange
	}
	s.signal()
	s.mu.Unlock()
	if notify != nil {
		notify()
	}
}

// RefreshActivePrintJobs reads printing, paused, and sending-to-printer jobs,
// then one job per stored printingJobId missing from that result. A 404 omits
// that id. Any other error keeps the previous active map, clock, and telemetry.
// On success it caches telemetry for printing, paused, sending-to-printer, and
// failed jobs. One id's error keeps that id's previous sample.
func (s *Store) RefreshActivePrintJobs(ctx context.Context) {
	stamp, printers := s.beginActiveRead()
	jobs, err := s.readActivePrintJobs(ctx, printers)
	s.mu.Lock()
	touched := s.takeTouched(activePrintJobsEntity)
	if s.staleRead(stamp) {
		s.mu.Unlock()
		return
	}
	if err != nil {
		s.rememberRead(activePrintJobsEntity, err)
		s.mu.Unlock()
		return
	}
	s.activeJobs = s.applyActiveHolds(mergeJobMap(s.activeJobs, jobs, touched), touched)
	s.restAt[activePrintJobsEntity] = s.now()
	s.activeKnown = true
	s.rememberRead(activePrintJobsEntity, nil)
	targets := jobSlice(s.activeJobs)
	committed := readStamp{generation: s.generation, epoch: s.epoch}
	s.mu.Unlock()

	fetched := s.fetchTelemetry(ctx, targets)

	s.mu.Lock()
	if !s.staleRead(committed) {
		s.storeTelemetry(s.activeJobs, fetched)
	}
	s.mu.Unlock()
	s.changed()
}

// beginActiveRead opens the active-job touch window and copies the printers
// whose printingJobId values this refresh will fill. The caller does not hold s.mu.
func (s *Store) beginActiveRead() (readStamp, []Printer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.touched[activePrintJobsEntity] = map[string]struct{}{}
	return readStamp{generation: s.generation, epoch: s.epoch}, s.printerList()
}

func (s *Store) storedPrinters() []Printer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.printerList()
}

// printerList copies the stored printers. The caller holds s.mu.
func (s *Store) printerList() []Printer {
	out := make([]Printer, 0, len(s.printers))
	for _, row := range s.printers {
		out = append(out, row)
	}
	return out
}

// readActivePrintJobs loads the active list, then each stored printingJobId
// that the list omitted. A 404 omits that id. Any other error fails the read.
func (s *Store) readActivePrintJobs(ctx context.Context, printers []Printer) ([]PrintJob, error) {
	jobs, err := s.inner.GetActivePrintJobs(ctx)
	if err != nil {
		return nil, err
	}
	have := make(map[string]struct{}, len(jobs))
	for _, job := range jobs {
		have[job.ID] = struct{}{}
	}
	ordered := append([]Printer(nil), printers...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	for _, printer := range ordered {
		id := printingJobID(printer)
		if id == "" {
			continue
		}
		if _, ok := have[id]; ok {
			continue
		}
		job, jobErr := s.inner.GetPrintJob(ctx, id)
		if jobErr != nil {
			if isMissingPrintJob(jobErr) {
				have[id] = struct{}{}
				continue
			}
			return nil, jobErr
		}
		have[id] = struct{}{}
		jobs = append(jobs, job)
	}
	return jobs, nil
}

type telemetryResult struct {
	sample PrintTelemetry
	err    error
}

func telemetryStatus(status string) bool {
	switch status {
	case "printing", "paused", "sending-to-printer", "failed":
		return true
	default:
		return false
	}
}

func jobSlice(jobs map[string]PrintJob) []PrintJob {
	out := make([]PrintJob, 0, len(jobs))
	for _, job := range jobs {
		out = append(out, job)
	}
	return out
}

// fetchTelemetry reads the latest sample for each qualifying job. The caller
// does not hold s.mu. A per-id error is returned with that id and does not
// stop the others.
func (s *Store) fetchTelemetry(ctx context.Context, jobs []PrintJob) map[string]telemetryResult {
	latest := make(map[string]PrintJob, len(jobs))
	for _, job := range jobs {
		latest[job.ID] = job
	}
	ids := make([]string, 0, len(latest))
	for id, job := range latest {
		if telemetryStatus(job.Status) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	out := make(map[string]telemetryResult, len(ids))
	for _, id := range ids {
		sample, err := s.inner.GetPrintJobTelemetry(ctx, id)
		out[id] = telemetryResult{sample: sample, err: err}
	}
	return out
}

// storeTelemetry keeps a current id's new sample, or its previous sample when
// that read failed. An id that is no longer current is dropped. The caller holds s.mu.
func (s *Store) storeTelemetry(current map[string]PrintJob, fetched map[string]telemetryResult) {
	next := make(map[string]PrintTelemetry, len(current))
	for id := range current {
		result, ok := fetched[id]
		if ok && result.err == nil {
			next[id] = copyPrintTelemetry(result.sample)
			continue
		}
		if prev, exists := s.telemetry[id]; exists {
			next[id] = prev
		}
	}
	s.telemetry = next
}

func copyPrintTelemetry(in PrintTelemetry) PrintTelemetry {
	out := PrintTelemetry{
		Percent:       copyFloat64(in.Percent),
		TimeRemaining: copyFloat64(in.TimeRemaining),
	}
	if in.Event != nil {
		event := *in.Event
		out.Event = &event
	}
	return out
}

func copyFloat64(v *float64) *float64 {
	if v == nil {
		return nil
	}
	copied := *v
	return &copied
}

func printingJobID(printer Printer) string {
	if printer.PrintingJobID == nil {
		return ""
	}
	return *printer.PrintingJobID
}

func isMissingPrintJob(err error) bool {
	var api *APIError
	if !errors.As(err, &api) {
		return false
	}
	return api.Status == 404
}

// RefreshPrintJobs reads print jobs outside the lock and merges them.
// Job ids applied while the read is in flight keep their MQTT fields.
func (s *Store) RefreshPrintJobs(ctx context.Context) {
	stamp := s.beginTouch(printJobsEntity)
	jobs, err := s.inner.GetPrintJobs(ctx)
	s.mu.Lock()
	touched := s.takeTouched(printJobsEntity)
	if s.staleRead(stamp) {
		s.mu.Unlock()
		return
	}
	if err != nil {
		s.rememberRead(printJobsEntity, err)
		s.mu.Unlock()
		return
	}
	s.mergePrintJobs(jobs, touched)
	now := s.now()
	s.restAt[printJobsEntity] = now
	s.partBuildAt = now
	s.rememberRead(printJobsEntity, nil)
	s.mu.Unlock()
	s.changed()
}

// RefreshPartAssignments reads assignments for the current print jobs' part ids.
func (s *Store) RefreshPartAssignments(ctx context.Context) {
	stamp := s.beginTouch(partAssignmentsEntity)
	rows, err := s.readAssignments(ctx, s.storedPartIDs())
	s.mu.Lock()
	touched := s.takeTouched(partAssignmentsEntity)
	if s.staleRead(stamp) {
		s.mu.Unlock()
		return
	}
	if err != nil {
		s.mu.Unlock()
		return
	}
	if len(touched) == 0 {
		s.assignments = indexByID(rows, func(row PartMaterialAssignment) string { return row.ID })
	}
	s.restAt[partAssignmentsEntity] = s.now()
	s.mu.Unlock()
	s.changed()
}

// RefreshPrinters reads printers outside the lock and replaces the stored printers.
func (s *Store) RefreshPrinters(ctx context.Context) {
	s.refreshIndexed(ctx, printersEntity,
		func(ctx context.Context) ([]Printer, error) { return s.inner.GetPrinters(ctx) },
		func(row Printer) string { return row.ID },
		func(rows map[string]Printer) { s.replacePrinters(rows) },
	)
}

// RefreshPrinterSlots reads printer slots outside the lock and replaces the stored slots.
func (s *Store) RefreshPrinterSlots(ctx context.Context) {
	s.refreshIndexed(ctx, printerSlotsEntity,
		func(ctx context.Context) ([]PrinterSlot, error) { return s.inner.GetPrinterSlots(ctx) },
		func(row PrinterSlot) string { return row.ID },
		func(rows map[string]PrinterSlot) { s.slots = rows },
	)
}

// RefreshMaterials reads materials outside the lock and replaces the stored materials.
func (s *Store) RefreshMaterials(ctx context.Context) {
	s.refreshIndexed(ctx, materialsEntity,
		func(ctx context.Context) ([]Material, error) { return s.inner.GetMaterials(ctx) },
		func(row Material) string { return row.ID },
		func(rows map[string]Material) { s.materials = rows },
	)
}

// RefreshMaterialVariants reads material variants outside the lock and replaces the stored variants.
func (s *Store) RefreshMaterialVariants(ctx context.Context) {
	s.refreshIndexed(ctx, materialVariantsEntity,
		func(ctx context.Context) ([]MaterialVariant, error) { return s.inner.GetMaterialVariants(ctx) },
		func(row MaterialVariant) string { return row.ID },
		func(rows map[string]MaterialVariant) { s.variants = rows },
	)
}

func (s *Store) refreshIndexed[T any](
	ctx context.Context,
	collection string,
	read func(context.Context) ([]T, error),
	idOf func(T) string,
	save func(map[string]T),
) {
	stamp := s.beginTouch(collection)
	rows, err := read(ctx)
	s.mu.Lock()
	touched := s.takeTouched(collection)
	if s.staleRead(stamp) {
		s.mu.Unlock()
		return
	}
	if err != nil {
		s.rememberRead(collection, err)
		s.mu.Unlock()
		return
	}
	if len(touched) == 0 {
		save(indexByID(rows, idOf))
	}
	s.restAt[collection] = s.now()
	s.rememberRead(collection, nil)
	s.mu.Unlock()
	s.changed()
}

// beginTouch opens the window of ids applied while this collection is read.
func (s *Store) beginTouch(collection string) readStamp {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.touched[collection] = map[string]struct{}{}
	return readStamp{generation: s.generation, epoch: s.epoch}
}

// takeTouched closes the window and returns the ids applied during it.
// The caller holds s.mu.
func (s *Store) takeTouched(collection string) map[string]struct{} {
	ids := s.touched[collection]
	delete(s.touched, collection)
	if ids == nil {
		return map[string]struct{}{}
	}
	return ids
}

// noteTouched records an id applied while collection's refresh window is open.
// The caller holds s.mu.
func (s *Store) noteTouched(collection, id string) {
	ids := s.touched[collection]
	if ids == nil {
		return
	}
	ids[id] = struct{}{}
}

// noteCollectionTouched records that any row in collection was applied during
// its refresh. Non-job merges only care that the set is non-empty.
func (s *Store) noteCollectionTouched(collection string) {
	s.noteTouched(collection, "*")
}

// mergePrintJobs replaces jobs that were not applied during the fetch.
// A touched id keeps the stored job and copies partBuild and the thumbnail
// URIs from the REST job, including when those REST values are nil.
// Active rows are left in place.
func (s *Store) mergePrintJobs(jobs []PrintJob, touched map[string]struct{}) {
	s.jobs = mergeJobMap(s.jobs, jobs, touched)
}

// mergeJobMap keeps a touched id's stored row, copies partBuild and the
// thumbnail URIs from REST onto that row, replaces every other returned id,
// and drops an id that is in neither set.
func mergeJobMap(stored map[string]PrintJob, jobs []PrintJob, touched map[string]struct{}) map[string]PrintJob {
	next := make(map[string]PrintJob, len(jobs)+len(touched))
	for id, job := range stored {
		if _, ok := touched[id]; ok {
			next[id] = job
		}
	}
	for _, job := range jobs {
		if _, ok := touched[job.ID]; !ok {
			next[job.ID] = job
			continue
		}
		kept, exists := stored[job.ID]
		if !exists {
			continue
		}
		kept.PartBuild = job.PartBuild
		kept.BuildThumbnailURI = job.BuildThumbnailURI
		kept.ThumbnailURI = job.ThumbnailURI
		next[job.ID] = kept
	}
	return next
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

// SetRefreshEvery sets how often Run refreshes short-lived collections,
// long-lived collections, and checks DataStatusText. A non-positive duration
// keeps the current interval. Call it before Run.
func (s *Store) SetRefreshEvery(short, long, status time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if short > 0 {
		s.shortEvery = short
	}
	if long > 0 {
		s.longEvery = long
	}
	if status > 0 {
		s.statusEvery = status
	}
}

// DataStatusText is empty until print jobs, printers, slots, materials, and
// variants have each succeeded. It is "Data is stale" when a started clock
// is older than its interval. The active-job clock is ignored until that
// collection has succeeded once. Telemetry age does not change this text.
func (s *Store) DataStatusText() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, collection := range []string{
		printJobsEntity,
		printersEntity,
		printerSlotsEntity,
		materialsEntity,
		materialVariantsEntity,
	} {
		if s.restAt[collection].IsZero() {
			return ""
		}
	}
	now := s.now()
	activeStale := !s.restAt[activePrintJobsEntity].IsZero() &&
		clockStale(s.restAt[activePrintJobsEntity], s.mqttAt[activePrintJobsEntity], now, refreshShortInterval)
	if clockStale(s.restAt[printersEntity], s.mqttAt[printersEntity], now, refreshShortInterval) ||
		clockStale(s.restAt[printerSlotsEntity], s.mqttAt[printerSlotsEntity], now, refreshShortInterval) ||
		clockStale(s.restAt[partAssignmentsEntity], s.mqttAt[partAssignmentsEntity], now, refreshShortInterval) ||
		clockStale(s.restAt[materialsEntity], s.mqttAt[materialsEntity], now, refreshLongInterval) ||
		clockStale(s.restAt[materialVariantsEntity], s.mqttAt[materialVariantsEntity], now, refreshLongInterval) ||
		timeStale(s.partBuildAt, now, refreshShortInterval) ||
		activeStale {
		return dataStaleText
	}
	return ""
}

func clockStale(rest, mqtt time.Time, now time.Time, limit time.Duration) bool {
	at, ok := newerClock(rest, mqtt)
	if !ok {
		return false
	}
	return now.Sub(at) > limit
}

func newerClock(rest, mqtt time.Time) (time.Time, bool) {
	if rest.IsZero() && mqtt.IsZero() {
		return time.Time{}, false
	}
	if mqtt.After(rest) {
		return mqtt, true
	}
	return rest, true
}

func timeStale(at, now time.Time, limit time.Duration) bool {
	if at.IsZero() {
		return false
	}
	return now.Sub(at) > limit
}

// Run refreshes printers, slots, print jobs, active print jobs, and part
// assignments on the short interval, and materials and variants on the long
// interval. It checks DataStatusText on the status interval and calls OnChange
// when that text changes. It returns when ctx is canceled. Refreshes start
// after one interval.
func (s *Store) Run(ctx context.Context) {
	s.mu.Lock()
	short, long, status := s.shortEvery, s.longEvery, s.statusEvery
	s.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		s.every(ctx, short, s.refreshShort)
	}()
	go func() {
		defer wg.Done()
		s.every(ctx, long, s.refreshLong)
	}()
	go func() {
		defer wg.Done()
		s.every(ctx, status, func(context.Context) { s.announceStatus() })
	}()
	wg.Wait()
}

func (s *Store) every(ctx context.Context, interval time.Duration, fn func(context.Context)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			fn(ctx)
		}
	}
}

func (s *Store) refreshShort(ctx context.Context) {
	s.RefreshPrinters(ctx)
	s.RefreshPrinterSlots(ctx)
	s.RefreshPrintJobs(ctx)
	s.RefreshActivePrintJobs(ctx)
	s.RefreshPartAssignments(ctx)
}

func (s *Store) refreshLong(ctx context.Context) {
	s.RefreshMaterials(ctx)
	s.RefreshMaterialVariants(ctx)
}

func (s *Store) announceStatus() {
	text := s.DataStatusText()
	s.mu.Lock()
	if text == s.announced {
		s.mu.Unlock()
		return
	}
	s.announced = text
	fn := s.onChange
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// changed calls OnChange after a successful refresh. The caller does not hold s.mu.
func (s *Store) changed() {
	s.mu.Lock()
	fn := s.onChange
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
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
	jobs := make([]PrintJob, 0, len(s.jobs)+len(s.activeJobs))
	for _, job := range s.jobs {
		jobs = append(jobs, job)
	}
	for _, job := range s.activeJobs {
		jobs = append(jobs, job)
	}
	return partIDsFromJobs(jobs)
}

func (s *Store) storedActivePartIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	jobs := make([]PrintJob, 0, len(s.activeJobs))
	for _, job := range s.activeJobs {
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

func unionPartIDs(groups ...[]string) []string {
	seen := make(map[string]struct{})
	ids := make([]string, 0)
	for _, group := range groups {
		for _, id := range group {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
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
			s.noteCollectionTouched(suffix)
		}
		return nil
	case "DELETE":
		if s.deleteRows(suffix, msg) {
			s.touch(suffix)
			s.noteCollectionTouched(suffix)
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

// SetNow injects the clock used for collection timestamps and stale text.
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
	s.noteTouched(printJobsEntity, id)
	s.applyActiveFromEntity(id, job, keys)
	return nil
}

func (s *Store) mergePrintJob(id string, fields map[string]fieldChange) (bool, error) {
	wrote, err := s.mergePendingPrintJob(id, fields)
	if err != nil {
		return false, err
	}
	activeWrote, err := s.mergeActivePrintJob(id, fields)
	if err != nil {
		return false, err
	}
	return wrote || activeWrote, nil
}

func (s *Store) mergePendingPrintJob(id string, fields map[string]fieldChange) (bool, error) {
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
	s.noteTouched(printJobsEntity, id)
	return true, nil
}

func (s *Store) mergeActivePrintJob(id string, fields map[string]fieldChange) (bool, error) {
	_, hasStatus := fields["status"]
	prev, inActive := s.activeJobs[id]
	if hasStatus {
		if inActive {
			job, err := mergeRow[PrintJob](prev, id, fields)
			if err != nil {
				return false, err
			}
			keepAbsentPrintJobFields(&job, fieldNews(fields), &prev)
			if !activePrintJobStatus(job.Status) {
				s.dropActiveJob(id)
				s.noteActive(id)
				return true, nil
			}
			s.putActiveJob(id, job)
			s.activeKnown = true
			s.noteActive(id)
			return true, nil
		}
		pending, ok := s.jobs[id]
		if !ok || !activePrintJobStatus(pending.Status) {
			delete(s.jobStatusHold, id)
			return false, nil
		}
		s.putActiveJob(id, pending)
		s.activeKnown = true
		s.noteActive(id)
		return true, nil
	}
	if !inActive {
		return false, nil
	}
	job, err := mergeRow[PrintJob](prev, id, fields)
	if err != nil {
		return false, err
	}
	keepAbsentPrintJobFields(&job, fieldNews(fields), &prev)
	s.activeJobs[id] = copyPrintJob(job)
	s.noteActive(id)
	return true, nil
}

// applyActiveFromEntity updates active membership from one entity replace.
// The caller has already stored job in the pending map. The caller holds s.mu.
func (s *Store) applyActiveFromEntity(id string, job PrintJob, keys map[string]json.RawMessage) {
	if _, ok := keys["status"]; !ok {
		if s.updateActiveIfMember(id, job, keys) {
			s.noteActive(id)
		}
		return
	}
	if !activePrintJobStatus(job.Status) {
		if _, ok := s.activeJobs[id]; ok {
			s.dropActiveJob(id)
			s.noteActive(id)
		} else {
			delete(s.jobStatusHold, id)
		}
		return
	}
	if prev, ok := s.activeJobs[id]; ok {
		keepAbsentPrintJobFields(&job, keys, &prev)
	}
	s.putActiveJob(id, job)
	s.activeKnown = true
	s.noteActive(id)
}

// updateActiveIfMember writes job onto an id that is already active.
// Status stays as stored when the payload omits it. The caller holds s.mu.
func (s *Store) updateActiveIfMember(id string, job PrintJob, keys map[string]json.RawMessage) bool {
	prev, ok := s.activeJobs[id]
	if !ok {
		return false
	}
	keepAbsentPrintJobFields(&job, keys, &prev)
	job.Status = prev.Status
	s.activeJobs[id] = copyPrintJob(job)
	return true
}

func activePrintJobStatus(status string) bool {
	switch status {
	case "printing", "paused", "sending-to-printer", "failed":
		return true
	default:
		return false
	}
}

func fieldNews(fields map[string]fieldChange) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(fields))
	for name, field := range fields {
		out[name] = field.New
	}
	return out
}

func (s *Store) deletePrintJobs(msg entityMessage) bool {
	pending := deleteIDs(s.jobs, msg, func(id string) {
		s.noteTouched(printJobsEntity, id)
	})
	active := deleteIDs(s.activeJobs, msg, func(id string) {
		delete(s.jobStatusHold, id)
		s.noteActive(id)
	})
	return pending || active
}

// noteActive records an active id applied while its refresh window is open
// and moves the active-job mqtt clock. The caller holds s.mu.
func (s *Store) noteActive(id string) {
	s.noteTouched(activePrintJobsEntity, id)
	s.touch(activePrintJobsEntity)
}

func (s *Store) replacePrinters(rows map[string]Printer) {
	for id, row := range rows {
		rows[id] = s.applyReadyHold(id, row)
	}
	s.printers = rows
}

// applyActiveHolds writes jobStatusHold onto active rows replaced from a
// payload. A touched id keeps the row mergeJobMap stored, whose status is
// already held. An id that left the map drops its hold. The caller holds s.mu.
func (s *Store) applyActiveHolds(jobs map[string]PrintJob, touched map[string]struct{}) map[string]PrintJob {
	for id, job := range jobs {
		if _, kept := touched[id]; kept {
			continue
		}
		jobs[id] = s.applyJobStatusHold(id, job)
	}
	for id := range s.jobStatusHold {
		if _, ok := jobs[id]; !ok {
			delete(s.jobStatusHold, id)
		}
	}
	return jobs
}

// applyJobStatusHold writes a posted active status back onto job until a
// decoded status echoes it. The caller holds s.mu.
func (s *Store) applyJobStatusHold(id string, job PrintJob) PrintJob {
	hold, ok := s.jobStatusHold[id]
	if !ok {
		return job
	}
	if job.Status == hold {
		delete(s.jobStatusHold, id)
		return job
	}
	job.Status = hold
	return job
}

// putActiveJob stores job after applying jobStatusHold. The caller holds s.mu.
func (s *Store) putActiveJob(id string, job PrintJob) {
	s.activeJobs[id] = copyPrintJob(s.applyJobStatusHold(id, job))
}

// dropActiveJob removes id from the active map and drops its status hold.
// The caller holds s.mu.
func (s *Store) dropActiveJob(id string) {
	delete(s.activeJobs, id)
	delete(s.jobStatusHold, id)
}

// applyReadyHold writes a posted confirmedReady back onto row until a decoded
// value echoes it. The caller holds s.mu.
func (s *Store) applyReadyHold(id string, row Printer) Printer {
	hold, ok := s.readyHold[id]
	if !ok {
		return row
	}
	if row.ConfirmedReady == hold {
		delete(s.readyHold, id)
		return row
	}
	row.ConfirmedReady = hold
	return row
}

func (s *Store) upsertPrinters(msg entityMessage) (bool, error) {
	changed := false
	for id, raw := range msg.Entities {
		var row Printer
		if err := json.Unmarshal(raw, &row); err != nil {
			return changed, fmt.Errorf("%s: %w", id, err)
		}
		s.printers[id] = s.applyReadyHold(id, row)
		changed = true
	}
	if msg.Action != "UPDATE" {
		return changed, nil
	}
	for id, fields := range msg.Changes {
		if _, ok := msg.Entities[id]; ok {
			continue
		}
		prev, ok := s.printers[id]
		if !ok {
			continue
		}
		row, err := mergeRow(prev, id, fields)
		if err != nil {
			return changed, err
		}
		if _, carries := fields["confirmedReady"]; carries {
			row = s.applyReadyHold(id, row)
		}
		s.printers[id] = row
		changed = true
	}
	return changed, nil
}

func (s *Store) upsertRows(suffix string, msg entityMessage) (bool, error) {
	switch suffix {
	case printersEntity:
		return s.upsertPrinters(msg)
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
		return deleteIDs(s.printers, msg, nil)
	case printerSlotsEntity:
		return deleteIDs(s.slots, msg, nil)
	case materialsEntity:
		return deleteIDs(s.materials, msg, nil)
	case materialVariantsEntity:
		return deleteIDs(s.variants, msg, nil)
	case partAssignmentsEntity:
		return deleteIDs(s.assignments, msg, nil)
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

func deleteIDs[T any](rows map[string]T, msg entityMessage, onRemove func(string)) bool {
	changed := false
	remove := func(id string) {
		if _, ok := rows[id]; !ok {
			return
		}
		delete(rows, id)
		if onRemove != nil {
			onRemove(id)
		}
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

// keepAbsentPrintJobFields copies partBuild, extensions, and the thumbnail
// URIs from prev when present does not contain that key. A present key,
// including null, stays as it was decoded.
func keepAbsentPrintJobFields(job *PrintJob, present map[string]json.RawMessage, prev *PrintJob) {
	if _, ok := present["partBuild"]; !ok {
		job.PartBuild = prev.PartBuild
	}
	if _, ok := present["extensions"]; !ok {
		job.Extensions = prev.Extensions
	}
	if _, ok := present["buildThumbnailUri"]; !ok {
		job.BuildThumbnailURI = prev.BuildThumbnailURI
	}
	if _, ok := present["thumbnailUri"]; !ok {
		job.ThumbnailURI = prev.ThumbnailURI
	}
}
