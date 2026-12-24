//go:build integration

package repository_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

func TestTeamWalletTransferHTTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	settings := repository.NewSettingRepository(f.Client)
	adminID := f.newUser("wallet-admin@fixture.example")
	password := uuid.NewString()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	require.NoError(t, err)
	f.exec(`UPDATE users SET balance=10,password_hash=$1 WHERE id IN ($2,$3)`, string(hash), f.UserID, adminID)
	f.exec(`UPDATE teams SET balance=0 WHERE id=$1`, f.TeamID)
	owner, admin := f.token(f.UserID), f.token(adminID)
	base := fmt.Sprintf("/%d/wallet/", f.TeamID)
	send := func(who, action, amount, ref string, want int) string {
		t.Helper()
		return f.call(who, "POST", base+action, fmt.Sprintf(`{"amount":%s,"ref_id":%q,"note":"<b>test</b>","verification":{"password":%q}}`, amount, ref, password), want)
	}
	result := func(raw string) service.TeamWalletTransferResult {
		t.Helper()
		var response struct {
			Data service.TeamWalletTransferResult `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &response))
		return response.Data
	}
	send("", "deposit", "1", "a", 401)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "false"))
	require.Contains(t, send(owner, "deposit", "1", "a", 403), "TEAMS_DISABLED")
	require.NoError(t, settings.Set(ctx, "teams_enabled", "true"))
	f.call(owner, "POST", base+"deposit", `{"amount":1,"password":"wrong"}`, 401)
	f.call(owner, "POST", base+"deposit", `{"amount":1,"withdraw":true}`, 400)
	f.call(owner, "POST", base+"withdraw", fmt.Sprintf(`{"amount":1,"password":%q,"wait_for_settlement":true}`, password), 400)
	f.call(owner, "POST", base+"deposit", `{"amount":1,"password":"wrong","wait_for_settlement":true}`, 401)
	for _, bad := range []string{"0", "-1", "1.000000001", "1e-9", "1e10", "1000000000.00000001", "null"} {
		require.Contains(t, send(owner, "deposit", bad, "bad", 400), "TEAM_INVALID_AMOUNT")
	}
	send(owner, "deposit", "1", strings.Repeat("r", 129), 400)
	send(owner, "deposit", "1", "<b>key</b>", 400)
	send(admin, "deposit", "1", "a", 404)
	f.exec(`INSERT INTO team_members(team_id,user_id) VALUES($1,$2)`, f.TeamID, adminID)
	send(admin, "deposit", "1", "a", 403)
	f.exec(`UPDATE team_members SET role='admin' WHERE team_id=$1 AND user_id=$2`, f.TeamID, adminID)
	send(admin, "withdraw", "1", "a", 403)
	cache := repository.NewBillingCache(f.Redis)
	require.NoError(t, cache.SetUserBalance(ctx, f.UserID, 10))
	first := result(f.call(owner, "POST", base+"deposit", fmt.Sprintf(`{"amount":"2.00000001","ref_id":"a","note":"<b>test</b>","password":%q}`, password), 200))
	require.Equal(t, first.TeamBalance, first.Ledger.TeamBalanceAfter)
	require.Equal(t, "a", first.Ledger.RefID)
	require.Equal(t, "deposit", first.Ledger.Action)
	require.Equal(t, f.UserID, first.Ledger.ActorUserID)
	require.Equal(t, "7.99999999", first.UserBalance.String())
	require.Equal(t, "2.00000001", first.TeamBalance.String())
	require.Equal(t, "test", first.Ledger.Note)
	require.Equal(t, first.UserBalance, *first.Ledger.UserBalanceAfter)
	require.False(t, first.IdempotentReplay)
	_, err = cache.GetUserBalance(ctx, f.UserID)
	require.ErrorIs(t, err, redis.Nil)
	send(admin, "deposit", "2.00000001", "a", 409)
	send(owner, "withdraw", "2.00000001", "a", 409)
	require.Contains(t, send(owner, "deposit", "2", "a", 409), "TEAM_REF_ID_CONFLICT")
	adminEntry := result(send(admin, "deposit", "5", "", 200))
	require.Regexp(t, `^dep:[a-f0-9]{24}$`, adminEntry.Ledger.RefID)
	require.Contains(t, send(owner, "withdraw", "2.00000002", "w", 400), "TEAM_INSUFFICIENT_BALANCE")
	require.NoError(t, cache.SetUserBalance(ctx, f.UserID, 7.99999999))
	paid := result(send(owner, "withdraw", "2.00000001", "", 200))
	require.Regexp(t, `^wd:[a-f0-9]{24}$`, paid.Ledger.RefID)
	require.Equal(t, "-2.00000001", paid.Ledger.Amount.String())
	require.Equal(t, "10.00000000", paid.UserBalance.String())
	require.Equal(t, "5.00000000", paid.TeamBalance.String())
	_, err = cache.GetUserBalance(ctx, f.UserID)
	require.ErrorIs(t, err, redis.Nil)
	first.IdempotentReplay = true
	require.Equal(t, first, result(send(owner, "deposit", "2.00000001", "a", 200)))
	paid.IdempotentReplay = true
	require.Equal(t, paid, result(send(owner, "withdraw", "2.00000001", paid.Ledger.RefID, 200)))
	send(owner, "withdraw", "1e-8", "over", 400)
	ledger := f.call(owner, "GET", base+"ledger", "", 200)
	require.Contains(t, ledger, `"total":3`)
	require.Contains(t, ledger, paid.Ledger.RefID)
	// The next usage debit crosses zero with no corresponding transfer row.
	send(owner, "deposit", "1", "before-zero", 200)
	f.exec(`UPDATE teams SET balance=0 WHERE id=$1`, f.TeamID)
	send(admin, "deposit", "2", "after-zero", 200)
	send(owner, "withdraw", "1", "old-cap", 400)
	f.exec(`WITH t AS (UPDATE teams SET balance=balance+1 WHERE id=$1 RETURNING id,balance)
 INSERT INTO team_wallet_ledger(team_id,actor_user_id,action,amount,team_balance_after,ref_id) SELECT id,$2,'admin_adjust',1,balance,'adjust' FROM t`, f.TeamID, adminID)
	f.exec(`UPDATE teams SET status='disabled' WHERE id=$1`, f.TeamID)
	send(owner, "withdraw", "1", "adjusted", 200)
	send(owner, "deposit", "1", "disabled", 403)
	f.exec(`UPDATE teams SET balance=-1 WHERE id=$1`, f.TeamID)
	send(admin, "deposit", "1", "disabled", 403)
	send(owner, "deposit", "1.00000001", "disabled", 400)
	require.Equal(t, "0.00000000", result(send(owner, "deposit", "1", "disabled", 200)).TeamBalance.String())
	require.True(t, result(send(owner, "deposit", "1", "disabled", 200)).IdempotentReplay)
	send(owner, "deposit", "1", "disabled-new", 403)
}

func TestTeamWalletPreviewDuringSettlement(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	require.NoError(t, repository.NewSettingRepository(f.Client).Set(ctx, "teams_enabled", "true"))
	f.exec(`UPDATE users SET balance=10 WHERE id=$1`, f.UserID)
	actor, err := repository.NewUserRepository(f.Client, f.DB).GetByID(ctx, f.UserID)
	require.NoError(t, err)
	tx, err := f.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(`UPDATE teams SET balance=balance+1 WHERE id=$1`, f.TeamID)
	require.NoError(t, err)
	_, err = tx.Exec(`UPDATE users SET balance=1 WHERE id=$1`, f.UserID)
	require.NoError(t, err)
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	preview, err := f.teams.PreviewTeamDeposit(bounded, f.UserID, f.TeamID)
	require.NoError(t, err)
	require.Equal(t, json.Number("10.00000000"), preview.Available)
	require.NoError(t, tx.Commit())
	_, err = f.teams.TransferWallet(ctx, actor, f.TeamID, service.TeamWalletTransfer{Amount: "2"})
	require.ErrorIs(t, err, service.ErrTeamUserInsufficientFunds)
	preview, err = f.teams.PreviewTeamDeposit(ctx, f.UserID, f.TeamID)
	require.NoError(t, err)
	require.Equal(t, json.Number("1.00000000"), preview.Available)
}

func TestTeamWalletDepositPreviewHTTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	settings := repository.NewSettingRepository(f.Client)
	peerID := f.newUser("depositor@fixture.example")
	f.exec(`UPDATE users SET balance=10.00000001 WHERE id=$1`, f.UserID)
	f.exec(`UPDATE users SET balance=7.12345678 WHERE id=$1`, peerID)
	f.exec(`UPDATE teams SET balance=0 WHERE id=$1`, f.TeamID)
	owner, peer := f.token(f.UserID), f.token(peerID)
	path := fmt.Sprintf("/%d/wallet/deposit/preview", f.TeamID)
	get := func(actor string, status int) string { t.Helper(); return f.call(actor, "GET", path, "", status) }
	get("", 401)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "false"))
	require.Contains(t, get(owner, 403), "TEAMS_DISABLED")
	require.NoError(t, settings.Set(ctx, "teams_enabled", "true"))
	get(peer, 404)
	f.exec(`INSERT INTO team_members(team_id,user_id) VALUES($1,$2)`, f.TeamID, peerID)
	get(peer, 403)
	f.exec(`UPDATE team_members SET role='admin' WHERE team_id=$1 AND user_id=$2`, f.TeamID, peerID)
	require.Contains(t, get(peer, 200), `"available":7.12345678`)
	f.exec(`INSERT INTO billing_balance_pending(user_id,stripe,amount_usd,event_count) VALUES($1,0,1,1)`, f.UserID)
	f.exec(`INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at)
 SELECT request_id,key_id,'test',1,jsonb_build_object('command',jsonb_build_object('UserID',$1::bigint,'BalanceCost',2)),now()
 FROM (VALUES ('personal',-1),('team',$2::bigint)) AS e(request_id,key_id)`, f.UserID, f.KeyID)
	data := get(owner, 200)
	require.Contains(t, data, `"pending_debits":3.00000000`)
	require.Contains(t, data, `"available":7.00000001`)
	require.NotContains(t, data, `"team_balance"`)
	require.NotContains(t, data, "7.12345678")
	f.exec(`INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at)
 VALUES ('fraction',-1,'test',1,jsonb_build_object('command',jsonb_build_object('UserID',$1::bigint,'BalanceCost',0.000000001)),now())`, f.UserID)
	data = get(owner, 200)
	require.Contains(t, data, `"pending_debits":3.00000001`)
	require.Contains(t, data, `"available":7.00000000`)
	actor, err := repository.NewUserRepository(f.Client, f.DB).GetByID(ctx, f.UserID)
	require.NoError(t, err)
	_, err = f.teams.TransferWallet(ctx, actor, f.TeamID, service.TeamWalletTransfer{Amount: "7.00000001"})
	require.ErrorIs(t, err, service.ErrTeamUserInsufficientFunds)
	f.exec(`UPDATE teams SET status='disabled',balance=-0.12345678 WHERE id=$1`, f.TeamID)
	get(peer, 403)
	require.Contains(t, get(owner, 200), `"available":0.12345678`)
	f.exec(`UPDATE teams SET status='active',balance=0 WHERE id=$1`, f.TeamID)
	f.exec(`UPDATE users SET frozen_balance=1 WHERE id=$1`, f.UserID)
	data = get(owner, 200)
	require.Contains(t, data, `"available":0.00000000`)
	require.Contains(t, data, `"frozen_mismatch":true`)
	// A reconciled hold is still a transfer blocker under the current policy.
	f.exec(`INSERT INTO batch_image_money_holds(batch_id,api_key_id,user_id,hold_amount,state) VALUES('matched',-1,$1,1,'held')`, f.UserID)
	data = get(owner, 200)
	require.Contains(t, data, `"frozen_mismatch":false`)
	require.Contains(t, data, `"available":0.00000000`)
	_, err = f.teams.TransferWallet(ctx, actor, f.TeamID, service.TeamWalletTransfer{Amount: "1", WaitForSettlement: true})
	require.ErrorIs(t, err, service.ErrTeamUnsettledPersonalBilling)
	f.exec(`UPDATE batch_image_money_holds SET state='released' WHERE batch_id='matched'`)
	f.exec(`UPDATE users SET frozen_balance=0 WHERE id=$1`, f.UserID)
	f.exec(`INSERT INTO personal_transfer_leases(id,user_id) VALUES('unconfirmed',$1)`, f.UserID)
	data = get(owner, 200)
	require.Contains(t, data, `"review_requests":1`)
	require.Contains(t, data, `"available":0.00000000`)
	f.exec(`DELETE FROM personal_transfer_leases WHERE user_id=$1`, f.UserID)
	var unchanged bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT u.balance=10.00000001 AND t.balance=0 AND NOT EXISTS(SELECT 1 FROM team_wallet_ledger WHERE team_id=t.id) FROM users u,teams t WHERE u.id=$1 AND t.id=$2`, f.UserID, f.TeamID).Scan(&unchanged))
	require.True(t, unchanged)

	// A new snapshot must reflect committed revocations, even with a valid token.
	f.exec(`UPDATE team_members SET status='suspended' WHERE team_id=$1 AND user_id=$2`, f.TeamID, peerID)
	get(peer, 404)
	f.exec(`UPDATE teams SET owner_user_id=$1 WHERE id=$2`, peerID, f.TeamID)
	get(owner, 403)
	f.exec(`UPDATE teams SET owner_user_id=$1 WHERE id=$2`, f.UserID, f.TeamID)
	f.exec(`UPDATE users SET status='disabled' WHERE id=$1`, f.UserID)
	preview, err := f.teams.PreviewTeamDeposit(ctx, f.UserID, f.TeamID)
	require.ErrorIs(t, err, service.ErrTeamForbidden)
	require.Nil(t, preview)
	f.exec(`WITH site AS (INSERT INTO subsites(owner_user_id,site_name) VALUES($1,'preview-site') RETURNING id)
 UPDATE users SET status='active',subsite_id=site.id FROM site WHERE users.id=$2`, peerID, f.UserID)
	preview, err = f.teams.PreviewTeamDeposit(ctx, f.UserID, f.TeamID)
	require.ErrorIs(t, err, service.ErrTeamForbidden)
	require.Nil(t, preview)
}

