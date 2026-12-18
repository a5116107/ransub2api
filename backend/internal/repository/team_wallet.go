package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"
)

var errDepositInflight = errors.New("personal requests in flight")

const teamDepositWindow = 5 * time.Second

// The initial probe never takes priority over existing reservations. Only a
// validated waiter can claim the short window. Polls cannot renew or recreate it.
var acquireDepositFence = redis.NewScript(`
 local owner = redis.call('GET', KEYS[2])
 if owner and owner ~= ARGV[2] then return 0 end
 if not owner and ARGV[4] == 'poll' then return 0 end
 if redis.call('ZCOUNT', KEYS[1], '('..ARGV[1], '+inf') > 0 then
   if not owner and ARGV[4] == 'wait' then
     redis.call('SET', KEYS[2], ARGV[2], 'PX', ARGV[5])
   end
   return -1
 end
 redis.call('SET', KEYS[2], ARGV[2], 'PX', ARGV[3])
 return 1`)
var releaseDepositFence = redis.NewScript(`
 if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) end
 return 0`)

func (r *teamRepository) fenceTeamDeposit(ctx context.Context, uid int64, token, mode string) error {
	zkey, _ := billingInflightKeys(uid)
	ok, err := acquireDepositFence.Run(ctx, r.rdb, []string{zkey, billingTransferKey(uid)},
		time.Now().UnixMilli(), token, (30 * time.Second).Milliseconds(), mode, teamDepositWindow.Milliseconds()).Int()
	if err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	switch ok {
	case 1:
		return nil
	case -1:
		return service.ErrTeamUnsettledPersonalBilling.WithCause(errDepositInflight)
	default:
		return service.ErrTeamUnsettledPersonalBilling
	}
}

func (r *teamRepository) releaseTeamDeposit(uid int64, token string) {
	cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := releaseDepositFence.Run(cleanup, r.rdb, []string{billingTransferKey(uid)}, token).Err(); err != nil {
		slog.Error("release team deposit fence", "user_id", uid, "error", err)
	}
}

type teamDepositFunds struct {
	balance, frozen, pending, limit decimal.Decimal
	review                          int64
	frozenMismatch                  bool
	settledLeases                   []string
}

// A legacy batch could commit usage and the debit without releasing its lease.
// Any second receipt, even a malformed one, is ambiguous.
// Sale journal fences belong exclusively to their own writer.
const settledLegacyLease = `l.id NOT LIKE 'sale:%' AND btrim(l.id)<>'' AND EXISTS (
 SELECT 1 FROM usage_billing_events e
 JOIN api_keys k ON k.id=e.api_key_id AND k.user_id=l.user_id AND k.team_id IS NULL
 JOIN usage_logs u ON u.request_id=e.request_id AND u.api_key_id=e.api_key_id AND u.user_id=l.user_id
 WHERE e.payload #>> '{command,funding_lease_id}'=l.id
 AND e.schema_version=1 AND e.payload @> '{"version":1}'
 AND e.state IN ('applied','complete') AND e.staged_at>=l.created_at AND e.applied_at>=l.created_at
 AND e.result @> '{"Applied":true,"BalanceQueued":false}'
 AND e.payload->'command'->>'team_id' IS NULL AND e.payload->'command'->>'AgentPricing' IS NULL
 AND btrim(e.request_fingerprint)<>'' AND btrim(e.request_id)<>''
 AND e.payload->'command' @> jsonb_build_object('funding_lease_id',l.id,'UserID',l.user_id,
     'APIKeyID',e.api_key_id,'AccountID',u.account_id,'RequestID',e.request_id,'RequestFingerprint',e.request_fingerprint)
 AND e.payload->'usage' @> jsonb_build_object('UserID',l.user_id,'APIKeyID',e.api_key_id,
     'AccountID',u.account_id,'RequestID',e.request_id)
 AND NOT EXISTS (SELECT 1 FROM usage_billing_events other
     WHERE other.payload #>> '{command,funding_lease_id}'=l.id
     AND (other.request_id,other.api_key_id)<>(e.request_id,e.api_key_id))
 AND (SELECT count(*)=1 AND bool_and(claim.request_fingerprint=e.request_fingerprint) FROM (
   SELECT request_fingerprint FROM usage_billing_dedup WHERE request_id=e.request_id AND api_key_id=e.api_key_id
   UNION ALL
   SELECT request_fingerprint FROM usage_billing_dedup_archive WHERE request_id=e.request_id AND api_key_id=e.api_key_id
 ) claim)
)`

