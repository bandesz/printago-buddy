package printago_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
)

// newTestClient creates a Client pointed at the given httptest server.
// It replaces the private baseURL by wrapping the server so we can reach it
// without exporting internals: we instead expose a constructor that accepts
// a base URL for testing purposes via a thin helper in the same package
// (see client_testonly_test.go).  Because we are in the external test package
// we use the exported NewClientWithBaseURL helper defined below.
func newTestServer(t *testing.T, handler http.Handler) (*httptest.Server, *printago.Client) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	client := printago.NewClientWithBaseURL("test-key", "test-store", srv.URL)
	return srv, client
}

// authHandler wraps a handler and asserts the required auth headers are present.
func authHandler(t *testing.T, next http.Handler) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("authorization"); got != "ApiKey test-key" {
			t.Errorf("authorization header = %q, want %q", got, "ApiKey test-key")
		}
		if got := r.Header.Get("x-printago-storeid"); got != "test-store" {
			t.Errorf("x-printago-storeid header = %q, want %q", got, "test-store")
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	w.Header().Set("content-type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Fatal(err)
	}
}

// ---- GetPrinters ----

func TestGetPrinters_success(t *testing.T) {
	want := []printago.Printer{
		{ID: "abc123", Name: "Printer A", Tags: []string{"foo"}},
		{ID: "def456", Name: "Printer B", Tags: nil},
	}

	_, client := newTestServer(t, authHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/printers" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		writeJSON(t, w, want)
	})))

	got, err := client.GetPrinters(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestGetPrinters_apiError(t *testing.T) {
	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))

	_, err := client.GetPrinters(context.Background())
	if err == nil {
		t.Fatal("expected error on 401 response, got nil")
	}
	const want = "API error 401 for GET /v1/printers"
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
}

func TestGetPrinters_decodesReadyFields(t *testing.T) {
	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/printers" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("content-type", "application/json")
		if _, err := w.Write([]byte(`[
			{"id":"p1","name":"Printer A","tags":["filament_pla"],"isOnline":true,"confirmedReady":true,"printingJobId":"job-9"},
			{"id":"p2","name":"Printer B","tags":["keep"],"isOnline":true,"confirmedReady":false,"printingJobId":null},
			{"id":"p3","name":"Printer C"}
		]`)); err != nil {
			t.Fatal(err)
		}
	}))

	got, err := client.GetPrinters(context.Background())
	if err != nil {
		t.Fatalf("GetPrinters: %v", err)
	}
	byID := make(map[string]printago.Printer, len(got))
	for _, printer := range got {
		byID[printer.ID] = printer
	}
	if len(byID) != 3 {
		t.Fatalf("GetPrinters = %+v, want three printers", got)
	}

	ready := byID["p1"]
	if ready.Name != "Printer A" || len(ready.Tags) != 1 || ready.Tags[0] != "filament_pla" {
		t.Errorf("p1 identity = %+v, want name Printer A and tag filament_pla", ready)
	}
	if !ready.IsOnline || !ready.ConfirmedReady || ready.PrintingJobID == nil || *ready.PrintingJobID != "job-9" {
		t.Errorf("p1 ready fields = online %v confirmed %v job %v, want true, true, job-9", ready.IsOnline, ready.ConfirmedReady, ready.PrintingJobID)
	}

	nullJob := byID["p2"]
	if nullJob.Name != "Printer B" || len(nullJob.Tags) != 1 || nullJob.Tags[0] != "keep" {
		t.Errorf("p2 identity = %+v, want name Printer B and tag keep", nullJob)
	}
	if !nullJob.IsOnline || nullJob.ConfirmedReady || nullJob.PrintingJobID != nil {
		t.Errorf("p2 ready fields = online %v confirmed %v job %v, want true, false, nil", nullJob.IsOnline, nullJob.ConfirmedReady, nullJob.PrintingJobID)
	}

	omitted := byID["p3"]
	if omitted.Name != "Printer C" || omitted.Tags != nil {
		t.Errorf("p3 identity = %+v, want name Printer C and nil tags", omitted)
	}
	if omitted.IsOnline || omitted.ConfirmedReady || omitted.PrintingJobID != nil {
		t.Errorf("p3 ready fields = online %v confirmed %v job %v, want false, false, nil", omitted.IsOnline, omitted.ConfirmedReady, omitted.PrintingJobID)
	}
}

// ---- GetPrinterSlots ----

func TestGetPrinterSlots_success(t *testing.T) {
	matID := "mat111"
	varID := "var222"
	instID := "inst333"
	want := []printago.PrinterSlot{
		{
			ID:         "slot1",
			PrinterID:  "abc123",
			MaterialID: &matID,
			VariantID:  &varID,
			InstanceID: &instID,
			AmsIndex:   0,
			SlotIndex:  1,
		},
	}

	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/printer-slots" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		writeJSON(t, w, want)
	}))

	got, err := client.GetPrinterSlots(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d slots, want 1", len(got))
	}
	if got[0].PrinterID != "abc123" {
		t.Errorf("PrinterID = %q, want %q", got[0].PrinterID, "abc123")
	}
	if got[0].VariantID == nil || *got[0].VariantID != varID {
		t.Errorf("VariantID = %v, want %q", got[0].VariantID, varID)
	}
}

// ---- GetMaterials ----

func TestGetMaterials_success(t *testing.T) {
	want := []printago.Material{
		{ID: "mat1", Name: "PLA Basic", Brand: "Bambu", Type: "PLA"},
	}

	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/materials" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		writeJSON(t, w, want)
	}))

	got, err := client.GetMaterials(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// ---- GetMaterialVariants ----

func TestGetMaterialVariants_success(t *testing.T) {
	want := []printago.MaterialVariant{
		{ID: "var1", MaterialID: "mat1", Name: "Magenta"},
	}

	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/materials/variants" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		writeJSON(t, w, want)
	}))

	got, err := client.GetMaterialVariants(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// ---- UpdatePrinterTags ----

func TestUpdatePrinterTags_sendsCorrectRequest(t *testing.T) {
	var gotBody map[string]any
	var gotPath string

	_, client := newTestServer(t, authHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if r.Method != http.MethodPatch {
			t.Errorf("method = %q, want PATCH", r.Method)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("{}"))
	})))

	tags := []string{"filament_pla_basic_magenta", "custom_tag"}
	if err := client.UpdatePrinterTags(context.Background(), "printer123", tags); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if gotPath != "/v1/printers/printer123" {
		t.Errorf("path = %q, want /v1/printers/printer123", gotPath)
	}

	rawTags, ok := gotBody["tags"].([]any)
	if !ok {
		t.Fatalf("body[tags] missing or wrong type: %v", gotBody)
	}
	if len(rawTags) != 2 {
		t.Errorf("got %d tags in body, want 2", len(rawTags))
	}
}

func TestUpdatePrinterTags_apiError(t *testing.T) {
	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":"internal"}`))
	}))

	err := client.UpdatePrinterTags(context.Background(), "p1", []string{"tag"})
	if err == nil {
		t.Fatal("expected error on 500 response, got nil")
	}
	const want = `API error 500 for PATCH /v1/printers/{id}`
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
}

