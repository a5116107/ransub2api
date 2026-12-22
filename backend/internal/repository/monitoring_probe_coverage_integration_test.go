//go:build integration

package repository

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestMonitoringProbeCoverageNativeProtocolScopesPostgres(t *testing.T) {
	for _, provider := range []struct {
		platform, protocol string
		calls              int64
	}{
		{service.PlatformKimi, service.APIProtocolAdaptive, 3},
		{service.PlatformKimi, service.APIProtocolChatCompletions, 2},
		{service.PlatformZhipu, service.APIProtocolAnthropic, 2},
		{service.PlatformDeepseek, service.APIProtocolResponses, 2},
	} {
		for _, scope := range []string{"site", "key"} {
			t.Run(provider.platform+"/"+provider.protocol+"/"+scope, func(t *testing.T) {
				db, _ := newBillingAuditDatabase(t)
				ctx := t.Context()
				bases := map[string]any{service.APIProtocolChatCompletions: "https://adaptive-scope.invalid/tenant/v1", service.APIProtocolAnthropic: "https://adaptive-scope.invalid/tenant/v1", service.APIProtocolResponses: "https://adaptive-scope.invalid/tenant/v1"}
				if scope == "key" {
					bases[service.APIProtocolAnthropic], bases[service.APIProtocolResponses] = "https://adaptive-scope.invalid/messages/v1", "https://adaptive-scope.invalid/responses/v1"
				}
				credentials, err := json.Marshal(map[string]any{"api_protocol": provider.protocol, "base_url": "https://adaptive-scope.invalid/tenant/v1", "api_key": "adaptive-scope-private", "api_base_urls": bases})
				require.NoError(t, err)
				var account int64
				require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials) VALUES('adaptive-scope',$1,'apikey',$2) RETURNING id`, provider.platform, string(credentials)).Scan(&account))
				budget := NewMonitoringProbeBudgetRepository(db)
				policy := monitoringBudgetPolicy()
				policy.RequestsPerDay, policy.RequestsPerMinute, policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute, policy.RecoveryReservePercent = 100000, 100, 10, 10, 0
				policy, err = budget.SaveSettings(ctx, policy)
				require.NoError(t, err)
				native := service.NewScheduledTestService(NewScheduledTestPlanRepository(db), nil)
				input := &service.ScheduledTestPlan{AccountID: account, ModelID: "model-0", CronExpression: "* * * * *", Enabled: true, MaxResults: 50}
				if provider.protocol != service.APIProtocolAdaptive {
					input.PelicanConfig = &service.PelicanTestConfig{QuestionKind: "pelican", Prompt: "draw", ReasoningEffort: "low", ParallelCount: int(provider.calls)}
				}
				plan, err := native.CreatePlan(ctx, input)
				require.NoError(t, err)
				before, err := native.GetPlan(ctx, plan.ID)
				require.NoError(t, err)
				scarce := policy
				if scope == "site" {
					scarce.SiteRequestsPerMinute = provider.calls - 1
				} else {
					scarce.KeyRequestsPerMinute = provider.calls - 1
				}
				view, err := budget.PreviewCoverage(ctx, scarce)
				require.NoError(t, err)
				require.EqualValues(t, 1440*provider.calls, view.MinimumScheduledRequests)
				require.EqualValues(t, 1440*provider.calls, view.PeriodicSites.ScheduledRequestsPerDay)
				require.EqualValues(t, 1440*provider.calls, view.PeriodicCredentials.ScheduledAttributionsPerDay)
				require.Zero(t, view.PeriodicSites.UnresolvedScheduledTargets)
				require.Zero(t, view.PeriodicCredentials.UnresolvedScheduledTargets)
				require.False(t, view.CanSave)
				_, err = budget.SaveSettings(ctx, scarce)
				require.ErrorContains(t, err, "periodic_"+scope+"_capacity")
				current, err := budget.GetSettings(ctx)
				require.NoError(t, err)
				require.Equal(t, policy, current)
				stored, err := native.GetPlan(ctx, plan.ID)
				require.NoError(t, err)
				require.Equal(t, before, stored)
				stored.CronExpression = "*/2 * * * *"
				stored, err = native.UpdatePlan(ctx, stored)
				require.NoError(t, err)
				policy, err = budget.SaveSettings(ctx, scarce)
				require.NoError(t, err, "only the necessary whole-window lower bound is promised, not burst completion")
				before, err = native.GetPlan(ctx, plan.ID)
				require.NoError(t, err)
				stored.CronExpression = "* * * * *"
				_, err = native.UpdatePlan(ctx, stored)
				require.ErrorContains(t, err, "periodic_"+scope+"_capacity")
				stored, err = native.GetPlan(ctx, plan.ID)
				require.NoError(t, err)
				require.Equal(t, before, stored)
				stored.Enabled = false
				_, err = native.UpdatePlan(ctx, stored)
				require.NoError(t, err)
				view, err = budget.PreviewCoverage(ctx, policy)
				require.NoError(t, err)
				require.True(t, view.CanSave)
				require.Zero(t, view.MinimumScheduledRequests)
				for _, table := range []string{"monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "scheduled_test_results", "usage_logs"} {
					var count int
					require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&count))
					require.Zero(t, count)
				}
			})
		}
	}
}

func TestMonitoringProbeCoverageCandidateJointCapacityPostgres(t *testing.T) {
	for _, dimension := range []string{"site", "key"} {
		t.Run(dimension, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			ctx := t.Context()
			var group int64
			require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('Joint candidate capacity','openai','active') RETURNING id`).Scan(&group))
			for i := range 2 {
				raw, err := json.Marshal(map[string]string{"base_url": fmt.Sprintf("https://joint-%d.invalid/tenant/v1", i), "api_key": fmt.Sprintf("joint-key-private-%d", i)})
				require.NoError(t, err)
				_, err = db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,credentials) VALUES($1,'openai','apikey',$2)`, fmt.Sprintf("joint-%d", i), string(raw))
				require.NoError(t, err)
			}
			budget := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.RequestsPerDay, policy.RequestsPerMinute, policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute, policy.RecoveryReservePercent = 100000, 100, 10, 10, 0
			policy, err := budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			repo := NewPelicanGroupTestRepository(db)
			input := newPelicanGroupTestPlan(group, true, time.Now().UTC())
			input.CronExpression, input.PelicanConfig.ParallelCount = "* * * * *", 3
			plan, err := repo.CreatePlan(ctx, input)
			require.NoError(t, err)
			before, err := repo.GetPlan(ctx, plan.ID)
			require.NoError(t, err)
			scarce := policy
			if dimension == "site" {
				scarce.SiteRequestsPerMinute = 1
			} else {
				scarce.KeyRequestsPerMinute = 1
			}
			view, err := budget.PreviewCoverage(ctx, scarce)
			require.NoError(t, err)
			require.False(t, view.CanSave, "two independent candidates cannot serve three daily calls per minute")
			require.Contains(t, view.BlockingReasons, "candidate_"+dimension+"_capacity")
			_, err = budget.SaveSettings(ctx, scarce)
			require.ErrorContains(t, err, "candidate_"+dimension+"_capacity")
			current, err := budget.GetSettings(ctx)
			require.NoError(t, err)
			require.Equal(t, policy, current)
			stored, err := repo.GetPlan(ctx, plan.ID)
			require.NoError(t, err)
			require.Equal(t, before, stored)
			plan.PelicanConfig.ParallelCount = 2
			plan, err = repo.UpdatePlan(ctx, plan)
			require.NoError(t, err)
			policy, err = budget.SaveSettings(ctx, scarce)
			require.NoError(t, err)
			before, err = repo.GetPlan(ctx, plan.ID)
			require.NoError(t, err)
			plan.PelicanConfig.ParallelCount = 3
			_, err = repo.UpdatePlan(ctx, plan)
			require.ErrorContains(t, err, "candidate_"+dimension+"_capacity")
			stored, err = repo.GetPlan(ctx, plan.ID)
			require.NoError(t, err)
			require.Equal(t, before, stored)
			plan.Enabled = false
			_, err = repo.UpdatePlan(ctx, plan)
			require.NoError(t, err)
			for _, table := range []string{"monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "pelican_group_test_results", "usage_logs"} {
				var count int
				require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&count))
				require.Zero(t, count)
			}
		})
	}
}

func TestMonitoringProbeCoverageCandidateSnapshotPostgres(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	var group int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('Choice snapshot','openai','active') RETURNING id`).Scan(&group))
	_, err := db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,credentials) SELECT 'choice-snapshot-'||n,'openai','apikey',jsonb_build_object('api_key','snapshot-private-'||n,'base_url','https://choice-'||n||'.invalid/v1') FROM generate_series(1,2)n`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO pelican_group_test_plans(group_id,model_id,cron_expression,enabled,pelican_config,next_run_at) VALUES($1,'model-0','* * * * *',true,'{"question_kind":"pelican","prompt":"p","parallel_count":3}'::jsonb,NOW())`, group)
	require.NoError(t, err)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay, policy.RequestsPerMinute, policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute, policy.RecoveryReservePercent = 100000, 100, 1, 1, 0
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var count int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM accounts`).Scan(&count))
	_, err = db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,credentials) VALUES('choice-snapshot-3','openai','apikey','{"api_key":"snapshot-private-3","base_url":"https://choice-3.invalid/v1"}'::jsonb)`)
	require.NoError(t, err)
	frozen, err := compileMonitoringProbeCoverage(ctx, tx, policy, nil)
	require.NoError(t, err)
	require.False(t, frozen.CanSave)
	require.EqualValues(t, 1440, *frozen.CandidateCapacity.SharedKeys.ShortfallRequestsPerDay)
	require.NoError(t, tx.Commit())
	current, err := NewMonitoringProbeBudgetRepository(db).PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.True(t, current.CanSave)
	require.Zero(t, *current.CandidateCapacity.SharedKeys.ShortfallRequestsPerDay)
	require.EqualValues(t, 4320, current.CandidateCapacity.SharedKeys.MinimumRequestsPerDay)
	require.EqualValues(t, 3, current.CandidateCapacity.SharedKeys.CandidateBuckets)
	for _, table := range []string{"monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "pelican_group_test_results", "usage_logs"} {
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&count))
		require.Zero(t, count)
	}
}

func TestMonitoringProbeCoverageFixedProtocolSnapshotPostgres(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,credentials)
 SELECT 'fixed-snapshot-'||n,'kimi','apikey','{"api_protocol":"anthropic","api_key":"fixed-snapshot-private","base_url":"https://fixed-snapshot.invalid/tenant/v1"}'::jsonb FROM generate_series(1,2)n`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,next_run_at) SELECT id,'model-0','* * * * *',true,NOW() FROM accounts WHERE name LIKE 'fixed-snapshot-%'`)
	require.NoError(t, err)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay, policy.RequestsPerMinute, policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute, policy.RecoveryReservePercent = 100000, 100, 1, 10, 0
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var count int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM accounts`).Scan(&count))
	_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{base_url}','"https://other-fixed.invalid/tenant/v1"'::jsonb) WHERE name='fixed-snapshot-2'`)
	require.NoError(t, err)
	frozen, err := compileMonitoringProbeCoverage(ctx, tx, policy, nil)
	require.NoError(t, err)
	require.False(t, frozen.CanSave)
	require.EqualValues(t, 2880, frozen.PeriodicSites.MaxRequestsPerDay)
	require.NoError(t, tx.Commit())
	current, err := NewMonitoringProbeBudgetRepository(db).PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.True(t, current.CanSave)
	require.EqualValues(t, 2, current.PeriodicSites.Sites)
	require.EqualValues(t, 1440, current.PeriodicSites.MaxRequestsPerDay)
	require.EqualValues(t, 2880, current.PeriodicCredentials.MaxAttributionsPerDay)
	for _, table := range []string{"monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "scheduled_test_results", "usage_logs"} {
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&count))
		require.Zero(t, count)
	}
}

func TestMonitoringProbeCoverageAdaptiveProtocolSnapshotPostgres(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	var account int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials) VALUES('adaptive-scope-snapshot','kimi','apikey','{"api_protocol":"adaptive","api_key":"adaptive-snapshot-private","base_url":"https://adaptive-scope.invalid/tenant/v1","api_base_urls":{"anthropic":"https://adaptive-scope.invalid/tenant/v1","responses":"https://adaptive-scope.invalid/tenant/v1"}}'::jsonb) RETURNING id`).Scan(&account))
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay, policy.RequestsPerMinute, policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute, policy.RecoveryReservePercent = 100000, 100, 3, 10, 0
	policy, err := budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	native := service.NewScheduledTestService(NewScheduledTestPlanRepository(db), nil)
	_, err = native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "model-0", CronExpression: "* * * * *", Enabled: true, MaxResults: 50})
	require.NoError(t, err)
	policy.SiteRequestsPerMinute = 2
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var count int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM accounts`).Scan(&count))
	_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_base_urls,responses}','"https://other-adaptive.invalid/tenant/v1"'::jsonb) WHERE id=$1`, account)
	require.NoError(t, err)
	frozen, err := compileMonitoringProbeCoverage(ctx, tx, policy, nil)
	require.NoError(t, err)
	require.False(t, frozen.CanSave)
	require.EqualValues(t, 4320, frozen.PeriodicSites.MaxRequestsPerDay)
	require.NoError(t, tx.Commit())
	current, err := budget.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.True(t, current.CanSave)
	require.EqualValues(t, 2, current.PeriodicSites.Sites)
	require.EqualValues(t, 2880, current.PeriodicSites.MaxRequestsPerDay)
	require.EqualValues(t, 4320, current.PeriodicCredentials.MaxAttributionsPerDay, "a changed endpoint does not create a second shared-key budget")
}

func TestMonitoringProbeCoverageAdaptiveDemandPostgres(t *testing.T) {
	for _, provider := range []struct {
		platform string
		shots    int64
	}{{service.PlatformKimi, 3}, {service.PlatformZhipu, 2}} {
		for _, shape := range []string{"connectivity", "answer"} {
			t.Run(provider.platform+"/"+shape, func(t *testing.T) {
				db, _ := newBillingAuditDatabase(t)
				ctx := t.Context()
				var account int64
				require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials) VALUES('adaptive-budget',$1,'apikey','{"api_protocol":"adaptive","api_key":"adaptive-private-fixture","base_url":"https://adaptive.invalid/v1"}'::jsonb) RETURNING id`, provider.platform).Scan(&account))
				var beforeAccount string
				require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(a)::text FROM accounts a WHERE id=$1`, account).Scan(&beforeAccount))
				budget := NewMonitoringProbeBudgetRepository(db)
				policy := monitoringBudgetPolicy()
				policy.RequestsPerDay, policy.RequestsPerMinute, policy.RecoveryReservePercent = 100000, provider.shots, 0
				policy, err := budget.SaveSettings(ctx, policy)
				require.NoError(t, err)
				native := service.NewScheduledTestService(NewScheduledTestPlanRepository(db), nil)
				input := &service.ScheduledTestPlan{AccountID: account, ModelID: "model-0", CronExpression: "* * * * *", Enabled: true, MaxResults: 50}
				if shape == "answer" {
					input.PelicanConfig = &service.PelicanTestConfig{QuestionKind: "pelican", Prompt: "draw", ReasoningEffort: "low", ParallelCount: 1}
				}
				plan, err := native.CreatePlan(ctx, input)
				require.NoError(t, err)
				before, err := native.GetPlan(ctx, plan.ID)
				require.NoError(t, err)
				scarce := policy
				scarce.RequestsPerMinute--
				view, err := budget.PreviewCoverage(ctx, scarce)
				require.NoError(t, err)
				require.EqualValues(t, provider.shots*1440, view.MinimumScheduledRequests)
				require.EqualValues(t, 1440, view.ScheduledSamples)
				require.False(t, view.CanSave)
				require.Contains(t, view.BlockingReasons, "periodic_minute_capacity")
				_, err = budget.SaveSettings(ctx, scarce)
				require.ErrorContains(t, err, "periodic_minute_capacity")
				current, err := budget.GetSettings(ctx)
				require.NoError(t, err)
				require.Equal(t, policy, current)
				stored, err := native.GetPlan(ctx, plan.ID)
				require.NoError(t, err)
				require.Equal(t, before, stored)
				duplicate := *before
				duplicate.ID = 0
				_, err = native.CreatePlan(ctx, &duplicate)
				require.ErrorContains(t, err, "periodic_minute_capacity")
				plan.PelicanConfig = &service.PelicanTestConfig{QuestionKind: "pelican", Prompt: "draw", ReasoningEffort: "low", ParallelCount: 2}
				_, err = native.UpdatePlan(ctx, plan)
				require.ErrorContains(t, err, "periodic_minute_capacity")
				stored, err = native.GetPlan(ctx, plan.ID)
				require.NoError(t, err)
				require.Equal(t, before, stored, "rejected edits retain the exact rule, cadence and next due time")
				stored.CronExpression = "*/2 * * * *"
				stored, err = native.UpdatePlan(ctx, stored)
				require.NoError(t, err)
				policy, err = budget.SaveSettings(ctx, scarce)
				require.NoError(t, err, "relaxed cadence fits the same whole-window capacity")
				stored.Enabled = false
				_, err = native.UpdatePlan(ctx, stored)
				require.NoError(t, err)
				policy.RequestsPerMinute = 1
				policy, err = budget.SaveSettings(ctx, policy)
				require.NoError(t, err)
				view, err = budget.PreviewCoverage(ctx, policy)
				require.NoError(t, err)
				require.Zero(t, view.MinimumScheduledRequests)
				var afterAccount string
				require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(a)::text FROM accounts a WHERE id=$1`, account).Scan(&afterAccount))
				require.Equal(t, beforeAccount, afterAccount)
				for _, table := range []string{"scheduled_test_results", "monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "usage_logs"} {
					var count int
					require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&count))
					require.Zero(t, count)
				}
			})
		}
	}
}

func TestMonitoringProbeCoverageAdaptiveSnapshotPostgres(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	var account int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials) VALUES('adaptive-snapshot','kimi','apikey','{"api_protocol":"chat_completions","api_key":"adaptive-snapshot-private"}'::jsonb) RETURNING id`).Scan(&account))
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay, policy.RequestsPerMinute, policy.RecoveryReservePercent = 100000, 2, 0
	policy, err := budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	native := service.NewScheduledTestService(NewScheduledTestPlanRepository(db), nil)
	_, err = native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "model-0", CronExpression: "* * * * *", Enabled: true, MaxResults: 50})
	require.NoError(t, err)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var count int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM accounts`).Scan(&count))
	_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_protocol}','"adaptive"'::jsonb) WHERE id=$1`, account)
	require.NoError(t, err)
	frozen, err := compileMonitoringProbeCoverage(ctx, tx, policy, nil)
	require.NoError(t, err)
	require.True(t, frozen.CanSave)
	require.EqualValues(t, 1440, frozen.MinimumScheduledRequests)
	require.NoError(t, tx.Commit())
	current, err := budget.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.False(t, current.CanSave)
	require.EqualValues(t, 4320, current.MinimumScheduledRequests)
	unchanged, err := budget.GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, policy, unchanged, "account edits do not silently raise budgets or change unrelated CRUD behavior")
}

