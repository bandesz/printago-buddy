package smartqueue_test

import (
	"testing"

	"github.com/bandesz/printago-buddy/internal/smartqueue"
)

func TestEligibleReadyYieldsEdge(t *testing.T) {
	verdicts := []smartqueue.Verdict{verdict("p1", false, false, "ready")}

	assertEligible(t, verdicts, "p1", true)
	assertEdge(t, smartqueue.Edges("job-1", verdicts, nil), "job-1", "p1", true)
}

func TestEligibleAvailabilityChecksYieldNoEdge(t *testing.T) {
	for _, code := range []string{"enabled", "online", "in-maintenance", "available"} {
		t.Run(code, func(t *testing.T) {
			// enabled is also matched, so a match does not restore a removed printer.
			matched := code == "enabled"
			verdicts := []smartqueue.Verdict{verdict("p1", matched, true, code)}

			assertEligible(t, verdicts, "p1", false)
			assertEdge(t, smartqueue.Edges("job-1", verdicts, nil), "job-1", "p1", false)
		})
	}
}

func TestAvailablePrinterHasNoEdge(t *testing.T) {
	verdicts := []smartqueue.Verdict{verdict("p1", false, false, "available")}
	checks := map[string][]smartqueue.Check{
		"p1": {
			{Code: "available", Passed: false},
			{Code: "ready", Passed: false},
			{Code: "material-match", Passed: true},
			{Code: "tags-match", Passed: true},
		},
	}

	assertEligible(t, verdicts, "p1", false)
	assertEdge(t, smartqueue.Edges("job-1", verdicts, checks), "job-1", "p1", false)
}

func TestEdgeMaterialMatchYieldsNoEdge(t *testing.T) {
	verdicts := []smartqueue.Verdict{verdict("p1", false, true, "material-match")}

	assertEligible(t, verdicts, "p1", true)
	assertEdge(t, smartqueue.Edges("job-1", verdicts, nil), "job-1", "p1", false)
}

func TestEdgeNonMatchingChecksYieldNoEdge(t *testing.T) {
	for _, code := range []string{"profiles-configured", "slots-loaded", "routing-rules", "filament-profiles", "bed-fits"} {
		t.Run(code, func(t *testing.T) {
			verdicts := []smartqueue.Verdict{verdict("p1", false, true, code)}

			assertEligible(t, verdicts, "p1", true)
			assertEdge(t, smartqueue.Edges("job-1", verdicts, nil), "job-1", "p1", false)
		})
	}
}

func TestEdgeStaggeredStartAndSubscriptionYieldEdge(t *testing.T) {
	for _, code := range []string{"staggered-start-hold", "subscription-slots"} {
		t.Run(code, func(t *testing.T) {
			verdicts := []smartqueue.Verdict{verdict("p1", false, false, code)}

			assertEligible(t, verdicts, "p1", true)
			assertEdge(t, smartqueue.Edges("job-1", verdicts, nil), "job-1", "p1", true)
		})
	}
}

func TestEdgeMatchedTrueYieldsEdge(t *testing.T) {
	verdicts := []smartqueue.Verdict{verdict("p1", true, false, "material-match")}

	assertEligible(t, verdicts, "p1", true)
	assertEdge(t, smartqueue.Edges("job-1", verdicts, nil), "job-1", "p1", true)
}

func TestEdgeEmptyFirstFailedCheckYieldsEdge(t *testing.T) {
	verdicts := []smartqueue.Verdict{verdict("p1", false, false, "")}

	assertEligible(t, verdicts, "p1", true)
	assertEdge(t, smartqueue.Edges("job-1", verdicts, nil), "job-1", "p1", true)
}

func TestEdgeTagsMatchReservationComparisons(t *testing.T) {
	verdicts := []smartqueue.Verdict{verdict("p1", false, false, "tags-match")}
	checks := map[string][]smartqueue.Check{
		"p1": {
			{Code: "enabled", Passed: true},
			{Code: "online", Passed: true},
			{Code: "available", Passed: true},
			{Code: "ready", Passed: false},
			{Code: "staggered-start-hold", Passed: false},
			{Code: "subscription-slots", Passed: false},
			{Code: "material-match", Passed: true},
			{Code: "bed-fits", Passed: true},
			{
				Code:   "tags-match",
				Passed: false,
				Comparisons: []smartqueue.Comparison{
					{Key: "printer.id", Requirement: "printer-9", Matched: false},
					{Key: "buddy-hold", Requirement: "buddy-hold", Matched: false},
					{Key: "filament.type", Requirement: "PLA", Matched: true},
				},
			},
		},
	}

	assertEligible(t, verdicts, "p1", true)
	assertEdge(t, smartqueue.Edges("job-1", verdicts, checks), "job-1", "p1", true)
}

