package smartqueue

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
)

type snapshotSource interface {
	Snapshot() printago.Snapshot
}

// Only a coherent store snapshot can establish whether a previous response
// is still valid. Plain REST clients continue to read fresh verdicts.
func (s *Scheduler) pollSnapshot(ctx context.Context, gen uint64, state State, source snapshotSource) error {
	s.publishLoaded(gen, state)
	settingsErr, resumed, err := s.applySettings(ctx, gen, state)
	if err != nil {
		return err
	}
	if store, ok := source.(interface {
		ReconcileQueueWrites(context.Context, bool) error
	}); ok && (s.uncertainDispatch || s.uncertainReservation) {
		if err = store.ReconcileQueueWrites(ctx, s.uncertainDispatch); err != nil {
			return err
		}
		if err = s.stopped(ctx, gen); err != nil {
			return err
		}
		if s.uncertainDispatch {
			s.mu.Lock()
			s.revalidate = true
			s.mu.Unlock()
		}
		s.uncertainDispatch, s.uncertainReservation = false, false
	}
	snap := source.Snapshot()
	if !snap.Ready {
		return errPassEnded
	}
	if err = s.stopped(ctx, gen); err != nil {
		return err
	}
	s.revision, s.revisionDone = snap.Revision, snap.RevisionDone
	s.reservationTags = make(map[string]map[string]string, len(snap.Pending))
	for _, job := range snap.Pending {
		s.reservationTags[job.ID] = job.RequiredPrinterTags
	}
	state, err = s.dropStalePriorities(gen, state, snap.Pending)
	if err != nil {
		return s.failOrEnded(ctx, gen, err)
	}
	printers := slices.Collect(maps.Values(snap.Printers))
	fresh, matchErr := s.matchSnapshot(ctx, snap, printers)
	current := source.Snapshot()
	if !current.Ready || current.Generation != snap.Generation {
		return errPassEnded
	}
	// Keep successful results keyed to the original inputs. The next pass
	// checks fleet and member dependencies before reusing any group.
	if matchErr == nil {
		s.evidence.groups = append(s.evidence.groups, fresh...)
	}
	if err = s.stopped(ctx, gen); err != nil {
		return err
	}
	if current.Revision != snap.Revision {
		return errPassEnded
	}
	if matchErr != nil {
		return s.groupsFailed(ctx, gen, state, snap.Pending, matchErr)
	}
	return s.route(ctx, gen, state, snap.Pending, printers, slices.Collect(maps.Values(snap.Slots)), s.evidence.groups, settingsResult{
		ready: true, err: settingsErr, resumed: resumed, low: &snap.LowPriority,
	})
}

type matchingEvidence struct {
	fleet  string
	jobs   map[string]string
	ready  map[string]bool
	groups []PlanGroup
}

// Each response covers all printers, but only the requested jobs. Reuse
// a group as a unit while every member still has identical requirements.
func (s *Scheduler) matchSnapshot(ctx context.Context, snap printago.Snapshot, printers []printago.Printer) ([]PlanGroup, error) {
	next := matchingInputs(snap)
	s.mu.Lock()
	refresh := s.revalidate
	s.revalidate = false
	s.mu.Unlock()
	missing := maps.Clone(next.jobs)
	prev := s.evidence
	if !refresh && prev.fleet == next.fleet {
		for _, g := range prev.groups {
			if slices.ContainsFunc(g.MemberIDs, func(id string) bool { return prev.jobs[id] != next.jobs[id] }) {
				continue
			}
			for _, id := range g.MemberIDs {
				delete(missing, id)
			}
			updateReadiness(&g, prev.ready, next.ready)
			next.groups = append(next.groups, g)
		}
	}
	s.evidence = next
	if len(missing) > 0 {
		jobs := make([]printago.PrintJob, 0, len(missing))
		for _, job := range snap.Pending {
			if _, ok := missing[job.ID]; ok {
				jobs = append(jobs, job)
			}
		}
		return s.loadGroups(ctx, jobs, printers, signatureDigest([]any{next.fleet, missing}))
	}
	s.matchFailure = matchingFailure{}
	return nil, nil
}