func TestConfirmPrinterReady(t *testing.T) {
	for _, ready := range []bool{true, false} {
		t.Run(fmt.Sprintf("ready %t", ready), func(t *testing.T) {
			var gotMethod, gotPath string
			var gotBody map[string]any
			_, client := newTestServer(t, authHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
					t.Fatal(err)
				}
				w.WriteHeader(http.StatusOK)
			})))

			if err := client.ConfirmPrinterReady(context.Background(), "printer123", ready); err != nil {
				t.Fatalf("ConfirmPrinterReady: %v", err)
			}
			if gotMethod != http.MethodPatch {
				t.Errorf("method = %q, want PATCH", gotMethod)
			}
			if gotPath != "/v1/printers/confirm-ready" {
				t.Errorf("path = %q, want /v1/printers/confirm-ready", gotPath)
			}
			if len(gotBody) != 2 {
				t.Errorf("body = %#v, want ids and ready", gotBody)
			}
			ids, ok := gotBody["ids"].([]any)
			if !ok || len(ids) != 1 || ids[0] != "printer123" {
				t.Errorf("ids = %#v, want [printer123]", gotBody["ids"])
			}
			gotReady, ok := gotBody["ready"].(bool)
			if !ok || gotReady != ready {
				t.Errorf("ready = %#v, want %t", gotBody["ready"], ready)
			}
		})
	}

	t.Run("api error", func(t *testing.T) {
		_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			w.Write([]byte(`{"error":"rejected"}`))
		}))

		err := client.ConfirmPrinterReady(context.Background(), "printer123", true)
		if err == nil {
			t.Fatal("expected error on 422 response, got nil")
		}
		const want = `API error 422 for PATCH /v1/printers/confirm-ready`
		if err.Error() != want {
			t.Fatalf("error = %q, want %q", err.Error(), want)
		}
	})
}

// Archived jobs stay status=pending after they are cleared from the Printago
// queue; the queue view only includes hidden=false.
func TestGetPrintJobs_excludesArchivedJobs(t *testing.T) {
	var gotPath string
	var gotQuery url.Values

	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %q, want GET", r.Method)
		}
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
		writeJSON(t, w, []printago.PrintJob{})
	}))

	if _, err := client.GetPrintJobs(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if gotPath != "/v1/print-jobs" {
		t.Errorf("path = %q, want /v1/print-jobs", gotPath)
	}
	if gotQuery.Get("status") != "pending" {
		t.Errorf("status = %q, want pending", gotQuery.Get("status"))
	}
	if gotQuery.Get("hidden") != "false" {
		t.Errorf("hidden = %q, want false", gotQuery.Get("hidden"))
	}
	if gotQuery.Get("include") != "partBuild" {
		t.Errorf("include = %q, want partBuild", gotQuery.Get("include"))
	}
}

func TestGetPrintJobs_decodesStatusFields(t *testing.T) {
	var gotQuery url.Values
	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/print-jobs" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		gotQuery = r.URL.Query()
		w.Header().Set("content-type", "application/json")
		if _, err := w.Write([]byte(`[
			{"id":"job-set","assignedPrinterId":"printer-1","errorMessage":"nozzle clog","printingStartedAt":"2026-12-09T15:00:00Z"},
			{"id":"job-null","assignedPrinterId":null,"errorMessage":null,"printingStartedAt":null}
		]`)); err != nil {
			t.Fatal(err)
		}
	}))

	got, err := client.GetPrintJobs(context.Background())
	if err != nil {
		t.Fatalf("GetPrintJobs: %v", err)
	}
	if gotQuery.Get("status") != "pending" {
		t.Errorf("status = %q, want pending", gotQuery.Get("status"))
	}
	byID := make(map[string]printago.PrintJob, len(got))
	for _, job := range got {
		byID[job.ID] = job
	}
	if len(byID) != 2 {
		t.Fatalf("GetPrintJobs = %+v, want two jobs", got)
	}

	set := byID["job-set"]
	if set.AssignedPrinterID == nil || *set.AssignedPrinterID != "printer-1" ||
		set.ErrorMessage == nil || *set.ErrorMessage != "nozzle clog" ||
		set.PrintingStartedAt == nil || *set.PrintingStartedAt != "2026-12-09T15:00:00Z" {
		t.Errorf("job-set = printer %v error %v started %v, want printer-1, nozzle clog, 2026-12-09T15:00:00Z", set.AssignedPrinterID, set.ErrorMessage, set.PrintingStartedAt)
	}

	nulls := byID["job-null"]
	if nulls.AssignedPrinterID != nil || nulls.ErrorMessage != nil || nulls.PrintingStartedAt != nil {
		t.Errorf("job-null = printer %v error %v started %v, want nil, nil, nil", nulls.AssignedPrinterID, nulls.ErrorMessage, nulls.PrintingStartedAt)
	}
}

// A full page is followed by the next offset. A shorter page ends the list,
// and the result is page one followed by page two.
func TestGetPrintJobs_decodesPlateFilaments(t *testing.T) {
	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`[{
			"id":"job-plate",
			"extensions":{"3mf":{"plateId":4}},
			"partBuild":{"partCopy":{"metadata":{"plates":[
				{"id":1,"filamentIds":["1","2"]},
				{"id":4,"filamentIds":["1"]}
			]}}}
		}]`))
	}))

	got, err := client.GetPrintJobs(context.Background())
	if err != nil {
		t.Fatalf("GetPrintJobs: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("jobs = %d, want 1", len(got))
	}
	indexes, ok := got[0].PlateFilamentIndexes()
	if !ok {
		t.Fatal("PlateFilamentIndexes() = missing, want plate 4")
	}
	if _, has := indexes[0]; !has || len(indexes) != 1 {
		t.Fatalf("indexes = %v, want channel 0", indexes)
	}
}

func TestGetPrintJobsPages(t *testing.T) {
	const pageSize = 200

	pageOne := make([]printago.PrintJob, pageSize)
	for i := range pageOne {
		pageOne[i] = printago.PrintJob{ID: fmt.Sprintf("page1-%d", i)}
	}
	pageTwo := []printago.PrintJob{{ID: "page2-0"}}

	var queries []url.Values
	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %q, want GET", r.Method)
		}
		if r.URL.Path != "/v1/print-jobs" {
			t.Errorf("path = %q, want /v1/print-jobs", r.URL.Path)
		}
		queries = append(queries, r.URL.Query())
		switch r.URL.Query().Get("offset") {
		case "", "0":
			writeJSON(t, w, pageOne)
		case "200":
			writeJSON(t, w, pageTwo)
		default:
			t.Errorf("unexpected offset %q", r.URL.Query().Get("offset"))
			writeJSON(t, w, []printago.PrintJob{})
		}
	}))

	got, err := client.GetPrintJobs(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(queries) != 2 {
		t.Fatalf("got %d requests, want 2 (full page then a short page)", len(queries))
	}
	for i, q := range queries {
		if q.Get("status") != "pending" {
			t.Errorf("request %d status = %q, want pending", i, q.Get("status"))
		}
		if q.Get("hidden") != "false" {
			t.Errorf("request %d hidden = %q, want false", i, q.Get("hidden"))
		}
		if q.Get("sort") != "queueOrder" {
			t.Errorf("request %d sort = %q, want queueOrder", i, q.Get("sort"))
		}
		if q.Get("include") != "partBuild" {
			t.Errorf("request %d include = %q, want partBuild", i, q.Get("include"))
		}
		if q.Get("limit") != "200" {
			t.Errorf("request %d limit = %q, want 200", i, q.Get("limit"))
		}
	}
	if queries[1].Get("offset") != "200" {
		t.Errorf("second offset = %q, want 200", queries[1].Get("offset"))
	}

	want := append(append([]printago.PrintJob{}, pageOne...), pageTwo...)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %d jobs, want page one then page two (%d)", len(got), len(want))
	}
}

