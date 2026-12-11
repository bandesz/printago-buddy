package web_test

import (
	"testing"

	"github.com/bandesz/printago-buddy/internal/printago"
	"github.com/bandesz/printago-buddy/internal/web"
)

func ptr(s string) *string { return &s }

func printer(id, name string) printago.Printer {
	return printago.Printer{ID: id, Name: name}
}

func assignment(variantID, materialID string) printago.PartMaterialAssignment {
	return printago.PartMaterialAssignment{VariantID: variantID, MaterialID: materialID, MaterialType: "PLA"}
}

func slotFor(printerID, variantID, materialID string) printago.PrinterSlot {
	s := printago.PrinterSlot{ID: "s-" + printerID, PrinterID: printerID}
	if variantID != "" {
		s.VariantID = ptr(variantID)
	}
	if materialID != "" {
		s.MaterialID = ptr(materialID)
	}
	return s
}

func slotMap(ss ...printago.PrinterSlot) map[string][]printago.PrinterSlot {
	m := make(map[string][]printago.PrinterSlot)
	for _, s := range ss {
		m[s.PrinterID] = append(m[s.PrinterID], s)
	}
	return m
}

func TestRankPrinters_fullMatch(t *testing.T) {
	assignments := []printago.PartMaterialAssignment{assignment("var-transparent", "mat-pla-plus")}
	printers := []printago.Printer{printer("p1", "P1S003"), printer("p2", "P1S001")}
	sbp := slotMap(
		slotFor("p1", "var-transparent", "mat-pla-plus"),
		slotFor("p2", "", ""),
	)

	got := web.RankPrinters(assignments, printers, sbp, nil, nil)

	if len(got) != 1 {
		t.Fatalf("got %d candidates, want 1", len(got))
	}
	if got[0].Printer.ID != "p1" {
		t.Errorf("got printer %q, want p1", got[0].Printer.ID)
	}
	if !got[0].IsFull() {
		t.Error("expected full match")
	}
}

func TestRankPrinters_partialMatch(t *testing.T) {
	second := assignment("var-b", "mat-b")
	second.Index = 1
	assignments := []printago.PartMaterialAssignment{
		assignment("var-a", "mat-a"),
		second,
	}
	printers := []printago.Printer{printer("p1", "Alpha")}
	sbp := slotMap(slotFor("p1", "var-a", "mat-a"))

	got := web.RankPrinters(assignments, printers, sbp, nil, nil)

	if len(got) != 1 {
		t.Fatalf("got %d candidates, want 1", len(got))
	}
	if got[0].IsFull() {
		t.Error("expected partial match, got full")
	}
	if got[0].Matched != 1 || got[0].Total != 2 {
		t.Errorf("matched=%d total=%d, want 1/2", got[0].Matched, got[0].Total)
	}
}

func TestRankPrinters_noRequirements(t *testing.T) {
	printers := []printago.Printer{
		printer("p4", "Delta"), printer("p1", "Alpha"),
		printer("p3", "Beta"), printer("p2", "Gamma"),
	}

	got := web.RankPrinters(nil, printers, nil, nil, nil)

	if len(got) != 3 {
		t.Fatalf("got %d candidates, want 3", len(got))
	}
	for _, c := range got {
		if !c.IsFull() {
			t.Errorf("printer %q: expected full match", c.Printer.Name)
		}
	}
	want := []string{"Alpha", "Beta", "Delta"}
	for i, w := range want {
		if got[i].Printer.Name != w {
			t.Errorf("position %d: got %q, want %q", i, got[i].Printer.Name, w)
		}
	}
}

func TestRankPrinters_maxThree(t *testing.T) {
	assignments := []printago.PartMaterialAssignment{assignment("var-a", "mat-a")}
	printers := []printago.Printer{
		printer("p1", "A"), printer("p2", "B"), printer("p3", "C"), printer("p4", "D"),
	}
	sbp := slotMap(
		slotFor("p1", "var-a", "mat-a"), slotFor("p2", "var-a", "mat-a"),
		slotFor("p3", "var-a", "mat-a"), slotFor("p4", "var-a", "mat-a"),
	)

	got := web.RankPrinters(assignments, printers, sbp, nil, nil)

	if len(got) > 3 {
		t.Errorf("got %d candidates, want at most 3", len(got))
	}
}

