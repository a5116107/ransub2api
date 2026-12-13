package service

import (
	"context"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/modeltrace"
)

const ModelTraceQuestionKind = "modeltrace"

type ModelTraceProbeSettings struct {
	Version                 int `json:"version"`
	EvidenceValidForSeconds int `json:"evidence_valid_for_seconds"`
}

func (s *ModelTraceProbeSettings) Validate() error {
	if s == nil || (s.Version != 1 && s.Version != 2) || s.EvidenceValidForSeconds != 0 && !validMeasurementEvidenceLifetime(s.EvidenceValidForSeconds) {
		return fmt.Errorf("ModelTrace requires version 1 or 2 and an evidence lifetime of 0 or 60–604800 seconds")
	}
	return nil
}

// This is rule/route/freshness and behavioral consistency, not model identity.
type ModelTraceProbeValidity struct {
	Version     int                              `json:"version"`
	State       string                           `json:"state"`
	Reason      string                           `json:"reason"`
	EvaluatedAt time.Time                        `json:"evaluated_at"`
	ValidUntil  *time.Time                       `json:"valid_until"`
	Route       *QualityMeasurementRouteValidity `json:"route"`
	Identity    string                           `json:"identity"`
}

func isModelTracePlan(cfg *PelicanTestConfig) bool {
	return cfg != nil && cfg.QuestionKind == ModelTraceQuestionKind
}

func validateModelTracePlan(plan *ScheduledTestPlan) error {
	cfg := plan.PelicanConfig
	if !isModelTracePlan(cfg) {
		if cfg.ModelTrace != nil {
			return fmt.Errorf("ModelTrace settings require a ModelTrace plan")
		}
		return nil
	}
	if cfg.ModelTrace.Validate() != nil || cfg.Quality != nil || cfg.Availability != nil || plan.AutoRecover ||
		cfg.TestChannel != "" && cfg.TestChannel != "account" || cfg.ParallelCount != 1 || len(cfg.ModelIDs) != 0 ||
		cfg.PromptMode != "" || cfg.CacheProbe != nil || cfg.ToolCallTokenBudget != 0 || cfg.ToolCallEvidenceValidForSeconds != 0 {
		return fmt.Errorf("ModelTrace requires one native model, one round, explicit evidence settings and no quality or recovery actions")
	}
	settings := *cfg.ModelTrace
	cfg.ModelTrace = &settings
	cfg.Prompt, cfg.ActualPrompt = "", ""
	return nil
}

func (s *AccountTestService) modelTraceScheduledUnsupported(a *Account, settings *ModelTraceProbeSettings) bool {
	if a == nil || a.Type != AccountTypeAPIKey || a.ParentAccountID != nil || a.AuthConnectionID != "" || a.HasManagedOpenAIConnections() || a.RoutesProtocolByInbound() {
		return true
	}
	if s.pluginManager != nil && s.pluginManager.ShouldRouteOpenAIOAuth(a) {
		return true
	}
	return (settings == nil || settings.Version != 2) && a.Platform == PlatformOpenAI && s.openaiGatewayService != nil &&
		s.openaiGatewayService.getOpenAIWSProtocolResolver().Resolve(a).Transport == OpenAIUpstreamTransportResponsesWebsocketV2
}

