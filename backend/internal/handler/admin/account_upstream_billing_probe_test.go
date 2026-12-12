package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type handlerMonitoringBudgetRepo struct {
	service.MonitoringProbeBudgetRepository
	settings service.MonitoringProbeBudgetSettings
	plans    []service.MonitoringProbeCoveragePlan
}

type scheduledCoverageDeniedRepo struct{ reusePlanRepo }

func (r *scheduledCoverageDeniedRepo) Create(context.Context, *service.ScheduledTestPlan) (*service.ScheduledTestPlan, error) {
	return nil, (&service.MonitoringProbeCoverage{Accounts: 999991, MinimumTotalRequestsPerDay: 777773}).ValidateSave()
}
func (r *scheduledCoverageDeniedRepo) Update(ctx context.Context, plan *service.ScheduledTestPlan) (*service.ScheduledTestPlan, error) {
	return r.Create(ctx, plan)
}

func TestScheduledMonitoringCoverageErrorKeepsReasonAndScope(t *testing.T) {
	for _, observer := range []bool{false, true} {
		for _, method := range []string{http.MethodPost, http.MethodPut} {
			repo := &scheduledCoverageDeniedRepo{reusePlanRepo{plan: &service.ScheduledTestPlan{ID: 7, AccountID: 42, ModelID: "test", CronExpression: "0 * * * *"}}}
			h := NewScheduledTestHandler(service.NewScheduledTestService(repo, nil))
			router := gin.New()
			if observer {
				router.Use(func(c *gin.Context) {
					c.Request = c.Request.WithContext(service.WithObserverScope(c.Request.Context(), []int64{9}))
					c.Next()
				})
			}
			router.POST("/plans", h.Create)
			router.PUT("/plans/:id", h.Update)
			path := "/plans"
			if method == http.MethodPut {
				path += "/7"
			}
			req := httptest.NewRequest(method, path, strings.NewReader(`{"account_id":42,"model_id":"test","cron_expression":"0 * * * *","enabled":false}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusBadRequest, w.Code)
			var body struct {
				Reason  string `json:"reason"`
				Message string `json:"message"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Equal(t, "MONITORING_PROBE_COVERAGE_IMPOSSIBLE", body.Reason)
			require.Contains(t, body.Message, "999991")
			require.Contains(t, body.Message, "777773")
		}
	}
}

func (r *handlerMonitoringBudgetRepo) Summary(ctx context.Context) (*service.MonitoringProbeBudgetSummary, error) {
	coverage, err := r.PreviewCoverage(ctx, r.settings)
	return &service.MonitoringProbeBudgetSummary{Settings: r.settings, MinuteUsed: 7, Coverage: coverage}, err
}

func (r *handlerMonitoringBudgetRepo) PreviewCoverage(_ context.Context, s service.MonitoringProbeBudgetSettings, _ ...*service.MonitoringProbePlanDraft) (*service.MonitoringProbeCoverage, error) {
	if s.Revision != r.settings.Revision {
		return nil, service.ErrMonitoringProbeBudgetConflict
	}
	return service.CompileMonitoringProbeCoverage(s, service.UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 30}, nil, true, r.plans, true, nil, true, nil, true, time.Now()), nil
}

func TestAccountHandlerMonitoringProbeCoverage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	probe := service.NewUpstreamBillingProbeService(nil, nil, nil)
	repo := &handlerMonitoringBudgetRepo{settings: service.DefaultMonitoringProbeBudgetSettings()}
	probe.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(repo))
	ollama := service.NewOllamaCloudUsageService(nil, nil, nil, nil, false)
	t.Cleanup(ollama.Stop)
	probe.MonitoringBudget().SetOllamaUsage(ollama)
	openCode := service.NewOpenCodeGoUsageService(nil, nil, nil)
	t.Cleanup(openCode.Stop)
	probe.MonitoringBudget().SetOpenCodeUsage(openCode)
	tests := service.NewAccountTestService(nil, nil, nil, nil, nil, nil, nil, nil)
	probe.MonitoringBudget().SetResponsesCapability(tests)
	h := &AccountHandler{}
	h.SetUpstreamBillingProbeService(probe)
	router := gin.New()
	router.POST("/preview", h.PreviewMonitoringProbeCoverage)
	router.GET("/budget", h.GetMonitoringProbeBudget)
	raw, err := json.Marshal(repo.settings)
	require.NoError(t, err)
	for _, tc := range []struct {
		body   []byte
		status int
	}{
		{[]byte(`{`), 400}, {[]byte(`{"requests_per_minute":0}`), 400}, {raw, 200},
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/preview", bytes.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, tc.status, w.Code)
		if tc.status == 200 {
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			require.Contains(t, w.Body.String(), `"inventory_complete":true`)
			require.Contains(t, w.Body.String(), `"ollama_usage":{`)
			require.Contains(t, w.Body.String(), `"opencode_usage":{`, "missing runtime must be explicit unknown, not omitted or inferred from Ollama")
			require.Contains(t, w.Body.String(), ollama.MonitoringRuntime().InstanceID)
			require.Contains(t, w.Body.String(), openCode.MonitoringRuntime().InstanceID)
			require.Contains(t, w.Body.String(), `"last_scan":null`)
			require.Contains(t, w.Body.String(), `"responses_capability":{`)
			require.Contains(t, w.Body.String(), tests.ResponsesCapabilityRuntime().InstanceID)
			require.Contains(t, w.Body.String(), `"last_started_at":null`)
			require.Contains(t, w.Body.String(), `"started_events":0`)
		}
	}
	wGet := httptest.NewRecorder()
	router.ServeHTTP(wGet, httptest.NewRequest("GET", "/budget", nil))
	require.Equal(t, 200, wGet.Code)
	require.Equal(t, "no-store", wGet.Header().Get("Cache-Control"))
	var queueView struct {
		Data struct {
			Coverage struct {
				Queues *service.MonitoringProbeGroupQueues `json:"group_probe_queues"`
			} `json:"coverage"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wGet.Body.Bytes(), &queueView))
	require.NotNil(t, queueView.Data.Coverage.Queues)
	require.Equal(t, "unavailable", queueView.Data.Coverage.Queues.V2.State)
	require.Equal(t, "unavailable", queueView.Data.Coverage.Queues.V3.State)
	require.Nil(t, queueView.Data.Coverage.Queues.V2.Cycle)
	require.Nil(t, queueView.Data.Coverage.Queues.V3.LastScan)
	require.Contains(t, wGet.Body.String(), ollama.MonitoringRuntime().InstanceID)
	require.Contains(t, wGet.Body.String(), `"last_scan":null`)
	require.Contains(t, wGet.Body.String(), tests.ResponsesCapabilityRuntime().InstanceID)
	require.Contains(t, wGet.Body.String(), `"last_finished_at":null`)
	require.EqualValues(t, 0, repo.settings.Revision, "preview is not a settings write")
	t.Run("candidate capacity uses the original preview and summary contracts", func(t *testing.T) {
		now := time.Now()
		pool := &service.MonitoringProbeCoveragePool{ID: 8, Group: &service.Group{ID: 8, Platform: service.PlatformOpenAI, Status: service.StatusActive}, Complete: true,
			Accounts: []service.Account{
				{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://candidate-a.invalid/v1", "api_key": "candidate-private-a"}},
				{ID: 2, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://candidate-b.invalid/v1", "api_key": "candidate-private-b"}},
			}}
		repo.plans = []service.MonitoringProbeCoveragePlan{{Group: true, AnswerGroup: pool, Plan: service.ScheduledTestPlan{
			Enabled: true, ModelID: "model-a", CronExpression: "* * * * *", NextRunAt: &now,
			PelicanConfig: &service.PelicanTestConfig{QuestionKind: "pelican", ParallelCount: 3},
		}}}
		repo.settings.RequestsPerDay, repo.settings.RequestsPerMinute, repo.settings.SiteRequestsPerMinute, repo.settings.KeyRequestsPerMinute, repo.settings.RecoveryReservePercent = 100000, 100, 1, 1, 0
		for _, enforce := range []bool{false, true} {
			repo.settings.Enabled = enforce
			body, err := json.Marshal(repo.settings)
			require.NoError(t, err)
			for _, method := range []string{http.MethodPost, http.MethodGet} {
				path := "/preview"
				if method == http.MethodGet {
					path = "/budget"
				}
				req := httptest.NewRequest(method, path, bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				response := httptest.NewRecorder()
				router.ServeHTTP(response, req)
				require.Equal(t, http.StatusOK, response.Code)
				require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
				var result struct {
					Data json.RawMessage `json:"data"`
				}
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
				data := result.Data
				if method == http.MethodGet {
					var summary service.MonitoringProbeBudgetSummary
					require.NoError(t, json.Unmarshal(data, &summary))
					data, err = json.Marshal(summary.Coverage)
					require.NoError(t, err)
				}
				var coverage service.MonitoringProbeCoverage
				require.NoError(t, json.Unmarshal(data, &coverage))
				require.Equal(t, !enforce, coverage.CanSave)
				require.NotNil(t, coverage.CandidateCapacity)
				require.Equal(t, "scheduled_choices_v1", coverage.CandidateCapacity.Scope)
				require.EqualValues(t, 1440, *coverage.CandidateCapacity.SharedKeys.ShortfallRequestsPerDay)
				require.NotContains(t, response.Body.String(), "candidate-private")
				require.NotContains(t, response.Body.String(), ".invalid")
			}
		}
		require.Zero(t, repo.settings.Revision, "both preview and summary remain read-only")
	})
	h.SetUpstreamBillingProbeService(nil)
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/preview", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, 503, w.Code)
}
func (r *handlerMonitoringBudgetRepo) SaveSettings(_ context.Context, s service.MonitoringProbeBudgetSettings) (service.MonitoringProbeBudgetSettings, error) {
	if s.Revision != r.settings.Revision {
		return s, service.ErrMonitoringProbeBudgetConflict
	}
	s.Revision++
	r.settings = s
	return s, nil
}

func TestAccountHandlerMonitoringProbeBudgetPolicyAndConflict(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := &AccountHandler{}
	probe := service.NewUpstreamBillingProbeService(nil, nil, nil)
	probe.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(&handlerMonitoringBudgetRepo{settings: service.DefaultMonitoringProbeBudgetSettings()}))
	handler.SetUpstreamBillingProbeService(probe)
	router := gin.New()
	router.GET("/budget", handler.GetMonitoringProbeBudget)
	router.PUT("/budget", handler.UpdateMonitoringProbeBudget)
	read := httptest.NewRecorder()
	router.ServeHTTP(read, httptest.NewRequest("GET", "/budget", nil))
	require.Equal(t, 200, read.Code)
	require.Contains(t, read.Body.String(), `"minute_used":7`)
	body, err := json.Marshal(service.DefaultMonitoringProbeBudgetSettings())
	require.NoError(t, err)
	for _, status := range []int{200, 409} {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest("PUT", "/budget", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(recorder, req)
		require.Equal(t, status, recorder.Code)
	}
	bad := httptest.NewRecorder()
	req := httptest.NewRequest("PUT", "/budget", bytes.NewBufferString(`{"requests_per_minute":0}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(bad, req)
	require.Equal(t, 400, bad.Code)
	read = httptest.NewRecorder()
	router.ServeHTTP(read, httptest.NewRequest("GET", "/budget", nil))
	require.Contains(t, read.Body.String(), `"revision":1`)
	handler.SetUpstreamBillingProbeService(nil)
	read = httptest.NewRecorder()
	router.ServeHTTP(read, httptest.NewRequest("GET", "/budget", nil))
	require.Equal(t, 503, read.Code)
}

func setupUpstreamBillingProbeRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	handler := NewAccountHandler(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	handler.SetUpstreamBillingProbeService(service.NewUpstreamBillingProbeService(nil, nil, nil))

	router := gin.New()
	router.GET("/admin/accounts/upstream-billing-probe/settings", handler.GetUpstreamBillingProbeSettings)
	router.POST("/admin/accounts/upstream-billing-probe/batch", handler.ProbeUpstreamBillingBatch)
	router.POST("/admin/accounts/upstream-billing-probe/group-preview", handler.PreviewUpstreamGroup)
	router.PUT("/admin/accounts/:id/upstream-billing-probe", handler.SetUpstreamBillingProbeEnabled)
	return router
}

func TestAccountHandlerUpstreamBillingGroupPreviewKeepsStoredCredentialsBound(t *testing.T) {
	router := setupUpstreamBillingProbeRouter()
	for _, body := range []string{
		`{"account_id":7,"base_url":"https://different.example"}`,
		`{"account_id":7,"proxy_id":8}`,
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/accounts/upstream-billing-probe/group-preview", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusBadRequest, w.Code)
	}
}

func TestAccountHandlerGetUpstreamBillingProbeSettingsReturnsDefaults(t *testing.T) {
	router := setupUpstreamBillingProbeRouter()
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/admin/accounts/upstream-billing-probe/settings", nil))

	require.Equal(t, http.StatusOK, recorder.Code)
	var response struct {
		Data service.UpstreamBillingProbeSettings `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.True(t, response.Data.Enabled)
	require.Equal(t, 30, response.Data.IntervalMinutes)
}

func TestAccountHandlerProbeUpstreamBillingBatchValidatesIDs(t *testing.T) {
	router := setupUpstreamBillingProbeRouter()

	for _, body := range []string{`{"account_ids":[]}`, `{"account_ids":[0]}`} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/admin/accounts/upstream-billing-probe/batch", bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(recorder, request)
		require.Equal(t, http.StatusBadRequest, recorder.Code)
	}
}

func TestAccountHandlerSetUpstreamBillingProbeEnabledRejectsInvalidID(t *testing.T) {
	router := setupUpstreamBillingProbeRouter()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPut, "/admin/accounts/not-an-id/upstream-billing-probe", bytes.NewBufferString(`{"enabled":true}`))
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusBadRequest, recorder.Code)
}

func TestAccountHandlerSetUpstreamBillingProbeEnabledRequiresValue(t *testing.T) {
	router := setupUpstreamBillingProbeRouter()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPut, "/admin/accounts/1/upstream-billing-probe", bytes.NewBufferString(`{}`))
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusBadRequest, recorder.Code)
}

type groupPreviewAdmin struct {
	service.AdminService
	account *service.Account
}

func (s *groupPreviewAdmin) GetAccount(context.Context, int64) (*service.Account, error) {
	return s.account, nil
}

type groupPreviewHTTP struct{ service.HTTPUpstream }

func (*groupPreviewHTTP) DoWithTLS(*http.Request, string, int64, int, *tlsfingerprint.Profile) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"object":"sub2api.key_billing","schema_version":1,"billing_scope":"token","group_name":"Remote group"}`))}, nil
}

