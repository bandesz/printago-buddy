package smartqueue

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
)

// Config is the scheduler's state file and clock.
// Now, when set, is the clock for tag-write backoff. A nil Now uses time.Now.
type Config struct {
	StateFile string
	Now       func() time.Time
}

// callTimeout is the deadline for one settings, tag, or queue-run call.
const callTimeout = 10 * time.Second

// errPassEnded stops a pass after a newer switch or a newer plan save.
var errPassEnded = errors.New("smart queue pass ended")

// errTagBackoff stops a pass that would write tags before the hold elapses.
// The published error stays as the caller left it.
var errTagBackoff = errors.New("tag write backing off")

const tagUpdatePrefix = "Smart queue update failed: "

// Scheduler turns smart queue on and publishes the plan cache.
type Scheduler struct {
	client          printago.ClientInterface
	cfg             Config
	cache           planData
	notifications   []func()
	notifying       bool
	stateOps        chan struct{}
	matchFailure    matchingFailure
	evidence        matchingEvidence // owned by the active pass
	nextFleetRead   time.Time
	revalidate      bool
	mu              sync.Mutex
	settingsBusy    bool
	settingsReady   chan struct{}
	settingsPending bool
	failedPatchGen  *uint64 // Accessed only while owning the settings call.
	applyPending    bool
	dispatchPending bool
	hasSig          bool
	assignmentSig   string
	dispatchSig     string
	pendingPlan     *Plan
	// Pass-local snapshot fence. Only confirmed reservation writes may advance it.
	revision             uint64
	revisionDone         <-chan struct{}
	reservationTags      map[string]map[string]string
	appliedPlan          *Plan
	uncertainDispatch    bool
	uncertainReservation bool
	lastReady            map[string]bool
	// passGen changes when the saved switch changes.
	// workGen changes when a priority update supersedes the in-flight tag pass.
	passGen         uint64
	workGen         uint64
	pendingMoves    int
	passBusy        bool
	streamDone      <-chan struct{}
	passWork        uint64
	passReady       chan struct{}
	kick            chan struct{}
	retryChanged    chan struct{}
	retry, tagRetry time.Time
	// tagWait is the delay the next tag 429 imposes. Zero starts at 1s.
	tagWait time.Duration
	tagHold time.Time
	// Only the active poll pass accesses failed tag writes.
	failedTags    map[string]failedTagWrite
	failedTagGen  uint64
	failedTagWork uint64
}

// errMatchingTruncated is returned when a group-matching request that names
// job ids is still truncated.
var errMatchingTruncated = errors.New("group matching truncated")

// NewScheduler returns a scheduler that reads and writes cfg.StateFile.
// settingsPending starts set so the first enabled poll pauses Printago matching.
func NewScheduler(client printago.ClientInterface, cfg Config) *Scheduler {
	s := &Scheduler{
		client:          client,
		stateOps:        make(chan struct{}, 1),
		cfg:             cfg,
		settingsPending: true,
		kick:            make(chan struct{}, 1),
		retryChanged:    make(chan struct{}, 1),
		passReady:       make(chan struct{}),
		settingsReady:   make(chan struct{}),
	}
	// HTTP controls need the desired switch even when automation cannot
	// start. Poll still reloads state and reports any read error.
	if state, err := LoadState(cfg.StateFile); err == nil && state.Enabled {
		s.publishLoaded(s.passGen, state)
	}
	return s
}

// Snapshot returns the published plan. It is nil before the first publish.
func (s *Scheduler) Snapshot() *Plan {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cache.snapshot()
}

// SetPlanListener installs a callback for plans published in commit order.
func (s *Scheduler) SetPlanListener(listener func(*Plan)) {
	s.mu.Lock()
	s.cache.listener = listener
	s.mu.Unlock()
}

// Queue notifications under the same mutex as the plan. One caller drains
// them after releasing ownership, even when a listener publishes recursively.
func (s *Scheduler) storePlan(plan Plan) {
	if listener, copyPlan := s.cache.store(plan); listener != nil {
		s.notifications = append(s.notifications, func() { listener(copyPlan) })
	}
}

func (s *Scheduler) notifyPlans() {
	s.mu.Lock()
	if s.notifying {
		s.mu.Unlock()
		return
	}
	s.notifying = true
	for len(s.notifications) > 0 {
		next := s.notifications[0]
		s.notifications[0] = nil
		s.notifications = s.notifications[1:]
		s.mu.Unlock()
		next()
		s.mu.Lock()
	}
	s.notifying = false
	s.mu.Unlock()
}

// Serialize state-file transactions through generation publication. Waiting
// and disk I/O never hold the scheduler's data mutex.
func (s *Scheduler) beginState() { s.stateOps <- struct{}{} }
func (s *Scheduler) endState()   { <-s.stateOps }
func (s *Scheduler) readState() (State, error) {
	s.beginState()
	defer s.endState()
	return LoadState(s.cfg.StateFile)
}