func captureModelTraceScope(result *ModelTraceResult) {
	result.Scope, result.route, result.ObservedAt = nil, nil, nil
	if result.Status != "complete" || len(result.Samples) != 3 || result.Assessment == nil || result.Assessment.RouteContinuity != "configuration_consistent" {
		return
	}
	for _, sample := range result.Samples {
		if !sample.Accepted || sample.route == nil || sample.route.Version != QualityRouteEvidenceVersion || sample.Scope == nil ||
			sample.observedAt.IsZero() || sample.Scope.ConnectionScope != "" || sample.Scope.Model != result.Assessment.MappedModel ||
			sample.route.ConnectionID != "" || sample.route.ConnectionRevision != 0 {
			result.Scope, result.route, result.ObservedAt = nil, nil, nil
			return
		}
		if result.Scope != nil && (*result.Scope != *sample.Scope || result.route.AccountID != sample.route.AccountID || result.route.Fingerprint != sample.route.Fingerprint) {
			result.Scope, result.route, result.ObservedAt = nil, nil, nil
			return
		}
		scope, route, at := *sample.Scope, *sample.route, sample.observedAt
		result.Scope, result.route = &scope, &route
		if result.ObservedAt == nil || at.Before(*result.ObservedAt) {
			result.ObservedAt = &at
		}
	}
}

// Public scope is meaningful only for a complete native round. The repository
// additionally requires the private request binding and the current route.
func modelTraceCompleteScope(run *ModelTraceResult) bool {
	if run == nil || run.Scope == nil || run.Assessment == nil || run.Assessment.Version != 1 || len(run.Samples) != 3 ||
		run.Scope.Model != run.Assessment.MappedModel || !availabilityEvidenceScopeShapeKnown(*run.Scope) ||
		run.Scope.ConnectionScope != "" || run.Scope.Capability != "text" || !run.Scope.Stream || run.Scope.ServiceTier == "" || run.Scope.ReasoningEffort == "" {
		return false
	}
	protocol := map[string]string{"responses_http": "responses", "responses_ws_v2": "responses", "chat_http": "chat_completions", "messages_http": "messages", "gemini_http": "generate_content"}[run.Scope.Protocol]
	if protocol == "" {
		return false
	}
	ids := make(map[string]bool, 3)
	for _, sample := range run.Samples {
		if !sample.Accepted || sample.Error != "" || sample.BudgetDeferral != nil || sample.Scope == nil || *sample.Scope != *run.Scope ||
			sample.MappedModel != run.Scope.Model || sample.Environment != (modelTraceEnvironment{Protocol: protocol, SystemPrompt: "none"}) ||
			sample.Challenge.ID == "" || ids[sample.Challenge.ID] || sample.Challenge.ExpectedCount < 308 || sample.Challenge.ExpectedCount > 342 ||
			sample.MinimumNumbers != modeltrace.MinimumNumbers(sample.Challenge.ExpectedCount) || sample.ParsedNumbers < sample.MinimumNumbers {
			return false
		}
		ids[sample.Challenge.ID] = true
	}
	return true
}

