package smartqueue

import (
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/bandesz/printago-buddy/internal/printago"
)

const tagBatchSize = 500

// PinWrite is one job's requiredPrinterTags replacement.
type PinWrite struct {
	ID   string
	Tags map[string]string
}

// SkippedJob is a managed job left out of every write list.
type SkippedJob struct {
	ID  string
	Err error
}

type diffKind int

const (
	diffAdd diffKind = iota
	diffRemove
	diffPin
	diffSkip
)

type diffItem struct {
	created time.Time
	id      string
	kind    diffKind
	tags    map[string]string
	err     error
}

// TagDiff selects buddy-hold adds, buddy-hold removes, and printer.id pin writes.
// Adds and removes are oldest createdAt first, in batches of at most 500.
// Pins are oldest first. A merged-plate child is omitted.
func TagDiff(enabled bool, plan Plan, jobs []printago.PrintJob) (adds [][]string, removes [][]string, pins []PinWrite, skipped []SkippedJob) {
	items := make([]diffItem, 0, len(jobs))
	for _, job := range jobs {
		if isChildJob(job) {
			continue
		}
		created, readable := jobCreatedAt(job.CreatedAt)
		if enabled && !readable {
			continue
		}
		desired, err := desiredTags(enabled, plan, job)
		if err != nil {
			items = append(items, diffItem{created: created, id: job.ID, kind: diffSkip, err: err})
			continue
		}
		if maps.Equal(job.RequiredPrinterTags, desired) {
			continue
		}
		items = append(items, diffItem{
			created: created,
			id:      job.ID,
			kind:    classifyTags(enabled, plan, job, desired),
			tags:    desired,
		})
	}
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].created.Before(items[j].created)
	})

	var addIDs, removeIDs []string
	for _, item := range items {
		switch item.kind {
		case diffAdd:
			addIDs = append(addIDs, item.id)
		case diffRemove:
			removeIDs = append(removeIDs, item.id)
		case diffPin:
			pins = append(pins, PinWrite{ID: item.id, Tags: item.tags})
		case diffSkip:
			skipped = append(skipped, SkippedJob{ID: item.id, Err: item.err})
		}
	}
	return chunkIDs(addIDs), chunkIDs(removeIDs), pins, skipped
}

func isChildJob(job printago.PrintJob) bool {
	return job.ParentJobID != nil && *job.ParentJobID != ""
}

func jobCreatedAt(raw string) (time.Time, bool) {
	created, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, false
	}
	return created, true
}

func desiredTags(enabled bool, plan Plan, job printago.PrintJob) (map[string]string, error) {
	if !enabled {
		return ClearTags(job.RequiredPrinterTags)
	}
	if isAssignedRow(plan, job.ID) {
		return Pin(job.RequiredPrinterTags, plan.Rows[job.ID].PrinterID)
	}
	return Park(job.RequiredPrinterTags)
}

func isAssignedRow(plan Plan, jobID string) bool {
	row, ok := plan.Rows[jobID]
	return ok && row.Status == StatusAssigned && row.PrinterID != ""
}

// classifyTags chooses the write for tags that are not already the desired map.
// An assigned job is one pin of that map, including a pure buddy-hold change.
func classifyTags(enabled bool, plan Plan, job printago.PrintJob, desired map[string]string) diffKind {
	current := job.RequiredPrinterTags
	if enabled && isAssignedRow(plan, job.ID) {
		return diffPin
	}
	if printerIDDiffers(current, desired) {
		return diffPin
	}
	if onlyParkTagDiffers(current, desired) {
		if parkTagPresent(desired) {
			return diffAdd
		}
		return diffRemove
	}
	return diffPin
}

func printerIDDiffers(current, desired map[string]string) bool {
	currentID, currentOK := current[printerIDKey]
	desiredID, desiredOK := desired[printerIDKey]
	return currentOK != desiredOK || currentID != desiredID
}

func onlyParkTagDiffers(current, desired map[string]string) bool {
	if !sameExceptUserTags(current, desired) {
		return false
	}
	currentList, currentErr := parseAndList(current[userTagsKey])
	desiredList, desiredErr := parseAndList(desired[userTagsKey])
	if currentErr != nil || desiredErr != nil {
		return false
	}
	if slices.Contains(currentList, parkTag) == slices.Contains(desiredList, parkTag) {
		return false
	}
	return slices.Equal(withoutTag(currentList, parkTag), withoutTag(desiredList, parkTag))
}

func parkTagPresent(tags map[string]string) bool {
	list, err := parseAndList(tags[userTagsKey])
	if err != nil {
		return false
	}
	return slices.Contains(list, parkTag)
}

func withoutTag(list []string, tag string) []string {
	out := make([]string, 0, len(list))
	for _, item := range list {
		if item != tag {
			out = append(out, item)
		}
	}
	return out
}

func sameExceptUserTags(current, desired map[string]string) bool {
	for key, value := range current {
		if key == userTagsKey {
			continue
		}
		desiredValue, ok := desired[key]
		if !ok || desiredValue != value {
			return false
		}
	}
	for key := range desired {
		if key == userTagsKey {
			continue
		}
		if _, ok := current[key]; !ok {
			return false
		}
	}
	return true
}

func chunkIDs(ids []string) [][]string {
	if len(ids) == 0 {
		return nil
	}
	batches := make([][]string, 0, (len(ids)+tagBatchSize-1)/tagBatchSize)
	for len(ids) > 0 {
		n := min(tagBatchSize, len(ids))
		batch := make([]string, n)
		copy(batch, ids[:n])
		batches = append(batches, batch)
		ids = ids[n:]
	}
	return batches
}
