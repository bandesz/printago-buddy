package realtime_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

func TestReplayRejectedSubscription(t *testing.T) {
	broker := newFakeBroker(t, nil)
	broker.firstAck = "reject"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempt := broker.subscribePackets.Load(); attempt != 2 {
			t.Errorf("%s on subscription attempt %d", r.URL.Path, attempt)
		}
		switch {
		case r.URL.Path == "/v1/settings/store":
			_, _ = fmt.Fprint(w, `{}`)
		case r.URL.Query().Get("status") == "pending":
			_, _ = fmt.Fprint(w, `[{"id":"seed","status":"pending","createdAt":"2026-12-01T12:00:00Z"}]`)
		case r.URL.Path == "/v1/print-jobs/queue/group-matching":
			_, _ = fmt.Fprint(w, `{"groups":[{"representativePrintJobId":"seed","memberPrintJobIds":["seed"]}]}`)
		default:
			_, _ = fmt.Fprint(w, `[]`)
		}
	}))
	t.Cleanup(api.Close)
	ctx, cancel := context.WithCancel(t.Context())
	store := printago.NewStore(printago.NewClientWithBaseURL("key", "store-42", api.URL))
	go store.Run(ctx)
	sched := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: filepath.Join(t.TempDir(), "queue.json")})
	published := make(chan struct{}, 1)
	sched.SetPlanListener(func(plan *smartqueue.Plan) {
		if _, ok := plan.Rows["seed"]; ok {
			select {
			case published <- struct{}{}:
			default:
			}
		}
	})
	go sched.Run(ctx)
	s := testSession()
	s.SetStore(store)
	s.SetConnectRetryInterval(10 * time.Millisecond)
	errCh := goRun(t, ctx, cancel, s, broker.dial)
	select {
	case <-published:
		if !store.Snapshot().Ready || sched.Snapshot().Revision != store.Snapshot().Revision {
			t.Fatal("published without a recovered snapshot")
		}
	case err := <-errCh:
		t.Fatalf("session stopped: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("no plan after retry")
	}
}
