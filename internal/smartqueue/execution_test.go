package smartqueue_test

import (
	"context"
	"errors"
	"testing"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

func TestSwappedVerdicts(t *testing.T) {
	for _, failure := range []string{"available", "ready"} {
		t.Run(failure, func(t *testing.T) {
			e := newEnableEnv(t)
			saveSchedulerState(t, e.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
			set := func(a, b string) {
				e.api.groups = oneGroup("old", []string{"old"}, "p1", a == "", a)
				e.api.groups.Groups = append(e.api.groups.Groups, oneGroup("young", []string{"young"}, "p1", b == "", b).Groups...)
				if err := e.sched.Poll(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			set(failure, "")
			e.api.resetCalls()
			set("", failure)
			if e.sched.Snapshot().Rows["old"].PrinterID != "p1" || e.api.runCalls != 1 {
				t.Fatalf("swap missed %+v runs %d", e.sched.Snapshot(), e.api.runCalls)
			}
		})
	}
}

func TestStoreExecution(t *testing.T) {
	for _, phase := range []string{"echo", "write", "run", "rename"} {
		t.Run(phase, func(t *testing.T) {
			e := newEnableEnv(t)
			store := printago.NewStore(e.api)
			s := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: e.path})
			if err := s.Enable(t.Context()); err != nil {
				t.Fatal(err)
			}
			store.Connected(t.Context())
			change := func() {
				if err := store.Apply("printers", []byte(`{"entityType":"printers","action":"UPDATE","entities":{"p1":{"id":"p1","tags":["build_plate_smooth"]}}}`)); err != nil {
					t.Fatal(err)
				}
			}
			switch phase {
			case "write":
				e.api.duringTag = change
			case "run":
				e.api.duringRun = change
			case "rename":
				e.api.duringRun = func() {
					if err := store.Apply("print_jobs", []byte(`{"action":"UPDATE","entityType":"print_jobs","entities":{"old":{"label":"renamed"}}}`)); err != nil {
						t.Fatal(err)
					}
				}
			}
			poll := func() {
				if err := s.Poll(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			poll()
			if phase != "echo" {
				if len(s.Snapshot().Rows) != 0 || phase == "write" && (len(e.api.tagPatches) != 0 || e.api.runCalls != 0) {
					t.Fatalf("stale execution %+v calls %v", s.Snapshot(), e.api.calls)
				}
				if phase == "rename" {
					poll()
					if e.api.runCalls != 1 || len(e.api.groupIDs) != 1 || s.Snapshot().Revision != store.Snapshot().Revision || s.Snapshot().Rows["old"].PrinterID != "p1" {
						t.Fatalf("missed publication or repeated run %v %+v", e.api.calls, s.Snapshot())
					}
				}
				return
			}
			if err := store.Apply("print_jobs", []byte(`{"action":"UPDATE","entityType":"print_jobs","entities":{"old":{"requiredPrinterTags":{"filament.type":"PLA","printer.id":"p1"}}}}`)); err != nil {
				t.Fatal(err)
			}
			poll()
			if e.api.runCalls != 1 || len(e.api.userTags) != 1 || len(e.api.tagPatches) != 1 {
				t.Fatalf("duplicate calls %v", e.api.calls)
			}
			if s.Snapshot().Revision != store.Snapshot().Revision {
				t.Fatal("missing revision")
			}
			e.api.jobs[1].RequiredPrinterTags["printer.id"] = "wrong"
			store.RefreshPrintJobs(t.Context())
			poll()
			if len(e.api.groupIDs) != 1 || len(e.api.tagPatches) != 2 || s.Snapshot().Revision != store.Snapshot().Revision {
				t.Fatalf("drift not reconciled %v", e.api.calls)
			}
			if err := s.Disable(t.Context()); err != nil {
				t.Fatal(err)
			}
			poll()
			if s.Snapshot().Enabled || s.Snapshot().Revision != store.Snapshot().Revision || s.Snapshot().Rows["old"].Order != 1 {
				t.Fatalf("preview %+v", s.Snapshot())
			}
		})
	}
}

func TestStoreUncertainDispatch(t *testing.T) {
	e := newEnableEnv(t)
	e.api.setSingleJob("old", true, "")
	store := printago.NewStore(e.api)
	s := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: e.path})
	if err := s.Enable(t.Context()); err != nil {
		t.Fatal(err)
	}
	store.Connected(t.Context())
	e.api.runErr = errors.New("response lost")
	if err := s.Poll(t.Context()); err == nil {
		t.Fatal("missing error")
	}
	e.api.runErr = nil
	e.api.jobs = nil
	if err := s.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e.api.runCalls != 1 || len(s.Snapshot().Rows) > 0 {
		t.Fatalf("retried completed dispatch %v", e.api.calls)
	}
}

func TestStoreUncertainWriteAfterSlotRecovery(t *testing.T) {
	for _, phase := range []string{"dispatch", "reservation"} {
		t.Run(phase, func(t *testing.T) {
			e := newEnableEnv(t)
			e.api.setSingleJob("old", true, "")
			store := printago.NewStore(e.api)
			s := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: e.path})
			if err := s.Enable(t.Context()); err != nil {
				t.Fatal(err)
			}
			store.Connected(t.Context())
			if phase == "dispatch" {
				e.api.runErr = errors.New("response lost")
			} else {
				e.api.tagErr = errors.New("response lost")
			}
			if err := s.Poll(t.Context()); err == nil {
				t.Fatal("missing write error")
			}
			e.api.runErr, e.api.tagErr = nil, nil
			if phase == "dispatch" {
				e.api.jobs = nil
			} else {
				e.api.jobs[0].RequiredPrinterTags["printer.id"] = "p1"
			}

			e.api.slotsErr = errors.New("slots unavailable")
			store.RefreshPrinterSlots(t.Context())
			if store.Snapshot().Ready {
				t.Fatal("queue still ready after slot failure")
			}
			e.api.slotsErr = nil
			store.RefreshPrinterSlots(t.Context())
			if err := s.Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
			if e.api.runCalls != 1 || len(e.api.tagPatches) != 1 {
				t.Fatalf("unexpected writes after slot recovery %v", e.api.calls)
			}
		})
	}
}