func TestGetPrintJob(t *testing.T) {
	var gotMethod, gotPath string
	var gotQuery url.Values
	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
		w.Header().Set("content-type", "application/json")
		if _, err := w.Write([]byte(`{
			"id": "job123",
			"status": "failed",
			"partBuild": {
				"id": "build123",
				"materialAssignments": {"1": [{"variantId": "sku-red"}]}
			}
		}`)); err != nil {
			t.Fatal(err)
		}
	}))

	got, err := client.GetPrintJob(context.Background(), "job123")
	if err != nil {
		t.Fatalf("GetPrintJob: %v", err)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("method = %q, want GET", gotMethod)
	}
	if gotPath != "/v1/print-jobs/job123" {
		t.Errorf("path = %q, want /v1/print-jobs/job123", gotPath)
	}
	if gotQuery.Get("include") != "partBuild" {
		t.Errorf("include = %q, want partBuild", gotQuery.Get("include"))
	}
	if got.ID != "job123" || got.Status != "failed" {
		t.Errorf("job = %+v, want id job123 status failed", got)
	}
	if got.PartBuild == nil || got.PartBuild.ID != "build123" {
		t.Fatalf("partBuild = %#v, want build123", got.PartBuild)
	}
	specs := got.PartBuild.MaterialAssignments["1"]
	if len(specs) != 1 || specs[0].VariantID != "sku-red" {
		t.Errorf("partBuild assignments = %#v, want variant sku-red", got.PartBuild.MaterialAssignments)
	}
}

func TestGetPrintJobTelemetry(t *testing.T) {
	const path = "/v1/print-jobs/job123/telemetry"

	t.Run("latest sample", func(t *testing.T) {
		got := fetchPrintJobTelemetry(t, path, `{
			"samples": [
				{"t": 4, "percent": 1, "timeRemaining": 1, "extra": 1},
				{"t": 10, "percent": 42.5, "timeRemaining": 90}
			],
			"events": [{"t": 1, "severity": "info", "message": "ok", "at": "2026-01-01T00:00:00Z"}],
			"printerStats": {}
		}`)
		assertFloatPtr(t, "percent", got.Percent, floatPtr(42.5))
		assertFloatPtr(t, "timeRemaining", got.TimeRemaining, floatPtr(90))
	})

	t.Run("null percent", func(t *testing.T) {
		got := fetchPrintJobTelemetry(t, path, `{
			"samples": [
				{"t": 1, "percent": 10, "timeRemaining": 5},
				{"t": 9, "percent": null, "timeRemaining": 90}
			],
			"events": []
		}`)
		assertFloatPtr(t, "percent", got.Percent, nil)
		assertFloatPtr(t, "timeRemaining", got.TimeRemaining, floatPtr(90))
	})

	t.Run("null time remaining", func(t *testing.T) {
		got := fetchPrintJobTelemetry(t, path, `{
			"samples": [
				{"t": 1, "percent": 1, "timeRemaining": 5},
				{"t": 9, "percent": 12.5, "timeRemaining": null}
			],
			"events": []
		}`)
		assertFloatPtr(t, "percent", got.Percent, floatPtr(12.5))
		assertFloatPtr(t, "timeRemaining", got.TimeRemaining, nil)
	})

	t.Run("no samples", func(t *testing.T) {
		got := fetchPrintJobTelemetry(t, path, `{
			"samples": [],
			"events": [{"t": 3, "severity": "error", "message": "jam", "at": "2026-01-01T00:00:00Z"}]
		}`)
		assertFloatPtr(t, "percent", got.Percent, nil)
		assertFloatPtr(t, "timeRemaining", got.TimeRemaining, nil)
		if got.Event == nil || got.Event.Severity != "error" || got.Event.Message != "jam" {
			t.Fatalf("event = %+v, want the only event", got.Event)
		}
	})

	t.Run("no events", func(t *testing.T) {
		got := fetchPrintJobTelemetry(t, path, `{
			"samples": [{"t": 2, "percent": 3, "timeRemaining": 4}],
			"events": []
		}`)
		assertFloatPtr(t, "percent", got.Percent, floatPtr(3))
		if got.Event != nil {
			t.Fatalf("event = %+v, want nil", *got.Event)
		}
	})

	t.Run("later event wins", func(t *testing.T) {
		got := fetchPrintJobTelemetry(t, path, `{
			"samples": [{"t": 10, "percent": 42.5, "timeRemaining": 90}],
			"events": [
				{"t": 3, "severity": "error", "message": "jam", "at": "2026-01-01T00:00:00Z"},
				{"t": 8, "severity": "info", "message": "resumed", "at": "2026-01-02T00:00:00Z"}
			]
		}`)
		if got.Event == nil {
			t.Fatal("event = nil, want the later event")
		}
		if got.Event.Severity != "info" || got.Event.Message != "resumed" || got.Event.At != "2026-01-02T00:00:00Z" {
			t.Fatalf("event = %+v, want the later info event", *got.Event)
		}
	})
}

func fetchPrintJobTelemetry(t *testing.T, wantPath, body string) printago.PrintTelemetry {
	t.Helper()
	var gotMethod, gotPath string
	_, client := newTestServer(t, authHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		w.Header().Set("content-type", "application/json")
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	})))

	got, err := client.GetPrintJobTelemetry(context.Background(), "job123")
	if err != nil {
		t.Fatalf("GetPrintJobTelemetry: %v", err)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("method = %q, want GET", gotMethod)
	}
	if gotPath != wantPath {
		t.Errorf("path = %q, want %s", gotPath, wantPath)
	}
	return got
}

func floatPtr(v float64) *float64 { return &v }

func assertFloatPtr(t *testing.T, name string, got, want *float64) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Fatalf("%s = %v, want nil", name, *got)
		}
		return
	}
	if got == nil {
		t.Fatalf("%s = nil, want %v", name, *want)
	}
	if *got != *want {
		t.Fatalf("%s = %v, want %v", name, *got, *want)
	}
}