// Trigger changes at the first wait poll, after the original transaction has
// ended. Avoid relying on scheduler timing or sleeps to order the two writers.
type depositPollHook struct {
	attempts           int
	onPoll, afterPoll  func()
	afterReserve       func()
	loseReply          bool
	loseReservationFor string
}

func (*depositPollHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (*depositPollHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h *depositPollHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if h.loseReservationFor != "" && (cmd.Name() == "evalsha" || cmd.Name() == "eval") && len(cmd.Args()) > 5 && strings.HasSuffix(fmt.Sprint(cmd.Args()[3]), h.loseReservationFor) {
			if err := next(ctx, cmd); err != nil {
				return err
			}
			h.loseReservationFor = ""
			return fmt.Errorf("test lost reservation reply")
		}
		// Register the change only once the reservation has actually read the fence.
		if (cmd.Name() == "evalsha" || cmd.Name() == "eval") && len(cmd.Args()) > 5 && strings.Contains(fmt.Sprint(cmd.Args()[5]), "billing:transfer:") {
			err := next(ctx, cmd)
			if err == nil && h.afterReserve != nil {
				fn := h.afterReserve
				h.afterReserve = nil
				fn()
			}
			return err
		}
		// The first script runs under the original transaction. The next
		// acquisition is the first poll. Count EVALSHA only, not NOSCRIPT fallback.
		if cmd.Name() != "evalsha" || len(cmd.Args()) <= 4 || !strings.Contains(fmt.Sprint(cmd.Args()[4]), "billing:transfer:") {
			return next(ctx, cmd)
		}
		h.attempts++
		if h.attempts != 2 || h.onPoll == nil {
			return next(ctx, cmd)
		}
		h.onPoll()
		h.onPoll = nil
		err := next(ctx, cmd)
		if h.afterPoll != nil {
			h.afterPoll()
			h.afterPoll = nil
		}
		if h.loseReply && err == nil {
			h.loseReply = false
			return fmt.Errorf("test lost deposit reply")
		}
		return err
	}
}

