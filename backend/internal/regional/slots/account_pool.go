package slots

import (
	"context"
	"database/sql"
	"errors"
)

// AccountAdmission is read under the account budget lock. A positive PoolID
// couples the account member to the authoritative pool budget in the same tx.
// PoolLimit is the account's mirror, never a source of capacity.
type AccountAdmission struct {
	Limit     int
	PoolID    int64
	PoolLimit int
}

// Use a plain snapshot under the account budget lock. Live locks its
// handoff before this budget, so a locking read would invert that order.
const liveAccountHeldSQL = `identity->>'AccountID'=$1::bigint::text
 AND ((state='active' AND identity->'_account_released' IS DISTINCT FROM 'true'::jsonb)
 OR identity->'_media_unconfirmed'='true'::jsonb)`

// AccountPoolDraining must be called under the account budget lock when
// authorizing an account member. Existing members may finish in their old pool.
func AccountPoolDraining(ctx context.Context, tx *sql.Tx, accountID, poolID int64) (bool, error) {
	query := `SELECT EXISTS (
 SELECT 1 FROM regional_primary_slots WHERE kind='account' AND resource_id=$1 AND NOT released
 AND upstream_pool_id IS DISTINCT FROM NULLIF($2::bigint,0))`
	if poolID > 0 {
		// Independent grants persist until an acknowledged drain. Unlimited
		// Live has no account slot at all; only a committed detach or end
		// releases it. Never lock the handoff after its budget (inverse order).
		query += ` OR EXISTS (
 SELECT 1 FROM regional_slot_budgets WHERE kind='account' AND resource_id=$1 AND granted<>0)
 OR EXISTS (SELECT 1 FROM regional_unlimited_account_requests WHERE account_id=$1)
 OR EXISTS (SELECT 1 FROM regional_live_handoffs WHERE ` + liveAccountHeldSQL + `)`
	}
	var draining bool
	err := tx.QueryRowContext(ctx, query, accountID, poolID).Scan(&draining)
	return draining, err
}

const upstreamPoolBudget = "upstream_pool"

// LockAccountCapacity serializes a settings edit with account/Live admission
// and release. Call before locking the account row and any pool capacity.
func LockAccountCapacity(ctx context.Context, tx *sql.Tx, id int64) error {
	return lockBudget(ctx, tx, Resource{Kind: "account", ID: id})
}

// LockPoolCapacity serializes a settings edit with shared seat accounting.
func LockPoolCapacity(ctx context.Context, tx *sql.Tx, id int64) error {
	return lockBudgetRow(ctx, tx, upstreamPoolBudget, id)
}

// LockPoolCapacity must already be held for a write decision based on this count.
func PoolCapacityUsed(ctx context.Context, tx *sql.Tx, id int64) (int, error) {
	var used int
	err := tx.QueryRowContext(ctx, `SELECT primary_used FROM regional_slot_budgets WHERE kind=$1 AND resource_id=$2`, upstreamPoolBudget, id).Scan(&used)
	return used, err
}

// A pool request can cross accounts or pools in competing schedulers. Serialize
// its exact identity before taking either budget; hash collisions only wait.
// Released rows still own the identity. The budget lock below this check
// serializes reads of the matching seat with releases for the original account.
func lockPooledRequest(ctx context.Context, tx *sql.Tx, accountID int64, requestID string) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(72423,hashtext($1))`, requestID); err != nil {
		return err
	}
	var owner int64
	err := tx.QueryRowContext(ctx, `SELECT resource_id FROM regional_primary_slots
 WHERE request_id=$1 AND upstream_pool_id IS NOT NULL`, requestID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil && owner != accountID {
		return ErrConflict
	}
	return err
}

// CountUpstreamPools reads committed shared seats, including draining members.
// A pool budget is never granted to subscribers; a missing row means zero.
func (p *Primary) CountUpstreamPools(ctx context.Context, ids []int64) (map[int64]int, error) {
	return countBatch(ctx, p.DB, ids, `SELECT resource_id,primary_used FROM regional_slot_budgets
 WHERE resource_id=ANY($1::bigint[]) AND kind=$2`, upstreamPoolBudget)
}

func (p *Primary) reserveAccountPool(ctx context.Context, tx *sql.Tx, accountID int64, admission AccountAdmission) (bool, error) {
	if err := LockPoolCapacity(ctx, tx, admission.PoolID); err != nil {
		return false, err
	}
	// The pool lock can wait while the performance monitor pauses this
	// account under a compatible SHARE lock. Read fresh control state in
	// this transaction before charging either budget.
	current, err := p.AccountAdmission(ctx, tx, accountID)
	if err != nil || current != admission {
		return false, err
	}
	currentMember, err := AccountPoolMember(ctx, tx, accountID, admission)
	if err != nil || !currentMember {
		return false, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE regional_slot_budgets SET primary_used=primary_used+1
 WHERE kind=$1 AND resource_id=$2 AND primary_used < $3`, upstreamPoolBudget, admission.PoolID, admission.PoolLimit)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// AccountPoolMember checks only the document and mirror, not seat availability.
// Admission must hold the pool budget lock; diagnostics use a read-only snapshot.
func AccountPoolMember(ctx context.Context, tx *sql.Tx, accountID int64, admission AccountAdmission) (bool, error) {
	// The account mirror is not membership authority. Read the committed pool
	// document after locking its budget, without locking the document row:
	// management writes serialize on the document before locking accounts and
	// this budget. Locking the document here would reverse that order.
	// A containment check alone accepts duplicate lines and decimal IDs that
	// the pool reader cannot decode as int64. Only expand bounded arrays;
	// malformed documents are unavailable, not a SQL failure or a new seat.
	var currentMember bool
	err := tx.QueryRowContext(ctx, `SELECT CASE
 WHEN jsonb_typeof(config->'lines') IS DISTINCT FROM 'array' THEN false
 WHEN jsonb_array_length(config->'lines') NOT BETWEEN 1 AND 100 THEN false
 ELSE (SELECT count(*) = count(DISTINCT line->'account_id') FILTER (
          WHERE jsonb_typeof(line->'account_id') = 'number'
          AND line->>'account_id' ~ '^[1-9][0-9]{0,18}$'
          AND line->'account_id' <= '9223372036854775807'::jsonb)
       AND bool_or(line->'account_id' = to_jsonb($3::bigint))
       FROM jsonb_array_elements(config->'lines') AS line)
 END FROM upstream_pools WHERE id=$1 AND config->'concurrency'=to_jsonb($2::integer)
 AND config->>'concurrency'=$2::integer::text`, admission.PoolID, admission.PoolLimit, accountID).Scan(&currentMember)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return currentMember, err
}

func releaseAccountPool(ctx context.Context, tx *sql.Tx, poolID int64) error {
	if err := LockPoolCapacity(ctx, tx, poolID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE regional_slot_budgets SET primary_used=primary_used-1
 WHERE kind=$1 AND resource_id=$2 AND primary_used > 0`, upstreamPoolBudget, poolID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return ErrConflict
	}
	return err
}