func TestMonitoringProbeCoverageJevSharedScopePostgres(t *testing.T) {
	for _, scope := range []string{"site", "key"} {
		t.Run(scope, func(t *testing.T) {
			db, client := newBillingAuditDatabase(t)
			ctx := t.Context()
			var account int64
			require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES('JEV answer','openai','oauth') RETURNING id`).Scan(&account))
			keys := []string{"jev-private-first", "jev-private-second"}
			if scope == "key" {
				keys = []string{"jev-private-first", " jev-private-first "}
			}
			moderation := service.ContentModerationConfig{Enabled: true, Mode: service.ContentModerationModeObserve,
				TypeSafe: &service.ContentModerationEngineConfig{BaseURL: "https://jev-fixture.invalid/tenant/v1", APIKeys: keys}}
			raw, err := json.Marshal(moderation)
			require.NoError(t, err)
			require.NoError(t, NewSettingRepository(client).SetMultiple(ctx, map[string]string{service.SettingKeyContentModerationConfig: string(raw), service.SettingKeyRiskControlEnabled: "true"}))
			native := service.NewScheduledTestService(NewScheduledTestPlanRepository(db), nil)
			_, err = native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "answer-model", CronExpression: "* * * * *", Enabled: true, MaxResults: 50,
				PelicanConfig: &service.PelicanTestConfig{QuestionKind: "candy", Prompt: "question", ReasoningEffort: "low", ParallelCount: 2,
					Quality: &service.QualityPolicy{Action: service.QualityActionObserveOnly, ExpectedAnswer: "21", Judge: &service.QualityJudgeConfig{Kind: "jev", Prompt: "compare"}}}})
			require.NoError(t, err)
			policy := monitoringBudgetPolicy()
			policy.RequestsPerDay, policy.RequestsPerMinute, policy.RecoveryReservePercent = 100000, 1000, 0
			if scope == "site" {
				policy.SiteRequestsPerMinute = 1
			} else {
				policy.KeyRequestsPerMinute = 1
			}
			view, err := NewMonitoringProbeBudgetRepository(db).PreviewCoverage(ctx, policy)
			require.NoError(t, err)
			require.EqualValues(t, 5760, view.MinimumTotalRequestsPerDay)
			require.False(t, view.CanSave, "JEV's unavoidable shared site/key demand must not disappear from local capacity")
			require.Contains(t, view.BlockingReasons, "periodic_"+scope+"_capacity")
		})
	}
}

func TestMonitoringProbeCoverageJevSnapshotPostgres(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	settings := NewSettingRepository(client)
	stored := service.ContentModerationConfig{Enabled: true, Mode: service.ContentModerationModeObserve,
		TypeSafe: &service.ContentModerationEngineConfig{BaseURL: "https://snapshot-jev.invalid/v1", APIKeys: []string{"snapshot-jev-first"}}}
	raw, err := json.Marshal(stored)
	require.NoError(t, err)
	require.NoError(t, settings.SetMultiple(ctx, map[string]string{service.SettingKeyContentModerationConfig: string(raw), service.SettingKeyRiskControlEnabled: "true"}))
	var account int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES('Snapshot JEV answer','openai','oauth') RETURNING id`).Scan(&account))
	_, err = db.ExecContext(ctx, `INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,pelican_config,next_run_at)
 VALUES($1,'answer-model','* * * * *',true,'{"question_kind":"candy","parallel_count":2,"quality":{"judge":{"kind":"jev","prompt":"compare"}}}',NOW())`, account)
	require.NoError(t, err)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay, policy.RequestsPerMinute, policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute, policy.RecoveryReservePercent = 100000, 1000, 1, 1, 0
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var count int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM settings`).Scan(&count))
	stored.TypeSafe.APIKeys = append(stored.TypeSafe.APIKeys, "snapshot-jev-second")
	stored.TypeSafe.APIKeyBaseURLs = map[string]string{fmt.Sprintf("%x", sha256.Sum256([]byte("typesafe\x00snapshot-jev-second"))): "https://snapshot-other.invalid/v1"}
	changed, err := json.Marshal(stored)
	require.NoError(t, err)
	require.NoError(t, settings.Set(ctx, service.SettingKeyContentModerationConfig, string(changed)))
	frozen, err := compileMonitoringProbeCoverage(ctx, tx, policy, nil)
	require.NoError(t, err)
	require.False(t, frozen.CanSave)
	require.EqualValues(t, 2880, frozen.PeriodicSites.ScheduledRequestsPerDay)
	require.EqualValues(t, 2880, frozen.PeriodicCredentials.ScheduledAttributionsPerDay)
	require.NoError(t, tx.Commit())
	current, err := NewMonitoringProbeBudgetRepository(db).PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.True(t, current.CanSave)
	require.Zero(t, current.PeriodicSites.ScheduledRequestsPerDay)
	require.Zero(t, current.PeriodicCredentials.ScheduledAttributionsPerDay)
	require.EqualValues(t, 1, current.PeriodicSites.UnresolvedScheduledTargets)
}

func TestMonitoringProbeCoverageJevSettingsPostgres(t *testing.T) {
	for _, method := range []string{"set", "multiple", "cas", "legacy", "risk", "concurrent"} {
		t.Run(method, func(t *testing.T) {
			db, client := newBillingAuditDatabase(t)
			ctx := t.Context()
			settings := &settingRepository{client: client}
			var account int64
			require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES('Jev config answer','openai','oauth') RETURNING id`).Scan(&account))
			stored := service.ContentModerationConfig{Enabled: true, Mode: service.ContentModerationModeObserve, TypeSafe: &service.ContentModerationEngineConfig{
				BaseURL: "https://jev-first.invalid/v1", APIKeys: []string{"jev-first-private", "jev-second-private"},
				APIKeyBaseURLs: map[string]string{fmt.Sprintf("%x", sha256.Sum256([]byte("typesafe\x00jev-second-private"))): "https://jev-second.invalid/v1"}}}
			if method == "risk" {
				stored.TypeSafe.APIKeys = stored.TypeSafe.APIKeys[:1]
			}
			raw, err := json.Marshal(stored)
			require.NoError(t, err)
			risk := "true"
			if method == "risk" {
				risk = "false"
			}
			require.NoError(t, settings.SetMultiple(ctx, map[string]string{service.SettingKeyContentModerationConfig: string(raw), service.SettingKeyRiskControlEnabled: risk}))
			native := service.NewScheduledTestService(NewScheduledTestPlanRepository(db), nil)
			plan, err := native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "model-a", CronExpression: "* * * * *", Enabled: true, MaxResults: 50,
				PelicanConfig: &service.PelicanTestConfig{QuestionKind: "candy", Prompt: "q", ReasoningEffort: "low", ParallelCount: 2,
					Quality: &service.QualityPolicy{Action: service.QualityActionObserveOnly, ExpectedAnswer: "21", Judge: &service.QualityJudgeConfig{Kind: "jev", Prompt: "compare"}}}})
			require.NoError(t, err)
			policy := monitoringBudgetPolicy()
			policy.RequestsPerDay, policy.RequestsPerMinute, policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute, policy.RecoveryReservePercent = 100000, 1000, 100, 1, 0
			if method == "concurrent" {
				policy.KeyRequestsPerMinute = 2
			}
			budget := NewMonitoringProbeBudgetRepository(db)
			policy, err = budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			stored.TypeSafe.APIKeys = stored.TypeSafe.APIKeys[:1]
			bad, err := json.Marshal(stored)
			require.NoError(t, err)
			const reason = "periodic_key_capacity"
			if method == "concurrent" {
				policy.KeyRequestsPerMinute = 1
				start, results := make(chan struct{}), make(chan error, 2)
				var wg sync.WaitGroup
				wg.Add(2)
				go func() { defer wg.Done(); <-start; _, err := budget.SaveSettings(ctx, policy); results <- err }()
				go func() {
					defer wg.Done()
					<-start
					results <- settings.CompareAndSetContentModerationConfig(ctx, string(bad), string(raw), nil)
				}()
				close(start)
				wg.Wait()
				close(results)
				success := 0
				for err := range results {
					if err == nil {
						success++
					} else {
						require.ErrorContains(t, err, reason)
					}
				}
				require.Equal(t, 1, success)
				policy, err = budget.GetSettings(ctx)
				require.NoError(t, err)
				view, err := budget.PreviewCoverage(ctx, policy)
				require.NoError(t, err)
				require.True(t, view.CanSave)
				return
			}
			switch method {
			case "set":
				err = settings.Set(ctx, service.SettingKeyContentModerationConfig, string(bad))
			case "multiple":
				err = settings.SetMultiple(ctx, map[string]string{service.SettingKeyContentModerationConfig: string(bad), "jev-unrelated-fixture": "must-rollback"})
			case "cas":
				err = settings.CompareAndSetContentModerationConfig(ctx, string(bad), string(raw), nil)
			case "legacy":
				err = settings.SetContentModerationConfig(ctx, string(bad), nil)
			case "risk":
				err = settings.Set(ctx, service.SettingKeyRiskControlEnabled, "true")
			}
			require.ErrorContains(t, err, reason)
			current, err := settings.GetValue(ctx, service.SettingKeyContentModerationConfig)
			require.NoError(t, err)
			require.Equal(t, string(raw), current, "a refused change must preserve the full settings JSON")
			currentRisk, err := settings.GetValue(ctx, service.SettingKeyRiskControlEnabled)
			require.NoError(t, err)
			require.Equal(t, risk, currentRisk)
			_, err = settings.GetValue(ctx, "jev-unrelated-fixture")
			require.ErrorIs(t, err, service.ErrSettingNotFound)
			if method == "cas" {
				require.ErrorIs(t, settings.CompareAndSetContentModerationConfig(ctx, string(bad), "stale fixture", nil), service.ErrContentModerationConfigConflict)
			}
			if method == "risk" {
				require.NoError(t, settings.Delete(ctx, service.SettingKeyRiskControlEnabled), "explicitly removing the switch is a repair path")
			} else {
				stored.Enabled = false
				disabled, err := json.Marshal(stored)
				require.NoError(t, err)
				require.NoError(t, settings.Set(ctx, service.SettingKeyContentModerationConfig, string(disabled)))
			}
			policy.KeyRequestsPerMinute = 2
			policy, err = budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			stored.Enabled = true
			good, err := json.Marshal(stored)
			require.NoError(t, err)
			require.NoError(t, settings.SetMultiple(ctx, map[string]string{service.SettingKeyContentModerationConfig: string(good), service.SettingKeyRiskControlEnabled: "true"}))
			view, err := budget.PreviewCoverage(ctx, policy)
			require.NoError(t, err)
			require.True(t, view.CanSave)
			require.EqualValues(t, 2880, view.PeriodicCredentials.ScheduledAttributionsPerDay)
			before := *plan.NextRunAt
			plan.PelicanConfig.ParallelCount = 3
			_, err = native.UpdatePlan(ctx, plan)
			require.ErrorContains(t, err, reason)
			saved, err := native.GetPlan(ctx, plan.ID)
			require.NoError(t, err)
			require.True(t, before.Equal(*saved.NextRunAt))
			require.Equal(t, 2, saved.PelicanConfig.ParallelCount)
			for _, table := range []string{"scheduled_test_results", "monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "usage_logs"} {
				var count int
				require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
				require.Zero(t, count)
			}
		})
	}
}

func TestMonitoringProbeCoverageJudgeSharedScopePostgres(t *testing.T) {
	for _, platform := range []string{service.PlatformOpenAI, service.PlatformKimi} {
		for _, scope := range []string{"site", "key"} {
			t.Run(platform+"/"+scope, func(t *testing.T) {
				db, _ := newBillingAuditDatabase(t)
				ctx := t.Context()
				var tested, group int64
				require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES('Judge tested','openai','oauth') RETURNING id`).Scan(&tested))
				require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('Judge pool',$1,'active') RETURNING id`, platform).Scan(&group))
				for i := 0; i < 2; i++ {
					base, key := "https://judge-fixture.invalid/v1", fmt.Sprintf("judge-private-key-%d", i)
					if scope == "key" {
						base, key = fmt.Sprintf("https://judge-%d.invalid/v1", i), "judge-private-shared-key"
					}
					raw, err := json.Marshal(map[string]string{"api_key": key, "base_url": base, "api_protocol": service.APIProtocolAnthropic})
					require.NoError(t, err)
					var account int64
					require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials) VALUES($1,$2,'apikey',$3) RETURNING id`, fmt.Sprintf("judge-%d", i), platform, string(raw)).Scan(&account))
					_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, account, group)
					require.NoError(t, err)
				}
				cfg := &service.PelicanTestConfig{QuestionKind: "candy", Prompt: "fixture", ReasoningEffort: "low", ParallelCount: 2,
					Quality: &service.QualityPolicy{Action: service.QualityActionObserveOnly, ExpectedAnswer: "21", Judge: &service.QualityJudgeConfig{GroupID: group, ModelID: "judge-model", Prompt: "compare"}}}
				native := service.NewScheduledTestService(NewScheduledTestPlanRepository(db), nil)
				plan, err := native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: tested, ModelID: "answer-model", CronExpression: "* * * * *", Enabled: true, MaxResults: 50, PelicanConfig: cfg})
				require.NoError(t, err)
				policy := monitoringBudgetPolicy()
				policy.RequestsPerDay, policy.RequestsPerMinute, policy.RecoveryReservePercent = 100000, 1000, 0
				policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute = 100, 100
				if scope == "site" {
					policy.SiteRequestsPerMinute = 1
				} else {
					policy.KeyRequestsPerMinute = 1
				}
				budget := NewMonitoringProbeBudgetRepository(db)
				preview, err := budget.PreviewCoverage(ctx, policy)
				require.NoError(t, err)
				require.EqualValues(t, 5760, preview.MinimumTotalRequestsPerDay)
				require.EqualValues(t, 2880, preview.MinimumJudgeRequests)
				require.False(t, preview.CanSave, "every possible LLM grader shares this scarce budget, even though the chosen account is dynamic")
				reason := "periodic_" + scope + "_capacity"
				require.Contains(t, preview.BlockingReasons, reason)
				_, err = budget.SaveSettings(ctx, policy)
				require.ErrorContains(t, err, reason)
				policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute = 2, 2
				policy, err = budget.SaveSettings(ctx, policy)
				require.NoError(t, err)
				before := *plan.NextRunAt
				plan.PelicanConfig.ParallelCount = 3
				_, err = native.UpdatePlan(ctx, plan)
				require.ErrorContains(t, err, reason)
				plan, err = native.GetPlan(ctx, plan.ID)
				require.NoError(t, err)
				require.Equal(t, 2, plan.PelicanConfig.ParallelCount)
				require.True(t, before.Equal(*plan.NextRunAt))
				cfg.ParallelCount = 1
				draft := &service.MonitoringProbePlanDraft{PlanID: plan.ID, AccountID: tested, ModelID: "answer-model", CronExpression: "* * * * *", Enabled: true, MaxResults: 50, PelicanConfig: cfg}
				preview, err = budget.PreviewCoverage(ctx, policy, draft)
				require.NoError(t, err)
				require.EqualValues(t, -2880, preview.PlanChange.DeltaMinimumRequestsPerDay)
				if scope == "site" {
					require.EqualValues(t, 1440, preview.PeriodicSites.ScheduledRequestsPerDay)
				} else {
					require.EqualValues(t, 1440, preview.PeriodicCredentials.ScheduledAttributionsPerDay)
				}
				// Include an inactive member with unknown credentials. It can recover
				// before a future cycle and must invalidate a supposed shared route.
				var unknown int64
				require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status,schedulable) VALUES('recoverable unknown judge','openai','oauth','error',false) RETURNING id`).Scan(&unknown))
				_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, unknown, group)
				require.NoError(t, err)
				preview, err = budget.PreviewCoverage(ctx, policy)
				require.NoError(t, err)
				require.Zero(t, preview.PeriodicSites.ScheduledRequestsPerDay)
				require.Zero(t, preview.PeriodicCredentials.ScheduledAttributionsPerDay)
				require.EqualValues(t, 1, preview.PeriodicSites.UnresolvedScheduledTargets)
				_, err = db.ExecContext(ctx, `UPDATE accounts SET deleted_at=NOW() WHERE id=$1`, unknown)
				require.NoError(t, err)
				preview, err = budget.PreviewCoverage(ctx, policy)
				require.NoError(t, err)
				require.True(t, preview.CanSave)
				if scope == "site" {
					require.EqualValues(t, 2880, preview.PeriodicSites.ScheduledRequestsPerDay)
				} else {
					require.EqualValues(t, 2880, preview.PeriodicCredentials.ScheduledAttributionsPerDay)
				}
				raw, err := json.Marshal(preview)
				require.NoError(t, err)
				for _, private := range []string{"judge-private", "judge-fixture.invalid", config.UpstreamKeyFingerprint("judge-private-shared-key")} {
					require.NotContains(t, string(raw), private)
				}
				plan.Enabled = false
				_, err = native.UpdatePlan(ctx, plan)
				require.NoError(t, err)
				policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute = 1, 1
				_, err = budget.SaveSettings(ctx, policy)
				require.NoError(t, err)
				for _, table := range []string{"scheduled_test_results", "monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "usage_logs"} {
					var count int
					require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
					require.Zero(t, count)
				}
			})
		}
	}

}

