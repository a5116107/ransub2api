package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func lockAgentLedger(ctx context.Context, tx *sql.Tx, id int64) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('agent-settlement:'||$1::text,0))`, id); err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	return nil
}

func (r *affiliateRepository) SettleAgentLedger(ctx context.Context, id, actor int64, p service.SettlementPeriod) (*service.AgentSettlementBatch, error) {
	if id <= 0 || actor <= 0 {
		return nil, service.ErrAgentRequired
	}
	if err := p.Normalize(); err != nil {
		return nil, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	defer func() { _ = tx.Rollback() }()
	return settleLedger(ctx, tx, id, nil, actor, p)
}

// A nil site selects ordinary commissions only, never all sites.
func settleLedger(ctx context.Context, tx *sql.Tx, id int64, site *int64, actor int64, p service.SettlementPeriod) (*service.AgentSettlementBatch, error) {
	if err := lockAgentLedger(ctx, tx, id); err != nil {
		return nil, err
	}
	b := service.AgentSettlementBatch{AgentUserID: id, PeriodStart: p.Start, PeriodEnd: p.End}
	var matches bool
	err := tx.QueryRowContext(ctx, `SELECT id,amount::text,entry_count,
        subsite_id IS NOT DISTINCT FROM $2 AND agent_user_id=$3 AND period_start=$4 AND period_end=$5
        FROM agent_settlement_batches WHERE operation_id=$1`, p.OperationID, site, b.AgentUserID, p.Start, p.End).Scan(&b.ID, &b.Amount, &b.EntryCount, &matches)
	if err == nil {
		if !matches {
			return nil, service.ErrAgentSettlementConflict
		}
		b.Replayed = true
		return &b, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	// Lock and sum the same bounded set. A concurrent insert stays pending even
	// when its timestamp falls inside the selected window.
	var changed int
	err = tx.QueryRowContext(ctx, `WITH entries AS MATERIALIZED (
        SELECT id,commission_amount FROM agent_usage_settlements
        WHERE agent_user_id=$1 AND subsite_id IS NOT DISTINCT FROM $2 AND settlement_status='pending'
          AND created_at >= $3 AND created_at < $4
        ORDER BY created_at,id LIMIT 50001 FOR UPDATE
    ), totals AS (
        SELECT count(*) AS n,sum(commission_amount) AS amount FROM entries
    ), batch AS (
        INSERT INTO agent_settlement_batches(agent_user_id,subsite_id,period_start,period_end,operation_id,actor_user_id,entry_count,amount)
        SELECT $1,$2,$3,$4,$5,$6,n,amount FROM totals WHERE n BETWEEN 1 AND 50000
        ON CONFLICT(operation_id) DO NOTHING RETURNING id,amount
    ), marked AS (
        UPDATE agent_usage_settlements s SET settlement_status='settled',settled_at=now(),settlement_batch_id=b.id
        FROM entries e CROSS JOIN batch b WHERE s.id=e.id RETURNING s.id
    )
    SELECT t.n,COALESCE(b.id,0),COALESCE(b.amount::text,'0'),(SELECT count(*) FROM marked)
    FROM totals t LEFT JOIN batch b ON true`, b.AgentUserID, site, p.Start, p.End, p.OperationID, actor).Scan(&b.EntryCount, &b.ID, &b.Amount, &changed)
	if err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	switch {
	case b.EntryCount == 0:
		return nil, service.ErrAgentNoPending
	case b.EntryCount > 50000:
		return nil, service.ErrAgentTooLarge
	case b.ID == 0:
		return nil, service.ErrAgentSettlementConflict
	case changed != b.EntryCount:
		return nil, service.ErrServiceUnavailable
	}
	if err = tx.Commit(); err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	return &b, nil
}

func (r *affiliateRepository) ReverseAgentUsage(ctx context.Context, id, entry int64, op string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockAgentLedger(ctx, tx, id); err != nil {
		return err
	}
	var match bool
	err = tx.QueryRowContext(ctx, `SELECT agent_user_id=$1 AND subsite_id IS NULL AND kind='refund' AND original_id IS NOT DISTINCT FROM $2 FROM agent_usage_settlements WHERE operation_id=$3`, id, entry, op).Scan(&match)
	if err == nil {
		if !match {
			return service.ErrAgentReversalConflict
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO agent_usage_settlements(request_id,api_key_id,user_id,agent_user_id,group_id,
 actual_cost,purchase_multiplier,sell_multiplier,base_cost,purchase_amount,commission_amount,kind,original_id,operation_id)
 SELECT request_id,api_key_id,user_id,agent_user_id,group_id,-actual_cost,purchase_multiplier,sell_multiplier,
 -base_cost,-purchase_amount,-commission_amount,'refund',id,$3 FROM agent_usage_settlements
 WHERE agent_user_id=$1 AND id=$2 AND subsite_id IS NULL AND kind='accrual' ON CONFLICT DO NOTHING`, id, entry, op)
	if err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	if n, err := result.RowsAffected(); err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	} else if n != 1 {
		return service.ErrAgentReversalConflict
	}
	if err := tx.Commit(); err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	return nil
}

