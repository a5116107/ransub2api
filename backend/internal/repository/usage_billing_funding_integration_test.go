//go:build integration

package repository

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func fundingTeam(t *testing.T, repo *usageBillingRepository, user int64) (team, key int64) {
	t.Helper()
	db := repo.db
	require.NoError(t, db.QueryRow(`INSERT INTO teams(name,owner_user_id,balance) VALUES('billing-team',$1,20) RETURNING id`, user).Scan(&team))
	require.NoError(t, db.QueryRow(`INSERT INTO api_keys(key,user_id,name,team_id) VALUES('sk-fixture-funded',$1,'billing',$2) RETURNING id`, user, team).Scan(&key))
	_, err := db.Exec(`INSERT INTO team_members(team_id,user_id,role) VALUES($1,$2,'owner')`, team, user)
	require.NoError(t, err)
	return team, key
}

func TestUsageFundingMissingTeamNeverFallsBackToPersonal(t *testing.T) {
	ctx := t.Context()
	repo, cmd, usage, _ := durableBillingFixture(t)
	_, key := fundingTeam(t, repo, cmd.UserID)
	cmd.APIKeyID, usage.APIKeyID = key, key
	cmd.QuotedActualCost = &cmd.BalanceCost
	repo.EnableBalanceMerge(service.BalanceMergeScope{All: true})
	_, err := repo.ApplyUsage(ctx, &cmd, &usage)
	var balance float64
	require.NoError(t, repo.db.QueryRow(`SELECT balance FROM users WHERE id=$1`, cmd.UserID).Scan(&balance))
	require.Equal(t, 100.0, balance)
	require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
	_, err = repo.ApplyBatch(ctx, []*service.UsageBillingCommand{&cmd})
	require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
}

func TestUsageFundingLegacyTeamEvent(t *testing.T) {
	ctx := t.Context()
	repo, cmd, usage, _ := durableBillingFixture(t)
	team, key := fundingTeam(t, repo, cmd.UserID)
	cmd.APIKeyID, usage.APIKeyID = key, key
	usage.User, usage.APIKey = nil, nil
	cmd.RequestFingerprint = "upstream-v1"
	usage.CreatedAt = time.Date(2025, 2, 15, 22, 0, 0, 0, time.UTC)
	// Fixed upstream serialized the funding scope under version 1.
	raw, err := json.Marshal(service.UsageBillingEvent{Version: 1, Command: cmd, Usage: usage})
	require.NoError(t, err)
	_, err = repo.db.Exec(`INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at)
      VALUES($1,$2,$3,1,jsonb_set($4::jsonb,'{command,team_id}',to_jsonb($5::bigint)),now())`, cmd.RequestID, key, cmd.RequestFingerprint, string(raw), team)
	require.NoError(t, err)
	event := service.UsageBillingEventKey{RequestID: cmd.RequestID, APIKeyID: key}
	for i := 0; i < 2; i++ {
		result, err := repo.ApplyStagedUsageBilling(ctx, event)
		require.NoError(t, err)
		require.Equal(t, i == 0, result.Result.Applied)
	}
	var personal, company float64
	require.NoError(t, repo.db.QueryRow(`SELECT u.balance,t.balance FROM users u, teams t WHERE u.id=$1 AND t.id=$2`, cmd.UserID, team).Scan(&personal, &company))
	require.Equal(t, 100.0, personal)
	require.Equal(t, 19.0, company)
	var bucket string
	require.NoError(t, repo.db.QueryRow(`SELECT bucket_date::text FROM team_usage_daily WHERE team_id=$1`, team).Scan(&bucket))
	require.Equal(t, "2025-02-15", bucket, "replay must retain the original usage date")
}

