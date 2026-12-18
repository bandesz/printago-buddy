package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

type trafficStore struct {
	*printago.Store
	hits, calls int
}

func (s *trafficStore) GetPrintJobs(ctx context.Context) ([]printago.PrintJob, error) {
	s.calls++
	jobs, err := s.Store.GetPrintJobs(ctx)
	if err == nil {
		s.hits++
	}
	return jobs, err
}

func (s *trafficStore) Snapshot() printago.Snapshot {
	s.calls++
	snap := s.Store.Snapshot()
	if snap.Ready {
		s.hits++
	}
	return snap
}

// Drive one minute of 15s polls, a settled burst and a reconnect explicitly.
// Each phase includes one queue view. Only ready snapshots and successful pending reads count as hits.
func TestQueueTrafficBaseline(t *testing.T) {
	var reads, matches, writes atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/print-jobs/queue/group-matching":
			matches.Add(1)
			var body struct {
				IDs []string `json:"printJobIds"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			if err := json.NewEncoder(w).Encode(printago.GroupMatchingResult{Groups: []printago.MatchGroup{{MemberPrintJobIDs: body.IDs, RepresentativePrintJobID: body.IDs[0]}}}); err != nil {
				t.Error(err)
			}
		case r.Method != http.MethodGet:
			writes.Add(1)
		default:
			reads.Add(1)
			switch {
			case r.URL.Query().Get("status") == "pending":
				_, _ = fmt.Fprint(w, `[{"id":"seed","createdAt":"2026-12-01T12:00:00Z","status":"pending","partId":"part"}]`)
			case r.URL.Path == "/v1/settings/store":
				_, _ = fmt.Fprint(w, `{}`)
			default:
				_, _ = fmt.Fprint(w, `[]`)
			}
		}
	}))
	defer api.Close()
	ctx := t.Context()
	store := printago.NewStore(printago.NewClientWithBaseURL("key", "store", api.URL))
	// Passes read a snapshot and validate its revision after matching.
	planner, viewer := &trafficStore{Store: store}, &trafficStore{Store: store}
	scheduler := smartqueue.NewScheduler(planner, smartqueue.Config{StateFile: filepath.Join(t.TempDir(), "queue.json")})
	server, err := NewServer(viewer, scheduler, 0)
	if err != nil {
		t.Fatal(err)
	}
	type counts struct {
		reads, matches, writes          int32
		hits, plannerReads, viewerReads int
	}

	poll := func() {
		if err := scheduler.Poll(ctx); err != nil {
			t.Fatal(err)
		}

	}
	check := func(phase string, want counts) {
		t.Helper()
		view := server.BuildQueueView(ctx, nil)
		if view.Banner != "" || len(view.Rows) == 0 {
			t.Fatalf("%s: empty view or error %s", phase, view.Banner)
		}

		got := counts{reads.Swap(0), matches.Swap(0), writes.Swap(0), planner.hits + viewer.hits, planner.calls, viewer.calls}
		if got != want {
			t.Errorf("%s: got %+v want %+v", phase, got, want)
		}
		planner.hits, planner.calls, viewer.hits, viewer.calls = 0, 0, 0, 0
	}
	store.Connected(ctx)
	poll()
	check("cold", counts{10, 1, 0, 3, 2, 1})
	store.RefreshPrintJobs(ctx)
	for range 4 {
		poll()
	}
	check("idle", counts{1, 0, 0, 9, 8, 1})
	for i := range 100 {
		payload := fmt.Sprintf(`{"action":"INSERT","entityType":"print_jobs","entities":{"j%d":{
			"id":"j%d","status":"pending","partId":"part","partName":"clip",
			"hidden":false,"priority":0,"requiredPrinterTags":{},"queueOrder":%d,"createdAt":"2026-12-09T15:00:00Z"}}}`, i, i, i)
		if err := store.Apply("stores/store/entities/print_jobs", []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
	if jobs, err := store.GetPrintJobs(ctx); err != nil || len(jobs) != 101 {
		t.Fatalf("burst: %d jobs, %v", len(jobs), err)
	}
	poll()
	check("burst", counts{0, 1, 0, 3, 2, 1})
	store.ConnectionLost()
	store.Connected(ctx)
	poll()
	check("reconnect", counts{10, 1, 0, 3, 2, 1})
	for range 2 {
		server.BuildPrintersView(ctx)
	}
	if reads.Load() != 0 {
		t.Errorf("printers views added %d reads", reads.Load())
	}
}

func TestLiveViewerTraffic(t *testing.T) {
	var calls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/v1/settings/store":
			_, _ = fmt.Fprint(w, "{}")
		default:
			_, _ = fmt.Fprint(w, "[]")
		}
	}))
	defer api.Close()
	store := printago.NewStore(printago.NewClientWithBaseURL("key", "store", api.URL))
	store.Connected(t.Context())
	scheduler := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: filepath.Join(t.TempDir(), "queue.json")})
	if err := scheduler.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(store, scheduler, 0)
	if err != nil {
		t.Fatal(err)
	}
	NewHub(server)
	fx := liveFixture{srv: newLiveHTTP(t, server)}
	calls.Store(0)
	for range 3 {
		for _, page := range []string{"queue", "printers"} {
			_, frames := fx.dialPage(t, page)
			if msg := awaitLive(t, frames); msg.Type != "snapshot" || msg.HTML == "" {
				t.Fatalf("%s: missing snapshot", page)
			}
		}
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("viewers added %d Printago requests", got)
	}
}
