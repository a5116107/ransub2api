//go:build unit

package service

import (
	"context"
	"math"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestUsageBillingCanonicalLogKeepsOriginalFingerprintAndAccountCost(t *testing.T) {
	raw := 0.000078125
	cost := &CostBreakdown{ActualCost: raw, TotalCost: 0.0000625}
	p := &postUsageBillingParams{Cost: cost, User: &User{ID: 1}, APIKey: &APIKey{ID: 2},
		Account: &Account{ID: 3, Type: AccountTypeAPIKey}, AccountRateMultiplier: 2}
	usage := &UsageLog{RequestID: "precision", UserID: 1, APIKeyID: 2, AccountID: 3, ActualCost: raw}
	wantFingerprint := buildUsageBillingCommand("precision", usage, p).RequestFingerprint
	repo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: false}}
	_, err := applyUsageBilling(context.Background(), "precision", usage, p, &billingDeps{deferredService: &DeferredService{}}, repo)
	require.NoError(t, err)
	require.Equal(t, 0.00007813, usage.ActualCost)
	require.Equal(t, usage.ActualCost, repo.lastCmd.BalanceCost)
	require.Equal(t, raw, *repo.lastCmd.QuotedActualCost)
	require.Equal(t, wantFingerprint, repo.lastCmd.RequestFingerprint)
	require.Equal(t, raw, cost.ActualCost, "the original pricing breakdown is immutable")
	require.Equal(t, 0.0000625, cost.TotalCost, "account cost keeps its separate basis")
}

func TestUsageFundingGatewayTeamSale(t *testing.T) {
	team, group, site := int64(21), int64(22), int64(23)
	terms := AgentBillingSnapshot{SubsiteID: &site, AgentUserID: 99, GroupID: group, CustomerRateMultiplier: .5, PurchaseMultiplier: .5, SellMultiplier: 1.5}
	key := &APIKey{ID: 2, UserID: 1, TeamID: &team, FundingLeaseID: "turn", AgentPricing: &terms, GroupID: &group, Group: &Group{ID: group}, Quota: 10, RateLimit5h: 20}
	cost := &CostBreakdown{ActualCost: .000000025, TotalCost: .02}
	p := &postUsageBillingParams{Cost: cost, User: &User{ID: 1}, APIKey: key, Platform: PlatformOpenAI, APIKeyService: &apiKeyQuotaUpdaterStub{},
		Account: &Account{ID: 3, Type: AccountTypeAPIKey, Extra: map[string]any{"quota_limit": 100.0}}, AccountRateMultiplier: 2}
	details := &CustomerCostDetails{Multiplier: .5, TotalCost: .02, ActualCost: cost.ActualCost, InputCost: .02}
	usage := &UsageLog{UserID: 1, APIKeyID: 2, AccountID: 3, RequestID: "precision", GroupID: &group, RateMultiplier: .5, ActualCost: cost.ActualCost, CustomerCostDetails: details}
	repo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: false}}
	for range 2 {
		_, err := applyUsageBilling(t.Context(), usage.RequestID, usage, p, &billingDeps{deferredService: &DeferredService{}}, repo)
		require.NoError(t, err)
		cmd := repo.lastCmd
		require.Equal(t, &team, cmd.TeamID)
		require.Equal(t, "turn", cmd.FundingLeaseID)
		require.NotNil(t, cmd.AgentPricing)
		require.Equal(t, &site, cmd.AgentPricing.SubsiteID)
		require.NotSame(t, terms.SubsiteID, cmd.AgentPricing.SubsiteID)
		require.Equal(t, .00000003, cmd.AgentPricing.BaseCost)
		require.Equal(t, .00000002, cmd.AgentPricing.PurchaseAmount)
		require.Equal(t, .00000003, cmd.AgentPricing.CommissionAmount)
		for _, actual := range []float64{cmd.BalanceCost, cmd.APIKeyQuotaCost, cmd.APIKeyRateLimitCost, *cmd.QuotedActualCost, usage.ActualCost, usage.CustomerCostDetails.ActualCost} {
			require.Equal(t, .00000005, actual)
		}
		require.Zero(t, cmd.PlatformQuotaCost)
		require.Empty(t, cmd.PlatformQuotaPlatform)
		require.Equal(t, .04, cmd.AccountQuotaCost)
		require.Equal(t, .75, usage.RateMultiplier)
		require.Equal(t, .75, usage.CustomerCostDetails.Multiplier)
		require.Equal(t, .02, usage.CustomerCostDetails.InputCost)
		require.Equal(t, .5, details.Multiplier)
		require.Zero(t, terms.BaseCost)
		require.Equal(t, .000000025, cost.ActualCost)
	}
}

