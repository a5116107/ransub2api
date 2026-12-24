//go:build integration

package repository

import (
	"database/sql"
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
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

func TestUsageFundingMissingOwnerRollsBack(t *testing.T) {
	ctx := t.Context()
	repo, cmd, usage, _ := durableBillingFixture(t)
	cmd.APIKeyID, usage.APIKeyID = cmd.APIKeyID+1000000, cmd.APIKeyID+1000000
	_, err := repo.Apply(ctx, &cmd)
	require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
	_, err = repo.ApplyUsage(ctx, &cmd, &usage)
	require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
	_, err = repo.ApplyBatch(ctx, []*service.UsageBillingCommand{&cmd})
	require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
	require.NoError(t, repo.StageUsageBilling(ctx, &cmd, &usage))
	_, err = repo.ApplyStagedUsageBilling(ctx, service.UsageBillingEventKey{RequestID: cmd.RequestID, APIKeyID: cmd.APIKeyID})
	require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
	var protected bool
	require.NoError(t, repo.db.QueryRow(`SELECT balance=100 AND NOT EXISTS(SELECT 1 FROM usage_billing_dedup)
 AND NOT EXISTS(SELECT 1 FROM usage_logs) AND EXISTS(SELECT 1 FROM usage_billing_events WHERE state='blocked' AND request_id=$2)
 FROM users WHERE id=$1`, cmd.UserID, cmd.RequestID).Scan(&protected))
	require.True(t, protected)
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

func TestTeamWalletLegacyPersonalReceipts(t *testing.T) {
	ctx := t.Context()
	repo, base, usage, client := durableBillingFixture(t)
	db, uid := repo.db, base.UserID
	team, _ := fundingTeam(t, repo, uid)
	redis, _ := SharedConcurrencyRedisClients(t, 1)
	wallet := NewTeamRepository(db, redis[0])
	require.NoError(t, NewSettingRepository(client).Set(ctx, "teams_enabled", "true"))
	actor, err := NewUserRepository(client, db).GetByID(ctx, uid)
	require.NoError(t, err)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, sql, args...)
		require.NoError(t, err)
	}
	usage.User, usage.APIKey = nil, nil
	for _, id := range []string{"hot", "archive", "sale"} {
		cmd := base
		cmd.RequestID, cmd.FundingLeaseID, usage.RequestID = id, "old-"+id, id
		if id == "sale" {
			cmd.FundingLeaseID = gatewaySaleJournalLease(&cmd)
		}
		cmd.Normalize()
		raw, err := json.Marshal(service.UsageBillingEvent{Version: 1, Command: cmd, Usage: usage})
		require.NoError(t, err)
		exec(`INSERT INTO personal_transfer_leases(id,user_id) VALUES($1,$2)`, cmd.FundingLeaseID, uid)
		exec(`INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at)
 VALUES($1,$2,$3,1,$4::jsonb,now())`, id, cmd.APIKeyID, cmd.RequestFingerprint, string(raw))
		out, err := repo.ApplyStagedUsageBilling(ctx, service.UsageBillingEventKey{RequestID: id, APIKeyID: cmd.APIKeyID})
		require.NoError(t, err)
		require.True(t, out.Result.Applied)
		require.False(t, out.Result.BalanceQueued)
	}
	// Restore the exact leases left by legacy batch writers after settlement.
	exec(`INSERT INTO personal_transfer_leases(id,user_id,created_at)
 SELECT payload #>> '{command,funding_lease_id}',$1,staged_at FROM usage_billing_events WHERE api_key_id=$2 AND request_id<>'sale'`, uid, base.APIKeyID)
	exec(`WITH archived AS (DELETE FROM usage_billing_dedup WHERE request_id='archive'
 RETURNING request_id,api_key_id,request_fingerprint,created_at)
 INSERT INTO usage_billing_dedup_archive(request_id,api_key_id,request_fingerprint,created_at) SELECT * FROM archived`)
	exec(`UPDATE usage_billing_events SET state='complete' WHERE request_id='archive'`)
	check := func(leases int, review int64) {
		t.Helper()
		preview, err := wallet.PreviewTeamDeposit(ctx, uid, team)
		require.NoError(t, err)
		require.Equal(t, review, preview.Review)
		if review == 0 {
			require.Equal(t, preview.Balance, preview.Available)
		} else {
			require.Equal(t, json.Number("0.00000000"), preview.Available)
		}
		var n int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM personal_transfer_leases WHERE user_id=$1`, uid).Scan(&n))
		require.Equal(t, leases, n)
	}
	transfer := func(amount string) (*service.TeamWalletTransferResult, error) {
		return wallet.TransferWallet(ctx, actor, team, service.TeamWalletTransfer{Amount: json.Number(amount), RefID: "old-receipts"})
	}
	blocked := func() {
		t.Helper()
		check(2, 1)
		_, err := transfer("1")
		require.ErrorIs(t, err, service.ErrTeamUnsettledPersonalBilling)
	}
	check(2, 0)
	for _, state := range []string{"review", "active"} {
		exec(`UPDATE personal_transfer_leases SET funding_state=$1 WHERE id='old-hot'`, state)
		blocked()
	}
	exec(`UPDATE personal_transfer_leases SET funding_state='legacy' WHERE id='old-hot'`)
	exec(`INSERT INTO usage_billing_dedup_archive(request_id,api_key_id,request_fingerprint,created_at)
 SELECT request_id,api_key_id,'other',created_at FROM usage_billing_dedup WHERE request_id='hot'`)
	blocked()
	exec(`DELETE FROM usage_billing_dedup_archive WHERE request_id='hot'`)
	exec(`UPDATE usage_billing_events SET result=result||'{"BalanceQueued":true}' WHERE request_id='hot'`)
	blocked()
	exec(`UPDATE usage_billing_events SET result=result||'{"BalanceQueued":false}' WHERE request_id='hot'`)
	exec(`UPDATE personal_transfer_leases SET created_at=now()+interval '1 hour' WHERE id='old-hot'`)
	blocked()
	exec(`UPDATE personal_transfer_leases SET created_at=(SELECT staged_at FROM usage_billing_events WHERE request_id='hot') WHERE id='old-hot'`)
	exec(`UPDATE usage_billing_dedup_archive SET request_fingerprint='other' WHERE request_id='archive'`)
	blocked()
	exec(`UPDATE usage_billing_dedup_archive SET request_fingerprint=(SELECT request_fingerprint FROM usage_billing_events WHERE request_id='archive') WHERE request_id='archive'`)
	exec(`INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at,state)
 SELECT 'duplicate',api_key_id,request_fingerprint,1,payload,now(),'legacy' FROM usage_billing_events WHERE request_id='hot'`)
	blocked()
	exec(`DELETE FROM usage_billing_events WHERE request_id='duplicate'`)
	_, err = transfer("99")
	require.ErrorIs(t, err, service.ErrTeamUserInsufficientFunds)
	check(2, 0)
	exec(`ALTER TABLE team_wallet_ledger ADD CONSTRAINT reject_transfer CHECK(ref_id<>'old-receipts')`)
	_, err = transfer("1")
	require.ErrorContains(t, err, "reject_transfer")
	check(2, 0)
	exec(`ALTER TABLE team_wallet_ledger DROP CONSTRAINT reject_transfer`)
	for _, replay := range []bool{false, true} {
		result, err := transfer("1")
		require.NoError(t, err)
		require.Equal(t, replay, result.IdempotentReplay)
		require.Equal(t, json.Number("96.00000000"), result.UserBalance)
		require.Equal(t, json.Number("21.00000000"), result.TeamBalance)
		check(0, 0)
	}
	// Even a fully matching v1 receipt cannot release a sale journal fence.
	exec(`INSERT INTO personal_transfer_leases(id,user_id,created_at)
 SELECT payload #>> '{command,funding_lease_id}',$1,staged_at FROM usage_billing_events WHERE request_id='sale'`, uid)
	check(1, 1)
	_, err = wallet.TransferWallet(ctx, actor, team, service.TeamWalletTransfer{Amount: "1", RefID: "with-sale"})
	require.ErrorIs(t, err, service.ErrTeamUnsettledPersonalBilling)
	check(1, 1)
	exec(`UPDATE personal_transfer_leases SET funding_state='bounded',reserved_amount=0 WHERE user_id=$1`, uid)
	check(1, 1)
	exec(`UPDATE personal_transfer_leases SET id=E'\t' WHERE user_id=$1`, uid)
	check(1, 1)
}

