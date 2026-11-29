package printago_test

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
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
	store := printago.NewStore()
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
	if job.ID != "" || job.Label != "" || job.Status != "" {
		t.Errorf("omitted fields = id %q label %q status %q, want zero values", job.ID, job.Label, job.Status)
	}
	if len(job.MaterialAssignments) != 0 {
		t.Errorf("materialAssignments = %#v, want empty so the kept partBuild supplies filaments", job.MaterialAssignments)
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

func TestStoreApplyPrintJobDelete(t *testing.T) {
	store := printago.NewStore()
	insertPrintJob(t, store, "job1", seededPrintJobJSON("job1"))
	insertPrintJob(t, store, "job2", `{"id": "job2", "partName": "other"}`)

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
	store := printago.NewStore()
	insertPrintJob(t, store, "job1", seededPrintJobJSON("job1"))
	insertPrintJob(t, store, "job2", `{"id": "job2", "partName": "other"}`)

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
		store := printago.NewStore()
		applyEntity(t, store, printerTopic, entityEnvelope("INSERT", "printers", `"p1": {"id": "p1", "name": "A1", "tags": ["filament_pla"]}, "p2": {"id": "p2", "name": "keep"}`, ""))

		got := storedPrinter(t, store, "p1")
		if got.ID != "p1" || got.Name != "A1" || len(got.Tags) != 1 || got.Tags[0] != "filament_pla" {
			t.Errorf("insert = %+v, want id p1 name A1 tag filament_pla", got)
		}

		applyEntity(t, store, printerTopic, entityEnvelope("UPDATE", "printers", `"p1": {"name": "A2"}`, ""))
		got = storedPrinter(t, store, "p1")
		if got.Name != "A2" {
			t.Errorf("name = %q, want A2", got.Name)
		}
		if got.ID != "" || got.Tags != nil {
			t.Errorf("omitted fields id %q tags %#v, want zero values", got.ID, got.Tags)
		}
		if store.Printers()["p2"].Name != "keep" {
			t.Errorf("p2 = %+v, want the other printer kept", store.Printers()["p2"])
		}
	})

	t.Run("slot", func(t *testing.T) {
		store := printago.NewStore()
		materialID := "m1"
		variantID := "v1"
		applyEntity(t, store, slotTopic, entityEnvelope("INSERT", "printer_slots", `"s1": {"id": "s1", "printerId": "p1", "materialId": "m1", "variantId": "v1", "amsIndex": 0, "slotIndex": 2}`, ""))

		got := storedSlot(t, store, "s1")
		want := printago.PrinterSlot{ID: "s1", PrinterID: "p1", MaterialID: &materialID, VariantID: &variantID, AmsIndex: 0, SlotIndex: 2}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("insert = %+v, want %+v", got, want)
		}

		applyEntity(t, store, slotTopic, entityEnvelope("UPDATE", "printer_slots", `"s1": {"printerId": "p2"}`, ""))
		got = storedSlot(t, store, "s1")
		if got.PrinterID != "p2" {
			t.Errorf("printerId = %q, want p2", got.PrinterID)
		}
		if got.ID != "" || got.MaterialID != nil || got.VariantID != nil || got.AmsIndex != 0 || got.SlotIndex != 0 {
			t.Errorf("omitted fields = %+v, want zero values", got)
		}
	})

	t.Run("material", func(t *testing.T) {
		store := printago.NewStore()
		applyEntity(t, store, materialTopic, entityEnvelope("INSERT", "materials", `"m1": {"id": "m1", "name": "PLA Basic", "brand": "Bambu", "type": "PLA"}`, ""))

		got := storedMaterial(t, store, "m1")
		if got != (printago.Material{ID: "m1", Name: "PLA Basic", Brand: "Bambu", Type: "PLA"}) {
			t.Errorf("insert = %+v, want PLA Basic", got)
		}

		applyEntity(t, store, materialTopic, entityEnvelope("UPDATE", "materials", `"m1": {"name": "PETG"}`, ""))
		got = storedMaterial(t, store, "m1")
		if got != (printago.Material{Name: "PETG"}) {
			t.Errorf("update = %+v, want name PETG and zero values for omitted fields", got)
		}
	})

	t.Run("variant", func(t *testing.T) {
		store := printago.NewStore()
		color := "#FF00FFFF"
		applyEntity(t, store, variantTopic, entityEnvelope("INSERT", "material_variants", `"v1": {"id": "v1", "materialId": "m1", "name": "Magenta", "color": "#FF00FFFF"}`, ""))

		got := storedVariant(t, store, "v1")
		want := printago.MaterialVariant{ID: "v1", MaterialID: "m1", Name: "Magenta", Color: &color}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("insert = %+v, want %+v", got, want)
		}

		applyEntity(t, store, variantTopic, entityEnvelope("UPDATE", "material_variants", `"v1": {"name": "Cyan"}`, ""))
		got = storedVariant(t, store, "v1")
		if got != (printago.MaterialVariant{Name: "Cyan"}) {
			t.Errorf("update = %+v, want name Cyan and zero values for omitted fields", got)
		}
	})

	t.Run("partAssignment", func(t *testing.T) {
		store := printago.NewStore()
		applyEntity(t, store, assignmentTopic, entityEnvelope("INSERT", "part_material_assignments", `"a1": {"id": "a1", "partId": "part-1", "materialId": "m1", "variantId": "v1", "materialType": "PLA", "index": 1, "priority": 3}`, ""))

		got := storedAssignment(t, store, "a1")
		want := printago.PartMaterialAssignment{ID: "a1", PartID: "part-1", MaterialID: "m1", VariantID: "v1", MaterialType: "PLA", Index: 1, Priority: 3}
		if got != want {
			t.Errorf("insert = %+v, want %+v", got, want)
		}
		if _, ok := store.PartMaterialAssignments()["part-1"]; ok {
			t.Fatal("assignment was stored by partId")
		}

		applyEntity(t, store, assignmentTopic, entityEnvelope("UPDATE", "part_material_assignments", `"a1": {"partId": "part-1", "priority": 4}`, ""))
		got = storedAssignment(t, store, "a1")
		if got != (printago.PartMaterialAssignment{PartID: "part-1", Priority: 4}) {
			t.Errorf("update = %+v, want partId part-1 priority 4 and zero values for omitted fields", got)
		}
	})
}

func TestStoreApplyOtherChangesMergeKeepsOtherFields(t *testing.T) {
	store := printago.NewStore()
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
		store := printago.NewStore()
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
		store := printago.NewStore()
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
		store := printago.NewStore()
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
			store := printago.NewStore()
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
	store := printago.NewStore()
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
	store := printago.NewStore()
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
	store := printago.NewStore()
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
	applyPrintJobs(t, store, fmt.Sprintf(`{
		"action": "INSERT",
		"entityType": "print_jobs",
		"storeId": "ignored",
		"entities": {%q: %s},
		"changes": {}
	}`, id, object))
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
