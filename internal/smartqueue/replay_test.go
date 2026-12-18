package smartqueue_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/realtime"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
	"github.com/bandesz/printago-buddy/internal/web"
)

type replayAPI struct {
	*enableAPI
	parts atomic.Int32
}

func (a *replayAPI) GetPartMaterialAssignments(context.Context, string) ([]printago.PartMaterialAssignment, error) {
	a.parts.Add(1)
	return nil, nil
}

func TestReplayBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		e := newEnableEnv(t)
		api := &replayAPI{enableAPI: e.api}
		api.jobs = nil
		api.printers = []printago.Printer{{ID: "p1", Name: "Alpha", IsOnline: true, Tags: []string{"build_plate_a"}}, {ID: "p2", Name: "Beta", IsOnline: true}}
		store := printago.NewStore(api)
		go store.Run(ctx)
		store.Connected(ctx)
		s := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: e.path})
		server, err := web.NewServer(store, s, 0)
		if err != nil {
			t.Fatal(err)
		}
		session := realtime.NewSession(realtime.NewSessionConfig("store", "key"))
		session.SetStore(store)
		server.SetPrinterStats(session.PrinterStats)
		go s.Run(ctx)
		synctest.Wait()
		var copies []string
		for i := 1; i < 100; i++ {
			copies = append(copies, fmt.Sprintf("j%02d", i))
		}
		api.groups = oneGroup("j00", []string{"j00"}, "p1", true, "")
		api.groups.Groups[0].Printers = append(api.groups.Groups[0].Printers, printago.MatchPrinterVerdict{PrinterID: "p2", Matched: true})
		api.groups.Groups = append(api.groups.Groups, oneGroup("j01", copies, "p1", true, "").Groups...)
		var first string
		for i := range 100 {
			id := fmt.Sprintf("j%02d", i)
			payload := fmt.Sprintf(`{"action":"INSERT","entityType":"print_jobs","entities":{%q:{
"id":%q,"status":"pending","partId":"clip","partName":"Clip","priority":100,
"hidden":false,"queueOrder":%d,"createdAt":%q,"requiredPrinterTags":{"build_plate_a":"build_plate_a"}}}}`, id, id, i, time.Now().Add(time.Duration(i)*time.Second-time.Hour).Format(time.RFC3339))
			if i == 0 {
				first = payload
			}
			store.Enqueue("stores/store/entities/print_jobs", []byte(payload))
		}
		time.Sleep(3 * time.Second)
		synctest.Wait()
		plan := s.Snapshot()
		if len(plan.Rows) != 100 || plan.Rows["j00"].PrinterID != "p2" || plan.Rows["j01"].PrinterID != "p1" || plan.Revision != store.Snapshot().Revision {
			t.Fatalf("placements %v %v rows %d calls %v", plan.Rows["j00"], plan.Rows["j01"], len(plan.Rows), api.calls)
		}
		q, p := server.BuildQueueView(ctx, nil), server.BuildPrintersView(ctx)
		for label, html := range map[string]string{"Preview": q.SnapshotHTML, "Next": p.HTML} {
			for _, want := range []string{label, `data-job-id="j00"`, `data-job-id="j01"`, "Clip"} {
				if !strings.Contains(html, want) {
					t.Fatalf("missing %s in %.900s", want, html)
				}
			}
		}
		session.ClassifyMessage("stores/store/printer-stats/p2", []byte(`{"printerId":"p2","state":"PRINTING","data":{"print":{"timeRemaining":17,"percent":42}}}`))
		q, p = server.BuildQueueView(ctx, nil), server.BuildPrintersView(ctx)
		if q.NextPrinter != p.NextPrinter || !strings.Contains(p.NextPrinter, "17 minutes") {
			t.Fatalf("availability %q %q", q.NextPrinter, p.NextPrinter)
		}
		time.Sleep(45 * time.Second)
		synctest.Wait()
		if len(api.groupIDs) != 1 || api.parts.Load() != 1 || api.runCalls != 0 {
			t.Fatalf("matches %d parts %d dispatch %d", len(api.groupIDs), api.parts.Load(), api.runCalls)
		}
		session.ClassifyMessage("stores/store/printer-stats/p2", []byte(`{"printerId":"p2","state":"IDLE"}`))
		for _, status := range []string{"printing", "paused", "printing", "completed"} {
			store.Enqueue("stores/store/entities/print_jobs", []byte(fmt.Sprintf(`{"action":"UPDATE","entityType":"print_jobs","entities":{"j00":{"status":%q,"assignedPrinterId":"p2"}}}`, status)))
			synctest.Wait()
			jobs, readErr := store.GetPrintJobs(ctx)
			if readErr != nil || len(jobs) != 99 {
				t.Fatalf("%s jobs %d err %v", status, len(jobs), readErr)
			}
			p = server.BuildPrintersView(ctx)
			if strings.Contains(p.HTML, `name="id" value="j00"`) != (status == "printing" || status == "paused") {
				t.Fatalf("%s: %.900s", status, p.HTML)
			}
		}
		// A completed job has left both indexes. Replay a complete requeue twice.
		for range 2 {
			store.Enqueue("stores/store/entities/print_jobs", []byte(first))
		}
		synctest.Wait()
		jobs, err := store.GetPrintJobs(ctx)
		if err != nil || len(jobs) != 100 {
			t.Fatalf("requeue jobs %d err %v", len(jobs), err)
		}
	})
}

