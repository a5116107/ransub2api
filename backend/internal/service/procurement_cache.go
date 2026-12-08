package service

import (
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/tidwall/gjson"
)

type anthropicMessagesCacheAffinityCandidateKey struct{}

type anthropicMessagesCacheAffinityCandidate struct {
	groupID   int64
	supported bool
}

// WithAnthropicMessagesCacheAffinityCandidate keeps only the original group and
// a text-stream classification, not prompts or predicted upstream options. The
// final send gate still derives scope from the physical upstream request.
func WithAnthropicMessagesCacheAffinityCandidate(ctx context.Context, groupID *int64, request *http.Request, payload []byte) context.Context {
	candidate := anthropicMessagesCacheAffinityCandidate{}
	if _, authorized := requestGatewaySelection(ctx, groupID, PlatformAnthropic); authorized {
		candidate.groupID = *groupID
		fields, valid := availabilityJSONObject(gjson.ParseBytes(payload))
		if valid && !fields["tools"].Exists() && !fields["tool_choice"].Exists() {
			scope := availabilityScopeForRequest(request, payload)
			candidate.supported = scope != nil && scope.Protocol == "messages_http" && scope.Capability == "text" && scope.Stream && upstreamCacheProbeScopeKnown(*scope)
		}
	}
	return context.WithValue(ctx, anthropicMessagesCacheAffinityCandidateKey{}, candidate)
}

func deferAnthropicCacheSessionBinding(ctx context.Context, groupID *int64, account *Account) bool {
	gate, _ := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
	candidate, ok := ctx.Value(anthropicMessagesCacheAffinityCandidateKey{}).(anthropicMessagesCacheAffinityCandidate)
	return ok && candidate.supported && groupID != nil && candidate.groupID == *groupID &&
		gate != nil && !gate.configUnavailable && gate.groupID == *groupID && gate.platform == PlatformAnthropic &&
		account != nil && account.ID > 0 && account.Platform == PlatformAnthropic && account.Type == AccountTypeAPIKey &&
		!account.IsShadow() && !account.HasManagedOpenAIConnections() &&
		gate.procurementPolicy != nil && gate.procurementPolicy.Validate() == nil && procurementCacheRequired(gate.procurementPolicy)
}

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
	if run.AccountID != account.ID || !billingApplicabilityScopeShapeKnown(scope) || len(run.Rounds) == 0 || run.Rounds[0].Scope == nil {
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

// Cache-required products retain healthy affinity independently of the optional
// global scoring policy. This is an ingress preference, never evidence or send
// permission; the existing account, scope and post-slot gates remain mandatory.
func procurementPreservesSession(ctx context.Context, groupID *int64) bool {
	gate, _ := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
	if groupID == nil || gate == nil || gate.configUnavailable || gate.groupID != *groupID || gate.platform != PlatformOpenAI ||
		gate.procurementPolicy == nil || gate.procurementPolicy.Validate() != nil || !procurementCacheRequired(gate.procurementPolicy) {
		return false
	}
	candidate, _ := ctx.Value(upstreamBillingCandidateKey{}).(upstreamBillingCandidate)
	return candidate.policyKnown && candidate.scope != nil && slices.Contains([]string{"responses_http", "chat_http"}, candidate.scope.Protocol) &&
		candidate.scope.Capability == "text" && candidate.scope.Stream && billingApplicabilityScopeShapeKnown(*candidate.scope)
}

// DeferAnthropicCacheSessionBinding prevents a candidate from replacing a
// healthy cache-product binding before its native Messages request completes.
func (s *GatewayService) DeferAnthropicCacheSessionBinding(ctx context.Context, groupID *int64, account *Account) bool {
	return deferAnthropicCacheSessionBinding(ctx, groupID, account)
}

// CommitAnthropicCacheSessionBinding publishes a successful text-stream
// takeover only while the request-start binding remains current. Production
// Redis implements the atomic swap; caches without that capability keep the
// prior binding rather than accepting a racy read-then-write fallback.
func (s *GatewayService) CommitAnthropicCacheSessionBinding(ctx context.Context, groupID *int64, sessionHash string, expectedAccountID int64, account *Account) (bool, error) {
	if !deferAnthropicCacheSessionBinding(ctx, groupID, account) {
		return false, nil
	}
	if sessionHash == "" || expectedAccountID < 0 || s == nil || s.cache == nil {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	cache, ok := s.cache.(interface {
		CompareAndSwapSessionAccountID(context.Context, int64, SessionAccountBindingSwap) (bool, error)
	})
	if !ok {
		return false, errors.New("gateway cache does not support atomic session account swaps")
	}
	return cache.CompareAndSwapSessionAccountID(ctx, derefGroupID(groupID), SessionAccountBindingSwap{
		SessionHash: sessionHash, ExpectedAccountID: expectedAccountID, AccountID: account.ID, TTL: stickySessionTTL,
	})
}

func procurementCacheEvidenceCurrent(e *ProcurementCacheScopeEvidence, at time.Time) bool {
	return e != nil && e.Version == 1 && e.AccountID > 0 && e.PlanID > 0 && e.ResultID > 0 && e.State == "current" && e.Reason == "observation_current" &&
		e.Source == "synthetic_upstream_reported_usage" && !at.IsZero() && e.EvaluatedAt.Equal(at) && e.ValidUntil != nil && e.ValidUntil.After(at) &&
		e.Scope.ConnectionScope == "" && e.Scope.Stream && upstreamCacheProbeScopeKnown(e.Scope) &&
		slices.Contains([]string{"responses_http", "responses_ws_v2", "chat_http", "messages_http", "gemini_http"}, e.Scope.Protocol) &&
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
