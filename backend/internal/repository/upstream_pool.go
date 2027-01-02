package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// UpdateUpstreamPoolSettings edits the official document without re-encoding
// its lines, observations or precise quotes. It cannot change membership.
func (r *accountRepository) UpdateUpstreamPoolSettings(ctx context.Context, db *sql.DB, id int64, in service.PoolSettings) (service.PoolSettings, error) {
	var out service.PoolSettings
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	var raw []byte
	var name string
	var current struct {
		Concurrency int `json:"concurrency"`
		Lines       []struct {
			AccountID int64 `json:"account_id"`
		} `json:"lines"`
	}
	// The document lock serializes management writers. Admission reads the
	// committed document without locking it, after the account and pool locks.
	err = tx.QueryRowContext(ctx, `SELECT name,revision,config FROM upstream_pools WHERE id=$1 FOR UPDATE`, id).Scan(&name, &out.Revision, &raw)
	if err != nil {
		return service.PoolSettings{}, translatePersistenceError(err, service.ErrUpstreamPoolNotFound, nil)
	}
	if out.Revision != in.Revision || json.Unmarshal(raw, &current) != nil || current.Lines == nil || len(current.Lines) > 100 || current.Concurrency < 1 || current.Concurrency > 1_000_000 {
		return service.PoolSettings{}, service.ErrUpstreamPoolConflict
	}
	if name == in.Name && current.Concurrency == in.Concurrency {
		return in, nil
	}

	var members []int64
	if current.Concurrency != in.Concurrency {
		members = make([]int64, 0, len(current.Lines))
		for _, line := range current.Lines {
			members = append(members, line.AccountID)
		}
		slices.Sort(members)
		for i, accountID := range members {
			if accountID <= 0 || i > 0 && accountID == members[i-1] {
				return service.PoolSettings{}, service.ErrUpstreamPoolConflict
			}
			if err := slots.LockAccountCapacity(ctx, tx, accountID); err != nil {
				return service.PoolSettings{}, err
			}
		}
		for _, accountID := range members {
			var valid bool
			err := tx.QueryRowContext(ctx, `SELECT COALESCE(extra->'upstream_pool_id'=to_jsonb($2::bigint)
 AND extra->>'upstream_pool_id'=$2::bigint::text AND extra->'upstream_pool_concurrency'=to_jsonb($3::integer)
 AND extra->>'upstream_pool_concurrency'=$3::integer::text, false)
 FROM accounts WHERE id=$1 AND deleted_at IS NULL AND concurrency>0 FOR UPDATE`, accountID, id, current.Concurrency).Scan(&valid)
			if errors.Is(err, sql.ErrNoRows) || err == nil && !valid {
				return service.PoolSettings{}, service.ErrUpstreamPoolConflict
			}
			if err != nil {
				return service.PoolSettings{}, err
			}
		}
		if err := slots.LockPoolCapacity(ctx, tx, id); err != nil {
			return service.PoolSettings{}, err
		}
		// Include seats still draining from lines no longer in the document.
		var orphan bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts
 WHERE deleted_at IS NULL AND extra ? 'upstream_pool_id' AND extra->>'upstream_pool_id'=$1::bigint::text
 AND NOT(id=ANY($2::bigint[])))`, id, pq.Array(members)).Scan(&orphan)
		if err != nil {
			return service.PoolSettings{}, err
		}
		if orphan {
			return service.PoolSettings{}, service.ErrUpstreamPoolConflict
		}
		used, err := slots.PoolCapacityUsed(ctx, tx, id)
		if err != nil {
			return service.PoolSettings{}, err
		}
		if in.Concurrency < current.Concurrency && used > in.Concurrency {
			return service.PoolSettings{}, service.ErrUpstreamPoolBusy
		}
		for _, accountID := range members {
			if _, err := tx.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(extra,'{upstream_pool_concurrency}',to_jsonb($2::integer)),updated_at=NOW() WHERE id=$1`, accountID, in.Concurrency); err != nil {
				return service.PoolSettings{}, err
			}
		}
		if len(members) > 0 {
			if err := enqueuePoolSnapshotRefresh(ctx, tx, members); err != nil {
				return service.PoolSettings{}, err
			}
		}
	}
	out = in
	err = tx.QueryRowContext(ctx, `UPDATE upstream_pools SET name=$2,
 config=jsonb_set(jsonb_set(config,'{name}',to_jsonb($2::text)),'{concurrency}',to_jsonb($3::integer)),
 revision=revision+1,updated_at=NOW() WHERE id=$1 RETURNING revision`, id, in.Name, in.Concurrency).Scan(&out.Revision)
	if err != nil {
		return service.PoolSettings{}, translatePersistenceError(err, nil, service.ErrUpstreamPoolNameExists)
	}
	if err := tx.Commit(); err != nil {
		return service.PoolSettings{}, err
	}
	return out, nil
}
