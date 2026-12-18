package smartqueue

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
)

func TestReconcileRetryDispatchSkipsRunAfterDisable(t *testing.T) {
	api := &passClient{}
	path := filepath.Join(t.TempDir(), "smart-queue.json")
	if err := SaveState(path, State{Enabled: true, HasMergingSnapshot: true, AutomaticMerging: true}); err != nil {
		t.Fatal(err)
	}
	sched := NewScheduler(api, Config{StateFile: path})
	sched.publishIfCurrent(sched.passGen, readyPassPlan())
	gen := sched.passGen

	if err := sched.Disable(context.Background()); err != nil {
		t.Fatalf("Disable() error = %v", err)
	}
	err := sched.retryDispatch(context.Background(), gen, readyPassGroups(), "assign", "dispatch")
	if !errors.Is(err, errPassEnded) {
		t.Fatalf("retryDispatch() error = %v, want pass ended", err)
	}
	if api.runCalls != 0 {
		t.Fatalf("RunQueue calls = %d, want 0", api.runCalls)
	}
	state, loadErr := LoadState(path)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if state.Enabled {
		t.Fatal("state enabled, want the saved off switch")
	}
}

func TestReconcileRunIfReadySkipsRunAfterDisable(t *testing.T) {
	api := &passClient{}
	path := filepath.Join(t.TempDir(), "smart-queue.json")
	if err := SaveState(path, State{Enabled: true, HasMergingSnapshot: true, AutomaticMerging: true}); err != nil {
		t.Fatal(err)
	}
	sched := NewScheduler(api, Config{StateFile: path})
	sched.publishIfCurrent(sched.passGen, readyPassPlan())
	gen := sched.passGen

	if err := sched.Disable(context.Background()); err != nil {
		t.Fatalf("Disable() error = %v", err)
	}
	err := sched.runIfReady(context.Background(), gen, readyPassPlan(), readyPassGroups())
	if !errors.Is(err, errPassEnded) {
		t.Fatalf("runIfReady() error = %v, want pass ended", err)
	}
	if api.runCalls != 0 {
		t.Fatalf("RunQueue calls = %d, want 0", api.runCalls)
	}
	state, loadErr := LoadState(path)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if state.Enabled {
		t.Fatal("state enabled, want the saved off switch")
	}
}

func readyPassPlan() Plan {
	return Plan{
		Enabled: true,
		Rows: map[string]Row{
			"job-1": {PrinterID: "p1", PrinterName: "Alpha", Status: StatusAssigned},
		},
	}
}

func readyPassGroups() []PlanGroup {
	return []PlanGroup{{
		MemberIDs:        []string{"job-1"},
		RepresentativeID: "job-1",
		Verdicts: []Verdict{{
			PrinterID: "p1",
			Matched:   true,
		}},
	}}
}

type passClient struct {
	runCalls int
}

func (c *passClient) GetPrinters(context.Context) ([]printago.Printer, error) { return nil, nil }
func (c *passClient) GetPrinterSlots(context.Context) ([]printago.PrinterSlot, error) {
	return nil, nil
}
func (c *passClient) GetMaterials(context.Context) ([]printago.Material, error) { return nil, nil }
func (c *passClient) GetMaterialVariants(context.Context) ([]printago.MaterialVariant, error) {
	return nil, nil
}
func (c *passClient) UpdatePrinterTags(context.Context, string, []string) error { return nil }
func (c *passClient) ConfirmPrinterReady(context.Context, string, bool) error   { return nil }
func (c *passClient) GetPrintJobs(context.Context) ([]printago.PrintJob, error) { return nil, nil }
func (c *passClient) GetPrintJob(context.Context, string) (printago.PrintJob, error) {
	return printago.PrintJob{}, nil
}
func (c *passClient) GetPrintJobsByStatus(context.Context, string) ([]printago.PrintJob, error) {
	return nil, nil
}
func (c *passClient) GetActivePrintJobs(context.Context) ([]printago.PrintJob, error) {
	return nil, nil
}
func (c *passClient) GetPrintJobTelemetry(context.Context, string) (printago.PrintTelemetry, error) {
	return printago.PrintTelemetry{}, nil
}
func (c *passClient) GetPartMaterialAssignments(context.Context, string) ([]printago.PartMaterialAssignment, error) {
	return nil, nil
}
func (c *passClient) CancelPrintJob(context.Context, string) error { return nil }
func (c *passClient) PausePrintJob(context.Context, string) error  { return nil }
func (c *passClient) ResumePrintJob(context.Context, string) error { return nil }
func (c *passClient) SendPrinterCommand(context.Context, string, string) error {
	return nil
}
func (c *passClient) SetChamberLight(context.Context, string, bool) error { return nil }
func (c *passClient) PrioritizePrintJob(context.Context, string) error    { return nil }
func (c *passClient) UpdatePrintJobTags(context.Context, string, map[string]string) error {
	return nil
}
func (c *passClient) SetPrintJobUserTags(context.Context, []string, []string, []string) error {
	return nil
}
func (c *passClient) GetStoreSettings(context.Context) (printago.StoreSettings, error) {
	return printago.StoreSettings{}, nil
}
func (c *passClient) UpdateStoreSettings(context.Context, printago.StoreSettingsUpdate) error {
	return nil
}
func (c *passClient) GroupMatching(context.Context, []string) (printago.GroupMatchingResult, error) {
	return printago.GroupMatchingResult{}, nil
}
func (c *passClient) MatchingTroubleshoot(context.Context, string) (printago.MatchingTroubleshootResult, error) {
	return printago.MatchingTroubleshootResult{}, nil
}
func (c *passClient) RunQueue(context.Context) error {
	c.runCalls++
	return nil
}

