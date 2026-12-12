//go:build integration

package repository_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestMonitoringProbeCoveragePeriodicMinuteHTTPPostgres(t *testing.T) {
	for _, scope := range []string{"minute", "site", "key", "judge_site", "judge_key", "jev_site", "jev_key", "candidate_site", "candidate_key"} {
		t.Run(scope, func(t *testing.T) { testMonitoringProbeCoverageHTTP(t, scope) })
	}
}

func testMonitoringProbeCoverageHTTP(t *testing.T, scope string) {
	candidate := strings.HasPrefix(scope, "candidate_")
	jev := strings.HasPrefix(scope, "jev_")
	judge := jev || strings.HasPrefix(scope, "judge_")
	scope = strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(scope, "candidate_"), "judge_"), "jev_")
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	var account int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials) VALUES('minute-http','openai','apikey','{"api_key":"minute-http-private"}') RETURNING id`).Scan(&account))
	cfg := &service.PelicanTestConfig{QuestionKind: "pelican", Prompt: "draw fixture", ParallelCount: 2, ReasoningEffort: "medium"}
	callsPerSample := int64(1)
	if judge {
		_, err := db.ExecContext(ctx, `UPDATE accounts SET type='oauth',credentials='{}'::jsonb WHERE id=$1`, account)
		require.NoError(t, err)
		if jev {
			stored := service.ContentModerationConfig{Enabled: true, Mode: service.ContentModerationModeObserve,
				TypeSafe: &service.ContentModerationEngineConfig{BaseURL: "https://http-jev.invalid/v1", APIKeys: []string{"minute-http-private-jev"}}}
			raw, err := json.Marshal(stored)
			require.NoError(t, err)
			require.NoError(t, repository.NewSettingRepository(client).SetMultiple(ctx, map[string]string{service.SettingKeyContentModerationConfig: string(raw), service.SettingKeyRiskControlEnabled: "true"}))
			cfg.QuestionKind = "candy"
			cfg.Quality = &service.QualityPolicy{Action: service.QualityActionObserveOnly, ExpectedAnswer: "21", Judge: &service.QualityJudgeConfig{Kind: "jev", Prompt: "compare"}}
		} else {
			var group int64
			require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('HTTP graders','openai','active') RETURNING id`).Scan(&group))
			_, err = db.ExecContext(ctx, `WITH graders AS (
 INSERT INTO accounts(name,platform,type,credentials) SELECT 'http-grader-'||n,'openai','apikey','{"api_key":"minute-http-private-grader","base_url":"https://http-judge.invalid/v1"}'::jsonb
 FROM generate_series(1,2)n RETURNING id)
 INSERT INTO account_groups(account_id,group_id) SELECT id,$1 FROM graders`, group)
			require.NoError(t, err)
			cfg.QuestionKind = "candy"
			cfg.Quality = &service.QualityPolicy{Action: service.QualityActionObserveOnly, ExpectedAnswer: "21", Judge: &service.QualityJudgeConfig{GroupID: group, ModelID: "grader-model", Prompt: "compare"}}
		}
		callsPerSample = 2
	}
	native := service.NewScheduledTestService(repository.NewScheduledTestPlanRepository(db), nil)
	plan, err := native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "model-a", CronExpression: "* * * * *", Enabled: !candidate,
		MaxResults: 50, PelicanConfig: cfg})
	require.NoError(t, err)
	wantCalls := 2880 * callsPerSample
	if candidate {
		_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=credentials||'{"base_url":"https://candidate-first.invalid/v1"}'::jsonb WHERE id=$1`, account)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,credentials) VALUES('candidate-second','openai','apikey','{"api_key":"minute-http-private-second","base_url":"https://candidate-second.invalid/v1"}')`)
		require.NoError(t, err)
		var group int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('HTTP candidate capacity','openai','active') RETURNING id`).Scan(&group))
		now := time.Now()
		_, err = repository.NewPelicanGroupTestRepository(db).CreatePlan(ctx, &service.PelicanGroupTestPlan{GroupID: group,
			ModelID: "model-a", CronExpression: "* * * * *", Enabled: true, NextRunAt: &now,
			PelicanConfig: &service.PelicanTestConfig{QuestionKind: "pelican", Prompt: "draw fixture", ReasoningEffort: "medium", ParallelCount: 3}})
		require.NoError(t, err)
		wantCalls = 4320
	}
	budget := repository.NewMonitoringProbeBudgetRepository(db)
	probe := service.NewUpstreamBillingProbeService(nil, nil, nil)
	probe.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(budget))
	h := &admin.AccountHandler{}
	h.SetUpstreamBillingProbeService(probe)
	users := repository.NewUserRepository(client, db)
	auth := service.NewAuthService(client, users, nil, nil, &config.Config{JWT: config.JWTConfig{Secret: "minute-http-auth-fixture", ExpireHour: 1}}, nil, nil, nil, nil, nil, nil, nil, nil)
	tokens := map[string]string{}
	for _, role := range []string{"admin", "observer", "user"} {
		var id int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role) VALUES($1,'fixture',$2) RETURNING id`, "minute-http-"+role+"@test.invalid", role).Scan(&id))
		user, readErr := users.GetByID(ctx, id)
		require.NoError(t, readErr)
		tokens[role], err = auth.GenerateToken(ctx, user)
		require.NoError(t, err)
	}
	router := gin.New()
	protected := router.Group("/api/v1/admin")
	protected.Use(gin.HandlerFunc(middleware.NewAdminAuthMiddleware(auth, service.NewUserService(users, nil, nil, nil), nil, nil)))
	protected.Use(h.AuthorizeObserver)
	protected.GET("/accounts/upstream-billing-probe/budget", h.GetMonitoringProbeBudget)
	protected.PUT("/accounts/upstream-billing-probe/budget", h.UpdateMonitoringProbeBudget)
	protected.POST("/accounts/upstream-billing-probe/budget/preview", h.PreviewMonitoringProbeCoverage)
	request := func(role, method, suffix string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		raw, marshalErr := json.Marshal(payload)
		require.NoError(t, marshalErr)
		req := httptest.NewRequest(method, "/api/v1/admin/accounts/upstream-billing-probe/budget"+suffix, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		if token := tokens[role]; token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		for _, secret := range []string{"minute-http-private", `"credentials":`, `"password_hash":`, "pq:"} {
			require.NotContains(t, w.Body.String(), secret)
		}
		return w
	}
	policy := service.DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RequestsPerMinute, policy.RequestsPerDay, policy.RecoveryReservePercent = true, 1000, 100000, 0
	setLimit := func(limit int64) {
		switch scope {
		case "minute":
			policy.RequestsPerMinute = limit
		case "site":
			policy.SiteRequestsPerMinute = limit
		case "key":
			policy.KeyRequestsPerMinute = limit
		}
	}
	setLimit(1)
	reason := "periodic_" + scope + "_capacity"
	if candidate {
		reason = "candidate_" + scope + "_capacity"
	}
	for role, status := range map[string]int{"": 401, "user": 403, "observer": 403} {
		require.Equal(t, status, request(role, http.MethodPost, "/preview", policy).Code)
	}
	blocked := request("admin", http.MethodPost, "/preview", policy)
	require.Equal(t, http.StatusOK, blocked.Code)
	require.Equal(t, "no-store", blocked.Header().Get("Cache-Control"))
	var coverage struct {
		Data service.MonitoringProbeCoverage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(blocked.Body.Bytes(), &coverage))
	require.EqualValues(t, wantCalls, coverage.Data.MinimumTotalRequestsPerDay)
	require.EqualValues(t, 100000, coverage.Data.RegularDayCapacity)
	require.Equal(t, []string{reason}, coverage.Data.BlockingReasons)
	require.False(t, coverage.Data.CanSave)
	if candidate {
		require.NotNil(t, coverage.Data.CandidateCapacity)
		row := coverage.Data.CandidateCapacity.Sites
		if scope == "key" {
			row = coverage.Data.CandidateCapacity.SharedKeys
		}
		require.EqualValues(t, 2, row.CandidateBuckets)
		require.EqualValues(t, 1440, *row.ShortfallRequestsPerDay)
	}
	rejected := request("admin", http.MethodPut, "", policy)
	require.Equal(t, http.StatusBadRequest, rejected.Code)
	require.Contains(t, rejected.Body.String(), "MONITORING_PROBE_COVERAGE_IMPOSSIBLE")
	current, err := budget.GetSettings(ctx)
	require.NoError(t, err)
	require.Zero(t, current.Revision)
	setLimit(2)
	allowed := request("admin", http.MethodPost, "/preview", policy)
	require.Equal(t, http.StatusOK, allowed.Code)
	require.NoError(t, json.Unmarshal(allowed.Body.Bytes(), &coverage))
	require.True(t, coverage.Data.CanSave)
	require.EqualValues(t, policy.RequestsPerMinute, coverage.Data.RegularMinuteCapacity)
	require.Equal(t, http.StatusOK, request("admin", http.MethodPut, "", policy).Code)
	saved := request("admin", http.MethodGet, "", nil)
	require.Equal(t, http.StatusOK, saved.Code)
	require.Equal(t, "no-store", saved.Header().Get("Cache-Control"))
	var summary struct {
		Data service.MonitoringProbeBudgetSummary `json:"data"`
	}
	require.NoError(t, json.Unmarshal(saved.Body.Bytes(), &summary))
	require.True(t, summary.Data.Coverage.CanSave)
	require.EqualValues(t, wantCalls, summary.Data.Coverage.MinimumTotalRequestsPerDay)
	require.EqualValues(t, 1, summary.Data.Settings.Revision)
	require.Equal(t, http.StatusConflict, request("admin", http.MethodPut, "", policy).Code)
	policy = summary.Data.Settings
	setLimit(1)
	if !candidate {
		command := map[string]any{}
		raw, err := json.Marshal(policy)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &command))
		draft := &service.MonitoringProbePlanDraft{PlanID: plan.ID, AccountID: account, ModelID: "model-a", CronExpression: "* * * * *", Enabled: true, MaxResults: 50}
		if judge {
			copy := *cfg
			copy.ParallelCount = 1
			draft.PelicanConfig = &copy
		}
		command["plan_draft"] = draft
		replacement := request("admin", http.MethodPost, "/preview", command)
		require.Equal(t, http.StatusOK, replacement.Code)
		require.NoError(t, json.Unmarshal(replacement.Body.Bytes(), &coverage))
		require.True(t, coverage.Data.CanSave)
		require.EqualValues(t, 2880*callsPerSample, coverage.Data.PlanChange.CurrentMinimumRequestsPerDay)
		require.EqualValues(t, -1440*callsPerSample, coverage.Data.PlanChange.DeltaMinimumRequestsPerDay)
		require.EqualValues(t, 1440*callsPerSample, coverage.Data.MinimumTotalRequestsPerDay)
	}
	policy.Enabled = false
	require.Equal(t, http.StatusOK, request("admin", http.MethodPut, "", policy).Code, "disabling enforcement is an explicit repair")
	for _, table := range []string{"scheduled_test_results", "pelican_group_test_results", "monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "usage_logs"} {
		var count int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		require.Zero(t, count)
	}
	var count, parallel int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*),max((pelican_config->>'parallel_count')::int) FROM scheduled_test_plans`).Scan(&count, &parallel))
	require.Equal(t, 1, count)
	require.Equal(t, 2, parallel, "a replacement preview must not persist the smaller draft")
	if candidate {
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*),max((pelican_config->>'parallel_count')::int) FROM pelican_group_test_plans`).Scan(&count, &parallel))
		require.Equal(t, 1, count)
		require.Equal(t, 3, parallel, "budget previews and saves do not rewrite candidate plans")
	}
	t.Logf("D8_15_HTTP_BLOCKED %s", blocked.Body.Bytes())
	t.Logf("D8_15_HTTP_ALLOWED %s", allowed.Body.Bytes())
	t.Logf("D8_15_HTTP_SAVED %s", saved.Body.Bytes())
}