func TestMonitoringProbeCoverageGroupSharedScopePostgres(t *testing.T) {
	for _, scope := range []string{"site", "key"} {
		t.Run(scope, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			ctx := t.Context()
			var group int64
			require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('Group native scope','openai','active') RETURNING id`).Scan(&group))
			for i := range 2 {
				base, key := "https://group-native.invalid/v1", fmt.Sprintf("group-native-key-%d", i)
				if scope == "key" {
					base, key = fmt.Sprintf("https://group-native-%d.invalid/v1", i), "group-native-shared-key"
				}
				raw, err := json.Marshal(map[string]string{"api_key": key, "base_url": base})
				require.NoError(t, err)
				var id int64
				require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials) VALUES($1,'openai','apikey',$2) RETURNING id`, fmt.Sprintf("group-native-%d", i), string(raw)).Scan(&id))
				if i == 0 {
					_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, id, group)
					require.NoError(t, err)
				}
			}
			budget := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.RequestsPerDay, policy.RequestsPerMinute, policy.RecoveryReservePercent = 100000, 1000, 0
			policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute = 100, 100
			policy, err := budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			repo := NewPelicanGroupTestRepository(db)
			plan := newPelicanGroupTestPlan(group, true, time.Now().UTC())
			plan.CronExpression = "* * * * *"
			plan.PelicanConfig.ParallelCount = 2
			plan, err = repo.CreatePlan(ctx, plan)
			require.NoError(t, err)
			before, err := repo.GetPlan(ctx, plan.ID)
			require.NoError(t, err)
			scarce := policy
			if scope == "site" {
				scarce.SiteRequestsPerMinute = 1
			} else {
				scarce.KeyRequestsPerMinute = 1
			}
			view, err := budget.PreviewCoverage(ctx, scarce)
			require.NoError(t, err)
			require.EqualValues(t, 2880, view.MinimumTotalRequestsPerDay)
			if scope == "site" {
				require.EqualValues(t, 2880, view.PeriodicSites.ScheduledRequestsPerDay)
			} else {
				require.EqualValues(t, 2880, view.PeriodicCredentials.ScheduledAttributionsPerDay)
			}
			require.False(t, view.CanSave, "all native group candidates share the scarce scope, including an account outside its explicit membership")
			_, err = budget.SaveSettings(ctx, scarce)
			require.ErrorContains(t, err, "periodic_"+scope+"_capacity")
			current, err := budget.GetSettings(ctx)
			require.NoError(t, err)
			require.Equal(t, policy, current)
			stored, err := repo.GetPlan(ctx, plan.ID)
			require.NoError(t, err)
			require.Equal(t, before, stored)
			plan.PelicanConfig.ParallelCount = 1
			plan, err = repo.UpdatePlan(ctx, plan)
			require.NoError(t, err)
			policy, err = budget.SaveSettings(ctx, scarce)
			require.NoError(t, err, "one per minute fits the same shared capacity")
			before, err = repo.GetPlan(ctx, plan.ID)
			require.NoError(t, err)
			plan.PelicanConfig.ParallelCount = 2
			_, err = repo.UpdatePlan(ctx, plan)
			require.ErrorContains(t, err, "periodic_"+scope+"_capacity")
			stored, err = repo.GetPlan(ctx, plan.ID)
			require.NoError(t, err)
			require.Equal(t, before, stored, "rejected edits preserve the original rule and next due time")
			var unknown int64
			require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status,schedulable) VALUES('Group outside recoverable','openai','oauth','error',false) RETURNING id`).Scan(&unknown))
			view, err = budget.PreviewCoverage(ctx, policy)
			require.NoError(t, err)
			require.EqualValues(t, 1, view.PeriodicSites.UnresolvedScheduledTargets)
			require.EqualValues(t, 1, view.PeriodicCredentials.UnresolvedScheduledTargets)
			_, err = db.ExecContext(ctx, `UPDATE accounts SET deleted_at=NOW() WHERE id=$1`, unknown)
			require.NoError(t, err)
			view, err = budget.PreviewCoverage(ctx, policy)
			require.NoError(t, err)
			require.True(t, view.CanSave)
			if scope == "site" {
				require.Zero(t, view.PeriodicSites.UnresolvedScheduledTargets)
				require.EqualValues(t, 1, view.PeriodicCredentials.UnresolvedScheduledTargets, "different final keys remain a separate unresolved dimension")
			} else {
				require.EqualValues(t, 1, view.PeriodicSites.UnresolvedScheduledTargets, "different sites remain a separate unresolved dimension")
				require.Zero(t, view.PeriodicCredentials.UnresolvedScheduledTargets)
			}
			for _, table := range []string{"monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "usage_logs", "pelican_group_test_results"} {
				var count int
				require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&count))
				require.Zero(t, count, "coverage compilation must not execute or bill a probe")
			}
			encoded, err := json.Marshal(view)
			require.NoError(t, err)
			require.NotContains(t, string(encoded), "group-native")
			require.NotContains(t, string(encoded), "shared-key")
		})
	}
}

func TestMonitoringProbeCoverageGroupSnapshotPostgres(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	var group int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('Group frozen scope','openai','active') RETURNING id`).Scan(&group))
	_, err := db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,credentials) SELECT 'group-snapshot-'||n,'openai','apikey','{"api_key":"group-snapshot-shared","base_url":"https://group-snapshot.invalid/v1"}'::jsonb FROM generate_series(1,2)n`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO pelican_group_test_plans(group_id,model_id,cron_expression,enabled,pelican_config,next_run_at) VALUES($1,'gpt-5.4','* * * * *',true,'{"question_kind":"pelican","prompt":"p","parallel_count":2}'::jsonb,NOW())`, group)
	require.NoError(t, err)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay, policy.RequestsPerMinute, policy.KeyRequestsPerMinute, policy.RecoveryReservePercent = 100000, 1000, 1, 0
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var count int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM accounts`).Scan(&count))
	_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"group-snapshot-new"'::jsonb) WHERE name='group-snapshot-2'`)
	require.NoError(t, err)
	frozen, err := compileMonitoringProbeCoverage(ctx, tx, policy, nil)
	require.NoError(t, err)
	require.False(t, frozen.CanSave)
	require.EqualValues(t, 2880, frozen.PeriodicCredentials.ScheduledAttributionsPerDay)
	require.NoError(t, tx.Commit())
	current, err := NewMonitoringProbeBudgetRepository(db).PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.True(t, current.CanSave)
	require.Zero(t, current.PeriodicCredentials.ScheduledAttributionsPerDay)
	require.EqualValues(t, 1, current.PeriodicCredentials.UnresolvedScheduledTargets)
	require.EqualValues(t, 2880, current.PeriodicSites.ScheduledRequestsPerDay)
}

func TestMonitoringProbeCoverageGroupInventoryAndOpaquePostgres(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	var group int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('Group bounded scope','openai','active') RETURNING id`).Scan(&group))
	_, err := db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,credentials) SELECT 'group-bound-'||n,'openai','apikey','{"api_key":"group-bound-shared","base_url":"https://group-bound.invalid/v1"}'::jsonb FROM generate_series(1,$1)n`, monitoringCoverageInventoryLimit+1)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO pelican_group_test_plans(group_id,model_id,cron_expression,enabled,pelican_config,next_run_at) VALUES($1,'gpt-5.4','0 * * * *',true,'{"question_kind":"pelican","prompt":"p","parallel_count":1}'::jsonb,NOW())`, group)
	require.NoError(t, err)
	policy := monitoringBudgetPolicy()
	budget := NewMonitoringProbeBudgetRepository(db)
	view, err := budget.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.EqualValues(t, 1, view.PeriodicSites.UnresolvedScheduledTargets)
	require.EqualValues(t, 1, view.PeriodicCredentials.UnresolvedScheduledTargets)
	_, err = db.ExecContext(ctx, `UPDATE accounts SET deleted_at=NOW() WHERE name=$1`, fmt.Sprintf("group-bound-%d", monitoringCoverageInventoryLimit+1))
	require.NoError(t, err)
	view, err = budget.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.Zero(t, view.PeriodicSites.UnresolvedScheduledTargets)
	require.Zero(t, view.PeriodicCredentials.UnresolvedScheduledTargets)
	require.EqualValues(t, 24, view.PeriodicCredentials.ScheduledAttributionsPerDay)
	_, err = db.ExecContext(ctx, `UPDATE accounts SET deleted_at=NOW() WHERE name NOT IN ('group-bound-1','group-bound-2') AND deleted_at IS NULL`)
	require.NoError(t, err)
	for _, platform := range []string{service.PlatformGateway, service.PlatformAntigravity} {
		var id int64
		kind := service.AccountTypeAPIKey
		if platform == service.PlatformGateway {
			kind = service.AccountTypeGateway
		}
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES($1,$2,$3) RETURNING id`, "group-opaque-"+platform, platform, kind).Scan(&id))
		if platform == service.PlatformGateway {
			_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, id, group)
			require.NoError(t, err)
		} else {
			_, err = db.ExecContext(ctx, `UPDATE groups SET platform='anthropic' WHERE id=$1`, group)
			require.NoError(t, err)
		}
		view, err = budget.PreviewCoverage(ctx, policy)
		require.NoError(t, err)
		require.EqualValues(t, 1, view.PeriodicSites.UnresolvedScheduledTargets)
		require.EqualValues(t, 1, view.PeriodicCredentials.UnresolvedScheduledTargets)
		_, err = db.ExecContext(ctx, `UPDATE accounts SET deleted_at=NOW() WHERE id=$1`, id)
		require.NoError(t, err)
	}
}

func TestMonitoringProbeCoverageGroupOpaquePoolSharesInventoryPostgres(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,credentials)
 SELECT 'group-shared-native-'||n,'openai','apikey','{"api_key":"group-shared-key","base_url":"https://group-shared.invalid/v1"}'::jsonb FROM generate_series(1,100)n`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO groups(name,platform,status) SELECT 'group-shared-'||n,'openai','active' FROM generate_series(1,100)n`)
	require.NoError(t, err)
	var neutral int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES('group-shared-neutral','gateway','gateway') RETURNING id`).Scan(&neutral))
	_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) SELECT $1,id FROM groups WHERE name LIKE 'group-shared-%' AND name<>'group-shared-100'`, neutral)
	require.NoError(t, err)
	rows, err := db.QueryContext(ctx, `SELECT id FROM groups WHERE name LIKE 'group-shared-%' ORDER BY id`)
	require.NoError(t, err)
	var plans []service.MonitoringProbeCoveragePlan
	for rows.Next() {
		var id int64
		require.NoError(t, rows.Scan(&id))
		plans = append(plans, service.MonitoringProbeCoveragePlan{Group: true, AnswerGroup: &service.MonitoringProbeCoveragePool{ID: id}})
	}
	require.NoError(t, rows.Err())
	require.NoError(t, rows.Close())
	require.Equal(t, 100, len(plans))
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	require.NoError(t, loadMonitoringCoverageGroupPools(ctx, tx, plans))
	require.NoError(t, tx.Commit())
	for i, plan := range plans {
		pool := plan.AnswerGroup
		require.Equal(t, 100, len(pool.Accounts), "opaque routes must not copy native inventory per sales group")
		require.True(t, &plans[0].AnswerGroup.Accounts[0] == &pool.Accounts[0], "all sales groups retain the same immutable native candidate array")
		require.Equal(t, i == len(plans)-1, pool.Complete, "only groups with an opaque gateway withhold a complete native scope proof")
	}
}

func TestMonitoringProbeCoverageJudgeSnapshotPostgres(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	var tested, group int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES('Snapshot answer','openai','oauth') RETURNING id`).Scan(&tested))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('Snapshot graders','openai','active') RETURNING id`).Scan(&group))
	_, err := db.ExecContext(ctx, `WITH graders AS (
 INSERT INTO accounts(name,platform,type,credentials) SELECT 'snapshot-grader-'||n,'openai','apikey','{"api_key":"snapshot-shared-key","base_url":"https://snapshot.invalid/v1"}'::jsonb
 FROM generate_series(1,2)n RETURNING id)
 INSERT INTO account_groups(account_id,group_id) SELECT id,$1::bigint FROM graders UNION ALL SELECT $2::bigint,$1::bigint`, group, tested)
	require.NoError(t, err)
	raw := fmt.Sprintf(`{"question_kind":"candy","prompt":"q","parallel_count":2,"quality":{"judge":{"group_id":%d,"model_id":"judge-model"}}}`, group)
	_, err = db.ExecContext(ctx, `INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,pelican_config,next_run_at) VALUES($1,'answer-model','* * * * *',true,$2,NOW())`, tested, raw)
	require.NoError(t, err)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay, policy.RequestsPerMinute, policy.KeyRequestsPerMinute, policy.RecoveryReservePercent = 100000, 1000, 1, 0
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var count int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM accounts`).Scan(&count))
	_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"changed-key"'::jsonb) WHERE name='snapshot-grader-2'`)
	require.NoError(t, err)
	frozen, err := compileMonitoringProbeCoverage(ctx, tx, policy, nil)
	require.NoError(t, err)
	require.False(t, frozen.CanSave, "both inventory and grader membership must use the original snapshot")
	require.EqualValues(t, 2880, frozen.PeriodicCredentials.ScheduledAttributionsPerDay)
	require.Contains(t, frozen.BlockingReasons, "periodic_key_capacity")
	require.NoError(t, tx.Commit())
	current, err := NewMonitoringProbeBudgetRepository(db).PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.True(t, current.CanSave)
	require.Zero(t, current.PeriodicCredentials.ScheduledAttributionsPerDay)
	require.EqualValues(t, 1, current.PeriodicCredentials.UnresolvedScheduledTargets)
}

func TestMonitoringProbeCoverageJudgeInventoryBoundPostgres(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	var group int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('Bounded graders','openai') RETURNING id`).Scan(&group))
	_, err := db.ExecContext(ctx, `WITH graders AS (
 INSERT INTO accounts(name,platform,type,credentials) SELECT 'bounded-grader-'||n,'openai','apikey','{"api_key":"bounded-private-key","base_url":"https://bounded.invalid/v1"}'::jsonb
 FROM generate_series(1,$2)n RETURNING id)
 INSERT INTO account_groups(account_id,group_id) SELECT id,$1 FROM graders`, group, monitoringCoverageInventoryLimit+1)
	require.NoError(t, err)
	now := time.Now()
	plans := []service.MonitoringProbeCoveragePlan{{Plan: service.ScheduledTestPlan{AccountID: 1000000, ModelID: "answer-model", Enabled: true, CronExpression: "0 * * * *", NextRunAt: &now,
		PelicanConfig: &service.PelicanTestConfig{ParallelCount: 1, Quality: &service.QualityPolicy{Judge: &service.QualityJudgeConfig{GroupID: group, ModelID: "judge-model"}}}}}}
	require.NoError(t, loadMonitoringCoverageJudges(ctx, db, plans))
	require.NotNil(t, plans[0].JudgeGroup)
	require.False(t, plans[0].JudgeGroup.Complete)
	require.Len(t, plans[0].JudgeGroup.Accounts, monitoringCoverageInventoryLimit)
	view := service.CompileMonitoringProbeCoverage(service.DefaultMonitoringProbeBudgetSettings(), service.UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, plans, true, nil, true, nil, true, now)
	require.EqualValues(t, 48, view.MinimumTotalRequestsPerDay)
	require.Zero(t, view.PeriodicSites.ScheduledRequestsPerDay)
	require.Zero(t, view.PeriodicCredentials.ScheduledAttributionsPerDay)
	require.EqualValues(t, 1, view.PeriodicSites.UnresolvedScheduledTargets, "the first 10000 shared members are not proof about the omitted member")
}

func TestMonitoringProbeCoverageScheduledScopePostgres(t *testing.T) {
	for _, scope := range []string{"site", "key"} {
		t.Run(scope, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			ctx := t.Context()
			var account int64
			require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials)
 VALUES('Scheduled scope','openai','apikey','{"api_key":"scheduled-private-key","base_url":"https://scheduled.invalid/tenant/v1"}') RETURNING id`).Scan(&account))
			native := service.NewScheduledTestService(NewScheduledTestPlanRepository(db), nil)
			plan, err := native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "model-a", CronExpression: "* * * * *", Enabled: true, MaxResults: 50,
				PelicanConfig: &service.PelicanTestConfig{Prompt: "hi", ReasoningEffort: "low", ParallelCount: 2}})
			require.NoError(t, err)
			budget := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.RequestsPerDay, policy.RequestsPerMinute, policy.RecoveryReservePercent = 100000, 1000, 0
			policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute = 100, 100
			if scope == "site" {
				policy.SiteRequestsPerMinute = 1
			} else {
				policy.KeyRequestsPerMinute = 1
			}
			preview, err := budget.PreviewCoverage(ctx, policy)
			require.NoError(t, err)
			require.EqualValues(t, 2880, preview.MinimumTotalRequestsPerDay)
			require.False(t, preview.CanSave, "fixed-account scheduled demand must share the existing site/key capacity")
			reason := "periodic_" + scope + "_capacity"
			require.Contains(t, preview.BlockingReasons, reason)
			_, err = budget.SaveSettings(ctx, policy)
			require.ErrorContains(t, err, reason)
			policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute = 2, 2
			policy, err = budget.SaveSettings(ctx, policy)
			require.NoError(t, err, "exact equality repairs the shortage without changing the plan")
			preview, err = budget.PreviewCoverage(ctx, policy)
			require.NoError(t, err)
			require.True(t, preview.CanSave)
			beforeNext := *plan.NextRunAt
			plan.PelicanConfig.ParallelCount = 3
			_, err = native.UpdatePlan(ctx, plan)
			require.ErrorContains(t, err, reason)
			plan, err = native.GetPlan(ctx, plan.ID)
			require.NoError(t, err)
			require.Equal(t, 2, plan.PelicanConfig.ParallelCount)
			require.True(t, beforeNext.Equal(*plan.NextRunAt), "denied writes must roll back next_run as well as configuration")
			_, err = native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "model-b", CronExpression: "* * * * *", Enabled: true, MaxResults: 50})
			require.ErrorContains(t, err, reason)
			draft := &service.MonitoringProbePlanDraft{PlanID: plan.ID, AccountID: account, ModelID: "model-a", CronExpression: "* * * * *", Enabled: true, MaxResults: 50}
			preview, err = budget.PreviewCoverage(ctx, policy, draft)
			require.NoError(t, err)
			require.EqualValues(t, 1440, preview.PeriodicSites.ScheduledRequestsPerDay)
			require.EqualValues(t, 1440, preview.PeriodicCredentials.ScheduledAttributionsPerDay)
			require.EqualValues(t, -1440, preview.PlanChange.DeltaMinimumRequestsPerDay)
			raw, err := json.Marshal(preview)
			require.NoError(t, err)
			for _, secret := range []string{"scheduled.invalid", "scheduled-private-key", config.UpstreamKeyFingerprint("scheduled-private-key")} {
				require.NotContains(t, string(raw), secret)
			}
			plan.Enabled = false
			_, err = native.UpdatePlan(ctx, plan)
			require.NoError(t, err)
			policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute = 1, 1
			_, err = budget.SaveSettings(ctx, policy)
			require.NoError(t, err, "pausing is a repair path")
			for _, table := range []string{"scheduled_test_results", "monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "usage_logs"} {
				var count int
				require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
				require.Zero(t, count, "coverage compilation must not probe, reserve or bill")
			}
		})
	}
}

