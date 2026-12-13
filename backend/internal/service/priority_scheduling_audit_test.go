package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Wei-Shaw/sub2api/internal/pkg/upstreamstats"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPriorityHistorySurvivesCandidateChurn(t *testing.T) {
	c := DefaultPrioritySchedulingConfig()
	r := &priorityReaderStub{signal: map[int64]PrioritySchedulingSignal{1: withAccountPerformanceFixture(PrioritySchedulingSignal{Samples: 9}), 2: withAccountPerformanceFixture(PrioritySchedulingSignal{Samples: 6})}}
	g := priorityGateway(c, r)
	req := OpenAIAccountScheduleRequest{RequestedModel: "test"}
	pool := []openAIAccountCandidateScore{priorityCandidate(1, .1, 0), priorityCandidate(2, .1, 0)}
	require.Eventually(t, func() bool { _, ready := g.prioritySignals(req, c, pool); return ready }, time.Second, time.Millisecond)
	signals, ready := g.prioritySignals(req, c, pool[:1])
	require.True(t, ready, "removing a candidate must not discard another account's history")
	require.Equal(t, 9, signals[1].Samples)
	pool = append(pool, priorityCandidate(3, .1, 0))
	signals, _ = g.prioritySignals(req, c, pool)
	require.Equal(t, 9, signals[1].Samples, "new accounts cannot erase known peers")
}

func TestPriorityHistoryRefreshFailureRetainsRecentEvidence(t *testing.T) {
	c := DefaultPrioritySchedulingConfig()
	r := &priorityReaderStub{signal: map[int64]PrioritySchedulingSignal{1: withAccountPerformanceFixture(PrioritySchedulingSignal{Samples: 9})}}
	g := priorityGateway(c, r)
	req := OpenAIAccountScheduleRequest{RequestedModel: "test"}
	pool := []openAIAccountCandidateScore{priorityCandidate(1, .1, 0)}
	require.Eventually(t, func() bool { _, ready := g.prioritySignals(req, c, pool); return ready }, time.Second, time.Millisecond)
	r.mu.Lock()
	r.err = errors.New("offline")
	r.mu.Unlock()
	g.priorityScheduling.mu.Lock()
	for _, e := range g.priorityScheduling.entries {
		e.expires = time.Now().Add(-time.Second)
	}
	g.priorityScheduling.mu.Unlock()
	g.prioritySignals(req, c, pool)
	require.Eventually(t, func() bool {
		g.priorityScheduling.mu.Lock()
		defer g.priorityScheduling.mu.Unlock()
		return g.priorityScheduling.active == 0
	}, time.Second, time.Millisecond)
	signals, ready := g.prioritySignals(req, c, pool)
	require.True(t, ready)
	require.Equal(t, 9, signals[1].Samples)
}

func TestPrioritySnapshotUsesSharedPerformanceWithoutMovingSelectionTime(t *testing.T) {
	c := DefaultPrioritySchedulingConfig()
	c.Enabled = true
	signal := withAccountPerformanceFixture(PrioritySchedulingSignal{Samples: 9, P90TTFTMs: 100, QualitySamples: 9, QualityPassed: 9})
	percent := 25.0
	signal.Performance.UpstreamError = upstreamstats.Evidence{Source: "process_local_http_responses", Total: 4, Failures: 1, Percent: &percent}
	signal.Performance.WindowEnd = time.Now()
	signal.Performance.WindowStart = signal.Performance.WindowEnd.Add(-time.Hour)
	r := &priorityReaderStub{signal: map[int64]PrioritySchedulingSignal{1: signal}}
	g := priorityGateway(c, r)
	scheduler := &defaultOpenAIAccountScheduler{service: g}
	req := OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, RequestedModel: "test", UseUpstreamTokenCost: true}
	plan := openAIAccountLoadPlan{candidates: []openAIAccountCandidateScore{priorityCandidate(1, .1, 0)}, topK: 1}
	require.Eventually(t, func() bool { return g.priorityHistory(req, c, plan.candidates).ready() }, time.Second, time.Millisecond)
	scheduler.applyPriorityScheduling(req, &plan)
	first := g.PrioritySchedulingSnapshot()
	require.NotNil(t, first)
	require.Equal(t, int64(3), first.Candidates[0].Successes)
	require.Equal(t, int64(1), first.Candidates[0].Failures)
	require.Equal(t, 60, first.Candidates[0].WindowMinutes)
	last := g.PrioritySchedulingSnapshot()
	require.Equal(t, first.At, last.At)
	require.Equal(t, first.Candidates[0].Performance, last.Candidates[0].Performance)
}

