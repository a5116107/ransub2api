package slots

import (
	"context"
	"database/sql"
	"errors"

	"github.com/lib/pq"
)

// AccountAdmission is read under the account budget lock. A positive PoolID
// couples the account member to the authoritative pool budget in the same tx.
// PoolLimit is the account's mirror, never a source of capacity.
type AccountAdmission struct {
	Limit     int
	PoolID    int64
	PoolLimit int
}

// AccountPoolDraining must be called under the account budget lock when
// authorizing an account member. Existing members may finish in their old pool.
func AccountPoolDraining(ctx context.Context, tx *sql.Tx, accountID, poolID int64) (bool, error) {
	var draining bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM regional_primary_slots WHERE kind='account' AND resource_id=$1 AND NOT released
 AND upstream_pool_id IS DISTINCT FROM NULLIF($2::bigint,0))`, accountID, poolID).Scan(&draining)
	return draining, err
}

const upstreamPoolBudget = "upstream_pool"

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
	rows, err := p.DB.QueryContext(ctx, `SELECT requested.id,COALESCE(b.primary_used,0)
 FROM unnest($1::bigint[]) AS requested(id)
 LEFT JOIN regional_slot_budgets b ON b.kind=$2 AND b.resource_id=requested.id`, pq.Array(ids), upstreamPoolBudget)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	counts := make(map[int64]int, len(ids))
	for rows.Next() {
		var id int64
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return nil, err
		}
		counts[id] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return counts, nil
}

func (p *Primary) reserveAccountPool(ctx context.Context, tx *sql.Tx, accountID int64, admission AccountAdmission) (bool, error) {
	// Account grants contain no pool member. Any outstanding independent
	// grants must drain before this account may use the new pool.
	var grants int
	if err := tx.QueryRowContext(ctx, `SELECT granted FROM regional_slot_budgets WHERE kind='account' AND resource_id=$1`, accountID).Scan(&grants); err != nil || grants != 0 {
		return false, err
	}
	if err := lockBudgetRow(ctx, tx, upstreamPoolBudget, admission.PoolID); err != nil {
		return false, err
	}
	// The pool lock can wait while the performance monitor pauses this
	// account under a compatible SHARE lock. Read fresh control state in
	// this transaction before charging either budget.
	current, err := p.AccountAdmission(ctx, tx, accountID)
	if err != nil || current != admission {
		return false, err
	}
	// The account mirror is not membership authority. Read the committed pool
	// document after locking its budget, without locking the document row:
	// upstream config writes take the document before child accounts. Future
	// management writes must coordinate with this budget before being enabled.
	var currentMember bool
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(
 config->'concurrency' = to_jsonb($2::integer)
 AND jsonb_typeof(config->'lines') = 'array'
 AND config->'lines' @> jsonb_build_array(jsonb_build_object('account_id',$3::bigint)), false)
 FROM upstream_pools WHERE id=$1`, admission.PoolID, admission.PoolLimit, accountID).Scan(&currentMember)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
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

func releaseAccountPool(ctx context.Context, tx *sql.Tx, poolID int64) error {
	if err := lockBudgetRow(ctx, tx, upstreamPoolBudget, poolID); err != nil {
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