func TestUsageFundingMixedBatchReplay(t *testing.T) {
	ctx := t.Context()
	repo, base, usage, client := durableBillingFixture(t)
	db := repo.db
	team, key := fundingTeam(t, repo, base.UserID)
	agent := mustCreateUser(t, client, &service.User{Email: "agent@example.com", PasswordHash: "hash"})
	group := mustCreateGroup(t, client, &service.Group{Name: "agent-billing", Platform: service.PlatformOpenAI})
	base.QuotedActualCost = &base.BalanceCost
	base.InputTokens, base.OutputTokens, base.CacheCreationTokens, base.CacheReadTokens = 10, 2, 3, 4
	base.PlatformUsageAt = time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	usage.CreatedAt = base.PlatformUsageAt
	for _, mode := range []string{"direct", "durable"} {
		t.Run(mode, func(t *testing.T) {
			personal, company, other := base, base, base
			personal.RequestID = mode + "-personal"
			personal.FundingLeaseID = personal.RequestID
			personal.PlatformQuotaPlatform, personal.PlatformQuotaCost = "openai", 1
			personal.AgentPricing = &service.AgentBillingSnapshot{AgentUserID: agent.ID, GroupID: group.ID, PurchaseMultiplier: .625, SellMultiplier: 1, BaseCost: 1, CustomerCost: 1, PurchaseAmount: .625, CommissionAmount: .375, CustomerRateMultiplier: 1}
			company.APIKeyID, company.TeamID, company.RequestID = key, &team, mode+"-team"
			company.FundingLeaseID = company.RequestID
			other.APIKeyID, other.TeamID, other.RequestID = key, &team, mode+"-second"
			cmds := []*service.UsageBillingCommand{&company, &personal, &other}
			_, err := db.Exec(`INSERT INTO team_request_leases(id,team_id,user_id,api_key_id) VALUES($1,$2,$3,$4)`, company.FundingLeaseID, team, base.UserID, key)
			require.NoError(t, err)
			_, err = db.Exec(`INSERT INTO personal_transfer_leases(id,user_id) VALUES($1,$2)`, personal.FundingLeaseID, base.UserID)
			require.NoError(t, err)
			var keys []service.UsageBillingEventKey
			if mode == "durable" {
				for _, c := range cmds {
					u := usage
					u.RequestID, u.APIKeyID, u.GroupID, u.AgentPricing = c.RequestID, c.APIKeyID, &group.ID, c.AgentPricing
					for n := 0; n < 2; n++ {
						fresh, err := repo.StageUsageBillingForReceipt(ctx, c, &u)
						require.NoError(t, err)
						require.Equal(t, n == 0, fresh)
					}
					var version int
					require.NoError(t, db.QueryRow(`SELECT schema_version FROM usage_billing_events WHERE request_id=$1`, c.RequestID).Scan(&version))
					require.Equal(t, 2, version)
					keys = append(keys, service.UsageBillingEventKey{RequestID: c.RequestID, APIKeyID: c.APIKeyID})
				}
			}
			for n := 0; n < 2; n++ {
				var results []*service.UsageBillingApplyResult
				if mode == "direct" {
					out, err := repo.ApplyBatch(ctx, cmds)
					require.NoError(t, err)
					for _, v := range out {
						require.NoError(t, v.Err)
						results = append(results, v.Result)
					}
				} else {
					fresh := &usageBillingRepository{db: db}
					out, err := fresh.applyStagedUsageBillingBatch(ctx, strconv.FormatInt(base.UserID, 10), keys)
					require.NoError(t, err)
					for _, v := range out {
						require.True(t, v.Settled)
						results = append(results, &v.Result)
					}
				}
				require.Len(t, results, 3)
				for _, result := range results {
					require.Equal(t, n == 0, result.Applied)
					require.False(t, result.BalanceQueued)
				}
				if n == 0 {
					require.Equal(t, *results[0].NewBalance-1, *results[2].NewBalance)
					require.True(t, results[1].PlatformQuotaApplied)
					require.False(t, results[2].PlatformQuotaApplied)
				}
			}
		})
	}
	var personal, company, used, daily, monthly float64
	require.NoError(t, db.QueryRow(`SELECT u.balance,t.balance,m.quota_used,t.daily_usage_usd,t.monthly_usage_usd
        FROM users u JOIN team_members m ON m.user_id=u.id JOIN teams t ON m.team_id=t.id WHERE u.id=$1 AND t.id=$2`, base.UserID, team).Scan(&personal, &company, &used, &daily, &monthly))
	require.Equal(t, []float64{98, 16, 4, 4, 4}, []float64{personal, company, used, daily, monthly})
	var requests, inputs, outputs, cached int
	require.NoError(t, db.QueryRow(`SELECT requests,input_tokens,output_tokens,cache_tokens FROM team_usage_daily WHERE team_id=$1 AND bucket_date='2026-12-16'`, team).Scan(&requests, &inputs, &outputs, &cached))
	require.Equal(t, []int{4, 40, 8, 28}, []int{requests, inputs, outputs, cached})
	var teamQuotes, userQuotes, commissions, leases int
	require.NoError(t, db.QueryRow(`SELECT count(*) FILTER(WHERE debited_team_id=$1 AND debited_user_id IS NULL),count(*) FILTER(WHERE debited_user_id=$2 AND debited_team_id IS NULL),
        (SELECT count(*) FROM agent_usage_settlements WHERE agent_user_id=$3 AND commission_amount=.375),
        (SELECT count(*) FROM team_request_leases)+(SELECT count(*) FROM personal_transfer_leases)
        FROM usage_billing_quotes WHERE wallet_debit=1`, team, base.UserID, agent.ID).Scan(&teamQuotes, &userQuotes, &commissions, &leases))
	require.Equal(t, []int{4, 2, 2, 0}, []int{teamQuotes, userQuotes, commissions, leases})
}

