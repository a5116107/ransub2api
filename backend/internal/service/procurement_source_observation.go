package service

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
)

// Each point describes one retained account test, never a supplier identity,
// a whole-group verdict, a scheduling grant or a customer request.
type ProcurementPerformanceObservation struct {
	Version     int                           `json:"version"`
	Status      string                        `json:"status"`
	WindowFrom  time.Time                     `json:"window_from"`
	WindowUntil time.Time                     `json:"window_until"`
	Unscoped    int                           `json:"unscoped"`
	Points      []ProcurementPerformancePoint `json:"points"`
}

type ProcurementPerformancePoint struct {
	Kind      string    `json:"kind"`
	StartedAt time.Time `json:"started_at"`
	State     string    `json:"state"`
}

// Plain Pelican rounds already capture the final request in memory. Persist
// its binding privately, never as quality or scheduling evidence. A public
// result round trip cannot recreate identityRoute.
func (r *ScheduledTestResult) PerformanceRoute() *QualityRouteEvidence {
	probe := qualityMeasurementProbe(r)
	if probe == nil || probe.Scope == nil || probe.identityRoute == nil || r.PelicanConfig.Quality != nil {
		return nil
	}
	cfg := r.PelicanConfig
	if (cfg.QuestionKind != "" && cfg.QuestionKind != "pelican" && cfg.QuestionKind != "candy") ||
		cfg.TestChannel == "bps" || cfg.ModelID == "" || cfg.ActualPrompt != intelligenceTestPrompt(cfg) {
		return nil
	}
	route := *probe.identityRoute
	if route.Version != QualityRouteEvidenceVersion || route.ConnectionID != "" || route.ConnectionRevision != 0 || probe.Scope.ConnectionScope != "" {
		return nil
	}
	route.ObservedAt, route.MeasurementHash = probe.FinishedAt, r.performanceHash()
	return &route
}

func (r *ScheduledTestResult) performanceHash() string {
	cfg := r.PelicanConfig
	return qualityMeasurementHash([]any{"pelican-history-v1", cfg.ModelID, cfg.QuestionKind, cfg.Prompt, cfg.AvailabilityResult,
		r.Status, r.ErrorMessage, qualityMeasurementSQLTime(r.StartedAt).UTC(), qualityMeasurementSQLTime(r.FinishedAt).UTC()})
}

// Evaluate a retained result, not today's editable rule. The repository has
// already matched the private account route, mapped model and request scope.
func (r *ScheduledTestResult) ProcurementPerformanceState(route *QualityRouteEvidence, hasOutput bool) string {
	cfg := r.PelicanConfig
	if route == nil || cfg == nil || r.Status == "skipped" || r.BudgetDeferral != nil || r.QualityJudgment != nil && r.QualityJudgment.BudgetDeferral != nil {
		return "unknown"
	}
	if isModelTracePlan(cfg) {
		run := cfg.ModelTraceResult
		if run == nil || run.RuleVersion == nil || r.ErrorMessage != "" || !route.MatchesResult(r) {
			return "unknown"
		}
		validity := AssessModelTraceProbeValidity(r, *run.RuleVersion, true, r.FinishedAt, &QualityMeasurementRouteValidity{Status: "matching", Reason: "route_matches"})
		switch validity.State {
		case "consistent":
			return "pass"
		case "different":
			return "mismatch"
		}
		return "unknown"
	}
	probe := qualityMeasurementProbe(r)
	if probe == nil || probe.Scope == nil || !route.ObservedAt.Equal(probe.FinishedAt) {
		return "unknown"
	}
	if cfg.Quality != nil {
		m := cfg.QualityMeasurement
		if m == nil || m.RequestedModel != cfg.ModelID || m.QuestionKind != cfg.QuestionKind || !isBuiltinCandyPlan(cfg) || !route.MatchesResult(r) {
			return "unknown"
		}
		if probe.Status == "fail" && r.Status == "failed" {
			return "error"
		}
		if probe.Status != "pass" || !hasOutput || !qualityMeasuredAnswer(m) {
			return "unknown"
		}
		switch qualityOutcome([]*ScheduledTestResult{r}) {
		case "passed":
			if m.Dimensions["answer_correctness"].Status == "pass" && r.ErrorMessage == "" {
				return "pass"
			}
		case "failed":
			if m.Dimensions["answer_correctness"].Status == "fail" && r.ErrorMessage == "answer_mismatch" {
				return "mismatch"
			}
		}
		return "unknown"
	}
	if route.MeasurementHash == "" || route.MeasurementHash != r.performanceHash() || r.QualityJudgment != nil {
		return "unknown"
	}
	if r.Status == "failed" {
		if hasOutput && probe.Status == "pass" && ((isBuiltinCandyPlan(cfg) && r.ErrorMessage == pelicanErrCandyMismatch) ||
			(!isBuiltinCandyPlan(cfg) && r.ErrorMessage == pelicanErrFormatMismatch)) {
			return "mismatch"
		}
		return "error"
	}
	if r.Status == "success" && r.ErrorMessage == "" && hasOutput && probe.Status == "pass" {
		return "pass"
	}
	return "unknown"
}