func TestPrioritySnapshotRefreshesWithoutAnotherSelection(t *testing.T) {
	c := DefaultPrioritySchedulingConfig()
	c.Enabled = true
	r := &priorityReaderStub{signal: map[int64]PrioritySchedulingSignal{1: withAccountPerformanceFixture(PrioritySchedulingSignal{Samples: 9, P90TTFTMs: 100, QualitySamples: 9, QualityPassed: 9})}}
	g := priorityGateway(c, r)
	scheduler := &defaultOpenAIAccountScheduler{service: g}
	req := OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, RequestedModel: "test", UseUpstreamTokenCost: true}
	plan := openAIAccountLoadPlan{candidates: []openAIAccountCandidateScore{priorityCandidate(1, .1, 0)}, topK: 1}
	scheduler.applyPriorityScheduling(req, &plan)
	first := g.PrioritySchedulingSnapshot()
	require.Eventually(t, func() bool { return g.PrioritySchedulingSnapshot().HistoryReady }, time.Second, time.Millisecond)
	last := g.PrioritySchedulingSnapshot()
	require.Equal(t, first.At, last.At, "refresh must not invent a newer selection/load observation")
	require.Equal(t, 9, last.Candidates[0].Samples)
}

func TestPriorityExplorationCanFinishPartialEvidence(t *testing.T) {
	c := DefaultPrioritySchedulingConfig()
	c.Enabled = true
	r := &priorityReaderStub{signal: map[int64]PrioritySchedulingSignal{1: withAccountPerformanceFixture(PrioritySchedulingSignal{Samples: 6, P90TTFTMs: 100, ProfitSamples: 2, QualitySamples: 6, QualityPassed: 6})}}
	g := priorityGateway(c, r)
	scheduler := &defaultOpenAIAccountScheduler{service: g}
	req := OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, RequestedModel: "test", UseUpstreamTokenCost: true}
	pool := []openAIAccountCandidateScore{priorityCandidate(1, .1, 0)}
	pool[0].account.Type = AccountTypeOAuth
	require.Eventually(t, func() bool { _, ready := g.prioritySignals(req, c, pool); return ready }, time.Second, time.Millisecond)
	plan := openAIAccountLoadPlan{candidates: pool, topK: 1}
	scheduler.applyPriorityScheduling(req, &plan)
	require.True(t, plan.candidates[0].priorityExploration, "one sufficient metric cannot strand the remaining metric")
}

func TestPriorityUnknownLoadDoesNotPanic(t *testing.T) {
	c := DefaultPrioritySchedulingConfig()
	item := priorityCandidate(1, .1, 0)
	item.loadInfo = nil
	item.loadKnown = false
	require.NotPanics(t, func() {
		score := scorePriorityCandidate(c, item, PrioritySchedulingSignal{}, time.Now())
		require.Nil(t, score.LoadPercent)
	})
}

