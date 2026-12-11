package web

import (
	"fmt"
	"math"
	"strings"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/realtime"
)

// Classify returns offline, error, running, ready, or unmatched.
// online false is offline. current is the known current job, or nil when
// there is none. event is the latest cached telemetry event, or nil.
// next is the printer's next job, or nil when there is none.
func Classify(online bool, current *printago.PrintJob, event *printago.TelemetryEvent, next *printago.PrintJob) string {
	if !online {
		return "offline"
	}
	if (current != nil && current.Status == "failed") || (event != nil && event.Severity == "error") {
		return "error"
	}
	if current != nil && runningStatus(current.Status) {
		return "running"
	}
	if next != nil {
		return "ready"
	}
	return "unmatched"
}

// PrinterActivity reports printing or paused when the printer itself is in
// that state. FINISH, IDLE, and any other state are empty. The match is
// case-insensitive.
func PrinterActivity(state string) string {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "RUNNING", "PRINTING":
		return "printing"
	case "PAUSE", "PAUSED":
		return "paused"
	default:
		return ""
	}
}

func runningStatus(status string) bool {
	switch status {
	case "printing", "paused", "sending-to-printer":
		return true
	default:
		return false
	}
}

// BadgeText maps a floor status, the current job status, and the ready mark
// to the badge word. Running uses Printing, Paused, or Sending. Any other job
// status, including none, is Running. A ready printer that is not marked ready
// is Waiting. Every other floor status ignores the job status and the ready mark.
func BadgeText(status, jobStatus string, ready bool) string {
	if status == "running" {
		switch jobStatus {
		case "printing":
			return "Printing"
		case "paused":
			return "Paused"
		case "sending-to-printer":
			return "Sending"
		default:
			return "Running"
		}
	}
	switch status {
	case "offline":
		return "Offline"
	case "error":
		return "Error"
	case "ready":
		if !ready {
			return "Waiting"
		}
		return "Ready"
	case "unmatched":
		return "Unmatched"
	default:
		return ""
	}
}

// FormatPercent rounds percent to the nearest integer, clamps it to 0-100,
// and appends a percent sign.
func FormatPercent(percent float64) string {
	rounded := math.Round(percent)
	if rounded < 0 {
		rounded = 0
	} else if rounded > 100 {
		rounded = 100
	}
	return fmt.Sprintf("%d%%", int(rounded))
}

// FormatTimeLeft formats remaining seconds. Fractional seconds are dropped.
// Zero and negative values are 0m. 1 through 59 seconds are <1m.
// An hour or more includes the leftover minutes.
func FormatTimeLeft(seconds float64) string {
	if seconds < 1 {
		return "0m"
	}
	whole := int(math.Trunc(seconds))
	if whole < 60 {
		return "<1m"
	}
	if whole < 3600 {
		return fmt.Sprintf("%dm", whole/60)
	}
	hours := whole / 3600
	minutes := (whole % 3600) / 60
	return fmt.Sprintf("%dh %dm", hours, minutes)
}

// ErrorOverlay returns the latest error event message when that message is
// non-empty, then the job errorMessage, then Error.
func ErrorOverlay(job *printago.PrintJob, event *printago.TelemetryEvent) string {
	if event != nil && event.Severity == "error" && event.Message != "" {
		return event.Message
	}
	if job != nil && job.ErrorMessage != nil && *job.ErrorMessage != "" {
		return *job.ErrorMessage
	}
	return "Error"
}

// FormatHeaters returns one line per heater that has a current or target
// reading, in the given order. A heater with neither pointer is omitted.
// Degrees are rounded to the nearest integer and are not clamped. Index 0
// is Nozzle, Bed, or Chamber. A later index is that label, a space, and
// the index plus one. Both readings are "210° / 221°". Current only is
// "210°". Target only is "— / 220°".
func FormatHeaters(heaters []realtime.Heater) []string {
	var lines []string
	for _, heater := range heaters {
		if heater.Current == nil && heater.Target == nil {
			continue
		}
		lines = append(lines, heaterLabel(heater.Kind, heater.Index)+" "+heaterTemps(heater.Current, heater.Target))
	}
	return lines
}

func heaterLabel(kind string, index int) string {
	name := kind
	switch kind {
	case "nozzle":
		name = "Nozzle"
	case "bed":
		name = "Bed"
	case "chamber":
		name = "Chamber"
	}
	if index == 0 {
		return name
	}
	return fmt.Sprintf("%s %d", name, index+1)
}

func heaterTemps(current, target *float64) string {
	switch {
	case current != nil && target != nil:
		return fmt.Sprintf("%d° / %d°", roundedDegrees(*current), roundedDegrees(*target))
	case current != nil:
		return fmt.Sprintf("%d°", roundedDegrees(*current))
	default:
		return fmt.Sprintf("— / %d°", roundedDegrees(*target))
	}
}

func roundedDegrees(v float64) int {
	return int(math.Round(v))
}