func TestPublishIfCurrentKeepsNewerSwitch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "smart-queue.json")
	if err := SaveState(path, State{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	sched := NewScheduler(&passClient{}, Config{StateFile: path})
	gen, err := sched.beginPass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer sched.endPass()

	sched.mu.Lock()
	sched.passGen++
	sched.publishSwitch(false)
	sched.mu.Unlock()

	published := sched.publishIfCurrent(gen, Plan{
		Enabled: true,
		Rows:    map[string]Row{"job": {Status: StatusAssigned, PrinterID: "p1"}},
	})
	if published {
		t.Fatal("publishIfCurrent published a plan after a newer switch")
	}
	snap := sched.Snapshot()
	if snap == nil || snap.Enabled {
		t.Fatalf("Snapshot() = %+v, want the newer off switch", snap)
	}
	if _, ok := snap.Rows["job"]; ok {
		t.Fatalf("rows = %#v, want the stale plan left unpublished", snap.Rows)
	}
}

func TestPublishIfCurrentListenerReleasesSchedulerLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "smart-queue.json")
	if err := SaveState(path, State{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	sched := NewScheduler(&passClient{}, Config{StateFile: path})
	gen, err := sched.beginPass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer sched.endPass()

	locked := make(chan struct{})
	sched.SetPlanListener(func(*Plan) {
		sched.mu.Lock()
		sched.passWork = sched.workGen
		sched.mu.Unlock()
		close(locked)
	})
	if !sched.publishIfCurrent(gen, Plan{Enabled: true}) {
		t.Fatal("publishIfCurrent skipped the current pass")
	}
	select {
	case <-locked:
	case <-time.After(time.Second):
		t.Fatal("listener did not return; it ran while the scheduler mutex was held")
	}
}

func TestPublishIfCurrentStoresTheCurrentPlan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "smart-queue.json")
	if err := SaveState(path, State{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	sched := NewScheduler(&passClient{}, Config{StateFile: path})
	gen, err := sched.beginPass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer sched.endPass()

	if !sched.publishIfCurrent(gen, Plan{
		Enabled: true,
		Rows:    map[string]Row{"job": {Status: StatusWaiting}},
	}) {
		t.Fatal("publishIfCurrent skipped the current pass")
	}
	snap := sched.Snapshot()
	if snap == nil || !snap.Enabled || snap.Rows["job"].Status != StatusWaiting {
		t.Fatalf("Snapshot() = %+v, want the current on plan", snap)
	}
}

func TestSwitchListenerCanDisable(t *testing.T) {
	sched := NewScheduler(&passClient{}, Config{StateFile: filepath.Join(t.TempDir(), "state.json")})
	var seen []bool
	sched.SetPlanListener(func(p *Plan) {
		seen = append(seen, p.Enabled)
		if p.Enabled {
			if err := sched.Disable(t.Context()); err != nil {
				t.Error(err)
			}
		}
	})
	done := make(chan error, 1)
	go func() { done <- sched.Enable(t.Context()) }()
	select {
	case err := <-done:
		if err != nil || len(seen) != 2 || !seen[0] || seen[1] || sched.Snapshot().Enabled {
			t.Fatalf("enable = %v, events %v", err, seen)
		}
	case <-time.After(time.Second):
		t.Fatal("listener blocked")
	}
}
