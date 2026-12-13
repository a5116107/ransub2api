package service

import (
	"context"
	"encoding/hex"
	"fmt"
	"math"
	"reflect"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const UpstreamCacheQuestionKind = "upstream_cache"

// Current observation metadata, never a supplier TTL or supply admission.
type UpstreamCacheProbeValidity struct {
	Version     int                              `json:"version"`
	State       string                           `json:"state,omitempty"`
	Reason      string                           `json:"reason,omitempty"`
	ValidUntil  *time.Time                       `json:"valid_until,omitempty"`
	EvaluatedAt time.Time                        `json:"evaluated_at"`
	Route       *QualityMeasurementRouteValidity `json:"route"`
}

func upstreamCacheProbeMeasurementHash(result *ScheduledTestResult) string {
	return qualityMeasurementHash([]any{"upstream-cache-route-v1", result.PelicanConfig.ModelID, result.PelicanConfig.CacheProbe, result.PelicanConfig.CacheProbeResult,
		qualityMeasurementSQLTime(result.StartedAt).UTC(), qualityMeasurementSQLTime(result.FinishedAt).UTC()})
}

func (e *QualityRouteEvidence) matchesCacheProbeResult(result *ScheduledTestResult) bool {
	run := result.PelicanConfig.CacheProbeResult
	fingerprint, err := hex.DecodeString(e.Fingerprint)
	if run == nil || result.StartedAt.IsZero() || run.Version != 1 || run.Status != "completed" || result.Status != "success" || run.RouteContinuity != "same_configured_route" ||
		run.Settings.Validate() != nil || run.AccountID != e.AccountID || run.Settings.Model != result.PelicanConfig.ModelID ||
		run.PlannedWarmRounds < 1 || len(run.Rounds) != run.PlannedWarmRounds+1 || run.ObservedWarmRounds != run.PlannedWarmRounds ||
		qualityMeasurementHash(result.PelicanConfig.CacheProbe) != qualityMeasurementHash(&run.Settings) ||
		run.FinishedAt == nil || run.StartedAt.IsZero() || run.FinishedAt.Before(run.StartedAt) ||
		qualityMeasurementSQLTime(run.StartedAt).Before(qualityMeasurementSQLTime(result.StartedAt)) || qualityMeasurementSQLTime(*run.FinishedAt).After(qualityMeasurementSQLTime(result.FinishedAt)) ||
		e.Version != QualityRouteEvidenceVersion || err != nil || len(fingerprint) != 32 || len(e.Fingerprint) != 64 || e.Fingerprint != strings.ToLower(e.Fingerprint) ||
		e.ConnectionID != "" || e.ConnectionRevision != 0 || e.FaultVersion != nil || e.FaultRound != "" {
		return false
	}
	for _, round := range run.Rounds {
		if round.Status != "completed" || round.Scope == nil || run.Rounds[0].Scope == nil || *round.Scope != *run.Rounds[0].Scope || round.Scope.Speed != run.Settings.Speed ||
			round.Scope.Capability != run.Settings.capability() || !upstreamCacheProbeScopeKnown(*round.Scope) || round.Scope.Protocol == "responses_ws_v2" && run.Settings.Version < 2 {
			return false
		}
	}
	return !e.ObservedAt.IsZero() && qualityMeasurementSQLTime(e.ObservedAt).Equal(qualityMeasurementSQLTime(*run.FinishedAt)) &&
		e.MeasurementHash == upstreamCacheProbeMeasurementHash(result)
}

func recordUpstreamCacheRoute(plan *ScheduledTestPlan, result *ScheduledTestResult) {
	result.QualityRouteEvidence, result.CacheProbeValidity = nil, nil
	run := result.PelicanConfig.CacheProbeResult
	if run == nil {
		return
	}
	run.RuleVersion, run.ValidForSeconds = nil, 0
	if plan != nil {
		if !isUpstreamCachePlan(plan.PelicanConfig) || result.PelicanConfig.ModelID != plan.ModelID || run.AccountID != plan.AccountID ||
			plan.PelicanConfig.CacheProbe == nil || !reflect.DeepEqual(plan.PelicanConfig.CacheProbe, result.PelicanConfig.CacheProbe) ||
			plan.PelicanConfig.CacheProbeEvidenceValidForSeconds != result.PelicanConfig.CacheProbeEvidenceValidForSeconds {
			return
		}
		seconds := plan.PelicanConfig.CacheProbeEvidenceValidForSeconds
		if seconds != 0 && (!validMeasurementEvidenceLifetime(seconds) || plan.UpdatedAt.IsZero()) {
			return
		}
		if !plan.UpdatedAt.IsZero() {
			revision := plan.UpdatedAt
			run.RuleVersion, run.ValidForSeconds = &revision, seconds
		}
	}
	if run.route != nil && run.FinishedAt != nil {
		evidence := *run.route
		evidence.MeasurementHash, evidence.ObservedAt = upstreamCacheProbeMeasurementHash(result), *run.FinishedAt
		if evidence.MatchesResult(result) {
			result.QualityRouteEvidence = &evidence
		}
	}
}

func isUpstreamCachePlan(cfg *PelicanTestConfig) bool {
	return cfg != nil && cfg.QuestionKind == UpstreamCacheQuestionKind
}

func validateUpstreamCachePlan(plan *ScheduledTestPlan) error {
	cfg := plan.PelicanConfig
	if !isUpstreamCachePlan(cfg) {
		if cfg.CacheProbe != nil || cfg.CacheProbeEvidenceValidForSeconds != 0 {
			return fmt.Errorf("cache probe settings require an upstream-cache plan")
		}
		return nil
	}
	if cfg.CacheProbe == nil || cfg.Quality != nil || cfg.Availability != nil || plan.AutoRecover || cfg.TestChannel == "bps" ||
		cfg.MessagesSpeed != "" ||
		cfg.ParallelCount != 1 || len(cfg.ModelIDs) != 0 || cfg.PromptMode != "" || cfg.ToolCallTokenBudget != 0 || cfg.ToolCallEvidenceValidForSeconds != 0 ||
		cfg.CacheProbeEvidenceValidForSeconds != 0 && !validMeasurementEvidenceLifetime(cfg.CacheProbeEvidenceValidForSeconds) {
		return fmt.Errorf("upstream-cache plans require one model, one sample and no quality, availability or recovery actions")
	}
	input := *cfg.CacheProbe
	if err := input.Validate(); err != nil {
		return err
	}
	if input.Model != plan.ModelID {
		return fmt.Errorf("cache probe model must match the scheduled model")
	}
	// The existing runner has a ten-minute deadline. Include all physical
	// calls, waits and its final authoritative account read, leaving one minute.
	maximum := time.Duration(len(input.IntervalsMS)+2) * time.Duration(input.TimeoutSeconds) * time.Second
	for _, interval := range input.IntervalsMS {
		maximum += time.Duration(interval) * time.Millisecond
	}
	if maximum > 9*time.Minute {
		return fmt.Errorf("cache probe worst-case duration must not exceed nine minutes")
	}
	input.IntervalsMS = append([]int(nil), input.IntervalsMS...)
	cfg.CacheProbe = &input
	cfg.Prompt, cfg.ActualPrompt, cfg.ReasoningEffort = "", "", input.ReasoningEffort
	return nil
}

func (s *AccountTestService) runUpstreamCacheBackground(ctx context.Context, accountID int64, model string, cfg *PelicanTestConfig) (*ScheduledTestResult, error) {
	started := time.Now().UTC()
	snapshot := *cfg
	snapshot.ModelID, snapshot.ActualPrompt, snapshot.CacheProbeResult = model, "", nil
	result := &ScheduledTestResult{Status: "failed", StartedAt: started, PelicanConfig: &snapshot}
	if err := validateUpstreamCachePlan(&ScheduledTestPlan{AccountID: accountID, ModelID: model, PelicanConfig: &snapshot}); err != nil {
		result.ErrorMessage = "cache_probe_configuration_invalid"
	} else {
		ctx, cancel := context.WithTimeout(ctx, 9*time.Minute)
		defer cancel()
		run, err := s.RunUpstreamCacheProbe(ctx, accountID, *snapshot.CacheProbe, nil)
		if run == nil {
			// No paid call or healthy result is inferred from a local setup
			// failure. Keep a structured, neutral record for the next review.
			run = newUpstreamCacheProbeRun(accountID, *snapshot.CacheProbe, started)
			finished := time.Now().UTC()
			run.FinishedAt, run.Status, run.Verdict, run.Reason = &finished, "stopped", "insufficient", "account_unavailable"
			if ctx.Err() != nil {
				run.Reason = "canceled"
			} else if denial := monitoringProbeDeferral(err, finished); denial != nil {
				run.Status, run.Reason, run.BudgetDeferral = "deferred", "budget_deferred", denial
			} else if infraerrors.Reason(err) == "UPSTREAM_CACHE_PROBE_UNSUPPORTED" || infraerrors.Reason(err) == "INVALID_UPSTREAM_CACHE_PROBE_OPTIONS" {
				run.Status, run.Reason = "deferred", "unsupported_route"
			}
		}
		snapshot.CacheProbeResult = run
		result.ErrorMessage = run.Reason
		result.BudgetDeferral = run.BudgetDeferral
		result.monitoringBudgetAdmitted = run.monitoringBudgetAdmitted
		switch run.Status {
		case "completed":
			// Completion means a measurement, including a measured miss. It
			// is not high-cache eligibility, quality or account recovery.
			result.Status, result.ErrorMessage = "success", ""
		case "deferred":
			result.Status = "skipped"
		}
	}
	finished := time.Now().UTC()
	result.FinishedAt, result.LatencyMs = finished, finished.Sub(started).Milliseconds()
	recordUpstreamCacheRoute(nil, result)
	snapshot.AvailabilityResult = &AvailabilityProbeResult{Version: 1, Status: "inconclusive", Reason: "cache_probe_not_availability", StartedAt: started, FinishedAt: finished}
	return result, nil
}

// The private route/hash is assessed by the repository before this public
// observation can be current. A warm measurement never extends the window
// beyond the cold attempt that established the comparison's starting point.
func AssessUpstreamCacheProbeValidity(result *ScheduledTestResult, revision time.Time, enabled bool, at time.Time, route *QualityMeasurementRouteValidity) *UpstreamCacheProbeValidity {
	out := &UpstreamCacheProbeValidity{Version: 2, State: "unknown", Reason: "measurement_unconfirmed", EvaluatedAt: at, Route: route}
	if result == nil || !isUpstreamCachePlan(result.PelicanConfig) || result.PelicanConfig.CacheProbeResult == nil {
		return out
	}
	cfg, run := result.PelicanConfig, result.PelicanConfig.CacheProbeResult
	if !enabled {
		out.Reason = "rule_paused"
		return out
	}
	if cfg.CacheProbeEvidenceValidForSeconds == 0 {
		out.Reason = "historical_only"
		return out
	}
	if run.RuleVersion == nil || !qualityMeasurementSQLTime(*run.RuleVersion).Equal(qualityMeasurementSQLTime(revision)) {
		out.Reason = "rule_changed"
		return out
	}
	if route == nil || route.Status != "matching" || route.Reason != "route_matches" {
		out.Reason = "route_unconfirmed"
		if route != nil && (route.Reason == "route_changed" || route.Reason == "account_unavailable") {
			out.Reason = route.Reason
		}
		return out
	}
	if !validMeasurementEvidenceLifetime(cfg.CacheProbeEvidenceValidForSeconds) || run.ValidForSeconds != cfg.CacheProbeEvidenceValidForSeconds ||
		cfg.CacheProbe == nil || !reflect.DeepEqual(*cfg.CacheProbe, run.Settings) || run.Settings.Validate() != nil || cfg.ModelID != run.Settings.Model ||
		result.Status != "success" || run.Status != "completed" || run.FinishedAt == nil || run.BudgetDeferral != nil || result.BudgetDeferral != nil ||
		run.Source != "synthetic_upstream_reported_usage" || run.RouteContinuity != "same_configured_route" || run.ValidUntil != nil ||
		run.AccountID <= 0 || run.PlannedWarmRounds < 1 || run.PlannedWarmRounds != len(run.Settings.IntervalsMS) || run.ObservedWarmRounds != run.PlannedWarmRounds || len(run.Rounds) != run.PlannedWarmRounds+1 ||
		result.StartedAt.IsZero() || result.FinishedAt.Before(result.StartedAt) || qualityMeasurementSQLTime(run.StartedAt).Before(qualityMeasurementSQLTime(result.StartedAt)) || run.FinishedAt.Before(run.StartedAt) || qualityMeasurementSQLTime(*run.FinishedAt).After(qualityMeasurementSQLTime(result.FinishedAt)) || at.Before(result.FinishedAt) {
		return out
	}
	var inputs, reads int64
	hits := 0
	for i, round := range run.Rounds {
		cache, physical := round.Cache, round.Physical
		if round.Status != "completed" || round.Index != i+1 || round.Scope == nil || run.Rounds[0].Scope == nil || *round.Scope != *run.Rounds[0].Scope || round.Scope.ConnectionScope != "" ||
			round.FinishedAt == nil || round.StartedAt.Before(run.StartedAt) || round.FinishedAt.Before(round.StartedAt) || round.FinishedAt.After(*run.FinishedAt) ||
			physical == nil || physical.Version != 1 || physical.StartedAt.Before(round.StartedAt) || physical.FinishedAt.Before(physical.StartedAt) || physical.FinishedAt.After(*round.FinishedAt) ||
			cache == nil || cache.Status != "observed" || cache.InputTokens == nil || *cache.InputTokens <= 0 || *cache.InputTokens > 1<<53-1 || cache.ReadTokens == nil || *cache.ReadTokens < 0 || *cache.ReadTokens > *cache.InputTokens ||
			cache.WriteTokens != nil && (*cache.WriteTokens < 0 || *cache.WriteTokens > *cache.InputTokens-*cache.ReadTokens) || cache.ReadRatio == nil || cache.Hit == nil || *cache.Hit != (*cache.ReadTokens > 0) ||
			math.IsNaN(*cache.ReadRatio) || math.Abs(*cache.ReadRatio-float64(*cache.ReadTokens)/float64(*cache.InputTokens)) > 1e-9 {
			return out
		}
		protocol := map[string]string{"responses_http": "responses_terminal_usage", "responses_ws_v2": "responses_terminal_usage", "chat_http": "chat_completions_usage", "messages_http": "messages_cumulative_usage", "gemini_http": "gemini_usage_metadata"}[round.Scope.Protocol]
		observationScope := "final_physical_http_" + protocol
		if round.Scope.Protocol == "responses_ws_v2" {
			if run.Settings.Version < 2 {
				return out
			}
			observationScope = "physical_websocket_turn_responses_terminal_usage"
		}
		if protocol == "" || cache.Source != "canonical_"+protocol || cache.Scope != observationScope ||
			round.Scope.Capability != run.Settings.capability() || !upstreamCacheProbeScopeKnown(*round.Scope) || !round.Scope.Stream || round.Scope.Model == "" ||
			round.Scope.Protocol == "messages_http" && cache.WriteTokens == nil || round.Scope.Protocol == "gemini_http" && cache.WriteTokens != nil {
			return out
		}
		if i == 0 {
			if round.IntervalMS != 0 || physical.IdleMS != nil || run.ColdBaseline != "zero_read_observed" && run.ColdBaseline != "cold_not_confirmed" ||
				(run.ColdBaseline == "zero_read_observed") != (*cache.ReadTokens == 0) {
				return out
			}
			continue
		}
		idle := float64(physical.StartedAt.Sub(run.Rounds[i-1].Physical.FinishedAt)) / float64(time.Millisecond)
		if round.IntervalMS != run.Settings.IntervalsMS[i-1] || physical.IdleMS == nil || math.IsNaN(*physical.IdleMS) || math.IsInf(*physical.IdleMS, 0) || *physical.IdleMS < 0 || idle < 0 || math.Abs(*physical.IdleMS-idle) > 1 ||
			inputs > math.MaxInt64-*cache.InputTokens || reads > math.MaxInt64-*cache.ReadTokens {
			return out
		}
		inputs, reads = inputs+*cache.InputTokens, reads+*cache.ReadTokens
		if *cache.Hit {
			hits++
		}
	}
	if run.RequestHitRate == nil || run.TokenHitRate == nil || math.IsNaN(*run.RequestHitRate) || math.IsNaN(*run.TokenHitRate) ||
		math.Abs(*run.RequestHitRate-float64(hits)/float64(run.PlannedWarmRounds)) > 1e-9 || math.Abs(*run.TokenHitRate-float64(reads)/float64(inputs)) > 1e-9 ||
		(run.Verdict == "hit_observed") != (hits > 0) || run.Verdict != "hit_observed" && run.Verdict != "no_hit_observed" {
		return out
	}
	until := run.Rounds[0].Physical.FinishedAt.Add(time.Duration(run.ValidForSeconds) * time.Second)
	out.ValidUntil = &until
	if !at.Before(until) {
		out.Reason = "measurement_expired"
		return out
	}
	out.State, out.Reason = "current", "observation_current"
	return out
}