// Enable turns smart queue on.
// It saves the desired switch and the merging snapshot, publishes that switch,
// pauses Printago matching and automatic plate merging, and returns.
// Job tags are reconciled by the following pass.
func (s *Scheduler) Enable(ctx context.Context) error {
	if err := s.beginSettings(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	gen := s.passGen
	s.mu.Unlock()
	readCtx, cancel := context.WithTimeout(ctx, callTimeout)
	settings, err := s.client.GetStoreSettings(readCtx)
	cancel()
	if err != nil {
		s.endSettings()
		return err
	}
	s.beginState()
	s.mu.Lock()
	if s.passGen != gen {
		s.settingsPending = true
		s.mu.Unlock()
		s.endState()
		s.endSettings()
		return nil
	}
	s.mu.Unlock()
	state, err := LoadState(s.cfg.StateFile)
	if err != nil {
		s.endState()
		s.endSettings()
		return err
	}
	state.Enabled = true
	if !state.HasMergingSnapshot {
		state.AutomaticMerging = settings.PlateMerging.AutomaticMerging
	}
	state.HasMergingSnapshot = true
	if err = SaveState(s.cfg.StateFile, state); err != nil {
		s.endState()
		s.endSettings()
		return err
	}
	s.mu.Lock()
	s.settingsPending = true
	s.passGen++
	if !s.applyPending {
		s.hasSig = false
	}
	gen = s.passGen
	s.publishSwitch(true)
	s.signal()
	s.mu.Unlock()
	s.endState()
	s.endSettings()
	s.notifyPlans()

	return s.pauseMatching(ctx, gen)
}

// Disable turns smart queue off.
// It saves the desired off switch, publishes it, and restores Printago matching
// and the saved merging value. buddy-hold and printer.id clear on the following pass.
// A failed settings call leaves the switch off.
func (s *Scheduler) Disable(ctx context.Context) error {
	s.beginState()
	state, err := LoadState(s.cfg.StateFile)
	if err != nil {
		s.endState()
		return err
	}
	state.Enabled = false
	// No snapshot still owes matching on and merging off. Save that before the
	// call so a failed restore is retried, including after a restart.
	if !state.HasMergingSnapshot {
		state.HasMergingSnapshot = true
		state.AutomaticMerging = false
	}
	if err = SaveState(s.cfg.StateFile, state); err != nil {
		s.endState()
		return err
	}
	s.mu.Lock()
	s.settingsPending = true
	s.passGen++
	s.hasSig = false
	gen := s.passGen
	merging := state.AutomaticMerging
	s.publishSwitch(false)
	s.signal()
	s.mu.Unlock()
	s.endState()
	s.notifyPlans()

	return s.restoreMatching(ctx, gen, merging)
}

// Prioritize marks jobID so it outweighs other jobs in its lane.
// The id is saved before any Printago write. A second click does nothing.
// With the switch off, the first click moves the job to the front of the Printago queue.
// With the switch on, reservations are rewritten and move-to-front is not called.
func (s *Scheduler) Prioritize(ctx context.Context, jobID string) error {
	s.beginState()
	state, err := LoadState(s.cfg.StateFile)
	if err != nil {
		s.endState()
		return err
	}
	if slices.Contains(state.PrioritizedJobIDs, jobID) {
		s.endState()
		return nil
	}
	state.PrioritizedJobIDs = append(state.PrioritizedJobIDs, jobID)
	if err = SaveState(s.cfg.StateFile, state); err != nil {
		s.endState()
		return err
	}
	s.mu.Lock()
	enabled := state.Enabled
	s.workGen++
	if !enabled {
		s.pendingMoves++
	}
	s.mu.Unlock()
	s.endState()

	if !enabled {
		callCtx, cancel := context.WithTimeout(ctx, callTimeout)
		err = s.client.PrioritizePrintJob(callCtx, jobID)
		cancel()
		s.beginState()
		s.mu.Lock()
		s.pendingMoves--
		if s.pendingMoves == 0 {
			s.notifyPassWaiters()
		}
		s.mu.Unlock()
		if err != nil {
			defer s.endState()
			defer s.signal()
			current, loadErr := LoadState(s.cfg.StateFile)
			if loadErr != nil {
				return loadErr
			}
			current.PrioritizedJobIDs = removeID(current.PrioritizedJobIDs, jobID)
			if saveErr := SaveState(s.cfg.StateFile, current); saveErr != nil {
				return saveErr
			}
			return err
		}
		s.endState()
	}
	return s.recompute(ctx)
}

// recompute publishes a fresh plan from the saved state without waiting for the next poll.
func (s *Scheduler) recompute(ctx context.Context) (result error) {
	ctx, cancel, ok := printago.BeginAutomation(ctx, s.client, printago.QueueAutomation)
	if !ok {
		return nil
	}
	defer cancel()
	gen, err := s.beginPass(ctx)
	if err != nil {
		// The saved priority invalidated the active pass, but this
		// request can no longer replace it.
		s.signal()
		return err
	}
	defer s.endPass()
	defer func() { s.recordRetry(result) }()
	state, err := s.readState()
	if err != nil {
		return err
	}
	if source, ok := s.client.(snapshotSource); ok {
		return ignoreEnded(s.pollSnapshot(ctx, gen, state, source))
	}
	jobs, err := s.client.GetPrintJobs(ctx)
	if err != nil {
		return err
	}
	printers, err := s.client.GetPrinters(ctx)
	if err != nil {
		return err
	}
	slots, err := s.client.GetPrinterSlots(ctx)
	if err != nil {
		return err
	}
	groups, err := s.loadGroups(ctx, jobs, printers, signatureDigest([]any{jobs, printers, slots}))
	if err != nil {
		return err
	}
	return ignoreEnded(s.route(ctx, gen, state, jobs, printers, slots, groups, settingsResult{}))
}

// Poll reads the pending queue and publishes the assignment plan.
// It attempts the settings call for the saved switch before it handles a
// group-matching failure. While the switch is on, tag writes wait for a
// successful pause, and the new plan is published only after those tags match.
// While the switch is off, the plan is published before clears, and clears still
// run when restoring matching failed or group matching failed.
func (s *Scheduler) Poll(ctx context.Context) error {
	ctx, cancel, ok := printago.BeginAutomation(ctx, s.client, printago.QueueAutomation)
	if !ok {
		return nil
	}
	defer cancel()
	return ignoreEnded(s.poll(ctx))
}

func (s *Scheduler) poll(ctx context.Context) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	gen, err := s.beginPass(ctx)
	if err != nil {
		return err
	}
	defer s.endPass()
	defer func() { s.recordRetry(result) }()

	state, err := s.readState()
	if err != nil {
		return s.failPublish(gen, err)
	}
	if err = s.stopped(ctx, gen); err != nil {
		return err
	}
	if source, ok := s.client.(snapshotSource); ok {
		return s.pollSnapshot(ctx, gen, state, source)
	}
	jobs, err := s.client.GetPrintJobs(ctx)
	if notLoaded(err) {
		return nil
	}
	if err != nil {
		return s.readFailed(ctx, gen, state, jobs, err, false)
	}
	if err = s.stopped(ctx, gen); err != nil {
		return err
	}
	printers, err := s.client.GetPrinters(ctx)
	if notLoaded(err) {
		return nil
	}
	if err != nil {
		return s.readFailed(ctx, gen, state, jobs, err, true)
	}
	if err = s.stopped(ctx, gen); err != nil {
		return err
	}
	slots, err := s.client.GetPrinterSlots(ctx)
	if notLoaded(err) {
		return nil
	}
	if err != nil {
		return s.readFailed(ctx, gen, state, jobs, err, true)
	}
	if err = s.stopped(ctx, gen); err != nil {
		return err
	}
	s.publishLoaded(gen, state)
	state, err = s.dropStalePriorities(gen, state, jobs)
	if err != nil {
		return s.failOrEnded(ctx, gen, err)
	}
	settingsErr, resumed, err := s.applySettings(ctx, gen, state)
	if err != nil {
		return err
	}
	groups, err := s.loadGroups(ctx, jobs, printers, signatureDigest([]any{jobs, printers, slots}))
	if err != nil {
		return s.groupsFailed(ctx, gen, state, jobs, err)
	}
	return s.route(ctx, gen, state, jobs, printers, slots, groups, settingsResult{
		err:     settingsErr,
		resumed: resumed,
		ready:   true,
	})
}

func (s *Scheduler) readFailed(ctx context.Context, gen uint64, state State, jobs []printago.PrintJob, cause error, drop bool) error {
	if err := s.stopped(ctx, gen); err != nil {
		return err
	}
	s.publishLoaded(gen, state)
	if drop {
		if _, dropErr := s.dropStalePriorities(gen, state, jobs); dropErr != nil {
			return s.failOrEnded(ctx, gen, dropErr)
		}
	}
	return s.failPublish(gen, cause)
}

