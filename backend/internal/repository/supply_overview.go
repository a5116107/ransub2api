package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/account"
	"github.com/Wei-Shaw/sub2api/ent/accountgroup"
	"github.com/Wei-Shaw/sub2api/ent/group"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// Mirror APIKeyService.SelectRequestGroup: extra bindings respect the
// site switch, restricted public / exclusive groups require an allow-list,
// and subscription groups require a live subscription rather than a key.
const supplySalesCTE = `WITH valid_keys AS (
    SELECT k.id,k.group_id,k.user_id,u.restrict_public_groups
    FROM api_keys k JOIN users u ON u.id=k.user_id
    WHERE k.status='active' AND k.deleted_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>now())
      AND (k.quota<=0 OR k.quota_used<k.quota) AND u.status='active' AND u.deleted_at IS NULL
  ), bindings AS (
    SELECT group_id,user_id,restrict_public_groups FROM valid_keys WHERE group_id IS NOT NULL
    UNION ALL
    SELECT b.group_id,k.user_id,k.restrict_public_groups FROM api_key_groups b
    JOIN valid_keys k ON k.id=b.api_key_id WHERE $1
  ), sales AS (
    SELECT DISTINCT g.id,'key' AS basis FROM bindings b JOIN groups g ON g.id=b.group_id
    WHERE g.subscription_type='standard' AND ((NOT g.is_exclusive AND NOT b.restrict_public_groups)
      OR EXISTS (SELECT 1 FROM user_allowed_groups a WHERE a.user_id=b.user_id AND a.group_id=b.group_id))
    UNION ALL
    SELECT DISTINCT g.id,'subscription' FROM user_subscriptions s JOIN groups g ON g.id=s.group_id
    JOIN users u ON u.id=s.user_id WHERE g.subscription_type='subscription'
      AND s.status='active' AND s.deleted_at IS NULL AND s.starts_at<=now() AND s.expires_at>now()
      AND u.status='active' AND u.deleted_at IS NULL
  ), products AS (
  SELECT g.id,g.name,g.platform,g.rate_multiplier,COALESCE(s.basis,'none') AS basis,g.profit_control_enabled,
    g.procurement_policy,g.procurement_management,g.sort_order
  FROM groups g LEFT JOIN sales s ON s.id=g.id
  WHERE g.deleted_at IS NULL AND g.status='active'
    AND (s.id IS NOT NULL OR g.procurement_policy IS NOT NULL OR g.profit_control_enabled)
) `

// Review timestamps originate from PostgreSQL, not the application host.
func (r *groupRepository) SupplyObservationTime(ctx context.Context) (time.Time, error) {
	var at time.Time
	err := scanSingleRow(ctx, r.client, `SELECT clock_timestamp()`, nil, &at)
	return at, err
}

