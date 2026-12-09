package service

import (
	"context"
	"slices"
	"time"
)

// Line-scoped failover ordering (T3). After a real upstream failover, accounts
// that share an approved source group with the failed account are tried first.
// It is a stable partition of the existing selection order: sticky, priority,
// BPS, compact and overflow ordering inside each partition are unchanged, and
// no candidate is added or removed. Disabled unless the product group is listed
// in gateway.openai_scheduler.line_failover_order_group_ids.

type openAILineFailoverPreviousAccountKey struct{}

// WithOpenAILineFailoverPreviousAccount records the account whose upstream
// attempt just failed over. Non-positive IDs clear the hint.
func WithOpenAILineFailoverPreviousAccount(ctx context.Context, accountID int64) context.Context {
	if ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, openAILineFailoverPreviousAccountKey{}, accountID)
}

func openAILineFailoverPreviousAccountFromContext(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	id, _ := ctx.Value(openAILineFailoverPreviousAccountKey{}).(int64)
	return id
}

func (s *OpenAIGatewayService) lineFailoverOrderEnabled(groupID *int64, platform string, imageCapability OpenAIImagesCapability) bool {
	if s == nil || s.cfg == nil || groupID == nil || (platform != PlatformOpenAI && platform != PlatformQwen) || imageCapability != "" {
		return false
	}
	return slices.Contains(s.cfg.Gateway.OpenAIScheduler.LineFailoverOrderGroupIDs, *groupID)
}

// openAILineFailoverOrder is the per-request ordering input; nil disables it.
type openAILineFailoverOrder struct {
	previousGroups []int64           // sorted source groups of the failed account
	accountGroups  map[int64][]int64 // approved account -> sorted source groups
}

func (s *OpenAIGatewayService) resolveLineFailoverOrder(ctx context.Context, groupID *int64, platform string, imageCapability OpenAIImagesCapability) *openAILineFailoverOrder {
	if !s.lineFailoverOrderEnabled(groupID, platform, imageCapability) {
		return nil
	}
	previous := openAILineFailoverPreviousAccountFromContext(ctx)
	if previous <= 0 {
		return nil
	}
	// Same reader as the OpenAI profit gate: snapshot only, no repository fallback.
	read := procurementPolicyGroupReader(s.schedulerSnapshot, nil, *groupID)
	if read == nil {
		return nil
	}
	group, err := read(ctx)
	if err != nil || group == nil || group.ProcurementSources == nil ||
		group.ProcurementSources.ValidateFor(group.ID, group.ProcurementPolicy) != nil {
		return nil
	}
	groups := group.ProcurementSources.AccountSourceGroups[previous]
	if len(groups) == 0 {
		return nil
	}
	return &openAILineFailoverOrder{previousGroups: groups, accountGroups: group.ProcurementSources.AccountSourceGroups}
}

func (o *openAILineFailoverOrder) sharesSource(accountID int64) bool {
	for _, g := range o.accountGroups[accountID] {
		if _, ok := slices.BinarySearch(o.previousGroups, g); ok {
			return true
		}
	}
	return false
}

// split stably partitions candidates into same-source and other; ok is false
// when the order is disabled or either side would be empty.
// split stably partitions candidates into same-source and the rest. A
// same-source account matched by demote (degraded, e.g. sticky-escape error
// rate or TTFT) joins the rest: it stays a candidate but loses line priority.
func (o *openAILineFailoverOrder) split(order []openAIAccountCandidateScore, demote func(accountID int64) bool) (same, other []openAIAccountCandidateScore, ok bool) {
	if o == nil || len(order) < 2 {
		return nil, nil, false
	}
	same = make([]openAIAccountCandidateScore, 0, len(order))
	other = make([]openAIAccountCandidateScore, 0, len(order))
	for _, c := range order {
		if c.account != nil && o.sharesSource(c.account.ID) && (demote == nil || !demote(c.account.ID)) {
			same = append(same, c)
		} else {
			other = append(other, c)
		}
	}
	return same, other, len(same) > 0 && len(other) > 0
}

// apply stably moves same-source candidates ahead of the rest.
func (o *openAILineFailoverOrder) apply(order []openAIAccountCandidateScore) []openAIAccountCandidateScore {
	same, other, ok := o.split(order, nil)
	if !ok {
		return order
	}
	return append(same, other...)
}

// buildOpenAISelectionOrder partitions candidates before ranking so top-K
// truncation cannot drop same-source accounts; each partition keeps the full
// ranked ordering (BPS, compact, priority, weighted, sticky).
func (s *defaultOpenAIAccountScheduler) buildOpenAISelectionOrder(req OpenAIAccountScheduleRequest, plan openAIAccountLoadPlan) []openAIAccountCandidateScore {
	now, escapeCfg := time.Now(), s.service.openAIStickyEscapeConfig()
	same, other, ok := req.lineFailoverOrder.split(plan.candidates, func(accountID int64) bool {
		_, _, _, degraded := s.shouldEscapeStickyAccountAt(accountID, now, escapeCfg)
		return degraded
	})
	if !ok {
		return s.buildOpenAIRankedSelectionOrder(req, plan)
	}
	first, rest := plan, plan
	first.candidates, first.staleSnapshotCompactRetry = same, nil
	rest.candidates = other
	return append(s.buildOpenAIRankedSelectionOrder(req, first), s.buildOpenAIRankedSelectionOrder(req, rest)...)
}