func TestReplayInterruptedRestart(t *testing.T) {
	ctx := t.Context()
	e := newEnableEnv(t)
	if err := os.WriteFile(e.path, []byte(`{"enabled":true,"halfLife":"2h","hasMergingSnapshot":true,"automaticMerging":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	api := e.api
	api.printers[0].IsOnline = true
	store := printago.NewStore(api)
	go store.Run(ctx)
	s := smartqueue.NewScheduler(store, smartqueue.Config{StateFile: e.path})
	server, err := web.NewServer(store, s, 0)
	if err != nil {
		t.Fatal(err)
	}
	s.SetPlanListener(func(plan *smartqueue.Plan) {
		snap := store.Snapshot()
		if len(plan.Rows) > 0 && (!snap.Ready || snap.Revision != plan.Revision) {
			t.Errorf("stale publication %+v", plan)
		}
	})
	store.Connected(ctx)
	api.duringTag = store.ConnectionLost
	_ = s.Poll(ctx)
	if len(api.userTags) != 1 || len(api.tagPatches) != 0 || api.runCalls != 0 || len(s.Snapshot().Rows) > 0 {
		t.Fatalf("interrupted %v", api.calls)
	}
	api.duringTag = nil
	api.slotsErr = errors.New("slots unavailable")
	store.Connected(ctx)
	_ = s.Poll(ctx)
	if store.Snapshot().Ready || len(api.tagPatches) != 0 || api.runCalls != 0 || len(s.Snapshot().Rows) > 0 {
		t.Fatalf("partial %v", api.calls)
	}
	api.slotsErr = nil
	store.RefreshPrinterSlots(ctx)
	for range 2 {
		if err := s.Poll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !server.BuildQueueView(ctx, nil).SmartQueueOn || !strings.Contains(server.BuildPrintersView(ctx).HTML, ">Next<") || api.runCalls != 1 {
		t.Fatalf("recovery %v %+v", api.calls, s.Snapshot())
	}
	if err := s.Disable(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	for _, j := range api.jobs {
		if j.RequiredPrinterTags["printer.id"] != "" || strings.Contains(j.RequiredPrinterTags["user.tags"], "buddy-hold") {
			t.Fatalf("leftover %+v", j)
		}
	}
	if !api.settings.PlateMerging.AutomaticMerging || api.runCalls != 1 || server.BuildQueueView(ctx, nil).SmartQueueOn || !strings.Contains(server.BuildPrintersView(ctx).HTML, ">Next<") {
		t.Fatalf("cleanup %v", api.calls)
	}
}
