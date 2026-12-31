package repository

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *subsiteRepository) Domains(ctx context.Context, owner, id int64) ([]service.SubsiteDomain, error) {
	tx, _, err := r.ownedSite(ctx, owner, id, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT id,domain,status,domain_kind FROM subsite_domains WHERE subsite_id=$1 ORDER BY id`, id)
	if err != nil {
		return nil, subsiteError(err)
	}
	defer func() { _ = rows.Close() }()
	out := []service.SubsiteDomain{}
	for rows.Next() {
		d := service.SubsiteDomain{SubsiteID: id}
		if err = rows.Scan(&d.ID, &d.Domain, &d.Status, &d.Kind); err != nil {
			return nil, subsiteError(err)
		}
		out = append(out, d)
	}
	return out, subsiteError(rows.Err())
}

func (r *subsiteRepository) AddDomain(ctx context.Context, owner, id int64, raw string) (*service.SubsiteDomain, error) {
	tx, _, err := r.ownedSite(ctx, owner, id, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var count int
	err = tx.QueryRowContext(ctx, `SELECT count(*) FROM subsite_domains WHERE subsite_id=$1`, id).Scan(&count)
	if err != nil {
		return nil, subsiteError(err)
	}
	if count >= 10 {
		return nil, service.ErrSubsiteInvalid
	}
	domain, err := customSubsiteDomain(ctx, tx, raw)
	if err != nil {
		return nil, err
	}
	d, err := insertSubsiteDomain(ctx, tx, id, domain, false)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, subsiteError(err)
	}
	return d, nil
}

// Read in key order, after the subsite switch lock. A quote already has a
// repeatable-read snapshot; an application locks the same rows before writing.
func subsitePlatformSettings(ctx context.Context, tx *sql.Tx, lock bool) (map[string]string, error) {
	q := `SELECT key,value FROM settings WHERE key IN ('api_base_url','frontend_url',
  'subsite_platform_domain_suffixes','subsite_platform_prefix_min_length','subsite_platform_reserved_prefixes') ORDER BY key`
	if lock {
		q += ` FOR SHARE`
	}
	rows, err := tx.QueryContext(ctx, q)
	if err != nil {
		return nil, subsiteError(err)
	}
	defer func() { _ = rows.Close() }()
	values := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, subsiteError(err)
		}
		values[key] = value
	}
	return values, subsiteError(rows.Err())
}

func checkPrimarySubsiteHosts(domain string, values map[string]string, reservedHosts ...string) error {
	for _, host := range reservedHosts {
		if domain == host {
			return service.ErrSubsiteInvalid
		}
	}
	for _, base := range []string{values["api_base_url"], values["frontend_url"]} {
		if base == "" {
			continue
		}
		u, err := url.Parse(strings.TrimSpace(base))
		if err != nil {
			return service.ErrSubsiteInvalid
		}
		host, _ := service.NormalizeSubsiteDomain(u.Hostname())
		if domain == host {
			return service.ErrSubsiteInvalid
		}
	}
	return nil
}

func customSubsiteDomain(ctx context.Context, tx *sql.Tx, raw string, reservedHosts ...string) (string, error) {
	domain, err := service.NormalizeSubsiteDomain(raw)
	if err != nil {
		return "", err
	}
	values, err := subsitePlatformSettings(ctx, tx, true)
	if err != nil {
		return "", err
	}
	return domain, checkCustomSubsiteDomain(domain, values, reservedHosts...)
}

func checkCustomSubsiteDomain(domain string, values map[string]string, reservedHosts ...string) error {
	if err := checkPrimarySubsiteHosts(domain, values, reservedHosts...); err != nil {
		return err
	}
	policy, err := service.ParseSubsitePlatformPolicy(values)
	if err != nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	for _, suffix := range policy.Suffixes {
		if domain == suffix || strings.HasSuffix(domain, "."+suffix) {
			return service.ErrSubsiteInvalid
		}
	}
	return nil
}

func insertSubsiteDomain(ctx context.Context, tx *sql.Tx, id int64, domain string, platform bool) (*service.SubsiteDomain, error) {
	d := &service.SubsiteDomain{SubsiteID: id, Domain: domain, Kind: "custom", Status: "pending"}
	if platform {
		d.Kind, d.Status = "platform", "verified"
	} else {
		var b [24]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, service.ErrServiceUnavailable.WithCause(err)
		}
		d.VerificationToken = hex.EncodeToString(b[:])
	}
	err := tx.QueryRowContext(ctx, `INSERT INTO subsite_domains(subsite_id,domain,verification_token,domain_kind,status,verified_at)
  VALUES($1,$2,$3,$4,$5,CASE WHEN $5='verified' THEN now() END) ON CONFLICT(domain) DO NOTHING RETURNING id`,
		id, domain, d.VerificationToken, d.Kind, d.Status).Scan(&d.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrSubsiteDomainTaken
	}
	if err != nil {
		return nil, subsiteError(err)
	}
	return d, nil
}

func (r *subsiteRepository) DomainChallenge(ctx context.Context, owner, id, domainID int64) (*service.SubsiteDomain, error) {
	tx, site, err := r.ownedSite(ctx, owner, id, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if site.Status == "closed" {
		return nil, service.ErrSubsiteForbidden
	}
	d := &service.SubsiteDomain{ID: domainID, SubsiteID: id}
	err = tx.QueryRowContext(ctx, `SELECT domain,verification_token FROM subsite_domains
        WHERE id=$1 AND subsite_id=$2 AND domain_kind='custom' AND status<>'revoked'`, domainID, id).Scan(&d.Domain, &d.VerificationToken)
	if err != nil {
		return nil, subsiteError(err)
	}
	return d, nil
}

// DNS may take seconds. Reauthorize and match the original challenge after the lookup.
func (r *subsiteRepository) VerifyDomain(ctx context.Context, owner int64, d service.SubsiteDomain) error {
	tx, site, err := r.ownedSite(ctx, owner, d.SubsiteID, true)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	status := "verified"
	if site.Status == "active" {
		status = "active"
	}
	if err = subsiteAffected(tx.ExecContext(ctx, `UPDATE subsite_domains SET status=$1,verified_at=now()
        WHERE id=$2 AND subsite_id=$3 AND domain=$4 AND verification_token=$5 AND domain_kind='custom' AND status<>'revoked'`,
		status, d.ID, d.SubsiteID, d.Domain, d.VerificationToken)); err != nil {
		return err
	}
	return subsiteError(tx.Commit())
}
