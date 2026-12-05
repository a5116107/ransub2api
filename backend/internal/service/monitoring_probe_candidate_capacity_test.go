package service

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMonitoringCandidateFlowSubsetAndResidualCapacity(t *testing.T) {
	for _, tc := range []struct {
		name                string
		cohorts             []monitoringCandidateCohort
		fixed               map[string]int64
		capacity, shortfall int64
	}{
		{"overlapping subset", []monitoringCandidateCohort{{[]string{"a", "b"}, 15}, {[]string{"a", "b"}, 10}, {[]string{"c", "d"}, 1}}, nil, 10, 5},
		{"residual fits", []monitoringCandidateCohort{{[]string{"a", "b"}, 12}}, map[string]int64{"a": 4, "b": 4}, 10, 0},
		{"residual shortfall", []monitoringCandidateCohort{{[]string{"a", "b"}, 12}}, map[string]int64{"a": 4, "b": 5}, 10, 1},
		{"reverse-edge reassignment", []monitoringCandidateCohort{{[]string{"a", "b"}, 1}, {[]string{"a"}, 1}}, nil, 1, 0},
		{"already exhausted fixed bucket", []monitoringCandidateCohort{{[]string{"a", "b"}, 3}}, map[string]int64{"a": 9}, 2, 1},
		{"no demand", nil, nil, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := monitoringCandidateDimension{cohorts: tc.cohorts}
			for _, c := range tc.cohorts {
				d.view.MinimumRequestsPerDay += c.calls
			}
			v := d.finish(tc.capacity, tc.fixed, monitoringCandidateWorkLimit)
			require.False(t, v.Bounded)
			require.NotNil(t, v.ShortfallRequestsPerDay)
			require.Equal(t, tc.shortfall, *v.ShortfallRequestsPerDay)
			require.Equal(t, v.MinimumRequestsPerDay, *v.AssignableRequestsPerDay+*v.ShortfallRequestsPerDay)
		})
	}
}

func TestMonitoringCandidateFlowMatchesIndependentEnumeration(t *testing.T) {
	random := rand.New(rand.NewPCG(52, 22))
	for sample := range 96 {
		d := monitoringCandidateDimension{}
		fixed := make(map[string]int64)
		capacity := int64(random.IntN(3))
		for i := range 4 {
			fixed[fmt.Sprint(i)] = int64(random.IntN(2))
		}
		var requests [][]string
		for range 4 {
			var options []string
			for i := range 4 {
				if random.IntN(2) == 1 {
					options = append(options, fmt.Sprint(i))
				}
			}
			if len(options) == 0 {
				options = []string{"0"}
			}
			calls := int64(1 + random.IntN(2))
			d.cohorts = append(d.cohorts, monitoringCandidateCohort{options, calls})
			d.view.MinimumRequestsPerDay += calls
			for range calls {
				requests = append(requests, options)
			}
		}
		remaining := make(map[string]int64)
		for k, used := range fixed {
			remaining[k] = capacity - used
			if remaining[k] < 0 {
				remaining[k] = 0
			}
		}
		// Exhaustively place or skip individual calls. This oracle shares no
		// graph/augmenting-path implementation with the capacity compiler.
		var assign func(int) int64
		assign = func(i int) int64 {
			if i == len(requests) {
				return 0
			}
			best := assign(i + 1)
			for _, option := range requests[i] {
				if remaining[option] > 0 {
					remaining[option]--
					value := 1 + assign(i+1)
					remaining[option]++
					if value > best {
						best = value
					}
				}
			}
			return best
		}
		want := assign(0)
		v := d.finish(capacity, fixed, monitoringCandidateWorkLimit)
		require.NotNil(t, v.AssignableRequestsPerDay, "sample %d", sample)
		require.Equal(t, want, *v.AssignableRequestsPerDay, "sample %d", sample)
		require.Equal(t, d.view.MinimumRequestsPerDay-want, *v.ShortfallRequestsPerDay)
	}
}

