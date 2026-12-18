package smartqueue_test

import (
	"testing"
	"time"

	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

func TestOlderJobDoesNotTakeTheOnlyPrinterOfANewerJob(t *testing.T) {
	jobs := []smartqueue.Job{
		{ID: "H", Priority: 100, CreatedAt: planNow.Add(-4 * time.Hour)},
		{ID: "L", Priority: 100, CreatedAt: planNow.Add(-1 * time.Hour)},
	}
	edges := []smartqueue.Edge{
		{JobID: "H", PrinterID: "A"},
		{JobID: "H", PrinterID: "B"},
		{JobID: "L", PrinterID: "A"},
	}

	got := smartqueue.Assign(jobs, edges, nil)

	if got["L"] != "A" || got["H"] != "B" {
		t.Errorf("assignment = %v, want L on A and H on B", got)
	}
}

func TestLaneAssignsFreePrinter(t *testing.T) {
	jobs := []smartqueue.Job{
		{ID: "J", Priority: 100, CreatedAt: planNow.Add(-1 * time.Hour)},
	}
	edges := []smartqueue.Edge{
		{JobID: "J", PrinterID: "A"},
	}

	got := smartqueue.Assign(jobs, edges, nil)

	if got["J"] != "A" {
		t.Errorf("assignment = %v, want J→A", got)
	}
}

func TestLaneJobWithNoEdgeStaysUnmatched(t *testing.T) {
	jobs := []smartqueue.Job{
		{ID: "orphan", Priority: 100, CreatedAt: planNow.Add(-4 * time.Hour)},
		{ID: "connected", Priority: 100, CreatedAt: planNow.Add(-1 * time.Hour)},
	}
	edges := []smartqueue.Edge{
		{JobID: "connected", PrinterID: "A"},
	}

	got := smartqueue.Assign(jobs, edges, nil)

	if _, ok := got["orphan"]; ok {
		t.Errorf("orphan assigned %q, want unmatched", got["orphan"])
	}
	if got["connected"] != "A" {
		t.Errorf("connected assigned %q, want A", got["connected"])
	}
}

func TestLaneNormalJobKeepsPrinterALowJobCanUse(t *testing.T) {
	jobs := []smartqueue.Job{
		{ID: "normal", Priority: 100, CreatedAt: planNow.Add(-1 * time.Hour)},
		{ID: "low", Priority: 1000, CreatedAt: planNow.Add(-8 * time.Hour)},
	}
	edges := []smartqueue.Edge{
		{JobID: "normal", PrinterID: "A"},
		{JobID: "low", PrinterID: "A"},
	}

	got := smartqueue.Assign(jobs, edges, nil)

	if got["normal"] != "A" {
		t.Errorf("normal assigned %q, want A", got["normal"])
	}
	if _, ok := got["low"]; ok {
		t.Errorf("low assigned %q, want unmatched", got["low"])
	}
}

func TestLanePriorityOtherThan1000IsNormal(t *testing.T) {
	jobs := []smartqueue.Job{
		{ID: "other", Priority: 200, CreatedAt: planNow.Add(-1 * time.Hour)},
		{ID: "low", Priority: 1000, CreatedAt: planNow.Add(-8 * time.Hour)},
	}
	edges := []smartqueue.Edge{
		{JobID: "other", PrinterID: "A"},
		{JobID: "low", PrinterID: "A"},
	}

	got := smartqueue.Assign(jobs, edges, nil)

	if got["other"] != "A" {
		t.Errorf("other assigned %q, want A", got["other"])
	}
	if _, ok := got["low"]; ok {
		t.Errorf("low assigned %q, want unmatched", got["low"])
	}
}

func TestLaneAssignsLowJobWhenNormalCannotUsePrinter(t *testing.T) {
	jobs := []smartqueue.Job{
		{ID: "normal", Priority: 100, CreatedAt: planNow.Add(-1 * time.Hour)},
		{ID: "low", Priority: 1000, CreatedAt: planNow.Add(-8 * time.Hour)},
	}
	edges := []smartqueue.Edge{
		{JobID: "normal", PrinterID: "A"},
		{JobID: "low", PrinterID: "B"},
	}

	got := smartqueue.Assign(jobs, edges, nil)

	if got["normal"] != "A" {
		t.Errorf("normal assigned %q, want A", got["normal"])
	}
	if got["low"] != "B" {
		t.Errorf("low assigned %q, want B", got["low"])
	}
}

func TestPrioritizeNormalJobBeforeUnprioritized(t *testing.T) {
	jobs := []smartqueue.Job{
		{ID: "marked", Priority: 100, CreatedAt: planNow.Add(-1 * time.Hour)},
		{ID: "plain", Priority: 100, CreatedAt: planNow.Add(-8 * time.Hour)},
	}
	edges := []smartqueue.Edge{
		{JobID: "marked", PrinterID: "A"},
		{JobID: "plain", PrinterID: "A"},
	}

	got := smartqueue.Assign(jobs, edges, map[string]struct{}{"marked": {}})

	if got["marked"] != "A" {
		t.Errorf("marked assigned %q, want A", got["marked"])
	}
	if _, ok := got["plain"]; ok {
		t.Errorf("plain assigned %q, want unmatched", got["plain"])
	}
}

func TestPrioritizeLowJobDoesNotTakePrinterANormalJobCanUse(t *testing.T) {
	jobs := []smartqueue.Job{
		{ID: "normal", Priority: 100, CreatedAt: planNow.Add(-1 * time.Hour)},
		{ID: "low", Priority: 1000, CreatedAt: planNow.Add(-8 * time.Hour)},
	}
	edges := []smartqueue.Edge{
		{JobID: "normal", PrinterID: "A"},
		{JobID: "low", PrinterID: "A"},
	}

	got := smartqueue.Assign(jobs, edges, map[string]struct{}{"low": {}})

	if got["normal"] != "A" {
		t.Errorf("normal assigned %q, want A", got["normal"])
	}
	if _, ok := got["low"]; ok {
		t.Errorf("low assigned %q, want unmatched", got["low"])
	}
}

func TestPrioritizeOlderNormalJobGetsContestedPrinter(t *testing.T) {
	jobs := []smartqueue.Job{
		{ID: "newer", Priority: 100, CreatedAt: planNow.Add(-1 * time.Hour)},
		{ID: "older", Priority: 100, CreatedAt: planNow.Add(-8 * time.Hour)},
	}
	edges := []smartqueue.Edge{
		{JobID: "newer", PrinterID: "A"},
		{JobID: "older", PrinterID: "A"},
	}
	prioritized := map[string]struct{}{
		"newer": {},
		"older": {},
	}

	got := smartqueue.Assign(jobs, edges, prioritized)

	if got["older"] != "A" {
		t.Errorf("older assigned %q, want A", got["older"])
	}
	if _, ok := got["newer"]; ok {
		t.Errorf("newer assigned %q, want unmatched", got["newer"])
	}
}
