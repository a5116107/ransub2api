//go:build integration

package repository_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestPelicanGroupCoverageAllModePoolPhysicalHTTP(t *testing.T) {
	for _, mode := range []string{config.RunModeStandard, config.RunModeSimple} {
		t.Run(mode, func(t *testing.T) {
			db, client := repository.UpstreamChannelsTestDatabase(t)
			ctx := t.Context()
			var inGroup, outside, invalid atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/tenant/v1/responses" || r.Header.Get("Authorization") != "Bearer group-mode-shared-key" {
					invalid.Add(1)
					http.Error(w, "invalid fixture", 400)
					return
				}
				switch r.Header.Get("x-fixture-account") {
				case "inside":
					inGroup.Add(1)
				case "outside":
					outside.Add(1)
				default:
					invalid.Add(1)
					http.Error(w, "missing account marker", 400)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"<svg></svg>\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":3,\"total_tokens\":7}}}\n\n")
			}))
			t.Cleanup(server.Close)
			cfg := &config.Config{RunMode: mode, Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
			cfg.Default.RateMultiplier = 1
			accounts := repository.NewAccountRepository(client, db, nil)
			groups := repository.NewGroupRepository(client, db)
			group := &service.Group{Name: "mode-aware group", Platform: service.PlatformOpenAI, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
			require.NoError(t, groups.Create(ctx, group))
			var insideID, outsideID int64
			for i, name := range []string{"inside", "outside"} {
				a := &service.Account{Name: "group-mode-" + name, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 5, Priority: 11 - i*10, Credentials: map[string]any{"api_key": "group-mode-shared-key", "base_url": server.URL + "/tenant/v1", "header_override_enabled": true, "header_overrides": map[string]any{"x-fixture-account": name}}}
				require.NoError(t, accounts.Create(ctx, a))
				if i == 0 {
					insideID = a.ID
					_, err := db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, a.ID, group.ID)
					require.NoError(t, err)
				} else {
					outsideID = a.ID
				}
			}
			var before string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id)::text FROM accounts a`).Scan(&before))
			budget := repository.NewMonitoringProbeBudgetRepository(db)
			policy := service.DefaultMonitoringProbeBudgetSettings()
			policy.Enabled = true
			policy.RequestsPerDay, policy.RequestsPerMinute, policy.RecoveryReservePercent = 100000, 1000, 0
			policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute = 100, 1
			policy, err := budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			repo := repository.NewPelicanGroupTestRepository(db)
			now := time.Now().UTC().Truncate(time.Microsecond)
			due := now.Add(-time.Minute)
			plan, err := repo.CreatePlan(ctx, &service.PelicanGroupTestPlan{GroupID: group.ID, ModelID: "gpt-5.4", CronExpression: "0 * * * *", Enabled: true, NextRunAt: &due, PelicanConfig: &service.PelicanTestConfig{QuestionKind: "pelican", Prompt: "draw a pelican", ParallelCount: 1, ModelID: "gpt-5.4"}})
			require.NoError(t, err)
			view, err := budget.PreviewCoverage(ctx, policy)
			require.NoError(t, err)
			require.EqualValues(t, 24, view.PeriodicSites.ScheduledRequestsPerDay)
			require.EqualValues(t, 24, view.PeriodicCredentials.ScheduledAttributionsPerDay)
			require.Zero(t, view.PeriodicSites.UnresolvedScheduledTargets)
			require.Zero(t, view.PeriodicCredentials.UnresolvedScheduledTargets)
			concurrency := service.NewConcurrencyService(repository.NewConcurrencyCache(repository.Issue594TestRedis(), 1, 60))
			run := func() {
				t.Helper()
				newPelicanGroupBudgetHTTPRunner(t, db, accounts, groups, cfg, concurrency).RunDue(ctx, time.Now().UTC())
			}
			run()
			history, total, err := repo.ListResults(ctx, plan.ID, 0, 10)
			require.NoError(t, err)
			require.EqualValues(t, 1, total)
			require.Equal(t, "success", history[0].Status, history[0].ErrorMessage)
			wantID := insideID
			if mode == config.RunModeSimple {
				wantID = outsideID
			}
			require.Equal(t, wantID, history[0].AccountID, "the original business scheduler, not the compiler, picks the physical account")
			setDue := func() {
				t.Helper()
				_, err := db.ExecContext(ctx, `UPDATE pelican_group_test_plans SET next_run_at=NOW()-interval '1 minute' WHERE id=$1`, plan.ID)
				require.NoError(t, err)
			}
			setDue()
			run()
			history, total, err = repo.ListResults(ctx, plan.ID, 0, 10)
			require.NoError(t, err)
			require.EqualValues(t, 2, total)
			require.Equal(t, "deferred", history[0].Status)
			require.NotNil(t, history[0].BudgetDeferral)
			require.Equal(t, "key_minute", history[0].BudgetDeferral.Scope)
			require.EqualValues(t, 1, inGroup.Load()+outside.Load(), "shared-key pressure cannot leak an extra native request on the other account")
			policy.KeyRequestsPerMinute = 2
			_, err = budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			setDue()
			run()
			history, total, err = repo.ListResults(ctx, plan.ID, 0, 10)
			require.NoError(t, err)
			require.EqualValues(t, 3, total)
			require.Equal(t, "success", history[0].Status, history[0].ErrorMessage)
			require.Equal(t, wantID, history[0].AccountID)
			summary, err := budget.Summary(ctx)
			require.NoError(t, err)
			require.EqualValues(t, 2, summary.DayUsed)
			require.EqualValues(t, 14, summary.DayTokens)
			require.Zero(t, summary.ActiveRequests)
			require.Zero(t, summary.UsagePending)
			require.Zero(t, invalid.Load())
			stored, err := repo.GetPlan(ctx, plan.ID)
			require.NoError(t, err)
			require.Nil(t, stored.RunningUntil)
			var after string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id)::text FROM accounts a`).Scan(&after))
			require.Equal(t, before, after)
			var bills int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&bills))
			require.Zero(t, bills)
			raw, err := json.Marshal(view)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "group-mode-shared-key")
			require.NotContains(t, string(raw), server.URL)
		})
	}
}