func TestOnlyNewlyReadyAssignmentDispatches(t *testing.T) {
	e := newEnableEnv(t)
	saveSchedulerState(t, e.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
	e.api.groups = oneGroup("old", []string{"old"}, "p1", true, "")
	e.api.groups.Groups = append(e.api.groups.Groups, oneGroup("young", []string{"young"}, "p1", false, "ready").Groups...)
	if err := e.sched.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.api.groups.Groups[1].Printers[0].FirstFailedCheck = ""
	if err := e.sched.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e.api.runCalls != 1 {
		t.Fatal("unassigned readiness caused extra dispatch")
	}
}

func TestStoreUncertainReservation(t *testing.T) {
	e := newEnableEnv(t)
	e.api.setSingleJob("old", true, "")
	store := printago.NewStore(e.api)
	s := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: e.path})
	if err := s.Enable(t.Context()); err != nil {
		t.Fatal(err)
	}
	store.Connected(t.Context())
	e.api.tagErr = errors.New("response lost")
	if err := s.Poll(t.Context()); err == nil || e.api.runCalls != 0 {
		t.Fatal("unconfirmed reservation")
	}
	e.api.tagErr = nil
	e.api.jobs[0].RequiredPrinterTags["printer.id"] = "p1"
	if err := s.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e.api.runCalls != 1 || len(e.api.tagPatches) != 1 {
		t.Fatalf("retried completed pin %v", e.api.calls)
	}
}