// Retained gateway attempts, not current availability, supplier grouping,
// identity or cache-domain certification. No private route identity is public.
type ProcurementSourceTrafficObservation struct {
	Version             int             `json:"version"`
	Status              string          `json:"status"`
	Source              string          `json:"source"`
	SamplingBasis       string          `json:"sampling_basis"`
	TrafficSource       string          `json:"traffic_source"`
	SupplierGroupStatus string          `json:"supplier_group_status"`
	ModelIdentity       string          `json:"model_identity"`
	WindowFrom          time.Time       `json:"window_from"`
	WindowUntil         time.Time       `json:"window_until"`
	Model               string          `json:"model,omitempty"`
	Transport           string          `json:"transport,omitempty"`
	Stats               json.RawMessage `json:"stats,omitempty"`
}

// Generate a comparison template with the same native decoder as capture.
// Neither this template nor a matching history sample authorizes new sends.
func ProcurementSourceTrafficRequest(account *Account, scope AvailabilityRequestScope) *requesttiming.UpstreamRequestObservation {
	if account == nil || account.ID <= 0 || !account.IsOpenAI() || account.Type != AccountTypeAPIKey ||
		account.ParentAccountID != nil || account.AuthConnectionID != "" || account.HasManagedOpenAIConnections() ||
		account.ProxyID != nil && account.Proxy == nil || strings.TrimSpace(account.GetCredential("api_key")) == "" ||
		!billingApplicabilityScopeShapeKnown(scope) {
		return nil
	}
	scope.Model = account.GetMappedModel(scope.Model)
	if !billingApplicabilityScopeShapeKnown(scope) {
		return nil
	}
	_, payload := billingApplicabilityScopeRequest(scope)
	protocol := "responses"
	if scope.Protocol == "chat_http" {
		protocol = "chat_completions"
	}
	return requesttiming.ParseUpstreamRequestMetadata(protocol, payload, scope.Protocol == "responses_ws_v2")
}

type ProcurementSourceObservationSelection struct {
	ID            int64 `json:"id"`
	Revision      int64 `json:"revision"`
	GroupRevision int64 `json:"group_revision"`
	SiteRevision  int64 `json:"site_revision"`
}

func (s *ProcurementSourceObservationSelection) Valid() bool {
	return s != nil && s.ID > 0 && s.ID <= domain.MaxProcurementPolicyRevision &&
		s.Revision > 0 && s.Revision <= domain.MaxProcurementPolicyRevision &&
		s.GroupRevision > 0 && s.GroupRevision <= domain.MaxProcurementPolicyRevision &&
		s.SiteRevision > 0 && s.SiteRevision <= domain.MaxProcurementPolicyRevision
}

// This is a link to current saved monitoring evidence, not business-routing,
// price, model identity or automatic-product admission certification.
type ProcurementSourceObservation struct {
	Version int `json:"version"`
	ProcurementSourceObservationSelection
	State        string     `json:"state"`
	Reason       string     `json:"reason,omitempty"`
	Selection    string     `json:"selection"`
	ValidUntil   *time.Time `json:"valid_until"`
	Dispatchable bool       `json:"dispatchable"`
}

// Approval is for this exact registered group, not another approved group
// containing the same account. It is still only a read-only product preview.
type ProcurementSourceGroupApprovalPreview struct {
	// Internal grouping only, never part of the approval or its JSON digest.
	registeredSiteID int64
	Version          int    `json:"version"`
	MappingID        int64  `json:"mapping_id"`
	LocalGroupID     int64  `json:"local_group_id"`
	State            string `json:"state"`
}

