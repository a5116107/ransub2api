//go:build integration

package repository_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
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
	first := result(send(owner, "deposit", "2.00000001", "a", 200))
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
	cache := repository.NewBillingCache(f.Redis).(service.InflightBalanceReservationCache)
	ok, _, err := cache.ReserveInflightBalance(ctx, uid, "active", 1, 10, time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	transfer("1", false, service.ErrTeamUnsettledPersonalBilling)
	require.NoError(t, cache.ReleaseInflightBalance(ctx, uid, "active"))
	f.exec(`INSERT INTO auto_credit_ledger(user_id,epoch,trigger_identity,amount,balance_before,balance_after) VALUES($1,1,'test',1,9,10)`, uid)
	f.exec(`INSERT INTO billing_balance_pending(user_id,stripe,amount_usd,event_count) VALUES($1,0,2,1)`, uid)
	f.exec(`INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at,state)
 SELECT request_id,key_id,'test',1,jsonb_build_object('command',jsonb_build_object('UserID',$1::bigint,'BalanceCost',3)),now(),state
 FROM (VALUES ('unbilled',-1,'pending'),('settled',-1,'applied'),('team',$2::bigint,'pending')) AS e(request_id,key_id,state)`, uid, f.KeyID)
	transfer("4.00000001", false, service.ErrTeamUserInsufficientFunds)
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
