package service

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
)

// Only the original evidence authority may project a current observation.
// Regions without that authority remain unconfirmed; they never query primary.
type ProcurementCacheScopeEvidenceReader interface {
	ReadProcurementCacheScopeEvidence(context.Context, *Account, AvailabilityRequestScope) (*ProcurementCacheScopeEvidence, error)
}

type ProcurementCacheScopeEvidence struct {
	Version        int                      `json:"version"`
	AccountID      int64                    `json:"account_id"`
	Scope          AvailabilityRequestScope `json:"scope"`
	State          string                   `json:"state"`
	Reason         string                   `json:"reason"`
	Source         string                   `json:"source"`
	EvaluatedAt    time.Time                `json:"evaluated_at"`
	ValidUntil     *time.Time               `json:"valid_until"`
	PlanID         int64                    `json:"plan_id"`
	ResultID       int64                    `json:"result_id"`
	WarmRounds     int                      `json:"warm_rounds"`
	TokenHitRate   *float64                 `json:"token_hit_rate"`
	RequestHitRate *float64                 `json:"request_hit_rate"`
}

// Currentness, private route binding and latest-attempt precedence are resolved
// in the original SQL snapshot before this projection, not from public history.
func AssessProcurementCacheScopeEvidence(account *Account, scope AvailabilityRequestScope, result *ScheduledTestResult, at time.Time) *ProcurementCacheScopeEvidence {
	scope.ConnectionScope = ""
	out := &ProcurementCacheScopeEvidence{Version: 1, Scope: scope, State: "unknown", Reason: "measurement_unconfirmed", Source: "synthetic_upstream_reported_usage", EvaluatedAt: at}
	if account == nil {
		return out
	}
	out.AccountID = account.ID
	if result == nil || result.PelicanConfig == nil || result.PelicanConfig.CacheProbeResult == nil {
		return out
	}
	out.PlanID, out.ResultID = result.PlanID, result.ID
	validity, run := result.CacheProbeValidity, result.PelicanConfig.CacheProbeResult
	if validity == nil || validity.Version != 2 || !validity.EvaluatedAt.Equal(at) {
		return out
	}
	out.Reason = validity.Reason
	if validity.State != "current" || validity.Reason != "observation_current" || validity.ValidUntil == nil || !validity.ValidUntil.After(at) ||
		validity.Route == nil || validity.Route.Status != "matching" || validity.Route.Reason != "route_matches" {
		return out
	}
	if run.AccountID != account.ID || !procurementCacheScopeShapeKnown(scope) || len(run.Rounds) == 0 || run.Rounds[0].Scope == nil {
		out.Reason = "scope_unconfirmed"
		return out
	}
	for _, round := range run.Rounds {
		if round.Scope == nil || *round.Scope != scope {
			out.Reason = "scope_unconfirmed"
			return out
		}
	}
	out.State, out.Reason, out.ValidUntil = "current", "observation_current", validity.ValidUntil
	out.WarmRounds, out.TokenHitRate, out.RequestHitRate = run.ObservedWarmRounds, run.TokenHitRate, run.RequestHitRate
	return out
}

// Native Google cache observations do not expand the answer/price contracts.
// Reconstruct only the canonical scope shape; its opaque options digest still
// requires the repository's current private physical-route proof.
func procurementCacheScopeShapeKnown(scope AvailabilityRequestScope) bool {
	if scope.Protocol != "gemini_http" {
		return availabilityEvidenceScopeShapeKnown(scope)
	}
	digest, err := hex.DecodeString(scope.ProtocolOptions)
	if err != nil || len(digest) != 32 || len(scope.ProtocolOptions) != 64 || strings.ToLower(scope.ProtocolOptions) != scope.ProtocolOptions {
		return false
	}
	body := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "scope"}}}}}
	if scope.ThinkingMode != "" {
		thinking := map[string]any{}
		switch scope.ThinkingMode {
		case "level":
			thinking["thinkingLevel"] = scope.ReasoningEffort
		case "budget":
			thinking["thinkingBudget"] = scope.ThinkingBudget
		default:
			return false
		}
		body["generationConfig"] = map[string]any{"thinkingConfig": thinking}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return false
	}
	action := "generateContent"
	if scope.Stream {
		action = "streamGenerateContent?alt=sse"
	}
	request, err := http.NewRequest(http.MethodPost, "https://scope.invalid/v1beta/models/"+scope.Model+":"+action, nil)
	if err != nil {
		return false
	}
	parsed := availabilityScopeForRequest(request, payload)
	if parsed == nil {
		return false
	}
	parsed.ProtocolOptions = scope.ProtocolOptions
	return *parsed == scope
}

func procurementCacheReader(snapshot *SchedulerSnapshotService, repo GroupRepository) ProcurementCacheScopeEvidenceReader {
	if snapshot != nil {
		if snapshot.localSnapshotReader != nil {
			reader, _ := snapshot.localSnapshotReader.(ProcurementCacheScopeEvidenceReader)
			return reader
		}
		repo = snapshot.groupRepo
	}
	reader, _ := repo.(ProcurementCacheScopeEvidenceReader)
	return reader
}

func procurementCacheRequired(policy *ProcurementPolicy) bool {
	return policy != nil && policy.Cache != nil && policy.Cache.Mode == "current_probe"
}

