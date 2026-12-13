//go:build integration

package repository

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	redisclient "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV1NativeReviewWinsPhysicalCompetition(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	options := *integrationRedis.Options()
	options.DB = 13
	rdb := redisclient.NewClient(&options)
	t.Cleanup(func() { _ = rdb.Close() })
	size, err := rdb.DBSize(ctx).Result()
	require.NoError(t, err)
	require.Zero(t, size, "native cross-channel competition requires an unused isolated Redis DB")
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, rdb.FlushDB(cleanup).Err())
		size, err := rdb.DBSize(cleanup).Result()
		require.NoError(t, err)
		require.Zero(t, size)
	})
	entered := make(chan string, 4)
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	var groupSends, invalid atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		entered <- req.Method + " " + req.URL.Path
		if req.Method == http.MethodHead {
			select {
			case <-gate:
			case <-req.Context().Done():
			}
			return
		}
		if req.Method == http.MethodPost && req.URL.Path == "/v1/responses" && req.Header.Get("Authorization") == "Bearer independent-fixture" {
			groupSends.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"<svg></svg>\"}\n\n"+
				"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":3,\"total_tokens\":7}}}\n\n")
			return
		}
		if req.Method != http.MethodPost || req.URL.Path != "/v1/chat/completions" {
			invalid.Add(1)
			http.Error(w, "unexpected native competition request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}`)
	}))
	t.Cleanup(upstream.Close)
	t.Cleanup(release)
	t.Cleanup(service.SetChannelMonitorHTTPClientForTesting(upstream.Client()))
	settings := service.NewSettingService(NewSettingRepository(client), &config.Config{})
	require.NoError(t, NewSettingRepository(client).SetMultiple(ctx, map[string]string{
		service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v1"}))
	monitors := NewChannelMonitorRepository(client, db)
	claims := assertions.Type[service.ChannelMonitorScheduledRepository](t, monitors)
	m := v1ConfigSyncMonitor()
	m.Endpoint, m.BodyOverrideMode = upstream.URL+"/v1", service.MonitorBodyOverrideModeReplace
	require.NoError(t, monitors.Create(ctx, m))
	m = readV1ClaimSnapshot(t, monitors, m)
	prior, err := claims.ClaimScheduledCheck(ctx, m, time.Minute, time.Hour)
	require.NoError(t, err)
	require.NotNil(t, prior)
	finished, err := claims.FinishScheduledCheck(ctx, m.ID, prior, []*service.ChannelMonitorHistoryRow{{
		MonitorID: m.ID, Model: m.PrimaryModel, Status: service.MonitorStatusOperational, CheckedAt: time.Now()}})
	require.NoError(t, err)
	require.True(t, finished)
	var reviewDue time.Time
	err = db.QueryRowContext(ctx, `UPDATE channel_monitor_probe_claims SET next_due_at=clock_timestamp()-interval '1 hour' WHERE monitor_id=$1 RETURNING next_due_at`, m.ID).Scan(&reviewDue)
	require.NoError(t, err)
	accounts := NewAccountRepository(client, db, nil)
	account := &service.Account{Name: "native-competing-group", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 2,
		Credentials: map[string]any{"api_key": "independent-fixture", "base_url": upstream.URL + "/v1"}}
	require.NoError(t, accounts.Create(ctx, account))
	groups := NewGroupRepository(client, db)
	group := &service.Group{Name: "native-competing-product", Platform: service.PlatformOpenAI, Status: service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
	require.NoError(t, groups.Create(ctx, group))
	_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, account.ID, group.ID)
	require.NoError(t, err)
	nominal := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Microsecond)
	plans := NewPelicanGroupTestRepository(db)
	plan, err := plans.CreatePlan(ctx, &service.PelicanGroupTestPlan{GroupID: group.ID, ModelID: "fixture-model", Enabled: true,
		CronExpression: "0 0 1 1 *", NextRunAt: &nominal,
		PelicanConfig: &service.PelicanTestConfig{QuestionKind: "pelican", Prompt: "draw a pelican", ReasoningEffort: "medium", ParallelCount: 1}})
	require.NoError(t, err)
	var accountBefore, membershipBefore string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, account.ID).Scan(&accountBefore))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM account_groups a WHERE account_id=$1 AND group_id=$2`, account.ID, group.ID).Scan(&membershipBefore))
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.Concurrency = 1
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	held, err := budget.Acquire(ctx, service.MonitoringProbeBudgetRequest{SiteHash: "held-site", KeyHashes: []string{"held-key"}})
	require.NoError(t, err)
	replies := make(chan monitoringBudgetNodeReply, 1)
	exploration := startMonitoringBudgetNode(t, monitoringBudgetNodeCommand{Mode: "group", DSN: monitoringBudgetNodeDSN(t, db),
		RedisAddress: options.Addr, RedisDB: options.DB, Requests: 1, Tick: time.Now().UTC()}, replies)
	require.Eventually(t, func() bool { return monitoringFairWaiters(t, db) == 1 }, 5*time.Second, 5*time.Millisecond)
	var groupDue time.Time
	var groupReview bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT due_at,review_due_at IS NOT NULL FROM monitoring_probe_budget_waiters`).Scan(&groupDue, &groupReview))
	require.Equal(t, nominal, groupDue, "the native group runner must retain its persisted nominal due age")
	require.False(t, groupReview, "a new group plan must not invent a completed review")
	svc := service.ProvideChannelMonitorService(monitors, ollamaBudgetFixtureEncryptor{}, settings, &config.Config{}, nil, budget)
	runner := service.NewChannelMonitorRunner(svc, settings)
	svc.SetScheduler(runner)
	t.Cleanup(func() { release(); runner.Stop() })
	runner.Start()
	require.Eventually(t, func() bool {
		var pending, reviews int
		err := db.QueryRowContext(ctx, `SELECT count(*),count(review_due_at) FROM monitoring_probe_budget_waiters`).Scan(&pending, &reviews)
		return err == nil && pending == 2 && reviews == 1
	}, time.Second, 5*time.Millisecond, "the original V1 runner must retain its same-generation review at the shared physical gate")
	var actualDue, actualReview time.Time
	require.NoError(t, db.QueryRowContext(ctx, `SELECT due_at,review_due_at FROM monitoring_probe_budget_waiters WHERE review_due_at IS NOT NULL`).Scan(&actualDue, &actualReview))
	require.Equal(t, reviewDue, actualDue)
	require.Equal(t, reviewDue, actualReview)
	require.NoError(t, budget.Release(ctx, held, service.MonitoringProbeTokenUsage{}))
	select {
	case request := <-entered:
		require.Equal(t, "HEAD /", request, "a later V1 native review must precede the older eligible exploration")
	case <-time.After(time.Second):
		t.Fatal("V1 review did not receive the released physical slot")
	}
	select {
	case request := <-entered:
		t.Fatalf("an active review cannot be preempted: %s", request)
	default:
	}
	release()
	exploration.wait()
	require.Equal(t, monitoringBudgetNodeReply{Status: http.StatusOK}, receiveMonitoringBudgetReply(t, replies))
	require.Eventually(t, func() bool {
		history, err := monitors.ListHistory(ctx, m.ID, "", 10)
		return err == nil && len(history) == 2
	}, 3*time.Second, 5*time.Millisecond)
	runner.Stop()
	history, total, err := plans.ListResults(ctx, plan.ID, 0, 10)
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	require.Len(t, history, 1)
	require.Equal(t, "success", history[0].Status)
	require.Equal(t, account.ID, history[0].AccountID)
	require.Nil(t, history[0].BudgetDeferral)
	require.EqualValues(t, 1, groupSends.Load(), "the later native group request must finish once after the required review")
	completed, err := plans.GetPlan(ctx, plan.ID)
	require.NoError(t, err)
	require.NotNil(t, completed)
	require.Nil(t, completed.RunningUntil)
	require.NotNil(t, completed.LastRunAt)
	require.NotNil(t, completed.NextRunAt)
	require.True(t, completed.NextRunAt.After(time.Now()))
	var accountAfter, membershipAfter string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, account.ID).Scan(&accountAfter))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM account_groups a WHERE account_id=$1 AND group_id=$2`, account.ID, group.ID).Scan(&membershipAfter))
	require.Equal(t, accountBefore, accountAfter)
	require.Equal(t, membershipBefore, membershipAfter)
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 4, summary.DayUsed, "held request, native group model, original HEAD and V1 model")
	require.EqualValues(t, 14, summary.DayTokens)
	require.EqualValues(t, 2, summary.UsageReported)
	require.Zero(t, summary.UsageUnknown)
	require.Zero(t, summary.UsagePending)
	require.Zero(t, summary.ActiveRequests)
	require.Zero(t, monitoringFairWaiters(t, db))
	active, err := NewConcurrencyCache(rdb, 1, 60).GetAccountConcurrency(ctx, account.ID)
	require.NoError(t, err)
	require.Zero(t, active)
	var downstream int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&downstream))
	require.Zero(t, downstream)
	require.Zero(t, invalid.Load())
	t.Log("native V1 same-generation review won over an older independent group process, both persisted their original clocks and completed once: four budget admissions/fourteen actual tokens, unchanged group/account, no pending usage, slots or downstream bills")
}

func TestChannelMonitorV1IndependentProcessesDoNotDuplicate(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	var generations, heads atomic.Int64
	entered, gate := make(chan struct{}, 4), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			heads.Add(1)
			return
		}
		generations.Add(1)
		entered <- struct{}{}
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}`)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(release)
	require.NoError(t, NewSettingRepository(client).SetMultiple(ctx, map[string]string{
		service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v1",
	}))
	budget := NewMonitoringProbeBudgetRepository(db)
	_, err := budget.SaveSettings(ctx, monitoringBudgetPolicy())
	require.NoError(t, err)
	monitors := NewChannelMonitorRepository(client, db)
	m := &service.ChannelMonitor{Name: "V1 process fixture", Provider: service.MonitorProviderOpenAI,
		APIMode: service.MonitorAPIModeChatCompletions, Endpoint: "https://example.com/tenant/v1", APIKey: "v1-process-fixture",
		PrimaryModel: "model-a", Enabled: true, IntervalSeconds: 3600,
		BodyOverrideMode: service.MonitorBodyOverrideModeReplace,
		BodyOverride:     map[string]any{"messages": []any{map[string]any{"role": "user", "content": "hello"}}}}
	require.NoError(t, monitors.Create(ctx, m))
	command := monitoringBudgetNodeCommand{Mode: "v1", DSN: monitoringBudgetNodeDSN(t, db),
		Site: server.URL, Certificate: server.Certificate().Raw, Requests: 1, TimeoutMillis: 5000}
	replies := make(chan monitoringBudgetNodeReply, 2)
	leader := startMonitoringBudgetNode(t, command, replies)
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("first V1 process did not dispatch its native model check")
	}
	command.TimeoutMillis = 1000
	peer := startMonitoringBudgetNode(t, command, replies)
	require.NotEqual(t, leader.pid, peer.pid)
	peer.wait()
	require.Equal(t, http.StatusOK, receiveMonitoringBudgetReply(t, replies).Status)
	release()
	leader.wait()
	require.Equal(t, http.StatusOK, receiveMonitoringBudgetReply(t, replies).Status)
	require.EqualValues(t, 1, generations.Load(), "independent V1 runners must not duplicate one monitor's in-flight check")
	require.EqualValues(t, 1, heads.Load())
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 2, summary.DayUsed)
	require.EqualValues(t, 7, summary.DayTokens)
	require.Zero(t, summary.ActiveRequests)
	// Restart only the original runner, without altering due times or clearing
	// counts: a fast completed batch is still one shared cycle.
	command.TimeoutMillis = 500
	restarted := startMonitoringBudgetNode(t, command, replies)
	restarted.wait()
	require.Equal(t, http.StatusOK, receiveMonitoringBudgetReply(t, replies).Status)
	require.EqualValues(t, 1, generations.Load())
	require.EqualValues(t, 1, heads.Load())
	history, err := monitors.ListHistory(ctx, m.ID, "", 20)
	require.NoError(t, err)
	require.Len(t, history, 1)
	current, err := monitors.GetByID(ctx, m.ID)
	require.NoError(t, err)
	require.NotNil(t, current.LastCheckedAt)
	var downstream int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&downstream))
	require.Zero(t, downstream)
	t.Log("three independent V1 runners: one physical model/HEAD pair, one history, actual tokens=7; restart did not replay the completed cycle")
}

