package service

import (
	"context"
	"net/http"
	"time"
)

// The existing SQL evidence reader owns rule/route/fault currentness. Regions
// without this authority fail closed rather than calling the primary database.
type QualityScopeEvidenceReader interface {
	ReadQualityScopeEvidence(context.Context, *Account, AvailabilityRequestScope) (*QualityScopeEvidence, error)
}

type ModelBehaviorScopeEvidenceReader interface {
	ReadModelBehaviorScopeEvidence(context.Context, *Account, AvailabilityRequestScope) (*QualityScopeEvidence, error)
}

func procurementQualityReader(snapshot *SchedulerSnapshotService, repo GroupRepository) QualityScopeEvidenceReader {
	if snapshot != nil {
		if snapshot.localSnapshotReader != nil {
			reader, _ := snapshot.localSnapshotReader.(QualityScopeEvidenceReader)
			return reader
		}
		repo = snapshot.groupRepo
	}
	reader, _ := repo.(QualityScopeEvidenceReader)
	return reader
}

func procurementQualityRequired(gate *openAIProfitControlGate) bool {
	return gate != nil && gate.procurementPolicy != nil && gate.procurementPolicy.Quality == "current_answer"
}

type procurementEvidenceCacheKey struct {
	AccountID int64
	Route     [32]byte
	Scope     AvailabilityRequestScope
}

func procurementQualityScopeVetoReason(ctx context.Context, gate *openAIProfitControlGate, account *Account, scope *AvailabilityRequestScope) string {
	if !procurementQualityRequired(gate) {
		return ""
	}
	if scope != nil {
		normalized := *scope
		normalized.ConnectionScope = ""
		scope = &normalized
	}
	scopeKnown := billingApplicabilityScopeShapeKnown
	if gate.procurementPolicy.ModelBehavior == "answer_fingerprint" {
		scopeKnown = modelBehaviorScopeShapeKnown
	}
	if gate.procurementPolicy.Validate() != nil || account == nil || scope == nil || !scopeKnown(*scope) || gate.qualityReader == nil {
		return "procurement_quality_unavailable"
	}
	key := procurementEvidenceCacheKey{AccountID: account.ID, Route: AccountRouteFingerprint(account), Scope: *scope}
	var evidence *QualityScopeEvidence
	var expiresAt time.Time
	if gate.qualityCache != nil {
		if cached, ok := gate.qualityCache.Load(key); ok {
			if entry, valid := cached.(procurementQualityCacheEntry); valid {
				evidence, expiresAt = entry.evidence, entry.expiresAt
			}
		}
	}
	if evidence == nil {
		startedAt := time.Now()
		readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		var err error
		if gate.procurementPolicy.ModelBehavior == "answer_fingerprint" {
			reader, ok := gate.qualityReader.(ModelBehaviorScopeEvidenceReader)
			if !ok {
				cancel()
				return "procurement_model_behavior_unavailable"
			}
			evidence, err = reader.ReadModelBehaviorScopeEvidence(readCtx, account, *scope)
		} else {
			evidence, err = gate.qualityReader.ReadQualityScopeEvidence(readCtx, account, *scope)
		}
		cancel()
		if err != nil || evidence == nil {
			return "procurement_quality_unavailable"
		}
		if evidence.ValidUntil != nil {
			expiresAt = startedAt.Add(evidence.ValidUntil.Sub(evidence.EvaluatedAt))
		}
		if gate.procurementPolicy.ModelBehavior == "answer_fingerprint" && evidence.ModelBehavior != nil && evidence.ModelBehavior.ValidUntil != nil {
			until := startedAt.Add(evidence.ModelBehavior.ValidUntil.Sub(evidence.EvaluatedAt))
			if until.Before(expiresAt) {
				expiresAt = until
			}
		}
		if gate.qualityCache != nil {
			gate.qualityCache.Store(key, procurementQualityCacheEntry{evidence: evidence, expiresAt: expiresAt})
		}
	}
	if !expiresAt.After(time.Now()) {
		return "procurement_quality_unavailable"
	}
	if reason := procurementAnswerQualityReason(evidence, evidence.EvaluatedAt); reason != "" {
		return reason
	}
	if gate.procurementPolicy.ModelBehavior == "answer_fingerprint" {
		behavior := evidence.ModelBehavior
		if behavior == nil || behavior.AccountID != account.ID || behavior.Scope == nil || *behavior.Scope != *scope {
			return "procurement_model_behavior_unavailable"
		}
		return procurementModelBehaviorReason(evidence, evidence.EvaluatedAt)
	}
	return ""
}

func procurementModelBehaviorReason(evidence *QualityScopeEvidence, at time.Time) string {
	if evidence == nil || evidence.ModelIdentity != "unknown" || !evidence.EvaluatedAt.Equal(at) {
		return "procurement_model_behavior_unavailable"
	}
	b := evidence.ModelBehavior
	if b == nil || b.Version != 1 || b.AccountID <= 0 || b.Scope == nil || !modelBehaviorScopeShapeKnown(*b.Scope) || b.Scope.ConnectionScope != "" ||
		b.ModelIdentity != "unknown" || !b.EvaluatedAt.Equal(at) || b.ValidUntil == nil || !b.ValidUntil.After(at) {
		return "procurement_model_behavior_unavailable"
	}
	if b.Status == "fail" && (b.Reason == "answer_incorrect" && b.AnswerState == "fail" && procurementAnswerQualityReason(evidence, at) == "procurement_quality_failed" ||
		b.Reason == "fingerprint_different" && b.FingerprintState == "different" && b.FingerprintPlanID > 0 && b.FingerprintResultID > 0) {
		return "procurement_model_behavior_failed"
	}
	if b.Status == "pass" && b.Reason == "answer_fingerprint_passed" && b.AnswerState == "pass" && b.FingerprintState == "consistent" &&
		b.FingerprintPlanID > 0 && b.FingerprintResultID > 0 && procurementAnswerQualityReason(evidence, at) == "" && !b.ValidUntil.After(*evidence.ValidUntil) {
		return ""
	}
	return "procurement_model_behavior_unavailable"
}

