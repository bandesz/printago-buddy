package printago_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
)

const (
	printJobTopic   = "stores/store-1/entities/print_jobs"
	printerTopic    = "stores/store-1/entities/printers"
	slotTopic       = "stores/store-1/entities/printer_slots"
	materialTopic   = "stores/store-1/entities/materials"
	variantTopic    = "stores/store-1/entities/material_variants"
	assignmentTopic = "stores/store-1/entities/part_material_assignments"
	buildThumb      = "https://cdn.example/build.png"
	partThumb       = "https://cdn.example/part.png"
)

func TestStoreApplyPrintJobKeepsPartBuild(t *testing.T) {
	store := printago.NewStore(nil)
	insertPrintJob(t, store, "job1", seededPrintJobJSON("job1"))

	applyPrintJobs(t, store, `{
		"action": "UPDATE",
		"entityType": "print_jobs",
		"storeId": "ignored",
		"entities": {
			"job1": {"partName": "hook", "queueOrder": 2}
		},
		"changes": {}
	}`)

	job := storedPrintJob(t, store, "job1")
	if job.PartName != "hook" || job.QueueOrder != 2 {
		t.Errorf("job = partName %q queueOrder %d, want hook and 2", job.PartName, job.QueueOrder)
	}
	if job.ID != "job1" || job.Label != "a" || job.Status != "pending" {
		t.Errorf("lost ID, status or label: %+v", job)
	}
	if rows := job.MaterialAssignments["0"]; len(rows) != 1 || rows[0].VariantID != "job-level" {
		t.Errorf("lost material assignments: %#v", job.MaterialAssignments)
	}
	assertKeptPartBuild(t, job)
	assertKeptThumbnails(t, job)
	if got := job.PreviewURI(); got != buildThumb {
		t.Errorf("PreviewURI() = %q, want the kept build thumbnail", got)
	}
}

func TestStoreApplyPrintJobNullClearsKeptFields(t *testing.T) {
	t.Run("partBuild", func(t *testing.T) {
		store := seededStore(t)
		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job1": {"partBuild": null}}
		}`)
		job := storedPrintJob(t, store, "job1")
		if job.PartBuild != nil {
			t.Errorf("partBuild = %#v, want nil", job.PartBuild)
		}
		assertKeptThumbnails(t, job)
	})

	t.Run("buildThumbnailUri", func(t *testing.T) {
		store := seededStore(t)
		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job1": {"buildThumbnailUri": null}}
		}`)
		job := storedPrintJob(t, store, "job1")
		if job.BuildThumbnailURI != nil {
			t.Errorf("buildThumbnailUri = %q, want nil", *job.BuildThumbnailURI)
		}
		assertKeptPartBuild(t, job)
		if got := uriString(t, job.ThumbnailURI); got != partThumb {
			t.Errorf("thumbnailUri = %q, want %q", got, partThumb)
		}
	})

	t.Run("thumbnailUri", func(t *testing.T) {
		store := seededStore(t)
		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job1": {"thumbnailUri": null}}
		}`)
		job := storedPrintJob(t, store, "job1")
		if job.ThumbnailURI != nil {
			t.Errorf("thumbnailUri = %q, want nil", *job.ThumbnailURI)
		}
		assertKeptPartBuild(t, job)
		if got := uriString(t, job.BuildThumbnailURI); got != buildThumb {
			t.Errorf("buildThumbnailUri = %q, want %q", got, buildThumb)
		}
		if got := job.PreviewURI(); got != buildThumb {
			t.Errorf("PreviewURI() = %q, want the kept build thumbnail", got)
		}
	})
}

func TestStoreApplyPrintJobChangesLabelKeepsPartBuild(t *testing.T) {
	store := seededStore(t)

	applyPrintJobs(t, store, `{
		"action": "UPDATE",
		"entityType": "print_jobs",
		"entities": {},
		"changes": {
			"job1": {"label": {"old": "a", "new": "b"}},
			"job-missing": {"label": {"old": "", "new": "x"}}
		}
	}`)

	if _, ok := store.PrintJobs()["job-missing"]; ok {
		t.Fatal("job-missing was stored")
	}
	job := storedPrintJob(t, store, "job1")
	if job.Label != "b" {
		t.Errorf("label = %q, want b", job.Label)
	}
	if job.PartName != "clip" || job.QueueOrder != 9 || job.Status != "pending" {
		t.Errorf("job = partName %q queueOrder %d status %q, want the stored job", job.PartName, job.QueueOrder, job.Status)
	}
	assertKeptPartBuild(t, job)
	assertKeptThumbnails(t, job)
	if got := job.PreviewURI(); got != buildThumb {
		t.Errorf("PreviewURI() = %q, want the kept build thumbnail", got)
	}
}

func TestStoreApplyPrintJobStatusFields(t *testing.T) {
	store := printago.NewStore(nil)
	insertPrintJob(t, store, "job1", `{"status":"pending",
		"id": "job1",
		"partName": "clip",
		"assignedPrinterId": "printer-1",
		"errorMessage": "nozzle clog",
		"printingStartedAt": "2026-12-09T15:00:00Z"
	}`)
	insertPrintJob(t, store, "job-omit", `{"status":"pending",
		"id": "job-omit",
		"partName": "plain"
	}`)

	seeded := storedPrintJob(t, store, "job1")
	if seeded.PartName != "clip" ||
		seeded.AssignedPrinterID == nil || *seeded.AssignedPrinterID != "printer-1" ||
		seeded.ErrorMessage == nil || *seeded.ErrorMessage != "nozzle clog" ||
		seeded.PrintingStartedAt == nil || *seeded.PrintingStartedAt != "2026-12-09T15:00:00Z" {
		t.Fatalf("seeded = partName %q printer %v error %v started %v, want clip, printer-1, nozzle clog, 2026-12-09T15:00:00Z", seeded.PartName, seeded.AssignedPrinterID, seeded.ErrorMessage, seeded.PrintingStartedAt)
	}
	omittedInsert := storedPrintJob(t, store, "job-omit")
	if omittedInsert.PartName != "plain" || omittedInsert.AssignedPrinterID != nil || omittedInsert.ErrorMessage != nil || omittedInsert.PrintingStartedAt != nil {
		t.Fatalf("job-omit = partName %q printer %v error %v started %v, want plain and nil fields", omittedInsert.PartName, omittedInsert.AssignedPrinterID, omittedInsert.ErrorMessage, omittedInsert.PrintingStartedAt)
	}

	applyPrintJobs(t, store, `{
		"action": "UPDATE",
		"entityType": "print_jobs",
		"entities": {
			"job1": {"id": "job1", "partName": "hook", "status": "printing",
				"assignedPrinterId":null, "errorMessage":null, "printingStartedAt":null}
		},
		"changes": {}
	}`)

	replaced := activeByID(t, store)["job1"]
	if replaced.ID != "job1" || replaced.PartName != "hook" || replaced.Status != "printing" {
		t.Errorf("replaced = id %q partName %q status %q, want job1, hook, printing", replaced.ID, replaced.PartName, replaced.Status)
	}
	if replaced.AssignedPrinterID != nil || replaced.ErrorMessage != nil || replaced.PrintingStartedAt != nil {
		t.Errorf("replaced status fields = printer %v error %v started %v, want nil, nil, nil", replaced.AssignedPrinterID, replaced.ErrorMessage, replaced.PrintingStartedAt)
	}

	insertPrintJob(t, store, "job1", `{"status":"pending",
		"id": "job1",
		"partName": "clip",
		"assignedPrinterId": "printer-1",
		"errorMessage": "nozzle clog",
		"printingStartedAt": "2026-12-09T15:00:00Z"
	}`)
	applyPrintJobs(t, store, `{
		"action": "UPDATE",
		"entityType": "print_jobs",
		"entities": {},
		"changes": {
			"job1": {"errorMessage": {"old": "nozzle clog", "new": "filament runout"}}
		}
	}`)

	merged := storedPrintJob(t, store, "job1")
	if merged.ErrorMessage == nil || *merged.ErrorMessage != "filament runout" {
		t.Errorf("errorMessage = %v, want filament runout", merged.ErrorMessage)
	}
	if merged.AssignedPrinterID == nil || *merged.AssignedPrinterID != "printer-1" {
		t.Errorf("assignedPrinterId = %v, want printer-1", merged.AssignedPrinterID)
	}
	if merged.PrintingStartedAt == nil || *merged.PrintingStartedAt != "2026-12-09T15:00:00Z" {
		t.Errorf("printingStartedAt = %v, want 2026-12-09T15:00:00Z", merged.PrintingStartedAt)
	}
	if merged.PartName != "clip" {
		t.Errorf("partName = %q, want clip", merged.PartName)
	}
}

func TestStoreApplyPrintJobDelete(t *testing.T) {
	store := printago.NewStore(nil)
	insertPrintJob(t, store, "job1", seededPrintJobJSON("job1"))
	insertPrintJob(t, store, "job2", `{"status":"pending","id": "job2", "partName": "other"}`)

	applyPrintJobs(t, store, `{
		"action": "DELETE",
		"entityType": "print_jobs",
		"entities": {"job1": {}},
		"changes": {}
	}`)

	if _, ok := store.PrintJobs()["job1"]; ok {
		t.Fatal("job1 is still stored")
	}
	job2 := storedPrintJob(t, store, "job2")
	if job2.PartName != "other" {
		t.Errorf("job2 partName = %q, want other", job2.PartName)
	}
}

func TestStoreApplyPrintJobDeleteWhenEntitiesEmpty(t *testing.T) {
	store := printago.NewStore(nil)
	insertPrintJob(t, store, "job1", seededPrintJobJSON("job1"))
	insertPrintJob(t, store, "job2", `{"status":"pending","id": "job2", "partName": "other"}`)

	applyPrintJobs(t, store, `{
		"action": "DELETE",
		"entityType": "print_jobs",
		"entities": {},
		"changes": {"job1": {}}
	}`)

	if _, ok := store.PrintJobs()["job1"]; ok {
		t.Fatal("job1 is still stored")
	}
	if _, ok := store.PrintJobs()["job2"]; !ok {
		t.Fatal("job2 was removed")
	}
}

func TestStoreApplyOtherUpsertsByID(t *testing.T) {
	t.Run("printer", func(t *testing.T) {
		store := printago.NewStore(nil)
		applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p1": {"id": "p1", "name": "A1", "tags": ["filament_pla"]}, "p2": {"id": "p2", "name": "keep"}`, ""))

		got := storedPrinter(t, store, "p1")
		if got.ID != "p1" || got.Name != "A1" || len(got.Tags) != 1 || got.Tags[0] != "filament_pla" {
			t.Errorf("insert = %+v, want id p1 name A1 tag filament_pla", got)
		}

		applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", `"p1": {"id": "p1", "name": "A2"}`, ""))
		got = storedPrinter(t, store, "p1")
		if got.Name != "A2" {
			t.Errorf("name = %q, want A2", got.Name)
		}
		if got.ID != "p1" || !reflect.DeepEqual(got.Tags, []string{"filament_pla"}) {
			t.Errorf("id %q tags %#v, want p1 and retained filament tag", got.ID, got.Tags)
		}
		if store.Printers()["p2"].Name != "keep" {
			t.Errorf("p2 = %+v, want the other printer kept", store.Printers()["p2"])
		}
	})

	t.Run("slot", func(t *testing.T) {
		store := printago.NewStore(nil)
		materialID := "m1"
		variantID := "v1"
		applyEntity(t, store, slotTopic, entityEnvelope("INSERT", "printer_slots", `"s1": {"id": "s1", "printerId": "p1", "materialId": "m1", "variantId": "v1", "amsIndex": 0, "slotIndex": 2}`, ""))

		got := storedSlot(t, store, "s1")
		want := printago.PrinterSlot{ID: "s1", PrinterID: "p1", MaterialID: &materialID, VariantID: &variantID, AmsIndex: 0, SlotIndex: 2}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("insert = %+v, want %+v", got, want)
		}

		applyEntity(t, store, slotTopic, entityEnvelope("UPDATE", "printer_slots", `"s1": {"id": "s1", "printerId": "p2"}`, ""))
		got = storedSlot(t, store, "s1")
		if got.PrinterID != "p2" {
			t.Errorf("printerId = %q, want p2", got.PrinterID)
		}
		want.PrinterID = "p2"
		if !reflect.DeepEqual(got, want) {
			t.Errorf("slot = %+v, want %+v", got, want)
		}
		applyEntity(t, store, slotTopic, entityEnvelope("UPDATE", "printer_slots", `"s1":{"id":"s1","materialId":null}`, ""))
		want.MaterialID = nil
		if got := storedSlot(t, store, "s1"); !reflect.DeepEqual(got, want) {
			t.Errorf("cleared slot = %+v, want %+v", got, want)
		}
	})

	t.Run("material", func(t *testing.T) {
		store := printago.NewStore(nil)
		applyEntity(t, store, materialTopic, entityEnvelope("INSERT", "materials", `"m1": {"id": "m1", "name": "PLA Basic", "brand": "Bambu", "type": "PLA"}`, ""))

		got := storedMaterial(t, store, "m1")
		if got != (printago.Material{ID: "m1", Name: "PLA Basic", Brand: "Bambu", Type: "PLA"}) {
			t.Errorf("insert = %+v, want PLA Basic", got)
		}

		applyEntity(t, store, materialTopic, entityEnvelope("UPDATE", "materials", `"m1": {"id": "m1", "name": "PETG"}`, ""))
		got = storedMaterial(t, store, "m1")
		if got != (printago.Material{ID: "m1", Name: "PETG", Brand: "Bambu", Type: "PLA"}) {
			t.Errorf("update = %+v, want name PETG and prior values for omitted fields", got)
		}
	})

	t.Run("variant", func(t *testing.T) {
		store := printago.NewStore(nil)
		color := "#FF00FFFF"
		applyEntity(t, store, variantTopic, entityEnvelope("INSERT", "material_variants", `"v1": {"id": "v1", "materialId": "m1", "name": "Magenta", "color": "#FF00FFFF"}`, ""))

		got := storedVariant(t, store, "v1")
		want := printago.MaterialVariant{ID: "v1", MaterialID: "m1", Name: "Magenta", Color: &color}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("insert = %+v, want %+v", got, want)
		}

		applyEntity(t, store, variantTopic, entityEnvelope("UPDATE", "material_variants", `"v1": {"id": "v1", "name": "Cyan"}`, ""))
		got = storedVariant(t, store, "v1")
		want.Name = "Cyan"
		if !reflect.DeepEqual(got, want) {
			t.Errorf("update = %+v, want name Cyan and prior values for omitted fields", got)
		}
	})

	t.Run("partAssignment", func(t *testing.T) {
		store := printago.NewStore(nil)
		applyEntity(t, store, assignmentTopic, entityEnvelope("INSERT", "part_material_assignments", `"a1": {"id": "a1", "partId": "part-1", "materialId": "m1", "variantId": "v1", "materialType": "PLA", "index": 1, "priority": 3}`, ""))

		got := storedAssignment(t, store, "a1")
		want := printago.PartMaterialAssignment{ID: "a1", PartID: "part-1", MaterialID: "m1", VariantID: "v1", MaterialType: "PLA", Index: 1, Priority: 3}
		if got != want {
			t.Errorf("insert = %+v, want %+v", got, want)
		}
		if _, ok := store.PartMaterialAssignments()["part-1"]; ok {
			t.Fatal("assignment was stored by partId")
		}

		applyEntity(t, store, assignmentTopic, entityEnvelope("UPDATE", "part_material_assignments", `"a1": {"id": "a1", "partId": "part-1", "priority": 4}`, ""))
		got = storedAssignment(t, store, "a1")
		want.Priority = 4
		if got != want {
			t.Errorf("update = %+v, want partId part-1 priority 4 and prior values for omitted fields", got)
		}
	})
}

func TestStoreApplyPrinterReadyFields(t *testing.T) {
	store := printago.NewStore(&snapshotClient{})
	store.RefreshPrinters(context.Background())

	applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p1": {"id": "p1", "name": "A1", "tags": ["filament_pla"], "isOnline": true, "confirmedReady": true, "printingJobId": "job-9"}, "p2": {"id": "p2", "name": "B2", "tags": ["keep"]}`, ""))

	ready := printerByID(t, store, "p1")
	if ready.Name != "A1" || len(ready.Tags) != 1 || ready.Tags[0] != "filament_pla" {
		t.Errorf("p1 identity = %+v, want name A1 and tag filament_pla", ready)
	}
	if !ready.IsOnline || !ready.ConfirmedReady || ready.PrintingJobID == nil || *ready.PrintingJobID != "job-9" {
		t.Fatalf("p1 ready fields = online %v confirmed %v job %v, want true, true, job-9", ready.IsOnline, ready.ConfirmedReady, ready.PrintingJobID)
	}

	omitted := printerByID(t, store, "p2")
	if omitted.Name != "B2" || len(omitted.Tags) != 1 || omitted.Tags[0] != "keep" {
		t.Errorf("p2 identity = %+v, want name B2 and tag keep", omitted)
	}
	if omitted.IsOnline || omitted.ConfirmedReady || omitted.PrintingJobID != nil {
		t.Errorf("p2 ready fields = online %v confirmed %v job %v, want false, false, nil", omitted.IsOnline, omitted.ConfirmedReady, omitted.PrintingJobID)
	}

	applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", `"p1": {"id": "p1", "name": "A1", "tags": ["filament_pla"]}`, ""))

	replaced := printerByID(t, store, "p1")
	if replaced.ID != "p1" || replaced.Name != "A1" || len(replaced.Tags) != 1 || replaced.Tags[0] != "filament_pla" {
		t.Errorf("replaced identity = %+v, want the id, name, and tag from the payload", replaced)
	}
	if !reflect.DeepEqual(replaced, ready) {
		t.Errorf("lost occupancy: %+v", replaced)
	}
	applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", `"p1":{"id":"p1","printingJobId":null,"confirmedReady":false}`, `{"p1":{"tags":{"new":[]}}}`))
	if p := printerByID(t, store, "p1"); p.PrintingJobID != nil || p.ConfirmedReady || len(p.Tags) != 0 || !p.IsOnline {
		t.Errorf("clear: %+v", p)
	}
}

func TestStoreConfirmPrinterReady(t *testing.T) {
	t.Run("sets the stored bool", func(t *testing.T) {
		api := &snapshotClient{}
		store := printago.NewStore(api)
		applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p1": {"id": "p1", "name": "A1", "confirmedReady": false}`, ""))

		if err := store.ConfirmPrinterReady(context.Background(), "p1", true); err != nil {
			t.Fatalf("ConfirmPrinterReady: %v", err)
		}
		if got := storedPrinter(t, store, "p1"); !got.ConfirmedReady || got.Name != "A1" {
			t.Fatalf("printer = %+v, want confirmedReady true and name A1", got)
		}
		if err := store.ConfirmPrinterReady(context.Background(), "p1", false); err != nil {
			t.Fatalf("ConfirmPrinterReady false: %v", err)
		}
		if got := storedPrinter(t, store, "p1"); got.ConfirmedReady || got.Name != "A1" {
			t.Fatalf("printer = %+v, want confirmedReady false and name A1", got)
		}
		wantPosts := []confirmPost{{id: "p1", ready: true}, {id: "p1", ready: false}}
		if got := api.confirmPosts(); !reflect.DeepEqual(got, wantPosts) {
			t.Fatalf("confirm posts = %+v, want %+v", got, wantPosts)
		}
	})

	t.Run("error leaves the printer", func(t *testing.T) {
		api := &snapshotClient{confirmReadyErr: errors.New("API error 500 for PATCH /v1/printers/confirm-ready: no")}
		store := printago.NewStore(api)
		applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p1": {"id": "p1", "name": "A1", "confirmedReady": true}`, ""))

		err := store.ConfirmPrinterReady(context.Background(), "p1", false)
		if err == nil || !strings.Contains(err.Error(), "500") {
			t.Fatalf("ConfirmPrinterReady err = %v, want an error that includes 500", err)
		}
		if got := storedPrinter(t, store, "p1"); !got.ConfirmedReady || got.Name != "A1" {
			t.Fatalf("printer = %+v, want confirmedReady true and name A1", got)
		}
		applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", `"p1": {"id": "p1", "name": "A1", "confirmedReady": false}`, ""))
		if got := storedPrinter(t, store, "p1"); got.ConfirmedReady {
			t.Fatalf("printer = %+v, want the failed post to leave no hold", got)
		}
	})

	t.Run("mqtt replace", func(t *testing.T) {
		api := &snapshotClient{}
		store := printago.NewStore(api)
		applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p1": {"id": "p1", "name": "A1", "confirmedReady": false}, "p2": {"id": "p2", "name": "B2", "confirmedReady": false}`, ""))
		if err := store.ConfirmPrinterReady(context.Background(), "p1", true); err != nil {
			t.Fatalf("ConfirmPrinterReady: %v", err)
		}

		applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", `"p1": {"id": "p1", "name": "Stale", "confirmedReady": false}, "p2": {"id": "p2", "name": "Other", "confirmedReady": false}`, ""))
		p1 := storedPrinter(t, store, "p1")
		if p1.Name != "Stale" || !p1.ConfirmedReady {
			t.Fatalf("after a different replace p1 = %+v, want name Stale and confirmedReady true", p1)
		}
		p2 := storedPrinter(t, store, "p2")
		if p2.Name != "Other" || p2.ConfirmedReady {
			t.Fatalf("p2 = %+v, want name Other and confirmedReady false", p2)
		}

		applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", "", `{
			"p1": {"name": {"old": "Stale", "new": "Renamed"}}
		}`))
		applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", `"p1": {"id": "p1", "name": "AfterName", "confirmedReady": false}`, ""))
		p1 = storedPrinter(t, store, "p1")
		if p1.Name != "AfterName" || !p1.ConfirmedReady {
			t.Fatalf("after a name change p1 = %+v, want the hold kept", p1)
		}

		applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", "", `{
			"p1": {"confirmedReady": {"old": true, "new": false}}
		}`))
		if got := storedPrinter(t, store, "p1"); !got.ConfirmedReady {
			t.Fatalf("after a confirmedReady change p1 = %+v, want the hold kept", got)
		}

		applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", `"p1": {"id": "p1", "name": "Echo", "confirmedReady": true}`, ""))
		p1 = storedPrinter(t, store, "p1")
		if p1.Name != "Echo" || !p1.ConfirmedReady {
			t.Fatalf("after the echo p1 = %+v, want name Echo and confirmedReady true", p1)
		}
		applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", `"p1": {"id": "p1", "name": "Echo", "confirmedReady": false}`, ""))
		if got := storedPrinter(t, store, "p1"); got.ConfirmedReady {
			t.Fatalf("after the hold cleared p1 = %+v, want confirmedReady false", got)
		}
	})

	t.Run("holds false", func(t *testing.T) {
		store := printago.NewStore(&snapshotClient{})
		applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p1": {"id": "p1", "name": "A1", "confirmedReady": true}`, ""))
		if err := store.ConfirmPrinterReady(context.Background(), "p1", false); err != nil {
			t.Fatalf("ConfirmPrinterReady: %v", err)
		}
		applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", `"p1": {"id": "p1", "name": "Stale", "confirmedReady": true}`, ""))
		if got := storedPrinter(t, store, "p1"); got.Name != "Stale" || got.ConfirmedReady {
			t.Fatalf("after a different replace p1 = %+v, want name Stale and confirmedReady false", got)
		}
		applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", `"p1": {"id": "p1", "name": "Echo", "confirmedReady": false}`, ""))
		applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", `"p1": {"id": "p1", "name": "Next", "confirmedReady": true}`, ""))
		if got := storedPrinter(t, store, "p1"); got.Name != "Next" || !got.ConfirmedReady {
			t.Fatalf("after the hold cleared p1 = %+v, want name Next and confirmedReady true", got)
		}
	})

	t.Run("refresh replace", func(t *testing.T) {
		api := &snapshotClient{printers: []printago.Printer{
			{ID: "p1", Name: "A1", ConfirmedReady: false},
			{ID: "p2", Name: "B2", ConfirmedReady: true},
		}}
		store := printago.NewStore(api)
		store.RefreshPrinters(context.Background())
		if err := store.ConfirmPrinterReady(context.Background(), "p1", true); err != nil {
			t.Fatalf("ConfirmPrinterReady: %v", err)
		}

		api.setPrinters([]printago.Printer{
			{ID: "p1", Name: "Stale", ConfirmedReady: false},
			{ID: "p2", Name: "B2", ConfirmedReady: false},
		})
		store.RefreshPrinters(context.Background())
		p1 := storedPrinter(t, store, "p1")
		if p1.Name != "Stale" || !p1.ConfirmedReady {
			t.Fatalf("after a stale refresh p1 = %+v, want name Stale and confirmedReady true", p1)
		}
		p2 := storedPrinter(t, store, "p2")
		if p2.ConfirmedReady {
			t.Fatalf("p2 = %+v, want the refreshed confirmedReady false", p2)
		}

		api.setPrinters([]printago.Printer{{ID: "p1", Name: "Echo", ConfirmedReady: true}})
		store.RefreshPrinters(context.Background())
		p1 = storedPrinter(t, store, "p1")
		if p1.Name != "Echo" || !p1.ConfirmedReady {
			t.Fatalf("after the echo p1 = %+v, want name Echo and confirmedReady true", p1)
		}
		if _, ok := store.Printers()["p2"]; ok {
			t.Fatal("p2 survived the refresh that omitted it")
		}

		api.setPrinters([]printago.Printer{{ID: "p1", Name: "Echo", ConfirmedReady: false}})
		store.RefreshPrinters(context.Background())
		if got := storedPrinter(t, store, "p1"); got.ConfirmedReady {
			t.Fatalf("after the hold cleared p1 = %+v, want confirmedReady false", got)
		}
	})

	t.Run("connected replace", func(t *testing.T) {
		api := &snapshotClient{printers: []printago.Printer{{ID: "p1", Name: "A1", ConfirmedReady: false}}}
		store := printago.NewStore(api)
		store.Connected(context.Background())
		if err := store.ConfirmPrinterReady(context.Background(), "p1", true); err != nil {
			t.Fatalf("ConfirmPrinterReady: %v", err)
		}

		api.setPrinters([]printago.Printer{{ID: "p1", Name: "Stale", ConfirmedReady: false}})
		store.Connected(context.Background())
		if got := storedPrinter(t, store, "p1"); got.Name != "Stale" || !got.ConfirmedReady {
			t.Fatalf("after a stale snapshot p1 = %+v, want name Stale and confirmedReady true", got)
		}

		api.setPrinters([]printago.Printer{{ID: "p1", Name: "Echo", ConfirmedReady: true}})
		store.Connected(context.Background())
		api.setPrinters([]printago.Printer{{ID: "p1", Name: "Next", ConfirmedReady: false}})
		store.Connected(context.Background())
		if got := storedPrinter(t, store, "p1"); got.Name != "Next" || got.ConfirmedReady {
			t.Fatalf("after the hold cleared p1 = %+v, want name Next and confirmedReady false", got)
		}
	})

	t.Run("missing printer does not insert", func(t *testing.T) {
		api := &snapshotClient{}
		store := printago.NewStore(api)
		applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p1": {"id": "p1", "name": "A1", "confirmedReady": false}`, ""))

		if err := store.ConfirmPrinterReady(context.Background(), "missing", true); err != nil {
			t.Fatalf("ConfirmPrinterReady: %v", err)
		}
		if _, ok := store.Printers()["missing"]; ok {
			t.Fatal("missing printer was inserted")
		}
		if got := storedPrinter(t, store, "p1"); got.ConfirmedReady || got.Name != "A1" {
			t.Fatalf("p1 = %+v, want it unchanged", got)
		}
		want := []confirmPost{{id: "missing", ready: true}}
		if got := api.confirmPosts(); !reflect.DeepEqual(got, want) {
			t.Fatalf("confirm posts = %+v, want %+v", got, want)
		}
	})

	t.Run("does not hold the store lock across the patch", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		api := &snapshotClient{
			printers: []printago.Printer{{ID: "p1", Name: "A1"}},
			blockConfirmPrinterReady: func() {
				close(entered)
				<-release
			},
		}
		store := printago.NewStore(api)
		store.RefreshPrinters(context.Background())

		errc := make(chan error, 1)
		go func() {
			errc <- store.ConfirmPrinterReady(context.Background(), "p1", true)
		}()
		waitSnapshot(t, entered)

		read := make(chan error, 1)
		go func() {
			_, err := store.GetPrinters(context.Background())
			read <- err
		}()
		select {
		case err := <-read:
			if err != nil {
				t.Fatalf("GetPrinters: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("GetPrinters blocked while confirm-ready was in flight")
		}
		close(release)
		if err := <-errc; err != nil {
			t.Fatalf("ConfirmPrinterReady: %v", err)
		}
		if got := storedPrinter(t, store, "p1"); !got.ConfirmedReady {
			t.Fatalf("printer = %+v, want confirmedReady true", got)
		}
	})
}

func printerByID(t *testing.T, store *printago.Store, id string) printago.Printer {
	t.Helper()
	printers, err := store.GetPrinters(context.Background())
	if err != nil {
		t.Fatalf("GetPrinters: %v", err)
	}
	for _, printer := range printers {
		if printer.ID == id {
			return printer
		}
	}
	t.Fatalf("GetPrinters did not return %s", id)
	return printago.Printer{}
}

func TestStoreApplyOtherChangesMergeKeepsOtherFields(t *testing.T) {
	store := printago.NewStore(nil)
	applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p1": {"id": "p1", "name": "A1", "tags": ["filament_pla"]}`, ""))

	applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", "", `{
		"p1": {"name": {"old": "A1", "new": "A2"}},
		"missing": {"name": {"old": "", "new": "x"}}
	}`))

	if _, ok := store.Printers()["missing"]; ok {
		t.Fatal("missing was stored")
	}
	got := storedPrinter(t, store, "p1")
	if got.Name != "A2" || got.ID != "p1" || len(got.Tags) != 1 || got.Tags[0] != "filament_pla" {
		t.Errorf("printer = %+v, want name A2 and the stored id and tags", got)
	}
}

func TestStoreApplyOtherSetsMQTTAt(t *testing.T) {
	first := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	second := first.Add(time.Minute)

	t.Run("printer", func(t *testing.T) {
		store := printago.NewStore(nil)
		now := first
		store.SetNow(func() time.Time { return now })
		applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p1": {"id": "p1", "name": "A1"}`, ""))

		if got := store.MQTTAt("printers"); !got.Equal(first) {
			t.Fatalf("mqttAt = %s, want %s", got, first)
		}
		if got := store.MQTTAt("printer_slots"); !got.IsZero() {
			t.Fatalf("slot mqttAt = %s, want unset", got)
		}

		now = second
		applyEntity(t, store, printerTopic, entityEnvelope("DELETE", "printers", `"missing": {}`, ""))
		if got := store.MQTTAt("printers"); !got.Equal(first) {
			t.Errorf("mqttAt after deleting a missing id = %s, want %s", got, first)
		}

		applyEntity(t, store, printerTopic, entityEnvelope("DELETE", "printers", `"p1": {}`, ""))
		if _, ok := store.Printers()["p1"]; ok {
			t.Fatal("p1 is still stored")
		}
		if got := store.MQTTAt("printers"); !got.Equal(second) {
			t.Errorf("mqttAt after delete = %s, want %s", got, second)
		}
	})

	t.Run("empty part id", func(t *testing.T) {
		store := printago.NewStore(nil)
		now := first
		store.SetNow(func() time.Time { return now })
		applyEntity(t, store, assignmentTopic, entityEnvelope("INSERT", "part_material_assignments", `"a1": {"id": "a1", "partId": "part-1"}`, ""))
		if got := store.MQTTAt("part_material_assignments"); !got.Equal(first) {
			t.Fatalf("mqttAt = %s, want %s", got, first)
		}

		now = second
		applyEntity(t, store, assignmentTopic, entityEnvelope("INSERT", "part_material_assignments", `"empty": {"id": "empty", "materialId": "m1"}`, ""))
		if _, ok := store.PartMaterialAssignments()["empty"]; ok {
			t.Fatal("assignment with empty partId was stored")
		}
		if got := store.MQTTAt("part_material_assignments"); !got.Equal(first) {
			t.Errorf("mqttAt = %s, want unchanged %s", got, first)
		}
	})

	t.Run("print job", func(t *testing.T) {
		store := printago.NewStore(nil)
		store.SetNow(func() time.Time { return first })
		insertPrintJob(t, store, "job1", seededPrintJobJSON("job1"))
		if got := store.MQTTAt("print_jobs"); !got.Equal(first) {
			t.Fatalf("mqttAt = %s, want %s", got, first)
		}
	})
}

func TestStoreApplyDrop(t *testing.T) {
	const sentinel = "BODY_SENTINEL_do_not_log"
	first := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		topic   string
		payload string
		reason  string
	}{
		{
			name:    "unknown action",
			topic:   printerTopic,
			payload: entityEnvelope("PATCH", "printers", `"p1": {"name": "`+sentinel+`"}`, ""),
			reason:  "unknown action",
		},
		{
			name:    "wrong entity type",
			topic:   printerTopic,
			payload: `{"action":"UPDATE","entityType":"print_jobs","entities":{"p1":{"partName":"` + sentinel + `"}}}`,
			reason:  "entity type does not match topic",
		},
		{
			name:    "empty",
			topic:   printerTopic,
			payload: "",
			reason:  "empty payload",
		},
		{
			name:    "invalid json",
			topic:   printerTopic,
			payload: "{",
			reason:  "invalid json",
		},
		{
			name:    "print job invalid json",
			topic:   printJobTopic,
			payload: "{",
			reason:  "invalid json",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			store := printago.NewStore(nil)
			store.SetNow(func() time.Time { return first })
			if tc.topic == printJobTopic {
				insertPrintJob(t, store, "job1", seededPrintJobJSON("job1"))
			} else {
				applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p1": {"id": "p1", "name": "A1"}`, ""))
			}
			logs.reset()

			err := store.Apply(tc.topic, []byte(tc.payload))
			if err != nil {
				t.Fatalf("Apply returned %v, want nil", err)
			}
			if tc.topic == printJobTopic {
				if store.PrintJobs()["job1"].PartName != "clip" {
					t.Fatalf("job = %+v, want the previous row", store.PrintJobs()["job1"])
				}
				if got := store.MQTTAt("print_jobs"); !got.Equal(first) {
					t.Fatalf("mqttAt = %s, want unchanged %s", got, first)
				}
			} else {
				if store.Printers()["p1"].Name != "A1" {
					t.Fatalf("printer = %+v, want name A1", store.Printers()["p1"])
				}
				if got := store.MQTTAt("printers"); !got.Equal(first) {
					t.Fatalf("mqttAt = %s, want unchanged %s", got, first)
				}
			}
			body := sentinel
			if tc.payload == "{" {
				body = "{"
			}
			assertDropped(t, logs, tc.topic, tc.reason, body)
		})
	}
}

func TestStoreApplyOtherSkipsEmptyPartID(t *testing.T) {
	store := printago.NewStore(nil)
	applyEntity(t, store, assignmentTopic, entityEnvelope("INSERT", "part_material_assignments", `
		"empty": {"id": "empty", "materialId": "m1"},
		"a1": {"id": "a1", "partId": "part-1", "materialId": "m1", "priority": 2}
	`, ""))

	if _, ok := store.PartMaterialAssignments()["empty"]; ok {
		t.Fatal("assignment with empty partId was stored")
	}
	got := storedAssignment(t, store, "a1")
	if got.PartID != "part-1" || got.Priority != 2 || got.MaterialID != "m1" {
		t.Errorf("a1 = %+v, want part-1 priority 2 material m1", got)
	}
}