func TestEdgeTagsMatchOtherTagYieldsNoEdge(t *testing.T) {
	verdicts := []smartqueue.Verdict{verdict("p1", false, true, "tags-match")}
	checks := map[string][]smartqueue.Check{
		"p1": {
			{Code: "ready", Passed: true},
			{Code: "material-match", Passed: true},
			{
				Code:   "tags-match",
				Passed: false,
				Comparisons: []smartqueue.Comparison{
					{Key: "printer.id", Requirement: "printer-9", Matched: false},
					{Key: "filament.type", Requirement: "PLA", Matched: false},
				},
			},
		},
	}

	assertEligible(t, verdicts, "p1", true)
	assertEdge(t, smartqueue.Edges("job-1", verdicts, checks), "job-1", "p1", false)
}

func TestEdgeTagsMatchOtherFailedCheckYieldsNoEdge(t *testing.T) {
	verdicts := []smartqueue.Verdict{verdict("p1", false, false, "tags-match")}
	checks := map[string][]smartqueue.Check{
		"p1": {
			{Code: "ready", Passed: false},
			{Code: "material-match", Passed: false},
			{
				Code:   "tags-match",
				Passed: false,
				Comparisons: []smartqueue.Comparison{
					{Key: "buddy-hold", Requirement: "buddy-hold", Matched: false},
				},
			},
		},
	}

	assertEligible(t, verdicts, "p1", true)
	assertEdge(t, smartqueue.Edges("job-1", verdicts, checks), "job-1", "p1", false)
}

func TestEligibleAbsentPrinter(t *testing.T) {
	verdicts := []smartqueue.Verdict{verdict("other", true, true, "")}

	assertEligible(t, verdicts, "missing", false)
	assertEdge(t, smartqueue.Edges("job-1", verdicts, nil), "job-1", "missing", false)
}

func TestPreviewEdgesIncludesEveryEdge(t *testing.T) {
	reservation := map[string][]smartqueue.Check{
		"p1": {
			{Code: "ready", Passed: false},
			{
				Code:   "tags-match",
				Passed: false,
				Comparisons: []smartqueue.Comparison{
					{Key: "printer.id", Requirement: "printer-9", Matched: false},
					{Key: "buddy-hold", Requirement: "buddy-hold", Matched: false},
					{Key: "filament.type", Requirement: "PLA", Matched: true},
				},
			},
		},
	}
	cases := []struct {
		name     string
		verdicts []smartqueue.Verdict
		checks   map[string][]smartqueue.Check
	}{
		{name: "ready", verdicts: []smartqueue.Verdict{verdict("p1", false, false, "ready")}},
		{name: "staggered-start-hold", verdicts: []smartqueue.Verdict{verdict("p1", false, false, "staggered-start-hold")}},
		{name: "subscription-slots", verdicts: []smartqueue.Verdict{verdict("p1", false, false, "subscription-slots")}},
		{name: "matched", verdicts: []smartqueue.Verdict{verdict("p1", true, false, "material-match")}},
		{name: "empty first failed", verdicts: []smartqueue.Verdict{verdict("p1", false, false, "")}},
		{name: "reservation tags", verdicts: []smartqueue.Verdict{verdict("p1", false, false, "tags-match")}, checks: reservation},
	}
	printerTags := map[string][]string{"p1": {"nozzle_0.4"}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := smartqueue.Edges("job-1", tc.verdicts, tc.checks)
			if len(want) == 0 {
				t.Fatal("fixture must produce an Edges edge")
			}
			got := smartqueue.PreviewEdges("job-1", tc.verdicts, tc.checks, printerTags)
			for _, edge := range want {
				assertEdge(t, got, edge.JobID, edge.PrinterID, true)
			}
		})
	}
}

