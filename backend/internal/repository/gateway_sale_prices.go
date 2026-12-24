package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// Shared with team admission and the regional export guard. Recharge rebates are independent.
const gatewayActiveAgent = `
	FROM user_affiliates customer
	JOIN user_affiliates affiliate ON affiliate.user_id=customer.inviter_id AND affiliate.is_agent AND affiliate.user_id<>u.id
	JOIN users agent ON agent.id=affiliate.user_id AND agent.deleted_at IS NULL AND agent.status='active' AND agent.subsite_id IS NULL
	WHERE customer.user_id=u.id`

// This statement reads domain, principal, catalog and multipliers in one
// PostgreSQL snapshot. Never consult the current catalog during settlement.
func (r *apiKeyRepository) ReadGatewaySalePrices(ctx context.Context, keyID, userID int64, groupIDs []int64, host string, cacheMutation bool) (*service.GatewaySalePrices, error) {
	if r.sql == nil || keyID <= 0 || userID <= 0 {
		return nil, service.ErrGatewaySaleUnavailable
	}
	const query = `
	WITH flags AS (
	  SELECT EXISTS (SELECT 1 FROM settings WHERE key='subsites_enabled' AND value='true') AS sites,
	         EXISTS (SELECT 1 FROM settings WHERE key='agent_reseller_enabled' AND value='true') AS resellers
	)
	SELECT u.subsite_id, d.subsite_id,
	       COALESCE(flags.sites AND d.status='active' AND domain_site.status='active', false),
	       COALESCE(flags.sites AND site.status='active' AND owner.id IS NOT NULL, false),
	       reseller.id IS NOT NULL OR u.subsite_id IS NOT NULL, k.group_id,
	       k.status, (k.expires_at IS NOT NULL AND k.expires_at<=statement_timestamp()),
	       k.quota,k.rate_limit_5h,k.rate_limit_1d,k.rate_limit_7d,
	       EXISTS (SELECT 1 FROM personal_transfer_leases l WHERE l.user_id=u.id AND NOT (
	         $5::boolean AND l.funding_state='bounded' AND EXISTS (SELECT 1 FROM gemini_cached_contents c
	         WHERE c.public_id=split_part(l.id,':',5) AND c.user_id=u.id AND c.deleted_at IS NULL
	           AND c.mutation_token LIKE 'bound:%' AND l.id=` + geminiBoundID + `))),
	       terms.agent, terms.group_id, terms.platform, terms.buy, terms.sell, terms.base
	FROM api_keys k
	JOIN users u ON u.id=k.user_id AND u.deleted_at IS NULL AND u.status='active'
	CROSS JOIN flags
	LEFT JOIN subsite_domains d ON d.domain=$4
	LEFT JOIN subsites domain_site ON domain_site.id=d.subsite_id
	LEFT JOIN subsites site ON site.id=u.subsite_id
	LEFT JOIN users owner ON owner.id=site.owner_user_id AND owner.deleted_at IS NULL AND owner.status='active'
	LEFT JOIN LATERAL (
	    SELECT agent.id ` + gatewayActiveAgent + ` AND flags.resellers AND u.subsite_id IS NULL
	) reseller ON true
	LEFT JOIN LATERAL (
	    SELECT CASE WHEN sg.group_id IS NOT NULL THEN owner.id WHEN sale.group_id IS NOT NULL THEN reseller.id END AS agent,
	           g.id AS group_id,g.platform,
	           COALESCE(sg.purchase_multiplier,sale.purchase_multiplier) AS buy,
	           COALESCE(sg.sell_multiplier,sale.sell_multiplier) AS sell,
	           CASE WHEN u.subsite_id IS NULL THEN COALESCE(personal.rate_multiplier,g.rate_multiplier) ELSE g.rate_multiplier END AS base
	    FROM groups g
	    LEFT JOIN subsite_groups sg ON sg.subsite_id=u.subsite_id AND sg.group_id=g.id AND sg.enabled AND g.subscription_type='standard'
	    LEFT JOIN agent_group_rates sale ON sale.agent_user_id=reseller.id AND sale.group_id=g.id AND sale.enabled AND g.subscription_type='standard'
	    LEFT JOIN user_group_rate_multipliers personal ON u.subsite_id IS NULL AND personal.user_id=u.id AND personal.group_id=g.id
	    WHERE (u.subsite_id IS NOT NULL OR reseller.id IS NOT NULL) AND g.id=ANY($3::bigint[])
	      AND g.deleted_at IS NULL AND g.status='active'
	      AND (g.id=k.group_id OR EXISTS (SELECT 1 FROM api_key_groups x WHERE x.api_key_id=k.id AND x.group_id=g.id))
	      AND (g.subscription_type='subscription' OR NOT (g.is_exclusive OR u.restrict_public_groups) OR EXISTS (
	        SELECT 1 FROM user_allowed_groups ug WHERE ug.user_id=u.id AND ug.group_id=g.id))
	) terms ON true
	WHERE k.id=$1 AND u.id=$2 AND k.deleted_at IS NULL`
	rows, err := r.sql.QueryContext(ctx, query, keyID, userID, pq.Array(groupIDs), host, cacheMutation)
	if err != nil {
		return nil, service.ErrGatewaySaleUnavailable.WithCause(err)
	}
	defer func() { _ = rows.Close() }()
	var found bool
	var prices service.GatewaySalePrices
	for rows.Next() {
		found = true
		var home, domain, primary, agent, group sql.NullInt64
		var domainOpen, homeOpen, scoped, expired, pending bool
		var status string
		var platform sql.NullString
		var buy, sell, base sql.NullFloat64
		limits := &prices.KeyLimits
		if err := rows.Scan(&home, &domain, &domainOpen, &homeOpen, &scoped, &primary, &status, &expired,
			&limits.Quota, &limits.RateLimit5h, &limits.RateLimit1d, &limits.RateLimit7d, &pending, &agent, &group, &platform, &buy, &sell, &base); err != nil {
			return nil, service.ErrGatewaySaleUnavailable.WithCause(err)
		}
		if (domain.Valid && (!domainOpen || domain != home)) || (home.Valid && !homeOpen) {
			return nil, service.ErrGatewaySaleForbidden
		}
		if pending {
			return nil, service.ErrGatewaySaleUnavailable
		}
		if !scoped {
			continue
		}
		switch {
		case expired || status == service.StatusAPIKeyExpired:
			return nil, service.ErrAPIKeyExpired
		case status == service.StatusAPIKeyQuotaExhausted:
			return nil, service.ErrAPIKeyQuotaExhausted
		case status != service.StatusActive:
			return nil, service.ErrGatewaySaleForbidden
		}
		prices.PrimaryGroupID = primary.Int64
		if prices.BoundGroups == nil {
			prices.BoundGroups = make(map[int64]string)
		}
		if home.Valid {
			prices.SubsiteID = home.Int64
		}
		if !group.Valid {
			continue
		}
		prices.BoundGroups[group.Int64] = platform.String
		if !agent.Valid && !buy.Valid && !sell.Valid {
			continue
		}
		if !agent.Valid || !buy.Valid || !sell.Valid || !base.Valid || !platform.Valid {
			return nil, service.ErrGatewaySaleUnavailable
		}
		if prices.ByGroup == nil {
			prices.ByGroup = make(map[int64]service.AgentBillingSnapshot)
		}
		if _, exists := prices.ByGroup[group.Int64]; exists {
			return nil, service.ErrGatewaySaleUnavailable
		}
		terms := service.AgentBillingSnapshot{AgentUserID: agent.Int64, GroupID: group.Int64,
			PurchaseMultiplier: buy.Float64, SellMultiplier: sell.Float64, CustomerRateMultiplier: base.Float64}
		if home.Valid {
			id := home.Int64
			terms.SubsiteID = &id
		}
		prices.ByGroup[group.Int64] = terms
	}
	if err := rows.Err(); err != nil {
		return nil, service.ErrGatewaySaleUnavailable.WithCause(err)
	}
	if !found {
		return nil, service.ErrGatewaySaleUnavailable.WithCause(sql.ErrNoRows)
	}
	if prices.BoundGroups == nil {
		return nil, nil
	}
	return &prices, nil
}

