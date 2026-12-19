package repository

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Team key creation and admission require the same personal group access
// and must never use a group already sold to this user by an agent.
const teamSaleGroupPermission = `AND (cardinality(m.allowed_group_ids)=0 OR g.id=ANY(m.allowed_group_ids))
      AND (NOT (g.is_exclusive OR u.restrict_public_groups) OR EXISTS (
	    SELECT 1 FROM user_allowed_groups ug WHERE ug.user_id=u.id AND ug.group_id=g.id
	  ))
	  AND NOT EXISTS (
	    SELECT 1 ` + gatewayActiveAgent + `
	    AND EXISTS (SELECT 1 FROM settings WHERE key='agent_reseller_enabled' AND value='true')
	    AND EXISTS (SELECT 1 FROM agent_group_rates rates WHERE rates.agent_user_id=agent.id AND rates.group_id=g.id AND rates.enabled)
	  )`

// Recheck the single-group scope from attachGroupIDs even on a warm auth cache.
const teamSingleGroupBinding = `AND NOT EXISTS (
 SELECT 1 FROM api_key_groups b JOIN groups extra ON extra.id=b.group_id AND extra.deleted_at IS NULL
 WHERE b.api_key_id=k.id AND b.group_id<>k.group_id
)`

// ReserveTeamUsageFunding serializes budget admission with both other
// reservations and the wallet debit. Read amounts in a separate statement so a
// lock waiter sees writes committed by the preceding holder under Read Committed.
func (r *apiKeyRepository) ReserveTeamUsageFunding(ctx context.Context, f service.TeamUsageFundingScope, amount float64) (service.UsageKeyLimits, error) {
	var limits service.UsageKeyLimits
	db, ok := r.sql.(*sql.DB)
	if !ok || db == nil || f.TeamID <= 0 || f.UserID <= 0 || f.APIKeyID <= 0 || f.GroupID <= 0 ||
		f.LeaseID == "" || strings.TrimSpace(f.LeaseID) != f.LeaseID || !(amount >= 0 && amount < 1e12) ||
		amount != service.QuantizeUsageBillingAmount(amount) {
		return limits, service.ErrTeamFundingUnavailable
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return limits, service.ErrTeamFundingUnavailable.WithCause(err)
	}
	defer func() { _ = tx.Rollback() }()
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM teams
		WHERE id=$1 AND status='active' AND deleted_at IS NULL AND subsite_id IS NULL FOR NO KEY UPDATE`, f.TeamID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return limits, service.ErrTeamFundingForbidden
	}
	if err != nil {
		return limits, service.ErrTeamFundingUnavailable.WithCause(err)
	}

	var wallet, budgets, quota, fiveHours, day, week bool
	// balance already excludes media money moved into frozen_balance. Member
	// and period spend ceilings still count that committed hold.
	err = tx.QueryRowContext(ctx, `WITH pending AS (
	  SELECT COALESCE(sum(reserved_amount),0) AS total,
	    COALESCE(sum(reserved_amount) FILTER (WHERE user_id=$2),0) AS member_total,
	    COALESCE(sum(reserved_amount) FILTER (WHERE api_key_id=$3),0) AS key_total
	  FROM team_request_leases WHERE team_id=$1
	), held AS (
	  SELECT COALESCE(sum(hold_amount) FILTER (WHERE user_id=$2),0) AS member_total,
	    COALESCE(sum(hold_amount) FILTER (WHERE api_key_id=$3),0) AS key_total
	  FROM batch_image_money_holds WHERE team_id=$1 AND state='held'
	)
	SELECT t.balance>0 AND t.balance>=p.total+$5,
	  (m.quota_limit=0 OR team_quota_used(m.quota_period,m.quota_month_start,m.quota_used)+p.member_total+h.member_total+$5<=m.quota_limit)
	  AND (COALESCE(t.daily_limit_usd,0)=0 OR
	    (CASE WHEN t.daily_window_start>=date_trunc('day',statement_timestamp(),'UTC') THEN t.daily_usage_usd ELSE 0 END)
	    +p.total+t.frozen_balance+$5<=t.daily_limit_usd)
	  AND (COALESCE(t.monthly_limit_usd,0)=0 OR
	    (CASE WHEN t.monthly_window_start>=date_trunc('month',statement_timestamp(),'UTC') THEN t.monthly_usage_usd ELSE 0 END)
	    +p.total+t.frozen_balance+$5<=t.monthly_limit_usd),
	  (k.quota=0 OR k.quota_used+p.key_total+h.key_total+$5<=k.quota),
	  (k.rate_limit_5h=0 OR p.key_total+$5+
	    (CASE WHEN k.window_5h_start+INTERVAL '5 hours'>statement_timestamp() THEN k.usage_5h ELSE 0 END)<=k.rate_limit_5h),
	  (k.rate_limit_1d=0 OR p.key_total+$5+
	    (CASE WHEN k.window_1d_start+INTERVAL '24 hours'>statement_timestamp() THEN k.usage_1d ELSE 0 END)<=k.rate_limit_1d),
	  (k.rate_limit_7d=0 OR p.key_total+$5+
	    (CASE WHEN k.window_7d_start+INTERVAL '7 days'>statement_timestamp() THEN k.usage_7d ELSE 0 END)<=k.rate_limit_7d),
	  k.quota,k.rate_limit_5h,k.rate_limit_1d,k.rate_limit_7d
	FROM teams t
	JOIN team_members m ON m.team_id=t.id AND m.user_id=$2 AND m.status='active' AND m.deleted_at IS NULL
	JOIN users u ON u.id=m.user_id AND u.status='active' AND u.deleted_at IS NULL AND u.subsite_id IS NULL
	JOIN api_keys k ON k.id=$3 AND k.team_id=t.id AND k.user_id=u.id AND k.status='active' AND k.deleted_at IS NULL
	JOIN groups g ON g.id=k.group_id AND g.id=$4 AND g.status='active' AND g.deleted_at IS NULL AND g.subscription_type='standard'
	CROSS JOIN pending p CROSS JOIN held h
	WHERE t.id=$1 AND (k.expires_at IS NULL OR k.expires_at>statement_timestamp())
	  AND EXISTS (SELECT 1 FROM settings WHERE key='teams_enabled' AND value='true')
      `+teamSingleGroupBinding+`
	  AND (($6='' AND k.key !~ '^tkh_[0-9a-fA-F]{64}$') OR ($6<>'' AND k.key=$6))
      `+teamSaleGroupPermission+`
	FOR NO KEY UPDATE OF m,k`, f.TeamID, f.UserID, f.APIKeyID, f.GroupID, amount, f.CredentialDigest).
		Scan(&wallet, &budgets, &quota, &fiveHours, &day, &week, &limits.Quota, &limits.RateLimit5h, &limits.RateLimit1d, &limits.RateLimit7d)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return limits, service.ErrTeamFundingForbidden
	case err != nil:
		return limits, service.ErrTeamFundingUnavailable.WithCause(err)
	case !wallet:
		return limits, service.ErrTeamFundingBalance
	case !budgets:
		return limits, service.ErrTeamFundingBudget
	case !quota:
		return limits, service.ErrAPIKeyQuotaExhausted
	case !fiveHours:
		return limits, service.ErrAPIKeyRateLimit5hExceeded
	case !day:
		return limits, service.ErrAPIKeyRateLimit1dExceeded
	case !week:
		return limits, service.ErrAPIKeyRateLimit7dExceeded
	}

	_, err = tx.ExecContext(ctx, `INSERT INTO team_request_leases(id,team_id,user_id,api_key_id,reserved_amount)
		VALUES($1,$2,$3,$4,$5)`, f.LeaseID, f.TeamID, f.UserID, f.APIKeyID, amount)
	if err != nil {
		return limits, service.ErrTeamFundingUnavailable.WithCause(err)
	}
	if err = tx.Commit(); err != nil {
		// No send has happened. Try to reclaim this one reservation even if the
		// database received the COMMIT but the response was lost.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return limits, errors.Join(service.ErrTeamFundingUnavailable.WithCause(err), r.ReleaseTeamUsageFunding(cleanupCtx, f))
	}
	return limits, nil
}

func (r *apiKeyRepository) ReleaseTeamUsageFunding(ctx context.Context, f service.TeamUsageFundingScope) error {
	if r.sql == nil {
		return service.ErrTeamFundingUnavailable
	}
	_, err := r.sql.ExecContext(ctx, `DELETE FROM team_request_leases
		WHERE id=$1 AND team_id=$2 AND user_id=$3 AND api_key_id=$4`, f.LeaseID, f.TeamID, f.UserID, f.APIKeyID)
	return err
}
