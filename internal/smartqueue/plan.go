package smartqueue

import (
	"slices"
	"strings"
	"sync"
	"time"
)

// Status is the assignment cell for one job in a published plan.
type Status string

const (
	StatusAssigned     Status = "assigned"
	StatusWaiting      Status = "waiting"
	StatusIncompatible Status = "incompatible"
	StatusMerged       Status = "merged"
	StatusUnreadable   Status = "unreadable"
)

// Row is one job's assignment in the plan.
type Row struct {
	PrinterID   string
	PrinterName string
	Status      Status
	// Order is the setup number. It is 0 when the row is not assigned.
	Order int
}

// Plan is one published assignment of jobs to printers.
type Plan struct {
	Enabled bool
	Err     string
	Rows    map[string]Row
}

// PlanJob is one pending job. A non-empty ParentJobID is a merged-plate child.
// CreatedAt is RFC3339.
type PlanJob struct {
	ID           string
	ParentJobID  string
	Priority     int
	CreatedAt    string
	RequiredTags map[string]string
}

// PlanGroup is one group-matching group.
// Edges come from the representative's verdicts and checks.
type PlanGroup struct {
	MemberIDs        []string
	RepresentativeID string
	Verdicts         []Verdict
	Checks           map[string][]Check
}

// PlanInput is everything BuildPlan needs to classify jobs.
type PlanInput struct {
	Jobs         []PlanJob
	PrinterNames map[string]string
	// PrinterTags maps a printer id to that printer's tags.
	// A missing entry means the printer has no tags.
	PrinterTags map[string][]string
	Groups      []PlanGroup
	HalfLife    time.Duration
	Now         time.Time
	Prioritized map[string]struct{}
	// SkipLowPriority leaves priority 1000 jobs unassigned. The low-priority
	// queue is off.
	SkipLowPriority bool
}

// BuildPlan classifies each job into a plan row.
// Merged children and jobs with an unparseable createdAt are not matching vertices.
// Merged wins when both apply. Enabled and Err stay zero for the publisher to set.
func BuildPlan(in PlanInput) Plan {
	rows := make(map[string]Row, len(in.Jobs))
	vertices := make([]Job, 0, len(in.Jobs))
	vertex := make(map[string]PlanJob, len(in.Jobs))

	for _, job := range in.Jobs {
		if job.ParentJobID != "" {
			rows[job.ID] = Row{Status: StatusMerged}
			continue
		}
		if in.SkipLowPriority && job.Priority == LowPriority {
			rows[job.ID] = Row{Status: StatusWaiting}
			continue
		}
		created, err := time.Parse(time.RFC3339, job.CreatedAt)
		if err != nil {
			rows[job.ID] = Row{Status: StatusUnreadable}
			continue
		}
		vertices = append(vertices, Job{
			ID:       job.ID,
			Priority: job.Priority,
			Weight:   Weight(in.Now.Sub(created), in.HalfLife),
		})
		vertex[job.ID] = job
	}

	var edges []Edge
	for _, group := range in.Groups {
		printers := edgePrinters(group, in.PrinterTags)
		for _, memberID := range group.MemberIDs {
			job, ok := vertex[memberID]
			if !ok {
				continue
			}
			// A plate comparison can omit the rest of the job's compound requirement.
			list, err := parseAndList(job.RequiredTags[userTagsKey])
			for _, printerID := range printers {
				if len(job.RequiredTags) > 0 {
					v, _ := findVerdict(group.Verdicts, printerID)
					if v.FirstFailedCheck == "tags-match" && (err != nil ||
						!hardTagsPresent(list, in.PrinterTags[printerID]) ||
						!directTagsCovered(job.RequiredTags, group.Checks[printerID])) {
						continue
					}
				}
				edges = append(edges, Edge{JobID: memberID, PrinterID: printerID})
			}
		}
	}

	assigned := Assign(vertices, edges, in.Prioritized)
	assigned = preferPlatePrinters(assigned, in.Jobs, in.Groups, in.PrinterTags, in.Prioritized, edges)
	hasEdge := make(map[string]struct{}, len(edges))
	for _, edge := range edges {
		hasEdge[edge.JobID] = struct{}{}
	}
	for _, job := range vertices {
		if printerID, paired := assigned[job.ID]; paired {
			rows[job.ID] = assignedRow(in.PrinterNames, printerID)
			continue
		}
		if _, edged := hasEdge[job.ID]; edged {
			rows[job.ID] = Row{Status: StatusWaiting}
			continue
		}
		rows[job.ID] = Row{Status: StatusIncompatible}
	}
	numberAssigned(rows, in.Jobs, in.Prioritized)
	return Plan{Rows: rows}
}

func edgePrinters(group PlanGroup, printerTags map[string][]string) []string {
	seen := make(map[string]struct{})
	var printers []string
	for _, edge := range PreviewEdges(group.RepresentativeID, group.Verdicts, group.Checks, printerTags) {
		if _, ok := seen[edge.PrinterID]; ok {
			continue
		}
		if !Eligible(group.Verdicts, edge.PrinterID) {
			continue
		}
		seen[edge.PrinterID] = struct{}{}
		printers = append(printers, edge.PrinterID)
	}
	return printers
}

