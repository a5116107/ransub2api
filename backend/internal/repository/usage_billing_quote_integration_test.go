//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestUsageBillingQuoteKeepsRawQuoteAndExactMoneyDelta(t *testing.T) {
	ctx := context.Background()
	db, client := newBillingAuditDatabase(t)
	user := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash", Balance: 1})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "sk-mock-" + uuid.NewString(), Name: "quote", Quota: 1})
	account := mustCreateAccount(t, client, &service.Account{Name: "quote-" + uuid.NewString(), Type: service.AccountTypeAPIKey})
	raw := 0.000078125
	cmd := &service.UsageBillingCommand{RequestID: uuid.NewString(), UserID: user.ID, APIKeyID: key.ID, AccountID: account.ID,
		BalanceCost: raw, APIKeyQuotaCost: raw, QuotedActualCost: &raw}
	repo := NewUsageBillingRepository(nil, db)
	for i := 0; i < 2; i++ {
		_, err := repo.Apply(ctx, cmd)
		require.NoError(t, err)
	}
	var balance, quota, quote, charged string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT balance::text FROM users WHERE id=$1", user.ID).Scan(&balance))
	require.NoError(t, db.QueryRowContext(ctx, "SELECT quota_used::text FROM api_keys WHERE id=$1", key.ID).Scan(&quota))
	require.NoError(t, db.QueryRowContext(ctx, "SELECT quoted_actual_cost::text,canonical_actual_cost::text FROM usage_billing_quotes WHERE request_id=$1 AND api_key_id=$2", cmd.RequestID, key.ID).Scan(&quote, &charged))
	require.Equal(t, "0.99992187", balance)
	require.Equal(t, "0.00007813", quota)
	require.Equal(t, "0.000078125", quote)
	require.Equal(t, "0.00007813", charged)
}