func TestRankPrinters_fullBeforePartial(t *testing.T) {
	second := assignment("var-b", "mat-b")
	second.Index = 1
	assignments := []printago.PartMaterialAssignment{
		assignment("var-a", "mat-a"),
		second,
	}
	printers := []printago.Printer{printer("p1", "Partial"), printer("p2", "Full")}
	sbp := slotMap(
		slotFor("p1", "var-a", "mat-a"),
		slotFor("p2", "var-a", "mat-a"), slotFor("p2", "var-b", "mat-b"),
	)

	got := web.RankPrinters(assignments, printers, sbp, nil, nil)

	if len(got) != 2 {
		t.Fatalf("got %d candidates, want 2", len(got))
	}
	if got[0].Printer.ID != "p2" {
		t.Errorf("first should be full match (p2), got %q", got[0].Printer.ID)
	}
}

func TestRankPrinters_noMatch(t *testing.T) {
	assignments := []printago.PartMaterialAssignment{assignment("var-a", "mat-a")}
	printers := []printago.Printer{printer("p1", "Alpha")}
	sbp := slotMap(slotFor("p1", "var-other", "mat-other"))

	got := web.RankPrinters(assignments, printers, sbp, nil, nil)

	if len(got) != 0 {
		t.Errorf("got %d candidates, want 0", len(got))
	}
}

// When a variantId is specified in the assignment the printer slot must carry
// that exact variant; materialId alone is not sufficient.
func TestRankPrinters_variantIDRequiredWhenSet(t *testing.T) {
	assignments := []printago.PartMaterialAssignment{assignment("var-a", "mat-a")}
	printers := []printago.Printer{printer("p1", "Alpha")}
	sbp := slotMap(slotFor("p1", "", "mat-a")) // slot has materialId but not variantId

	got := web.RankPrinters(assignments, printers, sbp, nil, nil)

	if len(got) != 0 {
		t.Errorf("got %d candidates, want 0: variantId mismatch should not fall back to materialId", len(got))
	}
}

// When no variantId is set in the assignment, materialId serves as the
// coarser fallback (brand + type, any color).
func TestRankPrinters_materialIDFallbackWhenNoVariant(t *testing.T) {
	assignments := []printago.PartMaterialAssignment{assignment("", "mat-a")}
	printers := []printago.Printer{printer("p1", "Alpha")}
	sbp := slotMap(slotFor("p1", "", "mat-a"))

	got := web.RankPrinters(assignments, printers, sbp, nil, nil)

	if len(got) != 1 {
		t.Fatalf("got %d candidates, want 1", len(got))
	}
	if !got[0].IsFull() {
		t.Error("expected full match via materialId fallback")
	}
}

func skuColorVariants() (map[string]printago.MaterialVariant, map[string]printago.Material) {
	red := "#FF0000FF"
	white := "#FFFFFFFF"
	variants := map[string]printago.MaterialVariant{
		"sku-red":       {ID: "sku-red", MaterialID: "mat-pla", Name: "Red", Color: &red},
		"default-white": {ID: "default-white", MaterialID: "mat-pla", Name: "White", Color: &white},
	}
	materials := map[string]printago.Material{
		"mat-pla": {ID: "mat-pla", Name: "PLA Basic", Brand: "Bambu"},
	}
	return variants, materials
}

func plateJob(plateID int, filamentIDs ...string) printago.PrintJob {
	return printago.PrintJob{
		Extensions: &printago.PrintJobExtensions{ThreeMF: &printago.PrintJob3MF{PlateID: plateID}},
		PartBuild: &printago.PartBuild{PartCopy: &printago.PartCopy{Metadata: &printago.PartMetadata{Plates: []printago.PartPlate{{
			ID: plateID, FilamentIDs: filamentIDs,
		}}}}},
	}
}

func TestJobFilaments_plateUsesOneFilament(t *testing.T) {
	variants, materials := skuColorVariants()
	part := []printago.PartMaterialAssignment{
		{Index: 0, VariantID: "sku-red", MaterialID: "mat-pla"},
		{Index: 1, VariantID: "default-white", MaterialID: "mat-pla"},
	}
	job := plateJob(4, "1")

	got := web.JobFilaments(job, part, variants, materials)
	if len(got) != 1 || len(got[0].Colors) != 1 || got[0].Colors[0].Name != "Red" {
		t.Fatalf("filaments = %+v, want Red only", got)
	}
}

