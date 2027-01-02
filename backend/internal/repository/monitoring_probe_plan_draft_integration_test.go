//go:build integration

package repository_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/server/routes"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Use registered routes and isolated sessions for preview, apply and pool reads.
// Login and setup share the caller's deadline with the workbench requests.
func workbenchRoleSessions(ctx context.Context, t *testing.T, db *sql.DB, client *dbent.Client) (func(*handler.AdminHandlers) *gin.Engine, map[string]string) {
	t.Helper()
	cfg := &config.Config{JWT: config.JWTConfig{Secret: rand.Text(), ExpireHour: 1, RefreshTokenExpireDays: 1}}
	users := repository.NewUserRepository(client, db)
	userService := service.NewUserService(users, nil, nil, nil)
	settings := service.NewSettingService(repository.NewSettingRepository(client), cfg)
	clients, _ := repository.SharedConcurrencyRedisClients(t, 1)
	auth := service.NewAuthService(client, users, nil, repository.NewRefreshTokenCache(clients[0]), cfg, settings, nil, nil, nil, nil, nil, nil, nil)
	login := handler.NewAuthHandler(cfg, auth, userService, settings, nil, nil, nil, nil)
	audit := middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() })
	adminAuth := middleware.NewAdminAuthMiddleware(auth, userService, settings, nil)
	newAdminRouter := func(h *handler.AdminHandlers) *gin.Engine {
		h.Compliance = admin.NewComplianceHandler(settings)
		router := gin.New()
		routes.RegisterAdminRoutes(router.Group("/api/v1"), &handler.Handlers{Admin: h}, adminAuth, audit, nil, settings, nil)
		return router
	}
	router := newAdminRouter(&handler.AdminHandlers{Account: &admin.AccountHandler{}})
	routes.RegisterAuthRoutes(router.Group("/api/v1"), &handler.Handlers{Auth: login}, middleware.NewJWTAuthMiddleware(auth, userService, settings, nil), audit, clients[0], settings, nil)
	tokens := map[string]string{}
	call := func(method, path, role string, payload any, status int) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		if payload != nil {
			require.NoError(t, json.NewEncoder(&body).Encode(payload))
		}
		req := httptest.NewRequestWithContext(ctx, method, "/api/v1/"+path, &body)
		req.Header.Set("Content-Type", "application/json")
		if role != "" {
			req.Header.Set("Authorization", "Bearer "+tokens[role])
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, status, w.Code, "%s %s %s", role, method, path)
		return w
	}
	for _, role := range []string{service.RoleAdmin, service.RoleUser, service.RoleObserver} {
		email, password := "monitor-"+role+"@test.invalid", rand.Text()
		hash, err := auth.HashPassword(password)
		require.NoError(t, err)
		var id int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role) VALUES($1,$2,$3) RETURNING id`, email, hash, role).Scan(&id))
		w := call(http.MethodPost, "auth/login", "", handler.LoginRequest{Email: email, Password: password}, http.StatusOK)
		var response struct {
			Data handler.AuthResponse `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		require.NotNil(t, response.Data.User)
		require.Equal(t, id, response.Data.User.ID)
		require.Equal(t, role, response.Data.User.Role)
		require.NotEmpty(t, response.Data.AccessToken)
		require.NotEmpty(t, response.Data.RefreshToken, "unexpected access-only fallback")
		tokens[role] = response.Data.AccessToken
		me := call(http.MethodGet, "auth/me", role, nil, http.StatusOK)
		var profile struct {
			Data struct {
				ID   int64  `json:"id"`
				Role string `json:"role"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(me.Body.Bytes(), &profile))
		require.Equal(t, id, profile.Data.ID)
		require.Equal(t, role, profile.Data.Role)
	}
	// The disposable admin must pass the same first-use check as the browser.
	locked := call(http.MethodGet, "admin/accounts/upstream-pools", service.RoleAdmin, nil, http.StatusLocked)
	require.Contains(t, locked.Body.String(), "ADMIN_COMPLIANCE_ACK_REQUIRED")
	call(http.MethodPost, "admin/compliance/accept", service.RoleAdmin, admin.AcceptAdminComplianceRequest{Language: "zh", Phrase: service.AdminComplianceAckPhraseZH}, http.StatusOK)
	return newAdminRouter, tokens
}

func TestMonitoringProbePlanDraftHTTPPostgres(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	var account int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials,extra) VALUES('Draft budget account','openai','apikey','{"api_key":"private-draft-key"}','{}') RETURNING id`).Scan(&account))
	budget := repository.NewMonitoringProbeBudgetRepository(db)
	policy := service.DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RequestsPerDay, policy.RecoveryReservePercent = true, 100, 0
	policy, err := budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	probe := service.NewUpstreamBillingProbeService(nil, nil, nil)
	probe.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(budget))
	h := &admin.AccountHandler{}
	h.SetUpstreamBillingProbeService(probe)
	newRouter, tokens := workbenchRoleSessions(ctx, t, db, client)
	router := newRouter(&handler.AdminHandlers{Account: h})
	run := func(role, body string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/upstream-billing-probe/budget/preview", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if tokens[role] != "" {
			req.Header.Set("Authorization", "Bearer "+tokens[role])
		}
		router.ServeHTTP(w, req)
		for _, secret := range []string{"private-draft-key", "private-draft-grading", "Draft grader peer", `"password_hash":`, `"credentials":`, "pq:"} {
			require.NotContains(t, w.Body.String(), secret)
		}
		return w
	}
	raw, err := json.Marshal(policy)
	require.NoError(t, err)
	var command map[string]any
	require.NoError(t, json.Unmarshal(raw, &command))
	draft := map[string]any{"plan_id": 0, "account_id": account, "model_id": "model-a", "cron_expression": "0 * * * *", "enabled": true, "auto_recover": false, "max_results": 50}
	command["plan_draft"] = draft
	raw, err = json.Marshal(command)
	require.NoError(t, err)
	require.Equal(t, 401, run("", string(raw)).Code)
	require.Equal(t, 403, run("user", string(raw)).Code)
	require.Equal(t, 403, run("observer", string(raw)).Code)
	w := run("admin", string(raw))
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	var envelope struct {
		Data struct {
			Minimum int64           `json:"minimum_total_requests_per_day"`
			Change  json.RawMessage `json:"plan_change"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
	require.NotEmpty(t, envelope.Data.Change, "a draft must be evaluated, not silently ignored as a settings-only preview")
	require.EqualValues(t, 24, envelope.Data.Minimum)
	var plans int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM scheduled_test_plans`).Scan(&plans))
	require.Zero(t, plans, "preview must never create the proposed plan")
	read := func() *service.MonitoringProbeCoverage {
		t.Helper()
		body, err := json.Marshal(command)
		require.NoError(t, err)
		w := run("admin", string(body))
		require.Equal(t, 200, w.Code, w.Body.String())
		var out struct {
			Data service.MonitoringProbeCoverage `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return &out.Data
	}
	// Attach the tested account before freezing its row: the membership
	// trigger increments the account revision on insert.
	var empty, grading, peer int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('Empty grader','openai','active') RETURNING id`).Scan(&empty))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('Draft grader','openai','active') RETURNING id`).Scan(&grading))
	_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES ($1,$2)`, account, grading)
	require.NoError(t, err)
	// The same read-only preview must distinguish affordable calls from a
	// shorter evidence lifetime, without scheduling or saving extra probes.
	var originalAccount string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, account).Scan(&originalAccount))
	// Ordinary judging excludes the account being checked. Warnings must not
	// discount calls, promise availability, or change the tested account.
	judge := &service.QualityJudgeConfig{GroupID: empty, ModelID: "grader-a", Prompt: "private-draft-grading"}
	draft["pelican_config"] = &service.PelicanTestConfig{QuestionKind: "candy", Prompt: "Answer one", ReasoningEffort: "low", ParallelCount: 1,
		Quality: &service.QualityPolicy{Action: service.QualityActionObserveOnly, ExpectedAnswer: "1", Judge: judge}}
	checkJudge := func(warning string) {
		t.Helper()
		out := read()
		require.Equal(t, warning, out.PlanChange.JudgeWarning)
		require.EqualValues(t, 48, out.MinimumTotalRequestsPerDay)
		require.EqualValues(t, 24, out.MinimumJudgeRequests)
		require.True(t, out.CanSave)
	}
	checkJudge("no_other_account")
	judge.Kind, judge.GroupID = "llm", grading
	checkJudge("no_other_account")
	draft["enabled"] = false
	require.Empty(t, read().PlanChange.JudgeWarning)
	draft["enabled"] = true
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,schedulable) VALUES('Draft grader peer','openai','apikey',false) RETURNING id`).Scan(&peer))
	_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES ($1,$2)`, peer, grading)
	require.NoError(t, err)
	checkJudge("") // a paused peer is a member, not proof of a working grader
	_, err = db.ExecContext(ctx, `UPDATE groups SET model_allowlist='{"enabled":true,"models":["judge-*"]}' WHERE id=$1`, grading)
	require.NoError(t, err)
	checkJudge("judge_model_not_allowed")
	judge.ModelID = "judge-a"
	checkJudge("")
	_, err = db.ExecContext(ctx, `UPDATE groups SET status='inactive' WHERE id=$1`, grading)
	require.NoError(t, err)
	checkJudge("judge_group_unavailable")
	judge.GroupID = grading + 1000
	checkJudge("judge_group_unavailable")
	judge.Kind, judge.GroupID, judge.ModelID = "jev", 0, ""
	checkJudge("")
	draft["cron_expression"] = "*/30 * * * *"
	cache := &service.PelicanTestConfig{QuestionKind: service.UpstreamCacheQuestionKind, ParallelCount: 1, CacheProbeEvidenceValidForSeconds: 300,
		CacheProbe: &service.UpstreamCacheProbeInput{Model: "model-a", PrefixBlocks: 16, IntervalsMS: []int{0}, TimeoutSeconds: 10}}
	draft["pelican_config"] = cache
	preview := read()
	require.True(t, preview.CanSave)
	require.EqualValues(t, 96, preview.MinimumTotalRequestsPerDay)
	gap := preview.PlanChange.EvidenceCadence
	require.Equal(t, "gap", gap.Status)
	require.EqualValues(t, 1500, *gap.MaxGapSeconds-int64(gap.ValidForSeconds))
	require.Zero(t, preview.PlanChange.MatchingSchedules)
	cache.CacheProbe.IntervalsMS = []int{0, 0}
	preview = read()
	require.False(t, preview.CanSave)
	require.Contains(t, preview.BlockingReasons, "day_capacity")
	require.EqualValues(t, 144, preview.MinimumTotalRequestsPerDay)
	require.Equal(t, "gap", preview.PlanChange.EvidenceCadence.Status)
	tool := &service.PelicanTestConfig{QuestionKind: "tool_call", ReasoningEffort: "low", ParallelCount: 1, ToolCallTokenBudget: 1024}
	draft["pelican_config"] = tool
	for _, tc := range []struct {
		ttl    int
		status string
	}{{60, "gap"}, {1800, "no_headroom"}, {1801, "within_window"}, {0, "not_declared"}} {
		tool.ToolCallEvidenceValidForSeconds = tc.ttl
		v := read()
		require.True(t, v.CanSave, "cadence advice must not change existing budget admission")
		require.EqualValues(t, 96, v.MinimumTotalRequestsPerDay, "two physical calls per tool sample remain counted")
		c := v.PlanChange.EvidenceCadence
		require.NotNil(t, c)
		require.Equal(t, tc.status, c.Status)
		require.Equal(t, tc.ttl, c.ValidForSeconds)
		require.Equal(t, v.ObservedAt, c.WindowStart)
		require.Equal(t, v.ObservedAt.Add(24*time.Hour), c.WindowEnd)
		if tc.ttl != 0 {
			require.EqualValues(t, 1800, *c.MaxGapSeconds)
			require.Equal(t, "*/30 * * * *", c.CronExpression)
			require.True(t, c.NextRunAt.After(v.ObservedAt))
		}
	}
	draft["pelican_config"] = &service.PelicanTestConfig{QuestionKind: "candy", Prompt: "Answer one", ReasoningEffort: "low", ParallelCount: 1,
		Quality:      &service.QualityPolicy{Action: service.QualityActionObserveOnly, ExpectedAnswer: "1", EvidenceValidForSeconds: 600},
		Availability: &service.AvailabilityPolicy{ValidForSeconds: 30}}
	v := read()
	require.Equal(t, "gap", v.PlanChange.EvidenceCadence.Status)
	require.Equal(t, 30, v.PlanChange.EvidenceCadence.ValidForSeconds)
	require.EqualValues(t, 48, v.MinimumTotalRequestsPerDay)
	draft["enabled"] = false
	v = read()
	require.Equal(t, "disabled", v.PlanChange.EvidenceCadence.Status)
	require.Nil(t, v.PlanChange.EvidenceCadence.NextRunAt)
	require.Nil(t, v.PlanChange.EvidenceCadence.MaxGapSeconds)
	require.Zero(t, v.MinimumTotalRequestsPerDay)
	var unchangedAccount string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, account).Scan(&unchangedAccount))
	require.Equal(t, originalAccount, unchangedAccount)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM scheduled_test_plans`).Scan(&plans))
	require.Zero(t, plans)
	native := service.NewScheduledTestService(repository.NewScheduledTestPlanRepository(db), nil)
	stored, err := native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "model-a", CronExpression: "*/30 * * * *", MaxResults: 50,
		PelicanConfig: &service.PelicanTestConfig{QuestionKind: "tool_call", ReasoningEffort: "low", ParallelCount: 1, ToolCallEvidenceValidForSeconds: 1801}})
	require.NoError(t, err)
	independent := service.NewScheduledTestService(repository.NewScheduledTestPlanRepository(db), nil)
	stored, err = independent.GetPlan(ctx, stored.ID)
	require.NoError(t, err)
	require.False(t, stored.Enabled)
	require.Equal(t, 1801, stored.PelicanConfig.ToolCallEvidenceValidForSeconds)
	draft["plan_id"], draft["pelican_config"] = stored.ID, stored.PelicanConfig
	v = read()
	require.Equal(t, "disabled", v.PlanChange.EvidenceCadence.Status)
	draft["enabled"] = true
	v = read()
	require.Equal(t, "within_window", v.PlanChange.EvidenceCadence.Status, "editing a saved plan uses its independently read lifetime")
	require.NoError(t, native.DeletePlan(ctx, stored.ID))
	delete(draft, "pelican_config")
	draft["plan_id"], draft["enabled"], draft["cron_expression"] = 0, true, "0 * * * *"
	saved, err := native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "model-a", CronExpression: "0 * * * *", Enabled: true, MaxResults: 50})
	require.NoError(t, err)
	draft["plan_id"] = saved.ID
	out := read()
	require.EqualValues(t, 24, out.PlanChange.CurrentMinimumRequestsPerDay)
	require.Zero(t, out.PlanChange.DeltaMinimumRequestsPerDay, "replacement must not double-count the saved plan")
	require.Zero(t, out.PlanChange.MatchingSchedules, "editing a plan must not flag itself")
	draft["plan_id"] = 0
	repeated := read()
	require.Equal(t, 1, repeated.PlanChange.MatchingSchedules)
	require.EqualValues(t, 48, repeated.MinimumTotalRequestsPerDay, "a matching plan still counts")
	draft["enabled"] = false
	require.Zero(t, read().PlanChange.MatchingSchedules)
	draft["enabled"], draft["plan_id"] = true, saved.ID
	_, offset := out.ObservedAt.Zone()
	require.Zero(t, offset)
	draft["cron_expression"] = "0 */2 * * *"
	out = read()
	require.EqualValues(t, -12, out.PlanChange.DeltaMinimumRequestsPerDay)
	require.EqualValues(t, 12, out.MinimumTotalRequestsPerDay)
	draft["enabled"] = false
	out = read()
	require.EqualValues(t, -24, out.PlanChange.DeltaMinimumRequestsPerDay)
	require.Zero(t, out.MinimumTotalRequestsPerDay)
	draft["enabled"], draft["cron_expression"] = true, "* * * * *"
	out = read()
	require.False(t, out.CanSave)
	require.Contains(t, out.BlockingReasons, "day_capacity")
	require.EqualValues(t, 1416, out.PlanChange.DeltaMinimumRequestsPerDay)
	saved.CronExpression = "* * * * *"
	_, err = native.UpdatePlan(ctx, saved)
	require.ErrorContains(t, err, "day_capacity", "actual save must independently reject the same over-budget proposal")
	reloaded, err := native.GetPlan(ctx, saved.ID)
	require.NoError(t, err)
	require.Equal(t, "0 * * * *", reloaded.CronExpression, "failed save must roll back")
	// Recompute after another plan is saved; a preview is never a reservation.
	_, err = native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "other", CronExpression: "0 */3 * * *", Enabled: true, MaxResults: 50})
	require.NoError(t, err)
	draft["cron_expression"] = "0 * * * *"
	out = read()
	require.EqualValues(t, 32, out.PlanChange.CurrentMinimumRequestsPerDay)
	require.Zero(t, out.PlanChange.DeltaMinimumRequestsPerDay)
	// Enabling a saved paused plan adds demand, rather than losing its identity.
	saved.Enabled = false
	_, err = native.UpdatePlan(ctx, saved)
	require.NoError(t, err)
	out = read()
	require.EqualValues(t, 8, out.PlanChange.CurrentMinimumRequestsPerDay)
	require.EqualValues(t, 24, out.PlanChange.DeltaMinimumRequestsPerDay)
	for name, id := range map[string]int64{"missing": 9007199254740990, "another account": account + 1000} {
		t.Run(name, func(t *testing.T) {
			original := draft["account_id"]
			draft["account_id"] = id
			defer func() { draft["account_id"] = original }()
			body, err := json.Marshal(command)
			require.NoError(t, err)
			require.Equal(t, 404, run("admin", string(body)).Code)
		})
	}
	var otherAccount int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES('Other draft account','openai','apikey') RETURNING id`).Scan(&otherAccount))
	draft["account_id"] = otherAccount
	body, err := json.Marshal(command)
	require.NoError(t, err)
	require.Equal(t, 400, run("admin", string(body)).Code, "plan identity is scoped to its saved account")
	draft["account_id"] = account
	command["revision"] = policy.Revision - 1
	body, err = json.Marshal(command)
	require.NoError(t, err)
	require.Equal(t, 409, run("admin", string(body)).Code)
	command["revision"] = policy.Revision
	for _, body := range []string{`{"plan_draft":null}`, `{"plan_draft":{}}`, strings.Repeat("x", 65537)} {
		require.Equal(t, 400, run("admin", body).Code)
	}
	// Settings-only clients remain valid and receive no manufactured delta.
	body, err = json.Marshal(policy)
	require.NoError(t, err)
	w = run("admin", string(body))
	require.Equal(t, 200, w.Code)
	require.NotContains(t, w.Body.String(), "plan_change")
	d := &service.MonitoringProbePlanDraft{PlanID: saved.ID, AccountID: account, ModelID: "model-a", CronExpression: "0 * * * *", MaxResults: 50, Enabled: true}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = budget.PreviewCoverage(canceled, policy, d)
	require.ErrorIs(t, err, context.Canceled)
	// Group-plan IDs are a separate namespace and must remain in both sides
	// of an account-plan replacement, even when the numeric IDs are equal.
	var group int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('Draft group control','openai') RETURNING id`).Scan(&group))
	_, err = db.ExecContext(ctx, `INSERT INTO pelican_group_test_plans(id,group_id,model_id,cron_expression,enabled,pelican_config,next_run_at)
 VALUES($1,$2,'group-model','0 * * * *',true,'{"parallel_count":2}',NOW())`, saved.ID, group)
	require.NoError(t, err)
	out = read()
	require.EqualValues(t, 56, out.PlanChange.CurrentMinimumRequestsPerDay)
	require.EqualValues(t, 24, out.PlanChange.DeltaMinimumRequestsPerDay)
	require.EqualValues(t, 80, out.MinimumTotalRequestsPerDay)
	// Database faults must not look like zero demand or expose SQL internals;
	// repair the same fixture and verify the unchanged draft can be retried.
	_, err = db.ExecContext(ctx, `ALTER TABLE scheduled_test_plans RENAME TO draft_fault_plans`)
	require.NoError(t, err)
	body, err = json.Marshal(command)
	require.NoError(t, err)
	w = run("admin", string(body))
	require.Equal(t, 503, w.Code)
	require.NotContains(t, w.Body.String(), "draft_fault_plans")
	require.NotContains(t, w.Body.String(), "does not exist")
	_, err = db.ExecContext(ctx, `ALTER TABLE draft_fault_plans RENAME TO scheduled_test_plans`)
	require.NoError(t, err)
	out = read()
	require.EqualValues(t, 80, out.MinimumTotalRequestsPerDay)
	persisted, err := native.GetPlan(ctx, saved.ID)
	require.NoError(t, err)
	// No preview creates usage, leases, counters, results or scheduling events.
	for _, table := range []string{"monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "scheduled_test_results", "scheduler_outbox", "usage_logs"} {
		var count int
		require.NoError(t, db.QueryRowContext(ctx, fmt.Sprintf("SELECT count(*) FROM %s", table)).Scan(&count))
		require.Zero(t, count, table)
	}
	var next time.Time
	require.NoError(t, db.QueryRowContext(ctx, `SELECT next_run_at FROM scheduled_test_plans WHERE id=$1`, saved.ID).Scan(&next))
	require.Equal(t, persisted.NextRunAt.UTC().Truncate(time.Microsecond), next.UTC())
}
