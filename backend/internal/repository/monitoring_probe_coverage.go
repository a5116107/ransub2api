package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

const monitoringCoverageInventoryLimit = 10000

func (r *monitoringProbeBudgetRepository) PreviewCoverage(ctx context.Context, settings service.MonitoringProbeBudgetSettings, drafts ...*service.MonitoringProbePlanDraft) (*service.MonitoringProbeCoverage, error) {
	if err := settings.Validate(); err != nil {
		return nil, err
	}
	if len(drafts) > 1 || len(drafts) == 1 && drafts[0] == nil {
		return nil, service.ErrMonitoringProbePlanDraft
	}
	if len(drafts) == 1 {
		if _, scoped := service.ObserverGroupIDs(ctx); scoped || adminaccess.FromContext(ctx) != nil {
			return nil, service.ErrObserverScope
		}
		if _, err := drafts[0].Plan(time.Now()); err != nil {
			return nil, err
		}
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	current, err := loadMonitoringProbeBudgetSettings(ctx, tx, "")
	if err != nil {
		return nil, err
	}
	if settings.Revision != current.Revision {
		return nil, service.ErrMonitoringProbeBudgetConflict
	}
	result, err := compileMonitoringProbeCoverage(ctx, tx, settings, nil, drafts...)
	if err != nil {
		return nil, err
	}
	return result, tx.Commit()
}

// Preview and saving read the same inventory/settings contract. No network
// requests, leases, counters or account observations are changed here.
func loadMonitoringProbeCoverage(ctx context.Context, tx sqlQueryer, settings service.MonitoringProbeBudgetSettings) (*service.MonitoringProbeCoverage, error) {
	return compileMonitoringProbeCoverage(ctx, tx, settings, nil)
}

type monitoringProbeCoverageInventory struct {
	billing        service.UpstreamBillingProbeSettings
	accounts       []service.MonitoringProbeCoverageAccount
	complete       bool
	plans          []service.MonitoringProbeCoveragePlan
	plansComplete  bool
	candy          []service.ChannelMonitorV2CandyProbe
	candyComplete  bool
	active         []service.ChannelMonitor
	activeComplete bool
	observedAt     time.Time
}

func (i *monitoringProbeCoverageInventory) compile(settings service.MonitoringProbeBudgetSettings, plans []service.MonitoringProbeCoveragePlan, complete bool) *service.MonitoringProbeCoverage {
	return service.CompileMonitoringProbeCoverage(settings, i.billing, i.accounts, i.complete, plans, complete, i.candy, i.candyComplete, i.active, i.activeComplete, i.observedAt)
}

func loadMonitoringProbeCoverageInventory(ctx context.Context, tx sqlQueryer, override *service.UpstreamBillingProbeSettings) (*monitoringProbeCoverageInventory, error) {
	var raw string
	err := scanSingleRow(ctx, tx, `SELECT value FROM settings WHERE key=$1`, []any{service.SettingKeyUpstreamBillingProbeSettings}, &raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	billing, err := service.ParseUpstreamBillingProbeSettings(raw)
	if err != nil {
		return nil, err
	}
	if override != nil {
		billing = override
	}
	rows, err := tx.QueryContext(ctx, `SELECT a.id,a.platform,a.type,a.status,a.credentials,a.extra,a.proxy_id,
 COALESCE(b.account_fingerprint,''),COALESCE(p.id,0),COALESCE(p.site_url,''),COALESCE(p.upstream_user_id,0) FROM accounts a
 LEFT JOIN new_api_account_bindings b ON b.account_id=a.id
 LEFT JOIN new_api_site_authorizations p ON p.id=b.authorization_id
 WHERE a.deleted_at IS NULL AND a.status='active' AND a.type='apikey'
 AND a.extra @> '{"upstream_billing_probe_enabled":true}'::jsonb
 ORDER BY a.id LIMIT $1`, monitoringCoverageInventoryLimit+1)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	accounts := make([]service.MonitoringProbeCoverageAccount, 0)
	complete := true
	for rows.Next() {
		if len(accounts) == monitoringCoverageInventoryLimit {
			complete = false
			break
		}
		var target service.MonitoringProbeCoverageAccount
		var credentials, extra []byte
		var proxyID sql.NullInt64
		a := &target.Account
		if err := rows.Scan(&a.ID, &a.Platform, &a.Type, &a.Status, &credentials, &extra, &proxyID, &target.NewAPIBindingIdentity,
			&target.NewAPIAuthorizationID, &target.NewAPIAuthorizationSite, &target.NewAPIAuthorizationUserID); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(credentials, &a.Credentials); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(extra, &a.Extra); err != nil {
			return nil, err
		}
		if proxyID.Valid {
			a.ProxyID = &proxyID.Int64
		}
		accounts = append(accounts, target)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	plans, plansComplete, err := loadMonitoringCoveragePlans(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err := loadMonitoringCoverageJudges(ctx, tx, plans); err != nil {
		return nil, err
	}
	if err := loadMonitoringCoverageGroupPools(ctx, tx, plans); err != nil {
		return nil, err
	}
	candy, candyComplete, err := loadMonitoringCoverageCandy(ctx, tx)
	if err != nil {
		return nil, err
	}
	active, activeComplete, err := loadMonitoringCoverageActive(ctx, tx)
	if err != nil {
		return nil, err
	}
	var now time.Time
	if err := scanSingleRow(ctx, tx, `SELECT clock_timestamp()`, nil, &now); err != nil {
		return nil, err
	}
	return &monitoringProbeCoverageInventory{billing: *billing, accounts: accounts, complete: complete, plans: plans, plansComplete: plansComplete, candy: candy, candyComplete: candyComplete, active: active, activeComplete: activeComplete, observedAt: now}, nil
}

// A different label or retention setting doesn't change the scheduled probe.
// Use the full typed configuration, not just model and cadence: checks may
// target different capabilities, judges, tiers, or channels.
func matchingMonitoringSchedule(plan *service.ScheduledTestPlan, existing *service.MonitoringProbeCoveragePlan) bool {
	saved := &existing.Plan
	if existing.Group || !plan.Enabled || !saved.Enabled || plan.AccountID != saved.AccountID || plan.ModelID != saved.ModelID || plan.CronExpression != saved.CronExpression {
		return false
	}
	if plan.PelicanConfig == nil || saved.PelicanConfig == nil {
		return plan.PelicanConfig == saved.PelicanConfig
	}
	a, b := *plan.PelicanConfig, *saved.PelicanConfig
	a.RuleName, b.RuleName = "", ""
	return reflect.DeepEqual(a, b)
}

func compileMonitoringProbeCoverage(ctx context.Context, tx sqlQueryer, settings service.MonitoringProbeBudgetSettings, override *service.UpstreamBillingProbeSettings, drafts ...*service.MonitoringProbePlanDraft) (*service.MonitoringProbeCoverage, error) {
	inventory, err := loadMonitoringProbeCoverageInventory(ctx, tx, override)
	if err != nil {
		return nil, err
	}
	plans, plansComplete, now := inventory.plans, inventory.plansComplete, inventory.observedAt
	compile := func(plans []service.MonitoringProbeCoveragePlan, complete bool) *service.MonitoringProbeCoverage {
		return inventory.compile(settings, plans, complete)
	}

	baseline := compile(plans, plansComplete)
	if len(drafts) == 0 {
		return baseline, nil
	}
	draft := drafts[0]
	plan, err := draft.Plan(now)
	if err != nil {
		return nil, err
	}
	var judgeGroupID int64
	if cfg := plan.PelicanConfig; plan.Enabled && cfg != nil && cfg.Quality != nil && cfg.Quality.Judge != nil {
		judgeGroupID = cfg.Quality.Judge.GroupID
	}
	// Read the account and the optional grader's group once in this snapshot.
	// Do not load credentials for a disabled plan or repeat the group's model
	// list for every member of the shared coverage inventory.
	var raw, allowlist []byte
	var group service.Group
	err = scanSingleRow(ctx, tx, `SELECT CASE WHEN $2 THEN jsonb_build_object('ID',a.id,'Platform',a.platform,'Type',a.type,
 'Credentials',a.credentials,'Extra',a.extra,'ParentAccountID',a.parent_account_id) END,
 COALESCE(g.status,''),COALESCE(g.model_allowlist,'{}')
 FROM accounts a LEFT JOIN groups g ON g.id=$3 AND g.deleted_at IS NULL
 WHERE a.id=$1 AND a.deleted_at IS NULL`, []any{draft.AccountID, plan.Enabled, judgeGroupID}, &raw, &group.Status, &allowlist)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrAccountNotFound
	}
	if err != nil {
		return nil, err
	}
	if draft.PlanID != 0 {
		var imported bool
		err := scanSingleRow(ctx, tx, `SELECT COALESCE(pelican_config#>>'{quality,action}','')=$3
 FROM scheduled_test_plans WHERE id=$1 AND account_id=$2`, []any{draft.PlanID, draft.AccountID, service.QualityActionOpenAITwoFAAdmission}, &imported)
		if errors.Is(err, sql.ErrNoRows) || imported {
			return nil, service.ErrMonitoringProbePlanDraft
		}
		if err != nil {
			return nil, err
		}
	}
	// Replace only this account plan. Numeric group-plan IDs use a different
	// namespace; paused originals may not be present in the enabled inventory.
	proposed := make([]service.MonitoringProbeCoveragePlan, 0, len(plans)+1)
	matches := 0
	for i := range plans {
		existing := &plans[i]
		if draft.PlanID != 0 && !existing.Group && existing.Plan.ID == draft.PlanID {
			continue
		}
		if matchingMonitoringSchedule(plan, existing) {
			matches++
		}
		proposed = append(proposed, *existing)
	}
	var judgeWarning string
	if plan.Enabled {
		var account service.Account
		if err := json.Unmarshal(raw, &account); err != nil {
			return nil, err
		}
		proposed = append(proposed, service.MonitoringProbeCoveragePlan{Plan: *plan, Account: &account})
		target := proposed[len(proposed)-1:]
		if err := loadMonitoringCoverageJudges(ctx, tx, target); err != nil {
			return nil, err
		}
		if pool := target[0].JudgeGroup; pool != nil {
			group.ID = judgeGroupID
			if err := json.Unmarshal(allowlist, &group.ModelAllowlist); err != nil {
				return nil, err
			}
			pool.Group = &group
		}
		judgeWarning = target[0].DraftJudgeWarning()
	}
	result := compile(proposed, plansComplete && len(proposed) <= monitoringCoverageInventoryLimit)
	result.PlanChange = &service.MonitoringProbePlanChange{Version: 1, PlanID: draft.PlanID, AccountID: draft.AccountID, Enabled: draft.Enabled,
		MatchingSchedules: matches, JudgeWarning: judgeWarning, EvidenceCadence: service.AssessMonitoringProbeEvidenceCadence(plan, now),
		CurrentMinimumRequestsPerDay: baseline.MinimumTotalRequestsPerDay, ProposedMinimumRequestsPerDay: result.MinimumTotalRequestsPerDay,
		DeltaMinimumRequestsPerDay: result.MinimumTotalRequestsPerDay - baseline.MinimumTotalRequestsPerDay}
	return result, nil
}

func loadMonitoringCoverageRuntime(ctx context.Context, tx sqlQueryer) (service.ChannelMonitorRuntime, error) {
	rows, err := tx.QueryContext(ctx, `SELECT key,value FROM settings WHERE key IN ($1,$2)`,
		service.SettingKeyChannelMonitorEnabled, service.SettingKeyChannelMonitorMode)
	if err != nil {
		return service.ChannelMonitorRuntime{}, err
	}
	values := make(map[string]string, 2)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			_ = rows.Close()
			return service.ChannelMonitorRuntime{}, err
		}
		values[key] = value
	}
	err = errors.Join(rows.Err(), rows.Close())
	return service.ParseChannelMonitorRuntime(values), err
}

func loadMonitoringCoverageActive(ctx context.Context, tx sqlQueryer) ([]service.ChannelMonitor, bool, error) {
	runtime, err := loadMonitoringCoverageRuntime(ctx, tx)
	if err != nil || !runtime.ActiveProbesAllowed() {
		return nil, err == nil, err
	}
	// Opaque ciphertext binds the internal fingerprint evidence to the same
	// config. No decryption or credential/endpoint identities enter the response.
	rows, err := tx.QueryContext(ctx, `SELECT provider,check_mode,primary_model,extra_models,interval_seconds,jitter_seconds,endpoint,api_mode,api_key_encrypted,extra_headers
 FROM channel_monitors WHERE enabled ORDER BY id LIMIT $1`, monitoringCoverageInventoryLimit+1)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	monitors := make([]service.ChannelMonitor, 0)
	complete := true
	for rows.Next() {
		if len(monitors) == monitoringCoverageInventoryLimit {
			complete = false
			break
		}
		var monitor service.ChannelMonitor
		var models, headers []byte
		if err := rows.Scan(&monitor.Provider, &monitor.CheckMode, &monitor.PrimaryModel, &models, &monitor.IntervalSeconds, &monitor.JitterSeconds, &monitor.Endpoint,
			&monitor.APIMode, &monitor.APIKey, &headers); err != nil {
			return nil, false, err
		}
		if err := json.Unmarshal(models, &monitor.ExtraModels); err != nil {
			return nil, false, err
		}
		if err := json.Unmarshal(headers, &monitor.ExtraHeaders); err != nil {
			return nil, false, err
		}
		if raw := monitor.ExtraHeaders[service.ChannelMonitorBudgetCredentialScopeMetadataKey]; len(raw) <= 4096 && raw != "" {
			if err := json.Unmarshal([]byte(raw), &monitor.BudgetCredentialScope); err != nil {
				monitor.BudgetCredentialScope = nil
			}
		}
		delete(monitor.ExtraHeaders, service.ChannelMonitorBudgetCredentialScopeMetadataKey)
		delete(monitor.ExtraHeaders, service.ChannelMonitorDuplicateOperationIDMetadataKey)
		monitor.Enabled = true
		monitors = append(monitors, monitor)
	}
	return monitors, complete, rows.Err()
}

func validateMonitoringCoverageActiveWrite(ctx context.Context, tx sqlQueryer, enabled bool) error {
	if !enabled {
		return nil
	}
	monitors, complete, err := loadMonitoringCoverageActive(ctx, tx)
	if err != nil || (len(monitors) == 0 && complete) {
		return err
	}
	return validateMonitoringCoveragePlanWrite(ctx, tx, true)
}

func validateMonitoringCoverageRuntimeWrite(ctx context.Context, tx sqlQueryer) error {
	if err := validateMonitoringCoverageActiveWrite(ctx, tx, true); err != nil {
		return err
	}
	return validateMonitoringCoverageCandyWrite(ctx, tx)
}

func loadMonitoringCoverageCandy(ctx context.Context, tx sqlQueryer) ([]service.ChannelMonitorV2CandyProbe, bool, error) {
	runtime, err := loadMonitoringCoverageRuntime(ctx, tx)
	if err != nil {
		return nil, false, err
	}
	if !runtime.V2Active() {
		return nil, true, nil
	}
	var cfg service.ChannelMonitorV2Config
	var platforms, probes []byte
	err = scanSingleRow(ctx, tx, `SELECT enabled,platforms,group_ids,candy_probes FROM channel_monitor_v2_config WHERE id=1`,
		nil, &cfg.Enabled, &platforms, pq.Array(&cfg.GroupIDs), &probes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !cfg.Enabled {
		return nil, true, nil
	}
	if err := json.Unmarshal(platforms, &cfg.Platforms); err != nil {
		return nil, false, err
	}
	if err := json.Unmarshal(probes, &cfg.CandyProbes); err != nil {
		return nil, false, err
	}
	complete := len(cfg.CandyProbes) <= monitoringCoverageInventoryLimit
	if !complete {
		cfg.CandyProbes = cfg.CandyProbes[:monitoringCoverageInventoryLimit]
	}
	ids := make([]int64, 0, len(cfg.CandyProbes))
	for _, probe := range cfg.CandyProbes {
		ids = append(ids, probe.GroupID)
	}
	if len(ids) == 0 {
		return nil, complete, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,platform,status FROM groups WHERE id=ANY($1) AND deleted_at IS NULL`, pq.Array(ids))
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	groups := make(map[int64]*service.Group)
	for rows.Next() {
		group := new(service.Group)
		if err := rows.Scan(&group.ID, &group.Platform, &group.Status); err != nil {
			return nil, false, err
		}
		groups[group.ID] = group
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	active := make([]service.ChannelMonitorV2CandyProbe, 0, len(cfg.CandyProbes))
	for _, probe := range cfg.CandyProbes {
		if cfg.CandyProbeAllowed(probe, groups[probe.GroupID]) {
			active = append(active, probe)
		}
	}
	return active, complete, nil
}

func validateMonitoringCoverageCandyWrite(ctx context.Context, tx sqlQueryer) error {
	// Explicitly disabling V2/the site switch or leaving its exclusive mode is
	// a repair path, even when other legacy schedules already exceed capacity.
	probes, complete, err := loadMonitoringCoverageCandy(ctx, tx)
	if err != nil || (len(probes) == 0 && complete) {
		return err
	}
	return validateMonitoringCoveragePlanWrite(ctx, tx, true)
}

func loadMonitoringCoveragePlans(ctx context.Context, tx sqlQueryer) ([]service.MonitoringProbeCoveragePlan, bool, error) {
	// Disabled/deleted owners do not become free coverage. Account tests also
	// run for temporarily disabled accounts as part of their recovery rules.
	rows, err := tx.QueryContext(ctx, `SELECT p.id,p.model_id,p.cron_expression,p.pelican_config,p.next_run_at,false AS is_group,0::bigint AS owner_group,
 jsonb_build_object('ID',a.id,'Platform',a.platform,'Type',a.type,'Credentials',a.credentials,'Extra',a.extra,'ParentAccountID',a.parent_account_id) AS account_scope
 FROM scheduled_test_plans p JOIN accounts a ON a.id=p.account_id
 WHERE p.enabled AND a.deleted_at IS NULL
 UNION ALL
 SELECT p.id,p.model_id,p.cron_expression,p.pelican_config,p.next_run_at,true AS is_group,p.group_id AS owner_group,NULL::jsonb AS account_scope
 FROM pelican_group_test_plans p JOIN groups g ON g.id=p.group_id
 WHERE p.enabled AND g.deleted_at IS NULL AND g.status='active'
 ORDER BY is_group,id LIMIT $1`, monitoringCoverageInventoryLimit+1)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	plans := make([]service.MonitoringProbeCoveragePlan, 0)
	complete := true
	for rows.Next() {
		if len(plans) == monitoringCoverageInventoryLimit {
			complete = false
			break
		}
		var target service.MonitoringProbeCoveragePlan
		var config, account []byte
		var groupID int64
		if err := rows.Scan(&target.Plan.ID, &target.Plan.ModelID, &target.Plan.CronExpression, &config, &target.Plan.NextRunAt, &target.Group, &groupID, &account); err != nil {
			return nil, false, err
		}
		if target.Group {
			target.AnswerGroup = &service.MonitoringProbeCoveragePool{ID: groupID}
		}
		if len(config) > 0 {
			if err := json.Unmarshal(config, &target.Plan.PelicanConfig); err != nil {
				return nil, false, err
			}
		}
		if len(account) > 0 {
			if err := json.Unmarshal(account, &target.Account); err != nil {
				return nil, false, err
			}
			target.Plan.AccountID = target.Account.ID
		}
		target.Plan.Enabled = true
		plans = append(plans, target)
	}
	return plans, complete, rows.Err()
}

func loadMonitoringCoverageJudges(ctx context.Context, tx sqlQueryer, plans []service.MonitoringProbeCoveragePlan) error {
	groups := make(map[int64]*service.MonitoringProbeCoveragePool)
	ids := make([]int64, 0)
	var jev *service.ContentModerationConfig
	jevLoaded := false
	for i := range plans {
		target := &plans[i]
		cfg := target.Plan.PelicanConfig
		if target.Group || cfg == nil || cfg.Quality == nil || cfg.Quality.Judge == nil {
			continue
		}
		judge := cfg.Quality.Judge
		if judge.Kind == "jev" {
			if !jevLoaded {
				var err error
				jev, err = loadMonitoringCoverageJev(ctx, tx)
				if err != nil {
					return err
				}
				jevLoaded = true
			}
			target.JevConfig = jev
			continue
		}
		if (judge.Kind != "" && judge.Kind != "llm") || judge.GroupID <= 0 {
			continue
		}
		if groups[judge.GroupID] == nil {
			groups[judge.GroupID] = &service.MonitoringProbeCoveragePool{ID: judge.GroupID, Complete: true}
			ids = append(ids, judge.GroupID)
		}
		target.JudgeGroup = groups[judge.GroupID]
	}
	if len(ids) == 0 {
		return nil
	}
	// Include paused/unsupported members: they may recover before the next
	// cycle. A partial inventory can never prove an unavoidable shared scope.
	rows, err := tx.QueryContext(ctx, `SELECT ag.group_id,jsonb_build_object('ID',a.id,'Platform',a.platform,'Type',a.type,
 'Credentials',a.credentials,'Extra',a.extra,'ParentAccountID',a.parent_account_id)
 FROM account_groups ag JOIN accounts a ON a.id=ag.account_id
 JOIN groups g ON g.id=ag.group_id
 WHERE ag.group_id=ANY($1) AND a.deleted_at IS NULL AND g.deleted_at IS NULL
 ORDER BY ag.group_id,a.id LIMIT $2`, pq.Array(ids), monitoringCoverageInventoryLimit+1)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	count := 0
	for rows.Next() {
		if count == monitoringCoverageInventoryLimit {
			for _, group := range groups {
				group.Complete = false
			}
			break
		}
		var group int64
		var raw []byte
		if err := rows.Scan(&group, &raw); err != nil {
			return err
		}
		var account service.Account
		if err := json.Unmarshal(raw, &account); err != nil {
			return err
		}
		groups[group].Accounts = append(groups[group].Accounts, account)
		count++
	}
	return rows.Err()
}

// Shared budgets cannot assume every runner has the caller's run mode or a
// warm snapshot. Native platform inventories cover both standard/simple and
// cache/DB paths; neutral gateway memberships invalidate native scope proofs.
func loadMonitoringCoverageGroupPools(ctx context.Context, tx sqlQueryer, plans []service.MonitoringProbeCoveragePlan) error {
	pools := make(map[int64]*service.MonitoringProbeCoveragePool)
	var ids []int64
	for i := range plans {
		p := &plans[i]
		if !p.Group || p.AnswerGroup == nil || p.AnswerGroup.ID <= 0 {
			continue
		}
		id := p.AnswerGroup.ID
		if pools[id] == nil {
			pools[id] = &service.MonitoringProbeCoveragePool{ID: id, Complete: true}
			ids = append(ids, id)
		}
		p.AnswerGroup = pools[id]
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,platform,status,claude_code_only,fallback_group_id,require_oauth_only FROM groups WHERE id=ANY($1) AND deleted_at IS NULL`, pq.Array(ids))
	if err != nil {
		return err
	}
	for rows.Next() {
		g := new(service.Group)
		var fallback sql.NullInt64
		if err = rows.Scan(&g.ID, &g.Platform, &g.Status, &g.ClaudeCodeOnly, &fallback, &g.RequireOAuthOnly); err != nil {
			_ = rows.Close()
			return err
		}
		if fallback.Valid {
			g.FallbackGroupID = &fallback.Int64
		}
		pools[g.ID].Group = g
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	platforms := make(map[string]bool)
	for _, pool := range pools {
		g := pool.Group
		if g == nil || g.ClaudeCodeOnly || g.RequireOAuthOnly || g.FallbackGroupID != nil {
			continue
		}
		switch g.Platform {
		case service.PlatformOpenAI, service.PlatformAnthropic, service.PlatformGemini:
			platforms[g.Platform] = true
			if g.Platform != service.PlatformOpenAI {
				platforms[service.PlatformAntigravity] = true
			}
		}
	}
	if len(platforms) == 0 {
		return nil
	}
	names := make([]string, 0, len(platforms))
	for name := range platforms {
		names = append(names, name)
	}
	rows, err = tx.QueryContext(ctx, `SELECT jsonb_build_object('ID',a.id,'Platform',a.platform,'Type',a.type,'Credentials',a.credentials,'Extra',a.extra,'ParentAccountID',a.parent_account_id)
 FROM accounts a WHERE a.deleted_at IS NULL AND a.platform=ANY($1) AND a.type<>'gateway' AND a.platform<>'gateway'
 ORDER BY a.id LIMIT $2`, pq.Array(names), monitoringCoverageInventoryLimit+1)
	if err != nil {
		return err
	}
	byPlatform := make(map[string][]service.Account)
	count := 0
	complete := true
	for rows.Next() {
		if count == monitoringCoverageInventoryLimit {
			complete = false
			break
		}
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			_ = rows.Close()
			return err
		}
		var a service.Account
		if err = json.Unmarshal(raw, &a); err != nil {
			_ = rows.Close()
			return err
		}
		byPlatform[a.Platform] = append(byPlatform[a.Platform], a)
		count++
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	// Reuse one backing candidate slice per native family. The compiler caches
	// by immutable slice identity/model, not by each sales-group pointer.
	for _, platform := range []string{service.PlatformAnthropic, service.PlatformGemini} {
		if len(byPlatform[service.PlatformAntigravity]) > 0 {
			byPlatform[platform] = append(byPlatform[platform], byPlatform[service.PlatformAntigravity]...)
		}
	}
	for _, p := range pools {
		p.Complete = complete
		if p.Group != nil {
			p.Accounts = byPlatform[p.Group.Platform]
		}
	}
	rows, err = tx.QueryContext(ctx, `SELECT DISTINCT ag.group_id
 FROM account_groups ag JOIN accounts a ON a.id=ag.account_id WHERE ag.group_id=ANY($1) AND a.deleted_at IS NULL AND (a.type='gateway' OR a.platform='gateway')
 ORDER BY ag.group_id LIMIT $2`, pq.Array(ids), monitoringCoverageInventoryLimit+1)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if count == monitoringCoverageInventoryLimit {
			for _, p := range pools {
				p.Complete = false
			}
			break
		}
		var id int64
		if err = rows.Scan(&id); err != nil {
			return err
		}
		// A gateway's final route is opaque. Withhold the native scope proof
		// without copying its shared account array or reading gateway secrets.
		pools[id].Complete = false
		count++
	}
	return rows.Err()
}

func loadMonitoringCoverageJev(ctx context.Context, tx sqlQueryer) (*service.ContentModerationConfig, error) {
	rows, err := tx.QueryContext(ctx, `SELECT key,value FROM settings WHERE key IN ($1,$2)`, service.SettingKeyContentModerationConfig, service.SettingKeyRiskControlEnabled)
	if err != nil {
		return nil, err
	}
	values := make(map[string]string, 2)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			_ = rows.Close()
			return nil, err
		}
		values[key] = value
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	cfg, _ := service.ParseQualityJevConfig(values[service.SettingKeyContentModerationConfig], values[service.SettingKeyRiskControlEnabled] == "true")
	return cfg, nil
}

func validateMonitoringCoverageJevWrite(ctx context.Context, tx sqlQueryer) error {
	cfg, err := loadMonitoringCoverageJev(ctx, tx)
	if err != nil || cfg == nil {
		return err // Explicitly disabling risk/JEV remains a repair path.
	}
	var active bool
	if err := scanSingleRow(ctx, tx, `SELECT EXISTS(SELECT 1 FROM scheduled_test_plans p JOIN accounts a ON a.id=p.account_id
 WHERE p.enabled AND a.deleted_at IS NULL AND p.pelican_config#>>'{quality,judge,kind}'='jev')`, nil, &active); err != nil || !active {
		return err
	}
	return validateMonitoringCoveragePlanWrite(ctx, tx, true)
}

func validateMonitoringCoveragePlanWrite(ctx context.Context, tx sqlQueryer, enabled bool) error {
	// Disabling a plan remains a valid repair even when other old settings
	// already exceed capacity. Callers hold the shared lock before writing.
	if !enabled {
		return nil
	}
	settings, err := loadMonitoringProbeBudgetSettings(ctx, tx, "")
	if err != nil {
		return err
	}
	if !settings.Enabled {
		return nil
	}
	coverage, err := loadMonitoringProbeCoverage(ctx, tx, settings)
	if err != nil {
		return err
	}
	return coverage.ValidateSave()
}

func lockMonitoringCoveragePlanWrite(ctx context.Context, tx sqlExecutor) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, monitoringProbeBudgetLockID)
	return err
}

