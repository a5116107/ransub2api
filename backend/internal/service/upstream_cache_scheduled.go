package service

import (
	"context"
	"fmt"
	"time"
)

const UpstreamCacheQuestionKind = "upstream_cache"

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
	snapshot.AvailabilityResult = &AvailabilityProbeResult{Version: 1, Status: "inconclusive", Reason: "cache_probe_not_availability", StartedAt: started, FinishedAt: finished}
	return result, nil
}