func TestUsageBillingRawQuoteBoundarySurvivesStorageWithoutDoubleRounding(t *testing.T) {
	for _, tc := range []struct {
		raw              float64
		quote, canonical string
	}{
		{0.00000000495, "0.00000000495", "0.00000000"},
		{0.00000000505, "0.00000000505", "0.00000001"},
	} {
		ctx := context.Background()
		db, client := newBillingAuditDatabase(t)
		user := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash", Balance: 1})
		key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "sk-mock-" + uuid.NewString(), Name: "quote-boundary", Quota: 1})
		cmd := &service.UsageBillingCommand{RequestID: uuid.NewString(), UserID: user.ID, APIKeyID: key.ID,
			BalanceCost: tc.raw, APIKeyQuotaCost: tc.raw, QuotedActualCost: &tc.raw}
		_, err := NewUsageBillingRepository(nil, db).Apply(ctx, cmd)
		require.NoError(t, err)
		var quote, canonical string
		var version int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT quoted_actual_cost::text,canonical_actual_cost::text,quote_encoding_version
			FROM usage_billing_quotes WHERE request_id=$1 AND api_key_id=$2`, cmd.RequestID, key.ID).Scan(&quote, &canonical, &version))
		require.Equal(t, tc.quote, quote)
		require.Equal(t, tc.canonical, canonical)
		require.Equal(t, 1, version)
		var quota string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT quota_used::text FROM api_keys WHERE id=$1", key.ID).Scan(&quota))
		require.Equal(t, tc.canonical, quota, "canonical receipt is the executed command, not a re-rounded stored quote")
	}
}

func TestUsageBillingKeepsAdmittedSaleThroughPostgresRateChange(t *testing.T) {
	testUsageBillingKeepsAdmittedSaleThroughPostgresRateChange(t, service.PlatformOpenAI, "catalog")
}

func TestUsageBillingCompositeKeepsParentSaleThroughPostgresRateChange(t *testing.T) {
	testUsageBillingKeepsAdmittedSaleThroughPostgresRateChange(t, service.PlatformComposite, "group")
}

func TestUsageBillingCompositeChannelKeepsParentSaleThroughPostgresRateChange(t *testing.T) {
	testUsageBillingKeepsAdmittedSaleThroughPostgresRateChange(t, service.PlatformComposite, "channel")
}

type saleSnapshotBillingRepo struct {
	*usageBillingRepository
	commands []service.UsageBillingCommand
}

func (r *saleSnapshotBillingRepo) StageUsageBilling(ctx context.Context, command *service.UsageBillingCommand, usage *service.UsageLog) error {
	r.commands = append(r.commands, *command)
	return r.usageBillingRepository.StageUsageBilling(ctx, command, usage)
}

func testUsageBillingKeepsAdmittedSaleThroughPostgresRateChange(t *testing.T, platform, source string) {
	t.Helper()
	ctx := t.Context()
	db, client := newBillingAuditDatabase(t)
	user := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash", Balance: 10})
	var groupID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,rate_multiplier,profit_control_enabled) VALUES('sale-snapshot',$1,0.8,true) RETURNING id`, platform).Scan(&groupID))
	memberID := groupID
	if platform == service.PlatformComposite {
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,rate_multiplier,profit_control_enabled) VALUES('scheduled-member','openai',99,true) RETURNING id`).Scan(&memberID))
		if source == "group" {
			_, err := db.ExecContext(ctx, `UPDATE groups SET model_pricing='[{"models":["gpt-5.1"],"platform":"anthropic","input_price":0.0001,"output_price":0.0002},{"models":["gpt-5.1"],"platform":"openai","input_price":0.000001,"output_price":0.000002}]'::jsonb WHERE id=$1`, groupID)
			require.NoError(t, err)
		}
	}
	group, err := NewGroupRepository(client, db).GetByIDLite(ctx, groupID)
	require.NoError(t, err)
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, GroupID: &groupID, Key: "fixture-" + uuid.NewString(), Name: "frozen-sale", Quota: 10})
	key.Group = group
	account := mustCreateAccount(t, client, &service.Account{Name: "sale-source", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey})
	rate, changed := .4, .7
	rates := NewUserGroupRateRepository(db)
	require.NoError(t, rates.SyncUserGroupRates(ctx, user.ID, map[int64]*float64{groupID: &rate}))
	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	cfg.Runtime.Role = config.RuntimeRoleGateway
	cfg.Gateway.UserGroupRateCacheTTLSeconds = 1
	keys := service.NewAPIKeyService(NewAPIKeyRepository(client, db), NewUserRepository(client, db), NewGroupRepository(client, db), nil, nil, nil, cfg)
	billing := service.NewBillingService(cfg, nil)
	channels := service.NewChannelService(NewChannelRepository(db), NewGroupRepository(client, db), nil, nil, nil)
	if source == "channel" {
		wrongInput, wrongOutput, ownInput, ownOutput := .0001, .0002, .000001, .000002
		channel := &service.Channel{Name: "provider-specific parent", Status: service.StatusActive, GroupIDs: []int64{groupID}, ModelPricing: []service.ChannelModelPricing{
			{Platform: service.PlatformAnthropic, Models: []string{"gpt-5.1"}, BillingMode: service.BillingModeToken, InputPrice: &wrongInput, OutputPrice: &wrongOutput},
			{Platform: service.PlatformOpenAI, Models: []string{"gpt-5.1"}, BillingMode: service.BillingModeToken, InputPrice: &ownInput, OutputPrice: &ownOutput},
		}}
		require.NoError(t, NewChannelRepository(db).Create(ctx, channel))
	}
	resolver := service.NewModelPricingResolver(channels, billing)
	snapshot := service.NewSchedulerSnapshotService(nil, nil, nil, NewGroupRepository(client, db), nil)
	money := &saleSnapshotBillingRepo{usageBillingRepository: assertions.Type[*usageBillingRepository](t, NewUsageBillingRepository(nil, db))}
	svc := service.NewOpenAIGatewayService(nil, nil, NewUsageLogRepository(client, db), money, NewUserRepository(client, db), nil, rates, nil, cfg, snapshot, nil, billing, nil, nil, nil, &service.DeferredService{}, nil, nil, resolver, channels, nil, nil, nil)
	t.Cleanup(svc.StopOpenAICodexTicketHarvester)
	parent := context.WithValue(ctx, ctxkey.Group, group)
	parent = context.WithValue(parent, ctxkey.UserID, user.ID)
	admitted, at := svc.WithOpenAIRequestPricingContext(parent, &memberID)
	require.Equal(t, rate, svc.ResolveUserGroupRateMultiplier(admitted, user.ID, groupID, group.RateMultiplier))
	require.NoError(t, rates.SyncUserGroupRates(ctx, user.ID, map[int64]*float64{groupID: &changed}))
	// Exercise an actual expired cache, rather than inventing a second price reader.
	time.Sleep(1100 * time.Millisecond)
	next, nextAt := svc.WithOpenAIRequestPricingContext(parent, &memberID)
	require.Equal(t, changed, svc.ResolveUserGroupRateMultiplier(next, user.ID, groupID, group.RateMultiplier))
	expectedTotal := 0.0
	for i, snapshot := range []struct {
		ctx  context.Context
		at   time.Time
		rate float64
	}{{admitted, at, rate}, {next, nextAt, changed}} {
		id := uuid.NewString()
		input := &service.OpenAIRecordUsageInput{Result: &service.OpenAIForwardResult{RequestID: id, Model: "gpt-5.1", Usage: service.OpenAIUsage{InputTokens: 1000, OutputTokens: 200}, Duration: time.Second}, APIKey: key, User: user, Account: account, PricingAt: snapshot.at, APIKeyService: keys}
		// Physical WS sends receive only their admitted turn's pricing overlay;
		// their detached workers must preserve the same primitive sale through
		// this handoff, even after the original cache/SQL rate has changed.
		send := service.WithOpenAIAdmittedTurnPricing(ctx, snapshot.ctx)
		require.Equal(t, snapshot.at, service.OpenAIPricingAtFromContext(send))
		worker := service.WithUsageUserGroupRate(context.Background(), send)
		for j := 0; j < 2; j++ {
			err := svc.RecordUsage(worker, input)
			require.NotEmpty(t, money.commands)
			require.Equal(t, service.PlatformOpenAI, money.commands[len(money.commands)-1].PlatformQuotaPlatform, "the parent is the sale, not a concrete quota platform")
			if j == 1 {
				require.Len(t, money.commands, 2*(i+1))
				first, repeated := money.commands[2*i], money.commands[2*i+1]
				first.PlatformUsageAt, repeated.PlatformUsageAt = time.Time{}, time.Time{}
				require.Equal(t, first, repeated, "repeat delivery must retain the exact billing command, excluding observation time")
			}
			require.NoError(t, err)
		}
		var amount, multiplier float64
		var count int
		var billedGroup int64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*),min(actual_cost),min(rate_multiplier),min(group_id) FROM usage_logs WHERE request_id=$1 AND api_key_id=$2`, id, key.ID).Scan(&count, &amount, &multiplier, &billedGroup))
		require.Equal(t, 1, count, "retry must settle the original request only once")
		require.Equal(t, groupID, billedGroup, "the sale belongs to the parent, never the scheduled member")
		require.Equal(t, snapshot.rate, multiplier)
		expected, err := billing.CalculateCostUnified(service.CostInput{Ctx: service.WithResolvedTargetPlatform(worker, service.PlatformOpenAI), Model: "gpt-5.1", GroupID: &groupID, Group: group,
			Tokens: service.UsageTokens{InputTokens: 1000, OutputTokens: 200}, RateMultiplier: snapshot.rate, PricingAt: snapshot.at, Resolver: resolver})
		require.NoError(t, err)
		if platform == service.PlatformComposite {
			require.InDelta(t, .0014*snapshot.rate, expected.ActualCost, 1e-12, "use the persisted parent price card, not member/catalog fallback")
		}
		require.InDelta(t, service.QuantizeUsageBillingAmount(expected.ActualCost), amount, 1e-8)
		expectedTotal += amount
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_billing_dedup WHERE request_id=$1 AND api_key_id=$2`, id, key.ID).Scan(&count))
		require.Equal(t, 1, count)
		t.Logf("request %d: admitted=%g, billed=%g, amount=%.8f, canonical rows=1", i+1, snapshot.rate, multiplier, amount)
	}
	var balance, quota float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, user.ID).Scan(&balance))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT quota_used FROM api_keys WHERE id=$1`, key.ID).Scan(&quota))
	require.InDelta(t, 10-expectedTotal, balance, 1e-8)
	require.InDelta(t, expectedTotal, quota, 1e-8)
}