func TestTeamWalletWaitForSettlement(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	uid := f.UserID
	require.NoError(t, repository.NewSettingRepository(f.Client).Set(ctx, "teams_enabled", "true"))
	password := uuid.NewString()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	require.NoError(t, err)
	f.exec(`UPDATE users SET balance=10,password_hash=$1 WHERE id=$2`, string(hash), uid)
	f.exec(`UPDATE teams SET balance=0 WHERE id=$1`, f.TeamID)
	actor, err := repository.NewUserRepository(f.Client, f.DB).GetByID(ctx, uid)
	require.NoError(t, err)
	owner := f.token(uid)
	cache := repository.RequireFixtureType[service.InflightBalanceReservationCache](t, repository.NewBillingCache(f.Redis))
	reserve := func() {
		t.Helper()
		ok, _, err := cache.ReserveInflightBalance(ctx, uid, "processing", 1, 10, time.Minute)
		require.NoError(t, err)
		require.True(t, ok)
	}
	release := func() {
		t.Helper()
		require.NoError(t, cache.ReleaseInflightBalance(ctx, uid, "processing"))
	}
	reserve()
	preview, err := f.teams.PreviewTeamDeposit(ctx, uid, f.TeamID)
	require.NoError(t, err)
	require.EqualValues(t, 1, preview.Active)
	require.EqualValues(t, 1, preview.Waiting)
	require.Equal(t, json.Number("0.00000000"), preview.Available)
	require.Equal(t, json.Number("0.00000000"), preview.Reserved)
	require.Equal(t, json.Number("10.00000000"), preview.WaitingLimit)
	hook := &depositPollHook{onPoll: func() { t.Fatal("unexpected wait") }}
	f.Redis.AddHook(hook)
	req := service.TeamWalletTransfer{Amount: "11", WaitForSettlement: true, RefID: "pending"}
	transfer := func(c context.Context, want error) {
		t.Helper()
		hook.attempts = 0
		_, err := f.teams.TransferWallet(c, actor, f.TeamID, req)
		require.ErrorIs(t, err, want)
	}
	transfer(ctx, service.ErrTeamUserInsufficientFunds)
	req.Amount = "4"
	f.exec(`UPDATE users SET frozen_balance=1 WHERE id=$1`, uid)
	transfer(ctx, service.ErrTeamUnsettledPersonalBilling)
	f.exec(`UPDATE users SET frozen_balance=0 WHERE id=$1`, uid)
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	hook.onPoll = cancel
	transfer(c, context.Canceled)
	hook.onPoll = func() {
		f.exec(`SELECT 1 FROM users u,teams t,team_members m WHERE u.id=$1 AND t.id=$2 AND m.user_id=u.id AND m.team_id=t.id FOR UPDATE NOWAIT`, uid, f.TeamID)
		f.exec(`UPDATE users SET balance=3 WHERE id=$1`, uid)
		release()
	}
	transfer(ctx, service.ErrTeamUserInsufficientFunds)
	f.exec(`UPDATE users SET balance=10 WHERE id=$1`, uid)
	reserve()
	hook.onPoll = func() {
		f.exec(`UPDATE team_members SET role='member' WHERE team_id=$1 AND user_id=$2`, f.TeamID, uid)
		release()
	}
	transfer(ctx, service.ErrTeamForbidden)
	f.exec(`UPDATE team_members SET role='owner' WHERE team_id=$1 AND user_id=$2`, f.TeamID, uid)
	reserve()
	hook.onPoll = func() {
		f.exec(`UPDATE users SET email='new-address@fixture.example' WHERE id=$1`, uid)
		release()
	}
	transfer(ctx, service.ErrTeamForbidden)
	f.exec(`UPDATE users SET email=$1 WHERE id=$2`, actor.Email, uid)
	reserve()
	key := fmt.Sprintf("billing:transfer:{%d}", uid)
	hook.onPoll = func() {}
	hook.afterPoll = func() {
		allowed, _, err := cache.ReserveInflightBalance(ctx, uid, "arriving", 1, 10, time.Minute)
		require.False(t, allowed, "a new reservation overtook the verified deposit while a previous request was still active")
		require.ErrorIs(t, err, service.ErrTeamDepositInProgress)
		remaining, err := f.Redis.PTTL(ctx, key).Result()
		require.NoError(t, err)
		require.Positive(t, remaining)
		require.LessOrEqual(t, remaining, 5*time.Second)
		renewed, err := repository.RequireFixtureType[service.InflightBalanceReservationRenewer](t, cache).RenewInflightBalance(ctx, uid, "processing", time.Minute)
		require.NoError(t, err)
		require.True(t, renewed)
	}
	start := time.Now()
	transfer(ctx, service.ErrTeamUnsettledPersonalBilling)
	require.GreaterOrEqual(t, time.Since(start), 5*time.Second)
	require.ErrorIs(t, f.Redis.Get(ctx, key).Err(), redis.Nil)
	hook.onPoll = release
	hook.loseReply = true
	transfer(ctx, service.ErrServiceUnavailable)
	require.ErrorIs(t, f.Redis.Get(ctx, key).Err(), redis.Nil)
	reserve()
	hook.onPoll = release
	hook.afterPoll = func() {
		require.NoError(t, f.Redis.Set(ctx, key, "successor", time.Minute).Err())
	}
	transfer(ctx, service.ErrTeamUnsettledPersonalBilling)
	require.Equal(t, "successor", f.Redis.Get(ctx, key).Val())
	require.NoError(t, f.Redis.Del(ctx, key).Err())
	reserve()
	hook.onPoll = release
	c, cancel = context.WithCancel(ctx)
	hook.afterPoll = cancel
	transfer(c, context.Canceled)
	cancel()
	reserve()
	hook.attempts = 0
	hook.onPoll = func() {}
	hook.afterPoll = func() {
		release()
		allowed, _, err := cache.ReserveInflightBalance(ctx, uid, "arriving", 1, 10, time.Minute)
		require.ErrorIs(t, err, service.ErrTeamDepositInProgress)
		require.False(t, allowed, "a fresh request overtook a deposit after the last release")
	}
	path := fmt.Sprintf("/%d/wallet/deposit", f.TeamID)
	body := fmt.Sprintf(`{"amount":4,"password":%q,"ref_id":"pending","wait_for_settlement":true}`, password)
	require.NotContains(t, f.call(owner, "POST", path, body, 200), "idempotent_replay")
	require.Nil(t, hook.onPoll)
	require.GreaterOrEqual(t, hook.attempts, 3, "expected a poll to promote the waiting fence")
	reserve()
	hook.attempts = 0
	hook.onPoll = func() { t.Fatal("committed replay should not wait") }
	require.Contains(t, f.call(owner, "POST", path, body, 200), `"idempotent_replay":true`)
	require.Zero(t, hook.attempts)
	release()
	var ok bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT u.balance=6 AND t.balance=4 AND (SELECT count(*) FROM team_wallet_ledger WHERE team_id=t.id)=1 FROM users u,teams t WHERE u.id=$1 AND t.id=$2`, uid, f.TeamID).Scan(&ok))
	require.True(t, ok)
}

func TestTeamWalletQueuedReservations(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	uid := f.UserID
	key := fmt.Sprintf("billing:transfer:{%d}", uid)
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Billing.InflightReservation.Enabled = true
	cache := repository.NewBillingCache(f.Redis)
	users := repository.NewUserRepository(f.Client, f.DB)
	keys := repository.NewAPIKeyRepository(f.Client, f.DB)
	billing := service.NewBillingCacheService(cache, users, nil, keys, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	user := &service.User{ID: uid}
	hook := &depositPollHook{}
	f.Redis.AddHook(hook)
	queue := func(balance int) {
		t.Helper()
		require.NoError(t, cache.SetUserBalance(ctx, uid, 10))
		require.NoError(t, f.Redis.Set(ctx, key, "deposit", 5*time.Second).Err())
		hook.afterReserve = func() {
			// Keep the cache stale to force a post-registration SQL check.
			f.exec(`UPDATE users SET balance=$1 WHERE id=$2`, balance, uid)
			require.NoError(t, f.Redis.Del(ctx, key).Err())
		}
	}
	checkCount := func(want int64) {
		t.Helper()
		require.Nil(t, hook.afterReserve)
		n, err := f.Redis.ZCard(ctx, fmt.Sprintf("billing:inflight:{%d}", uid)).Result()
		require.NoError(t, err)
		require.Equal(t, want, n)
	}
	queue(6)
	r, err := billing.ReserveFixedCharge(ctx, user, nil, nil, nil, 7)
	require.ErrorIs(t, err, service.ErrInsufficientBalance)
	require.Nil(t, r)
	checkCount(0)
	queue(0)
	r, err = billing.ReserveInflight(ctx, user, nil, nil, 1)
	require.ErrorIs(t, err, service.ErrInsufficientBalance)
	require.Nil(t, r)
	checkCount(0)
	queue(6)
	r, err = billing.ReserveFixedCharge(ctx, user, nil, nil, nil, 6)
	require.NoError(t, err)
	require.NotNil(t, r)
	checkCount(1)
	r.Release()
	checkCount(0)

	// Cancel after Redis has executed the write. Cleanup must use a live
	// context and leave the other request's amount and index intact.
	other, err := billing.ReserveFixedCharge(ctx, user, nil, nil, nil, 2)
	require.NoError(t, err)
	require.NotNil(t, other)
	canceled, stop := context.WithCancel(ctx)
	hook.afterReserve = stop
	r, err = billing.ReserveFixedCharge(canceled, user, nil, nil, nil, 1)
	stop()
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, r)
	checkCount(1)
	amounts, err := f.Redis.HVals(ctx, fmt.Sprintf("billing:inflight_amt:{%d}", uid)).Result()
	require.NoError(t, err)
	require.Equal(t, []string{"2"}, amounts)
	other.Release()
	checkCount(0)

	// A pending personal event has not reached a stripe yet. Neither another
	// user's debt nor a team event belongs to this wallet. Credit can fund usage.
	f.exec(`INSERT INTO auto_credit_ledger(user_id,epoch,trigger_identity,amount,balance_before,balance_after) VALUES($1,1,'funding',1,5,6)`, uid)
	f.exec(`INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at)
 SELECT id,key_id,'test',1,jsonb_build_object('command',jsonb_build_object('UserID',payer,'BalanceCost',cost)),now()
 FROM (VALUES ('personal',-1,$1::bigint,1.000000001),('team',$2::bigint,$1,50),('other',-1,$3::bigint,50)) AS e(id,key_id,payer,cost)`, uid, f.KeyID, f.newUser("other"))
	fixed := func(amount float64, want error) {
		t.Helper()
		queue(6)
		res, err := billing.ReserveFixedCharge(ctx, user, nil, nil, nil, amount)
		defer res.Release()
		require.ErrorIs(t, err, want)
		if want == nil {
			require.NotNil(t, res)
			checkCount(1)
		} else {
			require.Nil(t, res)
			checkCount(0)
		}
	}
	for _, enabled := range []bool{true, false} {
		cfg.Billing.InflightReservation.Enabled = enabled
		res, err := billing.ReserveFixedCharge(ctx, user, nil, nil, nil, 5)
		require.ErrorIs(t, err, service.ErrInsufficientBalance, "no transfer lock, reservations enabled=%t", enabled)
		require.Nil(t, res)
		checkCount(0)
	}
	cfg.Billing.InflightReservation.Enabled = true
	fixed(5, service.ErrInsufficientBalance)
	fixed(4.99999999, nil)
	f.exec(`UPDATE usage_billing_events SET state='blocked' WHERE request_id='personal'`)
	fixed(1, service.ErrBillingServiceUnavailable)
	f.exec(`WITH applied AS (UPDATE usage_billing_events SET state='applied' WHERE request_id='personal' RETURNING 1)
 INSERT INTO billing_balance_pending(user_id,stripe,amount_usd,event_count) SELECT $1,0,1,1 FROM applied`, uid)
	fixed(5, nil)
	fixed(5.00000001, service.ErrInsufficientBalance)
	f.exec(`INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at)
 VALUES ('malformed',-1,'test',1,jsonb_build_object('command',jsonb_build_object('UserID',$1::bigint,'BalanceCost','bad')),now())`, uid)
	fixed(1, service.ErrBillingServiceUnavailable)
	checkCount(0)

	require.NoError(t, f.Redis.Set(ctx, key, "waiting", 5*time.Second).Err())
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	hook.afterReserve = cancel
	r, err = billing.ReserveInflight(c, user, nil, nil, 1)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, r)
	checkCount(0)
	start := time.Now()
	r, err = billing.ReserveInflight(ctx, user, nil, nil, 1)
	require.ErrorIs(t, err, service.ErrBillingServiceUnavailable)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Nil(t, r)
	require.Less(t, time.Since(start), 4*time.Second)
	checkCount(0)
	require.Equal(t, "waiting", f.Redis.Get(ctx, key).Val())
	require.NoError(t, f.Redis.Del(ctx, key).Err())
}

func TestTeamWalletSettlement(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	require.NoError(t, repository.NewSettingRepository(f.Client).Set(ctx, "teams_enabled", "true"))
	uid := f.UserID
	f.exec(`UPDATE users SET balance=10 WHERE id=$1`, uid)
	f.exec(`UPDATE teams SET balance=0 WHERE id=$1`, f.TeamID)
	actor, err := repository.NewUserRepository(f.Client, f.DB).GetByID(ctx, uid)
	require.NoError(t, err)
	transfer := func(amount string, withdraw bool, want error) {
		t.Helper()
		_, err := f.teams.TransferWallet(ctx, actor, f.TeamID, service.TeamWalletTransfer{Amount: json.Number(amount), Withdraw: withdraw})
		require.ErrorIs(t, err, want)
	}
	f.exec(`UPDATE users SET frozen_balance=1 WHERE id=$1`, uid)
	transfer("1", false, service.ErrTeamUnsettledPersonalBilling)
	f.exec(`UPDATE users SET frozen_balance=0 WHERE id=$1`, uid)
	f.exec(`INSERT INTO personal_transfer_leases(id,user_id) VALUES('hold',$1)`, uid)
	transfer("1", false, service.ErrTeamUnsettledPersonalBilling)
	f.exec(`DELETE FROM personal_transfer_leases WHERE id='hold'`)
	cache := repository.RequireFixtureType[service.InflightBalanceReservationCache](t, repository.NewBillingCache(f.Redis))
	ok, _, err := cache.ReserveInflightBalance(ctx, uid, "active", 1, 10, time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	ok, _, err = cache.ReserveInflightBalance(ctx, uid, "short", 1, 10, time.Second)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, cache.ReleaseInflightBalance(ctx, uid, "short"))
	for _, prefix := range []string{"billing:inflight:", "billing:inflight_amt:"} {
		ttl, err := f.Redis.PTTL(ctx, fmt.Sprintf("%s{%d}", prefix, uid)).Result()
		require.NoError(t, err)
		require.Greater(t, ttl, 30*time.Second)
	}
	transfer("1", false, service.ErrTeamUnsettledPersonalBilling)
	require.NoError(t, cache.ReleaseInflightBalance(ctx, uid, "active"))
	f.exec(`INSERT INTO auto_credit_ledger(user_id,epoch,trigger_identity,amount,balance_before,balance_after) VALUES($1,1,'test',1,9,10)`, uid)
	f.exec(`INSERT INTO billing_balance_pending(user_id,stripe,amount_usd,event_count) VALUES($1,0,2,1)`, uid)
	f.exec(`INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at,state)
 SELECT request_id,key_id,'test',1,jsonb_build_object('command',jsonb_build_object('UserID',$1::bigint,'BalanceCost',3)),now(),state
 FROM (VALUES ('unbilled',-1,'pending'),('settled',-1,'applied'),('team',$2::bigint,'pending')) AS e(request_id,key_id,state)`, uid, f.KeyID)
	transfer("4.00000001", false, service.ErrTeamUserInsufficientFunds)
	for i, invalid := range []string{`-1`, `"3"`, `null`, `true`} {
		id := fmt.Sprintf("invalid-%d", i)
		f.exec(`INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at)
 VALUES ($1,-1,'test',1,jsonb_build_object('command',jsonb_build_object('UserID',$2::bigint,'BalanceCost',$3::jsonb)),now())`, id, uid, invalid)
		transfer("1", false, service.ErrTeamUnsettledPersonalBilling)
		f.exec(`UPDATE usage_billing_events SET state='complete' WHERE request_id=$1`, id)
	}
	f.exec(`UPDATE usage_billing_events SET state='blocked' WHERE request_id='unbilled'`)
	transfer("1", false, service.ErrTeamUnsettledPersonalBilling)
	f.exec(`UPDATE usage_billing_events SET state='pending' WHERE request_id='unbilled'`)
	transfer("4", false, nil)
	transfer("1", true, service.ErrTeamWalletBusy)
	f.exec(`UPDATE usage_billing_events SET state='complete' WHERE request_id='team'`)
	f.exec(`INSERT INTO team_request_leases(id,team_id,user_id,api_key_id) VALUES('transfer',$1,$2,$3)`, f.TeamID, uid, f.KeyID)
	transfer("1", true, service.ErrTeamWalletBusy)
	f.exec(`DELETE FROM team_request_leases WHERE id='transfer'`)
	f.exec(`UPDATE teams SET frozen_balance=1 WHERE id=$1`, f.TeamID)
	transfer("1", true, service.ErrTeamWalletBusy)
	f.exec(`UPDATE teams SET frozen_balance=0 WHERE id=$1`, f.TeamID)
	transfer("1", true, nil)
	f.exec(`ALTER TABLE team_wallet_ledger ADD CONSTRAINT test_write_failure CHECK (ref_id<>'rollback')`)
	for _, withdraw := range []bool{false, true} {
		_, err := f.teams.TransferWallet(ctx, actor, f.TeamID, service.TeamWalletTransfer{Amount: "1", RefID: "rollback", Withdraw: withdraw})
		require.ErrorContains(t, err, "test_write_failure")
	}
	var unchanged bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT u.balance=7 AND t.balance=3 AND (SELECT count(*) FROM team_wallet_ledger WHERE team_id=t.id)=2 FROM users u,teams t WHERE u.id=$1 AND t.id=$2`, uid, f.TeamID).Scan(&unchanged))
	require.True(t, unchanged)
	transfer("1", false, nil)
	f.exec(`UPDATE users SET email='changed@fixture.example' WHERE id=$1`, uid)
	transfer("1", true, service.ErrTeamForbidden)
}

