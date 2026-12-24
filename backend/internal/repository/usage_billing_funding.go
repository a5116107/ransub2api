package repository

import (
	"context"
	"database/sql"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// Bind $1 to the wallet owner. A staged debit leaves pending in the same
// transaction that debits the balance or adds a stripe. Read both together
// so a settlement cannot create a gap or count the same charge twice.
const personalPendingCharges = `WITH personal AS (
 SELECT e.state, CASE WHEN jsonb_typeof(e.payload->'command'->'BalanceCost')='number'
 THEN (e.payload->'command'->>'BalanceCost')::numeric END AS cost,
 CASE WHEN e.schema_version=2 AND e.payload @> '{"version":2}'
 AND e.request_id ~ '[^[:space:]]' AND e.request_fingerprint ~ '[^[:space:]]'
 AND e.payload->'command' @> jsonb_build_object('UserID',$1::bigint,'APIKeyID',e.api_key_id,
     'RequestID',e.request_id,'RequestFingerprint',e.request_fingerprint,
     'funding_lease_id','bound:'||e.api_key_id||':'||e.request_id)
 AND jsonb_typeof(e.payload #> '{command,AccountID}')='number'
 AND e.payload->'usage' @> jsonb_build_object('UserID',$1::bigint,'APIKeyID',e.api_key_id,
     'RequestID',e.request_id,'AccountID',e.payload #> '{command,AccountID}')
 AND EXISTS (SELECT 1 FROM api_keys k WHERE k.id=e.api_key_id AND k.user_id=$1 AND k.team_id IS NULL)
 THEN e.payload #>> '{command,funding_lease_id}' END AS lease_id
 FROM usage_billing_events e
 WHERE e.state IN ('pending','blocked') AND e.payload->'command'->>'UserID'=$1::bigint::text
 AND e.payload->'command'->>'team_id' IS NULL
 AND NOT EXISTS(SELECT 1 FROM api_keys k WHERE k.id=e.api_key_id AND k.team_id IS NOT NULL)
 ), staged AS (
 SELECT lease_id, count(*) FILTER (WHERE state='blocked' OR cost IS NULL OR cost<0) AS review,
 COALESCE(sum(cost) FILTER (WHERE state='pending' AND cost>=0),0) AS pending
 FROM personal GROUP BY lease_id
 ), queued AS (
 SELECT COALESCE(sum(amount_usd),0) AS amount FROM billing_balance_pending WHERE user_id=$1
 ), charges AS (
 SELECT COALESCE(sum(review),0)::bigint AS review,
 COALESCE(sum(pending),0)+(SELECT amount FROM queued) AS pending
 FROM staged
 ), exposure AS (
 SELECT count(*) FILTER (WHERE NOT bounded) AS unverified,
 COALESCE(sum(greatest(l.reserved_amount-coalesce(s.pending,0),0)) FILTER (WHERE bounded),0) AS reserved
 FROM personal_transfer_leases l LEFT JOIN staged s ON s.lease_id=l.id
 CROSS JOIN LATERAL (SELECT l.funding_state='bounded' AND l.id NOT LIKE 'sale:%' AND l.id ~ '^[^[:space:]](.*[^[:space:]])?$' AS bounded) b
 WHERE l.user_id=$1
 )`

// Only team transfers can reconcile proven legacy receipts. A staged charge
// replaces the same portion of its own reservation for all wallet readers.
const personalSpendingFunds = personalPendingCharges + `, funds AS (
 SELECT c.pending+x.reserved AS pending, c.review>0 OR x.unverified>0 AS blocked
 FROM charges c CROSS JOIN exposure x
 )`

func hasUsageFunding(c *service.UsageBillingCommand) bool {
	return c.TeamID != nil || c.FundingLeaseID != "" || c.AgentPricing != nil
}

// The journal and its wallet fence commit together. Reuse the existing durable
// transfer fence rather than expiring an unpaid liability with a Redis lease.
func gatewaySaleJournalLease(c *service.UsageBillingCommand) string {
	return "sale:" + strconv.FormatInt(c.APIKeyID, 10) + ":" + c.RequestID
}

func releaseGatewaySaleJournalLease(ctx context.Context, tx *sql.Tx, c *service.UsageBillingCommand) error {
	if c.AgentPricing == nil || c.TeamID != nil {
		return nil
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM personal_transfer_leases WHERE id=$1 AND user_id=$2 AND funding_state='legacy'`,
		gatewaySaleJournalLease(c), c.UserID)
	return err
}

// Check both copies of the admission snapshot. A usage row by itself is never
// evidence for an agent payment. Do not resolve current rates on recovery.
func prepareUsageFunding(c *service.UsageBillingCommand, usage *service.UsageLog) error {
	a := c.AgentPricing
	if usage != nil && !a.Equal(usage.AgentPricing) {
		return service.ErrUsageBillingRequestConflict
	}
	if !hasUsageFunding(c) {
		return nil
	}
	if c.FundingLeaseID != strings.TrimSpace(c.FundingLeaseID) || c.BalanceCost < 0 || math.IsNaN(c.BalanceCost) || math.IsInf(c.BalanceCost, 0) ||
		c.BalanceCost != service.QuantizeUsageBillingAmount(c.BalanceCost) {
		return service.ErrUsageBillingRequestConflict
	}
	if c.TeamID != nil && (*c.TeamID <= 0 || c.PlatformQuotaCost != 0) {
		return service.ErrUsageBillingRequestConflict
	}
	if c.TeamID != nil || a != nil {
		if c.SubscriptionCost != 0 || c.SubscriptionID != nil || c.BillingType != service.BillingTypeBalance ||
			(usage != nil && (usage.SubscriptionID != nil || usage.BillingType != c.BillingType || usage.ActualCost != c.BalanceCost)) {
			return service.ErrUsageBillingRequestConflict
		}
	}
	// Older team events have no platform quota timestamp. Their daily usage
	// still belongs to the UTC day of the original observation.
	if c.TeamID != nil && usage != nil && c.PlatformUsageAt.IsZero() {
		c.PlatformUsageAt = usage.CreatedAt
	}
	if a == nil {
		return nil
	}
	priced, err := a.WithBaseCost(a.BaseCost)
	if err != nil || !a.Equal(&priced) || a.AgentUserID == c.UserID || a.CustomerCost != c.BalanceCost ||
		(usage != nil && (usage.GroupID == nil || *usage.GroupID != a.GroupID)) {
		return service.ErrUsageBillingRequestConflict
	}
	return nil
}

// Check immutable key ownership once per transaction, after deduplication. A
// deleted personal key can still settle, but a team key must match both ways.
// Membership and prices may change after admission and cannot redirect a debit.
func checkUsageBillingOwners(ctx context.Context, tx *sql.Tx, cmds []*service.UsageBillingCommand, applied []bool) error {
	var keys, teams, sites, agents []int64
	var checkSite []bool
	for i, c := range cmds {
		if applied != nil && !applied[i] {
			continue
		}
		if !hasUsageFunding(c) && c.BalanceCost == 0 && c.SubscriptionCost == 0 {
			continue
		}
		var team, site, agent int64
		if c.TeamID != nil {
			team = *c.TeamID
		}
		if a := c.AgentPricing; a != nil {
			agent = a.AgentUserID
			if a.SubsiteID != nil {
				site = *a.SubsiteID
			}
		}
		keys = append(keys, c.APIKeyID)
		teams = append(teams, team)
		sites = append(sites, site)
		agents = append(agents, agent)
		// A subscription or free request can release a transfer lease without
		// charging a wallet. Only a debit or agent snapshot needs site terms.
		checkSite = append(checkSite, c.BalanceCost > 0 || c.AgentPricing != nil)
	}
	if len(keys) == 0 {
		return nil
	}
	var conflict bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
        SELECT 1 FROM unnest($1::bigint[],$2::bigint[],$3::bigint[],$4::bigint[],$6::boolean[]) AS f(key_id,team_id,site_id,agent_id,check_site)
        LEFT JOIN api_keys k ON k.id=f.key_id
        LEFT JOIN users u ON u.id=$5
        LEFT JOIN teams t ON t.id=k.team_id
        LEFT JOIN subsites s ON s.id=u.subsite_id
        WHERE k.user_id IS DISTINCT FROM $5 OR k.team_id IS DISTINCT FROM NULLIF(f.team_id,0)
           OR (k.team_id IS NOT NULL AND t.subsite_id IS DISTINCT FROM u.subsite_id)
           OR (f.check_site AND u.subsite_id IS DISTINCT FROM NULLIF(f.site_id,0))
           OR (f.site_id<>0 AND s.owner_user_id IS DISTINCT FROM f.agent_id)
    )`, pq.Array(keys), pq.Array(teams), pq.Array(sites), pq.Array(agents), cmds[0].UserID, pq.Array(checkSite)).Scan(&conflict)
	if err != nil {
		return err
	}
	if conflict {
		return service.ErrUsageBillingRequestConflict
	}
	return nil
}

func applyTeamBilling(ctx context.Context, tx *sql.Tx, c *service.UsageBillingCommand, result *service.UsageBillingApplyResult) error {
	team := *c.TeamID
	amount := c.BalanceCost
	var balance float64
	err := tx.QueryRowContext(ctx, `UPDATE teams SET
        balance = balance - $2,
        daily_usage_usd = (CASE WHEN daily_window_start >= utc.day_start THEN daily_usage_usd ELSE 0 END) + $2,
        monthly_usage_usd = (CASE WHEN monthly_window_start >= utc.month_start THEN monthly_usage_usd ELSE 0 END) + $2,
        daily_window_start = utc.day_start, monthly_window_start = utc.month_start, updated_at = now()
        FROM (SELECT date_trunc('day', now(), 'UTC') AS day_start, date_trunc('month', now(), 'UTC') AS month_start) utc
        WHERE id = $1 RETURNING balance`, team, amount).Scan(&balance)
	if err != nil {
		return err
	}
	result.NewBalance = &balance
	result.BalanceOverdrafted = balance < 0
	_, err = tx.ExecContext(ctx, `UPDATE team_members SET quota_used=team_quota_used(quota_period,quota_month_start,quota_used)+$3,
        quota_month_start=team_current_month(), updated_at=now()
        WHERE team_id=$1 AND user_id=$2 AND deleted_at IS NULL`, team, c.UserID, amount)
	if err != nil {
		return err
	}
	at := c.PlatformUsageAt
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO team_usage_daily AS d
        (team_id,user_id,bucket_date,requests,input_tokens,output_tokens,cache_tokens,total_cost,actual_cost)
        VALUES($1,$2,$3,1,$4,$5,$6,$7,$7)
        ON CONFLICT(team_id,user_id,bucket_date) DO UPDATE SET
            requests = d.requests + 1, input_tokens = d.input_tokens + excluded.input_tokens,
            output_tokens = d.output_tokens + excluded.output_tokens, cache_tokens = d.cache_tokens + excluded.cache_tokens,
            total_cost = d.total_cost + excluded.total_cost, actual_cost = d.actual_cost + excluded.actual_cost, updated_at = now()`, team, c.UserID, at.UTC().Format("2006-01-02"), c.InputTokens, c.OutputTokens, c.CacheCreationTokens+c.CacheReadTokens, amount)
	return err
}

// Only a newly claimed debit may produce an accrual or release its fence.
// Any later failure (including the usage insert) rolls back all three writes.
func finishUsageFunding(ctx context.Context, tx *sql.Tx, c *service.UsageBillingCommand) error {
	if a := c.AgentPricing; a != nil && c.BalanceCost > 0 {
		_, err := tx.ExecContext(ctx, `INSERT INTO agent_usage_settlements
            (request_id,api_key_id,user_id,agent_user_id,group_id,actual_cost,purchase_multiplier,
             sell_multiplier,base_cost,purchase_amount,commission_amount,subsite_id)
            VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, c.RequestID, c.APIKeyID, c.UserID, a.AgentUserID, a.GroupID,
			a.CustomerCost, a.PurchaseMultiplier, a.SellMultiplier, a.BaseCost, a.PurchaseAmount, a.CommissionAmount, a.SubsiteID)
		if err != nil {
			return err
		}
	}
	// Direct legacy callers may have no journal fence. Only this request's
	// fence can be released, and any later write failure rolls it back.
	if err := releaseGatewaySaleJournalLease(ctx, tx, c); err != nil {
		return err
	}
	if c.FundingLeaseID == "" {
		return nil
	}
	var res sql.Result
	var err error
	if c.TeamID != nil {
		res, err = tx.ExecContext(ctx, `DELETE FROM team_request_leases WHERE id=$1 AND team_id=$2 AND user_id=$3 AND api_key_id=$4`, c.FundingLeaseID, *c.TeamID, c.UserID, c.APIKeyID)
	} else {
		res, err = tx.ExecContext(ctx, `DELETE FROM personal_transfer_leases
 WHERE id=$1 AND user_id=$2 AND ((funding_state='legacy' AND (id NOT LIKE 'sale:%' OR id='sale:'||$3::bigint||':'||$4::text)) OR
 (funding_state='bounded' AND id='bound:'||$3::bigint||':'||$4::text
 AND EXISTS (SELECT 1 FROM api_keys WHERE id=$3 AND user_id=$2 AND team_id IS NULL)))`,
			c.FundingLeaseID, c.UserID, c.APIKeyID, c.RequestID)
	}
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return service.ErrUsageBillingRequestConflict
	}
	return nil
}