// Applied events have already changed the balance or are covered by a pending
// stripe. An unreadable charge must never silently increase the transfer limit.
func readTeamDepositFunds(ctx context.Context, tx *sql.Tx, uid, teamID int64, role string) (teamDepositFunds, error) {
	var f teamDepositFunds
	var status string
	var teamBalance decimal.Decimal
	err := tx.QueryRowContext(ctx, `WITH personal AS (
 SELECT e.state, CASE WHEN jsonb_typeof(e.payload->'command'->'BalanceCost')='number'
 THEN (e.payload->'command'->>'BalanceCost')::numeric END AS cost FROM usage_billing_events e
 WHERE e.state IN ('pending','blocked') AND e.payload->'command'->>'UserID'=$1::bigint::text
 AND e.payload->'command'->>'team_id' IS NULL
 AND NOT EXISTS(SELECT 1 FROM api_keys k WHERE k.id=e.api_key_id AND k.team_id IS NOT NULL)
 ), charges AS (
 SELECT count(*) FILTER (WHERE state='blocked' OR cost IS NULL OR cost<0) AS review,
 COALESCE(sum(cost) FILTER (WHERE state='pending' AND cost>=0),0) AS pending FROM personal
 ) SELECT t.status,t.balance,u.balance,u.frozen_balance,
 u.frozen_balance<>COALESCE((SELECT sum(hold_amount) FROM batch_image_money_holds WHERE user_id=u.id AND team_id IS NULL AND state='held'),0),
 c.review+leases.total-cardinality(leases.settled), leases.settled,
 c.pending+COALESCE((SELECT sum(amount) FROM auto_credit_ledger WHERE user_id=u.id AND status='pending'),0)
 +COALESCE((SELECT sum(amount_usd) FROM billing_balance_pending WHERE user_id=u.id),0)
 FROM users u JOIN teams t ON t.id=$2 CROSS JOIN charges c
 CROSS JOIN LATERAL (
   SELECT count(*) AS total, COALESCE(array_agg(l.id) FILTER (WHERE `+settledLegacyLease+`), '{}'::text[]) AS settled
   FROM personal_transfer_leases l WHERE l.user_id=u.id
 ) leases WHERE u.id=$1`, uid, teamID).
		Scan(&status, &teamBalance, &f.balance, &f.frozen, &f.frozenMismatch, &f.review, pq.Array(&f.settledLeases), &f.pending)
	if err != nil {
		return f, err
	}
	f.limit = decimal.NewFromInt(service.TeamMaxMonetaryAmount)
	if status != "active" {
		if status != "disabled" || role != "owner" || !teamBalance.IsNegative() {
			return f, service.ErrTeamDisabled
		}
		f.limit = decimal.Min(f.limit, teamBalance.Neg())
	}
	return f, nil
}

func (f teamDepositFunds) blocked() bool {
	return f.review > 0 || f.frozenMismatch || !f.frozen.IsZero()
}

func (f teamDepositFunds) available() decimal.Decimal {
	if f.blocked() {
		return decimal.Zero
	}
	return decimal.Max(decimal.Zero, decimal.Min(f.limit, f.balance.Sub(f.pending))).Truncate(8)
}