func TestJobFilaments_missingPlateKeepsEveryChannel(t *testing.T) {
	variants, materials := skuColorVariants()
	part := []printago.PartMaterialAssignment{
		{Index: 0, VariantID: "sku-red", MaterialID: "mat-pla"},
		{Index: 1, VariantID: "default-white", MaterialID: "mat-pla"},
	}

	got := web.JobFilaments(printago.PrintJob{}, part, variants, materials)
	if len(got) != 2 {
		t.Fatalf("got %d filaments, want both channels", len(got))
	}
}

func TestJobFilaments_plateOmitsUnusedOverride(t *testing.T) {
	variants, materials := skuColorVariants()
	part := []printago.PartMaterialAssignment{
		{Index: 0, VariantID: "default-white", MaterialID: "mat-pla"},
		{Index: 1, VariantID: "default-white", MaterialID: "mat-pla"},
	}
	job := plateJob(4, "1")
	job.MaterialAssignments = printago.MaterialAssignments{
		"0": {{VariantID: "sku-red"}},
		"1": {{VariantID: "sku-red"}},
	}

	got := web.JobFilaments(job, part, variants, materials)
	if len(got) != 1 || got[0].Colors[0].Name != "Red" {
		t.Fatalf("filaments = %+v, want the plate channel only", got)
	}
}

func TestRankJobPrinters_plateDoesNotRequireUnusedChannel(t *testing.T) {
	variants, materials := skuColorVariants()
	part := []printago.PartMaterialAssignment{
		{Index: 0, VariantID: "sku-red", MaterialID: "mat-pla"},
		{Index: 1, VariantID: "default-white", MaterialID: "mat-pla"},
	}
	job := plateJob(4, "1")
	printers := []printago.Printer{printer("p-red", "Red Printer")}
	sbp := slotMap(slotFor("p-red", "sku-red", "mat-pla"))

	got := web.RankJobPrinters(job, part, printers, sbp, variants, materials)
	if len(got) != 1 || !got[0].IsFull() || got[0].Total != 1 {
		t.Fatalf("candidate = %+v, want a full match on the plate filament", got)
	}

	all := web.RankJobPrinters(printago.PrintJob{}, part, printers, sbp, variants, materials)
	if len(all) != 1 || all[0].IsFull() || all[0].Total != 2 {
		t.Fatalf("without a plate, got %+v, want a partial match of both channels", all)
	}
}

func TestJobFilaments_skuVariantReplacesPartColor(t *testing.T) {
	variants, materials := skuColorVariants()
	part := []printago.PartMaterialAssignment{
		{Index: 0, VariantID: "default-white", MaterialID: "mat-pla", MaterialType: "PLA"},
		{Index: 1, VariantID: "default-white", MaterialID: "mat-pla", MaterialType: "PLA"},
	}
	job := printago.PrintJob{
		MaterialAssignments: printago.MaterialAssignments{
			"0": {{VariantID: "sku-red"}},
		},
	}

	got := web.JobFilaments(job, part, variants, materials)
	if len(got) != 2 {
		t.Fatalf("got %d filaments, want 2", len(got))
	}
	if got[0].Colors[0].Name != "Red" {
		t.Errorf("channel 0 name = %q, want Red", got[0].Colors[0].Name)
	}
	if string(got[0].Colors[0].ColorCSS) != "#FF0000FF" {
		t.Errorf("channel 0 color = %q, want #FF0000FF", got[0].Colors[0].ColorCSS)
	}
	if got[1].Colors[0].Name != "White" {
		t.Errorf("channel 1 name = %q, want White", got[1].Colors[0].Name)
	}
}

func TestJobFilaments_partBuildCarriesSKUVariant(t *testing.T) {
	variants, materials := skuColorVariants()
	part := []printago.PartMaterialAssignment{
		{Index: 0, VariantID: "default-white", MaterialID: "mat-pla"},
	}
	job := printago.PrintJob{
		PartBuild: &printago.PartBuild{
			MaterialAssignments: printago.MaterialAssignments{
				"0": {{VariantID: "sku-red"}},
			},
		},
	}

	got := web.JobFilaments(job, part, variants, materials)
	if len(got) != 1 {
		t.Fatalf("got %d filaments, want 1", len(got))
	}
	if got[0].Colors[0].Name != "Red" {
		t.Errorf("name = %q, want Red", got[0].Colors[0].Name)
	}
}

