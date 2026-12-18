package jobs_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bandesz/printago-buddy/internal/jobs"
	"github.com/bandesz/printago-buddy/internal/printago"
)

// ---- mock client --------------------------------------------------------

type updateTagsCall struct {
	printerID string
	tags      []string
}

type mockClient struct {
	printers        []printago.Printer
	slots           []printago.PrinterSlot
	materials       []printago.Material
	variants        []printago.MaterialVariant
	updateTagsCalls []updateTagsCall
	// Set to force an error on the nth UpdatePrinterTags call (0-indexed).
	updateTagsErrOn map[int]error
}

func (m *mockClient) GetPrinters(_ context.Context) ([]printago.Printer, error) {
	return m.printers, nil
}
func (m *mockClient) GetPrinterSlots(_ context.Context) ([]printago.PrinterSlot, error) {
	return m.slots, nil
}
func (m *mockClient) GetMaterials(_ context.Context) ([]printago.Material, error) {
	return m.materials, nil
}
func (m *mockClient) GetMaterialVariants(_ context.Context) ([]printago.MaterialVariant, error) {
	return m.variants, nil
}
func (m *mockClient) GetPrintJobs(_ context.Context) ([]printago.PrintJob, error) {
	return nil, nil
}
func (m *mockClient) GetPrintJob(context.Context, string) (printago.PrintJob, error) {
	return printago.PrintJob{}, nil
}
func (m *mockClient) GetPrintJobsByStatus(context.Context, string) ([]printago.PrintJob, error) {
	return nil, nil
}
func (m *mockClient) GetActivePrintJobs(context.Context) ([]printago.PrintJob, error) {
	return nil, nil
}
func (m *mockClient) GetPrintJobTelemetry(context.Context, string) (printago.PrintTelemetry, error) {
	return printago.PrintTelemetry{}, nil
}
func (m *mockClient) GetPartMaterialAssignments(_ context.Context, _ string) ([]printago.PartMaterialAssignment, error) {
	return nil, nil
}
func (m *mockClient) CancelPrintJob(_ context.Context, _ string) error { return nil }
func (m *mockClient) PausePrintJob(_ context.Context, _ string) error  { return nil }
func (m *mockClient) ResumePrintJob(_ context.Context, _ string) error { return nil }
func (m *mockClient) SendPrinterCommand(context.Context, string, string) error {
	return nil
}
func (m *mockClient) SetChamberLight(context.Context, string, bool) error  { return nil }
func (m *mockClient) PrioritizePrintJob(_ context.Context, _ string) error { return nil }
func (m *mockClient) GetStoreSettings(_ context.Context) (printago.StoreSettings, error) {
	return printago.StoreSettings{}, nil
}
func (m *mockClient) UpdateStoreSettings(_ context.Context, _ printago.StoreSettingsUpdate) error {
	return nil
}
func (m *mockClient) UpdatePrintJobTags(_ context.Context, _ string, _ map[string]string) error {
	return nil
}
func (m *mockClient) SetPrintJobUserTags(context.Context, []string, []string, []string) error {
	return nil
}
func (m *mockClient) GroupMatching(_ context.Context, _ []string) (printago.GroupMatchingResult, error) {
	return printago.GroupMatchingResult{}, nil
}
func (m *mockClient) MatchingTroubleshoot(_ context.Context, _ string) (printago.MatchingTroubleshootResult, error) {
	return printago.MatchingTroubleshootResult{}, nil
}
func (m *mockClient) RunQueue(context.Context) error { return nil }
func (m *mockClient) ConfirmPrinterReady(context.Context, string, bool) error {
	return nil
}
func (m *mockClient) UpdatePrinterTags(_ context.Context, printerID string, tags []string) error {
	idx := len(m.updateTagsCalls)
	m.updateTagsCalls = append(m.updateTagsCalls, updateTagsCall{printerID: printerID, tags: tags})
	if err, ok := m.updateTagsErrOn[idx]; ok {
		return err
	}
	return nil
}

// ptr returns a pointer to a string literal, handy for optional IDs in tests.
func ptr(s string) *string { return &s }

// ---- NormaliseTag --------------------------------------------------------
// normaliseTag is an unexported function, so we test it indirectly through
// the observable tag output of Run().

// ---- Run() ---------------------------------------------------------------

