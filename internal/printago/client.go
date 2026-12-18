// Package printago provides an HTTP client for the Printago REST API.
package printago

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	baseURL               = "https://api.printago.io"
	maxPrintJobUserTagIDs = 500
)

// APIError is a non-2xx response from the Printago API.
type APIError struct {
	Status   int
	method   string
	endpoint string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("API error %d for %s %s", e.Status, e.method, e.endpoint)
}

// Keep causes available for retry checks without printing URLs or payloads.
type requestError struct {
	stage, method, endpoint string
	cause                   error
}

func (e *requestError) Error() string {
	return fmt.Sprintf("%s failed for %s %s", e.stage, e.method, e.endpoint)
}

func (e *requestError) Unwrap() error { return e.cause }

// ClientInterface is the interface satisfied by Client. Accepting this
// interface instead of the concrete type makes callers straightforward to
// test with a simple test double.
type ClientInterface interface {
	GetPrinters(ctx context.Context) ([]Printer, error)
	GetPrinterSlots(ctx context.Context) ([]PrinterSlot, error)
	GetMaterials(ctx context.Context) ([]Material, error)
	GetMaterialVariants(ctx context.Context) ([]MaterialVariant, error)
	UpdatePrinterTags(ctx context.Context, printerID string, tags []string) error
	ConfirmPrinterReady(ctx context.Context, printerID string, ready bool) error
	GetPrintJobs(ctx context.Context) ([]PrintJob, error)
	GetPrintJob(ctx context.Context, id string) (PrintJob, error)
	GetPrintJobsByStatus(ctx context.Context, status string) ([]PrintJob, error)
	GetActivePrintJobs(ctx context.Context) ([]PrintJob, error)
	GetPrintJobTelemetry(ctx context.Context, id string) (PrintTelemetry, error)
	GetPartMaterialAssignments(ctx context.Context, partID string) ([]PartMaterialAssignment, error)
	CancelPrintJob(ctx context.Context, jobID string) error
	PausePrintJob(ctx context.Context, jobID string) error
	ResumePrintJob(ctx context.Context, jobID string) error
	SendPrinterCommand(ctx context.Context, printerID, command string) error
	SetChamberLight(ctx context.Context, printerID string, on bool) error
	PrioritizePrintJob(ctx context.Context, jobID string) error
	UpdatePrintJobTags(ctx context.Context, jobID string, tags map[string]string) error
	SetPrintJobUserTags(ctx context.Context, printJobIDs, add, remove []string) error
	GetStoreSettings(ctx context.Context) (StoreSettings, error)
	UpdateStoreSettings(ctx context.Context, update StoreSettingsUpdate) error
	GroupMatching(ctx context.Context, printJobIDs []string) (GroupMatchingResult, error)
	MatchingTroubleshoot(ctx context.Context, printJobID string) (MatchingTroubleshootResult, error)
	RunQueue(ctx context.Context) error
}

// Client is an HTTP client for the Printago REST API.
type Client struct {
	apiKey     string
	storeID    string
	base       string
	httpClient *http.Client
}

// NewClient creates a new Printago API client.
func NewClient(apiKey, storeID string) *Client {
	return NewClientWithBaseURL(apiKey, storeID, baseURL)
}

// NewClientWithBaseURL creates a Client that sends requests to the given base
// URL instead of the default production endpoint. Useful for tests.
func NewClientWithBaseURL(apiKey, storeID, url string) *Client {
	return &Client{
		apiKey:  apiKey,
		storeID: storeID,
		base:    url,
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

type requestFlag int

const (
	retryRequest requestFlag = iota
	recoveryRequest
)

// WithRetry marks calls made to repeat incomplete work in request logs.
func WithRetry(ctx context.Context) context.Context {
	return context.WithValue(ctx, retryRequest, true)
}

// do executes an HTTP request with the required auth headers and decodes the
// JSON response into dst. Pass nil for dst to discard the response body.
func (c *Client) do(ctx context.Context, method, path string, body any, dst any) error {
	endpoint, _, _ := strings.Cut(path, "?")
	return c.doEndpoint(ctx, method, endpoint, path, body, dst)
}

func (c *Client) doEndpoint(ctx context.Context, method, endpoint, path string, body any, dst any) error {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return &requestError{"marshal request", method, endpoint, err}
		}
		bodyReader = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bodyReader)
	if err != nil {
		return &requestError{"create request", method, endpoint, err}
	}

	req.Header.Set("authorization", "ApiKey "+c.apiKey)
	req.Header.Set("x-printago-storeid", c.storeID)
	if body != nil {
		req.Header.Set("content-type", "application/json")
	}

	start := time.Now()
	status := 0
	outcome := "transport_error"
	defer func() {
		slog.Info("printago: request", "method", method, "path", endpoint, "status", status, "outcome", outcome,
			"duration", time.Since(start), "page", req.URL.Query().Has("offset"),
			"retry", ctx.Value(retryRequest) == true, "recovery", ctx.Value(recoveryRequest) == true)
	}()
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return &requestError{"execute request", method, endpoint, err}
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	if status < 200 || status >= 300 {
		outcome = "http_error"
		return &APIError{
			Status:   resp.StatusCode,
			method:   method,
			endpoint: endpoint,
		}
	}

	if dst != nil {
		outcome = "decode_error"
		if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
			return &requestError{"decode response", method, endpoint, err}
		}
	}

	outcome = "success"
	return nil
}