func TestStoreApplyOtherDeleteRemovesOnlyThatCollection(t *testing.T) {
	store := printago.NewStore(nil)
	applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"row": {"id": "row", "name": "A1"}, "keep": {"id": "keep", "name": "B"}`, ""))
	applyEntity(t, store, slotTopic, entityEnvelope("INSERT", "printer_slots", `"row": {"id": "row", "printerId": "p1"}`, ""))
	applyEntity(t, store, materialTopic, entityEnvelope("INSERT", "materials", `"row": {"id": "row", "name": "PLA"}`, ""))
	applyEntity(t, store, variantTopic, entityEnvelope("INSERT", "material_variants", `"row": {"id": "row", "name": "Magenta"}`, ""))
	applyEntity(t, store, assignmentTopic, entityEnvelope("INSERT", "part_material_assignments", `"row": {"id": "row", "partId": "part-1"}`, ""))

	applyEntity(t, store, printerTopic, entityEnvelope("DELETE", "printers", `"row": {}`, ""))

	if _, ok := store.Printers()["row"]; ok {
		t.Fatal("printer row is still stored")
	}
	if store.Printers()["keep"].Name != "B" {
		t.Fatal("printer keep was removed")
	}
	if _, ok := store.PrinterSlots()["row"]; !ok {
		t.Fatal("deleting a printer removed the slot with the same id")
	}
	if _, ok := store.Materials()["row"]; !ok || store.MaterialVariants()["row"].Name != "Magenta" {
		t.Fatal("deleting a printer removed another collection")
	}
	if _, ok := store.PartMaterialAssignments()["row"]; !ok {
		t.Fatal("deleting a printer removed a part assignment")
	}

	applyEntity(t, store, materialTopic, entityEnvelope("DELETE", "materials", "", `{"row": {}}`))

	if _, ok := store.Materials()["row"]; ok {
		t.Fatal("material row is still stored")
	}
	if _, ok := store.PrinterSlots()["row"]; !ok || store.MaterialVariants()["row"].Name != "Magenta" {
		t.Fatal("deleting a material removed another collection")
	}
	if _, ok := store.PartMaterialAssignments()["row"]; !ok {
		t.Fatal("deleting a material removed a part assignment")
	}
}

func seededStore(t *testing.T) *printago.Store {
	t.Helper()
	store := printago.NewStore(nil)
	insertPrintJob(t, store, "job1", seededPrintJobJSON("job1"))
	return store
}

func seededPrintJobJSON(id string) string {
	return fmt.Sprintf(`{
		"id": %q,
		"partName": "clip",
		"label": "a",
		"status": "pending",
		"queueOrder": 9,
		"thumbnailUri": %q,
		"buildThumbnailUri": %q,
		"materialAssignments": {"0": [{"variantId": "job-level"}]},
		"partBuild": {
			"id": "build-1",
			"materialAssignments": {"0": [{"variantId": "sku-red"}]}
		}
	}`, id, partThumb, buildThumb)
}

func insertPrintJob(t *testing.T, store *printago.Store, id, object string) {
	t.Helper()
	// Seed a complete entity. Sparse event tests use Apply directly.
	fields := map[string]json.RawMessage{
		"hidden":              json.RawMessage("false"),
		"queueOrder":          json.RawMessage("0"),
		"priority":            json.RawMessage("0"),
		"requiredPrinterTags": json.RawMessage("{}"),
		"createdAt":           json.RawMessage(`"2026-12-09T15:00:00Z"`),
	}
	if err := json.Unmarshal([]byte(object), &fields); err != nil {
		t.Fatal(err)
	}
	row, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	applyPrintJobs(t, store, fmt.Sprintf(`{
		"action": "INSERT",
		"entityType": "print_jobs",
		"storeId": "ignored",
		"entities": {%q: %s},
		"changes": {}
	}`, id, row))
}

func applyPrintJobs(t *testing.T, store *printago.Store, payload string) {
	t.Helper()
	if err := store.Apply(printJobTopic, []byte(payload)); err != nil {
		t.Fatalf("apply: %v", err)
	}
}

func applyEntity(t *testing.T, store *printago.Store, topic, payload string) {
	t.Helper()
	if err := store.Apply(topic, []byte(payload)); err != nil {
		t.Fatalf("apply: %v", err)
	}
}

func entityEnvelope(action, entityType, entities, changes string) string {
	if changes == "" {
		changes = "{}"
	}
	return fmt.Sprintf(`{"action":%q,"entityType":%q,"storeId":"ignored","entities":{%s},"changes":%s}`, action, entityType, entities, changes)
}

func storedPrinter(t *testing.T, store *printago.Store, id string) printago.Printer {
	t.Helper()
	row, ok := store.Printers()[id]
	if !ok {
		t.Fatalf("printer %s is not stored", id)
	}
	return row
}

func storedSlot(t *testing.T, store *printago.Store, id string) printago.PrinterSlot {
	t.Helper()
	row, ok := store.PrinterSlots()[id]
	if !ok {
		t.Fatalf("printer slot %s is not stored", id)
	}
	return row
}

func storedMaterial(t *testing.T, store *printago.Store, id string) printago.Material {
	t.Helper()
	row, ok := store.Materials()[id]
	if !ok {
		t.Fatalf("material %s is not stored", id)
	}
	return row
}

func storedVariant(t *testing.T, store *printago.Store, id string) printago.MaterialVariant {
	t.Helper()
	row, ok := store.MaterialVariants()[id]
	if !ok {
		t.Fatalf("material variant %s is not stored", id)
	}
	return row
}

func storedAssignment(t *testing.T, store *printago.Store, id string) printago.PartMaterialAssignment {
	t.Helper()
	row, ok := store.PartMaterialAssignments()[id]
	if !ok {
		t.Fatalf("part assignment %s is not stored", id)
	}
	return row
}

func storedPrintJob(t *testing.T, store *printago.Store, id string) printago.PrintJob {
	t.Helper()
	job, ok := store.PrintJobs()[id]
	if !ok {
		t.Fatalf("print job %s is not stored", id)
	}
	return job
}

func assertKeptPartBuild(t *testing.T, job printago.PrintJob) {
	t.Helper()
	want := &printago.PartBuild{
		ID: "build-1",
		MaterialAssignments: printago.MaterialAssignments{
			"0": {{VariantID: "sku-red"}},
		},
	}
	if !reflect.DeepEqual(job.PartBuild, want) {
		t.Errorf("partBuild = %#v, want %#v", job.PartBuild, want)
	}
}

func assertKeptThumbnails(t *testing.T, job printago.PrintJob) {
	t.Helper()
	if got := uriString(t, job.BuildThumbnailURI); got != buildThumb {
		t.Errorf("buildThumbnailUri = %q, want %q", got, buildThumb)
	}
	if got := uriString(t, job.ThumbnailURI); got != partThumb {
		t.Errorf("thumbnailUri = %q, want %q", got, partThumb)
	}
}

type logCapture struct {
	mu      sync.Mutex
	records []slog.Record
}

func captureLogs(t *testing.T) *logCapture {
	t.Helper()
	prev := slog.Default()
	logs := &logCapture{}
	slog.SetDefault(slog.New(logs))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return logs
}

func (l *logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (l *logCapture) Handle(_ context.Context, record slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, record.Clone())
	return nil
}

func (l *logCapture) WithAttrs([]slog.Attr) slog.Handler { return l }

func (l *logCapture) WithGroup(string) slog.Handler { return l }

func (l *logCapture) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = nil
}

func assertDropped(t *testing.T, logs *logCapture, topic, reason, body string) {
	t.Helper()
	logs.mu.Lock()
	defer logs.mu.Unlock()
	if len(logs.records) != 1 {
		t.Fatalf("log records = %d, want 1 drop", len(logs.records))
	}
	record := logs.records[0]
	if !strings.Contains(record.Message, "dropped") {
		t.Errorf("message = %q, want a drop", record.Message)
	}
	text := record.Message
	var gotTopic, gotReason string
	record.Attrs(func(attr slog.Attr) bool {
		text += " " + attr.Key + "=" + attr.Value.String()
		switch attr.Key {
		case "topic":
			gotTopic, _ = attr.Value.Any().(string)
		case "reason":
			gotReason, _ = attr.Value.Any().(string)
		}
		return true
	})
	if gotTopic != topic {
		t.Errorf("topic = %q, want %q", gotTopic, topic)
	}
	if gotReason != reason {
		t.Errorf("reason = %q, want %q", gotReason, reason)
	}
	if strings.Contains(text, body) {
		t.Errorf("log %q contains the body", text)
	}
}

func uriString(t *testing.T, uri *string) string {
	t.Helper()
	if uri == nil {
		t.Fatal("uri is nil")
	}
	return *uri
}

func TestStoreSnapshotReplacesCollections(t *testing.T) {
	partB := "part-b"
	partA := "part-a"
	emptyPart := ""
	client := &snapshotClient{
		printers: []printago.Printer{{ID: "p-new", Name: "A2", Tags: []string{"filament_pla"}}},
		slots:    []printago.PrinterSlot{{ID: "s-new", PrinterID: "p-new", AmsIndex: 0, SlotIndex: 1}},
		materials: []printago.Material{{
			ID: "m-new", Name: "PLA Basic", Brand: "Bambu", Type: "PLA",
		}},
		variants: []printago.MaterialVariant{{ID: "v-new", MaterialID: "m-new", Name: "Magenta"}},
		jobs: []printago.PrintJob{
			{ID: "job-b", PartID: &partB, PartName: "bee", PartBuild: &printago.PartBuild{ID: "build-b"}},
			{ID: "job-a", PartID: &partA, PartName: "ay"},
			{ID: "job-b2", PartID: &partB, PartName: "bee-2"},
			{ID: "job-empty", PartID: &emptyPart, PartName: "none"},
			{ID: "job-nil", PartName: "nil-part"},
		},
		assignments: map[string][]printago.PartMaterialAssignment{
			"part-b": {
				{ID: "a-b1", PartID: "part-b", MaterialID: "m-new"},
				{ID: "a-b2", PartID: "part-b", Priority: 2},
			},
			"part-a": {{ID: "a-a", PartID: "part-a", MaterialID: "m-new"}},
		},
	}
	now := time.Date(2026, 11, 29, 15, 4, 0, 0, time.UTC)
	appliedAt := now.Add(-time.Minute)
	current := appliedAt
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return current })
	applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p-old": {"id": "p-old", "name": "old"}`, ""))
	insertPrintJob(t, store, "job-old", seededPrintJobJSON("job-old"))
	applyEntity(t, store, assignmentTopic, entityEnvelope("INSERT", "part_material_assignments", `"a-old": {"id": "a-old", "partId": "part-old"}`, ""))
	current = now
	mqttBefore := map[string]time.Time{
		"printers":                  store.MQTTAt("printers"),
		"printer_slots":             store.MQTTAt("printer_slots"),
		"materials":                 store.MQTTAt("materials"),
		"material_variants":         store.MQTTAt("material_variants"),
		"print_jobs":                store.MQTTAt("print_jobs"),
		"part_material_assignments": store.MQTTAt("part_material_assignments"),
	}

	store.Connected(context.Background())

	assertSnapshotReadsOnly(t, client.snapshotCalls())
	assertSnapshotCallOrder(t, client.snapshotCalls(), []snapshotCall{
		{method: "GetStoreSettings"},
		{method: "GetPrinters"},
		{method: "GetPrinterSlots"},
		{method: "GetMaterials"},
		{method: "GetMaterialVariants"},
		{method: "GetPrintJobs"},
		{method: "GetActivePrintJobs"},
		{method: "GetPartMaterialAssignments", partID: "part-b"},
		{method: "GetPartMaterialAssignments", partID: "part-a"},
	})
	if _, ok := store.Printers()["p-old"]; ok {
		t.Fatal("previous printer was kept")
	}
	if got := store.Printers()["p-new"]; got.Name != "A2" || len(got.Tags) != 1 || got.Tags[0] != "filament_pla" {
		t.Errorf("printer = %+v, want the REST printer", got)
	}
	if got := store.PrinterSlots()["s-new"]; got.PrinterID != "p-new" || got.SlotIndex != 1 {
		t.Errorf("slot = %+v, want the REST slot", got)
	}
	if got := store.Materials()["m-new"]; got.Name != "PLA Basic" || got.Type != "PLA" {
		t.Errorf("material = %+v, want the REST material", got)
	}
	if got := store.MaterialVariants()["v-new"]; got.Name != "Magenta" || got.MaterialID != "m-new" {
		t.Errorf("variant = %+v, want the REST variant", got)
	}
	if _, ok := store.PrintJobs()["job-old"]; ok {
		t.Fatal("previous print job was kept")
	}
	if got := store.PrintJobs()["job-a"]; got.PartName != "ay" || got.PartBuild != nil {
		t.Errorf("job-a = %+v, want the REST job with no partBuild", got)
	}
	if store.PrintJobs()["job-b"].PartBuild == nil || store.PrintJobs()["job-b"].PartBuild.ID != "build-b" {
		t.Errorf("job-b partBuild = %+v, want build-b", store.PrintJobs()["job-b"].PartBuild)
	}
	if _, ok := store.PartMaterialAssignments()["a-old"]; ok {
		t.Fatal("previous assignment was kept")
	}
	if got := store.PartMaterialAssignments()["a-b1"]; got.PartID != "part-b" || got.MaterialID != "m-new" {
		t.Errorf("a-b1 = %+v, want part-b material m-new", got)
	}
	if got := store.PartMaterialAssignments()["a-b2"]; got.Priority != 2 {
		t.Errorf("a-b2 = %+v, want priority 2", got)
	}
	if got := store.PartMaterialAssignments()["a-a"]; got.PartID != "part-a" {
		t.Errorf("a-a = %+v, want part-a", got)
	}
	if _, ok := store.PartMaterialAssignments()["part-b"]; ok {
		t.Fatal("assignment was stored by partId")
	}
	for _, collection := range []string{"printers", "printer_slots", "materials", "material_variants", "print_jobs", "part_material_assignments"} {
		if got := store.RESTAt(collection); !got.Equal(now) {
			t.Errorf("RESTAt(%s) = %s, want %s", collection, got, now)
		}
		if got := store.MQTTAt(collection); !got.Equal(mqttBefore[collection]) {
			t.Errorf("MQTTAt(%s) = %s, want unchanged %s", collection, got, mqttBefore[collection])
		}
	}
	if got := store.PartBuildAt(); !got.Equal(now) {
		t.Errorf("partBuildAt = %s, want %s", got, now)
	}
	if store.ApplyPaused() {
		t.Fatal("apply stayed paused after the snapshot")
	}
}

func TestStoreSnapshotFailureKeepsRows(t *testing.T) {
	first := time.Date(2026, 11, 29, 15, 4, 0, 0, time.UTC)
	second := first.Add(time.Minute)
	partID := "part-1"
	client := &snapshotClient{
		printers: []printago.Printer{{ID: "p1", Name: "Old", Tags: []string{"filament_pla"}}},
		slots:    []printago.PrinterSlot{{ID: "s1", PrinterID: "p1"}},
		materials: []printago.Material{{
			ID: "m1", Name: "PLA", Brand: "Bambu", Type: "PLA",
		}},
		variants: []printago.MaterialVariant{{ID: "v1", MaterialID: "m1", Name: "Red"}},
		jobs: []printago.PrintJob{{
			ID: "job1", PartID: &partID, PartName: "clip", PartBuild: &printago.PartBuild{ID: "build-1"},
		}},
		assignments: map[string][]printago.PartMaterialAssignment{
			"part-1": {{ID: "a1", PartID: "part-1", MaterialID: "m1"}},
		},
	}
	now := first
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return now })
	store.Connected(context.Background())

	now = second
	client.mu.Lock()
	client.printers = []printago.Printer{{ID: "p-bad", Name: "Nope"}}
	client.printersErr = errors.New("printers unavailable")
	client.slots = []printago.PrinterSlot{{ID: "s2", PrinterID: "p2", SlotIndex: 3}}
	client.jobs = []printago.PrintJob{{
		ID: "job2", PartID: &partID, PartName: "hook", PartBuild: &printago.PartBuild{ID: "build-2"},
	}}
	client.calls = nil
	client.mu.Unlock()

	store.Connected(context.Background())

	assertSnapshotReadsOnly(t, client.snapshotCalls())
	if _, ok := store.Printers()["p-bad"]; ok {
		t.Fatal("failed printer read was stored")
	}
	if got := store.Printers()["p1"]; got.Name != "Old" || len(got.Tags) != 1 || got.Tags[0] != "filament_pla" {
		t.Errorf("printer = %+v, want the previous printer", got)
	}
	if got := store.RESTAt("printers"); !got.Equal(first) {
		t.Errorf("printer RESTAt = %s, want previous %s", got, first)
	}
	if _, ok := store.PrinterSlots()["s1"]; ok {
		t.Fatal("previous slot was kept after a successful read")
	}
	if got := store.PrinterSlots()["s2"]; got.PrinterID != "p2" || got.SlotIndex != 3 {
		t.Errorf("slot = %+v, want the successful REST slot", got)
	}
	if got := store.RESTAt("printer_slots"); !got.Equal(second) {
		t.Errorf("slot RESTAt = %s, want %s", got, second)
	}
	if _, ok := store.PrintJobs()["job1"]; ok {
		t.Fatal("previous print job was kept after a successful read")
	}
	if got := store.PrintJobs()["job2"]; got.PartName != "hook" || got.PartBuild == nil || got.PartBuild.ID != "build-2" {
		t.Errorf("job = %+v, want the successful REST job", got)
	}
	if got := store.RESTAt("print_jobs"); !got.Equal(second) {
		t.Errorf("print job RESTAt = %s, want %s", got, second)
	}
	if got := store.PartBuildAt(); !got.Equal(second) {
		t.Errorf("partBuildAt = %s, want %s", got, second)
	}
	if store.ApplyPaused() {
		t.Fatal("apply stayed paused after the snapshot")
	}
}

func TestStoreSnapshotPartAssignmentFailureKeepsRows(t *testing.T) {
	first := time.Date(2026, 11, 29, 15, 4, 0, 0, time.UTC)
	second := first.Add(time.Minute)
	part1 := "part-1"
	part2 := "part-2"
	client := &snapshotClient{
		printers: []printago.Printer{{ID: "p1", Name: "A1"}},
		jobs: []printago.PrintJob{
			{ID: "job1", PartID: &part1},
			{ID: "job2", PartID: &part2},
		},
		assignments: map[string][]printago.PartMaterialAssignment{
			"part-1": {{ID: "a1", PartID: "part-1", MaterialID: "m1"}},
			"part-2": {{ID: "a2", PartID: "part-2", MaterialID: "m2"}},
		},
	}
	now := first
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return now })
	store.Connected(context.Background())

	now = second
	client.mu.Lock()
	client.printers = []printago.Printer{{ID: "p2", Name: "A2"}}
	client.assignments = map[string][]printago.PartMaterialAssignment{
		"part-1": {{ID: "a-new", PartID: "part-1"}},
	}
	client.assignmentErr = map[string]error{"part-2": errors.New("part-2 unavailable")}
	client.calls = nil
	client.mu.Unlock()

	store.Connected(context.Background())

	assertSnapshotReadsOnly(t, client.snapshotCalls())
	calls := client.snapshotCalls()
	gotParts := map[string]int{}
	for _, call := range calls {
		if call.method == "GetPartMaterialAssignments" {
			gotParts[call.partID]++
		}
	}
	if gotParts["part-1"] != 1 || gotParts["part-2"] != 1 || len(gotParts) != 2 {
		t.Fatalf("part assignment calls = %+v, want part-1 and part-2 once", calls)
	}
	if _, ok := store.PartMaterialAssignments()["a-new"]; !ok {
		t.Fatal("lost successful part during partial failure")
	}
	if _, ok := store.PartMaterialAssignments()["a2"]; !ok {
		t.Fatal("previous assignment a2 was removed")
	}
	if got := store.RESTAt("part_material_assignments"); !got.Equal(first) {
		t.Errorf("assignment RESTAt = %s, want previous %s", got, first)
	}
	if got := store.Printers()["p2"]; got.Name != "A2" {
		t.Errorf("printer = %+v, want the successful REST printer", got)
	}
	if _, ok := store.Printers()["p1"]; ok {
		t.Fatal("previous printer was kept after a successful read")
	}
	if got := store.RESTAt("printers"); !got.Equal(second) {
		t.Errorf("printer RESTAt = %s, want %s", got, second)
	}
}

func TestStoreSnapshotPrintJobFailureUsesStoredPartIDs(t *testing.T) {
	now := time.Date(2026, 11, 29, 15, 4, 0, 0, time.UTC)
	appliedAt := now.Add(-time.Minute)
	current := appliedAt
	client := &snapshotClient{
		printers: []printago.Printer{{ID: "p1", Name: "A1"}},
		jobsErr:  errors.New("print jobs unavailable"),
		assignments: map[string][]printago.PartMaterialAssignment{
			"part-1": {{ID: "a1", PartID: "part-1", Priority: 4}},
			"part-2": {{ID: "a2", PartID: "part-2"}},
		},
	}
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return current })
	insertPrintJob(t, store, "job1", `{"status":"pending","id":"job1","partId":"part-1","partName":"clip","partBuild":{"id":"build-1"}}`)
	insertPrintJob(t, store, "job2", `{"status":"pending","id":"job2","partId":"part-2","partName":"hook"}`)
	insertPrintJob(t, store, "job3", `{"status":"pending","id":"job3","partId":"part-1","partName":"again"}`)
	insertPrintJob(t, store, "job-empty", `{"status":"pending","id":"job-empty","partId":"","partName":"none"}`)
	insertPrintJob(t, store, "job-nil", `{"status":"pending","id":"job-nil","partName":"nil-part"}`)
	applyEntity(t, store, assignmentTopic, entityEnvelope("INSERT", "part_material_assignments", `"a-old": {"id": "a-old", "partId": "part-1"}`, ""))
	printJobMQTT := store.MQTTAt("print_jobs")
	current = now
	client.mu.Lock()
	client.calls = nil
	client.mu.Unlock()

	store.Connected(context.Background())

	assertSnapshotReadsOnly(t, client.snapshotCalls())
	assertSnapshotCallOrder(t, client.snapshotCalls(), nil)
	gotParts := map[string]int{}
	for _, call := range client.snapshotCalls() {
		if call.method == "GetPartMaterialAssignments" {
			gotParts[call.partID]++
		}
	}
	if gotParts["part-1"] != 1 || gotParts["part-2"] != 1 || len(gotParts) != 2 {
		t.Fatalf("part assignment calls = %+v, want stored part-1 and part-2 once", client.snapshotCalls())
	}
	if store.PrintJobs()["job1"].PartName != "clip" || store.PrintJobs()["job1"].PartBuild == nil {
		t.Fatalf("job1 = %+v, want the stored job", store.PrintJobs()["job1"])
	}
	if _, ok := store.PrintJobs()["job2"]; !ok {
		t.Fatal("job2 was removed")
	}
	if got := store.RESTAt("print_jobs"); !got.IsZero() {
		t.Errorf("print job RESTAt = %s, want unset", got)
	}
	if got := store.PartBuildAt(); !got.IsZero() {
		t.Errorf("partBuildAt = %s, want unset", got)
	}
	if got := store.MQTTAt("print_jobs"); !got.Equal(printJobMQTT) {
		t.Errorf("print job mqttAt = %s, want unchanged %s", got, printJobMQTT)
	}
	if _, ok := store.PartMaterialAssignments()["a-old"]; ok {
		t.Fatal("previous assignment was kept")
	}
	if store.PartMaterialAssignments()["a1"].Priority != 4 || store.PartMaterialAssignments()["a2"].PartID != "part-2" {
		t.Fatalf("assignments = %+v, want the REST rows for the stored part ids", store.PartMaterialAssignments())
	}
	if got := store.RESTAt("part_material_assignments"); !got.Equal(now) {
		t.Errorf("assignment RESTAt = %s, want %s", got, now)
	}
	if store.Printers()["p1"].Name != "A1" {
		t.Errorf("printer = %+v, want the successful REST printer", store.Printers()["p1"])
	}
	if got := store.RESTAt("printers"); !got.Equal(now) {
		t.Errorf("printer RESTAt = %s, want %s", got, now)
	}
}

func TestStoreSnapshotEmptyPartIDsReplaceAssignments(t *testing.T) {
	now := time.Date(2026, 11, 29, 15, 4, 0, 0, time.UTC)
	client := &snapshotClient{
		jobs: []printago.PrintJob{{ID: "job1", PartName: "clip"}},
	}
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return now })
	applyEntity(t, store, assignmentTopic, entityEnvelope("INSERT", "part_material_assignments", `"a-old": {"id": "a-old", "partId": "part-1"}`, ""))

	store.Connected(context.Background())

	assertSnapshotReadsOnly(t, client.snapshotCalls())
	for _, call := range client.snapshotCalls() {
		if call.method == "GetPartMaterialAssignments" {
			t.Fatalf("assignment call %s, want none", call.partID)
		}
	}
	if len(store.PartMaterialAssignments()) != 0 {
		t.Fatalf("assignments = %+v, want none", store.PartMaterialAssignments())
	}
	if got := store.RESTAt("part_material_assignments"); !got.Equal(now) {
		t.Errorf("assignment RESTAt = %s, want %s", got, now)
	}
}

func TestStoreSnapshotGenerationChange(t *testing.T) {
	t.Run("connection lost", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		client := &snapshotClient{
			slots: []printago.PrinterSlot{{ID: "s-rest", PrinterID: "p-rest"}},
			jobs:  []printago.PrintJob{{ID: "job-rest", PartName: "rest"}},
			blockGetPrinters: func() {
				once.Do(func() {
					close(entered)
					<-release
				})
			},
			printerResults: []printerResult{{printers: []printago.Printer{{ID: "p-rest", Name: "Rest"}}}},
		}
		store := printago.NewStore(client)
		applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p-old": {"id": "p-old", "name": "Old"}`, ""))

		done := make(chan struct{})
		go func() {
			defer close(done)
			store.Connected(context.Background())
		}()
		waitSnapshot(t, entered)
		if !store.ApplyPaused() {
			t.Fatal("apply was not paused during the read")
		}

		store.ConnectionLost()
		applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p-during": {"id": "p-during", "name": "During"}`, ""))
		if store.Printers()["p-during"].Name != "During" {
			t.Fatal("apply during the paused read was hidden")
		}
		close(release)
		waitSnapshot(t, done)

		assertSnapshotReadsOnly(t, client.snapshotCalls())
		if _, ok := store.Printers()["p-rest"]; ok {
			t.Fatal("snapshot printer was stored after the generation changed")
		}
		if _, ok := store.PrinterSlots()["s-rest"]; ok || store.PrintJobs()["job-rest"].PartName == "rest" {
			t.Fatal("snapshot rows were stored after the generation changed")
		}
		if store.Printers()["p-old"].Name != "Old" || store.Printers()["p-during"].Name != "During" {
			t.Fatalf("printers = %+v, want the rows written before and during the read", store.Printers())
		}
		if got := store.RESTAt("printers"); !got.IsZero() {
			t.Errorf("printer RESTAt = %s, want unset", got)
		}
		if got := store.PartBuildAt(); !got.IsZero() {
			t.Errorf("partBuildAt = %s, want unset", got)
		}
		if !store.ApplyPaused() {
			t.Fatal("apply was unpaused after the generation changed")
		}
	})

	t.Run("second connected", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		var gate sync.Mutex
		firstRead := true
		client := &snapshotClient{
			blockGetPrinters: func() {
				gate.Lock()
				wait := firstRead
				firstRead = false
				gate.Unlock()
				if !wait {
					return
				}
				close(entered)
				<-release
			},
			printerResults: []printerResult{
				{printers: []printago.Printer{{ID: "p1", Name: "from-first"}}},
				{printers: []printago.Printer{{ID: "p1", Name: "from-second"}}},
			},
		}
		now := time.Date(2026, 11, 29, 15, 4, 0, 0, time.UTC)
		store := printago.NewStore(client)
		store.SetNow(func() time.Time { return now })

		firstDone := make(chan struct{})
		go func() {
			defer close(firstDone)
			store.Connected(context.Background())
		}()
		waitSnapshot(t, entered)

		secondDone := make(chan struct{})
		go func() {
			defer close(secondDone)
			store.Connected(context.Background())
		}()
		waitSnapshot(t, secondDone)
		if store.Printers()["p1"].Name != "from-second" {
			t.Fatalf("printer = %+v, want the later snapshot", store.Printers()["p1"])
		}
		if store.ApplyPaused() {
			t.Fatal("the later snapshot left apply paused")
		}

		close(release)
		waitSnapshot(t, firstDone)
		assertSnapshotReadsOnly(t, client.snapshotCalls())
		if store.Printers()["p1"].Name != "from-second" {
			t.Fatalf("printer = %+v, want the first snapshot discarded", store.Printers()["p1"])
		}
		if got := store.RESTAt("printers"); !got.Equal(now) {
			t.Errorf("printer RESTAt = %s, want %s", got, now)
		}
		if store.ApplyPaused() {
			t.Fatal("the discarded snapshot paused apply again")
		}
	})
}

func TestStoreSnapshotApplyWritesWhilePaused(t *testing.T) {
	store := printago.NewStore(nil)
	store.ConnectionLost()
	if !store.ApplyPaused() {
		t.Fatal("connection loss left apply running")
	}
	applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p1": {"id": "p1", "name": "A1"}`, ""))
	if store.Printers()["p1"].Name != "A1" {
		t.Fatalf("printer = %+v, want the applied row", store.Printers()["p1"])
	}
	if !store.ApplyPaused() {
		t.Fatal("apply cleared the pause")
	}
}

func TestStoreConnectedAppliesBufferAfterSnapshot(t *testing.T) {
	const idle = 50 * time.Millisecond
	buildURI := "https://cdn.example/snapshot-build.png"
	partURI := "https://cdn.example/snapshot-part.png"
	entered := make(chan struct{})
	release := make(chan struct{})
	releasedAt := make(chan time.Time, 1)
	var once sync.Once
	client := &snapshotClient{
		jobs: []printago.PrintJob{snapshotPrintJob("from-rest", "rest-label", "build-rest", buildURI, partURI)},
		blockGetPrinters: func() {
			once.Do(func() {
				close(entered)
				<-release
				releasedAt <- time.Now()
			})
		},
	}
	store := printago.NewStore(client)
	store.SetIdleWait(idle)
	calls, changed := watchOnChange(store)

	store.Enqueue(printJobTopic, []byte(printJobUpdate(`{"partName":"before","status":"pending"}`)))

	done := make(chan struct{})
	go func() {
		defer close(done)
		store.Connected(context.Background())
	}()
	waitSnapshot(t, entered)
	store.Enqueue(printJobTopic, []byte(`{
		"action": "UPDATE",
		"entityType": "print_jobs",
		"entities": {},
		"changes": {"job1": {"label": {"old": "rest-label", "new": "from-during"}}}
	}`))
	if _, ok := store.PrintJobs()["job1"]; ok {
		t.Fatal("queued print job was visible during the snapshot read")
	}
	assertNoOnChange(t, changed, 3*idle)
	if got := calls(); got != 0 {
		t.Fatalf("OnChange calls = %d while apply was paused, want 0", got)
	}

	close(release)
	started := <-releasedAt
	waitFor(t, changed, "OnChange")
	waitFor(t, done, "Connected to finish")
	if got := time.Since(started); got < idle-15*time.Millisecond {
		t.Fatalf("OnChange after %s, want the idle wait of %s", got, idle)
	}
	if got := calls(); got != 1 {
		t.Fatalf("OnChange calls = %d, want 1 for the burst", got)
	}
	assertNoOnChange(t, changed, 2*idle)
	if got := calls(); got != 1 {
		t.Fatalf("OnChange calls = %d after the burst, want 1", got)
	}

	job := storedPrintJob(t, store, "job1")
	if job.PartName != "before" || job.Status != "pending" || job.Label != "from-during" {
		t.Fatalf("job = partName %q status %q label %q, want before, pending, from-during", job.PartName, job.Status, job.Label)
	}
	assertSnapshotFieldsKept(t, job, "build-rest", buildURI, partURI)
	assertNoTelemetryFetch(t, client)
}

func TestStoreConnectedEmptyBufferCallsOnChange(t *testing.T) {
	const idle = 50 * time.Millisecond
	entered := make(chan struct{})
	release := make(chan struct{})
	client := &snapshotClient{
		jobs:             []printago.PrintJob{{ID: "job1", PartName: "from-rest"}},
		activeJobs:       []printago.PrintJob{{ID: "job-printing", Status: "printing", QueueOrder: 1}},
		blockGetPrinters: blockFirstCall(entered, release),
	}
	store := printago.NewStore(client)
	store.SetIdleWait(idle)
	calls, changed := watchOnChange(store)

	done := make(chan struct{})
	go func() {
		defer close(done)
		store.Connected(context.Background())
	}()
	waitSnapshot(t, entered)
	assertNoOnChange(t, changed, 3*idle)
	if got := calls(); got != 0 {
		t.Fatalf("OnChange calls = %d while apply was paused, want 0", got)
	}

	close(release)
	waitSnapshot(t, done)
	if got := calls(); got != 1 {
		t.Fatalf("OnChange calls = %d, want 1 when the buffer is empty", got)
	}
	waitFor(t, changed, "OnChange")
	assertNoOnChange(t, changed, 2*idle)
	if got := calls(); got != 1 {
		t.Fatalf("OnChange calls = %d after Connected, want 1", got)
	}
	if store.ApplyPaused() {
		t.Fatal("Connected left apply paused")
	}
	if store.PrintJobs()["job1"].PartName != "from-rest" {
		t.Fatalf("job = %+v, want the snapshot", store.PrintJobs()["job1"])
	}
	assertNoTelemetryFetch(t, client)
	if active := activeByID(t, store); active["job-printing"].Status != "printing" {
		t.Fatalf("active jobs = %+v, want the printing row", active)
	}
}

func TestStoreConnectedGenerationMismatchSkipsOnChange(t *testing.T) {
	const idle = 50 * time.Millisecond
	entered := make(chan struct{})
	release := make(chan struct{})
	client := &snapshotClient{
		jobs:             []printago.PrintJob{{ID: "job-rest", PartName: "rest"}},
		printers:         []printago.Printer{{ID: "p-rest", Name: "Rest"}},
		blockGetPrinters: blockFirstCall(entered, release),
	}
	store := printago.NewStore(client)
	store.SetIdleWait(idle)
	calls, changed := watchOnChange(store)

	done := make(chan struct{})
	go func() {
		defer close(done)
		store.Connected(context.Background())
	}()
	waitSnapshot(t, entered)
	store.ConnectionLost()
	close(release)
	waitSnapshot(t, done)
	assertNoOnChange(t, changed, 3*idle)
	if got := calls(); got != 0 {
		t.Fatalf("OnChange calls = %d, want 0 after the generation changed", got)
	}
	if _, ok := store.Printers()["p-rest"]; ok || store.PrintJobs()["job-rest"].PartName == "rest" {
		t.Fatal("snapshot rows were stored after the generation changed")
	}
	if !store.ApplyPaused() {
		t.Fatal("apply was unpaused after the generation changed")
	}
	assertNoTelemetryFetch(t, client)
}

func TestStoreRefreshStartedBeforeConnectedDoesNotWrite(t *testing.T) {
	jobsDown := errors.New("jobs down")
	printersDown := errors.New("printers down")
	partID := "part-1"

	tests := []struct {
		name    string
		prime   func(*snapshotClient)
		seed    func(*testing.T, *printago.Store)
		block   func(*snapshotClient, func())
		refresh func(*printago.Store)
		snap    func(*snapshotClient)
		assert  func(*testing.T, *printago.Store, time.Time)
	}{
		{
			name: "print jobs",
			prime: func(c *snapshotClient) {
				c.jobs = []printago.PrintJob{{ID: "job-refresh", PartName: "refresh"}}
			},
			block:   func(c *snapshotClient, fn func()) { c.blockGetPrintJobs = fn },
			refresh: func(store *printago.Store) { store.RefreshPrintJobs(context.Background()) },
			snap: func(c *snapshotClient) {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.jobs = []printago.PrintJob{{ID: "job-snap", PartName: "snap"}}
			},
			assert: func(t *testing.T, store *printago.Store, at time.Time) {
				t.Helper()
				if _, ok := store.PrintJobs()["job-refresh"]; ok {
					t.Fatal("refresh job replaced the snapshot")
				}
				if store.PrintJobs()["job-snap"].PartName != "snap" {
					t.Fatalf("job = %+v, want the snapshot", store.PrintJobs()["job-snap"])
				}
				assertSnapshotClock(t, store, "print_jobs", at)
				if got := store.PartBuildAt(); !got.Equal(at) {
					t.Errorf("partBuildAt = %s, want snapshot %s", got, at)
				}
			},
		},
		{
			name: "print jobs keep the snapshot load error",
			prime: func(c *snapshotClient) {
				c.jobs = []printago.PrintJob{{ID: "job-refresh", PartName: "refresh"}}
			},
			block:   func(c *snapshotClient, fn func()) { c.blockGetPrintJobs = fn },
			refresh: func(store *printago.Store) { store.RefreshPrintJobs(context.Background()) },
			snap: func(c *snapshotClient) {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.jobs = nil
				c.jobsErr = jobsDown
			},
			assert: func(t *testing.T, store *printago.Store, _ time.Time) {
				t.Helper()
				_, err := store.GetPrintJobs(context.Background())
				if err != jobsDown {
					t.Fatalf("GetPrintJobs error = %v, want %v", err, jobsDown)
				}
				if _, ok := store.PrintJobs()["job-refresh"]; ok {
					t.Fatal("refresh job was stored")
				}
				if got := store.RESTAt("print_jobs"); !got.IsZero() {
					t.Errorf("RESTAt(print_jobs) = %s, want unset", got)
				}
				if got := store.PartBuildAt(); !got.IsZero() {
					t.Errorf("partBuildAt = %s, want unset", got)
				}
			},
		},
		{
			name: "printers",
			prime: func(c *snapshotClient) {
				c.printers = []printago.Printer{{ID: "p-refresh", Name: "refresh"}}
			},
			block:   func(c *snapshotClient, fn func()) { c.blockGetPrinters = fn },
			refresh: func(store *printago.Store) { store.RefreshPrinters(context.Background()) },
			snap: func(c *snapshotClient) {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.printers = []printago.Printer{{ID: "p-snap", Name: "snap"}}
			},
			assert: func(t *testing.T, store *printago.Store, at time.Time) {
				t.Helper()
				if _, ok := store.Printers()["p-refresh"]; ok {
					t.Fatal("refresh printer replaced the snapshot")
				}
				if store.Printers()["p-snap"].Name != "snap" {
					t.Fatalf("printer = %+v, want the snapshot", store.Printers()["p-snap"])
				}
				assertSnapshotClock(t, store, "printers", at)
			},
		},
		{
			name: "printers keep the snapshot load error",
			prime: func(c *snapshotClient) {
				c.printers = []printago.Printer{{ID: "p-refresh", Name: "refresh"}}
			},
			block:   func(c *snapshotClient, fn func()) { c.blockGetPrinters = fn },
			refresh: func(store *printago.Store) { store.RefreshPrinters(context.Background()) },
			snap: func(c *snapshotClient) {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.printers = nil
				c.printersErr = printersDown
			},
			assert: func(t *testing.T, store *printago.Store, _ time.Time) {
				t.Helper()
				_, err := store.GetPrinters(context.Background())
				if err != printersDown {
					t.Fatalf("GetPrinters error = %v, want %v", err, printersDown)
				}
				if _, ok := store.Printers()["p-refresh"]; ok {
					t.Fatal("refresh printer was stored")
				}
				if got := store.RESTAt("printers"); !got.IsZero() {
					t.Errorf("RESTAt(printers) = %s, want unset", got)
				}
			},
		},
		{
			name: "printer slots",
			prime: func(c *snapshotClient) {
				c.slots = []printago.PrinterSlot{{ID: "s-refresh", PrinterID: "p-refresh"}}
			},
			block:   func(c *snapshotClient, fn func()) { c.blockGetPrinterSlots = fn },
			refresh: func(store *printago.Store) { store.RefreshPrinterSlots(context.Background()) },
			snap: func(c *snapshotClient) {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.slots = []printago.PrinterSlot{{ID: "s-snap", PrinterID: "p-snap"}}
			},
			assert: func(t *testing.T, store *printago.Store, at time.Time) {
				t.Helper()
				if _, ok := store.PrinterSlots()["s-refresh"]; ok {
					t.Fatal("refresh slot replaced the snapshot")
				}
				if store.PrinterSlots()["s-snap"].PrinterID != "p-snap" {
					t.Fatalf("slot = %+v, want the snapshot", store.PrinterSlots()["s-snap"])
				}
				assertSnapshotClock(t, store, "printer_slots", at)
			},
		},
		{
			name: "materials",
			prime: func(c *snapshotClient) {
				c.materials = []printago.Material{{ID: "m-refresh", Name: "refresh"}}
			},
			block:   func(c *snapshotClient, fn func()) { c.blockGetMaterials = fn },
			refresh: func(store *printago.Store) { store.RefreshMaterials(context.Background()) },
			snap: func(c *snapshotClient) {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.materials = []printago.Material{{ID: "m-snap", Name: "snap"}}
			},
			assert: func(t *testing.T, store *printago.Store, at time.Time) {
				t.Helper()
				if _, ok := store.Materials()["m-refresh"]; ok {
					t.Fatal("refresh material replaced the snapshot")
				}
				if store.Materials()["m-snap"].Name != "snap" {
					t.Fatalf("material = %+v, want the snapshot", store.Materials()["m-snap"])
				}
				assertSnapshotClock(t, store, "materials", at)
			},
		},
		{
			name: "material variants",
			prime: func(c *snapshotClient) {
				c.variants = []printago.MaterialVariant{{ID: "v-refresh", Name: "refresh"}}
			},
			block:   func(c *snapshotClient, fn func()) { c.blockGetMaterialVariants = fn },
			refresh: func(store *printago.Store) { store.RefreshMaterialVariants(context.Background()) },
			snap: func(c *snapshotClient) {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.variants = []printago.MaterialVariant{{ID: "v-snap", Name: "snap"}}
			},
			assert: func(t *testing.T, store *printago.Store, at time.Time) {
				t.Helper()
				if _, ok := store.MaterialVariants()["v-refresh"]; ok {
					t.Fatal("refresh variant replaced the snapshot")
				}
				if store.MaterialVariants()["v-snap"].Name != "snap" {
					t.Fatalf("variant = %+v, want the snapshot", store.MaterialVariants()["v-snap"])
				}
				assertSnapshotClock(t, store, "material_variants", at)
			},
		},
		{
			name: "part assignments",
			prime: func(c *snapshotClient) {
				c.jobs = []printago.PrintJob{{ID: "job1", PartID: &partID, PartName: "snap"}}
				c.assignments = map[string][]printago.PartMaterialAssignment{
					"part-1": {{ID: "a-refresh", PartID: "part-1", MaterialID: "m-refresh"}},
				}
			},
			seed: func(t *testing.T, store *printago.Store) {
				insertPrintJob(t, store, "job1", `{"status":"pending","id":"job1","partId":"part-1","partName":"old"}`)
			},
			block:   func(c *snapshotClient, fn func()) { c.blockGetAssignments = fn },
			refresh: func(store *printago.Store) { store.RefreshPartAssignments(context.Background()) },
			snap: func(c *snapshotClient) {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.assignments = map[string][]printago.PartMaterialAssignment{
					"part-1": {{ID: "a-snap", PartID: "part-1", MaterialID: "m-snap"}},
				}
			},
			assert: func(t *testing.T, store *printago.Store, at time.Time) {
				t.Helper()
				if _, ok := store.PartMaterialAssignments()["a-refresh"]; ok {
					t.Fatal("refresh assignment replaced the snapshot")
				}
				if store.PartMaterialAssignments()["a-snap"].MaterialID != "m-snap" {
					t.Fatalf("assignment = %+v, want the snapshot", store.PartMaterialAssignments()["a-snap"])
				}
				assertSnapshotClock(t, store, "part_material_assignments", at)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := &snapshotClient{}
			tc.prime(client)
			store, now, calls := newStaleRefreshStore(t, client)
			if tc.seed != nil {
				tc.seed(t, store)
			}
			entered := make(chan struct{})
			release := make(chan struct{})
			tc.block(client, blockFirstCall(entered, release))
			done := startRefresh(t, entered, func() { tc.refresh(store) })
			snapshotAt := time.Date(2026, 11, 29, 18, 1, 0, 0, time.UTC)
			*now = snapshotAt
			tc.snap(client)
			store.Connected(context.Background())
			after := calls()
			*now = snapshotAt.Add(time.Minute)
			close(release)
			waitSnapshot(t, done)
			if got := calls(); got != after {
				t.Fatalf("OnChange calls = %d, want %d with none from the refresh", got, after)
			}
			tc.assert(t, store, snapshotAt)
		})
	}
}