func TestAccountHandlerUpstreamGroupPreviewBindsGuardAndUpdatePassesIt(t *testing.T) {
	gin.SetMode(gin.TestMode)
	notes := "Original notes"
	account := &service.Account{ID: 7, Name: "Original name", Notes: &notes, Platform: service.PlatformOpenAI,
		Type: service.AccountTypeAPIKey, Credentials: map[string]any{"api_key": "synthetic-private-key", "base_url": "https://relay.example/v1"}}
	admin := &groupPreviewAdmin{account: account}
	handler := NewAccountHandler(admin, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	transport := service.NewAccountTestService(nil, nil, nil, nil, nil, &groupPreviewHTTP{}, &config.Config{}, nil)
	handler.SetUpstreamBillingProbeService(service.NewUpstreamBillingProbeService(nil, transport, nil))
	router := gin.New()
	router.POST("/preview", handler.PreviewUpstreamGroup)
	// Register parameterized routes before the first pooled context is allocated.
	stub := newStubAdminService()
	updater := NewAccountHandler(stub, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	router.PUT("/accounts/:id", updater.Update)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/preview", strings.NewReader(`{"account_id":7}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "synthetic-private-key")
	var result struct {
		Data struct {
			Name  string                          `json:"group_name"`
			Guard *service.UpstreamGroupSyncGuard `json:"sync_guard"`
		}
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	want, err := service.NewUpstreamGroupSyncGuard(account)
	require.NoError(t, err)
	require.Equal(t, want, result.Data.Guard)
	require.Equal(t, "Remote group", result.Data.Name)

	body, err := json.Marshal(map[string]any{"name": result.Data.Name, "upstream_group_guard": result.Data.Guard})
	require.NoError(t, err)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/accounts/7", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, want, stub.lastUpdateAccountInput.UpstreamGroupGuard)
}