func TestMonitoringProbePlanDraftSameSnapshotPostgres(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	var account int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES('Snapshot draft','openai','apikey') RETURNING id`).Scan(&account))
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := service.DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RequestsPerDay, policy.RecoveryReservePercent = true, 100, 0
	policy, err := budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	savedPolicy, err := loadMonitoringProbeBudgetSettings(ctx, tx, "")
	require.NoError(t, err) // establish the snapshot before the external write
	native := service.NewScheduledTestService(NewScheduledTestPlanRepository(db), nil)
	_, err = native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "other", CronExpression: "0 * * * *", Enabled: true, MaxResults: 50})
	require.NoError(t, err)
	draft := &service.MonitoringProbePlanDraft{AccountID: account, ModelID: "new", CronExpression: "0 * * * *", Enabled: true, MaxResults: 50}
	snapshot, err := compileMonitoringProbeCoverage(ctx, tx, savedPolicy, nil, draft)
	require.NoError(t, err)
	require.Zero(t, snapshot.PlanChange.CurrentMinimumRequestsPerDay, "a new external plan must not enter half of the old snapshot")
	require.EqualValues(t, 24, snapshot.PlanChange.DeltaMinimumRequestsPerDay)
	require.EqualValues(t, 24, snapshot.MinimumTotalRequestsPerDay)
	require.NoError(t, tx.Commit())
	current, err := budget.PreviewCoverage(ctx, policy, draft)
	require.NoError(t, err)
	require.EqualValues(t, 24, current.PlanChange.CurrentMinimumRequestsPerDay)
	require.EqualValues(t, 24, current.PlanChange.DeltaMinimumRequestsPerDay)
	require.EqualValues(t, 48, current.MinimumTotalRequestsPerDay)
	for _, bad := range [][]*service.MonitoringProbePlanDraft{{nil}, {draft, draft}} {
		_, err := budget.PreviewCoverage(ctx, policy, bad...)
		require.ErrorIs(t, err, service.ErrMonitoringProbePlanDraft)
	}
	_, err = budget.PreviewCoverage(service.WithObserverScope(ctx, []int64{1}), policy, draft)
	require.ErrorIs(t, err, service.ErrObserverScope)
	// Imported 2FA plans keep their original enrollment boundary even if a
	// caller proposes a different kind of draft for the same numeric ID.
	var imported int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,pelican_config,next_run_at)
 VALUES($1,'model-a','0 * * * *',false,'{"quality":{"action":"openai_two_fa_admission"}}',NOW()) RETURNING id`, account).Scan(&imported))
	draft.PlanID = imported
	_, err = budget.PreviewCoverage(ctx, policy, draft)
	require.ErrorIs(t, err, service.ErrMonitoringProbePlanDraft)
}

func TestMonitoringProbeCoverageV1SharedCredentialPostgres(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	require.NoError(t, NewSettingRepository(client).SetMultiple(ctx, map[string]string{
		service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v1",
	}))
	cfg := &config.Config{}
	cfg.Totp.EncryptionKey = strings.Repeat("ab", 32)
	cipher, err := NewAESEncryptor(cfg)
	require.NoError(t, err)
	svc := service.NewChannelMonitorService(NewChannelMonitorRepository(client, db), cipher)
	for i := 1; i <= 2; i++ {
		_, err := svc.Create(ctx, service.ChannelMonitorCreateParams{
			Name: fmt.Sprintf("shared-v1-%d", i), Provider: service.MonitorProviderOpenAI,
			Endpoint: fmt.Sprintf("https://203.0.113.%d/v1", i), APIKey: "same-real-v1-fixture-key",
			PrimaryModel: "model-a", Enabled: true, IntervalSeconds: 60,
		})
		require.NoError(t, err)
	}
	var distinctCiphertexts int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(DISTINCT api_key_encrypted) FROM channel_monitors`).Scan(&distinctCiphertexts))
	require.Equal(t, 2, distinctCiphertexts, "random nonces must not obscure the identical final key")
	policy := monitoringBudgetPolicy()
	policy.KeyRequestsPerMinute, policy.RequestsPerDay, policy.RecoveryReservePercent = 2, 10000, 0
	preview, err := NewMonitoringProbeBudgetRepository(db).PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.False(t, preview.CanSave, "5760 model/HEAD calls sharing one key must not fit 2880 key capacity")
	require.Contains(t, preview.BlockingReasons, "periodic_key_capacity")
	require.EqualValues(t, 1, preview.PeriodicCredentials.CredentialGroups)
	require.EqualValues(t, 5760, preview.PeriodicCredentials.MaxAttributionsPerDay)
	require.Zero(t, preview.PeriodicCredentials.UnresolvedActiveTargets)
	_, err = NewMonitoringProbeBudgetRepository(db).SaveSettings(ctx, policy)
	require.ErrorContains(t, err, "periodic_key_capacity")
	policy.KeyRequestsPerMinute = 4
	policy, err = NewMonitoringProbeBudgetRepository(db).SaveSettings(ctx, policy)
	require.NoError(t, err, "exact equality repairs the shared-key capacity without changing any probe")
	loaded, err := NewMonitoringProbeBudgetRepository(db).Summary(ctx)
	require.NoError(t, err)
	require.True(t, loaded.Coverage.CanSave)
	require.EqualValues(t, 5760, loaded.Coverage.PeriodicCredentials.KeyDayCapacity)
	encoded, err := json.Marshal(loaded)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "same-real-v1-fixture-key")
	require.NotContains(t, string(encoded), config.UpstreamKeyFingerprint("same-real-v1-fixture-key"))
}

func TestMonitoringProbeCoverageV1CredentialCRUDPostgres(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	require.NoError(t, NewSettingRepository(client).SetMultiple(ctx, map[string]string{
		service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v1",
	}))
	cfg := &config.Config{}
	cfg.Totp.EncryptionKey = strings.Repeat("ab", 32)
	cipher, err := NewAESEncryptor(cfg)
	require.NoError(t, err)
	monitors := NewChannelMonitorRepository(client, db)
	svc := service.NewChannelMonitorService(monitors, cipher)
	policy := monitoringBudgetPolicy()
	policy.KeyRequestsPerMinute = 2
	_, err = NewMonitoringProbeBudgetRepository(db).SaveSettings(ctx, policy)
	require.NoError(t, err)
	params := service.ChannelMonitorCreateParams{Name: "credential-first", Provider: service.MonitorProviderOpenAI,
		Endpoint: "https://203.0.113.1/v1", APIKey: "first-fixture", PrimaryModel: "model-a", Enabled: true, IntervalSeconds: 60}
	first, err := svc.Create(ctx, params)
	require.NoError(t, err)
	params.Name, params.Endpoint = "credential-second", "https://203.0.113.2/v1"
	_, err = svc.Create(ctx, params)
	require.ErrorContains(t, err, "periodic_key_capacity", "cross-site copies do not multiply one key allowance")
	params.APIKey = "independent-fixture"
	second, err := svc.Create(ctx, params)
	require.NoError(t, err, "independent keys retain their individual capacity")
	before, err := monitors.GetByID(ctx, second.ID)
	require.NoError(t, err)
	key := "first-fixture"
	_, err = svc.Update(ctx, second.ID, service.ChannelMonitorUpdateParams{APIKey: &key})
	require.ErrorContains(t, err, "periodic_key_capacity")
	after, err := monitors.GetByID(ctx, second.ID)
	require.NoError(t, err)
	require.Equal(t, before, after, "a rejected credential edit rolls back ciphertext and evidence together")
	copy, err := svc.Duplicate(ctx, first.ID, 0, "fixture-admin", "credential-copy")
	require.NoError(t, err)
	require.False(t, copy.Enabled)
	storedCopy, err := monitors.GetByID(ctx, copy.ID)
	require.NoError(t, err)
	require.Equal(t, []string{config.UpstreamKeyFingerprint("first-fixture")}, service.ValidatedChannelMonitorBudgetCredentials(storedCopy))
	enabled := true
	_, err = svc.Update(ctx, copy.ID, service.ChannelMonitorUpdateParams{Enabled: &enabled})
	require.ErrorContains(t, err, "periodic_key_capacity")
	enabled = false
	_, err = svc.Update(ctx, first.ID, service.ChannelMonitorUpdateParams{Enabled: &enabled})
	require.NoError(t, err, "manual disabling stays available")
	enabled = true
	_, err = svc.Update(ctx, copy.ID, service.ChannelMonitorUpdateParams{Enabled: &enabled})
	require.NoError(t, err, "capacity is reusable after the original copy is disabled")
	for _, table := range []string{"monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "channel_monitor_histories", "usage_logs"} {
		var count int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		require.Zero(t, count, "CRUD/preflight never send probes or create usage")
	}
}

func TestMonitoringProbeCoverageV1CredentialEvidencePostgres(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	require.NoError(t, NewSettingRepository(client).SetMultiple(ctx, map[string]string{
		service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v1",
	}))
	cfg := &config.Config{}
	cfg.Totp.EncryptionKey = strings.Repeat("ab", 32)
	cipher, err := NewAESEncryptor(cfg)
	require.NoError(t, err)
	repo := NewChannelMonitorRepository(client, db)
	svc := service.NewChannelMonitorService(repo, cipher)
	m, err := svc.Create(ctx, service.ChannelMonitorCreateParams{Name: "legacy-credential", Provider: service.MonitorProviderOpenAI,
		Endpoint: "https://203.0.113.1/v1", APIKey: "legacy-fixture", PrimaryModel: "model-a", Enabled: true, IntervalSeconds: 60})
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE channel_monitors SET extra_headers=extra_headers-$1 WHERE id=$2`, service.ChannelMonitorBudgetCredentialScopeMetadataKey, m.ID)
	require.NoError(t, err)
	legacy, err := repo.GetByID(ctx, m.ID)
	require.NoError(t, err)
	budget := NewMonitoringProbeBudgetRepository(db)
	preview, err := budget.PreviewCoverage(ctx, monitoringBudgetPolicy())
	require.NoError(t, err)
	require.EqualValues(t, 1, preview.PeriodicCredentials.UnresolvedActiveTargets)
	_, err = svc.Get(ctx, m.ID)
	require.NoError(t, err)
	unchanged, err := repo.GetByID(ctx, m.ID)
	require.NoError(t, err)
	require.Equal(t, legacy, unchanged, "GET and preview must not decrypt to publish or rewrite legacy evidence")
	policy := monitoringBudgetPolicy()
	policy.KeyRequestsPerMinute = 1
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err, "missing identity evidence alone cannot prove a shortfall")
	_, err = svc.ListEnabledMonitors(ctx)
	require.NoError(t, err, "original startup decrypts and backfills without an outgoing probe")
	current, err := repo.GetByID(ctx, m.ID)
	require.NoError(t, err)
	require.Equal(t, []string{config.UpstreamKeyFingerprint("legacy-fixture")}, service.ValidatedChannelMonitorBudgetCredentials(current))
	require.NotContains(t, current.ExtraHeaders, service.ChannelMonitorBudgetCredentialScopeMetadataKey)
	preview, err = budget.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.False(t, preview.CanSave, "publication must reveal an existing shortfall, not reject the observation")
	require.Contains(t, preview.BlockingReasons, "periodic_key_capacity")
	withoutEvidence := *current
	withoutEvidence.BudgetCredentialScope = nil
	require.Equal(t, legacy, &withoutEvidence, "backfill changes no ciphertext, cadence, timestamps, manual controls or check result")
	stale := *current
	stale.BudgetCredentialScope = nil
	_, err = db.ExecContext(ctx, `UPDATE channel_monitors SET extra_headers=extra_headers || '{"Api-Key":"rotated-final-fixture"}'::jsonb WHERE id=$1`, m.ID)
	require.NoError(t, err)
	updated, err := repo.RecordBudgetCredentialScope(ctx, &stale)
	require.NoError(t, err)
	require.False(t, updated, "late observation cannot clear evidence for another header configuration")
	_, err = budget.PreviewCoverage(ctx, monitoringBudgetPolicy())
	require.ErrorIs(t, err, service.ErrMonitoringProbeBudgetConflict, "a fresh default must not bypass the saved revision")
	preview, err = budget.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.EqualValues(t, 1, preview.PeriodicCredentials.UnresolvedActiveTargets)
	_, err = svc.ListEnabledMonitors(ctx)
	require.NoError(t, err)
	current, err = repo.GetByID(ctx, m.ID)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{config.UpstreamKeyFingerprint("legacy-fixture"), config.UpstreamKeyFingerprint("rotated-final-fixture")}, service.ValidatedChannelMonitorBudgetCredentials(current))
	_, err = db.ExecContext(ctx, `UPDATE channel_monitors SET api_key_encrypted='unreadable-fixture' WHERE id=$1`, m.ID)
	require.NoError(t, err)
	_, err = svc.ListEnabledMonitors(ctx)
	require.NoError(t, err)
	current, err = repo.GetByID(ctx, m.ID)
	require.NoError(t, err)
	require.Nil(t, current.BudgetCredentialScope, "failed decryption must not retain or regenerate a known key")
	for _, table := range []string{"monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "channel_monitor_histories", "usage_logs"} {
		var count int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		require.Zero(t, count)
	}
}

func TestMonitoringProbeCoverageV1CredentialSerializeWritesPostgres(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	require.NoError(t, NewSettingRepository(client).SetMultiple(ctx, map[string]string{
		service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v1",
	}))
	cfg := &config.Config{}
	cfg.Totp.EncryptionKey = strings.Repeat("ab", 32)
	cipher, err := NewAESEncryptor(cfg)
	require.NoError(t, err)
	svc := service.NewChannelMonitorService(NewChannelMonitorRepository(client, db), cipher)
	var second int64
	for i := 0; i < 2; i++ {
		m, err := svc.Create(ctx, service.ChannelMonitorCreateParams{Name: fmt.Sprintf("serialize-key-%d", i),
			Provider: service.MonitorProviderOpenAI, Endpoint: "https://203.0.113.1/v1", APIKey: fmt.Sprintf("fixture-%d", i),
			PrimaryModel: "model-a", Enabled: true, IntervalSeconds: 60})
		require.NoError(t, err)
		second = m.ID
	}
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.KeyRequestsPerMinute = 4
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		policy.KeyRequestsPerMinute = 2
		_, err := budget.SaveSettings(ctx, policy)
		results <- err
	}()
	go func() {
		defer wg.Done()
		<-start
		key := "fixture-0"
		_, err := svc.Update(ctx, second, service.ChannelMonitorUpdateParams{APIKey: &key})
		results <- err
	}()
	close(start)
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else {
			require.ErrorContains(t, err, "periodic_key_capacity")
		}
	}
	require.Equal(t, 1, successes, "individually valid capacity and key changes must not commit an impossible combination")
	current, err := budget.GetSettings(ctx)
	require.NoError(t, err)
	preview, err := budget.PreviewCoverage(ctx, current)
	require.NoError(t, err)
	require.True(t, preview.CanSave)
}