func TestChannelMonitorV1IndependentProcessesPeriodicBudgetRecovery(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	var generations, heads, invalid atomic.Int64
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			if r.URL.Path != "/" || r.Header.Get("Authorization") != "" {
				invalid.Add(1)
			}
			heads.Add(1)
			return
		}
		if r.URL.Path != "/tenant/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer v1-periodic-fixture" {
			invalid.Add(1)
			http.Error(w, "unexpected V1 fixture", http.StatusBadRequest)
			return
		}
		generations.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}`)
	}))
	t.Cleanup(server.Close)
	require.NoError(t, NewSettingRepository(client).SetMultiple(ctx, map[string]string{
		service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v1",
	}))
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay = 20000
	policy.TokensPerDay = 1
	policy, err := budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	repo := NewChannelMonitorRepository(client, db)
	m := &service.ChannelMonitor{Name: "V1 periodic budget", Provider: service.MonitorProviderOpenAI,
		APIMode: service.MonitorAPIModeChatCompletions, Endpoint: "https://example.com/tenant/v1", APIKey: "v1-periodic-fixture",
		PrimaryModel: "model-a", Enabled: true, IntervalSeconds: 15,
		BodyOverrideMode: service.MonitorBodyOverrideModeReplace,
		BodyOverride:     map[string]any{"messages": []any{map[string]any{"role": "user", "content": "hello"}}}}
	require.NoError(t, repo.Create(ctx, m))
	command := monitoringBudgetNodeCommand{Mode: "v1", DSN: monitoringBudgetNodeDSN(t, db), Site: server.URL,
		Certificate: server.Certificate().Raw, Requests: 1, TimeoutMillis: 34000}
	replies := make(chan monitoringBudgetNodeReply, 2)
	first := startMonitoringBudgetNode(t, command, replies)
	require.Eventually(t, func() bool { return heads.Load() == 1 }, 8*time.Second, 10*time.Millisecond)
	command.TimeoutMillis = 32000
	second := startMonitoringBudgetNode(t, command, replies)
	require.NotEqual(t, first.pid, second.pid)
	// Actual usage is not known before dispatch. The first model reports seven
	// tokens, then the next cycle defers generation without changing evidence.
	require.Eventually(t, func() bool {
		rows, err := repo.ListHistory(ctx, m.ID, "", 20)
		return err == nil && len(rows) == 1
	}, 5*time.Second, 10*time.Millisecond)
	previous, err := repo.GetByID(ctx, m.ID)
	require.NoError(t, err)
	require.NotNil(t, previous.LastCheckedAt)
	require.Eventually(t, func() bool { return heads.Load() == 2 }, 23*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool {
		s, err := budget.Summary(ctx)
		return err == nil && s.DayUsed == 3 && s.ActiveRequests == 0
	}, 3*time.Second, 10*time.Millisecond)
	current, err := repo.GetByID(ctx, m.ID)
	require.NoError(t, err)
	require.Equal(t, previous.LastCheckedAt, current.LastCheckedAt)
	history, err := repo.ListHistory(ctx, m.ID, "", 20)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.EqualValues(t, 1, generations.Load())
	policy.TokensPerDay = 100
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	first.wait()
	second.wait()
	for range 2 {
		require.Equal(t, http.StatusOK, receiveMonitoringBudgetReply(t, replies).Status)
	}
	require.EqualValues(t, 2, generations.Load(), "original 15-second timers must run the next two due cycles, not every other interval")
	require.EqualValues(t, 3, heads.Load(), "each shared cycle has one HEAD despite two process-local timers")
	history, err = repo.ListHistory(ctx, m.ID, "", 20)
	require.NoError(t, err)
	require.Len(t, history, 2)
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 5, summary.DayUsed)
	require.EqualValues(t, 14, summary.DayTokens)
	require.Zero(t, summary.UsageUnknown)
	require.Zero(t, summary.UsagePending)
	require.Zero(t, summary.ActiveRequests)
	require.Zero(t, invalid.Load())
	var downstream int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&downstream))
	require.Zero(t, downstream)
	t.Log("two independent original 15-second timers / three real cycles: budget-deferral kept history and freshness unchanged; recovery sent two model requests plus three HEADs, actual tokens=14, downstream=0")
}

// Compile-time assertion: coordination remains on the original repository.
var _ service.ChannelMonitorScheduledRepository = (*channelMonitorRepository)(nil)

func TestChannelMonitorV1ScheduledClaimsFailureClosed(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	repo := NewChannelMonitorRepository(client, db)
	m := &service.ChannelMonitor{Name: "V1 missing claim table", Provider: service.MonitorProviderOpenAI,
		Endpoint: "https://example.com/v1", APIKey: "fixture", PrimaryModel: "model", Enabled: true, IntervalSeconds: 60}
	require.NoError(t, repo.Create(ctx, m))
	m = readV1ClaimSnapshot(t, repo, m)
	_, err := db.ExecContext(ctx, `ALTER TABLE channel_monitor_probe_claims RENAME TO fixture_held_claims`)
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, restoreErr := db.ExecContext(cleanup, `ALTER TABLE fixture_held_claims RENAME TO channel_monitor_probe_claims`)
		require.NoError(t, restoreErr)
	})
	claim, err := assertions.Type[service.ChannelMonitorScheduledRepository](t, repo).ClaimScheduledCheck(ctx, m, 2*time.Minute, time.Minute)
	require.Error(t, err)
	require.Nil(t, claim)
	current, err := repo.GetByID(ctx, m.ID)
	require.NoError(t, err)
	require.Nil(t, current.LastCheckedAt)
}