func procurementCacheEvidenceCurrent(e *ProcurementCacheScopeEvidence, at time.Time) bool {
	return e != nil && e.Version == 1 && e.AccountID > 0 && e.PlanID > 0 && e.ResultID > 0 && e.State == "current" && e.Reason == "observation_current" &&
		e.Source == "synthetic_upstream_reported_usage" && !at.IsZero() && e.EvaluatedAt.Equal(at) && e.ValidUntil != nil && e.ValidUntil.After(at) &&
		e.Scope.ConnectionScope == "" && e.Scope.Capability == "text" && e.Scope.Stream && procurementCacheScopeShapeKnown(e.Scope) &&
		slices.Contains([]string{"responses_http", "chat_http", "messages_http", "gemini_http"}, e.Scope.Protocol) &&
		e.WarmRounds >= 1 && e.WarmRounds <= 5 && validProcurementCacheRatio(e.TokenHitRate) && validProcurementCacheRatio(e.RequestHitRate)
}

func validProcurementCacheRatio(value *float64) bool {
	return value != nil && !math.IsNaN(*value) && !math.IsInf(*value, 0) && *value >= 0 && *value <= 1
}

func procurementCacheReason(requirement *domain.ProcurementCacheRequirement, e *ProcurementCacheScopeEvidence, at time.Time) string {
	if requirement.Validate() != nil || requirement.Mode != "current_probe" || !procurementCacheEvidenceCurrent(e, at) {
		return "procurement_cache_unavailable"
	}
	if e.WarmRounds < *requirement.MinWarmRounds {
		return "procurement_cache_unavailable"
	}
	if *e.TokenHitRate < *requirement.MinTokenHitRate {
		return "procurement_cache_failed"
	}
	return ""
}

type procurementCacheEntry struct {
	evidence  *ProcurementCacheScopeEvidence
	expiresAt time.Time
}

func procurementCacheScopeVetoReason(ctx context.Context, gate *openAIProfitControlGate, account *Account, scope *AvailabilityRequestScope) string {
	if gate == nil || !procurementCacheRequired(gate.procurementPolicy) {
		return ""
	}
	if gate.procurementPolicy.Validate() != nil || account == nil || scope == nil || gate.cacheReader == nil {
		return "procurement_cache_unavailable"
	}
	normalized := *scope
	normalized.ConnectionScope = ""
	key := procurementEvidenceCacheKey{AccountID: account.ID, Route: AccountRouteFingerprint(account), Scope: normalized}
	var entry procurementCacheEntry
	if gate.cacheEvidence != nil {
		if cached, ok := gate.cacheEvidence.Load(key); ok {
			entry, _ = cached.(procurementCacheEntry)
		}
	}
	if entry.evidence == nil {
		started := time.Now()
		readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		evidence, err := gate.cacheReader.ReadProcurementCacheScopeEvidence(readCtx, account, normalized)
		cancel()
		if err != nil || evidence == nil {
			return "procurement_cache_unavailable"
		}
		entry.evidence = evidence
		if evidence.ValidUntil != nil {
			entry.expiresAt = started.Add(evidence.ValidUntil.Sub(evidence.EvaluatedAt))
		}
		if gate.cacheEvidence != nil {
			gate.cacheEvidence.Store(key, entry)
		}
	}
	e := entry.evidence
	if !entry.expiresAt.After(time.Now()) || e.AccountID != account.ID || e.Scope != normalized {
		return "procurement_cache_unavailable"
	}
	return procurementCacheReason(gate.procurementPolicy.Cache, e, e.EvaluatedAt)
}

func procurementCacheCandidateVetoReason(ctx context.Context, account *Account) string {
	gate, _ := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
	if gate == nil || !procurementCacheRequired(gate.procurementPolicy) {
		return ""
	}
	if actual, present := ctx.Value(procurementActualScopeKey{}).(func() *AvailabilityRequestScope); present {
		if confirmed, ok := ctx.Value(procurementQualityWireConfirmedKey{}).(func() bool); ok && !confirmed() {
			return "procurement_cache_unavailable"
		}
		fresh := *gate
		fresh.cacheEvidence = nil
		if prepared, _ := ctx.Value(procurementPreparedAccountKey{}).(*Account); prepared != nil {
			account = prepared
		}
		return procurementCacheScopeVetoReason(ctx, &fresh, account, actual())
	}
	return upstreamCandidateScopeVetoReason(ctx, account, func(scope *AvailabilityRequestScope) string {
		if scope == nil {
			return "" // A conversion is verified against the final physical request.
		}
		return procurementCacheScopeVetoReason(ctx, gate, account, scope)
	})
}

type ProcurementCachePreview struct {
	Version     int                                 `json:"version"`
	State       string                              `json:"state"`
	Reason      string                              `json:"reason"`
	Requirement *domain.ProcurementCacheRequirement `json:"requirement"`
	Evidence    *ProcurementCacheScopeEvidence      `json:"evidence"`
}

func ProcurementCache(policy *ProcurementPolicy, evidence *ProcurementCacheScopeEvidence, at time.Time) *ProcurementCachePreview {
	if !procurementCacheRequired(policy) {
		return nil
	}
	out := &ProcurementCachePreview{Version: 1, State: "unknown", Reason: "cache_unavailable", Requirement: policy.Clone().Cache, Evidence: evidence}
	if policy.Validate() != nil {
		return out
	}
	switch procurementCacheReason(policy.Cache, evidence, at) {
	case "":
		out.State, out.Reason = "pass", "cache_passed"
	case "procurement_cache_failed":
		out.State, out.Reason = "fail", "cache_failed"
	}
	return out
}
