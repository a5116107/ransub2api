//go:build integration

package repository_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestAgentManagementHTTP(t *testing.T) {
	ctx := t.Context()
	sale := newSaleHTTPFixture(t, service.PlatformAnthropic, teamFundingMessagesJSON, nil)
	f := teamHTTPFixtureFor(t, sale.TeamFundingHTTPFixture)
	api := newCollaborationHTTP(t, f)
	const root = "/api/v1/admin/affiliates/agents"
	const self = "/api/v1/user/aff/agent"
	adminID := f.newUser("agent-admin@test.invalid")
	f.exec(`UPDATE users SET role='admin' WHERE id=$1`, adminID)
	operator, agent, customer := f.token(adminID), f.token(sale.agentID), f.token(f.UserID)
	admin := func(method, path, body string, want int) string {
		t.Helper()
		return api.request(operator, method, root+path, body, want)
	}
	mine := func(method, path, body string, want int) string {
		t.Helper()
		return api.request(agent, method, self+path, body, want)
	}
	id := fmt.Sprintf("/%d", sale.agentID)
	group := fmt.Sprintf("/groups/%d", sale.group.ID)
	api.request("", "GET", root, "", 401)
	api.request(customer, "GET", root, "", 403)
	admin("GET", "", "", 423)
	_, err := api.settings.AcceptAdminCompliance(ctx, service.AdminComplianceAcceptInput{AdminUserID: adminID, Language: "en", Phrase: service.AdminComplianceAckPhraseEN})
	require.NoError(t, err)
	require.Contains(t, admin("GET", "", "", 200), "seller@example.invalid")
	api.request(customer, "GET", self+"/groups", "", 403)
	require.Contains(t, mine("GET", "/groups", "", 200), "sale-text")
	require.Contains(t, admin("GET", id+"/groups", "", 200), "sale-text")
	mine("PUT", group+"/rate", `{"sell_multiplier":3}`, 403)
	const on = `{"enabled":true}`
	const off = `{"enabled":false}`
	const buy = `{"purchase_multiplier":0.625}`
	const sell = `{"sell_multiplier":2.5}`
	sale.setting(service.SettingKeyStepUpEnabled, "true")
	for _, p := range []string{id, id + group, id + group + "/enabled"} {
		require.Contains(t, admin("PUT", p, on, 403), "STEP_UP_TOTP_NOT_ENABLED")
	}
	for _, p := range []string{id + "/settlements", id + "/ledger/1/reversals"} {
		require.Contains(t, admin("POST", p, on, 403), "STEP_UP_TOTP_NOT_ENABLED")
	}
	sale.setting(service.SettingKeyStepUpEnabled, "false")
	admin("PUT", "/0", on, 400)
	admin("PUT", id, `{"enabled":true,"enabled":false}`, 400)
	admin("PUT", id, `{"enabled":null}`, 400)
	for _, n := range []string{"100.1", "0.1234567", "-1", `"2"`, "null", "0.62500000000000001"} {
		admin("PUT", id+group, `{"purchase_multiplier":`+n+`}`, 400)
	}
	admin("PUT", id+group, `{"purchase_multiplier":3}`, 409)
	admin("PUT", id+group+"/enabled", off, 200)
	admin("PUT", id+group, buy, 200)
	sale.setting("agent_reseller_enabled", "TRUE")
	mine("PUT", group+"/rate", sell, 403)
	sale.setting("agent_reseller_enabled", "true")
	mine("PUT", group+"/rate", sell, 409)
	admin("PUT", id+group+"/enabled", on, 200)
	mine("PUT", group+"/rate", `{"sell_multiplier":0.624999}`, 409)
	mine("PUT", group+"/rate", `{"sell_multiplier":0.6250001}`, 400)
	mine("PUT", group+"/rate", sell, 200)
	require.Contains(t, api.request(agent, "GET", "/api/v1/user/aff", "", 200), `"is_agent":true`)
	other := f.newUser("another-agent@test.invalid")
	otherPath := fmt.Sprintf("/%d", other)
	require.Contains(t, admin("GET", "?search=ANOTHER-AGENT", "", 200), "another-agent@test.invalid")
	admin("PUT", otherPath+group, buy, 409)
	admin("PUT", otherPath, on, 200)
	admin("PUT", otherPath+group, buy, 200)
	require.Contains(t, admin("GET", otherPath+"/groups", "", 200), `"sell_multiplier":0.625000`)
	admin("PUT", otherPath, off, 200)
	req := sale.send(ctx, "POST", saleMainHost, "/v1/messages", saleMessagesBody, sale.key.Key, nil)
	require.Equal(t, 200, req.Code, req.Body.String())
	event := req.Header().Get(service.ProviderUsageIDHeader)
	sale.checkCharge(event, sale.group.ID, sale.agentID, 0, .006, .015, .00375)
	mine("PUT", group+"/rate", `{"sell_multiplier":4}`, 200)
	site := sale.site(sale.agentID, "agent-site.test.invalid")
	var siteEntry int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO agent_usage_settlements(request_id,api_key_id,user_id,agent_user_id,group_id,actual_cost,purchase_multiplier,sell_multiplier,base_cost,purchase_amount,commission_amount,subsite_id)
 SELECT 'site-entry',api_key_id,user_id,agent_user_id,group_id,actual_cost,purchase_multiplier,sell_multiplier,base_cost,purchase_amount,commission_amount,$1 FROM agent_usage_settlements WHERE request_id=$2 RETURNING id`, site, event).Scan(&siteEntry))
	wallet := func() string {
		var v string
		require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT string_agg(balance::text,',' ORDER BY id) FROM users WHERE id IN ($1,$2)`, f.UserID, sale.agentID).Scan(&v))
		return v
	}
	before := wallet()
	entries := siteResponse[[]service.AgentUsageSettlement](t, admin("GET", id+"/ledger", "", 200))
	require.Len(t, entries, 1)
	row := entries[0]
	require.Equal(t, event, row.RequestID)
	require.Equal(t, "0.01125000", row.CommissionAmount.String())
	require.Equal(t, "2.500000", row.SellMultiplier.String())
	require.Equal(t, "sale-text", row.GroupName)
	require.NotEmpty(t, row.UserEmail)
	own := siteResponse[[]service.AgentUsageSettlement](t, mine("GET", fmt.Sprintf("/settlements?group_id=%d&user_id=%d&limit=1", sale.group.ID, f.UserID), "", 200))
	require.Len(t, own, 1)
	require.NotEqual(t, row.UserEmail, own[0].UserEmail)
	require.Contains(t, own[0].UserEmail, "*")
	f.exec(`UPDATE users SET username='invited-customer' WHERE id=$1`, f.UserID)
	f.exec(`INSERT INTO user_affiliate_ledger(user_id,action,amount,source_user_id) VALUES($1,'accrue',1.25,$2)`, sale.agentID, f.UserID)
	checkInvite := func(visible bool) {
		t.Helper()
		detail := siteResponse[service.AffiliateDetail](t, api.request(agent, "GET", "/api/v1/user/aff", "", 200))
		require.Len(t, detail.Invitees, 1)
		invited := detail.Invitees[0]
		require.Equal(t, f.UserID, invited.UserID)
		require.Equal(t, 1.25, invited.TotalRebate)
		if visible {
			require.Contains(t, invited.Email, "*")
			require.Equal(t, "invited-customer", invited.Username)
		} else {
			require.Empty(t, invited.Email)
			require.Empty(t, invited.Username)
		}
	}
	checkInvite(true)
	// Historical commissions must not reveal the current address of a site customer.
	f.exec(`UPDATE users SET subsite_id=$1 WHERE id=$2`, site, f.UserID)
	transferred := siteResponse[[]service.AgentUsageSettlement](t, mine("GET", "/settlements", "", 200))
	require.Len(t, transferred, 1)
	require.Empty(t, transferred[0].UserEmail)
	checkInvite(false)
	f.exec(`UPDATE users SET subsite_id=$1 WHERE id=$2`, site, sale.agentID)
	checkInvite(true)
	f.exec(`UPDATE users SET subsite_id=NULL WHERE id=$1`, f.UserID)
	checkInvite(false)
	f.exec(`UPDATE users SET subsite_id=NULL WHERE id=$1`, sale.agentID)
	f.exec(`UPDATE users SET deleted_at=now() WHERE id=$1`, f.UserID)
	checkInvite(false)
	f.exec(`UPDATE users SET deleted_at=NULL WHERE id=$1`, f.UserID)
	checkInvite(true)
	for _, q := range []string{"limit=501", "limit=x", "limit=0", "before_id=-1", "start_at=bad", "group_id=z", "start_at=2026-02-01T00:00:00Z&end_at=2026-02-01T00:00:00Z"} {
		mine("GET", "/settlements?"+q, "", 400)
	}
	for _, q := range []string{fmt.Sprintf("before_id=%d", row.ID), fmt.Sprintf("user_id=%d", other), fmt.Sprintf("group_id=%d", sale.group.ID+1), "end_at=" + row.CreatedAt.UTC().Format(time.RFC3339Nano)} {
		require.Empty(t, siteResponse[[]service.AgentUsageSettlement](t, admin("GET", id+"/ledger?"+q, "", 200)))
	}
	require.JSONEq(t, admin("GET", id+"/totals", "", 200), mine("GET", "/totals", "", 200))
	require.Equal(t, "0.01125000", siteResponse[service.AgentLedgerTotals](t, mine("GET", "/totals", "", 200)).Pending.String())
	start := row.CreatedAt.Add(-time.Hour).UTC()
	end := start.Add(24 * time.Hour)
	period := fmt.Sprintf(`{"operation_id":"agent-period-01","period_start":%q,"period_end":%q}`, start.Format(time.RFC3339), end.Format(time.RFC3339))
	settle := func(body string, want int) string { return admin("POST", id+"/settlements", body, want) }
	settle(`{"operation_id":"agent-period-01"}`, 400)
	batch := siteResponse[service.AgentSettlementBatch](t, settle(period, 200))
	require.Equal(t, 1, batch.EntryCount)
	require.Equal(t, row.CommissionAmount, batch.Amount)
	require.False(t, batch.Replayed)
	replay := siteResponse[service.AgentSettlementBatch](t, settle(period, 200))
	require.True(t, replay.Replayed)
	require.Equal(t, batch.ID, replay.ID)
	_, err = repository.NewSubsiteRepository(f.DB, repository.NewBillingCache(f.Redis)).Settle(ctx, site, adminID, service.SettlementPeriod{OperationID: "agent-period-01", Start: start.Truncate(time.Second), End: end.Truncate(time.Second)})
	require.ErrorIs(t, err, service.ErrAgentSettlementConflict)
	next := strings.Replace(period, "period-01", "period-02", 1)
	settle(next, 400)
	reverse := func(owner string, entry int64, operation string, want int) {
		admin("POST", fmt.Sprintf("%s/ledger/%d/reversals", owner, entry), `{"operation_id":"`+operation+`"}`, want)
	}
	reverse(id, siteEntry, "agent-reverse-1", 409)
	reverse(otherPath, row.ID, "agent-reverse-1", 409)
	reverse(id, row.ID, "short", 400)
	reverse(id, row.ID, "agent-reverse-1", 200)
	reverse(id, row.ID, "agent-reverse-1", 200)
	reverse(id, row.ID, "agent-reverse-2", 409)
	entries = siteResponse[[]service.AgentUsageSettlement](t, mine("GET", "/settlements", "", 200))
	require.Len(t, entries, 2)
	require.Equal(t, "refund", entries[0].Kind)
	require.Equal(t, &row.ID, entries[0].OriginalID)
	require.Equal(t, "-0.01125000", entries[0].CommissionAmount.String())
	require.Equal(t, &batch.ID, entries[1].SettlementBatchID)
	reverse(id, entries[0].ID, "agent-reverse-3", 409)
	admin("PUT", id, off, 200)
	for _, p := range []string{"/totals", "/settlements", "/groups"} {
		mine("GET", p, "", 403)
	}
	mine("PUT", group+"/rate", sell, 409)
	require.Equal(t, "-0.01125000", siteResponse[service.AgentSettlementBatch](t, settle(next, 200)).Amount.String())
	require.Equal(t, "0.00000000", siteResponse[service.AgentLedgerTotals](t, admin("GET", id+"/totals", "", 200)).Commission.String())
	require.Equal(t, before, wallet())
	var state string
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT settlement_status FROM agent_usage_settlements WHERE id=$1`, siteEntry).Scan(&state))
	require.Equal(t, "pending", state)
	api.audit.Stop()
	var reads, writes, leaks int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE action='admin.agents.ledger.read' AND status_code=200),count(*) FILTER(WHERE action='admin.agents.reverse' AND status_code=200),count(*) FILTER(WHERE request_body LIKE '%agent-reverse-%') FROM audit_logs WHERE actor_user_id=$1`, adminID).Scan(&reads, &writes, &leaks))
	require.Positive(t, reads)
	require.Equal(t, 2, writes)
	require.Zero(t, leaks)
	t.Logf("ordinary %s reversed once, site %s, wallets unchanged", batch.Amount, state)
}

