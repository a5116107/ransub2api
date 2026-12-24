//go:build integration

package repository_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestQualityJudgeDependencyPostgresDetailAndMembershipIndependence(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	var accountID, groupID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status,credentials)
 VALUES('Diagnostic fixture','openai','apikey','active','{"api_key":"synthetic-private-key","base_url":"https://private.invalid"}') RETURNING id`).Scan(&accountID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('Grading fixture','openai') RETURNING id`).Scan(&groupID))
	_, err := db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, accountID, groupID)
	require.NoError(t, err)
	plans := repository.NewScheduledTestPlanRepository(db)
	results := repository.NewScheduledTestResultRepository(db)
	cfg := &service.PelicanTestConfig{QuestionKind: "candy", ModelID: "fixture-model", ModelIDs: []string{"fixture-model"},
		ParallelCount: 1, Prompt: "Return 21", Quality: &service.QualityPolicy{Action: service.QualityActionObserveOnly, ExpectedAnswer: "21",
			Judge: &service.QualityJudgeConfig{GroupID: groupID, ModelID: "grader-model", Prompt: "Compare values"}}}
	plan, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: accountID, ModelID: cfg.ModelID,
		Enabled: true, CronExpression: "*/5 * * * *", MaxResults: 20, PelicanConfig: cfg})
	require.NoError(t, err)
	users := repository.NewUserRepository(client, db)
	auth := service.NewAuthService(client, users, nil, nil, &config.Config{JWT: config.JWTConfig{Secret: "local-diagnostic-fixture", ExpireHour: 1}}, nil, nil, nil, nil, nil, nil, nil, nil)
	tokens := map[string]string{}
	for _, role := range []string{"admin", "user", "observer"} {
		var id int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role) VALUES($1,'fixture',$2) RETURNING id`, "diagnostic-"+role+"@test.invalid", role).Scan(&id))
		user, err := users.GetByID(ctx, id)
		require.NoError(t, err)
		tokens[role], err = auth.GenerateToken(ctx, user)
		require.NoError(t, err)
	}
	h := admin.NewScheduledTestHandler(service.NewScheduledTestService(plans, results))
	router := gin.New()
	protected := router.Group("/api/v1/admin")
	protected.Use(gin.HandlerFunc(middleware.NewAdminAuthMiddleware(auth, service.NewUserService(users, nil, nil, nil), nil, nil)))
	protected.Use((&admin.AccountHandler{}).AuthorizeObserver)
	protected.GET("/scheduled-test-plans/:id/results/:resultID", h.GetResult)
	protected.GET("/scheduled-test-plans/:id/results", h.ListResults)
	protected.DELETE("/scheduled-test-plans/:id", h.Delete)
	protected.PUT("/scheduled-test-plans/:id", h.Update)
	request := func(resultID int64, role string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/admin/scheduled-test-plans/%d/results/%d", plan.ID, resultID), nil)
		if tokens[role] != "" {
			req.Header.Set("Authorization", "Bearer "+tokens[role])
		}
		router.ServeHTTP(w, req)
		return w
	}
	for _, scenario := range []string{"blocked", "responded", "legacy", "unknown_inventory"} {
		t.Run(scenario, func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Microsecond)
			candidates := 2
			judgment := &service.QualityJudgment{Kind: "llm", GroupID: groupID, ModelID: "grader-model", Verdict: "unknown", Reason: "judge_no_available_account",
				Dependency: &service.QualityJudgeDependency{Version: 1, Status: "blocked", Reason: "all_slots_busy", CandidateAccounts: &candidates,
					SlotChecks: 2, BusyAccounts: 2, SelfGradingExcluded: true, RuleRemovesGradingGroup: true, Independence: "not_established"}}
			switch scenario {
			case "responded":
				judgment.Verdict, judgment.Reason = "incorrect", "different values"
				judgment.Dependency.Status, judgment.Dependency.Reason = "responded", "grading_completed"
				judgment.Dependency.SlotChecks, judgment.Dependency.BusyAccounts, judgment.Dependency.RequestCalls = 1, 0, 1
			case "legacy":
				judgment.Dependency = nil
			case "unknown_inventory":
				judgment.Reason, judgment.Dependency.Reason = "judge_group_unavailable", "judge_group_unavailable"
				judgment.Dependency.CandidateAccounts = nil
				judgment.Dependency.SlotChecks, judgment.Dependency.BusyAccounts = 0, 0
			}
			saved, err := results.Create(ctx, &service.ScheduledTestResult{PlanID: plan.ID, Status: "success", StartedAt: now, FinishedAt: now,
				ResponseText: "21", QualityAction: "inconclusive", QualityRoundID: now.Format(time.RFC3339Nano), QualityJudgment: judgment, PelicanConfig: cfg})
			require.NoError(t, err)
			require.Equal(t, judgment, saved.QualityJudgment)
			// The actual authenticated handler must preserve scope and frozen data.
			require.Equal(t, 401, request(saved.ID, "").Code)
			require.Equal(t, 403, request(saved.ID, "user").Code)
			require.Equal(t, 404, request(saved.ID, "observer").Code, "out-of-scope result IDs reveal neither existence nor content")
			_, err = db.ExecContext(ctx, `UPDATE users SET observer_group_ids=$1 WHERE email='diagnostic-observer@test.invalid'`, fmt.Sprintf("[%d]", groupID))
			require.NoError(t, err)
			require.Equal(t, 200, request(saved.ID, "observer").Code, "the original assigned observer retains access")
			_, err = db.ExecContext(ctx, `UPDATE users SET observer_group_ids='[]'::jsonb WHERE email='diagnostic-observer@test.invalid'`)
			require.NoError(t, err)
			require.Equal(t, 404, request(saved.ID, "observer").Code, "revoked grants apply to the same JWT on its next read")
			response := request(saved.ID, "admin")
			require.Equal(t, 200, response.Code, response.Body.String())
			var got service.ScheduledTestResult
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &got))
			require.Equal(t, judgment, got.QualityJudgment)
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/admin/scheduled-test-plans/%d/results", plan.ID), nil)
			req.Header.Set("Authorization", "Bearer "+tokens["observer"])
			router.ServeHTTP(w, req)
			require.Equal(t, 200, w.Code)
			var hidden []service.ScheduledTestResult
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &hidden))
			require.Empty(t, hidden, "listing by a foreign plan ID must not reveal its historical results")
			require.Equal(t, "inconclusive", got.QualityAction, "diagnostics never grant a restore or admission")
			for _, private := range []string{"synthetic-private-key", "private.invalid", "password_hash", "credentials"} {
				require.NotContains(t, response.Body.String(), private)
			}
			read, err := repository.NewScheduledTestResultRepository(db).ListByPlanID(ctx, plan.ID, 20, false)
			require.NoError(t, err)
			require.Equal(t, judgment, read[0].QualityJudgment)
		})
	}
	denied, granted := service.WithObserverScope(ctx, nil), service.WithObserverScope(ctx, []int64{groupID})
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, fmt.Sprintf("/api/v1/admin/scheduled-test-plans/%d", plan.ID), nil)
		req.Header.Set("Authorization", "Bearer "+tokens["observer"])
		router.ServeHTTP(w, req)
		if method == http.MethodPut {
			require.Equal(t, 404, w.Code)
		} else {
			require.Equal(t, 403, w.Code)
		}
	}
	_, err = plans.GetByID(denied, plan.ID)
	require.ErrorIs(t, err, sql.ErrNoRows)
	for _, read := range []func() (int, error){
		func() (int, error) { rows, err := plans.ListByAccountID(denied, accountID); return len(rows), err },
		func() (int, error) { rows, err := results.ListByPlanID(denied, plan.ID, 20); return len(rows), err },
	} {
		count, err := read()
		require.NoError(t, err)
		require.Zero(t, count)
	}
	allowed, err := plans.GetByID(granted, plan.ID)
	require.NoError(t, err)
	allowed.MaxResults = 30
	_, err = plans.Update(denied, allowed)
	require.ErrorIs(t, err, service.ErrObserverScope)
	require.ErrorIs(t, plans.Delete(denied, plan.ID), service.ErrObserverScope)
	_, err = plans.Create(denied, &service.ScheduledTestPlan{AccountID: accountID, ModelID: cfg.ModelID, CronExpression: plan.CronExpression, MaxResults: 20, PelicanConfig: cfg})
	require.ErrorIs(t, err, service.ErrObserverScope)
	unchanged, err := plans.GetByID(ctx, plan.ID)
	require.NoError(t, err)
	require.Equal(t, 20, unchanged.MaxResults, "a denied update rolls back its tentative plan write")
	allowed, err = plans.Update(granted, allowed)
	require.NoError(t, err)
	require.Equal(t, 30, allowed.MaxResults)

	// Hold the same account lock as native group writes, then remove access
	// while an already-started observer plan update waits on that lock.
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var locked int64
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id=$1 FOR UPDATE`, accountID).Scan(&locked))
	allowed.MaxResults = 40
	finished := make(chan error, 1)
	updateCtx, cancelUpdate := context.WithTimeout(granted, 6*time.Second)
	defer cancelUpdate()
	go func() { _, updateErr := plans.Update(updateCtx, allowed); finished <- updateErr }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		require.NoError(t, db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
 WHERE pid<>pg_backend_pid() AND wait_event_type='Lock' AND query LIKE 'SELECT id FROM accounts WHERE id=$1 AND deleted_at IS NULL FOR UPDATE%')`).Scan(&waiting))
		if waiting {
			break
		}
		require.True(t, time.Now().Before(deadline), "observer update must reach its live account-lock wait")
		time.Sleep(20 * time.Millisecond)
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM account_groups WHERE account_id=$1`, accountID)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	select {
	case updateErr := <-finished:
		require.ErrorIs(t, updateErr, service.ErrObserverScope, "recheck membership after the blocking native removal")
	case <-time.After(5 * time.Second):
		t.Fatal("observer plan update did not release after membership removal")
	}
	unchanged, err = plans.GetByID(ctx, plan.ID)
	require.NoError(t, err)
	require.Equal(t, 30, unchanged.MaxResults, "revocation rolls back the blocked update")
	// Product membership is not the inventory of saved detection plans.
	_, err = db.ExecContext(ctx, `DELETE FROM account_groups WHERE account_id=$1`, accountID)
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET next_run_at=$2 WHERE id=$1`, plan.ID, now.Add(-time.Minute))
	require.NoError(t, err)
	due, err := plans.ListDue(ctx, now)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, plan.ID, due[0].ID, "removal must not silently delete or hide the account's detection plan")
	claimed, err := plans.ClaimPelican(ctx, due[0], now, now.Add(time.Minute), now.Add(5*time.Minute))
	require.NoError(t, err)
	require.True(t, claimed, "an account outside product groups can still be claimed for its retest")
	require.NoError(t, plans.FinishPelican(ctx, plan.ID, now.Add(time.Minute), now))
	var enabled bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT schedulable FROM accounts WHERE id=$1`, accountID).Scan(&enabled))
	require.True(t, enabled, "diagnostic reads must preserve manual account state")
}