func TestTeamWalletConcurrency(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	require.NoError(t, repository.NewSettingRepository(f.Client).Set(ctx, "teams_enabled", "true"))
	f.exec(`UPDATE users SET balance=10 WHERE id=$1`, f.UserID)
	f.exec(`UPDATE teams SET balance=0 WHERE id=$1`, f.TeamID)
	actor, err := repository.NewUserRepository(f.Client, f.DB).GetByID(ctx, f.UserID)
	require.NoError(t, err)
	type response struct {
		data *service.TeamWalletTransferResult
		err  error
	}
	race := func(withdraw bool, refs ...string) []response {
		t.Helper()
		results := make(chan response, len(refs))
		for _, ref := range refs {
			go func() {
				res, err := f.teams.TransferWallet(ctx, actor, f.TeamID, service.TeamWalletTransfer{Amount: "6", RefID: ref, Withdraw: withdraw})
				results <- response{res, err}
			}()
		}
		var all []response
		for range refs {
			all = append(all, <-results)
		}
		return all
	}
	var id int64
	var writes int
	for _, r := range race(false, "same", "same", "same", "same") {
		require.NoError(t, r.err)
		if id == 0 {
			id = r.data.Ledger.ID
		}
		require.Equal(t, id, r.data.Ledger.ID)
		if !r.data.IdempotentReplay {
			writes++
		}
	}
	require.Equal(t, 1, writes)
	for _, withdraw := range []bool{true, false} {
		pair := race(withdraw, uuid.NewString(), uuid.NewString())
		a, b := pair[0].err, pair[1].err
		if a != nil {
			a, b = b, a
		}
		require.NoError(t, a)
		if withdraw {
			require.ErrorIs(t, b, service.ErrTeamInsufficientBalance)
		} else {
			require.True(t, b == service.ErrTeamUserInsufficientFunds || b == service.ErrTeamUnsettledPersonalBilling, "%v", b)
		}
	}
	// The reference namespace is per team, but both teams must share one personal balance.
	var second int64
	require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO teams(name,owner_user_id) VALUES('other',$1) RETURNING id`, f.UserID).Scan(&second))
	f.exec(`INSERT INTO team_members(team_id,user_id,role) VALUES($1,$2,'owner')`, second, f.UserID)
	cross := make(chan error, 2)
	for _, teamID := range []int64{f.TeamID, second} {
		go func() {
			_, err := f.teams.TransferWallet(ctx, actor, teamID, service.TeamWalletTransfer{Amount: "4", RefID: "cross"})
			cross <- err
		}()
	}
	a, b := <-cross, <-cross
	if a != nil {
		a, b = b, a
	}
	require.NoError(t, a)
	require.True(t, b == service.ErrTeamUserInsufficientFunds || b == service.ErrTeamUnsettledPersonalBilling || b == service.ErrTeamWalletBusy, "%v", b)
	lock, err := f.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = lock.Rollback() }()
	_, err = lock.ExecContext(ctx, `SELECT id FROM users WHERE id=$1 FOR SHARE`, f.UserID)
	require.NoError(t, err)
	require.ErrorIs(t, race(true, "busy")[0].err, service.ErrTeamWalletBusy)
	var exact bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT u.balance=0 AND (SELECT sum(balance) FROM teams WHERE id IN ($2,$3))=10
 AND (SELECT count(*) FROM team_wallet_ledger WHERE team_id IN ($2,$3))=4 FROM users u WHERE u.id=$1`, f.UserID, f.TeamID, second).Scan(&exact))
	require.True(t, exact)
}