// A ready transition changes dispatch only. Keep all other checks, including
// tag and availability failures, exactly as returned by Printago.
func updateReadiness(group *PlanGroup, before, after map[string]bool) {
	for i, v := range group.Verdicts {
		ready := after[v.PrinterID]
		if before[v.PrinterID] == ready {
			continue
		}
		checks := group.Checks[v.PrinterID]
		if len(checks) > 0 || nonBlockingFailure(v.FirstFailedCheck) && v.FirstFailedCheck != "ready" {
			if group.Checks == nil {
				group.Checks = map[string][]Check{}
			}
			checks = slices.DeleteFunc(checks, func(c Check) bool { return c.Code == "ready" })
			group.Checks[v.PrinterID] = append(checks, Check{Code: "ready", Passed: ready})
		} else if v.FirstFailedCheck == "ready" || v.FirstFailedCheck == "" {
			if ready {
				group.Verdicts[i].FirstFailedCheck = ""
			} else {
				group.Verdicts[i].FirstFailedCheck = "ready"
			}
		}
	}
}

func matchingInputs(snap printago.Snapshot) matchingEvidence {
	next := matchingEvidence{jobs: map[string]string{}, ready: map[string]bool{}}
	printers := maps.Clone(snap.Printers)
	for id, p := range printers {
		next.ready[id] = p.ConfirmedReady
		p.Name, p.ConfirmedReady, p.Tags = "", false, sortedCopy(p.Tags)
		printers[id] = p
	}
	active := map[string]*string{}
	for _, job := range snap.Active {
		active[job.ID] = job.AssignedPrinterID
	}
	loaded := newDependencies()
	for _, slot := range snap.Slots {
		loaded.add(snap, derefString(slot.MaterialID), derefString(slot.VariantID))
	}
	next.fleet = signatureDigest([]any{snap.Generation, printers, active, snap.Slots, loaded})
	parts := map[string]map[string]printago.PartMaterialAssignment{}
	for id, a := range snap.Assignments {
		if parts[a.PartID] == nil {
			parts[a.PartID] = map[string]printago.PartMaterialAssignment{}
		}
		parts[a.PartID][id] = a
	}
	for _, job := range snap.Pending {
		if job.Hidden || derefString(job.ParentJobID) != "" || job.Priority == LowPriority && !snap.LowPriority {
			continue
		}
		if _, err := time.Parse(time.RFC3339, job.CreatedAt); err != nil {
			continue
		}
		assignments := parts[derefString(job.PartID)]
		deps := newDependencies()
		for _, a := range assignments {
			deps.add(snap, a.MaterialID, a.VariantID)
		}
		deps.specs(snap, job.MaterialAssignments)
		if job.PartBuild != nil {
			deps.specs(snap, job.PartBuild.MaterialAssignments)
		}
		next.jobs[job.ID] = signatureDigest([]any{job.GroupID, job.PartID, job.PartBuild, job.Extensions,
			job.MaterialAssignments, assignments, deps, withoutReservationTags(job.RequiredPrinterTags)})
	}
	return next
}

type materialDependencies struct {
	Materials map[string]printago.Material
	Variants  map[string]printago.MaterialVariant
}

func newDependencies() materialDependencies {
	return materialDependencies{map[string]printago.Material{}, map[string]printago.MaterialVariant{}}
}

func (d materialDependencies) specs(snap printago.Snapshot, assignments printago.MaterialAssignments) {
	for _, specs := range assignments {
		for _, spec := range specs {
			d.add(snap, spec.MaterialID, spec.VariantID)
		}
	}
}

func (d materialDependencies) add(snap printago.Snapshot, material, variant string) {
	if v, ok := snap.Variants[variant]; ok {
		d.Variants[variant] = v
		d.Materials[v.MaterialID] = snap.Materials[v.MaterialID]
	}
	if material != "" {
		d.Materials[material] = snap.Materials[material]
	}
}

type reservationStore interface {
	ApplyReservation(uint64, map[string]map[string]string, func() error) (uint64, <-chan struct{}, error)
}

func (s *Scheduler) writeReservation(ids []string, write func() error) error {
	store, ok := s.client.(reservationStore)
	if !ok {
		return write()
	}
	tags := make(map[string]map[string]string, len(ids))
	for _, id := range ids {
		tags[id] = s.reservationTags[id]
	}
	revision, done, err := store.ApplyReservation(s.revision, tags, write)
	s.uncertainReservation = uncertainWrite(err)
	if done != nil {
		s.revision, s.revisionDone = revision, done
	}
	return err
}