func TestRun_updatesTags(t *testing.T) {
	mc := &mockClient{
		printers: []printago.Printer{
			{ID: "p1", Name: "Printer 1", Tags: []string{}},
		},
		slots: []printago.PrinterSlot{
			{ID: "s1", PrinterID: "p1", MaterialID: ptr("mat1"), VariantID: ptr("var1")},
		},
		materials: []printago.Material{
			{ID: "mat1", Name: "PLA Basic", Brand: "Bambu", Type: "PLA"},
		},
		variants: []printago.MaterialVariant{
			{ID: "var1", MaterialID: "mat1", Name: "Magenta"},
		},
	}

	jobs.NewFilamentTaggerJob(mc).Run()

	if len(mc.updateTagsCalls) != 1 {
		t.Fatalf("UpdatePrinterTags called %d times, want 1", len(mc.updateTagsCalls))
	}
	call := mc.updateTagsCalls[0]
	if call.printerID != "p1" {
		t.Errorf("printerID = %q, want p1", call.printerID)
	}
	if len(call.tags) != 1 || call.tags[0] != "filament_pla_basic_magenta" {
		t.Errorf("tags = %v, want [filament_pla_basic_magenta]", call.tags)
	}
}

func TestRun_skipsUpdateWhenTagsUnchanged(t *testing.T) {
	mc := &mockClient{
		printers: []printago.Printer{
			{ID: "p1", Name: "Printer 1", Tags: []string{"filament_pla_basic_magenta"}},
		},
		slots: []printago.PrinterSlot{
			{ID: "s1", PrinterID: "p1", MaterialID: ptr("mat1"), VariantID: ptr("var1")},
		},
		materials: []printago.Material{
			{ID: "mat1", Name: "PLA Basic", Brand: "Bambu", Type: "PLA"},
		},
		variants: []printago.MaterialVariant{
			{ID: "var1", MaterialID: "mat1", Name: "Magenta"},
		},
	}

	jobs.NewFilamentTaggerJob(mc).Run()

	if len(mc.updateTagsCalls) != 0 {
		t.Errorf("UpdatePrinterTags called %d times, want 0 (no change)", len(mc.updateTagsCalls))
	}
}

func TestRun_preservesNonFilamentTags(t *testing.T) {
	mc := &mockClient{
		printers: []printago.Printer{
			{ID: "p1", Name: "Printer 1", Tags: []string{"custom_tag", "another_tag"}},
		},
		slots: []printago.PrinterSlot{
			{ID: "s1", PrinterID: "p1", MaterialID: ptr("mat1"), VariantID: ptr("var1")},
		},
		materials: []printago.Material{
			{ID: "mat1", Name: "PLA Basic", Brand: "Bambu", Type: "PLA"},
		},
		variants: []printago.MaterialVariant{
			{ID: "var1", MaterialID: "mat1", Name: "Magenta"},
		},
	}

	jobs.NewFilamentTaggerJob(mc).Run()

	if len(mc.updateTagsCalls) != 1 {
		t.Fatalf("UpdatePrinterTags called %d times, want 1", len(mc.updateTagsCalls))
	}
	tags := mc.updateTagsCalls[0].tags
	hasCustom := false
	hasAnother := false
	hasFilament := false
	for _, tag := range tags {
		switch tag {
		case "custom_tag":
			hasCustom = true
		case "another_tag":
			hasAnother = true
		case "filament_pla_basic_magenta":
			hasFilament = true
		}
	}
	if !hasCustom || !hasAnother {
		t.Errorf("non-filament tags not preserved; got %v", tags)
	}
	if !hasFilament {
		t.Errorf("filament tag missing; got %v", tags)
	}
}

func TestRun_removesStaleFilamentTags(t *testing.T) {
	// Printer currently tagged with an old filament; slot now has a different one.
	mc := &mockClient{
		printers: []printago.Printer{
			{ID: "p1", Name: "Printer 1", Tags: []string{"filament_petg_basic_white"}},
		},
		slots: []printago.PrinterSlot{
			{ID: "s1", PrinterID: "p1", MaterialID: ptr("mat1"), VariantID: ptr("var1")},
		},
		materials: []printago.Material{
			{ID: "mat1", Name: "PLA Basic", Brand: "Bambu", Type: "PLA"},
		},
		variants: []printago.MaterialVariant{
			{ID: "var1", MaterialID: "mat1", Name: "Magenta"},
		},
	}

	jobs.NewFilamentTaggerJob(mc).Run()

	if len(mc.updateTagsCalls) != 1 {
		t.Fatalf("UpdatePrinterTags called %d times, want 1", len(mc.updateTagsCalls))
	}
	tags := mc.updateTagsCalls[0].tags
	for _, tag := range tags {
		if tag == "filament_petg_basic_white" {
			t.Errorf("stale tag filament_petg_basic_white should have been removed; got %v", tags)
		}
	}
}