func TestStoreRefreshStartedBeforeSnapshotCommitDoesNotWrite(t *testing.T) {
	t.Run("print jobs", func(t *testing.T) {
		connectedEntered := make(chan struct{})
		refreshEntered := make(chan struct{})
		releaseConnected := make(chan struct{})
		releaseRefresh := make(chan struct{})
		client := &snapshotClient{
			jobs:              []printago.PrintJob{{ID: "job-refresh", PartName: "refresh"}},
			blockGetPrinters:  blockFirstCall(connectedEntered, releaseConnected),
			blockGetPrintJobs: blockFirstCall(refreshEntered, releaseRefresh),
		}
		store, now, calls := newStaleRefreshStore(t, client)

		connectedDone := make(chan struct{})
		go func() {
			defer close(connectedDone)
			store.Connected(context.Background())
		}()
		waitSnapshot(t, connectedEntered)

		refreshDone := startRefresh(t, refreshEntered, func() { store.RefreshPrintJobs(context.Background()) })
		client.mu.Lock()
		client.jobs = []printago.PrintJob{{ID: "job-snap", PartName: "snap"}}
		client.mu.Unlock()
		snapshotAt := time.Date(2026, 11, 29, 18, 1, 0, 0, time.UTC)
		*now = snapshotAt
		close(releaseConnected)
		waitSnapshot(t, connectedDone)
		after := calls()
		*now = snapshotAt.Add(time.Minute)
		close(releaseRefresh)
		waitSnapshot(t, refreshDone)

		if got := calls(); got != after {
			t.Fatalf("OnChange calls = %d, want %d with none from the refresh", got, after)
		}
		if _, ok := store.PrintJobs()["job-refresh"]; ok {
			t.Fatal("refresh job replaced the snapshot")
		}
		if store.PrintJobs()["job-snap"].PartName != "snap" {
			t.Fatalf("job = %+v, want the snapshot", store.PrintJobs()["job-snap"])
		}
		assertSnapshotClock(t, store, "print_jobs", snapshotAt)
		if got := store.PartBuildAt(); !got.Equal(snapshotAt) {
			t.Errorf("partBuildAt = %s, want snapshot %s", got, snapshotAt)
		}
	})

	t.Run("printers", func(t *testing.T) {
		connectedEntered := make(chan struct{})
		refreshEntered := make(chan struct{})
		releaseConnected := make(chan struct{})
		releaseRefresh := make(chan struct{})
		var calls atomic.Int32
		client := &snapshotClient{
			printers: []printago.Printer{{ID: "p-snap", Name: "snap"}},
			blockGetPrinters: func() {
				switch calls.Add(1) {
				case 1:
					close(connectedEntered)
					<-releaseConnected
				case 2:
					close(refreshEntered)
					<-releaseRefresh
				}
			},
		}
		store, now, onChange := newStaleRefreshStore(t, client)

		connectedDone := make(chan struct{})
		go func() {
			defer close(connectedDone)
			store.Connected(context.Background())
		}()
		waitSnapshot(t, connectedEntered)
		client.mu.Lock()
		client.printers = []printago.Printer{{ID: "p-refresh", Name: "refresh"}}
		client.mu.Unlock()
		refreshDone := startRefresh(t, refreshEntered, func() { store.RefreshPrinters(context.Background()) })
		snapshotAt := time.Date(2026, 11, 29, 18, 1, 0, 0, time.UTC)
		*now = snapshotAt
		close(releaseConnected)
		waitSnapshot(t, connectedDone)
		after := onChange()
		*now = snapshotAt.Add(time.Minute)
		close(releaseRefresh)
		waitSnapshot(t, refreshDone)

		if got := onChange(); got != after {
			t.Fatalf("OnChange calls = %d, want %d with none from the refresh", got, after)
		}
		if _, ok := store.Printers()["p-refresh"]; ok {
			t.Fatal("refresh printer replaced the snapshot")
		}
		if store.Printers()["p-snap"].Name != "snap" {
			t.Fatalf("printer = %+v, want the snapshot", store.Printers()["p-snap"])
		}
		assertSnapshotClock(t, store, "printers", snapshotAt)
	})

	t.Run("part assignments", func(t *testing.T) {
		partID := "part-1"
		connectedEntered := make(chan struct{})
		refreshEntered := make(chan struct{})
		releaseConnected := make(chan struct{})
		releaseRefresh := make(chan struct{})
		client := &snapshotClient{
			jobs: []printago.PrintJob{{ID: "job1", PartID: &partID, PartName: "snap"}},
			assignments: map[string][]printago.PartMaterialAssignment{
				"part-1": {{ID: "a-refresh", PartID: "part-1", MaterialID: "m-refresh"}},
			},
			blockGetPrinters:    blockFirstCall(connectedEntered, releaseConnected),
			blockGetAssignments: blockFirstCall(refreshEntered, releaseRefresh),
		}
		store, now, calls := newStaleRefreshStore(t, client)
		insertPrintJob(t, store, "job1", `{"status":"pending","id":"job1","partId":"part-1","partName":"old"}`)

		connectedDone := make(chan struct{})
		go func() {
			defer close(connectedDone)
			store.Connected(context.Background())
		}()
		waitSnapshot(t, connectedEntered)
		refreshDone := startRefresh(t, refreshEntered, func() { store.RefreshPartAssignments(context.Background()) })
		client.mu.Lock()
		client.assignments = map[string][]printago.PartMaterialAssignment{
			"part-1": {{ID: "a-snap", PartID: "part-1", MaterialID: "m-snap"}},
		}
		client.mu.Unlock()
		snapshotAt := time.Date(2026, 11, 29, 18, 1, 0, 0, time.UTC)
		*now = snapshotAt
		close(releaseConnected)
		waitSnapshot(t, connectedDone)
		after := calls()
		*now = snapshotAt.Add(time.Minute)
		close(releaseRefresh)
		waitSnapshot(t, refreshDone)

		if got := calls(); got != after {
			t.Fatalf("OnChange calls = %d, want %d with none from the refresh", got, after)
		}
		if _, ok := store.PartMaterialAssignments()["a-refresh"]; ok {
			t.Fatal("refresh assignment replaced the snapshot")
		}
		if store.PartMaterialAssignments()["a-snap"].MaterialID != "m-snap" {
			t.Fatalf("assignment = %+v, want the snapshot", store.PartMaterialAssignments()["a-snap"])
		}
		assertSnapshotClock(t, store, "part_material_assignments", snapshotAt)
	})
}

func TestLostSnapshotDiscardsBufferedMessages(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	store := printago.NewStore(&snapshotClient{blockGetPrinters: blockFirstCall(entered, release)})
	_, changed := watchOnChange(store)
	done := make(chan struct{})
	go func() { defer close(done); store.Connected(t.Context()) }()
	waitSnapshot(t, entered)
	store.Enqueue(printJobTopic, []byte(printJobUpdate(`{"partName":"obsolete","status":"queued"}`)))
	store.ConnectionLost()
	close(release)
	waitSnapshot(t, done)
	store.Connected(t.Context())
	waitFor(t, changed, "recovery")
	if _, found := store.PrintJobs()["job1"]; found {
		t.Fatal("old snapshot buffer replayed after reconnect")
	}
}

func TestStoreConnectionLost(t *testing.T) {
	const idle = 50 * time.Millisecond
	firstBuild := "https://cdn.example/first-build.png"
	firstPart := "https://cdn.example/first-part.png"
	secondBuild := "https://cdn.example/second-build.png"
	secondPart := "https://cdn.example/second-part.png"
	client := &snapshotClient{
		jobs: []printago.PrintJob{snapshotPrintJob("from-rest", "rest-label", "build-1", firstBuild, firstPart)},
	}
	store := printago.NewStore(client)
	store.SetIdleWait(idle)
	store.Connected(context.Background())
	if store.ApplyPaused() {
		t.Fatal("Connected left apply paused")
	}

	store.ConnectionLost()
	if !store.ApplyPaused() {
		t.Fatal("connection loss left apply running")
	}
	calls, changed := watchOnChange(store)
	store.Enqueue(printJobTopic, []byte(printJobUpdate(`{"partName":"after-loss"}`)))
	job := storedPrintJob(t, store, "job1")
	if job.PartName != "from-rest" {
		t.Fatalf("partName = %q, want the snapshot until the next Connected finishes", job.PartName)
	}
	assertNoOnChange(t, changed, 3*idle)
	if got := calls(); got != 0 {
		t.Fatalf("OnChange calls = %d while apply was paused, want 0", got)
	}
	if got := storedPrintJob(t, store, "job1").PartName; got != "from-rest" {
		t.Fatalf("partName = %q after waiting, want the snapshot while apply is paused", got)
	}

	client.jobs = []printago.PrintJob{snapshotPrintJob("from-second", "second-label", "build-2", secondBuild, secondPart)}
	started := time.Now()
	store.Connected(context.Background())
	waitFor(t, changed, "OnChange")
	if got := time.Since(started); got < idle-15*time.Millisecond {
		t.Fatalf("OnChange after %s, want the idle wait of %s", got, idle)
	}
	if got := calls(); got != 1 {
		t.Fatalf("OnChange calls = %d, want 1", got)
	}
	if store.ApplyPaused() {
		t.Fatal("Connected left apply paused")
	}
	job = storedPrintJob(t, store, "job1")
	if job.PartName != "after-loss" {
		t.Fatalf("partName = %q, want the buffered field", job.PartName)
	}
	if job.Label != "second-label" {
		t.Errorf("label = %q, want the snapshot label", job.Label)
	}
	assertSnapshotFieldsKept(t, job, "build-2", secondBuild, secondPart)
}

// failIfCalled panics if a store read calls the inner client.
type failIfCalled struct {
	printago.ClientInterface
}

func TestStoreGetActivePrintJobs(t *testing.T) {
	store := printago.NewStore(failIfCalled{})
	_, err := store.GetActivePrintJobs(context.Background())
	assertNotLoaded(t, err, "active print jobs not loaded")
}

// A store that has never received an active job, and has never been filled by
// an active REST refresh, still returns "active print jobs not loaded".
// GetActivePrintJobs does not call the inner client. Once MQTT upserts an
// active status, those rows are visible without that refresh.
func TestStoreActivePrintJobsFromMQTT(t *testing.T) {
	client := &snapshotClient{}
	store := printago.NewStore(client)
	ctx := context.Background()

	_, err := store.GetActivePrintJobs(ctx)
	assertNotLoaded(t, err, "active print jobs not loaded")
	if sawCall(client, "GetActivePrintJobs") {
		t.Fatal("GetActivePrintJobs called the inner client")
	}

	insertPrintJob(t, store, "b", jobObject("b", "beta", "printing", 2))
	insertPrintJob(t, store, "a", jobObject("a", "alpha", "printing", 2))
	insertPrintJob(t, store, "c", jobObject("c", "gamma", "paused", 1))

	got, err := store.GetActivePrintJobs(ctx)
	if err != nil {
		t.Fatalf("GetActivePrintJobs: %v", err)
	}
	if ids := printJobIDs(got); !reflect.DeepEqual(ids, []string{"c", "a", "b"}) {
		t.Fatalf("ids = %v, want c, a, b by queueOrder then id", ids)
	}
	if storedHas(store, "b") {
		t.Fatal("non-pending job in queue")
	}
	if sawCall(client, "GetActivePrintJobs") {
		t.Fatal("GetActivePrintJobs called the inner client")
	}

	got[0].PartName = "mutated"
	*got[0].AssignedPrinterID = "mutated"
	got[0].PartBuild.ID = "mutated-build"
	again, err := store.GetActivePrintJobs(ctx)
	if err != nil {
		t.Fatalf("GetActivePrintJobs: %v", err)
	}
	if again[0].PartName != "gamma" || again[0].AssignedPrinterID == nil || *again[0].AssignedPrinterID != "printer-1" {
		t.Fatalf("stored active job = partName %q printer %v, want gamma and printer-1", again[0].PartName, again[0].AssignedPrinterID)
	}
	if again[0].PartBuild == nil || again[0].PartBuild.ID != "build-1" {
		t.Fatalf("partBuild = %#v, want build-1", again[0].PartBuild)
	}
}

func TestStoreActivePrintJobsStayOutOfPending(t *testing.T) {
	client := &snapshotClient{
		jobs: []printago.PrintJob{{
			ID: "pending-1", PartName: "queue", Status: "pending", QueueOrder: 1,
		}},
	}
	store := printago.NewStore(client)
	ctx := context.Background()
	store.Connected(ctx)

	insertPrintJob(t, store, "active-1", jobObject("active-1", "plate", "printing", 5))

	pending, err := store.GetPrintJobs(ctx)
	if err != nil {
		t.Fatalf("GetPrintJobs: %v", err)
	}
	if ids := printJobIDs(pending); !reflect.DeepEqual(ids, []string{"pending-1"}) {
		t.Fatalf("ids before refresh = %v, want pending-1 only", ids)
	}
	if pending[0].PartName != "queue" {
		t.Fatalf("pending-1 partName = %q, want queue", pending[0].PartName)
	}

	store.RefreshPrintJobs(ctx)
	pending, err = store.GetPrintJobs(ctx)
	if err != nil {
		t.Fatalf("GetPrintJobs: %v", err)
	}
	if ids := printJobIDs(pending); !reflect.DeepEqual(ids, []string{"pending-1"}) {
		t.Fatalf("ids = %v, want only pending-1", ids)
	}
	active := activeByID(t, store)
	job, ok := active["active-1"]
	if !ok || job.PartName != "plate" || job.Status != "printing" {
		t.Fatalf("active jobs = %+v, want active-1 plate printing", active)
	}

	applyPrintJobs(t, store, `{
		"action": "UPDATE",
		"entityType": "print_jobs",
		"entities": {},
		"changes": {"active-1": {"label": {"old": "seed", "new": "renamed"}}}
	}`)
	active = activeByID(t, store)
	job = active["active-1"]
	if job.Label != "renamed" || job.PartName != "plate" || job.Status != "printing" {
		t.Fatalf("active-1 = label %q partName %q status %q, want renamed, plate, printing", job.Label, job.PartName, job.Status)
	}
	if _, ok := store.PrintJobs()["active-1"]; ok {
		t.Fatal("active-1 returned to the pending map")
	}
}

func TestStoreActivePrintJobsStatusMembership(t *testing.T) {
	t.Run("active statuses upsert", func(t *testing.T) {
		store := printago.NewStore(&snapshotClient{})
		for i, status := range []string{"printing", "paused", "sending-to-printer", "failed"} {
			id := fmt.Sprintf("job-%d", i)
			insertPrintJob(t, store, id, jobObject(id, status, status, i))
		}
		active := activeByID(t, store)
		if len(active) != 4 {
			t.Fatalf("active jobs = %d, want 4", len(active))
		}
		for i, status := range []string{"printing", "paused", "sending-to-printer", "failed"} {
			id := fmt.Sprintf("job-%d", i)
			job, ok := active[id]
			if !ok || job.Status != status {
				t.Fatalf("active %s = %+v, want status %s", id, job, status)
			}
			if storedHas(store, id) {
				t.Fatal("non-pending job in queue")
			}
		}
	})

	t.Run("other status removes", func(t *testing.T) {
		store := printago.NewStore(&snapshotClient{})
		insertPrintJob(t, store, "job1", jobObject("job1", "clip", "printing", 1))
		insertPrintJob(t, store, "keep", jobObject("keep", "other", "paused", 2))
		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job1": {"id": "job1", "partName": "clip", "status": "completed", "queueOrder": 1}}
		}`)
		active := activeByID(t, store)
		if _, ok := active["job1"]; ok {
			t.Fatal("completed job stayed active")
		}
		if _, ok := active["keep"]; !ok {
			t.Fatal("paused job was removed")
		}
		if storedHas(store, "job1") {
			t.Fatal("non-pending job in queue")
		}
	})

	t.Run("pending changes remove", func(t *testing.T) {
		store := printago.NewStore(&snapshotClient{})
		insertPrintJob(t, store, "job1", jobObject("job1", "clip", "printing", 1))
		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {},
			"changes": {"job1": {"status": {"old": "printing", "new": "pending"}}}
		}`)
		active, err := store.GetActivePrintJobs(context.Background())
		if err != nil {
			t.Fatalf("GetActivePrintJobs: %v, want an empty map after the status left the active set", err)
		}
		if len(active) != 0 {
			t.Fatalf("active jobs = %+v, want none", active)
		}
		if got := storedPrintJob(t, store, "job1"); got.Status != "pending" {
			t.Fatalf("pending status = %q, want pending", got.Status)
		}
	})

	t.Run("printing changes upsert", func(t *testing.T) {
		store := seededStore(t)
		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {},
			"changes": {"job1": {"status": {"old": "pending", "new": "printing"}}}
		}`)
		active := activeByID(t, store)
		job, ok := active["job1"]
		if !ok || job.Status != "printing" || job.PartName != "clip" {
			t.Fatalf("active job = %+v, want job1 clip printing", job)
		}
		assertKeptPartBuild(t, job)
		assertKeptThumbnails(t, job)
		if storedHas(store, "job1") {
			t.Fatal("non-pending job in queue")
		}
	})

	t.Run("entity omits status", func(t *testing.T) {
		store := printago.NewStore(&snapshotClient{})
		insertPrintJob(t, store, "job1", jobObject("job1", "clip", "printing", 1))
		insertPrintJob(t, store, "pending-only", jobObject("pending-only", "queue", "pending", 2))
		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job1": {"id": "job1", "partName": "hook"}}
		}`)
		active := activeByID(t, store)
		job, ok := active["job1"]
		if !ok || job.PartName != "hook" || job.Status != "printing" {
			t.Fatalf("active job = %+v, want hook and printing", job)
		}
		if _, ok := active["pending-only"]; ok {
			t.Fatal("pending-only became active")
		}
		if storedHas(store, "job1") {
			t.Fatal("non-pending job in queue")
		}
	})

	t.Run("changes omit status", func(t *testing.T) {
		store := printago.NewStore(&snapshotClient{})
		insertPrintJob(t, store, "job-active", jobObject("job-active", "active-name", "printing", 1))
		insertPrintJob(t, store, "job-pending", jobObject("job-pending", "pending-name", "pending", 2))
		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {},
			"changes": {
				"job-active": {"label": {"old": "seed", "new": "renamed"}},
				"job-pending": {"label": {"old": "seed", "new": "renamed"}},
				"job-missing": {"label": {"old": "", "new": "x"}}
			}
		}`)
		active := activeByID(t, store)
		job, ok := active["job-active"]
		if !ok || job.Label != "renamed" || job.PartName != "active-name" || job.Status != "printing" {
			t.Fatalf("active job = %+v, want renamed active-name printing", job)
		}
		assertKeptPartBuild(t, job)
		if _, ok := active["job-pending"]; ok {
			t.Fatal("pending-only job became active")
		}
		if _, ok := active["job-missing"]; ok || storedHas(store, "job-missing") {
			t.Fatal("job-missing was stored")
		}
		if got := storedPrintJob(t, store, "job-pending"); got.Label != "renamed" || got.PartName != "pending-name" {
			t.Fatalf("pending job = label %q partName %q, want renamed and pending-name", got.Label, got.PartName)
		}
	})

	t.Run("absent preview keys keep active values", func(t *testing.T) {
		partURI := partThumb
		buildURI := buildThumb
		printerID := "printer-1"
		client := &snapshotClient{
			jobs: []printago.PrintJob{{
				ID: "job1", PartName: "rest-name", Label: "rest-label", Status: "pending", QueueOrder: 3,
			}},
			activeJobs: []printago.PrintJob{{
				ID:                "job1",
				PartName:          "mqtt-name",
				Label:             "seed",
				Status:            "printing",
				QueueOrder:        8,
				AssignedPrinterID: &printerID,
				ThumbnailURI:      &partURI,
				BuildThumbnailURI: &buildURI,
				PartBuild: &printago.PartBuild{
					ID: "build-1",
					MaterialAssignments: printago.MaterialAssignments{
						"0": {{VariantID: "sku-red"}},
					},
				},
			}},
		}
		store := printago.NewStore(client)
		store.Connected(context.Background())

		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job1": {"id": "job1", "status": "printing", "partName": "hook"}}
		}`)
		active := activeByID(t, store)
		job := active["job1"]
		if job.PartName != "hook" || job.Status != "printing" {
			t.Fatalf("active job = partName %q status %q, want hook and printing", job.PartName, job.Status)
		}
		assertKeptPartBuild(t, job)
		assertKeptThumbnails(t, job)

		if storedHas(store, "job1") {
			t.Fatal("non-pending job in queue")
		}

		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {},
			"changes": {"job1": {"label": {"old": "seed", "new": "renamed"}}}
		}`)
		active = activeByID(t, store)
		job = active["job1"]
		if job.PartName != "hook" || job.Label != "renamed" || job.Status != "printing" {
			t.Fatalf("active job = partName %q label %q status %q, want hook, renamed, printing", job.PartName, job.Label, job.Status)
		}
		assertKeptPartBuild(t, job)
		if storedHas(store, "job1") {
			t.Fatal("non-pending job in queue")
		}
	})
}

func TestStoreActivePrintJobsDelete(t *testing.T) {
	store := printago.NewStore(&snapshotClient{})
	insertPrintJob(t, store, "active-1", jobObject("active-1", "one", "printing", 1))
	insertPrintJob(t, store, "active-2", jobObject("active-2", "two", "failed", 2))
	insertPrintJob(t, store, "pending-1", jobObject("pending-1", "queue", "pending", 3))

	applyPrintJobs(t, store, `{
		"action": "DELETE",
		"entityType": "print_jobs",
		"entities": {"active-1": {}},
		"changes": {}
	}`)
	active := activeByID(t, store)
	if _, ok := active["active-1"]; ok {
		t.Fatal("active-1 stayed in the active map")
	}
	if _, ok := active["active-2"]; !ok {
		t.Fatal("active-2 was removed")
	}
	if storedHas(store, "active-1") {
		t.Fatal("active-1 stayed in the pending map")
	}
	if !storedHas(store, "pending-1") {
		t.Fatal("pending-1 was removed")
	}

	applyPrintJobs(t, store, `{
		"action": "DELETE",
		"entityType": "print_jobs",
		"entities": {},
		"changes": {"active-2": {}}
	}`)
	left, err := store.GetActivePrintJobs(context.Background())
	if err != nil {
		t.Fatalf("GetActivePrintJobs: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("active jobs = %+v, want none", left)
	}
	if storedHas(store, "active-2") {
		t.Fatal("active-2 stayed in the pending map")
	}
	if !storedHas(store, "pending-1") {
		t.Fatal("pending-1 was removed")
	}
}

func TestStoreActivePrintJobsCancel(t *testing.T) {
	t.Run("removes both maps", func(t *testing.T) {
		client := &snapshotClient{
			cancelSet: true,
			jobs: []printago.PrintJob{
				{ID: "job-a", PartName: "ay", QueueOrder: 1, Status: "pending"},
				{ID: "job-b", PartName: "bee", QueueOrder: 2, Status: "pending"},
			},
		}
		store := printago.NewStore(client)
		ctx := context.Background()
		store.Connected(ctx)
		insertPrintJob(t, store, "job-a", jobObject("job-a", "ay", "printing", 1))
		insertPrintJob(t, store, "job-c", jobObject("job-c", "cee", "paused", 4))
		client.mu.Lock()
		client.calls = nil
		client.mu.Unlock()

		if err := store.CancelPrintJob(ctx, "job-a"); err != nil {
			t.Fatalf("CancelPrintJob: %v", err)
		}
		if storedHas(store, "job-a") {
			t.Fatal("job-a stayed in the pending map")
		}
		if got := storedPrintJob(t, store, "job-b"); got.PartName != "bee" {
			t.Fatalf("job-b = %+v, want it kept", got)
		}
		active := activeByID(t, store)
		if _, ok := active["job-a"]; ok {
			t.Fatal("job-a stayed in the active map")
		}
		if job, ok := active["job-c"]; !ok || job.PartName != "cee" {
			t.Fatalf("active jobs = %+v, want job-c", active)
		}
		if sawCall(client, "GetActivePrintJobs") || sawCall(client, "GetPrintJob") {
			t.Fatal("cancel read jobs from the inner client")
		}
	})

	t.Run("keeps both maps on error", func(t *testing.T) {
		cancelErr := errors.New("rejected")
		client := &snapshotClient{
			cancelSet: true,
			cancelErr: cancelErr,
			jobs:      []printago.PrintJob{{ID: "job-a", PartName: "ay", QueueOrder: 1, Status: "pending"}},
		}
		store := printago.NewStore(client)
		ctx := context.Background()
		store.Connected(ctx)
		insertPrintJob(t, store, "job-a", jobObject("job-a", "ay", "printing", 1))

		err := store.CancelPrintJob(ctx, "job-a")
		if err != cancelErr {
			t.Fatalf("CancelPrintJob error = %v, want %v", err, cancelErr)
		}
		if storedHas(store, "job-a") {
			t.Fatal("non-pending job in queue")
		}
		active := activeByID(t, store)
		if job, ok := active["job-a"]; !ok || job.Status != "printing" {
			t.Fatalf("active jobs = %+v, want job-a kept", active)
		}
	})
}

func TestStoreActivePrintJobsGetPrintJob(t *testing.T) {
	client := &snapshotClient{
		jobs: []printago.PrintJob{{
			ID: "job1", PartName: "rest-name", Status: "pending", QueueOrder: 3,
		}},
	}
	store := printago.NewStore(client)
	ctx := context.Background()

	_, err := store.GetPrintJob(ctx, "missing")
	if err == nil || err.Error() != "print job not found" {
		t.Fatalf("error = %v, want print job not found", err)
	}

	insertPrintJob(t, store, "pending-only", jobObject("pending-only", "queue-name", "pending", 1))
	pendingOnly, err := store.GetPrintJob(ctx, "pending-only")
	if err != nil {
		t.Fatalf("GetPrintJob: %v", err)
	}
	if pendingOnly.PartName != "queue-name" || pendingOnly.Status != "pending" {
		t.Fatalf("job = partName %q status %q, want queue-name and pending", pendingOnly.PartName, pendingOnly.Status)
	}

	store.Connected(ctx)
	insertPrintJob(t, store, "job1", jobObject("job1", "mqtt-name", "printing", 8))
	insertPrintJob(t, store, "only-active", jobObject("only-active", "plate", "failed", 9))

	client.mu.Lock()
	client.calls = nil
	client.mu.Unlock()

	got, err := store.GetPrintJob(ctx, "job1")
	if err != nil {
		t.Fatalf("GetPrintJob: %v", err)
	}
	if got.PartName != "mqtt-name" || got.Status != "printing" {
		t.Fatalf("job = partName %q status %q, want the active row mqtt-name printing", got.PartName, got.Status)
	}
	only, err := store.GetPrintJob(ctx, "only-active")
	if err != nil {
		t.Fatalf("GetPrintJob only-active: %v", err)
	}
	if only.PartName != "plate" || only.Status != "failed" {
		t.Fatalf("only-active = partName %q status %q, want plate and failed", only.PartName, only.Status)
	}
	pending, err := store.GetPrintJobs(ctx)
	if err != nil {
		t.Fatalf("GetPrintJobs: %v", err)
	}
	if len(pending) != 0 {
		t.Fatal("unexpected pending jobs")
	}
	rest, err := store.GetPrintJob(ctx, "job1")
	if err != nil {
		t.Fatalf("GetPrintJob: %v", err)
	}
	rest.PartName = "mutated"
	if rest.AssignedPrinterID != nil {
		*rest.AssignedPrinterID = "mutated"
	}
	again, err := store.GetPrintJob(ctx, "job1")
	if err != nil {
		t.Fatalf("GetPrintJob: %v", err)
	}
	if again.PartName != "mqtt-name" || again.AssignedPrinterID == nil || *again.AssignedPrinterID != "printer-1" {
		t.Fatalf("stored job = partName %q printer %v, want mqtt-name and printer-1", again.PartName, again.AssignedPrinterID)
	}
	if sawCall(client, "GetPrintJob") || sawCall(client, "GetActivePrintJobs") {
		t.Fatal("GetPrintJob called the inner client")
	}
}

func jobObject(id, partName, status string, order int) string {
	return fmt.Sprintf(`{
		"id": %q,
		"partName": %q,
		"label": "seed",
		"status": %q,
		"queueOrder": %d,
		"assignedPrinterId": "printer-1",
		"thumbnailUri": %q,
		"buildThumbnailUri": %q,
		"partBuild": {"id": "build-1", "materialAssignments": {"0": [{"variantId": "sku-red"}]}}
	}`, id, partName, status, order, partThumb, buildThumb)
}

func printJobIDs(jobs []printago.PrintJob) []string {
	ids := make([]string, len(jobs))
	for i, job := range jobs {
		ids[i] = job.ID
	}
	return ids
}

func activeByID(t *testing.T, store *printago.Store) map[string]printago.PrintJob {
	t.Helper()
	jobs, err := store.GetActivePrintJobs(context.Background())
	if err != nil {
		t.Fatalf("GetActivePrintJobs: %v", err)
	}
	out := make(map[string]printago.PrintJob, len(jobs))
	for _, job := range jobs {
		out[job.ID] = job
	}
	return out
}

func storedHas(store *printago.Store, id string) bool {
	_, ok := store.PrintJobs()[id]
	return ok
}

func TestStoreGetPrintJob(t *testing.T) {
	store := printago.NewStore(failIfCalled{})
	job, err := store.GetPrintJob(context.Background(), "job123")
	if err == nil || err.Error() != "print job not found" {
		t.Fatalf("error = %v, want print job not found", err)
	}
	if job.ID != "" {
		t.Fatalf("job id = %q, want empty", job.ID)
	}
}

func TestStoreGetPrintJobsByStatus(t *testing.T) {
	inner := &snapshotClient{}
	store := printago.NewStore(inner)
	got, err := store.GetPrintJobsByStatus(context.Background(), "printing")
	if err != nil {
		t.Fatalf("GetPrintJobsByStatus: %v", err)
	}
	want := []printago.PrintJob{{ID: "status-printing"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("jobs = %+v, want %+v", got, want)
	}
	calls := inner.snapshotCalls()
	if len(calls) != 1 || calls[0].method != "GetPrintJobsByStatus" || calls[0].partID != "printing" {
		t.Fatalf("inner calls = %+v, want one GetPrintJobsByStatus printing", calls)
	}
}

func TestStoreGetBeforeAttempt(t *testing.T) {
	store := printago.NewStore(&snapshotClient{})
	ctx := context.Background()

	_, err := store.GetPrintJobs(ctx)
	assertNotLoaded(t, err, "print jobs not loaded")
	_, err = store.GetPrinters(ctx)
	assertNotLoaded(t, err, "printers not loaded")
	_, err = store.GetPrinterSlots(ctx)
	assertNotLoaded(t, err, "printer slots not loaded")
	_, err = store.GetMaterials(ctx)
	assertNotLoaded(t, err, "materials not loaded")
	_, err = store.GetMaterialVariants(ctx)
	assertNotLoaded(t, err, "material variants not loaded")
}

func TestStoreNotLoadedErrorsMatchSentinels(t *testing.T) {
	store := printago.NewStore(&snapshotClient{})
	ctx := context.Background()
	checks := []struct {
		name string
		got  error
		want error
	}{
		{name: "print jobs", want: printago.ErrPrintJobsNotLoaded},
		{name: "printers", want: printago.ErrPrintersNotLoaded},
		{name: "printer slots", want: printago.ErrPrinterSlotsNotLoaded},
		{name: "materials", want: printago.ErrMaterialsNotLoaded},
		{name: "material variants", want: printago.ErrMaterialVariantsNotLoaded},
	}
	var err error
	_, err = store.GetPrintJobs(ctx)
	checks[0].got = err
	_, err = store.GetPrinters(ctx)
	checks[1].got = err
	_, err = store.GetPrinterSlots(ctx)
	checks[2].got = err
	_, err = store.GetMaterials(ctx)
	checks[3].got = err
	_, err = store.GetMaterialVariants(ctx)
	checks[4].got = err
	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			if !errors.Is(tc.got, tc.want) {
				t.Fatalf("error = %v, want errors.Is %v", tc.got, tc.want)
			}
		})
	}
}

func TestStoreGetMQTTDoesNotCountAsLoaded(t *testing.T) {
	store := printago.NewStore(&snapshotClient{})
	insertPrintJob(t, store, "job1", seededPrintJobJSON("job1"))
	applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p1": {"id": "p1", "name": "A1"}`, ""))
	applyEntity(t, store, slotTopic, entityEnvelope("INSERT", "printer_slots", `"s1": {"id": "s1", "printerId": "p1"}`, ""))
	applyEntity(t, store, materialTopic, entityEnvelope("INSERT", "materials", `"m1": {"id": "m1", "name": "PLA"}`, ""))
	applyEntity(t, store, variantTopic, entityEnvelope("INSERT", "material_variants", `"v1": {"id": "v1", "materialId": "m1", "name": "Red"}`, ""))

	ctx := context.Background()
	_, err := store.GetPrintJobs(ctx)
	assertNotLoaded(t, err, "print jobs not loaded")
	_, err = store.GetPrinters(ctx)
	assertNotLoaded(t, err, "printers not loaded")
	_, err = store.GetPrinterSlots(ctx)
	assertNotLoaded(t, err, "printer slots not loaded")
	_, err = store.GetMaterials(ctx)
	assertNotLoaded(t, err, "materials not loaded")
	_, err = store.GetMaterialVariants(ctx)
	assertNotLoaded(t, err, "material variants not loaded")
}

func TestStoreGetFailedFirstAttempt(t *testing.T) {
	jobsErr := errors.New("jobs down")
	printersErr := errors.New("printers down")
	slotsErr := errors.New("slots down")
	materialsErr := errors.New("materials down")
	variantsErr := errors.New("variants down")
	client := &snapshotClient{
		jobsErr:      jobsErr,
		printersErr:  printersErr,
		slotsErr:     slotsErr,
		materialsErr: materialsErr,
		variantsErr:  variantsErr,
	}
	store := printago.NewStore(client)
	insertPrintJob(t, store, "job1", seededPrintJobJSON("job1"))
	store.Connected(context.Background())

	ctx := context.Background()
	_, err := store.GetPrintJobs(ctx)
	if err != jobsErr {
		t.Fatalf("GetPrintJobs error = %v, want the REST error", err)
	}
	_, err = store.GetPrinters(ctx)
	if err != printersErr {
		t.Fatalf("GetPrinters error = %v, want the REST error", err)
	}
	_, err = store.GetPrinterSlots(ctx)
	if err != slotsErr {
		t.Fatalf("GetPrinterSlots error = %v, want the REST error", err)
	}
	_, err = store.GetMaterials(ctx)
	if err != materialsErr {
		t.Fatalf("GetMaterials error = %v, want the REST error", err)
	}
	_, err = store.GetMaterialVariants(ctx)
	if err != variantsErr {
		t.Fatalf("GetMaterialVariants error = %v, want the REST error", err)
	}
}

func TestStoreGetKeepsFirstRESTError(t *testing.T) {
	first := errors.New("first jobs")
	second := errors.New("second jobs")
	client := &snapshotClient{jobsErr: first}
	store := printago.NewStore(client)
	ctx := context.Background()
	store.Connected(ctx)
	client.mu.Lock()
	client.jobsErr = second
	client.mu.Unlock()
	store.Connected(ctx)

	_, err := store.GetPrintJobs(ctx)
	if err != first {
		t.Fatalf("GetPrintJobs error = %v, want the first REST error", err)
	}
}