func (s *Scheduler) groupsFailed(ctx context.Context, gen uint64, state State, jobs []printago.PrintJob, cause error) error {
	if err := s.stopped(ctx, gen); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	published := s.failPublish(gen, cause)
	if state.Enabled {
		return published
	}
	// Cleanup can replace the matching error with a rate limit. Keep the
	// matching retry independent of any new tag hold.
	s.recordRetry(cause)
	adds, removes, pins, skipped := TagDiff(false, Plan{}, jobs)
	if err := s.applyTagDiff(ctx, gen, adds, removes, pins); err != nil {
		if errors.Is(err, errTagBackoff) {
			return published
		}
		if passStopped(ctx, err) {
			return err
		}
		if s.ended(gen) || s.passStale() {
			return errPassEnded
		}
		return s.failPublish(gen, err)
	}
	if err := s.stopped(ctx, gen); err != nil {
		return err
	}
	if len(skipped) > 0 {
		return s.failPublish(gen, skippedTagErr(skipped))
	}
	return published
}

// settingsResult is one pass's settings call. A zero value means route still
// has to make that call. ready means the caller already did.
type settingsResult struct {
	err     error
	resumed bool
	ready   bool
	low     *bool
}

func (s *Scheduler) route(ctx context.Context, gen uint64, state State, jobs []printago.PrintJob, printers []printago.Printer, slots []printago.PrinterSlot, groups []PlanGroup, prepared settingsResult) error {
	settingsErr := prepared.err
	resumed := prepared.resumed
	if !prepared.ready {
		var err error
		settingsErr, resumed, err = s.applySettings(ctx, gen, state)
		if err != nil {
			return err
		}
	}
	if err := s.stopped(ctx, gen); err != nil {
		return err
	}
	var low bool
	if prepared.low != nil {
		low = *prepared.low
	} else {
		low = printago.ProcessLowPriority(s.client)
	}
	input := signatureInput(jobs, printers, slots, groups, state.PrioritizedJobIDs, low)
	assignSig := AssignmentSignature(input)
	dispatchSig := DispatchSignature(input)

	s.mu.Lock()
	assignmentChanged := !s.hasSig || assignSig != s.assignmentSig
	dispatchChanged := !s.hasSig || dispatchSig != s.dispatchSig
	applyPending := s.applyPending
	dispatchPending := s.dispatchPending
	var pending Plan
	hasPending := s.pendingPlan != nil
	if hasPending {
		pending = *s.pendingPlan
	}
	s.mu.Unlock()

	if !state.Enabled {
		var routeErr error
		if !assignmentChanged && !applyPending {
			routeErr = s.reconcileIdle(ctx, gen, state, jobs, groups, assignSig, dispatchSig, false, false)
		} else {
			routeErr = s.publishRecomputed(ctx, gen, state, jobs, printers, groups, assignSig, dispatchSig, input.ProcessLowPriority, settingsErr)
		}
		if routeErr != nil {
			return routeErr
		}
		if settingsErr != nil {
			return s.failPublish(gen, settingsErr)
		}
		return nil
	}
	waiting := applyPending && hasPending
	if assignmentChanged || (applyPending && !hasPending) || (resumed && !waiting) {
		return s.publishRecomputed(ctx, gen, state, jobs, printers, groups, assignSig, dispatchSig, input.ProcessLowPriority, nil)
	}
	if waiting {
		return s.retryApply(ctx, gen, state, jobs, groups, assignSig, dispatchSig, pending)
	}
	return s.reconcileIdle(ctx, gen, state, jobs, groups, assignSig, dispatchSig, dispatchChanged, dispatchPending)
}

func (s *Scheduler) publishRecomputed(ctx context.Context, gen uint64, state State, jobs []printago.PrintJob, printers []printago.Printer, groups []PlanGroup, assignSig, dispatchSig string, processLowPriority bool, settingsErr error) error {
	plan := BuildPlan(PlanInput{
		Jobs:            planJobs(jobs),
		PrinterNames:    printerNames(printers),
		PrinterTags:     printerTags(printers),
		Groups:          groups,
		Prioritized:     idSet(state.PrioritizedJobIDs),
		SkipLowPriority: !processLowPriority,
	})
	plan.Enabled = state.Enabled
	if !state.Enabled {
		return s.publishCleared(ctx, gen, plan, jobs, assignSig, dispatchSig, settingsErr)
	}
	return s.applyOnPlan(ctx, gen, plan, jobs, groups, assignSig, dispatchSig)
}

func (s *Scheduler) retryApply(ctx context.Context, gen uint64, state State, jobs []printago.PrintJob, groups []PlanGroup, assignSig, dispatchSig string, plan Plan) error {
	plan.Enabled = state.Enabled
	if !plan.Enabled {
		return errPassEnded
	}
	return s.applyOnPlan(ctx, gen, plan, jobs, groups, assignSig, dispatchSig)
}

func (s *Scheduler) publishCleared(ctx context.Context, gen uint64, plan Plan, jobs []printago.PrintJob, assignSig, dispatchSig string, settingsErr error) error {
	adds, removes, pins, skipped := TagDiff(false, plan, jobs)
	now := s.now()
	s.mu.Lock()
	if !s.samePass(gen) {
		s.mu.Unlock()
		return errPassEnded
	}
	s.applyPending = false
	s.pendingPlan = nil
	s.dispatchPending = false
	s.storeSigs(assignSig, dispatchSig)
	if settingsErr != nil {
		plan.Err = settingsErr.Error()
	} else if !s.tagHold.IsZero() && now.Before(s.tagHold) {
		if current := s.cache.snapshot(); current != nil {
			plan.Err = current.Err
		}
	}
	plan.Revision = s.revision
	s.storePlan(plan)
	s.mu.Unlock()
	s.notifyPlans()
	if err := s.applyTagDiff(ctx, gen, adds, removes, pins); err != nil {
		if errors.Is(err, errTagBackoff) {
			return nil
		}
		if passStopped(ctx, err) {
			return err
		}
		if s.ended(gen) || s.passStale() {
			return errPassEnded
		}
		return s.failPublish(gen, err)
	}
	if err := s.stopped(ctx, gen); err != nil {
		return err
	}
	if len(skipped) > 0 {
		return s.failPublish(gen, skippedTagErr(skipped))
	}
	if settingsErr != nil {
		return settingsErr
	}
	s.finishReconciled(gen)
	return nil
}

