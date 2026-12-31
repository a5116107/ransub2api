package repository

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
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
	rows, err := tx.QueryContext(ctx, `SELECT id,domain,status FROM subsite_domains WHERE subsite_id=$1 ORDER BY id`, id)
	if err != nil {
		return nil, subsiteError(err)
	}
	defer func() { _ = rows.Close() }()
	out := []service.SubsiteDomain{}
	for rows.Next() {
		d := service.SubsiteDomain{SubsiteID: id}
		if err = rows.Scan(&d.ID, &d.Domain, &d.Status); err != nil {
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
	d, err := insertCustomSubsiteDomain(ctx, tx, id, domain)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, subsiteError(err)
	}
	return d, nil
}

func customSubsiteDomain(ctx context.Context, tx *sql.Tx, raw string, reservedHosts ...string) (string, error) {
	domain, err := service.NormalizeSubsiteDomain(raw)
	if err != nil {
		return "", err
	}
	for _, host := range reservedHosts {
		if domain == host {
			return "", service.ErrSubsiteInvalid
		}
	}
	var api, web, platform string
	err = tx.QueryRowContext(ctx, `SELECT
  COALESCE((SELECT value FROM settings WHERE key='api_base_url' FOR SHARE),''),
  COALESCE((SELECT value FROM settings WHERE key='frontend_url' FOR SHARE),''),
  COALESCE((SELECT value FROM settings WHERE key='subsite_platform_domain_suffixes' FOR SHARE),'[]')`).Scan(&api, &web, &platform)
	if err != nil {
		return "", subsiteError(err)
	}
	for _, base := range []string{api, web} {
		if base == "" {
			continue
		}
		u, err := url.Parse(strings.TrimSpace(base))
		if err != nil {
			return "", service.ErrSubsiteInvalid
		}
		host, _ := service.NormalizeSubsiteDomain(u.Hostname())
		if domain == host {
			return "", service.ErrSubsiteInvalid
		}
	}
	var suffixes []string
	if err := json.Unmarshal([]byte(platform), &suffixes); err != nil || suffixes == nil || len(suffixes) > 50 {
		return "", service.ErrServiceUnavailable
	}
	for _, candidate := range suffixes {
		if strings.TrimSpace(candidate) == "" {
			continue
		}
		suffix, err := service.NormalizeSubsiteDomain(candidate)
		if err != nil {
			return "", service.ErrServiceUnavailable
		}
		if domain == suffix || strings.HasSuffix(domain, "."+suffix) {
			return "", service.ErrSubsiteInvalid
		}
	}
	return domain, nil
}

func insertCustomSubsiteDomain(ctx context.Context, tx *sql.Tx, id int64, domain string) (*service.SubsiteDomain, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, service.ErrServiceUnavailable.WithCause(err)
	}
	d := &service.SubsiteDomain{SubsiteID: id, Domain: domain, VerificationToken: hex.EncodeToString(b[:])}
	err := tx.QueryRowContext(ctx, `INSERT INTO subsite_domains(subsite_id,domain,verification_token)
  VALUES($1,$2,$3) ON CONFLICT(domain) DO NOTHING RETURNING id,status`, id, domain, d.VerificationToken).Scan(&d.ID, &d.Status)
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
        WHERE id=$1 AND subsite_id=$2 AND status<>'revoked'`, domainID, id).Scan(&d.Domain, &d.VerificationToken)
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
        WHERE id=$2 AND subsite_id=$3 AND domain=$4 AND verification_token=$5 AND status<>'revoked'`,
		status, d.ID, d.SubsiteID, d.Domain, d.VerificationToken)); err != nil {
		return err
	}
	return subsiteError(tx.Commit())
}