func TestMonitoringProbeCoverageCountsScheduledQualityAndGroups(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	var account, group int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status) VALUES('coverage-quality','openai','apikey','active') RETURNING id`).Scan(&account))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('coverage-group','openai','active') RETURNING id`).Scan(&group))
	config := `{"question_kind":"candy","parallel_count":3,"model_ids":["model-a","model-b"],"quality":{"action":"observe_only","judge":{"kind":"jev","prompt":"compare"}}}`
	_, err := db.ExecContext(ctx, `INSERT INTO scheduled_test_plans(account_id,model_id,cron_expression,enabled,pelican_config,next_run_at)
 VALUES($1,'model-a','0 * * * *',true,$2,NOW())`, account, config)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO pelican_group_test_plans(group_id,model_id,cron_expression,enabled,pelican_config,next_run_at)
 VALUES($1,'model-a','0 * * * *',true,'{"parallel_count":2}',NOW())`, group)
	require.NoError(t, err)
	repo := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay = 300 // quality: 24 * (2 models * 3 samples) * (answer + judge); group: 24 * 2
	_, err = repo.SaveSettings(ctx, policy)
	require.ErrorContains(t, err, "day_capacity", "the 336-call daily target must not fit in a 300-call budget")
	var count int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM settings WHERE key=$1`, service.MonitoringProbeBudgetSettingKey).Scan(&count))
	require.Zero(t, count, "failed preflight must leave the policy unchanged")
	policy.RequestsPerDay = 336
	policy, err = repo.SaveSettings(ctx, policy)
	require.NoError(t, err)
	preview, err := NewMonitoringProbeBudgetRepository(db).PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.EqualValues(t, 336, preview.MinimumTotalRequestsPerDay)
	require.EqualValues(t, 192, preview.ScheduledSamples)
	require.EqualValues(t, 144, preview.MinimumJudgeRequests)
	_, err = db.ExecContext(ctx, `UPDATE accounts SET status='disabled' WHERE id=$1`, account)
	require.NoError(t, err)
	preview, err = repo.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.EqualValues(t, 336, preview.MinimumTotalRequestsPerDay, "recovery plans are not excluded for disabled accounts")
	_, err = db.ExecContext(ctx, `UPDATE groups SET deleted_at=NOW() WHERE id=$1`, group)
	require.NoError(t, err)
	preview, err = repo.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.EqualValues(t, 288, preview.MinimumTotalRequestsPerDay)
	for _, table := range []string{"monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "scheduled_test_results", "pelican_group_test_results"} {
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		require.Zero(t, count, "preview and configuration saves are not probe executions")
	}
}

func TestMonitoringProbeCoveragePeriodicMinutePostgresWrites(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	account, group := coverageScheduleOwners(t, db)
	settings := NewSettingRepository(client)
	require.NoError(t, settings.SetMultiple(ctx, map[string]string{service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v1"}))
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerMinute, policy.RequestsPerDay, policy.RecoveryReservePercent = 3, 100000, 0
	policy, err := budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	monitor := &service.ChannelMonitor{Name: "minute-v1", Provider: service.MonitorProviderOpenAI,
		Endpoint: "https://minute.invalid/v1", APIKey: "minute-private-fixture", PrimaryModel: "model-a", IntervalSeconds: 60, Enabled: true}
	monitors := NewChannelMonitorRepository(client, db)
	require.NoError(t, monitors.Create(ctx, monitor))
	native := service.NewScheduledTestService(NewScheduledTestPlanRepository(db), nil)
	plan, err := native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "model-a", CronExpression: "* * * * *", Enabled: true, MaxResults: 50})
	require.NoError(t, err)
	view, err := budget.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.EqualValues(t, 4320, view.MinimumTotalRequestsPerDay)
	require.True(t, view.CanSave, "V1 and one account plan exactly fill three requests per minute across the day")
	before, err := NewScheduledTestPlanRepository(db).GetByID(ctx, plan.ID)
	require.NoError(t, err)
	for _, mutation := range []string{"budget", "account_create", "account_update", "group_create", "v1_update"} {
		t.Run(mutation, func(t *testing.T) {
			switch mutation {
			case "budget":
				candidate := policy
				candidate.RequestsPerMinute = 2
				_, err = budget.SaveSettings(ctx, candidate)
			case "account_create":
				_, err = native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "model-b", CronExpression: "0 * * * *", Enabled: true, MaxResults: 50})
			case "account_update":
				candidate := *plan
				candidate.PelicanConfig = &service.PelicanTestConfig{QuestionKind: "pelican", Prompt: "draw fixture", ParallelCount: 2, ReasoningEffort: "medium"}
				_, err = native.UpdatePlan(ctx, &candidate)
			case "group_create":
				candidate := newPelicanGroupTestPlan(group, true, time.Now().UTC())
				candidate.CronExpression = "0 * * * *"
				_, err = NewPelicanGroupTestRepository(db).CreatePlan(ctx, candidate)
			case "v1_update":
				candidate := *monitor
				candidate.ExtraModels = []string{"model-b"}
				err = monitors.Update(ctx, &candidate)
			}
			require.ErrorContains(t, err, "periodic_minute_capacity", "all native writes must consume the original combined compiler")
			current, readErr := NewScheduledTestPlanRepository(db).GetByID(ctx, plan.ID)
			require.NoError(t, readErr)
			require.Equal(t, before, current, "failed edits must roll back rule fields and next_run_at")
			currentPolicy, readErr := budget.GetSettings(ctx)
			require.NoError(t, readErr)
			require.Equal(t, policy, currentPolicy)
			currentMonitor, readErr := monitors.GetByID(ctx, monitor.ID)
			require.NoError(t, readErr)
			require.Empty(t, currentMonitor.ExtraModels)
			var plans, groupPlans int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM scheduled_test_plans),(SELECT count(*) FROM pelican_group_test_plans)`).Scan(&plans, &groupPlans))
			require.Equal(t, 1, plans)
			require.Zero(t, groupPlans)
		})
	}
	plan.Enabled = false
	_, err = native.UpdatePlan(ctx, plan)
	require.NoError(t, err, "pausing the account plan frees its original contribution")
	policy.RequestsPerMinute = 2
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err, "two requests per minute exactly fit the remaining V1 monitor")
	monitor.Enabled = false
	require.NoError(t, monitors.Update(ctx, monitor))
	policy.RequestsPerMinute = 1
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	plan.Enabled = true
	_, err = native.UpdatePlan(ctx, plan)
	require.NoError(t, err)
	view, err = budget.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.EqualValues(t, 1440, view.MinimumTotalRequestsPerDay)
	require.True(t, view.CanSave)
	for _, table := range []string{"monitoring_probe_budget_leases", "monitoring_probe_budget_counters", "scheduled_test_results", "pelican_group_test_results", "usage_logs"} {
		var count int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		require.Zero(t, count, "previews and configuration recovery do not send or bill probes")
	}
}

func TestMonitoringProbeCoveragePeriodicMinuteSerializes(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	account, group := coverageScheduleOwners(t, db)
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerMinute, policy.RequestsPerDay, policy.RecoveryReservePercent = 3, 100000, 0
	policy, err := budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	plan := coverageAccountPlan(account)
	plan.CronExpression, plan.PelicanConfig.ParallelCount = "* * * * *", 1
	_, err = NewScheduledTestPlanRepository(db).Create(ctx, plan)
	require.NoError(t, err)
	start, results := make(chan struct{}), make(chan error, 2)
	var workers sync.WaitGroup
	workers.Go(func() {
		<-start
		candidate := policy
		candidate.RequestsPerMinute = 1
		_, saveErr := NewMonitoringProbeBudgetRepository(db).SaveSettings(ctx, candidate)
		results <- saveErr
	})
	workers.Go(func() {
		<-start
		candidate := newPelicanGroupTestPlan(group, true, time.Now().UTC())
		candidate.CronExpression, candidate.PelicanConfig.ParallelCount = "* * * * *", 1
		_, saveErr := NewPelicanGroupTestRepository(db).CreatePlan(ctx, candidate)
		results <- saveErr
	})
	close(start)
	workers.Wait()
	close(results)
	passed, rejected := 0, 0
	for result := range results {
		if result == nil {
			passed++
		} else {
			require.ErrorContains(t, result, "periodic_minute_capacity")
			rejected++
		}
	}
	require.Equal(t, 1, passed, "the shared short lock must prevent two individually valid edits from combining into an impossible cadence")
	require.Equal(t, 1, rejected)
	current, err := budget.GetSettings(ctx)
	require.NoError(t, err)
	view, err := budget.PreviewCoverage(ctx, current)
	require.NoError(t, err)
	require.True(t, view.CanSave)
	require.LessOrEqual(t, view.MinimumTotalRequestsPerDay, view.RegularMinuteCapacity*1440)
}

func TestMonitoringProbeCoveragePeriodicMinuteCandyRollback(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	_, group := coverageScheduleOwners(t, db)
	settings := NewSettingRepository(client)
	require.NoError(t, settings.SetMultiple(ctx, map[string]string{service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v2"}))
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerMinute, policy.RequestsPerDay, policy.RecoveryReservePercent = 1, 100000, 0
	policy, err := budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	v2 := NewChannelMonitorV2Repository(db)
	cfg, err := v2.GetConfig(ctx)
	require.NoError(t, err)
	version := cfg.Version
	original := *cfg
	cfg.Enabled, cfg.Platforms, cfg.GroupIDs = true, []service.ChannelMonitorV2PlatformConfig{{Platform: service.PlatformOpenAI, Enabled: true, Models: []string{"model-a", "model-b"}}}, []int64{group}
	cfg.CandyProbes = []service.ChannelMonitorV2CandyProbe{{Enabled: true, GroupID: group, Model: "model-a", IntervalMinutes: 1}, {Enabled: true, GroupID: group, Model: "model-b", IntervalMinutes: 1}}
	_, err = v2.UpdateConfig(ctx, *cfg, cfg.Version)
	require.ErrorContains(t, err, "periodic_minute_capacity")
	unchanged, err := v2.GetConfig(ctx)
	require.NoError(t, err)
	require.Equal(t, version, unchanged.Version)
	require.Equal(t, &original, unchanged, "rejected writes must preserve the original factory configuration, including its enabled state")
	cfg.CandyProbes[1].IntervalMinutes = 2
	_, err = v2.UpdateConfig(ctx, *cfg, cfg.Version)
	require.ErrorContains(t, err, "periodic_minute_capacity", "a slower second source still exceeds the combined minute limit")
	cfg.CandyProbes[1].Enabled = false
	cfg, err = v2.UpdateConfig(ctx, *cfg, cfg.Version)
	require.NoError(t, err)
	view, err := budget.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.EqualValues(t, 1440, view.MinimumCandyRequests)
	require.True(t, view.CanSave)
	require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorEnabled, "false"))
	cfg.CandyProbes[1].Enabled = true
	_, err = v2.UpdateConfig(ctx, *cfg, cfg.Version)
	require.NoError(t, err, "inactive monitoring configuration remains editable")
	err = settings.SetMultiple(ctx, map[string]string{service.SettingKeyChannelMonitorEnabled: "true", "minute_atomic_marker": "not-committed"})
	require.ErrorContains(t, err, "periodic_minute_capacity")
	read, err := settings.GetMultiple(ctx, []string{service.SettingKeyChannelMonitorEnabled, "minute_atomic_marker"})
	require.NoError(t, err)
	require.Equal(t, "false", read[service.SettingKeyChannelMonitorEnabled])
	require.Empty(t, read["minute_atomic_marker"], "batch settings changes must roll back as one transaction")
	policy.Enabled = false
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorEnabled, "true"))
	view, err = budget.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.EqualValues(t, 2160, view.MinimumCandyRequests)
	require.True(t, view.CanSave, "observation mode does not silently enforce the minute rule")
	policy.Enabled, policy.RequestsPerMinute = true, 2
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err, "raising the minute limit restores enforced monitoring")
	for _, table := range []string{"channel_monitor_v2_candy_results", "monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "usage_logs"} {
		var count int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		require.Zero(t, count)
	}
}

func TestMonitoringProbeCoverageSerializesV1AndBudget(t *testing.T) {
	for _, operation := range []string{"create", "update", "enable", "mode", "bulk", "delete_mode", "delete_enabled"} {
		t.Run(operation, func(t *testing.T) {
			db, client := newBillingAuditDatabase(t)
			ctx := t.Context()
			settings := NewSettingRepository(client)
			mode, enabled := "v1", "true"
			if operation == "mode" || operation == "bulk" || operation == "delete_mode" {
				mode = "v2"
			}
			if operation == "delete_enabled" {
				enabled = "false"
			}
			require.NoError(t, settings.SetMultiple(ctx, map[string]string{service.SettingKeyChannelMonitorMode: mode, service.SettingKeyChannelMonitorEnabled: enabled}))
			budget := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.RequestsPerDay, policy.RecoveryReservePercent = 5000, 0
			policy, err := budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			monitor := &service.ChannelMonitor{Name: "serialize-v1", Provider: service.MonitorProviderOpenAI,
				Endpoint: "https://coverage.invalid/v1", APIKey: "private-fixture", PrimaryModel: "model-a", ExtraModels: []string{"model-b"},
				IntervalSeconds: 60, Enabled: operation != "enable"}
			if operation == "update" {
				monitor.IntervalSeconds = 120
			}
			if operation != "create" {
				require.NoError(t, NewChannelMonitorRepository(client, db).Create(ctx, monitor))
			}
			start, results := make(chan struct{}), make(chan error, 2)
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				candidate := policy
				candidate.RequestsPerDay = 3000
				_, err := NewMonitoringProbeBudgetRepository(db).SaveSettings(ctx, candidate)
				results <- err
			}()
			go func() {
				defer wg.Done()
				<-start
				var err error
				switch operation {
				case "create":
					err = NewChannelMonitorRepository(client, db).Create(ctx, monitor)
				case "update", "enable":
					monitor.IntervalSeconds, monitor.Enabled = 60, true
					err = NewChannelMonitorRepository(client, db).Update(ctx, monitor)
				case "mode":
					err = NewSettingRepository(client).Set(ctx, service.SettingKeyChannelMonitorMode, "v1")
				case "bulk":
					err = NewSettingRepository(client).SetMultiple(ctx, map[string]string{service.SettingKeyChannelMonitorMode: "v1", "v1_atomic_marker": "committed"})
				case "delete_mode":
					err = NewSettingRepository(client).Delete(ctx, service.SettingKeyChannelMonitorMode)
				case "delete_enabled":
					err = NewSettingRepository(client).Delete(ctx, service.SettingKeyChannelMonitorEnabled)
				}
				results <- err
			}()
			close(start)
			wg.Wait()
			close(results)
			var successes int
			for err := range results {
				if err == nil {
					successes++
				} else {
					require.ErrorContains(t, err, "day_capacity")
				}
			}
			require.Equal(t, 1, successes, "concurrent individually valid edits must not create an impossible combination")
			stored, err := budget.GetSettings(ctx)
			require.NoError(t, err)
			coverage, err := NewMonitoringProbeBudgetRepository(db).PreviewCoverage(ctx, stored)
			require.NoError(t, err)
			require.True(t, coverage.CanSave)
			require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorEnabled, "false"))
			stored.RequestsPerDay = 1
			_, err = budget.SaveSettings(ctx, stored)
			require.NoError(t, err, "disabling active probes remains a repair path")
		})
	}
}

func TestMonitoringProbeCoverageV1InventoryModesAndUnknown(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	repo := NewChannelMonitorRepository(client, db)
	for _, mode := range []string{service.MonitorCheckModeProbe, service.MonitorCheckModeQuota, service.MonitorCheckModeQuotaProbe} {
		require.NoError(t, repo.Create(ctx, &service.ChannelMonitor{Name: mode, Provider: service.MonitorProviderOpenAI,
			APIKey: "private-fixture", PrimaryModel: "model-a", ExtraModels: []string{"model-b"}, Enabled: true, CheckMode: mode, IntervalSeconds: 60}))
	}
	budget := NewMonitoringProbeBudgetRepository(db)
	policy, err := budget.GetSettings(ctx)
	require.NoError(t, err)
	coverage, err := budget.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.EqualValues(t, 3, coverage.ActiveMonitors, "absent runtime settings preserve the original default-on V1")
	require.EqualValues(t, 2, coverage.ActiveQuotaMonitors)
	require.EqualValues(t, 8640, coverage.MinimumActiveRequests)
	require.EqualValues(t, 2880, coverage.ActiveMonitorRuns)
	require.Contains(t, coverage.Warnings, "active_quota_unestimated")
	raw, err := json.Marshal(coverage)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "private-fixture")
	settings := NewSettingRepository(client)
	for _, mode := range []string{"v2", "v3"} {
		require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorMode, mode))
		coverage, err = budget.PreviewCoverage(ctx, policy)
		require.NoError(t, err)
		require.True(t, coverage.ActiveInventoryComplete)
		require.Zero(t, coverage.ActiveMonitors)
		require.Zero(t, coverage.MinimumActiveRequests)
	}
	require.NoError(t, settings.Delete(ctx, service.SettingKeyChannelMonitorMode))
	_, err = db.ExecContext(ctx, `UPDATE channel_monitors SET primary_model=' ' WHERE check_mode='probe'`)
	require.NoError(t, err)
	coverage, err = budget.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.EqualValues(t, 1, coverage.UnresolvedActiveMonitors)
	require.EqualValues(t, 4320, coverage.MinimumActiveRequests)
	require.Contains(t, coverage.Warnings, "active_unresolved")
	_, err = db.ExecContext(ctx, `INSERT INTO channel_monitors(name,provider,endpoint,api_key_encrypted,primary_model,extra_models,enabled,interval_seconds,created_by)
 SELECT 'bounded-v1','openai','https://coverage.invalid/v1','private-fixture','model-a','[]'::jsonb,true,3600,0 FROM generate_series(1,$1)`, monitoringCoverageInventoryLimit)
	require.NoError(t, err)
	coverage, err = budget.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.False(t, coverage.ActiveInventoryComplete)
	require.EqualValues(t, monitoringCoverageInventoryLimit, coverage.ActiveMonitors)
	require.Contains(t, coverage.Warnings, "active_inventory_truncated")
}

func TestMonitoringProbeCoverageIncludesActiveCandy(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	_, group := coverageScheduleOwners(t, db)
	settings := NewSettingRepository(client)
	require.NoError(t, settings.SetMultiple(ctx, map[string]string{service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v2"}))
	v2 := NewChannelMonitorV2Repository(db)
	cfg, err := v2.GetConfig(ctx)
	require.NoError(t, err)
	cfg.Enabled = true
	cfg.Platforms = []service.ChannelMonitorV2PlatformConfig{{Platform: service.PlatformOpenAI, Enabled: true}}
	cfg.CandyProbes = []service.ChannelMonitorV2CandyProbe{{GroupID: group, Enabled: true, Model: "model-a", IntervalMinutes: 1}}
	_, err = v2.UpdateConfig(ctx, *cfg, cfg.Version)
	require.NoError(t, err)
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay = 1000
	_, err = budget.SaveSettings(ctx, policy)
	require.ErrorContains(t, err, "day_capacity", "one healthy candy sample per minute requires at least 1440 calls/day")
	policy.RequestsPerDay = 1440
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	preview, err := budget.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.EqualValues(t, 1440, preview.MinimumTotalRequestsPerDay)
	require.EqualValues(t, 1, preview.CandyProbes)
	require.EqualValues(t, 1440, preview.MinimumCandyRequests)
	require.True(t, preview.CandyInventoryComplete)
	require.Zero(t, preview.MinimumScheduledRequests, "candy must not masquerade as a saved account/group plan")
	for _, table := range []string{"channel_monitor_v2_candy_results", "monitoring_probe_budget_counters", "monitoring_probe_budget_leases"} {
		var count int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		require.Zero(t, count, "preflight does not execute or bill a probe")
	}
}

func TestMonitoringProbeCoverageSerializesCandyAndBudget(t *testing.T) {
	for _, operation := range []string{"config", "mode", "bulk", "delete_enabled"} {
		t.Run(operation, func(t *testing.T) {
			db, client := newBillingAuditDatabase(t)
			ctx := t.Context()
			_, group := coverageScheduleOwners(t, db)
			settings := NewSettingRepository(client)
			require.NoError(t, settings.SetMultiple(ctx, map[string]string{service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v1"}))
			budget := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.RequestsPerDay = 2000
			policy, err := budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			v2 := NewChannelMonitorV2Repository(db)
			cfg, err := v2.GetConfig(ctx)
			require.NoError(t, err)
			cfg.Enabled = operation != "config"
			cfg.Platforms = []service.ChannelMonitorV2PlatformConfig{{Platform: service.PlatformOpenAI, Enabled: true}}
			cfg.CandyProbes = []service.ChannelMonitorV2CandyProbe{{GroupID: group, Enabled: true, Model: "model-a", IntervalMinutes: 1}}
			cfg, err = v2.UpdateConfig(ctx, *cfg, cfg.Version)
			require.NoError(t, err)
			if operation == "config" {
				require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorMode, "v2"))
			}
			if operation == "delete_enabled" {
				require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorEnabled, "false"))
				require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorMode, "v2"))
			}
			start, results := make(chan struct{}), make(chan error, 2)
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				policy.RequestsPerDay = 1000
				_, err := budget.SaveSettings(ctx, policy)
				results <- err
			}()
			go func() {
				defer wg.Done()
				<-start
				var err error
				switch operation {
				case "config":
					cfg.Enabled = true
					_, err = v2.UpdateConfig(ctx, *cfg, cfg.Version)
				case "mode":
					err = settings.Set(ctx, service.SettingKeyChannelMonitorMode, "v2")
				case "bulk":
					err = settings.SetMultiple(ctx, map[string]string{service.SettingKeyChannelMonitorMode: "v2", "coverage_atomic_marker": "committed"})
				case "delete_enabled":
					err = settings.Delete(ctx, service.SettingKeyChannelMonitorEnabled)
				}
				results <- err
			}()
			close(start)
			wg.Wait()
			close(results)
			successes := 0
			for err := range results {
				if err == nil {
					successes++
				} else {
					require.ErrorContains(t, err, "day_capacity")
				}
			}
			require.Equal(t, 1, successes, "individually valid edits cannot commit an impossible combination")
			policy, err = budget.GetSettings(ctx)
			require.NoError(t, err)
			preview, err := budget.PreviewCoverage(ctx, policy)
			require.NoError(t, err)
			require.True(t, preview.CanSave)
			// Disabling remains available without changing the usage counters.
			require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorEnabled, "false"))
			cfg, err = v2.GetConfig(ctx)
			require.NoError(t, err)
			cfg.Enabled = false
			_, err = v2.UpdateConfig(ctx, *cfg, cfg.Version)
			require.NoError(t, err)
			policy.RequestsPerDay = 1
			_, err = budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
		})
	}
}

func TestMonitoringProbeCoverageCandyReadsExecutableScope(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	_, group := coverageScheduleOwners(t, db)
	var composite, inactive, deleted, wrongPlatform int64
	for _, item := range []struct {
		id       *int64
		platform string
		status   string
	}{{&composite, service.PlatformComposite, "active"}, {&inactive, service.PlatformOpenAI, "inactive"}, {&deleted, service.PlatformOpenAI, "active"}, {&wrongPlatform, service.PlatformAnthropic, "active"}} {
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('candy-scope-'||$1||'-'||$2,$1,$2) RETURNING id`, item.platform, item.status).Scan(item.id))
	}
	_, err := db.ExecContext(ctx, `UPDATE groups SET deleted_at=NOW() WHERE id=$1`, deleted)
	require.NoError(t, err)
	settings := NewSettingRepository(client)
	require.NoError(t, settings.SetMultiple(ctx, map[string]string{service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v2"}))
	v2 := NewChannelMonitorV2Repository(db)
	cfg, err := v2.GetConfig(ctx)
	require.NoError(t, err)
	cfg.Enabled = true
	cfg.Platforms = []service.ChannelMonitorV2PlatformConfig{{Platform: service.PlatformOpenAI, Enabled: true, Models: []string{"display-only"}}}
	for _, id := range []int64{group, composite, inactive, deleted, wrongPlatform, -1} {
		cfg.CandyProbes = append(cfg.CandyProbes, service.ChannelMonitorV2CandyProbe{GroupID: id, Enabled: true, Model: "probe-model", IntervalMinutes: 1})
	}
	cfg.CandyProbes = append(cfg.CandyProbes, service.ChannelMonitorV2CandyProbe{GroupID: group, Enabled: false, Model: "disabled", IntervalMinutes: 1})
	cfg, err = v2.UpdateConfig(ctx, *cfg, cfg.Version)
	require.NoError(t, err)
	budget := NewMonitoringProbeBudgetRepository(db)
	policy, err := budget.GetSettings(ctx)
	require.NoError(t, err)
	check := func(want int64) {
		t.Helper()
		preview, err := NewMonitoringProbeBudgetRepository(db).PreviewCoverage(ctx, policy)
		require.NoError(t, err)
		require.Equal(t, want, preview.CandyProbes)
		require.Equal(t, want*1440, preview.MinimumCandyRequests)
		require.True(t, preview.CandyInventoryComplete)
	}
	check(2)
	cfg.GroupIDs = []int64{group}
	cfg, err = v2.UpdateConfig(ctx, *cfg, cfg.Version)
	require.NoError(t, err)
	check(1)
	require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorMode, "v3"))
	check(0)
	require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorMode, " V2 "))
	check(1)
	require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorEnabled, " off "))
	check(0)
	require.NoError(t, settings.Delete(ctx, service.SettingKeyChannelMonitorEnabled))
	check(1)
	cfg.CandyProbes[0].IntervalMinutes = 0 // Historical invalid data stays unresolved, not free.
	_, err = v2.UpdateConfig(ctx, *cfg, cfg.Version)
	require.NoError(t, err)
	preview, err := budget.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.EqualValues(t, 1, preview.UnresolvedCandyProbes)
	require.Contains(t, preview.Warnings, "candy_unresolved")
	require.Zero(t, preview.MinimumCandyRequests)
}