func newPelicanGroupBudgetHTTPRunner(t *testing.T, db *sql.DB, accounts service.AccountRepository, groups service.GroupRepository, cfg *config.Config, concurrency *service.ConcurrencyService) *service.PelicanGroupTestService {
	t.Helper()
	upstream := repository.NewHTTPUpstream(cfg)
	gateway := service.NewOpenAIGatewayService(accounts, nil, nil, nil, nil, nil, nil,
		repository.NewGatewayCache(repository.Issue594TestRedis()), cfg, nil, concurrency,
		service.NewBillingService(cfg, nil), nil, nil, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	t.Cleanup(gateway.StopOpenAICodexTicketHarvester)
	t.Cleanup(gateway.CloseOpenAIWSPool)
	tester := service.NewAccountTestService(accounts, nil, nil, nil, nil, upstream, cfg, nil)
	tester.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(repository.NewMonitoringProbeBudgetRepository(db)))
	return service.NewPelicanGroupTestService(repository.NewPelicanGroupTestRepository(db), groups, nil, gateway, concurrency, tester, nil, nil)
}

func TestPelicanGroupScheduledBudgetHTTPPostgresStopAndRestart(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	var sends, invalid atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tenant/v1/responses" || r.Header.Get("Authorization") != "Bearer scheduled-group-fixture" {
			invalid.Add(1)
			http.Error(w, "invalid group probe fixture", http.StatusBadRequest)
			return
		}
		sends.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"<svg></svg>\"}\n\n"+
			"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":3,\"total_tokens\":7}}}\n\n")
	}))
	t.Cleanup(server.Close)
	cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
	cfg.Default.RateMultiplier = 1
	accounts := repository.NewAccountRepository(client, db, nil)
	account := &service.Account{Name: "scheduled-group-fixture", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 20,
		Credentials: map[string]any{"api_key": "scheduled-group-fixture", "base_url": server.URL + "/tenant/v1"}}
	require.NoError(t, accounts.Create(ctx, account))
	groups := repository.NewGroupRepository(client, db)
	group := &service.Group{Name: "scheduled-group-budget", Platform: service.PlatformOpenAI, Status: service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
	require.NoError(t, groups.Create(ctx, group))
	_, err := db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, account.ID, group.ID)
	require.NoError(t, err)
	var accountBefore string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, account.ID).Scan(&accountBefore))

	budget := repository.NewMonitoringProbeBudgetRepository(db)
	policy := service.DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RecoveryReservePercent = true, 0
	policy.RequestsPerDay, policy.RequestsPerMinute = 10000, 1000
	policy.Concurrency, policy.SiteConcurrency, policy.KeyConcurrency = 20, 20, 20
	policy.TokensPerDay = 1
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	plans := repository.NewPelicanGroupTestRepository(db)
	now := time.Now().UTC().Truncate(time.Microsecond)
	original := make(map[int64]time.Time)
	for i := range 24 {
		due := now.Add(-time.Minute).Add(time.Duration(i/2) * time.Microsecond)
		plan, createErr := plans.CreatePlan(ctx, &service.PelicanGroupTestPlan{GroupID: group.ID, ModelID: "gpt-5.4",
			CronExpression: "*/30 * * * *", Enabled: true, NextRunAt: &due,
			PelicanConfig: &service.PelicanTestConfig{QuestionKind: "pelican", Prompt: "draw a pelican", ParallelCount: 1, ModelID: "gpt-5.4"}})
		require.NoError(t, createErr)
		original[plan.ID] = due
	}
	slots := repository.NewConcurrencyCache(repository.Issue594TestRedis(), 1, 60)
	concurrency := service.NewConcurrencyService(slots)
	newRunner := func() *service.PelicanGroupTestService {
		return newPelicanGroupBudgetHTTPRunner(t, db, accounts, groups, cfg, concurrency)
	}
	readDue := func() []*service.PelicanGroupTestPlan {
		t.Helper()
		due, loadErr := repository.NewPelicanGroupTestRepository(db).ListDue(ctx, now)
		require.NoError(t, loadErr)
		for i, plan := range due {
			require.Equal(t, original[plan.ID], *plan.NextRunAt, "unclaimed plans keep their original due age across repository reconstruction")
			require.Nil(t, plan.RunningUntil)
			require.Nil(t, plan.LastRunAt)
			if i > 0 {
				previous := due[i-1]
				require.True(t, previous.NextRunAt.Before(*plan.NextRunAt) ||
					(previous.NextRunAt.Equal(*plan.NextRunAt) && previous.ID < plan.ID), "SQL due order remains next_run_at, then id")
			}
		}
		return due
	}
	first := newRunner()
	first.RunDue(ctx, now)
	require.Positive(t, sends.Load(), "exercise the actual scheduler, native HTTP adapter and persisted budget")
	require.LessOrEqual(t, sends.Load(), int32(4), "already-admitted calls may exceed the token limit, but later sends stop")
	remaining := readDue()
	require.GreaterOrEqual(t, len(remaining), 24-int(sends.Load())-4)
	require.Less(t, len(remaining), 24)
	beforeDenial := sends.Load()
	beforeRemaining := len(remaining)
	newRunner().RunDue(ctx, now)
	remaining = readDue()
	require.Equal(t, beforeDenial, sends.Load(), "a rebuilt service sends nothing while the SQL token allowance is exhausted")
	require.GreaterOrEqual(t, len(remaining), beforeRemaining-4)
	require.Less(t, len(remaining), beforeRemaining)

	policy.TokensPerDay = 10000
	_, err = repository.NewMonitoringProbeBudgetRepository(db).SaveSettings(ctx, policy)
	require.NoError(t, err)
	newRunner().RunDue(ctx, now)
	require.Empty(t, readDue(), "all original unclaimed plans resume after the allowance is repaired")
	require.EqualValues(t, int(beforeDenial)+len(remaining), sends.Load())
	reader := repository.NewPelicanGroupTestRepository(db)
	var successes, deferred int
	for id := range original {
		plan, loadErr := reader.GetPlan(ctx, id)
		require.NoError(t, loadErr)
		require.Nil(t, plan.RunningUntil, "every claimed plan finishes its original SQL lease")
		require.NotNil(t, plan.LastRunAt)
		history, total, loadErr := reader.ListResults(ctx, id, 0, 20)
		require.NoError(t, loadErr)
		require.EqualValues(t, 1, total)
		require.Len(t, history, 1)
		if history[0].BudgetDeferral != nil {
			deferred++
			require.Equal(t, "deferred", history[0].Status)
			require.Equal(t, "global_day", history[0].BudgetDeferral.Scope)
			require.Empty(t, history[0].ErrorMessage)
		} else {
			successes++
			require.Equal(t, "success", history[0].Status, history[0].ErrorMessage)
		}
	}
	require.Positive(t, deferred)
	require.EqualValues(t, sends.Load(), successes)
	usage, err := repository.NewMonitoringProbeBudgetRepository(db).Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, sends.Load(), usage.DayUsed)
	require.EqualValues(t, sends.Load()*7, usage.DayTokens, "only the actual returned usage is counted")
	require.EqualValues(t, sends.Load(), usage.UsageReported)
	require.Zero(t, usage.UsageUnknown)
	require.Zero(t, usage.UsagePending)
	require.Zero(t, usage.ActiveRequests)
	active, err := slots.GetAccountConcurrency(ctx, account.ID)
	require.NoError(t, err)
	require.Zero(t, active)
	require.Zero(t, invalid.Load())
	var accountAfter string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, account.ID).Scan(&accountAfter))
	require.Equal(t, accountBefore, accountAfter, "budget pauses do not recover or penalize accounts")
	var downstream int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&downstream))
	require.Zero(t, downstream, "monitoring does not become downstream billable usage")
	t.Logf("native scheduler/HTTP, SQL stop and reconstructed recovery: %d sent, %d deferred; no leaked SQL/Redis leases or downstream usage", successes, deferred)
}