// CheckCacheFundingQuota reads the active key and all its PATCH holds in one
// snapshot. Settlement debits the key and removes its hold atomically.
func (r *apiKeyRepository) CheckCacheFundingQuota(ctx context.Context, keyID int64, leaseID string, other float64) error {
	rows, err := r.sql.QueryContext(ctx, `SELECT k.quota,k.rate_limit_5h,k.rate_limit_1d,k.rate_limit_7d,
		k.quota_used,k.usage_5h,k.usage_1d,k.usage_7d,k.window_5h_start,k.window_1d_start,k.window_7d_start,h.amount
		FROM api_keys k CROSS JOIN LATERAL (
			SELECT sum(l.reserved_amount) AS amount FROM personal_transfer_leases l
			WHERE l.user_id=k.user_id AND l.funding_state='bounded' AND starts_with(l.id,'bound:'||k.id||':gcache:patch:')
			HAVING bool_or(l.id=$2)
		) h WHERE k.id=$1 AND k.deleted_at IS NULL AND k.team_id IS NULL AND k.status='active'`, keyID, leaseID)
	if err != nil {
		return service.ErrBillingServiceUnavailable.WithCause(err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return service.ErrBillingServiceUnavailable.WithCause(errors.Join(sql.ErrNoRows, rows.Err()))
	}
	var key service.APIKey
	var data service.APIKeyRateLimitData
	var held float64
	err = rows.Scan(&key.Quota, &key.RateLimit5h, &key.RateLimit1d, &key.RateLimit7d,
		&data.QuotaUsed, &data.Usage5h, &data.Usage1d, &data.Usage7d, &data.Window5hStart, &data.Window1dStart, &data.Window7dStart, &held)
	if err = errors.Join(err, rows.Err()); err != nil {
		return service.ErrBillingServiceUnavailable.WithCause(err)
	}
	return data.CheckPendingCharge(&key, held+other)
}

// Sale admission and reservations queued behind a deposit share a fresh
// spending limit. Auto-credit funds usage but cannot be transferred to a team.
func (r *apiKeyRepository) ReadPersonalFundingBalance(ctx context.Context, userID int64) (float64, error) {
	var balance float64
	var blocked bool
	rows, err := r.sql.QueryContext(ctx, personalSpendingFunds+`
		SELECT trunc(u.balance-f.pending,8), f.blocked
		FROM users u CROSS JOIN funds f WHERE u.id=$1 AND u.deleted_at IS NULL AND u.status='active'`, userID)
	if err != nil {
		return 0, service.ErrGatewaySaleUnavailable.WithCause(err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return 0, service.ErrGatewaySaleUnavailable.WithCause(errors.Join(sql.ErrNoRows, rows.Err()))
	}
	err = errors.Join(rows.Scan(&balance, &blocked), rows.Err())
	if err != nil || blocked {
		return 0, service.ErrGatewaySaleUnavailable.WithCause(err)
	}
	return balance, nil
}

// Apply the same personal-wallet eligibility at publication, funding and
// dispatch. The caller binds u to the user in its own SQL transaction.
const regionalPrimaryOnlyUser = `(
	  u.subsite_id IS NOT NULL OR EXISTS (SELECT 1 FROM personal_transfer_leases l WHERE l.user_id=u.id) OR (
	    EXISTS (SELECT 1 FROM settings WHERE key='agent_reseller_enabled' AND value='true')
	    AND EXISTS (SELECT 1 ` + gatewayActiveAgent + `
	      AND EXISTS (SELECT 1 FROM agent_group_rates sale WHERE sale.agent_user_id=agent.id AND sale.enabled))
	  ))`

// Exclude in one query for an entire publication, before exporting any keys.
func regionalPrimarySaleUsers(ctx context.Context, tx *sql.Tx, users []int64) (map[int64]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT u.id FROM users u WHERE u.id=ANY($1::bigint[]) AND `+regionalPrimaryOnlyUser, pq.Array(users))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[int64]bool)
	for rows.Next() {
		var userID int64
		if err := rows.Scan(&userID); err != nil {
			return nil, err
		}
		out[userID] = true
	}
	return out, errors.Join(rows.Err(), rows.Close())
}
