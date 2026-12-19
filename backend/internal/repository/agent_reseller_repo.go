package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *affiliateRepository) ListAgentProfiles(ctx context.Context, search string) ([]service.AgentProfile, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT u.id,u.email,u.username,COALESCE(a.is_agent,false),COALESCE(a.aff_code,'')
 FROM users u LEFT JOIN user_affiliates a ON a.user_id=u.id
 WHERE u.deleted_at IS NULL AND u.subsite_id IS NULL AND
 (($1='' AND a.is_agent) OR ($1<>'' AND (strpos(lower(u.email),lower($1))>0 OR strpos(lower(u.username),lower($1))>0)))
 ORDER BY u.id DESC LIMIT 100`, search)
	if err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	defer func() { _ = rows.Close() }()
	out := []service.AgentProfile{}
	for rows.Next() {
		var v service.AgentProfile
		if err := rows.Scan(&v.UserID, &v.Email, &v.Username, &v.IsAgent, &v.AffCode); err != nil {
			return nil, service.ErrServiceUnavailable.WithCause(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	return out, nil
}

func (r *affiliateRepository) SetAgentEnabled(ctx context.Context, id int64, on bool) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	defer func() { _ = tx.Rollback() }()
	var eligible bool
	err = tx.QueryRowContext(ctx, `SELECT status='active' AND subsite_id IS NULL FROM users WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&eligible)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrUserNotFound
	}
	if err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	if on {
		if !eligible {
			return service.ErrAgentRequired
		}
		if _, err = ensureUserAffiliateWithClient(ctx, tx, id); err != nil {
			return service.ErrServiceUnavailable.WithCause(err)
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE user_affiliates SET is_agent=$2,updated_at=now() WHERE user_id=$1`, id, on); err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	if err = tx.Commit(); err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	return nil
}

const activeAgentSQL = `SELECT a.user_id FROM user_affiliates a JOIN users u ON u.id=a.user_id
 WHERE a.user_id=$1 AND a.is_agent AND u.deleted_at IS NULL AND u.status='active' AND u.subsite_id IS NULL`

// Authorize self-service reads on the snapshot used to fetch the rows. Admins
// may still reconcile historical entries after revoking a grant.
func (r *affiliateRepository) agentRead(ctx context.Context, id int64, self bool) (*sql.Tx, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	if self {
		var agent int64
		if err := tx.QueryRowContext(ctx, activeAgentSQL, id).Scan(&agent); err != nil {
			_ = tx.Rollback()
			if errors.Is(err, sql.ErrNoRows) {
				return nil, service.ErrAgentRequired
			}
			return nil, service.ErrServiceUnavailable.WithCause(err)
		}
	}
	return tx, nil
}

func (r *affiliateRepository) ListAgentGroupRates(ctx context.Context, id int64, self bool) ([]service.AgentGroupRate, error) {
	tx, err := r.agentRead(ctx, id, self)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT g.id,g.name,r.purchase_multiplier::text,r.sell_multiplier::text,r.enabled
 FROM agent_group_rates r JOIN groups g ON g.id=r.group_id
 WHERE r.agent_user_id=$1 AND g.deleted_at IS NULL AND g.subscription_type='standard' ORDER BY g.name,g.id`, id)
	if err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	defer func() { _ = rows.Close() }()
	out := []service.AgentGroupRate{}
	for rows.Next() {
		var v service.AgentGroupRate
		if err := rows.Scan(&v.GroupID, &v.GroupName, &v.PurchaseMultiplier, &v.SellMultiplier, &v.Enabled); err != nil {
			return nil, service.ErrServiceUnavailable.WithCause(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	return out, nil
}

const eligibleAgentGroup = `WITH eligible AS (` + activeAgentSQL + ` FOR SHARE OF u,a), target AS (
 SELECT eligible.user_id,g.id FROM eligible CROSS JOIN groups g WHERE g.id=$2 AND g.deleted_at IS NULL AND g.subscription_type='standard' FOR SHARE OF g
 ) `

func agentRateAffected(res sql.Result, err error) error {
	if err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	if n != 1 {
		return service.ErrAgentPriceConflict
	}
	return nil
}

func (r *affiliateRepository) SetAgentPurchaseMultiplier(ctx context.Context, id, group int64, n json.Number) error {
	return agentRateAffected(r.db.ExecContext(ctx, eligibleAgentGroup+`INSERT INTO agent_group_rates(agent_user_id,group_id,purchase_multiplier,sell_multiplier)
 SELECT user_id,id,$3::numeric,$3::numeric FROM target
 ON CONFLICT(agent_user_id,group_id) DO UPDATE SET purchase_multiplier=excluded.purchase_multiplier,updated_at=now()
 WHERE agent_group_rates.sell_multiplier>=excluded.purchase_multiplier`, id, group, n.String()))
}

func (r *affiliateRepository) SetAgentGroupEnabled(ctx context.Context, id, group int64, on bool) error {
	return agentRateAffected(r.db.ExecContext(ctx, eligibleAgentGroup+`UPDATE agent_group_rates r SET enabled=$3,updated_at=now() FROM target t
 WHERE r.agent_user_id=t.user_id AND r.group_id=t.id`, id, group, on))
}

func (r *affiliateRepository) SetAgentSellMultiplier(ctx context.Context, id, group int64, n json.Number) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	defer func() { _ = tx.Rollback() }()
	var enabled bool
	err = tx.QueryRowContext(ctx, `SELECT value='true' FROM settings WHERE key='agent_reseller_enabled' FOR SHARE`).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !enabled) {
		return service.ErrAgentDisabled
	}
	if err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	if err := agentRateAffected(tx.ExecContext(ctx, eligibleAgentGroup+`UPDATE agent_group_rates r SET sell_multiplier=$3,updated_at=now() FROM target t
 WHERE r.agent_user_id=t.user_id AND r.group_id=t.id AND r.enabled AND r.purchase_multiplier<=$3`, id, group, n.String())); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	return nil
}