// ListSupplyProducts uses current downstream grants, not past traffic or
// supplier memberships. The setting and all counts share one read snapshot.
func (r *groupRepository) ListSupplyProducts(ctx context.Context) ([]service.SupplyOverviewProduct, error) {
	if _, scoped := service.ObserverGroupIDs(ctx); scoped || adminaccess.RestrictedFromContext(ctx) != nil {
		return nil, service.ErrObserverScope
	}
	tx, err := r.client.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	client := tx.Client()
	multi, err := service.NewSettingService(NewSettingRepository(client), nil).APIKeyMultiGroupEnabled(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := client.QueryContext(ctx, supplySalesCTE+`
  SELECT g.id,g.name,g.platform,g.rate_multiplier,g.basis,g.profit_control_enabled,
    g.procurement_policy,g.procurement_management,accounts.bound,accounts.enabled
  FROM products g
  CROSS JOIN LATERAL (
    SELECT count(*) AS bound,count(*) FILTER (WHERE a.status='active' AND a.schedulable) AS enabled
    FROM account_groups ag JOIN accounts a ON a.id=ag.account_id
    WHERE ag.group_id=g.id AND a.deleted_at IS NULL
  ) accounts
  ORDER BY g.sort_order,g.id`, multi)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	products := []service.SupplyOverviewProduct{}
	for rows.Next() {
		p := service.SupplyOverviewProduct{Management: "manual"}
		var policy, management []byte
		if err := rows.Scan(&p.ID, &p.Name, &p.Platform, &p.RateMultiplier, &p.Downstream, &p.ProfitControlEnabled,
			&policy, &management, &p.BoundAccounts, &p.EnabledAccounts); err != nil {
			return nil, err
		}
		if len(policy) > 0 {
			if err := json.Unmarshal(policy, &p.Policy); err != nil {
				return nil, err
			}
		}
		if len(management) > 0 {
			header, err := domain.DecodeProcurementManagementAuthority(management)
			if err != nil {
				return nil, err
			}
			p.Management, p.ManagementRevision = header.Mode, header.Revision
			p.HasSavedScopes = header.Version >= 2
		}
		products = append(products, p)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(products) == 0 {
		return products, tx.Commit()
	}
	// Keep the roster even if a slower optional summary fails. No partial
	// calculations from an interrupted transaction are attached to it.
	readCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	risks, err := loadSupplyRisks(readCtx, client, products)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || readCtx.Err() != nil {
		return products, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for i := range products {
		products[i].Risks = risks[products[i].ID]
	}
	return products, nil
}

// Fetch linked accounts and configuration in batches rather than running the
// full product impact (including budget and maintenance) for every group.
func loadSupplyRisks(ctx context.Context, client *dbent.Client, products []service.SupplyOverviewProduct) (map[int64]*service.SupplyProductRisks, error) {
	ids := make([]int64, 0, len(products))
	risks := make(map[int64]*service.SupplyProductRisks)
	var until time.Time
	if err := scanSingleRow(ctx, client, `SELECT now()`, nil, &until); err != nil {
		return nil, err
	}
	since := until.Add(-7 * 24 * time.Hour)
	for _, p := range products {
		if p.BoundAccounts > service.ProcurementProductImpactAccountLimit {
			continue
		}
		ids = append(ids, p.ID)
		risks[p.ID] = &service.SupplyProductRisks{UsageSince: since, Models: []service.SupplyModelCoverage{}}
	}
	if len(ids) == 0 {
		return risks, nil
	}
	entities, err := client.Group.Query().Where(group.IDIn(ids...)).Select(group.FieldID, group.FieldName, group.FieldPlatform, group.FieldRateMultiplier, group.FieldModelAllowlist, group.FieldPeakRateEnabled, group.FieldPeakStart, group.FieldPeakEnd, group.FieldPeakRateMultiplier, group.FieldProfitMinMargin, group.FieldProfitSafetyBuffer, group.FieldProfitControlEnabled, group.FieldProcurementPolicy).All(ctx)
	if err != nil {
		return nil, err
	}
	catalog, err := loadProcurementCatalog(ctx, client)
	if err != nil && !errors.Is(err, service.ErrProcurementCatalogUnavailable) {
		return nil, err
	}
	inputs := make(map[int64]*service.ProfitPreviewGroupInput, len(ids))
	for _, entity := range entities {
		g := groupEntityToService(entity)
		g.ProcurementCatalog = catalog
		g.ProcurementSources, err = loadProcurementSources(ctx, client, g)
		if err != nil && !errors.Is(err, service.ErrProcurementPolicyInvalid) {
			return nil, err
		}
		if err != nil || catalog == nil {
			risks[g.ID].Partial = true
		}
		inputs[g.ID] = &service.ProfitPreviewGroupInput{Group: g}
	}
	if len(inputs) != len(ids) {
		return nil, service.ErrProcurementManagementUnavailable
	}
	members, err := client.AccountGroup.Query().Where(accountgroup.GroupIDIn(ids...), accountgroup.HasAccountWith(account.DeletedAtIsNil())).
		Select(accountgroup.FieldGroupID, accountgroup.FieldAccountID, accountgroup.FieldAllowedModels).
		WithAccount(func(q *dbent.AccountQuery) {
			q.Select(account.FieldID, account.FieldName, account.FieldPlatform, account.FieldType, account.FieldStatus, account.FieldSchedulable, account.FieldRateMultiplier, account.FieldGroupRateMultiplier, account.FieldCredentials, account.FieldExtra)
		}).All(ctx)
	if err != nil {
		return nil, err
	}
	bindings := map[int64]map[int64]bool{}
	for _, m := range members {
		a := m.Edges.Account
		if a == nil {
			return nil, service.ErrProcurementManagementUnavailable
		}
		if bindings[a.ID] == nil {
			bindings[a.ID] = map[int64]bool{}
		}
		bindings[a.ID][m.GroupID] = true
		if a.Status != service.StatusActive || !a.Schedulable {
			continue
		}
		acc := accountEntityToService(a)
		acc.AccountGroups = []service.AccountGroup{{GroupID: m.GroupID, AccountID: a.ID, AllowedModels: service.NormalizeGroupAllowedModels(m.AllowedModels)}}
		in := inputs[m.GroupID]
		in.Accounts = append(in.Accounts, acc)
	}
	if err := loadSupplyModels(ctx, client, ids, since, until, risks, inputs); err != nil {
		return nil, err
	}
	if err := loadSupplyLastSources(ctx, client, ids, since, until, risks); err != nil {
		return nil, err
	}
	plans, err := loadSupplyPlans(ctx, client, bindings, risks)
	if err != nil {
		return nil, err
	}
	var at time.Time
	if err := scanSingleRow(ctx, client, `SELECT clock_timestamp()`, nil, &at); err != nil {
		return nil, err
	}
	for id, in := range inputs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r := risks[id]
		r.ObservedAt = at
		r.Evaluate(*in, plans)
	}
	return risks, nil
}

// Choose one latest row per product BEFORE matching receipts. Never replace a
// pending or conflicting last use with an older, more convenient verified row.
func loadSupplyLastSources(ctx context.Context, db sqlQueryer, ids []int64, since, until time.Time, risks map[int64]*service.SupplyProductRisks) error {
	rows, err := db.QueryContext(ctx, `SELECT products.id,u.created_at,u.account_id,u.public_model,verdict.status,
 CASE WHEN verdict.status='verified' THEN c.provider_id::text ELSE '' END,
 CASE WHEN verdict.status='verified' THEN c.upstream_group_id::text ELSE '' END,COALESCE(p.name,'')
 FROM unnest($1::bigint[]) AS products(id)
 CROSS JOIN LATERAL (
   SELECT id,created_at,account_id,COALESCE(NULLIF(requested_model,''),model) AS public_model
   FROM usage_logs WHERE group_id=products.id AND created_at>=$2 AND created_at<$3
   ORDER BY created_at DESC,id DESC LIMIT 1
 ) u`+upstreamSourceReceiptJoin+`
 LEFT JOIN mature_providers p ON verdict.status='verified' AND p.id=c.provider_id
   AND provider_profit_origin(p.base_url)=c.origin_hash`, pq.Array(ids), since, until)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var last service.SupplyLastSource
		if err := rows.Scan(&id, &last.ObservedAt, &last.AccountID, &last.Model, &last.Status,
			&last.ProviderID, &last.SupplierGroupID, &last.ProviderName); err != nil {
			return err
		}
		risks[id].LastSource = &last
	}
	return errors.Join(rows.Err(), rows.Close())
}

// Public request models, not provider rewrites or connection-test targets.
func loadSupplyModels(ctx context.Context, db sqlQueryer, ids []int64, since, until time.Time, risks map[int64]*service.SupplyProductRisks, inputs map[int64]*service.ProfitPreviewGroupInput) error {
	// Keep the traffic ranking independent of the allowlist. Join the bounded
	// list of exact promises before trimming so an infrequent model isn't
	// reported as zero. Names are public (pre-mapping) and product-specific.
	const limit = 100
	var groupIDs []int64
	var names []string
	overflow := make(map[int64][]string)
	for _, id := range ids {
		list := inputs[id].Group.ModelAllowlist
		if !list.Enabled {
			continue
		}
		seen := make(map[string]bool)
		for i, name := range list.Models {
			name = strings.TrimSpace(name)
			if seen[name] {
				continue
			}
			if len(seen) >= limit {
				risks[id].Partial = true
				overflow[id] = list.Models[i:]
				break
			}
			if name == "" || strings.Contains(name, "*") {
				risks[id].Partial = true
				continue
			}
			seen[name] = true
			groupIDs = append(groupIDs, id)
			names = append(names, name)
		}
		if len(seen) == 0 {
			risks[id].Partial = true
		}
	}
	rows, err := db.QueryContext(ctx, `WITH usage AS (
  SELECT group_id,COALESCE(NULLIF(requested_model,''),model) AS public_model,count(*) AS n
  FROM usage_logs WHERE group_id=ANY($1) AND created_at>=$2 AND created_at<$3 GROUP BY 1,2
 ), ranked AS (
  SELECT *,row_number() OVER (PARTITION BY group_id ORDER BY n DESC,public_model) AS pos FROM usage
 ), models AS (
  SELECT group_id,public_model,n,pos,ord FROM ranked
  FULL JOIN unnest($4::bigint[],$5::text[]) WITH ORDINALITY AS promises(group_id,public_model,ord)
  USING (group_id,public_model) WHERE pos<=21 OR ord IS NOT NULL
 ), overrides AS (
  SELECT group_id,min(rate_multiplier)::float8 AS lowest FROM user_group_rate_multipliers
  WHERE group_id=ANY($1) AND rate_multiplier>=0 AND rate_multiplier NOT IN ('NaN'::numeric,'Infinity'::numeric) GROUP BY 1
 ) SELECT id,lowest,public_model,n,pos,ord IS NOT NULL FROM unnest($1::bigint[]) AS products(id)
 LEFT JOIN overrides ON overrides.group_id=id LEFT JOIN models ON models.group_id=id
 ORDER BY id,CASE WHEN pos<=20 THEN pos END,ord`, pq.Array(ids), since, until, pq.Array(groupIDs), pq.Array(names))
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var low sql.NullFloat64
		var model sql.NullString
		var n, pos sql.NullInt64
		var promised bool
		if err := rows.Scan(&id, &low, &model, &n, &pos, &promised); err != nil {
			return err
		}
		if low.Valid {
			inputs[id].UserOverrides = map[int64]float64{0: low.Float64}
		}
		if !pos.Valid && !promised {
			continue // product with neither traffic nor an explicit promise
		}
		r := risks[id]
		if pos.Int64 > 20 {
			r.Partial = true
			if !promised {
				continue // rank 21 is the truncation sentinel
			}
		}
		if len(r.Models) >= limit || strings.TrimSpace(model.String) == "" {
			r.Partial = true
			continue
		}
		// A top-20 model may also be listed beyond the bounded SQL input.
		if !promised && len(overflow[id]) > 0 && !strings.Contains(model.String, "*") {
			promised = slices.ContainsFunc(overflow[id], func(name string) bool { return strings.TrimSpace(name) == model.String })
		}
		r.Models = append(r.Models, service.SupplyModelCoverage{Model: model.String, Requests: n.Int64, Promised: promised})
	}
	return errors.Join(rows.Err(), rows.Close())
}