func TestTeamDissolveHTTP(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	settings := repository.NewSettingRepository(f.Client)
	adminID := f.newUser("dissolve-admin@fixture.example")
	password := uuid.NewString()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	require.NoError(t, err)
	f.exec(`UPDATE users SET balance=10,password_hash=$1 WHERE id IN ($2,$3)`, string(hash), f.UserID, adminID)
	f.exec(`UPDATE teams SET balance=0 WHERE id=$1`, f.TeamID)
	owner, admin := f.token(f.UserID), f.token(adminID)
	path := fmt.Sprintf("/%d", f.TeamID)
	body := fmt.Sprintf(`{"password":%q}`, password)
	dissolve := func(want int) string { t.Helper(); return f.call(owner, "DELETE", path, body, want) }
	f.call("", "DELETE", path, body, 401)
	f.call(owner, "DELETE", path, `{"password":"wrong"}`, 401)
	f.call(owner, "DELETE", path, `{"owner_user_id":1}`, 400)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "false"))
	require.Contains(t, dissolve(403), "TEAMS_DISABLED")
	require.NoError(t, settings.Set(ctx, "teams_enabled", "true"))
	f.call(admin, "DELETE", path, body, 404)
	f.exec(`INSERT INTO team_members(team_id,user_id) VALUES($1,$2)`, f.TeamID, adminID)
	f.call(admin, "DELETE", path, body, 403)
	f.exec(`UPDATE team_members SET role='admin' WHERE team_id=$1 AND user_id=$2`, f.TeamID, adminID)
	f.call(admin, "DELETE", path, body, 403)
	f.exec(`UPDATE teams SET balance=-1 WHERE id=$1`, f.TeamID)
	require.Contains(t, dissolve(409), "TEAM_NEGATIVE_BALANCE")
	f.exec(`UPDATE teams SET frozen_balance=1,balance=0 WHERE id=$1`, f.TeamID)
	require.Contains(t, dissolve(409), "TEAM_FROZEN_BALANCE_NON_ZERO")
	f.exec(`UPDATE teams SET frozen_balance=0 WHERE id=$1`, f.TeamID)
	f.exec(`INSERT INTO team_request_leases(id,team_id,user_id,api_key_id) VALUES('dissolve',$1,$2,$3)`, f.TeamID, f.UserID, f.KeyID)
	require.Contains(t, dissolve(409), "TEAM_WALLET_BUSY")
	f.exec(`DELETE FROM team_request_leases WHERE id='dissolve'`)
	f.exec(`INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at) VALUES('dissolve',$1,'test',2,'{}',now())`, f.KeyID)
	require.Contains(t, dissolve(409), "TEAM_WALLET_BUSY")
	f.exec(`UPDATE usage_billing_events SET state='complete' WHERE request_id='dissolve'`)
	f.call(admin, "POST", path+"/wallet/deposit", fmt.Sprintf(`{"amount":1,"password":%q}`, password), 200)
	require.Contains(t, dissolve(409), "TEAM_NON_OWNER_BALANCE_REMAINING")
	// Exhaust the administrator's contribution before the owner's deposit.
	f.exec(`UPDATE teams SET balance=0 WHERE id=$1`, f.TeamID)
	f.exec(`INSERT INTO team_usage_daily(team_id,user_id,bucket_date,requests,actual_cost) VALUES($1,$2,CURRENT_DATE,1,1)`, f.TeamID, adminID)
	f.call(owner, "POST", path+"/wallet/deposit", fmt.Sprintf(`{"amount":2.00000001,"password":%q}`, password), 200)
	f.call(owner, "POST", path+"/invitations", fmt.Sprintf(`{"invitee_user_id":%d}`, f.newUser("dissolve-invite@fixture.example")), 200)
	f.exec(`INSERT INTO api_keys(key,user_id,name,team_id) VALUES ('fixture-dissolve-team',$1,'member-team',$2),('fixture-dissolve-personal',$1,'personal',NULL)`, adminID, f.TeamID)
	cache := repository.NewBillingCache(f.Redis)
	require.NoError(t, cache.SetUserBalance(ctx, f.UserID, 7.99999999))
	keys := repository.NewAPIKeyCache(f.Redis)
	cacheKey := fmt.Sprintf("%x", sha256.Sum256([]byte("fixture-dissolve-team")))
	require.NoError(t, keys.SetAuthCache(ctx, cacheKey, &service.APIKeyAuthCacheEntry{Snapshot: &service.APIKeyAuthSnapshot{}}, time.Minute))
	// Fail the final soft delete, after balances, ledger, keys, invitations and memberships changed.
	f.exec(`ALTER TABLE teams ADD CONSTRAINT test_no_dissolve CHECK (deleted_at IS NULL) NOT VALID`)
	dissolve(500)
	var ok bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT t.deleted_at IS NULL AND t.balance=2.00000001 AND u.balance=7.99999999
 AND (SELECT count(*) FROM team_wallet_ledger WHERE team_id=t.id)=2
 AND (SELECT count(*) FROM api_keys WHERE team_id=t.id AND status='active')=2
 AND (SELECT count(*) FROM team_members WHERE team_id=t.id AND deleted_at IS NULL AND status='active')=2
 AND (SELECT count(*) FROM team_invitations WHERE team_id=t.id AND status='pending')=1
 FROM teams t JOIN users u ON u.id=t.owner_user_id WHERE t.id=$1`, f.TeamID).Scan(&ok))
	require.True(t, ok)
	_, err = cache.GetUserBalance(ctx, f.UserID)
	require.NoError(t, err)
	_, err = keys.GetAuthCache(ctx, cacheKey)
	require.NoError(t, err)
	f.exec(`ALTER TABLE teams DROP CONSTRAINT test_no_dissolve`)
	f.call(owner, "PATCH", path, `{"status":"disabled"}`, 200)
	raw := dissolve(200)
	var result struct {
		Data service.TeamDissolveResult `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &result))
	require.NotContains(t, raw, "InvalidateUserIDs")
	require.Equal(t, f.TeamID, result.Data.TeamID)
	require.Equal(t, f.UserID, result.Data.OwnerUserID)
	require.Equal(t, "2.00000001", result.Data.RefundedAmount.String())
	require.Equal(t, "10.00000000", result.Data.OwnerBalance.String())
	_, err = cache.GetUserBalance(ctx, f.UserID)
	require.ErrorIs(t, err, redis.Nil)
	_, err = keys.GetAuthCache(ctx, cacheKey)
	require.ErrorIs(t, err, redis.Nil)
	require.Contains(t, dissolve(404), "TEAM_NOT_FOUND")
	f.call(admin, "GET", path, "", 404)
	f.call(owner, "GET", path, "", 404)
	store := repository.RequireFixtureType[teamFundingStore](t, repository.NewAPIKeyRepository(f.Client, f.DB))
	_, err = store.ReserveTeamUsageFunding(ctx, service.TeamUsageFundingScope{TeamID: f.TeamID, UserID: f.UserID, APIKeyID: f.KeyID, GroupID: 1, LeaseID: uuid.NewString()}, 0)
	require.ErrorIs(t, err, service.ErrTeamFundingForbidden)
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT t.deleted_at IS NOT NULL AND t.status='disabled' AND NOT t.paused_by_owner AND t.balance=0 AND u.balance=10
 AND (SELECT count(*) FROM team_wallet_ledger WHERE team_id=t.id)=3
 AND EXISTS(SELECT 1 FROM team_wallet_ledger WHERE team_id=t.id AND action='withdraw' AND actor_user_id=u.id AND amount=-2.00000001 AND team_balance_after=0 AND user_balance_after=10 AND ref_id LIKE 'dissolve:'||t.id||':%')
 AND (SELECT count(*) FROM api_keys WHERE team_id=t.id AND status='disabled')=2
 AND EXISTS(SELECT 1 FROM api_keys WHERE key='fixture-dissolve-personal' AND status='active')
 AND (SELECT count(*) FROM team_members WHERE team_id=t.id AND deleted_at IS NOT NULL AND status='removed')=2
 AND (SELECT count(*) FROM team_invitations WHERE team_id=t.id AND status='revoked')=1
 AND EXISTS(SELECT 1 FROM team_usage_daily WHERE team_id=t.id AND actual_cost=1)
 FROM teams t JOIN users u ON u.id=t.owner_user_id WHERE t.id=$1`, f.TeamID).Scan(&ok))
	require.True(t, ok)
}

func TestTeamDissolveZeroAndVerification(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	settings := repository.NewSettingRepository(f.Client)
	require.NoError(t, settings.Set(ctx, "teams_enabled", "true"))
	require.NoError(t, settings.Set(ctx, service.SettingKeyTotpEnabled, "true"))
	require.NoError(t, settings.Set(ctx, service.SettingKeyEmailVerifyEnabled, "false"))
	password := uuid.NewString()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	require.NoError(t, err)
	f.exec(`UPDATE users SET balance=1.00000001,password_hash=$1 WHERE id=$2`, string(hash), f.UserID)
	f.exec(`UPDATE teams SET balance=0 WHERE id=$1`, f.TeamID)
	owner := f.token(f.UserID)
	actor, err := repository.NewUserRepository(f.Client, f.DB).GetByID(ctx, f.UserID)
	require.NoError(t, err)
	setup, err := f.factors.InitiateSetup(ctx, f.UserID, "", password)
	require.NoError(t, err)
	code, err := totp.GenerateCode(setup.Secret, time.Now())
	require.NoError(t, err)
	require.NoError(t, f.factors.CompleteSetup(ctx, f.UserID, code, setup.SetupToken))
	_, err = f.teams.DissolveTeam(ctx, actor, f.TeamID)
	require.ErrorIs(t, err, service.ErrTeamForbidden)
	path := fmt.Sprintf("/%d", f.TeamID)
	f.call(owner, "DELETE", path, fmt.Sprintf(`{"password":%q}`, password), 403)
	code, err = totp.GenerateCode(setup.Secret, time.Now())
	require.NoError(t, err)
	raw := f.call(owner, "DELETE", path, fmt.Sprintf(`{"verification":{"method":"totp","password":%q,"code":%q}}`, password, code), 200)
	require.Contains(t, raw, `"refunded_amount":0`)
	require.Contains(t, raw, `"owner_balance":1.00000001`)
	var n int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM team_wallet_ledger WHERE team_id=$1`, f.TeamID).Scan(&n))
	require.Zero(t, n)
}