// GetPrinters returns all printers in the store.
func (c *Client) GetPrinters(ctx context.Context) ([]Printer, error) {
	var printers []Printer
	if err := c.do(ctx, http.MethodGet, "/v1/printers", nil, &printers); err != nil {
		return nil, err
	}
	return printers, nil
}

// GetPrinterSlots returns all printer filament slots across all printers.
func (c *Client) GetPrinterSlots(ctx context.Context) ([]PrinterSlot, error) {
	var slots []PrinterSlot
	if err := c.do(ctx, http.MethodGet, "/v1/printer-slots", nil, &slots); err != nil {
		return nil, err
	}
	return slots, nil
}

// GetMaterials returns all materials defined in the store.
func (c *Client) GetMaterials(ctx context.Context) ([]Material, error) {
	var materials []Material
	if err := c.do(ctx, http.MethodGet, "/v1/materials", nil, &materials); err != nil {
		return nil, err
	}
	return materials, nil
}

// GetMaterialVariants returns all material variants defined in the store.
func (c *Client) GetMaterialVariants(ctx context.Context) ([]MaterialVariant, error) {
	var variants []MaterialVariant
	if err := c.do(ctx, http.MethodGet, "/v1/materials/variants", nil, &variants); err != nil {
		return nil, err
	}
	return variants, nil
}

// UpdatePrinterTags replaces the full tag list on a printer.
func (c *Client) UpdatePrinterTags(ctx context.Context, printerID string, tags []string) error {
	body := map[string]any{"tags": tags}
	return c.doEndpoint(ctx, http.MethodPatch, "/v1/printers/{id}", "/v1/printers/"+printerID, body, nil)
}

// ConfirmPrinterReady marks one printer ready or not ready to receive jobs.
func (c *Client) ConfirmPrinterReady(ctx context.Context, printerID string, ready bool) error {
	body := struct {
		IDs   []string `json:"ids"`
		Ready bool     `json:"ready"`
	}{
		IDs:   []string{printerID},
		Ready: ready,
	}
	return c.do(ctx, http.MethodPatch, "/v1/printers/confirm-ready", body, nil)
}

// GetPartMaterialAssignments returns the material assignments for a part,
// describing what filament is required in each slot.
func (c *Client) GetPartMaterialAssignments(ctx context.Context, partID string) ([]PartMaterialAssignment, error) {
	var assignments []PartMaterialAssignment
	const limit = 1000
	for {
		path := fmt.Sprintf("/v1/part-material-assignments?partId=%s&limit=%d&sort=id", url.QueryEscape(partID), limit)
		if len(assignments) > 0 {
			path += fmt.Sprintf("&offset=%d", len(assignments))
		}
		var page []PartMaterialAssignment
		if err := c.do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		assignments = append(assignments, page...)
		if len(page) < limit {
			return assignments, nil
		}
	}
}

// GetPrintJobs returns every pending print job that is still visible in the
// Printago queue, sorted by queue order. Each request uses limit=200 and the
// next request follows with offset until a page is shorter than that. Cleared
// jobs stay status=pending and are marked hidden, so hidden jobs are excluded.
// partBuild is included because a SKU variant's resolved filament colors live
// on the build.
func (c *Client) GetPrintJobs(ctx context.Context) ([]PrintJob, error) {
	return c.GetPrintJobsByStatus(ctx, "pending")
}