func TestUsageFundingSubsiteRollbackAndRetry(t *testing.T) {
	ctx := t.Context()
	repo, cmd, usage, client := durableBillingFixture(t)
	repo.EnableBalanceMerge(service.BalanceMergeScope{All: true})
	db := repo.db
	agent := mustCreateUser(t, client, &service.User{Email: "site-owner@example.com", PasswordHash: "hash"})
	group := mustCreateGroup(t, client, &service.Group{Name: "subsite-billing", Platform: service.PlatformOpenAI})
	var site int64
	require.NoError(t, db.QueryRow(`INSERT INTO subsites(owner_user_id,site_name) VALUES($1,'test-site') RETURNING id`, agent.ID).Scan(&site))
	_, err := db.Exec(`UPDATE users SET subsite_id=$1 WHERE id=$2`, site, cmd.UserID)
	require.NoError(t, err)
	cmd.QuotedActualCost = &cmd.BalanceCost
	cmd.FundingLeaseID = "personal-fence"
	_, err = db.Exec(`INSERT INTO personal_transfer_leases(id,user_id) VALUES($1,$2)`, cmd.FundingLeaseID, cmd.UserID)
	require.NoError(t, err)
	usage.GroupID = &group.ID
	_, err = repo.ApplyUsage(ctx, &cmd, &usage)
	require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict, "missing subsite scope")
	terms := service.AgentBillingSnapshot{AgentUserID: agent.ID, GroupID: group.ID, SubsiteID: &site, PurchaseMultiplier: .7, SellMultiplier: 1, BaseCost: 1, CustomerCost: 1, PurchaseAmount: .7, CommissionAmount: .3, CustomerRateMultiplier: 1}
	cmd.AgentPricing, usage.AgentPricing = &terms, &terms
	invalid := terms
	invalid.AgentUserID++
	wrong := cmd
	wrong.AgentPricing, usage.AgentPricing = &invalid, &invalid
	wrong.RequestFingerprint = ""
	_, err = repo.ApplyUsage(ctx, &wrong, &usage)
	require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict, "wrong site owner")
	usage.AgentPricing = &terms
	cmd.RequestFingerprint = ""
	_, err = db.Exec(`CREATE FUNCTION funding_fault() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'abort usage'; END; $$;
        CREATE TRIGGER funding_fault BEFORE INSERT ON usage_logs FOR EACH ROW EXECUTE FUNCTION funding_fault()`)
	require.NoError(t, err)
	_, err = repo.ApplyUsage(ctx, &cmd, &usage)
	require.ErrorContains(t, err, "abort usage")
	var balance float64
	var leases, accruals, claims, pending int
	read := func() {
		t.Helper()
		require.NoError(t, db.QueryRow(`SELECT balance,(SELECT count(*) FROM personal_transfer_leases),(SELECT count(*) FROM agent_usage_settlements),
           (SELECT count(*) FROM usage_billing_dedup),(SELECT count(*) FROM billing_balance_settlements) FROM users WHERE id=$1`, cmd.UserID).Scan(&balance, &leases, &accruals, &claims, &pending))
	}
	read()
	require.Equal(t, 100.0, balance)
	require.Equal(t, []int{1, 0, 0, 0}, []int{leases, accruals, claims, pending})
	_, err = db.Exec(`DROP TRIGGER funding_fault ON usage_logs; DROP FUNCTION funding_fault()`)
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		out, err := repo.ApplyUsage(ctx, &cmd, &usage)
		require.NoError(t, err)
		require.True(t, out.Settled)
		require.Equal(t, i == 0, out.Result.Applied)
		require.False(t, out.Result.BalanceQueued)
	}
	read()
	require.Equal(t, 99.0, balance)
	require.Equal(t, []int{0, 1, 1, 0}, []int{leases, accruals, claims, pending})
	var actual, purchase, commission float64
	require.NoError(t, db.QueryRow(`SELECT actual_cost,purchase_amount,commission_amount FROM agent_usage_settlements WHERE subsite_id=$1 AND agent_user_id=$2`, site, agent.ID).Scan(&actual, &purchase, &commission))
	require.Equal(t, []float64{1, .7, .3}, []float64{actual, purchase, commission})
}