func TestAgentLedgerConcurrentRetries(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	agent := f.newUser("concurrent-agent@test.invalid")
	repo := repository.NewAffiliateRepository(f.Client, f.DB)
	start := time.Now().UTC().Truncate(24 * time.Hour).Add(-48 * time.Hour)
	p := service.SettlementPeriod{OperationID: "same-period", Start: start, End: start.Add(24 * time.Hour)}
	var entry int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO agent_usage_settlements(request_id,api_key_id,user_id,agent_user_id,group_id,actual_cost,purchase_multiplier,sell_multiplier,base_cost,purchase_amount,commission_amount,created_at)
 VALUES('ordinary-retry',$1,$2,$3,1,.00000002,1,2,.00000001,.00000001,.00000001,$4) RETURNING id`, f.KeyID, f.UserID, agent, start).Scan(&entry))
	f.exec(`ALTER TABLE agent_usage_settlements ADD CONSTRAINT fixture_reject_paid CHECK (settlement_status='pending')`)
	_, err := repo.SettleAgentLedger(ctx, agent, f.UserID, p)
	require.Error(t, err)
	var count int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM agent_settlement_batches WHERE operation_id=$1`, p.OperationID).Scan(&count))
	require.Zero(t, count)
	f.exec(`ALTER TABLE agent_usage_settlements DROP CONSTRAINT fixture_reject_paid`)
	type result struct {
		b   *service.AgentSettlementBatch
		err error
	}
	results := make(chan result, 8)
	for range 4 {
		go func() { b, err := repo.SettleAgentLedger(ctx, agent, f.UserID, p); results <- result{b, err} }()
		go func() { results <- result{nil, repo.ReverseAgentUsage(ctx, agent, entry, "retry-same-operation")} }()
	}
	var created, replayed int
	for range 8 {
		r := <-results
		require.NoError(t, r.err)
		if r.b != nil {
			require.Equal(t, 1, r.b.EntryCount)
			require.Equal(t, "0.00000001", r.b.Amount.String())
			if r.b.Replayed {
				replayed++
			} else {
				created++
			}
		}
	}
	require.Equal(t, 1, created)
	require.Equal(t, 3, replayed)
	rows, err := repo.ListAgentSettlements(ctx, agent, false, 100, service.AgentLedgerFilter{})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, "pending", rows[0].Status)
	require.Equal(t, "-0.00000001", rows[0].CommissionAmount.String())
	require.Equal(t, "settled", rows[1].Status)
	t.Logf("failed batch rolled back, new=%d replayed=%d, 4 reversals -> 1 refund", created, replayed)
}