func TestTeamDissolveConcurrency(t *testing.T) {
	f := newTeamHTTPFixture(t)
	ctx := t.Context()
	require.NoError(t, repository.NewSettingRepository(f.Client).Set(ctx, "teams_enabled", "true"))
	f.exec(`UPDATE users SET balance=10 WHERE id=$1`, f.UserID)
	f.exec(`UPDATE teams SET balance=0 WHERE id=$1`, f.TeamID)
	actor, err := repository.NewUserRepository(f.Client, f.DB).GetByID(ctx, f.UserID)
	require.NoError(t, err)
	_, err = f.teams.TransferWallet(ctx, actor, f.TeamID, service.TeamWalletTransfer{Amount: "3"})
	require.NoError(t, err)
	begin := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() { <-begin; _, err := f.teams.DissolveTeam(ctx, actor, f.TeamID); results <- err }()
	}
	withdraw := make(chan error, 1)
	go func() {
		<-begin
		_, err := f.teams.TransferWallet(ctx, actor, f.TeamID, service.TeamWalletTransfer{Amount: "1", Withdraw: true})
		withdraw <- err
	}()
	close(begin)
	a, b, w := <-results, <-results, <-withdraw
	if a != nil {
		a, b = b, a
	}
	require.NoError(t, a)
	require.ErrorIs(t, b, service.ErrTeamNotFound)
	if w != nil {
		require.ErrorIs(t, w, service.ErrTeamNotFound)
	}
	var ok bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT t.balance=0 AND t.deleted_at IS NOT NULL AND u.balance=10
 AND (SELECT count(*) FROM team_wallet_ledger WHERE team_id=t.id AND ref_id LIKE 'dissolve:%')=1
 AND (SELECT sum(amount) FROM team_wallet_ledger WHERE team_id=t.id AND action='withdraw')=-3
 FROM teams t JOIN users u ON u.id=t.owner_user_id WHERE t.id=$1`, f.TeamID).Scan(&ok))
	require.True(t, ok)
}