// preferPlatePrinters re-pairs jobs Assign already matched, on those jobs' edges.
// Every matched job stays matched, and every unmatched job stays unmatched.
// A printer's score is how many of the job's distinct plate tokens it carries.
// One extra token outweighs which job is earlier. The same best score keeps
// Assign's printers, unless giving the plate printer to the earlier job breaks the tie.
func preferPlatePrinters(assigned map[string]string, jobs []PlanJob, groups []PlanGroup, printerTags map[string][]string, prioritized map[string]struct{}, edges []Edge) map[string]string {
	matched := matchedPlanJobs(jobs, assigned)
	if len(matched) == 0 {
		return assigned
	}
	tokens := plateTokensByJob(matched, groups)
	ranks := earlierRanks(matched, prioritized)
	weights, printers, links := plateLinks(matched, tokens, ranks, printerTags, edges)
	if len(links) == 0 {
		return assigned
	}

	chosen := maximumWeightMatching(len(matched), len(printers), links)
	if len(chosen) != len(matched) {
		return assigned
	}
	reassigned := make(map[string]string, len(matched))
	newScore := 0
	for jobIndex, printerIndex := range chosen {
		newScore += weights[[2]int{jobIndex, printerIndex}]
		reassigned[matched[jobIndex].ID] = printers[printerIndex]
	}
	oldScore, ok := plateAssignmentScore(assigned, matched, printers, weights)
	if !ok || newScore <= oldScore {
		return assigned
	}
	return reassigned
}

// plateLinks scores each edge of a matched job.
// The stay-matched base is larger than any plate bonus, so dropping a job never wins.
// The plate scale is larger than the rank term, so one token outweighs which job is earlier.
func plateLinks(matched []PlanJob, tokens map[string][]string, ranks map[string]int, printerTags map[string][]string, edges []Edge) (map[[2]int]int, []string, []link) {
	maxTokens := 0
	for _, job := range matched {
		if n := len(tokens[job.ID]); n > maxTokens {
			maxTokens = n
		}
	}
	jobCount := len(matched)
	plateScale := jobCount*jobCount*maxTokens + 1
	maxEdge := maxTokens*plateScale + maxTokens*jobCount
	base := jobCount*maxEdge + 1

	jobIndex := make(map[string]int, jobCount)
	for i, job := range matched {
		jobIndex[job.ID] = i
	}
	printerIndex := make(map[string]int)
	var printers []string
	weights := make(map[[2]int]int)
	var links []link
	for _, edge := range edges {
		ji, ok := jobIndex[edge.JobID]
		if !ok {
			continue
		}
		pi, seen := printerIndex[edge.PrinterID]
		if !seen {
			pi = len(printers)
			printerIndex[edge.PrinterID] = pi
			printers = append(printers, edge.PrinterID)
		}
		key := [2]int{ji, pi}
		if _, dup := weights[key]; dup {
			continue
		}
		score := plateScore(tokens[edge.JobID], printerTags[edge.PrinterID])
		weight := base + score*plateScale + score*ranks[edge.JobID]
		weights[key] = weight
		links = append(links, link{job: ji, printer: pi, weight: float64(weight)})
	}
	return weights, printers, links
}

func plateAssignmentScore(assigned map[string]string, matched []PlanJob, printers []string, weights map[[2]int]int) (int, bool) {
	index := make(map[string]int, len(matched))
	for i, job := range matched {
		index[job.ID] = i
	}
	printerIndex := make(map[string]int, len(printers))
	for i, printerID := range printers {
		printerIndex[printerID] = i
	}
	score := 0
	for id, printerID := range assigned {
		jobIndex, okJob := index[id]
		printerAt, okPrinter := printerIndex[printerID]
		weight, okWeight := weights[[2]int{jobIndex, printerAt}]
		if !okJob || !okPrinter || !okWeight {
			return 0, false
		}
		score += weight
	}
	return score, true
}

func matchedPlanJobs(jobs []PlanJob, assigned map[string]string) []PlanJob {
	matched := make([]PlanJob, 0, len(assigned))
	for _, job := range jobs {
		if _, ok := assigned[job.ID]; ok {
			matched = append(matched, job)
		}
	}
	return matched
}

// numberAssigned writes 1..N on assigned rows. Rows that are not assigned stay at 0.
func numberAssigned(rows map[string]Row, jobs []PlanJob, prioritized map[string]struct{}) {
	assigned := make([]PlanJob, 0, len(jobs))
	for _, job := range jobs {
		if rows[job.ID].Status != StatusAssigned {
			continue
		}
		assigned = append(assigned, job)
	}
	slices.SortFunc(assigned, func(a, b PlanJob) int {
		return compareEarlier(a, b, prioritized)
	})
	for i, job := range assigned {
		row := rows[job.ID]
		row.Order = i + 1
		rows[job.ID] = row
	}
}