func TestAgentPricingConcurrentChanges(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	repo := repository.NewAffiliateRepository(f.Client, f.DB)
	require.NoError(t, repo.SetAgentEnabled(ctx, f.UserID, true))
	g := &service.Group{Name: "agent-pricing", Status: service.StatusActive, Platform: service.PlatformAnthropic, SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
	require.NoError(t, repository.NewGroupRepository(f.Client, f.DB).Create(ctx, g))
	require.NoError(t, repo.SetAgentPurchaseMultiplier(ctx, f.UserID, g.ID, "1"))
	f.exec(`INSERT INTO settings(key,value) VALUES('agent_reseller_enabled','true') ON CONFLICT(key) DO UPDATE SET value='true'`)
	require.NoError(t, repo.SetAgentSellMultiplier(ctx, f.UserID, g.ID, "4"))
	blocked := func(statement string, want error, args ...any) {
		t.Helper()
		tx, err := f.DB.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		var pid int
		require.NoError(t, tx.QueryRowContext(ctx, statement+` RETURNING pg_backend_pid()`, args...).Scan(&pid))
		done := make(chan error, 1)
		go func() { done <- repo.SetAgentSellMultiplier(ctx, f.UserID, g.ID, "2") }()
		waitForCollaborationBlocker(t, f, pid)
		require.NoError(t, tx.Commit())
		require.ErrorIs(t, <-done, want)
	}
	blocked(`UPDATE agent_group_rates SET purchase_multiplier=3 WHERE agent_user_id=$1`, service.ErrAgentPriceConflict, f.UserID)
	require.NoError(t, repo.SetAgentPurchaseMultiplier(ctx, f.UserID, g.ID, "1"))
	blocked(`UPDATE user_affiliates SET is_agent=false WHERE user_id=$1`, service.ErrAgentPriceConflict, f.UserID)
	require.NoError(t, repo.SetAgentEnabled(ctx, f.UserID, true))
	blocked(`UPDATE settings SET value='false' WHERE key='agent_reseller_enabled'`, service.ErrAgentDisabled)
	rates, err := repo.ListAgentGroupRates(ctx, f.UserID, true)
	require.NoError(t, err)
	require.Len(t, rates, 1)
	require.Equal(t, "4.000000", rates[0].SellMultiplier.String())
}

func TestAgentInvitationRegistration(t *testing.T) {
	ctx := t.Context()
	f := newTeamHTTPFixture(t)
	cfg := &config.Config{}
	cfg.JWT.Secret = uuid.NewString()
	cfg.JWT.ExpireHour = 1
	cfg.Default.UserConcurrency = 5
	store := repository.NewSettingRepository(f.Client)
	settings := service.NewSettingService(store, cfg)
	repo := repository.NewAffiliateRepository(f.Client, f.DB)
	aff := service.NewAffiliateService(repo, settings, nil, nil)
	auth := service.NewAuthService(f.Client, repository.NewUserRepository(f.Client, f.DB), nil, nil, cfg, settings, nil, nil, nil, nil, nil, aff, nil)
	require.NoError(t, store.SetMultiple(ctx, map[string]string{service.SettingKeyRegistrationEnabled: "true", service.SettingKeyEmailVerifyEnabled: "false", service.SettingKeyInvitationCodeEnabled: "false", service.SettingKeyAffiliateRebateRate: "20", service.SettingKeyAffiliateRebateFreezeHours: "0"}))
	require.NoError(t, repo.SetAgentEnabled(ctx, f.UserID, true))
	profile := func(id int64) *service.AffiliateSummary {
		t.Helper()
		v, err := repo.EnsureUserAffiliate(ctx, id)
		require.NoError(t, err)
		return v
	}
	code := profile(f.UserID).AffCode
	other := f.newUser("ordinary-referrer@test.invalid")
	otherCode := profile(other).AffCode
	for _, resale := range []bool{false, true} {
		for _, rebates := range []bool{false, true} {
			require.NoError(t, store.SetMultiple(ctx, map[string]string{service.SettingKeyAgentResellerEnabled: strconv.FormatBool(resale), service.SettingKeyAffiliateEnabled: strconv.FormatBool(rebates)}))
			email := fmt.Sprintf("invite-%t-%t@example.com", resale, rebates)
			_, user, err := auth.RegisterWithVerification(ctx, email, uuid.NewString(), "", "", "", " "+strings.ToLower(code)+" ")
			require.NoError(t, err)
			if resale || rebates {
				require.Equal(t, &f.UserID, profile(user.ID).InviterID)
				require.NoError(t, aff.BindInviterByCode(ctx, user.ID, otherCode))
				require.Equal(t, &f.UserID, profile(user.ID).InviterID)
			} else {
				require.Nil(t, profile(user.ID).InviterID)
			}
			amount, err := aff.AccrueInviteRebate(ctx, user.ID, 100)
			require.NoError(t, err)
			if rebates {
				require.Equal(t, 20.0, amount)
			} else {
				require.Zero(t, amount)
			}
			buyer := f.newUser("ordinary-" + email)
			require.NoError(t, aff.BindInviterByCode(ctx, buyer, otherCode))
			if rebates {
				require.Equal(t, &other, profile(buyer).InviterID)
			} else {
				require.Nil(t, profile(buyer).InviterID)
			}
			t.Logf("sales=%t rebates=%t bound=%t recharge=%.2f", resale, rebates, profile(user.ID).InviterID != nil, amount)
		}
	}
	require.EqualValues(t, 3, profile(f.UserID).AffCount)
	require.EqualValues(t, 2, profile(other).AffCount)
	require.NoError(t, store.Set(ctx, service.SettingKeyAffiliateEnabled, "false"))
	buyer := f.newUser("agent-invite-race@test.invalid")
	require.NoError(t, store.Set(ctx, service.SettingKeyAgentResellerEnabled, "TRUE"))
	require.NoError(t, aff.BindInviterByCode(ctx, buyer, code))
	require.Nil(t, profile(buyer).InviterID)
	require.NoError(t, store.Set(ctx, service.SettingKeyAgentResellerEnabled, "true"))
	blocked := func(query string, args ...any) {
		t.Helper()
		tx, err := f.DB.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		var pid int
		require.NoError(t, tx.QueryRowContext(ctx, query+` RETURNING pg_backend_pid()`, args...).Scan(&pid))
		done := make(chan error, 1)
		go func() { done <- aff.BindInviterByCode(ctx, buyer, code) }()
		waitForCollaborationBlocker(t, f, pid)
		require.NoError(t, tx.Commit())
		require.NoError(t, <-done)
		require.Nil(t, profile(buyer).InviterID)
		require.EqualValues(t, 3, profile(f.UserID).AffCount)
	}
	blocked(`UPDATE settings SET value='false' WHERE key='agent_reseller_enabled'`)
	require.NoError(t, store.Set(ctx, service.SettingKeyAgentResellerEnabled, "true"))
	blocked(`UPDATE user_affiliates SET is_agent=false WHERE user_id=$1`, f.UserID)
	require.NoError(t, repo.SetAgentEnabled(ctx, f.UserID, true))
	blocked(`UPDATE user_affiliates SET aff_code='REPLACEMENT' WHERE user_id=$1`, f.UserID)
	f.exec(`WITH site AS (INSERT INTO subsites(owner_user_id,site_name,status) VALUES($1,'invite-site','active') RETURNING id)
 UPDATE users SET subsite_id=site.id FROM site WHERE users.id=$2`, other, buyer)
	require.NoError(t, aff.BindInviterByCode(ctx, buyer, "REPLACEMENT"))
	require.Nil(t, profile(buyer).InviterID)
	t.Log("flag off, grant revoked, code rotated and subsite membership all prevented binding")
}