// Include inbound judge references from plans outside the product and paused
// removals even when their account has since been linked again.
func loadSupplyPlans(ctx context.Context, db sqlQueryer, bindings map[int64]map[int64]bool, risks map[int64]*service.SupplyProductRisks) (map[int64][]service.ScheduledTestPlan, error) {
	const limit = 10000
	rows, err := db.QueryContext(ctx, `SELECT p.account_id,p.model_id,p.enabled,p.auto_recover,p.pelican_config,s.state
 FROM scheduled_test_plans p JOIN accounts a ON a.id=p.account_id LEFT JOIN account_quality_states s ON s.plan_id=p.id
 WHERE a.deleted_at IS NULL AND ((p.enabled AND p.pelican_config->'quality' IS NOT NULL) OR s.plan_id IS NOT NULL)
 ORDER BY p.id LIMIT $1`, limit+1)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	// Traffic may be truncated even when the plans for every displayed
	// model are known. Invalidate account links only for incomplete plans.
	for _, r := range risks {
		r.UnplannedAccounts = make(map[string][]int64)
	}
	plans := map[int64][]service.ScheduledTestPlan{}
	count := 0
	for rows.Next() {
		count++
		if count > limit {
			for _, r := range risks {
				r.Partial = true
				r.UnplannedAccounts = nil
			}
			break
		}
		var plan service.ScheduledTestPlan
		var config, state []byte
		if err := rows.Scan(&plan.AccountID, &plan.ModelID, &plan.Enabled, &plan.AutoRecover, &config, &state); err != nil {
			return nil, err
		}
		cfg, owner, invalid := decodeProcurementRule(config, state)
		plan.PelicanConfig = cfg
		targets := map[int64]bool{}
		for id := range bindings[plan.AccountID] {
			targets[id] = true
		}
		if cfg != nil && cfg.Quality != nil && plan.Enabled {
			q := cfg.Quality
			if q.Judge != nil {
				targets[q.Judge.GroupID] = true
			}
			for _, id := range q.RemoveGroupIDs {
				targets[id] = true
			}
		}
		if owner != nil {
			for _, id := range owner.IsolationGroupIDs {
				targets[id] = true
			}
			for _, g := range owner.Removed {
				targets[g.GroupID] = true
			}
			if owner.Groups != nil {
				for _, g := range owner.Groups.Removed {
					targets[g.GroupID] = true
				}
			}
		}
		if invalid {
			for _, r := range risks {
				r.Partial = true
				r.UnplannedAccounts = nil
			}
		}
		for id := range targets {
			r := risks[id]
			if r == nil {
				continue
			}
			rule := service.ProcurementManagementRule{Enabled: plan.Enabled}
			classifyProcurementRule(id, &rule, plan.AutoRecover, cfg, owner, invalid)
			if rule.Risk == "unknown" {
				invalid = true
				r.Partial = true
				r.UnplannedAccounts = nil
				continue
			}
			if rule.JudgeDependsOnProduct {
				r.JudgeRules++
			}
			if rule.Risk == "membership_conflict" {
				r.ConflictRules++
			}
			if rule.SavedProductOwnership && bindings[plan.AccountID][id] {
				r.ReboundRules++
			}
		}
		if !invalid && plan.Enabled && cfg != nil && cfg.Quality != nil && len(bindings[plan.AccountID]) > 0 {
			plans[plan.AccountID] = append(plans[plan.AccountID], plan)
		}
	}
	return plans, errors.Join(rows.Err(), rows.Close())
}

