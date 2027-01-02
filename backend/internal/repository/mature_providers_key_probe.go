package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// RefreshKeyProbeProviderBalance re-derives a key_probe provider's balance
// from the billing-probe snapshots of its linked channel's member accounts
// and stores the result as the provider's current observation. It performs no
// network I/O: the snapshots were collected by the accounts' own probes.
// Revision follows the session rule (0 skips the check, otherwise it must
// match) so the manual refresh endpoint and the background claim share it.
func (r *channelRepository) RefreshKeyProbeProviderBalance(parent context.Context, id, revision int64) (*service.MatureProvider, error) {
	if id < 1 {
		return nil, service.ErrMatureProviderValidation
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	p, err := scanMatureProvider(tx.QueryRowContext(ctx, `SELECT `+matureProviderColumns+` FROM mature_providers WHERE id=$1 FOR UPDATE`, id))
	if err != nil {
		return nil, err
	}
	if revision > 0 && p.Revision != revision {
		return nil, service.ErrMatureProviderConflict
	}
	if p.AuthMode != service.MatureProviderAuthModeKeyProbe || p.SiteType != "sub2api" || p.HasCredential {
		return nil, service.ErrMatureProviderValidation
	}
	samples, linked, err := keyProbeMemberSamples(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	chosen := service.DeriveKeyProbeBalance(samples, time.Now())
	var observedAt *time.Time
	var metrics struct {
		service.ProviderMetrics
		Source json.RawMessage `json:"probe_source,omitempty"`
		Until  int64           `json:"probe_until,omitempty"`
	}
	status, lastError := "unknown", service.KeyProbeBalanceNoSnapshot
	if !linked {
		lastError = service.KeyProbeBalanceNoChannel
	} else if chosen != nil {
		status, lastError = "connected", ""
		observedAt = &chosen.ReceivedAt
		metrics.Balance, metrics.Currency = &chosen.Balance, chosen.Currency
		metrics.Source, metrics.Until = chosen.Source, chosen.ValidUntil().UnixMicro()
	}
	raw, err := json.Marshal(metrics)
	if err != nil {
		return nil, err
	}
	p, err = scanMatureProvider(tx.QueryRowContext(ctx, `UPDATE mature_providers SET metrics=$2::jsonb,status=$3,last_error=$4,observed_at=$5,revision=revision+1,updated_at=clock_timestamp() WHERE id=$1 RETURNING `+matureProviderColumns,
		id, string(raw), status, lastError, observedAt))
	if err != nil {
		return nil, err
	}
	if err = updateMatureProviderAlert(ctx, tx, p); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return p, nil
}

// Keep the member identity and observation version private to persistence.
// No extra upstream request is made to validate a cached reading.
const probeStamp = `jsonb_build_array(c.id,c.revision,b.account_id,b.revision,a.extra#>>'{upstream_billing_probe,balance,received_at}')`
const probeMembers = ` FROM upstream_channels c JOIN upstream_channel_bindings b ON b.channel_id=c.id
 JOIN accounts a ON a.id=b.account_id WHERE a.deleted_at IS NULL AND a.type='apikey'
 AND a.extra->'upstream_billing_probe_enabled'='true'::jsonb
 AND a.extra#>>'{upstream_billing_probe,balance,status}'='ok'`

// Apply the same validity rule before filtering, counting and displaying
// providers, including account operations and the spend-only profit list.
const providerReadSource = `(SELECT p.id,p.revision,p.name,p.site_type,p.base_url,p.notes,p.cost_multiplier,p.low_balance_threshold,
 p.suppress_low_balance_alert,p.refresh_interval_seconds,p.auth_mode,p.account,p.user_id,(p.credential_cipher<>'') AS has_credential,p.updated_at,
 CASE WHEN stale THEN 'unknown' ELSE p.status END AS status,
 CASE WHEN stale THEN '{}'::jsonb ELSE p.metrics END AS metrics,
 CASE WHEN stale THEN NULL ELSE p.observed_at END AS observed_at,
 CASE WHEN stale THEN '` + service.KeyProbeBalanceNoSnapshot + `' ELSE p.last_error END AS last_error
 FROM mature_providers p CROSS JOIN LATERAL (
 SELECT CASE WHEN p.auth_mode='key_probe' AND p.status='connected' THEN NOT COALESCE(
    p.metrics->'probe_until' > to_jsonb(extract(epoch FROM now())*1000000) AND EXISTS (
       SELECT 1 ` + probeMembers + ` AND c.id=(SELECT channel_id FROM provider_profit_links WHERE provider_id=p.id)
       AND p.metrics->'probe_source'=` + probeStamp + `),false) ELSE false END AS stale OFFSET 0
 ) validity) p`

// keyProbeMemberSamples reads the stored balance snapshots of every live
// account bound to the provider's linked channel. The second result reports
// whether a channel link exists at all, which the caller turns into a
// distinct "not obtained" reason.
func keyProbeMemberSamples(ctx context.Context, tx *sql.Tx, providerID int64) ([]service.KeyProbeBalanceSample, bool, error) {
	var channelID int64
	err := tx.QueryRowContext(ctx, `SELECT channel_id FROM provider_profit_links WHERE provider_id=$1`, providerID).Scan(&channelID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT a.extra#>'{upstream_billing_probe,balance}',`+probeStamp+probeMembers+` AND c.id=$1 ORDER BY b.account_id FOR SHARE OF c,b,a`, channelID)
	if err != nil {
		return nil, true, err
	}
	defer func() { _ = rows.Close() }()
	samples := []service.KeyProbeBalanceSample{}
	for rows.Next() {
		var raw, stamp []byte
		if err = rows.Scan(&raw, &stamp); err != nil {
			return nil, true, err
		}
		var snap service.UpstreamBalanceSnapshot
		if err = json.Unmarshal(raw, &snap); err != nil {
			// A malformed stored snapshot is unusable evidence, not a reason
			// to fail the whole derivation.
			continue
		}
		if sample, ok := service.KeyProbeSampleFromSnapshot(&snap); ok {
			sample.Source = stamp
			samples = append(samples, sample)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, true, err
	}
	return samples, true, nil
}

var _ service.KeyProbeBalanceRepository = (*channelRepository)(nil)