func TestUsageFundingUnconfirmedStageCorrelatesOnlyReceiptDigests(t *testing.T) {
	for _, upstream := range []string{"", "provider-receipt"} {
		core, logs := observer.New(zap.ErrorLevel)
		ctx := logger.IntoContext(t.Context(), zap.New(core))
		scope := TeamUsageFundingScope{LeaseID: "lease", TeamID: 1, APIKeyID: 2, GroupID: 3, CredentialDigest: "private"}
		ctx = context.WithValue(ctx, teamUsageFundingKey{}, &teamUsageFunding{scope: scope})
		cmd := &UsageBillingCommand{RequestID: "client:local-id", RequestFingerprint: "changed", TeamID: &scope.TeamID,
			APIKeyID: scope.APIKeyID, FundingLeaseID: scope.LeaseID, AccountID: 4}
		// A different fingerprint under the same identity fails staging.
		key := UsageBillingEventKey{RequestID: cmd.RequestID, APIKeyID: cmd.APIKeyID}
		repo := &ultrafastUsageRepo{events: map[UsageBillingEventKey]UsageBillingEvent{key: {}}}
		u := &UsageLog{UpstreamRequestID: &upstream}
		_, err := applyDurableUsageBilling(ctx, repo, cmd, u, &postUsageBillingParams{}, &billingDeps{})
		require.ErrorIs(t, err, ErrUsageBillingRequestConflict)
		require.Zero(t, repo.applications)
		entries := logs.FilterMessage("team.funding.journal_unconfirmed").All()
		require.Len(t, entries, 1)
		want := map[string]any{"lease_id": "lease", "team_id": int64(1), "api_key_id": int64(2),
			"group_id": int64(3), "account_id": int64(4), "usage_id_sha256": HashUsageRequestPayload([]byte(cmd.RequestID))}
		if upstream != "" {
			want["upstream_id_sha256"] = HashUsageRequestPayload([]byte(upstream))
		}
		require.Equal(t, want, entries[0].ContextMap())
	}
}

func TestUsageFundingSourcesNeverFallBack(t *testing.T) {
	for _, source := range []string{"team", "agent", "personal-lease"} {
		t.Run(source, func(t *testing.T) {
			team, group := int64(21), int64(22)
			key := &APIKey{ID: 2, UserID: 1, GroupID: &group, Group: &Group{ID: group}}
			switch source {
			case "team":
				key.TeamID = &team
			case "agent":
				key.AgentPricing = &AgentBillingSnapshot{AgentUserID: 99, GroupID: group, SellMultiplier: 1.5}
			case "personal-lease":
				key.FundingLeaseID = "personal-reservation"
			}
			p := &postUsageBillingParams{Cost: &CostBreakdown{ActualCost: 1}, User: &User{ID: 1}, APIKey: key, Account: &Account{ID: 3}}
			log := &UsageLog{RequestID: "funded", UserID: 1, APIKeyID: 2, AccountID: 3, GroupID: &group, ActualCost: 1}
			repo := &openAIRecordUsageBillingRepoStub{}
			deps := &billingDeps{deferredService: &DeferredService{}}
			for _, args := range []struct {
				id string
				d  *billingDeps
				r  UsageBillingRepository
			}{{log.RequestID, deps, nil}, {log.RequestID, nil, repo}, {" ", deps, repo}} {
				applied, err := applyUsageBilling(t.Context(), args.id, log, p, args.d, args.r)
				require.ErrorIs(t, err, ErrServiceUnavailable)
				require.False(t, applied)
			}
			require.Nil(t, repo.lastCmd)
			require.Nil(t, log.AgentPricing)
			require.Equal(t, 1.0, log.ActualCost)
		})
	}
}

func TestUsageFundingInconsistentUsageRejected(t *testing.T) {
	team, group := int64(21), int64(22)
	for _, tc := range []struct {
		name   string
		mutate func(*postUsageBillingParams, *UsageLog)
	}{
		{"orphan agent price", func(p *postUsageBillingParams, log *UsageLog) {
			p.APIKey.TeamID = nil
			log.AgentPricing = &AgentBillingSnapshot{AgentUserID: 99, GroupID: group}
		}},
		{"different log owner", func(_ *postUsageBillingParams, log *UsageLog) { log.UserID++ }},
		{"different log group", func(_ *postUsageBillingParams, log *UsageLog) { log.GroupID = &team }},
		{"different log key", func(_ *postUsageBillingParams, log *UsageLog) { log.APIKeyID++ }},
		{"different log account", func(_ *postUsageBillingParams, log *UsageLog) { log.AccountID++ }},
		{"different request", func(_ *postUsageBillingParams, log *UsageLog) { log.RequestID += "-other" }},
		{"subscription log", func(_ *postUsageBillingParams, log *UsageLog) { log.BillingType = BillingTypeSubscription }},
		{"infinite charge", func(p *postUsageBillingParams, _ *UsageLog) { p.Cost.ActualCost = math.Inf(1) }},
		{"negative dust", func(p *postUsageBillingParams, _ *UsageLog) { p.Cost.ActualCost = -.000000001 }},
		{"unrepresentable charge", func(p *postUsageBillingParams, _ *UsageLog) { p.Cost.ActualCost = 1e12 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &postUsageBillingParams{Cost: &CostBreakdown{ActualCost: 1}, User: &User{ID: 1},
				APIKey: &APIKey{ID: 2, UserID: 1, TeamID: &team, GroupID: &group, Group: &Group{ID: group}}, Account: &Account{ID: 3}}
			log := &UsageLog{RequestID: "original", UserID: 1, APIKeyID: 2, AccountID: 3, GroupID: &group, ActualCost: 1}
			tc.mutate(p, log)
			repo := &openAIRecordUsageBillingRepoStub{}
			applied, err := applyUsageBilling(t.Context(), "original", log, p, &billingDeps{deferredService: &DeferredService{}}, repo)
			require.ErrorIs(t, err, ErrUsageBillingRequestConflict)
			require.False(t, applied)
			require.Nil(t, repo.lastCmd)
		})
	}
}