func (s *AccountTestService) runModelTraceBackground(ctx context.Context, accountID int64, model string, cfg *PelicanTestConfig) (*ScheduledTestResult, error) {
	started := time.Now().UTC()
	snapshot := *cfg
	snapshot.ModelID, snapshot.ActualPrompt, snapshot.ModelTraceResult = model, "", nil
	result := &ScheduledTestResult{Status: "failed", StartedAt: started, PelicanConfig: &snapshot}
	if err := validateModelTracePlan(&ScheduledTestPlan{AccountID: accountID, ModelID: model, PelicanConfig: &snapshot}); err != nil {
		result.ErrorMessage = "modeltrace_configuration_invalid"
	} else {
		ctx, cancel := context.WithTimeout(ctx, 9*time.Minute)
		defer cancel()
		ctx = withPelicanTestOptions(ctx, pelicanTestOptions{messagesSpeed: snapshot.MessagesSpeed, observeOnly: true})
		run, err := s.runModelTraceRound(ctx, accountID, model, snapshot.ReasoningEffort, snapshot.ModelTrace, nil)
		if run == nil {
			run = &ModelTraceResult{RequestedModel: model, ReasoningEffort: snapshot.ReasoningEffort, CreatedAt: started, Status: "insufficient",
				Assessment: &ModelTraceAssessment{Version: 1, State: "unconfirmed", Reason: "route_unconfirmed", LibraryCoverage: "not_covered", CandidateAlignment: "not_comparable", RouteContinuity: "unconfirmed", Identity: "unknown"}}
		}
		result.BudgetDeferral = run.BudgetDeferral
		if denial := monitoringProbeDeferral(err, time.Now()); denial != nil {
			result.BudgetDeferral = denial
		}
		run.RuleVersion, run.ValidForSeconds = nil, snapshot.ModelTrace.EvidenceValidForSeconds
		run.FinishedAt = nil
		snapshot.ModelTraceResult = run
		for i := range run.Samples {
			// Scheduled history needs the conclusion, counts and scope, not
			// provider text that might echo credentials or private data.
			run.Samples[i].Text, run.Samples[i].Challenge.Prompt = "", ""
		}
		result.monitoringBudgetAdmitted = run.budgetAdmitted
		result.ErrorMessage = run.Assessment.Reason
		result.monitoringBudgetDeniedBeforeSend = result.BudgetDeferral != nil && !result.monitoringBudgetAdmitted
		switch {
		case result.BudgetDeferral != nil:
			result.Status, result.ErrorMessage = "skipped", "modeltrace_budget_deferred"
		case ctx.Err() != nil:
			result.ErrorMessage = "modeltrace_canceled"
		case infraerrors.Reason(err) == "MODELTRACE_SCHEDULE_UNSUPPORTED" || infraerrors.Reason(err) == "MODELTRACE_UNSUPPORTED":
			result.Status, result.ErrorMessage = "skipped", "modeltrace_route_deferred"
			run.Assessment.Reason = "unsupported_route"
		case run.Assessment.Reason == "model_not_in_bank" && len(run.Samples) == 0:
			result.Status, result.ErrorMessage = "skipped", "model_not_in_bank"
		case run.Status == "complete":
			// A complete diagnostic may disagree or be inconclusive. Its
			// behavioral verdict is read separately; success is not identity.
			result.Status, result.ErrorMessage = "success", ""
		}
	}
	finished := time.Now().UTC()
	result.FinishedAt, result.LatencyMs = finished, finished.Sub(started).Milliseconds()
	if snapshot.ModelTraceResult != nil {
		snapshot.ModelTraceResult.FinishedAt = &finished
	}
	snapshot.AvailabilityResult = &AvailabilityProbeResult{Version: 1, Status: "inconclusive", Reason: "modeltrace_not_availability", StartedAt: started, FinishedAt: finished}
	return result, nil
}

func modelTraceMeasurementHash(result *ScheduledTestResult) string {
	values := []any{"modeltrace-v6-route-v1", result.PelicanConfig.ModelID, result.PelicanConfig.ModelTrace,
		result.PelicanConfig.ModelTraceResult, qualityMeasurementSQLTime(result.StartedAt).UTC(), qualityMeasurementSQLTime(result.FinishedAt).UTC()}
	if result.PelicanConfig.MessagesSpeed != "" {
		values = append(values, result.PelicanConfig.MessagesSpeed)
	}
	return qualityMeasurementHash(values)
}