func TestMonitoringProbeCoverageCandyConfigAndModeRollback(t *testing.T) {
	for _, mode := range []string{"config", "mode", "bulk", "delete_enabled"} {
		t.Run(mode, func(t *testing.T) {
			db, client := newBillingAuditDatabase(t)
			ctx := t.Context()
			_, group := coverageScheduleOwners(t, db)
			settings := NewSettingRepository(client)
			require.NoError(t, settings.SetMultiple(ctx, map[string]string{service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v1"}))
			budget := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.RequestsPerDay = 1000
			_, err := budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			v2 := NewChannelMonitorV2Repository(db)
			cfg, err := v2.GetConfig(ctx)
			require.NoError(t, err)
			cfg.Enabled = mode != "config"
			cfg.Platforms = []service.ChannelMonitorV2PlatformConfig{{Platform: service.PlatformOpenAI, Enabled: true}}
			cfg.CandyProbes = []service.ChannelMonitorV2CandyProbe{{GroupID: group, Enabled: true, Model: "model-a", IntervalMinutes: 1}}
			cfg, err = v2.UpdateConfig(ctx, *cfg, cfg.Version)
			require.NoError(t, err, "inactive V2 configuration remains editable")
			switch mode {
			case "config":
				require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorMode, "v2"))
				cfg.Enabled = true
				_, err = v2.UpdateConfig(ctx, *cfg, cfg.Version)
			case "mode":
				err = settings.Set(ctx, service.SettingKeyChannelMonitorMode, "v2")
			case "bulk":
				err = settings.SetMultiple(ctx, map[string]string{service.SettingKeyChannelMonitorMode: "v2", "coverage_atomic_marker": "must-rollback"})
			case "delete_enabled":
				require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorEnabled, "false"))
				require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorMode, "v2"))
				err = settings.Delete(ctx, service.SettingKeyChannelMonitorEnabled)
			}
			require.ErrorContains(t, err, "day_capacity")
			read, err := v2.GetConfig(ctx)
			require.NoError(t, err)
			require.Equal(t, cfg.Version, read.Version, "a rejected save cannot advance the optimistic version")
			if mode == "config" {
				require.False(t, read.Enabled)
			}
			values, err := settings.GetMultiple(ctx, []string{service.SettingKeyChannelMonitorMode, service.SettingKeyChannelMonitorEnabled, "coverage_atomic_marker"})
			require.NoError(t, err)
			require.Empty(t, values["coverage_atomic_marker"])
			if mode == "mode" || mode == "bulk" {
				require.Equal(t, "v1", values[service.SettingKeyChannelMonitorMode])
			}
			if mode == "delete_enabled" {
				require.Equal(t, "false", values[service.SettingKeyChannelMonitorEnabled])
			}
		})
	}
}

func coverageScheduleOwners(t *testing.T, db *sql.DB) (int64, int64) {
	t.Helper()
	var account, group int64
	require.NoError(t, db.QueryRowContext(t.Context(), `INSERT INTO accounts(name,platform,type,status) VALUES('coverage-schedule','openai','apikey','active') RETURNING id`).Scan(&account))
	require.NoError(t, db.QueryRowContext(t.Context(), `INSERT INTO groups(name,platform,status) VALUES('coverage-schedule','openai','active') RETURNING id`).Scan(&group))
	return account, group
}

func TestMonitoringProbeCoverageStateProbePostgresBoundaryAndRecovery(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	account, _ := coverageScheduleOwners(t, db)
	_, err := db.ExecContext(ctx, `UPDATE accounts SET type='oauth' WHERE id=$1`, account)
	require.NoError(t, err)
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay = 47
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	draft := &service.MonitoringProbePlanDraft{AccountID: account, ModelID: "gpt-6-astra", CronExpression: "0 * * * *", Enabled: true, MaxResults: 20,
		PelicanConfig: &service.PelicanTestConfig{QuestionKind: service.OpenAICodexStateProbeQuestionKind, ParallelCount: 1, ReasoningEffort: "medium"}}
	preview, err := budget.PreviewCoverage(ctx, policy, draft)
	require.NoError(t, err)
	require.False(t, preview.CanSave)
	require.EqualValues(t, 24, preview.ScheduledSamples)
	require.Zero(t, preview.MinimumJudgeRequests)
	require.EqualValues(t, 48, preview.MinimumScheduledRequests)
	require.EqualValues(t, 48, preview.PlanChange.DeltaMinimumRequestsPerDay)
	require.Zero(t, preview.PlanChange.CurrentMinimumRequestsPerDay)
	native := service.NewScheduledTestService(NewScheduledTestPlanRepository(db), nil)
	create := func() (*service.ScheduledTestPlan, error) {
		return native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: draft.ModelID, CronExpression: draft.CronExpression,
			Enabled: true, MaxResults: 20, PelicanConfig: &service.PelicanTestConfig{QuestionKind: service.OpenAICodexStateProbeQuestionKind, ParallelCount: 1, ReasoningEffort: "medium"}})
	}
	_, err = create()
	require.ErrorContains(t, err, "MONITORING_PROBE_COVERAGE_IMPOSSIBLE")
	var count int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM scheduled_test_plans`).Scan(&count))
	require.Zero(t, count, "the rejected insertion must leave no orphan plan")
	policy.RequestsPerDay = 48
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	plan, err := create()
	require.NoError(t, err)
	draft.PlanID = plan.ID
	preview, err = NewMonitoringProbeBudgetRepository(db).PreviewCoverage(ctx, policy, draft)
	require.NoError(t, err)
	require.True(t, preview.CanSave)
	require.EqualValues(t, 48, preview.PlanChange.CurrentMinimumRequestsPerDay)
	require.Zero(t, preview.PlanChange.DeltaMinimumRequestsPerDay, "replacement is not a second independent plan")
	row := func() string {
		var raw string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(p)::text FROM scheduled_test_plans p WHERE id=$1`, plan.ID).Scan(&raw))
		return raw
	}
	before := row()
	plan.CronExpression, draft.CronExpression = "*/30 * * * *", "*/30 * * * *"
	preview, err = budget.PreviewCoverage(ctx, policy, draft)
	require.NoError(t, err)
	require.False(t, preview.CanSave)
	require.EqualValues(t, 96, preview.MinimumScheduledRequests)
	require.EqualValues(t, 48, preview.PlanChange.DeltaMinimumRequestsPerDay)
	_, err = native.UpdatePlan(ctx, plan)
	require.ErrorContains(t, err, "MONITORING_PROBE_COVERAGE_IMPOSSIBLE")
	require.Equal(t, before, row(), "failed cadence edits roll back next_run_at, config and revision together")
	reduced := policy
	reduced.RequestsPerDay = 47
	_, err = budget.SaveSettings(ctx, reduced)
	require.ErrorContains(t, err, "MONITORING_PROBE_COVERAGE_IMPOSSIBLE")
	stored, err := budget.GetSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, policy, stored)
	plan.Enabled = false
	plan, err = native.UpdatePlan(ctx, plan)
	require.NoError(t, err, "pausing remains available even with an otherwise unaffordable cadence")
	reduced.RequestsPerDay = 1
	policy, err = budget.SaveSettings(ctx, reduced)
	require.NoError(t, err)
	policy.RequestsPerDay = 96
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	plan.Enabled = true
	_, err = native.UpdatePlan(ctx, plan)
	require.NoError(t, err)
	summary, err := NewMonitoringProbeBudgetRepository(db).Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 96, summary.Coverage.MinimumScheduledRequests)
	require.True(t, summary.Coverage.CanSave)
	require.Zero(t, summary.DayUsed, "preview and saving never execute probes or reserve calls")
	require.Zero(t, summary.DayTokens)
	require.Zero(t, summary.ActiveRequests)
	require.Zero(t, summary.UsagePending)
	for _, table := range []string{"scheduled_test_results", "monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "usage_logs"} {
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		require.Zero(t, count)
	}
}

func TestMonitoringProbeCoverageStateProbeSerializesBudgetAndCadence(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	account, _ := coverageScheduleOwners(t, db)
	native := service.NewScheduledTestService(NewScheduledTestPlanRepository(db), nil)
	plan, err := native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "gpt-6-astra", CronExpression: "0 * * * *", Enabled: true,
		MaxResults: 20, PelicanConfig: &service.PelicanTestConfig{QuestionKind: service.OpenAICodexStateProbeQuestionKind, ParallelCount: 1, ReasoningEffort: "medium"}})
	require.NoError(t, err)
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay = 100
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	start, results := make(chan struct{}), make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		policy.RequestsPerDay = 72
		_, err := budget.SaveSettings(ctx, policy)
		results <- err
	}()
	go func() {
		defer wg.Done()
		<-start
		plan.CronExpression = "*/30 * * * *"
		_, err := native.UpdatePlan(ctx, plan)
		results <- err
	}()
	close(start)
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else {
			require.ErrorContains(t, err, "MONITORING_PROBE_COVERAGE_IMPOSSIBLE")
		}
	}
	require.Equal(t, 1, successes, "the 96-call cadence and 72-call allowance must not commit together")
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.True(t, summary.Coverage.CanSave)
	require.LessOrEqual(t, summary.Coverage.MinimumScheduledRequests, summary.Coverage.RegularDayCapacity)
}

func coverageAccountPlan(account int64) *service.ScheduledTestPlan {
	now := time.Now().UTC()
	return &service.ScheduledTestPlan{AccountID: account, ModelID: "model-a", CronExpression: "0 * * * *", Enabled: true, MaxResults: 100, NextRunAt: &now,
		PelicanConfig: &service.PelicanTestConfig{QuestionKind: "pelican", Prompt: "draw", ParallelCount: 2, ReasoningEffort: "high"}}
}