func (f teamDepositFunds) check(amount decimal.Decimal) error {
	if amount.GreaterThan(f.limit) {
		return service.ErrTeamInvalidAmount
	}
	if f.blocked() {
		return service.ErrTeamUnsettledPersonalBilling
	}
	if amount.GreaterThan(f.available()) {
		return service.ErrTeamUserInsufficientFunds
	}
	return nil
}

func (r *teamRepository) activePersonalRequests(ctx context.Context, uid int64) (int64, error) {
	zkey, _ := billingInflightKeys(uid)
	n, err := r.rdb.ZCount(ctx, zkey, fmt.Sprintf("(%d", time.Now().UnixMilli()), "+inf").Result()
	if err != nil {
		return 0, service.ErrServiceUnavailable.WithCause(err)
	}
	return n, nil
}

func (r *teamRepository) PreviewTeamDeposit(ctx context.Context, uid, teamID int64) (*service.TeamDepositPreview, error) {
	if uid <= 0 || teamID <= 0 {
		return nil, service.ErrTeamInvalidInput
	}
	// A preview must not contend with a wallet writer for the same user and
	// team rows. Read authorization and funds from one committed snapshot.
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var enabled, activeUser, manager bool
	var role string
	err = tx.QueryRowContext(ctx, `SELECT
 EXISTS (SELECT 1 FROM settings WHERE key='teams_enabled' AND value='true'),
 EXISTS (SELECT 1 FROM users WHERE id=$1 AND status='active' AND deleted_at IS NULL AND subsite_id IS NULL),
 COALESCE(m.role,''), COALESCE((`+teamManagerPredicate+`),false)
 FROM (SELECT 1) AS scope
 LEFT JOIN teams t ON t.id=$2 AND t.deleted_at IS NULL AND t.subsite_id IS NULL
 LEFT JOIN team_members m ON m.team_id=t.id AND m.user_id=$1 AND m.status='active' AND m.deleted_at IS NULL`, uid, teamID).
		Scan(&enabled, &activeUser, &role, &manager)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, service.ErrTeamsDisabled
	}
	if !activeUser {
		return nil, service.ErrTeamForbidden
	}
	if role == "" {
		return nil, service.ErrTeamNotFound
	}
	if !manager {
		return nil, service.ErrTeamForbidden
	}
	f, err := readTeamDepositFunds(ctx, tx, uid, teamID, role)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	active, err := r.activePersonalRequests(ctx, uid)
	if err != nil {
		return nil, err
	}
	// Redis estimates are not guaranteed reservations. Recheck every debit at commit.
	preview := &service.TeamDepositPreview{
		Balance: json.Number(f.balance.StringFixed(8)), Frozen: json.Number(f.frozen.StringFixed(8)),
		Pending: json.Number(f.pending.RoundCeil(8).StringFixed(8)), Reserved: "0.00000000",
		Available: json.Number(f.available().StringFixed(8)), Active: active,
		Review: f.review, FrozenMismatch: f.frozenMismatch,
	}
	if active > 0 {
		if !f.blocked() {
			preview.Waiting = active
			preview.WaitingLimit = preview.Available
		}
		preview.Available = "0.00000000"
	}
	return preview, nil
}

func checkTeamWithdrawalLimit(ctx context.Context, tx *sql.Tx, uid, teamID int64, amount decimal.Decimal) error {
	// A usage debit can exhaust the wallet without creating a transfer row.
	// Check the balance immediately before each entry as well as after it.
	var covered bool
	err := tx.QueryRowContext(ctx, `WITH last_zero AS (
 SELECT COALESCE(max(id) FILTER (WHERE team_balance_after<=0),0) AS after_zero,
 COALESCE(max(id) FILTER (WHERE team_balance_after-amount<=0),0) AS before_zero
 FROM team_wallet_ledger WHERE team_id=$1
 ) SELECT balance >= $3::numeric AND $3::numeric <= (
 SELECT COALESCE(sum(l.amount),0) FROM team_wallet_ledger l CROSS JOIN last_zero z
 WHERE l.team_id=$1 AND l.id>z.after_zero AND l.id>=z.before_zero
 AND (l.action='admin_adjust' OR l.actor_user_id=$2)) FROM teams WHERE id=$1`, teamID, uid, amount).Scan(&covered)
	if err != nil {
		return err
	}
	if !covered {
		return service.ErrTeamInsufficientBalance
	}
	return nil
}

