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

// Share the reservation hash slot and reject both directions of the race:
// an existing reservation blocks the debit, and a debit blocks new reservations.
var acquireDepositFence = redis.NewScript(`
 if redis.call('ZCOUNT', KEYS[1], '('..ARGV[1], '+inf') > 0 then return 0 end
 if redis.call('SET', KEYS[2], ARGV[2], 'NX', 'PX', ARGV[3]) then return 1 end
 return 0`)
var releaseDepositFence = redis.NewScript(`
 if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) end
 return 0`)

func (r *teamRepository) fenceTeamDeposit(ctx context.Context, uid int64) (func(), error) {
	zkey, _ := billingInflightKeys(uid)
	key, token := billingTransferKey(uid), uuid.NewString()
	ok, err := acquireDepositFence.Run(ctx, r.rdb, []string{zkey, key}, time.Now().UnixMilli(), token, (30 * time.Second).Milliseconds()).Int()
	if err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	if ok != 1 {
		return nil, service.ErrTeamUnsettledPersonalBilling
	}
	return func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := releaseDepositFence.Run(cleanup, r.rdb, []string{key}, token).Err(); err != nil {
			slog.Error("release team deposit fence", "user_id", uid, "error", err)
		}
	}, nil
}

// Only pending personal events still require a debit. Applied events have
// already changed the balance or are covered by a pending settlement stripe.
func checkTeamDeposit(ctx context.Context, tx *sql.Tx, uid, teamID int64, role string, amount decimal.Decimal) error {
	var status string
	var debt, overpay, busy, covered bool
	err := tx.QueryRowContext(ctx, `WITH personal AS (
 SELECT e.state, e.payload->'command'->>'BalanceCost' AS cost FROM usage_billing_events e
 WHERE e.state IN ('pending','blocked') AND e.payload->'command'->>'UserID'=$1::bigint::text
 AND e.payload->'command'->>'team_id' IS NULL
 AND NOT EXISTS(SELECT 1 FROM api_keys k WHERE k.id=e.api_key_id AND k.team_id IS NOT NULL)
 ) SELECT t.status,t.balance<0,$3::numeric > -t.balance,
 u.frozen_balance<>0 OR EXISTS(SELECT 1 FROM personal_transfer_leases WHERE user_id=u.id)
 OR EXISTS(SELECT 1 FROM personal WHERE state='blocked' OR cost IS NULL),
 u.balance >= $3::numeric + COALESCE((SELECT sum(GREATEST(cost::numeric,0)) FROM personal WHERE state='pending'),0)
 + COALESCE((SELECT sum(amount) FROM auto_credit_ledger WHERE user_id=u.id AND status='pending'),0)
 + COALESCE((SELECT sum(amount_usd) FROM billing_balance_pending WHERE user_id=u.id),0)
 FROM users u JOIN teams t ON t.id=$2 WHERE u.id=$1`, uid, teamID, amount).Scan(&status, &debt, &overpay, &busy, &covered)
	if err != nil {
		return err
	}
	if status != "active" {
		if status != "disabled" || role != "owner" || !debt {
			return service.ErrTeamDisabled
		}
		if overpay {
			return service.ErrTeamInvalidAmount
		}
	}
	if busy {
		return service.ErrTeamUnsettledPersonalBilling
	}
	if !covered {
		return service.ErrTeamUserInsufficientFunds
	}
	return nil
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
	// Bound the entire SQL operation well inside the Redis fence lifetime.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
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
			release, err := r.fenceTeamDeposit(ctx, uid)
			if err != nil {
				return nil, err
			}
			defer release()
			if err = checkTeamDeposit(ctx, tx, uid, teamID, role, amount); err != nil {
				return nil, err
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
