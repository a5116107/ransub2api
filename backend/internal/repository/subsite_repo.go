package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type subsiteRepository struct{ db *sql.DB }

func NewSubsiteRepository(db *sql.DB) service.SubsiteRepository {
	return &subsiteRepository{db: db}
}

const subsiteColumns = `id,owner_user_id,status,site_name,site_subtitle,logo_url,contact_url,footer_text,created_at`

func scanSubsite(row rowScanner) (*service.Subsite, error) {
	var s service.Subsite
	if err := row.Scan(&s.ID, &s.OwnerUserID, &s.Status, &s.SiteName, &s.SiteSubtitle, &s.LogoURL, &s.ContactURL, &s.FooterText, &s.CreatedAt); err != nil {
		return nil, subsiteError(err)
	}
	return &s, nil
}

func (r *subsiteRepository) List(ctx context.Context) ([]service.Subsite, error) {
	return listSubsites(ctx, r.db, nil)
}

func listSubsites(ctx context.Context, q sqlQueryer, owner *int64) ([]service.Subsite, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+subsiteColumns+` FROM subsites
        WHERE $1::bigint IS NULL OR owner_user_id=$1 ORDER BY id DESC LIMIT 200`, owner)
	if err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	defer func() { _ = rows.Close() }()
	sites := []service.Subsite{}
	for rows.Next() {
		site, err := scanSubsite(rows)
		if err != nil {
			return nil, err
		}
		sites = append(sites, *site)
	}
	if err := rows.Err(); err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	return sites, nil
}

func subsiteAffected(res sql.Result, err error) error {
	if err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	if n != 1 {
		return service.ErrSubsiteForbidden
	}
	return nil
}

func (r *subsiteRepository) SetStatus(ctx context.Context, id int64, status string) error {
	switch status {
	case "active", "suspended", "closed":
	default:
		return service.ErrSubsiteInvalid
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := subsiteAffected(tx.ExecContext(ctx, `UPDATE subsites SET status=$2,updated_at=now()
        WHERE id=$1 AND status<>'closed'`, id, status)); err != nil {
		return err
	}
	if status == "active" {
		if _, err := tx.ExecContext(ctx, `UPDATE subsite_domains SET status='active'
            WHERE subsite_id=$1 AND status='verified'`, id); err != nil {
			return service.ErrServiceUnavailable.WithCause(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	return nil
}

func (r *subsiteRepository) Groups(ctx context.Context, id int64) ([]service.SubsiteGroup, error) {
	return subsiteGroups(ctx, r.db, id)
}

func subsiteGroups(ctx context.Context, q sqlQueryer, id int64) ([]service.SubsiteGroup, error) {
	rows, err := q.QueryContext(ctx, `SELECT g.id,g.name,sg.enabled,sg.display_name,sg.purchase_multiplier::text,sg.sell_multiplier::text
        FROM subsite_groups sg JOIN groups g ON g.id=sg.group_id AND g.deleted_at IS NULL
        WHERE sg.subsite_id=$1 ORDER BY g.id`, id)
	if err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	defer func() { _ = rows.Close() }()
	groups := []service.SubsiteGroup{}
	for rows.Next() {
		var g service.SubsiteGroup
		if err := rows.Scan(&g.GroupID, &g.GroupName, &g.Enabled, &g.DisplayName, &g.PurchaseMultiplier, &g.SellMultiplier); err != nil {
			return nil, service.ErrServiceUnavailable.WithCause(err)
		}
		groups = append(groups, g)
	}
	if err := rows.Err(); err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	return groups, nil
}

func (r *subsiteRepository) SetGroup(ctx context.Context, id int64, g service.SubsiteGroup) error {
	if err := g.Normalize(); err != nil {
		return err
	}
	// Serialize pricing against site closure and group deletion or conversion.
	return subsiteAffected(r.db.ExecContext(ctx, `WITH eligible AS (
        SELECT s.id AS site_id,g.id AS group_id FROM subsites s CROSS JOIN groups g
        WHERE s.id=$1 AND s.status<>'closed' AND g.id=$2 AND g.deleted_at IS NULL
          AND g.subscription_type='standard' FOR SHARE OF s,g
    )
    INSERT INTO subsite_groups(subsite_id,group_id,enabled,display_name,purchase_multiplier,sell_multiplier)
    SELECT site_id,group_id,$3,$4,$5,$6 FROM eligible
    ON CONFLICT(subsite_id,group_id) DO UPDATE SET enabled=excluded.enabled,
        display_name=excluded.display_name,purchase_multiplier=excluded.purchase_multiplier,
        sell_multiplier=excluded.sell_multiplier,updated_at=now()`, id, g.GroupID, g.Enabled, g.DisplayName, g.PurchaseMultiplier.String(), g.SellMultiplier.String()))
}

// Settle records commission paid for this site only. It never moves wallet funds.
func (r *subsiteRepository) Settle(ctx context.Context, id, actor int64, p service.SettlementPeriod) (*service.AgentSettlementBatch, error) {
	if id <= 0 || actor <= 0 {
		return nil, service.ErrSubsiteForbidden
	}
	if err := p.Normalize(); err != nil {
		return nil, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	defer func() { _ = tx.Rollback() }()
	b := service.AgentSettlementBatch{PeriodStart: p.Start, PeriodEnd: p.End}
	err = tx.QueryRowContext(ctx, `SELECT owner_user_id FROM subsites WHERE id=$1 FOR SHARE`, id).Scan(&b.AgentUserID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrSubsiteForbidden
	}
	if err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	// Use the upstream owner lock so reversals and overlapping periods serialize.
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('agent-settlement:'||$1::text,0))`, b.AgentUserID); err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	var matches bool
	err = tx.QueryRowContext(ctx, `SELECT id,amount::text,entry_count,
        subsite_id IS NOT DISTINCT FROM $2 AND agent_user_id=$3 AND period_start=$4 AND period_end=$5
        FROM agent_settlement_batches WHERE operation_id=$1`, p.OperationID, id, b.AgentUserID, p.Start, p.End).Scan(&b.ID, &b.Amount, &b.EntryCount, &matches)
	if err == nil {
		if !matches {
			return nil, service.ErrSubsiteSettlementConflict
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
        WHERE agent_user_id=$1 AND subsite_id=$2 AND settlement_status='pending'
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
    FROM totals t LEFT JOIN batch b ON true`, b.AgentUserID, id, p.Start, p.End, p.OperationID, actor).Scan(&b.EntryCount, &b.ID, &b.Amount, &changed)
	if err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	switch {
	case b.EntryCount == 0:
		return nil, service.ErrSubsiteNoPending
	case b.EntryCount > 50000:
		return nil, service.ErrSubsiteTooLarge
	case b.ID == 0:
		return nil, service.ErrSubsiteSettlementConflict
	case changed != b.EntryCount:
		return nil, service.ErrServiceUnavailable
	}
	if err = tx.Commit(); err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	return &b, nil
}