func TestTeamWalletBoundedPersonalReceipts(t *testing.T) {
	ctx := t.Context()
	repo, cmd, usage, client := durableBillingFixture(t)
	uid, db := cmd.UserID, repo.db
	team, teamKey := fundingTeam(t, repo, uid)
	redis, _ := SharedConcurrencyRedisClients(t, 1)
	wallet := NewTeamRepository(db, redis[0])
	require.NoError(t, NewSettingRepository(client).Set(ctx, "teams_enabled", "true"))
	actor, err := NewUserRepository(client, db).GetByID(ctx, uid)
	require.NoError(t, err)
	keys := newAPIKeyRepositoryWithSQL(client, db)
	users := newUserRepositoryWithSQL(client, db)
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, q, args...)
		require.NoError(t, err)
	}
	check := func(pending, reserved, available json.Number, remaining float64) {
		t.Helper()
		preview, err := wallet.PreviewTeamDeposit(ctx, uid, team)
		require.NoError(t, err)
		require.Zero(t, preview.Review)
		require.Equal(t, pending, preview.Pending)
		require.Equal(t, reserved, preview.Reserved)
		require.Equal(t, available, preview.Available)
		balance, err := keys.ReadPersonalFundingBalance(ctx, uid)
		require.NoError(t, err)
		require.Equal(t, remaining, balance)
		refundable, err := users.RefundableBalance(ctx, uid)
		require.NoError(t, err)
		require.Equal(t, balance, refundable)
	}
	cmd.FundingLeaseID = "bound:" + strconv.FormatInt(cmd.APIKeyID, 10) + ":" + cmd.RequestID
	exec(`INSERT INTO personal_transfer_leases(id,user_id,funding_state,reserved_amount)
 VALUES ($2,$1,'bounded',2.00000001),('free',$1,'bounded',0)`, uid, cmd.FundingLeaseID)
	check("0.00000000", "2.00000001", "97.99999999", 97.99999999)
	// Only the matching user's personal event can replace reserved money.
	exec(`INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at)
 SELECT id,key_id,'test',1,jsonb_build_object('command',jsonb_build_object('UserID',payer,'BalanceCost',5,'funding_lease_id',$3::text)),now()
 FROM (VALUES ('foreign',-1,$1::bigint+1),('team',$2::bigint,$1)) AS e(id,key_id,payer)`, uid, teamKey, cmd.FundingLeaseID)
	// A second valid personal key or a different request must not spend this lease.
	other := mustCreateApiKey(t, client, &service.APIKey{UserID: uid, Key: "sk-fixture-other", Name: "other"})
	for _, wrong := range []service.UsageBillingEventKey{{RequestID: "different", APIKeyID: cmd.APIKeyID}, {RequestID: cmd.RequestID, APIKeyID: other.ID}} {
		bad, log := cmd, usage
		bad.RequestID, log.RequestID = wrong.RequestID, wrong.RequestID
		bad.APIKeyID, log.APIKeyID = wrong.APIKeyID, wrong.APIKeyID
		_, err := repo.ApplyUsage(ctx, &bad, &log)
		require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
		check("0.00000000", "2.00000001", "97.99999999", 97.99999999)
	}
	require.NoError(t, repo.StageUsageBilling(ctx, &cmd, &usage))
	// Even an internally consistent but unrelated request cannot consume the bound.
	exec(`INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at)
 SELECT 'wrong',api_key_id,request_fingerprint,schema_version,
 jsonb_set(jsonb_set(payload,'{command,RequestID}','"wrong"'),'{usage,RequestID}','"wrong"'),observed_at
 FROM usage_billing_events WHERE request_id=$1`, cmd.RequestID)
	check("2.00000000", "1.00000001", "96.99999999", 96.99999999)
	exec(`DELETE FROM usage_billing_events WHERE request_id='wrong'`)
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	hold := &service.BatchImageBalanceHoldCommand{UserID: uid, HoldAmount: 98}
	_, err = reserveUsageBillingBatchImageBalance(ctx, tx, hold)
	require.ErrorIs(t, err, service.ErrBatchImageInsufficientBalance)
	hold.HoldAmount = 97.99999999
	result, err := reserveUsageBillingBatchImageBalance(ctx, tx, hold)
	require.NoError(t, err)
	require.Equal(t, 2.00000001, *result.NewBalance)
	require.Equal(t, hold.HoldAmount, *result.FrozenBalance)
	require.NoError(t, tx.Rollback())
	check("1.00000000", "1.00000001", "97.99999999", 97.99999999)
	transfer := func(amount json.Number) error {
		_, err := wallet.TransferWallet(ctx, actor, team, service.TeamWalletTransfer{Amount: amount, RefID: "bounded"})
		return err
	}
	require.ErrorIs(t, transfer("98"), service.ErrTeamUserInsufficientFunds)
	exec(`UPDATE personal_transfer_leases SET reserved_amount=0.75 WHERE id=$1`, cmd.FundingLeaseID)
	check("1.00000000", "0.00000000", "99.00000000", 99)
	exec(`UPDATE personal_transfer_leases SET reserved_amount=2.00000001 WHERE id=$1`, cmd.FundingLeaseID)
	require.NoError(t, transfer("97.99999999"))
	check("1.00000000", "1.00000001", "0.00000000", 0)
	key := service.UsageBillingEventKey{RequestID: cmd.RequestID, APIKeyID: cmd.APIKeyID}
	exec(`ALTER TABLE usage_logs ADD CONSTRAINT reject_bounded CHECK (false) NOT VALID`)
	_, err = repo.ApplyStagedUsageBilling(ctx, key)
	require.ErrorContains(t, err, "reject_bounded")
	exec(`ALTER TABLE usage_logs DROP CONSTRAINT reject_bounded`)
	check("1.00000000", "1.00000001", "0.00000000", 0)
	var ok bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT u.balance=2.00000001 AND e.state='pending'
 AND NOT EXISTS(SELECT 1 FROM usage_billing_dedup WHERE request_id=$1 AND api_key_id=$2)
 FROM users u,usage_billing_events e WHERE u.id=$3 AND e.request_id=$1 AND e.api_key_id=$2`, cmd.RequestID, cmd.APIKeyID, uid).Scan(&ok))
	require.True(t, ok)
	for range 2 {
		_, err = repo.ApplyStagedUsageBilling(ctx, key)
		require.NoError(t, err)
		check("0.00000000", "0.00000000", "1.00000001", 1.00000001)
	}
	require.NoError(t, db.QueryRowContext(ctx, `SELECT u.balance=1.00000001 AND t.balance=117.99999999
 AND (SELECT array_agg(id) FROM personal_transfer_leases WHERE user_id=u.id)=ARRAY['free']
 FROM users u,teams t WHERE u.id=$1 AND t.id=$2`, uid, team).Scan(&ok))
	require.True(t, ok)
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

func agentJournalFixture(t *testing.T) (*usageBillingRepository, service.UsageBillingCommand, service.UsageLog, *userRepository) {
	t.Helper()
	repo, cmd, usage, client := durableBillingFixture(t)
	agent := mustCreateUser(t, client, &service.User{Email: "journal-seller@example.invalid", PasswordHash: "unused"})
	group := mustCreateGroup(t, client, &service.Group{Name: "journal-sale", Platform: service.PlatformOpenAI})
	terms, err := (service.AgentBillingSnapshot{AgentUserID: agent.ID, GroupID: group.ID,
		CustomerRateMultiplier: 1, PurchaseMultiplier: .5, SellMultiplier: 1}).WithBaseCost(1)
	require.NoError(t, err)
	cmd.AgentPricing, usage.AgentPricing, usage.GroupID = &terms, &terms, &group.ID
	cmd.Normalize()
	return repo, cmd, usage, newUserRepositoryWithSQL(client, repo.db)
}

func TestUsageFundingAgentJournalAfterDelete(t *testing.T) {
	ctx := t.Context()
	repo, cmd, usage, users := agentJournalFixture(t)
	require.NoError(t, users.Delete(ctx, cmd.UserID))
	for _, first := range []bool{true, false} {
		created, err := repo.StageUsageBillingForReceipt(ctx, &cmd, &usage)
		require.NoError(t, err)
		require.Equal(t, first, created)
	}
	key := service.UsageBillingEventKey{RequestID: cmd.RequestID, APIKeyID: cmd.APIKeyID}
	_, err := repo.ApplyStagedUsageBilling(ctx, key)
	require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
	pending, err := repo.PendingUsageBilling(ctx, 10)
	require.NoError(t, err)
	require.Empty(t, pending)
	var protected bool
	require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT state='blocked' AND failure_code='wallet_missing' AND attempts=0
		AND (SELECT balance=100 FROM users WHERE id=$3 AND deleted_at IS NOT NULL)
		AND EXISTS(SELECT 1 FROM personal_transfer_leases WHERE id=$4 AND user_id=$3)
		AND NOT EXISTS(SELECT 1 FROM usage_billing_dedup) AND NOT EXISTS(SELECT 1 FROM usage_logs)
		AND NOT EXISTS(SELECT 1 FROM agent_usage_settlements)
		FROM usage_billing_events WHERE request_id=$1 AND api_key_id=$2`,
		cmd.RequestID, cmd.APIKeyID, cmd.UserID, gatewaySaleJournalLease(&cmd)).Scan(&protected))
	require.True(t, protected)

	// No parent row exists for the lease FK. Keep the delivered bill anyway.
	cmd.UserID, cmd.RequestID, cmd.RequestFingerprint = 99999999, "absent-wallet", ""
	usage.UserID, usage.RequestID = cmd.UserID, cmd.RequestID
	require.NoError(t, repo.StageUsageBilling(ctx, &cmd, &usage))
	require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT state='blocked' AND failure_code='wallet_missing'
		AND NOT EXISTS(SELECT 1 FROM personal_transfer_leases WHERE id=$3)
		FROM usage_billing_events WHERE request_id=$1 AND api_key_id=$2`,
		cmd.RequestID, cmd.APIKeyID, gatewaySaleJournalLease(&cmd)).Scan(&protected))
	require.True(t, protected)
}

func TestUsageFundingAgentJournalFenceReplay(t *testing.T) {
	for _, batch := range []bool{false, true} {
		for _, history := range []string{"", "legacy_claim", "deleted_legacy_claim", "deleted_archived_claim"} {
			name := "single"
			if batch {
				name = "batch"
			}
			if history != "" {
				name += "_" + history
			}
			t.Run(name, func(t *testing.T) {
				ctx := t.Context()
				repo, cmd, usage, users := agentJournalFixture(t)
				if history != "" {
					_, err := repo.ApplyUsage(ctx, &cmd, &usage)
					require.NoError(t, err)
				}
				if history == "deleted_legacy_claim" || history == "deleted_archived_claim" {
					require.NoError(t, users.Delete(ctx, cmd.UserID))
					if history == "deleted_archived_claim" {
						_, err := repo.db.ExecContext(ctx, `WITH moved AS (DELETE FROM usage_billing_dedup
							WHERE request_id=$1 AND api_key_id=$2 RETURNING *)
							INSERT INTO usage_billing_dedup_archive(request_id,api_key_id,request_fingerprint,created_at)
							SELECT request_id,api_key_id,request_fingerprint,created_at FROM moved`, cmd.RequestID, cmd.APIKeyID)
						require.NoError(t, err)
					}
				}
				for range 2 {
					require.NoError(t, repo.StageUsageBilling(ctx, &cmd, &usage))
				}
				var holds int
				require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT count(*) FROM personal_transfer_leases WHERE user_id=$1", cmd.UserID).Scan(&holds))
				require.Equal(t, 1, holds, "repeated staging owns exactly one durable wallet fence")
				key := service.UsageBillingEventKey{RequestID: cmd.RequestID, APIKeyID: cmd.APIKeyID}
				for range 2 {
					var err error
					if batch {
						_, err = repo.applyStagedUsageBillingBatch(ctx, strconv.FormatInt(cmd.UserID, 10), []service.UsageBillingEventKey{key})
					} else {
						_, err = repo.ApplyStagedUsageBilling(ctx, key)
					}
					require.NoError(t, err)
				}
				require.NoError(t, repo.db.QueryRowContext(ctx, "SELECT count(*) FROM personal_transfer_leases WHERE user_id=$1", cmd.UserID).Scan(&holds))
				require.Zero(t, holds, "a committed debit or matching legacy claim releases only this event's fence")
				var balance float64
				var logs, commissions, claims int
				require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT balance,(SELECT count(*) FROM usage_logs),
					(SELECT count(*) FROM agent_usage_settlements),
					(SELECT count(*) FROM usage_billing_dedup)+(SELECT count(*) FROM usage_billing_dedup_archive)
					FROM users WHERE id=$1`, cmd.UserID).Scan(&balance, &logs, &commissions, &claims))
				require.Equal(t, 99.0, balance)
				require.Equal(t, []int{1, 1}, []int{logs, commissions})
				require.Equal(t, 1, claims)
			})
		}
	}
}