// The production runner's interval write uses the same short lock as policy
// saves/admission so two individually valid concurrent edits cannot combine
// into a budget/interval pair that this compiler already proves impossible.
func (r *monitoringProbeBudgetRepository) SaveBillingProbeSettings(ctx context.Context, billing service.UpstreamBillingProbeSettings) error {
	if err := billing.Validate(); err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, monitoringProbeBudgetLockID); err != nil {
		return err
	}
	settings, err := loadMonitoringProbeBudgetSettings(ctx, tx, "FOR SHARE")
	if err != nil {
		return err
	}
	coverage, err := compileMonitoringProbeCoverage(ctx, tx, settings, &billing)
	if err != nil {
		return err
	}
	// Disabling either enforcement or the runner must remain possible. An
	// enabled runner still has its fixed throughput even in observe-only mode.
	coverage.CanSave = !billing.Enabled || len(coverage.BlockingReasons) == 0
	if err := coverage.ValidateSave(); err != nil {
		return err
	}
	raw, err := json.Marshal(billing)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO settings(key,value,updated_at) VALUES($1,$2,NOW())
 ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value,updated_at=EXCLUDED.updated_at`, service.SettingKeyUpstreamBillingProbeSettings, string(raw)); err != nil {
		return err
	}
	return tx.Commit()
}