func TestMonitoringProbeCoverageStateProbeHTTPPostgresRecovery(t *testing.T) {
	db, _ := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	var account int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status)
 VALUES('state-coverage-http','openai','oauth','active') RETURNING id`).Scan(&account))
	native := service.NewScheduledTestService(repository.NewScheduledTestPlanRepository(db), nil)
	_, err := native.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "gpt-6-astra", CronExpression: "0 * * * *", Enabled: true,
		MaxResults: 20, PelicanConfig: &service.PelicanTestConfig{QuestionKind: service.OpenAICodexStateProbeQuestionKind, ReasoningEffort: "medium", ParallelCount: 1}})
	require.NoError(t, err)
	policy := service.DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RequestsPerDay, policy.RecoveryReservePercent = true, 47, 0
	request := func(method, path string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		probe := service.NewUpstreamBillingProbeService(nil, nil, nil)
		probe.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(repository.NewMonitoringProbeBudgetRepository(db)))
		h := &admin.AccountHandler{}
		h.SetUpstreamBillingProbeService(probe)
		r := gin.New()
		r.POST("/budget/preview", h.PreviewMonitoringProbeCoverage)
		r.PUT("/budget", h.UpdateMonitoringProbeBudget)
		r.GET("/budget", h.GetMonitoringProbeBudget)
		body, err := json.Marshal(payload)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		return w
	}
	preview := request(http.MethodPost, "/budget/preview", policy)
	require.Equal(t, http.StatusOK, preview.Code)
	var envelope struct {
		Data service.MonitoringProbeCoverage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(preview.Body.Bytes(), &envelope))
	require.False(t, envelope.Data.CanSave)
	require.EqualValues(t, 48, envelope.Data.MinimumTotalRequestsPerDay)
	require.EqualValues(t, 24, envelope.Data.ScheduledSamples)
	require.Zero(t, envelope.Data.MinimumJudgeRequests)
	rejected := request(http.MethodPut, "/budget", policy)
	require.Equal(t, http.StatusBadRequest, rejected.Code)
	require.Contains(t, rejected.Body.String(), "MONITORING_PROBE_COVERAGE_IMPOSSIBLE")
	stored, err := repository.NewMonitoringProbeBudgetRepository(db).GetSettings(ctx)
	require.NoError(t, err)
	require.Zero(t, stored.Revision)
	policy.RequestsPerDay = 48
	allowed := request(http.MethodPost, "/budget/preview", policy)
	require.Equal(t, http.StatusOK, allowed.Code)
	require.NoError(t, json.Unmarshal(allowed.Body.Bytes(), &envelope))
	require.True(t, envelope.Data.CanSave)
	require.EqualValues(t, 48, envelope.Data.RegularDayCapacity)
	require.Equal(t, http.StatusOK, request(http.MethodPut, "/budget", policy).Code)
	read := request(http.MethodGet, "/budget", nil)
	require.Equal(t, http.StatusOK, read.Code)
	var summary struct {
		Data service.MonitoringProbeBudgetSummary `json:"data"`
	}
	require.NoError(t, json.Unmarshal(read.Body.Bytes(), &summary))
	require.EqualValues(t, 48, summary.Data.Coverage.MinimumScheduledRequests)
	require.EqualValues(t, 1, summary.Data.Settings.Revision)
	require.True(t, summary.Data.Coverage.CanSave)
	require.Equal(t, http.StatusConflict, request(http.MethodPut, "/budget", policy).Code)
	for _, table := range []string{"scheduled_test_results", "monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "usage_logs"} {
		var count int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		require.Zero(t, count, "the configuration path does not send or bill a probe")
	}
	if path := os.Getenv("SUB2API_TEST_STATE_COVERAGE_FIXTURE"); path != "" {
		fixture, err := json.Marshal(map[string]json.RawMessage{"blocked": preview.Body.Bytes(), "allowed": allowed.Body.Bytes(), "saved": read.Body.Bytes()})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, fixture, 0600))
	}
}

func TestMonitoringProbeCoverageBillingScopesHTTPPostgresRecovery(t *testing.T) {
	db, _ := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `INSERT INTO accounts(name,platform,type,status,credentials,extra)
 SELECT 'scope-http-'||n,'openai','apikey','active',jsonb_build_object('api_key','stored-key-'||n,
 'base_url','https://scope-'||n||'.invalid/v1','header_override_enabled',true,
 'header_overrides',jsonb_build_object('api-key','scope-http-private-key')),
 '{"upstream_billing_probe_enabled":true}'::jsonb FROM generate_series(1,3) n`)
	require.NoError(t, err)
	accountSnapshot := func() string {
		t.Helper()
		var raw string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_agg(to_jsonb(a) ORDER BY id)::text FROM accounts a`).Scan(&raw))
		return raw
	}
	before := accountSnapshot()
	budget := repository.NewMonitoringProbeBudgetRepository(db)
	require.NoError(t, budget.SaveBillingProbeSettings(ctx, service.UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 5}))
	policy := service.DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.KeyRequestsPerMinute = true, 1
	request := func(method, path string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		probe := service.NewUpstreamBillingProbeService(nil, nil, nil)
		probe.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(repository.NewMonitoringProbeBudgetRepository(db)))
		h := &admin.AccountHandler{}
		h.SetUpstreamBillingProbeService(probe)
		r := gin.New()
		r.POST("/budget/preview", h.PreviewMonitoringProbeCoverage)
		r.PUT("/budget", h.UpdateMonitoringProbeBudget)
		r.GET("/budget", h.GetMonitoringProbeBudget)
		body, err := json.Marshal(payload)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		return w
	}
	preview := request(http.MethodPost, "/budget/preview", policy)
	require.Equal(t, http.StatusOK, preview.Code)
	var envelope struct {
		Data service.MonitoringProbeCoverage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(preview.Body.Bytes(), &envelope))
	require.False(t, envelope.Data.CanSave)
	require.EqualValues(t, 6, envelope.Data.BillingScopes.MaxCredentialRequestsPerSweep)
	require.EqualValues(t, 4, envelope.Data.BillingScopes.CredentialGroups, "three distinct stored keys plus the shared allowed final Api-Key header")
	require.EqualValues(t, 3, envelope.Data.BillingScopes.Sites)
	for _, private := range []string{"scope-http-private-key", "stored-key-", ".invalid", "scope-http-"} {
		require.NotContains(t, preview.Body.String(), private)
	}
	rejected := request(http.MethodPut, "/budget", policy)
	require.Equal(t, http.StatusBadRequest, rejected.Code)
	require.Contains(t, rejected.Body.String(), "MONITORING_PROBE_COVERAGE_IMPOSSIBLE")
	require.Contains(t, rejected.Body.String(), "key_capacity")
	current, err := budget.GetSettings(ctx)
	require.NoError(t, err)
	require.Zero(t, current.Revision)
	policy.KeyRequestsPerMinute = 2
	repaired := request(http.MethodPut, "/budget", policy)
	require.Equal(t, http.StatusOK, repaired.Code)
	read := request(http.MethodGet, "/budget", nil)
	require.Equal(t, http.StatusOK, read.Code)
	var summary struct {
		Data service.MonitoringProbeBudgetSummary `json:"data"`
	}
	require.NoError(t, json.Unmarshal(read.Body.Bytes(), &summary))
	require.True(t, summary.Data.Coverage.CanSave)
	require.EqualValues(t, 10, summary.Data.Coverage.BillingScopes.CredentialSweepCapacity)
	require.EqualValues(t, 1, summary.Data.Settings.Revision)
	require.Equal(t, http.StatusConflict, request(http.MethodPut, "/budget", policy).Code)
	require.Equal(t, http.StatusConflict, request(http.MethodPost, "/budget/preview", policy).Code)
	policy = summary.Data.Settings
	policy.Enabled, policy.KeyRequestsPerMinute = false, 1
	require.Equal(t, http.StatusOK, request(http.MethodPut, "/budget", policy).Code, "disabling enforcement remains a repair path")
	current, err = repository.NewMonitoringProbeBudgetRepository(db).GetSettings(ctx)
	require.NoError(t, err)
	require.False(t, current.Enabled)
	require.EqualValues(t, 2, current.Revision)
	require.Equal(t, before, accountSnapshot(), "preflight/save must preserve all account fields")
	for _, table := range []string{"monitoring_probe_budget_counters", "monitoring_probe_budget_leases", "usage_logs"} {
		var count int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		require.Zero(t, count)
	}
}