func TestRun_deduplicatesFilamentTags(t *testing.T) {
	// Two AMS slots loaded with the same filament — should produce a single tag.
	mc := &mockClient{
		printers: []printago.Printer{
			{ID: "p1", Name: "Printer 1", Tags: []string{}},
		},
		slots: []printago.PrinterSlot{
			{ID: "s1", PrinterID: "p1", MaterialID: ptr("mat1"), VariantID: ptr("var1"), AmsIndex: 0, SlotIndex: 0},
			{ID: "s2", PrinterID: "p1", MaterialID: ptr("mat1"), VariantID: ptr("var1"), AmsIndex: 0, SlotIndex: 1},
		},
		materials: []printago.Material{
			{ID: "mat1", Name: "PLA Basic", Brand: "Bambu", Type: "PLA"},
		},
		variants: []printago.MaterialVariant{
			{ID: "var1", MaterialID: "mat1", Name: "Magenta"},
		},
	}

	jobs.NewFilamentTaggerJob(mc).Run()

	if len(mc.updateTagsCalls) != 1 {
		t.Fatalf("UpdatePrinterTags called %d times, want 1", len(mc.updateTagsCalls))
	}
	if len(mc.updateTagsCalls[0].tags) != 1 {
		t.Errorf("expected 1 deduplicated tag, got %v", mc.updateTagsCalls[0].tags)
	}
}

func TestRun_skipsSlotWithNoMaterial(t *testing.T) {
	// Slot has no materialId or variantId — should produce no filament tag.
	mc := &mockClient{
		printers: []printago.Printer{
			{ID: "p1", Name: "Printer 1", Tags: []string{}},
		},
		slots: []printago.PrinterSlot{
			{ID: "s1", PrinterID: "p1", MaterialID: nil, VariantID: nil},
		},
		materials: []printago.Material{},
		variants:  []printago.MaterialVariant{},
	}

	jobs.NewFilamentTaggerJob(mc).Run()

	// No tags to set, so no update should happen.
	if len(mc.updateTagsCalls) != 0 {
		t.Errorf("UpdatePrinterTags called %d times, want 0 (no material in slot)", len(mc.updateTagsCalls))
	}
}

func TestRun_continuesAfterPerPrinterError(t *testing.T) {
	mc := &mockClient{
		printers: []printago.Printer{
			{ID: "p1", Name: "Printer 1", Tags: []string{}},
			{ID: "p2", Name: "Printer 2", Tags: []string{}},
		},
		slots: []printago.PrinterSlot{
			{ID: "s1", PrinterID: "p1", MaterialID: ptr("mat1"), VariantID: ptr("var1")},
			{ID: "s2", PrinterID: "p2", MaterialID: ptr("mat1"), VariantID: ptr("var1")},
		},
		materials: []printago.Material{
			{ID: "mat1", Name: "PLA Basic", Brand: "Bambu", Type: "PLA"},
		},
		variants: []printago.MaterialVariant{
			{ID: "var1", MaterialID: "mat1", Name: "Magenta"},
		},
		// First PATCH fails; the job should still attempt the second printer.
		updateTagsErrOn: map[int]error{0: errors.New("API error")},
	}

	jobs.NewFilamentTaggerJob(mc).Run()

	if len(mc.updateTagsCalls) != 2 {
		t.Errorf("UpdatePrinterTags called %d times, want 2 (both printers attempted)", len(mc.updateTagsCalls))
	}
}

