package smartqueue

import (
	"slices"
	"strings"
)

const buildPlatePrefix = "build_plate_"

// Verdict is one printer row from group matching.
// FirstFailedCheck is empty when that printer failed no check.
type Verdict struct {
	PrinterID        string
	Matched          bool
	Compatible       bool
	FirstFailedCheck string
}

// Check is one troubleshoot step for a printer.
type Check struct {
	Code        string
	Passed      bool
	Comparisons []Comparison
}

// Comparison is one tag requirement inside a troubleshoot check.
type Comparison struct {
	Key         string
	Requirement string
	Matched     bool
}

// Eligible reports whether printerID is a graph vertex.
// A printer missing from verdicts is not eligible.
// enabled, online, in-maintenance, and available remove the printer.
// available means the printer is busy with another job.
func Eligible(verdicts []Verdict, printerID string) bool {
	v, ok := findVerdict(verdicts, printerID)
	if !ok {
		return false
	}
	return verdictEligible(v)
}

// Edges returns one edge for each eligible printer the job can run on.
// checks maps a printer id to that printer's troubleshoot checks.
// Compatible does not create an edge.
func Edges(jobID string, verdicts []Verdict, checks map[string][]Check) []Edge {
	var out []Edge
	for _, v := range verdicts {
		if verdictEligible(v) && printerHasEdge(v, checks[v.PrinterID]) {
			out = append(out, Edge{JobID: jobID, PrinterID: v.PrinterID})
		}
	}
	return out
}

// PreviewEdges returns every edge Edges returns, plus an edge Edges refuses
// when the only reason is a build-plate tag this preview ignores.
// printerTags maps a printer id to that printer's tag names.
// A nil or missing entry means the printer has no tags.
func PreviewEdges(jobID string, verdicts []Verdict, checks map[string][]Check, printerTags map[string][]string) []Edge {
	var out []Edge
	for _, v := range verdicts {
		if verdictEligible(v) && previewHasEdge(v, checks[v.PrinterID], printerTags[v.PrinterID]) {
			out = append(out, Edge{JobID: jobID, PrinterID: v.PrinterID})
		}
	}
	return out
}

func findVerdict(verdicts []Verdict, printerID string) (Verdict, bool) {
	for _, v := range verdicts {
		if v.PrinterID == printerID {
			return v, true
		}
	}
	return Verdict{}, false
}

func verdictEligible(v Verdict) bool {
	switch v.FirstFailedCheck {
	case "enabled", "online", "in-maintenance", "available":
		return false
	default:
		return true
	}
}

func printerHasEdge(v Verdict, checks []Check) bool {
	if v.FirstFailedCheck == "tags-match" {
		return tagsMatchEdge(checks)
	}
	return v.Matched || v.FirstFailedCheck == "" || nonBlockingFailure(v.FirstFailedCheck)
}

// tagsMatchEdge is true when every failing comparison is a reservation
// comparison (printer.id or buddy-hold) and every other check passed or is
// ready, staggered-start-hold, or subscription-slots.
// available removes the printer, the same as enabled, online, and in-maintenance.
func tagsMatchEdge(checks []Check) bool {
	return tagsAllowEdge(checks, func(cmp Comparison) bool {
		return cmp.Matched || reservationKey(cmp.Key)
	})
}

func previewHasEdge(v Verdict, checks []Check, tags []string) bool {
	if printerHasEdge(v, checks) {
		return true
	}
	return v.FirstFailedCheck == "tags-match" && previewTagsMatchEdge(checks, tags)
}

func previewTagsMatchEdge(checks []Check, tags []string) bool {
	return tagsAllowEdge(checks, func(cmp Comparison) bool {
		return previewComparisonIgnored(cmp, tags)
	})
}

// A tags-match verdict must be explained by an actual failed comparison.
func hasTagEvidence(checks []Check) bool {
	found := false
	for _, check := range checks {
		if check.Code != "tags-match" {
			continue
		}
		if check.Passed || !slices.ContainsFunc(check.Comparisons, func(c Comparison) bool { return !c.Matched && c.Key != "" }) {
			return false
		}
		found = true
	}
	return found
}

// An explicit mismatch is evidence too. tagsAllowEdge rejects that printer,
// while an omitted requirement makes the matching response incomplete.
func directTagsCovered(required map[string]string, checks []Check) bool {
	for key, requirement := range required {
		if key == userTagsKey || reservationKey(key) || isPlate(key) {
			continue
		}
		if !slices.ContainsFunc(checks, func(check Check) bool {
			return check.Code == "tags-match" && slices.ContainsFunc(check.Comparisons, func(c Comparison) bool {
				return c.Key == key && c.Requirement == requirement
			})
		}) {
			return false
		}
	}
	return true
}

func tagsAllowEdge(checks []Check, ignored func(Comparison) bool) bool {
	if !hasTagEvidence(checks) {
		return false
	}
	for _, check := range checks {
		if check.Code != "tags-match" && !check.Passed && !nonBlockingFailure(check.Code) {
			return false
		}
		for _, cmp := range check.Comparisons {
			if !ignored(cmp) {
				return false
			}
		}
	}
	return true
}

// previewComparisonIgnored reports whether a failing comparison is a tag this
// preview does not treat as a refusal. Reservation keys stay ignored.
func previewComparisonIgnored(cmp Comparison, tags []string) bool {
	if cmp.Matched || reservationKey(cmp.Key) || isPlate(cmp.Key) {
		return true
	}
	if cmp.Key != userTagsKey {
		return false
	}
	return userTagsOnlyMissingBuildPlate(cmp.Requirement, tags)
}

func isPlate(tag string) bool {
	return strings.HasPrefix(tag, buildPlatePrefix) && len(tag) > len(buildPlatePrefix)
}

// Only relax an explained failure. A literal printer.id in user.tags is an
// operator tag, unlike the top-level reservation key.
func userTagsOnlyMissingBuildPlate(requirement string, tags []string) bool {
	list, err := parseAndList(requirement)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(list, func(tag string) bool { return tag == parkTag || isPlate(tag) }) && hardTagsPresent(list, tags)
}

func hardTagsPresent(list, tags []string) bool {
	for _, token := range list {
		if token == parkTag || isPlate(token) {

			continue
		}
		if token == "" || !slices.Contains(tags, token) {
			return false
		}
	}
	return true
}

func nonBlockingFailure(code string) bool {
	switch code {
	case "ready", "staggered-start-hold", "subscription-slots":
		return true
	default:
		return false
	}
}

func reservationKey(key string) bool {
	return key == printerIDKey || key == parkTag
}