func TestGetPrintJobsByStatus(t *testing.T) {
	const pageSize = 200

	pageOne := make([]printago.PrintJob, pageSize)
	for i := range pageOne {
		pageOne[i] = printago.PrintJob{ID: fmt.Sprintf("print-%d", i)}
	}
	pageTwo := []printago.PrintJob{{
		ID:        "print-last",
		PartBuild: &printago.PartBuild{ID: "build-last"},
	}}

	var queries []url.Values
	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %q, want GET", r.Method)
		}
		if r.URL.Path != "/v1/print-jobs" {
			t.Errorf("path = %q, want /v1/print-jobs", r.URL.Path)
		}
		queries = append(queries, r.URL.Query())
		switch r.URL.Query().Get("offset") {
		case "":
			writeJSON(t, w, pageOne)
		case "200":
			writeJSON(t, w, pageTwo)
		default:
			t.Errorf("unexpected offset %q", r.URL.Query().Get("offset"))
			writeJSON(t, w, []printago.PrintJob{})
		}
	}))

	got, err := client.GetPrintJobsByStatus(context.Background(), "printing")
	if err != nil {
		t.Fatalf("GetPrintJobsByStatus: %v", err)
	}

	if len(queries) != 2 {
		t.Fatalf("got %d requests, want 2 (full page then a short page)", len(queries))
	}
	for i, q := range queries {
		if q.Get("status") != "printing" {
			t.Errorf("request %d status = %q, want printing", i, q.Get("status"))
		}
		if q.Get("hidden") != "false" {
			t.Errorf("request %d hidden = %q, want false", i, q.Get("hidden"))
		}
		if q.Get("sort") != "queueOrder" {
			t.Errorf("request %d sort = %q, want queueOrder", i, q.Get("sort"))
		}
		if q.Get("include") != "partBuild" {
			t.Errorf("request %d include = %q, want partBuild", i, q.Get("include"))
		}
		if q.Get("limit") != "200" {
			t.Errorf("request %d limit = %q, want 200", i, q.Get("limit"))
		}
	}
	if queries[0].Get("offset") != "" {
		t.Errorf("first offset = %q, want it omitted", queries[0].Get("offset"))
	}
	if queries[1].Get("offset") != "200" {
		t.Errorf("second offset = %q, want 200", queries[1].Get("offset"))
	}

	want := append(append([]printago.PrintJob{}, pageOne...), pageTwo...)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %d jobs, want page one then page two (%d)", len(got), len(want))
	}
}

func TestClientGetActivePrintJobs(t *testing.T) {
	printing := printago.PrintJob{ID: "job-printing", PartBuild: &printago.PartBuild{ID: "build-printing"}}
	paused := printago.PrintJob{ID: "job-paused"}
	sending := printago.PrintJob{ID: "job-sending", Status: "sending-to-printer"}

	var queries []url.Values
	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %q, want GET", r.Method)
		}
		if r.URL.Path != "/v1/print-jobs" {
			t.Errorf("path = %q, want /v1/print-jobs", r.URL.Path)
		}
		queries = append(queries, r.URL.Query())
		switch r.URL.Query().Get("status") {
		case "printing":
			writeJSON(t, w, []printago.PrintJob{printing})
		case "paused":
			writeJSON(t, w, []printago.PrintJob{paused})
		case "sending-to-printer":
			writeJSON(t, w, []printago.PrintJob{sending})
		default:
			t.Errorf("status = %q, want printing, paused, or sending-to-printer", r.URL.Query().Get("status"))
			writeJSON(t, w, []printago.PrintJob{})
		}
	}))

	got, err := client.GetActivePrintJobs(context.Background())
	if err != nil {
		t.Fatalf("GetActivePrintJobs: %v", err)
	}
	if len(queries) != 3 {
		t.Fatalf("got %d requests, want printing, paused, and sending-to-printer", len(queries))
	}
	wantStatus := []string{"printing", "paused", "sending-to-printer"}
	for i, q := range queries {
		if q.Get("status") != wantStatus[i] {
			t.Errorf("request %d status = %q, want %q", i, q.Get("status"), wantStatus[i])
		}
		if q.Get("hidden") != "false" || q.Get("limit") != "200" || q.Get("sort") != "queueOrder" || q.Get("include") != "partBuild" {
			t.Errorf("request %d query = %v, want hidden=false limit=200 sort=queueOrder include=partBuild", i, q)
		}
	}
	want := []printago.PrintJob{printing, paused, sending}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want printing then paused then sending-to-printer", got)
	}
}

func TestPrintJob_decodesSKUMaterialAssignments(t *testing.T) {
	raw := []byte(`{
		"id": "aaaaaaaaaaaaaaaaaaaaaaaa",
		"materialAssignments": {"0": [{"variantId": "bbbbbbbbbbbbbbbbbbbbbbbb"}]},
		"partBuild": {
			"id": "cccccccccccccccccccccccc",
			"materialAssignments": {"1": [{"variantId": "dddddddddddddddddddddddd"}]}
		}
	}`)
	var job printago.PrintJob
	if err := json.Unmarshal(raw, &job); err != nil {
		t.Fatal(err)
	}
	if got := job.MaterialAssignments["0"][0].VariantID; got != "bbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Errorf("job variant = %q", got)
	}
	if job.PartBuild == nil {
		t.Fatal("partBuild was not decoded")
	}
	if got := job.PartBuild.MaterialAssignments["1"][0].VariantID; got != "dddddddddddddddddddddddd" {
		t.Errorf("part build variant = %q", got)
	}
}

func TestPrintJob_PreviewURI_prefersBuildThumbnail(t *testing.T) {
	raw := []byte(`{
		"thumbnailUri": "https://cdn.example/part.png",
		"buildThumbnailUri": "https://cdn.example/build.png",
		"coloredThumbnailUri": "https://cdn.example/colored.png"
	}`)
	var job printago.PrintJob
	if err := json.Unmarshal(raw, &job); err != nil {
		t.Fatal(err)
	}
	if got := job.PreviewURI(); got != "https://cdn.example/build.png" {
		t.Errorf("preview = %q, want buildThumbnailUri", got)
	}
}

func TestPrintJob_PreviewURI_fallsBackToPartThumbnail(t *testing.T) {
	part := "https://cdn.example/part.png"
	empty := ""
	job := printago.PrintJob{ThumbnailURI: &part, BuildThumbnailURI: &empty}
	if got := job.PreviewURI(); got != part {
		t.Errorf("preview = %q, want the part thumbnail", got)
	}
	if got := (printago.PrintJob{}).PreviewURI(); got != "" {
		t.Errorf("preview = %q, want empty", got)
	}
}

func boolPtr(v bool) *bool { return &v }

