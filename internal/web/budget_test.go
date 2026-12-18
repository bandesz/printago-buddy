package web

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bandesz/printago-buddy/internal/jobs"
	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

const matchRequest = "POST /v1/print-jobs/queue/group-matching"

// Keep the REST client and every individual HTTP attempt inside the fake clock.
type budgetTransport struct {
	mu          sync.Mutex
	calls       map[string]int
	enabled     bool
	pending     []printago.PrintJob
	failedCheck string
	failOnce    string
}

func (b *budgetTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	q := r.URL.Query()
	if status := q.Get("status"); status != "" {
		key += " " + status
	}
	if q.Has("offset") {
		key += " offset=" + q.Get("offset")
	}
	b.calls[key]++
	w := httptest.NewRecorder()
	var body any = []string{}
	switch key {
	case b.failOnce:
		b.failOnce = ""
		w.WriteHeader(http.StatusServiceUnavailable)
	case "GET /v1/settings/store":
		body = printago.StoreSettings{AutomaticQueueMatching: !b.enabled}
	case "GET /v1/printers":
		body = []printago.Printer{{ID: "p1", Name: "Printer"}}
	case "GET /v1/print-jobs pending":
		body = b.pending
	case matchRequest:
		body = printago.GroupMatchingResult{Groups: []printago.MatchGroup{{
			RepresentativePrintJobID: "seed", MemberPrintJobIDs: []string{"seed"},
			Printers: []printago.MatchPrinterVerdict{{PrinterID: "p1", FirstFailedCheck: b.failedCheck, Compatible: b.failedCheck == ""}},
		}}}
	case "GET /v1/print-jobs/seed/matching-troubleshoot":
		body = printago.MatchingTroubleshootResult{Printers: []printago.TroubleshootPrinter{{
			PrinterID: "p1",
			Checks: []printago.TroubleshootCheck{{
				Code:        "tags-match",
				Comparisons: []printago.TroubleshootComparison{{Key: "filament.type", Requirement: "PLA"}},
			}},
		}}}
	}
	if err := json.NewEncoder(w).Encode(body); err != nil {
		return nil, err
	}
	return w.Result(), nil
}

func (b *budgetTransport) client(t *testing.T) *printago.Client {
	old := http.DefaultTransport
	http.DefaultTransport = b
	t.Cleanup(func() { http.DefaultTransport = old })
	b.calls = make(map[string]int)
	return printago.NewClientWithBaseURL("key", "store", "https://fixture.invalid")
}

func (b *budgetTransport) takeCalls() map[string]int {
	b.mu.Lock()
	defer b.mu.Unlock()
	calls := b.calls
	b.calls = make(map[string]int)
	return calls
}

func budgetJob(enabled bool) printago.PrintJob {
	j := printago.PrintJob{ID: "seed", CreatedAt: "2000-01-01T00:00:00Z", Status: "pending", PartID: new("part")}
	if enabled {
		j.RequiredPrinterTags = map[string]string{"printer.id": "p1"}
	}
	return j
}

func TestHourlyRequestBudget(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		for _, eligible := range []bool{false, true} {
			t.Run(fmt.Sprintf("enabled=%t/eligible=%t", enabled, eligible), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					runBudgetHour(t, enabled, eligible)
				})
			})
		}
	}
}