func (s *Scheduler) applyOnPlan(ctx context.Context, gen uint64, plan Plan, jobs []printago.PrintJob, groups []PlanGroup, assignSig, dispatchSig string) error {
	adds, removes, pins, skipped := TagDiff(true, plan, jobs)
	if err := s.applyTagDiff(ctx, gen, adds, removes, pins); err != nil {
		if errors.Is(err, errTagBackoff) {
			return nil
		}
		if passStopped(ctx, err) {
			return err
		}
		if s.ended(gen) || s.passStale() {
			return errPassEnded
		}
		s.rememberPending(gen, plan, assignSig, dispatchSig)
		return s.failPublish(gen, err)
	}
	if err := s.stopped(ctx, gen); err != nil {
		if s.ended(gen) || s.passStale() {
			return errPassEnded
		}
		if ctx.Err() != nil && len(skipped) == 0 {
			if !s.publishIfCurrent(gen, plan) {
				return errPassEnded
			}
			return ctx.Err()
		}
		return err
	}
	if len(skipped) > 0 {
		s.rememberPending(gen, plan, assignSig, dispatchSig)
		return s.failPublish(gen, skippedTagErr(skipped))
	}
	s.mu.Lock()
	if !s.samePass(gen) {
		s.mu.Unlock()
		return errPassEnded
	}
	s.applyPending = false
	s.pendingPlan = nil
	applied := plan
	s.appliedPlan = &applied
	s.dispatchPending = true
	s.storeSigs(assignSig, dispatchSig)
	s.mu.Unlock()
	if err := s.runIfReady(ctx, gen, plan, groups); err != nil {
		if errors.Is(err, errPassEnded) || s.ended(gen) || s.passStale() {
			return errPassEnded
		}
		if ctx.Err() != nil {
			if !s.publishIfCurrent(gen, plan) {
				return errPassEnded
			}
			return ctx.Err()
		}
		plan.Err = err.Error()
		if !s.publishIfCurrent(gen, plan) {
			return errPassEnded
		}
		return err
	}
	if !s.publishIfCurrent(gen, plan) {
		return errPassEnded
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func (s *Scheduler) reconcileIdle(ctx context.Context, gen uint64, state State, jobs []printago.PrintJob, groups []PlanGroup, assignSig, dispatchSig string, dispatchChanged, dispatchPending bool) error {
	current := s.Snapshot()
	if state.Enabled && s.appliedPlan != nil {
		current = s.appliedPlan
	}
	plan := Plan{Enabled: state.Enabled}
	if current != nil {
		plan = *current
		plan.Enabled = state.Enabled
	}
	adds, removes, pins, skipped := TagDiff(state.Enabled, plan, jobs)
	wrote := len(adds)+len(removes)+len(pins) > 0
	if state.Enabled && wrote {
		s.dispatchPending = true
	}
	if wrote || len(skipped) > 0 || len(s.failedTags) > 0 {
		if err := s.applyTagDiff(ctx, gen, adds, removes, pins); err != nil {
			if errors.Is(err, errTagBackoff) {
				return nil
			}
			if passStopped(ctx, err) {
				return err
			}
			if s.ended(gen) || s.passStale() {
				return errPassEnded
			}
			if state.Enabled {
				s.rememberPending(gen, plan, assignSig, dispatchSig)
			}
			return s.failPublish(gen, err)
		}
		if err := s.stopped(ctx, gen); err != nil {
			return err
		}
		if len(skipped) > 0 {
			if state.Enabled {
				s.rememberPending(gen, plan, assignSig, dispatchSig)
			}
			return s.failPublish(gen, skippedTagErr(skipped))
		}
		if state.Enabled && wrote {
			if err := s.runIfReady(ctx, gen, plan, groups); err != nil {
				if passStopped(ctx, err) || s.ended(gen) || s.passStale() {
					return errPassEnded
				}
				return s.failPublish(gen, err)
			}
		}
	}
	if state.Enabled && !wrote && dispatchChanged && !dispatchPending {
		// A ready change on a waiting job, or one printer becoming unready
		// while another remains ready, is not a reason to dispatch again.
		ready := readyAssignments(plan, groups)
		dispatchChanged = false
		for id := range ready {
			if !s.lastReady[id] {
				dispatchChanged = true
				break
			}
		}
		if !dispatchChanged {
			s.lastReady = ready
		}
	}
	if state.Enabled && !wrote && (dispatchChanged || dispatchPending) {
		if dispatchPending {
			ctx = printago.WithRetry(ctx)
		}
		return s.retryDispatch(ctx, gen, groups, assignSig, dispatchSig)
	}
	s.mu.Lock()
	if s.samePass(gen) {
		s.storeSigs(assignSig, dispatchSig)
		if !state.Enabled {
			s.dispatchPending = false
		}
	}
	s.mu.Unlock()
	if s.ended(gen) || s.passStale() {
		return errPassEnded
	}
	s.finishReconciled(gen)
	return nil
}

func (s *Scheduler) retryDispatch(ctx context.Context, gen uint64, groups []PlanGroup, assignSig, dispatchSig string) error {
	s.mu.Lock()
	if !s.samePass(gen) {
		s.mu.Unlock()
		return errPassEnded
	}
	s.storeSigs(assignSig, dispatchSig)
	s.dispatchPending = true
	s.mu.Unlock()
	current := s.appliedPlan
	if current == nil {
		current = s.Snapshot()
	}
	if current != nil {
		if err := s.runIfReady(ctx, gen, *current, groups); err != nil {
			return s.failOrEnded(ctx, gen, err)
		}
	}
	if stop := s.stopped(ctx, gen); stop != nil {
		return stop
	}
	s.finishReconciled(gen)
	return nil
}

func (s *Scheduler) runIfReady(ctx context.Context, gen uint64, plan Plan, groups []PlanGroup) error {
	s.lastReady = readyAssignments(plan, groups)
	if len(s.lastReady) == 0 {
		s.mu.Lock()
		if s.samePass(gen) {
			s.dispatchPending = false
		}
		s.mu.Unlock()
		return nil
	}
	if s.ended(gen) || s.passStale() {
		return errPassEnded
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	if err := printago.AutomationError(callCtx); err != nil {
		cancel()
		return err
	}
	err := s.client.RunQueue(callCtx)
	cancel()
	s.uncertainDispatch = uncertainWrite(err)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.passGen != gen || s.workGen != s.passWork {
		if err != nil {
			return err
		}
		return errPassEnded
	}
	if err != nil {
		s.dispatchPending = true
		return err
	}
	s.dispatchPending = false
	return ctx.Err()
}

func uncertainWrite(err error) bool {
	var apiErr *printago.APIError
	return err != nil && (!errors.As(err, &apiErr) || apiErr.Status >= 500)
}

func (s *Scheduler) pauseMatching(ctx context.Context, gen uint64) error {
	matching := false
	merging := false
	return s.updateSettings(ctx, gen, printago.StoreSettingsUpdate{
		AutomaticQueueMatching: &matching,
		PlateMerging:           &printago.PlateMergingUpdate{AutomaticMerging: &merging},
	})
}

func (s *Scheduler) restoreMatching(ctx context.Context, gen uint64, merging bool) error {
	matching := true
	return s.updateSettings(ctx, gen, printago.StoreSettingsUpdate{
		AutomaticQueueMatching: &matching,
		PlateMerging:           &printago.PlateMergingUpdate{AutomaticMerging: &merging},
	})
}

func (s *Scheduler) updateSettings(ctx context.Context, gen uint64, update printago.StoreSettingsUpdate) error {
	if err := s.beginSettings(ctx); err != nil {
		return err
	}
	defer s.endSettings()
	// A manual switch and Run can both queue this generation. Recheck
	// after taking the turn and keep it through the local state commit.
	s.mu.Lock()
	pending := s.passGen == gen && s.settingsPending
	s.mu.Unlock()
	if !pending {
		return nil
	}
	if s.failedPatchGen != nil && *s.failedPatchGen == gen {
		ctx = printago.WithRetry(ctx)
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if err := printago.AutomationError(callCtx); err != nil {
		return err
	}
	err := s.client.UpdateStoreSettings(callCtx, update)
	s.failedPatchGen = nil
	if err != nil {
		s.failedPatchGen = &gen
		return err
	}
	return s.finishSettings(gen, !*update.AutomaticQueueMatching)
}

func (s *Scheduler) applySettings(ctx context.Context, gen uint64, state State) (error, bool, error) {
	s.mu.Lock()
	pending := s.settingsPending
	s.mu.Unlock()
	if !pending {
		return nil, false, nil
	}
	if err := s.stopped(ctx, gen); err != nil {
		return nil, false, err
	}
	if state.Enabled {
		if err := s.pauseMatching(ctx, gen); err != nil {
			if stop := s.stopped(ctx, gen); stop != nil {
				return nil, false, stop
			}
			return nil, false, s.failPublish(gen, err)
		}
		if s.ended(gen) {
			return nil, false, errPassEnded
		}
		return nil, true, nil
	}
	if !state.HasMergingSnapshot {
		s.mu.Lock()
		if s.samePass(gen) {
			s.settingsPending = false
		}
		s.mu.Unlock()
		return nil, false, nil
	}
	if err := s.restoreMatching(ctx, gen, state.AutomaticMerging); err != nil {
		if stop := s.stopped(ctx, gen); stop != nil {
			return nil, false, stop
		}
		// Disabled passes continue into cleanup, which may start a longer
		// tag hold and replace the restore error returned by this pass.
		s.recordRetry(err)
		return err, false, nil
	}
	if s.ended(gen) {
		return nil, false, errPassEnded
	}
	return nil, false, nil
}

func (s *Scheduler) finishSettings(gen uint64, enabled bool) error {
	s.beginState()
	defer s.endState()
	s.mu.Lock()
	if s.passGen != gen {
		s.settingsPending = true
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	if !enabled {
		state, err := LoadState(s.cfg.StateFile)
		if err != nil {
			return err
		}
		if !state.Enabled {
			state.HasMergingSnapshot = false
			if err = SaveState(s.cfg.StateFile, state); err != nil {
				return err
			}
		}
	}
	s.mu.Lock()
	s.settingsPending = false
	s.mu.Unlock()
	return nil
}

type tagOutcome struct {
	conflict error
	ids      []string
}

func (o *tagOutcome) add(id string, err error) {
	o.ids = append(o.ids, id)
	if o.conflict == nil {
		o.conflict = err
	}
}

func (o *tagOutcome) err() error {
	if o.conflict == nil {
		return nil
	}
	return fmt.Errorf("%s%w (%s)", tagUpdatePrefix, o.conflict, strings.Join(o.ids, ", "))
}

func skippedTagErr(skipped []SkippedJob) error {
	if len(skipped) == 0 {
		return nil
	}
	ids := make([]string, len(skipped))
	for i, job := range skipped {
		ids[i] = job.ID
	}
	return fmt.Errorf("%s: %w", strings.Join(ids, ", "), skipped[0].Err)
}

func tagUpdateFailed(err error) error {
	return fmt.Errorf("%s%w", tagUpdatePrefix, err)
}

type failedTagWrite struct {
	kind diffKind
	tags map[string]string
}

func (s *Scheduler) retainTagFailures(gen uint64, adds, removes [][]string, pins []PinWrite) {
	if s.failedTagGen != gen || s.failedTagWork != s.passWork {
		clear(s.failedTags)
		s.failedTagGen, s.failedTagWork = gen, s.passWork
	}
	if len(s.failedTags) == 0 {
		return
	}
	stillPending := make(map[string]failedTagWrite)
	retain := func(id string, kind diffKind, tags map[string]string) {
		if failed, ok := s.failedTags[id]; ok && failed.kind == kind && maps.Equal(failed.tags, tags) {
			stillPending[id] = failed
		}
	}
	for _, ids := range adds {
		for _, id := range ids {
			retain(id, diffAdd, nil)
		}
	}
	for _, ids := range removes {
		for _, id := range ids {
			retain(id, diffRemove, nil)
		}
	}
	for _, pin := range pins {
		retain(pin.ID, diffPin, pin.Tags)
	}
	s.failedTags = stillPending
}

func (s *Scheduler) recordTagResult(ids []string, kind diffKind, tags map[string]string, err error) {
	for _, id := range ids {
		if err == nil {
			delete(s.failedTags, id)
			continue
		}
		if s.failedTags == nil {
			s.failedTags = make(map[string]failedTagWrite)
		}
		s.failedTags[id] = failedTagWrite{kind, tags}
	}
}

func (s *Scheduler) applyTagDiff(ctx context.Context, gen uint64, adds, removes [][]string, pins []PinWrite) error {
	if s.reservationTags != nil {
		for _, batch := range adds {
			for _, id := range batch {
				s.reservationTags[id], _ = Park(s.reservationTags[id])
			}
		}
		for _, batch := range removes {
			for _, id := range batch {
				s.reservationTags[id], _ = ClearTags(s.reservationTags[id])
			}
		}
		for _, pin := range pins {
			s.reservationTags[pin.ID] = pin.Tags
		}
	}
	s.retainTagFailures(gen, adds, removes, pins)
	outcome := &tagOutcome{}
	for _, ids := range adds {
		if err := s.writeUserTags(ctx, gen, ids, []string{parkTag}, nil, outcome); err != nil {
			return err
		}
	}
	for _, ids := range removes {
		if err := s.writeUserTags(ctx, gen, ids, nil, []string{parkTag}, outcome); err != nil {
			return err
		}
	}
	for _, pin := range pins {
		if err := s.writePin(ctx, gen, pin, outcome); err != nil {
			return err
		}
	}
	return outcome.err()
}

func (s *Scheduler) writeUserTags(ctx context.Context, gen uint64, ids, add, remove []string, outcome *tagOutcome) error {
	if err := s.stopped(ctx, gen); err != nil {
		return err
	}
	if s.tagWritesHeld() {
		return errTagBackoff
	}
	if slices.ContainsFunc(ids, func(id string) bool { _, failed := s.failedTags[id]; return failed }) {
		ctx = printago.WithRetry(ctx)
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	if err := printago.AutomationError(callCtx); err != nil {
		cancel()
		return err
	}
	err := s.writeReservation(ids, func() error { return s.client.SetPrintJobUserTags(callCtx, ids, add, remove) })
	cancel()
	kind := diffAdd
	if len(remove) > 0 {
		kind = diffRemove
	}
	s.recordTagResult(ids, kind, nil, err)
	if batchConflict(err) && len(ids) > 1 {
		mid := len(ids) / 2
		if splitErr := s.writeUserTags(ctx, gen, ids[:mid], add, remove, outcome); splitErr != nil {
			return splitErr
		}
		return s.writeUserTags(ctx, gen, ids[mid:], add, remove, outcome)
	}
	return s.classifyTagErr(err, ids, outcome)
}

func (s *Scheduler) writePin(ctx context.Context, gen uint64, pin PinWrite, outcome *tagOutcome) error {
	if err := s.stopped(ctx, gen); err != nil {
		return err
	}
	if s.tagWritesHeld() {
		return errTagBackoff
	}
	if _, failed := s.failedTags[pin.ID]; failed {
		ctx = printago.WithRetry(ctx)
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	if err := printago.AutomationError(callCtx); err != nil {
		cancel()
		return err
	}
	err := s.writeReservation([]string{pin.ID}, func() error { return s.client.UpdatePrintJobTags(callCtx, pin.ID, pin.Tags) })
	cancel()
	s.recordTagResult([]string{pin.ID}, diffPin, pin.Tags, err)
	return s.classifyTagErr(err, []string{pin.ID}, outcome)
}

func (s *Scheduler) classifyTagErr(err error, ids []string, outcome *tagOutcome) error {
	if err == nil {
		s.noteTagSuccess()
		return nil
	}
	var apiErr *printago.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	switch apiErr.Status {
	case 429:
		s.noteRateLimit()
		return tagUpdateFailed(err)
	case 400:
		return tagUpdateFailed(err)
	case 409:
		if len(ids) != 1 {
			return tagUpdateFailed(err)
		}
		outcome.add(ids[0], err)
		return nil
	default:
		return tagUpdateFailed(err)
	}
}

func batchConflict(err error) bool {
	var apiErr *printago.APIError
	return errors.As(err, &apiErr) && apiErr.Status == 409
}

func (s *Scheduler) now() time.Time {
	if s.cfg.Now != nil {
		return s.cfg.Now()
	}
	return time.Now()
}

func (s *Scheduler) tagWritesHeld() bool {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.tagHold.IsZero() && now.Before(s.tagHold)
}

func (s *Scheduler) noteRateLimit() {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	delay := nextTagDelay(s.tagWait)
	s.tagWait = delay
	s.tagHold = now.Add(delay)
}

func (s *Scheduler) noteTagSuccess() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tagWait = 0
}

func nextTagDelay(prev time.Duration) time.Duration {
	if prev <= 0 {
		return time.Second
	}
	if prev == time.Second {
		return 2 * time.Second
	}
	if prev == 2*time.Second {
		return 4 * time.Second
	}
	if prev == 4*time.Second {
		return 8 * time.Second
	}
	if prev == 8*time.Second {
		return 16 * time.Second
	}
	return 60 * time.Second
}

func (s *Scheduler) rememberPending(gen uint64, plan Plan, assignSig, dispatchSig string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.samePass(gen) {
		return
	}
	s.applyPending = true
	copied := plan
	s.pendingPlan = &copied
	s.storeSigs(assignSig, dispatchSig)
}

func (s *Scheduler) signal() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *Scheduler) stopped(ctx context.Context, gen uint64) error {
	if err := printago.AutomationError(ctx); err != nil {
		return err
	}
	if s.ended(gen) || s.passStale() {
		return errPassEnded
	}
	return nil
}

func (s *Scheduler) ended(gen uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.passGen != gen
}

// samePass reports whether this tag pass still owns its switch generation and plan save.
// The caller holds s.mu.
func (s *Scheduler) samePass(gen uint64) bool {
	select {
	case <-s.revisionDone:
		return false
	case <-s.streamDone:
		return false
	default:
		return s.passGen == gen && s.workGen == s.passWork
	}
}

// passStale reports whether an input or connection change ended this pass.
func (s *Scheduler) passStale() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.passBusy && !s.samePass(s.passGen)
}

// beginSettings waits until no settings call is in progress, then owns the next one.
// It does not hold s.mu while waiting. A canceled ctx returns ctx.Err().
func (s *Scheduler) beginSettings(ctx context.Context) error {
	s.mu.Lock()
	for {
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return err
		}
		if !s.settingsBusy {
			s.settingsBusy = true
			s.mu.Unlock()
			return nil
		}
		ready := s.settingsReady
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ready:
			s.mu.Lock()
		}
	}
}

func (s *Scheduler) endSettings() {
	s.mu.Lock()
	s.settingsBusy = false
	close(s.settingsReady)
	s.settingsReady = make(chan struct{})
	s.mu.Unlock()
}

// beginPass waits until no tag pass is in progress, then owns the next one.
// It does not hold s.mu while waiting. A canceled ctx returns ctx.Err().
func (s *Scheduler) beginPass(ctx context.Context) (uint64, error) {
	s.mu.Lock()
	for {
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return 0, err
		}
		// A manual move saves its priority before the API call and may
		// still roll it back. Don't plan from that provisional state.
		if !s.passBusy && s.pendingMoves == 0 {
			// A new automation context can follow a slot-only repair.
			// Keep uncertain writes until pollSnapshot reconciles jobs.
			if done := printago.ConnectionDone(ctx); done != s.streamDone {
				s.streamDone = done
				// Refresh evidence but compare it to the last successful pass.
				s.revalidate = true
				s.pendingPlan = nil
			}
			s.revision, s.revisionDone, s.reservationTags = 0, nil, nil
			s.passBusy = true
			s.passWork = s.workGen
			gen := s.passGen
			s.mu.Unlock()
			return gen, nil
		}
		ready := s.passReady
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-ready:
			s.mu.Lock()
		}
	}
}