func TestRun_materialOnlySlot(t *testing.T) {
	// Slot has a materialId but no variantId — tag should derive from material name only.
	mc := &mockClient{
		printers: []printago.Printer{
			{ID: "p1", Name: "Printer 1", Tags: []string{}},
		},
		slots: []printago.PrinterSlot{
			{ID: "s1", PrinterID: "p1", MaterialID: ptr("mat1"), VariantID: nil},
		},
		materials: []printago.Material{
			{ID: "mat1", Name: "ABS", Brand: "Generic", Type: "ABS"},
		},
		variants: []printago.MaterialVariant{},
	}

	jobs.NewFilamentTaggerJob(mc).Run()

	if len(mc.updateTagsCalls) != 1 {
		t.Fatalf("UpdatePrinterTags called %d times, want 1", len(mc.updateTagsCalls))
	}
	tags := mc.updateTagsCalls[0].tags
	if len(tags) != 1 || tags[0] != "filament_abs" {
		t.Errorf("tags = %v, want [filament_abs]", tags)
	}
}

func TestRun_normalisesSpecialCharacters(t *testing.T) {
	// "PLA+" should normalise to "filament_pla" (the + collapses to _).
	mc := &mockClient{
		printers: []printago.Printer{
			{ID: "p1", Name: "Printer 1", Tags: []string{}},
		},
		slots: []printago.PrinterSlot{
			{ID: "s1", PrinterID: "p1", MaterialID: ptr("mat1"), VariantID: nil},
		},
		materials: []printago.Material{
			{ID: "mat1", Name: "PLA+", Brand: "Generic", Type: "PLA"},
		},
		variants: []printago.MaterialVariant{},
	}

	jobs.NewFilamentTaggerJob(mc).Run()

	if len(mc.updateTagsCalls) != 1 {
		t.Fatalf("UpdatePrinterTags called %d times, want 1", len(mc.updateTagsCalls))
	}
	tags := mc.updateTagsCalls[0].tags
	if len(tags) != 1 || tags[0] != "filament_pla" {
		t.Errorf("tags = %v, want [filament_pla]", tags)
	}
}

func TestRun_multiplePrinters(t *testing.T) {
	mc := &mockClient{
		printers: []printago.Printer{
			{ID: "p1", Name: "Printer 1", Tags: []string{}},
			{ID: "p2", Name: "Printer 2", Tags: []string{}},
		},
		slots: []printago.PrinterSlot{
			{ID: "s1", PrinterID: "p1", MaterialID: ptr("mat1"), VariantID: ptr("var1")},
			{ID: "s2", PrinterID: "p2", MaterialID: ptr("mat2"), VariantID: nil},
		},
		materials: []printago.Material{
			{ID: "mat1", Name: "PLA Basic", Brand: "Bambu", Type: "PLA"},
			{ID: "mat2", Name: "PETG HF", Brand: "Bambu", Type: "PETG"},
		},
		variants: []printago.MaterialVariant{
			{ID: "var1", MaterialID: "mat1", Name: "Magenta"},
		},
	}

	jobs.NewFilamentTaggerJob(mc).Run()

	if len(mc.updateTagsCalls) != 2 {
		t.Fatalf("UpdatePrinterTags called %d times, want 2", len(mc.updateTagsCalls))
	}

	byPrinter := map[string][]string{}
	for _, c := range mc.updateTagsCalls {
		byPrinter[c.printerID] = c.tags
	}

	if tags := byPrinter["p1"]; len(tags) != 1 || tags[0] != "filament_pla_basic_magenta" {
		t.Errorf("p1 tags = %v, want [filament_pla_basic_magenta]", tags)
	}
	if tags := byPrinter["p2"]; len(tags) != 1 || tags[0] != "filament_petg_hf" {
		t.Errorf("p2 tags = %v, want [filament_petg_hf]", tags)
	}
}

type droppingClient struct {
	*mockClient
	store       *printago.Store
	materialErr error
}

func (d *droppingClient) GetMaterials(context.Context) ([]printago.Material, error) {
	return nil, d.materialErr
}

func (d *droppingClient) UpdatePrinterTags(ctx context.Context, id string, tags []string) error {
	d.store.ConnectionLost()
	return d.mockClient.UpdatePrinterTags(ctx, id, tags)
}