// GetPrintJob returns one print job, including its partBuild.
func (c *Client) GetPrintJob(ctx context.Context, id string) (PrintJob, error) {
	var job PrintJob
	path := "/v1/print-jobs/" + id + "?include=partBuild"
	if err := c.doEndpoint(ctx, http.MethodGet, "/v1/print-jobs/{id}", path, nil, &job); err != nil {
		return PrintJob{}, err
	}
	return job, nil
}

// GetPrintJobsByStatus returns visible print jobs for one status. Each request
// uses hidden=false, limit=200, sort=queueOrder, and include=partBuild, then
// follows offset until a page is shorter than that limit.
func (c *Client) GetPrintJobsByStatus(ctx context.Context, status string) ([]PrintJob, error) {
	const pageSize = 200
	var jobs []PrintJob
	for offset := 0; ; offset += pageSize {
		path := "/v1/print-jobs?status=" + status + "&hidden=false&limit=200&sort=queueOrder&include=partBuild"
		if offset > 0 {
			path += fmt.Sprintf("&offset=%d", offset)
		}
		var page []PrintJob
		if err := c.do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		jobs = append(jobs, page...)
		if len(page) < pageSize {
			return jobs, nil
		}
	}
}

// GetPrintJobTelemetry returns the sample and event with the greatest t for one print job.
func (c *Client) GetPrintJobTelemetry(ctx context.Context, id string) (PrintTelemetry, error) {
	var payload telemetryPayload
	if err := c.doEndpoint(ctx, http.MethodGet, "/v1/print-jobs/{id}/telemetry", "/v1/print-jobs/"+id+"/telemetry", nil, &payload); err != nil {
		return PrintTelemetry{}, err
	}
	return latestTelemetry(payload), nil
}

type telemetryPayload struct {
	Samples []telemetrySample `json:"samples"`
	Events  []telemetryEvent  `json:"events"`
}

type telemetrySample struct {
	T             float64  `json:"t"`
	Percent       *float64 `json:"percent"`
	TimeRemaining *float64 `json:"timeRemaining"`
}

type telemetryEvent struct {
	T        float64 `json:"t"`
	Severity string  `json:"severity"`
	Message  string  `json:"message"`
	At       string  `json:"at"`
}

func latestTelemetry(payload telemetryPayload) PrintTelemetry {
	var out PrintTelemetry
	if len(payload.Samples) > 0 {
		best := payload.Samples[0]
		for _, sample := range payload.Samples[1:] {
			if sample.T > best.T {
				best = sample
			}
		}
		out.Percent = best.Percent
		out.TimeRemaining = best.TimeRemaining
	}
	if len(payload.Events) > 0 {
		best := payload.Events[0]
		for _, event := range payload.Events[1:] {
			if event.T > best.T {
				best = event
			}
		}
		out.Event = &TelemetryEvent{
			Severity: best.Severity,
			Message:  best.Message,
			At:       best.At,
		}
	}
	return out
}

// GetActivePrintJobs returns printing, paused, and sending-to-printer jobs.
func (c *Client) GetActivePrintJobs(ctx context.Context) ([]PrintJob, error) {
	var jobs []PrintJob
	for _, status := range []string{"printing", "paused", "sending-to-printer"} {
		page, err := c.GetPrintJobsByStatus(ctx, status)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, page...)
	}
	return jobs, nil
}

// CancelPrintJob cancels a single queued or in-progress print job.
func (c *Client) CancelPrintJob(ctx context.Context, jobID string) error {
	body := map[string]any{"printJobIds": []string{jobID}}
	return c.do(ctx, http.MethodPatch, "/v1/print-jobs/cancel", body, nil)
}

// PausePrintJob pauses a single print job.
func (c *Client) PausePrintJob(ctx context.Context, jobID string) error {
	body := map[string]any{"printJobIds": []string{jobID}}
	return c.do(ctx, http.MethodPatch, "/v1/print-jobs/pause", body, nil)
}

// ResumePrintJob resumes a single print job.
func (c *Client) ResumePrintJob(ctx context.Context, jobID string) error {
	body := map[string]any{"printJobIds": []string{jobID}}
	return c.do(ctx, http.MethodPatch, "/v1/print-jobs/resume", body, nil)
}

// SendPrinterCommand posts pause, resume, or stop to one printer.
func (c *Client) SendPrinterCommand(ctx context.Context, printerID, command string) error {
	body := map[string]any{
		"ids": []string{printerID},
		"command": map[string]string{
			"command": command,
		},
	}
	return c.do(ctx, http.MethodPost, "/v1/printer-commands/send", body, nil)
}