func TestReservationDuringJobUpdate(t *testing.T) {
	for _, phase := range []string{"pin", "park", "tag drift", "requeue"} {
		t.Run(phase, func(t *testing.T) {
			e := newEnableEnv(t)
			e.api.setSingleJob("old", true, "")
			if phase == "park" {
				e.api.setSingleJob("old", false, "material-match")
			}
			store := printago.NewStore(e.api)
			s := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: e.path})
			if err := s.Enable(t.Context()); err != nil {
				t.Fatal(err)
			}
			store.Connected(t.Context())
			e.api.duringTag = func() {
				update := func(fields string) {
					if err := store.Apply("print_jobs", []byte(`{"action":"UPDATE","entityType":"print_jobs","entities":{"old":`+fields+`}}`)); err != nil {
						t.Fatal(err)
					}
				}
				switch phase {
				case "tag drift":
					update(`{"requiredPrinterTags":{"printer.id":"operator"}}`)
				case "requeue":
					update(`{"status":"printing"}`)
					update(`{"status":"pending"}`)
				default:
					update(`{"label":"renamed"}`)
				}
			}
			if err := s.Poll(t.Context()); err != nil || e.api.runCalls != 0 {
				t.Fatalf("obsolete pass %v calls %v", err, e.api.calls)
			}
			job := store.Snapshot().Pending[0]
			switch phase {
			case "tag drift", "requeue":
				if job.RequiredPrinterTags["printer.id"] == "p1" {
					t.Fatal("stale pin replaced newer job state")
				}
				return
			}
			e.api.duringTag = nil
			if err := s.Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
			if job.Label != "renamed" || len(e.api.tagPatches)+len(e.api.userTags) != 1 ||
				phase == "park" && len(e.api.userTags) != 1 || phase == "pin" && (len(e.api.tagPatches) != 1 || e.api.runCalls != 1) {
				t.Fatalf("job %+v calls %v", job, e.api.calls)
			}
		})
	}
}

type recoveryAPI struct {
	*enableAPI
	duringPending func()
}

func (a *recoveryAPI) GetPrintJobs(ctx context.Context) ([]printago.PrintJob, error) {
	jobs, err := a.enableAPI.GetPrintJobs(ctx)
	if hook := a.duringPending; hook != nil {
		a.duringPending = nil
		hook()
	}
	return jobs, err
}

func TestStoreInterruptedRecovery(t *testing.T) {
	for _, phase := range []string{"pin", "dispatch", "superseded"} {
		t.Run(phase, func(t *testing.T) {
			e := newEnableEnv(t)
			e.api.setSingleJob("old", true, "")
			api := &recoveryAPI{enableAPI: e.api}
			store := printago.NewStore(api)
			s := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: e.path})
			if err := s.Enable(t.Context()); err != nil {
				t.Fatal(err)
			}
			store.Connected(t.Context())
			if phase == "dispatch" {
				api.runErr = errors.New("response lost")
			} else {
				api.tagErr = errors.New("response lost")
			}
			if err := s.Poll(t.Context()); err == nil {
				t.Fatal("missing write error")
			}
			api.tagErr, api.runErr = nil, nil
			if phase == "dispatch" {
				api.jobs = nil
			} else {
				api.jobs[0].RequiredPrinterTags["printer.id"] = "p1"
			}
			api.duringPending = func() {
				if phase == "superseded" {
					store.RefreshPrintJobs(t.Context())
					return
				}
				if err := store.Apply("print_jobs", []byte(`{"action":"UPDATE","entityType":"print_jobs","entities":{"old":{"label":"renamed"}}}`)); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Poll(t.Context()); err == nil || len(api.tagPatches) != 1 || api.runCalls > 1 {
				t.Fatalf("accepted interrupted recovery, err %v calls %v", err, api.calls)
			}
			if err := s.Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
			if api.runCalls != 1 || len(api.tagPatches) != 1 {
				t.Fatalf("repeated a completed write %v", api.calls)
			}
		})
	}
}