func TestMonitoringProbeCoverageSerializesAccountAndGroupSchedules(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	account, group := coverageScheduleOwners(t, db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay = 70
	_, err := NewMonitoringProbeBudgetRepository(db).SaveSettings(ctx, policy)
	require.NoError(t, err)
	start, results := make(chan struct{}), make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, err := NewScheduledTestPlanRepository(db).Create(ctx, coverageAccountPlan(account))
		results <- err
	}()
	go func() {
		defer wg.Done()
		<-start
		plan := newPelicanGroupTestPlan(group, true, time.Now().UTC())
		plan.CronExpression = "0 * * * *"
		_, err := NewPelicanGroupTestRepository(db).CreatePlan(ctx, plan)
		results <- err
	}()
	close(start)
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else {
			require.ErrorContains(t, err, "day_capacity")
		}
	}
	require.Equal(t, 1, successes, "two individually valid 48-call plans must not commit a 96-call combination")
	var count int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM scheduled_test_plans)+(SELECT count(*) FROM pelican_group_test_plans)`).Scan(&count))
	require.Equal(t, 1, count, "the rejected write rolls back")
}

func TestMonitoringProbeCoverageScheduleUpdatesRollbackAndDisable(t *testing.T) {
	for _, groupPlan := range []bool{false, true} {
		t.Run(fmt.Sprint(groupPlan), func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			ctx := t.Context()
			account, group := coverageScheduleOwners(t, db)
			budget := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.RequestsPerDay = 70
			policy, err := budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			if groupPlan {
				repo := NewPelicanGroupTestRepository(db)
				input := newPelicanGroupTestPlan(group, true, time.Now().UTC())
				input.CronExpression = "0 * * * *"
				plan, err := repo.CreatePlan(ctx, input)
				require.NoError(t, err)
				plan.PelicanConfig.ParallelCount = 3
				_, err = repo.UpdatePlan(ctx, plan)
				require.ErrorContains(t, err, "day_capacity")
				read, err := repo.GetPlan(ctx, plan.ID)
				require.NoError(t, err)
				require.Equal(t, 2, read.PelicanConfig.ParallelCount)
				plan.Enabled = false
				_, err = repo.UpdatePlan(ctx, plan)
				require.NoError(t, err)
			} else {
				repo := NewScheduledTestPlanRepository(db)
				plan, err := repo.Create(ctx, coverageAccountPlan(account))
				require.NoError(t, err)
				plan.PelicanConfig.ParallelCount = 3
				_, err = repo.Update(ctx, plan)
				require.ErrorContains(t, err, "day_capacity")
				read, err := repo.GetByID(ctx, plan.ID)
				require.NoError(t, err)
				require.Equal(t, 2, read.PelicanConfig.ParallelCount)
				plan.Enabled = false
				_, err = repo.Update(ctx, plan)
				require.NoError(t, err)
			}
			preview, err := budget.PreviewCoverage(ctx, policy)
			require.NoError(t, err)
			require.Zero(t, preview.MinimumScheduledRequests)
		})
	}
}

func TestMonitoringProbeCoverageTemplateExpansionIsAtomic(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	account, _ := coverageScheduleOwners(t, db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay = 20
	budget := NewMonitoringProbeBudgetRepository(db)
	policy, err := budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	var template service.QualityRuleTemplate
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO quality_rule_templates(account_filter,model_id,cron_expression,enabled,max_results,pelican_config)
 VALUES('{}','model-a','0 * * * *',true,100,'{}') RETURNING id,updated_at`).Scan(&template.ID, &template.UpdatedAt))
	plan := coverageAccountPlan(account)
	repo := NewQualityRuleTemplateRepository(client, db)
	_, err = repo.CreateLinkedPlan(ctx, &template, plan)
	require.ErrorContains(t, err, "day_capacity")
	var count int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM scheduled_test_plans)+(SELECT count(*) FROM quality_rule_template_accounts)`).Scan(&count))
	require.Zero(t, count, "insufficient capacity must not orphan a template link or plan")
	policy.RequestsPerDay = 100
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	_, err = repo.CreateLinkedPlan(ctx, &template, plan)
	require.NoError(t, err)
	_, err = repo.CreateLinkedPlan(ctx, &template, plan)
	require.ErrorIs(t, err, service.ErrQualityTemplateSkipped)
}

func TestMonitoringProbeCoverageSerializesBudgetAndScheduleUpdate(t *testing.T) {
	for _, scope := range []string{"day", "judge_key"} {
		t.Run(scope, func(t *testing.T) { testMonitoringCoverageConcurrentPlan(t, scope) })
	}
}

func testMonitoringCoverageConcurrentPlan(t *testing.T, scope string) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	account, _ := coverageScheduleOwners(t, db)
	repo := NewScheduledTestPlanRepository(db)
	input := coverageAccountPlan(account)
	input.PelicanConfig.ParallelCount = 1
	if scope == "judge_key" {
		var group int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('Concurrent graders','openai','active') RETURNING id`).Scan(&group))
		_, err := db.ExecContext(ctx, `WITH grader AS (
   INSERT INTO accounts(name,platform,type,credentials) VALUES('concurrent-grader','openai','apikey','{"api_key":"concurrent-judge-key","base_url":"https://judge-concurrency.invalid/v1"}') RETURNING id)
   INSERT INTO account_groups(account_id,group_id) SELECT id,$1 FROM grader`, group)
		require.NoError(t, err)
		input.CronExpression = "* * * * *"
		input.PelicanConfig.Quality = &service.QualityPolicy{Action: service.QualityActionObserveOnly, ExpectedAnswer: "21", Judge: &service.QualityJudgeConfig{GroupID: group, ModelID: "grader-model", Prompt: "compare"}}
	}
	plan, err := repo.Create(ctx, input)
	require.NoError(t, err)
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay = 64
	if scope == "judge_key" {
		policy.RequestsPerDay, policy.RequestsPerMinute, policy.KeyRequestsPerMinute, policy.RecoveryReservePercent = 100000, 1000, 2, 0
	}
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	reason := "day_capacity"
	if scope == "judge_key" {
		policy.KeyRequestsPerMinute = 1
		reason = "periodic_key_capacity"
	} else {
		policy.RequestsPerDay = 32
	}
	plan.PelicanConfig.ParallelCount = 2
	start, results := make(chan struct{}), make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); <-start; _, err := budget.SaveSettings(ctx, policy); results <- err }()
	go func() { defer wg.Done(); <-start; _, err := repo.Update(ctx, plan); results <- err }()
	close(start)
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else {
			require.ErrorContains(t, err, reason)
		}
	}
	require.Equal(t, 1, successes, "two independently valid edits must not commit a combined day or grader-key shortfall")
	current, err := budget.GetSettings(ctx)
	require.NoError(t, err)
	preview, err := budget.PreviewCoverage(ctx, current)
	require.NoError(t, err)
	require.True(t, preview.CanSave)
}

func TestMonitoringProbeCoverageInitialAccountQualityIsAtomic(t *testing.T) {
	for _, mode := range []string{"create", "groups", "caller_transaction"} {
		t.Run(mode, func(t *testing.T) {
			db, client := newBillingAuditDatabase(t)
			ctx := t.Context()
			policy := monitoringBudgetPolicy()
			policy.RequestsPerDay = 20
			budget := NewMonitoringProbeBudgetRepository(db)
			policy, err := budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			_, group := coverageScheduleOwners(t, db)
			account := &service.Account{Name: "initial-coverage", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
				Status: service.StatusActive, Concurrency: 1, Schedulable: true, InitialQualityPlan: coverageAccountPlan(0)}
			create := func() error {
				repo := newAccountRepositoryWithSQL(client, db, nil)
				if mode == "caller_transaction" {
					tx, err := client.Tx(ctx)
					if err != nil {
						return err
					}
					defer func() { _ = tx.Rollback() }()
					if err := repo.Create(dbent.NewTxContext(ctx, tx), account); err != nil {
						return err
					}
					return tx.Commit()
				}
				if mode == "groups" {
					return repo.CreateWithAccountGroups(ctx, account, []service.AccountGroup{{GroupID: group, Priority: 7}})
				}
				return repo.Create(ctx, account)
			}
			assertCount := func(query string, expected int) {
				t.Helper()
				var count int
				require.NoError(t, db.QueryRowContext(ctx, query).Scan(&count))
				require.Equal(t, expected, count)
			}
			assertNewAccount := func(expected int) {
				t.Helper()
				assertCount(`SELECT count(*) FROM accounts WHERE name='initial-coverage'`, expected)
				assertCount(`SELECT count(*) FROM scheduled_test_plans`, expected)
			}
			err = create()
			require.ErrorContains(t, err, "day_capacity", "the initial quality rule must not bypass the ordinary plan capacity gate")
			assertNewAccount(0)
			assertCount(`SELECT count(*) FROM account_groups`, 0)
			assertCount(`SELECT count(*) FROM scheduler_outbox`, 0)
			policy.RequestsPerDay = 70
			_, err = budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			require.NoError(t, create())
			assertNewAccount(1)
			if mode == "groups" {
				assertCount(`SELECT count(*) FROM account_groups`, 1)
			}
		})
	}
}

func TestMonitoringProbeCoverageInitialQualityAndBudgetSerialize(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay = 70
	policy, err := budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	policy.RequestsPerDay = 20
	start, results := make(chan struct{}), make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		results <- newAccountRepositoryWithSQL(client, db, nil).Create(ctx, &service.Account{
			Name: "initial-coverage", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Concurrency: 1, Schedulable: true, InitialQualityPlan: coverageAccountPlan(0)})
	}()
	go func() { defer wg.Done(); <-start; _, err := budget.SaveSettings(ctx, policy); results <- err }()
	close(start)
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else {
			require.ErrorContains(t, err, "day_capacity")
		}
	}
	require.Equal(t, 1, successes, "the initial 48-call rule and a 20-call budget must not both commit")
	current, err := budget.GetSettings(ctx)
	require.NoError(t, err)
	preview, err := budget.PreviewCoverage(ctx, current)
	require.NoError(t, err)
	require.True(t, preview.CanSave)
}

func TestMonitoringProbeCoverageInitialQualityDisableAndPlainCreate(t *testing.T) {
	for _, mode := range []string{"disabled_plan", "disabled_enforcement", "plain_account"} {
		t.Run(mode, func(t *testing.T) {
			db, client := newBillingAuditDatabase(t)
			ctx := t.Context()
			policy := monitoringBudgetPolicy()
			policy.Enabled = mode != "disabled_enforcement"
			policy.RequestsPerDay = 1
			budget := NewMonitoringProbeBudgetRepository(db)
			policy, err := budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			account := &service.Account{Name: "initial-coverage", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
				Status: service.StatusActive, Concurrency: 1, Schedulable: true, InitialQualityPlan: coverageAccountPlan(0)}
			switch mode {
			case "plain_account":
				account.InitialQualityPlan = nil
			case "disabled_plan":
				account.InitialQualityPlan.Enabled = false
			}
			require.NoError(t, newAccountRepositoryWithSQL(client, db, nil).Create(ctx, account))
			preview, err := budget.PreviewCoverage(ctx, policy)
			require.NoError(t, err)
			if mode == "disabled_enforcement" {
				require.EqualValues(t, 48, preview.MinimumScheduledRequests)
			} else {
				require.Zero(t, preview.MinimumScheduledRequests)
			}
			require.True(t, preview.CanSave)
		})
	}
}

func TestMonitoringProbeCoverageRejectsImpossibleBudget(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,status,credentials,extra)
 SELECT 'coverage-'||n,'openai','apikey','active',
 '{"api_key":"coverage-private-key","base_url":"https://coverage.invalid/v1"}'::jsonb,
 '{"upstream_billing_probe_enabled":true}'::jsonb FROM generate_series(1,100) n`)
	require.NoError(t, err)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay = 100
	repo := NewMonitoringProbeBudgetRepository(db)
	_, err = repo.SaveSettings(ctx, policy)
	require.Error(t, err, "100 accounts cannot complete 30-minute billing/balance sweeps under 100 calls/day")
	var count int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM settings WHERE key=$1`, service.MonitoringProbeBudgetSettingKey).Scan(&count))
	require.Zero(t, count, "reject before persisting settings or incrementing revision")
	policy.Enabled = false
	saved, err := repo.SaveSettings(ctx, policy)
	require.NoError(t, err, "administrators must still be able to disable enforcement")
	require.EqualValues(t, 1, saved.Revision)
	var stored service.MonitoringProbeBudgetSettings
	var raw string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=$1`, service.MonitoringProbeBudgetSettingKey).Scan(&raw))
	require.NoError(t, json.Unmarshal([]byte(raw), &stored))
	require.False(t, stored.Enabled)
}

func TestMonitoringProbeCoverageBillingScopesPostgres(t *testing.T) {
	for _, scope := range []string{"site", "key", "additional_header"} {
		t.Run(scope, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			ctx := t.Context()
			for i := 0; i < 3; i++ {
				credentials := map[string]any{"api_key": "shared-coverage-key", "base_url": "https://coverage.invalid/tenant/v1"}
				if scope == "site" {
					credentials["api_key"] = fmt.Sprintf("independent-%d", i)
				} else {
					credentials["base_url"] = fmt.Sprintf("https://coverage-%d.invalid/tenant/v1", i)
				}
				if scope == "additional_header" {
					credentials["api_key"] = fmt.Sprintf("unused-stored-%d", i)
					credentials["header_override_enabled"] = true
					credentials["header_overrides"] = map[string]string{"api-key": "shared-coverage-key"}
				}
				raw, err := json.Marshal(credentials)
				require.NoError(t, err)
				_, err = db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,status,credentials,extra)
 VALUES($1,'openai','apikey','active',$2,'{"upstream_billing_probe_enabled":true}')`, fmt.Sprintf("scope-%d", i), string(raw))
				require.NoError(t, err)
			}
			repo := NewMonitoringProbeBudgetRepository(db)
			require.NoError(t, repo.SaveBillingProbeSettings(ctx, service.UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 5}))
			policy := monitoringBudgetPolicy()
			reason := "key_capacity"
			if scope == "site" {
				policy.SiteRequestsPerMinute, reason = 1, "site_capacity"
			} else {
				policy.KeyRequestsPerMinute = 1
			}
			preview, err := repo.PreviewCoverage(ctx, policy)
			require.NoError(t, err)
			require.False(t, preview.CanSave)
			reasons := []string{reason}
			if scope == "site" {
				reasons = append(reasons, "periodic_site_capacity")
			} else {
				reasons = append(reasons, "periodic_key_capacity")
			}
			require.Equal(t, reasons, preview.BlockingReasons)
			_, err = repo.SaveSettings(ctx, policy)
			require.ErrorContains(t, err, reason)
			stored, err := repo.GetSettings(ctx)
			require.NoError(t, err)
			require.Zero(t, stored.Revision, "rejected preflight must not write or increment revision")
			policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute = 2, 2
			policy, err = repo.SaveSettings(ctx, policy)
			require.NoError(t, err)
			summary, err := NewMonitoringProbeBudgetRepository(db).Summary(ctx)
			require.NoError(t, err)
			require.True(t, summary.Coverage.CanSave)
			require.EqualValues(t, 6, summary.Coverage.MinimumRequestsPerSweep)
			require.EqualValues(t, 10, summary.Coverage.BillingScopes.CredentialSweepCapacity)
			raw, err := json.Marshal(summary)
			require.NoError(t, err)
			for _, private := range []string{"shared-coverage-key", "coverage.invalid", "unused-stored-", "coverage-0.invalid"} {
				require.NotContains(t, string(raw), private)
			}
			for _, table := range []string{"monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "usage_logs"} {
				var count int
				require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
				require.Zero(t, count, "capacity preview/save must not probe, reserve, bill or consume tokens")
			}
		})
	}
}

func TestMonitoringProbeCoveragePeriodicSitesPostgres(t *testing.T) {
	for _, tc := range []struct {
		name, billingSite, monitorSite string
		sites, maximum, excess         int64
	}{
		{"same_tenant", "https://coverage.invalid/tenant/v1", "https://COVERAGE.invalid:443/tenant/v1/", 2, 1536, 1},
		{"head_origin", "https://coverage.invalid/v1", "https://coverage.invalid/tenant/v1", 2, 1536, 1},
		{"separate_tenant", "https://coverage.invalid/another/v1", "https://coverage.invalid/tenant/v1", 3, 1440, 0},
		{"separate_port", "https://coverage.invalid:8443/tenant/v1", "https://coverage.invalid/tenant/v1", 3, 1440, 0},
		{"v1_only", "", "https://coverage.invalid/v1", 1, 2880, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, client := newBillingAuditDatabase(t)
			ctx := t.Context()
			if tc.billingSite != "" {
				credentials, err := json.Marshal(map[string]any{"api_key": "private-periodic-key", "base_url": tc.billingSite})
				require.NoError(t, err)
				_, err = db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,status,credentials,extra)
 VALUES('periodic-billing','openai','apikey','active',$1,'{"upstream_billing_probe_enabled":true}')`, string(credentials))
				require.NoError(t, err)
			}
			require.NoError(t, NewSettingRepository(client).SetMultiple(ctx, map[string]string{
				service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v1",
			}))
			repo := NewMonitoringProbeBudgetRepository(db)
			require.NoError(t, repo.SaveBillingProbeSettings(ctx, service.UpstreamBillingProbeSettings{Enabled: tc.billingSite != "", IntervalMinutes: 30}))
			monitor := &service.ChannelMonitor{Name: "periodic-v1", Provider: service.MonitorProviderOpenAI, Endpoint: tc.monitorSite,
				APIKey: "private-v1-key", PrimaryModel: "model-a", IntervalSeconds: 60, Enabled: true}
			require.NoError(t, NewChannelMonitorRepository(client, db).Create(ctx, monitor))
			var before string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(m)::text FROM channel_monitors m WHERE id=$1`, monitor.ID).Scan(&before))
			policy := monitoringBudgetPolicy()
			policy.SiteRequestsPerMinute, policy.RequestsPerDay, policy.RecoveryReservePercent = 1, 10000, 0
			preview, err := repo.PreviewCoverage(ctx, policy)
			require.NoError(t, err)
			require.EqualValues(t, tc.sites, preview.PeriodicSites.Sites)
			require.EqualValues(t, tc.maximum, preview.PeriodicSites.MaxRequestsPerDay)
			require.EqualValues(t, tc.excess, preview.PeriodicSites.OverLimitSites)
			require.Zero(t, preview.PeriodicSites.UnresolvedActiveTargets, "configured endpoints must reach the compiler without credentials")
			require.Zero(t, preview.PeriodicSites.UnresolvedBillingTargets)
			_, err = repo.SaveSettings(ctx, policy)
			if tc.excess > 0 {
				require.ErrorContains(t, err, "periodic_site_capacity")
				var count int
				require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM settings WHERE key=$1`, service.MonitoringProbeBudgetSettingKey).Scan(&count))
				require.Zero(t, count, "rejected saves do not create a policy or revision")
			} else {
				require.NoError(t, err)
			}
			policy, err = repo.GetSettings(ctx)
			require.NoError(t, err)
			policy.SiteRequestsPerMinute, policy.RequestsPerDay, policy.RecoveryReservePercent, policy.Enabled = 2, 10000, 0, true
			policy, err = repo.SaveSettings(ctx, policy)
			require.NoError(t, err, "increasing site capacity repairs both families without changing cadence")
			summary, err := NewMonitoringProbeBudgetRepository(db).Summary(ctx)
			require.NoError(t, err)
			require.True(t, summary.Coverage.CanSave)
			require.EqualValues(t, tc.maximum, summary.Coverage.PeriodicSites.MaxRequestsPerDay)
			raw, err := json.Marshal(summary)
			require.NoError(t, err)
			for _, private := range []string{"coverage.invalid", "private-periodic-key", "private-v1-key"} {
				require.NotContains(t, string(raw), private)
			}
			policy.Enabled, policy.SiteRequestsPerMinute = false, 1
			_, err = repo.SaveSettings(ctx, policy)
			require.NoError(t, err, "disabling enforcement remains available")
			var after string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(m)::text FROM channel_monitors m WHERE id=$1`, monitor.ID).Scan(&after))
			require.Equal(t, before, after, "preflight does not rewrite monitor credentials, conclusions or cadence")
			for _, table := range []string{"monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "usage_logs", "channel_monitor_histories"} {
				var count int
				require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
				require.Zero(t, count, "preview/save does not execute probes or consume business usage")
			}
		})
	}
}