func assertJSON(t *testing.T, got []byte, want string) {
	t.Helper()
	var gotVal, wantVal any
	if err := json.Unmarshal(got, &gotVal); err != nil {
		t.Fatalf("decode body %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &wantVal); err != nil {
		t.Fatalf("decode want %s: %v", want, err)
	}
	if !reflect.DeepEqual(gotVal, wantVal) {
		t.Errorf("body = %s, want %s", got, want)
	}
}

func TestStoreSettingsGet(t *testing.T) {
	cases := []struct {
		name string
		body string
		want printago.StoreSettings
	}{
		{
			name: "both fields",
			body: `{"automaticQueueMatching":true,"plateMerging":{"automaticMerging":true}}`,
			want: printago.StoreSettings{
				AutomaticQueueMatching: true,
				PlateMerging:           printago.PlateMerging{AutomaticMerging: true},
			},
		},
		{
			name: "plateMerging absent",
			body: `{"automaticQueueMatching":true}`,
			want: printago.StoreSettings{AutomaticQueueMatching: true},
		},
		{
			name: "automaticMerging absent",
			body: `{"automaticQueueMatching":true,"plateMerging":{}}`,
			want: printago.StoreSettings{AutomaticQueueMatching: true},
		},
		{
			name: "explicit false",
			body: `{"automaticQueueMatching":false,"plateMerging":{"automaticMerging":false}}`,
			want: printago.StoreSettings{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var called bool
			_, client := newTestServer(t, authHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				if r.Method != http.MethodGet {
					t.Errorf("method = %q, want GET", r.Method)
				}
				if r.URL.Path != "/v1/settings/store" {
					t.Errorf("path = %q, want /v1/settings/store", r.URL.Path)
				}
				w.Header().Set("content-type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			})))

			got, err := client.GetStoreSettings(context.Background())
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !called {
				t.Fatal("GET /v1/settings/store was not called")
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestStoreSettingsUpdate(t *testing.T) {
	off := false
	on := true
	cases := []struct {
		name   string
		update printago.StoreSettingsUpdate
		want   string
	}{
		{
			name: "automatic merging only",
			update: printago.StoreSettingsUpdate{
				PlateMerging: &printago.PlateMergingUpdate{AutomaticMerging: boolPtr(off)},
			},
			want: `{"plateMerging":{"automaticMerging":false}}`,
		},
		{
			name: "automatic queue matching only",
			update: printago.StoreSettingsUpdate{
				AutomaticQueueMatching: boolPtr(off),
			},
			want: `{"automaticQueueMatching":false}`,
		},
		{
			name: "both",
			update: printago.StoreSettingsUpdate{
				AutomaticQueueMatching: boolPtr(off),
				PlateMerging:           &printago.PlateMergingUpdate{AutomaticMerging: boolPtr(on)},
			},
			want: `{"automaticQueueMatching":false,"plateMerging":{"automaticMerging":true}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body []byte
			_, client := newTestServer(t, authHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPatch {
					t.Errorf("method = %q, want PATCH", r.Method)
				}
				if r.URL.Path != "/v1/settings/store" {
					t.Errorf("path = %q, want /v1/settings/store", r.URL.Path)
				}
				var err error
				body, err = io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				w.WriteHeader(http.StatusOK)
			})))

			if err := client.UpdateStoreSettings(context.Background(), tc.update); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if body == nil {
				t.Fatal("PATCH /v1/settings/store was not called")
			}
			assertJSON(t, body, tc.want)
		})
	}
}

func TestClientPausePrintJob(t *testing.T) {
	var gotMethod, gotPath string
	var body []byte
	_, client := newTestServer(t, authHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		var err error
		body, err = io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusOK)
	})))

	if err := client.PausePrintJob(context.Background(), "job-a"); err != nil {
		t.Fatalf("PausePrintJob: %v", err)
	}
	if body == nil {
		t.Fatal("PATCH /v1/print-jobs/pause was not called")
	}
	if gotMethod != http.MethodPatch {
		t.Errorf("method = %q, want PATCH", gotMethod)
	}
	if gotPath != "/v1/print-jobs/pause" {
		t.Errorf("path = %q, want /v1/print-jobs/pause", gotPath)
	}
	assertJSON(t, body, `{"printJobIds":["job-a"]}`)
}

func TestClientSendPrinterCommand(t *testing.T) {
	for _, command := range []string{"pause", "resume", "stop"} {
		t.Run(command, func(t *testing.T) {
			var gotMethod, gotPath string
			var body []byte
			_, client := newTestServer(t, authHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				var err error
				body, err = io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				w.WriteHeader(http.StatusOK)
			})))

			if err := client.SendPrinterCommand(context.Background(), "printer-a", command); err != nil {
				t.Fatalf("SendPrinterCommand: %v", err)
			}
			if body == nil {
				t.Fatal("POST /v1/printer-commands/send was not called")
			}
			if gotMethod != http.MethodPost {
				t.Errorf("method = %q, want POST", gotMethod)
			}
			if gotPath != "/v1/printer-commands/send" {
				t.Errorf("path = %q, want /v1/printer-commands/send", gotPath)
			}
			assertJSON(t, body, fmt.Sprintf(`{"ids":["printer-a"],"command":{"command":%q}}`, command))
		})
	}
}

func TestClientSetChamberLight(t *testing.T) {
	cases := []struct {
		name  string
		on    bool
		state string
	}{
		{name: "on", on: true, state: "on"},
		{name: "off", on: false, state: "off"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath string
			var body []byte
			_, client := newTestServer(t, authHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				var err error
				body, err = io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				w.WriteHeader(http.StatusOK)
			})))

			if err := client.SetChamberLight(context.Background(), "printer-a", tc.on); err != nil {
				t.Fatalf("SetChamberLight: %v", err)
			}
			if body == nil {
				t.Fatal("POST /v1/printer-commands/send was not called")
			}
			if gotMethod != http.MethodPost {
				t.Errorf("method = %q, want POST", gotMethod)
			}
			if gotPath != "/v1/printer-commands/send" {
				t.Errorf("path = %q, want /v1/printer-commands/send", gotPath)
			}
			want := fmt.Sprintf(`{"ids":["printer-a"],"command":{"command":"led-control","light":"chamber_light","state":%q}}`, tc.state)
			assertJSON(t, body, want)
		})
	}
}

func TestClientResumePrintJob(t *testing.T) {
	var gotMethod, gotPath string
	var body []byte
	_, client := newTestServer(t, authHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		var err error
		body, err = io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusOK)
	})))

	if err := client.ResumePrintJob(context.Background(), "job-a"); err != nil {
		t.Fatalf("ResumePrintJob: %v", err)
	}
	if body == nil {
		t.Fatal("PATCH /v1/print-jobs/resume was not called")
	}
	if gotMethod != http.MethodPatch {
		t.Errorf("method = %q, want PATCH", gotMethod)
	}
	if gotPath != "/v1/print-jobs/resume" {
		t.Errorf("path = %q, want /v1/print-jobs/resume", gotPath)
	}
	assertJSON(t, body, `{"printJobIds":["job-a"]}`)
}

func TestUpdatePrintJobTags(t *testing.T) {
	cases := []struct {
		name string
		tags map[string]string
		want string
	}{
		{
			name: "sends only requiredPrinterTags",
			tags: map[string]string{
				"printer.id":             "printer-a",
				"user.tags":              "&=pla",
				"printer.nozzleDiameter": "0.4",
				"printer.modelName":      "X1C",
				"filament.type":          "PLA",
			},
			want: `{
				"requiredPrinterTags": {
					"printer.id": "printer-a",
					"user.tags": "&=pla",
					"printer.nozzleDiameter": "0.4",
					"printer.modelName": "X1C",
					"filament.type": "PLA"
				}
			}`,
		},
		{
			name: "omits absent tag keys",
			tags: map[string]string{"filament.type": "PETG"},
			want: `{"requiredPrinterTags":{"filament.type":"PETG"}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath string
			var body []byte
			_, client := newTestServer(t, authHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				var err error
				body, err = io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				w.WriteHeader(http.StatusOK)
			})))

			if err := client.UpdatePrintJobTags(context.Background(), "job123", tc.tags); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if body == nil {
				t.Fatal("PATCH /v1/print-jobs/{id} was not called")
			}
			if gotMethod != http.MethodPatch {
				t.Errorf("method = %q, want PATCH", gotMethod)
			}
			if gotPath != "/v1/print-jobs/job123" {
				t.Errorf("path = %q, want /v1/print-jobs/job123", gotPath)
			}
			assertJSON(t, body, tc.want)
		})
	}
}

func TestSetPrintJobUserTags(t *testing.T) {
	t.Run("add", func(t *testing.T) {
		body := captureUserTagPatch(t, func(client *printago.Client) error {
			return client.SetPrintJobUserTags(context.Background(), []string{"job-a", "job-b"}, []string{"buddy-hold"}, nil)
		})
		assertJSON(t, body, `{"printJobIds":["job-a","job-b"],"add":["buddy-hold"]}`)
	})

	t.Run("remove", func(t *testing.T) {
		body := captureUserTagPatch(t, func(client *printago.Client) error {
			return client.SetPrintJobUserTags(context.Background(), []string{"job-a"}, nil, []string{"buddy-hold"})
		})
		assertJSON(t, body, `{"printJobIds":["job-a"],"remove":["buddy-hold"]}`)
	})

	t.Run("accepts 500 ids", func(t *testing.T) {
		ids := make([]string, 500)
		for i := range ids {
			ids[i] = fmt.Sprintf("job-%d", i)
		}
		body := captureUserTagPatch(t, func(client *printago.Client) error {
			return client.SetPrintJobUserTags(context.Background(), ids, []string{"buddy-hold"}, nil)
		})
		var got struct {
			PrintJobIDs []string `json:"printJobIds"`
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if len(got.PrintJobIDs) != 500 {
			t.Fatalf("printJobIds = %d, want 500", len(got.PrintJobIDs))
		}
	})
}

func TestSetPrintJobUserTagsRejectsBeforeHTTP(t *testing.T) {
	ids := make([]string, 501)
	for i := range ids {
		ids[i] = fmt.Sprintf("job-%d", i)
	}
	cases := []struct {
		name        string
		printJobIDs []string
		add         []string
		remove      []string
	}{
		{name: "empty ids", printJobIDs: nil, add: []string{"buddy-hold"}},
		{name: "empty id slice", printJobIDs: []string{}, add: []string{"buddy-hold"}},
		{name: "more than 500 ids", printJobIDs: ids, add: []string{"buddy-hold"}},
		{name: "both sides", printJobIDs: []string{"job-a"}, add: []string{"buddy-hold"}, remove: []string{"buddy-hold"}},
		{name: "neither side", printJobIDs: []string{"job-a"}},
		{name: "empty sides", printJobIDs: []string{"job-a"}, add: []string{}, remove: []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			_, client := newTestServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				called = true
			}))
			err := client.SetPrintJobUserTags(context.Background(), tc.printJobIDs, tc.add, tc.remove)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if called {
				t.Fatal("performed an HTTP request")
			}
		})
	}
}

func TestSetPrintJobUserTagsAPIError(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{name: "conflict", status: http.StatusConflict, body: "conflict"},
		{name: "bad request", status: http.StatusBadRequest, body: "bad request"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPatch || r.URL.Path != "/v1/print-jobs/tags" {
					t.Errorf("request = %s %s, want PATCH /v1/print-jobs/tags", r.Method, r.URL.Path)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			err := client.SetPrintJobUserTags(context.Background(), []string{"job-a"}, []string{"buddy-hold"}, nil)
			var apiErr *printago.APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("error = %v, want *printago.APIError", err)
			}
			if apiErr.Status != tc.status {
				t.Fatalf("Status = %d, want %d", apiErr.Status, tc.status)
			}
			want := fmt.Sprintf("API error %d for PATCH /v1/print-jobs/tags", tc.status)
			if err.Error() != want {
				t.Fatalf("error = %q, want %q", err.Error(), want)
			}
		})
	}
}

