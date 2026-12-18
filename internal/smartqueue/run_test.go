package smartqueue_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

type eventAPI struct {
	*enableAPI
	changes chan printago.Change
	block   chan struct{}
}

func (a *eventAPI) SubscribeChanges() (<-chan printago.Change, func()) {
	return a.changes, func() {}
}

func (a *eventAPI) GroupMatching(ctx context.Context, ids []string) (printago.GroupMatchingResult, error) {
	if a.block != nil {
		select {
		case <-a.block:
		case <-ctx.Done():
			return printago.GroupMatchingResult{}, ctx.Err()
		}
	}
	return a.enableAPI.GroupMatching(ctx, ids)
}

func (a *eventAPI) expectMatches(t *testing.T, want int) {
	t.Helper()
	synctest.Wait()
	a.mu.Lock()
	defer a.mu.Unlock()
	if got := len(a.groupIDs); got != want {
		t.Fatalf("got %d matches, want %d", got, want)
	}
}

func runEvents(t *testing.T, setup func(*eventAPI), test func(*testing.T, *eventAPI)) {
	synctest.Test(t, func(t *testing.T) {
		env := newEnableEnv(t)
		api := &eventAPI{enableAPI: env.api, changes: make(chan printago.Change, 128)}
		setup(api)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		sched := smartqueue.NewScheduler(api, smartqueue.Config{StateFile: env.path})
		go sched.Run(ctx)
		synctest.Wait()
		test(t, api)
	})
}