// The same group both sells the model and supplies its judge. A retained
// account rule, not membership in that product, authorizes the next round.
func TestQualityJudgeDependencySharedProductRetestsPostgres(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	var answers, grades, answerStatus, gradeStatus atomic.Int32
	var mismatch atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var status int32
		var text string
		switch r.URL.Path {
		case "/answer/v1/responses":
			answers.Add(1)
			status, text = answerStatus.Load(), "21"
			if mismatch.Load() {
				text = "29"
			}
		case "/grade/v1/responses":
			grades.Add(1)
			status, text = gradeStatus.Load(), `{"verdict":"correct","reason":"equal"}`
			if mismatch.Load() {
				text = `{"verdict":"incorrect","reason":"different"}`
			}
		default:
			t.Errorf("unexpected local endpoint %s", r.URL.Path)
			http.Error(w, "unknown endpoint", http.StatusBadRequest)
			return
		}
		if status != 0 {
			message := "service unavailable"
			if status == http.StatusPaymentRequired {
				message = "insufficient balance"
			}
			http.Error(w, message, int(status))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":2}}}\n\n", text)
	}))
	t.Cleanup(server.Close)
	cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
	cfg.Runtime.Role = config.RuntimeRoleGateway // drive only the original single-plan worker
	accounts, groups := repository.NewAccountRepository(client, db, nil), repository.NewGroupRepository(client, db)
	plans, results := repository.NewScheduledTestPlanRepository(db), repository.NewScheduledTestResultRepository(db)
	budget := repository.NewMonitoringProbeBudgetRepository(db)
	settings := service.DefaultMonitoringProbeBudgetSettings()
	settings.Enabled, settings.RequestsPerDay, settings.RequestsPerMinute, settings.RecoveryReservePercent = true, 10000, 1000, 0
	settings.KeyRequestsPerMinute, settings.SiteRequestsPerMinute = 1000, 1000
	_, err := budget.SaveSettings(ctx, settings)
	require.NoError(t, err)
	newWorker := func() (*service.ScheduledTestService, *service.ScheduledTestRunnerService) {
		tester := service.NewAccountTestService(accounts, nil, nil, nil, nil, repository.NewHTTPUpstream(cfg), cfg, nil)
		tester.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(budget))
		scheduled := service.ProvideScheduledTestService(plans, results, nil, tester)
		slots := service.NewConcurrencyService(nil)
		judge := service.NewQualityJudgeService(accounts, groups, slots, tester, nil, budget)
		runner := service.ProvideScheduledTestRunnerService(plans, scheduled, tester, nil, cfg, judge, nil, nil, &service.ChannelMonitorV2Service{}, slots, nil)
		t.Cleanup(runner.Stop)
		return scheduled, runner
	}
	scheduled, runner := newWorker()
	var group int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('Shared product','openai','active') RETURNING id`).Scan(&group))
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	add := func(kind string) int64 {
		t.Helper()
		var id int64
		model := kind + "-model"
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status,schedulable,concurrency,credentials)
 VALUES($1,'openai','apikey','active',true,0,jsonb_build_object('api_key','local-shared-test','base_url',$2::text,'model_mapping',jsonb_build_object($3::text,$3::text))) RETURNING id`, kind, server.URL+"/"+kind+"/v1", model).Scan(&id))
		exec(`INSERT INTO account_groups(account_id,group_id,priority,allowed_models) VALUES($1,$2,7,jsonb_build_array($3::text))`, id, group, model)
		return id
	}
	var rules []*service.ScheduledTestPlan
	for range 17 {
		policy := &service.QualityPolicy{Action: "remove_groups", RemoveGroupIDs: []int64{group}, AutoRestore: true, ExpectedAnswer: "21", EvidenceValidForSeconds: 300,
			Judge: &service.QualityJudgeConfig{GroupID: group, ModelID: "grade-model", Prompt: "Compare values"}}
		rule, err := scheduled.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: add("answer"), ModelID: "answer-model", CronExpression: "*/30 * * * *", Enabled: true, MaxResults: 30,
			PelicanConfig: &service.PelicanTestConfig{ParallelCount: 1, QuestionKind: "candy", ReasoningEffort: "medium", Prompt: "Return one number", Quality: policy}})
		require.NoError(t, err)
		rules = append(rules, rule)
	}
	due := func(rule *service.ScheduledTestPlan) *service.ScheduledTestPlan {
		t.Helper()
		exec(`UPDATE scheduled_test_plans SET next_run_at=$1 WHERE id=$2`, time.Now().Add(-time.Minute), rule.ID)
		list, err := plans.ListDue(ctx, time.Now())
		require.NoError(t, err)
		for _, item := range list {
			if item.ID == rule.ID {
				return item
			}
		}
		t.Fatal("missing due account plan")
		return nil
	}
	run := func(rule *service.ScheduledTestPlan, action string, member bool) *service.ScheduledTestResult {
		t.Helper()
		p := due(rule)
		require.True(t, runner.RunQuotaScheduledPlanForTesting(ctx, p))
		history, err := scheduled.ListResults(ctx, p.ID, 1)
		require.NoError(t, err)
		require.Len(t, history, 1)
		row := history[0]
		require.Equal(t, action, row.QualityAction, "result %s: %s", row.Status, row.ErrorMessage)
		require.NotNil(t, row.PelicanConfig)
		require.NotNil(t, row.PelicanConfig.QualityMeasurement)
		m := row.PelicanConfig.QualityMeasurement
		require.Equal(t, "unknown", m.Dimensions["model_identity"].Status)
		if action == "inconclusive" {
			require.Nil(t, m.ValidUntil)
			require.Equal(t, "unknown", m.Dimensions["answer_correctness"].Status)
		} else {
			require.NotNil(t, m.ValidUntil)
			require.Equal(t, 5*time.Minute, m.ValidUntil.Sub(m.ObservedAt))
		}
		var present bool
		require.NoError(t, db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_groups WHERE account_id=$1 AND group_id=$2)`, p.AccountID, group).Scan(&present))
		require.Equal(t, member, present)
		return row
	}
	for _, rule := range rules {
		row := run(rule, "inconclusive", true)
		require.NotNil(t, row.QualityJudgment)
		d := row.QualityJudgment.Dependency
		require.NotNil(t, d)
		require.Equal(t, "no_candidates", d.Reason)
		require.True(t, d.RuleRemovesGradingGroup && d.SelfGradingExcluded)
		require.Zero(t, d.RequestCalls)
	}
	require.EqualValues(t, 17, answers.Load())
	require.Zero(t, grades.Load())
	grader := add("grade")
	for i, status := range []int{http.StatusPaymentRequired, http.StatusServiceUnavailable} {
		answerStatus.Store(int32(status))
		before := answers.Load()
		row := run(rules[i], "inconclusive", true)
		// A payment rejection is final. The native 503 policy allows two
		// retries, each a separate physical request, still only one result.
		require.Equal(t, []int32{1, 3}[i], answers.Load()-before)
		require.Zero(t, grades.Load())
		require.Equal(t, status, row.PelicanConfig.QualityHTTPStatus)
		require.Empty(t, row.ResponseText)
		require.Nil(t, row.QualityJudgment)
	}
	answerStatus.Store(0)
	gradeStatus.Store(http.StatusServiceUnavailable)
	row := run(rules[2], "inconclusive", true)
	require.NotNil(t, row.QualityJudgment)
	require.NotNil(t, row.QualityJudgment.Dependency)
	require.Equal(t, "judge_request_failed", row.QualityJudgment.Dependency.Reason)
	gradeStatus.Store(0)
	mismatch.Store(true)
	rule := rules[3]
	row = run(rule, "groups_removed", false)
	require.NotNil(t, row.QualityJudgment)
	require.Equal(t, "incorrect", row.QualityJudgment.Verdict)
	require.Equal(t, grader, row.QualityJudgment.AccountID)
	mismatch.Store(false)
	exec(`UPDATE accounts SET schedulable=false WHERE id=$1`, grader)
	row = run(rule, "inconclusive", false)
	require.NotNil(t, row.QualityJudgment)
	require.NotNil(t, row.QualityJudgment.Dependency)
	require.Equal(t, "no_candidates", row.QualityJudgment.Dependency.Reason)
	exec(`UPDATE accounts SET schedulable=true WHERE id=$1`, grader)
	run(rule, "restored", true)
	var priority int
	var models string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT priority,allowed_models::text FROM account_groups WHERE account_id=$1 AND group_id=$2`, rule.AccountID, group).Scan(&priority, &models))
	require.Equal(t, 7, priority)
	require.JSONEq(t, `["answer-model"]`, models)
	mismatch.Store(true)
	run(rule, "groups_removed", false)
	mismatch.Store(false)
	exec(`INSERT INTO account_groups(account_id,group_id,priority) VALUES($1,$2,99)`, rule.AccountID, group)
	row = run(rule, "restore_conflict", true)
	require.NotNil(t, row.PelicanConfig.QualityRestoreDiagnostic)
	require.Equal(t, "membership_already_present", row.PelicanConfig.QualityRestoreDiagnostic.Reason)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT priority FROM account_groups WHERE account_id=$1 AND group_id=$2`, rule.AccountID, group).Scan(&priority))
	require.Equal(t, 99, priority)
	// The operator sees rounds, not retries. Verify the public history shape
	// without requiring a second detail request to classify each failure.
	readPage := func() service.QualityHistoryPage {
		t.Helper()
		router := gin.New()
		router.GET("/api/v1/admin/account-quality-results", admin.NewScheduledTestHandler(scheduled).ListQualityHistory)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/admin/account-quality-results", nil))
		require.Equal(t, http.StatusOK, w.Code)
		var page service.QualityHistoryPage
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
		return page
	}
	page := readPage()
	require.Len(t, page.Items, 25)
	reasons := make(map[string]int)
	for _, op := range page.Items {
		require.True(t, op.RoundComplete)
		require.Equal(t, []int64{op.ID}, op.ResultIDs)
		require.Equal(t, 1, op.TotalCount)
		require.Zero(t, op.SkippedCount)
		require.Empty(t, op.ResponseText)
		require.NotNil(t, op.PelicanConfig)
		require.NotNil(t, op.PelicanConfig.Quality)
		require.Equal(t, "candy", op.PelicanConfig.QuestionKind)
		if op.QualityAction == "inconclusive" {
			require.Zero(t, op.PassedCount)
			require.Equal(t, "failed", op.Status)
		}
		if op.QualityJudgment == nil {
			require.Equal(t, "inconclusive", op.QualityAction)
			reasons[fmt.Sprintf("http_%d", op.PelicanConfig.QualityHTTPStatus)]++
		} else if op.QualityAction == "inconclusive" {
			require.Zero(t, op.PelicanConfig.QualityHTTPStatus)
			require.Equal(t, "judge_inconclusive", op.ErrorMessage)
			require.Equal(t, "llm", op.QualityJudgment.Kind)
			require.Equal(t, "unknown", op.QualityJudgment.Verdict)
			d := op.QualityJudgment.Dependency
			require.NotNil(t, d)
			require.Equal(t, "blocked", d.Status)
			if d.Reason == "no_candidates" {
				require.Equal(t, "judge_no_available_account", op.QualityJudgment.Reason)
			} else {
				require.Equal(t, "judge_request_failed", op.QualityJudgment.Reason)
				require.Equal(t, 1, d.FailedCalls)
			}
			reasons[d.Reason]++
		} else {
			reasons[op.QualityAction]++
		}
	}
	require.Equal(t, map[string]int{"http_402": 1, "http_503": 1, "no_candidates": 18, "judge_request_failed": 1, "groups_removed": 2, "restored": 1, "restore_conflict": 1}, reasons)
	paused, retired := due(rules[4]), due(rules[5])
	pause := *paused
	pause.Enabled = false
	_, err = scheduled.UpdatePlan(ctx, &pause)
	require.NoError(t, err)
	exec(`UPDATE accounts SET deleted_at=clock_timestamp() WHERE id=$1`, retired.AccountID)
	require.False(t, runner.RunQuotaScheduledPlanForTesting(ctx, paused))
	require.False(t, runner.RunQuotaScheduledPlanForTesting(ctx, retired))
	require.EqualValues(t, 27, answers.Load())
	require.EqualValues(t, 5, grades.Load())
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, answers.Load()+grades.Load(), summary.DayUsed)
	require.Zero(t, summary.ActiveRequests)
	require.Zero(t, summary.UsagePending)
	require.EqualValues(t, 5, summary.UsageUnknown, "one 402, three answer 503s and one grading 503 lack usage")
	require.EqualValues(t, 27, summary.UsageReported)
	require.EqualValues(t, 135, summary.DayTokens)
	var downstream int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&downstream))
	require.Zero(t, downstream)
	t.Logf("17 shared grading rules: rounds=%d answers=%d grades=%d budget=%d unknown=%d tokens=%d active=%d downstream=%d", len(page.Items), answers.Load(), grades.Load(), summary.DayUsed, summary.UsageUnknown, summary.DayTokens, summary.ActiveRequests, downstream)

	// The last five tokens pay for the answer, not a second grading call.
	// Recreate the worker against the same database before the next claim.
	rule = rules[6]
	passed := run(rule, "passed", true)
	settings = summary.Settings
	settings.TokensPerDay = summary.DayTokens + 10 + 5
	settings, err = budget.SaveSettings(ctx, settings)
	require.NoError(t, err)
	checkUsage := func(extraAnswers, extraGrades int32) {
		t.Helper()
		current, err := budget.Summary(ctx)
		require.NoError(t, err)
		require.EqualValues(t, 27+extraAnswers, answers.Load())
		require.EqualValues(t, 5+extraGrades, grades.Load())
		calls := int64(extraAnswers + extraGrades)
		require.Equal(t, summary.DayUsed+calls, current.DayUsed)
		require.Equal(t, summary.DayTokens+5*calls, current.DayTokens)
		require.Equal(t, summary.UsageReported+calls, current.UsageReported)
		require.Equal(t, summary.UsageUnknown, current.UsageUnknown)
		require.Zero(t, current.ActiveRequests)
		require.Zero(t, current.UsagePending)
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&downstream))
		require.Zero(t, downstream)
		t.Logf("shared daily limit: answers=%d grades=%d budget=%d tokens=%d unknown=%d active=%d pending=%d downstream=%d", answers.Load(), grades.Load(), current.DayUsed, current.DayTokens, current.UsageUnknown, current.ActiveRequests, current.UsagePending, downstream)
	}
	grading := run(rule, "inconclusive", true)
	require.Equal(t, "21", grading.ResponseText)
	checkUsage(2, 1)
	runner.Stop()
	budget = repository.NewMonitoringProbeBudgetRepository(db)
	scheduled, runner = newWorker()
	answer := run(rule, "inconclusive", true)
	require.Empty(t, answer.ResponseText)
	checkUsage(2, 1)
	page = readPage()
	require.Len(t, page.Items, 27) // one deleted account's earlier round is hidden
	for idx, sample := range []*service.ScheduledTestResult{answer, grading} {
		op := page.Items[idx]
		require.Equal(t, []int64{sample.ID}, op.ResultIDs)
		require.True(t, op.RoundComplete)
		require.Equal(t, 1, op.TotalCount)
		require.Zero(t, op.PassedCount)
		require.Zero(t, op.SkippedCount)
		require.Empty(t, op.ResponseText)
		require.Equal(t, "inconclusive", op.QualityAction)
		require.Equal(t, "failed", op.Status)
		require.Equal(t, sample.QualityJudgment, op.QualityJudgment)
		j := op.QualityJudgment
		require.NotNil(t, j)
		require.Equal(t, "unknown", j.Verdict)
		require.NotNil(t, j.BudgetDeferral)
		require.Equal(t, "token_limit", j.BudgetDeferral.Reason)
		require.Equal(t, "global_day", j.BudgetDeferral.Scope)
		require.True(t, j.BudgetDeferral.RetryAt.Equal(summary.ObservedAt.UTC().Truncate(24*time.Hour).Add(24*time.Hour)))
		if sample == answer {
			require.Empty(t, j.Kind)
			require.Nil(t, j.Dependency)
			require.Equal(t, "answer_budget_deferred", op.ErrorMessage)
			require.Equal(t, op.ErrorMessage, j.Reason)
		} else {
			require.Equal(t, "llm", j.Kind)
			require.Equal(t, "judge_inconclusive", op.ErrorMessage)
			require.Equal(t, "judge_budget_deferred", j.Reason)
			require.NotNil(t, j.Dependency)
			require.Equal(t, "blocked", j.Dependency.Status)
			require.Equal(t, j.Reason, j.Dependency.Reason)
			require.Equal(t, 1, j.Dependency.BudgetDeferredCalls)
			require.Equal(t, 1, j.Dependency.RequestCalls)
			require.Zero(t, j.Dependency.FailedCalls)
		}
	}
	original, err := scheduled.GetResult(ctx, rule.ID, passed.ID)
	require.NoError(t, err)
	require.NotNil(t, original.PelicanConfig.QualityMeasurement)
	require.Equal(t, passed.PelicanConfig.QualityMeasurement.ValidUntil, original.PelicanConfig.QualityMeasurement.ValidUntil)
	settings.TokensPerDay = summary.Settings.TokensPerDay
	_, err = budget.SaveSettings(ctx, settings)
	require.NoError(t, err)
	recovered := run(rule, "passed", true)
	require.Equal(t, "success", recovered.Status)
	require.Greater(t, recovered.ID, answer.ID)
	checkUsage(3, 2)
}