func TestPriorityHistoryScopeIsolationAndExpiry(t *testing.T) {
	c := DefaultPrioritySchedulingConfig()
	r := &priorityReaderStub{signal: map[int64]PrioritySchedulingSignal{1: withAccountPerformanceFixture(PrioritySchedulingSignal{Samples: 9})}}
	g := priorityGateway(c, r)
	id := int64(11)
	req := OpenAIAccountScheduleRequest{RequestedModel: "test", GroupID: &id}
	pool := []openAIAccountCandidateScore{priorityCandidate(1, .1, 0)}
	require.Eventually(t, func() bool { _, ready := g.prioritySignals(req, c, pool); return ready }, time.Second, time.Millisecond)
	for _, other := range []OpenAIAccountScheduleRequest{{RequestedModel: "other", GroupID: &id}, {RequestedModel: "test"}} {
		h := g.priorityHistory(other, c, pool)
		require.Empty(t, h.signals, "models and groups must never share evidence")
	}
	g.priorityScheduling.mu.Lock()
	entry := g.priorityScheduling.entries[priorityHistoryKey(req, c)]
	entry.observed = time.Now().Add(-90 * time.Second)
	entry.expires = time.Now().Add(time.Minute)
	g.priorityScheduling.mu.Unlock()
	h := g.priorityHistory(req, c, pool)
	require.Equal(t, "stale", h.status)
	require.True(t, h.ready())
	require.Equal(t, 9, h.signals[1].Samples)
	g.priorityScheduling.mu.Lock()
	entry.observed = time.Now().Add(-3 * time.Minute)
	g.priorityScheduling.mu.Unlock()
	h = g.priorityHistory(req, c, pool)
	require.False(t, h.ready())
	require.Empty(t, h.signals, "expired risks and profits must not live forever")
}

func TestPrioritySnapshotOwnsScoringInputsAndOutput(t *testing.T) {
	c := DefaultPrioritySchedulingConfig()
	c.Enabled = true
	r := &priorityReaderStub{signal: map[int64]PrioritySchedulingSignal{1: withAccountPerformanceFixture(PrioritySchedulingSignal{Samples: 9, P90TTFTMs: 100})}}
	g := priorityGateway(c, r)
	scheduler := &defaultOpenAIAccountScheduler{service: g}
	id := int64(11)
	req := OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, RequestedModel: "test", GroupID: &id, UseUpstreamTokenCost: true}
	pool := []openAIAccountCandidateScore{priorityCandidate(1, .1, 0)}
	require.Eventually(t, func() bool { _, ready := g.prioritySignals(req, c, pool); return ready }, time.Second, time.Millisecond)
	plan := openAIAccountLoadPlan{candidates: pool, topK: 1}
	scheduler.applyPriorityScheduling(req, &plan)
	first := g.PrioritySchedulingSnapshot()
	id = 12
	pool[0].account.Extra[AccountCostMultiplierExtraKey] = .9
	pool[0].loadInfo.CurrentConcurrency = 10
	first.Candidates[0].Reasons = append(first.Candidates[0].Reasons, "mutated")
	*first.GroupID = 99
	next := g.PrioritySchedulingSnapshot()
	require.Equal(t, int64(11), *next.GroupID)
	require.Equal(t, .1, *next.Candidates[0].Rate)
	require.Zero(t, *next.Candidates[0].LoadPercent)
	require.NotContains(t, next.Candidates[0].Reasons, "mutated")
}

func TestPriorityHistoryBoundsAccountUnionAndScopes(t *testing.T) {
	c := DefaultPrioritySchedulingConfig()
	g := priorityGateway(c, &priorityReaderStub{})
	req := OpenAIAccountScheduleRequest{RequestedModel: "bounded"}
	pool := make([]openAIAccountCandidateScore, priorityHistoryMaxAccounts)
	for i := range pool {
		pool[i] = priorityCandidate(int64(i+1), .1, 0)
	}
	require.Eventually(t, func() bool { _, ready := g.prioritySignals(req, c, pool); return ready }, time.Second, time.Millisecond)
	for i := range pool {
		pool[i] = priorityCandidate(int64(i+1+priorityHistoryMaxAccounts), .1, 0)
	}
	g.prioritySignals(req, c, pool)
	g.priorityScheduling.mu.Lock()
	require.LessOrEqual(t, len(g.priorityScheduling.entries[priorityHistoryKey(req, c)].accounts), priorityHistoryMaxAccounts)
	g.priorityScheduling.mu.Unlock()
	for i := 0; i < 80; i++ {
		id := int64(i)
		req.GroupID = &id
		g.prioritySignals(req, c, pool[:1])
	}
	g.priorityScheduling.mu.Lock()
	defer g.priorityScheduling.mu.Unlock()
	require.LessOrEqual(t, len(g.priorityScheduling.entries), priorityHistoryMaxScopes)
	require.LessOrEqual(t, g.priorityScheduling.active, 2)
}