func (e *QualityRouteEvidence) matchesModelTraceResult(result *ScheduledTestResult) bool {
	run := result.PelicanConfig.ModelTraceResult
	fingerprint, err := hex.DecodeString(e.Fingerprint)
	return modelTraceCompleteScope(run) && result.PelicanConfig.ModelTrace.Validate() == nil && run.RuleVersion != nil && !run.RuleVersion.IsZero() &&
		(run.Scope.Protocol != "responses_ws_v2" || result.PelicanConfig.ModelTrace.Version == 2) &&
		run.Scope.Speed == result.PelicanConfig.MessagesSpeed &&
		run.RequestedModel == result.PelicanConfig.ModelID && run.ReasoningEffort == result.PelicanConfig.ReasoningEffort &&
		run.ValidForSeconds == result.PelicanConfig.ModelTrace.EvidenceValidForSeconds && run.Status == "complete" && result.Status == "success" &&
		run.Scope != nil && run.Scope.ConnectionScope == "" && run.ObservedAt != nil && run.FinishedAt != nil &&
		!result.StartedAt.IsZero() && !run.ObservedAt.Before(result.StartedAt) && !run.FinishedAt.Before(*run.ObservedAt) &&
		qualityMeasurementSQLTime(*run.FinishedAt).Equal(qualityMeasurementSQLTime(result.FinishedAt)) &&
		e.Version == QualityRouteEvidenceVersion && e.ConnectionID == "" && e.ConnectionRevision == 0 && e.FaultVersion == nil && e.FaultRound == "" &&
		err == nil && len(fingerprint) == 32 && len(e.Fingerprint) == 64 && e.Fingerprint == strings.ToLower(e.Fingerprint) &&
		e.ObservedAt.Equal(*run.ObservedAt) && e.MeasurementHash == modelTraceMeasurementHash(result)
}

func recordModelTraceRuleEvidence(plan *ScheduledTestPlan, result *ScheduledTestResult) {
	if result == nil || !isModelTracePlan(result.PelicanConfig) || result.PelicanConfig.ModelTraceResult == nil {
		return
	}
	run := result.PelicanConfig.ModelTraceResult
	result.QualityRouteEvidence, result.ModelTraceValidity = nil, nil
	if plan == nil || !isModelTracePlan(plan.PelicanConfig) || plan.UpdatedAt.IsZero() || run.RequestedModel != plan.ModelID ||
		result.PelicanConfig.ModelID != plan.ModelID || plan.PelicanConfig.ModelTrace.Validate() != nil || result.PelicanConfig.ModelTrace.Validate() != nil ||
		*plan.PelicanConfig.ModelTrace != *result.PelicanConfig.ModelTrace || run.ValidForSeconds != plan.PelicanConfig.ModelTrace.EvidenceValidForSeconds {
		return
	}
	if plan.PelicanConfig.MessagesSpeed != result.PelicanConfig.MessagesSpeed {
		return
	}
	revision := plan.UpdatedAt
	run.RuleVersion = &revision
	if run.route != nil && run.route.AccountID == plan.AccountID && run.ObservedAt != nil {
		evidence := *run.route
		evidence.MeasurementHash, evidence.ObservedAt = modelTraceMeasurementHash(result), *run.ObservedAt
		if evidence.MatchesResult(result) {
			result.QualityRouteEvidence = &evidence
		}
	}
}

