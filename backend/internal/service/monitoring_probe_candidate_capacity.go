package service

import (
	"slices"
	"strings"
)

// A necessary, optimistic allocation bound. It neither chooses runtime routes
// nor proves simultaneous site/key feasibility, peaks, fairness or freshness.
type MonitoringProbeCandidateCapacity struct {
	Version    int                               `json:"version"`
	Scope      string                            `json:"scope"`
	Sites      MonitoringProbeCandidateDimension `json:"sites"`
	SharedKeys MonitoringProbeCandidateDimension `json:"shared_keys"`
}

type MonitoringProbeCandidateDimension struct {
	EvaluatedTargets         int64  `json:"evaluated_targets"`
	UnresolvedTargets        int64  `json:"unresolved_targets"`
	Cohorts                  int64  `json:"cohorts"`
	CandidateBuckets         int64  `json:"candidate_buckets"`
	MinimumRequestsPerDay    int64  `json:"minimum_requests_per_day"`
	AssignableRequestsPerDay *int64 `json:"assignable_requests_per_day"`
	ShortfallRequestsPerDay  *int64 `json:"shortfall_requests_per_day"`
	Bounded                  bool   `json:"bounded"`
}

const (
	monitoringCandidateEdgeLimit = 100000
	monitoringCandidateWorkLimit = 2000000
)

type monitoringCoverageChoice struct {
	summary    *monitoringCoveragePoolScopeSummary
	excludedID int64
}

type monitoringCandidateCacheKey struct {
	summary *monitoringCoveragePoolScopeSummary
	exclude int64
}

type monitoringCandidateCohort struct {
	options []string
	calls   int64
}

type monitoringCandidateDimension struct {
	view      MonitoringProbeCandidateDimension
	cohorts   []monitoringCandidateCohort
	byOptions map[string]int
	cache     map[monitoringCandidateCacheKey]int
	scanned   int
	edges     int
}

type monitoringCandidateDemand struct {
	sites, keys monitoringCandidateDimension
}

func (d *monitoringCandidateDemand) add(choice *monitoringCoverageChoice, calls int64, site string, keys []string, keyKnown bool) {
	d.sites.add(choice, calls, site != "", true)
	if len(keys) > 0 {
		// Every mandatory credential is already in the fixed demand map. Extra
		// candidate-specific credentials remain unknown, never charged twice.
		if !keyKnown && calls > 0 {
			d.keys.view.UnresolvedTargets++
		}
		return
	}
	d.keys.add(choice, calls, false, false)
}

func (d *monitoringCandidateDimension) add(choice *monitoringCoverageChoice, calls int64, mandatory, site bool) {
	if calls <= 0 || mandatory {
		return
	}
	if choice == nil || choice.summary == nil {
		d.view.UnresolvedTargets++
		return
	}
	if d.cache == nil {
		d.cache = make(map[monitoringCandidateCacheKey]int)
		d.byOptions = make(map[string]int)
	}
	key := monitoringCandidateCacheKey{choice.summary, choice.excludedID}
	index, cached := d.cache[key]
	if !cached {
		// Cache the aggregated cohort, not only its options. Repeated sales
		// groups then do constant work without joining the full inventory again.
		d.cache[key] = -1
		s := choice.summary
		excluded, found := s.members[choice.excludedID]
		counts := s.keys
		unknown := s.unknown
		if found && !excluded.known {
			unknown--
		}
		if site {
			counts, unknown = s.sites, s.sites[""]
			if found && excluded.site == "" {
				unknown--
			}
		}
		if unknown > 0 {
			d.view.UnresolvedTargets++
			return
		}
		if d.scanned+len(counts) > monitoringCandidateEdgeLimit {
			d.view.Bounded = true
			d.view.UnresolvedTargets++
			return
		}
		d.scanned += len(counts)
		var options []string
		for name, count := range counts {
			if found && (site && name == excluded.site || !site && slices.Contains(excluded.keys, name)) {
				count--
			}
			if count > 0 && name != "" {
				options = append(options, name)
			}
		}
		if len(options) == 0 {
			d.view.UnresolvedTargets++
			return
		}
		slices.Sort(options)
		signature := strings.Join(options, "\x00")
		var exists bool
		index, exists = d.byOptions[signature]
		if !exists {
			if d.edges+len(options) > monitoringCandidateEdgeLimit {
				d.view.Bounded = true
				d.view.UnresolvedTargets++
				return
			}
			d.edges += len(options)
			index = len(d.cohorts)
			d.byOptions[signature] = index
			d.cohorts = append(d.cohorts, monitoringCandidateCohort{options: options})
		}
		d.cache[key] = index
	}
	if index < 0 {
		d.view.UnresolvedTargets++
		return
	}
	d.cohorts[index].calls += calls
	d.view.EvaluatedTargets++
	d.view.MinimumRequestsPerDay += calls
}

