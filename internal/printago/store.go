package printago

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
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
	pendingReadTimeout     = 10 * time.Second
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
	settingsRead          *settingsRead
	lowKnown, lowPriority bool

	readSequence   uint64
	repairSequence uint64
	revision       uint64
	revisionDone   chan struct{}
	revisions      map[Change]uint64
	listeners      map[chan Change]bool

	jobReads    map[*jobRead]struct{}
	jobs        map[string]PrintJob
	activeJobs  map[string]PrintJob
	telemetry   map[string]PrintTelemetry
	activeKnown bool
	printers    map[string]Printer
	slots       map[string]PrinterSlot
	materials   map[string]Material
	variants    map[string]MaterialVariant
	assignments map[string]PartMaterialAssignment

	assignmentIDs    map[string]map[string]bool
	assignmentLoaded map[string]bool
	partReferences   map[string]int
	assignmentReads  map[string]*assignmentRead
	partDemand       chan struct{}

	notifyingAssignments bool
	assignmentsDirty     bool

	mqttAt        map[string]time.Time
	restAt        map[string]time.Time
	loadErr       map[string]error
	partBuildAt   time.Time
	paused        bool
	lostAt        time.Time
	generation    uint64
	epoch         uint64
	queue         []queuedMessage
	idleWait      time.Duration
	onChange      func()
	shortEvery    time.Duration
	statusEvery   time.Duration
	announced     string
	wake          chan struct{}
	stopApply     bool
	applyDone     chan struct{}
	rowReads      map[*rowRead]bool
	repair        map[string]uint64
	repairing     map[string]bool
	pendingRows   map[string]map[string]map[string]fieldChange
	repairEvents  map[string]map[string]map[string]fieldChange
	readyHold     map[string]bool
	readyPosts    map[string]*readStamp
	jobStatusHold map[string]string
	inner         ClientInterface
	now           func() time.Time
	mu            sync.Mutex

	connection       context.Context
	cancelConnection context.CancelFunc
	outage           context.Context
	automation       [2]automationEpoch
	queueReady       bool
	refreshes        map[string]refreshState
	workers          sync.WaitGroup
	draining         bool
	applyingBatch    bool
	recoveringJobs   int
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
// That opening pause does not record a broker drop.
func NewStore(inner ClientInterface) *Store {
	s := &Store{
		revisions: make(map[Change]uint64), listeners: make(map[chan Change]bool),
		jobReads:    make(map[*jobRead]struct{}),
		jobs:        map[string]PrintJob{},
		activeJobs:  map[string]PrintJob{},
		telemetry:   map[string]PrintTelemetry{},
		printers:    map[string]Printer{},
		slots:       map[string]PrinterSlot{},
		materials:   map[string]Material{},
		variants:    map[string]MaterialVariant{},
		assignments: map[string]PartMaterialAssignment{},

		assignmentIDs:    map[string]map[string]bool{},
		assignmentLoaded: map[string]bool{},
		partReferences:   map[string]int{},
		assignmentReads:  map[string]*assignmentRead{},
		partDemand:       make(chan struct{}, 1),

		mqttAt:      map[string]time.Time{},
		restAt:      map[string]time.Time{},
		loadErr:     map[string]error{},
		paused:      true,
		idleWait:    applyIdleWait,
		refreshes:   map[string]refreshState{},
		shortEvery:  5 * time.Minute,
		statusEvery: refreshStatusInterval,
		wake:        make(chan struct{}, 1),
		applyDone:   make(chan struct{}),
		rowReads:    make(map[*rowRead]bool), repair: map[string]uint64{}, repairing: map[string]bool{},
		pendingRows: map[string]map[string]map[string]fieldChange{
			printersEntity: {}, printerSlotsEntity: {}, materialsEntity: {},
			materialVariantsEntity: {}, partAssignmentsEntity: {},
		},
		repairEvents:  map[string]map[string]map[string]fieldChange{},
		readyHold:     map[string]bool{},
		readyPosts:    map[string]*readStamp{},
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
		row = copyPrinter(row)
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
		out = append(out, copySlot(row))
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
		out = append(out, copyVariant(row))
	}
	return out, nil
}

// Capture all four input versions before the first filament read. Only the
// pass's own confirmed tag updates may advance its expected versions.
type filamentFence struct {
	generation, printers, slots, materials, variants uint64
}

type filamentKey struct{}

func (s *Store) filamentInputs() filamentFence {
	return filamentFence{s.generation, s.revisions[PrintersChanged], s.revisions[SlotsChanged],
		s.revisions[MaterialsChanged], s.revisions[VariantsChanged]}
}

// ErrFilamentInputsChanged ends the pass before another stale write.
var ErrFilamentInputsChanged = errors.New("filament inputs changed")

func (s *Store) UpdatePrinterTags(ctx context.Context, printerID string, tags []string) error {
	expected, _ := ctx.Value(filamentKey{}).(*filamentFence)
	s.mu.Lock()
	before := s.filamentInputs()
	prev, known := s.printers[printerID]
	stale := expected != nil && (*expected != before || !known)
	s.mu.Unlock()
	if stale {
		return ErrFilamentInputsChanged
	}
	if err := AutomationError(ctx); err != nil {
		return err
	}
	if err := s.inner.UpdatePrinterTags(ctx, printerID, tags); err != nil {
		return err
	}
	raw, err := json.Marshal(tags)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.printers[printerID]
	if !known || !ok || s.generation != before.generation || !slices.Equal(prev.Tags, row.Tags) {
		return nil
	}
	s.recordRows(printersEntity, printerID, map[string]fieldChange{"tags": {New: raw}})
	if !slices.Equal(row.Tags, tags) {
		row.Tags = slices.Clone(tags)
		s.printers[printerID] = row
		s.publish(PrintersChanged)
		if expected != nil {
			expected.printers++
		}
	}
	return nil
}