func AssessModelTraceProbeValidity(result *ScheduledTestResult, revision time.Time, enabled bool, at time.Time, route *QualityMeasurementRouteValidity) *ModelTraceProbeValidity {
	out := &ModelTraceProbeValidity{Version: 1, State: "unknown", Reason: "measurement_unconfirmed", EvaluatedAt: at, Route: route, Identity: "unknown"}
	if result == nil || !isModelTracePlan(result.PelicanConfig) || result.PelicanConfig.ModelTraceResult == nil {
		return out
	}
	run := result.PelicanConfig.ModelTraceResult
	if !enabled {
		out.Reason = "rule_paused"
		return out
	}
	if run.RuleVersion == nil || !qualityMeasurementSQLTime(*run.RuleVersion).Equal(qualityMeasurementSQLTime(revision)) {
		out.Reason = "rule_changed"
		return out
	}
	// An uncovered reference is decided before transport. It has no private
	// route proof or evidence lifetime, but its neutral reason remains useful.
	if result.Status == "skipped" && result.ErrorMessage == "model_not_in_bank" && run.Status == "insufficient" &&
		len(run.Samples) == 0 && run.Scope == nil && run.ObservedAt == nil && run.Analysis == nil &&
		(route == nil || route.Status == "unknown") &&
		run.Bank.Algorithm == modeltrace.Algorithm && run.Bank.SHA256 == modeltrace.BankSHA256 && run.Bank.SourceCommit == modeltrace.SourceCommit &&
		run.Assessment != nil && run.Assessment.Reason == "model_not_in_bank" && run.Assessment.Identity == "unknown" && !run.Assessment.Dispatchable &&
		(run.Assessment.LibraryCoverage == "not_covered" && run.Assessment.CandidateAlignment == "not_comparable") {
		out.Reason = "model_not_in_bank"
		if out.Route == nil {
			out.Route = &QualityMeasurementRouteValidity{Status: "unknown", Reason: "route_not_observed"}
		}
		return out
	}
	if route == nil || route.Status != "matching" || route.Reason != "route_matches" {
		out.Reason = "route_unconfirmed"
		if route != nil && ((route.Status == "changed" && route.Reason == "route_changed") || (route.Status == "unavailable" && route.Reason == "account_unavailable")) {
			out.Reason = route.Reason
		}
		return out
	}
	if result.PelicanConfig.ModelTrace.Validate() != nil || !modelTraceCompleteScope(run) || run.Scope.Protocol == "responses_ws_v2" && result.PelicanConfig.ModelTrace.Version != 2 || run.Scope.Speed != result.PelicanConfig.MessagesSpeed || run.RequestedModel != result.PelicanConfig.ModelID || run.ReasoningEffort != result.PelicanConfig.ReasoningEffort ||
		run.ObservedAt == nil || run.FinishedAt == nil || result.StartedAt.IsZero() || result.FinishedAt.IsZero() ||
		run.ObservedAt.Before(result.StartedAt) || run.FinishedAt.Before(*run.ObservedAt) || at.Before(result.FinishedAt) ||
		!qualityMeasurementSQLTime(*run.FinishedAt).Equal(qualityMeasurementSQLTime(result.FinishedAt)) ||
		run.ValidForSeconds != result.PelicanConfig.ModelTrace.EvidenceValidForSeconds {
		return out
	}
	if run.ValidForSeconds == 0 {
		out.Reason = "historical_only"
		return out
	}
	until := run.ObservedAt.Add(time.Duration(run.ValidForSeconds) * time.Second)
	out.ValidUntil = &until
	if !at.Before(until) {
		out.Reason = "measurement_expired"
		return out
	}
	assessment := run.Assessment
	if run.Bank.Algorithm != modeltrace.Algorithm || run.Bank.SHA256 != modeltrace.BankSHA256 || run.Bank.SourceCommit != modeltrace.SourceCommit {
		out.Reason = "fingerprint_bank_changed"
		return out
	}
	if result.Status != "success" || run.Status != "complete" || run.BudgetDeferral != nil || result.BudgetDeferral != nil || run.Disagreement ||
		run.Analysis == nil || run.Analysis.Algorithm != modeltrace.Algorithm || run.Analysis.UsedOutputs != 3 || run.Analysis.Decision != "accept" ||
		assessment == nil || assessment.Identity != "unknown" || assessment.Dispatchable || assessment.RouteContinuity != "configuration_consistent" ||
		assessment.LibraryCoverage != "covered" || !slices.Contains(run.Bank.Models, assessment.MappedModel) {
		if assessment != nil {
			switch assessment.Reason {
			case "model_not_in_bank", "outside_library_or_incompatible", "insufficient_margin_over_rival", "below_absolute_probability_floor", "sample_disagreement", "environment_modified", "samples_incomplete":
				out.Reason = assessment.Reason
			}
		}
		return out
	}
	if assessment.CandidateAlignment == "matching" && run.Analysis.Prediction == assessment.MappedModel {
		out.State, out.Reason = "consistent", "fingerprint_consistent"
	} else if assessment.CandidateAlignment == "different" && run.Analysis.Prediction != "" && run.Analysis.Prediction != assessment.MappedModel {
		out.State, out.Reason = "different", "fingerprint_different"
	}
	return out
}