func TestPreviewIdleAfterCleanup(t *testing.T) {
	runEvents(t, func(a *eventAPI) {
		a.jobs = []printago.PrintJob{holdJob("a", time.Hour)}
		a.groups = oneGroup("a", []string{"a"}, "p1", true, "")
	}, func(t *testing.T, a *eventAPI) {
		snapshot := func() (calls []string, userTags, otherWrites int) {
			a.mu.Lock()
			defer a.mu.Unlock()
			return slices.Clone(a.calls), len(a.userTags), len(a.tagPatches) + len(a.updates) + len(a.moved) + a.runCalls
		}
		initial, tags, _ := snapshot()
		if tags != 1 {
			t.Fatalf("expected initial hold cleanup, got %v", initial)
		}
		time.Sleep(5*time.Minute - time.Millisecond)
		synctest.Wait()
		if calls, _, _ := snapshot(); len(calls) != len(initial) {
			t.Fatalf("unexpected idle calls: %v", calls[len(initial):])
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if calls, tags, writes := snapshot(); len(calls) == len(initial) || tags != 1 || writes != 0 {
			t.Fatalf("expected read-only preview refresh, got %v", calls)
		}
	})
}

func TestQuietQueueAndBurst(t *testing.T) {
	runEvents(t, func(*eventAPI) {}, func(t *testing.T, a *eventAPI) {
		time.Sleep(5*time.Minute - time.Millisecond)
		a.expectMatches(t, 1)
		time.Sleep(time.Millisecond)
		a.expectMatches(t, 2)
		for i := range 100 {
			a.jobs[0].ID = "new"
			a.groups = oneGroup("new", []string{"new", "old"}, "p1", true, "")
			a.changes <- printago.PendingChanged
			synctest.Wait()
			if i < 99 {
				time.Sleep(time.Millisecond)
			}
		}
		time.Sleep(499 * time.Millisecond)
		a.expectMatches(t, 2)
		time.Sleep(time.Millisecond)
		a.expectMatches(t, 3)
	})
}

func TestBoundedBurstAndHealth(t *testing.T) {
	runEvents(t, func(*eventAPI) {}, func(t *testing.T, a *eventAPI) {
		a.printers[0].Tags = []string{"new"}
		for range 5 {
			a.changes <- printago.PrintersChanged
			synctest.Wait()
			time.Sleep(400 * time.Millisecond)
		}
		a.expectMatches(t, 2)
		a.printers[0].Tags = nil
		a.changes <- printago.HealthChanged
		a.expectMatches(t, 3)
	})
}

func TestChangeDuringPass(t *testing.T) {
	runEvents(t, func(a *eventAPI) { a.block = make(chan struct{}) }, func(t *testing.T, a *eventAPI) {
		a.changes <- printago.PendingChanged
		synctest.Wait()
		time.Sleep(time.Second)
		a.expectMatches(t, 0)
		close(a.block)
		synctest.Wait()
		if len(a.groupIDs) == 0 {
			t.Fatal("initial pass did not finish")
		}
		n := 0
		for _, call := range a.calls {
			if call == "get-jobs" {
				n++
			}
		}
		if n != 2 {
			t.Fatalf("got %d passes, want 2", n)
		}
	})
}

func TestEventRetryDeadline(t *testing.T) {
	runEvents(t, func(a *eventAPI) { a.groupErr = errors.New("temporary") }, func(t *testing.T, a *eventAPI) {
		a.mu.Lock()
		a.groupErr = nil
		a.mu.Unlock()
		time.Sleep(14900 * time.Millisecond)
		a.changes <- printago.PendingChanged
		synctest.Wait()
		time.Sleep(100 * time.Millisecond)
		a.expectMatches(t, 2)
		time.Sleep(time.Second)
		a.expectMatches(t, 2)
	})
}

func TestEventReadinessReusesReservation(t *testing.T) {
	runEvents(t, func(a *eventAPI) {
		saveSchedulerState(t, a.statePath, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
		a.setSingleJob("one", true, "ready")
	}, func(t *testing.T, a *eventAPI) {
		if a.runCalls != 0 || len(a.tagPatches) != 1 {
			t.Fatalf("initial calls %v", a.calls)
		}
		a.printers[0].ConfirmedReady = true
		a.groups = oneGroup("one", []string{"one"}, "p1", true, "")
		a.changes <- printago.PrintersChanged
		time.Sleep(500 * time.Millisecond)
		synctest.Wait()
		if a.runCalls != 1 || len(a.tagPatches) != 1 {
			t.Fatalf("ready calls %v", a.calls)
		}
	})
}

func TestEventTagBackoff(t *testing.T) {
	runEvents(t, func(a *eventAPI) {
		saveSchedulerState(t, a.statePath, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
		a.setSingleJob("one", true, "")
		a.tagErr = &printago.APIError{Status: 429}
	}, func(t *testing.T, a *eventAPI) {
		a.tagErr = nil
		a.changes <- printago.PendingChanged
		time.Sleep(999 * time.Millisecond)
		synctest.Wait()
		a.mu.Lock()
		if len(a.tagPatches) != 1 {
			t.Fatalf("early retry %v", a.calls)
		}
		a.mu.Unlock()
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if a.runCalls != 1 || len(a.tagPatches) != 2 {
			t.Fatalf("retry calls %v", a.calls)
		}
	})
}

func TestRestoreRetryWhenCleanupStartsTagHold(t *testing.T) {
	runEvents(t, func(a *eventAPI) {
		if err := smartqueue.SaveState(a.statePath, smartqueue.State{HasMergingSnapshot: true}); err != nil {
			t.Fatal(err)
		}
		a.setSingleJob("one", true, "")
		a.jobs[0].RequiredPrinterTags["printer.id"] = "p1"
		a.tagErr = &printago.APIError{Status: 429}
		a.updateErr = errors.New("restore unavailable")
	}, func(t *testing.T, a *eventAPI) {
		// Cleanup enters its minute-long hold at 31s. The failed restore
		// at 30s already has a retry due at 45s.
		time.Sleep(31 * time.Second)
		synctest.Wait()
		a.mu.Lock()
		a.updateErr, a.tagErr = nil, nil
		a.mu.Unlock()
		expectAttempts := func(restores, writes int) {
			t.Helper()
			synctest.Wait()
			a.mu.Lock()
			defer a.mu.Unlock()
			if len(a.updates) != restores || len(a.tagPatches) != writes {
				t.Fatalf("want %d restores and %d cleanup attempts, got %v", restores, writes, a.calls)
			}
		}
		time.Sleep(14*time.Second - time.Millisecond)
		expectAttempts(7, 6)
		time.Sleep(time.Millisecond)
		expectAttempts(8, 6)
		time.Sleep(46*time.Second - time.Millisecond)
		expectAttempts(8, 6)
		time.Sleep(time.Millisecond)
		expectAttempts(8, 7)
	})
}

func TestPreviewMatchingRetryWhenCleanupStartsTagHold(t *testing.T) {
	runEvents(t, func(a *eventAPI) {
		a.setSingleJob("one", true, "")
		a.jobs[0].RequiredPrinterTags["printer.id"] = "p1"
		a.tagErr = &printago.APIError{Status: 429}
	}, func(t *testing.T, a *eventAPI) {
		time.Sleep((1 + 2 + 4 + 8) * time.Second)
		synctest.Wait()
		a.mu.Lock()
		a.groupErr = errors.New("temporary")
		a.mu.Unlock()
		time.Sleep(16 * time.Second)
		a.expectMatches(t, 6)
		a.mu.Lock()
		writes := len(a.tagPatches)
		a.tagErr, a.groupErr = nil, nil
		a.mu.Unlock()
		if writes != 6 {
			t.Fatalf("got %d cleanup attempts, want 6", writes)
		}
		time.Sleep(15*time.Second - time.Millisecond)
		a.expectMatches(t, 6)
		time.Sleep(time.Millisecond)
		a.expectMatches(t, 7)
		time.Sleep(45*time.Second - time.Millisecond)
		synctest.Wait()
		a.mu.Lock()
		writes = len(a.tagPatches)
		a.mu.Unlock()
		if writes != 6 {
			t.Fatalf("got %d cleanup attempts before hold expiry, want 6", writes)
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if len(a.tagPatches) != 7 {
			t.Fatalf("missing cleanup retry %v", a.calls)
		}
	})
}

func TestMatchingRetryDuringTagHold(t *testing.T) {
	runEvents(t, func(a *eventAPI) {
		saveSchedulerState(t, a.statePath, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
		a.setSingleJob("one", true, "")
		a.tagErr = &printago.APIError{Status: 429}
	}, func(t *testing.T, a *eventAPI) {
		// Six consecutive rate limits put tag writes on a one-minute hold.
		time.Sleep((1 + 2 + 4 + 8 + 16) * time.Second)
		synctest.Wait()
		holdUntil := time.Now().Add(time.Minute)
		matches := len(a.groupIDs)
		if len(a.tagPatches) != 6 {
			t.Fatalf("expected six tag attempts, got %v", a.calls)
		}
		a.tagErr = nil
		a.groupErr = errors.New("temporary")
		a.printers[0].Tags = []string{"changed"}
		a.changes <- printago.PrintersChanged
		time.Sleep(500 * time.Millisecond)
		a.expectMatches(t, matches+1)
		a.groupErr = nil
		time.Sleep(15*time.Second - time.Millisecond)
		a.expectMatches(t, matches+1)
		time.Sleep(time.Millisecond)
		a.expectMatches(t, matches+2)
		time.Sleep(time.Until(holdUntil) - time.Millisecond)
		synctest.Wait()
		a.mu.Lock()
		writes := len(a.tagPatches)
		a.mu.Unlock()
		if writes != 6 {
			t.Fatalf("got %d tag attempts before hold expiry, want 6", writes)
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if len(a.tagPatches) != 7 || a.runCalls != 1 {
			t.Fatalf("missing retry at hold expiry %v", a.calls)
		}
	})
}

func TestFailedPassDoesNotDelayRetry(t *testing.T) {
	runEvents(t, func(a *eventAPI) { a.groupErr = errors.New("temporary") }, func(t *testing.T, a *eventAPI) {
		time.Sleep(10 * time.Second)
		a.changes <- printago.PendingChanged
		time.Sleep(time.Second)
		a.expectMatches(t, 2)
		a.mu.Lock()
		a.groupErr = nil
		a.mu.Unlock()
		time.Sleep(4 * time.Second)
		a.expectMatches(t, 3)
	})
}

type delayedMoveAPI struct {
	*eventAPI
	release chan struct{}
}

func (a *delayedMoveAPI) PrioritizePrintJob(ctx context.Context, id string) error {
	select {
	case <-a.release:
		return a.enableAPI.PrioritizePrintJob(ctx, id)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestQuietQueueRestoresPreviewAfterFailedMove(t *testing.T) {
	for _, start := range []string{"before move", "during move"} {
		t.Run(start, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				env := newEnableEnv(t)
				saveSchedulerState(t, env.path, smartqueue.State{})
				env.api.moveErr = errors.New("move failed")
				api := &delayedMoveAPI{&eventAPI{enableAPI: env.api, block: make(chan struct{})}, make(chan struct{})}
				sched := smartqueue.NewScheduler(api, smartqueue.Config{StateFile: env.path})
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				if start == "before move" {
					go sched.Run(ctx)
					synctest.Wait()
				}
				result := make(chan error, 1)
				go func() { result <- sched.Prioritize(ctx, "young") }()
				synctest.Wait()
				if start == "during move" {
					go sched.Run(ctx)
					close(api.block)
					synctest.Wait()
					if plan := sched.Snapshot(); plan != nil && plan.Rows["young"].PrinterID == "p1" {
						t.Error("preview published unconfirmed priority")
					}
				}
				close(api.release)
				if err := <-result; !errors.Is(err, api.moveErr) {
					t.Fatalf("move returned %v", err)
				}
				if start == "before move" {
					close(api.block)
				}
				synctest.Wait()
				assertState(t, env.path, smartqueue.State{})
				if plan := sched.Snapshot(); plan == nil || plan.Rows["old"].PrinterID != "p1" {
					t.Fatalf("missing restored preview: %+v", plan)
				}
			})
		})
	}
}

func TestQuietQueueAppliesPriorityAfterWaiterCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := newEnableEnv(t)
		saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
		api := &eventAPI{enableAPI: env.api, block: make(chan struct{})}
		sched := smartqueue.NewScheduler(api, smartqueue.Config{StateFile: env.path})
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go sched.Run(ctx)
		synctest.Wait()

		request, cancel := context.WithCancel(ctx)
		result := make(chan error, 1)
		go func() { result <- sched.Prioritize(request, "young") }()
		synctest.Wait()
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("priority waiter returned %v", err)
		}
		close(api.block)
		synctest.Wait()
		if plan := sched.Snapshot(); plan == nil || plan.Rows["young"].PrinterID != "p1" {
			t.Fatalf("saved priority missing after matching resumed: %+v", plan)
		}
	})
}

func TestQuietQueueRetriesFailedPriority(t *testing.T) {
	for _, tc := range []struct {
		name  string
		delay time.Duration
		fail  func(*enableAPI)
	}{
		{"matching", 15 * time.Second, func(a *enableAPI) { a.groupErr = errors.New("temporary") }},
		{"tag", time.Second, func(a *enableAPI) { a.tagErr = &printago.APIError{Status: 429} }},
		{"dispatch", 15 * time.Second, func(a *enableAPI) { a.runErr = errors.New("temporary") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				env := newEnableEnv(t)
				saveSchedulerState(t, env.path, smartqueue.State{Enabled: true, HasMergingSnapshot: true})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				go env.sched.Run(ctx)
				synctest.Wait()
				a := env.api
				tc.fail(a)
				if err := env.sched.Prioritize(ctx, "young"); err == nil {
					t.Fatal("expected priority recompute failure")
				}
				synctest.Wait()
				before := a.runCalls
				time.Sleep(tc.delay - time.Millisecond)
				synctest.Wait()
				a.mu.Lock()
				a.groupErr, a.tagErr, a.runErr = nil, nil, nil
				attempts := a.runCalls
				a.mu.Unlock()
				if attempts != before {
					t.Fatalf("early dispatch, got %d attempts, want %d", attempts, before)
				}
				time.Sleep(time.Millisecond)
				synctest.Wait()
				if a.runCalls != before+1 {
					t.Fatalf("missing priority retry %v", a.calls)
				}
			})
		})
	}
}