func TestStoreGetSuccessClearsRESTError(t *testing.T) {
	client := &snapshotClient{jobsErr: errors.New("jobs down")}
	store := printago.NewStore(client)
	ctx := context.Background()
	store.Connected(ctx)
	client.mu.Lock()
	client.jobsErr = nil
	client.jobs = []printago.PrintJob{{ID: "job1", PartName: "clip", QueueOrder: 4}}
	client.mu.Unlock()
	store.Connected(ctx)

	jobs, err := store.GetPrintJobs(ctx)
	if err != nil {
		t.Fatalf("GetPrintJobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].ID != "job1" || jobs[0].PartName != "clip" {
		t.Fatalf("jobs = %+v, want the successful read", jobs)
	}
}

func TestStoreGetKeepsStoredCopyAfterFailedRefresh(t *testing.T) {
	partID := "part-1"
	client := &snapshotClient{
		printers:  []printago.Printer{{ID: "p1", Name: "A1", Tags: []string{"filament_pla"}}},
		slots:     []printago.PrinterSlot{{ID: "s1", PrinterID: "p1", SlotIndex: 2}},
		materials: []printago.Material{{ID: "m1", Name: "PLA", Type: "PLA"}},
		variants:  []printago.MaterialVariant{{ID: "v1", MaterialID: "m1", Name: "Red"}},
		jobs: []printago.PrintJob{{
			ID: "job1", PartID: &partID, PartName: "clip", QueueOrder: 3,
		}},
	}
	store := printago.NewStore(client)
	ctx := context.Background()
	store.Connected(ctx)

	client.mu.Lock()
	client.printersErr = errors.New("printers down")
	client.slotsErr = errors.New("slots down")
	client.materialsErr = errors.New("materials down")
	client.variantsErr = errors.New("variants down")
	client.jobsErr = errors.New("jobs down")
	client.printers = []printago.Printer{{ID: "p-bad", Name: "Nope"}}
	client.jobs = []printago.PrintJob{{ID: "job-bad", PartName: "nope"}}
	client.mu.Unlock()
	store.Connected(ctx)

	jobs, err := store.GetPrintJobs(ctx)
	if err != nil {
		t.Fatalf("GetPrintJobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].ID != "job1" || jobs[0].PartName != "clip" {
		t.Fatalf("jobs = %+v, want the stored job", jobs)
	}
	printers, err := store.GetPrinters(ctx)
	if err != nil || len(printers) != 1 || printers[0].Name != "A1" {
		t.Fatalf("printers = %+v, err %v, want stored A1", printers, err)
	}
	slots, err := store.GetPrinterSlots(ctx)
	if err != nil || len(slots) != 1 || slots[0].SlotIndex != 2 {
		t.Fatalf("slots = %+v, err %v, want stored slot", slots, err)
	}
	materials, err := store.GetMaterials(ctx)
	if err != nil || len(materials) != 1 || materials[0].Name != "PLA" {
		t.Fatalf("materials = %+v, err %v, want stored PLA", materials, err)
	}
	variants, err := store.GetMaterialVariants(ctx)
	if err != nil || len(variants) != 1 || variants[0].Name != "Red" {
		t.Fatalf("variants = %+v, err %v, want stored Red", variants, err)
	}
}

func TestStoreGetPrintJobsSortedByQueueOrderThenID(t *testing.T) {
	client := &snapshotClient{
		jobs: []printago.PrintJob{
			{ID: "c", QueueOrder: 2, PartName: "c"},
			{ID: "b", QueueOrder: 1, PartName: "b"},
			{ID: "a", QueueOrder: 1, PartName: "a"},
		},
	}
	store := printago.NewStore(client)
	store.Connected(context.Background())
	jobs, err := store.GetPrintJobs(context.Background())
	if err != nil {
		t.Fatalf("GetPrintJobs: %v", err)
	}
	got := make([]string, len(jobs))
	for i, job := range jobs {
		got[i] = job.ID
	}
	want := []string{"a", "b", "c"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ids = %v, want %v sorted by queueOrder then id", got, want)
	}
}

func TestStoreGetPrintJobsCopyIsIndependent(t *testing.T) {
	partID := "part-1"
	thumb := "https://cdn.example/part.png"
	buildThumb := "https://cdn.example/build.png"
	client := &snapshotClient{
		jobs: []printago.PrintJob{{
			ID:                "job1",
			PartID:            &partID,
			PartName:          "clip",
			QueueOrder:        3,
			ThumbnailURI:      &thumb,
			BuildThumbnailURI: &buildThumb,
			RequiredPrinterTags: map[string]string{
				"color": "red",
			},
			MaterialAssignments: printago.MaterialAssignments{
				"0": {{VariantID: "v1", MaterialID: "m1"}},
			},
			PartBuild: &printago.PartBuild{
				ID: "build-1",
				MaterialAssignments: printago.MaterialAssignments{
					"1": {{VariantID: "sku-red"}},
				},
			},
		}},
	}
	store := printago.NewStore(client)
	ctx := context.Background()
	store.Connected(ctx)

	jobs, err := store.GetPrintJobs(ctx)
	if err != nil {
		t.Fatalf("GetPrintJobs: %v", err)
	}
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d, want 1", len(jobs))
	}
	jobs[0].PartName = "mutated"
	jobs[0].QueueOrder = 99
	*jobs[0].PartID = "mutated-part"
	*jobs[0].ThumbnailURI = "mutated-thumb"
	jobs[0].RequiredPrinterTags["color"] = "blue"
	jobs[0].RequiredPrinterTags["extra"] = "x"
	jobs[0].MaterialAssignments["0"][0].VariantID = "mutated"
	jobs[0].MaterialAssignments["9"] = []printago.MaterialSpec{{VariantID: "new"}}
	jobs[0].PartBuild.ID = "mutated-build"
	jobs[0].PartBuild.MaterialAssignments["1"][0].VariantID = "mutated-sku"
	jobs[0].PartBuild.MaterialAssignments["1"] = append(
		jobs[0].PartBuild.MaterialAssignments["1"],
		printago.MaterialSpec{VariantID: "extra"},
	)

	again, err := store.GetPrintJobs(ctx)
	if err != nil {
		t.Fatalf("GetPrintJobs: %v", err)
	}
	if len(again) != 1 {
		t.Fatalf("jobs = %d, want 1", len(again))
	}
	got := again[0]
	if got.PartName != "clip" || got.QueueOrder != 3 {
		t.Fatalf("job = partName %q queueOrder %d, want clip and 3", got.PartName, got.QueueOrder)
	}
	if got.PartID == nil || *got.PartID != partID || got.ThumbnailURI == nil || *got.ThumbnailURI != thumb {
		t.Fatalf("partId/thumbnail = %v %v, want %s %s", got.PartID, got.ThumbnailURI, partID, thumb)
	}
	if len(got.RequiredPrinterTags) != 1 || got.RequiredPrinterTags["color"] != "red" {
		t.Fatalf("requiredPrinterTags = %#v, want color=red", got.RequiredPrinterTags)
	}
	specs := got.MaterialAssignments["0"]
	if len(got.MaterialAssignments) != 1 || len(specs) != 1 || specs[0].VariantID != "v1" {
		t.Fatalf("materialAssignments = %#v, want channel 0 variant v1", got.MaterialAssignments)
	}
	if got.PartBuild == nil || got.PartBuild.ID != "build-1" {
		t.Fatalf("partBuild = %#v, want build-1", got.PartBuild)
	}
	buildSpecs := got.PartBuild.MaterialAssignments["1"]
	if len(got.PartBuild.MaterialAssignments) != 1 || len(buildSpecs) != 1 || buildSpecs[0].VariantID != "sku-red" {
		t.Fatalf("partBuild assignments = %#v, want channel 1 variant sku-red", got.PartBuild.MaterialAssignments)
	}
}

func TestStoreGetPartMaterialAssignmentsUnknownPart(t *testing.T) {
	partB := "part-b"
	client := &snapshotClient{
		jobs: []printago.PrintJob{{ID: "job-b", PartID: &partB, PartName: "bee"}},
		assignments: map[string][]printago.PartMaterialAssignment{
			"part-b": {
				{ID: "a-b1", PartID: "part-b", MaterialID: "m1"},
				{ID: "a-b2", PartID: "part-b", Priority: 2},
			},
		},
	}
	store := printago.NewStore(client)
	ctx := context.Background()

	got, err := store.GetPartMaterialAssignments(ctx, "missing")
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("before snapshot = %#v, %v, want an empty slice and nil error", got, err)
	}

	store.Connected(ctx)
	got, err = store.GetPartMaterialAssignments(ctx, "missing")
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("unknown part = %#v, %v, want an empty slice and nil error", got, err)
	}
	got, err = store.GetPartMaterialAssignments(ctx, "part-b")
	if err != nil {
		t.Fatalf("GetPartMaterialAssignments: %v", err)
	}
	byID := map[string]printago.PartMaterialAssignment{}
	for _, row := range got {
		byID[row.ID] = row
	}
	if len(byID) != 2 || byID["a-b1"].MaterialID != "m1" || byID["a-b2"].Priority != 2 {
		t.Fatalf("assignments = %+v, want both stored rows for part-b", got)
	}
}

func TestStorePausePrintJobHold(t *testing.T) {
	t.Run("sets paused", func(t *testing.T) {
		client := &snapshotClient{pauseSet: true}
		store := printago.NewStore(client)
		insertPrintJob(t, store, "job-a", jobObject("job-a", "plate", "printing", 1))

		if err := store.PausePrintJob(context.Background(), "job-a"); err != nil {
			t.Fatalf("PausePrintJob: %v", err)
		}
		assertHeldStatus(t, store, "job-a", "paused", "plate")
		if calls := pauseCalls(client); len(calls) != 1 || calls[0] != "job-a" {
			t.Fatalf("PausePrintJob calls = %v, want [job-a]", calls)
		}
	})

	t.Run("missing id does not insert", func(t *testing.T) {
		client := &snapshotClient{pauseSet: true, resumeSet: true}
		store := printago.NewStore(client)
		insertPrintJob(t, store, "job-a", jobObject("job-a", "plate", "printing", 1))

		if err := store.PausePrintJob(context.Background(), "missing"); err != nil {
			t.Fatalf("PausePrintJob: %v", err)
		}
		if err := store.ResumePrintJob(context.Background(), "missing"); err != nil {
			t.Fatalf("ResumePrintJob: %v", err)
		}
		assertHeldStatus(t, store, "job-a", "printing", "plate")
		active, err := store.GetActivePrintJobs(context.Background())
		if err != nil {
			t.Fatalf("GetActivePrintJobs: %v", err)
		}
		if len(active) != 1 {
			t.Fatalf("GetActivePrintJobs = %+v, want only job-a", active)
		}
		if _, err := store.GetPrintJob(context.Background(), "missing"); err == nil {
			t.Fatal("GetPrintJob(missing) succeeded, want no row")
		}
	})

	t.Run("refresh replace", func(t *testing.T) {
		client := &snapshotClient{pauseSet: true}
		store := printago.NewStore(client)
		insertPrintJob(t, store, "job-a", jobObject("job-a", "plate", "printing", 1))
		insertPrintJob(t, store, "job-b", jobObject("job-b", "other", "printing", 2))
		if err := store.PausePrintJob(context.Background(), "job-a"); err != nil {
			t.Fatalf("PausePrintJob: %v", err)
		}

		client.setActiveJobs([]printago.PrintJob{
			{ID: "job-a", PartName: "stale", Status: "printing", QueueOrder: 1},
			{ID: "job-b", PartName: "other", Status: "printing", QueueOrder: 2},
		})
		store.RefreshActivePrintJobs(context.Background())
		assertHeldStatus(t, store, "job-a", "paused", "stale")
		assertHeldStatus(t, store, "job-b", "printing", "other")

		client.setActiveJobs([]printago.PrintJob{
			{ID: "job-a", PartName: "echo", Status: "paused", QueueOrder: 1},
			{ID: "job-b", PartName: "other", Status: "printing", QueueOrder: 2},
		})
		store.RefreshActivePrintJobs(context.Background())
		assertHeldStatus(t, store, "job-a", "paused", "echo")

		client.setActiveJobs([]printago.PrintJob{
			{ID: "job-a", PartName: "next", Status: "printing", QueueOrder: 1},
		})
		store.RefreshActivePrintJobs(context.Background())
		assertHeldStatus(t, store, "job-a", "printing", "next")
		active, err := store.GetActivePrintJobs(context.Background())
		if err != nil {
			t.Fatalf("GetActivePrintJobs: %v", err)
		}
		if ids := printJobIDs(active); !reflect.DeepEqual(ids, []string{"job-a"}) {
			t.Fatalf("GetActivePrintJobs ids = %v, want [job-a]", ids)
		}
	})

	t.Run("connected replace", func(t *testing.T) {
		client := &snapshotClient{
			pauseSet: true,
			activeJobs: []printago.PrintJob{
				{ID: "job-a", PartName: "plate", Status: "printing", QueueOrder: 1},
			},
		}
		store := printago.NewStore(client)
		store.Connected(context.Background())
		if err := store.PausePrintJob(context.Background(), "job-a"); err != nil {
			t.Fatalf("PausePrintJob: %v", err)
		}

		client.setActiveJobs([]printago.PrintJob{
			{ID: "job-a", PartName: "stale", Status: "printing", QueueOrder: 1},
		})
		store.Connected(context.Background())
		assertHeldStatus(t, store, "job-a", "paused", "stale")

		client.setActiveJobs([]printago.PrintJob{
			{ID: "job-a", PartName: "echo", Status: "paused", QueueOrder: 1},
		})
		store.Connected(context.Background())
		assertHeldStatus(t, store, "job-a", "paused", "echo")

		client.setActiveJobs([]printago.PrintJob{
			{ID: "job-a", PartName: "next", Status: "printing", QueueOrder: 1},
		})
		store.Connected(context.Background())
		assertHeldStatus(t, store, "job-a", "printing", "next")
	})

	t.Run("mqtt upsert", func(t *testing.T) {
		client := &snapshotClient{pauseSet: true}
		store := printago.NewStore(client)
		insertPrintJob(t, store, "job-a", jobObject("job-a", "plate", "printing", 1))
		if err := store.PausePrintJob(context.Background(), "job-a"); err != nil {
			t.Fatalf("PausePrintJob: %v", err)
		}

		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {},
			"changes": {"job-a": {"status": {"old": "paused", "new": "printing"}, "partName": {"old": "plate", "new": "stale-change"}}}
		}`)
		assertHeldStatus(t, store, "job-a", "paused", "stale-change")

		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job-a": {"id": "job-a", "partName": "stale-entity", "status": "printing", "queueOrder": 1, "label": "seed"}}
		}`)
		assertHeldStatus(t, store, "job-a", "paused", "stale-entity")

		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {},
			"changes": {"job-a": {"label": {"old": "seed", "new": "renamed"}}}
		}`)
		job, err := store.GetPrintJob(context.Background(), "job-a")
		if err != nil {
			t.Fatalf("GetPrintJob: %v", err)
		}
		if job.Status != "paused" || job.Label != "renamed" {
			t.Fatalf("GetPrintJob = status %q label %q, want paused and renamed", job.Status, job.Label)
		}

		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job-a": {"id": "job-a", "partName": "still", "status": "printing", "queueOrder": 1}}
		}`)
		assertHeldStatus(t, store, "job-a", "paused", "still")

		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job-a": {"id": "job-a", "partName": "echo", "status": "paused", "queueOrder": 1}}
		}`)
		assertHeldStatus(t, store, "job-a", "paused", "echo")

		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job-a": {"id": "job-a", "partName": "next", "status": "printing", "queueOrder": 1}}
		}`)
		assertHeldStatus(t, store, "job-a", "printing", "next")
	})

	t.Run("resume holds printing", func(t *testing.T) {
		client := &snapshotClient{pauseSet: true, resumeSet: true}
		store := printago.NewStore(client)
		insertPrintJob(t, store, "job-a", jobObject("job-a", "plate", "printing", 1))
		if err := store.PausePrintJob(context.Background(), "job-a"); err != nil {
			t.Fatalf("PausePrintJob: %v", err)
		}
		if err := store.ResumePrintJob(context.Background(), "job-a"); err != nil {
			t.Fatalf("ResumePrintJob: %v", err)
		}
		assertHeldStatus(t, store, "job-a", "printing", "plate")

		client.setActiveJobs([]printago.PrintJob{
			{ID: "job-a", PartName: "stale", Status: "paused", QueueOrder: 1},
		})
		store.RefreshActivePrintJobs(context.Background())
		assertHeldStatus(t, store, "job-a", "printing", "stale")

		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job-a": {"id": "job-a", "partName": "mqtt", "status": "paused", "queueOrder": 1}}
		}`)
		assertHeldStatus(t, store, "job-a", "printing", "mqtt")

		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job-a": {"id": "job-a", "partName": "echo", "status": "printing", "queueOrder": 1}}
		}`)
		assertHeldStatus(t, store, "job-a", "printing", "echo")

		client.setActiveJobs([]printago.PrintJob{
			{ID: "job-a", PartName: "after", Status: "paused", QueueOrder: 1},
		})
		store.RefreshActivePrintJobs(context.Background())
		assertHeldStatus(t, store, "job-a", "paused", "after")
	})

	t.Run("failed pause leaves the hold", func(t *testing.T) {
		pauseErr := errors.New("rejected")
		client := &snapshotClient{pauseSet: true, pauseErr: pauseErr}
		store := printago.NewStore(client)
		insertPrintJob(t, store, "job-a", jobObject("job-a", "plate", "printing", 1))

		err := store.PausePrintJob(context.Background(), "job-a")
		if err != pauseErr {
			t.Fatalf("PausePrintJob error = %v, want %v", err, pauseErr)
		}
		assertHeldStatus(t, store, "job-a", "printing", "plate")
		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job-a": {"id": "job-a", "partName": "open", "status": "printing", "queueOrder": 1}}
		}`)
		assertHeldStatus(t, store, "job-a", "printing", "open")

		client.pauseErr = nil
		if err = store.PausePrintJob(context.Background(), "job-a"); err != nil {
			t.Fatalf("PausePrintJob: %v", err)
		}
		assertHeldStatus(t, store, "job-a", "paused", "open")

		client.pauseErr = pauseErr
		err = store.PausePrintJob(context.Background(), "job-a")
		if err != pauseErr {
			t.Fatalf("second PausePrintJob error = %v, want %v", err, pauseErr)
		}
		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job-a": {"id": "job-a", "partName": "still", "status": "printing", "queueOrder": 1}}
		}`)
		assertHeldStatus(t, store, "job-a", "paused", "still")
	})

	t.Run("failed resume leaves the hold", func(t *testing.T) {
		resumeErr := errors.New("rejected")
		client := &snapshotClient{pauseSet: true, resumeSet: true, resumeErr: resumeErr}
		store := printago.NewStore(client)
		insertPrintJob(t, store, "job-a", jobObject("job-a", "plate", "paused", 1))

		err := store.ResumePrintJob(context.Background(), "job-a")
		if err != resumeErr {
			t.Fatalf("ResumePrintJob error = %v, want %v", err, resumeErr)
		}
		assertHeldStatus(t, store, "job-a", "paused", "plate")
		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job-a": {"id": "job-a", "partName": "open", "status": "printing", "queueOrder": 1}}
		}`)
		assertHeldStatus(t, store, "job-a", "printing", "open")

		client.resumeErr = nil
		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job-a": {"id": "job-a", "partName": "held", "status": "paused", "queueOrder": 1}}
		}`)
		if err = store.ResumePrintJob(context.Background(), "job-a"); err != nil {
			t.Fatalf("ResumePrintJob: %v", err)
		}
		client.resumeErr = resumeErr
		err = store.ResumePrintJob(context.Background(), "job-a")
		if err != resumeErr {
			t.Fatalf("second ResumePrintJob error = %v, want %v", err, resumeErr)
		}
		applyPrintJobs(t, store, `{
			"action": "UPDATE",
			"entityType": "print_jobs",
			"entities": {"job-a": {"id": "job-a", "partName": "still", "status": "paused", "queueOrder": 1}}
		}`)
		assertHeldStatus(t, store, "job-a", "printing", "still")
	})

	t.Run("cancel clears the hold", func(t *testing.T) {
		client := &snapshotClient{pauseSet: true, cancelSet: true}
		store := printago.NewStore(client)
		insertPrintJob(t, store, "job-a", jobObject("job-a", "plate", "printing", 1))
		insertPrintJob(t, store, "job-b", jobObject("job-b", "other", "printing", 2))
		if err := store.PausePrintJob(context.Background(), "job-a"); err != nil {
			t.Fatalf("PausePrintJob: %v", err)
		}
		if err := store.CancelPrintJob(context.Background(), "job-a"); err != nil {
			t.Fatalf("CancelPrintJob: %v", err)
		}
		if _, ok := store.PrintJobs()["job-a"]; ok {
			t.Fatal("canceled job stayed in the pending map")
		}
		if storedHas(store, "job-b") {
			t.Fatal("non-pending job in queue")
		}
		active, err := store.GetActivePrintJobs(context.Background())
		if err != nil {
			t.Fatalf("GetActivePrintJobs: %v", err)
		}
		if ids := printJobIDs(active); !reflect.DeepEqual(ids, []string{"job-b"}) {
			t.Fatalf("GetActivePrintJobs ids = %v, want [job-b]", ids)
		}
		if _, err := store.GetPrintJob(context.Background(), "job-a"); err == nil {
			t.Fatal("GetPrintJob(job-a) succeeded after cancel")
		}
		insertPrintJob(t, store, "job-a", jobObject("job-a", "plate", "printing", 1))
		assertHeldStatus(t, store, "job-a", "printing", "plate")
	})

	t.Run("mqtt delete clears the hold", func(t *testing.T) {
		client := &snapshotClient{pauseSet: true}
		store := printago.NewStore(client)
		insertPrintJob(t, store, "job-a", jobObject("job-a", "plate", "printing", 1))
		if err := store.PausePrintJob(context.Background(), "job-a"); err != nil {
			t.Fatalf("PausePrintJob: %v", err)
		}
		applyPrintJobs(t, store, `{
			"action": "DELETE",
			"entityType": "print_jobs",
			"entities": {"job-a": {"id": "job-a"}},
			"changes": {}
		}`)
		if _, err := store.GetPrintJob(context.Background(), "job-a"); err == nil {
			t.Fatal("GetPrintJob(job-a) succeeded after delete")
		}
		insertPrintJob(t, store, "job-a", jobObject("job-a", "plate", "printing", 1))
		assertHeldStatus(t, store, "job-a", "printing", "plate")
	})

	t.Run("does not hold the store lock across the patch", func(t *testing.T) {
		for _, action := range []string{"pause", "resume"} {
			for _, scenario := range []string{"refresh", "rename", "echo", "echo then reversal", "failure", "disconnect", "already failed", "sending"} {
				t.Run(action+"/"+scenario, func(t *testing.T) {
					entered := make(chan struct{})
					release := make(chan struct{})
					status := "printing"
					client := &snapshotClient{pauseSet: true, resumeSet: true}
					block := func() {
						close(entered)
						<-release
					}
					if action == "pause" {
						client.blockPausePrintJob = block
					} else {
						status = "paused"
						client.blockResumePrintJob = block
					}
					switch scenario {
					case "already failed":
						status = "failed"
					case "sending":
						status = "sending-to-printer"
					}
					store := printago.NewStore(client)
					insertPrintJob(t, store, "job-a", jobObject("job-a", "plate", status, 1))

					errc := make(chan error, 1)
					go func() {
						if action == "pause" {
							errc <- store.PausePrintJob(context.Background(), "job-a")
							return
						}
						errc <- store.ResumePrintJob(context.Background(), "job-a")
					}()
					waitSnapshot(t, entered)

					read := make(chan error, 1)
					go func() {
						_, err := store.GetActivePrintJobs(context.Background())
						read <- err
					}()
					select {
					case err := <-read:
						if err != nil {
							t.Fatalf("GetActivePrintJobs: %v", err)
						}
					case <-time.After(2 * time.Second):
						t.Fatal("GetActivePrintJobs blocked while the patch was in flight")
					}
					assertHeldStatus(t, store, "job-a", status, "plate")
					want := "paused"
					if action == "resume" {
						want = "printing"
					}
					echo := func(value string) {
						applyPrintJobs(t, store, fmt.Sprintf(`{"action":"UPDATE","entityType":"print_jobs","changes":{"job-a":{"status":{"new":%q}}}}`, value))
					}
					name := "plate"
					switch scenario {
					case "refresh":
						client.activeJobs = []printago.PrintJob{{ID: "job-a", Status: status, PartName: name}}
						store.RefreshActivePrintJobs(t.Context())
					case "rename":
						applyPrintJobs(t, store, `{"action":"UPDATE","entityType":"print_jobs","changes":{"job-a":{"partName":{"new":"edited"}}}}`)
						name = "edited"
					case "echo":
						echo(want)
					case "echo then reversal":
						echo(want)
						echo(status)
						want = status
					case "failure":
						echo("failed")
						want = "failed"
					case "disconnect":
						store.ConnectionLost()
						want = status
					default:
						want = status
					}
					close(release)
					if err := <-errc; err != nil {
						t.Fatalf("%s: %v", action, err)
					}
					assertHeldStatus(t, store, "job-a", want, name)
					if scenario == "echo" {
						echo(status)
						assertHeldStatus(t, store, "job-a", status, "plate")
					}
				})
			}
		}
	})
}

func assertHeldStatus(t *testing.T, store *printago.Store, id, status, partName string) {
	t.Helper()
	active, err := store.GetActivePrintJobs(context.Background())
	if err != nil {
		t.Fatalf("GetActivePrintJobs: %v", err)
	}
	var found printago.PrintJob
	ok := false
	for _, job := range active {
		if job.ID == id {
			found = job
			ok = true
			break
		}
	}
	if !ok {
		t.Fatalf("GetActivePrintJobs missing %s", id)
	}
	if found.Status != status || found.PartName != partName {
		t.Fatalf("GetActivePrintJobs %s = status %q partName %q, want %q %q", id, found.Status, found.PartName, status, partName)
	}
	got, err := store.GetPrintJob(context.Background(), id)
	if err != nil {
		t.Fatalf("GetPrintJob: %v", err)
	}
	if got.Status != status || got.PartName != partName {
		t.Fatalf("GetPrintJob %s = status %q partName %q, want %q %q", id, got.Status, got.PartName, status, partName)
	}
}

func pauseCalls(client *snapshotClient) []string {
	var ids []string
	for _, call := range client.snapshotCalls() {
		if call.method == "PausePrintJob" {
			ids = append(ids, call.partID)
		}
	}
	return ids
}

func TestStoreCancelPrintJobDuringUpdates(t *testing.T) {
	for _, scenario := range []string{"refresh", "rename", "cancel then requeue", "reconnect"} {
		t.Run(scenario, func(t *testing.T) {
			client := &snapshotClient{cancelSet: true, jobs: []printago.PrintJob{{ID: "job-a", Status: "pending"}}}
			store := printago.NewStore(client)
			store.Connected(t.Context())
			started, release := make(chan struct{}), make(chan struct{})
			client.blockCancelPrintJob = func() {
				close(started)
				<-release
			}
			done := make(chan error, 1)
			go func() { done <- store.CancelPrintJob(t.Context(), "job-a") }()
			<-started
			func() {
				defer close(release)
				switch scenario {
				case "refresh":
					store.RefreshPrintJobs(t.Context())
					return
				case "rename":
					applyPrintJobs(t, store, `{"action":"UPDATE","entityType":"print_jobs","changes":{"job-a":{"partName":{"new":"edited"}}}}`)
					return
				case "reconnect":
					store.ConnectionLost()
					client.jobs[0].PartName = "new"
					store.Connected(t.Context())
					return
				}
				applyPrintJobs(t, store, `{"action":"UPDATE","entityType":"print_jobs","changes":{"job-a":{"status":{"new":"cancelled"}}}}`) //nolint:misspell // Printago API spelling.
				insertPrintJob(t, store, "job-a", `{"id":"job-a","status":"pending","partName":"new"}`)
			}()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if scenario == "refresh" || scenario == "rename" {
				if _, exists := store.PrintJobs()["job-a"]; exists {
					t.Fatal("canceled job stayed pending")
				}
				return
			}
			if got := store.PrintJobs()["job-a"].PartName; got != "new" {
				t.Fatalf("pending part name after late cancellation = %q, want new", got)
			}
		})
	}
}

func TestStoreCancelPrintJobRemovesID(t *testing.T) {
	now := time.Date(2026, 11, 29, 16, 0, 0, 0, time.UTC)
	client := &snapshotClient{
		cancelSet: true,
		jobs: []printago.PrintJob{
			{ID: "job-a", PartName: "ay", QueueOrder: 1},
			{ID: "job-b", PartName: "bee", QueueOrder: 2},
		},
	}
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return now })
	ctx := context.Background()
	store.Connected(ctx)
	if got := store.PartBuildAt(); !got.Equal(now) {
		t.Fatalf("partBuildAt = %s, want %s", got, now)
	}

	if err := store.CancelPrintJob(ctx, "job-a"); err != nil {
		t.Fatalf("CancelPrintJob: %v", err)
	}
	if _, ok := store.PrintJobs()["job-a"]; ok {
		t.Fatal("canceled job stayed in the store")
	}
	if got := store.PrintJobs()["job-b"]; got.PartName != "bee" {
		t.Fatalf("job-b = %+v, want it kept", got)
	}
	if got := store.PartBuildAt(); !got.Equal(now) {
		t.Fatalf("partBuildAt = %s, want unchanged %s", got, now)
	}
	sawCancel := false
	for _, call := range client.snapshotCalls() {
		if call.method == "CancelPrintJob" && call.partID == "job-a" {
			sawCancel = true
		}
	}
	if !sawCancel {
		t.Fatal("CancelPrintJob did not call the inner client")
	}
}

func TestStoreCancelPrintJobKeepsJobOnError(t *testing.T) {
	now := time.Date(2026, 11, 29, 16, 0, 0, 0, time.UTC)
	cancelErr := errors.New("rejected")
	client := &snapshotClient{
		cancelSet: true,
		cancelErr: cancelErr,
		jobs:      []printago.PrintJob{{ID: "job-a", PartName: "ay", QueueOrder: 1}},
	}
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return now })
	ctx := context.Background()
	store.Connected(ctx)

	err := store.CancelPrintJob(ctx, "job-a")
	if err != cancelErr {
		t.Fatalf("CancelPrintJob error = %v, want %v", err, cancelErr)
	}
	if got := store.PrintJobs()["job-a"]; got.PartName != "ay" {
		t.Fatalf("job = %+v, want it kept", got)
	}
	if got := store.PartBuildAt(); !got.Equal(now) {
		t.Fatalf("partBuildAt = %s, want unchanged %s", got, now)
	}
}

func TestStoreGetStoreSettingsForwards(t *testing.T) {
	client := &snapshotClient{
		settingsSet: true,
		settings:    printago.StoreSettings{AutomaticQueueMatching: true},
		jobs:        []printago.PrintJob{{ID: "job1", PartName: "clip", QueueOrder: 1}},
	}
	store := printago.NewStore(client)
	ctx := context.Background()
	store.Connected(ctx)

	settings, err := store.GetStoreSettings(ctx)
	if err != nil {
		t.Fatalf("GetStoreSettings: %v", err)
	}
	if !settings.AutomaticQueueMatching {
		t.Fatalf("settings = %+v, want the inner settings", settings)
	}
	if got := store.PrintJobs()["job1"]; got.PartName != "clip" {
		t.Fatalf("job = %+v, want it unchanged", got)
	}
	if !sawCall(client, "GetStoreSettings") {
		t.Fatal("GetStoreSettings did not call the inner client")
	}
}

func TestStorePrinterCommandsForward(t *testing.T) {
	insertPrinter := func(t *testing.T, store *printago.Store) {
		t.Helper()
		applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p1": {"id": "p1", "name": "A1", "confirmedReady": false}`, ""))
	}
	assertPrinterUnchanged := func(t *testing.T, store *printago.Store) {
		t.Helper()
		got := storedPrinter(t, store, "p1")
		if got.Name != "A1" || got.ConfirmedReady {
			t.Fatalf("printer = %+v, want name A1 and confirmedReady false", got)
		}
	}

	t.Run("send", func(t *testing.T) {
		client := &snapshotClient{}
		store := printago.NewStore(client)
		insertPrinter(t, store)

		for _, command := range []string{"pause", "resume", "stop"} {
			if err := store.SendPrinterCommand(context.Background(), "p1", command); err != nil {
				t.Fatalf("SendPrinterCommand(%s): %v", command, err)
			}
		}
		want := []printerCommandPost{
			{id: "p1", command: "pause"},
			{id: "p1", command: "resume"},
			{id: "p1", command: "stop"},
		}
		if got := client.commandPosts(); !reflect.DeepEqual(got, want) {
			t.Fatalf("commands = %+v, want %+v", got, want)
		}
		assertPrinterUnchanged(t, store)
	})

	t.Run("chamber light", func(t *testing.T) {
		client := &snapshotClient{}
		store := printago.NewStore(client)
		insertPrinter(t, store)

		if err := store.SetChamberLight(context.Background(), "p1", true); err != nil {
			t.Fatalf("SetChamberLight(true): %v", err)
		}
		if err := store.SetChamberLight(context.Background(), "p1", false); err != nil {
			t.Fatalf("SetChamberLight(false): %v", err)
		}
		want := []chamberLightPost{{id: "p1", on: true}, {id: "p1", on: false}}
		if got := client.lightPosts(); !reflect.DeepEqual(got, want) {
			t.Fatalf("lights = %+v, want %+v", got, want)
		}
		assertPrinterUnchanged(t, store)
	})

	t.Run("send error", func(t *testing.T) {
		rejected := errors.New("rejected")
		client := &snapshotClient{commandErr: rejected}
		store := printago.NewStore(client)
		insertPrinter(t, store)

		err := store.SendPrinterCommand(context.Background(), "p1", "stop")
		if err != rejected {
			t.Fatalf("SendPrinterCommand error = %v, want %v", err, rejected)
		}
		assertPrinterUnchanged(t, store)
	})

	t.Run("light error", func(t *testing.T) {
		rejected := errors.New("rejected")
		client := &snapshotClient{lightErr: rejected}
		store := printago.NewStore(client)
		insertPrinter(t, store)

		err := store.SetChamberLight(context.Background(), "p1", true)
		if err != rejected {
			t.Fatalf("SetChamberLight error = %v, want %v", err, rejected)
		}
		assertPrinterUnchanged(t, store)
	})

	t.Run("does not hold the store lock", func(t *testing.T) {
		for _, action := range []string{"send", "light"} {
			t.Run(action, func(t *testing.T) {
				entered := make(chan struct{})
				release := make(chan struct{})
				block := func() {
					close(entered)
					<-release
				}
				client := &snapshotClient{
					printers: []printago.Printer{{ID: "p1", Name: "A1"}},
				}
				if action == "send" {
					client.blockSendPrinterCommand = block
				} else {
					client.blockSetChamberLight = block
				}
				store := printago.NewStore(client)
				store.RefreshPrinters(context.Background())

				errc := make(chan error, 1)
				go func() {
					if action == "send" {
						errc <- store.SendPrinterCommand(context.Background(), "p1", "pause")
						return
					}
					errc <- store.SetChamberLight(context.Background(), "p1", true)
				}()
				select {
				case <-entered:
				case err := <-errc:
					t.Fatalf("%s returned %v before the inner client ran", action, err)
				case <-time.After(2 * time.Second):
					t.Fatal("timed out waiting for the inner client")
				}

				read := make(chan error, 1)
				go func() {
					_, err := store.GetPrinters(context.Background())
					read <- err
				}()
				select {
				case err := <-read:
					if err != nil {
						t.Fatalf("GetPrinters: %v", err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("GetPrinters blocked while the printer command was in flight")
				}
				close(release)
				if err := <-errc; err != nil {
					t.Fatalf("%s: %v", action, err)
				}
				assertPrinterUnchanged(t, store)
			})
		}
	})
}

func TestStoreGetRunQueueForwards(t *testing.T) {
	client := &snapshotClient{
		runSet: true,
		jobs:   []printago.PrintJob{{ID: "job1", PartName: "clip", QueueOrder: 1}},
	}
	store := printago.NewStore(client)
	ctx := context.Background()
	store.Connected(ctx)

	if err := store.RunQueue(ctx); err != nil {
		t.Fatalf("RunQueue: %v", err)
	}
	if got := store.PrintJobs()["job1"]; got.PartName != "clip" {
		t.Fatalf("job = %+v, want it unchanged", got)
	}
	if !sawCall(client, "RunQueue") {
		t.Fatal("RunQueue did not call the inner client")
	}
}

func TestStoreSetPrintJobUserTags(t *testing.T) {
	client := &snapshotClient{
		jobs: []printago.PrintJob{{
			ID:                  "job1",
			PartName:            "clip",
			QueueOrder:          1,
			RequiredPrinterTags: map[string]string{"user.tags": "&=buddy-hold"},
		}},
	}
	store := printago.NewStore(client)
	ctx := context.Background()
	store.Connected(ctx)

	if err := store.SetPrintJobUserTags(ctx, []string{"job1"}, nil, []string{"buddy-hold"}); err != nil {
		t.Fatalf("SetPrintJobUserTags: %v", err)
	}
	got := store.PrintJobs()["job1"]
	if got.PartName != "clip" || got.RequiredPrinterTags["user.tags"] != "&=buddy-hold" {
		t.Fatalf("job = %+v, want it unchanged", got)
	}
	if !sawCall(client, "SetPrintJobUserTags") {
		t.Fatal("SetPrintJobUserTags did not call the inner client")
	}
}

func TestStoreRefreshPrintJobsReplacesWhenQuiet(t *testing.T) {
	partKeep := "part-keep"
	now := time.Date(2026, 11, 29, 16, 0, 0, 0, time.UTC)
	appliedAt := now.Add(-time.Minute)
	current := appliedAt
	client := &snapshotClient{
		jobs: []printago.PrintJob{
			{
				ID:        "job-keep",
				PartID:    &partKeep,
				PartName:  "from-rest",
				Label:     "rest-label",
				PartBuild: &printago.PartBuild{ID: "build-rest"},
			},
			{ID: "job-new", PartName: "new"},
		},
	}
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return current })
	insertPrintJob(t, store, "job-old", seededPrintJobJSON("job-old"))
	insertPrintJob(t, store, "job-keep", `{"status":"pending","id":"job-keep","partName":"from-mqtt","partBuild":{"id":"build-old"}}`)
	mqttAt := store.MQTTAt("print_jobs")
	current = now

	store.RefreshPrintJobs(context.Background())

	if _, ok := store.PrintJobs()["job-old"]; ok {
		t.Fatal("job-old was kept")
	}
	got := storedPrintJob(t, store, "job-keep")
	if got.PartName != "from-rest" || got.Label != "rest-label" || got.PartID == nil || *got.PartID != partKeep {
		t.Errorf("job-keep = %+v, want the REST job", got)
	}
	if got.PartBuild == nil || got.PartBuild.ID != "build-rest" {
		t.Errorf("job-keep partBuild = %+v, want build-rest", got.PartBuild)
	}
	if store.PrintJobs()["job-new"].PartName != "new" {
		t.Fatalf("job-new = %+v, want the REST job", store.PrintJobs()["job-new"])
	}
	if got := store.RESTAt("print_jobs"); !got.Equal(now) {
		t.Errorf("RESTAt(print_jobs) = %s, want %s", got, now)
	}
	if got := store.PartBuildAt(); !got.Equal(now) {
		t.Errorf("partBuildAt = %s, want %s", got, now)
	}
	if got := store.MQTTAt("print_jobs"); !got.Equal(mqttAt) {
		t.Errorf("MQTTAt(print_jobs) = %s, want unchanged %s", got, mqttAt)
	}
}