func TestPelicanGroupLocalBudgetHTTPPostgresFailoverAndRecovery(t *testing.T) {
	for _, scope := range []string{"key", "site"} {
		t.Run(scope, func(t *testing.T) {
			db, client := repository.UpstreamChannelsTestDatabase(t)
			ctx := t.Context()
			var firstSends, secondSends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/first/v1/responses":
					require.Equal(t, "Bearer group-local-first", r.Header.Get("Authorization"))
					firstSends.Add(1)
				case "/second/v1/responses":
					require.Equal(t, "Bearer group-local-second", r.Header.Get("Authorization"))
					secondSends.Add(1)
				default:
					t.Errorf("unexpected group probe route: %s", r.URL.Path)
					http.Error(w, "invalid fixture route", 400)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"<svg></svg>\"}\n\n"+
					"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":3,\"total_tokens\":7}}}\n\n")
			}))
			t.Cleanup(server.Close)
			cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
			cfg.Default.RateMultiplier = 1
			accounts := repository.NewAccountRepository(client, db, nil)
			groups := repository.NewGroupRepository(client, db)
			group := &service.Group{Name: "local-budget-group", Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1, SubscriptionType: service.SubscriptionTypeStandard}
			require.NoError(t, groups.Create(ctx, group))
			ids := make([]int64, 0, 2)
			before := make(map[int64]string)
			for i, name := range []string{"first", "second"} {
				a := &service.Account{Name: "local-budget-" + name, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 20, Priority: i * 10,
					Credentials: map[string]any{"api_key": "group-local-" + name, "base_url": server.URL + "/" + name + "/v1"}}
				require.NoError(t, accounts.Create(ctx, a))
				_, err := db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, a.ID, group.ID)
				require.NoError(t, err)
				ids = append(ids, a.ID)
				var row string
				require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, a.ID).Scan(&row))
				before[a.ID] = row
			}
			budget := repository.NewMonitoringProbeBudgetRepository(db)
			policy := service.DefaultMonitoringProbeBudgetSettings()
			policy.Enabled, policy.RecoveryReservePercent = true, 0
			policy.RequestsPerDay, policy.RequestsPerMinute = 10000, 1000
			policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute = 100, 100
			if scope == "key" {
				policy.KeyRequestsPerMinute = 1
			} else {
				policy.SiteRequestsPerMinute = 1
			}
			policy, err := budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			lease, err := budget.Acquire(ctx, service.MonitoringProbeBudgetRequest{SiteHash: fmt.Sprintf("%x", sha256.Sum256([]byte(server.URL+"/first"))), KeyHashes: []string{config.UpstreamKeyFingerprint("group-local-first")}})
			require.NoError(t, err)
			require.NoError(t, budget.Release(ctx, lease, service.MonitoringProbeTokenUsage{}))
			plans := repository.NewPelicanGroupTestRepository(db)
			now := time.Now().UTC().Truncate(time.Microsecond)
			due := now.Add(-time.Minute)
			plan, err := plans.CreatePlan(ctx, &service.PelicanGroupTestPlan{GroupID: group.ID, ModelID: "gpt-5.4", CronExpression: "*/30 * * * *", Enabled: true, NextRunAt: &due,
				PelicanConfig: &service.PelicanTestConfig{QuestionKind: "pelican", Prompt: "draw a pelican", ParallelCount: 1, ModelID: "gpt-5.4"}})
			require.NoError(t, err)
			slots := repository.NewConcurrencyCache(repository.Issue594TestRedis(), 1, 60)
			concurrency := service.NewConcurrencyService(slots)
			run := func() *service.PelicanGroupTestResult {
				t.Helper()
				now = now.Add(time.Microsecond)
				_, err := db.ExecContext(ctx, `UPDATE pelican_group_test_plans SET next_run_at=$1 WHERE id=$2`, now, plan.ID)
				require.NoError(t, err)
				newPelicanGroupBudgetHTTPRunner(t, db, accounts, groups, cfg, concurrency).RunDue(ctx, now)
				saved, err := plans.GetPlan(ctx, plan.ID)
				require.NoError(t, err)
				require.Nil(t, saved.RunningUntil)
				require.NotNil(t, saved.LastRunAt)
				results, _, err := plans.ListResults(ctx, plan.ID, 0, 10)
				require.NoError(t, err)
				require.NotEmpty(t, results)
				return results[0]
			}
			first := run()
			require.Equal(t, "success", first.Status, "real SQL local denial must leave an independent native group account usable: %s", first.ErrorMessage)
			require.Equal(t, ids[1], first.AccountID)
			require.Nil(t, first.BudgetDeferral)
			require.Empty(t, first.Attempts)
			require.Zero(t, firstSends.Load())
			require.EqualValues(t, 1, secondSends.Load())
			deferred := run()
			require.Equal(t, "deferred", deferred.Status)
			require.NotNil(t, deferred.BudgetDeferral)
			require.Empty(t, deferred.ErrorMessage)
			require.Empty(t, deferred.Attempts)
			require.EqualValues(t, 1, secondSends.Load())
			require.Zero(t, firstSends.Load())
			policy.SiteRequestsPerMinute, policy.KeyRequestsPerMinute = 2, 2
			_, err = budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			recovered := run()
			require.Equal(t, "success", recovered.Status)
			require.Equal(t, ids[0], recovered.AccountID)
			require.Nil(t, recovered.BudgetDeferral)
			require.EqualValues(t, 1, firstSends.Load())
			require.EqualValues(t, 1, secondSends.Load())
			history, total, err := plans.ListResults(ctx, plan.ID, 0, 10)
			require.NoError(t, err)
			require.EqualValues(t, 3, total)
			require.Len(t, history, 3)
			usage, err := budget.Summary(ctx)
			require.NoError(t, err)
			require.EqualValues(t, 3, usage.DayUsed, "the seed plus two physical sends; no rejected admission is counted")
			require.EqualValues(t, 14, usage.DayTokens)
			require.Zero(t, usage.ActiveRequests)
			require.Zero(t, usage.UsagePending)
			for _, id := range ids {
				active, err := slots.GetAccountConcurrency(ctx, id)
				require.NoError(t, err)
				require.Zero(t, active)
				var row string
				require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, id).Scan(&row))
				require.Equal(t, before[id], row, "local limits never alter supplier health or account configuration")
			}
			var downstream int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&downstream))
			require.Zero(t, downstream)
		})
	}
}
