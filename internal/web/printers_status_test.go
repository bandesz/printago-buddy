package web_test

import (
	"testing"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/realtime"
	"github.com/bandesz/printago-buddy/internal/web"
)

func jobStatus(status string) *printago.PrintJob {
	return &printago.PrintJob{ID: "job-1", Status: status}
}

func jobError(message string) *printago.PrintJob {
	job := jobStatus("failed")
	if message != "" {
		job.ErrorMessage = ptr(message)
	}
	return job
}

func telemetryEvent(severity, message string) *printago.TelemetryEvent {
	return &printago.TelemetryEvent{Severity: severity, Message: message}
}

func TestClassify(t *testing.T) {
	printing := jobStatus("printing")
	paused := jobStatus("paused")
	sending := jobStatus("sending-to-printer")
	failed := jobStatus("failed")
	next := &printago.PrintJob{ID: "job-next"}
	clog := telemetryEvent("error", "nozzle clog")
	info := telemetryEvent("info", "heating")

	tests := []struct {
		name    string
		online  bool
		current *printago.PrintJob
		event   *printago.TelemetryEvent
		next    *printago.PrintJob
		want    string
	}{
		{
			name:    "offline wins over a current job and an error event",
			current: printing,
			event:   clog,
			next:    next,
			want:    "offline",
		},
		{
			name:    "failed job",
			online:  true,
			current: failed,
			want:    "error",
		},
		{
			name:    "error event while paused",
			online:  true,
			current: paused,
			event:   clog,
			want:    "error",
		},
		{
			name:    "error event with an empty message while paused",
			online:  true,
			current: paused,
			event:   telemetryEvent("error", ""),
			want:    "error",
		},
		{
			name:   "error event without a current job",
			online: true,
			event:  clog,
			next:   next,
			want:   "error",
		},
		{
			name:    "printing with an error event",
			online:  true,
			current: printing,
			event:   clog,
			want:    "error",
		},
		{
			name:    "non-error event while paused",
			online:  true,
			current: paused,
			event:   info,
			want:    "running",
		},
		{
			name:    "paused without an event",
			online:  true,
			current: paused,
			want:    "running",
		},
		{
			name:    "printing",
			online:  true,
			current: printing,
			want:    "running",
		},
		{
			name:    "sending-to-printer",
			online:  true,
			current: sending,
			want:    "running",
		},
		{
			name:    "printing ahead of a next job",
			online:  true,
			current: printing,
			next:    next,
			want:    "running",
		},
		{
			name:   "next job and no current job",
			online: true,
			next:   next,
			want:   "ready",
		},
		{
			name:   "no current job and no next job",
			online: true,
			want:   "unmatched",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := web.Classify(tt.online, tt.current, tt.event, tt.next)
			if got != tt.want {
				t.Errorf("Classify() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPrinterActivity(t *testing.T) {
	tests := []struct {
		state string
		want  string
	}{
		{state: "RUNNING", want: "printing"},
		{state: "printing", want: "printing"},
		{state: "PAUSE", want: "paused"},
		{state: "paused", want: "paused"},
		{state: "FINISH", want: ""},
		{state: "IDLE", want: ""},
		{state: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.state, func(t *testing.T) {
			got := web.PrinterActivity(tt.state)
			if got != tt.want {
				t.Errorf("PrinterActivity(%q) = %q, want %q", tt.state, got, tt.want)
			}
		})
	}
}

func TestBadgeText(t *testing.T) {
	tests := []struct {
		status    string
		jobStatus string
		ready     bool
		want      string
	}{
		{status: "offline", jobStatus: "", want: "Offline"},
		{status: "error", jobStatus: "paused", want: "Error"},
		{status: "running", jobStatus: "printing", want: "Printing"},
		{status: "running", jobStatus: "paused", want: "Paused"},
		{status: "running", jobStatus: "sending-to-printer", want: "Sending"},
		{status: "running", jobStatus: "", want: "Running"},
		{status: "ready", jobStatus: "", ready: true, want: "Ready"},
		{status: "ready", jobStatus: "", ready: false, want: "Waiting"},
		{status: "unmatched", jobStatus: "", ready: false, want: "Unmatched"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			got := web.BadgeText(tt.status, tt.jobStatus, tt.ready)
			if got != tt.want {
				t.Errorf("BadgeText(%q, %q, %v) = %q, want %q", tt.status, tt.jobStatus, tt.ready, got, tt.want)
			}
		})
	}
}

func TestFormatPercent(t *testing.T) {
	tests := []struct {
		percent float64
		want    string
	}{
		{percent: 42.5, want: "43%"},
		{percent: 42.4, want: "42%"},
		{percent: -1, want: "0%"},
		{percent: 140, want: "100%"},
		{percent: 0, want: "0%"},
		{percent: 100, want: "100%"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			got := web.FormatPercent(tt.percent)
			if got != tt.want {
				t.Errorf("FormatPercent(%v) = %q, want %q", tt.percent, got, tt.want)
			}
		})
	}
}

func TestNextPrinterAvailable(t *testing.T) {
	jobID := "job-1"
	otherID := "job-other"
	printing := printago.PrintJob{ID: jobID, Status: "printing", AssignedPrinterID: ptr("p1")}
	sending := printago.PrintJob{ID: jobID, Status: "sending-to-printer", AssignedPrinterID: ptr("p1")}
	paused := printago.PrintJob{ID: jobID, Status: "paused", AssignedPrinterID: ptr("p1")}
	failed := printago.PrintJob{ID: jobID, Status: "failed", AssignedPrinterID: ptr("p1")}

	tests := []struct {
		name     string
		printers []printago.Printer
		active   []printago.PrintJob
		stats    map[string]realtime.PrinterStat
		want     string
	}{
		{
			name: "no printers",
			want: "",
		},
		{
			name:     "turned on and idle",
			printers: []printago.Printer{{ID: "p1", IsOnline: true}},
			want:     "next printer available in\n0 minutes",
		},
		{
			name: "turned off printer is ignored",
			printers: []printago.Printer{{
				ID: "p1", IsOnline: false, PrintingJobID: &jobID,
			}},
			active: []printago.PrintJob{printing},
			stats: map[string]realtime.PrinterStat{
				"p1": {PrintJobID: jobID, PrintMinutesLeft: floatPtr(3), State: "RUNNING"},
			},
			want: "",
		},
		{
			name: "idle printer beats a turned off printer",
			printers: []printago.Printer{
				{ID: "off", IsOnline: false, PrintingJobID: &jobID},
				{ID: "idle", IsOnline: true},
			},
			want: "next printer available in\n0 minutes",
		},
		{
			name:     "whole minutes",
			printers: []printago.Printer{{ID: "p1", IsOnline: true, PrintingJobID: &jobID}},
			active:   []printago.PrintJob{printing},
			stats: map[string]realtime.PrinterStat{
				"p1": {PrintJobID: jobID, PrintMinutesLeft: floatPtr(12), State: "RUNNING"},
			},
			want: "next printer available in\n12 minutes",
		},
		{
			name:     "rounds up a fraction",
			printers: []printago.Printer{{ID: "p1", IsOnline: true, PrintingJobID: &jobID}},
			active:   []printago.PrintJob{printing},
			stats: map[string]realtime.PrinterStat{
				"p1": {PrintJobID: jobID, PrintMinutesLeft: floatPtr(12.1), State: "RUNNING"},
			},
			want: "next printer available in\n13 minutes",
		},
		{
			name:     "a short remainder is one minute",
			printers: []printago.Printer{{ID: "p1", IsOnline: true, PrintingJobID: &jobID}},
			active:   []printago.PrintJob{printing},
			stats: map[string]realtime.PrinterStat{
				"p1": {PrintJobID: jobID, PrintMinutesLeft: floatPtr(0.2), State: "RUNNING"},
			},
			want: "next printer available in\n1 minutes",
		},
		{
			name:     "zero remaining while still printing is one minute",
			printers: []printago.Printer{{ID: "p1", IsOnline: true, PrintingJobID: &jobID}},
			active:   []printago.PrintJob{printing},
			stats: map[string]realtime.PrinterStat{
				"p1": {PrintJobID: jobID, PrintMinutesLeft: floatPtr(0), State: "RUNNING"},
			},
			want: "next printer available in\n1 minutes",
		},
		{
			name: "soonest of two busy printers",
			printers: []printago.Printer{
				{ID: "slow", IsOnline: true, PrintingJobID: ptr("slow-job")},
				{ID: "soon", IsOnline: true, PrintingJobID: ptr("soon-job")},
			},
			active: []printago.PrintJob{
				{ID: "slow-job", Status: "printing", AssignedPrinterID: ptr("slow")},
				{ID: "soon-job", Status: "printing", AssignedPrinterID: ptr("soon")},
			},
			stats: map[string]realtime.PrinterStat{
				"slow": {PrintJobID: "slow-job", PrintMinutesLeft: floatPtr(20), State: "RUNNING"},
				"soon": {PrintJobID: "soon-job", PrintMinutesLeft: floatPtr(4.1), State: "RUNNING"},
			},
			want: "next printer available in\n5 minutes",
		},
		{
			name: "a free printer is sooner than a busy one",
			printers: []printago.Printer{
				{ID: "p1", IsOnline: true, PrintingJobID: &jobID},
				{ID: "idle", IsOnline: true},
			},
			active: []printago.PrintJob{printing},
			stats: map[string]realtime.PrinterStat{
				"p1": {PrintJobID: jobID, PrintMinutesLeft: floatPtr(5), State: "RUNNING"},
			},
			want: "next printer available in\n0 minutes",
		},
		{
			name: "paused printer is not a countdown",
			printers: []printago.Printer{
				{ID: "held", IsOnline: true, PrintingJobID: &jobID},
				{ID: "run", IsOnline: true, PrintingJobID: ptr("run-job")},
			},
			active: []printago.PrintJob{
				paused,
				{ID: "run-job", Status: "printing", AssignedPrinterID: ptr("run")},
			},
			stats: map[string]realtime.PrinterStat{
				"held": {PrintJobID: jobID, PrintMinutesLeft: floatPtr(1), State: "PAUSE"},
				"run":  {PrintJobID: "run-job", PrintMinutesLeft: floatPtr(8), State: "RUNNING"},
			},
			want: "next printer available in\n8 minutes",
		},
		{
			name:     "only a paused printer",
			printers: []printago.Printer{{ID: "p1", IsOnline: true, PrintingJobID: &jobID}},
			active:   []printago.PrintJob{paused},
			stats: map[string]realtime.PrinterStat{
				"p1": {PrintJobID: jobID, PrintMinutesLeft: floatPtr(3), State: "PAUSE"},
			},
			want: "",
		},
		{
			name:     "a failed job leaves the printer available",
			printers: []printago.Printer{{ID: "p1", IsOnline: true, PrintingJobID: &jobID}},
			active:   []printago.PrintJob{failed},
			want:     "next printer available in\n0 minutes",
		},
		{
			name:     "a paused job does not hold an idle printer",
			printers: []printago.Printer{{ID: "p1", IsOnline: true, PrintingJobID: &jobID}},
			active:   []printago.PrintJob{paused},
			stats: map[string]realtime.PrinterStat{
				"p1": {PrintJobID: jobID, State: "IDLE"},
			},
			want: "next printer available in\n0 minutes",
		},
		{
			name:     "a printing printer stays busy when its job failed",
			printers: []printago.Printer{{ID: "p1", IsOnline: true, PrintingJobID: &jobID}},
			active:   []printago.PrintJob{failed},
			stats: map[string]realtime.PrinterStat{
				"p1": {PrintJobID: jobID, PrintMinutesLeft: floatPtr(6), State: "RUNNING"},
			},
			want: "next printer available in\n6 minutes",
		},
		{
			name:     "printing without a remaining time",
			printers: []printago.Printer{{ID: "p1", IsOnline: true, PrintingJobID: &jobID}},
			active:   []printago.PrintJob{printing},
			stats: map[string]realtime.PrinterStat{
				"p1": {PrintJobID: jobID, State: "RUNNING"},
			},
			want: "",
		},
		{
			name: "unknown remaining does not hide a free printer",
			printers: []printago.Printer{
				{ID: "p1", IsOnline: true, PrintingJobID: &jobID},
				{ID: "idle", IsOnline: true},
			},
			active: []printago.PrintJob{printing},
			stats: map[string]realtime.PrinterStat{
				"p1": {PrintJobID: jobID, State: "RUNNING"},
			},
			want: "next printer available in\n0 minutes",
		},
		{
			name:     "local print uses the printer stat",
			printers: []printago.Printer{{ID: "p1", IsOnline: true}},
			stats: map[string]realtime.PrinterStat{
				"p1": {State: "RUNNING", PrintMinutesLeft: floatPtr(3.2)},
			},
			want: "next printer available in\n4 minutes",
		},
		{
			name:     "a printing printer uses its own remaining time",
			printers: []printago.Printer{{ID: "p1", IsOnline: true, PrintingJobID: &jobID}},
			active:   []printago.PrintJob{printing},
			stats: map[string]realtime.PrinterStat{
				"p1": {PrintJobID: otherID, PrintMinutesLeft: floatPtr(2), State: "RUNNING"},
			},
			want: "next printer available in\n2 minutes",
		},
		{
			name:     "sending to the printer",
			printers: []printago.Printer{{ID: "p1", IsOnline: true, PrintingJobID: &jobID}},
			active:   []printago.PrintJob{sending},
			stats: map[string]realtime.PrinterStat{
				"p1": {PrintJobID: jobID, PrintMinutesLeft: floatPtr(2), State: "RUNNING"},
			},
			want: "next printer available in\n2 minutes",
		},
		{
			name:     "negative remaining while printing is one minute",
			printers: []printago.Printer{{ID: "p1", IsOnline: true, PrintingJobID: &jobID}},
			active:   []printago.PrintJob{printing},
			stats: map[string]realtime.PrinterStat{
				"p1": {PrintJobID: jobID, PrintMinutesLeft: floatPtr(-4), State: "RUNNING"},
			},
			want: "next printer available in\n1 minutes",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := web.NextPrinterAvailable(tt.printers, tt.active, tt.stats)
			if got != tt.want {
				t.Errorf("NextPrinterAvailable() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFormatTimeLeft(t *testing.T) {
	tests := []struct {
		seconds float64
		want    string
	}{
		{seconds: 4332, want: "1h 12m"},
		{seconds: 3600, want: "1h 0m"},
		{seconds: 3661, want: "1h 1m"},
		{seconds: 3599, want: "59m"},
		{seconds: 90, want: "1m"},
		{seconds: 119, want: "1m"},
		{seconds: 60, want: "1m"},
		{seconds: 59, want: "<1m"},
		{seconds: 1, want: "<1m"},
		{seconds: 0.9, want: "0m"},
		{seconds: 0, want: "0m"},
		{seconds: -5, want: "0m"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			got := web.FormatTimeLeft(tt.seconds)
			if got != tt.want {
				t.Errorf("FormatTimeLeft(%v) = %q, want %q", tt.seconds, got, tt.want)
			}
		})
	}
}

func TestFormatHeater(t *testing.T) {
	tests := []struct {
		name    string
		heaters []realtime.Heater
		want    []string
	}{
		{
			name: "current and target",
			heaters: []realtime.Heater{{
				Kind: "nozzle", Index: 0,
				Current: floatPtr(210.4), Target: floatPtr(220.5),
			}},
			want: []string{"Nozzle 210° / 221°"},
		},
		{
			name: "current only",
			heaters: []realtime.Heater{{
				Kind: "nozzle", Index: 0,
				Current: floatPtr(210.4),
			}},
			want: []string{"Nozzle 210°"},
		},
		{
			name: "target only",
			heaters: []realtime.Heater{{
				Kind: "nozzle", Index: 0,
				Target: floatPtr(220),
			}},
			want: []string{"Nozzle \u2014 / 220°"},
		},
		{
			name: "labels stay in the given order",
			heaters: []realtime.Heater{
				{Kind: "chamber", Index: 2, Current: floatPtr(35), Target: floatPtr(40)},
				{Kind: "nozzle", Index: 0},
				{Kind: "bed", Index: 0, Current: floatPtr(60.4)},
				{Kind: "chamber", Index: 0, Target: floatPtr(25)},
				{Kind: "nozzle", Index: 1, Current: floatPtr(180)},
				{Kind: "nozzle", Index: 2, Current: floatPtr(190), Target: floatPtr(200)},
				{Kind: "bed", Index: 1, Target: floatPtr(70)},
				{Kind: "chamber", Index: 1, Current: floatPtr(28.4)},
				{Kind: "bed", Index: 2, Current: floatPtr(40.2)},
			},
			want: []string{
				"Chamber 3 35° / 40°",
				"Bed 60°",
				"Chamber \u2014 / 25°",
				"Nozzle 2 180°",
				"Nozzle 3 190° / 200°",
				"Bed 2 \u2014 / 70°",
				"Chamber 2 28°",
				"Bed 3 40°",
			},
		},
		{
			name: "zero is a reading",
			heaters: []realtime.Heater{{
				Kind: "bed", Index: 0,
				Current: floatPtr(0), Target: floatPtr(0),
			}},
			want: []string{"Bed 0° / 0°"},
		},
		{
			name: "degrees are not clamped",
			heaters: []realtime.Heater{{
				Kind: "nozzle", Index: 0,
				Current: floatPtr(-0.6), Target: floatPtr(350.5),
			}},
			want: []string{"Nozzle -1° / 351°"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := web.FormatHeaters(tt.heaters)
			if len(got) != len(tt.want) {
				t.Fatalf("FormatHeaters() = %#v, want %#v", got, tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Errorf("FormatHeaters()[%d] = %q, want %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func floatPtr(v float64) *float64 {
	return &v
}

func TestErrorOverlay(t *testing.T) {
	withMessage := jobError("filament runout")
	emptyMessage := &printago.PrintJob{ErrorMessage: ptr("")}

	tests := []struct {
		name  string
		job   *printago.PrintJob
		event *printago.TelemetryEvent
		want  string
	}{
		{
			name:  "error event message",
			job:   withMessage,
			event: telemetryEvent("error", "nozzle clog"),
			want:  "nozzle clog",
		},
		{
			name:  "empty error event message uses the job error",
			job:   withMessage,
			event: telemetryEvent("error", ""),
			want:  "filament runout",
		},
		{
			name:  "non-error event uses the job error",
			job:   withMessage,
			event: telemetryEvent("info", "heating"),
			want:  "filament runout",
		},
		{
			name: "nil event uses the job error",
			job:  withMessage,
			want: "filament runout",
		},
		{
			name:  "error event message without a job",
			event: telemetryEvent("error", "nozzle clog"),
			want:  "nozzle clog",
		},
		{
			name:  "non-error event and empty job message",
			job:   emptyMessage,
			event: telemetryEvent("warning", "slow"),
			want:  "Error",
		},
		{
			name: "nil event and nil error message",
			job:  &printago.PrintJob{},
			want: "Error",
		},
		{
			name: "nil job and nil event",
			want: "Error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := web.ErrorOverlay(tt.job, tt.event)
			if got != tt.want {
				t.Errorf("ErrorOverlay() = %q, want %q", got, tt.want)
			}
		})
	}
}