func TestPreviewEdgesBuildPlateKeyYieldsEdge(t *testing.T) {
	for _, key := range []string{"build_plate_textured", "build_plate_smooth"} {
		t.Run(key, func(t *testing.T) {
			verdicts := []smartqueue.Verdict{verdict("p1", false, true, "tags-match")}
			checks := map[string][]smartqueue.Check{
				"p1": {{
					Code:   "tags-match",
					Passed: false,
					Comparisons: []smartqueue.Comparison{
						{Key: "printer.id", Requirement: "printer-9", Matched: false},
						{Key: key, Requirement: key, Matched: false},
					},
				}},
			}

			assertEdge(t, smartqueue.Edges("job-1", verdicts, checks), "job-1", "p1", false)
			assertEdge(t, smartqueue.PreviewEdges("job-1", verdicts, checks, nil), "job-1", "p1", true)
		})
	}
}

func TestPreviewEdgesUserTagsBuildPlateYieldsEdge(t *testing.T) {
	verdicts := []smartqueue.Verdict{verdict("p1", false, true, "tags-match")}
	checks := map[string][]smartqueue.Check{
		"p1": {{
			Code:   "tags-match",
			Passed: false,
			Comparisons: []smartqueue.Comparison{
				{Key: "user.tags", Requirement: "&=build_plate_textured", Matched: false},
			},
		}},
	}

	assertEdge(t, smartqueue.PreviewEdges("job-1", verdicts, checks, nil), "job-1", "p1", true)
	assertEdge(t, smartqueue.PreviewEdges("job-1", verdicts, checks, map[string][]string{}), "job-1", "p1", true)
}

func TestPreviewEdgesUserTagsNozzleWithoutBuildPlateYieldsEdge(t *testing.T) {
	verdicts := []smartqueue.Verdict{verdict("p1", false, true, "tags-match")}
	checks := map[string][]smartqueue.Check{
		"p1": {{
			Code:   "tags-match",
			Passed: false,
			Comparisons: []smartqueue.Comparison{
				{Key: "user.tags", Requirement: "&=build_plate_textured|nozzle_0.4", Matched: false},
			},
		}},
	}
	tags := map[string][]string{"p1": {"nozzle_0.4"}}

	assertEdge(t, smartqueue.PreviewEdges("job-1", verdicts, checks, tags), "job-1", "p1", true)
}

func TestPreviewEdgesFilamentTypeYieldsNoEdge(t *testing.T) {
	cases := []struct {
		name        string
		comparisons []smartqueue.Comparison
	}{
		{
			name: "unmatched filament type",
			comparisons: []smartqueue.Comparison{
				{Key: "printer.id", Requirement: "printer-9", Matched: false},
				{Key: "filament.type", Requirement: "PLA", Matched: false},
			},
		},
		{
			name: "filament type beside build plate",
			comparisons: []smartqueue.Comparison{
				{Key: "build_plate_textured", Requirement: "build_plate_textured", Matched: false},
				{Key: "filament.type", Requirement: "PLA", Matched: false},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			verdicts := []smartqueue.Verdict{verdict("p1", false, true, "tags-match")}
			checks := map[string][]smartqueue.Check{
				"p1": {{
					Code:        "tags-match",
					Passed:      false,
					Comparisons: tc.comparisons,
				}},
			}

			assertEdge(t, smartqueue.PreviewEdges("job-1", verdicts, checks, nil), "job-1", "p1", false)
		})
	}
}