func TestMonitoringCandidateDemandInventoryBoundsAndExclusion(t *testing.T) {
	summary := &monitoringCoveragePoolScopeSummary{members: map[int64]monitoringCoverageNativeScope{1: {site: "s1", keys: []string{"k1"}, known: true}, 2: {site: "s2", keys: []string{"k2"}, known: true}}, sites: map[string]int{"s1": 1, "s2": 1}, keys: map[string]int{"k1": 1, "k2": 1}}
	choice := &monitoringCoverageChoice{summary: summary}
	var demand monitoringCandidateDemand
	for range 100 {
		demand.add(choice, 1, "", nil, false)
	}
	require.Len(t, demand.sites.cohorts, 1)
	require.Len(t, demand.keys.cohorts, 1)
	require.Equal(t, 2, demand.sites.scanned)
	require.Equal(t, 2, demand.keys.scanned)
	require.EqualValues(t, 100, demand.keys.view.MinimumRequestsPerDay)
	require.Zero(t, testing.AllocsPerRun(100, func() { demand.add(choice, 1, "", nil, false) }), "shared inventory must reuse the cohort without rebuilding its signature")
	var excluded monitoringCandidateDimension
	excluded.add(&monitoringCoverageChoice{summary, 1}, 2, false, false)
	require.Equal(t, []string{"k2"}, excluded.cohorts[0].options)
	v := excluded.finish(1, nil, monitoringCandidateWorkLimit)
	require.EqualValues(t, 1, *v.ShortfallRequestsPerDay)
	bounded := monitoringCandidateDimension{scanned: monitoringCandidateEdgeLimit}
	bounded.add(choice, 1, false, true)
	require.True(t, bounded.view.Bounded)
	require.EqualValues(t, 1, bounded.view.UnresolvedTargets)
	require.Empty(t, bounded.cohorts)
	v = demand.keys.finish(1, nil, 1)
	require.True(t, v.Bounded)
	require.Nil(t, v.AssignableRequestsPerDay)
	require.Nil(t, v.ShortfallRequestsPerDay, "unfinished max flow cannot prove a shortage")
	var zero monitoringCandidateDemand
	zero.add(nil, 0, "", nil, false)
	require.Zero(t, zero.keys.view.UnresolvedTargets)
	var opaque monitoringCandidateDemand
	unknown := &monitoringCoveragePoolScopeSummary{members: summary.members, sites: map[string]int{"s1": 1, "": 1}, keys: summary.keys, unknown: 1}
	opaque.add(&monitoringCoverageChoice{summary: unknown}, 10, "", nil, false)
	require.Empty(t, opaque.sites.cohorts)
	require.Empty(t, opaque.keys.cohorts)
	require.EqualValues(t, 1, opaque.keys.view.UnresolvedTargets)
}

func TestMonitoringCandidateGraderAndMultiCredentialRelaxation(t *testing.T) {
	now := time.Now()
	for _, kind := range []string{"llm", "jev"} {
		t.Run(kind, func(t *testing.T) {
			plan := coveragePlan(now, false, "* * * * *", 0, 3, kind)
			plan.Plan.AccountID = 99
			if kind == "llm" {
				plan.Plan.PelicanConfig.Quality.Judge.GroupID, plan.Plan.PelicanConfig.Quality.Judge.ModelID = 8, "judge-model"
				pool := &MonitoringProbeCoveragePool{ID: 8, Complete: true}
				for i := range 2 {
					a := coverageAccounts(1)[0].Account
					a.ID = int64(i + 1)
					a.Credentials["base_url"], a.Credentials["api_key"] = fmt.Sprintf("https://choice-%d.invalid/v1", i), fmt.Sprintf("choice-private-%d", i)
					pool.Accounts = append(pool.Accounts, a)
				}
				plan.JudgeGroup = pool
			} else {
				stored := ContentModerationConfig{Enabled: true, Mode: ContentModerationModeObserve, TypeSafe: &ContentModerationEngineConfig{BaseURL: "https://choice-0.invalid/v1", APIKeys: []string{"choice-private-0", "choice-private-1"}, APIKeyBaseURLs: map[string]string{scopedModerationKeyHash("choice-private-1", ContentModerationEngineTypeSafe): "https://choice-1.invalid/v1"}}}
				raw, err := json.Marshal(stored)
				require.NoError(t, err)
				var reason string
				plan.JevConfig, reason = ParseQualityJevConfig(string(raw), true)
				require.Empty(t, reason)
				require.NotNil(t, plan.JevConfig)
			}
			policy := DefaultMonitoringProbeBudgetSettings()
			policy.Enabled, policy.RequestsPerDay, policy.RequestsPerMinute, policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute, policy.RecoveryReservePercent = true, 100000, 100, 1, 1, 0
			view := CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
			require.Contains(t, view.BlockingReasons, "candidate_site_capacity")
			require.Contains(t, view.BlockingReasons, "candidate_key_capacity")
			require.EqualValues(t, 1440, *view.CandidateCapacity.SharedKeys.ShortfallRequestsPerDay)
			require.EqualValues(t, 8640, view.MinimumTotalRequestsPerDay, "answer and independent grader are each counted once")
		})
	}
	// Multi-auth requests consume every header's credential at runtime. This
	// optimistic one-key relaxation is not exact multi-auth feasibility.
	summary := &monitoringCoveragePoolScopeSummary{members: map[int64]monitoringCoverageNativeScope{1: {keys: []string{"a", "b"}, known: true}, 2: {keys: []string{"c", "d"}, known: true}}, keys: map[string]int{"a": 1, "b": 1, "c": 1, "d": 1}}
	var relaxed monitoringCandidateDimension
	relaxed.add(&monitoringCoverageChoice{summary: summary}, 4, false, false)
	v := relaxed.finish(1, nil, monitoringCandidateWorkLimit)
	require.Zero(t, *v.ShortfallRequestsPerDay)
}