type teamLeaseReportRow struct {
	Team, Member, Key int64
	Created           time.Time
	Amount, Finding   string
	Request           sql.NullString
}

// ReadTeamLeaseReport runs the operator's complete read-only script in the
// same private database as the SQL or HTTP fixture.
func ReadTeamLeaseReport(t *testing.T, db *sql.DB) map[string]teamLeaseReportRow {
	t.Helper()
	report, err := os.ReadFile("../../../deploy/check-team-request-leases.sql")
	require.NoError(t, err)
	rows, err := db.QueryContext(t.Context(), string(report))
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	result := make(map[string]teamLeaseReportRow)
	for rows.Next() {
		var id string
		var row teamLeaseReportRow
		require.NoError(t, rows.Scan(&id, &row.Team, &row.Member, &row.Key, &row.Created, &row.Amount, &row.Request, &row.Finding))
		require.NotContains(t, result, id)
		result[id] = row
	}
	require.NoError(t, rows.Err())
	return result
}

func TestUsageFundingTeamLeaseAudit(t *testing.T) {
	ctx := t.Context()
	repo, base, usage, _ := durableBillingFixture(t)
	team, key := fundingTeam(t, repo, base.UserID)
	want := map[string]string{
		"in-flight": "no_event", "retry": "pending", "failed": "blocked", "stale": "complete",
		"wrong-team": "identity_mismatch", "wrong-key": "identity_mismatch", "wrong-user": "identity_mismatch",
		"duplicate": "multiple_events",
	}
	for id, finding := range want {
		_, err := repo.db.ExecContext(ctx, `INSERT INTO team_request_leases(id,team_id,user_id,api_key_id,reserved_amount)
			VALUES($1,$2,$3,$4,0.12345678)`, id, team, base.UserID, key)
		require.NoError(t, err)
		if finding == "no_event" {
			continue
		}
		cmd, u := base, usage
		owner := team
		cmd.APIKeyID, cmd.TeamID, cmd.FundingLeaseID = key, &owner, id
		cmd.QuotedActualCost = &cmd.BalanceCost
		switch id {
		case "wrong-team":
			owner++
		case "wrong-key":
			cmd.APIKeyID = base.APIKeyID
		case "wrong-user":
			cmd.UserID++
		}
		cmd.RequestID = "request-" + id
		u.APIKeyID, u.UserID, u.RequestID = cmd.APIKeyID, cmd.UserID, cmd.RequestID
		require.NoError(t, repo.StageUsageBilling(ctx, &cmd, &u))
		if finding == "multiple_events" {
			for _, request := range []string{"second", "third"} {
				cmd.RequestID, u.RequestID, cmd.RequestFingerprint = request, request, ""
				require.NoError(t, repo.StageUsageBilling(ctx, &cmd, &u))
			}
		}
		if finding == "blocked" || finding == "complete" {
			_, err = repo.db.ExecContext(ctx, `UPDATE usage_billing_events SET state=$1 WHERE request_id=$2`, finding, cmd.RequestID)
			require.NoError(t, err)
		}
	}
	got := make(map[string]string)
	for id, row := range ReadTeamLeaseReport(t, repo.db) {
		require.Equal(t, []int64{team, base.UserID, key}, []int64{row.Team, row.Member, row.Key})
		require.False(t, row.Created.IsZero())
		require.Equal(t, "0.12345678", row.Amount)
		switch want[id] {
		case "pending", "blocked", "complete":
			require.Equal(t, "request-"+id, row.Request.String)
		default:
			require.False(t, row.Request.Valid, "ambiguous or mismatched requests must stay unlinked")
		}
		got[id] = row.Finding
	}
	require.Equal(t, want, got)
	t.Logf("leases=%d findings=%v", len(got), got)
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

func TestUsageFundingCacheDebitRecovery(t *testing.T) {
	ctx := t.Context()
	repo, seed, _, client := durableBillingFixture(t)
	db := repo.db
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Default.RateMultiplier = 1
	user := &service.User{ID: seed.UserID, Balance: 100}
	key := &service.APIKey{ID: seed.APIKeyID, UserID: user.ID, User: user}
	account := &service.Account{ID: seed.AccountID, Platform: service.PlatformGemini, Type: service.AccountTypeAPIKey}
	users := NewUserRepository(client, db)
	svc := service.NewGatewayService(nil, nil, NewUsageLogRepository(client, db), repo, users, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, nil, nil, nil, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	keys := newAPIKeyRepositoryWithSQL(client, db)
	cacheRepo := NewGeminiCachedContentRepository(db)
	cache := service.NewGeminiCachedContentService(cacheRepo, nil, cfg)
	expires := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	group := mustCreateGroup(t, client, &service.Group{Name: "cache-debit", Platform: service.PlatformGemini, RateMultiplier: 1})
	_, err := db.ExecContext(ctx, `UPDATE api_keys SET group_id=$1 WHERE id=$2`, group.ID, key.ID)
	require.NoError(t, err)
	record := &service.GeminiCachedContent{PublicID: "test", UserID: user.ID, APIKeyID: key.ID, AccountID: account.ID, GroupID: group.ID,
		UpstreamName: "cachedContents/example", Model: "gemini-3.6-flash", UpstreamModel: "models/gemini-3.6-flash", TotalTokenCount: 1000, ExpireTime: expires}
	key.GroupID = &record.GroupID
	balance := 100.0
	var previousReceipt string
	for i, id := range []string{service.GeminiCachedContentCreateUsageRequestID("test"), service.GeminiCachedContentPatchUsageRequestID("test")} {
		result := &service.ForwardResult{RequestID: id, Model: "gemini-3.6-flash", CacheStorageTokenHours: 1000}
		if i == 0 {
			result.Usage.InputTokens = 1000
		}
		input := &service.RecordUsageInput{Result: result, User: user, APIKey: key, Account: account, PricingAt: time.Now()}
		cost, err := svc.QuoteUsageCost(ctx, input)
		require.NoError(t, err)
		require.Positive(t, cost)
		write := &service.GeminiCacheWrite{Record: record}
		if i > 0 {
			write.Mutation, err = cache.BeginMutation(ctx, record)
			require.NoError(t, err)
			write.ExpireTime = expires.Add(time.Hour)
		}
		result.RequestID = service.GeminiCachedContentCreateUsageRequestID("other")
		require.ErrorIs(t, cache.PersistUsage(ctx, svc, write, input), service.ErrUsageBillingRequestConflict)
		result.RequestID = id
		// The journal insert happens first. Failing the cache write must undo it.
		_, err = db.Exec(`ALTER TABLE gemini_cached_contents ADD CONSTRAINT reject_binding CHECK(false) NOT VALID`)
		require.NoError(t, err)
		require.ErrorContains(t, cache.PersistUsage(ctx, svc, write, input), "reject_binding")
		require.False(t, write.Staged())
		_, err = db.Exec(`ALTER TABLE gemini_cached_contents DROP CONSTRAINT reject_binding`)
		require.NoError(t, err)
		var count int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM usage_billing_events WHERE request_id=$1`, id).Scan(&count))
		require.Zero(t, count)
		before, err := cacheRepo.GetForOwner(ctx, key.ID, record.PublicID)
		if i == 0 {
			require.ErrorIs(t, err, service.ErrGeminiCachedContentNotFound)
		} else {
			require.NoError(t, err)
			require.True(t, before.ExpireTime.Equal(expires))
		}
		_, err = db.Exec(`ALTER TABLE usage_logs ADD CONSTRAINT reject_cache CHECK(false) NOT VALID`)
		require.NoError(t, err)
		require.NoError(t, cache.PersistUsage(ctx, svc, write, input))
		require.True(t, write.Staged())
		var receipt, payload string
		require.NoError(t, db.QueryRow(`SELECT payload->>'cache_write_receipt',payload::text FROM usage_billing_events WHERE request_id=$1 AND api_key_id=$2`, id, key.ID).Scan(&receipt, &payload))
		require.NotEmpty(t, receipt)
		require.NotEqual(t, previousReceipt, receipt)
		previousReceipt = receipt
		require.NotContains(t, payload, record.UpstreamName)
		retry := &service.GeminiCacheWrite{Record: record, Mutation: write.Mutation, ExpireTime: write.ExpireTime}
		require.ErrorIs(t, cache.PersistUsage(ctx, svc, retry, input), service.ErrUsageBillingRequestConflict)
		require.False(t, retry.Staged())
		after, err := cacheRepo.GetForOwner(ctx, key.ID, record.PublicID)
		require.NoError(t, err)
		require.True(t, after.ExpireTime.Equal(expires.Add(time.Duration(i)*time.Hour)))
		require.Equal(t, record.ID, after.ID)
		require.ErrorIs(t, cache.PersistUsage(ctx, svc, write, input), service.ErrUsageBillingRequestConflict)
		_, err = db.Exec(`ALTER TABLE usage_logs DROP CONSTRAINT reject_cache`)
		require.NoError(t, err)
		var pending bool
		require.NoError(t, db.QueryRow(`SELECT state='pending' AND (payload #>> '{command,BalanceCost}')::numeric=$3
 AND NOT EXISTS(SELECT 1 FROM personal_transfer_leases WHERE user_id=$4)
 FROM usage_billing_events WHERE request_id=$1 AND api_key_id=$2`, id, key.ID, cost, user.ID).Scan(&pending))
		require.True(t, pending)
		balance = service.QuantizeUsageBillingAmount(balance - cost)
		spendable, err := keys.ReadPersonalFundingBalance(ctx, user.ID)
		require.NoError(t, err)
		require.Equal(t, balance, spendable)
		refundable, err := newUserRepositoryWithSQL(client, db).RefundableBalance(ctx, user.ID)
		require.NoError(t, err)
		require.Equal(t, spendable, refundable)
		for _, first := range []bool{true, false} {
			out, err := repo.ApplyStagedUsageBilling(ctx, service.UsageBillingEventKey{RequestID: id, APIKeyID: key.ID})
			require.NoError(t, err)
			require.Equal(t, first, out.Result.Applied)
			require.True(t, out.Settled)
		}
		var actual float64
		require.NoError(t, db.QueryRow(`SELECT balance FROM users WHERE id=$1`, user.ID).Scan(&actual))
		require.Equal(t, balance, actual)
	}
}

func TestUsageFundingCachePinnedExtensionRecovery(t *testing.T) {
	ctx := t.Context()
	repo, seed, _, client := durableBillingFixture(t)
	db := repo.db
	cfg := &config.Config{RunMode: config.RunModeStandard}
	group := mustCreateGroup(t, client, &service.Group{Name: "cache-pinned", Platform: service.PlatformGemini, RateMultiplier: 1})
	user := &service.User{ID: seed.UserID, Balance: 100}
	key := &service.APIKey{ID: seed.APIKeyID, UserID: user.ID, User: user, GroupID: &group.ID, Group: group}
	_, err := db.ExecContext(ctx, `UPDATE api_keys SET group_id=$1 WHERE id=$2`, group.ID, key.ID)
	require.NoError(t, err)
	svc := service.NewGatewayService(nil, nil, NewUsageLogRepository(client, db), repo, NewUserRepository(client, db), nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, nil, nil, nil, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	cacheRepo := NewGeminiCachedContentRepository(db)
	cache := service.NewGeminiCachedContentService(cacheRepo, nil, cfg)
	baseline := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	record := &service.GeminiCachedContent{PublicID: "pinned", UserID: user.ID, APIKeyID: key.ID, AccountID: seed.AccountID, GroupID: group.ID,
		UpstreamName: "cachedContents/example", Model: "gemini-2.5-pro", UpstreamModel: "models/gemini-2.5-pro", TotalTokenCount: 1_000_000, ExpireTime: baseline}
	require.NoError(t, cacheRepo.Create(ctx, record))
	in := &service.RecordUsageInput{Result: &service.ForwardResult{Model: record.Model}, User: user, APIKey: key,
		Account: &service.Account{ID: seed.AccountID, Platform: service.PlatformGemini, Type: service.AccountTypeAPIKey}}
	require.NoError(t, svc.PinCacheExtensionPrice(ctx, in, record, baseline.Add(time.Hour)))
	quote, err := svc.QuoteUsageCost(ctx, in)
	require.NoError(t, err)
	require.Equal(t, 4.5, quote)
	id := in.Result.RequestID
	mutation, err := cache.BeginPatch(ctx, record, svc, in)
	require.NoError(t, err)
	require.Empty(t, key.FundingLeaseID)
	require.NotSame(t, key, in.APIKey)
	var held float64
	checkBound := func(want float64) {
		t.Helper()
		require.NoError(t, db.QueryRowContext(ctx, `SELECT reserved_amount FROM personal_transfer_leases
			WHERE user_id=$1 AND id=$2 AND funding_state='bounded'`, user.ID, in.APIKey.FundingLeaseID).Scan(&held))
		require.Equal(t, want, held)
	}
	checkBound(4.5)
	group.RateMultiplier = 3
	w := &service.GeminiCacheWrite{Record: record, Mutation: mutation, ExpireTime: baseline.Add(30 * time.Minute)}
	// Neither omitting the bill nor retaining the original full-hour charge is valid.
	require.ErrorIs(t, cache.PersistUsage(ctx, svc, w, nil), service.ErrUsageBillingRequestConflict)
	require.ErrorIs(t, cache.PersistUsage(ctx, svc, w, in), service.ErrUsageBillingRequestConflict)
	require.False(t, w.Staged())
	var events int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM usage_billing_events WHERE api_key_id=$1`, key.ID).Scan(&events))
	require.Zero(t, events)
	saved, err := cacheRepo.GetForOwner(ctx, key.ID, record.PublicID)
	require.NoError(t, err)
	require.True(t, baseline.Equal(saved.ExpireTime))

	in.Result.CacheStorageTokenHours = w.ExtensionTokenHours()
	_, err = db.Exec(`ALTER TABLE usage_logs ADD CONSTRAINT reject_pinned CHECK(false) NOT VALID`)
	require.NoError(t, err)
	require.NoError(t, cache.PersistUsage(ctx, svc, w, in))
	require.True(t, w.Staged())
	_, err = db.Exec(`ALTER TABLE usage_logs DROP CONSTRAINT reject_pinned`)
	require.NoError(t, err)
	saved, err = cacheRepo.GetForOwner(ctx, key.ID, record.PublicID)
	require.NoError(t, err)
	require.True(t, w.ExpireTime.Equal(saved.ExpireTime))
	spendable, err := newAPIKeyRepositoryWithSQL(client, db).ReadPersonalFundingBalance(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, 97.75, spendable)
	checkBound(2.25)
	for _, first := range []bool{true, false} {
		out, err := repo.ApplyStagedUsageBilling(ctx, service.UsageBillingEventKey{RequestID: id, APIKeyID: key.ID})
		require.NoError(t, err)
		require.Equal(t, first, out.Result.Applied)
		require.True(t, out.Settled)
		require.Equal(t, 2.25, out.Event.Command.BalanceCost)
		require.Equal(t, 1.0, out.Event.Usage.RateMultiplier)
	}
	var correct bool
	require.NoError(t, db.QueryRow(`SELECT balance=97.75 AND NOT EXISTS (SELECT 1 FROM personal_transfer_leases WHERE user_id=$3) AND
		(SELECT COUNT(*) FROM usage_logs WHERE api_key_id=$1 AND request_id=$2 AND actual_cost=2.25)=1 AND
		(SELECT COUNT(*) FROM usage_billing_quotes WHERE api_key_id=$1 AND wallet_debit=2.25)=1
		FROM users WHERE id=$3`, key.ID, id, user.ID).Scan(&correct))
	require.True(t, correct)
}

// TestUsageFundingGatewayToLedger exercises the quote and store boundaries with
// admitted snapshots, without forwarding to a model or enabling team admission.
func TestUsageFundingGatewayToLedger(t *testing.T) {
	for _, tc := range []struct {
		name, platform, model string
		total                 float64
		journal               bool
	}{
		{"openai-direct", service.PlatformOpenAI, "gpt-5.2", .00455, false},
		{"messages-journal", service.PlatformAnthropic, "claude-sonnet-4", .006, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			repo, seed, _, client := durableBillingFixture(t)
			db := repo.db
			user := &service.User{ID: seed.UserID, Balance: 100}
			agent := mustCreateUser(t, client, &service.User{Email: "gateway-agent@example.invalid", PasswordHash: "fixture"})
			group := mustCreateGroup(t, client, &service.Group{Name: "gateway-sale", Platform: tc.platform, RateMultiplier: 3})
			saleFactor, procurementFactor := 2.0, 2.0
			account := mustCreateAccount(t, client, &service.Account{
				Name: "gateway-funded-account", Platform: tc.platform, Type: service.AccountTypeAPIKey,
				GroupRateMultiplier: &saleFactor, RateMultiplier: &procurementFactor,
				Extra: map[string]any{"quota_limit": 100.0},
			})
			team, keyID := fundingTeam(t, repo, user.ID)
			key := &service.APIKey{ID: keyID, UserID: user.ID, User: user, GroupID: &group.ID, Group: group, TeamID: &team,
				Quota: 10, RateLimit5h: 20, FundingLeaseID: "lease:" + seed.RequestID,
				AgentPricing: &service.AgentBillingSnapshot{AgentUserID: agent.ID, GroupID: group.ID,
					CustomerRateMultiplier: .5, PurchaseMultiplier: .5, SellMultiplier: 1.5},
			}
			_, err := db.ExecContext(ctx, "UPDATE api_keys SET group_id=$1,quota=$2,rate_limit_5h=$3 WHERE id=$4", group.ID, key.Quota, key.RateLimit5h, keyID)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, "INSERT INTO team_request_leases(id,team_id,user_id,api_key_id,reserved_amount) VALUES($1,$2,$3,$4,.10)", key.FundingLeaseID, team, user.ID, keyID)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, "INSERT INTO user_platform_quotas(user_id,platform,daily_limit_usd) VALUES($1,$2,100)", user.ID, tc.platform)
			require.NoError(t, err)
			rates := NewUserGroupRateRepository(db)
			current := 6.0
			require.NoError(t, rates.SyncUserGroupRates(ctx, user.ID, map[int64]*float64{group.ID: &current}))

			var ledger service.UsageBillingRepository = repo
			repo.EnableBalanceMerge(service.BalanceMergeScope{All: true})
			if tc.journal {
				// Drop only the synchronous ApplyUsage interface. All journal
				// methods still exercise the same live PostgreSQL repository.
				ledger = struct {
					service.UsageBillingRepository
					service.DurableUsageBillingRepository
				}{repo, repo}
			}
			cfg := &config.Config{RunMode: config.RunModeStandard}
			cfg.Runtime.Role = config.RuntimeRoleGateway
			cfg.Default.RateMultiplier = 1
			users, groups, keyRepo := NewUserRepository(client, db), NewGroupRepository(client, db), NewAPIKeyRepository(client, db)
			limits := NewUserPlatformQuotaServiceAdapter(NewUserPlatformQuotaRepository(client))
			keys := service.NewAPIKeyService(keyRepo, users, groups, nil, rates, nil, cfg)
			pricing := service.NewBillingService(cfg, nil)
			redis, _ := SharedConcurrencyRedisClients(t, 1)
			redisCache := NewBillingCache(redis[0])
			require.NoError(t, redisCache.SetUserBalance(ctx, user.ID, 100))
			cache := service.NewBillingCacheService(redisCache, users, nil, keyRepo, nil, rates, cfg, limits)
			t.Cleanup(cache.Stop)
			usage := NewUsageLogRepository(client, db)
			deferred := &service.DeferredService{}
			at := time.Now()
			var record func() error
			wantSale := service.QuantizeUsageBillingAmount(tc.total * 1.5)
			if tc.platform == service.PlatformOpenAI {
				svc := service.NewOpenAIGatewayService(nil, nil, usage, ledger, users, nil, rates, nil, cfg, nil, nil, pricing, nil, cache, nil, deferred, nil, nil, nil, nil, nil, nil, limits)
				t.Cleanup(svc.StopOpenAICodexTicketHarvester)
				t.Cleanup(svc.CloseOpenAIWSPool)
				record = func() error {
					return svc.RecordUsage(ctx, &service.OpenAIRecordUsageInput{Result: &service.OpenAIForwardResult{
						Model: tc.model, RequestID: seed.RequestID, Usage: service.OpenAIUsage{InputTokens: 1000, OutputTokens: 200},
					}, Account: account, User: user, APIKey: key, APIKeyService: keys, PricingAt: at, QuotaPlatform: tc.platform})
				}
			} else {
				svc := service.NewGatewayService(nil, groups, usage, ledger, users, nil, rates, nil, cfg, nil, nil,
					pricing, nil, cache, nil, nil, deferred, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, limits)
				input := &service.RecordUsageInput{Result: &service.ForwardResult{
					Model: tc.model, RequestID: seed.RequestID, Usage: service.ClaudeUsage{InputTokens: 1000, OutputTokens: 200},
				}, Account: account, User: user, APIKey: key, APIKeyService: keys, PricingAt: at, QuotaPlatform: tc.platform}
				quote, err := svc.QuoteUsageCost(ctx, input)
				require.NoError(t, err)
				require.Equal(t, wantSale, quote)
				record = func() error { return svc.RecordUsage(ctx, input) }
			}
			require.NoError(t, record())
			changed := 9.0
			require.NoError(t, rates.SyncUserGroupRates(ctx, user.ID, map[int64]*float64{group.ID: &changed}))
			require.NoError(t, record(), "replay uses the admitted rate and the same funding identity")
			cache.Stop() // Check Redis only after any async finalizers have drained.
			cached, err := redisCache.GetUserBalance(ctx, user.ID)
			require.NoError(t, err)
			require.Equal(t, 100.0, cached)

			var personal, teamBalance, memberUsage, daily, monthly, keyQuota, keyWindow, accountQuota float64
			require.NoError(t, db.QueryRowContext(ctx, `SELECT u.balance,t.balance,m.quota_used,t.daily_usage_usd,t.monthly_usage_usd,
				k.quota_used,k.usage_5h,(a.extra->>'quota_used')::numeric
				FROM teams t JOIN team_members m ON m.team_id=t.id JOIN users u ON u.id=m.user_id
				JOIN api_keys k ON k.id=$2 JOIN accounts a ON a.id=$3 WHERE t.id=$1 AND u.id=$4`,
				team, keyID, account.ID, user.ID).Scan(&personal, &teamBalance, &memberUsage, &daily, &monthly, &keyQuota, &keyWindow, &accountQuota))
			require.Equal(t, 100.0, personal)
			require.Equal(t, service.QuantizeUsageBillingAmount(20-wantSale), teamBalance)
			require.Equal(t, []float64{wantSale, wantSale, wantSale, wantSale, wantSale}, []float64{memberUsage, daily, monthly, keyQuota, keyWindow})
			require.Equal(t, tc.total*2, accountQuota)
			personalPlatform, err := limits.GetByUserPlatform(ctx, user.ID, tc.platform)
			require.NoError(t, err)
			require.Zero(t, personalPlatform.DailyUsageUSD)
			require.Zero(t, personalPlatform.WeeklyUsageUSD)
			require.Zero(t, personalPlatform.MonthlyUsageUSD)

			var billedTeam, billedGroup, billedAccount int64
			var total, actual, multiplier, quote, debit, purchase, commission float64
			var noPersonalDebit bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT q.debited_team_id,l.group_id,l.account_id,l.total_cost,l.actual_cost,l.rate_multiplier,
				q.quoted_actual_cost,q.wallet_debit,q.debited_user_id IS NULL,a.purchase_amount,a.commission_amount
				FROM usage_billing_quotes q JOIN usage_logs l USING(request_id,api_key_id)
				JOIN agent_usage_settlements a USING(request_id,api_key_id)
				WHERE q.request_id=$1 AND q.api_key_id=$2 AND a.agent_user_id=$3`, seed.RequestID, keyID, agent.ID).
				Scan(&billedTeam, &billedGroup, &billedAccount, &total, &actual, &multiplier, &quote, &debit, &noPersonalDebit, &purchase, &commission))
			require.Equal(t, []int64{team, group.ID, account.ID}, []int64{billedTeam, billedGroup, billedAccount})
			require.Equal(t, []float64{tc.total, wantSale, 1.5, wantSale, wantSale}, []float64{total, actual, multiplier, quote, debit})
			require.Equal(t, service.QuantizeUsageBillingAmount(tc.total*.5), purchase)
			require.Equal(t, tc.total, commission)
			require.True(t, noPersonalDebit)

			var rows, commissions, leases, queued, requests, inputs, outputs int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM usage_logs),
				(SELECT count(*) FROM agent_usage_settlements),(SELECT count(*) FROM team_request_leases),
				(SELECT count(*) FROM billing_balance_pending),requests,input_tokens,output_tokens
				FROM team_usage_daily WHERE team_id=$1 AND user_id=$2`, team, user.ID).
				Scan(&rows, &commissions, &leases, &queued, &requests, &inputs, &outputs))
			require.Equal(t, []int{1, 1, 0, 0, 1, 1000, 200}, []int{rows, commissions, leases, queued, requests, inputs, outputs})
			if tc.journal {
				var version int
				require.NoError(t, db.QueryRowContext(ctx, "SELECT schema_version FROM usage_billing_events WHERE request_id=$1 AND api_key_id=$2", seed.RequestID, keyID).Scan(&version))
				require.Equal(t, 2, version)
			}
		})
	}
}