func TestMonitoringProbeCoverageActiveHTTPPostgresRecovery(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	settings := repository.NewSettingRepository(client)
	require.NoError(t, settings.SetMultiple(ctx, map[string]string{
		service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v1"}))
	budget := repository.NewMonitoringProbeBudgetRepository(db)
	policy := service.DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RecoveryReservePercent, policy.RequestsPerDay = true, 0, 1000
	policy, err := budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	monitors := repository.NewChannelMonitorRepository(client, db)
	monitor := &service.ChannelMonitor{Name: "active-coverage", Provider: service.MonitorProviderOpenAI,
		Endpoint: "https://coverage.invalid/v1", APIKey: "coverage-fixture", PrimaryModel: "model-a",
		ExtraModels: []string{"model-b"}, IntervalSeconds: 60, Enabled: true}
	err = monitors.Create(ctx, monitor)
	require.ErrorContains(t, err, "MONITORING_PROBE_COVERAGE_IMPOSSIBLE",
		"two models plus HEAD need at least 4320 calls; V1 creation must not bypass the daily budget")
	var count int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM channel_monitors`).Scan(&count))
	require.Zero(t, count, "rejected creation must roll back its row")
	monitor.Enabled = false
	require.NoError(t, monitors.Create(ctx, monitor))
	run := func(payload any) *httptest.ResponseRecorder {
		t.Helper()
		svc := service.ProvideChannelMonitorService(repository.NewChannelMonitorRepository(client, db), v1BudgetMonitorEncryptor{},
			service.NewSettingService(repository.NewSettingRepository(client), nil), nil, nil,
			repository.NewMonitoringProbeBudgetRepository(db))
		router := gin.New()
		router.PUT("/monitors/:id", admin.NewChannelMonitorHandler(svc).Update)
		body, err := json.Marshal(payload)
		require.NoError(t, err)
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/monitors/%d", monitor.ID), strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(recorder, req)
		return recorder
	}
	rejected := run(map[string]any{"enabled": true})
	require.Equal(t, http.StatusBadRequest, rejected.Code, rejected.Body.String())
	require.Contains(t, rejected.Body.String(), "MONITORING_PROBE_COVERAGE_IMPOSSIBLE")
	stored, err := monitors.GetByID(ctx, monitor.ID)
	require.NoError(t, err)
	require.False(t, stored.Enabled)
	policy.RequestsPerDay = 10000
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	repaired := run(map[string]any{"enabled": true})
	require.Equal(t, http.StatusOK, repaired.Code, repaired.Body.String())
	coverage, err := repository.NewMonitoringProbeBudgetRepository(db).PreviewCoverage(ctx, policy)
	require.NoError(t, err)
	require.EqualValues(t, 4320, coverage.MinimumTotalRequestsPerDay)
	rejected = run(map[string]any{"interval_seconds": 15})
	require.Equal(t, http.StatusBadRequest, rejected.Code, rejected.Body.String())
	stored, err = monitors.GetByID(ctx, monitor.ID)
	require.NoError(t, err)
	require.Equal(t, 60, stored.IntervalSeconds)
	require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorEnabled, "false"))
	repaired = run(map[string]any{"interval_seconds": 15})
	require.Equal(t, http.StatusOK, repaired.Code, repaired.Body.String())
	require.ErrorContains(t, settings.Set(ctx, service.SettingKeyChannelMonitorEnabled, "true"), "MONITORING_PROBE_COVERAGE_IMPOSSIBLE")
	require.ErrorContains(t, settings.SetMultiple(ctx, map[string]string{
		service.SettingKeyChannelMonitorEnabled: "true", "v1_capacity_atomic_fixture": "not-committed"}), "MONITORING_PROBE_COVERAGE_IMPOSSIBLE")
	require.ErrorContains(t, settings.Delete(ctx, service.SettingKeyChannelMonitorEnabled), "MONITORING_PROBE_COVERAGE_IMPOSSIBLE",
		"deleting the switch restores default-on and must recheck capacity")
	require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorMode, "v2"))
	require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorEnabled, "true"))
	require.ErrorContains(t, settings.Set(ctx, service.SettingKeyChannelMonitorMode, "v1"), "MONITORING_PROBE_COVERAGE_IMPOSSIBLE")
	runtime := service.NewSettingService(settings, nil).GetChannelMonitorRuntime(ctx)
	require.True(t, runtime.Enabled)
	require.Equal(t, "v2", runtime.Mode)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM settings WHERE key='v1_capacity_atomic_fixture'`).Scan(&count))
	require.Zero(t, count)
	for _, table := range []string{"channel_monitor_histories", "monitoring_probe_budget_counters", "monitoring_probe_budget_leases"} {
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		require.Zero(t, count, "capacity validation must not run probes or update observations")
	}
}

func TestMonitoringProbeCoverageCandyHTTPPostgresRecovery(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	var group int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES('candy-http','openai','active') RETURNING id`).Scan(&group))
	settings := repository.NewSettingRepository(client)
	require.NoError(t, settings.SetMultiple(ctx, map[string]string{service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v2"}))
	v2 := repository.NewChannelMonitorV2Repository(db)
	cfg, err := v2.GetConfig(ctx)
	require.NoError(t, err)
	cfg.Enabled = false
	cfg.Platforms = []service.ChannelMonitorV2PlatformConfig{{Platform: service.PlatformOpenAI, Enabled: true}}
	cfg.CandyProbes = []service.ChannelMonitorV2CandyProbe{{GroupID: group, Enabled: true, Model: "model-a", ReasoningEffort: "medium", IntervalMinutes: 1}}
	cfg, err = v2.UpdateConfig(ctx, *cfg, cfg.Version)
	require.NoError(t, err)
	budget := repository.NewMonitoringProbeBudgetRepository(db)
	policy := service.DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RequestsPerDay, policy.RecoveryReservePercent = true, 1000, 0
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	newRouter := func() *gin.Engine {
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
		})
		h := handler.NewChannelMonitorV2Handler(service.NewChannelMonitorV2Service(repository.NewChannelMonitorV2Repository(db)), nil)
		r.PUT("/config", h.UpdateConfig)
		r.GET("/config", h.GetConfig)
		m := handler.NewChannelMonitorV3Handler(nil, nil, service.NewSettingService(repository.NewSettingRepository(client), nil))
		r.PUT("/mode", m.SetMode)
		return r
	}
	request := func(method, path string, payload any) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(payload)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		newRouter().ServeHTTP(w, req)
		return w
	}
	cfg.Enabled = true
	rejected := request(http.MethodPut, "/config", cfg)
	require.Equal(t, http.StatusBadRequest, rejected.Code, rejected.Body.String())
	require.Contains(t, rejected.Body.String(), "MONITORING_PROBE_COVERAGE_IMPOSSIBLE")
	read := request(http.MethodGet, "/config", nil)
	require.Equal(t, http.StatusOK, read.Code)
	var envelope struct {
		Data service.ChannelMonitorV2Config `json:"data"`
	}
	require.NoError(t, json.Unmarshal(read.Body.Bytes(), &envelope))
	require.Equal(t, cfg.Version, envelope.Data.Version)
	require.False(t, envelope.Data.Enabled)
	require.Equal(t, cfg.CandyProbes, envelope.Data.CandyProbes)
	cfg.CandyProbes[0].IntervalMinutes = 2
	repaired := request(http.MethodPut, "/config", cfg)
	require.Equal(t, http.StatusOK, repaired.Code, repaired.Body.String())
	require.Equal(t, http.StatusConflict, request(http.MethodPut, "/config", cfg).Code, "stale versions still conflict")
	require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorMode, "v1"))
	cfg, err = repository.NewChannelMonitorV2Repository(db).GetConfig(ctx)
	require.NoError(t, err)
	cfg.CandyProbes[0].IntervalMinutes = 1
	require.Equal(t, http.StatusOK, request(http.MethodPut, "/config", cfg).Code, "inactive V2 is editable")
	rejected = request(http.MethodPut, "/mode", map[string]string{"mode": "v2"})
	require.Equal(t, http.StatusBadRequest, rejected.Code, rejected.Body.String())
	require.Contains(t, rejected.Body.String(), "MONITORING_PROBE_COVERAGE_IMPOSSIBLE")
	runtime := service.NewSettingService(repository.NewSettingRepository(client), nil).GetChannelMonitorRuntime(ctx)
	require.Equal(t, "v1", runtime.Mode)
	require.NoError(t, settings.Set(ctx, service.SettingKeyChannelMonitorEnabled, "false"))
	require.Equal(t, http.StatusOK, request(http.MethodPut, "/mode", map[string]string{"mode": "v2"}).Code)
	for _, table := range []string{"channel_monitor_v2_candy_results", "monitoring_probe_budget_counters", "monitoring_probe_budget_leases"} {
		var count int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count))
		require.Zero(t, count, "configuration and preview must not execute probes")
	}
}
