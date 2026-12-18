package smartqueue

import (
	"maps"
	"math/big"
	"math/bits"
	"slices"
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
	Revision uint64 // Store snapshot validated by this pass.
	Enabled  bool
	Err      string
	Rows     map[string]Row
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
		// Repeated snapshot rows share one selection and one placement row.
		if _, seen := vertex[job.ID]; seen {
			continue
		}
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
			ID:        job.ID,
			Priority:  job.Priority,
			CreatedAt: created,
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

	orderJobs(vertices, in.Prioritized)
	assigned := assignOrdered(vertices, edges)
	matched := make([]PlanJob, 0, len(assigned))
	for _, job := range vertices {
		if _, ok := assigned[job.ID]; ok {
			matched = append(matched, vertex[job.ID])
		}
	}
	preferPlatePrinters(assigned, matched, in.Groups, in.PrinterTags, edges)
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
	for i, job := range matched {
		row := rows[job.ID]
		row.Order = i + 1
		rows[job.ID] = row
	}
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

// preferPlatePrinters uses only the selected rows and their allowed printers.
// Selection guarantees a complete matching, so no dummy columns are needed.
func preferPlatePrinters(assigned map[string]string, matched []PlanJob, groups []PlanGroup, printerTags map[string][]string, edges []Edge) {
	n := len(matched)
	if n == 0 {
		return
	}
	tokens := plateTokensByJob(matched, groups)
	rows := make(map[string]int, n)
	maxScore := 0
	for i, job := range matched {
		rows[job.ID] = i
		maxScore = max(maxScore, len(tokens[job.ID]))
	}
	cols := make(map[string]int)
	for _, edge := range edges {
		if _, ok := rows[edge.JobID]; ok {
			cols[edge.PrinterID] = 0
		}
	}
	printers := slices.Sorted(maps.Keys(cols))
	for i, id := range printers {
		cols[id] = i
	}

	// Pack the objective into an exact integer, most significant first:
	// total plate matches, per-job matches in order, then inverse printer ranks
	// in order. Only one edge contributes to each per-job field, so summing
	// cannot carry into another field. The total has unlimited width.
	scoreBits := bits.Len(uint(maxScore))
	rankBits := bits.Len(uint(len(printers)))
	totalShift := uint(n * (scoreBits + rankBits))
	cost := make([][]*big.Int, n)
	for i := range cost {
		cost[i] = make([]*big.Int, len(printers))
	}
	for _, edge := range edges {
		i, ok := rows[edge.JobID]
		if !ok {
			continue
		}
		j := cols[edge.PrinterID]
		score := big.NewInt(int64(plateScore(tokens[edge.JobID], printerTags[edge.PrinterID])))
		rank := big.NewInt(int64(len(printers) - j))
		value := new(big.Int).Lsh(score, totalShift)
		value.Add(value, score.Lsh(score, uint(n*rankBits+(n-1-i)*scoreBits)))
		value.Add(value, rank.Lsh(rank, uint((n-1-i)*rankBits)))
		cost[i][j] = value.Neg(value)
	}
	for i, j := range hungarianMin(cost) {
		assigned[matched[i].ID] = printers[j]
	}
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
	mu sync.Mutex
	planData
}

// planData is protected by the owning cache or scheduler mutex.
type planData struct {
	plan     *Plan
	listener func(*Plan)
}

// Publish stores a deep copy of the plan, then calls the listener with a separate clone.
// The listener runs after the cache mutex is released. A nil listener is not called.
func (c *PlanCache) Publish(plan Plan) {
	c.mu.Lock()
	listener, notify := c.store(plan)
	c.mu.Unlock()
	if listener != nil {
		listener(notify)
	}
}

// store saves plan and returns the listener to call after the caller releases its own locks.
// A nil listener means there is nothing to call.
func (c *planData) store(plan Plan) (func(*Plan), *Plan) {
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
	return c.snapshot()
}

func (c *planData) snapshot() *Plan {
	if c.plan == nil {
		return nil
	}
	copied := clonePlan(*c.plan)
	return &copied
}

func clonePlan(plan Plan) Plan {
	return Plan{
		Revision: plan.Revision,
		Enabled:  plan.Enabled,
		Err:      plan.Err,
		Rows:     cloneRows(plan.Rows),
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
