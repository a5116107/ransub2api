package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
)

// Hold the binding stable through admission. A null or partial binding cannot
// authorize a slot from an independent account budget.
const poolBindingSQL = `COALESCE(extra ?| ARRAY['upstream_pool_id','upstream_pool_concurrency'], false)`

// Locking admission paths read the separate control rows in a fresh statement
// after locking the account. The lock need not serialize all pause writers.
const accountAdmissionPausedSQL = `(EXISTS (SELECT 1 FROM account_performance_monitors m WHERE m.account_id=$1 AND m.paused)
 OR EXISTS (SELECT 1 FROM ai_ops_controls c WHERE c.account_id=$1 AND c.ai_paused))`

const previousPoolMemberSQL = `EXISTS (SELECT 1 FROM regional_primary_slots
 WHERE kind='account' AND resource_id=$1 AND NOT released AND upstream_pool_id IS NOT NULL)`

const independentUnlimitedAccountSQL = `SELECT EXISTS (
 SELECT 1 FROM accounts WHERE id=$1 AND deleted_at IS NULL AND status='active' AND schedulable
 AND concurrency<=0 AND NOT ` + poolBindingSQL + ` AND NOT ` + accountAdmissionPausedSQL + ` AND NOT ` + previousPoolMemberSQL + `)`

var (
	errRegionalPoolBinding   = fmt.Errorf("account requires shared pool capacity: %w", slots.ErrUnavailable)
	errRegionalAccountPaused = fmt.Errorf("account is paused: %w", slots.ErrUnavailable)
)

const accountCapacitySQL = `SELECT concurrency, ` + poolBindingSQL + `,
 CASE WHEN jsonb_typeof(extra->'upstream_pool_id')='number' THEN extra->>'upstream_pool_id' END,
 CASE WHEN jsonb_typeof(extra->'upstream_pool_concurrency')='number' THEN extra->>'upstream_pool_concurrency' END
 FROM accounts WHERE id=$1 AND deleted_at IS NULL AND status='active' AND schedulable=true`

// Read the original numeric JSON tokens: the account projection may already
// have rounded a BIGINT pool ID or lost the distinction between 2 and 2.0.
func scanAccountCapacity(row *sql.Row) (slots.AccountAdmission, error) {
	var account slots.AccountAdmission
	var hasBinding bool
	var poolID, poolLimit sql.NullString
	if err := row.Scan(&account.Limit, &hasBinding, &poolID, &poolLimit); err != nil {
		return account, err
	}
	if hasBinding {
		id, idErr := strconv.ParseInt(poolID.String, 10, 64)
		limit, limitErr := strconv.ParseInt(poolLimit.String, 10, 32)
		// Match the official pool document's bound and require a real account
		// slot. Unlimited in-flight identities do not own any budget.
		if idErr != nil || limitErr != nil || id <= 0 || limit <= 0 || limit > 1_000_000 || account.Limit <= 0 {
			return account, errRegionalPoolBinding
		}
		account.PoolID, account.PoolLimit = id, int(limit)
	}
	return account, nil
}

func readRegionalAccountAdmission(ctx context.Context, tx *sql.Tx, id int64) (slots.AccountAdmission, error) {
	account, err := scanAccountCapacity(tx.QueryRowContext(ctx, accountCapacitySQL+` FOR SHARE`, id))
	if err != nil {
		return account, err
	}
	var paused bool
	if err := tx.QueryRowContext(ctx, `SELECT `+accountAdmissionPausedSQL, id).Scan(&paused); err != nil {
		return account, err
	}
	if paused {
		return account, errRegionalAccountPaused
	}
	return account, nil
}

func independentAccountLimit(ctx context.Context, tx *sql.Tx, id int64) (int, error) {
	account, err := readRegionalAccountAdmission(ctx, tx, id)
	if err != nil {
		return 0, err
	}
	// Regional grants and Live do not carry pool ownership. Stop new
	// independent admissions until any previous pool members drain.
	if account.PoolID != 0 {
		return 0, errRegionalPoolBinding
	}
	draining, err := slots.AccountPoolDraining(ctx, tx, id, 0)
	if err == nil && draining {
		err = errRegionalPoolBinding
	}
	return account.Limit, err
}

// NewRegionalSlotAuthority uses authoritative limits in the SAME transaction
// as global allocation. Region callers cannot choose or raise the total limit.
// The runtime must route primary acquisitions through this authority before
// enabling regional grants; a legacy Redis-only primary would overallocate.
func NewRegionalSlotAuthority(db *sql.DB) *slots.Primary {
	return &slots.Primary{DB: db, AccountAdmission: readRegionalAccountAdmission, Limit: func(ctx context.Context, tx *sql.Tx, r slots.Resource) (int, error) {
		var query string
		switch r.Kind {
		case "upstream_key":
			return slots.UpstreamLimit(ctx, tx, r)
		case "account":
			limit, err := independentAccountLimit(ctx, tx, r.ID)
			// Slot grants use zero to deny new capacity and renewals. Live
			// must keep the typed pause distinct from an unlimited account.
			if errors.Is(err, errRegionalAccountPaused) {
				return 0, nil
			}
			return limit, err
		case "user":
			query = `SELECT concurrency FROM users WHERE id=$1 AND deleted_at IS NULL AND status='active' FOR SHARE`
		case "api_key":
			query = `SELECT concurrency_limit FROM api_keys WHERE id=$1 AND deleted_at IS NULL AND status='active' AND (expires_at IS NULL OR expires_at>clock_timestamp()) FOR SHARE`
		default:
			return 0, errors.New("invalid slot resource kind")
		}
		var limit int
		err := tx.QueryRowContext(ctx, query, r.ID).Scan(&limit)
		return limit, err
	}}
}