type procurementQualityCacheEntry struct {
	evidence  *QualityScopeEvidence
	expiresAt time.Time
}

func procurementAnswerQualityReason(evidence *QualityScopeEvidence, at time.Time) string {
	if evidence == nil || evidence.Version != 1 || evidence.EvaluatedAt.IsZero() || !evidence.EvaluatedAt.Equal(at) || evidence.ValidUntil == nil || !evidence.ValidUntil.After(at) {
		return "procurement_quality_unavailable"
	}
	if evidence.Status == "fail" {
		return "procurement_quality_failed"
	}
	if evidence.Status != "pass" || evidence.Reason != "all_rules_passed" || evidence.RuleCount < 1 || evidence.ConfirmedRules != evidence.RuleCount || evidence.Samples < 1 || evidence.ValidSamples != evidence.Samples {
		return "procurement_quality_unavailable"
	}
	return ""
}

func procurementQualityCandidateVetoReason(ctx context.Context, account *Account) string {
	gate, _ := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
	if !procurementQualityRequired(gate) {
		return ""
	}
	if actual, present := ctx.Value(procurementActualScopeKey{}).(func() *AvailabilityRequestScope); present {
		if confirmed, ok := ctx.Value(procurementQualityWireConfirmedKey{}).(func() bool); ok && !confirmed() {
			return "procurement_quality_unavailable"
		}
		fresh := *gate
		fresh.qualityCache = nil
		prepared, _ := ctx.Value(procurementPreparedAccountKey{}).(*Account)
		if prepared != nil {
			account = prepared
		}
		return procurementQualityScopeVetoReason(ctx, &fresh, account, actual())
	}
	return upstreamCandidateScopeVetoReason(ctx, account, func(scope *AvailabilityRequestScope) string {
		if scope == nil {
			return "" // Unknown conversion is checked at the actual send boundary.
		}
		return procurementQualityScopeVetoReason(ctx, gate, account, scope)
	})
}

type ProcurementAnswerQualityPreview struct {
	Version  int    `json:"version"`
	Required bool   `json:"required"`
	State    string `json:"state"`
}

func ProcurementAnswerQuality(policy *ProcurementPolicy, evidence *QualityScopeEvidence, at time.Time) *ProcurementAnswerQualityPreview {
	out := &ProcurementAnswerQualityPreview{Version: 1, State: "not_required"}
	if policy == nil || policy.Quality != "current_answer" {
		return out
	}
	out.Required = true
	switch procurementAnswerQualityReason(evidence, at) {
	case "":
		out.State = "pass"
	case "procurement_quality_failed":
		out.State = "fail"
	default:
		out.State = "unknown"
	}
	return out
}

func ProcurementModelBehavior(policy *ProcurementPolicy, evidence *QualityScopeEvidence, at time.Time) *ProcurementAnswerQualityPreview {
	if policy == nil || policy.ModelBehavior != "answer_fingerprint" {
		return nil
	}
	out := &ProcurementAnswerQualityPreview{Version: 1, Required: true, State: "unknown"}
	if policy.Validate() != nil {
		return out
	}
	switch procurementModelBehaviorReason(evidence, at) {
	case "":
		out.State = "pass"
	case "procurement_model_behavior_failed":
		out.State = "fail"
	}
	return out
}

// A present nil scope is an unconfirmed physical request, not permission to
// fall back to candidate metadata or a previous WS turn.
type procurementActualScopeKey struct{}
type procurementPreparedAccountKey struct{}
type procurementQualityWireConfirmedKey struct{}

func withProcurementHTTPRequest(request *http.Request, account *Account) *http.Request {
	ctx := request.Context()
	if !gatewayProfitControlGateActive(ctx) {
		return request
	}
	ctx = context.WithValue(ctx, procurementPreparedAccountKey{}, account)
	if nativeHTTP, known := ctx.Value(procurementPhysicalHTTPKey{}).(bool); !known || nativeHTTP {
		ctx = context.WithValue(ctx, procurementPhysicalHTTPKey{}, true)
	}
	ctx = context.WithValue(ctx, procurementQualityWireConfirmedKey{}, func() bool {
		proxy := ""
		if account != nil && account.Proxy != nil {
			proxy = account.Proxy.URL()
		}
		if account != nil && account.IsAnthropic() {
			// This is physical identity association only. The actual scope and
			// latest product policy are still checked independently at the send.
			return configuredAPIKeyRouteForRequest(account, request, proxy) != nil
		}
		return qualityRouteForRequest(account, request, proxy) != nil
	})
	ctx = context.WithValue(ctx, procurementActualScopeKey{}, func() *AvailabilityRequestScope {
		if payload, ok := availabilityRequestPayload(request); ok {
			return availabilityScopeForAccount(availabilityScopeForRequest(request, payload), request, account)
		}
		return nil
	})
	// The lazy reader must restore the same request body the transport will send,
	// not an earlier shallow copy that would leave the outbound body consumed.
	request = request.WithContext(ctx)
	return request
}