func TestRunSharesManualSettingsPatch(t *testing.T) {
	for _, action := range []string{"enable", "disable"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				env := newEnableEnv(t)
				change := env.sched.Enable
				if action == "disable" {
					if err := env.sched.Enable(t.Context()); err != nil {
						t.Fatal(err)
					}
					change = env.sched.Disable
				}
				go env.sched.Run(t.Context())
				synctest.Wait()
				before := len(env.api.updates)
				release, entered := blockFirstSettingsCall(env.api)
				done := make(chan error, 1)
				go func() { done <- change(t.Context()) }()
				<-entered
				synctest.Wait()
				close(release)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if got := len(env.api.updates) - before; got != 1 {
					t.Fatalf("got %d settings patches, want 1", got)
				}
			})
		})
	}
}

type blockedJobAPI struct {
	*enableAPI
	release chan struct{}
}

func (a *blockedJobAPI) GetPrintJob(ctx context.Context, id string) (printago.PrintJob, error) {
	select {
	case <-ctx.Done():
		return printago.PrintJob{}, ctx.Err()
	case <-a.release:
	}
	return printago.PrintJob{ID: id, Status: "completed"}, nil
}

func TestRecoveryFencesPollThroughDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEnableEnv(t)
		api := &blockedJobAPI{e.api, make(chan struct{})}
		store := printago.NewStore(api)
		go store.Run(t.Context())
		s := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: e.path})
		if err := s.Enable(t.Context()); err != nil {
			t.Fatal(err)
		}
		store.Connected(t.Context())
		pass, cancel, ok := printago.BeginAutomation(t.Context(), store, printago.QueueAutomation)
		if !ok {
			t.Fatal("not ready")
		}
		defer cancel()
		store.Enqueue("print_jobs", []byte(`{"action":"UPDATE","entityType":"print_jobs","entities":{"missing":{"partName":"clip"}},"changes":{"old":{"status":{"new":"printing"}}}}`))
		synctest.Wait()
		store.Enqueue("print_jobs", []byte(`{"action":"UPDATE","entityType":"print_jobs","changes":{"old":{"status":{"new":"pending"}}}}`))
		if err := s.Poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		if printago.AutomationError(pass) == nil || store.Snapshot().Ready || api.runCalls != 0 || len(api.tagPatches) > 0 {
			t.Errorf("unfenced poll %v", api.calls)
		}
		close(api.release)
		synctest.Wait()
		if err := s.Poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !store.Snapshot().Ready || api.runCalls != 1 {
			t.Fatalf("did not resume %v", api.calls)
		}
	})
}