func (s *Scheduler) endPass() {
	s.mu.Lock()
	s.passBusy = false
	s.notifyPassWaiters()
	s.mu.Unlock()
}

// Caller holds s.mu.
func (s *Scheduler) notifyPassWaiters() {
	close(s.passReady)
	s.passReady = make(chan struct{})
}

func (s *Scheduler) failOrEnded(ctx context.Context, gen uint64, err error) error {
	if errors.Is(err, errPassEnded) {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return s.failPublish(gen, err)
}

func passStopped(ctx context.Context, err error) bool {
	return errors.Is(err, errPassEnded) || ctx.Err() != nil
}

func ignoreEnded(err error) error {
	if errors.Is(err, errPassEnded) {
		return nil
	}
	return err
}

func (s *Scheduler) dropStalePriorities(gen uint64, state State, jobs []printago.PrintJob) (State, error) {
	if len(state.PrioritizedJobIDs) == 0 {
		return state, nil
	}
	pending := make(map[string]struct{}, len(jobs))
	for _, job := range jobs {
		pending[job.ID] = struct{}{}
	}
	kept := make([]string, 0, len(state.PrioritizedJobIDs))
	changed := false
	for _, id := range state.PrioritizedJobIDs {
		if _, ok := pending[id]; !ok {
			changed = true
			continue
		}
		kept = append(kept, id)
	}
	if !changed {
		return state, nil
	}
	s.beginState()
	defer s.endState()
	s.mu.Lock()
	currentPass := s.samePass(gen)
	s.mu.Unlock()
	if !currentPass {
		return state, errPassEnded
	}
	current, err := LoadState(s.cfg.StateFile)
	if err != nil {
		return State{}, err
	}
	current.PrioritizedJobIDs = kept
	if err = SaveState(s.cfg.StateFile, current); err != nil {
		return State{}, err
	}
	return current, nil
}

// A troubleshooting failure survives the fresh group request on the next
// pass. Only a repeat of the failed operation with the same inputs is a retry.
type matchingFailure struct {
	inputs       string
	group        bool
	troubleshoot string
}

func (s *Scheduler) loadGroups(ctx context.Context, jobs []printago.PrintJob, printers []printago.Printer, inputs string) ([]PlanGroup, error) {
	if s.matchFailure.inputs != inputs {
		s.matchFailure = matchingFailure{inputs: inputs}
	}
	if len(jobs) == 0 {
		return nil, nil
	}
	ids := jobIDs(jobs)
	groupCtx := ctx
	if s.matchFailure.group {
		groupCtx = printago.WithRetry(ctx)
	}
	result, err := s.client.GroupMatching(groupCtx, ids)
	s.matchFailure.group = err != nil
	if err != nil {
		return nil, err
	}
	if result.Truncated {
		missing := missingMemberIDs(ids, result.Groups)
		if len(missing) == 0 {
			return nil, errMatchingTruncated
		}
		retry, retryErr := s.client.GroupMatching(printago.WithRetry(ctx), missing)
		if retryErr != nil {
			return nil, retryErr
		}
		if retry.Truncated {
			return nil, errMatchingTruncated
		}
		result.Groups = append(result.Groups, retry.Groups...)
	}
	pending := make(map[string]bool, len(ids))
	for _, id := range ids {
		pending[id] = true
	}
	tags := printerTags(printers)
	_, snapshot := s.client.(snapshotSource)
	for _, group := range result.Groups {
		if group.RepresentativePrintJobID == "" || !slices.Contains(group.MemberPrintJobIDs, group.RepresentativePrintJobID) {
			return nil, errors.New("group matching omitted representative")
		}
		seen := make(map[string]bool, len(group.Printers))
		for _, v := range group.Printers {
			if strings.TrimSpace(v.PrinterID) == "" || seen[v.PrinterID] {
				return nil, errors.New("missing or repeated matching printer ID")
			}
			seen[v.PrinterID] = true
			if _, known := tags[v.PrinterID]; snapshot && !known {
				// Multiple events may trigger matching before the scheduled retry.
				// Even a successful refresh needs a new pass against its revision.
				if store, ok := s.client.(interface{ RefreshPrinters(context.Context) }); ok && !time.Now().Before(s.nextFleetRead) {
					s.nextFleetRead = time.Now().Add(passRetryDelay)
					readCtx, cancel := context.WithTimeout(ctx, callTimeout)
					store.RefreshPrinters(readCtx)
					cancel()
				}
				return nil, fmt.Errorf("group matching returned unknown printer %q", v.PrinterID)
			}
		}
		for _, id := range group.MemberPrintJobIDs {
			if !pending[id] {
				return nil, errors.New("unexpected or repeated matching group member")
			}
			delete(pending, id)
		}
	}
	if len(pending) != 0 {
		return nil, errors.New("group matching omitted requested jobs")
	}
	groups, err := s.planGroups(ctx, result, jobs, tags)
	if err == nil {
		s.matchFailure = matchingFailure{}
	}
	return groups, err
}

func notLoaded(err error) bool {
	return errors.Is(err, printago.ErrPrintJobsNotLoaded) ||
		errors.Is(err, printago.ErrPrintersNotLoaded) ||
		errors.Is(err, printago.ErrPrinterSlotsNotLoaded) ||
		errors.Is(err, printago.ErrMaterialsNotLoaded) ||
		errors.Is(err, printago.ErrMaterialVariantsNotLoaded)
}

// publishIfCurrent stores plan when this pass still owns its switch and plan generation.
// The store shares s.mu with Enable and Disable, which publish the newer switch while holding it.
// The listener runs after that mutex is released.
func (s *Scheduler) publishIfCurrent(gen uint64, plan Plan) bool {
	s.mu.Lock()
	if !s.samePass(gen) {
		s.mu.Unlock()
		return false
	}
	plan.Revision = s.revision
	s.storePlan(plan)
	s.mu.Unlock()
	s.notifyPlans()
	return true
}

func (s *Scheduler) failPublish(gen uint64, err error) error {
	s.mu.Lock()
	if !s.samePass(gen) {
		s.mu.Unlock()
		return err
	}
	plan := Plan{Enabled: false, Err: err.Error()}
	if current := s.cache.snapshot(); current != nil {
		plan = *current
		plan.Err = err.Error()
	}
	s.storePlan(plan)
	s.mu.Unlock()
	s.notifyPlans()
	return err
}

func (s *Scheduler) finishReconciled(gen uint64) {
	s.mu.Lock()
	if !s.samePass(gen) {
		s.mu.Unlock()
		return
	}
	current := s.cache.snapshot()
	if current == nil || current.Err == "" && current.Revision == s.revision {
		s.mu.Unlock()
		return
	}
	// A display change may have interrupted publication after RunQueue
	// succeeded. Publish the reservations actually applied in that case.
	if current.Enabled && s.appliedPlan != nil {
		current.Rows = s.appliedPlan.Rows
	}
	current.Revision = s.revision
	current.Err = ""
	s.storePlan(*current)
	s.mu.Unlock()
	s.notifyPlans()
}

func (s *Scheduler) storeSigs(assignment, dispatch string) {
	s.hasSig = true
	s.assignmentSig = assignment
	s.dispatchSig = dispatch
}

func signatureInput(jobs []printago.PrintJob, printers []printago.Printer, slots []printago.PrinterSlot, groups []PlanGroup, prioritized []string, processLowPriority bool) SignatureInput {
	sigJobs := make([]SignatureJob, len(jobs))
	for i, job := range jobs {
		sigJobs[i] = SignatureJob{
			ParentJobID:  derefString(job.ParentJobID),
			ID:           job.ID,
			Priority:     job.Priority,
			CreatedAt:    job.CreatedAt,
			RequiredTags: job.RequiredPrinterTags,
		}
	}
	slotsByPrinter := make(map[string][]SignatureSlot)
	for _, slot := range slots {
		slotsByPrinter[slot.PrinterID] = append(slotsByPrinter[slot.PrinterID], SignatureSlot{
			MaterialID: derefString(slot.MaterialID),
			VariantID:  derefString(slot.VariantID),
		})
	}
	sigPrinters := make([]SignaturePrinter, len(printers))
	for i, printer := range printers {
		sigPrinters[i] = SignaturePrinter{
			ID:    printer.ID,
			Tags:  printer.Tags,
			Slots: slotsByPrinter[printer.ID],
		}
	}
	return SignatureInput{
		Groups:             groups,
		Jobs:               sigJobs,
		Printers:           sigPrinters,
		PrioritizedJobIDs:  prioritized,
		ProcessLowPriority: processLowPriority,
	}
}

func missingMemberIDs(ids []string, groups []printago.MatchGroup) []string {
	seen := make(map[string]struct{})
	for _, group := range groups {
		for _, id := range group.MemberPrintJobIDs {
			seen[id] = struct{}{}
		}
	}
	missing := make([]string, 0)
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		missing = append(missing, id)
	}
	return missing
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// publishLoaded reports the saved switch before fallible poll work.
// A missing file has no saved switch, so it stays unpublished until a later publish.
func (s *Scheduler) publishLoaded(gen uint64, state State) {
	if _, err := os.Stat(s.cfg.StateFile); err != nil {
		return
	}
	s.mu.Lock()
	if !s.samePass(gen) || s.cache.snapshot() != nil {
		s.mu.Unlock()
		return
	}
	s.storePlan(Plan{Enabled: state.Enabled})
	s.mu.Unlock()
	s.notifyPlans()
}

// Keep the last assignment as a preview during disable cleanup.
func (s *Scheduler) publishSwitch(enabled bool) {
	next := Plan{Enabled: enabled}
	if current := s.cache.snapshot(); current != nil {
		if _, ok := s.client.(snapshotSource); !ok || !enabled {
			next.Rows = current.Rows
			next.Revision = current.Revision
		}
		next.Err = current.Err
	}
	s.storePlan(next)
}

func (s *Scheduler) planGroups(ctx context.Context, result printago.GroupMatchingResult, jobs []printago.PrintJob, tags map[string][]string) ([]PlanGroup, error) {
	required := make(map[string]map[string]string, len(jobs))
	for _, job := range jobs {
		required[job.ID] = job.RequiredPrinterTags
	}
	groups := make([]PlanGroup, 0, len(result.Groups))
	for _, group := range result.Groups {
		var checks map[string][]Check
		if tagsMatchFailure(group.Printers) {
			key := signatureDigest([]any{group.RepresentativePrintJobID, sortedCopy(group.MemberPrintJobIDs)})
			troubleCtx := ctx
			if key == s.matchFailure.troubleshoot {
				troubleCtx = printago.WithRetry(ctx)
			}
			trouble, err := s.client.MatchingTroubleshoot(troubleCtx, group.RepresentativePrintJobID)
			if err != nil {
				s.matchFailure.troubleshoot = key
				return nil, err
			}
			if key == s.matchFailure.troubleshoot {
				s.matchFailure.troubleshoot = ""
			}
			checks, err = troubleChecks(trouble)
			if err != nil {
				return nil, err
			}
			for _, printer := range group.Printers {
				if printer.FirstFailedCheck != "tags-match" {
					continue
				}
				evidence := checks[printer.PrinterID]
				if !hasTagEvidence(evidence) {
					return nil, errors.New("missing tag matching evidence")
				}
				if !previewTagsMatchEdge(evidence, tags[printer.PrinterID]) {
					continue
				}
				if !slices.ContainsFunc(evidence, func(c Check) bool { return c.Code == "ready" }) {
					return nil, errors.New("missing readiness evidence")
				}
				for _, id := range group.MemberPrintJobIDs {
					if !directTagsCovered(required[id], evidence) {
						return nil, fmt.Errorf("missing tag matching evidence for job %s on printer %s", id, printer.PrinterID)
					}
				}
			}
		}
		groups = append(groups, PlanGroup{
			MemberIDs:        group.MemberPrintJobIDs,
			RepresentativeID: group.RepresentativePrintJobID,
			Verdicts:         verdictsOf(group.Printers),
			Checks:           checks,
		})
	}
	return groups, nil
}

func tagsMatchFailure(printers []printago.MatchPrinterVerdict) bool {
	for _, printer := range printers {
		if printer.FirstFailedCheck == "tags-match" {
			return true
		}
	}
	return false
}

func troubleChecks(result printago.MatchingTroubleshootResult) (map[string][]Check, error) {
	checks := make(map[string][]Check, len(result.Printers))
	for _, printer := range result.Printers {
		if _, exists := checks[printer.PrinterID]; exists || strings.TrimSpace(printer.PrinterID) == "" {
			return nil, errors.New("missing or repeated troubleshoot printer ID")
		}
		sawReady := false
		converted := make([]Check, len(printer.Checks))
		for i, check := range printer.Checks {
			if check.Code == "ready" {
				if sawReady {
					return nil, errors.New("repeated readiness evidence")
				}
				sawReady = true
			}
			comparisons := make([]Comparison, len(check.Comparisons))
			for j, comparison := range check.Comparisons {
				comparisons[j] = Comparison{
					Key:         comparison.Key,
					Requirement: comparison.Requirement,
					Matched:     comparison.Matched,
				}
			}
			converted[i] = Check{
				Code:        check.Code,
				Passed:      check.Passed,
				Comparisons: comparisons,
			}
		}
		checks[printer.PrinterID] = converted
	}
	return checks, nil
}

func verdictsOf(printers []printago.MatchPrinterVerdict) []Verdict {
	out := make([]Verdict, len(printers))
	for i, printer := range printers {
		out[i] = Verdict{
			PrinterID:        printer.PrinterID,
			Matched:          printer.Matched,
			Compatible:       printer.Compatible,
			FirstFailedCheck: printer.FirstFailedCheck,
		}
	}
	return out
}

func jobIDs(jobs []printago.PrintJob) []string {
	ids := make([]string, len(jobs))
	for i, job := range jobs {
		ids[i] = job.ID
	}
	return ids
}

func planJobs(jobs []printago.PrintJob) []PlanJob {
	out := make([]PlanJob, len(jobs))
	for i, job := range jobs {
		parent := ""
		if job.ParentJobID != nil {
			parent = *job.ParentJobID
		}
		out[i] = PlanJob{
			ID:           job.ID,
			ParentJobID:  parent,
			Priority:     job.Priority,
			CreatedAt:    job.CreatedAt,
			RequiredTags: job.RequiredPrinterTags,
		}
	}
	return out
}

func printerNames(printers []printago.Printer) map[string]string {
	names := make(map[string]string, len(printers))
	for _, printer := range printers {
		names[printer.ID] = printer.Name
	}
	return names
}

func printerTags(printers []printago.Printer) map[string][]string {
	tags := make(map[string][]string, len(printers))
	for _, printer := range printers {
		tags[printer.ID] = printer.Tags
	}
	return tags
}

func removeID(ids []string, drop string) []string {
	kept := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != drop {
			kept = append(kept, id)
		}
	}
	return kept
}