func AssessProcurementSourceGroupApproval(product *Group, source *ProcurementSourceMapping) *ProcurementSourceGroupApprovalPreview {
	out := &ProcurementSourceGroupApprovalPreview{Version: 1, State: "unknown"}
	if source == nil {
		return out
	}
	out.MappingID, out.LocalGroupID = source.ID, source.LocalGroupID
	if product == nil || source.ID < 1 || source.LocalGroupID < 1 || product.ProcurementPolicy == nil ||
		product.ProcurementSources.ValidateFor(product.ID, product.ProcurementPolicy) != nil {
		return out
	}
	out.State = "fail"
	if product.Platform == source.Platform && slices.Contains(product.ProcurementPolicy.SourceGroupIDs, source.LocalGroupID) &&
		slices.Contains(product.ProcurementSources.AccountIDs, source.AccountID) {
		out.State = "pass"
		out.registeredSiteID = source.SourceSiteID
	}
	return out
}

// A read-only link to a frozen tool sample. Neither a matching route nor a
// historical pass establishes freshness, text quality or product admission.
type ProcurementToolCallObservation struct {
	Version    int                    `json:"version"`
	Status     string                 `json:"status"`
	PlanID     int64                  `json:"plan_id,omitempty"`
	ResultID   int64                  `json:"result_id,omitempty"`
	StartedAt  *time.Time             `json:"started_at,omitempty"`
	FinishedAt *time.Time             `json:"finished_at,omitempty"`
	Probe      *ToolCallProbeResult   `json:"probe,omitempty"`
	Validity   *ToolCallProbeValidity `json:"validity,omitempty"`
}

type ProcurementCacheProbeObservation struct {
	Version     int                         `json:"version"`
	Status      string                      `json:"status"`
	ScopeStatus string                      `json:"scope_status"`
	PlanID      int64                       `json:"plan_id,omitempty"`
	ResultID    int64                       `json:"result_id,omitempty"`
	StartedAt   *time.Time                  `json:"started_at,omitempty"`
	FinishedAt  *time.Time                  `json:"finished_at,omitempty"`
	Run         *UpstreamCacheProbeRun      `json:"run,omitempty"`
	Validity    *UpstreamCacheProbeValidity `json:"validity,omitempty"`
}

// Behavioral consistency stays separate from answer quality and eligibility.
// A source observation reads the original account/model history; it sends no probe.
type ProcurementModelTraceObservation struct {
	Version     int                      `json:"version"`
	Status      string                   `json:"status"`
	ScopeStatus string                   `json:"scope_status"`
	PlanID      int64                    `json:"plan_id,omitempty"`
	ResultID    int64                    `json:"result_id,omitempty"`
	StartedAt   *time.Time               `json:"started_at,omitempty"`
	FinishedAt  *time.Time               `json:"finished_at,omitempty"`
	Run         *ModelTraceResult        `json:"run,omitempty"`
	Validity    *ModelTraceProbeValidity `json:"validity,omitempty"`
}

func ProcurementModelTraceScopeStatus(run *ModelTraceResult, account *Account, request ProfitPreviewRequestScope) string {
	if !modelTraceCompleteScope(run) || account == nil || account.ID != request.AccountID || run.RequestedModel != request.PublicModel || request.Scope.Model != request.PublicModel {
		return "unknown"
	}
	expected, actual := request.Scope, *run.Scope
	expected.Model = account.GetMappedModel(request.PublicModel)
	expected.Version, actual.Version = 0, 0
	if expected != actual {
		return "different"
	}
	return "matching"
}

func ProcurementCacheProbeScopeStatus(run *UpstreamCacheProbeRun, account *Account, request ProfitPreviewRequestScope) string {
	if run == nil || account == nil || account.ID != run.AccountID || request.AccountID != run.AccountID || request.PublicModel != run.Settings.Model || request.Scope.Model != request.PublicModel {
		return "unknown"
	}
	expected := request.Scope
	expected.Version, expected.ConnectionScope, expected.Model = 0, "", account.GetMappedModel(request.PublicModel)
	seen := false
	for _, round := range run.Rounds {
		if round.Scope == nil {
			continue
		}
		if !upstreamCacheProbeScopeKnown(*round.Scope) {
			return "unknown"
		}
		actual := *round.Scope
		actual.Version, actual.ConnectionScope = 0, ""
		if actual != expected {
			return "different"
		}
		seen = true
	}
	if seen {
		return "matching"
	}
	return "unknown"
}