func TestStoreRefreshPrintJobsKeepsFieldsTouchedDuringFetch(t *testing.T) {
	now := time.Date(2026, 11, 29, 16, 5, 0, 0, time.UTC)
	restThumb := "https://cdn.example/rest-part.png"
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	client := &snapshotClient{
		jobs: []printago.PrintJob{
			{
				ID:                  "job-touch",
				PartName:            "from-rest",
				Label:               "rest-label",
				Status:              "printing",
				QueueOrder:          1,
				PartBuild:           &printago.PartBuild{ID: "build-rest"},
				ThumbnailURI:        &restThumb,
				MaterialAssignments: printago.MaterialAssignments{"1": {{VariantID: "rest-sku"}}},
			},
			{
				ID:        "job-quiet",
				PartName:  "quiet-rest",
				PartBuild: &printago.PartBuild{ID: "build-quiet"},
			},
			{ID: "job-plain", PartName: "plain-rest", PartBuild: &printago.PartBuild{ID: "build-plain-rest"}},
			{ID: "job-added", PartName: "added"},
		},
		blockGetPrintJobs: func() {
			once.Do(func() {
				close(entered)
				<-release
			})
		},
	}
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return now })
	insertPrintJob(t, store, "job-touch", seededPrintJobJSON("job-touch"))
	insertPrintJob(t, store, "job-drop", seededPrintJobJSON("job-drop"))
	insertPrintJob(t, store, "job-quiet", `{"status":"pending","id":"job-quiet","partName":"quiet-old","partBuild":{"id":"build-quiet-old"}}`)
	insertPrintJob(t, store, "job-plain", seededPrintJobJSON("job-plain"))

	done := startRefresh(t, entered, func() { store.RefreshPrintJobs(context.Background()) })
	applyPrintJobs(t, store, `{
		"action": "UPDATE",
		"entityType": "print_jobs",
		"entities": {"job-touch": {"partName": "from-mqtt", "queueOrder": 4}},
		"changes": {}
	}`)
	insertPrintJob(t, store, "job-live", `{"status":"pending","id":"job-live","partName":"live","label":"mqtt"}`)
	applyPrintJobs(t, store, `{
		"action": "DELETE",
		"entityType": "print_jobs",
		"entities": {"job-plain": {}},
		"changes": {}
	}`)
	close(release)
	waitSnapshot(t, done)

	touched := storedPrintJob(t, store, "job-touch")
	if touched.PartName != "from-mqtt" || touched.QueueOrder != 4 {
		t.Errorf("job-touch = partName %q queueOrder %d, want from-mqtt and 4", touched.PartName, touched.QueueOrder)
	}
	if touched.Label != "a" || touched.Status != "pending" {
		t.Errorf("job-touch label %q status %q, want the MQTT values", touched.Label, touched.Status)
	}
	if rows := touched.MaterialAssignments["0"]; len(rows) != 1 || rows[0].VariantID != "job-level" {
		t.Errorf("job-touch lost material assignments: %#v", touched.MaterialAssignments)
	}
	assertKeptPartBuild(t, touched)
	assertKeptThumbnails(t, touched)
	quiet := storedPrintJob(t, store, "job-quiet")
	if quiet.PartName != "quiet-rest" || quiet.PartBuild == nil || quiet.PartBuild.ID != "build-quiet" {
		t.Errorf("job-quiet = %+v, want the REST job", quiet)
	}
	if _, ok := store.PrintJobs()["job-drop"]; ok {
		t.Fatal("job-drop was kept")
	}
	if _, ok := store.PrintJobs()["job-plain"]; ok {
		t.Fatal("job-plain deleted during the fetch was restored")
	}
	if store.PrintJobs()["job-live"].PartName != "live" || store.PrintJobs()["job-live"].Label != "mqtt" {
		t.Fatalf("job-live = %+v, want the MQTT job", store.PrintJobs()["job-live"])
	}
	if store.PrintJobs()["job-added"].PartName != "added" {
		t.Fatalf("job-added = %+v, want the REST job", store.PrintJobs()["job-added"])
	}
	if got := store.RESTAt("print_jobs"); !got.Equal(now) {
		t.Errorf("RESTAt(print_jobs) = %s, want %s", got, now)
	}
	if got := store.PartBuildAt(); !got.Equal(now) {
		t.Errorf("partBuildAt = %s, want %s", got, now)
	}
}

func TestStoreRefreshReplacesUntouchedCollections(t *testing.T) {
	now := time.Date(2026, 11, 29, 16, 10, 0, 0, time.UTC)
	t.Run("printers", func(t *testing.T) {
		client := &snapshotClient{printers: []printago.Printer{{ID: "p-new", Name: "New", Tags: []string{"filament_pla"}}}}
		store := printago.NewStore(client)
		store.SetNow(func() time.Time { return now })
		applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p-old": {"id": "p-old", "name": "Old"}`, ""))
		mqttAt := store.MQTTAt("printers")

		store.RefreshPrinters(context.Background())

		if _, ok := store.Printers()["p-old"]; ok {
			t.Fatal("previous printer was kept")
		}
		if got := store.Printers()["p-new"]; got.Name != "New" || len(got.Tags) != 1 || got.Tags[0] != "filament_pla" {
			t.Errorf("printer = %+v, want the REST printer", got)
		}
		assertRESTAt(t, store, "printers", now, mqttAt)
	})
	t.Run("printer slots", func(t *testing.T) {
		client := &snapshotClient{slots: []printago.PrinterSlot{{ID: "s-new", PrinterID: "p-new", SlotIndex: 2}}}
		store := printago.NewStore(client)
		store.SetNow(func() time.Time { return now })
		applyEntity(t, store, slotTopic, entityEnvelope("INSERT", "printer_slots", `"s-old": {"id": "s-old", "printerId": "p-old"}`, ""))
		mqttAt := store.MQTTAt("printer_slots")

		store.RefreshPrinterSlots(context.Background())

		if _, ok := store.PrinterSlots()["s-old"]; ok {
			t.Fatal("previous slot was kept")
		}
		if got := store.PrinterSlots()["s-new"]; got.PrinterID != "p-new" || got.SlotIndex != 2 {
			t.Errorf("slot = %+v, want the REST slot", got)
		}
		assertRESTAt(t, store, "printer_slots", now, mqttAt)
	})
	t.Run("materials", func(t *testing.T) {
		client := &snapshotClient{materials: []printago.Material{{ID: "m-new", Name: "PLA Basic", Type: "PLA"}}}
		store := printago.NewStore(client)
		store.SetNow(func() time.Time { return now })
		applyEntity(t, store, materialTopic, entityEnvelope("INSERT", "materials", `"m-old": {"id": "m-old", "name": "Old"}`, ""))
		mqttAt := store.MQTTAt("materials")

		store.RefreshMaterials(context.Background())

		if _, ok := store.Materials()["m-old"]; ok {
			t.Fatal("previous material was kept")
		}
		if got := store.Materials()["m-new"]; got.Name != "PLA Basic" || got.Type != "PLA" {
			t.Errorf("material = %+v, want the REST material", got)
		}
		assertRESTAt(t, store, "materials", now, mqttAt)
	})
	t.Run("material variants", func(t *testing.T) {
		client := &snapshotClient{variants: []printago.MaterialVariant{{ID: "v-new", MaterialID: "m-new", Name: "Magenta"}}}
		store := printago.NewStore(client)
		store.SetNow(func() time.Time { return now })
		applyEntity(t, store, variantTopic, entityEnvelope("INSERT", "material_variants", `"v-old": {"id": "v-old", "name": "Old"}`, ""))
		mqttAt := store.MQTTAt("material_variants")

		store.RefreshMaterialVariants(context.Background())

		if _, ok := store.MaterialVariants()["v-old"]; ok {
			t.Fatal("previous variant was kept")
		}
		if got := store.MaterialVariants()["v-new"]; got.Name != "Magenta" || got.MaterialID != "m-new" {
			t.Errorf("variant = %+v, want the REST variant", got)
		}
		assertRESTAt(t, store, "material_variants", now, mqttAt)
	})
}

func TestStoreRefreshPrintersKeepsMQTTWhenTouched(t *testing.T) {
	now := time.Date(2026, 11, 29, 16, 15, 0, 0, time.UTC)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	client := &snapshotClient{
		printers: []printago.Printer{{ID: "p-old", Name: "from-rest"}, {ID: "p-rest", Name: "Rest"}},
		blockGetPrinters: func() {
			once.Do(func() {
				close(entered)
				<-release
			})
		},
	}
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return now })
	applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p-old": {"id": "p-old", "name": "Old"}`, ""))

	done := startRefresh(t, entered, func() { store.RefreshPrinters(context.Background()) })
	applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p-live": {"id": "p-live", "name": "Live"}`, ""))
	close(release)
	waitSnapshot(t, done)

	if rows := store.Printers(); rows["p-old"].Name != "from-rest" || rows["p-live"].Name != "Live" || rows["p-rest"].Name != "Rest" {
		t.Fatalf("expected REST with live insert: %+v", rows)
	}
	if got := store.RESTAt("printers"); !got.Equal(now) {
		t.Errorf("RESTAt(printers) = %s, want %s", got, now)
	}
}

func TestStoreRefreshPartAssignmentsReplaces(t *testing.T) {
	now := time.Date(2026, 11, 29, 16, 20, 0, 0, time.UTC)
	part1 := "part-1"
	part2 := "part-2"
	empty := ""
	client := &snapshotClient{
		jobs: []printago.PrintJob{
			{ID: "j1", PartID: &part1, PartName: "one"},
			{ID: "j2", PartID: &part1, PartName: "again"},
			{ID: "j3", PartID: &part2, PartName: "two"},
			{ID: "j4", PartID: &empty, PartName: "none"},
			{ID: "j5", PartName: "nil-part"},
		},
		assignments: map[string][]printago.PartMaterialAssignment{
			"part-1": {{ID: "a-old", PartID: "part-1", MaterialID: "m-old"}},
			"part-2": {{ID: "a-old-2", PartID: "part-2"}},
		},
	}
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return now })
	store.Connected(context.Background())
	client.mu.Lock()
	client.assignments = map[string][]printago.PartMaterialAssignment{
		"part-1": {
			{ID: "a-new", PartID: "part-1", MaterialID: "m-new"},
			{ID: "a-new-b", PartID: "part-1", Priority: 2},
		},
		"part-2": {{ID: "a-new-2", PartID: "part-2", Priority: 3}},
	}
	client.calls = nil
	client.mu.Unlock()

	store.RefreshPartAssignments(context.Background())

	gotParts := map[string]int{}
	for _, call := range client.snapshotCalls() {
		if call.method == "GetPartMaterialAssignments" {
			gotParts[call.partID]++
		}
	}
	if gotParts["part-1"] != 1 || gotParts["part-2"] != 1 || len(gotParts) != 2 {
		t.Fatalf("part assignment calls = %+v, want part-1 and part-2 once", client.snapshotCalls())
	}
	if _, ok := store.PartMaterialAssignments()["a-old"]; ok {
		t.Fatal("previous assignment was kept")
	}
	if _, ok := store.PartMaterialAssignments()["part-1"]; ok {
		t.Fatal("assignment was stored by partId")
	}
	if got := store.PartMaterialAssignments()["a-new"]; got.PartID != "part-1" || got.MaterialID != "m-new" {
		t.Errorf("a-new = %+v, want part-1 material m-new", got)
	}
	if got := store.PartMaterialAssignments()["a-new-b"]; got.Priority != 2 {
		t.Errorf("a-new-b = %+v, want priority 2", got)
	}
	if got := store.PartMaterialAssignments()["a-new-2"]; got.PartID != "part-2" || got.Priority != 3 {
		t.Errorf("a-new-2 = %+v, want part-2 priority 3", got)
	}
	if got := store.RESTAt("part_material_assignments"); !got.Equal(now) {
		t.Errorf("assignment RESTAt = %s, want %s", got, now)
	}
}

func TestStoreRefreshPartAssignmentsKeepsMQTTWhenTouched(t *testing.T) {
	first := time.Date(2026, 11, 29, 16, 25, 0, 0, time.UTC)
	second := first.Add(time.Minute)
	part1 := "part-1"
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	client := &snapshotClient{
		jobs: []printago.PrintJob{{ID: "j1", PartID: &part1, PartName: "one"}},
		assignments: map[string][]printago.PartMaterialAssignment{
			"part-1": {{ID: "a-old", PartID: "part-1", MaterialID: "m-old"}},
		},
	}
	current := first
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return current })
	store.Connected(context.Background())
	current = second
	client.mu.Lock()
	client.assignments = map[string][]printago.PartMaterialAssignment{
		"part-1": {{ID: "a-rest", PartID: "part-1", MaterialID: "m-rest"}},
	}
	client.calls = nil
	client.blockGetAssignments = func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	client.mu.Unlock()

	done := startRefresh(t, entered, func() { store.RefreshPartAssignments(context.Background()) })
	applyEntity(t, store, assignmentTopic, entityEnvelope("INSERT", "part_material_assignments", `"a-live": {"id": "a-live", "partId": "part-1", "materialId": "m-live"}`, ""))
	close(release)
	waitSnapshot(t, done)

	if rows := store.PartMaterialAssignments(); len(rows) != 2 || rows["a-rest"].MaterialID != "m-rest" {
		t.Fatalf("expected REST with live insert: %+v", rows)
	}
	if got := store.PartMaterialAssignments()["a-live"]; got.PartID != "part-1" || got.MaterialID != "m-live" {
		t.Errorf("a-live = %+v, want the MQTT assignment", got)
	}
	if got := store.RESTAt("part_material_assignments"); !got.Equal(second) {
		t.Errorf("assignment RESTAt = %s, want %s", got, second)
	}
}

func TestStoreRefreshFailureKeepsRows(t *testing.T) {
	first := time.Date(2026, 11, 29, 16, 30, 0, 0, time.UTC)
	second := first.Add(time.Minute)
	partID := "part-1"
	client := &snapshotClient{
		jobs: []printago.PrintJob{{
			ID: "job1", PartID: &partID, PartName: "clip", PartBuild: &printago.PartBuild{ID: "build-1"},
		}},
	}
	current := first
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return current })
	store.RefreshPrintJobs(context.Background())

	current = second
	client.mu.Lock()
	client.jobs = []printago.PrintJob{{
		ID: "job2", PartID: &partID, PartName: "hook", PartBuild: &printago.PartBuild{ID: "build-2"},
	}}
	client.jobsErr = errors.New("print jobs unavailable")
	client.mu.Unlock()

	store.RefreshPrintJobs(context.Background())

	if _, ok := store.PrintJobs()["job2"]; ok {
		t.Fatal("failed print job read was stored")
	}
	got := storedPrintJob(t, store, "job1")
	if got.PartName != "clip" || got.PartBuild == nil || got.PartBuild.ID != "build-1" {
		t.Errorf("job = %+v, want the previous job", got)
	}
	if got := store.RESTAt("print_jobs"); !got.Equal(first) {
		t.Errorf("RESTAt(print_jobs) = %s, want previous %s", got, first)
	}
	if got := store.PartBuildAt(); !got.Equal(first) {
		t.Errorf("partBuildAt = %s, want previous %s", got, first)
	}
	jobs, err := store.GetPrintJobs(context.Background())
	if err != nil {
		t.Fatalf("GetPrintJobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].ID != "job1" || jobs[0].PartName != "clip" {
		t.Fatalf("GetPrintJobs = %+v, want the stored job", jobs)
	}
}

func TestStoreRefreshFailureBeforeLoadRemembersError(t *testing.T) {
	first := errors.New("print jobs unavailable")
	client := &snapshotClient{jobsErr: first}
	store := printago.NewStore(client)

	store.RefreshPrintJobs(context.Background())

	_, err := store.GetPrintJobs(context.Background())
	if err == nil || err.Error() != first.Error() {
		t.Fatalf("GetPrintJobs error = %v, want %v", err, first)
	}
	client.mu.Lock()
	client.jobsErr = errors.New("still down")
	client.mu.Unlock()

	store.RefreshPrintJobs(context.Background())

	_, err = store.GetPrintJobs(context.Background())
	if err == nil || err.Error() != first.Error() {
		t.Fatalf("GetPrintJobs error = %v, want the first REST error %v", err, first)
	}
	if got := store.RESTAt("print_jobs"); !got.IsZero() {
		t.Errorf("RESTAt(print_jobs) = %s, want unset", got)
	}
	if got := store.PartBuildAt(); !got.IsZero() {
		t.Errorf("partBuildAt = %s, want unset", got)
	}
}

func TestStoreRefreshPrinterFailureKeepsRows(t *testing.T) {
	first := time.Date(2026, 11, 29, 16, 35, 0, 0, time.UTC)
	second := first.Add(time.Minute)
	client := &snapshotClient{
		printers: []printago.Printer{{ID: "p1", Name: "Old", Tags: []string{"filament_pla"}}},
	}
	current := first
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return current })
	store.RefreshPrinters(context.Background())

	current = second
	client.mu.Lock()
	client.printers = []printago.Printer{{ID: "p-bad", Name: "Nope"}}
	client.printersErr = errors.New("printers unavailable")
	client.mu.Unlock()

	store.RefreshPrinters(context.Background())

	if _, ok := store.Printers()["p-bad"]; ok {
		t.Fatal("failed printer read was stored")
	}
	if got := store.Printers()["p1"]; got.Name != "Old" || len(got.Tags) != 1 || got.Tags[0] != "filament_pla" {
		t.Errorf("printer = %+v, want the previous printer", got)
	}
	if got := store.RESTAt("printers"); !got.Equal(first) {
		t.Errorf("RESTAt(printers) = %s, want previous %s", got, first)
	}
	printers, err := store.GetPrinters(context.Background())
	if err != nil {
		t.Fatalf("GetPrinters: %v", err)
	}
	if len(printers) != 1 || printers[0].ID != "p1" || printers[0].Name != "Old" {
		t.Fatalf("GetPrinters = %+v, want the stored printer", printers)
	}
}

func TestStoreRefreshPartAssignmentsFailureKeepsRows(t *testing.T) {
	first := time.Date(2026, 11, 29, 16, 40, 0, 0, time.UTC)
	second := first.Add(time.Minute)
	part1 := "part-1"
	part2 := "part-2"
	client := &snapshotClient{
		jobs: []printago.PrintJob{
			{ID: "j1", PartID: &part1},
			{ID: "j2", PartID: &part2},
		},
		assignments: map[string][]printago.PartMaterialAssignment{
			"part-1": {{ID: "a1", PartID: "part-1", MaterialID: "m1"}},
			"part-2": {{ID: "a2", PartID: "part-2", MaterialID: "m2"}},
		},
	}
	current := first
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return current })
	store.Connected(context.Background())

	current = second
	client.mu.Lock()
	client.assignments = map[string][]printago.PartMaterialAssignment{
		"part-1": {{ID: "a-new", PartID: "part-1"}},
	}
	client.assignmentErr = map[string]error{"part-2": errors.New("part-2 unavailable")}
	client.mu.Unlock()

	store.RefreshPartAssignments(context.Background())

	if _, ok := store.PartMaterialAssignments()["a-new"]; !ok {
		t.Fatal("lost successful part during partial failure")
	}
	got, ok := store.PartMaterialAssignments()["a2"]
	if !ok || got.PartID != "part-2" || got.MaterialID != "m2" {
		t.Errorf("a2 = %+v present %v, want the previous assignment", got, ok)
	}
	if got := store.RESTAt("part_material_assignments"); !got.Equal(first) {
		t.Errorf("assignment RESTAt = %s, want previous %s", got, first)
	}
}

func TestStoreRefreshActivePrintJobs(t *testing.T) {
	failedID := "job-failed"
	printingID := "job-printing"
	againID := "job-failed"
	emptyID := ""
	partFailed := "part-failed"
	partPrinting := "part-printing"
	ctx := context.Background()
	client := &snapshotClient{
		printers: []printago.Printer{
			{ID: "p-nil", Name: "Nil"},
			{ID: "p-empty", Name: "Empty", PrintingJobID: &emptyID},
			{ID: "p-printing", Name: "Printing", PrintingJobID: &printingID},
			{ID: "p-failed", Name: "Failed", PrintingJobID: &failedID},
			{ID: "p-again", Name: "Again", PrintingJobID: &againID},
		},
		activeJobs: []printago.PrintJob{{
			ID: printingID, PartName: "live", Status: "printing", QueueOrder: 2, PartID: &partPrinting,
		}},
		jobsByID: map[string]printago.PrintJob{
			failedID: {ID: failedID, PartName: "broken", Status: "failed", QueueOrder: 1, PartID: &partFailed},
		},
	}
	now := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return now })

	_, err := store.GetActivePrintJobs(ctx)
	assertNotLoaded(t, err, "active print jobs not loaded")

	store.RefreshPrinters(ctx)
	calls := countChanges(store)
	client.mu.Lock()
	client.calls = nil
	client.mu.Unlock()

	store.RefreshActivePrintJobs(ctx)

	got, err := store.GetActivePrintJobs(ctx)
	if err != nil {
		t.Fatalf("GetActivePrintJobs: %v", err)
	}
	if ids := printJobIDs(got); !reflect.DeepEqual(ids, []string{failedID, printingID}) {
		t.Fatalf("ids = %v, want job-failed then job-printing", ids)
	}
	if got[0].PartName != "broken" || got[0].Status != "failed" || got[1].PartName != "live" {
		t.Fatalf("jobs = %+v, want the failed body and the active list row", got)
	}
	if calls() != 1 {
		t.Fatalf("OnChange calls = %d, want 1", calls())
	}
	if got := store.RESTAt("active_print_jobs"); !got.Equal(now) {
		t.Errorf("RESTAt(active_print_jobs) = %s, want %s", got, now)
	}
	printCalls := printJobCalls(client)
	if len(printCalls) != 1 || printCalls[0] != failedID {
		t.Fatalf("GetPrintJob calls = %v, want one call for job-failed", printCalls)
	}
	if callCount(client.snapshotCalls(), "GetActivePrintJobs") != 1 {
		t.Fatalf("GetActivePrintJobs calls = %d, want 1", callCount(client.snapshotCalls(), "GetActivePrintJobs"))
	}
	assertNoTelemetryFetch(t, client)

	client.mu.Lock()
	client.calls = nil
	client.mu.Unlock()
	store.Connected(ctx)
	connected := client.snapshotCalls()
	if !callOrderHas(connected, "GetPrintJobs", "GetActivePrintJobs") {
		t.Fatalf("calls = %+v, want GetActivePrintJobs after GetPrintJobs", connected)
	}
	if printJobCalls(client) == nil || printJobCalls(client)[0] != failedID {
		t.Fatalf("snapshot GetPrintJob calls = %v, want job-failed", printJobCalls(client))
	}
	active := activeByID(t, store)
	if active[failedID].Status != "failed" || active[printingID].PartName != "live" {
		t.Fatalf("snapshot active jobs = %+v, want both rows", active)
	}
	assertNoTelemetryFetch(t, client)
}

func TestStoreRefreshActivePrintJobsUsesStoredPrinterWhenReadFails(t *testing.T) {
	client := &snapshotClient{
		printersErr: errors.New("printers down"),
		jobsByID: map[string]printago.PrintJob{
			"job-failed": {ID: "job-failed", PartName: "broken", Status: "failed", QueueOrder: 1},
		},
	}
	store := printago.NewStore(client)
	applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p1": {"id": "p1", "name": "A", "printingJobId": "job-failed"}`, ""))

	store.Connected(context.Background())

	if printCalls := printJobCalls(client); len(printCalls) != 1 || printCalls[0] != "job-failed" {
		t.Fatalf("GetPrintJob calls = %v, want job-failed from the stored printer", printCalls)
	}
	active := activeByID(t, store)
	if active["job-failed"].PartName != "broken" || active["job-failed"].Status != "failed" {
		t.Fatalf("active jobs = %+v, want the stored printer's job", active)
	}
	if store.Printers()["p1"].Name != "A" {
		t.Fatalf("printer = %+v, want the stored printer kept", store.Printers()["p1"])
	}
	assertNoTelemetryFetch(t, client)
}

func TestStoreRefreshActivePrintJobsNotFound(t *testing.T) {
	missingAPI := "missing-api"
	client := &snapshotClient{
		printers: []printago.Printer{
			{ID: "p-api", PrintingJobID: &missingAPI},
		},
		activeJobs: []printago.PrintJob{{ID: "job-live", PartName: "live", Status: "printing", QueueOrder: 1}},
		printJobErr: map[string]error{
			missingAPI: &printago.APIError{Status: 404},
		},
	}
	now := time.Date(2026, 12, 9, 15, 5, 0, 0, time.UTC)
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return now })
	store.RefreshPrinters(context.Background())

	store.RefreshActivePrintJobs(context.Background())

	got, err := store.GetActivePrintJobs(context.Background())
	if err != nil {
		t.Fatalf("GetActivePrintJobs: %v", err)
	}
	if ids := printJobIDs(got); !reflect.DeepEqual(ids, []string{"job-live"}) {
		t.Fatalf("ids = %v, want only job-live", ids)
	}
	if got := store.RESTAt("active_print_jobs"); !got.Equal(now) {
		t.Errorf("RESTAt(active_print_jobs) = %s, want %s", got, now)
	}
	printCalls := printJobCalls(client)
	if len(printCalls) != 1 || printCalls[0] != missingAPI {
		t.Fatalf("GetPrintJob calls = %v, want %s", printCalls, missingAPI)
	}
	assertNoTelemetryFetch(t, client)
}

func TestStoreRefreshActivePrintJobsNon404Containing404KeepsPrevious(t *testing.T) {
	ctx := context.Background()
	printingID := "job-live"
	missingID := "job-404"
	loadedAt := time.Date(2026, 12, 9, 15, 7, 0, 0, time.UTC)
	cases := []struct {
		name string
		err  error
	}{
		{
			name: "api 500",
			err:  fmt.Errorf("GET /v1/print-jobs/%s?include=partBuild: %w", missingID, &printago.APIError{Status: 500}),
		},
		{
			name: "transport",
			err:  errors.New(`Get "https://api.printago.io/v1/print-jobs/job-404?include=partBuild": dial tcp: connection refused`),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := &snapshotClient{
				printers: []printago.Printer{{ID: "p-live", PrintingJobID: &printingID}},
				activeJobs: []printago.PrintJob{{
					ID: printingID, PartName: "live", Status: "printing", QueueOrder: 1,
				}},
			}
			store := printago.NewStore(client)
			store.SetNow(func() time.Time { return loadedAt })
			store.RefreshPrinters(ctx)
			store.RefreshActivePrintJobs(ctx)

			later := loadedAt.Add(time.Minute)
			store.SetNow(func() time.Time { return later })
			client.mu.Lock()
			client.printers = []printago.Printer{{ID: "p-live", PrintingJobID: &missingID}}
			client.activeJobs = []printago.PrintJob{{ID: "job-new", PartName: "nope", Status: "printing", QueueOrder: 1}}
			client.printJobErr = map[string]error{missingID: tc.err}
			client.mu.Unlock()
			store.RefreshPrinters(ctx)
			store.RefreshActivePrintJobs(ctx)

			got, err := store.GetActivePrintJobs(ctx)
			if err != nil {
				t.Fatalf("GetActivePrintJobs: %v, want the previous jobs", err)
			}
			if ids := printJobIDs(got); !reflect.DeepEqual(ids, []string{printingID}) {
				t.Fatalf("ids = %v, want the previous active job", ids)
			}
			if got := store.RESTAt("active_print_jobs"); !got.Equal(loadedAt) {
				t.Errorf("RESTAt(active_print_jobs) = %s, want previous %s", got, loadedAt)
			}
			assertNoTelemetryFetch(t, client)
		})
	}
}

func TestStoreRefreshActivePrintJobsErrorKeepsPrevious(t *testing.T) {
	first := errors.New("active down")
	ctx := context.Background()
	client := &snapshotClient{activeErr: first}
	store := printago.NewStore(client)
	calls := countChanges(store)

	store.RefreshActivePrintJobs(ctx)

	_, err := store.GetActivePrintJobs(ctx)
	if err == nil || err.Error() != first.Error() {
		t.Fatalf("GetActivePrintJobs error = %v, want %v", err, first)
	}
	if calls() != 0 {
		t.Fatalf("OnChange calls = %d, want 0", calls())
	}
	if got := store.RESTAt("active_print_jobs"); !got.IsZero() {
		t.Errorf("RESTAt(active_print_jobs) = %s, want unset", got)
	}
	if sawCall(client, "GetPrintJob") {
		t.Fatal("GetPrintJob ran after GetActivePrintJobs failed")
	}

	client.mu.Lock()
	client.activeErr = errors.New("still down")
	client.mu.Unlock()
	store.RefreshActivePrintJobs(ctx)
	_, err = store.GetActivePrintJobs(ctx)
	if err == nil || err.Error() != first.Error() {
		t.Fatalf("GetActivePrintJobs error = %v, want the first REST error %v", err, first)
	}

	printingID := "job-printing"
	otherID := "job-other"
	printStore := printago.NewStore(&snapshotClient{
		printers:   []printago.Printer{{ID: "p-other", PrintingJobID: &otherID}},
		activeJobs: []printago.PrintJob{{ID: printingID, PartName: "live", Status: "printing", QueueOrder: 1}},
		printJobErr: map[string]error{
			otherID: &printago.APIError{Status: 500},
		},
	})
	printStore.RefreshPrinters(ctx)
	printCalls := countChanges(printStore)
	printStore.RefreshActivePrintJobs(ctx)
	_, err = printStore.GetActivePrintJobs(ctx)
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("GetActivePrintJobs error = %v, want the print-job error", err)
	}
	if printCalls() != 0 {
		t.Fatalf("OnChange calls = %d, want 0 after a print-job error", printCalls())
	}
	if got := printStore.RESTAt("active_print_jobs"); !got.IsZero() {
		t.Errorf("RESTAt(active_print_jobs) = %s, want unset", got)
	}

	loadedAt := time.Date(2026, 12, 9, 15, 6, 0, 0, time.UTC)
	store.SetNow(func() time.Time { return loadedAt })
	client.mu.Lock()
	client.activeErr = nil
	client.activeJobs = []printago.PrintJob{{ID: printingID, PartName: "live", Status: "printing", QueueOrder: 1}}
	client.printers = []printago.Printer{{ID: "p-other", PrintingJobID: &otherID}}
	client.printJobErr = nil
	client.jobsByID = map[string]printago.PrintJob{
		otherID: {ID: otherID, PartName: "other", Status: "failed", QueueOrder: 2},
	}
	client.mu.Unlock()
	store.RefreshPrinters(ctx)
	store.RefreshActivePrintJobs(ctx)
	got, err := store.GetActivePrintJobs(ctx)
	if err != nil {
		t.Fatalf("GetActivePrintJobs: %v", err)
	}
	if ids := printJobIDs(got); !reflect.DeepEqual(ids, []string{printingID, otherID}) {
		t.Fatalf("ids = %v, want both jobs", ids)
	}

	later := loadedAt.Add(time.Minute)
	store.SetNow(func() time.Time { return later })
	client.mu.Lock()
	client.activeErr = errors.New("later down")
	client.activeJobs = []printago.PrintJob{{ID: "job-new", PartName: "nope", Status: "printing"}}
	client.mu.Unlock()
	before := calls()
	store.RefreshActivePrintJobs(ctx)
	if calls() != before {
		t.Fatalf("OnChange calls = %d, want %d", calls(), before)
	}
	got, err = store.GetActivePrintJobs(ctx)
	if err != nil {
		t.Fatalf("GetActivePrintJobs: %v", err)
	}
	if ids := printJobIDs(got); !reflect.DeepEqual(ids, []string{printingID, otherID}) {
		t.Fatalf("ids = %v, want the previous active jobs", ids)
	}
	if got := store.RESTAt("active_print_jobs"); !got.Equal(loadedAt) {
		t.Errorf("RESTAt(active_print_jobs) = %s, want previous %s", got, loadedAt)
	}

	client.mu.Lock()
	client.activeErr = nil
	client.activeJobs = nil
	client.printers = nil
	client.mu.Unlock()
	store.RefreshPrinters(ctx)
	emptyAt := later.Add(time.Minute)
	store.SetNow(func() time.Time { return emptyAt })
	store.RefreshActivePrintJobs(ctx)
	got, err = store.GetActivePrintJobs(ctx)
	if err != nil {
		t.Fatalf("GetActivePrintJobs: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("jobs = %+v, want an empty map", got)
	}
	if got := store.RESTAt("active_print_jobs"); !got.Equal(emptyAt) {
		t.Errorf("RESTAt(active_print_jobs) = %s, want %s", got, emptyAt)
	}
	assertNoTelemetryFetch(t, client)
}

func TestStoreRefreshActivePrintJobsKeepsTouchedDuringRead(t *testing.T) {
	now := time.Date(2026, 12, 9, 15, 10, 0, 0, time.UTC)
	restThumb := "https://cdn.example/rest-part.png"
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	client := &snapshotClient{
		activeJobs: []printago.PrintJob{
			{
				ID: "job-touch", PartName: "from-rest", Status: "printing", QueueOrder: 1,
				PartBuild: &printago.PartBuild{ID: "build-rest"}, ThumbnailURI: &restThumb,
			},
			{ID: "job-quiet", PartName: "quiet-rest", Status: "paused", PartBuild: &printago.PartBuild{ID: "build-quiet"}},
			{ID: "job-plain", PartName: "plain-rest", Status: "printing", PartBuild: &printago.PartBuild{ID: "build-plain-rest"}},
			{ID: "job-added", PartName: "added", Status: "sending-to-printer"},
		},
		blockGetActiveJobs: func() {
			once.Do(func() {
				close(entered)
				<-release
			})
		},
	}
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return now })
	insertPrintJob(t, store, "job-touch", `{"id":"job-touch","partName":"old","status":"printing","queueOrder":2,"partBuild":{"id":"build-old"}}`)
	insertPrintJob(t, store, "job-drop", `{"id":"job-drop","partName":"drop","status":"printing"}`)
	insertPrintJob(t, store, "job-quiet", `{"id":"job-quiet","partName":"quiet-old","status":"paused","partBuild":{"id":"build-quiet-old"}}`)
	insertPrintJob(t, store, "job-plain", `{"id":"job-plain","partName":"plain-old","status":"printing"}`)

	done := startRefresh(t, entered, func() { store.RefreshActivePrintJobs(context.Background()) })
	applyPrintJobs(t, store, `{
		"action": "UPDATE",
		"entityType": "print_jobs",
		"entities": {"job-touch": {"id": "job-touch", "partName": "from-mqtt", "status": "printing", "queueOrder": 4}},
		"changes": {}
	}`)
	insertPrintJob(t, store, "job-live", `{"id":"job-live","partName":"live","status":"failed","label":"mqtt"}`)
	applyPrintJobs(t, store, `{
		"action": "DELETE",
		"entityType": "print_jobs",
		"entities": {"job-plain": {}},
		"changes": {}
	}`)
	close(release)
	waitSnapshot(t, done)

	active := activeByID(t, store)
	touched := active["job-touch"]
	if touched.PartName != "from-mqtt" || touched.QueueOrder != 4 || touched.Status != "printing" {
		t.Errorf("job-touch = partName %q queueOrder %d status %q, want from-mqtt, 4, printing", touched.PartName, touched.QueueOrder, touched.Status)
	}
	if touched.PartBuild == nil || touched.PartBuild.ID != "build-old" || touched.ThumbnailURI != nil {
		t.Errorf("stale REST overwrote preview: %+v", touched)
	}
	quiet := active["job-quiet"]
	if quiet.PartName != "quiet-rest" || quiet.PartBuild == nil || quiet.PartBuild.ID != "build-quiet" {
		t.Errorf("job-quiet = %+v, want the REST job", quiet)
	}
	if _, ok := active["job-drop"]; ok {
		t.Fatal("job-drop was kept")
	}
	if _, ok := active["job-plain"]; ok {
		t.Fatal("job-plain deleted during the fetch was restored")
	}
	if active["job-live"].PartName != "live" || active["job-live"].Label != "mqtt" || active["job-live"].Status != "failed" {
		t.Fatalf("job-live = %+v, want the MQTT job", active["job-live"])
	}
	if active["job-added"].PartName != "added" || active["job-added"].Status != "sending-to-printer" {
		t.Fatalf("job-added = %+v, want the REST job", active["job-added"])
	}
	if got := store.RESTAt("active_print_jobs"); !got.Equal(now) {
		t.Errorf("RESTAt(active_print_jobs) = %s, want %s", got, now)
	}
	if storedHas(store, "job-drop") {
		t.Fatal("non-pending job in queue")
	}
	assertNoTelemetryFetch(t, client)
}

func TestStoreRefreshActivePrintJobsPendingMergeKeepsRows(t *testing.T) {
	client := &snapshotClient{
		jobs: []printago.PrintJob{{ID: "pending-1", PartName: "queue", Status: "pending", QueueOrder: 1}},
	}
	store := printago.NewStore(client)
	insertPrintJob(t, store, "active-1", jobObject("active-1", "plate", "printing", 5))

	store.RefreshPrintJobs(context.Background())

	if _, ok := store.PrintJobs()["active-1"]; ok {
		t.Fatal("active-1 stayed in the pending map")
	}
	active := activeByID(t, store)
	if active["active-1"].PartName != "plate" || active["active-1"].Status != "printing" {
		t.Fatalf("active jobs = %+v, want active-1 kept", active)
	}
	assertNoTelemetryFetch(t, client)
}

func TestStoreRefreshActivePrintJobsPartIDs(t *testing.T) {
	partPending := "part-pending"
	partActive := "part-active"
	partShared := "part-shared"
	first := time.Date(2026, 12, 9, 15, 20, 0, 0, time.UTC)
	second := first.Add(time.Minute)
	client := &snapshotClient{
		jobs: []printago.PrintJob{
			{ID: "pending", PartID: &partPending, Status: "pending"},
			{ID: "shared", PartID: &partShared, Status: "pending"},
		},
		assignments: map[string][]printago.PartMaterialAssignment{
			partPending: {{ID: "a-pending", PartID: partPending, MaterialID: "m-old"}},
			partShared:  {{ID: "a-shared", PartID: partShared, MaterialID: "m-old"}},
			partActive:  {{ID: "a-active", PartID: partActive, MaterialID: "m-old"}},
		},
	}
	current := first
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return current })
	ctx := context.Background()
	store.RefreshPrintJobs(ctx)
	store.RefreshPartAssignments(ctx)
	insertPrintJob(t, store, "active-only", `{
		"id": "active-only",
		"partId": "part-active",
		"partName": "plate",
		"status": "printing"
	}`)
	insertPrintJob(t, store, "active-shared", `{
		"id": "active-shared",
		"partId": "part-shared",
		"partName": "shared-plate",
		"status": "paused"
	}`)
	store.RefreshPrintJobs(ctx)

	client.mu.Lock()
	client.calls = nil
	client.mu.Unlock()
	store.RefreshPartAssignments(ctx)

	gotParts := map[string]int{}
	for _, call := range client.snapshotCalls() {
		if call.method == "GetPartMaterialAssignments" {
			gotParts[call.partID]++
		}
	}
	if gotParts[partPending] != 1 || gotParts[partActive] != 1 || gotParts[partShared] != 1 || len(gotParts) != 3 {
		t.Fatalf("part assignment calls = %+v, want each of part-pending, part-active, and part-shared once", client.snapshotCalls())
	}
	missing, err := store.GetPartMaterialAssignments(ctx, "missing")
	if err != nil || missing == nil || len(missing) != 0 {
		t.Fatalf("unknown part = %#v, %v, want an empty slice and nil error", missing, err)
	}

	current = second
	client.mu.Lock()
	client.assignments = map[string][]printago.PartMaterialAssignment{
		partPending: {{ID: "a-new", PartID: partPending}},
		partShared:  {{ID: "a-shared-new", PartID: partShared}},
		partActive:  {{ID: "a-active-new", PartID: partActive}},
	}
	client.assignmentErr = map[string]error{partActive: errors.New("part-active unavailable")}
	client.mu.Unlock()

	store.RefreshPartAssignments(ctx)

	if _, ok := store.PartMaterialAssignments()["a-new"]; !ok {
		t.Fatal("lost successful part during partial failure")
	}
	if got := store.PartMaterialAssignments()["a-active"]; got.PartID != partActive || got.MaterialID != "m-old" {
		t.Errorf("a-active = %+v, want the previous assignment", got)
	}
	if got := store.RESTAt("part_material_assignments"); !got.Equal(first) {
		t.Errorf("assignment RESTAt = %s, want previous %s", got, first)
	}
	assertNoTelemetryFetch(t, client)
}

