package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type subsiteRepository struct {
	db    *sql.DB
	cache service.BillingCache
}

func NewSubsiteRepository(db *sql.DB, cache service.BillingCache) service.SubsiteRepository {
	return &subsiteRepository{db: db, cache: cache}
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
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	defer func() { _ = tx.Rollback() }()
	var refundOwner int64
	if status == "closed" {
		// Match owner operations' user -> site lock order, then recheck the
		// decision under the site lock. Never credit a different wallet.
		var owner int64
		var walletAvailable bool
		err = tx.QueryRowContext(ctx, `SELECT u.id,u.deleted_at IS NULL AND u.subsite_id IS NULL FROM users u JOIN subsites s ON s.owner_user_id=u.id
			WHERE s.id=$1 AND s.status<>'closed' FOR NO KEY UPDATE OF u`, id).Scan(&owner, &walletAvailable)
		if err != nil {
			return subsiteError(err)
		}
		var refund, valid bool
		err = tx.QueryRowContext(ctx, `SELECT status='pending' AND opening_fee_status='charged',
			opening_fee_amount>0 AND opening_fee_amount<=100000 AND opening_fee_charged_at IS NOT NULL AND opening_fee_refunded_at IS NULL
			FROM subsites WHERE id=$1 AND owner_user_id=$2 AND status<>'closed' FOR UPDATE`, id, owner).Scan(&refund, &valid)
		if err != nil {
			return subsiteError(err)
		}
		if refund {
			if !valid {
				return service.ErrSubsiteOpeningFeeSnapshotInvalid
			}
			if !walletAvailable {
				return service.ErrSubsiteOpeningFeeWalletUnavailable
			}
			// Add the original NUMERIC snapshot in PostgreSQL, not the live fee.
			if err := subsiteAffected(tx.ExecContext(ctx, `UPDATE users u SET balance=u.balance+s.opening_fee_amount,updated_at=now()
				FROM subsites s WHERE s.id=$1 AND u.id=$2`, id, owner)); err != nil {
				return err
			}
			if err := subsiteAffected(tx.ExecContext(ctx, `UPDATE subsites SET opening_fee_status='refunded',opening_fee_refunded_at=now() WHERE id=$1`, id)); err != nil {
				return err
			}
			refundOwner = owner
		}
	}
	if err := subsiteAffected(tx.ExecContext(ctx, `UPDATE subsites SET status=$2,updated_at=now()
        WHERE id=$1 AND status<>'closed' AND NOT ($2='suspended' AND status='pending' AND opening_fee_status='charged')`, id, status)); err != nil {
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
	if refundOwner != 0 {
		invalidateWalletBalance(r.cache, refundOwner)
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
	var owner int64
	err = tx.QueryRowContext(ctx, `SELECT owner_user_id FROM subsites WHERE id=$1 FOR SHARE`, id).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrSubsiteForbidden
	}
	if err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	return settleLedger(ctx, tx, owner, &id, actor, p)
}