func idSet(ids []string) map[string]struct{} {
	if len(ids) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}

func readyAssignments(plan Plan, groups []PlanGroup) map[string]bool {
	ready := make(map[string]bool)
	for jobID, row := range plan.Rows {
		if row.Status != StatusAssigned {
			continue
		}
		verdict, checks, ok := memberVerdict(groups, jobID, row.PrinterID)
		if ok && Eligible([]Verdict{verdict}, verdict.PrinterID) && printerReady(verdict, checks) {
			ready[jobID] = true
		}
	}
	return ready
}

func printerReady(verdict Verdict, checks []Check) bool {
	sawReady := false
	for _, check := range checks {
		if check.Code != "ready" {
			continue
		}
		sawReady = true
		if !check.Passed {
			return false
		}
	}
	if sawReady {
		return true
	}
	return verdict.FirstFailedCheck != "ready" && verdict.FirstFailedCheck != "tags-match"
}

func memberVerdict(groups []PlanGroup, jobID, printerID string) (Verdict, []Check, bool) {
	for _, group := range groups {
		if !slices.Contains(group.MemberIDs, jobID) {
			continue
		}
		for _, verdict := range group.Verdicts {
			if verdict.PrinterID == printerID {
				return verdict, group.Checks[printerID], true
			}
		}
	}
	return Verdict{}, nil, false
}