func TestStoreRefreshActivePrintJobsConnectUnionsActivePartIDs(t *testing.T) {
	partPending := "part-pending"
	partActive := "part-active"
	partShared := "part-shared"
	ctx := context.Background()
	client := &snapshotClient{
		jobs: []printago.PrintJob{
			{ID: "pending", PartID: &partPending, Status: "pending"},
			{ID: "shared-pending", PartID: &partShared, Status: "pending"},
		},
		activeJobs: []printago.PrintJob{
			{ID: "active-only", PartID: &partActive, Status: "printing", QueueOrder: 1},
			{ID: "active-shared", PartID: &partShared, Status: "paused", QueueOrder: 2},
		},
		assignments: map[string][]printago.PartMaterialAssignment{
			partPending: {{ID: "a-pending", PartID: partPending, MaterialID: "m1"}},
			partActive:  {{ID: "a-active", PartID: partActive, MaterialID: "m1"}},
			partShared:  {{ID: "a-shared", PartID: partShared, MaterialID: "m1"}},
		},
	}
	store := printago.NewStore(client)

	store.Connected(ctx)

	if got := partAssignmentCalls(client); got[partPending] != 1 || got[partActive] != 1 || got[partShared] != 1 || len(got) != 3 {
		t.Fatalf("part assignment calls = %+v, want part-pending, part-active, and part-shared once", client.snapshotCalls())
	}
	if store.PartMaterialAssignments()["a-active"].PartID != partActive {
		t.Fatalf("assignments = %+v, want the active-only assignment", store.PartMaterialAssignments())
	}
	assertNoTelemetryFetch(t, client)

	client.mu.Lock()
	client.calls = nil
	client.assignments = map[string][]printago.PartMaterialAssignment{
		partPending: {{ID: "a-pending-2", PartID: partPending, MaterialID: "m2"}},
		partActive:  {{ID: "a-active-2", PartID: partActive, MaterialID: "m2"}},
		partShared:  {{ID: "a-shared-2", PartID: partShared, MaterialID: "m2"}},
	}
	client.mu.Unlock()

	store.Connected(ctx)

	if got := partAssignmentCalls(client); got[partActive] != 1 {
		t.Fatalf("second connect part calls = %+v, want part-active once", client.snapshotCalls())
	}
	if got := store.PartMaterialAssignments()["a-active-2"]; got.PartID != partActive || got.MaterialID != "m2" {
		t.Fatalf("a-active-2 = %+v, want the active-only assignment after the second connect", got)
	}
	if _, ok := store.PartMaterialAssignments()["a-active"]; ok {
		t.Fatal("second connect kept the first active-only assignment")
	}
	assertNoTelemetryFetch(t, client)
}

func TestStoreRefreshActivePrintJobsConnectUsesStoredActivePartIDs(t *testing.T) {
	partPending := "part-pending"
	partActive := "part-active"
	ctx := context.Background()
	client := &snapshotClient{
		jobs:       []printago.PrintJob{{ID: "pending", PartID: &partPending, Status: "pending"}},
		activeJobs: []printago.PrintJob{{ID: "active-only", PartID: &partActive, Status: "printing", QueueOrder: 1}},
		assignments: map[string][]printago.PartMaterialAssignment{
			partPending: {{ID: "a-pending", PartID: partPending, MaterialID: "m-old"}},
			partActive:  {{ID: "a-active", PartID: partActive, MaterialID: "m-old"}},
		},
	}
	store := printago.NewStore(client)
	store.RefreshActivePrintJobs(ctx)
	store.RefreshPrintJobs(ctx)
	store.RefreshPartAssignments(ctx)
	if store.PartMaterialAssignments()["a-active"].MaterialID != "m-old" {
		t.Fatalf("assignments = %+v, want the stored active assignment", store.PartMaterialAssignments())
	}
	assertNoTelemetryFetch(t, client)

	client.mu.Lock()
	client.calls = nil
	client.activeErr = errors.New("active down")
	client.assignments = map[string][]printago.PartMaterialAssignment{
		partPending: {{ID: "a-pending-2", PartID: partPending, MaterialID: "m2"}},
		partActive:  {{ID: "a-active-2", PartID: partActive, MaterialID: "m2"}},
	}
	client.mu.Unlock()

	store.Connected(ctx)

	if got := partAssignmentCalls(client); got[partPending] != 1 || got[partActive] != 1 || len(got) != 2 {
		t.Fatalf("part assignment calls = %+v, want part-pending and the stored part-active once", client.snapshotCalls())
	}
	if got := store.PartMaterialAssignments()["a-active-2"]; got.PartID != partActive || got.MaterialID != "m2" {
		t.Fatalf("a-active-2 = %+v, want the stored active part's assignment", got)
	}
	active := activeByID(t, store)
	if active["active-only"].PartID == nil || *active["active-only"].PartID != partActive {
		t.Fatalf("active jobs = %+v, want the stored active job kept", active)
	}
	assertNoTelemetryFetch(t, client)
}

func partAssignmentCalls(client *snapshotClient) map[string]int {
	got := map[string]int{}
	for _, call := range client.snapshotCalls() {
		if call.method == "GetPartMaterialAssignments" {
			got[call.partID]++
		}
	}
	return got
}

func TestStoreRefreshActivePrintJobsStaleReadDoesNotWrite(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	client := &snapshotClient{
		activeJobs:         []printago.PrintJob{{ID: "job-refresh", PartName: "refresh", Status: "printing"}},
		blockGetActiveJobs: blockFirstCall(entered, release),
	}
	store, now, calls := newStaleRefreshStore(t, client)
	done := startRefresh(t, entered, func() { store.RefreshActivePrintJobs(context.Background()) })
	snapshotAt := time.Date(2026, 12, 9, 18, 1, 0, 0, time.UTC)
	*now = snapshotAt
	client.mu.Lock()
	client.activeJobs = []printago.PrintJob{{ID: "job-snap", PartName: "snap", Status: "paused"}}
	client.activeErr = errors.New("snapshot down")
	client.mu.Unlock()
	store.Connected(context.Background())
	after := calls()
	*now = snapshotAt.Add(time.Minute)
	close(release)
	waitSnapshot(t, done)

	if got := calls(); got != after {
		t.Fatalf("OnChange calls = %d, want %d with none from the refresh", got, after)
	}
	_, err := store.GetActivePrintJobs(context.Background())
	if err == nil || err.Error() != "snapshot down" {
		t.Fatalf("GetActivePrintJobs error = %v, want the snapshot error", err)
	}
	if _, ok := store.PrintJobs()["job-refresh"]; ok {
		t.Fatal("stale refresh stored job-refresh")
	}
	if got := store.RESTAt("active_print_jobs"); !got.IsZero() {
		t.Errorf("RESTAt(active_print_jobs) = %s, want unset", got)
	}
	assertNoTelemetryFetch(t, client)
}

func TestStoreRefreshLoopSkipsActivePrintJobs(t *testing.T) {
	client := loadedClient()
	store := printago.NewStore(client)
	ctx := context.Background()
	store.Connected(ctx)
	before := client.snapshotCalls()

	const interval = 40 * time.Millisecond
	store.SetRefreshEvery(interval, interval, time.Hour)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go store.Run(runCtx)

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		after := client.snapshotCalls()
		if callCount(after, "GetActivePrintJobs") != callCount(before, "GetActivePrintJobs") {
			t.Fatal("Run refreshed active print jobs")
		}
		if callCount(after, "GetPrintJob") != callCount(before, "GetPrintJob") {
			t.Fatal("Run called GetPrintJob")
		}
		if callCount(after, "GetPrintJobTelemetry") != callCount(before, "GetPrintJobTelemetry") {
			t.Fatal("Run called GetPrintJobTelemetry")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func printJobCalls(client *snapshotClient) []string {
	var ids []string
	for _, call := range client.snapshotCalls() {
		if call.method == "GetPrintJob" {
			ids = append(ids, call.partID)
		}
	}
	return ids
}

func callOrderHas(calls []snapshotCall, first, second string) bool {
	seenFirst := false
	for _, call := range calls {
		if call.method == first {
			seenFirst = true
		}
		if call.method == second && seenFirst {
			return true
		}
	}
	return false
}

const dataIsStale = "Data is stale"

func TestStoreDataStatusEmptyUntilEachCollectionSucceeds(t *testing.T) {
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	omitted := []string{"printers", "printer_slots", "materials", "material_variants", "print_jobs"}
	for _, skip := range omitted {
		t.Run(skip, func(t *testing.T) {
			store := printago.NewStore(loadedClient())
			clock := newClock(store, start)
			store.ConnectionLost()
			refreshExcept(store, skip)
			setClock(clock, start.Add(10*time.Minute))
			if got := store.DataStatusText(); got != "" {
				t.Fatalf("DataStatusText = %q, want empty while %s has never succeeded", got, skip)
			}
		})
	}
}

func TestStoreDataStatusEmptyWhenFresh(t *testing.T) {
	store := printago.NewStore(loadedClient())
	newClock(store, time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC))
	refreshExcept(store, "")
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q, want empty when every collection just succeeded", got)
	}
}

func TestStoreDataStatusIgnoresActiveClockUntilSuccess(t *testing.T) {
	start := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	store := printago.NewStore(loadedClient())
	clock := newClock(store, start)
	refreshExcept(store, "")
	setClock(clock, start.Add(-2*time.Minute))
	insertPrintJob(t, store, "job-active", jobObject("job-active", "plate", "printing", 1))
	setClock(clock, start.Add(2*time.Minute))
	refreshExcept(store, "")

	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q, want empty while active jobs have not succeeded", got)
	}
	if got := store.RESTAt("active_print_jobs"); !got.IsZero() {
		t.Fatalf("RESTAt(active_print_jobs) = %s, want unset", got)
	}
}

func TestStoreDataStatusActiveClockOlderThanMinute(t *testing.T) {
	start := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	client := loadedClient()
	client.activeJobs = []printago.PrintJob{{ID: "job-active", PartName: "plate", Status: "printing", QueueOrder: 1}}
	store := printago.NewStore(client)
	clock := newClock(store, start)
	store.Connected(context.Background())
	if store.ApplyPaused() {
		t.Fatal("apply stayed paused")
	}
	store.RefreshActivePrintJobs(context.Background())
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q, want empty just after the active refresh", got)
	}

	boundary := start.Add(time.Minute)
	setClock(clock, boundary)
	refreshExcept(store, "")
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q at exactly one minute, want empty", got)
	}
	setClock(clock, boundary.Add(time.Nanosecond))
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q, want empty when the active clock is past one minute", got)
	}

	freshMQTT := boundary.Add(time.Minute)
	setClock(clock, freshMQTT)
	applyPrintJobs(t, store, `{
		"action": "UPDATE",
		"entityType": "print_jobs",
		"entities": {"job-active": {"id": "job-active", "partName": "from-mqtt", "status": "printing"}},
		"changes": {}
	}`)
	refreshExcept(store, "")
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q, want empty after an active mqtt apply", got)
	}

	mqttBoundary := freshMQTT.Add(time.Minute)
	setClock(clock, mqttBoundary)
	refreshExcept(store, "")
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q at exactly one minute after the active mqtt clock, want empty", got)
	}
	setClock(clock, mqttBoundary.Add(time.Nanosecond))
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q, want empty when the active mqtt clock is past one minute", got)
	}
}

func TestStoreDataStatusUnpausedClocksStayEmpty(t *testing.T) {
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		skip     string
		interval time.Duration
	}{
		{name: "printers", skip: "printers", interval: time.Minute},
		{name: "slots", skip: "printer_slots", interval: time.Minute},
		{name: "part assignments", skip: "part_material_assignments", interval: time.Minute},
		{name: "part build", skip: "part_build", interval: time.Minute},
		{name: "materials", skip: "materials", interval: 5 * time.Minute},
		{name: "variants", skip: "material_variants", interval: 5 * time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := printago.NewStore(loadedClient())
			clock := newClock(store, start)
			store.Connected(context.Background())
			if store.ApplyPaused() {
				t.Fatal("apply stayed paused")
			}
			boundary := start.Add(tc.interval)
			setClock(clock, boundary)
			refreshExcept(store, tc.skip)
			if got := store.DataStatusText(); got != "" {
				t.Fatalf("DataStatusText = %q at exactly %s, want empty", got, tc.interval)
			}
			setClock(clock, boundary.Add(time.Nanosecond))
			if got := store.DataStatusText(); got != "" {
				t.Fatalf("DataStatusText = %q one nanosecond past %s, want empty", got, tc.interval)
			}
		})
	}
}

func TestStoreDataStatusIgnoresUnsetPartAssignmentClock(t *testing.T) {
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	store := printago.NewStore(loadedClient())
	clock := newClock(store, start)
	refreshExcept(store, "part_material_assignments")
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q, want empty when part assignments have no clock", got)
	}
	setClock(clock, start.Add(30*time.Second))
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q, want empty before a minute", got)
	}
	setClock(clock, start.Add(time.Minute+time.Nanosecond))
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q, want empty while part assignments have no clock", got)
	}
}

func TestStoreDataStatusPartAssignmentMQTTClock(t *testing.T) {
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	store := printago.NewStore(loadedClient())
	clock := newClock(store, start)
	store.Connected(context.Background())
	if store.ApplyPaused() {
		t.Fatal("apply stayed paused")
	}
	applyEntity(t, store, assignmentTopic, entityEnvelope("INSERT", "part_material_assignments", `"a-live": {"id": "a-live", "partId": "part-1", "materialId": "m-live"}`, ""))

	boundary := start.Add(time.Minute)
	setClock(clock, boundary)
	refreshExcept(store, "part_material_assignments")
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q, want empty when the part-assignment mqtt clock equals a minute", got)
	}
	setClock(clock, boundary.Add(time.Nanosecond))
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q, want empty when the part-assignment mqtt clock is past one minute", got)
	}
}

func TestStoreDataStatusUsesNewerClock(t *testing.T) {
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	t.Run("mqtt newer than rest", func(t *testing.T) {
		store := printago.NewStore(loadedClient())
		clock := newClock(store, start)
		store.Connected(context.Background())
		if store.ApplyPaused() {
			t.Fatal("apply stayed paused")
		}
		later := start.Add(2 * time.Minute)
		setClock(clock, later)
		applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", `"p1": {"id": "p1", "name": "MQTT"}`, ""))
		refreshExcept(store, "printers")
		if got := store.DataStatusText(); got != "" {
			t.Fatalf("DataStatusText = %q, want empty when mqttAt is newer than restAt", got)
		}
		setClock(clock, later.Add(time.Minute+time.Nanosecond))
		if got := store.DataStatusText(); got != "" {
			t.Fatalf("DataStatusText = %q, want empty when the mqtt clock is past one minute", got)
		}
	})

	t.Run("rest newer than mqtt", func(t *testing.T) {
		store := printago.NewStore(loadedClient())
		clock := newClock(store, start)
		applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p-mqtt": {"id": "p-mqtt", "name": "Old"}`, ""))
		restAt := start.Add(30 * time.Second)
		setClock(clock, restAt)
		store.Connected(context.Background())
		if store.ApplyPaused() {
			t.Fatal("apply stayed paused")
		}
		boundary := restAt.Add(time.Minute)
		setClock(clock, boundary)
		refreshExcept(store, "printers")
		if got := store.DataStatusText(); got != "" {
			t.Fatalf("DataStatusText = %q, want empty when the newer REST clock equals a minute", got)
		}
		setClock(clock, boundary.Add(time.Nanosecond))
		if got := store.DataStatusText(); got != "" {
			t.Fatalf("DataStatusText = %q, want empty when the newer REST clock is past one minute", got)
		}
	})
}

func TestStoreDataStatusPartBuildIgnoresPrintJobMQTT(t *testing.T) {
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	store := printago.NewStore(loadedClient())
	clock := newClock(store, start)
	store.Connected(context.Background())
	if store.ApplyPaused() {
		t.Fatal("apply stayed paused")
	}
	later := start.Add(time.Minute + time.Nanosecond)
	setClock(clock, later)
	refreshExcept(store, "part_build")
	applyPrintJobs(t, store, `{
		"action": "UPDATE",
		"entityType": "print_jobs",
		"entities": {"job1": {"partName": "from-mqtt"}},
		"changes": {}
	}`)
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q, want empty when partBuildAt is past one minute", got)
	}
}

func TestStoreDataStatusBrokerDown(t *testing.T) {
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()

	t.Run("later drop", func(t *testing.T) {
		store := printago.NewStore(loadedClient())
		clock := newClock(store, start)
		store.Connected(ctx)
		store.ConnectionLost()
		later := start.Add(10 * time.Second)
		setClock(clock, later)
		store.ConnectionLost()
		setClock(clock, later.Add(time.Minute))
		if got := store.DataStatusText(); got != "" {
			t.Fatalf("DataStatusText = %q at exactly one minute after the later drop, want empty", got)
		}
		setClock(clock, later.Add(time.Minute+time.Nanosecond))
		if got := store.DataStatusText(); got != dataIsStale {
			t.Fatalf("DataStatusText = %q, want %q more than one minute after the later drop", got, dataIsStale)
		}
	})

	t.Run("snapshot commit clears", func(t *testing.T) {
		client := loadedClient()
		store := printago.NewStore(client)
		clock := newClock(store, start)
		store.Connected(ctx)
		if store.Printers()["p1"].Name != "Alpha" {
			t.Fatalf("printer = %q, want Alpha", store.Printers()["p1"].Name)
		}
		store.ConnectionLost()
		aged := start.Add(time.Minute + time.Nanosecond)
		setClock(clock, aged)
		refreshExcept(store, "printers")
		client.mu.Lock()
		client.printersErr = errors.New("printers down")
		client.printers = []printago.Printer{{ID: "p1", Name: "Replacement"}}
		client.mu.Unlock()
		store.Connected(ctx)
		if store.ApplyPaused() {
			t.Fatal("snapshot left apply paused")
		}
		if store.Printers()["p1"].Name != "Alpha" {
			t.Fatalf("printer = %q, want the previous row", store.Printers()["p1"].Name)
		}
		if got := store.DataStatusText(); got != "" {
			t.Fatalf("DataStatusText = %q, want empty after the snapshot commits", got)
		}

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		client.blockGetPrinters = func() {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		client.mu.Lock()
		client.printersErr = nil
		client.mu.Unlock()
		done := make(chan struct{})
		go func() {
			defer close(done)
			store.Connected(ctx)
		}()
		waitSnapshot(t, entered)
		if got := store.DataStatusText(); got != "" {
			t.Fatalf("DataStatusText = %q, want empty during the next snapshot pause", got)
		}
		close(release)
		waitSnapshot(t, done)
		if store.ApplyPaused() {
			t.Fatal("snapshot left apply paused")
		}
		if got := store.DataStatusText(); got != "" {
			t.Fatalf("DataStatusText = %q, want empty after the next snapshot", got)
		}
	})

	t.Run("mismatch keeps the drop", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		var gate func()
		client := loadedClient()
		client.blockGetPrinters = func() {
			if gate != nil {
				gate()
			}
		}
		store := printago.NewStore(client)
		clock := newClock(store, start)
		store.Connected(ctx)
		store.ConnectionLost()
		later := start.Add(20 * time.Second)
		setClock(clock, later)
		var once sync.Once
		gate = func() {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			store.Connected(ctx)
		}()
		waitSnapshot(t, entered)
		store.ConnectionLost()
		close(release)
		waitSnapshot(t, done)
		if !store.ApplyPaused() {
			t.Fatal("mismatched snapshot unpaused apply")
		}
		mark := later.Add(time.Minute)
		setClock(clock, mark)
		refreshExcept(store, "")
		store.RefreshActivePrintJobs(ctx)
		if got := store.DataStatusText(); got != "" {
			t.Fatalf("DataStatusText = %q at exactly one minute after the later drop, want empty", got)
		}
		setClock(clock, mark.Add(time.Nanosecond))
		if got := store.DataStatusText(); got != dataIsStale {
			t.Fatalf("DataStatusText = %q, want %q; the mismatched snapshot left the drop in place", got, dataIsStale)
		}
	})

	t.Run("snapshot pause still stale", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		var gate func()
		client := loadedClient()
		client.blockGetPrinters = func() {
			if gate != nil {
				gate()
			}
		}
		store := printago.NewStore(client)
		clock := newClock(store, start)
		store.Connected(ctx)
		store.ConnectionLost()
		aged := start.Add(time.Minute + time.Nanosecond)
		setClock(clock, aged)
		refreshExcept(store, "")
		store.RefreshActivePrintJobs(ctx)
		if got := store.DataStatusText(); got != dataIsStale {
			t.Fatalf("DataStatusText = %q before the snapshot, want %q", got, dataIsStale)
		}
		var once sync.Once
		gate = func() {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			store.Connected(ctx)
		}()
		waitSnapshot(t, entered)
		if !store.ApplyPaused() {
			t.Fatal("apply was not paused during the snapshot")
		}
		if got := store.DataStatusText(); got != dataIsStale {
			t.Fatalf("DataStatusText = %q during the snapshot, want %q", got, dataIsStale)
		}
		close(release)
		waitSnapshot(t, done)
		if store.ApplyPaused() {
			t.Fatal("snapshot left apply paused")
		}
		if got := store.DataStatusText(); got != "" {
			t.Fatalf("DataStatusText = %q after the snapshot, want empty", got)
		}
	})

	t.Run("opening pause is not a drop", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		var gate func()
		client := loadedClient()
		client.blockGetPrinters = func() {
			if gate != nil {
				gate()
			}
		}
		store := printago.NewStore(client)
		clock := newClock(store, start)
		refreshExcept(store, "")
		if !store.ApplyPaused() {
			t.Fatal("NewStore left apply running")
		}
		setClock(clock, start.Add(10*time.Minute))
		if got := store.DataStatusText(); got != "" {
			t.Fatalf("DataStatusText = %q, want empty while only the opening pause is set", got)
		}
		store.Connected(ctx)
		if store.ApplyPaused() {
			t.Fatal("snapshot left apply paused")
		}
		if got := store.DataStatusText(); got != "" {
			t.Fatalf("DataStatusText = %q, want empty after the snapshot with no drop", got)
		}
		var once sync.Once
		gate = func() {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			store.Connected(ctx)
		}()
		waitSnapshot(t, entered)
		setClock(clock, start.Add(30*time.Minute))
		if got := store.DataStatusText(); got != "" {
			t.Fatalf("DataStatusText = %q, want empty during the snapshot pause with no drop", got)
		}
		close(release)
		waitSnapshot(t, done)
		if got := store.DataStatusText(); got != "" {
			t.Fatalf("DataStatusText = %q, want empty after the second snapshot", got)
		}
	})
}

func TestStoreDataStatusRefreshesDoNotChangeText(t *testing.T) {
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	client := loadedClient()
	client.activeJobs = []printago.PrintJob{{ID: "job-active", PartName: "plate", Status: "printing"}}
	store := printago.NewStore(client)
	clock := newClock(store, start)
	ctx := context.Background()
	store.Connected(ctx)
	store.RefreshActivePrintJobs(ctx)
	if store.ApplyPaused() {
		t.Fatal("apply stayed paused")
	}
	aged := start.Add(5*time.Minute + time.Nanosecond)
	setClock(clock, aged)
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q after the clocks aged, want empty", got)
	}
	store.RefreshPrintJobs(ctx)
	store.RefreshPrinters(ctx)
	store.RefreshPrinterSlots(ctx)
	store.RefreshMaterials(ctx)
	store.RefreshMaterialVariants(ctx)
	store.RefreshPartAssignments(ctx)
	store.RefreshActivePrintJobs(ctx)
	applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", `"p1": {"id": "p1", "name": "MQTT"}`, ""))
	if !store.PartBuildAt().Equal(aged) {
		t.Fatalf("partBuildAt = %s, want %s", store.PartBuildAt(), aged)
	}
	if !store.MQTTAt("printers").Equal(aged) {
		t.Fatalf("printer mqttAt = %s, want %s", store.MQTTAt("printers"), aged)
	}
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q after refresh and mqtt, want empty", got)
	}
}

func TestStoreRefreshLoopSuccessCallsOnChange(t *testing.T) {
	ctx := context.Background()
	store := printago.NewStore(loadedClient())
	calls := countChanges(store)
	store.RefreshPrinters(ctx)
	store.RefreshPrintJobs(ctx)
	store.RefreshPartAssignments(ctx)
	if got := calls(); got != 3 {
		t.Fatalf("OnChange calls = %d, want one per successful refresh", got)
	}
}

func TestStoreRefreshLoopFailureSkipsOnChange(t *testing.T) {
	ctx := context.Background()
	client := loadedClient()
	store := printago.NewStore(client)
	store.RefreshPrinters(ctx)
	store.RefreshPrintJobs(ctx)
	store.RefreshPartAssignments(ctx)
	calls := countChanges(store)

	client.mu.Lock()
	client.printersErr = errors.New("printers down")
	client.jobsErr = errors.New("jobs down")
	client.assignmentErr = map[string]error{"part-1": errors.New("assignments down")}
	client.mu.Unlock()
	store.RefreshPrinters(ctx)
	store.RefreshPrintJobs(ctx)
	store.RefreshPartAssignments(ctx)

	if got := calls(); got != 0 {
		t.Fatalf("OnChange calls = %d, want 0 after failed refreshes", got)
	}
	if got := store.Printers()["p1"].Name; got != "Alpha" {
		t.Fatalf("printer name = %q, want Alpha", got)
	}
	if _, ok := store.PrintJobs()["job1"]; !ok {
		t.Fatal("failed print-job refresh dropped the stored job")
	}
}

func TestStoreRefreshLoopWaitsForFirstInterval(t *testing.T) {
	client := loadedClient()
	store := printago.NewStore(client)
	ctx := context.Background()
	store.Connected(ctx)
	before := client.snapshotCalls()
	partBuildBefore := store.PartBuildAt()
	if partBuildBefore.IsZero() {
		t.Fatal("partBuildAt unset after connect")
	}
	calls := countChanges(store)
	partID := "part-1"
	client.mu.Lock()
	client.jobs = []printago.PrintJob{{
		ID:        "job-later",
		PartID:    &partID,
		PartName:  "later",
		PartBuild: &printago.PartBuild{ID: "build-later"},
	}}
	client.mu.Unlock()

	const interval = 200 * time.Millisecond
	store.SetRefreshEvery(interval, time.Hour, time.Hour)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		store.Run(runCtx)
		close(done)
	}()

	time.Sleep(interval / 5)
	if got := len(client.snapshotCalls()); got != len(before) {
		t.Fatalf("calls = %d, want %d before the first interval", got, len(before))
	}
	if _, err := store.GetPrintJob(ctx, "job-later"); err == nil {
		t.Fatal("pending read stored job-later before the first interval")
	}
	if !store.PartBuildAt().Equal(partBuildBefore) {
		t.Fatalf("partBuildAt = %s before the first interval, want %s", store.PartBuildAt(), partBuildBefore)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		job, err := store.GetPrintJob(ctx, "job-later")
		if err == nil && job.PartBuild != nil && job.PartBuild.ID == "build-later" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return")
	}
	job, err := store.GetPrintJob(ctx, "job-later")
	if err != nil {
		t.Fatalf("GetPrintJob: %v", err)
	}
	if job.PartName != "later" || job.PartBuild == nil || job.PartBuild.ID != "build-later" {
		t.Fatalf("job-later = %+v, want later with build-later", job)
	}
	if !store.PartBuildAt().After(partBuildBefore) {
		t.Fatalf("partBuildAt = %s, want after %s", store.PartBuildAt(), partBuildBefore)
	}
	if got := calls(); got != 1 {
		t.Fatalf("OnChange calls = %d, want 1", got)
	}
	after := client.snapshotCalls()
	if callCount(after, "GetPrintJobs") <= callCount(before, "GetPrintJobs") {
		t.Fatal("short interval did not read pending print jobs")
	}
	for _, method := range []string{
		"GetPrinters",
		"GetPrinterSlots",
		"GetMaterials",
		"GetMaterialVariants",
		"GetPartMaterialAssignments",
		"GetActivePrintJobs",
		"GetPrintJob",
		"GetPrintJobTelemetry",
	} {
		if callCount(after, method) != callCount(before, method) {
			t.Fatalf("short interval called %s", method)
		}
	}
}

func TestStoreRefreshLoopRefreshesLongInterval(t *testing.T) {
	client := loadedClient()
	store := printago.NewStore(client)
	store.Connected(context.Background())
	before := client.snapshotCalls()
	client.mu.Lock()
	client.materials = []printago.Material{{ID: "m1", Name: "PETG"}}
	client.variants = []printago.MaterialVariant{{ID: "v1", MaterialID: "m1", Name: "Black"}}
	client.mu.Unlock()

	store.SetRefreshEvery(time.Hour, 30*time.Millisecond, time.Hour)
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go store.Run(runCtx)

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		after := client.snapshotCalls()
		if callCount(after, "GetMaterials") != callCount(before, "GetMaterials") {
			t.Fatal("Run refreshed materials")
		}
		if callCount(after, "GetMaterialVariants") != callCount(before, "GetMaterialVariants") {
			t.Fatal("Run refreshed material variants")
		}
		if callCount(after, "GetPrintJobs") != callCount(before, "GetPrintJobs") {
			t.Fatal("Run read pending print jobs on the long interval")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := materialName(t, store, "m1"); got != "PLA" {
		t.Fatalf("material = %q, want the snapshot", got)
	}
	if got := variantName(t, store, "v1"); got != "White" {
		t.Fatalf("variant = %q, want the snapshot", got)
	}
}

func TestStoreRefreshLoopPendingReadUsesTenSecondTimeout(t *testing.T) {
	client := loadedClient()
	started := make(chan struct{})
	var once sync.Once
	var remain time.Duration
	var hasDeadline bool
	store := printago.NewStore(client)
	store.Connected(t.Context())
	client.onGetPrintJobs = func(ctx context.Context) {
		once.Do(func() {
			deadline, ok := ctx.Deadline()
			hasDeadline = ok
			if ok {
				remain = time.Until(deadline)
			}
			close(started)
		})
	}

	store.SetRefreshEvery(20*time.Millisecond, time.Hour, time.Hour)
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go store.Run(runCtx)

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("pending read did not start")
	}
	if !hasDeadline {
		t.Fatal("GetPrintJobs context has no deadline")
	}
	if remain < 9*time.Second || remain > 10*time.Second+time.Second {
		t.Fatalf("timeout remaining = %s, want 10s", remain)
	}
}

func TestStoreRefreshLoopCancelUnblocksInFlightRead(t *testing.T) {
	client := loadedClient()
	started := make(chan struct{})
	errCh := make(chan error, 1)
	store := printago.NewStore(client)
	store.Connected(t.Context())
	client.onGetPrintJobs = func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		errCh <- ctx.Err()
	}

	store.SetRefreshEvery(20*time.Millisecond, time.Hour, time.Hour)
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		store.Run(runCtx)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("pending read did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return after cancel")
	}
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("in-flight read error = %v, want context canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("in-flight read did not return after cancel")
	}
}

func TestStoreRefreshLoopDirectReadsStillFetch(t *testing.T) {
	client := loadedClient()
	store := printago.NewStore(client)
	ctx := context.Background()
	store.Connected(ctx)
	before := client.snapshotCalls()
	store.RefreshPrinters(ctx)
	store.RefreshPrinterSlots(ctx)
	store.RefreshMaterials(ctx)
	store.RefreshMaterialVariants(ctx)
	store.RefreshPartAssignments(ctx)
	store.RefreshActivePrintJobs(ctx)
	after := client.snapshotCalls()
	for _, method := range []string{
		"GetPrinters",
		"GetPrinterSlots",
		"GetMaterials",
		"GetMaterialVariants",
		"GetPartMaterialAssignments",
		"GetActivePrintJobs",
	} {
		if callCount(after, method) <= callCount(before, method) {
			t.Fatalf("direct refresh did not call %s", method)
		}
	}
}

func TestStoreRunStopsApplyWorker(t *testing.T) {
	for _, state := range []string{"paused", "idle", "coalescing"} {
		t.Run(state, func(t *testing.T) {
			// synctest also fails if a worker remains blocked after Run exits.
			synctest.Test(t, func(t *testing.T) {
				store := printago.NewStore(loadedClient())
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan struct{})
				go func() {
					store.Run(ctx)
					close(done)
				}()
				if state != "paused" {
					store.Connected(ctx)
				}
				if state == "coalescing" {
					store.SetIdleWait(time.Hour)
					store.Enqueue(printerTopic, []byte(`{"action":"delete","entities":{"p":{}}}`))
				}
				synctest.Wait()
				start := time.Now()
				cancel()
				<-done
				if time.Since(start) != 0 {
					t.Fatal("shutdown waited for a timer")
				}
			})
		})
	}
}

func TestStoreRefreshLoopStopsWhenContextIsCanceled(t *testing.T) {
	store := printago.NewStore(loadedClient())
	store.SetRefreshEvery(time.Hour, time.Hour, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		store.Run(ctx)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("Run returned before cancel")
	default:
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestStoreRefreshLoopFailedRefreshDoesNotCallOnChange(t *testing.T) {
	client := loadedClient()
	store := printago.NewStore(client)
	store.Connected(context.Background())
	client.mu.Lock()
	client.printersErr = errors.New("printers down")
	client.slotsErr = errors.New("slots down")
	client.jobsErr = errors.New("jobs down")
	client.assignmentErr = map[string]error{"part-1": errors.New("assignments down")}
	client.activeErr = errors.New("active down")
	client.materialsErr = errors.New("materials down")
	client.variantsErr = errors.New("variants down")
	client.mu.Unlock()

	calls := countChanges(store)
	partBuildAt := store.PartBuildAt()
	if partBuildAt.IsZero() {
		t.Fatal("partBuildAt unset before the failed read")
	}
	store.SetRefreshEvery(40*time.Millisecond, 40*time.Millisecond, time.Hour)
	before := len(client.snapshotCalls())
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go store.Run(runCtx)

	deadline := time.Now().Add(2 * time.Second)
	for len(client.snapshotCalls()) == before && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(client.snapshotCalls()) == before {
		t.Fatal("refresh loop did not run")
	}
	time.Sleep(30 * time.Millisecond)
	if got := calls(); got != 0 {
		t.Fatalf("OnChange calls = %d, want 0 after a failed refresh", got)
	}
	job, err := store.GetPrintJob(context.Background(), "job1")
	if err != nil {
		t.Fatalf("GetPrintJob: %v", err)
	}
	if job.PartName != "clip" {
		t.Fatalf("part name = %q, want clip", job.PartName)
	}
	if !store.PartBuildAt().Equal(partBuildAt) {
		t.Fatalf("partBuildAt = %s, want %s", store.PartBuildAt(), partBuildAt)
	}
}

func TestStoreRefreshLoopStatusAnnouncesTextChange(t *testing.T) {
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	store := printago.NewStore(loadedClient())
	clock := newClock(store, start)
	refreshExcept(store, "")
	store.ConnectionLost()
	boundary := start.Add(time.Minute)
	setClock(clock, boundary)
	refreshExcept(store, "")
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q at exactly one minute, want empty", got)
	}
	calls := countChanges(store)
	store.SetRefreshEvery(time.Hour, time.Hour, 15*time.Millisecond)
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		store.Run(runCtx)
		close(done)
	}()

	time.Sleep(40 * time.Millisecond)
	if got := calls(); got != 0 {
		t.Fatalf("OnChange calls = %d, want 0 while the text stays empty", got)
	}
	setClock(clock, boundary.Add(time.Nanosecond))
	waitCalls(t, calls, 1)
	if got := store.DataStatusText(); got != dataIsStale {
		t.Fatalf("DataStatusText = %q, want %q", got, dataIsStale)
	}
	time.Sleep(40 * time.Millisecond)
	if got := calls(); got != 1 {
		t.Fatalf("OnChange calls = %d, want 1 while the text stays stale", got)
	}

	before := calls()
	store.Connected(context.Background())
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q after the snapshot, want empty", got)
	}
	// Connected notifies once, then the status loop notifies when the text clears.
	waitCalls(t, calls, before+2)
	time.Sleep(40 * time.Millisecond)
	if got := calls(); got != before+2 {
		t.Fatalf("OnChange calls = %d, want %d after the text cleared", got, before+2)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return")
	}
}

func loadedClient() *snapshotClient {
	partID := "part-1"
	return &snapshotClient{
		printers:  []printago.Printer{{ID: "p1", Name: "Alpha"}},
		slots:     []printago.PrinterSlot{{ID: "s1", PrinterID: "p1"}},
		materials: []printago.Material{{ID: "m1", Name: "PLA"}},
		variants:  []printago.MaterialVariant{{ID: "v1", MaterialID: "m1", Name: "White"}},
		jobs:      []printago.PrintJob{{ID: "job1", PartID: &partID, PartName: "clip"}},
		assignments: map[string][]printago.PartMaterialAssignment{
			"part-1": {{ID: "a1", PartID: "part-1", MaterialID: "m1"}},
		},
	}
}

func newClock(store *printago.Store, start time.Time) *atomic.Value {
	clock := &atomic.Value{}
	clock.Store(start)
	store.SetNow(func() time.Time { return clock.Load().(time.Time) })
	return clock
}

func setClock(clock *atomic.Value, at time.Time) {
	clock.Store(at)
}

