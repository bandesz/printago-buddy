package printago_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/bandesz/printago-buddy/internal/printago"
)

const (
	printJobTopic = "stores/store-1/entities/print_jobs"
	buildThumb    = "https://cdn.example/build.png"
	partThumb     = "https://cdn.example/part.png"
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

func uriString(t *testing.T, uri *string) string {
	t.Helper()
	if uri == nil {
		t.Fatal("uri is nil")
	}
	return *uri
}