func TestJobFilaments_keepsAlternativeColorsOnOneLine(t *testing.T) {
	variants, materials := skuColorVariants()
	job := printago.PrintJob{
		MaterialAssignments: printago.MaterialAssignments{
			"0": {{VariantID: "sku-red"}, {VariantID: "default-white"}},
			"1": {{VariantID: "default-white"}},
		},
	}

	got := web.JobFilaments(job, nil, variants, materials)
	if len(got) != 2 {
		t.Fatalf("got %d lines, want 2", len(got))
	}
	if len(got[0].Colors) != 2 || got[0].Colors[0].Name != "Red" || got[0].Colors[1].Name != "White" {
		t.Fatalf("channel 0 = %+v, want Red and White on one line", got[0].Colors)
	}
	if len(got[1].Colors) != 1 || got[1].Colors[0].Name != "White" {
		t.Fatalf("channel 1 = %+v, want White", got[1].Colors)
	}
}

func TestJobFilaments_channelOrderFollowsIndex(t *testing.T) {
	variants, materials := skuColorVariants()
	forward := []printago.PartMaterialAssignment{
		{Index: 0, VariantID: "sku-red", MaterialID: "mat-pla"},
		{Index: 1, VariantID: "default-white", MaterialID: "mat-pla"},
	}
	reverse := []printago.PartMaterialAssignment{forward[1], forward[0]}

	gotForward := web.JobFilaments(printago.PrintJob{}, forward, variants, materials)
	gotReverse := web.JobFilaments(printago.PrintJob{}, reverse, variants, materials)
	if len(gotForward) != 2 || len(gotReverse) != 2 {
		t.Fatalf("forward %d reverse %d, want 2 channels", len(gotForward), len(gotReverse))
	}
	if gotForward[0].Colors[0].Name != "Red" || gotForward[1].Colors[0].Name != "White" {
		t.Fatalf("forward = %+v, want Red then White", gotForward)
	}
	if gotReverse[0].Colors[0].Name != "Red" || gotReverse[1].Colors[0].Name != "White" {
		t.Fatalf("reverse = %+v, want Red then White", gotReverse)
	}
}

func TestJobFilaments_groupsPartColorsOnTheSameChannel(t *testing.T) {
	variants, materials := skuColorVariants()
	part := []printago.PartMaterialAssignment{
		{Index: 0, Priority: 1, VariantID: "default-white", MaterialID: "mat-pla"},
		{Index: 0, Priority: 0, VariantID: "sku-red", MaterialID: "mat-pla"},
		{Index: 1, Priority: 0, VariantID: "default-white", MaterialID: "mat-pla"},
	}

	got := web.JobFilaments(printago.PrintJob{}, part, variants, materials)
	if len(got) != 2 {
		t.Fatalf("got %d lines, want 2", len(got))
	}
	if len(got[0].Colors) != 2 || got[0].Colors[0].Name != "Red" || got[0].Colors[1].Name != "White" {
		t.Fatalf("channel 0 = %+v, want Red then White", got[0].Colors)
	}
	if len(got[1].Colors) != 1 || got[1].Colors[0].Name != "White" {
		t.Fatalf("channel 1 = %+v, want White", got[1].Colors)
	}
}

func TestRankJobPrinters_matchesSKUVariantNotPartDefault(t *testing.T) {
	variants, materials := skuColorVariants()
	part := []printago.PartMaterialAssignment{
		{Index: 0, VariantID: "default-white", MaterialID: "mat-pla"},
	}
	job := printago.PrintJob{
		MaterialAssignments: printago.MaterialAssignments{
			"0": {{VariantID: "sku-red"}},
		},
	}
	printers := []printago.Printer{printer("p-red", "Red Printer"), printer("p-white", "White Printer")}
	sbp := slotMap(
		slotFor("p-red", "sku-red", "mat-pla"),
		slotFor("p-white", "default-white", "mat-pla"),
	)

	got := web.RankJobPrinters(job, part, printers, sbp, variants, materials)
	if len(got) != 1 {
		t.Fatalf("got %d candidates, want 1", len(got))
	}
	if got[0].Printer.ID != "p-red" {
		t.Errorf("printer = %q, want p-red", got[0].Printer.ID)
	}
	if len(got[0].MatchedFilaments) != 1 || got[0].MatchedFilaments[0].Name != "Red" {
		t.Errorf("matched filaments = %+v, want Red", got[0].MatchedFilaments)
	}
}