func TestFilamentStopsOnDisconnect(t *testing.T) {
	printers := []printago.Printer{
		{ID: "a", Tags: []string{"filament_old"}},
		{ID: "b", Tags: []string{"filament_old"}},
	}
	d := &droppingClient{mockClient: &mockClient{printers: printers}}
	d.store = printago.NewStore(d)
	d.store.Connected(t.Context())
	job := jobs.NewFilamentTaggerJob(d.store)
	d.materialErr = errors.New("unavailable")
	d.store.Connected(t.Context())
	job.Run()
	if len(d.updateTagsCalls) > 0 {
		t.Fatal("wrote using stale materials")
	}
	d.materialErr = nil
	d.store.Connected(t.Context())
	job.Run()
	job.Run()
	if len(d.updateTagsCalls) != 1 {
		t.Fatalf("got %d writes", len(d.updateTagsCalls))
	}
}

type editingClient struct {
	*mockClient
	store *printago.Store
}

func (c *editingClient) UpdatePrinterTags(ctx context.Context, id string, tags []string) error {
	if len(c.updateTagsCalls) == 0 {
		other := "a"
		if id == "a" {
			other = "b"
		}
		if err := c.store.Apply("stores/store-1/entities/printers", []byte(`{"action":"UPDATE","entityType":"printers","entities":{"`+other+`":{"id":"`+other+`","tags":["operator","filament_old"]}}}`)); err != nil {
			return err
		}
	}
	return c.mockClient.UpdatePrinterTags(ctx, id, tags)
}
func TestFilamentStopsOnOperatorEdit(t *testing.T) {
	c := &editingClient{mockClient: &mockClient{printers: []printago.Printer{{ID: "a", Tags: []string{"filament_old"}}, {ID: "b", Tags: []string{"filament_old"}}}}}
	c.store = printago.NewStore(c)
	c.store.Connected(t.Context())
	job := jobs.NewFilamentTaggerJob(c.store)
	job.Run()
	if len(c.updateTagsCalls) != 1 {
		t.Fatalf("stale writes %v", c.updateTagsCalls)
	}
	job.Run()
	job.Run()
	if calls := c.updateTagsCalls; len(calls) != 2 || len(calls[1].tags) != 1 || calls[1].tags[0] != "operator" {
		t.Fatalf("writes %v", calls)
	}
}

func TestFilamentPreservesSparsePrinterRequirements(t *testing.T) {
	m := "m"
	api := &mockClient{printers: []printago.Printer{{ID: "p", Tags: []string{"operator"}}}, slots: []printago.PrinterSlot{{ID: "s", PrinterID: "p", MaterialID: &m}}, materials: []printago.Material{{ID: m, Name: "PLA"}}}
	store := printago.NewStore(api)
	store.Connected(t.Context())
	if err := store.Apply("printers", []byte(`{"entityType":"printers","action":"UPDATE","entities":{"p":{"id":"p","name":"new"}}}`)); err != nil {
		t.Fatal(err)
	}
	jobs.NewFilamentTaggerJob(store).Run()
	if calls := api.updateTagsCalls; len(calls) != 1 || len(calls[0].tags) != 2 || calls[0].tags[1] != "operator" {
		t.Fatalf("writes %v", calls)
	}
}

func TestBufferedSparseInsertPreservesFilamentInputs(t *testing.T) {
	m := "m"
	api := &mockClient{printers: []printago.Printer{{ID: "p", Tags: []string{"operator"}}}, slots: []printago.PrinterSlot{{ID: "s", PrinterID: "p", MaterialID: &m}}, materials: []printago.Material{{ID: m, Name: "PLA"}}}
	store := printago.NewStore(api)
	done := make(chan struct{}, 1)
	store.SetIdleWait(time.Millisecond)
	store.SetOnChange(func() {
		select {
		case done <- struct{}{}:
		default:
		}
	})
	store.ConnectedAfterDrain(t.Context(), func() {
		store.Enqueue("printers", []byte(`{"entityType":"printers","action":"INSERT","entities":{"p":{"id":"p","name":"new"}}}`))
		store.Enqueue("printer_slots", []byte(`{"entityType":"printer_slots","action":"INSERT","entities":{"s":{"id":"s","slotIndex":2}}}`))
	})
	go store.Run(t.Context())
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("batch not drained")
	}
	jobs.NewFilamentTaggerJob(store).Run()
	if calls := api.updateTagsCalls; len(calls) != 1 || len(calls[0].tags) != 2 || calls[0].tags[1] != "operator" {
		t.Fatalf("writes %v", calls)
	}
}