func TestPriorityStickyDoesNotEscapeToKnownRisk(t *testing.T) {
	c := DefaultPrioritySchedulingConfig()
	c.Enabled = true
	r := &priorityReaderStub{signal: map[int64]PrioritySchedulingSignal{2: withAccountPerformanceFixture(PrioritySchedulingSignal{QualityPassed: 0, QualitySamples: 10})}}
	g := priorityGateway(c, r)
	accounts := []Account{{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 30, GroupIDs: []int64{11, 12, 13}}, {ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 30, GroupIDs: []int64{11}}}
	g.accountRepo = schedulerTestOpenAIAccountRepo{accounts: accounts}
	g.concurrencyService = NewConcurrencyService(schedulerTestConcurrencyCache{loadMap: map[int64]*AccountLoadInfo{1: {AccountID: 1, CurrentConcurrency: 20}, 2: {AccountID: 2}}})
	id := int64(11)
	req := OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, RequestedModel: "gpt-6-astra", GroupID: &id, UseUpstreamTokenCost: true}
	pool := []openAIAccountCandidateScore{{account: &accounts[0]}, {account: &accounts[1]}}
	require.Eventually(t, func() bool { _, ready := g.prioritySignals(req, c, pool); return ready }, time.Second, time.Millisecond)
	scheduler := &defaultOpenAIAccountScheduler{service: g}
	require.False(t, scheduler.shouldRebalancePrioritySticky(context.Background(), req, &accounts[0]))
	g.priorityScheduling.mu.Lock()
	g.priorityScheduling.entries[priorityHistoryKey(req, c)].signals[2] = withAccountPerformanceFixture(PrioritySchedulingSignal{QualityPassed: 10, QualitySamples: 10})
	g.priorityScheduling.mu.Unlock()
	require.True(t, scheduler.shouldRebalancePrioritySticky(context.Background(), req, &accounts[0]), "the same compatible idle peer may attract traffic once its known risk is gone")
}

func TestPrioritySelectionWeightRejectsNonFiniteQuota(t *testing.T) {
	item := priorityCandidate(1, .1, 0)
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		weight := prioritySelectionWeightWithQuota(item, value)
		require.False(t, math.IsNaN(weight) || math.IsInf(weight, 0))
		require.Greater(t, weight, 0.0)
	}
}

type priorityBlockingReader struct {
	UsageLogRepository
	entered chan PrioritySchedulingQuery
	release chan struct{}
}