func TestStoreSuccessfulDispatchAfterRecovery(t *testing.T) {
	for _, phase := range []string{"slots", "reconnect"} {
		t.Run(phase, func(t *testing.T) {
			e := newEnableEnv(t)
			e.api.setSingleJob("old", true, "")
			store := printago.NewStore(e.api)
			s := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: e.path})
			if err := s.Enable(t.Context()); err != nil {
				t.Fatal(err)
			}
			store.Connected(t.Context())
			if err := s.Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
			if e.api.runCalls != 1 {
				t.Fatal("missing initial dispatch")
			}
			if phase == "slots" {
				e.api.slotsErr = errors.New("slots unavailable")
				store.RefreshPrinterSlots(t.Context())
				e.api.slotsErr = nil
				store.RefreshPrinterSlots(t.Context())
			} else {
				store.ConnectionLost()
				e.api.jobs[0].RequiredPrinterTags["printer.id"] = "p1"
				store.Connected(t.Context())
			}
			if err := s.Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(e.api.groupIDs) != 2 || e.api.runCalls != 1 || len(e.api.tagPatches) != 1 {
				t.Fatalf("expected revalidation without writes: %v", e.api.calls)
			}
		})
	}
}

func TestRejectMalformedMatchingEvidence(t *testing.T) {
	for _, phase := range []string{"missing ready", "duplicate ready", "empty verdict", "duplicate verdict", "empty troubleshoot", "duplicate troubleshoot"} {
		t.Run(phase, func(t *testing.T) {
			e := newEnableEnv(t)
			setTagsMatchReady(e.api, true)
			g := &e.api.groups.Groups[0]
			tr := &e.api.trouble
			p := &tr.Printers[0]
			switch phase {
			case "missing ready":
				p.Checks = p.Checks[1:]
			case "duplicate ready":
				p.Checks = append(p.Checks, p.Checks[0])
			case "empty verdict":
				g.Printers = append(g.Printers, printago.MatchPrinterVerdict{})
			case "duplicate verdict":
				g.Printers = append(g.Printers, g.Printers[0])
			case "empty troubleshoot":
				tr.Printers = append(tr.Printers, printago.TroubleshootPrinter{})
			case "duplicate troubleshoot":
				tr.Printers = append(tr.Printers, *p)
			}
			saveSchedulerState(t, e.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
			if err := e.sched.Poll(t.Context()); err == nil || len(e.api.userTags)+len(e.api.tagPatches) != 0 || e.api.runCalls != 0 {
				t.Fatalf("err=%v calls=%v", err, e.api.calls)
			}
		})
	}
}

func TestUnknownMatchingPrinter(t *testing.T) {
	for _, recovery := range []string{"refresh", "event"} {
		t.Run(recovery, func(t *testing.T) {
			e := newEnableEnv(t)
			printers := e.api.printers
			e.api.printers = nil
			store := printago.NewStore(e.api)
			s := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: e.path})
			if err := s.Enable(t.Context()); err != nil {
				t.Fatal(err)
			}
			store.Connected(t.Context())
			e.api.resetCalls()
			if recovery == "refresh" {
				e.api.printers = printers
			}
			err := s.Poll(t.Context())
			if recovery == "event" {
				if err == nil || s.Poll(t.Context()) == nil {
					t.Errorf("expected incomplete matching evidence while printer missing")
				}
				if err := store.Apply("printers", []byte(`{"entityType":"printers","action":"INSERT","entities":{"p1":{"id":"p1","tags":[]}}}`)); err != nil {
					t.Fatal(err)
				}
			}
			if len(e.api.tagPatches) != 0 || e.api.runCalls != 0 || len(s.Snapshot().Rows) != 0 {
				t.Fatalf("acted on unknown printer: %v %+v", e.api.calls, s.Snapshot())
			}
			reads := 0
			for _, call := range e.api.calls {
				if call == "get-printers" {
					reads++
				}
			}
			if reads != 1 {
				t.Fatalf("want one printer refresh, got %v", e.api.calls)
			}
			matches := len(e.api.groupIDs)
			if err := s.Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(e.api.groupIDs) != matches+1 || len(e.api.tagPatches) != 1 || e.api.runCalls != 1 || s.Snapshot().Rows["old"].PrinterID != "p1" {
				t.Fatalf("missing fresh dispatch: %v %+v", e.api.calls, s.Snapshot())
			}
		})
	}
}