func refreshExcept(store *printago.Store, skip string) {
	ctx := context.Background()
	if skip != "printers" {
		store.RefreshPrinters(ctx)
	}
	if skip != "printer_slots" {
		store.RefreshPrinterSlots(ctx)
	}
	if skip != "materials" {
		store.RefreshMaterials(ctx)
	}
	if skip != "material_variants" {
		store.RefreshMaterialVariants(ctx)
	}
	if skip != "print_jobs" && skip != "part_build" {
		store.RefreshPrintJobs(ctx)
	}
	if skip != "part_material_assignments" {
		store.RefreshPartAssignments(ctx)
	}
}

func countChanges(store *printago.Store) func() int {
	var n atomic.Int32
	store.SetOnChange(func() {
		n.Add(1)
	})
	return func() int { return int(n.Load()) }
}

func waitCalls(t *testing.T, calls func() int, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if calls() == want {
			return
		}
		if calls() > want {
			t.Fatalf("OnChange calls = %d, want %d", calls(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("OnChange calls = %d, want %d", calls(), want)
}

func callCount(calls []snapshotCall, method string) int {
	n := 0
	for _, call := range calls {
		if call.method == method {
			n++
		}
	}
	return n
}

func materialName(t *testing.T, store *printago.Store, id string) string {
	t.Helper()
	materials, err := store.GetMaterials(context.Background())
	if err != nil {
		t.Fatalf("GetMaterials: %v", err)
	}
	for _, material := range materials {
		if material.ID == id {
			return material.Name
		}
	}
	t.Fatalf("material %s not stored", id)
	return ""
}

func variantName(t *testing.T, store *printago.Store, id string) string {
	t.Helper()
	variants, err := store.GetMaterialVariants(context.Background())
	if err != nil {
		t.Fatalf("GetMaterialVariants: %v", err)
	}
	for _, variant := range variants {
		if variant.ID == id {
			return variant.Name
		}
	}
	t.Fatalf("variant %s not stored", id)
	return ""
}

func blockFirstCall(entered, release chan struct{}) func() {
	var calls atomic.Int32
	return func() {
		if calls.Add(1) != 1 {
			return
		}
		close(entered)
		<-release
	}
}

func newStaleRefreshStore(t *testing.T, client *snapshotClient) (*printago.Store, *time.Time, func() int) {
	t.Helper()
	current := time.Date(2026, 11, 29, 18, 0, 0, 0, time.UTC)
	store := printago.NewStore(client)
	store.SetNow(func() time.Time { return current })
	store.SetIdleWait(time.Hour)
	calls, _ := watchOnChange(store)
	return store, &current, calls
}

func assertSnapshotClock(t *testing.T, store *printago.Store, collection string, at time.Time) {
	t.Helper()
	if got := store.RESTAt(collection); !got.Equal(at) {
		t.Errorf("RESTAt(%s) = %s, want snapshot %s", collection, got, at)
	}
}

func startRefresh(t *testing.T, entered <-chan struct{}, refresh func()) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		refresh()
	}()
	waitSnapshot(t, entered)
	return done
}

func assertRESTAt(t *testing.T, store *printago.Store, collection string, now, mqttAt time.Time) {
	t.Helper()
	if got := store.RESTAt(collection); !got.Equal(now) {
		t.Errorf("RESTAt(%s) = %s, want %s", collection, got, now)
	}
	if got := store.MQTTAt(collection); !got.Equal(mqttAt) {
		t.Errorf("MQTTAt(%s) = %s, want unchanged %s", collection, got, mqttAt)
	}
}

func assertNotLoaded(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %q", want)
	}
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
	if errors.Unwrap(err) != nil {
		t.Fatalf("error %q is wrapped", err)
	}
}

func assertNoTelemetryFetch(t *testing.T, client *snapshotClient) {
	t.Helper()
	if sawCall(client, "GetPrintJobTelemetry") {
		t.Fatal("GetPrintJobTelemetry was called")
	}
}

func sawCall(client *snapshotClient, method string) bool {
	for _, call := range client.snapshotCalls() {
		if call.method == method {
			return true
		}
	}
	return false
}

func snapshotPrintJob(partName, label, buildID, buildURI, partURI string) printago.PrintJob {
	return printago.PrintJob{
		ID:                "job1",
		PartName:          partName,
		Label:             label,
		PartBuild:         &printago.PartBuild{ID: buildID},
		BuildThumbnailURI: &buildURI,
		ThumbnailURI:      &partURI,
	}
}

func printJobUpdate(object string) string {
	return fmt.Sprintf(`{"action":"UPDATE","entityType":"print_jobs","entities":{"job1":%s},"changes":{}}`, object)
}

func watchOnChange(store *printago.Store) (func() int, <-chan struct{}) {
	var calls atomic.Int32
	changed := make(chan struct{}, 4)
	store.SetOnChange(func() {
		calls.Add(1)
		changed <- struct{}{}
	})
	return func() int { return int(calls.Load()) }, changed
}

func assertNoOnChange(t *testing.T, changed <-chan struct{}, d time.Duration) {
	t.Helper()
	select {
	case <-changed:
		t.Fatal("unexpected OnChange")
	case <-time.After(d):
	}
}

func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func assertSnapshotFieldsKept(t *testing.T, job printago.PrintJob, buildID, buildURI, partURI string) {
	t.Helper()
	if job.PartBuild == nil || job.PartBuild.ID != buildID {
		t.Errorf("partBuild = %+v, want %s", job.PartBuild, buildID)
	}
	if got := uriString(t, job.BuildThumbnailURI); got != buildURI {
		t.Errorf("buildThumbnailUri = %q, want %q", got, buildURI)
	}
	if got := uriString(t, job.ThumbnailURI); got != partURI {
		t.Errorf("thumbnailUri = %q, want %q", got, partURI)
	}
}

func waitSnapshot(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the snapshot read")
	}
}

func assertSnapshotCallOrder(t *testing.T, calls []snapshotCall, want []snapshotCall) {
	t.Helper()
	prefix := []string{"GetStoreSettings", "GetPrinters", "GetPrinterSlots", "GetMaterials", "GetMaterialVariants", "GetPrintJobs"}
	if len(calls) < len(prefix) {
		t.Fatalf("calls = %+v, want %s first", calls, prefix)
	}
	for i, method := range prefix {
		if calls[i].method != method {
			t.Fatalf("call %d = %s, want %s in %+v", i, calls[i].method, method, calls)
		}
	}
	for _, call := range calls[len(prefix):] {
		switch call.method {
		case "GetPartMaterialAssignments", "GetActivePrintJobs", "GetPrintJob":
		default:
			t.Fatalf("call %s after print jobs, want active jobs or part assignments", call.method)
		}
	}
	if want == nil {
		return
	}
	if len(calls) != len(want) {
		t.Fatalf("calls = %+v, want %+v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("calls = %+v, want %+v", calls, want)
		}
	}
}

func assertSnapshotReadsOnly(t *testing.T, calls []snapshotCall) {
	t.Helper()
	allowed := map[string]bool{
		"GetStoreSettings":           true,
		"GetPrinters":                true,
		"GetPrinterSlots":            true,
		"GetMaterials":               true,
		"GetMaterialVariants":        true,
		"GetPrintJobs":               true,
		"GetActivePrintJobs":         true,
		"GetPrintJob":                true,
		"GetPartMaterialAssignments": true,
	}
	for _, call := range calls {
		if !allowed[call.method] {
			t.Errorf("Connected called %s; expected only snapshot reads", call.method)
		}
	}
}

type snapshotCall struct {
	method string
	partID string
}

type confirmPost struct {
	id    string
	ready bool
}

type printerResult struct {
	printers []printago.Printer
	err      error
}

type snapshotClient struct {
	mu                       sync.Mutex
	calls                    []snapshotCall
	printers                 []printago.Printer
	printersErr              error
	printerResults           []printerResult
	slots                    []printago.PrinterSlot
	slotsErr                 error
	materials                []printago.Material
	materialsErr             error
	variants                 []printago.MaterialVariant
	variantsErr              error
	jobs                     []printago.PrintJob
	jobsErr                  error
	activeJobs               []printago.PrintJob
	activeErr                error
	jobsByID                 map[string]printago.PrintJob
	printJobErr              map[string]error
	telemetry                map[string]printago.PrintTelemetry
	telemetryErr             map[string]error
	assignments              map[string][]printago.PartMaterialAssignment
	assignmentErr            map[string]error
	blockGetPrinters         func()
	blockGetPrinterSlots     func()
	blockGetMaterials        func()
	blockGetMaterialVariants func()
	blockGetPrintJobs        func()
	onGetPrintJobs           func(context.Context)
	blockGetActiveJobs       func()
	blockGetAssignments      func()
	cancelSet                bool
	blockCancelPrintJob      func()
	cancelErr                error
	settingsSet              bool
	settings                 printago.StoreSettings
	settingsErr              error
	runSet                   bool
	runErr                   error
	confirmLog               []confirmPost
	confirmReadyErr          error
	blockConfirmPrinterReady func()
	pauseSet                 bool
	pauseErr                 error
	blockPausePrintJob       func()
	resumeSet                bool
	resumeErr                error
	blockResumePrintJob      func()
	commandLog               []printerCommandPost
	commandErr               error
	blockSendPrinterCommand  func()
	lightLog                 []chamberLightPost
	lightErr                 error
	blockSetChamberLight     func()
}

type printerCommandPost struct {
	id      string
	command string
}

type chamberLightPost struct {
	id string
	on bool
}

var _ printago.ClientInterface = (*snapshotClient)(nil)

func (c *snapshotClient) snapshotCalls() []snapshotCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]snapshotCall, len(c.calls))
	copy(out, c.calls)
	return out
}

func (c *snapshotClient) record(method, partID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, snapshotCall{method: method, partID: partID})
}

func (c *snapshotClient) GetPrinters(context.Context) ([]printago.Printer, error) {
	c.record("GetPrinters", "")
	c.mu.Lock()
	var rows []printago.Printer
	var err error
	if len(c.printerResults) > 0 {
		item := c.printerResults[0]
		c.printerResults = c.printerResults[1:]
		rows, err = item.printers, item.err
	} else {
		rows, err = c.printers, c.printersErr
	}
	block := c.blockGetPrinters
	c.mu.Unlock()
	if block != nil {
		block()
	}
	return rows, err
}

func (c *snapshotClient) GetPrinterSlots(context.Context) ([]printago.PrinterSlot, error) {
	c.record("GetPrinterSlots", "")
	c.mu.Lock()
	rows, err := c.slots, c.slotsErr
	block := c.blockGetPrinterSlots
	c.mu.Unlock()
	if block != nil {
		block()
	}
	return rows, err
}

func (c *snapshotClient) GetMaterials(context.Context) ([]printago.Material, error) {
	c.record("GetMaterials", "")
	c.mu.Lock()
	rows, err := c.materials, c.materialsErr
	block := c.blockGetMaterials
	c.mu.Unlock()
	if block != nil {
		block()
	}
	return rows, err
}

func (c *snapshotClient) GetMaterialVariants(context.Context) ([]printago.MaterialVariant, error) {
	c.record("GetMaterialVariants", "")
	c.mu.Lock()
	rows, err := c.variants, c.variantsErr
	block := c.blockGetMaterialVariants
	c.mu.Unlock()
	if block != nil {
		block()
	}
	return rows, err
}

func (c *snapshotClient) GetPrintJobs(ctx context.Context) ([]printago.PrintJob, error) {
	c.record("GetPrintJobs", "")
	c.mu.Lock()
	rows, err := c.jobs, c.jobsErr
	block := c.blockGetPrintJobs
	inspect := c.onGetPrintJobs
	c.mu.Unlock()
	if inspect != nil {
		inspect(ctx)
	}
	if block != nil {
		block()
	}
	return rows, err
}

func (c *snapshotClient) GetPrintJob(_ context.Context, id string) (printago.PrintJob, error) {
	c.record("GetPrintJob", id)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.printJobErr != nil {
		if err, ok := c.printJobErr[id]; ok {
			return printago.PrintJob{}, err
		}
	}
	if job, ok := c.jobsByID[id]; ok {
		return job, nil
	}
	return printago.PrintJob{}, nil
}

func (c *snapshotClient) GetPrintJobsByStatus(_ context.Context, status string) ([]printago.PrintJob, error) {
	c.record("GetPrintJobsByStatus", status)
	return []printago.PrintJob{{ID: "status-" + status}}, nil
}

func (c *snapshotClient) GetPrintJobTelemetry(_ context.Context, id string) (printago.PrintTelemetry, error) {
	c.record("GetPrintJobTelemetry", id)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err, ok := c.telemetryErr[id]; ok {
		return printago.PrintTelemetry{}, err
	}
	if sample, ok := c.telemetry[id]; ok {
		return sample, nil
	}
	return printago.PrintTelemetry{}, nil
}

func (c *snapshotClient) GetActivePrintJobs(context.Context) ([]printago.PrintJob, error) {
	c.record("GetActivePrintJobs", "")
	c.mu.Lock()
	rows, err := c.activeJobs, c.activeErr
	block := c.blockGetActiveJobs
	c.mu.Unlock()
	if block != nil {
		block()
	}
	return rows, err
}

func (c *snapshotClient) GetPartMaterialAssignments(_ context.Context, partID string) ([]printago.PartMaterialAssignment, error) {
	c.record("GetPartMaterialAssignments", partID)
	c.mu.Lock()
	var err error
	if c.assignmentErr != nil {
		err = c.assignmentErr[partID]
	}
	rows := c.assignments[partID]
	block := c.blockGetAssignments
	c.mu.Unlock()
	if block != nil {
		block()
	}
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func (c *snapshotClient) UpdatePrinterTags(context.Context, string, []string) error {
	c.record("UpdatePrinterTags", "")
	return errors.New("unexpected UpdatePrinterTags")
}

func (c *snapshotClient) ConfirmPrinterReady(_ context.Context, id string, ready bool) error {
	c.mu.Lock()
	c.calls = append(c.calls, snapshotCall{method: "ConfirmPrinterReady", partID: id})
	c.confirmLog = append(c.confirmLog, confirmPost{id: id, ready: ready})
	err := c.confirmReadyErr
	block := c.blockConfirmPrinterReady
	c.mu.Unlock()
	if block != nil {
		block()
	}
	return err
}

func (c *snapshotClient) setPrinters(rows []printago.Printer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.printers = rows
}

func (c *snapshotClient) setActiveJobs(rows []printago.PrintJob) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.activeJobs = rows
}

func (c *snapshotClient) confirmPosts() []confirmPost {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]confirmPost(nil), c.confirmLog...)
}

func (c *snapshotClient) CancelPrintJob(_ context.Context, jobID string) error {
	c.record("CancelPrintJob", jobID)
	if c.blockCancelPrintJob != nil {
		c.blockCancelPrintJob()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancelSet {
		return c.cancelErr
	}
	return errors.New("unexpected CancelPrintJob")
}

func (c *snapshotClient) PausePrintJob(_ context.Context, jobID string) error {
	c.mu.Lock()
	c.calls = append(c.calls, snapshotCall{method: "PausePrintJob", partID: jobID})
	err := c.pauseErr
	set := c.pauseSet
	block := c.blockPausePrintJob
	c.mu.Unlock()
	if block != nil {
		block()
	}
	if !set {
		return errors.New("unexpected PausePrintJob")
	}
	return err
}

func (c *snapshotClient) SendPrinterCommand(_ context.Context, id, command string) error {
	c.mu.Lock()
	c.calls = append(c.calls, snapshotCall{method: "SendPrinterCommand", partID: id})
	c.commandLog = append(c.commandLog, printerCommandPost{id: id, command: command})
	err := c.commandErr
	block := c.blockSendPrinterCommand
	c.mu.Unlock()
	if block != nil {
		block()
	}
	return err
}

func (c *snapshotClient) commandPosts() []printerCommandPost {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]printerCommandPost(nil), c.commandLog...)
}

func (c *snapshotClient) SetChamberLight(_ context.Context, id string, on bool) error {
	c.mu.Lock()
	c.calls = append(c.calls, snapshotCall{method: "SetChamberLight", partID: id})
	c.lightLog = append(c.lightLog, chamberLightPost{id: id, on: on})
	err := c.lightErr
	block := c.blockSetChamberLight
	c.mu.Unlock()
	if block != nil {
		block()
	}
	return err
}

func (c *snapshotClient) lightPosts() []chamberLightPost {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]chamberLightPost(nil), c.lightLog...)
}

func (c *snapshotClient) ResumePrintJob(_ context.Context, jobID string) error {
	c.mu.Lock()
	c.calls = append(c.calls, snapshotCall{method: "ResumePrintJob", partID: jobID})
	err := c.resumeErr
	set := c.resumeSet
	block := c.blockResumePrintJob
	c.mu.Unlock()
	if block != nil {
		block()
	}
	if !set {
		return errors.New("unexpected ResumePrintJob")
	}
	return err
}

func (c *snapshotClient) PrioritizePrintJob(context.Context, string) error {
	c.record("PrioritizePrintJob", "")
	return errors.New("unexpected PrioritizePrintJob")
}

func (c *snapshotClient) UpdatePrintJobTags(context.Context, string, map[string]string) error {
	c.record("UpdatePrintJobTags", "")
	return errors.New("unexpected UpdatePrintJobTags")
}

func (c *snapshotClient) SetPrintJobUserTags(context.Context, []string, []string, []string) error {
	c.record("SetPrintJobUserTags", "")
	return nil
}

func (c *snapshotClient) GetStoreSettings(context.Context) (printago.StoreSettings, error) {
	c.record("GetStoreSettings", "")
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.settingsSet {
		return c.settings, c.settingsErr
	}
	return printago.StoreSettings{}, errors.New("unexpected GetStoreSettings")
}

func (c *snapshotClient) UpdateStoreSettings(context.Context, printago.StoreSettingsUpdate) error {
	c.record("UpdateStoreSettings", "")
	return errors.New("unexpected UpdateStoreSettings")
}

func (c *snapshotClient) GroupMatching(context.Context, []string) (printago.GroupMatchingResult, error) {
	c.record("GroupMatching", "")
	return printago.GroupMatchingResult{}, errors.New("unexpected GroupMatching")
}

func (c *snapshotClient) MatchingTroubleshoot(context.Context, string) (printago.MatchingTroubleshootResult, error) {
	c.record("MatchingTroubleshoot", "")
	return printago.MatchingTroubleshootResult{}, errors.New("unexpected MatchingTroubleshoot")
}

func (c *snapshotClient) RunQueue(context.Context) error {
	c.record("RunQueue", "")
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runSet {
		return c.runErr
	}
	return errors.New("unexpected RunQueue")
}

func TestStoreTelemetryDoesNotFetch(t *testing.T) {
	for _, refresh := range []struct {
		name string
		run  func(*printago.Store)
	}{
		{name: "refresh", run: func(store *printago.Store) {
			store.RefreshActivePrintJobs(context.Background())
		}},
		{name: "snapshot", run: func(store *printago.Store) {
			store.Connected(context.Background())
		}},
	} {
		t.Run(refresh.name, func(t *testing.T) {
			ctx := context.Background()
			store, client := newTelemetryStore()
			refresh.run(store)

			if telemetryCallCount(client) != 0 {
				t.Fatalf("GetPrintJobTelemetry calls = %d, want 0", telemetryCallCount(client))
			}
			active := activeByID(t, store)
			for _, id := range []string{"job-printing", "job-paused", "job-sending", "job-failed"} {
				if _, ok := active[id]; !ok {
					t.Fatalf("active jobs missing %s: %+v", id, active)
				}
			}
			if _, ok := active["job-done"]; ok {
				t.Fatal("completed job stayed active")
			}
			if active["job-printing"].Status != "printing" || active["job-failed"].Status != "failed" {
				t.Fatalf("active jobs = %+v, want the snapshot rows", active)
			}
			before := telemetryCallCount(client)
			missing, err := store.GetPrintJobTelemetry(ctx, "job-printing")
			if err != nil {
				t.Fatalf("GetPrintJobTelemetry: %v", err)
			}
			if missing != (printago.PrintTelemetry{}) {
				t.Fatalf("cached telemetry = %+v, want the zero value", missing)
			}
			if telemetryCallCount(client) != before {
				t.Fatal("GetPrintJobTelemetry called the inner client")
			}
		})
	}
}

func TestStoreTelemetryRefreshReplacesActiveRows(t *testing.T) {
	ctx := context.Background()
	store, client := newTelemetryStore()
	calls := countChanges(store)
	store.RefreshActivePrintJobs(ctx)
	if calls() != 1 {
		t.Fatalf("OnChange calls = %d, want 1", calls())
	}

	client.mu.Lock()
	client.calls = nil
	client.activeJobs = []printago.PrintJob{
		{ID: "job-printing", Status: "printing", QueueOrder: 1, PartName: "still"},
	}
	client.telemetry["job-paused"] = printago.PrintTelemetry{Percent: floatPtr(80), TimeRemaining: floatPtr(7)}
	client.mu.Unlock()

	store.RefreshActivePrintJobs(ctx)

	if calls() != 2 {
		t.Fatalf("OnChange calls = %d, want 2", calls())
	}
	assertNoTelemetryFetch(t, client)
	active := activeByID(t, store)
	if len(active) != 1 || active["job-printing"].PartName != "still" {
		t.Fatalf("active jobs = %+v, want the replaced printing row", active)
	}
	got, err := store.GetPrintJobTelemetry(ctx, "job-printing")
	if err != nil {
		t.Fatalf("GetPrintJobTelemetry: %v", err)
	}
	if got != (printago.PrintTelemetry{}) {
		t.Fatalf("cached telemetry = %+v, want the zero value", got)
	}
}

func TestStoreTelemetryActiveErrorKeepsRows(t *testing.T) {
	ctx := context.Background()
	store, client := newTelemetryStore()
	calls := countChanges(store)
	store.RefreshActivePrintJobs(ctx)
	if calls() != 1 {
		t.Fatalf("OnChange calls = %d, want 1", calls())
	}
	if telemetryCallCount(client) != 0 {
		t.Fatalf("GetPrintJobTelemetry calls = %d, want 0", telemetryCallCount(client))
	}

	client.mu.Lock()
	client.calls = nil
	client.activeErr = errors.New("active down")
	client.activeJobs = []printago.PrintJob{{ID: "job-2", Status: "printing", QueueOrder: 1}}
	client.telemetry["job-2"] = printago.PrintTelemetry{Percent: floatPtr(99)}
	client.mu.Unlock()

	store.RefreshActivePrintJobs(ctx)

	if calls() != 1 {
		t.Fatalf("OnChange calls = %d, want 1 after the failed refresh", calls())
	}
	assertNoTelemetryFetch(t, client)
	active := activeByID(t, store)
	if active["job-printing"].Status != "printing" {
		t.Fatalf("active jobs = %+v, want the previous printing row", active)
	}
	if _, ok := active["job-2"]; ok {
		t.Fatalf("active jobs = %+v, want job-2 omitted", active)
	}
	got, err := store.GetPrintJobTelemetry(ctx, "job-printing")
	if err != nil {
		t.Fatalf("GetPrintJobTelemetry: %v", err)
	}
	if got != (printago.PrintTelemetry{}) {
		t.Fatalf("cached telemetry = %+v, want the zero value", got)
	}
}

func TestStoreTelemetryAgeDoesNotChangeDataStatus(t *testing.T) {
	start := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	client := loadedClient()
	client.activeJobs = []printago.PrintJob{{
		ID: "job-active", PartName: "plate", Status: "printing", QueueOrder: 1,
	}}
	client.telemetry = map[string]printago.PrintTelemetry{
		"job-active": {
			Percent: floatPtr(42.5),
			Event: &printago.TelemetryEvent{
				Severity: "info", Message: "old", At: "2020-01-01T00:00:00Z",
			},
		},
	}
	store := printago.NewStore(client)
	clock := newClock(store, start)
	refreshExcept(store, "")
	store.RefreshActivePrintJobs(context.Background())
	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q, want empty when the client holds an old telemetry sample", got)
	}
	if telemetryCallCount(client) != 0 {
		t.Fatalf("GetPrintJobTelemetry calls = %d, want 0", telemetryCallCount(client))
	}

	setClock(clock, start.Add(2*time.Minute))
	client.mu.Lock()
	client.calls = nil
	client.telemetryErr = map[string]error{"job-active": errors.New("telemetry down")}
	client.mu.Unlock()
	refreshExcept(store, "")
	store.RefreshActivePrintJobs(context.Background())

	if got := store.DataStatusText(); got != "" {
		t.Fatalf("DataStatusText = %q, want empty after the second refresh", got)
	}
	assertNoTelemetryFetch(t, client)
	got, err := store.GetPrintJobTelemetry(context.Background(), "job-active")
	if err != nil {
		t.Fatalf("GetPrintJobTelemetry: %v", err)
	}
	if got != (printago.PrintTelemetry{}) {
		t.Fatalf("cached telemetry = %+v, want the zero value", got)
	}
}

