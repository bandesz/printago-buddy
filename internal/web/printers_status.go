package web

import (
	"fmt"
	"math"

	"github.com/bandesz/printago-buddy/internal/printago"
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

func runningStatus(status string) bool {
	switch status {
	case "printing", "paused", "sending-to-printer":
		return true
	default:
		return false
	}
}

// BadgeText maps a floor status and the current job status to the badge word.
// Running uses Printing, Paused, or Sending. Any other job status, including
// none, is Running. Every other floor status ignores the job status.
func BadgeText(status, jobStatus string) string {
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