// earlierRanks gives the earliest job the largest rank.
func earlierRanks(jobs []PlanJob, prioritized map[string]struct{}) map[string]int {
	ordered := slices.Clone(jobs)
	slices.SortFunc(ordered, func(a, b PlanJob) int {
		return compareEarlier(a, b, prioritized)
	})
	ranks := make(map[string]int, len(ordered))
	for i, job := range ordered {
		ranks[job.ID] = len(ordered) - i
	}
	return ranks
}

// compareEarlier orders jobs for setup numbers and plate tie-breaks.
// Earlier means prioritized normal, then normal, then prioritized low, then low.
// Inside a lane, older createdAt is earlier, then the smaller job id.
func compareEarlier(a, b PlanJob, prioritized map[string]struct{}) int {
	laneA := laneIndex(Job{ID: a.ID, Priority: a.Priority}, prioritized)
	laneB := laneIndex(Job{ID: b.ID, Priority: b.Priority}, prioritized)
	if laneA != laneB {
		return laneA - laneB
	}
	createdA, errA := time.Parse(time.RFC3339, a.CreatedAt)
	createdB, errB := time.Parse(time.RFC3339, b.CreatedAt)
	if errA == nil && errB == nil && !createdA.Equal(createdB) {
		if createdA.Before(createdB) {
			return -1
		}
		return 1
	}
	return strings.Compare(a.ID, b.ID)
}

func plateTokensByJob(jobs []PlanJob, groups []PlanGroup) map[string][]string {
	out := make(map[string][]string, len(jobs))
	for _, job := range jobs {
		if job.RequiredTags != nil {
			out[job.ID] = RequiredPlates(job.RequiredTags)
		}
	}
	// Older inputs may only have the representative's comparisons.
	for _, group := range groups {
		var tokens []string
		for _, checks := range group.Checks {
			for _, check := range checks {
				if check.Code != "tags-match" {
					continue
				}
				for _, cmp := range check.Comparisons {
					tokens = appendPlates(tokens, cmp.Key, cmp.Requirement)
				}
			}
		}
		if len(tokens) == 0 {
			continue
		}
		for _, id := range group.MemberIDs {
			if _, known := out[id]; !known {
				out[id] = tokens
			}
		}
	}
	return out
}

// RequiredPlates returns distinct plate tag names without changing job requirements.
func RequiredPlates(tags map[string]string) []string {
	var tokens []string
	for key, value := range tags {
		tokens = appendPlates(tokens, key, value)
	}
	slices.Sort(tokens)
	return tokens
}

func appendPlates(tokens []string, key, value string) []string {
	list := []string{key}
	if key == userTagsKey {
		list, _ = parseAndList(value)
	}
	for _, token := range list {
		if isPlate(token) && !slices.Contains(tokens, token) {
			tokens = append(tokens, token)
		}
	}
	return tokens
}

func plateScore(tokens, tags []string) int {
	score := 0
	for _, token := range tokens {
		if slices.Contains(tags, token) {
			score++
		}
	}
	return score
}

func assignedRow(names map[string]string, printerID string) Row {
	name := names[printerID]
	if name == "" {
		name = printerID
	}
	return Row{PrinterID: printerID, PrinterName: name, Status: StatusAssigned}
}

// PlanCache stores the latest published plan.
type PlanCache struct {
	mu       sync.Mutex
	plan     *Plan
	listener func(*Plan)
}

// Publish stores a deep copy of the plan, then calls the listener with a separate clone.
// The listener runs after the cache mutex is released. A nil listener is not called.
func (c *PlanCache) Publish(plan Plan) {
	if listener, notify := c.store(plan); listener != nil {
		listener(notify)
	}
}

// store saves plan and returns the listener to call after the caller releases its own locks.
// A nil listener means there is nothing to call.
func (c *PlanCache) store(plan Plan) (func(*Plan), *Plan) {
	c.mu.Lock()
	defer c.mu.Unlock()
	copied := clonePlan(plan)
	c.plan = &copied
	if c.listener == nil {
		return nil, nil
	}
	notify := clonePlan(copied)
	return c.listener, &notify
}

// SetListener installs the function Publish calls after it stores a plan.
// A nil listener is not called.
func (c *PlanCache) SetListener(listener func(*Plan)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listener = listener
}

// Snapshot returns a deep copy of the published plan.
// A nil plan is what Snapshot returns before the first Publish.
// The queue page renders a nil plan as Calculating.
func (c *PlanCache) Snapshot() *Plan {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.plan == nil {
		return nil
	}
	copied := clonePlan(*c.plan)
	return &copied
}

func clonePlan(plan Plan) Plan {
	return Plan{
		Enabled: plan.Enabled,
		Err:     plan.Err,
		Rows:    cloneRows(plan.Rows),
	}
}

func cloneRows(rows map[string]Row) map[string]Row {
	if rows == nil {
		return nil
	}
	out := make(map[string]Row, len(rows))
	for id, row := range rows {
		out[id] = row
	}
	return out
}