// ReadSupplyAccountImpact reads only direct product memberships. A procurement
// source may be shared by many products but is not a current assignment.
func (r *groupRepository) ReadSupplyAccountImpact(ctx context.Context, ids []int64, pricing service.ProcurementComponentPriceEvaluator) (*service.SupplyAccountImpact, error) {
	if _, scoped := service.ObserverGroupIDs(ctx); scoped || adminaccess.RestrictedFromContext(ctx) != nil {
		return nil, service.ErrObserverScope
	}
	db, ok := r.sql.(*sql.DB)
	if !ok || db == nil {
		return nil, service.ErrProcurementManagementUnavailable
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	client := entClientForSQLTx(tx)
	out := &service.SupplyAccountImpact{AccountIDs: ids, Products: []service.SupplySwitchProduct{}, Timers: []service.SupplyPendingTimer{}, Conflicts: []service.SupplyMembershipConflict{}}
	settings := service.NewSettingService(NewSettingRepository(client), nil)
	guardGroups, guardWarning := settings.GuardRestoreScope(ctx)
	// Return the individual switch even for a paused or unassigned account.
	// Preserve selection order and reject the entire read if a target vanished.
	chosenRows, err := client.QueryContext(ctx, `SELECT now(),a.id,a.schedulable,a.status,a.type,a.platform,a.parent_account_id,
 EXISTS(SELECT FROM account_token_guard_v2_accounts v WHERE v.account_id=a.id),
 (COALESCE(cardinality($2::bigint[]),0)=0 OR EXISTS(SELECT FROM account_groups ag WHERE ag.account_id=a.id AND ag.group_id=ANY($2))),
 array_remove(ARRAY[
   CASE WHEN m.paused THEN 'performance' END,
   CASE WHEN ai.ai_paused THEN 'ai' END,
   CASE WHEN a.auto_pause_on_expired AND a.expires_at<=now() THEN 'expired' END,
   CASE WHEN a.rate_limit_reset_at>now() THEN 'limited' END,
   CASE WHEN a.overload_until>now() THEN 'overloaded' END,
   CASE WHEN a.temp_unschedulable_until>now() THEN 'cooldown' END
 ],NULL),CASE WHEN cardinality($1::bigint[])=1 THEN
   ARRAY(SELECT ag.group_id FROM account_groups ag WHERE ag.account_id=a.id ORDER BY ag.group_id) END
 FROM unnest($1::bigint[]) WITH ORDINALITY AS chosen(id,ord)
 JOIN accounts a ON a.id=chosen.id AND a.deleted_at IS NULL
 LEFT JOIN account_performance_monitors m ON m.account_id=a.id
 LEFT JOIN ai_ops_controls ai ON ai.account_id=a.id ORDER BY chosen.ord`, pq.Array(ids), pq.Array(guardGroups))
	if err != nil {
		return nil, err
	}
	defer func() { _ = chosenRows.Close() }()
	for chosenRows.Next() {
		var state service.SupplyAccountSwitch
		var a service.Account
		var groups []int64
		var managed, inScope bool
		if err := chosenRows.Scan(&out.ObservedAt, &state.AccountID, &state.Schedulable, &a.Status, &a.Type, &a.Platform, &a.ParentAccountID,
			&managed, &inScope, pq.Array(&state.Holds), pq.Array(&groups)); err != nil {
			return nil, err
		}
		state.Active = a.Status == service.StatusActive
		if inScope && a.LegacyGuardEligible(managed) {
			state.GuardRestore = guardWarning
		}
		if len(ids) == 1 {
			out.GroupIDs = &groups
		}
		out.Switches = append(out.Switches, state)
	}
	if err := errors.Join(chosenRows.Err(), chosenRows.Close()); err != nil {
		return nil, err
	}
	if len(out.Switches) != len(ids) {
		return nil, service.ErrAccountNotFound
	}
	multi, err := settings.APIKeyMultiGroupEnabled(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := client.QueryContext(ctx, supplySalesCTE+`
 SELECT p.id,p.name,count(*) FILTER (WHERE a.id=ANY($2)),
        count(*) FILTER (WHERE a.status='active' AND a.schedulable) AS enabled,
        count(*) FILTER (WHERE a.status='active' AND a.schedulable AND NOT (a.id=ANY($2))) AS after_close,
        count(*) FILTER (WHERE a.status='active' AND (a.schedulable OR a.id=ANY($2))),
        COALESCE(max(p.procurement_management->>'revision') FILTER (WHERE p.procurement_management ? 'scopes'),''),
        COALESCE(max(p.procurement_policy->>'revision'),'')
 FROM products p JOIN account_groups ag ON p.id=ag.group_id JOIN accounts a ON a.id=ag.account_id
 WHERE a.deleted_at IS NULL AND p.id IN (SELECT group_id FROM account_groups WHERE account_id=ANY($2))
 GROUP BY p.id,p.name ORDER BY after_close,enabled DESC,p.id`, multi, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	type reviewTarget struct {
		index              int
		management, policy int64
	}
	var targets []reviewTarget
	for rows.Next() {
		var management, policy string
		var p service.SupplySwitchProduct
		if err := rows.Scan(&p.ID, &p.Name, &p.Selected, &p.Enabled, &p.IfClosed, &p.IfOpened, &management, &policy); err != nil {
			return nil, err
		}
		if p.Enabled > p.IfClosed && management != "" && policy != "" {
			m, mErr := strconv.ParseInt(management, 10, 64)
			v, vErr := strconv.ParseInt(policy, 10, 64)
			if mErr == nil && vErr == nil && m > 0 && v > 0 {
				targets = append(targets, reviewTarget{len(out.Products), m, v})
			}
		}
		out.Products = append(out.Products, p)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if err := loadPendingSupplyTimers(ctx, client, out); err != nil {
		return nil, err
	}
	if err := loadSupplyMembershipConflicts(ctx, client, out); err != nil {
		return nil, err
	}
	// The optional evidence review is last: a canceled PostgreSQL query may
	// abort this read-only transaction. In that case retain the completed
	// switch/timer snapshot, but never publish the interrupted model result.
	if len(targets) > 0 {
		budget, stop := context.WithTimeout(ctx, 2*time.Second)
		defer stop()
		selected := make(map[int64]bool, len(ids))
		for _, id := range ids {
			selected[id] = true
		}
		options := service.ProcurementManagementEvidence{
			ReviewSaved: true, Pricing: pricing,
			// Local aliases only: never contact Redis or claim available capacity.
			ObserveKeyCapacity: func(ctx context.Context, accounts []service.Account) map[int64]service.UpstreamKeyCapacity {
				return service.ObserveAccountUpstreamKeyCapacity(ctx, nil, accounts)
			},
		}
		for _, target := range targets {
			if budget.Err() != nil {
				break
			}
			p := &out.Products[target.index]
			view, err := buildProcurementManagementPreview(budget, tx, p.ID, nil, out.ObservedAt, options)
			if err == nil && view != nil && budget.Err() == nil {
				p.ObserveModelLoss(view, target.management, target.policy, selected, view.ReadCompletedAt)
			}
		}
		var completed time.Time
		if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&completed); err != nil || completed.Before(out.ObservedAt) {
			for i := range out.Products {
				out.Products[i].Models = nil
			}
			return out, ctx.Err()
		}
		for i, p := range out.Products {
			if p.Models != nil && !p.Models.ExpiresAt.After(completed) {
				out.Products[i].Models = nil
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func loadPendingSupplyTimers(ctx context.Context, db sqlQueryer, out *service.SupplyAccountImpact) error {
	rows, err := db.QueryContext(ctx, `SELECT account_id,action,recurrence,execute_at FROM account_schedulable_timers
 WHERE account_id=ANY($1) AND status='pending' ORDER BY execute_at,account_id,action`, pq.Array(out.AccountIDs))
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var timer service.SupplyPendingTimer
		if err := rows.Scan(&timer.AccountID, &timer.Action, &timer.Recurrence, &timer.ExecuteAt); err != nil {
			return err
		}
		out.Timers = append(out.Timers, timer)
	}
	return errors.Join(rows.Err(), rows.Close())
}

func loadSupplyMembershipConflicts(ctx context.Context, db sqlQueryer, out *service.SupplyAccountImpact) error {
	// Current membership is decisive even if its timestamp was preserved by a
	// restore. A saved membership's created_at is NOT the time it was removed.
	rows, err := db.QueryContext(ctx, `SELECT p.id,p.account_id,s.state,COALESCE(m.joined,'{}'::jsonb)
 FROM scheduled_test_plans p JOIN account_quality_states s ON s.plan_id=p.id
 LEFT JOIN (SELECT account_id,jsonb_object_agg(group_id::text,created_at) AS joined
   FROM account_groups WHERE account_id=ANY($1) GROUP BY account_id) m ON m.account_id=p.account_id
 WHERE p.account_id=ANY($1) ORDER BY p.account_id,p.id`, pq.Array(out.AccountIDs))
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var accountID, planID int64
		var raw, current []byte
		if err := rows.Scan(&planID, &accountID, &raw, &current); err != nil {
			return err
		}
		_, state, invalid := decodeProcurementRule(nil, raw)
		if invalid || state == nil {
			out.HistoryIncomplete = true
			continue
		}
		var rule service.ProcurementManagementRule
		classifyProcurementRule(0, &rule, false, nil, state, false)
		if rule.Risk == "unknown" {
			out.HistoryIncomplete = true
			continue
		}
		ids, removedAt, incomplete := state.savedRemovalIDs(accountID, out.ObservedAt)
		out.HistoryIncomplete = out.HistoryIncomplete || incomplete
		if len(ids) == 0 {
			continue
		}
		var joined map[int64]time.Time
		if err := json.Unmarshal(current, &joined); err != nil {
			return err
		}
		for _, id := range ids {
			if at, ok := joined[id]; ok {
				out.Conflicts = append(out.Conflicts, service.SupplyMembershipConflict{AccountID: accountID, PlanID: planID, GroupID: id, JoinedAt: at, RemovedAt: removedAt})
			}
		}
	}
	return errors.Join(rows.Err(), rows.Close())
}
