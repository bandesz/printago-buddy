package smartqueue

import (
	"slices"
	"strings"
	"time"
)

// LowPriority is the Printago priority of a low-lane job.
// Every other priority, including 100, is a normal job.
const LowPriority = 1000

// Job is one side of the assignment.
type Job struct {
	ID        string
	Priority  int
	CreatedAt time.Time
}

// Edge means the job can run on the printer.
type Edge struct {
	JobID     string
	PrinterID string
}

// Assign selects the earliest feasible jobs without changing the input order.
func Assign(jobs []Job, edges []Edge, prioritized map[string]struct{}) map[string]string {
	ordered := slices.Clone(jobs)
	orderJobs(ordered, prioritized)
	return assignOrdered(ordered, edges)
}

func orderJobs(jobs []Job, prioritized map[string]struct{}) {
	slices.SortFunc(jobs, func(a, b Job) int {
		if diff := laneIndex(a, prioritized) - laneIndex(b, prioritized); diff != 0 {
			return diff
		}
		if diff := a.CreatedAt.Compare(b.CreatedAt); diff != 0 {
			return diff
		}
		return strings.Compare(a.ID, b.ID)
	})
}

func laneIndex(job Job, prioritized map[string]struct{}) int {
	_, marked := prioritized[job.ID]
	low := job.Priority == LowPriority
	switch {
	case !low && marked:
		return 0
	case !low:
		return 1
	case marked:
		return 2
	default:
		return 3
	}
}

// assignOrdered keeps a single matching across lanes. A path only changes
// ownership on the way back from a free printer, so a failed search leaves
// every earlier job in place.
func assignOrdered(jobs []Job, edges []Edge) map[string]string {
	choices := make(map[string][]string)
	printers := make(map[string]struct{})
	for _, edge := range edges {
		choices[edge.JobID] = append(choices[edge.JobID], edge.PrinterID)
		printers[edge.PrinterID] = struct{}{}
	}
	owner := make(map[string]string, len(printers))
	visited := make(map[string]bool, len(printers))
	var place func(string) bool
	place = func(id string) bool {
		for _, printer := range choices[id] {
			if visited[printer] {
				continue
			}
			visited[printer] = true
			occupant, busy := owner[printer]
			if !busy || place(occupant) {
				owner[printer] = id
				return true
			}
		}
		return false
	}
	for _, job := range jobs {
		if len(owner) == len(printers) {
			break
		}
		if len(choices[job.ID]) == 0 {
			continue
		}
		clear(visited)
		place(job.ID)
	}
	assigned := make(map[string]string, len(owner))
	for printer, id := range owner {
		assigned[id] = printer
	}
	return assigned
}

type link struct {
	job, printer int
	weight       float64
}

// maximumWeightMatching returns job index to printer index.
// Hungarian minimization uses negated scaled weights, so the chosen edges
// are a maximum-weight matching. Dummy columns leave jobs unmatched.
func maximumWeightMatching(nJobs, nPrinters int, links []link) map[int]int {
	cols := nPrinters + nJobs
	cost := make([][]float64, nJobs)
	for job := range cost {
		cost[job] = make([]float64, cols)
		for printer := range nPrinters {
			cost[job][printer] = 1
		}
	}
	for _, link := range links {
		cost[link.job][link.printer] = -link.weight
	}

	assigned := make(map[int]int)
	for job, col := range hungarianMin(cost) {
		if col >= 0 && col < nPrinters {
			assigned[job] = col
		}
	}
	return assigned
}

// hungarianMin assigns each row to a distinct column at minimum cost.
// The cost matrix must have at least as many columns as rows.
func hungarianMin(cost [][]float64) []int {
	n := len(cost)
	m := len(cost[0])
	u := make([]float64, n+1)
	v := make([]float64, m+1)
	p := make([]int, m+1)
	way := make([]int, m+1)
	const inf = 1e18
	for i := 1; i <= n; i++ {
		p[0] = i
		j0 := 0
		minv := make([]float64, m+1)
		used := make([]bool, m+1)
		for j := range minv {
			minv[j] = inf
		}
		for {
			used[j0] = true
			i0 := p[j0]
			delta := inf
			j1 := 0
			for j := 1; j <= m; j++ {
				if used[j] {
					continue
				}
				cur := cost[i0-1][j-1] - u[i0] - v[j]
				if cur < minv[j] {
					minv[j] = cur
					way[j] = j0
				}
				if minv[j] < delta {
					delta = minv[j]
					j1 = j
				}
			}
			for j := 0; j <= m; j++ {
				if used[j] {
					u[p[j]] += delta
					v[j] -= delta
				} else {
					minv[j] -= delta
				}
			}
			j0 = j1
			if p[j0] == 0 {
				break
			}
		}
		for {
			j1 := way[j0]
			p[j0] = p[j1]
			j0 = j1
			if j0 == 0 {
				break
			}
		}
	}
	ans := make([]int, n)
	for i := range ans {
		ans[i] = -1
	}
	for j := 1; j <= m; j++ {
		if p[j] != 0 {
			ans[p[j]-1] = j - 1
		}
	}
	return ans
}
