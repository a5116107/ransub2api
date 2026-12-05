package service

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var ErrProcurementPolicyConflict = infraerrors.Conflict("GROUP_PROCUREMENT_POLICY_CONFLICT", "procurement policy changed; review the latest policy before saving")
var ErrProcurementPolicyInvalid = infraerrors.BadRequest("INVALID_GROUP_PROCUREMENT_POLICY", "procurement policy requires a complete supported version, the current revision, an exact nonempty interval, explicit sources/buckets, quality for version 4+, availability for version 5+, explicit source_group_ids for version 6+, a pinned evidence_template for version 7+, explicit text_cost for version 8+ and explicit model_behavior for version 9+ and explicit cache for version 10")

// PrepareProcurementPolicyUpdate validates the original full contract and CAS
// revision for both native saves and read-only policy simulations. It writes nothing.
func PrepareProcurementPolicyUpdate(raw json.RawMessage, current *ProcurementPolicy) (*ProcurementPolicy, *int64, error) {
	if len(raw) == 0 {
		return current.Clone(), nil, nil
	}
	var draft *ProcurementPolicy
	if len(raw) > 32768 || json.Unmarshal(raw, &draft) != nil || draft.ValidateDraft() != nil {
		return nil, nil, ErrProcurementPolicyInvalid
	}
	expected := int64(0)
	if current != nil {
		if current.Validate() != nil {
			return nil, nil, ErrProcurementPolicyInvalid
		}
		expected = current.Revision
	}
	if draft.Revision != expected {
		return nil, nil, ErrProcurementPolicyConflict
	}
	// Check concurrency first so an older range-only draft can review the
	// newly added source contract through the normal 409 recovery flow.
	// At the current revision, clearing sources still requires explicit v2 null.
	if current != nil && draft.Version < current.Version {
		return nil, nil, ErrProcurementPolicyInvalid
	}
	if expected == domain.MaxProcurementPolicyRevision {
		return nil, nil, ErrProcurementPolicyInvalid
	}
	return draft.WithRevision(expected + 1), &expected, nil
}

func procurementPolicyVetoReason(policy *ProcurementPolicy, catalog *domain.ProcurementCatalog, account *Account, rate float64, sources *domain.ProcurementSourceSnapshot, groupID int64) string {
	allowed, err := policy.ContainsRate(rate)
	if err != nil {
		return openAIProfitFilterReasonProcurementUnavailable
	}
	if !allowed {
		return openAIProfitFilterReasonProcurementRange
	}
	if account == nil {
		return openAIProfitFilterReasonProcurementUnavailable
	}
	allowed, err = policy.AllowsAccount(account.ID)
	if err != nil {
		return openAIProfitFilterReasonProcurementUnavailable
	}
	if !allowed {
		return openAIProfitFilterReasonProcurementSource
	}
	allowed, err = policy.AllowsSourceAccount(groupID, account.ID, sources)
	if err != nil {
		return openAIProfitFilterReasonProcurementUnavailable
	}
	if !allowed {
		return openAIProfitFilterReasonProcurementSource
	}
	if policy != nil && policy.Buckets != nil && policy.Buckets.Codes != nil {
		if catalog.Validate() != nil {
			return openAIProfitFilterReasonProcurementCatalog
		}
		for _, code := range policy.Buckets.Codes {
			if !slices.ContainsFunc(catalog.Buckets, func(b domain.ProcurementBucket) bool { return b.Code == code }) {
				return openAIProfitFilterReasonProcurementCatalog
			}
		}
		bucket, err := catalog.ClassifyRate(rate)
		if err != nil {
			return openAIProfitFilterReasonProcurementCatalog
		}
		if bucket == nil || !slices.Contains(policy.Buckets.Codes, bucket.Code) {
			return openAIProfitFilterReasonProcurementBucket
		}
	}
	return ""
}

func procurementPolicyGroupReader(snapshot *SchedulerSnapshotService, repo GroupRepository, id int64) func(context.Context) (*Group, error) {
	if snapshot != nil {
		// This method already selects the regional snapshot or authoritative
		// primary repository. Do not add a regional database fallback.
		return func(ctx context.Context) (*Group, error) { return snapshot.GetGroupByIDLite(ctx, id) }
	}
	if repo != nil {
		return func(ctx context.Context) (*Group, error) { return repo.GetByIDLite(ctx, id) }
	}
	return nil
}

// Refresh only the procurement constraint. The request's sale price, margin
// threshold and pricing instant remain immutable. Never mutate a shared gate.
func openAIProfitControlLatestPolicyVetoReason(ctx context.Context, account *Account) (bool, string) {
	gate, _ := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
	if gate == nil || account == nil || gate.configUnavailable {
		return openAIProfitControlVetoReason(ctx, account)
	}
	deny := func() (bool, string) {
		openAIProfitControlObserverInstance.recordVeto(gate.groupID, gate.platform, gate.threshold, openAIProfitFilterReasonProcurementUnavailable)
		return true, openAIProfitFilterReasonProcurementUnavailable
	}
	if gate.procurementGroup == nil {
		if gate.procurementPolicy != nil {
			return deny()
		}
		return openAIProfitControlVetoReason(ctx, account)
	}
	readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	group, err := gate.procurementGroup(readCtx)
	cancel()
	if err != nil || group == nil || group.ID != gate.groupID || group.Platform != gate.platform {
		return deny()
	}
	latest := *gate
	latest.qualityCache = nil
	latest.cacheEvidence = nil
	latest.availabilityCache = nil
	latest.procurementPolicy = group.ProcurementPolicy.Clone()
	latest.procurementCatalog = group.ProcurementCatalog.Clone()
	latest.procurementSources = group.ProcurementSources.Clone()
	if latest.procurementPolicy != nil && latest.procurementPolicy.Validate() != nil {
		return deny()
	}
	return openAIProfitControlVetoReason(context.WithValue(ctx, openAIProfitControlGateCtxKey{}, &latest), account)
}