func TestUsageFundingTeamLeaseConflictAndRetry(t *testing.T) {
	ctx := t.Context()
	repo, c, _, _ := durableBillingFixture(t)
	db := repo.db
	team, key := fundingTeam(t, repo, c.UserID)
	c.TeamID, c.APIKeyID, c.FundingLeaseID = &team, key, "team-fence"
	c.QuotedActualCost = &c.BalanceCost
	_, err := repo.Apply(ctx, &c)
	require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
	_, err = db.Exec(`INSERT INTO team_request_leases(id,team_id,user_id,api_key_id) VALUES($1,$2,$3,$4)`, c.FundingLeaseID, team, c.UserID, key)
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		got, err := repo.Apply(ctx, &c)
		require.NoError(t, err)
		require.Equal(t, i == 0, got.Applied)
	}
	var personal, company float64
	var leases int
	require.NoError(t, db.QueryRow(`SELECT u.balance,t.balance,(SELECT count(*) FROM team_request_leases) FROM users u,teams t WHERE u.id=$1 AND t.id=$2`, c.UserID, team).Scan(&personal, &company, &leases))
	require.Equal(t, 100.0, personal)
	require.Equal(t, 19.0, company)
	require.Zero(t, leases)
}

func TestUsageFundingSubsiteNonWallet(t *testing.T) {
	ctx := t.Context()
	repo, cmd, usage, client := durableBillingFixture(t)
	owner := mustCreateUser(t, client, &service.User{Email: "subsite@example.com", PasswordHash: "hash"})
	group := mustCreateGroup(t, client, &service.Group{Name: "subscription", Platform: service.PlatformOpenAI, SubscriptionType: service.SubscriptionTypeSubscription})
	var site int64
	require.NoError(t, repo.db.QueryRow(`INSERT INTO subsites(owner_user_id,site_name) VALUES($1,'subscribers') RETURNING id`, owner.ID).Scan(&site))
	_, err := repo.db.Exec(`UPDATE users SET subsite_id=$1 WHERE id=$2`, site, cmd.UserID)
	require.NoError(t, err)
	sub := mustCreateSubscription(t, client, &service.UserSubscription{UserID: cmd.UserID, GroupID: group.ID})
	cmd.SubscriptionID, cmd.SubscriptionCost, cmd.BalanceCost, cmd.BillingType = &sub.ID, 1, 0, service.BillingTypeSubscription
	usage.SubscriptionID, usage.GroupID, usage.BillingType = &sub.ID, &group.ID, cmd.BillingType
	require.NoError(t, repo.StageUsageBilling(ctx, &cmd, &usage))
	key := service.UsageBillingEventKey{RequestID: cmd.RequestID, APIKeyID: cmd.APIKeyID}
	out, err := repo.ApplyStagedUsageBilling(ctx, key)
	require.NoError(t, err)
	require.True(t, out.Settled)
	free := service.UsageBillingCommand{RequestID: "no-charge", UserID: cmd.UserID, APIKeyID: cmd.APIKeyID, FundingLeaseID: "free-request"}
	_, err = repo.db.Exec(`INSERT INTO personal_transfer_leases(id,user_id) VALUES($1,$2)`, free.FundingLeaseID, free.UserID)
	require.NoError(t, err)
	_, err = repo.Apply(ctx, &free)
	require.NoError(t, err)
	var balance, daily float64
	var leases, commissions int
	require.NoError(t, repo.db.QueryRow(`SELECT u.balance,s.daily_usage_usd,(SELECT count(*) FROM personal_transfer_leases),
        (SELECT count(*) FROM agent_usage_settlements) FROM users u JOIN user_subscriptions s ON s.user_id=u.id WHERE s.id=$1`, sub.ID).Scan(&balance, &daily, &leases, &commissions))
	require.Equal(t, 100.0, balance)
	require.Equal(t, 1.0, daily)
	require.Zero(t, leases)
	require.Zero(t, commissions)
}