func TestUsageFundingContextUsesOnlyConsistentAdmittedRate(t *testing.T) {
	groupID := int64(22)
	ctx := t.Context()
	user := &User{ID: 1}
	terms := AgentBillingSnapshot{AgentUserID: 99, GroupID: groupID, CustomerRateMultiplier: .25, PurchaseMultiplier: 1, SellMultiplier: 1.5}
	key := &APIKey{ID: 2, UserID: user.ID, GroupID: &groupID, Group: &Group{ID: groupID}, AgentPricing: &terms}
	frozen, err := usageFundingContext(ctx, key, user, nil, nil)
	require.NoError(t, err)
	require.Equal(t, requestUserGroupRate{user.ID, groupID, .25}, requestUserGroupRateFromContext(frozen))
	_, err = usageFundingContext(frozen, key, user, nil, nil)
	require.NoError(t, err)

	conflict := context.WithValue(ctx, requestUserGroupRateKey{}, requestUserGroupRate{user.ID, groupID, .5})
	_, err = usageFundingContext(conflict, key, user, nil, nil)
	require.ErrorIs(t, err, ErrUsageBillingRequestConflict)
	_, err = usageFundingContext(ctx, key, &User{ID: 3}, nil, nil)
	require.ErrorIs(t, err, ErrUsageBillingRequestConflict)
	_, err = usageFundingContext(ctx, key, user, &UserSubscription{}, nil)
	require.ErrorIs(t, err, ErrUsageBillingRequestConflict)
	_, err = usageFundingContext(ctx, key, user, nil, &config.Config{RunMode: config.RunModeSimple})
	require.ErrorIs(t, err, ErrUsageBillingRequestConflict)

	wrong := terms
	wrong.GroupID++
	key.AgentPricing = &wrong
	_, err = usageFundingContext(ctx, key, user, nil, nil)
	require.ErrorIs(t, err, ErrUsageBillingRequestConflict)
	wrong = terms
	wrong.SellMultiplier = 1.5000001
	_, err = usageFundingContext(ctx, key, user, nil, nil)
	require.ErrorIs(t, err, ErrUsageBillingRequestConflict)
	wrong = terms
	wrong.CustomerRateMultiplier = math.NaN()
	_, err = usageFundingContext(ctx, key, user, nil, nil)
	require.ErrorIs(t, err, ErrUsageBillingRequestConflict)
	_, err = terms.WithBaseCost(9e11)
	require.ErrorIs(t, err, ErrUsageBillingRequestConflict, "sale exceeds the settlement column even though the base fits")

	key.AgentPricing = nil
	key.FundingLeaseID = "personal-subscription"
	unchanged, err := usageFundingContext(frozen, key, user, &UserSubscription{}, nil)
	require.NoError(t, err, "a personal transfer lease can accompany subscription usage")
	require.Same(t, frozen, unchanged)
}

func TestUsageFundingTeamNeverNotifiesPersonalBalance(t *testing.T) {
	svc, _, mail, user := balanceRejectionFixture(t)
	team, balance := int64(21), 9.0
	key := &APIKey{TeamID: &team}
	result := &UsageBillingApplyResult{NewBalance: &balance}
	p := &postUsageBillingParams{APIKey: key, User: user, Cost: &CostBreakdown{ActualCost: 2}}
	deps := &billingDeps{balanceNotifyService: svc}
	notifyBalanceLow(p, deps, result)
	waitBalanceIdle(t, svc)
	require.Zero(t, mail.calls.Load(), "the team wallet is not the recipient's balance")
	key.TeamID = nil
	notifyBalanceLow(p, deps, result)
	waitBalanceIdle(t, svc)
	require.Equal(t, int32(1), mail.calls.Load())
}