func (r *priorityBlockingReader) ReadPrioritySchedulingSignals(ctx context.Context, q PrioritySchedulingQuery) (map[int64]PrioritySchedulingSignal, error) {
	select {
	case r.entered <- q:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-r.release:
		return map[int64]PrioritySchedulingSignal{}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func TestPriorityHistoryWorkersAreBoundedAndDoNotBlockRequests(t *testing.T) {
	c := DefaultPrioritySchedulingConfig()
	reader := &priorityBlockingReader{entered: make(chan PrioritySchedulingQuery, 10), release: make(chan struct{})}
	defer close(reader.release)
	g := &OpenAIGatewayService{usageLogRepo: reader}
	pool := []openAIAccountCandidateScore{priorityCandidate(1, .1, 0)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := int64(1); i <= 40; i++ {
			id := i
			g.priorityHistory(OpenAIAccountScheduleRequest{RequestedModel: "test", GroupID: &id}, c, pool)
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("request waited on history SQL")
	}
	for i := 0; i < 2; i++ {
		select {
		case <-reader.entered:
		case <-time.After(time.Second):
			t.Fatal("worker did not start")
		}
	}
	select {
	case <-reader.entered:
		t.Fatal("more than two simultaneous refresh workers")
	default:
	}
	g.priorityScheduling.mu.Lock()
	defer g.priorityScheduling.mu.Unlock()
	require.Equal(t, 2, g.priorityScheduling.active)
	require.LessOrEqual(t, len(g.priorityScheduling.entries), priorityHistoryMaxScopes)
}

func BenchmarkPriorityHistoryWarm(b *testing.B) {
	c := DefaultPrioritySchedulingConfig()
	g := priorityGateway(c, &priorityReaderStub{})
	req := OpenAIAccountScheduleRequest{RequestedModel: "benchmark"}
	pool := make([]openAIAccountCandidateScore, 100)
	signals := make(map[int64]PrioritySchedulingSignal, 100)
	accounts := make(map[int64]time.Time, 100)
	routes := make(map[int64]priorityObservationRoute, 100)
	for i := range pool {
		id := int64(i + 1)
		pool[i] = priorityCandidate(id, .1, 0)
		signals[id] = withAccountPerformanceFixture(PrioritySchedulingSignal{Samples: 10})
		accounts[id] = time.Now()
		routes[id] = priorityCandidateObservationRoute(pool[i])
	}
	g.priorityScheduling.entries = map[string]*prioritySignalEntry{priorityHistoryKey(req, c): {signals: signals, accounts: accounts, routes: routes, observed: time.Now(), expires: time.Now().Add(time.Hour)}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		g.priorityHistory(req, c, pool)
	}
}

func TestPriorityBreakEvenRoundingIsNotLoss(t *testing.T) {
	c := DefaultPrioritySchedulingConfig()
	item := priorityCandidate(1, .1, 0)
	signal := withAccountPerformanceFixture(PrioritySchedulingSignal{ProfitSamples: 10, Revenue: .3, BaseCost: 3})
	score := scorePriorityCandidate(c, item, signal, time.Now())
	require.NotNil(t, score.Profit)
	require.Zero(t, *score.Profit)
	require.NotContains(t, score.Reasons, "historical_loss")
	signal.Revenue = .299999
	score = scorePriorityCandidate(c, item, signal, time.Now())
	require.Less(t, *score.Profit, 0.0)
	require.Contains(t, score.Reasons, "historical_loss", "real small losses must remain visible")
}

func TestPrioritySelectionObservationFollowsWeightedNativeOrder(t *testing.T) {
	cfg := DefaultPrioritySchedulingConfig()
	cfg.Enabled = true
	g := priorityGateway(cfg, &priorityReaderStub{})
	scheduler := &defaultOpenAIAccountScheduler{service: g}
	group := int64(7)
	seen := map[int64]bool{}
	for i := 0; i < 32; i++ {
		pool := []openAIAccountCandidateScore{priorityCandidate(11, .1, 0), priorityCandidate(12, .1, 0), priorityCandidate(13, .1, 0)}
		for j := range pool {
			pool[j].score = 450
			pool[j].account.Credentials = map[string]any{"api_key": "hidden-observation-key"}
		}
		pool[2].priorityUnhealthy = true
		req := OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, GroupID: &group, RequestedModel: "wire-model", HistoryModel: "public-model", SessionHash: fmt.Sprint(i), UseUpstreamTokenCost: true}
		order := buildPrioritySelectionOrder(pool, req)
		seen[order[0].account.ID] = true
		at := time.Now()
		scheduler.recordPrioritySnapshot(req, cfg, order, at)
		snapshot := g.PrioritySchedulingSnapshot()
		observation := snapshot.SelectionObservation
		require.NotNil(t, observation)
		require.Equal(t, at, observation.ObservedAt)
		require.Equal(t, snapshot.At, observation.ObservedAt)
		require.Equal(t, "public-model", snapshot.Model)
		require.Equal(t, group, *snapshot.GroupID)
		require.False(t, observation.Dispatchable)
		require.Equal(t, 3, observation.TotalCandidates)
		require.False(t, observation.Truncated)
		for j, row := range observation.Candidates {
			require.Equal(t, order[j].account.ID, row.AccountID)
			require.Equal(t, j+1, row.Rank)
		}
		require.Equal(t, "primary_candidate", observation.Candidates[0].Role)
		require.Equal(t, "standby_candidate", observation.Candidates[1].Role)
		require.Equal(t, "limited_candidate", observation.Candidates[2].Role)
		wire, err := json.Marshal(snapshot)
		require.NoError(t, err)
		require.NotContains(t, string(wire), "hidden-observation-key")
		require.NotContains(t, string(wire), "session_hash")
	}
	require.Len(t, seen, 2, "the observation must follow both outcomes of the existing weighted race, not account-ID sorting")
}

func TestPrioritySelectionObservationBoundsEmptyAndInvalidInputs(t *testing.T) {
	cfg := DefaultPrioritySchedulingConfig()
	g := priorityGateway(cfg, &priorityReaderStub{})
	scheduler := &defaultOpenAIAccountScheduler{service: g}
	req := OpenAIAccountScheduleRequest{RequestedModel: "fixture"}
	for _, count := range []int{0, 1, 100, 101, 1001} {
		pool := make([]openAIAccountCandidateScore, count)
		for i := range pool {
			pool[i] = priorityCandidate(int64(5000-i), .1, 0)
			pool[i].score = 450
		}
		scheduler.recordPrioritySnapshot(req, cfg, pool, time.Now())
		o := g.PrioritySchedulingSnapshot().SelectionObservation
		require.NotNil(t, o)
		require.Equal(t, count, o.TotalCandidates)
		require.Equal(t, count > 100, o.Truncated)
		require.Len(t, o.Candidates, min(count, 100))
		require.NotNil(t, o.Candidates)
		if count > 0 {
			require.EqualValues(t, 5000, o.Candidates[0].AccountID)
			require.Equal(t, "primary_candidate", o.Candidates[0].Role)
			require.Equal(t, min(count, 100), o.Candidates[len(o.Candidates)-1].Rank)
		}
	}
	original := g.PrioritySchedulingSnapshot().SelectionObservation
	for _, bad := range [][]openAIAccountCandidateScore{{{}}, {priorityCandidate(0, .1, 0)}, {priorityCandidate(1, .1, 0), priorityCandidate(1, .1, 0)}} {
		require.NotPanics(t, func() { scheduler.recordPrioritySnapshot(req, cfg, bad, time.Now()) })
		require.Equal(t, original, g.PrioritySchedulingSnapshot().SelectionObservation, "invalid native identities cannot overwrite the last real observation")
	}
	for _, at := range []time.Time{{}, time.Now().Add(time.Hour)} {
		scheduler.recordPrioritySnapshot(req, cfg, nil, at)
		require.Equal(t, original, g.PrioritySchedulingSnapshot().SelectionObservation)
	}
}

func TestPrioritySelectionObservationOwnsHistoricalFactThroughRefresh(t *testing.T) {
	cfg := DefaultPrioritySchedulingConfig()
	cfg.Enabled = true
	reader := &priorityReaderStub{signal: map[int64]PrioritySchedulingSignal{1: withAccountPerformanceFixture(PrioritySchedulingSignal{Samples: 9, P90TTFTMs: 100, QualitySamples: 9, QualityPassed: 9})}}
	g := priorityGateway(cfg, reader)
	scheduler := &defaultOpenAIAccountScheduler{service: g}
	req := OpenAIAccountScheduleRequest{RequestedModel: "fixture"}
	pool := []openAIAccountCandidateScore{priorityCandidate(1, .1, 0)}
	require.Eventually(t, func() bool { return g.priorityHistory(req, cfg, pool).ready() }, time.Second, time.Millisecond)
	at := time.Now().Add(-time.Hour)
	scheduler.recordPrioritySnapshot(req, cfg, pool, at)
	first := g.PrioritySchedulingSnapshot()
	frozen := *first.SelectionObservation
	frozen.Candidates = append([]PrioritySelectionCandidate(nil), frozen.Candidates...)
	first.SelectionObservation.Candidates[0].Role = "forged"
	first.SelectionObservation.Dispatchable = true
	pool[0].account.Name = "mutated"
	require.Equal(t, &frozen, g.PrioritySchedulingSnapshot().SelectionObservation)
	reader.mu.Lock()
	reader.signal[1] = withAccountPerformanceFixture(PrioritySchedulingSignal{Samples: 9, P90TTFTMs: 30000, QualitySamples: 9, QualityPassed: 9})
	reader.mu.Unlock()
	result, err := g.RecomputePriorityScheduling(t.Context())
	require.NoError(t, err)
	require.Equal(t, &frozen, result.Before.SelectionObservation)
	require.Equal(t, &frozen, result.After.SelectionObservation)
	require.Equal(t, at, result.After.At)
	require.Contains(t, result.After.Candidates[0].Reasons, "latency_above_target", "new diagnostic scores must not relabel the old attempt")
	analysis, err := ReadPriorityAnalysis(t.Context(), &analysisAccounts{accounts: []Account{{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}}}, &analysisHistory{}, cfg, PriorityAnalysisQuery{Model: "fixture", Minutes: 60})
	require.NoError(t, err)
	require.Nil(t, analysis.Snapshot.SelectionObservation)
	old := newPrioritySnapshotInput(req, cfg, pool, time.Now())
	require.Nil(t, g.prioritySchedulingSnapshot(old).SelectionObservation, "legacy scoring inputs do not fabricate native observations")
}

func TestPrioritySelectionObservationConcurrentAndRestrictedPools(t *testing.T) {
	cfg := DefaultPrioritySchedulingConfig()
	g := priorityGateway(cfg, &priorityReaderStub{})
	scheduler := &defaultOpenAIAccountScheduler{service: g}
	base := time.Now().Add(-time.Hour)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req := OpenAIAccountScheduleRequest{RequestedModel: fmt.Sprintf("model-%d", i)}
			pool := []openAIAccountCandidateScore{priorityCandidate(int64(i+1), .1, 0)}
			scheduler.recordPrioritySnapshot(req, cfg, pool, base.Add(time.Duration(i)*time.Second))
		}(i)
	}
	wg.Wait()
	snapshot := g.PrioritySchedulingSnapshot()
	require.Equal(t, "model-31", snapshot.Model)
	require.EqualValues(t, 32, snapshot.SelectionObservation.Candidates[0].AccountID)
	require.Equal(t, base.Add(31*time.Second), snapshot.SelectionObservation.ObservedAt)
	pool := []openAIAccountCandidateScore{priorityCandidate(1, .1, 0), priorityCandidate(2, .1, 0), priorityCandidate(3, .1, 0)}
	pool[0].priorityUnhealthy = true
	pool[1].priorityLatencyPenalty = true
	pool[2].priorityLatencyRecovery = true
	scheduler.recordPrioritySnapshot(OpenAIAccountScheduleRequest{RequestedModel: "all-limited"}, cfg, pool, time.Now())
	for _, row := range g.PrioritySchedulingSnapshot().SelectionObservation.Candidates {
		require.Equal(t, "limited_candidate", row.Role)
	}
	scheduler.recordPrioritySnapshot(OpenAIAccountScheduleRequest{RequestedModel: "empty"}, cfg, nil, time.Now())
	require.Empty(t, g.PrioritySchedulingSnapshot().SelectionObservation.Candidates)
}