func TestStoreTelemetryOnChangeIgnoresClientSample(t *testing.T) {
	ctx := context.Background()
	client := &snapshotClient{
		activeJobs: []printago.PrintJob{{
			ID: "job-1", PartName: "same", Status: "printing", QueueOrder: 1,
		}},
		telemetry: map[string]printago.PrintTelemetry{
			"job-1": {Percent: floatPtr(10)},
		},
	}
	store := printago.NewStore(client)
	var seen []bool
	store.SetOnChange(func() {
		sample, err := store.GetPrintJobTelemetry(ctx, "job-1")
		if err != nil {
			t.Errorf("GetPrintJobTelemetry: %v", err)
		}
		seen = append(seen, sample == printago.PrintTelemetry{})
	})

	store.RefreshActivePrintJobs(ctx)
	client.mu.Lock()
	client.telemetry["job-1"] = printago.PrintTelemetry{Percent: floatPtr(80)}
	client.mu.Unlock()
	store.RefreshActivePrintJobs(ctx)

	jobs, err := store.GetActivePrintJobs(ctx)
	if err != nil {
		t.Fatalf("GetActivePrintJobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].ID != "job-1" || jobs[0].PartName != "same" {
		t.Fatalf("jobs = %+v, want the same active row", jobs)
	}
	if telemetryCallCount(client) != 0 {
		t.Fatalf("GetPrintJobTelemetry calls = %d, want 0", telemetryCallCount(client))
	}
	if len(seen) != 1 || !seen[0] {
		t.Fatalf("OnChange cache empty = %v, want [true] once for initial load", seen)
	}
}

func newTelemetryStore() (*printago.Store, *snapshotClient) {
	client := &snapshotClient{
		activeJobs: []printago.PrintJob{
			{ID: "job-printing", Status: "printing", QueueOrder: 1},
			{ID: "job-paused", Status: "paused", QueueOrder: 2},
			{ID: "job-sending", Status: "sending-to-printer", QueueOrder: 3},
			{ID: "job-failed", Status: "failed", QueueOrder: 4},
			{ID: "job-done", Status: "completed", QueueOrder: 5},
		},
		telemetry: map[string]printago.PrintTelemetry{
			"job-printing": {Percent: floatPtr(11)},
			"job-paused":   {TimeRemaining: floatPtr(15)},
			"job-sending":  {Percent: floatPtr(33), TimeRemaining: floatPtr(30)},
			"job-failed": {
				Percent: floatPtr(44),
				Event: &printago.TelemetryEvent{
					Severity: "error", Message: "jam", At: "2026-01-01T00:00:00Z",
				},
			},
			"job-done": {Percent: floatPtr(100)},
		},
	}
	return printago.NewStore(client), client
}

func telemetryCallCount(client *snapshotClient) int {
	return callCount(client.snapshotCalls(), "GetPrintJobTelemetry")
}

func TestStoreJobRecovery(t *testing.T) {
	uri := "old"
	client := &snapshotClient{jobsByID: map[string]printago.PrintJob{
		"started": {ID: "started", Status: "pending", PartName: "clip"},
		"edited":  {ID: "edited", Status: "pending", ThumbnailURI: &uri, Priority: 3},
		"hidden":  {ID: "hidden", Status: "pending"},
		"done":    {ID: "done", Status: "pending"},
	}}
	store := printago.NewStore(client)
	store.Connected(t.Context())
	applyPrintJobs(t, store, `{"action":"UPDATE","entityType":"print_jobs",
		"entities":{"edited":{"thumbnailUri":null,"partName":"new"}},
		"changes":{"started":{"status":{"new":"printing"}},"hidden":{"hidden":{"new":true}},"done":{"status":{"new":"completed"}}}}`)
	if job := activeByID(t, store)["started"]; job.Status != "printing" || job.PartName != "clip" {
		t.Errorf("started = %+v", job)
	}
	if job := storedPrintJob(t, store, "edited"); job.PartName != "new" || job.ThumbnailURI != nil || job.Priority != 3 {
		t.Errorf("edited = %+v", job)
	}
	if len(store.PrintJobs()) != 1 || callCount(client.snapshotCalls(), "GetPrintJob") != 2 {
		t.Errorf("pending=%v calls=%v", store.PrintJobs(), client.snapshotCalls())
	}
}

func TestStoreJobCompleteUpdate(t *testing.T) {
	client := &snapshotClient{}
	store := printago.NewStore(client)
	store.Connected(t.Context())
	applyPrintJobs(t, store, `{"action":"UPDATE","entityType":"print_jobs","entities":{"new":{
		"id":"new","partName":"clip","status":"pending","hidden":false,"priority":0,"requiredPrinterTags":{},"queueOrder":2,"createdAt":"2026-12-09T15:00:00Z"}}}`)
	if callCount(client.snapshotCalls(), "GetPrintJob") != 0 || storedPrintJob(t, store, "new").PartName != "clip" {
		t.Errorf("pending=%v calls=%v", store.PrintJobs(), client.snapshotCalls())
	}
}

func TestStoreJobStatusOnlyEntities(t *testing.T) {
	down := errors.New("unavailable")
	client := &snapshotClient{
		jobsByID:    map[string]printago.PrintJob{"started": {ID: "started", Status: "pending", PartName: "plate"}},
		printJobErr: map[string]error{"missing": down},
	}
	store := printago.NewStore(client)
	store.Connected(t.Context())
	insertPrintJob(t, store, "known", seededPrintJobJSON("known"))
	err := store.Apply(printJobTopic, []byte(`{"action":"UPDATE","entityType":"print_jobs","entities":{
		"known":{"status":"printing"},"started":{"id":"started","status":"printing"},"missing":{"status":"pending"}}}`))
	if !errors.Is(err, down) || len(store.PrintJobs()) != 0 {
		t.Errorf("pending=%v err=%v", store.PrintJobs(), err)
	}
	active := activeByID(t, store)
	if job := active["known"]; job.PartName != "clip" || job.QueueOrder != 9 || job.Status != "printing" {
		t.Errorf("known = %+v", job)
	}
	if job := active["started"]; job.PartName != "plate" || job.Status != "printing" {
		t.Errorf("started = %+v", job)
	}
}

func TestStoreJobSparseInsert(t *testing.T) {
	down := errors.New("unavailable")
	client := &snapshotClient{
		jobsByID:    map[string]printago.PrintJob{"started": {ID: "started", Status: "pending", PartName: "plate"}},
		printJobErr: map[string]error{"queued": down, "active": down},
	}
	store := printago.NewStore(client)
	store.Connected(t.Context())
	err := store.Apply(printJobTopic, []byte(`{"action":"INSERT","entityType":"print_jobs","entities":{
		"queued":{"id":"queued","status":"pending"},"active":{"id":"active","status":"printing"}}}`))
	if !errors.Is(err, down) || len(store.PrintJobs()) != 0 || len(activeByID(t, store)) != 0 {
		t.Errorf("pending=%v active=%v err=%v", store.PrintJobs(), activeByID(t, store), err)
	}
	applyPrintJobs(t, store, `{"action":"INSERT","entityType":"print_jobs","entities":{
		"started":{"id":"started","status":"printing"}}}`)
	if job := activeByID(t, store)["started"]; job.PartName != "plate" || job.Status != "printing" || len(store.PrintJobs()) != 0 {
		t.Errorf("started=%+v pending=%v", job, store.PrintJobs())
	}
}

func TestStoreJobRecoveryFailure(t *testing.T) {
	down := errors.New("recovery unavailable")
	store := printago.NewStore(&snapshotClient{printJobErr: map[string]error{"missing": down}})
	store.Connected(t.Context())
	insertPrintJob(t, store, "known", seededPrintJobJSON("known"))
	err := store.Apply(printJobTopic, []byte(`{"action":"UPDATE","entityType":"print_jobs",
		"entities":{"missing":{"partName":"clip"}},"changes":{"known":{"status":{"new":"printing"}}}}`))
	if !errors.Is(err, down) || activeByID(t, store)["known"].Status != "printing" || len(store.PrintJobs()) != 0 {
		t.Fatalf("pending=%v err=%v", store.PrintJobs(), err)
	}
}

func TestStoreJobTransitions(t *testing.T) {
	ctx := t.Context()
	client := &snapshotClient{jobsByID: map[string]printago.PrintJob{"job1": {ID: "job1", Status: "pending", PartName: "recovered"}}}
	store := printago.NewStore(client)
	store.Connected(ctx)
	insertPrintJob(t, store, "job1", seededPrintJobJSON("job1"))
	for _, status := range []string{"printing", "paused", "printing", "failed", "pending", "printing", "completed", "pending"} {
		applyPrintJobs(t, store, fmt.Sprintf(`{"action":"UPDATE","entityType":"print_jobs","changes":{"job1":{"status":{"new":%q}}}}`, status))
		pending, err := store.GetPrintJobs(ctx)
		if err != nil || (len(pending) == 1) != (status == "pending") {
			t.Errorf("%s pending=%v err=%v", status, pending, err)
		}
		active := activeByID(t, store)
		if status == "completed" || status == "pending" {
			if len(active) != 0 {
				t.Errorf("%s active=%v", status, active)
			}
		} else if active["job1"].Status != status {
			t.Errorf("%s active=%v", status, active)
		}
	}
	if storedPrintJob(t, store, "job1").PartName != "recovered" {
		t.Error("unknown partial did not load full job")
	}
	applyPrintJobs(t, store, `{"action":"UPDATE","entityType":"print_jobs","changes":{"job1":{"hidden":{"new":true}}}}`)
	if _, err := store.GetPrintJob(ctx, "job1"); err == nil {
		t.Error("hidden job visible")
	}
	insertPrintJob(t, store, "hidden", `{"id":"hidden","status":"printing","hidden":true}`)
	if _, err := store.GetPrintJob(ctx, "hidden"); err == nil {
		t.Error("hidden active visible")
	}
}

func TestStoreJobStalePendingRead(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	client := &snapshotClient{cancelSet: true, blockGetPrintJobs: func() { close(entered); <-release }}
	store := printago.NewStore(client)
	for _, id := range []string{"started", "canceled", "deleted"} {
		client.jobs = append(client.jobs, printago.PrintJob{ID: id, Status: "pending"})
	}
	insertPrintJob(t, store, "canceled", seededPrintJobJSON("canceled"))
	done := startRefresh(t, entered, func() { store.RefreshPrintJobs(t.Context()) })
	insertPrintJob(t, store, "started", jobObject("started", "clip", "printing", 1))
	applyPrintJobs(t, store, `{"action":"DELETE","entityType":"print_jobs","entities":{"deleted":{}}}`)
	if err := store.CancelPrintJob(t.Context(), "canceled"); err != nil {
		t.Fatal(err)
	}
	close(release)
	waitSnapshot(t, done)
	if len(store.PrintJobs()) != 0 {
		t.Fatalf("stale pending jobs %v", store.PrintJobs())
	}
}

func TestStoreOverlappingDelete(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	c := &snapshotClient{printers: []printago.Printer{{ID: "lost"}}, blockGetPrinters: blockFirstCall(entered, release)}
	s := printago.NewStore(c)
	done := startRefresh(t, entered, func() { s.RefreshPrinters(t.Context()) })
	applyEntity(t, s, printerTopic, entityEnvelope("DELETE", "printers", `"lost":null`, ""))
	c.mu.Lock()
	c.printers = nil
	c.mu.Unlock()
	s.RefreshPrinters(t.Context())
	close(release)
	waitSnapshot(t, done)
	if len(s.Printers()) != 0 {
		t.Fatal("old list resurrected deleted printer")
	}
}

func TestStoreOverlappingMembership(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	c := &snapshotClient{jobs: []printago.PrintJob{{ID: "j", Status: "pending"}}, activeJobs: []printago.PrintJob{{ID: "j", Status: "printing"}}, blockGetPrintJobs: blockFirstCall(entered, release)}
	s := printago.NewStore(c)
	done := startRefresh(t, entered, func() { s.RefreshPrintJobs(t.Context()) })
	s.RefreshActivePrintJobs(t.Context())
	applyPrintJobs(t, s, entityEnvelope("DELETE", "print_jobs", `"j":null`, ""))
	close(release)
	waitSnapshot(t, done)
	if _, err := s.GetPrintJob(t.Context(), "j"); err == nil {
		t.Fatal("old list resurrected deleted job")
	}
}

func TestStoreUnchangedRefresh(t *testing.T) {
	c := &snapshotClient{printers: []printago.Printer{{ID: "p", Tags: []string{"original"}}}}
	s := printago.NewStore(c)
	s.Connected(t.Context())
	calls := countChanges(s)
	s.RefreshPrinters(t.Context())
	if calls() != 0 {
		t.Error("identical refresh fired change")
	}
	s.Printers()["p"].Tags[0] = "alias"
	if s.Printers()["p"].Tags[0] != "original" {
		t.Error("reader mutated store")
	}
}

func TestStoreScopedRepair(t *testing.T) {
	c := &snapshotClient{}
	s := printago.NewStore(c)
	s.Connected(t.Context())
	c.mu.Lock()
	c.calls = nil
	c.printers = []printago.Printer{{ID: "repaired"}}
	c.mu.Unlock()
	s.Enqueue(printerTopic, []byte("{"))
	deadline := time.After(time.Second)
	for len(s.Printers()) == 0 {
		select {
		case <-deadline:
			t.Fatal("malformed message never repaired")
		case <-time.After(time.Millisecond):
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.calls) != 1 {
		t.Fatalf("unexpected reads %v", c.calls)
	}
}

func TestStoreSnapshotChanges(t *testing.T) {
	s := printago.NewStore(&snapshotClient{})
	s.Connected(t.Context())
	changes, stop := s.SubscribeChanges()
	defer stop()
	event := entityEnvelope("INSERT", "printers", `"p":{"id":"p","tags":["a"],"printingJobId":"j"}`, "")
	applyEntity(t, s, printerTopic, event)
	first := s.Snapshot()
	if !first.Ready || first.Revisions[printago.PrintersChanged] == 0 {
		t.Fatal("missing snapshot state")
	}
	select {
	case got := <-changes:
		if got != printago.PrintersChanged {
			t.Fatal(got)
		}
	default:
		t.Fatal("no event")
	}
	first.Printers["p"].Tags[0] = "b"
	*first.Printers["p"].PrintingJobID = "other"
	if *s.Snapshot().Printers["p"].PrintingJobID != "j" {
		t.Fatal("snapshot leaked")
	}
	applyEntity(t, s, printerTopic, event)
	if s.Snapshot().Revision != first.Revision {
		t.Fatal("duplicate advanced revision")
	}
	select {
	case <-changes:
		t.Fatal("duplicate notified")
	default:
	}
	s.ConnectionLost()
	if s.Snapshot().Ready {
		t.Fatal("ready after disconnect")
	}
}

func TestStoreNewerJobReadFinishesLast(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	active, finish := make(chan struct{}), make(chan struct{})
	c := &snapshotClient{jobs: []printago.PrintJob{{ID: "j", Status: "pending"}}, activeJobs: []printago.PrintJob{{ID: "j", Status: "printing"}}, blockGetPrintJobs: blockFirstCall(entered, release), blockGetActiveJobs: blockFirstCall(active, finish)}
	s := printago.NewStore(c)
	old := startRefresh(t, entered, func() { s.RefreshPrintJobs(t.Context()) })
	recent := startRefresh(t, active, func() { s.RefreshActivePrintJobs(t.Context()) })
	close(release)
	waitSnapshot(t, old)
	close(finish)
	waitSnapshot(t, recent)
	if job, err := s.GetPrintJob(t.Context(), "j"); err != nil || job.Status != "printing" {
		t.Fatalf("older pending read won: %+v %v", job, err)
	}
}

func TestStoreDrainBarrier(t *testing.T) {
	s := printago.NewStore(&snapshotClient{printers: []printago.Printer{{ID: "p"}}})
	entered, release := make(chan struct{}), make(chan struct{})
	done := startRefresh(t, entered, func() { s.ConnectedAfterDrain(t.Context(), blockFirstCall(entered, release)) })
	if s.Snapshot().Ready {
		t.Error("ready before inbox drained")
	}
	s.Enqueue(printerTopic, []byte(entityEnvelope("DELETE", "printers", `"p":null`, "")))
	close(release)
	waitSnapshot(t, done)
	deadline := time.After(time.Second)
	for {
		snapshot := s.Snapshot()
		if snapshot.Ready {
			if len(snapshot.Printers) > 0 {
				t.Fatal("ready before buffered delete")
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("never ready")
		case <-time.After(time.Millisecond):
		}
	}
}

func TestStoreMalformedRow(t *testing.T) {
	s := printago.NewStore(nil)
	applyEntity(t, s, printerTopic, entityEnvelope("INSERT", "printers", `"p":{"id":"p","name":"valid"}`, ""))
	for _, payload := range []string{entityEnvelope("UPDATE", "printers", `"p":null`, ""), entityEnvelope("UPDATE", "printers", "", "{\"p\":{\"name\":{\"old\":\"valid\"}}}")} {
		if err := s.Apply(printerTopic, []byte(payload)); err == nil {
			t.Error("invalid update accepted")
		}
		if s.Printers()["p"].Name != "valid" {
			t.Error("lost good row")
		}
	}
}

func TestStoreUnknownPatchDuringRead(t *testing.T) {
	for _, collection := range []string{"printers", "printer_slots"} {
		t.Run(collection, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			c := &snapshotClient{printers: []printago.Printer{{ID: "row"}}, slots: []printago.PrinterSlot{{ID: "row"}}}
			s := printago.NewStore(c)
			refresh := s.RefreshPrinters
			block := blockFirstCall(entered, release)
			if collection == "printers" {
				c.blockGetPrinters = block
			} else {
				c.blockGetPrinterSlots = block
				refresh = s.RefreshPrinterSlots
			}
			done := startRefresh(t, entered, func() { refresh(t.Context()) })
			applyEntity(t, s, collection, entityEnvelope("UPDATE", collection, "", `{"row":{"printerId":{"new":"p"},"name":{"new":"A"}}}`))
			close(release)
			waitSnapshot(t, done)
			if s.Printers()["row"].ID == "" && s.PrinterSlots()["row"].ID == "" {
				t.Fatal("partial update acted as deletion")
			}
		})
	}
}

func TestStoreMalformedIdentity(t *testing.T) {
	for _, collection := range []string{"printers", "printer_slots", "materials", "material_variants", "part_material_assignments"} {
		t.Run(collection, func(t *testing.T) {
			s := printago.NewStore(nil)
			applyEntity(t, s, collection, entityEnvelope("INSERT", collection, `"row":{"id":"row","partId":"part","name":"old"}`, ""))
			before := s.Snapshot()
			for _, payload := range []string{entityEnvelope("UPDATE", collection, `"row":{}`, ""), entityEnvelope("UPDATE", collection, `"row":{"id":"other","partId":"part"}`, ""), entityEnvelope("UPDATE", collection, "", `{"row":{"id":{"new":"other"}}}`)} {
				if s.Apply(collection, []byte(payload)) == nil || !reflect.DeepEqual(before, s.Snapshot()) {
					t.Errorf("accepted %s", payload)
				}
			}
		})
	}
}

func TestStoreOptionalAssignmentRepair(t *testing.T) {
	part := "part"
	c := &snapshotClient{jobs: []printago.PrintJob{{ID: "job", Status: "pending", PartID: &part}}}
	s := printago.NewStore(c)
	s.Connected(t.Context())
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	c.mu.Lock()
	c.blockGetAssignments = blockFirstCall(entered, release)
	c.mu.Unlock()
	s.Enqueue(assignmentTopic, []byte("{"))
	waitSnapshot(t, entered)
	if snap := s.Snapshot(); !snap.Ready || !snap.FilamentReady {
		t.Fatal("optional repair blocked automation")
	}
}

func TestStoreRowRecovery(t *testing.T) {
	for name, payload := range map[string]string{
		"unknown insert": entityEnvelope("INSERT", "printers", `"row":{"id":"row","name":"fresh"}`, ""),
		"unknown entity": entityEnvelope("UPDATE", "printers", `"row":{"id":"row","name":"fresh"}`, ""),
		"unknown patch":  entityEnvelope("UPDATE", "printers", "", `{"row":{"name":{"new":"fresh"}}}`),
		"null patch":     entityEnvelope("UPDATE", "printers", "", `{"row":null}`),
		"empty object":   entityEnvelope("UPDATE", "printers", `"row":{}`, ""),
		"wrong identity": entityEnvelope("UPDATE", "printers", `"row":{"id":"other"}`, ""),
	} {
		t.Run(name, func(t *testing.T) {
			c := &snapshotClient{}
			s := printago.NewStore(c)
			s.Connected(t.Context())
			entered, release := make(chan struct{}), make(chan struct{})
			c.mu.Lock()
			c.printers = []printago.Printer{{ID: "row", Name: "fresh"}}
			c.blockGetPrinters = blockFirstCall(entered, release)
			c.calls = nil
			c.mu.Unlock()
			s.Enqueue(printerTopic, []byte(payload))
			waitSnapshot(t, entered)
			snap := s.Snapshot()
			close(release)
			if snap.Ready || snap.FilamentReady {
				t.Fatal("ready during printer repair")
			}
			deadline := time.After(time.Second)
			for !s.Snapshot().Ready {
				select {
				case <-deadline:
					t.Fatal("never repaired")
				case <-time.After(time.Millisecond):
				}
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			if len(c.calls) != 1 || s.Printers()["row"].Name != "fresh" {
				t.Fatalf("unexpected repair %v", c.calls)
			}
		})
	}
}

func TestStorePrinterNullFields(t *testing.T) {
	for _, tc := range []struct {
		topic, collection, row, nullable string
		fields                           []string
	}{
		{printerTopic, "printers", `"row":{"id":"row","name":"P","isOnline":true,"confirmedReady":true,"tags":["a"],"printingJobId":"j"}`, "printingJobId", []string{"name", "isOnline", "confirmedReady", "tags"}},
		{slotTopic, "printer_slots", `"row":{"id":"row","printerId":"p","slotIndex":3,"amsIndex":1,"materialId":"m"}`, "materialId", []string{"printerId", "slotIndex", "amsIndex"}},
	} {
		t.Run(tc.collection, func(t *testing.T) {
			s := printago.NewStore(nil)
			applyEntity(t, s, tc.topic, entityEnvelope("INSERT", tc.collection, tc.row, ""))
			patch := func(field string) string {
				return entityEnvelope("UPDATE", tc.collection, "", fmt.Sprintf(`{"row":{%q:{"new":null}}}`, field))
			}
			applyEntity(t, s, tc.topic, patch(tc.nullable))
			if s.Printers()["row"].PrintingJobID != nil || s.PrinterSlots()["row"].MaterialID != nil {
				t.Fatalf("null did not clear %s", tc.nullable)
			}
			before := s.Snapshot()
			for _, field := range tc.fields {
				full := entityEnvelope("UPDATE", tc.collection, fmt.Sprintf(`"row":{"id":"row",%q:null}`, field), "")
				for _, payload := range []string{patch(field), full} {
					if err := s.Apply(tc.topic, []byte(payload)); err == nil {
						t.Errorf("accepted %s", payload)
					}
				}
			}
			after := s.Snapshot()
			if !reflect.DeepEqual(before.Printers, after.Printers) || !reflect.DeepEqual(before.Slots, after.Slots) {
				t.Error("malformed update changed stored row")
			}
		})
	}
}

func TestStoreJobFieldRepair(t *testing.T) {
	for _, payload := range []string{
		entityEnvelope("INSERT", "print_jobs", `"j":{"id":"j","status":null,"createdAt":"today","partName":"bad","queueOrder":1,"hidden":false}`, ""),
		entityEnvelope("INSERT", "print_jobs", `"j":{"id":"j","status":"unknown","createdAt":"today","partName":"bad","queueOrder":1,"hidden":false}`, ""),
		entityEnvelope("UPDATE", "print_jobs", `"j":{"status":""}`, ""),
		entityEnvelope("UPDATE", "print_jobs", "", `{"j":{"status":{"new":null}}}`),
		entityEnvelope("UPDATE", "print_jobs", "", `{"j":{"status":{"new":"unknown"}}}`),
		entityEnvelope("UPDATE", "print_jobs", "", `{"j":{"hidden":{"new":null},"status":{"new":"printing"}}}`),
		entityEnvelope("UPDATE", "print_jobs", `"j":{"requiredPrinterTags":null}`, ""),
		entityEnvelope("UPDATE", "print_jobs", `"j":{"queueOrder":null}`, ""),
		entityEnvelope("INSERT", "print_jobs", `"j":{"id":"other","status":"printing","createdAt":"today","partName":"bad","queueOrder":1,"hidden":false}`, ""),
		entityEnvelope("UPDATE", "print_jobs", `"j":{"id":"other","status":"printing"}`, ""),
		entityEnvelope("UPDATE", "print_jobs", "", `{"j":{"id":{"new":"other"},"status":{"new":"printing"}}}`),
		entityEnvelope("UPDATE", "print_jobs", "", `{"j":{"id":{"new":null},"hidden":{"new":true}}}`),
		entityEnvelope("UPDATE", "print_jobs", "", `{"j":null}`),
	} {
		c := &snapshotClient{jobs: []printago.PrintJob{{ID: "j", Status: "pending"}}}
		s := printago.NewStore(c)
		s.Connected(t.Context())
		entered, release := make(chan struct{}), make(chan struct{})
		c.blockGetPrintJobs = blockFirstCall(entered, release)
		err := s.Apply(printJobTopic, []byte(payload))
		if err == nil || s.PrintJobs()["j"].Status != "pending" {
			t.Errorf("accepted malformed event %s", payload)
		} else {
			waitSnapshot(t, entered)
		}
		close(release)
	}
}

func TestStoreUnknownPatchRepair(t *testing.T) {
	c := &snapshotClient{}
	s := printago.NewStore(c)
	s.Connected(t.Context())
	c.printers = []printago.Printer{{ID: "p", Name: "old", IsOnline: true}}
	c.slots = []printago.PrinterSlot{{ID: "s", PrinterID: "p", SlotIndex: 3}}
	applyEntity(t, s, "printers", entityEnvelope("UPDATE", "printers", "", `{"p":{"name":{"new":"new"}}}`))
	applyEntity(t, s, "printer_slots", entityEnvelope("UPDATE", "printer_slots", "", `{"s":{"slotIndex":{"new":2}}}`))
	deadline := time.After(time.Second)
	for !s.Snapshot().Ready {
		select {
		case <-deadline:
			t.Fatal("repair did not finish")
		case <-time.After(time.Millisecond):
		}
	}
	if p := s.Printers()["p"]; p.Name != "new" || !p.IsOnline {
		t.Errorf("printer %+v", p)
	}
	if slot := s.PrinterSlots()["s"]; slot.SlotIndex != 2 || slot.PrinterID != "p" {
		t.Errorf("slot %+v", slot)
	}
}

func TestStoreUnknownPatchExpiresAfterRepairOmission(t *testing.T) {
	c := &snapshotClient{}
	s := printago.NewStore(c)
	s.Connected(t.Context())
	changes, cancel := s.SubscribeChanges()
	defer cancel()
	applyEntity(t, s, "printers", entityEnvelope("UPDATE", "printers", "", `{"p":{"name":{"new":"obsolete"}}}`))
	deadline := time.After(time.Second)
	for !s.Snapshot().Ready {
		select {
		case <-changes:
		case <-deadline:
			t.Fatal("repair did not finish")
		}
	}
	c.printers = []printago.Printer{{ID: "p", Name: "current"}}
	s.RefreshPrinters(t.Context())
	if got := s.Printers()["p"].Name; got != "current" {
		t.Fatalf("later baseline overwritten by expired patch: %q", got)
	}
}

func TestStoreUnknownPatchSuperseded(t *testing.T) {
	for _, action := range []string{"DELETE", "INSERT", "UPDATE", "reconnect"} {
		t.Run(action, func(t *testing.T) {
			c := &snapshotClient{}
			s := printago.NewStore(c)
			s.Connected(t.Context())
			entered, release := make(chan struct{}), make(chan struct{})
			c.printers = []printago.Printer{{ID: "p", Name: "baseline"}}
			c.blockGetPrinters = blockFirstCall(entered, release)
			applyEntity(t, s, "printers", entityEnvelope("UPDATE", "printers", "", `{"p":{"name":{"new":"patch"},"isOnline":{"new":true}}}`))
			waitSnapshot(t, entered)
			want := printago.Printer{ID: "p", Name: "replacement"}
			switch action {
			case "reconnect":
				s.Connected(t.Context())
				want.Name = "baseline"
			case "UPDATE":
				applyEntity(t, s, "printers", entityEnvelope(action, "printers", "", `{"p":{"name":{"new":"replacement"}}}`))
				want.IsOnline = true
			default:
				applyEntity(t, s, "printers", entityEnvelope(action, "printers", `"p":{"id":"p","name":"replacement"}`, ""))
				if action == "DELETE" {
					want = printago.Printer{}
				}
			}
			close(release)
			deadline := time.After(time.Second)
			for !s.Snapshot().Ready {
				select {
				case <-deadline:
					t.Fatal("repair did not finish")
				case <-time.After(time.Millisecond):
				}
			}
			if got := s.Printers()["p"]; !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v want %+v", got, want)
			}
		})
	}
}

func TestStoreUnknownCatalogPatches(t *testing.T) {
	part := "part"
	c := &snapshotClient{jobs: []printago.PrintJob{{ID: "job", Status: "pending", PartID: &part}}}
	s := printago.NewStore(c)
	s.Connected(t.Context())
	c.materials = []printago.Material{{ID: "m", Brand: "brand"}}
	c.variants = []printago.MaterialVariant{{ID: "v", MaterialID: "m"}}
	c.assignments = map[string][]printago.PartMaterialAssignment{part: {{ID: "a", PartID: part}}}
	for entity, patch := range map[string]string{
		"materials":                 `{"m":{"name":{"new":"PLA"}}}`,
		"material_variants":         `{"v":{"name":{"new":"red"}}}`,
		"part_material_assignments": `{"a":{"variantId":{"new":"v"}}}`,
	} {
		applyEntity(t, s, entity, entityEnvelope("UPDATE", entity, "", patch))
	}
	deadline := time.After(time.Second)
	for !s.Snapshot().FilamentReady || len(s.PartMaterialAssignments()) == 0 {
		select {
		case <-deadline:
			t.Fatal("repairs did not finish")
		case <-time.After(time.Millisecond):
		}
	}
	if m := s.Materials()["m"]; m.Name != "PLA" || m.Brand != "brand" {
		t.Errorf("material %+v", m)
	}
	if v := s.MaterialVariants()["v"]; v.Name != "red" || v.MaterialID != "m" {
		t.Errorf("variant %+v", v)
	}
	if a := s.PartMaterialAssignments()["a"]; a.VariantID != "v" || a.PartID != part {
		t.Errorf("assignment %+v", a)
	}
}

func TestStoreSuccessiveRepairOccupancy(t *testing.T) {
	c := &snapshotClient{printers: []printago.Printer{{ID: "p"}}}
	s := printago.NewStore(c)
	s.Connected(t.Context())
	entered, release := make(chan struct{}), make(chan struct{})
	c.blockGetPrinters = blockFirstCall(entered, release)
	applyEntity(t, s, "printers", "{")
	waitSnapshot(t, entered)
	applyEntity(t, s, "printers", entityEnvelope("UPDATE", "printers", "", `{"p":{"isOnline":{"new":true}}}`))
	if err := s.Apply("printers", []byte(entityEnvelope("UPDATE", "printers", "", `{"p":{"printingJobId":{"new":123}}}`))); err == nil {
		t.Error("accepted malformed occupancy")
	}
	job := "active"
	c.printers = []printago.Printer{{ID: "p", IsOnline: true, PrintingJobID: &job}}
	close(release)
	deadline := time.After(time.Second)
	for !s.Snapshot().Ready {
		select {
		case <-deadline:
			t.Fatal("repair did not finish")
		case <-time.After(time.Millisecond):
		}
	}
	if p := s.Printers()["p"]; p.PrintingJobID == nil || *p.PrintingJobID != job {
		t.Errorf("stale occupancy %+v", p)
	}
}

func TestStoreMalformedPatchDuringRead(t *testing.T) {
	for _, collection := range []string{"printers", "print_jobs"} {
		t.Run(collection, func(t *testing.T) {
			c := &snapshotClient{
				printers: []printago.Printer{{ID: "row"}},
				jobs:     []printago.PrintJob{{ID: "row", Status: "pending"}},
			}
			s := printago.NewStore(c)
			refresh := s.RefreshPrinters
			if collection == "print_jobs" {
				refresh = s.RefreshPrintJobs
			}
			refresh(t.Context())
			entered, release := make(chan struct{}), make(chan struct{})
			c.printers, c.jobs = nil, nil
			c.blockGetPrinters = blockFirstCall(entered, release)
			c.blockGetPrintJobs = c.blockGetPrinters
			done := startRefresh(t, entered, func() { refresh(t.Context()) })
			for _, payload := range []string{
				entityEnvelope("UPDATE", collection, "", `{"row":null}`),
				entityEnvelope("UPDATE", collection, "", `{"row":{}}`),
				entityEnvelope("UPDATE", collection, "", ""),
				entityEnvelope("UPDATE", collection, `"row":{}`, ""),
				entityEnvelope("UPDATE", collection, "", `{"":{"name":{"new":"bad"}}}`),
			} {
				if s.Apply(collection, []byte(payload)) == nil {
					t.Errorf("accepted %s", payload)
				}
			}
			close(release)
			waitSnapshot(t, done)
			if len(s.Printers())+len(s.PrintJobs()) != 0 {
				t.Fatal("malformed patch preserved a row omitted from REST")
			}
		})
	}
}

func TestAssignmentDemand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		c := &snapshotClient{blockGetAssignments: func() { <-release }, assignments: map[string][]printago.PartMaterialAssignment{"p": {{ID: "a", PartID: "p"}, {ID: "b", PartID: "p"}}}}
		s := printago.NewStore(c)
		go s.Run(t.Context())
		get := func(part string, want int) {
			rows, err := s.GetPartMaterialAssignments(t.Context(), part)
			if err != nil || len(rows) != want {
				t.Errorf("%s: %+v, %v, want %d", part, rows, err, want)
			}
		}
		go get("p", 0)
		go get("p", 0)
		synctest.Wait()
		if n := partAssignmentCalls(c)["p"]; n != 1 {
			t.Errorf("calls during miss %d", n)
		}
		applyEntity(t, s, assignmentTopic, entityEnvelope("INSERT", "part_material_assignments", `"a":{"id":"a","partId":"q"}`, ""))
		applyEntity(t, s, assignmentTopic, entityEnvelope("DELETE", "part_material_assignments", `"b":{"id":"b"}`, ""))
		close(release)
		synctest.Wait()
		get("p", 0)
		c.assignments["q"] = []printago.PartMaterialAssignment{{ID: "a", PartID: "q"}}
		get("q", 1)
		applyEntity(t, s, assignmentTopic, entityEnvelope("UPDATE", "part_material_assignments", "", `{"a":{"partId":{"new":"p"}}}`))
		get("q", 0)
		get("p", 1)
		applyEntity(t, s, assignmentTopic, entityEnvelope("DELETE", "part_material_assignments", `"a":{"id":"a"}`, ""))
		get("p", 0)
		if calls := partAssignmentCalls(c); calls["p"] != 1 || calls["q"] != 1 {
			t.Fatalf("calls %v", calls)
		}
	})
}

func TestAssignmentRetry(t *testing.T) {
	a, b := "a", "b"
	c := &snapshotClient{jobs: []printago.PrintJob{{ID: "1", PartID: &a}, {ID: "2", PartID: &b}}, assignmentErr: map[string]error{a: errors.New("failed")}}
	s := printago.NewStore(c)
	s.Connected(t.Context())
	if _, err := s.GetPartMaterialAssignments(t.Context(), a); err == nil {
		t.Fatal("failure became known empty")
	}
	c.assignmentErr = nil
	changes, stop := s.SubscribeChanges()
	defer stop()
	for _, id := range []string{a, b, a, b} {
		if rows, err := s.GetPartMaterialAssignments(t.Context(), id); err != nil || rows == nil || len(rows) != 0 {
			t.Fatalf("%s: %v %v", id, rows, err)
		}
	}
	if calls := partAssignmentCalls(c); calls[a] != 3 || calls[b] != 1 {
		t.Fatalf("calls %v", calls)
	}
	select {
	case change := <-changes:
		if change&printago.AssignmentsChanged == 0 {
			t.Fatal(change)
		}
	default:
		t.Fatal("no arrival notification")
	}
}

func TestAssignmentArrivalDoesNotReenterRender(t *testing.T) {
	s := printago.NewStore(&snapshotClient{})
	depth := 0
	s.SetOnChange(func() {
		depth++
		defer func() { depth-- }()
		if depth > 1 {
			t.Error("recursive render")
			return
		}
		_, _ = s.GetPartMaterialAssignments(t.Context(), "second")
	})
	_, _ = s.GetPartMaterialAssignments(t.Context(), "first")
}

func TestAssignmentReconnectFencesDemand(t *testing.T) {
	c := loadedClient()
	entered, release := make(chan struct{}), make(chan struct{})
	c.blockGetAssignments = blockFirstCall(entered, release)
	s := printago.NewStore(c)
	done := startRefresh(t, entered, func() { _, _ = s.GetPartMaterialAssignments(t.Context(), "part-1") })
	c.mu.Lock()
	c.assignments = nil
	c.mu.Unlock()
	s.Connected(t.Context())
	close(release)
	waitSnapshot(t, done)
	if rows, err := s.GetPartMaterialAssignments(t.Context(), "part-1"); err != nil || len(rows) != 0 {
		t.Fatalf("stale demand %v %v", rows, err)
	}
}

func TestAssignmentDemandAndRefreshShareRead(t *testing.T) {
	for _, first := range []string{"demand", "refresh"} {
		t.Run(first, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := "p"
				release := make(chan struct{})
				c := &snapshotClient{jobs: []printago.PrintJob{{ID: "j", PartID: &p}}, blockGetAssignments: func() { <-release }, assignments: map[string][]printago.PartMaterialAssignment{p: {{ID: "a", PartID: p}}}}
				s := printago.NewStore(c)
				go s.Run(t.Context())
				s.RefreshPrintJobs(t.Context())
				demand := func() {
					if rows, err := s.GetPartMaterialAssignments(t.Context(), p); err != nil || len(rows) != 1 {
						t.Errorf("rows %v err %v", rows, err)
					}
				}
				refresh := func() { s.RefreshPartAssignments(t.Context()) }
				if first == "refresh" {
					demand, refresh = refresh, demand
				}
				go demand()
				synctest.Wait()
				if first == "demand" {
					applyEntity(t, s, assignmentTopic, entityEnvelope("INSERT", "part_material_assignments", `"a":{"id":"a","partId":"p","priority":5}`, ""))
				}
				go refresh()
				synctest.Wait()
				close(release)
				synctest.Wait()
				if first == "demand" && s.PartMaterialAssignments()["a"].Priority != 5 {
					t.Error("lost MQTT update")
				}
				if n := partAssignmentCalls(c)[p]; n != 1 {
					t.Errorf("got %d reads, want 1", n)
				}
			})
		})
	}
}

func TestAssignmentRetireLastJob(t *testing.T) {
	p, q, r := "p", "q", "r"
	c := &snapshotClient{jobs: []printago.PrintJob{{ID: "1", PartID: &p}, {ID: "2", PartID: &q}, {ID: "3", PartID: &r}, {ID: "4", PartID: &p}}, assignments: map[string][]printago.PartMaterialAssignment{p: {{ID: "a", PartID: p}}}, assignmentErr: map[string]error{r: errors.New("failed")}}
	s := printago.NewStore(c)
	go s.Run(t.Context())
	s.Connected(t.Context())
	c.jobs = c.jobs[3:]
	s.RefreshPrintJobs(t.Context())
	if len(s.PartMaterialAssignments()) != 1 {
		t.Error("dropped shared part")
	}
	c.jobs = nil
	s.RefreshPrintJobs(t.Context())
	if len(s.PartMaterialAssignments()) != 0 {
		t.Error("retained obsolete rows")
	}
	c.assignmentErr = nil
	for _, part := range []string{p, q, r} {
		_, _ = s.GetPartMaterialAssignments(t.Context(), part)
		if n := partAssignmentCalls(c)[part]; n != 2 {
			t.Errorf("%s got %d calls, want fresh lookup", part, n)
		}
	}
}

func TestAssignmentLateDemandAfterRemoval(t *testing.T) {
	p := "p"
	c := &snapshotClient{jobs: []printago.PrintJob{{ID: "1", PartID: &p}}, assignments: map[string][]printago.PartMaterialAssignment{p: {{ID: "a", PartID: p}}}}
	s := printago.NewStore(c)
	s.Connected(t.Context())
	c.jobs = nil
	s.RefreshPrintJobs(t.Context())
	_, _ = s.GetPartMaterialAssignments(t.Context(), p)
	if len(s.PartMaterialAssignments()) != 0 {
		t.Error("stale consumer repopulated retired part")
	}
}

func TestAssignmentUnusedEvents(t *testing.T) {
	p := "p"
	c := &snapshotClient{jobs: []printago.PrintJob{{ID: "j", PartID: &p}}, assignments: map[string][]printago.PartMaterialAssignment{p: {{ID: "a", PartID: p}}}}
	s := printago.NewStore(c)
	s.Connected(t.Context())
	applyEntity(t, s, assignmentTopic, entityEnvelope("INSERT", "part_material_assignments", `"b":{"id":"b","partId":"unused"}`, ""))
	applyEntity(t, s, assignmentTopic, entityEnvelope("UPDATE", "part_material_assignments", "", `{"a":{"partId":{"new":"unused"}}}`))
	if rows := s.PartMaterialAssignments(); len(rows) != 0 {
		t.Fatalf("unused assignments retained: %v", rows)
	}
	if rows, err := s.GetPartMaterialAssignments(t.Context(), p); err != nil || len(rows) != 0 {
		t.Fatalf("old index %v %v", rows, err)
	}
}

func TestAssignmentPatchBeforeJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := "p"
		c := &snapshotClient{assignments: map[string][]printago.PartMaterialAssignment{p: {{ID: "a", PartID: p, MaterialID: "base", VariantID: "old"}}}}
		s := printago.NewStore(c)
		s.Connected(t.Context())
		go s.Run(t.Context())
		applyEntity(t, s, assignmentTopic, entityEnvelope("UPDATE", "part_material_assignments", "", `{"a":{"variantId":{"new":"fresh"}}}`))
		synctest.Wait()
		c.jobs = []printago.PrintJob{{ID: "j", PartID: &p}}
		s.RefreshPrintJobs(t.Context())
		rows, err := s.GetPartMaterialAssignments(t.Context(), p)
		if err != nil || len(rows) != 1 || rows[0].VariantID != "fresh" || rows[0].MaterialID != "base" {
			t.Fatalf("demand %v %v", rows, err)
		}
		s.RefreshPartAssignments(t.Context())
		if got := s.PartMaterialAssignments()["a"].VariantID; got != "old" {
			t.Errorf("patch replayed: %v", got)
		}
	})
}

func TestAssignmentPatchExpiresOnScopedOmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := "p"
		c := &snapshotClient{jobs: []printago.PrintJob{{ID: "j", PartID: &p}}}
		s := printago.NewStore(c)
		go s.Run(t.Context())
		s.Connected(t.Context())
		applyEntity(t, s, assignmentTopic, entityEnvelope("UPDATE", "part_material_assignments", "", `{"a":{"partId":{"new":"p"},"variantId":{"new":"obsolete"}}}`))
		synctest.Wait()
		c.assignments = map[string][]printago.PartMaterialAssignment{p: {{ID: "a", PartID: p, VariantID: "current"}}}
		s.RefreshPartAssignments(t.Context())
		if got := s.PartMaterialAssignments()["a"].VariantID; got != "current" {
			t.Errorf("expired patch replayed: %v", got)
		}
	})
}

func TestReconciliationSixHours(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := loadedClient()
		c.settingsSet = true
		id := "busy"
		c.printers[0].PrintingJobID = &id
		c.jobsByID = map[string]printago.PrintJob{id: {ID: id, Status: "printing"}}
		s := printago.NewStore(c)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s.Connected(ctx)
		rev := s.Snapshot().Revision
		go s.Run(ctx)
		synctest.Wait()
		time.Sleep(6 * time.Hour)
		synctest.Wait()
		calls := c.snapshotCalls()
		for name, want := range map[string]int{"GetPrintJobs": 73, "GetStoreSettings": 361, "GetActivePrintJobs": 25, "GetPrintJob": 25, "GetPrinters": 13, "GetPrinterSlots": 13, "GetMaterials": 2, "GetMaterialVariants": 2, "GetPartMaterialAssignments": 1, "GetPrintJobTelemetry": 0} {
			if got := callCount(calls, name); got != want {
				t.Errorf("%s got %d want %d", name, got, want)
			}
		}
		if s.Snapshot().Revision != rev {
			t.Error("unchanged reads published changes")
		}
	})
}

func TestReconciliationRetriesFailedCollections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := loadedClient()
		c.settingsSet = true
		c.printersErr = errors.New("offline")
		c.materialsErr = c.printersErr
		s := printago.NewStore(c)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s.Connected(ctx)
		go s.Run(ctx)
		synctest.Wait()
		time.Sleep(6 * time.Second)
		synctest.Wait()
		if s.Snapshot().Ready || callCount(c.snapshotCalls(), "GetPrinters") != 3 {
			t.Fatal("expected failed snapshot and retries after 1 and 3 seconds")
		}
		c.mu.Lock()
		c.printersErr = nil
		c.mu.Unlock()
		time.Sleep(time.Second)
		synctest.Wait()
		if snap := s.Snapshot(); !snap.Ready || snap.FilamentReady {
			t.Fatal("printer recovery must unblock only queue")
		}
		c.mu.Lock()
		c.materialsErr = nil
		c.mu.Unlock()
		time.Sleep(8 * time.Second)
		synctest.Wait()
		if !s.Snapshot().FilamentReady || callCount(c.snapshotCalls(), "GetPrinterSlots") != 1 {
			t.Fatal("expected scoped recovery")
		}
		c.mu.Lock()
		c.jobsErr = errors.New("offline")
		c.mu.Unlock()
		time.Sleep(5*time.Minute - 15*time.Second)
		synctest.Wait()
		if snap := s.Snapshot(); snap.Ready || !snap.Failed["print_jobs"] || len(snap.Pending) != 1 {
			t.Fatal("failed refresh must pause and retain jobs")
		}
		c.mu.Lock()
		c.jobsErr = nil
		c.mu.Unlock()
		time.Sleep(time.Second)
		synctest.Wait()
		if !s.Snapshot().Ready {
			t.Fatal("pending retry did not restore readiness")
		}
	})
}

func TestReconciliationTimeoutAndDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := loadedClient()
		c.settingsSet = true
		c.onGetPrintJobs = func(ctx context.Context) { <-ctx.Done() }
		s := printago.NewStore(c)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go s.Run(ctx)
		s.Connected(ctx)
		if !s.Snapshot().Failed["print_jobs"] {
			t.Fatal("timeout not reported")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if callCount(c.snapshotCalls(), "GetPrintJobs") != 2 {
			t.Fatal("startup timeout not retried")
		}
		s.ConnectionLost()
		synctest.Wait()
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if calls := c.snapshotCalls(); callCount(calls, "GetPrintJobs") != 3 || callCount(calls, "GetPrinters") != 1 || s.Snapshot().Ready {
			t.Fatal("expected scoped retry while paused", calls)
		}
		c.mu.Lock()
		c.onGetPrintJobs = nil
		c.mu.Unlock()
		s.Connected(ctx)
		time.Sleep(time.Second)
		synctest.Wait()
		if !s.Snapshot().Ready || callCount(c.snapshotCalls(), "GetPrintJobs") != 4 {
			t.Fatal("expected one reconnect snapshot")
		}
	})
}

func TestReconciliationAfterInterruptedReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := loadedClient()
		c.settingsSet = true
		s := printago.NewStore(c)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s.Connected(ctx)
		go s.Run(ctx)
		s.ConnectionLost()

		draining, release := make(chan struct{}), make(chan struct{})
		go s.ConnectedAfterDrain(ctx, func() {
			close(draining)
			<-release
		})
		<-draining
		s.ConnectionLost()
		close(release)
		synctest.Wait()
		time.Sleep(30 * time.Minute)
		synctest.Wait()
		calls := c.snapshotCalls()
		for name, want := range map[string]int{"GetPrintJobs": 8, "GetActivePrintJobs": 4, "GetPrinters": 3, "GetPrinterSlots": 3} {
			if got := callCount(calls, name); got != want {
				t.Errorf("%s got %d want %d", name, got, want)
			}
		}
		if snap := s.Snapshot(); snap.Ready || snap.FilamentReady {
			t.Fatal("outage reads resumed automation")
		}
	})
}

func TestReconciliationRetriesOnlyFailedStartupParts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := loadedClient()
		part := "part-2"
		c.jobs = append(c.jobs, printago.PrintJob{ID: "job2", PartID: &part})
		c.assignmentErr = map[string]error{part: errors.New("offline")}
		s := printago.NewStore(c)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s.Connected(ctx)
		c.mu.Lock()
		c.assignmentErr = nil
		c.mu.Unlock()
		go s.Run(ctx)
		synctest.Wait()
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if !s.Snapshot().Ready || callCount(c.snapshotCalls(), "GetPartMaterialAssignments") != 3 {
			t.Fatal("expected only failed startup part to retry")
		}
	})
}

func TestAutomationBetweenWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := loadedClient()
		s := printago.NewStore(c)
		s.Connected(t.Context())
		go s.Run(t.Context())
		begin := func(kind printago.AutomationKind) context.Context {
			ctx, cancel, ok := printago.BeginAutomation(t.Context(), s, kind)
			if !ok || printago.AutomationError(ctx) != nil {
				t.Fatal("first write blocked", kind)
			}
			t.Cleanup(cancel)
			return ctx
		}
		queue, tags := begin(printago.QueueAutomation), begin(printago.FilamentAutomation)
		c.materialsErr = errors.New("offline")
		s.RefreshMaterials(t.Context())
		if printago.AutomationError(queue) != nil || printago.AutomationError(tags) == nil {
			t.Error("only tag writes should stop")
		}
		c.materialsErr = nil
		s.RefreshMaterials(t.Context())
		if printago.AutomationError(tags) == nil {
			t.Error("old tag pass revived")
		}
		tags = begin(printago.FilamentAutomation)
		c.printersErr = errors.New("offline")
		s.RefreshPrinters(t.Context())
		if printago.AutomationError(queue) == nil || printago.AutomationError(tags) == nil {
			t.Error("critical failure allowed second write")
		}
		c.printersErr = nil
		s.RefreshPrinters(t.Context())
		if printago.AutomationError(queue) == nil || printago.AutomationError(tags) == nil {
			t.Error("old passes revived")
		}
		queue = begin(printago.QueueAutomation)
		if err := s.Apply(printerTopic, []byte("{")); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if printago.AutomationError(queue) == nil {
			t.Error("repair allowed stale write")
		}
		begin(printago.QueueAutomation)
	})
}

func TestPendingInsertRequiresPlanningFields(t *testing.T) {
	client := &snapshotClient{jobsByID: map[string]printago.PrintJob{"j": {ID: "j", Status: "pending", Priority: 3, RequiredPrinterTags: map[string]string{"plate": "gold"}}}}
	store := printago.NewStore(client)
	store.Connected(t.Context())
	for _, extra := range []string{"", `,"priority":3`, `,"requiredPrinterTags":{"plate":"gold"}`} {
		applyPrintJobs(t, store, entityEnvelope("INSERT", "print_jobs", `"j":{"id":"j","partName":"clip","status":"pending","hidden":false,"queueOrder":2,"createdAt":"today"`+extra+`}`, ""))
		if job := storedPrintJob(t, store, "j"); job.Priority != 3 || job.RequiredPrinterTags["plate"] != "gold" {
			t.Errorf("lost planning data %+v", job)
		}
	}
	if got := callCount(client.snapshotCalls(), "GetPrintJob"); got != 1 {
		t.Errorf("point reads = %d", got)
	}
}

func TestActiveRequeueRetainsPlanningInputs(t *testing.T) {
	for _, status := range []string{"printing", "paused", "sending-to-printer", "failed"} {
		t.Run(status, func(t *testing.T) {
			store := printago.NewStore(&snapshotClient{jobsByID: map[string]printago.PrintJob{"j": {
				ID: "j", Status: status, Priority: 1000, RequiredPrinterTags: map[string]string{"operator": "blue"},
			}}})
			store.Connected(t.Context())
			applyPrintJobs(t, store, fmt.Sprintf(`{"action":"INSERT","entityType":"print_jobs","entities":{"j":{"id":"j","partName":"plate","createdAt":"2026-12-09T15:00:00Z","hidden":false,"queueOrder":1,"status":%q}}}`, status))
			applyPrintJobs(t, store, `{"action":"UPDATE","entityType":"print_jobs","changes":{"j":{"status":{"new":"pending"}}}}`)
			if jobs := store.PrintJobs(); len(jobs) != 1 || jobs["j"].Priority != 1000 || jobs["j"].RequiredPrinterTags["operator"] != "blue" {
				t.Fatalf("requeued jobs = %+v", jobs)
			}
		})
	}
}