// SetChamberLight posts the chamber light on or off for one printer.
func (c *Client) SetChamberLight(ctx context.Context, printerID string, on bool) error {
	state := "off"
	if on {
		state = "on"
	}
	body := map[string]any{
		"ids": []string{printerID},
		"command": map[string]string{
			"command": "led-control",
			"light":   "chamber_light",
			"state":   state,
		},
	}
	return c.do(ctx, http.MethodPost, "/v1/printer-commands/send", body, nil)
}

// PrioritizePrintJob moves a single print job to the front of the queue.
func (c *Client) PrioritizePrintJob(ctx context.Context, jobID string) error {
	body := map[string]any{"printJobIds": []string{jobID}}
	return c.do(ctx, http.MethodPatch, "/v1/print-jobs/move-to-queue-front", body, nil)
}

// UpdatePrintJobTags patches one print job, sending only requiredPrinterTags.
func (c *Client) UpdatePrintJobTags(ctx context.Context, jobID string, tags map[string]string) error {
	body := struct {
		RequiredPrinterTags map[string]string `json:"requiredPrinterTags"`
	}{RequiredPrinterTags: tags}
	return c.doEndpoint(ctx, http.MethodPatch, "/v1/print-jobs/{id}", "/v1/print-jobs/"+jobID, body, nil)
}

// SetPrintJobUserTags adds or removes user tags on up to 500 print jobs.
func (c *Client) SetPrintJobUserTags(ctx context.Context, printJobIDs, add, remove []string) error {
	if len(printJobIDs) == 0 {
		return errors.New("print job ids are empty")
	}
	if len(printJobIDs) > maxPrintJobUserTagIDs {
		return fmt.Errorf("print job ids exceed %d", maxPrintJobUserTagIDs)
	}
	addSet := len(add) > 0
	removeSet := len(remove) > 0
	if addSet == removeSet {
		return errors.New("set exactly one of add or remove")
	}
	body := struct {
		PrintJobIDs []string `json:"printJobIds"`
		Add         []string `json:"add,omitempty"`
		Remove      []string `json:"remove,omitempty"`
	}{
		PrintJobIDs: printJobIDs,
		Add:         add,
		Remove:      remove,
	}
	return c.do(ctx, http.MethodPatch, "/v1/print-jobs/tags", body, nil)
}

// GetStoreSettings returns store settings from GET /v1/settings/store.
func (c *Client) GetStoreSettings(ctx context.Context) (StoreSettings, error) {
	var settings StoreSettings
	if err := c.do(ctx, http.MethodGet, "/v1/settings/store", nil, &settings); err != nil {
		return StoreSettings{}, err
	}
	return settings, nil
}

// UpdateStoreSettings patches store settings with only the fields set on update.
func (c *Client) UpdateStoreSettings(ctx context.Context, update StoreSettingsUpdate) error {
	return c.do(ctx, http.MethodPatch, "/v1/settings/store", update, nil)
}

// GroupMatching posts direct queue group matching for the given print job ids.
func (c *Client) GroupMatching(ctx context.Context, printJobIDs []string) (GroupMatchingResult, error) {
	body := struct {
		Use         string   `json:"use"`
		PrintJobIDs []string `json:"printJobIds"`
	}{
		Use:         "direct",
		PrintJobIDs: printJobIDs,
	}
	var result GroupMatchingResult
	if err := c.do(ctx, http.MethodPost, "/v1/print-jobs/queue/group-matching", body, &result); err != nil {
		return GroupMatchingResult{}, err
	}
	return result, nil
}

// RunQueue posts a manual queue run.
func (c *Client) RunQueue(ctx context.Context) error {
	body := struct {
		Manual bool `json:"manual"`
	}{Manual: true}
	return c.do(ctx, http.MethodPost, "/v1/print-jobs/queue/run", body, nil)
}

// MatchingTroubleshoot returns matching checks for one print job.
func (c *Client) MatchingTroubleshoot(ctx context.Context, printJobID string) (MatchingTroubleshootResult, error) {
	var result MatchingTroubleshootResult
	path := "/v1/print-jobs/" + printJobID + "/matching-troubleshoot"
	if err := c.doEndpoint(ctx, http.MethodGet, "/v1/print-jobs/{id}/matching-troubleshoot", path, nil, &result); err != nil {
		return MatchingTroubleshootResult{}, err
	}
	return result, nil
}