func (s *Store) ConfirmPrinterReady(ctx context.Context, printerID string, ready bool) error {
	s.mu.Lock()
	post := &readStamp{s.generation, s.epoch}
	if _, known := s.printers[printerID]; known {
		s.readyPosts[printerID] = post
	}
	s.mu.Unlock()

	err := s.inner.ConfirmPrinterReady(ctx, printerID, ready)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readyPosts[printerID] != post {
		return err
	}
	delete(s.readyPosts, printerID)
	if err != nil || s.staleRead(*post) {
		return err
	}
	row := s.printers[printerID]
	s.recordRows(printersEntity, printerID, map[string]fieldChange{"confirmedReady": {New: json.RawMessage(strconv.FormatBool(ready))}})
	if row.ConfirmedReady != ready {
		s.publish(PrintersChanged)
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

// GetPrintJob returns the indexed pending or active row. A miss returns an error and does not call REST.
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

func (s *Store) CancelPrintJob(ctx context.Context, jobID string) error {
	return s.patchJob(ctx, jobID, s.inner.CancelPrintJob, func() {
		s.transitionJob(jobID, PrintJob{})
	})
}

func (s *Store) PausePrintJob(ctx context.Context, jobID string) error {
	return s.patchActiveStatus(ctx, jobID, "printing", "paused", s.inner.PausePrintJob)
}

func (s *Store) ResumePrintJob(ctx context.Context, jobID string) error {
	return s.patchActiveStatus(ctx, jobID, "paused", "printing", s.inner.ResumePrintJob)
}

func (s *Store) SendPrinterCommand(ctx context.Context, printerID, command string) error {
	return s.inner.SendPrinterCommand(ctx, printerID, command)
}

func (s *Store) SetChamberLight(ctx context.Context, printerID string, on bool) error {
	return s.inner.SetChamberLight(ctx, printerID, on)
}

func (s *Store) patchActiveStatus(ctx context.Context, jobID, from, to string, patch func(context.Context, string) error) error {
	return s.patchJob(ctx, jobID, patch, func() {
		job := s.activeJobs[jobID]
		if job.Status != from {
			return
		}
		job.Status = to
		s.recordJobRepair(jobID, map[string]fieldChange{"status": {New: json.RawMessage(strconv.Quote(to))}})
		s.writeJob(nil, jobID, job)
		s.jobStatusHold[jobID] = to
	})
}

// An echo and a reversal can both arrive before the PATCH returns.
// Apply the prediction under the lock only if membership and status stayed unchanged.
func (s *Store) patchJob(ctx context.Context, jobID string, patch func(context.Context, string) error, apply func()) error {
	s.mu.Lock()
	read := s.trackJobs()
	read.scope = jobLifecycle
	s.mu.Unlock()

	err := patch(ctx, jobID)

	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.jobReads, read)
	if err != nil || s.staleRead(read.stamp) || read.touched[jobID] {
		return err
	}
	apply()
	return nil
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
	s.recordRefresh(collection, err != nil)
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
// The pause at entry does not record or clear a broker drop. A commit
// unpauses and clears that drop.
func (s *Store) Connected(ctx context.Context) {
	s.ConnectedAfterDrain(ctx, func() {})
}

// ConnectedAfterDrain flushes the session inbox before committing the REST snapshot.
func (s *Store) ConnectedAfterDrain(ctx context.Context, drain func()) {
	s.mu.Lock()
	if ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	s.pauseAutomation()
	s.connection, s.cancelConnection = context.WithCancel(ctx)
	s.publish(HealthChanged)
	ctx = context.WithValue(s.connection, recoveryRequest, true)
	// Keep recovery schedules until snapshot results replace them. A second
	// disconnect can discard this snapshot before it commits.
	s.generation++
	gen := s.generation
	clear(s.repair)
	clear(s.repairing)
	clear(s.repairEvents)
	for _, rows := range s.pendingRows {
		clear(rows)
	}
	clear(s.assignmentReads)
	window := s.trackRows("")
	window.assignmentsDone = make(chan struct{})
	read := s.trackJobs()
	s.signal()
	_, _ = timedRead(ctx, s.readSettingsLocked)

	printers, printersErr := timedRead(ctx, s.inner.GetPrinters)
	slots, slotsErr := timedRead(ctx, s.inner.GetPrinterSlots)
	materials, materialsErr := timedRead(ctx, s.inner.GetMaterials)
	variants, variantsErr := timedRead(ctx, s.inner.GetMaterialVariants)
	jobs, jobsErr := timedRead(ctx, s.inner.GetPrintJobs)

	activePrinters := printers
	if printersErr != nil {
		activePrinters = s.storedPrinters()
	}
	activeJobs, activeErr := timedRead(ctx, func(ctx context.Context) ([]PrintJob, error) { return s.readActivePrintJobs(ctx, activePrinters) })

	var partIDs []string
	switch {
	case jobsErr != nil:
		partIDs = s.storedPartIDs()
	case activeErr != nil:
		partIDs = unionPartIDs(partIDsFromJobs(jobs), s.storedActivePartIDs())
	default:
		partIDs = unionPartIDs(partIDsFromJobs(jobs), partIDsFromJobs(activeJobs))
	}
	assignmentCtx, cancel := context.WithTimeout(ctx, pendingReadTimeout)
	assignments := s.readAssignments(assignmentCtx, partIDs, nil)
	cancel()
	drain()

	s.mu.Lock()
	delete(s.jobReads, read)
	delete(s.rowReads, window)
	close(window.assignmentsDone)
	if s.generation != gen || ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	now := s.now()
	if printersErr == nil {
		s.saveRows(window, printersEntity, indexByID(printers, func(row Printer) string { return row.ID }), &s.printers)
		s.restAt[printersEntity] = now
	}
	s.rememberRead(printersEntity, printersErr)
	if slotsErr == nil {
		s.saveRows(window, printerSlotsEntity, indexByID(slots, func(row PrinterSlot) string { return row.ID }), &s.slots)
		s.restAt[printerSlotsEntity] = now
	}
	s.rememberRead(printerSlotsEntity, slotsErr)
	if materialsErr == nil {
		s.saveRows(window, materialsEntity, indexByID(materials, func(row Material) string { return row.ID }), &s.materials)
		s.restAt[materialsEntity] = now
	}
	s.rememberRead(materialsEntity, materialsErr)
	if variantsErr == nil {
		s.saveRows(window, materialVariantsEntity, indexByID(variants, func(row MaterialVariant) string { return row.ID }), &s.variants)
		s.restAt[materialVariantsEntity] = now
	}
	s.rememberRead(materialVariantsEntity, variantsErr)
	if jobsErr == nil {
		s.replaceJobs(printJobsEntity, jobs, read)
		s.restAt[printJobsEntity] = now
		s.partBuildAt = now
	}
	s.rememberRead(printJobsEntity, jobsErr)
	if activeErr == nil {
		s.replaceJobs(activePrintJobsEntity, activeJobs, read)
		s.restAt[activePrintJobsEntity] = now
		s.activeKnown = true
	}
	s.rememberRead(activePrintJobsEntity, activeErr)
	s.saveAssignments(window, assignments, now)
	s.epoch++
	s.paused = false
	s.signalPartDemand()
	s.applyingBatch = false
	s.recoveringJobs = 0
	s.draining = len(s.queue) > 0
	s.queueReady = true // Per-collection failures gate readiness independently.
	s.lostAt = time.Time{}
	s.publish(HealthChanged)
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
// that id. Any other error keeps the previous active map and clock.
// It does not call GetPrintJobTelemetry.
func (s *Store) RefreshActivePrintJobs(ctx context.Context) {
	_ = s.refreshActivePrintJobs(ctx)
}

func (s *Store) refreshActivePrintJobs(ctx context.Context) error {
	s.mu.Lock()
	read, printers := s.trackJobs(), s.printerList()
	read.list = activePrintJobsEntity
	s.mu.Unlock()
	jobs, err := s.readActivePrintJobs(ctx, printers)
	s.mu.Lock()
	delete(s.jobReads, read)
	if s.staleRead(read.stamp) || read.superseded || s.staleRepair(ctx, read.list, read.repairs[read.list]) || ctx.Err() != nil {
		s.mu.Unlock()
		return errIncompleteRefresh
	}
	if err != nil {
		s.rememberRead(activePrintJobsEntity, err)
		s.mu.Unlock()
		return err
	}
	before := s.revision
	s.replaceJobs(activePrintJobsEntity, jobs, read)
	s.repaired(activePrintJobsEntity, read.repairs[activePrintJobsEntity])
	s.restAt[activePrintJobsEntity] = s.now()
	s.activeKnown = true
	s.rememberRead(activePrintJobsEntity, nil)
	changed := s.revision != before
	s.mu.Unlock()
	if changed {
		s.changed()
	}
	if len(read.touched) != 0 {
		return errIncompleteRefresh
	}
	return nil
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
		job, jobErr := s.inner.GetPrintJob(context.WithValue(ctx, recoveryRequest, true), id)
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
	_ = s.refreshPrintJobs(ctx)
}

func (s *Store) refreshPrintJobs(ctx context.Context) error {
	s.mu.Lock()
	read := s.trackJobs()
	read.list = printJobsEntity
	s.mu.Unlock()
	jobs, err := s.inner.GetPrintJobs(ctx)
	s.mu.Lock()
	delete(s.jobReads, read)
	if s.staleRead(read.stamp) || read.superseded || s.staleRepair(ctx, read.list, read.repairs[read.list]) || ctx.Err() != nil {
		s.mu.Unlock()
		return errIncompleteRefresh
	}
	if err != nil {
		s.rememberRead(printJobsEntity, err)
		s.mu.Unlock()
		return err
	}
	before := s.revision
	s.replaceJobs(printJobsEntity, jobs, read)
	s.repaired(printJobsEntity, read.repairs[printJobsEntity])
	now := s.now()
	s.restAt[printJobsEntity] = now
	s.partBuildAt = now
	s.rememberRead(printJobsEntity, nil)
	changed := s.revision != before
	s.mu.Unlock()
	if changed {
		s.changed()
	}
	if len(read.touched) != 0 {
		return errIncompleteRefresh
	}
	return nil
}

// RefreshPrinters reads printers outside the lock and replaces the stored printers.
func (s *Store) RefreshPrinters(ctx context.Context) {
	_ = s.refreshPrinters(ctx)
}

func (s *Store) refreshPrinters(ctx context.Context) error {
	return s.refreshIndexed(ctx, printersEntity,
		func(ctx context.Context) ([]Printer, error) { return s.inner.GetPrinters(ctx) },
		func(row Printer) string { return row.ID },
		&s.printers,
	)
}

// RefreshPrinterSlots reads printer slots outside the lock and replaces the stored slots.
func (s *Store) RefreshPrinterSlots(ctx context.Context) {
	_ = s.refreshIndexed(ctx, printerSlotsEntity,
		func(ctx context.Context) ([]PrinterSlot, error) { return s.inner.GetPrinterSlots(ctx) },
		func(row PrinterSlot) string { return row.ID },
		&s.slots,
	)
}

// RefreshMaterials reads materials outside the lock and replaces the stored materials.
func (s *Store) RefreshMaterials(ctx context.Context) {
	_ = s.refreshIndexed(ctx, materialsEntity,
		func(ctx context.Context) ([]Material, error) { return s.inner.GetMaterials(ctx) },
		func(row Material) string { return row.ID },
		&s.materials,
	)
}

// RefreshMaterialVariants reads material variants outside the lock and replaces the stored variants.
func (s *Store) RefreshMaterialVariants(ctx context.Context) {
	_ = s.refreshIndexed(ctx, materialVariantsEntity,
		func(ctx context.Context) ([]MaterialVariant, error) { return s.inner.GetMaterialVariants(ctx) },
		func(row MaterialVariant) string { return row.ID },
		&s.variants,
	)
}

func (s *Store) refreshIndexed[T any](
	ctx context.Context,
	collection string,
	read func(context.Context) ([]T, error),
	idOf func(T) string,
	dest *map[string]T,
) error {
	s.mu.Lock()
	window := s.trackRows(collection)
	s.mu.Unlock()
	rows, err := read(ctx)
	s.mu.Lock()
	delete(s.rowReads, window)
	if s.staleRead(window.stamp) || ctx.Err() != nil || window.superseded || s.staleRepair(ctx, collection, window.repair) {
		s.mu.Unlock()
		return errIncompleteRefresh
	}
	s.rememberRead(collection, err)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	before := s.revision
	s.saveRows(window, collection, indexByID(rows, idOf), dest)
	s.restAt[collection] = s.now()
	s.repaired(collection, window.repair)
	changed := s.revision != before
	s.mu.Unlock()
	if changed {
		s.changed()
	}
	if len(window.touched[collection]) != 0 {
		return errIncompleteRefresh
	}
	return nil
}

// A separate window per read preserves deletion fences even for absent rows.
type rowRead struct {
	retiredParts    map[string]bool
	assignmentsDone chan struct{}
	sequence        uint64
	stamp           readStamp
	collection      string
	touched         map[string]map[string]bool
	superseded      bool
	repair          uint64
}

func (s *Store) trackRows(collection string) *rowRead {
	s.readSequence++
	w := &rowRead{sequence: s.readSequence, stamp: readStamp{s.generation, s.epoch}, collection: collection, touched: make(map[string]map[string]bool), repair: s.repair[collection]}
	s.rowReads[w] = true
	return w
}

// A nil patch represents a full replacement or deletion. Subsequent patches
// to that ID already live on the replacement and must not revive REST fields.
func (s *Store) recordRepair(collection, id string, fields map[string]fieldChange) {
	events := s.repairEvents[collection]
	if events == nil {
		return
	}
	prior, seen := events[id]
	if !seen || fields == nil {
		events[id] = maps.Clone(fields)
	} else if prior != nil {
		maps.Copy(prior, fields)
	}
}

func (s *Store) recordRows(collection, id string, fields map[string]fieldChange) {
	delete(s.pendingRows[collection], id)
	s.recordRepair(collection, id, fields)
	for w := range s.rowReads {
		if w.collection != "" && w.collection != collection {
			continue
		}
		if w.touched[collection] == nil {
			w.touched[collection] = map[string]bool{}
		}
		w.touched[collection][id] = true
	}
}

func (s *Store) mergePending[T any](collection, id string, row T) T {
	fields := s.pendingRows[collection][id]
	if fields == nil {
		return row
	}
	merged, err := mergeRow(row, id, fields)
	if err != nil {
		return row
	}
	s.recordRows(collection, id, fields)
	s.touch(collection)
	return merged
}

func (s *Store) saveRows[T any](window *rowRead, collection string, next map[string]T, dest *map[string]T) {
	for w := range s.rowReads {
		if w.collection == collection && w.stamp == window.stamp && w.sequence < window.sequence {
			w.superseded = true
		}
	}
	for id := range s.repairEvents[collection] {
		if window.touched[collection] == nil {
			window.touched[collection] = map[string]bool{}
		}
		window.touched[collection][id] = true
	}
	for id := range window.touched[collection] {
		if fields := s.repairEvents[collection][id]; fields != nil {
			if base, ok := next[id]; ok {
				if merged, err := mergeRow(base, id, fields); err == nil {
					next[id] = merged
					delete(window.touched[collection], id)
					continue
				}
			}
		}
		if row, ok := (*dest)[id]; ok {
			next[id] = row
		} else {
			delete(next, id)
		}
	}
	// The first baseline may come from a concurrent list or the repair itself.
	for id := range s.pendingRows[collection] {
		if row, ok := next[id]; ok {
			next[id] = s.mergePending(collection, id, row)
		}
	}
	if printers, ok := any(next).(map[string]Printer); ok {
		for id := range s.printers {
			if _, exists := printers[id]; !exists {
				s.forgetReady(id)
			}
		}
		for id, p := range printers {
			if !window.touched[collection][id] {
				printers[id] = s.applyReadyHold(id, p)
			}
		}
	}
	if s.restAt[collection].IsZero() || !reflect.DeepEqual(*dest, next) {
		s.publish(collectionChange[collection])
	}
	*dest = next
}

type jobReadScope uint8

const (
	jobAllFields jobReadScope = iota
	jobLifecycle
	jobReservation
)

// Each in-flight job read tracks both indexes, including deletions of absent IDs.
type jobRead struct {
	sequence   uint64
	list       string
	superseded bool
	stamp      readStamp
	touched    map[string]bool
	scope      jobReadScope
	repairs    map[string]uint64
}

func (s *Store) trackJobs() *jobRead {
	s.readSequence++
	read := &jobRead{sequence: s.readSequence, repairs: maps.Clone(s.repair), stamp: readStamp{s.generation, s.epoch}, touched: make(map[string]bool)}
	s.jobReads[read] = struct{}{}
	return read
}

func (s *Store) replaceJobs(collection string, rows []PrintJob, read *jobRead) {
	if s.restAt[collection].IsZero() {
		s.publish(collectionChange[collection])
	}
	for other := range s.jobReads {
		if other.list == collection && other.sequence < read.sequence {
			other.superseded = true
		}
	}
	index := s.jobs
	if collection == activePrintJobsEntity {
		index = s.activeJobs
	}
	next := indexByID(rows, func(job PrintJob) string { return job.ID })
	events := s.repairEvents[collection]
	// Install replacements before retiring omitted jobs so a shared part
	// keeps its cached assignments across job ID changes.
	for id, job := range next {
		// GetPrintJobs is already scoped to pending jobs.
		if job.Status == "" && collection == printJobsEntity {
			job.Status = "pending"
		}
		if fields, changed := events[id]; changed {
			if fields == nil {
				continue
			}
			merged, err := mergeRow(job, id, fields)
			if err != nil {
				continue
			}
			job = merged
		} else if read.touched[id] {
			continue
		}
		s.writeJob(read, id, s.applyJobStatusHold(id, job))
	}
	for id := range index {
		if _, ok := next[id]; ok {
			continue
		}
		if fields, changed := events[id]; changed {
			// Only a replacement, deletion or explicit membership update
			// overrides omission during repair. Metadata can outlive visibility.
			_, status := fields["status"]
			_, hidden := fields["hidden"]
			if fields == nil || status || hidden {
				continue
			}
		} else if read.touched[id] {
			continue
		}
		s.writeJob(read, id, PrintJob{})
	}
}

func (s *Store) pauseAutomation() {
	s.paused = true
	s.outage = nil
	clear(s.automation[:])
	if s.cancelConnection != nil {
		s.cancelConnection()
	}
}

type AutomationKind uint8

const (
	QueueAutomation AutomationKind = iota
	FilamentAutomation
)

type automationEpoch struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func (s *Store) automationConnection(kind AutomationKind) (context.Context, *filamentFence) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.readyLocked(kind) {
		return nil, nil
	}
	epoch := &s.automation[kind]
	if epoch.ctx == nil {
		epoch.ctx, epoch.cancel = context.WithCancel(s.connection)
	}
	if kind == FilamentAutomation {
		inputs := s.filamentInputs()
		return epoch.ctx, &inputs
	}
	return epoch.ctx, nil
}

type connectionKey struct{}

// BeginAutomation binds a pass to the synchronized snapshot it started on.
// Plain REST clients without a store have no stream lifecycle.
func BeginAutomation(ctx context.Context, client ClientInterface, kind AutomationKind) (context.Context, context.CancelFunc, bool) {
	source, ok := client.(interface {
		automationConnection(AutomationKind) (context.Context, *filamentFence)
	})
	if !ok {
		return ctx, func() {}, true
	}
	conn, inputs := source.automationConnection(kind)
	if conn == nil || conn.Err() != nil {
		return ctx, nil, false
	}
	if inputs != nil {
		ctx = context.WithValue(ctx, filamentKey{}, inputs)
	}
	pass, cancel := context.WithCancel(context.WithValue(ctx, connectionKey{}, conn))
	stop := context.AfterFunc(conn, cancel)
	return pass, func() { stop(); cancel() }, true
}

// ConnectionDone identifies the connection owning an automation pass.
func ConnectionDone(ctx context.Context) <-chan struct{} {
	if conn, ok := ctx.Value(connectionKey{}).(context.Context); ok {
		return conn.Done()
	}
	return nil
}

// AutomationError synchronously fences writes even before AfterFunc has run.
func AutomationError(ctx context.Context) error {
	if conn, ok := ctx.Value(connectionKey{}).(context.Context); ok && conn.Err() != nil {
		return conn.Err()
	}
	return ctx.Err()
}

// ConnectionLost pauses apply, records the drop from the store clock, and
// discards an in-flight snapshot. A later call replaces that drop time.
func (s *Store) ConnectionLost() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pauseAutomation()
	s.queue = nil
	s.lostAt = s.now()
	// Keep scoped reads alive until the next snapshot or shutdown. Never
	// use this generation for automation or MQTT delivery.
	clear(s.repairing)
	if !s.stopApply {
		s.outage, s.cancelConnection = context.WithCancel(context.WithValue(context.Background(), recoveryRequest, true))
	}
	s.publish(HealthChanged)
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

// SetRefreshEvery sets how often Run reads pending print jobs and checks
// DataStatusText. The long duration is ignored. A non-positive duration keeps
// the current interval. Call it before Run.
func (s *Store) SetRefreshEvery(short, long, status time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if short > 0 {
		s.shortEvery = short
	}
	if status > 0 {
		s.statusEvery = status
	}
}

// DataStatusText is empty until print jobs, printers, slots, materials, and
// variants have each succeeded. After that it is "Data is stale" when apply
// is paused for a broker drop more than one minute old. An age of one minute
// stays empty. Collection clocks and telemetry age do not change this text.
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
	if s.paused && !s.lostAt.IsZero() && s.now().Sub(s.lostAt) > refreshShortInterval {
		return dataStaleText
	}
	return ""
}

// Run reconciles collections and joins the workers on shutdown.
func (s *Store) Run(ctx context.Context) {
	s.mu.Lock()
	short, status := s.shortEvery, s.statusEvery
	s.mu.Unlock()

	var wg sync.WaitGroup
	wg.Go(func() { s.loadMissingParts(ctx) })
	wg.Add(2)
	go func() {
		defer wg.Done()
		s.every(ctx, min(short, time.Second), s.reconcile)
	}()
	go func() {
		defer wg.Done()
		s.every(ctx, status, func(context.Context) { s.announceStatus() })
	}()
	<-ctx.Done()
	s.mu.Lock()
	s.stopApply = true
	s.pauseAutomation()
	s.generation++ // Interrupt an in-flight batch or coalescing wait.
	s.mu.Unlock()
	s.signal()
	<-s.applyDone
	wg.Wait()
	s.workers.Wait()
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
	defer close(s.applyDone)
	var dirtyGeneration uint64
	dirty := false
	for {
		batch, gen := s.waitBatch()
		if batch == nil {
			return
		}
		s.mu.Lock()
		before := s.revision
		s.mu.Unlock()
		s.applyQueued(batch, gen)
		s.mu.Lock()
		dirty = before != s.revision || (dirty && dirtyGeneration == gen)
		dirtyGeneration = gen
		s.mu.Unlock()
		if dirty && s.coalesce(gen) {
			dirty = !s.fireOnChange(gen)
		}
	}
}

func (s *Store) waitBatch() ([]queuedMessage, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for !s.stopApply && (s.paused || len(s.queue) == 0) {
		s.mu.Unlock()
		<-s.wake
		s.mu.Lock()
	}
	if s.stopApply {
		return nil, 0
	}
	s.applyingBatch = true
	batch := s.queue
	s.queue = nil
	return batch, s.generation
}

func (s *Store) applyQueued(batch []queuedMessage, gen uint64) {
	for _, item := range batch {
		s.mu.Lock()
		if s.generation != gen {
			s.mu.Unlock()
			return
		}
		_ = s.applyLocked(item.topic, item.payload)
		s.mu.Unlock()
	}
	s.mu.Lock()
	if s.generation == gen {
		s.applyingBatch = false
		if s.draining && len(s.queue) == 0 {
			s.draining = false
			s.publish(HealthChanged)
		}
	}
	s.mu.Unlock()
}

// coalesce reports whether this burst stayed unpaused and quiet for idleWait.
// More queued messages make it return false so the caller applies them first.
func (s *Store) coalesce(gen uint64) bool {
	s.mu.Lock()
	deadline := time.Now().Add(s.idleWait)
	s.mu.Unlock()
	for {
		s.mu.Lock()
		paused := s.paused || s.generation != gen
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

func (s *Store) fireOnChange(gen uint64) bool {
	s.mu.Lock()
	fn := s.onChange
	paused := s.paused || s.generation != gen
	pending := len(s.queue) > 0
	s.mu.Unlock()
	if paused || pending {
		return false
	}
	if fn != nil {
		fn()
	}
	return true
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
	return s.applyLocked(topic, payload)
}

func (s *Store) applyLocked(topic string, payload []byte) error {
	suffix := path.Base(topic)
	switch suffix {
	case printJobsEntity, printersEntity, printerSlotsEntity, materialsEntity, materialVariantsEntity, partAssignmentsEntity:
	default:
		return nil
	}
	stamp := readStamp{s.generation, s.epoch}
	msg, ok := decodeEntity(topic, payload, suffix)
	if !ok {
		s.scheduleRepair(suffix)
		return nil
	}
	invalid := len(msg.Entities) == 0 && len(msg.Changes) == 0
	if msg.Action != "DELETE" {
		for id, raw := range msg.Entities {
			if id == "" || len(raw) == 0 || raw[0] != '{' {
				delete(msg.Entities, id)
				invalid = true
			}
		}
		for id, fields := range msg.Changes {
			if _, full := msg.Entities[id]; full {
				continue
			}
			if id == "" || len(fields) == 0 || msg.Action != "UPDATE" {
				delete(msg.Changes, id)
				invalid = true
				continue
			}
			for name, field := range fields {
				if name == "" || len(field.New) == 0 {
					delete(msg.Changes, id)
					invalid = true
					break
				}
			}
		}
	}
	var err error
	if suffix == printJobsEntity {
		err = s.applyPrintJobs(msg)
	} else {
		err = s.applyRows(suffix, msg)
	}
	if invalid {
		err = errors.Join(err, errors.New("invalid MQTT row or missing new value"))
	}
	if err != nil && !s.staleRead(stamp) {
		dropEntity(topic, "invalid entity update")
		s.scheduleRepair(suffix)
	}
	return err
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
		if changed {
			s.touch(printJobsEntity)
		}
		return err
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
	var changed bool
	var err error
	if msg.Action == "DELETE" {
		for id := range msg.Entities {
			s.recordRows(suffix, id, nil)
		}
		if len(msg.Entities) == 0 {
			for id := range msg.Changes {
				s.recordRows(suffix, id, nil)
			}
		}
		changed = s.deleteRows(suffix, msg)
	} else {
		changed, err = s.upsertRows(suffix, msg)
	}
	if changed {
		s.touch(suffix)
		s.publish(collectionChange[suffix])
	}
	return err
}

// PrintJobs returns the stored print jobs keyed by id.
func (s *Store) PrintJobs() map[string]PrintJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneRows(s.jobs, copyPrintJob)
}

// Printers returns the stored printers keyed by id.
func (s *Store) Printers() map[string]Printer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneRows(s.printers, copyPrinter)
}

// PrinterSlots returns the stored printer slots keyed by id.
func (s *Store) PrinterSlots() map[string]PrinterSlot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneRows(s.slots, copySlot)
}