func runBudgetHour(t *testing.T, enabled, eligible bool) {
	b := &budgetTransport{enabled: enabled, pending: []printago.PrintJob{}}
	if eligible {
		b.pending = []printago.PrintJob{budgetJob(enabled)}
	}
	store := printago.NewStore(b.client(t))
	file := filepath.Join(t.TempDir(), "queue.json")
	if err := smartqueue.SaveState(file, smartqueue.State{Enabled: enabled, HasMergingSnapshot: enabled}); err != nil {
		t.Fatal(err)
	}
	scheduler := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: file})
	server, err := NewServer(store, scheduler, 0)
	if err != nil {
		t.Fatal(err)
	}
	hub := NewHub(server)
	scheduler.SetPlanListener(hub.PlanListener())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store.Connected(ctx)
	go store.Run(ctx)
	go hub.Start(ctx)
	go func() {
		if err := scheduler.Run(ctx); err != ctx.Err() {
			t.Error(err)
		}
	}()
	synctest.Wait()
	checkPlan := func() {
		t.Helper()
		p := scheduler.Snapshot()
		if !store.Snapshot().Ready || p.Err != "" || p.Enabled != enabled || (p.Rows["seed"].PrinterID == "p1") != eligible {
			t.Fatalf("unexpected plan %+v", p)
		}
	}
	checkPlan()
	b.takeCalls()
	routes := server.routes()
	for range 3 {
		for _, path := range []string{"/queue", "/printers"} {
			w := httptest.NewRecorder()
			routes.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
			if w.Code != 200 {
				t.Fatalf("%s: %d", path, w.Code)
			}
		}
	}
	synctest.Wait()
	if calls := b.takeCalls(); len(calls) > 0 {
		t.Fatalf("viewers added %v", calls)
	}
	tagger := jobs.NewFilamentTaggerJob(store)
	for range 60 {
		time.Sleep(time.Minute)
		tagger.RunContext(ctx)
		synctest.Wait()
	}
	checkPlan()
	want := map[string]int{
		"GET /v1/settings/store":                60,
		"GET /v1/print-jobs pending":            12,
		"GET /v1/print-jobs printing":           4,
		"GET /v1/print-jobs paused":             4,
		"GET /v1/print-jobs sending-to-printer": 4,
		"GET /v1/printers":                      2,
		"GET /v1/printer-slots":                 2,
	}
	if eligible {
		want[matchRequest] = 12
	}
	if calls := b.takeCalls(); !maps.Equal(calls, want) {
		t.Fatalf("got %v, want %v", calls, want)
	}
}

func TestBudgetPagination(t *testing.T) {
	b := &budgetTransport{}
	for i := range 200 {
		b.pending = append(b.pending, printago.PrintJob{ID: fmt.Sprint(i), Status: "pending"})
	}
	pending, err := b.client(t).GetPrintJobs(t.Context())
	if calls := b.takeCalls(); err != nil || len(pending) != 200 || !maps.Equal(calls, map[string]int{"GET /v1/print-jobs pending": 1, "GET /v1/print-jobs pending offset=200": 1}) {
		t.Fatalf("%d pending, err %v, calls %v", len(pending), err, calls)
	}
}

func TestBudgetTroubleshooting(t *testing.T) {
	b := &budgetTransport{pending: []printago.PrintJob{budgetJob(false)}, failedCheck: "tags-match"}
	s := printago.NewStore(b.client(t))
	s.Connected(t.Context())
	scheduler := smartqueue.NewScheduler(s, smartqueue.Config{StateFile: filepath.Join(t.TempDir(), "queue.json")})
	b.takeCalls()
	for range 2 {
		if err := scheduler.Poll(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls := b.takeCalls(); !maps.Equal(calls, map[string]int{matchRequest: 1, "GET /v1/print-jobs/seed/matching-troubleshoot": 1}) {
		t.Fatalf("calls %v", calls)
	}
}

func TestBudgetFailedSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &budgetTransport{failOnce: "GET /v1/printers"}
		s := printago.NewStore(b.client(t))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s.Connected(ctx)
		go s.Run(ctx)
		synctest.Wait()
		if s.Snapshot().Ready {
			t.Fatal("failed snapshot ready")
		}
		b.takeCalls()
		time.Sleep(time.Second)
		synctest.Wait()
		if calls := b.takeCalls(); !s.Snapshot().Ready || !maps.Equal(calls, map[string]int{"GET /v1/printers": 1}) {
			t.Fatalf("recovery calls %v", calls)
		}
	})
}
