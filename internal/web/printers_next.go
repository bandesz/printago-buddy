package web

import (
	"cmp"
	"slices"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

// CurrentJob returns the printer's current job from active, or nil when it has none.
func CurrentJob(printer printago.Printer, active []printago.PrintJob) *printago.PrintJob {
	if id := printingJobID(printer); id != "" {
		for i := range active {
			if active[i].ID == id {
				return &active[i]
			}
		}
		return nil
	}

	var best *printago.PrintJob
	for i := range active {
		job := &active[i]
		rank, ok := statusRank(job.Status)
		if !ok || !assignedTo(job, printer.ID) {
			continue
		}
		if best == nil || preferCurrent(job, rank, best) {
			best = job
		}
	}
	return best
}

// NextJobs returns the next pending job for each printer that receives one.
// processLowPriority is false when the store is not running the low-priority
// queue. Those jobs are left off the printer.
func NextJobs(printers []printago.Printer, pending []printago.PrintJob, active []printago.PrintJob, plan *smartqueue.Plan, groups []smartqueue.PlanGroup, processLowPriority bool) map[string]printago.PrintJob {
	idle := idleOnline(printers, active)
	if plan != nil && plan.Enabled {
		return assignedFromPlan(idle, pending, plan, processLowPriority)
	}
	return assignedFromPreview(idle, printers, pending, groups, processLowPriority)
}

func printingJobID(printer printago.Printer) string {
	if printer.PrintingJobID == nil {
		return ""
	}
	return *printer.PrintingJobID
}

func assignedTo(job *printago.PrintJob, printerID string) bool {
	return job.AssignedPrinterID != nil && *job.AssignedPrinterID == printerID
}

func statusRank(status string) (int, bool) {
	switch status {
	case "sending-to-printer":
		return 0, true
	case "printing":
		return 1, true
	case "paused":
		return 2, true
	default:
		return 0, false
	}
}

func preferCurrent(candidate *printago.PrintJob, candRank int, best *printago.PrintJob) bool {
	bestRank, _ := statusRank(best.Status)
	if candRank != bestRank {
		return candRank < bestRank
	}
	candTime, candOK := startedAt(candidate)
	bestTime, bestOK := startedAt(best)
	switch {
	case candOK && !bestOK:
		return true
	case !candOK && bestOK:
		return false
	case candOK && bestOK && !candTime.Equal(bestTime):
		return candTime.After(bestTime)
	default:
		return candidate.ID > best.ID
	}
}

func startedAt(job *printago.PrintJob) (time.Time, bool) {
	if job.PrintingStartedAt == nil {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339, *job.PrintingStartedAt)
	if err != nil {
		return time.Time{}, false
	}
	return parsed, true
}

func idleOnline(printers []printago.Printer, active []printago.PrintJob) map[string]printago.Printer {
	idle := make(map[string]printago.Printer)
	for _, printer := range printers {
		if printer.IsOnline && CurrentJob(printer, active) == nil {
			idle[printer.ID] = printer
		}
	}
	return idle
}

func assignedFromPlan(idle map[string]printago.Printer, pending []printago.PrintJob, plan *smartqueue.Plan, processLowPriority bool) map[string]printago.PrintJob {
	byID := indexJobs(pending)
	out := make(map[string]printago.PrintJob)
	for jobID, row := range plan.Rows {
		if row.Status != smartqueue.StatusAssigned {
			continue
		}
		if _, ok := idle[row.PrinterID]; !ok {
			continue
		}
		job, ok := byID[jobID]
		if !ok || !schedulable(job, processLowPriority) {
			continue
		}
		current, taken := out[row.PrinterID]
		if !taken || preferAssigned(job, current) {
			out[row.PrinterID] = job
		}
	}
	return out
}

func preferAssigned(job, current printago.PrintJob) bool {
	if job.QueueOrder != current.QueueOrder {
		return job.QueueOrder < current.QueueOrder
	}
	return job.ID < current.ID
}

func assignedFromPreview(idle map[string]printago.Printer, printers []printago.Printer, pending []printago.PrintJob, groups []smartqueue.PlanGroup, processLowPriority bool) map[string]printago.PrintJob {
	tags := make(map[string][]string, len(printers))
	for _, printer := range printers {
		tags[printer.ID] = printer.Tags
	}
	out := make(map[string]printago.PrintJob)
	for _, job := range eligiblePending(pending, processLowPriority) {
		group, ok := groupFor(groups, job.ID)
		if !ok {
			continue
		}
		for _, edge := range smartqueue.PreviewEdges(job.ID, group.Verdicts, group.Checks, tags) {
			if _, taken := out[edge.PrinterID]; taken {
				continue
			}
			if _, idleOK := idle[edge.PrinterID]; !idleOK {
				continue
			}
			out[edge.PrinterID] = job
		}
	}
	return out
}

func indexJobs(jobs []printago.PrintJob) map[string]printago.PrintJob {
	out := make(map[string]printago.PrintJob, len(jobs))
	for _, job := range jobs {
		out[job.ID] = job
	}
	return out
}

func eligiblePending(pending []printago.PrintJob, processLowPriority bool) []printago.PrintJob {
	jobs := make([]printago.PrintJob, 0, len(pending))
	for _, job := range pending {
		if schedulable(job, processLowPriority) {
			jobs = append(jobs, job)
		}
	}
	slices.SortFunc(jobs, func(a, b printago.PrintJob) int {
		if c := cmp.Compare(a.QueueOrder, b.QueueOrder); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return jobs
}

func parentSet(job printago.PrintJob) bool {
	return job.ParentJobID != nil && *job.ParentJobID != ""
}

func schedulable(job printago.PrintJob, processLowPriority bool) bool {
	if parentSet(job) {
		return false
	}
	return processLowPriority || job.Priority != smartqueue.LowPriority
}

func groupFor(groups []smartqueue.PlanGroup, jobID string) (smartqueue.PlanGroup, bool) {
	for _, group := range groups {
		if slices.Contains(group.MemberIDs, jobID) {
			return group, true
		}
	}
	return smartqueue.PlanGroup{}, false
}
