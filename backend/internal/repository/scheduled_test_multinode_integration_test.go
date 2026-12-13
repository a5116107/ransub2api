//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	redisclient "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestScheduledNativeChannelsHundredBindingsRealCycles(t *testing.T) {
	const targets, perLane, sites, failures = 100, 50, 4, 20
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	options := *integrationRedis.Options()
	options.DB = 15
	rdb := redisclient.NewClient(&options)
	t.Cleanup(func() { _ = rdb.Close() })
	size, err := rdb.DBSize(ctx).Result()
	require.NoError(t, err)
	require.Zero(t, size, "dual native lanes need an unused isolated Redis DB")
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, rdb.FlushDB(cleanup).Err())
		size, err := rdb.DBSize(cleanup).Result()
		require.NoError(t, err)
		require.Zero(t, size)
	})
	var calls [targets]atomic.Int64
	var siteActive, siteMaximum [sites]atomic.Int64
	var active, maximum, invalid, metadata atomic.Int64
	var failing atomic.Bool
	failing.Store(true)
	servers := make([]*httptest.Server, sites)
	for site := range sites {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			index, parseErr := strconv.Atoi(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer fixture-dual-native-"))
			if parseErr != nil || index < 0 || index >= targets || index%sites != site || r.Method != http.MethodPost || r.URL.Path != "/tenant/v1/responses" {
				invalid.Add(1)
				http.Error(w, "unexpected dual-lane fixture request", http.StatusBadRequest)
				return
			}
			var payload struct{ Model string }
			if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&payload) != nil || payload.Model != "fixture-model" {
				invalid.Add(1)
				http.Error(w, "unexpected dual-lane model", http.StatusBadRequest)
				return
			}
			calls[index].Add(1)
			current, siteCurrent := active.Add(1), siteActive[site].Add(1)
			defer active.Add(-1)
			defer siteActive[site].Add(-1)
			for previous := maximum.Load(); current > previous && !maximum.CompareAndSwap(previous, current); previous = maximum.Load() {
			}
			for previous := siteMaximum[site].Load(); siteCurrent > previous && !siteMaximum[site].CompareAndSwap(previous, siteCurrent); previous = siteMaximum[site].Load() {
			}
			// The parallel native group lane is legitimately slower than the
			// account lane; a test parent must drain both rather than cancel it.
			delay := 25 * time.Millisecond
			if index < perLane {
				delay = 150 * time.Millisecond
			}
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-r.Context().Done():
				return
			}
			if failing.Load() && index%perLane < failures/2 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"error":{"message":"fixture supplier unavailable"}}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"<svg></svg>\"}\n\n"+
				"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":3,\"total_tokens\":7}}}\n\n")
		}))
		servers[site] = server
		t.Cleanup(server.Close)
	}
	management := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		metadata.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(management.Close)
	accounts, groups := NewAccountRepository(client, db, nil), NewGroupRepository(client, db)
	groupPlans := NewPelicanGroupTestRepository(db)
	accountPlans, accountResults := NewScheduledTestPlanRepository(db), NewScheduledTestResultRepository(db)
	scheduled := service.NewScheduledTestService(accountPlans, accountResults)
	var accountIDs, planIDs [targets]int64
	for index := range targets {
		a := &service.Account{Name: fmt.Sprintf("dual-native-%03d", index), Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2,
			Credentials: map[string]any{"api_key": fmt.Sprintf("fixture-dual-native-%d", index), "base_url": servers[index%sites].URL + "/tenant/v1"}}
		require.NoError(t, accounts.Create(ctx, a))
		accountIDs[index] = a.ID
		if index < perLane {
			group := &service.Group{Name: fmt.Sprintf("dual-native-group-%03d", index), Platform: service.PlatformOpenAI, Status: service.StatusActive,
				SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
			require.NoError(t, groups.Create(ctx, group))
			_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, a.ID, group.ID)
			require.NoError(t, err)
			plan, err := groupPlans.CreatePlan(ctx, &service.PelicanGroupTestPlan{GroupID: group.ID, ModelID: "fixture-model", Enabled: true,
				CronExpression: "* * * * *", PelicanConfig: &service.PelicanTestConfig{QuestionKind: "pelican", Prompt: "draw a pelican", ReasoningEffort: "medium", ParallelCount: 1}})
			require.NoError(t, err)
			planIDs[index] = plan.ID
		} else {
			plan, err := scheduled.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: a.ID, ModelID: "fixture-model", Enabled: true,
				CronExpression: "* * * * *", MaxResults: 20})
			require.NoError(t, err)
			planIDs[index] = plan.ID
		}
	}
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerMinute = targets
	policy.RequestsPerDay = 200000 // Sustain all hundred bindings every minute for a full day.
	policy.Concurrency, policy.SiteConcurrency, policy.KeyConcurrency = 8, 2, 1
	boundary := time.Now().UTC().Truncate(time.Minute).Add(time.Minute)
	if time.Until(boundary) < 12*time.Second {
		boundary = boundary.Add(time.Minute)
	}
	// Align only initial fixture due times before any runner starts. The next
	// round below is driven solely by the original cron and real UTC clock.
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET next_run_at=$1;`, boundary)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE pelican_group_test_plans SET next_run_at=$1;`, boundary)
	require.NoError(t, err)
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	var accountsBefore, membersBefore string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_agg(to_jsonb(a) ORDER BY id)::text FROM accounts a`).Scan(&accountsBefore))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_agg(to_jsonb(a) ORDER BY account_id,group_id)::text FROM account_groups a`).Scan(&membersBefore))
	command := monitoringBudgetNodeCommand{Mode: "scheduled", DSN: monitoringBudgetNodeDSN(t, db), RedisAddress: options.Addr,
		RedisDB: options.DB, Requests: 1, Tick: time.Now().UTC()}
	replies := make(chan monitoringBudgetNodeReply, 2)
	var oldPIDs []int
	for round := range 2 {
		at := boundary.Add(time.Duration(round) * time.Minute)
		waitMonitoringBudgetTime(t, at.Add(-5*time.Second))
		left, right := startMonitoringBudgetNode(t, command, replies), startMonitoringBudgetNode(t, command, replies)
		require.NotEqual(t, left.pid, right.pid)
		for _, pid := range oldPIDs {
			require.NotEqual(t, pid, left.pid)
			require.NotEqual(t, pid, right.pid)
		}
		oldPIDs = append(oldPIDs, left.pid, right.pid)
		for _, node := range []monitoringBudgetNode{left, right} {
			node.wait()
			require.Equal(t, monitoringBudgetNodeReply{Status: http.StatusOK}, receiveMonitoringBudgetReply(t, replies))
		}
		require.True(t, time.Now().UTC().Before(at.Add(time.Minute)), "both native inventories must finish within the feasible real-minute cycle")
		var groupDiagnostic, accountDiagnostic string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(x)::text,'[]') FROM (
 SELECT status,substring(error_message from '^[a-z_]+') AS error_code,budget_deferral->>'reason' AS budget_reason,count(*) AS samples
 FROM pelican_group_test_results GROUP BY 1,2,3) x`).Scan(&groupDiagnostic))
		require.NoError(t, db.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(x)::text,'[]') FROM (
 SELECT status,substring(error_message from '^[a-z_]+') AS error_code,count(*) AS samples
 FROM scheduled_test_results GROUP BY 1,2) x`).Scan(&accountDiagnostic))
		t.Logf("round %d native result classes: group=%s account=%s", round+1, groupDiagnostic, accountDiagnostic)
		for index := range targets {
			require.EqualValues(t, round+1, calls[index].Load(), "binding %d must receive one physical turn in each original nominal round", index)
			want := "success"
			if round == 0 && index%perLane < failures/2 {
				want = "failed"
			}
			if index < perLane {
				history, total, err := groupPlans.ListResults(ctx, planIDs[index], 0, 20)
				require.NoError(t, err)
				require.EqualValues(t, round+1, total)
				require.Len(t, history, round+1)
				require.Equal(t, want, history[0].Status)
				require.Nil(t, history[0].BudgetDeferral)
				require.Equal(t, accountIDs[index], history[0].AccountID)
				plan, err := groupPlans.GetPlan(ctx, planIDs[index])
				require.NoError(t, err)
				require.Nil(t, plan.RunningUntil)
				require.NotNil(t, plan.LastRunAt)
				require.NotNil(t, plan.NextRunAt)
				require.Equal(t, at.Add(time.Minute), *plan.NextRunAt)
			} else {
				history, err := accountResults.ListByPlanID(ctx, planIDs[index], 20, true)
				require.NoError(t, err)
				require.Len(t, history, round+1)
				require.Equal(t, want, history[0].Status)
				require.Nil(t, history[0].BudgetDeferral)
				plan, err := accountPlans.GetByID(ctx, planIDs[index])
				require.NoError(t, err)
				require.Nil(t, plan.RunningUntil)
				require.NotNil(t, plan.LastRunAt)
				require.NotNil(t, plan.NextRunAt)
				require.Equal(t, at.Add(time.Minute), *plan.NextRunAt)
			}
		}
		probe := startMonitoringBudgetNode(t, monitoringBudgetNodeCommand{DSN: command.DSN, Site: management.URL, Method: http.MethodGet,
			Path: "/metadata", Header: http.Header{"Authorization": {"Bearer fixture-dual-native-metadata"}}, Requests: 1}, replies)
		require.Equal(t, monitoringBudgetNodeReply{Reason: "request_limit", Scope: "global_minute"}, receiveMonitoringBudgetReply(t, replies))
		probe.wait()
		summary, err := budget.Summary(ctx)
		require.NoError(t, err)
		require.EqualValues(t, targets*(round+1), summary.DayUsed)
		require.EqualValues(t, (targets*(round+1)-failures)*7, summary.DayTokens)
		require.EqualValues(t, targets*(round+1)-failures, summary.UsageReported)
		require.EqualValues(t, failures, summary.UsageUnknown)
		require.Zero(t, summary.UsagePending)
		require.Zero(t, summary.ActiveRequests)
		require.Zero(t, monitoringFairWaiters(t, db))
		failing.Store(false)
	}
	var firstRequests, nextRequests, firstTokens, nextTokens, keyRequests, keyCount, siteRequests, siteCount, bills, claims int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT
 (SELECT COALESCE(sum(used),0) FROM monitoring_probe_budget_counters WHERE dimension='global_minute' AND bucket_start=$1),
 (SELECT COALESCE(sum(used),0) FROM monitoring_probe_budget_counters WHERE dimension='global_minute' AND bucket_start=$1+interval '1 minute'),
 (SELECT COALESCE(sum(tokens_used),0) FROM monitoring_probe_budget_counters WHERE dimension='global_minute' AND bucket_start=$1),
 (SELECT COALESCE(sum(tokens_used),0) FROM monitoring_probe_budget_counters WHERE dimension='global_minute' AND bucket_start=$1+interval '1 minute'),
 (SELECT COALESCE(sum(used),0) FROM monitoring_probe_budget_counters WHERE dimension='key_minute'),
 (SELECT count(DISTINCT scope_hash) FROM monitoring_probe_budget_counters WHERE dimension='key_minute'),
 (SELECT COALESCE(sum(used),0) FROM monitoring_probe_budget_counters WHERE dimension='site_minute'),
 (SELECT count(DISTINCT scope_hash) FROM monitoring_probe_budget_counters WHERE dimension='site_minute'),
 (SELECT count(*) FROM usage_logs),
 (SELECT count(*) FROM scheduled_test_plans WHERE running_until IS NOT NULL)+(SELECT count(*) FROM pelican_group_test_plans WHERE running_until IS NOT NULL)`, boundary).Scan(
		&firstRequests, &nextRequests, &firstTokens, &nextTokens, &keyRequests, &keyCount, &siteRequests, &siteCount, &bills, &claims))
	require.EqualValues(t, targets, firstRequests)
	require.EqualValues(t, targets, nextRequests)
	require.EqualValues(t, 560, firstTokens)
	require.EqualValues(t, 700, nextTokens)
	require.EqualValues(t, targets*2, keyRequests)
	require.EqualValues(t, targets, keyCount)
	require.EqualValues(t, targets*2, siteRequests)
	require.EqualValues(t, sites, siteCount)
	require.Zero(t, bills)
	require.Zero(t, claims)
	var accountsAfter, membersAfter string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_agg(to_jsonb(a) ORDER BY id)::text FROM accounts a`).Scan(&accountsAfter))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_agg(to_jsonb(a) ORDER BY account_id,group_id)::text FROM account_groups a`).Scan(&membersAfter))
	require.True(t, accountsBefore == accountsAfter, "native checks must preserve account configuration and restrictions")
	require.True(t, membersBefore == membersAfter, "native checks must preserve original membership")
	cache := NewConcurrencyCache(rdb, 1, 60)
	for _, id := range accountIDs {
		current, err := cache.GetAccountConcurrency(ctx, id)
		require.NoError(t, err)
		require.Zero(t, current)
	}
	require.Zero(t, active.Load())
	require.LessOrEqual(t, maximum.Load(), int64(policy.Concurrency))
	require.Greater(t, maximum.Load(), int64(1))
	for site := range sites {
		require.Zero(t, siteActive[site].Load())
		require.LessOrEqual(t, siteMaximum[site].Load(), int64(policy.SiteConcurrency))
	}
	require.Zero(t, invalid.Load())
	require.Zero(t, metadata.Load())
	t.Log("100 bindings across two original cron lanes and four sites: two real UTC cycles/reconstructed peers, 200 unique physical requests, twenty supplier failures then recovery, 1260 actual tokens/twenty unknown usages, global quota enforced, original accounts/members preserved and zero downstream bills or active leases/slots")
}

func TestScheduledQualityIndependentJudgesRealWindowRecovery(t *testing.T) {
	for _, kind := range []string{"llm", "jev"} {
		t.Run(kind, func(t *testing.T) {
			db, client := newBillingAuditDatabase(t)
			ctx := t.Context()
			options := *integrationRedis.Options()
			options.DB = 14
			rdb := redisclient.NewClient(&options)
			t.Cleanup(func() { _ = rdb.Close() })
			size, err := rdb.DBSize(ctx).Result()
			require.NoError(t, err)
			require.Zero(t, size, "native grading requires this isolated fixture's unused Redis DB")
			t.Cleanup(func() {
				cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				require.NoError(t, rdb.FlushDB(cleanup).Err())
				size, err := rdb.DBSize(cleanup).Result()
				require.NoError(t, err)
				require.Zero(t, size)
			})
			answerKey, graderKey := "fixture-native-"+kind+"-answer", "fixture-native-"+kind+"-grader"
			var answers, graders, metadata, invalid atomic.Int64
			answer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/tenant/v1/responses" || r.Header.Get("Authorization") != "Bearer "+answerKey {
					invalid.Add(1)
					http.Error(w, "unexpected answer fixture request", http.StatusBadRequest)
					return
				}
				answers.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"21\"}\n\n"+
					"data: {\"type\":\"response.completed\",\"response\":{\"model\":\"fixture-answer\",\"usage\":{\"input_tokens\":4,\"output_tokens\":3,\"total_tokens\":7}}}\n\n")
			}))
			t.Cleanup(answer.Close)
			grader := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := "/grader/v1/responses"
				if kind == "jev" {
					path = "/v1/systemone"
				}
				if r.Method != http.MethodPost || r.URL.Path != path || r.Header.Get("Authorization") != "Bearer "+graderKey {
					invalid.Add(1)
					http.Error(w, "unexpected independent grader request", http.StatusBadRequest)
					return
				}
				graders.Add(1)
				if kind == "jev" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"model":"jev-latest","answers":{"quality":{"type":"choice","choice":"correct","confidence":0.95,"probabilities":{"correct":0.96,"incorrect":0.02,"unknown":0.02}}},"usage":{"input_tokens":3,"output_tokens":2}}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":2}}}\n\n", `{"verdict":"correct","reason":"fixture equality"}`)
			}))
			t.Cleanup(grader.Close)
			management := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/metadata" || r.Header.Get("Authorization") != "Bearer fixture-native-metadata" {
					invalid.Add(1)
					http.Error(w, "unexpected metadata fixture request", http.StatusBadRequest)
					return
				}
				metadata.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(management.Close)
			accounts := NewAccountRepository(client, db, nil)
			target := &service.Account{Name: "native-quality-" + kind, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 4,
				Credentials: map[string]any{"api_key": answerKey, "base_url": answer.URL + "/tenant/v1", "model_mapping": map[string]any{"fixture-answer": "fixture-answer"}}}
			require.NoError(t, accounts.Create(ctx, target))
			groups := NewGroupRepository(client, db)
			group := &service.Group{Name: "native-quality-" + kind + "-pool", Platform: service.PlatformOpenAI, Status: service.StatusActive,
				SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
			require.NoError(t, groups.Create(ctx, group))
			_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, target.ID, group.ID)
			require.NoError(t, err)
			judge := &service.QualityJudgeConfig{Kind: kind, Prompt: "compare values"}
			var graderID int64
			if kind == "llm" {
				a := &service.Account{Name: "native-independent-grader", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Concurrency: 2,
					Credentials: map[string]any{"api_key": graderKey, "base_url": grader.URL + "/grader/v1", "model_mapping": map[string]any{"fixture-grader": "fixture-grader"}}}
				require.NoError(t, accounts.Create(ctx, a))
				graderID = a.ID
				_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, a.ID, group.ID)
				require.NoError(t, err)
				judge.GroupID, judge.ModelID = group.ID, "fixture-grader"
			}
			settings := NewSettingRepository(client)
			if kind == "jev" {
				require.NoError(t, settings.SetMultiple(ctx, map[string]string{
					service.SettingKeyContentModerationConfig: fmt.Sprintf(`{"enabled":true,"mode":"observe","typesafe":{"base_url":%q,"model":"jev-latest","api_keys":[%q],"timeout_ms":5000,"retry_count":1}}`, grader.URL, graderKey),
					service.SettingKeyRiskControlEnabled:      "true",
				}))
			}
			cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
			tester := service.NewAccountTestService(accounts, nil, nil, nil, nil, nil, cfg, nil)
			plans, results := NewScheduledTestPlanRepository(db), NewScheduledTestResultRepository(db)
			scheduled := service.ProvideScheduledTestService(plans, results, nil, tester)
			plan, err := scheduled.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: target.ID, ModelID: "fixture-answer", Enabled: true,
				CronExpression: "* * * * *", MaxResults: 20,
				PelicanConfig: &service.PelicanTestConfig{QuestionKind: "candy", Prompt: "Return 21", ReasoningEffort: "medium", ParallelCount: 1,
					Quality: &service.QualityPolicy{ExpectedAnswer: "21", Action: service.QualityActionObserveOnly, Judge: judge}}})
			require.NoError(t, err)
			budget := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.RequestsPerMinute = 2 // The real plan needs one answer and one independent grade.
			_, err = budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			var accountsBefore, membersBefore string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_agg(to_jsonb(a) ORDER BY id)::text FROM accounts a`).Scan(&accountsBefore))
			require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_agg(to_jsonb(a) ORDER BY account_id,group_id)::text FROM account_groups a`).Scan(&membersBefore))
			auditKeys := []string{service.SettingKeyContentModerationConfig, service.SettingKeyRiskControlEnabled}
			auditBefore, err := settings.GetMultiple(ctx, auditKeys)
			require.NoError(t, err)
			boundary := time.Now().UTC().Truncate(time.Minute).Add(time.Minute)
			if time.Until(boundary) < 8*time.Second {
				boundary = boundary.Add(time.Minute)
			}
			require.NotNil(t, plan.NextRunAt)
			require.False(t, plan.NextRunAt.After(boundary))
			command := monitoringBudgetNodeCommand{Mode: "scheduled", DSN: monitoringBudgetNodeDSN(t, db), RedisAddress: options.Addr,
				RedisDB: options.DB, Requests: 1, Tick: time.Now().UTC()}
			replies := make(chan monitoringBudgetNodeReply, 3)
			var firstResultID int64
			var firstSaved, firstRound string
			var previousPID int
			for round := range 2 {
				at := boundary.Add(time.Duration(round) * time.Minute)
				waitMonitoringBudgetTime(t, at.Add(-5*time.Second))
				left, right := startMonitoringBudgetNode(t, command, replies), startMonitoringBudgetNode(t, command, replies)
				require.NotEqual(t, left.pid, right.pid)
				require.NotEqual(t, os.Getpid(), left.pid)
				require.NotEqual(t, previousPID, left.pid, "recovery uses a newly constructed native runner, not process-local counters")
				previousPID = left.pid
				if round == 0 {
					waitMonitoringBudgetTime(t, at.Add(150*time.Millisecond))
					external := startMonitoringBudgetNode(t, monitoringBudgetNodeCommand{DSN: command.DSN, Site: management.URL,
						Path: "/metadata", Method: http.MethodGet, Header: http.Header{"Authorization": {"Bearer fixture-native-metadata"}}, Requests: 1}, replies)
					require.Equal(t, monitoringBudgetNodeReply{Status: http.StatusNoContent}, receiveMonitoringBudgetReply(t, replies))
					external.wait()
					require.True(t, time.Now().UTC().Before(at.Add(8*time.Second)), "fixture prefill must precede the original ten-second stagger")
				}
				for _, node := range []monitoringBudgetNode{left, right} {
					node.wait()
					require.Equal(t, monitoringBudgetNodeReply{Status: http.StatusOK}, receiveMonitoringBudgetReply(t, replies))
				}
				history, err := results.ListByPlanID(ctx, plan.ID, 20, true)
				require.NoError(t, err)
				require.Len(t, history, round+1, "each nominal quality round persists once across competing and reconstructed cron nodes")
				current := history[0]
				require.Equal(t, "21", current.ResponseText)
				require.NotEmpty(t, current.QualityRoundID)
				require.NotNil(t, current.QualityJudgment)
				require.Equal(t, kind, current.QualityJudgment.Kind)
				require.Equal(t, "observed", current.QualityAction, "observe-only records an action, not a passing quality verdict")
				require.NotNil(t, current.PelicanConfig)
				measurement := current.PelicanConfig.QualityMeasurement
				require.NotNil(t, measurement)
				require.Equal(t, "pass", measurement.Dimensions["transport"].Status, "an unsent grader must not erase the completed answer transport")
				require.Equal(t, "unknown", measurement.Dimensions["model_identity"].Status, "neither grading nor a matching reported model authenticates model identity")
				if kind == "llm" {
					require.Equal(t, graderID, current.QualityJudgment.AccountID)
					require.Equal(t, group.ID, current.QualityJudgment.GroupID)
					dependency := current.QualityJudgment.Dependency
					require.NotNil(t, dependency)
					require.True(t, dependency.SelfGradingExcluded)
					require.Equal(t, 1, dependency.RequestCalls)
				} else {
					require.Zero(t, current.QualityJudgment.AccountID, "JEV must not select a business account")
					require.Zero(t, current.QualityJudgment.GroupID)
				}
				if round == 0 {
					firstResultID, firstRound = current.ID, current.QualityRoundID
					require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(r)::text FROM scheduled_test_results r WHERE id=$1`, firstResultID).Scan(&firstSaved))
					require.Equal(t, "unknown", current.QualityJudgment.Verdict)
					require.Equal(t, "judge_budget_deferred", current.QualityJudgment.Reason)
					require.NotNil(t, current.QualityJudgment.BudgetDeferral)
					require.Equal(t, "request_limit", current.QualityJudgment.BudgetDeferral.Reason)
					require.Equal(t, "global_minute", current.QualityJudgment.BudgetDeferral.Scope)
					require.Equal(t, "judge_inconclusive", current.ErrorMessage)
					require.Equal(t, "unknown", measurement.Dimensions["answer_correctness"].Status)
					require.Zero(t, graders.Load(), "the independent grader must be denied before physical send")
				} else {
					require.NotEqual(t, firstRound, current.QualityRoundID)
					require.Equal(t, "success", current.Status)
					require.Empty(t, current.ErrorMessage)
					require.Equal(t, "correct", current.QualityJudgment.Verdict)
					require.Nil(t, current.QualityJudgment.BudgetDeferral)
					require.Equal(t, "pass", measurement.Dimensions["answer_correctness"].Status)
					require.Equal(t, "pass", measurement.Dimensions["grading"].Status)
					var retained string
					require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(r)::text FROM scheduled_test_results r WHERE id=$1`, firstResultID).Scan(&retained))
					require.Equal(t, firstSaved, retained, "recovery must not relabel the previous deferred evidence")
				}
				require.EqualValues(t, round+1, answers.Load())
				require.EqualValues(t, round, graders.Load())
				loaded, err := plans.GetByID(ctx, plan.ID)
				require.NoError(t, err)
				require.Nil(t, loaded.RunningUntil)
				require.NotNil(t, loaded.LastRunAt)
				require.NotNil(t, loaded.NextRunAt)
				require.True(t, loaded.NextRunAt.After(time.Now()))
			}
			var accountsAfter, membersAfter string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_agg(to_jsonb(a) ORDER BY id)::text FROM accounts a`).Scan(&accountsAfter))
			require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_agg(to_jsonb(a) ORDER BY account_id,group_id)::text FROM account_groups a`).Scan(&membersAfter))
			require.Equal(t, accountsBefore, accountsAfter)
			require.Equal(t, membersBefore, membersAfter)
			auditAfter, err := settings.GetMultiple(ctx, auditKeys)
			require.NoError(t, err)
			require.Equal(t, auditBefore, auditAfter, "grading budget pressure must not rewrite the audit configuration")
			var oldRequests, newRequests, oldTokens, newTokens, answerRequests, graderRequests int64
			require.NoError(t, db.QueryRowContext(ctx, `SELECT
 (SELECT COALESCE(sum(used),0) FROM monitoring_probe_budget_counters WHERE dimension='global_minute' AND bucket_start=$1),
 (SELECT COALESCE(sum(used),0) FROM monitoring_probe_budget_counters WHERE dimension='global_minute' AND bucket_start=$1+interval '1 minute'),
 (SELECT COALESCE(sum(tokens_used),0) FROM monitoring_probe_budget_counters WHERE dimension='global_minute' AND bucket_start=$1),
 (SELECT COALESCE(sum(tokens_used),0) FROM monitoring_probe_budget_counters WHERE dimension='global_minute' AND bucket_start=$1+interval '1 minute'),
 (SELECT COALESCE(sum(used),0) FROM monitoring_probe_budget_counters WHERE dimension='key_minute' AND scope_hash=$2),
 (SELECT COALESCE(sum(used),0) FROM monitoring_probe_budget_counters WHERE dimension='key_minute' AND scope_hash=$3)`, boundary, config.UpstreamKeyFingerprint(answerKey), config.UpstreamKeyFingerprint(graderKey)).Scan(&oldRequests, &newRequests, &oldTokens, &newTokens, &answerRequests, &graderRequests))
			require.EqualValues(t, 2, oldRequests)
			require.EqualValues(t, 2, newRequests)
			require.EqualValues(t, 7, oldTokens)
			require.EqualValues(t, 12, newTokens)
			require.EqualValues(t, 2, answerRequests)
			require.EqualValues(t, 1, graderRequests)
			summary, err := budget.Summary(ctx)
			require.NoError(t, err)
			require.EqualValues(t, 4, summary.DayUsed)
			require.EqualValues(t, 19, summary.DayTokens)
			require.EqualValues(t, 3, summary.UsageReported)
			require.Zero(t, summary.UsageUnknown)
			require.Zero(t, summary.UsagePending)
			require.Zero(t, summary.ActiveRequests)
			require.Zero(t, monitoringFairWaiters(t, db))
			var bills, claims int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM usage_logs),
 (SELECT count(*) FROM scheduled_test_plans WHERE running_until IS NOT NULL)`).Scan(&bills, &claims))
			require.Zero(t, bills)
			require.Zero(t, claims)
			cache := NewConcurrencyCache(rdb, 1, 60)
			for _, id := range []int64{target.ID, graderID} {
				if id > 0 {
					active, err := cache.GetAccountConcurrency(ctx, id)
					require.NoError(t, err)
					require.Zero(t, active)
				}
			}
			require.EqualValues(t, 1, metadata.Load())
			require.Zero(t, invalid.Load())
			t.Log("native quality cron across independent and reconstructed processes: answer retained, local grading deferral then real-minute recovery, two unique rounds/four physical calls/nineteen actual tokens, unchanged accounts/members/audit config, no leaked slots or downstream bills")
		})
	}
}

