package service

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

const UpstreamCacheQuestionKind = "upstream_cache"

// A read-time configuration check, never cache freshness or supply admission.
type UpstreamCacheProbeValidity struct {
	Version     int                              `json:"version"`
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
		if round.Status != "completed" || round.Scope == nil || run.Rounds[0].Scope == nil || *round.Scope != *run.Rounds[0].Scope {
			return false
		}
	}
	return !e.ObservedAt.IsZero() && qualityMeasurementSQLTime(e.ObservedAt).Equal(qualityMeasurementSQLTime(*run.FinishedAt)) &&
		e.MeasurementHash == upstreamCacheProbeMeasurementHash(result)
}

func recordUpstreamCacheRoute(result *ScheduledTestResult) {
	result.QualityRouteEvidence, result.CacheProbeValidity = nil, nil
	if run := result.PelicanConfig.CacheProbeResult; run != nil && run.route != nil {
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
		if cfg.CacheProbe != nil {
			return fmt.Errorf("cache probe settings require an upstream-cache plan")
		}
		return nil
	}
	if cfg.CacheProbe == nil || cfg.Quality != nil || cfg.Availability != nil || plan.AutoRecover || cfg.TestChannel == "bps" ||
		cfg.ParallelCount != 1 || len(cfg.ModelIDs) != 0 || cfg.PromptMode != "" || cfg.ToolCallTokenBudget != 0 || cfg.ToolCallEvidenceValidForSeconds != 0 {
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
	recordUpstreamCacheRoute(result)
	snapshot.AvailabilityResult = &AvailabilityProbeResult{Version: 1, Status: "inconclusive", Reason: "cache_probe_not_availability", StartedAt: started, FinishedAt: finished}
	return result, nil
}
