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

type lineFailoverPreviousAccountKey struct{}

// WithLineFailoverPreviousAccount records the account whose upstream attempt
// just failed over (OpenAI and Claude paths). Non-positive IDs clear the hint.
func WithLineFailoverPreviousAccount(ctx context.Context, accountID int64) context.Context {
	if ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, lineFailoverPreviousAccountKey{}, accountID)
}

func lineFailoverPreviousAccountFromContext(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	id, _ := ctx.Value(lineFailoverPreviousAccountKey{}).(int64)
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
	return resolveLineFailoverOrderFromSnapshot(ctx, s.schedulerSnapshot, *groupID)
}

// resolveLineFailoverOrderFromSnapshot resolves the failed account's approved
// source groups for a product group; shared by the OpenAI and Claude paths.
func resolveLineFailoverOrderFromSnapshot(ctx context.Context, snapshot *SchedulerSnapshotService, groupID int64) *openAILineFailoverOrder {
	previous := lineFailoverPreviousAccountFromContext(ctx)
	if previous <= 0 {
		return nil
	}
	// Same reader as the profit gate: snapshot only, no repository fallback.
	read := procurementPolicyGroupReader(snapshot, nil, groupID)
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

// resolveGatewayLineFailoverOrder is the Claude/Gemini load-aware counterpart,
// gated by gateway.scheduling.line_failover_order_group_ids.
func (s *GatewayService) resolveGatewayLineFailoverOrder(ctx context.Context, groupID *int64) *openAILineFailoverOrder {
	if s == nil || s.cfg == nil || groupID == nil || !slices.Contains(s.cfg.Gateway.Scheduling.LineFailoverOrderGroupIDs, *groupID) {
		return nil
	}
	return resolveLineFailoverOrderFromSnapshot(ctx, s.schedulerSnapshot, *groupID)
}

// partitionLoads returns the load-aware selection phases: same-source first,
// then the rest. A single phase keeps the current behavior.
func (o *openAILineFailoverOrder) partitionLoads(loads []accountWithLoad) [][]accountWithLoad {
	if o == nil {
		return [][]accountWithLoad{loads}
	}
	var same, other []accountWithLoad
	for _, l := range loads {
		if l.account != nil && o.sharesSource(l.account.ID) {
			same = append(same, l)
		} else {
			other = append(other, l)
		}
	}
	if len(same) == 0 || len(other) == 0 {
		return [][]accountWithLoad{loads}
	}
	return [][]accountWithLoad{same, other}
}

// partitionAccounts stably moves same-source accounts ahead of the rest.
func (o *openAILineFailoverOrder) partitionAccounts(accounts []*Account) []*Account {
	if o == nil {
		return accounts
	}
	same := make([]*Account, 0, len(accounts))
	other := make([]*Account, 0, len(accounts))
	for _, acc := range accounts {
		if acc != nil && o.sharesSource(acc.ID) {
			same = append(same, acc)
		} else {
			other = append(other, acc)
		}
	}
	return append(same, other...)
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
