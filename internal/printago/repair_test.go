package printago

import (
	"context"
	"testing"
	"time"
)

type repairClient struct {
	ClientInterface
	printers        []Printer
	pending, active []PrintJob
}

func (c repairClient) GetPrinters(context.Context) ([]Printer, error)         { return c.printers, nil }
func (c repairClient) GetPrintJobs(context.Context) ([]PrintJob, error)       { return c.pending, nil }
func (c repairClient) GetActivePrintJobs(context.Context) ([]PrintJob, error) { return c.active, nil }

func TestRepairReplayFromTrigger(t *testing.T) {
	job := "busy"
	s := NewStore(repairClient{
		printers: []Printer{{ID: "p", PrintingJobID: &job}},
		pending:  []PrintJob{{ID: "gone", Status: "pending"}},
		active:   []PrintJob{{ID: "busy", Status: "printing"}, {ID: "removed", Status: "printing"}},
	})
	t.Cleanup(func() { s.Run(t.Context()) })
	changes, cancel := s.SubscribeChanges()
	defer cancel()
	// Keep the lock across these messages so neither repair can start its GET early.
	s.mu.Lock()
	s.connection = t.Context()
	s.paused = false
	s.queueReady = true
	s.printers["p"] = Printer{ID: "p"}
	s.jobs[job] = PrintJob{ID: job, Status: "pending"}
	for topic, payload := range map[string]string{
		printersEntity:  `{"entityType":"printers","action":"UPDATE","changes":{"p":{"printingJobId":{"new":123}}}}`,
		printJobsEntity: `{"entityType":"print_jobs","action":"UPDATE","changes":{"busy":{"status":{"new":123}}}}`,
	} {
		if err := s.applyLocked(topic, []byte(payload)); err == nil {
			t.Error("accepted malformed", topic)
		}
	}
	for _, event := range []struct{ topic, payload string }{
		{printersEntity, `{"entityType":"printers","action":"UPDATE","changes":{"p":{"name":{"new":"new"}}}}`},
		{printJobsEntity, `{"entityType":"print_jobs","action":"UPDATE","changes":{"busy":{"partName":{"new":"new"}}}}`},
		{printJobsEntity, `{"entityType":"print_jobs","action":"DELETE","entities":{"gone":{},"removed":{}}}`},
	} {
		if err := s.applyLocked(event.topic, []byte(event.payload)); err != nil {
			t.Error(err)
		}
	}
	s.mu.Unlock()
	timeout := time.After(time.Second)
	for !s.Snapshot().Ready {
		select {
		case <-changes:
		case <-timeout:
			t.Fatal("repair incomplete")
		}
	}
	got := s.Snapshot()
	if p := got.Printers["p"]; p.Name != "new" || p.PrintingJobID == nil || *p.PrintingJobID != job {
		t.Errorf("printer %+v", p)
	}
	if len(got.Pending) != 0 || len(got.Active) != 1 || got.Active[0].ID != job || got.Active[0].PartName != "new" || got.Active[0].Status != "printing" {
		t.Errorf("pending %+v active %+v", got.Pending, got.Active)
	}
}

func TestRepairJobOmissionAfterPatch(t *testing.T) {
	s := NewStore(repairClient{})
	t.Cleanup(func() { s.Run(t.Context()) })
	changes, cancel := s.SubscribeChanges()
	defer cancel()
	s.mu.Lock()
	s.connection = t.Context()
	s.paused = false
	s.queueReady = true
	for _, id := range []string{"pending", "start", "show"} {
		s.jobs[id] = PrintJob{ID: id, Status: "pending"}
	}
	for _, id := range []string{"active", "return"} {
		s.activeJobs[id] = PrintJob{ID: id, Status: "printing"}
	}
	if err := s.applyLocked(printJobsEntity, []byte(`{"entityType":"print_jobs","action":"UPDATE","changes":{"pending":{"hidden":{"new":null}}}}`)); err == nil {
		t.Error("accepted malformed visibility")
	}
	if err := s.applyLocked(printJobsEntity, []byte(`{"entityType":"print_jobs","action":"UPDATE","changes":{
		"pending":{"partName":{"new":"rename"}},
		"active":{"partName":{"new":"rename"}},
		"start":{"status":{"new":"printing"}},
		"return":{"status":{"new":"pending"}},
		"show":{"hidden":{"new":false}}
	}}`)); err != nil {
		t.Error(err)
	}
	s.mu.Unlock()
	timeout := time.After(time.Second)
	for !s.Snapshot().Ready {
		select {
		case <-changes:
		case <-timeout:
			t.Fatal("repair incomplete")
		}
	}
	pending, active := s.PrintJobs(), s.Snapshot().Active
	if len(pending) != 2 || pending["return"].Status != "pending" || pending["show"].Status != "pending" ||
		len(active) != 1 || active[0].ID != "start" || active[0].Status != "printing" {
		t.Fatalf("pending %v active %v", pending, active)
	}
}

func TestRepairPendingOmissionDoesNotFenceActiveMove(t *testing.T) {
	s := NewStore(nil)
	t.Cleanup(func() { s.Run(t.Context()) })
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs["moved"] = PrintJob{ID: "moved", Status: "pending"}
	active := s.trackJobs()
	active.list = activePrintJobsEntity
	pending := s.trackJobs()
	pending.list = printJobsEntity
	delete(s.jobReads, pending)
	s.replaceJobs(printJobsEntity, nil, pending)
	delete(s.jobReads, active)
	s.replaceJobs(activePrintJobsEntity, []PrintJob{{ID: "moved", Status: "printing"}}, active)
	if s.activeJobs["moved"].Status != "printing" {
		t.Fatal("pending omission lost active job")
	}
}