func (r *teamRepository) TransferWallet(ctx context.Context, actor *service.User, teamID int64, q service.TeamWalletTransfer) (*service.TeamWalletTransferResult, error) {
	if actor == nil || actor.ID <= 0 || teamID <= 0 {
		return nil, service.ErrTeamInvalidInput
	}
	amount, err := q.Normalize()
	if err != nil {
		return nil, err
	}
	// Bound both attempts inside the Redis fence lifetime. Normalize the
	// reference once, including when the client did not supply its own ID.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result, err := r.transferWalletOnce(ctx, actor, teamID, q, amount, "")
	if !q.WaitForSettlement || !errors.Is(err, errDepositInflight) {
		return result, err
	}
	// The first transaction has rolled back. Release by token even when the
	// window was claimed but Redis lost the response.
	token := uuid.NewString()
	defer r.releaseTeamDeposit(actor.ID, token)
	if err := r.waitForPersonalRequests(ctx, actor.ID, token); err != nil {
		return nil, err
	}
	return r.transferWalletOnce(ctx, actor, teamID, q, amount, token)
}

func (r *teamRepository) waitForPersonalRequests(ctx context.Context, uid int64, token string) error {
	wait, cancel := context.WithTimeout(ctx, teamDepositWindow)
	defer cancel()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for mode := "wait"; wait.Err() == nil; mode = "poll" {
		err := r.fenceTeamDeposit(wait, uid, token, mode)
		if wait.Err() != nil {
			break
		}
		if !errors.Is(err, errDepositInflight) {
			return err
		}
		select {
		case <-wait.Done():
		case <-ticker.C:
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return service.ErrTeamUnsettledPersonalBilling
}

func (r *teamRepository) transferWalletOnce(ctx context.Context, actor *service.User, teamID int64, q service.TeamWalletTransfer, amount decimal.Decimal, heldToken string) (*service.TeamWalletTransferResult, error) {
	tx, err := r.beginTeamsEnabled(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	uid := actor.ID
	role, err := lockTeamManager(ctx, tx, uid, teamID)
	if err != nil {
		return nil, err
	}
	action, delta := "deposit", amount
	if q.Withdraw {
		if role != "owner" {
			return nil, service.ErrTeamForbidden
		}
		action, delta = "withdraw", amount.Neg()
	}
	if err := lockVerifiedTeamUser(ctx, tx, actor, true); err != nil {
		return nil, err
	}
	var result service.TeamWalletTransferResult
	e := &result.Ledger
	e.TeamID, e.RefID = teamID, q.RefID
	var same bool
	err = tx.QueryRowContext(ctx, `SELECT id,actor_user_id,action,amount::text,team_balance_after::text,user_balance_after::text,note,created_at,amount=$3::numeric
 FROM team_wallet_ledger WHERE team_id=$1 AND ref_id=$2`, teamID, q.RefID, delta).Scan(&e.ID, &e.ActorUserID, &e.Action, &e.Amount, &e.TeamBalanceAfter, &e.UserBalanceAfter, &e.Note, &e.CreatedAt, &same)
	if err == nil {
		if !same || e.ActorUserID != uid || e.Action != action || e.UserBalanceAfter == nil {
			return nil, service.ErrTeamRefIDConflict
		}
		result.IdempotentReplay = true
	} else if errors.Is(err, sql.ErrNoRows) {
		if q.Withdraw {
			if err = checkTeamSettlement(ctx, tx, teamID, false); err != nil {
				return nil, err
			}
			if err = checkTeamWithdrawalLimit(ctx, tx, uid, teamID, amount); err != nil {
				return nil, err
			}
		} else {
			var fenceErr error
			if heldToken == "" {
				heldToken = uuid.NewString()
				fenceErr = r.fenceTeamDeposit(ctx, uid, heldToken, "probe")
				if !errors.Is(fenceErr, service.ErrTeamUnsettledPersonalBilling) {
					defer r.releaseTeamDeposit(uid, heldToken)
				}
				if fenceErr != nil && (!q.WaitForSettlement || !errors.Is(fenceErr, errDepositInflight)) {
					return nil, fenceErr
				}
			}
			// Reject frozen funds, unverified charges and excessive amounts before
			// waiting. Only the successful fence holder may reach the write below.
			funds, err := readTeamDepositFunds(ctx, tx, uid, teamID, role)
			if err != nil {
				return nil, err
			}
			if err = funds.check(amount); err != nil {
				return nil, err
			}
			if fenceErr != nil {
				return nil, fenceErr
			}
			if len(funds.settledLeases) > 0 {
				removed, err := tx.ExecContext(ctx, `DELETE FROM personal_transfer_leases l
 WHERE l.user_id=$1 AND l.id=ANY($2::text[]) AND `+settledLegacyLease, uid, pq.Array(funds.settledLeases))
				if err != nil {
					return nil, err
				}
				if n, err := removed.RowsAffected(); err != nil {
					return nil, err
				} else if n != int64(len(funds.settledLeases)) {
					return nil, service.ErrTeamUnsettledPersonalBilling
				}
			}
			current, err := r.rdb.Get(ctx, billingTransferKey(uid)).Result()
			if err != nil && !errors.Is(err, redis.Nil) {
				return nil, service.ErrServiceUnavailable.WithCause(err)
			}
			if current != heldToken {
				return nil, service.ErrTeamUnsettledPersonalBilling
			}
		}
		e.ActorUserID, e.Action, e.Note = uid, action, q.Note
		err = writeTeamTransfer(ctx, tx, e, delta)
		if err != nil {
			return nil, err
		}
		if err = writeTeamActivity(ctx, tx, teamID, uid, action, 0, e.ID, service.TeamEventDetails{Amount: &e.Amount}); err != nil {
			return nil, err
		}
	} else {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	result.TeamBalance, result.UserBalance = e.TeamBalanceAfter, *e.UserBalanceAfter
	// Evict synchronously before allowing the next personal reservation. A
	// retry after an uncertain response also repairs a missed invalidation.
	r.invalidateWalletBalance(uid)
	return &result, nil
}

func writeTeamTransfer(ctx context.Context, tx *sql.Tx, e *service.TeamWalletLedgerEntry, delta decimal.Decimal) error {
	err := tx.QueryRowContext(ctx, `WITH personal AS (
 UPDATE users SET balance=balance-$3::numeric,updated_at=statement_timestamp() WHERE id=$1 RETURNING balance
 ), team AS (
 UPDATE teams SET balance=balance+$3::numeric,updated_at=statement_timestamp() WHERE id=$2 RETURNING balance
 ) INSERT INTO team_wallet_ledger(team_id,actor_user_id,action,amount,team_balance_after,user_balance_after,ref_id,note,created_at)
 SELECT $2,$1,$4,$3::numeric,team.balance,personal.balance,$5,$6,statement_timestamp() FROM team CROSS JOIN personal
 RETURNING id,amount::text,team_balance_after::text,user_balance_after::text,created_at`, e.ActorUserID, e.TeamID, delta, e.Action, e.RefID, e.Note).Scan(&e.ID, &e.Amount, &e.TeamBalanceAfter, &e.UserBalanceAfter, &e.CreatedAt)
	if isUniqueViolation(err) {
		return service.ErrTeamRefIDConflict
	}
	return err
}

func (r *teamRepository) invalidateWalletBalance(uid int64) {
	cacheCtx, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	if err := NewBillingCache(r.rdb).InvalidateUserBalance(cacheCtx, uid); err != nil {
		slog.Error("invalidate team transfer balance", "user_id", uid, "error", err)
	}
}

func (r *teamRepository) DissolveTeam(ctx context.Context, actor *service.User, teamID int64) (*service.TeamDissolveResult, error) {
	if actor == nil || actor.ID <= 0 || teamID <= 0 {
		return nil, service.ErrTeamInvalidInput
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err := r.beginTeamsEnabled(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	role, err := lockTeamActor(ctx, tx, actor.ID, teamID)
	if err != nil {
		return nil, err
	}
	if role != "owner" {
		return nil, service.ErrTeamForbidden
	}
	if err = lockVerifiedTeamUser(ctx, tx, actor, true); err != nil {
		return nil, err
	}

	result := &service.TeamDissolveResult{TeamID: teamID, OwnerUserID: actor.ID}
	var frozen bool
	err = tx.QueryRowContext(ctx, `SELECT t.balance::text,t.frozen_balance<>0,u.balance::text
 FROM teams t JOIN users u ON u.id=t.owner_user_id WHERE t.id=$1`, teamID).Scan(&result.RefundedAmount, &frozen, &result.OwnerBalance)
	if err != nil {
		return nil, err
	}
	if frozen {
		return nil, service.ErrTeamFrozenBalanceNonZero
	}
	if err = checkTeamSettlement(ctx, tx, teamID, false); err != nil {
		return nil, err
	}
	amount, err := decimal.NewFromString(result.RefundedAmount.String())
	if err != nil {
		return nil, err
	}
	if amount.IsNegative() {
		return nil, service.ErrTeamNegativeBalance
	}
	if amount.IsPositive() {
		err = checkTeamWithdrawalLimit(ctx, tx, actor.ID, teamID, amount)
		if errors.Is(err, service.ErrTeamInsufficientBalance) {
			return nil, service.ErrTeamNonOwnerBalanceRemaining
		}
		if err != nil {
			return nil, err
		}
		e := service.TeamWalletLedgerEntry{TeamID: teamID, ActorUserID: actor.ID, Action: "withdraw",
			RefID: fmt.Sprintf("dissolve:%d:%s", teamID, uuid.NewString()), Note: "team dissolved refund"}
		if err = writeTeamTransfer(ctx, tx, &e, amount.Neg()); err != nil {
			return nil, err
		}
		result.OwnerBalance = *e.UserBalanceAfter
	}
	if err = revokeTeamAccess(ctx, tx, teamID, nil, true); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE team_members SET status='removed',deleted_at=statement_timestamp(),updated_at=statement_timestamp()
 WHERE team_id=$1 AND deleted_at IS NULL`, teamID); err != nil {
		return nil, err
	}
	// Include former members with keys and the owner even without a team key.
	err = tx.QueryRowContext(ctx, `UPDATE teams SET status='disabled',paused_by_owner=false,deleted_at=statement_timestamp(),updated_at=statement_timestamp()
 WHERE id=$1 AND balance=0 AND deleted_at IS NULL
 RETURNING ARRAY(SELECT user_id FROM api_keys WHERE team_id=$1 AND deleted_at IS NULL UNION SELECT $2::bigint)`, teamID, actor.ID).Scan(pq.Array(&result.InvalidateUserIDs))
	if err != nil {
		return nil, err
	}
	refund := json.Number(amount.String())
	if err = writeTeamActivity(ctx, tx, teamID, actor.ID, "team_dissolved", 0, 0, service.TeamEventDetails{Amount: &refund}); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	if amount.IsPositive() {
		r.invalidateWalletBalance(actor.ID)
	}
	return result, nil
}