// Materials returns the stored materials keyed by id.
func (s *Store) Materials() map[string]Material {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.materials)
}

// MaterialVariants returns the stored material variants keyed by id.
func (s *Store) MaterialVariants() map[string]MaterialVariant {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneRows(s.variants, copyVariant)
}

// PartMaterialAssignments returns the stored part assignments keyed by assignment id.
func (s *Store) PartMaterialAssignments() map[string]PartMaterialAssignment {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.assignments)
}

// SetNow injects the clock used for collection timestamps and stale text.
func (s *Store) SetNow(now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

// MQTTAt returns the last time a message changed that collection.
func (s *Store) MQTTAt(collection string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mqttAt[collection]
}

func (s *Store) touch(collection string) {
	s.mqttAt[collection] = s.now()
}

func (s *Store) upsertPrintJobs(msg entityMessage) (bool, error) {
	stamp := readStamp{s.generation, s.epoch}
	var errs []error
	changed := false
	for id, raw := range msg.Entities {
		wrote, err := s.replacePrintJob(id, raw)
		if s.staleRead(stamp) {
			return false, context.Canceled
		}
		if err != nil {
			errs = append(errs, err)
		}
		changed = changed || wrote
	}
	if msg.Action == "UPDATE" {
		for id, fields := range msg.Changes {
			if _, ok := msg.Entities[id]; ok {
				continue
			}
			wrote, err := s.mergePrintJob(id, fields)
			if s.staleRead(stamp) {
				return false, context.Canceled
			}
			if err != nil {
				errs = append(errs, err)
			}
			changed = changed || wrote
		}
	}
	return changed, errors.Join(errs...)
}

func (s *Store) indexedJob(id string) (PrintJob, bool) {
	job, ok := s.jobs[id]
	if !ok {
		job, ok = s.activeJobs[id]
	}
	return job, ok
}

// transitionJob applies a stream event or local action. An empty job removes the ID.
func (s *Store) transitionJob(id string, job PrintJob) {
	s.recordJobRepair(id, nil)
	s.writeJob(nil, id, job)
}

func (s *Store) writeJob(source *jobRead, id string, job PrintJob) {
	// A PATCH can still apply to the latest fields after an ordinary edit.
	// REST reads must yield to every write, even deletes of absent IDs.
	prev, known := s.indexedJob(id)
	defer func() {
		current, exists := s.indexedJob(id)
		if exists == known && reflect.DeepEqual(prev, current) {
			return
		}
		s.updatePartReferences(prev.PartID, current.PartID)
		if prev.Status == "pending" || current.Status == "pending" {
			s.publish(PendingChanged)
		}
		if activePrintJobStatus(prev.Status) || activePrintJobStatus(current.Status) {
			s.publish(ActiveChanged)
		}
	}()
	for read := range s.jobReads {
		// Omission from one list says nothing about membership in the other.
		if source != nil && job.ID == "" && read.list != "" && read.list != source.list {
			continue
		}
		// Earlier lists cannot fence a later list or a point recovery.
		if source != nil && read.scope == jobAllFields && (read.list == "" || read.sequence > source.sequence) {
			continue
		}
		if read.scope == jobAllFields || !known || job.Hidden || prev.Status != job.Status ||
			read.scope == jobReservation && !maps.Equal(prev.RequiredPrinterTags, job.RequiredPrinterTags) {
			read.touched[id] = true
		}
	}
	delete(s.jobs, id)
	delete(s.activeJobs, id)
	job.ID = id
	if !job.Hidden && activePrintJobStatus(job.Status) {
		if job.Status == "failed" || job.Status == "sending-to-printer" {
			delete(s.jobStatusHold, id)
		}
		s.activeJobs[id] = copyPrintJob(job)
		s.activeKnown = true
		return
	}
	delete(s.jobStatusHold, id)
	if !job.Hidden && job.Status == "pending" {
		s.jobs[id] = copyPrintJob(job)
	}
}

func (s *Store) recordJobRepair(id string, fields map[string]fieldChange) {
	s.recordRepair(printJobsEntity, id, fields)
	s.recordRepair(activePrintJobsEntity, id, fields)
}

func (s *Store) eventJob(id string, job PrintJob, fields map[string]fieldChange) {
	_, active := s.activeJobs[id]
	s.recordJobRepair(id, fields)
	s.writeJob(nil, id, job)
	if _, nowActive := s.activeJobs[id]; active || nowActive {
		s.touch(activePrintJobsEntity)
	}
}

func (s *Store) replacePrintJob(id string, raw json.RawMessage) (bool, error) {
	keys, job, err := decodePrintJob(id, raw)
	if err != nil {
		return false, err
	}
	if len(keys) == 0 {
		return false, fmt.Errorf("%s: empty print job", id)
	}
	if id == "" || (keys["id"] != nil || job.ID != "") && job.ID != id {
		return false, fmt.Errorf("%s: invalid print job ID", id)
	}
	_, hasStatus := keys["status"]
	_, known := s.indexedJob(id)
	// Both INSERT and UPDATE can be sparse even when they include a status.
	// Active rows can requeue with only a status patch. Require the same
	// planning inputs before indexing either pending or active jobs.
	complete := job.ID == id && job.CreatedAt != "" && keys["hidden"] != nil &&
		keys["partName"] != nil && keys["queueOrder"] != nil
	if job.Status == "pending" || activePrintJobStatus(job.Status) {
		complete = complete && keys["priority"] != nil && keys["requiredPrinterTags"] != nil
	}
	if !hasStatus || !complete || known {
		fields := make(map[string]fieldChange, len(keys))
		for name, value := range keys {
			fields[name] = fieldChange{New: value}
		}
		return s.mergePrintJob(id, fields)
	}
	for name, value := range keys {
		if err := validateJobField(id, name, value); err != nil {
			return false, err
		}
	}
	job = s.applyJobStatusHold(id, job)
	s.eventJob(id, job, nil)
	return true, nil
}

// Check supplied values before decoding a patch into Go zero values. An
// omitted status is valid, but an invalid one must not evict a tracked job.
func validateJobField(id, name string, value json.RawMessage) error {
	switch strings.ToLower(name) {
	case "status":
		var status string
		if json.Unmarshal(value, &status) == nil {
			switch status {
			case "pending", "assigned", "slicing", "sliced", "finalizing", "waiting-for-approval",
				"ready-for-printer", "sending-to-printer", "printing", "paused", "completed", "failed", "cancelled": //nolint:misspell // Printago API spelling.
				return nil
			}
		}
		return fmt.Errorf("%s: invalid print job status", id)
	case "hidden", "queueorder", "priority", "createdat", "partname", "requiredprintertags":
		if len(value) == 0 || string(value) == "null" {
			return fmt.Errorf("%s: invalid print job %s", id, name)
		}
	}
	return nil
}

func (s *Store) mergePrintJob(id string, fields map[string]fieldChange) (bool, error) {
	if err := validatePatchID(id, fields); err != nil {
		return false, err
	}
	for name, field := range fields {
		if err := validateJobField(id, name, field.New); err != nil {
			return false, err
		}
	}
	prev, ok := s.indexedJob(id)
	if !ok {
		partial, err := mergeRow(PrintJob{}, id, fields)
		if err != nil {
			return false, err
		}
		if partial.Hidden || (partial.Status != "" && partial.Status != "pending" && !activePrintJobStatus(partial.Status)) {
			s.transitionJob(id, PrintJob{})
			return false, nil
		}
		return s.recoverJob(id, fields)
	}
	job, err := mergeRow(prev, id, fields)
	if err != nil {
		return false, err
	}
	if _, present := fields["status"]; present {
		job = s.applyJobStatusHold(id, job)
	}
	s.eventJob(id, job, fields)
	return true, nil
}

// A partial event cannot establish membership on its own. Fetch the
// current row without holding the store lock and discard superseded results.
func (s *Store) recoverJob(id string, fields map[string]fieldChange) (bool, error) {
	if s.inner == nil {
		return false, nil
	}
	// Protect this unknown ID from older list responses even on a 404.
	s.transitionJob(id, PrintJob{})
	parent := s.connection
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, pendingReadTimeout)
	defer cancel()
	read := s.trackJobs()
	// A later row in this message or the ordered backlog may revoke a
	// reservation. Cancel existing passes before releasing the lock.
	s.recoveringJobs++
	s.publish(HealthChanged)
	defer func() {
		if !s.staleRead(read.stamp) {
			s.recoveringJobs--
			if s.applyingBatch || len(s.queue) > 0 {
				s.draining = true
			}
			s.publish(HealthChanged)
		}
	}()
	s.mu.Unlock()
	job, err := s.inner.GetPrintJob(context.WithValue(ctx, recoveryRequest, true), id)
	s.mu.Lock()
	delete(s.jobReads, read)
	if s.staleRead(read.stamp) {
		return false, context.Canceled
	}
	if read.touched[id] || isMissingPrintJob(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if job.ID == id && job.Status != "" {
		// The read can lag MQTT. Only use it to fill omitted fields.
		job, err = mergeRow(job, id, fields)
		if err != nil {
			return false, err
		}
		s.eventJob(id, job, nil)
		return true, nil
	}
	return false, nil
}

func activePrintJobStatus(status string) bool {
	switch status {
	case "printing", "paused", "sending-to-printer", "failed":
		return true
	default:
		return false
	}
}

func (s *Store) deletePrintJobs(msg entityMessage) bool {
	changed := false
	remove := func(id string) {
		_, ok := s.indexedJob(id)
		changed = changed || ok
		s.eventJob(id, PrintJob{}, nil)
	}
	if len(msg.Entities) == 0 {
		for id := range msg.Changes {
			remove(id)
		}
	} else {
		for id := range msg.Entities {
			remove(id)
		}
	}
	return changed
}

// applyJobStatusHold writes a posted active status back onto job until a
// decoded status echoes it. The caller holds s.mu.
func (s *Store) applyJobStatusHold(id string, job PrintJob) PrintJob {
	if job.Status != "printing" && job.Status != "paused" {
		return job
	}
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

func (s *Store) forgetReady(id string) {
	delete(s.readyPosts, id)
	delete(s.readyHold, id)
}

// applyReadyHold writes a posted confirmedReady back onto row until a decoded
// value echoes it. The caller holds s.mu.
func (s *Store) applyReadyHold(id string, row Printer) Printer {
	// Even an equal observation can be the reversal after an early echo.
	delete(s.readyPosts, id)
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

func (s *Store) upsertRows(suffix string, msg entityMessage) (bool, error) {
	switch suffix {
	case printersEntity:
		return upsertMap(s, s.printers, msg, func(row Printer) string { return row.ID })
	case printerSlotsEntity:
		return upsertMap(s, s.slots, msg, func(row PrinterSlot) string { return row.ID })
	case materialsEntity:
		return upsertMap(s, s.materials, msg, func(row Material) string { return row.ID })
	case materialVariantsEntity:
		return upsertMap(s, s.variants, msg, func(row MaterialVariant) string { return row.ID })
	case partAssignmentsEntity:
		return upsertMap(s, s.assignments, msg, func(row PartMaterialAssignment) string { return row.ID })
	default:
		return false, nil
	}
}

func (s *Store) deleteRows(suffix string, msg entityMessage) bool {
	switch suffix {
	case printersEntity:
		return deleteIDs(s.printers, msg, s.forgetReady)
	case printerSlotsEntity:
		return deleteIDs(s.slots, msg, nil)
	case materialsEntity:
		return deleteIDs(s.materials, msg, nil)
	case materialVariantsEntity:
		return deleteIDs(s.variants, msg, nil)
	case partAssignmentsEntity:
		return deleteIDs(s.assignments, msg, s.unindexAssignment)
	default:
		return false
	}
}

func invalidPrinterNull(collection, name string, value json.RawMessage) bool {
	if len(value) != 0 && string(value) != "null" {
		return false
	}
	switch collection {
	case printersEntity:
		switch strings.ToLower(name) {
		case "name", "isonline", "confirmedready", "tags":
			return true
		}
	case printerSlotsEntity:
		switch strings.ToLower(name) {
		case "printerid", "amsindex", "slotindex":
			return true
		}
	}
	return false
}

// A new row needs a baseline for the fields used to compute filament tags.
// Explicit null slot references are known empty, unlike absent references.
func needsInsertBaseline(collection string, values map[string]json.RawMessage) bool {
	switch collection {
	case printersEntity:
		return values["tags"] == nil
	case printerSlotsEntity:
		return values["printerId"] == nil || values["materialId"] == nil || values["variantId"] == nil
	case materialsEntity, materialVariantsEntity:
		return values["name"] == nil
	case partAssignmentsEntity:
		return values["partId"] == nil
	}
	return false
}

func upsertMap[T any](s *Store, rows map[string]T, msg entityMessage, identity func(T) string) (bool, error) {
	changed := false
	var errs []error
	store := func(id string, row T, fields map[string]fieldChange) {
		if id == "" || identity(row) != id {
			errs = append(errs, fmt.Errorf("%s: invalid entity ID", id))
			return
		}
		switch v := any(row).(type) {
		case Printer:
			if _, carries := fields["confirmedReady"]; fields == nil || carries {
				row = any(s.applyReadyHold(id, v)).(T)
			}
		case PartMaterialAssignment:
			if v.PartID == "" {
				if _, exists := s.assignments[id]; exists {
					s.scheduleRepair(partAssignmentsEntity)
				}
				return
			}
			s.unindexAssignment(id)
			if !s.paused && !s.keepAssignment(v.PartID) {
				// Fence a move out of scope against any overlapping list.
				s.recordRows(msg.EntityType, id, nil)
				if _, exists := rows[id]; exists {
					delete(rows, id)
					changed = true
				}
				return
			}
			s.indexAssignment(v)
		}
		s.recordRows(msg.EntityType, id, fields)
		changed = putRow(rows, id, row) || changed
	}
	if msg.Action == "INSERT" {
		msg.Changes = nil // INSERT payloads are carried by entities alone.
	}
entities:
	for id, raw := range msg.Entities {
		var values map[string]json.RawMessage
		if err := json.Unmarshal(raw, &values); err != nil || len(values) == 0 {
			errs = append(errs, fmt.Errorf("%s: invalid entity", id))
			continue
		}
		// Buffered inserts may already be in the REST snapshot. Preserve
		// omitted fields and repair incomplete new rows before automation.
		_, known := rows[id]
		if msg.Action == "UPDATE" || known || s.connection != nil && s.connection.Err() == nil && needsInsertBaseline(msg.EntityType, values) {
			fields := make(map[string]fieldChange, len(values))
			maps.Copy(fields, msg.Changes[id])
			for name, value := range values {
				fields[name] = fieldChange{New: value}
			}
			if msg.Changes == nil {
				msg.Changes = make(map[string]map[string]fieldChange)
			}
			msg.Changes[id] = fields
			continue
		}
		for name, value := range values {
			if invalidPrinterNull(msg.EntityType, name, value) {
				errs = append(errs, fmt.Errorf("%s: invalid null %s", id, name))
				continue entities
			}
		}
		var row T
		if err := json.Unmarshal(raw, &row); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
			continue
		}
		store(id, row, nil)
	}
changes:
	for id, fields := range msg.Changes {
		for name, field := range fields {
			if name == "" || len(field.New) == 0 || invalidPrinterNull(msg.EntityType, name, field.New) {
				errs = append(errs, fmt.Errorf("%s: invalid null %s", id, name))
				continue changes
			}
		}
		prev, ok := rows[id]
		if !ok {
			if pending := s.pendingRows[msg.EntityType]; pending != nil {
				if err := validatePatchID(id, fields); err != nil {
					errs = append(errs, err)
					continue
				}
				if _, err := mergeRow(prev, id, fields); err != nil {
					errs = append(errs, err)
					continue
				}
				if pending[id] == nil || msg.Action == "INSERT" {
					// Assignment lists cover only referenced parts. Bound orphan
					// patches awaiting a job that may never arrive.
					const maxPendingAssignments = 1024
					if msg.EntityType == partAssignmentsEntity && len(pending) >= maxPendingAssignments {
						for stale := range pending {
							delete(pending, stale)
							break
						}
					}
					pending[id] = map[string]fieldChange{}
				}
				maps.Copy(pending[id], fields)
			}
			s.scheduleRepair(msg.EntityType)
			continue
		}
		row, err := mergeRow(prev, id, fields)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		store(id, row, fields)
	}
	return changed, errors.Join(errs...)
}

func putRow[T any](rows map[string]T, id string, row T) bool {
	if prev, known := rows[id]; known && reflect.DeepEqual(prev, row) {
		return false
	}
	rows[id] = row
	return true
}

func validatePatchID(id string, fields map[string]fieldChange) error {
	if id == "" {
		return errors.New("empty entity ID")
	}
	for key, field := range fields {
		if strings.EqualFold(key, "id") {
			var value string
			if json.Unmarshal(field.New, &value) != nil || value != id {
				return fmt.Errorf("%s: invalid entity ID", id)
			}
		}
	}
	return nil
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
		if onRemove != nil {
			onRemove(id)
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

// A normal refresh can retain newer rows. Write recovery needs the entire
// read because a label-only event can mask a tag or occupancy change.
var errIncompleteRefresh = errors.New("queue recovery read interrupted by newer data")

// ReconcileQueueWrites checks the pending tags before retrying a write
// whose response was lost. An uncertain dispatch also needs occupancy.
func (s *Store) ReconcileQueueWrites(ctx context.Context, dispatch bool) error {
	ctx = context.WithValue(ctx, recoveryRequest, true)
	reads := []func(context.Context) error{s.refreshPrintJobs}
	if dispatch {
		reads = append(reads, s.refreshPrinters, s.refreshActivePrintJobs)
	}
	for _, read := range reads {
		readCtx, cancel := context.WithTimeout(ctx, pendingReadTimeout)
		err := read(readCtx)
		if ctxErr := AutomationError(readCtx); ctxErr != nil {
			err = ctxErr
		}
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}