func (d *monitoringCandidateDemand) finish(c *MonitoringProbeCoverage, policy MonitoringProbeBudgetSettings, sites, keys map[string]int64) {
	c.CandidateCapacity = &MonitoringProbeCandidateCapacity{Version: 1, Scope: "scheduled_choices_v1",
		Sites:      d.sites.finish(policy.SiteRequestsPerMinute*1440, sites, monitoringCandidateWorkLimit),
		SharedKeys: d.keys.finish(policy.KeyRequestsPerMinute*1440, keys, monitoringCandidateWorkLimit)}
	for i, v := range []*MonitoringProbeCandidateDimension{&c.CandidateCapacity.Sites, &c.CandidateCapacity.SharedKeys} {
		if policy.Enabled && v.ShortfallRequestsPerDay != nil && *v.ShortfallRequestsPerDay > 0 {
			c.BlockingReasons = append(c.BlockingReasons, []string{"candidate_site_capacity", "candidate_key_capacity"}[i])
		}
	}
	if d.sites.view.UnresolvedTargets+d.keys.view.UnresolvedTargets > 0 {
		c.Warnings = append(c.Warnings, "candidate_scope_unresolved")
	}
	if c.CandidateCapacity.Sites.Bounded || c.CandidateCapacity.SharedKeys.Bounded {
		c.Warnings = append(c.Warnings, "candidate_capacity_bounded")
	}
}

func (d *monitoringCandidateDimension) finish(capacity int64, fixed map[string]int64, workLimit int) MonitoringProbeCandidateDimension {
	v := d.view
	v.Cohorts = int64(len(d.cohorts))
	buckets := make(map[string]int)
	for _, cohort := range d.cohorts {
		for _, name := range cohort.options {
			if _, exists := buckets[name]; !exists {
				buckets[name] = len(buckets)
			}
		}
	}
	v.CandidateBuckets = int64(len(buckets))
	sink := 1 + len(d.cohorts) + len(buckets)
	g := monitoringCandidateFlow{adj: make([][]int, sink+1), work: workLimit}
	for i, cohort := range d.cohorts {
		g.add(0, i+1, cohort.calls)
		for _, name := range cohort.options {
			g.add(i+1, len(d.cohorts)+1+buckets[name], cohort.calls)
		}
	}
	names := make([]string, len(buckets))
	for name, id := range buckets {
		names[id] = name
	}
	for id, name := range names {
		remaining := capacity - fixed[name]
		if remaining < 0 {
			remaining = 0
		}
		g.add(len(d.cohorts)+1+id, sink, remaining)
	}
	assigned, solved := g.solve(sink, v.MinimumRequestsPerDay)
	if !solved {
		v.Bounded = true
		return v
	}
	shortfall := v.MinimumRequestsPerDay - assigned
	v.AssignableRequestsPerDay, v.ShortfallRequestsPerDay = &assigned, &shortfall
	return v
}

type monitoringCandidateFlowEdge struct {
	to       int
	capacity int64
}

type monitoringCandidateFlow struct {
	adj   [][]int
	edges []monitoringCandidateFlowEdge
	work  int
}

func (g *monitoringCandidateFlow) add(from, to int, capacity int64) {
	id := len(g.edges)
	g.edges = append(g.edges, monitoringCandidateFlowEdge{to, capacity}, monitoringCandidateFlowEdge{from, 0})
	g.adj[from], g.adj[to] = append(g.adj[from], id), append(g.adj[to], id+1)
}

// Dinic over the optimistic bipartite capacity graph. An unfinished solve is
// unknown: its partial flow must never become a false shortage/save refusal.
func (g *monitoringCandidateFlow) solve(sink int, demand int64) (int64, bool) {
	var total int64
	for total < demand {
		level, next := make([]int, len(g.adj)), make([]int, len(g.adj))
		level[0] = 1
		queue := []int{0}
		for head := 0; head < len(queue); head++ {
			for _, id := range g.adj[queue[head]] {
				g.work--
				if g.work < 0 {
					return 0, false
				}
				e := g.edges[id]
				if e.capacity > 0 && level[e.to] == 0 {
					level[e.to] = level[queue[head]] + 1
					queue = append(queue, e.to)
				}
			}
		}
		if level[sink] == 0 {
			return total, true
		}
		var push func(int, int64) int64
		push = func(node int, amount int64) int64 {
			if node == sink {
				return amount
			}
			for next[node] < len(g.adj[node]) {
				g.work--
				if g.work < 0 {
					return 0
				}
				id := g.adj[node][next[node]]
				e := g.edges[id]
				if e.capacity > 0 && level[e.to] == level[node]+1 {
					if sent := push(e.to, min(amount, e.capacity)); sent > 0 {
						g.edges[id].capacity -= sent
						g.edges[id^1].capacity += sent
						return sent
					}
				}
				next[node]++
			}
			return 0
		}
		for total < demand {
			sent := push(0, demand-total)
			if g.work < 0 {
				return 0, false
			}
			if sent == 0 {
				break
			}
			total += sent
		}
	}
	return total, true
}
