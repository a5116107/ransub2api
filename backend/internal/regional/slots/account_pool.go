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

func reserveAccountPool(ctx context.Context, tx *sql.Tx, accountID int64, admission AccountAdmission) (bool, error) {
	// Account grants contain no pool member. Any outstanding independent
	// grants must drain before this account may use the new pool.
	var grants int
	if err := tx.QueryRowContext(ctx, `SELECT granted FROM regional_slot_budgets WHERE kind='account' AND resource_id=$1`, accountID).Scan(&grants); err != nil || grants != 0 {
		return false, err
	}
	if err := lockBudgetRow(ctx, tx, upstreamPoolBudget, admission.PoolID); err != nil {
		return false, err
	}
	// This is a committed config read, not an account-to-pool document row
	// lock: upstream config writes take the document before child accounts.
	// Future management writes must also coordinate capacity changes with this
	// budget before pool management can be enabled.
	var sameLimit bool
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(config->'concurrency' = to_jsonb($2::integer),false)
 FROM upstream_pools WHERE id=$1`, admission.PoolID, admission.PoolLimit).Scan(&sameLimit)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || !sameLimit {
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
