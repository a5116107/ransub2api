package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/shopspring/decimal"
)

func subsiteError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, sql.ErrNoRows):
		return service.ErrSubsiteForbidden
	case isUniqueConstraintViolation(err):
		return service.ErrSubsiteConflict
	default:
		return service.ErrServiceUnavailable.WithCause(err)
	}
}

// Keep authorization and data in one snapshot. Mutations instead wait for
// concurrent switch, membership and site changes and inspect the locked rows.
func (r *subsiteRepository) beginOwner(ctx context.Context, owner int64, write bool) (*sql.Tx, error) {
	opts := &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}
	lock := ""
	if write {
		opts = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
		lock = " FOR SHARE"
	}
	tx, err := r.db.BeginTx(ctx, opts)
	if err != nil {
		return nil, subsiteError(err)
	}
	var enabled bool
	err = tx.QueryRowContext(ctx, `SELECT value='true' FROM settings WHERE key='subsites_enabled'`+lock).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !enabled) {
		_ = tx.Rollback()
		return nil, service.ErrSubsiteDisabled
	}
	if err == nil {
		err = tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id=$1 AND subsite_id IS NULL AND status='active' AND deleted_at IS NULL`+lock, owner).Scan(&owner)
	}
	if err != nil {
		_ = tx.Rollback()
		return nil, subsiteError(err)
	}
	return tx, nil
}

func (r *subsiteRepository) ownedSite(ctx context.Context, owner, id int64, write bool) (*sql.Tx, *service.Subsite, error) {
	tx, err := r.beginOwner(ctx, owner, write)
	if err != nil {
		return nil, nil, err
	}
	q := `SELECT ` + subsiteColumns + ` FROM subsites WHERE id=$1 AND owner_user_id=$2`
	if write {
		q += ` AND status<>'closed' FOR UPDATE`
	}
	site, err := scanSubsite(tx.QueryRowContext(ctx, q, id, owner))
	if err != nil {
		_ = tx.Rollback()
		return nil, nil, err
	}
	return tx, site, nil
}

func (r *subsiteRepository) ListOwned(ctx context.Context, owner int64) ([]service.Subsite, error) {
	tx, err := r.beginOwner(ctx, owner, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	return listSubsites(ctx, tx, &owner)
}

func (r *subsiteRepository) GetOwned(ctx context.Context, owner, id int64) (*service.Subsite, error) {
	tx, site, err := r.ownedSite(ctx, owner, id, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	return site, nil
}

func subsiteOpeningFee(ctx context.Context, tx *sql.Tx, lock bool) (decimal.Decimal, error) {
	query := `SELECT value FROM settings WHERE key='subsite_opening_fee'`
	if lock {
		query += ` FOR SHARE`
	}
	var raw string
	if err := tx.QueryRowContext(ctx, query).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return decimal.Zero, service.ErrSubsiteOpeningFeeUnavailable
		}
		return decimal.Zero, subsiteError(err)
	}
	raw = strings.Trim(raw, " ")
	if raw == "" { // Existing installations accepted a blank zero setting.
		return decimal.Zero, nil
	}
	fee, ok := service.ParseSubsiteOpeningFee(raw)
	if !ok {
		return decimal.Zero, service.ErrSubsiteOpeningFeeUnavailable
	}
	return fee, nil
}

func (r *subsiteRepository) OpeningConfig(ctx context.Context, owner int64) (service.SubsiteOpeningConfig, error) {
	tx, err := r.beginOwner(ctx, owner, false)
	if err != nil {
		return service.SubsiteOpeningConfig{}, err
	}
	defer func() { _ = tx.Rollback() }()
	fee, err := subsiteOpeningFee(ctx, tx, false)
	if err != nil {
		return service.SubsiteOpeningConfig{}, err
	}
	return service.SubsiteOpeningConfig{OpeningFee: fee.StringFixed(2)}, nil
}

func (r *subsiteRepository) Create(ctx context.Context, owner int64, name string, expectedFee json.Number) (*service.Subsite, error) {
	confirmed := decimal.Zero
	if expectedFee != "" {
		var ok bool
		confirmed, ok = service.ParseSubsiteOpeningFee(expectedFee.String())
		if !ok {
			return nil, service.ErrSubsiteInvalid
		}
	}
	input := service.Subsite{SiteName: name}
	if err := input.NormalizeBrand(); err != nil {
		return nil, err
	}
	tx, err := r.beginOwner(ctx, owner, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	fee, err := subsiteOpeningFee(ctx, tx, true)
	if err != nil {
		return nil, err
	}
	if !fee.Equal(confirmed) {
		if expectedFee == "" {
			return nil, service.ErrSubsiteConflict
		}
		return nil, service.ErrSubsiteOpeningFeeChanged
	}
	// The existing name-only form never initiates a paid application.
	if !fee.IsZero() {
		return nil, service.ErrSubsitePaidOpeningUnavailable
	}
	site, err := scanSubsite(tx.QueryRowContext(ctx, `INSERT INTO subsites(owner_user_id,site_name) VALUES($1,$2) RETURNING `+subsiteColumns, owner, input.SiteName))
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, subsiteError(err)
	}
	return site, nil
}

func (r *subsiteRepository) UpdateBrand(ctx context.Context, owner, id int64, s service.Subsite) error {
	if err := s.NormalizeBrand(); err != nil {
		return err
	}
	tx, _, err := r.ownedSite(ctx, owner, id, true)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = subsiteAffected(tx.ExecContext(ctx, `UPDATE subsites SET site_name=$2,site_subtitle=$3,logo_url=$4,contact_url=$5,footer_text=$6,updated_at=now() WHERE id=$1`, id, s.SiteName, s.SiteSubtitle, s.LogoURL, s.ContactURL, s.FooterText)); err != nil {
		return err
	}
	return subsiteError(tx.Commit())
}

func (r *subsiteRepository) OwnedGroups(ctx context.Context, owner, id int64) ([]service.SubsiteGroup, error) {
	tx, _, err := r.ownedSite(ctx, owner, id, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	return subsiteGroups(ctx, tx, id)
}

func (r *subsiteRepository) SetOwnedGroup(ctx context.Context, owner, id int64, g service.SubsiteGroup) error {
	if err := g.Normalize(); err != nil {
		return err
	}
	tx, site, err := r.ownedSite(ctx, owner, id, true)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if site.Status != "active" {
		return service.ErrSubsiteForbidden
	}
	// Owner pricing never inserts a grant or writes the administrator's price.
	var current bool
	err = tx.QueryRowContext(ctx, `SELECT sg.purchase_multiplier=$3::numeric FROM subsite_groups sg
        JOIN groups g ON g.id=sg.group_id AND g.deleted_at IS NULL AND g.subscription_type='standard'
        WHERE sg.subsite_id=$1 AND sg.group_id=$2 FOR SHARE OF g FOR UPDATE OF sg`, id, g.GroupID, g.PurchaseMultiplier.String()).Scan(&current)
	if err != nil {
		return subsiteError(err)
	}
	if !current {
		return service.ErrSubsiteConflict
	}
	if err = subsiteAffected(tx.ExecContext(ctx, `UPDATE subsite_groups SET enabled=$3,display_name=$4,sell_multiplier=$5,updated_at=now()
        WHERE subsite_id=$1 AND group_id=$2`, id, g.GroupID, g.Enabled, g.DisplayName, g.SellMultiplier.String())); err != nil {
		return err
	}
	return subsiteError(tx.Commit())
}

func (r *subsiteRepository) Customers(ctx context.Context, owner, id int64, limit, offset int) ([]service.SubsiteCustomer, error) {
	if limit < 1 || limit > 100 || offset < 0 {
		return nil, service.ErrSubsiteInvalid
	}
	tx, _, err := r.ownedSite(ctx, owner, id, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT id,username,email,status,balance::text,created_at FROM users
        WHERE subsite_id=$1 AND deleted_at IS NULL ORDER BY id DESC LIMIT $2 OFFSET $3`, id, limit, offset)
	if err != nil {
		return nil, subsiteError(err)
	}
	defer func() { _ = rows.Close() }()
	out := []service.SubsiteCustomer{}
	for rows.Next() {
		var u service.SubsiteCustomer
		if err := rows.Scan(&u.ID, &u.Username, &u.Email, &u.Status, &u.Balance, &u.CreatedAt); err != nil {
			return nil, subsiteError(err)
		}
		out = append(out, u)
	}
	return out, subsiteError(rows.Err())
}

func (r *subsiteRepository) Ledger(ctx context.Context, owner, id int64) (*service.SubsiteLedger, error) {
	tx, _, err := r.ownedSite(ctx, owner, id, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	totals, err := ledgerTotals(ctx, tx, owner, &id)
	if err != nil {
		return nil, err
	}
	entries, err := ledgerEntries(ctx, tx, owner, &id, 200, service.AgentLedgerFilter{})
	if err != nil {
		return nil, err
	}
	return &service.SubsiteLedger{Totals: *totals, Entries: entries}, nil
}
