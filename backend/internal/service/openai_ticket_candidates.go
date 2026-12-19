package service

import (
	"context"
	"fmt"
)

// sched:meta intentionally omits ticket identities and supplier declarations.
// Restore both in the same bounded read before candidate vetoes and TopK.
func (s *OpenAIGatewayService) listSchedulableAccountsForRequest(
	ctx context.Context, groupID *int64, platform, requestedModel string,
	requireCompact bool, excludedIDs map[int64]struct{},
) ([]Account, error) {
	accounts, err := s.listSchedulableAccounts(ctx, groupID, platform)
	if err != nil || s.schedulerSnapshot == nil || len(accounts) == 0 {
		return accounts, err
	}
	tickets := s.openAICodexTicketEnabledContext(ctx) && s.openAICodexTicketConfig().FailClosed
	gate, _ := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
	strictCost := gate.requiresTextCost()
	if !tickets && !strictCost {
		return accounts, nil
	}
	ids := make([]int64, 0, len(accounts))
	hydrate := make(map[int64]struct{})
	for i := range accounts {
		account := &accounts[i]
		if _, excluded := excludedIDs[account.ID]; excluded {
			continue
		}
		if !account.IsSchedulable() || account.gatewayProtocolSource != nil {
			continue
		}
		needed := strictCost && account.IsOpenAIApiKey()
		if !needed && tickets && isOpenAICodexTicketAccount(account) {
			model := s.openAICodexTicketOutboundModel(account, requestedModel, requireCompact)
			needed = isOpenAICodexTicketAccount(account, model) && s.openAICodexTicketGatedModel(model)
		}
		if !needed {
			continue
		}
		if _, exists := hydrate[account.ID]; !exists {
			ids = append(ids, account.ID)
			hydrate[account.ID] = struct{}{}
		}
	}
	if len(ids) == 0 {
		return accounts, nil
	}
	full, err := s.schedulerSnapshot.GetAccounts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("candidate scheduling state unavailable: %w", err)
	}
	result := make([]Account, 0, len(accounts))
	for i := range accounts {
		account := &accounts[i]
		if _, needed := hydrate[account.ID]; needed {
			detail := full[account.ID]
			if detail == nil || detail.ID != account.ID || detail.Platform != account.Platform || detail.Type != account.Type ||
				!detail.IsSchedulable() || !s.openAIAccountMatchesRequestGroup(ctx, detail, groupID) {
				continue
			}
			account = detail
		}
		result = append(result, *account)
	}
	return result, nil
}