func (r *affiliateRepository) AgentLedgerTotals(ctx context.Context, id int64, self bool) (*service.AgentLedgerTotals, error) {
	tx, err := r.agentRead(ctx, id, self)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	return ledgerTotals(ctx, tx, id, nil)
}

func (r *affiliateRepository) ListAgentSettlements(ctx context.Context, id int64, self bool, limit int, f service.AgentLedgerFilter) ([]service.AgentUsageSettlement, error) {
	tx, err := r.agentRead(ctx, id, self)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	return ledgerEntries(ctx, tx, id, nil, limit, f)
}

func ledgerTotals(ctx context.Context, tx *sql.Tx, id int64, site *int64) (*service.AgentLedgerTotals, error) {
	var v service.AgentLedgerTotals
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(sum(commission_amount),0)::text,
 COALESCE(sum(commission_amount) FILTER (WHERE settlement_status='pending'),0)::text,
 COALESCE(sum(commission_amount) FILTER (WHERE settlement_status='settled'),0)::text
 FROM agent_usage_settlements WHERE agent_user_id=$1 AND subsite_id IS NOT DISTINCT FROM $2`, id, site).Scan(&v.Commission, &v.Pending, &v.Settled)
	if err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	return &v, nil
}

func ledgerEntries(ctx context.Context, tx *sql.Tx, id int64, site *int64, limit int, f service.AgentLedgerFilter) ([]service.AgentUsageSettlement, error) {
	rows, err := tx.QueryContext(ctx, `SELECT s.id,s.request_id,s.user_id,s.group_id,s.actual_cost::text,s.purchase_multiplier::text,s.sell_multiplier::text,
 s.purchase_amount::text,s.commission_amount::text,s.kind,s.settlement_status,s.created_at,s.settled_at,s.original_id,s.settlement_batch_id,
 COALESCE(u.email,''),COALESCE(g.name,'') FROM agent_usage_settlements s
 LEFT JOIN users u ON s.subsite_id IS NULL AND u.id=s.user_id AND u.deleted_at IS NULL AND u.subsite_id IS NULL
 LEFT JOIN groups g ON s.subsite_id IS NULL AND g.id=s.group_id
 WHERE s.agent_user_id=$1 AND s.subsite_id IS NOT DISTINCT FROM $2
 AND ($3::bigint=0 OR s.id<$3) AND ($4::bigint=0 OR s.user_id=$4) AND ($5::bigint=0 OR s.group_id=$5)
 AND ($6::timestamptz IS NULL OR s.created_at>=$6) AND ($7::timestamptz IS NULL OR s.created_at<$7)
 ORDER BY s.id DESC LIMIT $8`, id, site, f.BeforeID, f.UserID, f.GroupID, f.StartAt, f.EndAt, limit)
	if err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	defer func() { _ = rows.Close() }()
	out := []service.AgentUsageSettlement{}
	for rows.Next() {
		var v service.AgentUsageSettlement
		if err := rows.Scan(&v.ID, &v.RequestID, &v.UserID, &v.GroupID, &v.ActualCost, &v.PurchaseMultiplier, &v.SellMultiplier, &v.PurchaseAmount, &v.CommissionAmount, &v.Kind, &v.Status, &v.CreatedAt, &v.SettledAt, &v.OriginalID, &v.SettlementBatchID, &v.UserEmail, &v.GroupName); err != nil {
			return nil, service.ErrServiceUnavailable.WithCause(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	return out, nil
}