func TestPreviewEdgesUserTagsMissingNozzleYieldsNoEdge(t *testing.T) {
	verdicts := []smartqueue.Verdict{verdict("p1", false, true, "tags-match")}
	checks := map[string][]smartqueue.Check{
		"p1": {{
			Code:   "tags-match",
			Passed: false,
			Comparisons: []smartqueue.Comparison{
				{Key: "user.tags", Requirement: "&=build_plate_textured|nozzle_0.4", Matched: false},
			},
		}},
	}
	cases := []struct {
		name string
		tags map[string][]string
	}{
		{name: "no printer tags", tags: nil},
		{name: "omits nozzle", tags: map[string][]string{"p1": {"build_plate_textured"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertEdge(t, smartqueue.PreviewEdges("job-1", verdicts, checks, tc.tags), "job-1", "p1", false)
		})
	}
}

func TestPreviewEdgesUserTagsPlainYieldsNoEdge(t *testing.T) {
	for _, requirement := range []string{"plain", "", "build_plate_textured"} {
		name := requirement
		if name == "" {
			name = "empty"
		}
		t.Run(name, func(t *testing.T) {
			verdicts := []smartqueue.Verdict{verdict("p1", false, true, "tags-match")}
			checks := map[string][]smartqueue.Check{
				"p1": {{
					Code:   "tags-match",
					Passed: false,
					Comparisons: []smartqueue.Comparison{
						{Key: "user.tags", Requirement: requirement, Matched: false},
					},
				}},
			}

			assertEdge(t, smartqueue.PreviewEdges("job-1", verdicts, checks, nil), "job-1", "p1", false)
		})
	}
}

func TestPreviewEdgesNonTagFailureYieldsNoEdge(t *testing.T) {
	for _, code := range []string{"material-match", "bed-fits", "profiles-configured", "slots-loaded", "routing-rules", "filament-profiles"} {
		t.Run(code, func(t *testing.T) {
			verdicts := []smartqueue.Verdict{verdict("p1", false, true, code)}

			assertEdge(t, smartqueue.PreviewEdges("job-1", verdicts, nil, nil), "job-1", "p1", false)
		})
	}
}

func TestPreviewEdgesAvailabilityYieldsNoEdge(t *testing.T) {
	for _, code := range []string{"enabled", "online", "in-maintenance", "available"} {
		t.Run(code, func(t *testing.T) {
			matched := code == "enabled"
			verdicts := []smartqueue.Verdict{verdict("p1", matched, true, code)}

			assertEdge(t, smartqueue.PreviewEdges("job-1", verdicts, nil, nil), "job-1", "p1", false)
		})
	}
}

func TestPreviewEdgesBuildPlatePrefixBoundaryYieldsNoEdge(t *testing.T) {
	verdicts := []smartqueue.Verdict{verdict("p1", false, true, "tags-match")}

	t.Run("key", func(t *testing.T) {
		checks := map[string][]smartqueue.Check{
			"p1": {{
				Code:   "tags-match",
				Passed: false,
				Comparisons: []smartqueue.Comparison{
					{Key: "build_plate", Requirement: "build_plate", Matched: false},
				},
			}},
		}
		assertEdge(t, smartqueue.PreviewEdges("job-1", verdicts, checks, nil), "job-1", "p1", false)
	})

	t.Run("user.tags token", func(t *testing.T) {
		checks := map[string][]smartqueue.Check{
			"p1": {{
				Code:   "tags-match",
				Passed: false,
				Comparisons: []smartqueue.Comparison{
					{Key: "user.tags", Requirement: "&=build_plate", Matched: false},
				},
			}},
		}
		assertEdge(t, smartqueue.PreviewEdges("job-1", verdicts, checks, nil), "job-1", "p1", false)
	})
}

func TestPreviewEdgesMaterialCheckBesideBuildPlateYieldsNoEdge(t *testing.T) {
	verdicts := []smartqueue.Verdict{verdict("p1", false, false, "tags-match")}
	checks := map[string][]smartqueue.Check{
		"p1": {
			{Code: "material-match", Passed: false},
			{
				Code:   "tags-match",
				Passed: false,
				Comparisons: []smartqueue.Comparison{
					{Key: "build_plate_textured", Requirement: "build_plate_textured", Matched: false},
				},
			},
		},
	}

	assertEdge(t, smartqueue.PreviewEdges("job-1", verdicts, checks, nil), "job-1", "p1", false)
}

func verdict(printerID string, matched, compatible bool, firstFailed string) smartqueue.Verdict {
	return smartqueue.Verdict{
		PrinterID:        printerID,
		Matched:          matched,
		Compatible:       compatible,
		FirstFailedCheck: firstFailed,
	}
}

func assertEligible(t *testing.T, verdicts []smartqueue.Verdict, printerID string, want bool) {
	t.Helper()
	if got := smartqueue.Eligible(verdicts, printerID); got != want {
		t.Errorf("Eligible(%q) = %v, want %v", printerID, got, want)
	}
}

func assertEdge(t *testing.T, edges []smartqueue.Edge, jobID, printerID string, want bool) {
	t.Helper()
	got := false
	for _, edge := range edges {
		if edge.JobID == jobID && edge.PrinterID == printerID {
			got = true
			break
		}
	}
	if got != want {
		t.Errorf("edge %s→%s = %v, want %v; edges=%v", jobID, printerID, got, want, edges)
	}
}