func captureUserTagPatch(t *testing.T, call func(*printago.Client) error) []byte {
	t.Helper()
	var gotMethod, gotPath string
	var body []byte
	_, client := newTestServer(t, authHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		var err error
		body, err = io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusOK)
	})))
	if err := call(client); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if body == nil {
		t.Fatal("PATCH /v1/print-jobs/tags was not called")
	}
	if gotMethod != http.MethodPatch {
		t.Errorf("method = %q, want PATCH", gotMethod)
	}
	if gotPath != "/v1/print-jobs/tags" {
		t.Errorf("path = %q, want /v1/print-jobs/tags", gotPath)
	}
	return body
}

func TestUpdatePrintJobTags_decodesParentJobIDAndGroupID(t *testing.T) {
	parent := "parent-1"
	group := "group-1"
	cases := []struct {
		name       string
		raw        string
		wantParent *string
		wantGroup  *string
	}{
		{
			name:       "both set",
			raw:        `{"parentJobId":"parent-1","groupId":"group-1"}`,
			wantParent: &parent,
			wantGroup:  &group,
		},
		{
			name: "null",
			raw:  `{"parentJobId":null,"groupId":null}`,
		},
		{
			name: "absent",
			raw:  `{"id":"job-1"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var job printago.PrintJob
			if err := json.Unmarshal([]byte(tc.raw), &job); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if !reflect.DeepEqual(job.ParentJobID, tc.wantParent) {
				t.Errorf("parentJobId = %v, want %v", job.ParentJobID, tc.wantParent)
			}
			if !reflect.DeepEqual(job.GroupID, tc.wantGroup) {
				t.Errorf("groupId = %v, want %v", job.GroupID, tc.wantGroup)
			}
			encoded, err := json.Marshal(job)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if bytes.Contains(encoded, []byte(`"ParentJobID"`)) || bytes.Contains(encoded, []byte(`"GroupID"`)) {
				t.Errorf("encoded = %s, want parentJobId and groupId", encoded)
			}
			if tc.wantParent != nil && !bytes.Contains(encoded, []byte(`"parentJobId":"parent-1"`)) {
				t.Errorf("encoded = %s, want parentJobId", encoded)
			}
			if tc.wantGroup != nil && !bytes.Contains(encoded, []byte(`"groupId":"group-1"`)) {
				t.Errorf("encoded = %s, want groupId", encoded)
			}
		})
	}
}

func TestUpdatePrintJobTags_decodesEveryStringKey(t *testing.T) {
	raw := []byte(`{
		"requiredPrinterTags": {
			"printer.id": "printer-a",
			"user.tags": "&=pla",
			"printer.nozzleDiameter": "0.4",
			"printer.modelName": "X1C",
			"filament.type": "PLA",
			"filament.color": "magenta"
		}
	}`)
	var job printago.PrintJob
	if err := json.Unmarshal(raw, &job); err != nil {
		t.Fatalf("decode: %v", err)
	}
	assertPrinterTags(t, job.RequiredPrinterTags, map[string]string{
		"printer.id":             "printer-a",
		"user.tags":              "&=pla",
		"printer.nozzleDiameter": "0.4",
		"printer.modelName":      "X1C",
		"filament.type":          "PLA",
		"filament.color":         "magenta",
	})
}

func TestUpdatePrintJobTags_absentTagKeysStayAbsent(t *testing.T) {
	raw := []byte(`{"requiredPrinterTags":{"printer.id":"printer-a","filament.type":"PLA"}}`)
	var job printago.PrintJob
	if err := json.Unmarshal(raw, &job); err != nil {
		t.Fatalf("decode: %v", err)
	}
	assertPrinterTags(t, job.RequiredPrinterTags, map[string]string{
		"printer.id":    "printer-a",
		"filament.type": "PLA",
	})
}

func TestGroupMatching(t *testing.T) {
	cases := []struct {
		name     string
		ids      []string
		response string
		wantBody string
		want     printago.GroupMatchingResult
	}{
		{
			name: "sends direct ids and keeps verdict fields",
			ids:  []string{"job-a", "job-b"},
			response: `{
				"truncated": true,
				"groups": [{
					"memberPrintJobIds": ["job-a", "job-b"],
					"representativePrintJobId": "job-a",
					"printers": [{
						"printerId": "printer-1",
						"matched": true,
						"compatible": false,
						"firstFailedCheck": "tags-match"
					}]
				}]
			}`,
			wantBody: `{"use":"direct","printJobIds":["job-a","job-b"]}`,
			want: printago.GroupMatchingResult{
				Truncated: true,
				Groups: []printago.MatchGroup{{
					MemberPrintJobIDs:        []string{"job-a", "job-b"},
					RepresentativePrintJobID: "job-a",
					Printers: []printago.MatchPrinterVerdict{{
						PrinterID:        "printer-1",
						Matched:          true,
						Compatible:       false,
						FirstFailedCheck: "tags-match",
					}},
				}},
			},
		},
		{
			name: "null or absent firstFailedCheck is empty",
			ids:  []string{"job-c"},
			response: `{
				"truncated": false,
				"groups": [{
					"memberPrintJobIds": ["job-c"],
					"representativePrintJobID": "job-c",
					"printers": [
						{
							"printerId": "printer-2",
							"matched": false,
							"compatible": true,
							"firstFailedCheck": null
						},
						{
							"printerId": "printer-3",
							"matched": false,
							"compatible": false
						}
					]
				}]
			}`,
			wantBody: `{"use":"direct","printJobIds":["job-c"]}`,
			want: printago.GroupMatchingResult{
				Groups: []printago.MatchGroup{{
					MemberPrintJobIDs:        []string{"job-c"},
					RepresentativePrintJobID: "job-c",
					Printers: []printago.MatchPrinterVerdict{
						{PrinterID: "printer-2", Compatible: true},
						{PrinterID: "printer-3"},
					},
				}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath string
			var body []byte
			_, client := newTestServer(t, authHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				var err error
				body, err = io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				w.Header().Set("content-type", "application/json")
				_, _ = w.Write([]byte(tc.response))
			})))

			got, err := client.GroupMatching(context.Background(), tc.ids)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if body == nil {
				t.Fatal("POST /v1/print-jobs/queue/group-matching was not called")
			}
			if gotMethod != http.MethodPost {
				t.Errorf("method = %q, want POST", gotMethod)
			}
			if gotPath != "/v1/print-jobs/queue/group-matching" {
				t.Errorf("path = %q, want /v1/print-jobs/queue/group-matching", gotPath)
			}
			assertJSON(t, body, tc.wantBody)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestRunQueue(t *testing.T) {
	var gotMethod, gotPath string
	var body []byte
	_, client := newTestServer(t, authHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		var err error
		body, err = io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusNoContent)
	})))

	if err := client.RunQueue(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if body == nil {
		t.Fatal("POST /v1/print-jobs/queue/run was not called")
	}
	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotPath != "/v1/print-jobs/queue/run" {
		t.Errorf("path = %q, want /v1/print-jobs/queue/run", gotPath)
	}
	assertJSON(t, body, `{"manual":true}`)
}

func TestMatchingTroubleshootContextTagComparisons(t *testing.T) {
	response := `{
		"printers": [
			{
				"printerId": "printer-1",
				"checks": [
					{
						"code": "tags-match",
						"passed": false,
						"context": {
							"tagComparisons": [
								{"key": "user.tags", "requirement": "All: build_plate_biqu_blue", "matched": false},
								{"key": "printer.nozzleDiameter", "requirement": "0.4", "matched": true}
							]
						}
					}
				]
			}
		]
	}`
	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(response))
	}))

	got, err := client.MatchingTroubleshoot(context.Background(), "job-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []printago.TroubleshootComparison{
		{Key: "user.tags", Requirement: "All: build_plate_biqu_blue", Matched: false},
		{Key: "printer.nozzleDiameter", Requirement: "0.4", Matched: true},
	}
	if len(got.Printers) != 1 || len(got.Printers[0].Checks) != 1 {
		t.Fatalf("got %+v", got)
	}
	if !reflect.DeepEqual(got.Printers[0].Checks[0].Comparisons, want) {
		t.Fatalf("comparisons = %+v, want %+v", got.Printers[0].Checks[0].Comparisons, want)
	}
}

func TestMatchingTroubleshoot(t *testing.T) {
	const jobID = "job-1"
	response := `{
		"printers": [
			{
				"printerId": "printer-1",
				"checks": [
					{
						"code": "tags-match",
						"passed": false,
						"comparisons": [
							{"key": "printer.id", "requirement": "printer-1", "matched": false},
							{"key": "buddy-hold", "requirement": "&=buddy-hold", "matched": true}
						]
					},
					{
						"code": "ready",
						"passed": true
					}
				]
			},
			{
				"printerId": "printer-2",
				"checks": [
					{
						"code": "online",
						"passed": false,
						"comparisons": null
					}
				]
			}
		]
	}`
	want := printago.MatchingTroubleshootResult{
		Printers: []printago.TroubleshootPrinter{
			{
				PrinterID: "printer-1",
				Checks: []printago.TroubleshootCheck{
					{
						Code:   "tags-match",
						Passed: false,
						Comparisons: []printago.TroubleshootComparison{
							{Key: "printer.id", Requirement: "printer-1", Matched: false},
							{Key: "buddy-hold", Requirement: "&=buddy-hold", Matched: true},
						},
					},
					{
						Code:        "ready",
						Passed:      true,
						Comparisons: []printago.TroubleshootComparison{},
					},
				},
			},
			{
				PrinterID: "printer-2",
				Checks: []printago.TroubleshootCheck{
					{
						Code:        "online",
						Passed:      false,
						Comparisons: []printago.TroubleshootComparison{},
					},
				},
			},
		},
	}

	var gotMethod, gotPath string
	var body []byte
	_, client := newTestServer(t, authHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		var err error
		body, err = io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(response))
	})))

	got, err := client.MatchingTroubleshoot(context.Background(), jobID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("method = %q, want GET", gotMethod)
	}
	wantPath := "/v1/print-jobs/" + jobID + "/matching-troubleshoot"
	if gotPath != wantPath {
		t.Errorf("path = %q, want %s", gotPath, wantPath)
	}
	if len(body) != 0 {
		t.Errorf("body = %s, want empty", body)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func assertPrinterTags(t *testing.T, tags any, want map[string]string) {
	t.Helper()
	encoded, err := json.Marshal(tags)
	if err != nil {
		t.Fatalf("encode tags: %v", err)
	}
	var got map[string]string
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatalf("decode tags %s: %v", encoded, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tags = %s, want %#v", encoded, want)
	}
}

func TestClientRequestLog(t *testing.T) {
	const apiKey = "super-secret-key"

	t.Run("success", func(t *testing.T) {
		logs := captureLogs(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawQuery != "" {
				t.Errorf("query = %q, want none", r.URL.RawQuery)
			}
			writeJSON(t, w, []printago.Printer{})
		}))
		t.Cleanup(srv.Close)
		client := printago.NewClientWithBaseURL(apiKey, "test-store", srv.URL)

		if _, err := client.GetPrinters(context.Background()); err != nil {
			t.Fatalf("GetPrinters: %v", err)
		}
		method, path, status, outcome := oneRequestLog(t, logs)
		if method != http.MethodGet || path != "/v1/printers" || status != 200 {
			t.Fatalf("log = %s %s status %d, want GET /v1/printers 200", method, path, status)
		}
		if outcome != "success" {
			t.Fatalf("outcome = %q, want success", outcome)
		}
		assertLogOmitsSecrets(t, logs, apiKey)
	})

	t.Run("api error", func(t *testing.T) {
		const body = `secret-body-token`
		logs := captureLogs(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		client := printago.NewClientWithBaseURL(apiKey, "test-store", srv.URL)

		_, err := client.GetPrinters(context.Background())
		if err == nil || strings.Contains(err.Error(), body) {
			t.Fatalf("error = %v, want a redacted error", err)
		}
		method, path, status, outcome := oneRequestLog(t, logs)
		if method != http.MethodGet || path != "/v1/printers" || status != http.StatusUnauthorized {
			t.Fatalf("log = %s %s status %d, want GET /v1/printers 401", method, path, status)
		}
		if outcome != "http_error" || strings.Contains(logText(logs), body) {
			t.Fatalf("wrong outcome or exposed response body: %s", logText(logs))
		}
		assertLogOmitsSecrets(t, logs, apiKey)
	})

	t.Run("transport error", func(t *testing.T) {
		logs := captureLogs(t)
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		base := srv.URL
		srv.Close()
		client := printago.NewClientWithBaseURL(apiKey, "test-store", base)

		_, err := client.GetPrinters(context.Background())
		if err == nil {
			t.Fatal("expected a transport error")
		}
		_, _, status, outcome := oneRequestLog(t, logs)
		if status != 0 || outcome != "transport_error" {
			t.Fatalf("status = %d, error = %q, want status 0 and an error", status, outcome)
		}
		assertLogOmitsSecrets(t, logs, apiKey)
	})
}

func oneRequestLog(t *testing.T, logs *logCapture) (method, path string, status int64, outcome string) {
	t.Helper()
	logs.mu.Lock()
	defer logs.mu.Unlock()
	if len(logs.records) != 1 {
		t.Fatalf("log records = %d, want 1", len(logs.records))
	}
	record := logs.records[0]
	if record.Level != slog.LevelInfo || record.Message != "printago: request" {
		t.Fatalf("log = %s %q, want INFO printago: request", record.Level, record.Message)
	}
	var duration time.Duration
	var sawDuration bool
	record.Attrs(func(attr slog.Attr) bool {
		switch attr.Key {
		case "method":
			method = attr.Value.String()
		case "path":
			path = attr.Value.String()
		case "status":
			status = attr.Value.Int64()
		case "duration":
			duration = attr.Value.Duration()
			sawDuration = true
		case "outcome":
			outcome = attr.Value.String()
		}
		return true
	})
	if !sawDuration || duration < 0 {
		t.Fatalf("duration = %s, present %v, want a duration", duration, sawDuration)
	}
	return method, path, status, outcome
}

func logText(logs *logCapture) string {
	logs.mu.Lock()
	defer logs.mu.Unlock()
	var b strings.Builder
	for _, record := range logs.records {
		b.WriteString(record.Message)
		record.Attrs(func(attr slog.Attr) bool {
			b.WriteByte(' ')
			b.WriteString(attr.Key)
			b.WriteByte('=')
			b.WriteString(attr.Value.String())
			return true
		})
	}
	return b.String()
}

func assertLogOmitsSecrets(t *testing.T, logs *logCapture, apiKey string) {
	t.Helper()
	if text := logText(logs); strings.Contains(text, apiKey) {
		t.Fatalf("log contains the API key: %s", text)
	}
}

func TestRequestMetricsPerAttempt(t *testing.T) {
	logs := captureLogs(t)
	srv, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Query().Has("offset"):
			writeJSON(t, w, []printago.PrintJob{})
		case r.URL.Path == "/v1/print-jobs":
			writeJSON(t, w, make([]printago.PrintJob, 200))
		case r.Method == "PATCH":
			w.WriteHeader(503)
		default:
			_, _ = w.Write([]byte("invalid"))
		}
	}))
	ctx := t.Context()
	if _, err := client.GetPrintJobs(printago.WithRetry(ctx)); err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetPartMaterialAssignments(ctx, "private-part"); err == nil {
		t.Fatal("expected decode failure")
	}
	if err := client.UpdatePrinterTags(ctx, "private-printer", []string{"private-tag"}); err == nil {
		t.Fatal("expected API failure")
	}
	srv.Close()
	if _, err := client.GetPrintJob(ctx, "private-job"); err == nil {
		t.Fatal("expected transport failure")
	}
	got := logText(logs)
	for _, want := range []string{"path=/v1/printers/{id}", "path=/v1/print-jobs/{id}", "path=/v1/part-material-assignments ", "outcome=http_error", "outcome=decode_error", "outcome=transport_error", "page=true", "retry=true"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if strings.Count(got, "printago: request") != 5 || strings.Count(got, "outcome=success") != 2 || strings.Contains(got, "private") || strings.Contains(got, "?") {
		t.Fatalf("unsafe or missing log: %s", got)
	}
}

func TestRequestErrorsRedacted(t *testing.T) {
	logs := captureLogs(t)
	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			http.Error(w, "private-body", http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte("invalid"))
	}))
	check := func(err error, endpoint string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), endpoint) {
			t.Errorf("expected template %q, got %v", endpoint, err)
		}
		slog.Error("request failed", "error", err)
	}
	ctx := t.Context()
	check(client.UpdatePrinterTags(ctx, "private-printer", nil), "/v1/printers/{id}")
	_, err := client.GetPartMaterialAssignments(ctx, "private-part")
	check(err, "/v1/part-material-assignments")
	_, err = client.GetPrintJob(ctx, "private-%xx")
	check(err, "/v1/print-jobs/{id}")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = client.GetPrintJob(canceled, "private-job")
	check(err, "/v1/print-jobs/{id}")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("lost cancellation: %v", err)
	}
	if got := logText(logs); strings.Contains(got, "private") || strings.Contains(got, "?") || strings.Contains(got, "http://") {
		t.Errorf("request data in logs: %s", got)
	}
}

func TestAssignmentPagination(t *testing.T) {
	_, client := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("partId") != "x&y" || q.Get("limit") != "1000" {
			t.Errorf("query %v", q)
		}
		if q.Get("offset") == "1000" {
			_, _ = w.Write([]byte(`[{"id":"last","partId":"x&y"}]`))
			return
		}
		rows := make([]printago.PartMaterialAssignment, 1000)
		for i := range rows {
			rows[i] = printago.PartMaterialAssignment{ID: fmt.Sprint(i), PartID: "x&y"}
		}
		_ = json.NewEncoder(w).Encode(rows)
	}))
	rows, err := client.GetPartMaterialAssignments(t.Context(), "x&y")
	if err != nil || len(rows) != 1001 || rows[1000].ID != "last" {
		t.Fatalf("got %d %v", len(rows), err)
	}
}