func TestMonitoringProbeCoveragePeriodicSitesSerializeWrites(t *testing.T) {
	for _, operation := range []string{"monitor_interval", "enable_billing", "v1_mode"} {
		t.Run(operation, func(t *testing.T) {
			db, client := newBillingAuditDatabase(t)
			ctx := t.Context()
			_, err := db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,status,credentials,extra)
 VALUES('periodic-race','openai','apikey','active','{"api_key":"periodic-race-key","base_url":"https://periodic-race.invalid/v1"}',
 '{"upstream_billing_probe_enabled":true}')`)
			require.NoError(t, err)
			mode := "v1"
			if operation == "v1_mode" {
				mode = "v2"
			}
			settings := NewSettingRepository(client)
			require.NoError(t, settings.SetMultiple(ctx, map[string]string{service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: mode}))
			repo := NewMonitoringProbeBudgetRepository(db)
			require.NoError(t, repo.SaveBillingProbeSettings(ctx, service.UpstreamBillingProbeSettings{Enabled: operation != "enable_billing", IntervalMinutes: 30}))
			monitor := &service.ChannelMonitor{Name: "periodic-race-v1", Provider: service.MonitorProviderOpenAI,
				Endpoint: "https://periodic-race.invalid/v1", APIKey: "private-v1-key", PrimaryModel: "model-a", IntervalSeconds: 60, Enabled: true}
			if operation == "monitor_interval" {
				monitor.IntervalSeconds = 120
			}
			require.NoError(t, NewChannelMonitorRepository(client, db).Create(ctx, monitor))
			policy := monitoringBudgetPolicy()
			policy.SiteRequestsPerMinute, policy.RequestsPerDay, policy.RecoveryReservePercent = 3, 10000, 0
			policy, err = repo.SaveSettings(ctx, policy)
			require.NoError(t, err)
			start, results := make(chan struct{}), make(chan error, 2)
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				policy.SiteRequestsPerMinute = 2
				_, err := NewMonitoringProbeBudgetRepository(db).SaveSettings(ctx, policy)
				results <- err
			}()
			go func() {
				defer wg.Done()
				<-start
				var err error
				switch operation {
				case "monitor_interval":
					monitor.IntervalSeconds = 60
					err = NewChannelMonitorRepository(client, db).Update(ctx, monitor)
				case "enable_billing":
					err = NewMonitoringProbeBudgetRepository(db).SaveBillingProbeSettings(ctx, service.UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 30})
				case "v1_mode":
					err = settings.Set(ctx, service.SettingKeyChannelMonitorMode, "v1")
				}
				results <- err
			}()
			close(start)
			wg.Wait()
			close(results)
			successes := 0
			for err := range results {
				if err == nil {
					successes++
				} else {
					require.ErrorContains(t, err, "periodic_site_capacity")
				}
			}
			require.Equal(t, 1, successes, "two valid changes must not commit an impossible combined demand")
			current, err := repo.GetSettings(ctx)
			require.NoError(t, err)
			preview, err := repo.PreviewCoverage(ctx, current)
			require.NoError(t, err)
			require.True(t, preview.CanSave)
		})
	}
}

func TestMonitoringProbeCoverageBillingManagementProfilesPostgres(t *testing.T) {
	for _, shared := range []bool{true, false} {
		t.Run(fmt.Sprintf("shared=%t", shared), func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			ctx := t.Context()
			var firstID int64
			for i := 0; i < 2; i++ {
				a := &service.Account{Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
					Credentials: map[string]any{"api_key": "inference-fixture", "base_url": "https://coverage.invalid/v1"}}
				raw, err := json.Marshal(a.Credentials)
				require.NoError(t, err)
				require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status,credentials,extra)
 VALUES($1,'openai','apikey','active',$2,'{"upstream_billing_probe_enabled":true}') RETURNING id`, fmt.Sprintf("management-%d", i), string(raw)).Scan(&a.ID))
				authID := firstID
				if i == 0 || !shared {
					require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO new_api_site_authorizations(site_url,upstream_user_id,access_token_ciphertext)
 VALUES('https://coverage.invalid',$1,'intentionally-identical-opaque-ciphertext') RETURNING id`, 40+i).Scan(&authID))
					firstID = authID
				}
				_, err = db.ExecContext(ctx, `INSERT INTO new_api_account_bindings(account_id,authorization_id,upstream_token_id,account_fingerprint)
 VALUES($1,$2,$3,$4)`, a.ID, authID, 20+i, service.NewAPIAccountFingerprint(a))
				require.NoError(t, err)
			}
			repo := NewMonitoringProbeBudgetRepository(db)
			require.NoError(t, repo.SaveBillingProbeSettings(ctx, service.UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 5}))
			policy := monitoringBudgetPolicy()
			policy.KeyRequestsPerMinute = 1
			preview, err := repo.PreviewCoverage(ctx, policy)
			require.NoError(t, err)
			require.EqualValues(t, 10, preview.MinimumRequestsPerSweep, "each account also reads authenticated user groups")
			require.Zero(t, preview.BillingScopes.UnresolvedNewAPIAuthorizations)
			if shared {
				require.EqualValues(t, 1, preview.BillingScopes.NewAPIAuthorizationGroups)
				require.EqualValues(t, 10, preview.BillingScopes.MaxCredentialRequestsPerSweep)
				require.False(t, preview.CanSave)
				_, err = repo.SaveSettings(ctx, policy)
				require.ErrorContains(t, err, "key_capacity")
				policy.Enabled = false
			} else {
				require.EqualValues(t, 2, preview.BillingScopes.NewAPIAuthorizationGroups)
				require.EqualValues(t, 5, preview.BillingScopes.MaxCredentialRequestsPerSweep)
				require.True(t, preview.CanSave, "opaque ciphertext equality is not credential identity")
			}
			_, err = repo.SaveSettings(ctx, policy)
			require.NoError(t, err)
		})
	}
}

func TestMonitoringProbeCoverageBillingScopesSerializePolicyCadence(t *testing.T) {
	for _, scope := range []string{"site", "key"} {
		t.Run(scope, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			ctx := t.Context()
			_, err := db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,status,credentials,extra)
 SELECT 'scope-race-'||n,'openai','apikey','active',
 '{"api_key":"scope-race-key","base_url":"https://scope-race.invalid/v1"}'::jsonb,
 '{"upstream_billing_probe_enabled":true}'::jsonb FROM generate_series(1,3) n`)
			require.NoError(t, err)
			repo := NewMonitoringProbeBudgetRepository(db)
			require.NoError(t, repo.SaveBillingProbeSettings(ctx, service.UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 10}))
			policy := monitoringBudgetPolicy()
			policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute = 2, 2
			policy, err = repo.SaveSettings(ctx, policy)
			require.NoError(t, err)
			if scope == "site" {
				policy.SiteRequestsPerMinute = 1
			} else {
				policy.KeyRequestsPerMinute = 1
			}
			start, results := make(chan struct{}), make(chan error, 2)
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				_, err := NewMonitoringProbeBudgetRepository(db).SaveSettings(ctx, policy)
				results <- err
			}()
			go func() {
				defer wg.Done()
				<-start
				results <- NewMonitoringProbeBudgetRepository(db).SaveBillingProbeSettings(ctx, service.UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 5})
			}()
			close(start)
			wg.Wait()
			close(results)
			successes := 0
			for err := range results {
				if err == nil {
					successes++
				} else {
					require.ErrorContains(t, err, scope+"_capacity")
				}
			}
			require.Equal(t, 1, successes, "individually valid changes must not commit an incompatible pair")
			current, err := repo.GetSettings(ctx)
			require.NoError(t, err)
			preview, err := repo.PreviewCoverage(ctx, current)
			require.NoError(t, err)
			require.True(t, preview.CanSave)
		})
	}
}

func TestMonitoringProbeCoveragePreviewAndRevalidation(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	insert := func(name string) int64 {
		t.Helper()
		var id int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status,credentials,extra)
 VALUES($1,'openai','apikey','active','{"api_key":"coverage-private-key","base_url":"https://coverage.invalid/v1"}'::jsonb,
 '{"upstream_billing_probe_enabled":true}'::jsonb) RETURNING id`, name).Scan(&id))
		return id
	}
	id := insert("coverage-first")
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay = 100
	repo := NewMonitoringProbeBudgetRepository(db)
	preview, err := repo.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.True(t, preview.CanSave)
	require.EqualValues(t, 96, preview.MinimumRequestsPerDay)
	sources := []string{"account_quota_cycle", "ollama_usage", "opencode_usage", "responses_capability", "event_diagnostics", "v3_idle_probes"}
	require.ElementsMatch(t, sources, preview.UnestimatedDemandSources)
	raw, err := json.Marshal(preview)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "coverage-private-key")
	require.NotContains(t, string(raw), "coverage.invalid")
	insert("coverage-added-after-preview")
	_, err = repo.SaveSettings(ctx, policy)
	require.ErrorContains(t, err, "day_capacity", "save must recompile instead of trusting the earlier preview")
	policy.RequestsPerDay = 1000
	policy, err = repo.SaveSettings(ctx, policy)
	require.NoError(t, err)
	stale := policy
	stale.Revision--
	_, err = repo.PreviewCoverage(ctx, stale)
	require.ErrorIs(t, err, service.ErrMonitoringProbeBudgetConflict)
	_, err = db.ExecContext(ctx, `UPDATE accounts SET extra='{}' WHERE id<>$1`, id)
	require.NoError(t, err)
	var authID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO new_api_site_authorizations(site_url,upstream_user_id,access_token_ciphertext)
 VALUES('https://coverage.invalid',42,'fixture-ciphertext') RETURNING id`).Scan(&authID))
	a := &service.Account{Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "coverage-private-key", "base_url": "https://coverage.invalid/v1"}}
	_, err = db.ExecContext(ctx, `INSERT INTO new_api_account_bindings(account_id,authorization_id,upstream_token_id,account_fingerprint)
 VALUES($1,$2,13,$3)`, id, authID, service.NewAPIAccountFingerprint(a))
	require.NoError(t, err)
	preview, err = NewMonitoringProbeBudgetRepository(db).PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.EqualValues(t, 1, preview.NewAPIAccounts)
	require.EqualValues(t, 5, preview.MinimumRequestsPerSweep)
	_, err = db.ExecContext(ctx, `UPDATE new_api_account_bindings SET account_fingerprint='stale' WHERE account_id=$1`, id)
	require.NoError(t, err)
	preview, err = repo.PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.Zero(t, preview.NewAPIAccounts)
	require.EqualValues(t, 2, preview.MinimumRequestsPerSweep)
	summary, err := NewMonitoringProbeBudgetRepository(db).Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 2, summary.Coverage.MinimumRequestsPerSweep)
	require.ElementsMatch(t, sources, summary.Coverage.UnestimatedDemandSources, "a fresh reader must preserve the uncompiled-scope contract")
	for _, table := range []string{"monitoring_probe_budget_counters", "monitoring_probe_budget_leases"} {
		var count int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		require.Zero(t, count, "preflight must not consume calls/tokens or reserve slots")
	}
}

func TestMonitoringProbeCoverageSerializesBudgetAndInterval(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,status,credentials,extra)
 SELECT 'coverage-'||n,'openai','apikey','active',
 '{"api_key":"coverage-private-key","base_url":"https://coverage.invalid/v1"}'::jsonb,
 '{"upstream_billing_probe_enabled":true}'::jsonb FROM generate_series(1,100) n`)
	require.NoError(t, err)
	repo := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay = 1000000
	policy, err = repo.SaveSettings(ctx, policy)
	require.NoError(t, err)
	policy.RequestsPerDay = 10000 // valid at 30 minutes, not at 5 minutes
	start, results := make(chan struct{}), make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, err := NewMonitoringProbeBudgetRepository(db).SaveSettings(ctx, policy)
		results <- err
	}()
	go func() {
		defer wg.Done()
		<-start
		results <- NewMonitoringProbeBudgetRepository(db).SaveBillingProbeSettings(ctx, service.UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 5})
	}()
	close(start)
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else {
			require.ErrorContains(t, err, "day_capacity")
		}
	}
	require.Equal(t, 1, successes, "the incompatible pair must not both be committed")
	current, err := repo.GetSettings(ctx)
	require.NoError(t, err)
	preview, err := repo.PreviewCoverage(ctx, current)
	require.NoError(t, err)
	require.True(t, preview.CanSave)
	_, err = db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,status,credentials,extra)
 VALUES('coverage-over-runner','openai','apikey','active','{}','{"upstream_billing_probe_enabled":true}')`)
	require.NoError(t, err)
	require.ErrorContains(t, repo.SaveBillingProbeSettings(ctx, service.UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 5}), "runner_capacity")
	require.NoError(t, repo.SaveBillingProbeSettings(ctx, service.UpstreamBillingProbeSettings{Enabled: false, IntervalMinutes: 5}), "stopping the runner remains possible")
}

func TestMonitoringProbeMatchingSchedulesSameSnapshot(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	ctx := t.Context()
	var a, b int64
	for _, id := range []*int64{&a, &b} {
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES('Matching draft','openai','apikey') RETURNING id`).Scan(id))
	}
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := service.DefaultMonitoringProbeBudgetSettings()
	native := service.NewScheduledTestService(NewScheduledTestPlanRepository(db), nil)
	draft := &service.MonitoringProbePlanDraft{AccountID: a, ModelID: "model-a", CronExpression: "*/30 * * * *", Enabled: true, MaxResults: 100, PelicanConfig: &service.PelicanTestConfig{QuestionKind: service.UpstreamCacheQuestionKind, RuleName: "Draft", ParallelCount: 1, CacheProbeEvidenceValidForSeconds: 300, CacheProbe: &service.UpstreamCacheProbeInput{Model: "model-a", PrefixBlocks: 16, IntervalsMS: []int{0}, TimeoutSeconds: 10}}}
	add := func(account int64, enabled bool, prefix int, cron string) int64 {
		t.Helper()
		plan, err := draft.Plan(time.Now())
		require.NoError(t, err)
		plan.AccountID, plan.Enabled, plan.MaxResults, plan.CronExpression = account, enabled, 50, cron
		plan.PelicanConfig.RuleName = "Existing"
		plan.PelicanConfig.CacheProbe.PrefixBlocks = prefix
		saved, err := native.CreatePlan(ctx, plan)
		require.NoError(t, err)
		return saved.ID
	}
	cron := draft.CronExpression
	add(b, true, 16, cron)
	add(a, true, 32, cron)
	add(a, false, 16, cron)
	add(a, true, 16, "0 * * * *")
	first := add(a, true, 16, cron)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = loadMonitoringProbeBudgetSettings(ctx, tx, "")
	require.NoError(t, err)
	add(a, true, 16, cron)
	before, err := compileMonitoringProbeCoverage(ctx, tx, policy, nil, draft)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.Equal(t, 1, before.PlanChange.MatchingSchedules)
	preview := func(want int, delta int64) {
		t.Helper()
		out, err := budget.PreviewCoverage(ctx, policy, draft)
		require.NoError(t, err)
		require.Equal(t, want, out.PlanChange.MatchingSchedules)
		require.Equal(t, delta, out.PlanChange.DeltaMinimumRequestsPerDay)
		require.Equal(t, "Draft", draft.PelicanConfig.RuleName)
	}
	preview(2, 96)
	draft.PlanID = first
	preview(1, 0)
	draft.PelicanConfig.CacheProbe.IntervalsMS = []int{5}
	preview(0, 0)
	draft.Enabled = false
	preview(0, -96)
}