func TestScheduledTestIndependentProcessesHundredKeysRealCronAndRestart(t *testing.T) {
	const targets, failures = 100, 20
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	options := *integrationRedis.Options()
	options.DB = 11
	rdb := redisclient.NewClient(&options)
	t.Cleanup(func() { _ = rdb.Close() })
	size, err := rdb.DBSize(ctx).Result()
	require.NoError(t, err)
	require.Zero(t, size, "scheduled process fixture requires an unused disposable Redis DB")
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, rdb.FlushDB(cleanup).Err())
		size, err := rdb.DBSize(cleanup).Result()
		require.NoError(t, err)
		require.Zero(t, size)
	})
	var calls [targets]atomic.Int64
	var active, maximum, invalid atomic.Int64
	entered, gate := make(chan struct{}, 20), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index, err := strconv.Atoi(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer fixture-scheduled-node-"))
		if err != nil || index < 0 || index >= targets || r.Method != http.MethodPost || r.URL.Path != "/tenant/v1/responses" {
			invalid.Add(1)
			http.Error(w, "invalid scheduled process fixture request", http.StatusBadRequest)
			return
		}
		calls[index].Add(1)
		current := active.Add(1)
		defer active.Add(-1)
		for previous := maximum.Load(); current > previous && !maximum.CompareAndSwap(previous, current); previous = maximum.Load() {
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
		if index < failures {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"fixture unavailable"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n"+
			"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":3,\"total_tokens\":7}}}\n\n")
	}))
	t.Cleanup(server.Close)
	t.Cleanup(release)
	accounts := NewAccountRepository(client, db, nil)
	plans := NewScheduledTestPlanRepository(db)
	results := NewScheduledTestResultRepository(db)
	scheduled := service.NewScheduledTestService(plans, results)
	before, planAccounts := make(map[int64]string, targets), make(map[int64]int64, targets)
	for i := range targets {
		account := &service.Account{Name: fmt.Sprintf("scheduled-node-account-%03d", i), Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4,
			Credentials: map[string]any{"api_key": fmt.Sprintf("fixture-scheduled-node-%d", i), "base_url": server.URL + "/tenant/v1"}}
		require.NoError(t, accounts.Create(ctx, account))
		plan, err := scheduled.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account.ID, ModelID: "fixture-model", Enabled: true,
			CronExpression: "0 0 1 1 *", MaxResults: 20})
		require.NoError(t, err)
		// Only seed the original fixture due time. All execution below uses the
		// original wall-clock cron, ten-second staggering and SQL claim logic.
		_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET next_run_at=$1 WHERE id=$2`, time.Now().UTC().Add(-time.Minute), plan.ID)
		require.NoError(t, err)
		var row string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, account.ID).Scan(&row))
		before[account.ID], planAccounts[plan.ID] = row, account.ID
	}
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay, policy.RequestsPerMinute = 100000, 10000
	policy.Concurrency, policy.SiteConcurrency, policy.KeyConcurrency = 20, 20, 4
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	// Both processes must install their real cron before the same next minute;
	// avoid a startup split across the boundary without changing any clock.
	if until := time.Until(time.Now().Truncate(time.Minute).Add(time.Minute)); until < 10*time.Second {
		timer := time.NewTimer(until + time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			require.NoError(t, ctx.Err())
		}
	}
	command := monitoringBudgetNodeCommand{Mode: "scheduled", DSN: monitoringBudgetNodeDSN(t, db), RedisAddress: options.Addr,
		RedisDB: options.DB, Requests: 1, Tick: time.Now().UTC()}
	replies := make(chan monitoringBudgetNodeReply, 2)
	left, right := startMonitoringBudgetNode(t, command, replies), startMonitoringBudgetNode(t, command, replies)
	require.NotEqual(t, left.pid, right.pid)
	require.NotEqual(t, os.Getpid(), left.pid)
	wait := time.NewTimer(75 * time.Second)
	defer wait.Stop()
	for range 20 {
		select {
		case <-entered:
		case <-wait.C:
			t.Fatal("two original scheduled cron nodes did not reach twenty unique requests")
		}
	}
	var claims int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM scheduled_test_plans WHERE running_until IS NOT NULL`).Scan(&claims))
	require.EqualValues(t, 20, claims)
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 20, summary.DayUsed)
	require.EqualValues(t, 20, summary.ActiveRequests)
	release()
	for _, node := range []monitoringBudgetNode{left, right} {
		node.wait()
		require.Equal(t, monitoringBudgetNodeReply{Status: http.StatusOK}, receiveMonitoringBudgetReply(t, replies))
	}
	assertCompleted := func() {
		t.Helper()
		var count, successes, unfinished, usage int64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM scheduled_test_results), (SELECT count(*) FROM scheduled_test_results WHERE status='success'),
 (SELECT count(*) FROM scheduled_test_plans WHERE running_until IS NOT NULL), (SELECT count(*) FROM usage_logs)`).Scan(&count, &successes, &unfinished, &usage))
		require.EqualValues(t, targets, count)
		require.EqualValues(t, targets-failures, successes)
		require.Zero(t, unfinished)
		require.Zero(t, usage)
		for id, accountID := range planAccounts {
			plan, err := plans.GetByID(ctx, id)
			require.NoError(t, err)
			require.Equal(t, accountID, plan.AccountID)
			require.NotNil(t, plan.LastRunAt)
			require.NotNil(t, plan.NextRunAt)
			require.True(t, plan.NextRunAt.After(time.Now()))
			require.Nil(t, plan.RunningUntil)
			history, err := results.ListByPlanID(ctx, id, 20)
			require.NoError(t, err)
			require.Len(t, history, 1)
			require.Equal(t, id, history[0].PlanID)
		}
		for i := range calls {
			require.EqualValues(t, 1, calls[i].Load(), "each account has exactly one real request across both cron nodes")
		}
		for id, original := range before {
			var row string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, id).Scan(&row))
			require.Equal(t, original, row)
		}
		summary, err := budget.Summary(ctx)
		require.NoError(t, err)
		require.EqualValues(t, targets, summary.DayUsed)
		require.EqualValues(t, (targets-failures)*7, summary.DayTokens)
		require.EqualValues(t, targets-failures, summary.UsageReported)
		require.EqualValues(t, failures, summary.UsageUnknown)
		require.Zero(t, summary.ActiveRequests)
		require.Zero(t, summary.UsagePending)
		require.Zero(t, active.Load())
		require.Zero(t, invalid.Load())
	}
	assertCompleted()
	// A newly constructed process waits for the next real minute boundary and
	// performs the original empty due scan; no fake tick or direct batch call.
	rebuilt := startMonitoringBudgetNode(t, command, replies)
	rebuilt.wait()
	require.Equal(t, monitoringBudgetNodeReply{Status: http.StatusOK}, receiveMonitoringBudgetReply(t, replies))
	assertCompleted()
	require.EqualValues(t, 20, maximum.Load())
	t.Log("independent scheduled nodes: original real-minute cron and ten-second staggering, 100 keys/100 unique SQL claims, 20 supplier failures/80 successes, no duplicate after reconstruction, 100 calls/560 actual tokens/20 unknown usages; no downstream usage")
}

func TestScheduledConnectivityClaimAndFinishFences(t *testing.T) {
	for _, scenario := range []string{"normal", "not_started", "admin_edit", "successor"} {
		t.Run(scenario, func(t *testing.T) {
			db, client := newBillingAuditDatabase(t)
			ctx := t.Context()
			account := mustCreateAccount(t, client, &service.Account{Name: "connectivity-finish", Platform: service.PlatformOpenAI,
				Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 2,
				Credentials: map[string]any{"api_key": "fixture-finish", "base_url": "https://fixture.invalid"}})
			plans := NewScheduledTestPlanRepository(db)
			now := time.Now().UTC().Truncate(time.Microsecond)
			due, next, until := now.Add(-time.Minute), now.Add(time.Hour), now.Add(15*time.Minute)
			plan, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: account.ID, ModelID: "fixture-model", Enabled: true,
				CronExpression: "0 * * * *", MaxResults: 20, NextRunAt: &due})
			require.NoError(t, err)
			claimed, err := plans.ClaimPelican(ctx, plan, now, until, next)
			require.NoError(t, err)
			require.True(t, claimed)
			claimed, err = plans.ClaimPelican(ctx, plan, now, until, next)
			require.NoError(t, err)
			require.False(t, claimed, "the same ordinary plan cannot claim twice")
			loaded, err := plans.GetByID(ctx, plan.ID)
			require.NoError(t, err)
			require.Nil(t, loaded.PelicanConfig, "ordinary claims must not create quality config or round markers")
			require.Equal(t, plan.UpdatedAt, loaded.UpdatedAt)
			frozen := *plan
			frozen.NextRunAt = &next
			finished, retry := now.Add(time.Minute), now.Add(2*time.Hour)
			switch scenario {
			case "not_started":
				require.NoError(t, plans.FinishConnectivity(ctx, &frozen, until, nil, due))
				after, err := plans.GetByID(ctx, plan.ID)
				require.NoError(t, err)
				require.Nil(t, after.RunningUntil)
				require.Nil(t, after.LastRunAt)
				require.Nil(t, after.PelicanConfig)
				require.Equal(t, due, *after.NextRunAt)
				require.Equal(t, plan.UpdatedAt, after.UpdatedAt)
			case "admin_edit":
				manualNext := now.Add(24 * time.Hour)
				loaded.ModelID, loaded.CronExpression, loaded.Enabled, loaded.NextRunAt = "manual-model", "0 0 * * *", false, &manualNext
				edited, err := plans.Update(ctx, loaded)
				require.NoError(t, err)
				require.NoError(t, plans.FinishConnectivity(ctx, &frozen, until, &finished, retry))
				after, err := plans.GetByID(ctx, plan.ID)
				require.NoError(t, err)
				require.False(t, after.Enabled)
				require.Equal(t, "manual-model", after.ModelID)
				require.Equal(t, "0 0 * * *", after.CronExpression)
				require.Equal(t, edited.UpdatedAt, after.UpdatedAt)
				require.Equal(t, manualNext, *after.NextRunAt, "late budget retry must not overwrite an administrator's new schedule")
				require.Nil(t, after.RunningUntil)
			case "successor":
				// Claim ownership follows the database clock, not the future due
				// time passed by a caller. Expire the actual durable lease first.
				_, err := db.ExecContext(ctx, `UPDATE scheduled_test_plans SET running_until=clock_timestamp()-interval '1 microsecond' WHERE id=$1`, plan.ID)
				require.NoError(t, err)
				successorNow, successorUntil, successorNext := next.Add(time.Minute), next.Add(16*time.Minute), next.Add(time.Hour)
				claimed, err := plans.ClaimPelican(ctx, loaded, successorNow, successorUntil, successorNext)
				require.NoError(t, err)
				require.True(t, claimed)
				var before, after string
				require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(p)::text FROM scheduled_test_plans p WHERE id=$1`, plan.ID).Scan(&before))
				require.NoError(t, plans.FinishConnectivity(ctx, &frozen, until, &finished, retry))
				require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(p)::text FROM scheduled_test_plans p WHERE id=$1`, plan.ID).Scan(&after))
				require.Equal(t, before, after, "a stale owner must not clear a successor's lease, last_run or schedule")
				loaded.NextRunAt = &successorNext
				require.NoError(t, plans.FinishConnectivity(ctx, loaded, successorUntil, &successorNow, successorNext))
			default:
				require.NoError(t, plans.FinishConnectivity(ctx, &frozen, until, &finished, retry))
				after, err := plans.GetByID(ctx, plan.ID)
				require.NoError(t, err)
				require.Nil(t, after.RunningUntil)
				require.Nil(t, after.PelicanConfig)
				require.Equal(t, finished, *after.LastRunAt)
				require.Equal(t, retry, *after.NextRunAt)
				require.Equal(t, plan.UpdatedAt, after.UpdatedAt)
			}
		})
	}
}