func TestUsageFundingConcurrentTeamSubsiteReplay(t *testing.T) {
	ctx := t.Context()
	repo, base, usage, client := durableBillingFixture(t)
	db := repo.db
	member := mustCreateUser(t, client, &service.User{Email: "member@example.com", PasswordHash: "hash", Balance: 100})
	owner := mustCreateUser(t, client, &service.User{Email: "owner@example.com", PasswordHash: "hash"})
	group := mustCreateGroup(t, client, &service.Group{Name: "tenant", Platform: service.PlatformOpenAI})
	var site, team int64
	require.NoError(t, db.QueryRow(`INSERT INTO subsites(owner_user_id,site_name) VALUES($1,'tenant') RETURNING id`, owner.ID).Scan(&site))
	_, err := db.Exec(`UPDATE users SET subsite_id=$1 WHERE id IN ($2,$3)`, site, base.UserID, member.ID)
	require.NoError(t, err)
	require.NoError(t, db.QueryRow(`INSERT INTO teams(name,owner_user_id,subsite_id,balance) VALUES('tenant-team',$1,$2,20) RETURNING id`, base.UserID, site).Scan(&team))
	_, err = db.Exec(`INSERT INTO team_members(team_id,user_id,role) VALUES($1,$2,'owner'),($1,$3,'member')`, team, base.UserID, member.ID)
	require.NoError(t, err)
	terms := service.AgentBillingSnapshot{SubsiteID: &site, AgentUserID: owner.ID, GroupID: group.ID, CustomerRateMultiplier: 1,
		PurchaseMultiplier: .5, SellMultiplier: 1, BaseCost: .00000003, CustomerCost: .00000003, PurchaseAmount: .00000002, CommissionAmount: .00000001}
	byUser := map[int64][]service.UsageBillingEventKey{}
	for _, user := range []int64{base.UserID, member.ID} {
		var key int64
		require.NoError(t, db.QueryRow(`INSERT INTO api_keys(key,user_id,name,team_id) VALUES($1,$2,'tenant',$3) RETURNING id`, "tenant-"+strconv.FormatInt(user, 10), user, team).Scan(&key))
		for n := range 4 {
			c, u := base, usage
			c.RequestID = "tenant-" + strconv.FormatInt(user, 10) + "-" + strconv.Itoa(n)
			c.TeamID, c.APIKeyID, c.UserID, c.AgentPricing = &team, key, user, &terms
			c.BalanceCost, c.APIKeyQuotaCost, c.QuotedActualCost = terms.CustomerCost, terms.CustomerCost, &terms.CustomerCost
			c.FundingLeaseID = c.RequestID
			u.RequestID, u.APIKeyID, u.UserID, u.GroupID, u.AgentPricing = c.RequestID, key, user, &group.ID, &terms
			u.ActualCost, u.TotalCost = terms.CustomerCost, terms.BaseCost
			_, err = db.Exec(`INSERT INTO team_request_leases(id,team_id,user_id,api_key_id) VALUES($1,$2,$3,$4)`, c.FundingLeaseID, team, user, key)
			require.NoError(t, err)
			require.NoError(t, repo.StageUsageBilling(ctx, &c, &u))
			byUser[user] = append(byUser[user], service.UsageBillingEventKey{RequestID: c.RequestID, APIKeyID: key})
		}
	}
	start := make(chan struct{})
	failures := make(chan error, 4)
	for id, keys := range byUser {
		for range 2 {
			go func() {
				other := &usageBillingRepository{db: db}
				<-start
				_, err := other.applyStagedUsageBillingBatch(ctx, strconv.FormatInt(id, 10), keys)
				failures <- err
			}()
		}
	}
	close(start)
	for range 4 {
		require.NoError(t, <-failures)
	}
	var balance, commission string
	var counts [6]int
	require.NoError(t, db.QueryRow(`SELECT balance::text,
        (SELECT sum(commission_amount)::text FROM agent_usage_settlements WHERE subsite_id=$2 AND agent_user_id=$3 AND purchase_amount=.00000002),
        (SELECT count(*) FROM team_members WHERE team_id=$1 AND quota_used=.00000012),
        (SELECT count(*) FROM users WHERE subsite_id=$2 AND balance=100),
        (SELECT count(*) FROM usage_billing_quotes WHERE debited_team_id=$1 AND wallet_debit=.00000003),
        (SELECT count(*) FROM usage_billing_events WHERE schema_version=2 AND state='applied'),
        (SELECT count(*) FROM usage_logs),(SELECT count(*) FROM team_request_leases)
        FROM teams WHERE id=$1`, team, site, owner.ID).Scan(&balance, &commission, &counts[0], &counts[1], &counts[2], &counts[3], &counts[4], &counts[5]))
	require.Equal(t, "19.99999976", balance)
	require.Equal(t, "0.00000008", commission)
	require.Equal(t, [6]int{2, 2, 8, 8, 8, 0}, counts)
}