func TestRankPrinters_sameChannelAlternativeIsFullMatch(t *testing.T) {
	alternative := assignment("var-black", "mat-pla")
	alternative.Priority = 1
	assignments := []printago.PartMaterialAssignment{
		assignment("var-charcoal", "mat-pla"),
		alternative,
	}
	printers := []printago.Printer{printer("p-black", "Black"), printer("p-other", "Other")}
	sbp := slotMap(
		slotFor("p-black", "var-black", "mat-pla"),
		slotFor("p-other", "var-other", "mat-other"),
	)

	got := web.RankPrinters(assignments, printers, sbp, nil, nil)
	if len(got) != 1 {
		t.Fatalf("got %d candidates, want the printer that has the alternative", len(got))
	}
	if got[0].Printer.ID != "p-black" || !got[0].IsFull() || got[0].Matched != 1 || got[0].Total != 1 {
		t.Fatalf("candidate = %+v, want a full 1/1 match", got[0])
	}
}

func TestRankJobPrinters_eitherAlternativeIsFullMatch(t *testing.T) {
	variants, materials := skuColorVariants()
	black := "#000000FF"
	variants["sku-black"] = printago.MaterialVariant{ID: "sku-black", MaterialID: "mat-pla", Name: "Black", Color: &black}
	part := []printago.PartMaterialAssignment{
		{Index: 0, Priority: 0, VariantID: "sku-red", MaterialID: "mat-pla"},
		{Index: 0, Priority: 1, VariantID: "sku-black", MaterialID: "mat-pla"},
		{Index: 1, Priority: 0, VariantID: "default-white", MaterialID: "mat-pla"},
	}
	printers := []printago.Printer{
		printer("p-black", "Black Printer"),
		printer("p-both", "Both Printer"),
		printer("p-white", "White Printer"),
	}
	sbp := slotMap(
		slotFor("p-black", "sku-black", "mat-pla"),
		slotFor("p-both", "sku-black", "mat-pla"),
		slotFor("p-both", "default-white", "mat-pla"),
		slotFor("p-white", "default-white", "mat-pla"),
	)

	got := web.RankJobPrinters(printago.PrintJob{}, part, printers, sbp, variants, materials)
	byID := map[string]web.PrinterCandidate{}
	for _, candidate := range got {
		byID[candidate.Printer.ID] = candidate
	}
	blackPrinter, ok := byID["p-black"]
	if !ok || blackPrinter.IsFull() || blackPrinter.Matched != 1 || blackPrinter.Total != 2 {
		t.Fatalf("black-only = present %v full %v matched %d/%d, want partial 1/2", ok, blackPrinter.IsFull(), blackPrinter.Matched, blackPrinter.Total)
	}
	if len(blackPrinter.MatchedFilaments) != 1 || blackPrinter.MatchedFilaments[0].Name != "Black" {
		t.Fatalf("black-only chip = %+v, want Black", blackPrinter.MatchedFilaments)
	}
	both, ok := byID["p-both"]
	if !ok || !both.IsFull() || both.Matched != 2 || both.Total != 2 {
		t.Fatalf("black and white = present %v full %v matched %d/%d, want full 2/2", ok, both.IsFull(), both.Matched, both.Total)
	}
	if len(both.MatchedFilaments) != 2 || both.MatchedFilaments[0].Name != "Black" || both.MatchedFilaments[1].Name != "White" {
		t.Fatalf("both chips = %+v, want Black then White", both.MatchedFilaments)
	}
	white, ok := byID["p-white"]
	if !ok || white.IsFull() || white.Matched != 1 || white.Total != 2 {
		t.Fatalf("white-only = present %v full %v matched %d/%d, want partial 1/2", ok, white.IsFull(), white.Matched, white.Total)
	}
	if len(white.MatchedFilaments) != 1 || white.MatchedFilaments[0].Name != "White" {
		t.Fatalf("white-only chip = %+v, want White", white.MatchedFilaments)
	}
}