func ProcurementToolCallScopeCovered(scope AvailabilityRequestScope) bool {
	return scope.Capability == "text" && billingApplicabilityScopeShapeKnown(scope) && scope.Protocol == "responses_http" && scope.Stream &&
		scope.ServiceTier == "unspecified" && scope.ReasoningEffort == "low" && scope.IncludeEncryptedContent &&
		scope.ReasoningSummary == "" && scope.TextVerbosity == "" && scope.ThinkingMode == "" && scope.ThinkingBudget == 0 && scope.ProtocolOptions == "" && scope.Speed == ""
}

func AssessProcurementSourceObservation(row *ProcurementSourceMapping, expected ProcurementSourceObservationSelection, request ProfitPreviewRequestScope, at time.Time) *ProcurementSourceObservation {
	out := &ProcurementSourceObservation{Version: 1, ProcurementSourceObservationSelection: expected, State: "source_unavailable", Reason: "mapping_unavailable", Selection: "unavailable"}
	blocked := func(reason string) *ProcurementSourceObservation { out.Reason = reason; return out }
	if row == nil {
		return out
	}
	out.ProcurementSourceObservationSelection = ProcurementSourceObservationSelection{ID: row.ID, Revision: row.Revision, GroupRevision: row.SourceGroupRevision, SiteRevision: row.SiteRevision}
	if !expected.Valid() || out.ProcurementSourceObservationSelection != expected {
		out.State = "mapping_changed"
		return blocked("registration_changed")
	}
	e := row.Evidence
	switch {
	case !row.Enabled:
		return blocked("mapping_paused")
	case !row.SourceGroupEnabled:
		return blocked("source_group_paused")
	case row.AccountDeleted:
		return blocked("account_deleted")
	case row.LocalGroupDeleted:
		return blocked("local_group_deleted")
	case row.Platform != row.AccountPlatform || row.Platform != row.LocalGroupPlatform:
		return blocked("platform_mismatch")
	case !row.InLocalGroup:
		return blocked("source_membership_missing")
	case row.AccountStatus != StatusActive:
		return blocked("account_inactive")
	case row.LocalGroupStatus != StatusActive:
		return blocked("local_group_inactive")
	case row.RouteIdentity == "changed":
		return blocked("route_changed")
	case row.RouteIdentity != "current":
		return blocked("route_unconfirmed")
	case e == nil:
		return blocked("evidence_unavailable")
	case e.Version != 1 || at.Before(e.AssessedAt):
		return blocked("evidence_invalid")
	}
	out.Selection = e.Selection.Status
	switch e.Selection.Status {
	case "not_observed":
		return blocked("quote_not_observed")
	case "failed":
		return blocked("quote_failed")
	case "invalid":
		return blocked("evidence_invalid")
	case "expired":
		return blocked("quote_expired")
	case "mismatch":
		return blocked("source_group_mismatch")
	case "supplier_declared", "receipt_confirmed":
	default:
		return blocked("source_group_unconfirmed")
	}
	switch {
	case e.Selection.GroupID != row.ExternalGroupID:
		return blocked("source_group_mismatch")
	case e.Selection.ExpiresAt == nil:
		return blocked("evidence_invalid")
	case !at.Before(*e.Selection.ExpiresAt):
		return blocked("quote_expired")
	case e.Models.Status == "invalid":
		return blocked("evidence_invalid")
	case e.Models.Status == "expired":
		return blocked("models_expired")
	case e.Models.Status != "declared":
		return blocked("models_unavailable")
	case e.Models.ExpiresAt == nil:
		return blocked("evidence_invalid")
	case !at.Before(*e.Models.ExpiresAt):
		return blocked("models_expired")
	}
	out.State = "scope_unconfirmed"
	if request.AccountID != row.AccountID {
		return blocked("account_scope_mismatch")
	}
	if request.PublicModel != request.Scope.Model || !billingApplicabilityScopeShapeKnown(request.Scope) {
		return blocked("request_scope_unconfirmed")
	}
	out.Reason = "model_scope_not_declared"
	// Stream is explicitly selected by the caller, then checked independently
	// by the native monitoring assessors. The price declaration does not imply
	// either stream mode was observed, nor does an excluded price block reading.
	for _, entry := range e.Models.Entries {
		if entry.Context != "all" || !entry.matchesScope(&request.Scope) {
			continue
		}
		out.State = "matching"
		out.Reason = "source_scope_matching"
		until := *e.Selection.ExpiresAt
		if e.Models.ExpiresAt.Before(until) {
			until = *e.Models.ExpiresAt
		}
		out.ValidUntil = &until
		break
	}
	return out
}
