//go:build integration

package repository_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestToolCallScheduledHTTPPostgresBudgetAndRecovery(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	var calls, invalid, mode atomic.Int32
	entered := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || r.URL.Path != "/tenant/v1/responses" || r.Header.Get("Authorization") != "Bearer tool-fixture-key" ||
			r.Header.Get("Session-Id") == "" || gjson.GetBytes(body, "model").String() != "fixture-model" {
			invalid.Add(1)
			http.Error(w, "invalid tool fixture", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if mode.Load() == 2 {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			entered <- struct{}{}
			<-r.Context().Done()
			return
		}
		write := func(event any) {
			raw, _ := json.Marshal(event)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
		}
		output := []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "18"}}}}
		if gjson.GetBytes(body, "tool_choice.type").String() == "function" {
			write(map[string]any{"type": "response.function_call_arguments.done", "item_id": "fc_fixture", "arguments": `{"a":7,"b":11}`})
			output = []any{map[string]any{"type": "function_call", "id": "fc_fixture", "call_id": "call_fixture", "name": "add_numbers", "arguments": `{"a":7,"b":11}`}}
		} else {
			if gjson.GetBytes(body, "input.2.call_id").String() != "call_fixture" || gjson.GetBytes(body, "input.2.output").String() != `{"sum":18}` {
				invalid.Add(1)
			}
			write(map[string]any{"type": "response.output_text.delta", "delta": "18"})
		}
		response := map[string]any{"id": "resp_fixture", "status": "completed", "output": output}
		if mode.Load() != 1 {
			response["usage"] = map[string]any{"input_tokens": 10, "output_tokens": 2, "input_tokens_details": map[string]any{"cached_tokens": 4}}
		}
		write(map[string]any{"type": "response.completed", "response": response})
	}))
	t.Cleanup(server.Close)
	cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
	redisServer := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	t.Cleanup(func() { require.NoError(t, rdb.Close()) })
	fingerprint := config.UpstreamKeyFingerprint("tool-fixture-key")
	cfg.Gateway.UpstreamKeyConcurrency = config.UpstreamKeyConcurrencyConfig{Revision: 1, Limits: map[string]int{fingerprint: 1}}
	accounts := repository.NewAccountRepository(client, db, nil)
	account := &service.Account{Name: "tool-runtime-fixture", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: false, Concurrency: 2,
		Credentials: map[string]any{"api_key": "tool-fixture-key", "base_url": server.URL + "/tenant/v1"}, Extra: map[string]any{"api_protocol": "responses"}}
	require.NoError(t, accounts.Create(ctx, account))
	row := func() string {
		var raw string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, account.ID).Scan(&raw))
		return raw
	}
	before := row()
	budget := repository.NewMonitoringProbeBudgetRepository(db)
	policy := service.DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RecoveryReservePercent, policy.TokensPerDay = true, 0, 1
	policy, err := budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	plans, results := repository.NewScheduledTestPlanRepository(db), repository.NewScheduledTestResultRepository(db)
	scheduled := service.NewScheduledTestService(plans, results)
	h := admin.NewScheduledTestHandler(scheduled)
	router := gin.New()
	router.POST("/plans", h.Create)
	router.PUT("/plans/:id", h.Update)
	router.GET("/accounts/:id/plans", h.ListByAccount)
	router.GET("/plans/:id/results", h.ListResults)
	router.GET("/plans/:id/results/:resultID", h.GetResult)
	request := func(method, path string, payload any) *httptest.ResponseRecorder {
		var body io.Reader
		if payload != nil {
			raw, marshalErr := json.Marshal(payload)
			require.NoError(t, marshalErr)
			body = strings.NewReader(string(raw))
		}
		req := httptest.NewRequest(method, path, body)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	input := map[string]any{"account_id": account.ID, "model_id": "fixture-model", "cron_expression": "0 0 1 1 *", "enabled": false, "auto_recover": false, "max_results": 20,
		"pelican_config": &service.PelicanTestConfig{QuestionKind: "tool_call", ReasoningEffort: "low", ParallelCount: 1, ToolCallTokenBudget: 1024,
			ToolCallResult: &service.ToolCallProbeResult{Version: 1, Status: "pass"}}}
	created := request(http.MethodPost, "/plans", input)
	require.Equal(t, http.StatusOK, created.Code, created.Body.String())
	var plan service.ScheduledTestPlan
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &plan))
	require.False(t, plan.Enabled)
	require.Nil(t, plan.PelicanConfig.ToolCallResult, "a configuration write strips injected evidence")
	require.Zero(t, calls.Load(), "creating a disabled rule does not start detection")
	input["auto_recover"] = true
	require.Equal(t, http.StatusBadRequest, request(http.MethodPost, "/plans", input).Code)
	newTester := func() *service.AccountTestService {
		svc := service.NewAccountTestService(repository.NewAccountRepository(client, db, nil), nil, nil, nil, nil, repository.ProvideHTTPUpstream(cfg, nil, rdb, nil), cfg, nil)
		svc.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(repository.NewMonitoringProbeBudgetRepository(db)))
		return svc
	}
	alias := *account
	alias.ID, alias.Name = 0, "same-tool-key-alias"
	require.NoError(t, accounts.Create(ctx, &alias))
	authority := repository.ProvideHTTPUpstream(cfg, nil, rdb, nil).(service.UpstreamKeyConcurrency)
	_, release, err := authority.AcquireUpstreamKeySlots(ctx, []string{fingerprint})
	require.NoError(t, err)
	t.Cleanup(release)
	denied, err := newTester().RunPelicanBackground(ctx, alias.ID, plan.ModelID, plan.PelicanConfig)
	require.NoError(t, err)
	require.Equal(t, "inconclusive", denied.PelicanConfig.ToolCallResult.Status)
	require.Zero(t, calls.Load(), "a second Account with the same held Key cannot send a probe")
	release()
	run := func(callCtx context.Context, config *service.PelicanTestConfig) *service.ScheduledTestResult {
		result, runErr := newTester().RunPelicanBackground(callCtx, account.ID, plan.ModelID, config)
		require.NoError(t, runErr)
		require.NoError(t, scheduled.SaveResult(ctx, plan.ID, plan.MaxResults, result))
		require.Nil(t, result.QualityJudgment)
		require.Empty(t, result.QualityAction)
		return result
	}
	first := run(ctx, plan.PelicanConfig)
	require.Equal(t, "deferred", first.PelicanConfig.ToolCallResult.Status)
	require.NotNil(t, first.BudgetDeferral)
	require.Equal(t, "global_day", first.BudgetDeferral.Scope)
	require.EqualValues(t, 1, calls.Load(), "in-flight actual usage may exceed one token, then the second round stops")
	blocked := run(ctx, plan.PelicanConfig)
	require.NotNil(t, blocked.BudgetDeferral)
	require.Empty(t, blocked.PelicanConfig.ToolCallResult.Rounds)
	require.EqualValues(t, 1, calls.Load(), "a new service instance shares the exhausted budget")
	policy.TokensPerDay = 1000
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	recovered := run(ctx, plan.PelicanConfig)
	require.Equal(t, "pass", recovered.PelicanConfig.ToolCallResult.Status)
	require.EqualValues(t, 24, recovered.PelicanConfig.ToolCallResult.ObservedTokens)
	require.EqualValues(t, 3, calls.Load())
	mode.Store(1)
	unknown := run(ctx, plan.PelicanConfig)
	require.Equal(t, "usage_unavailable", unknown.PelicanConfig.ToolCallResult.Reason)
	require.Nil(t, unknown.PelicanConfig.ToolCallResult.Rounds[0].InputTokens)
	require.EqualValues(t, 4, calls.Load(), "missing usage never starts a follow-up")
	mode.Store(2)
	callCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	finished := make(chan *service.ScheduledTestResult, 1)
	go func() {
		result, _ := newTester().RunPelicanBackground(callCtx, account.ID, plan.ModelID, plan.PelicanConfig)
		finished <- result
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("tool HTTP call did not reach the cancellation fixture")
	}
	cancel()
	select {
	case result := <-finished:
		require.NotNil(t, result)
		require.Equal(t, "inconclusive", result.PelicanConfig.ToolCallResult.Status)
		require.Equal(t, "canceled", result.PelicanConfig.ToolCallResult.Reason)
	case <-time.After(5 * time.Second):
		t.Fatal("canceled tool stream did not release its request")
	}
	mode.Store(0)
	usage, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 5, usage.DayUsed)
	require.EqualValues(t, 36, usage.DayTokens)
	require.EqualValues(t, 2, usage.UsageUnknown)
	require.Zero(t, usage.ActiveRequests)
	require.Zero(t, usage.UsagePending)
	// Exercise the original cron/lease/persistence path after recovery. Only this
	// isolated database is made due; production, memberships and accounts stay intact.
	enabled := request(http.MethodPut, fmt.Sprintf("/plans/%d", plan.ID), map[string]any{"enabled": true})
	require.Equal(t, http.StatusOK, enabled.Code, enabled.Body.String())
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET next_run_at=now()-interval '1 minute' WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	runner := service.NewScheduledTestRunnerService(plans, scheduled, newTester(), nil, cfg)
	t.Cleanup(runner.Stop)
	runner.Start()
	require.Eventually(t, func() bool {
		current, loadErr := repository.NewScheduledTestPlanRepository(db).GetByID(ctx, plan.ID)
		return loadErr == nil && current.LastRunAt != nil && current.RunningUntil == nil
	}, 75*time.Second, 50*time.Millisecond)
	runner.Stop()
	history, err := repository.NewScheduledTestResultRepository(db).ListByPlanID(ctx, plan.ID, 20)
	require.NoError(t, err)
	require.Len(t, history, 5)
	require.Equal(t, "pass", history[0].PelicanConfig.ToolCallResult.Status)
	require.EqualValues(t, 7, calls.Load())
	require.Equal(t, before, row(), "tool results cannot recover manual account state or edit ownership")
	read := request(http.MethodGet, fmt.Sprintf("/plans/%d/results/%d", plan.ID, history[0].ID), nil)
	require.Equal(t, http.StatusOK, read.Code)
	var detail service.ScheduledTestResult
	require.NoError(t, json.Unmarshal(read.Body.Bytes(), &detail))
	require.Equal(t, "pass", detail.PelicanConfig.ToolCallResult.Status)
	require.NotNil(t, detail.PelicanConfig.ToolCallResult.Scope)
	require.NotNil(t, detail.ToolCallValidity)
	require.Equal(t, "matching", detail.ToolCallValidity.Status, "reason=%s", detail.ToolCallValidity.Reason)
	require.Equal(t, "historical_only", detail.ToolCallValidity.Reason)
	for _, secret := range []string{"tool-fixture-key", server.URL, "call_fixture", "fc_fixture", "fingerprint", "_quality_observed_route", "measurement_hash"} {
		require.NotContains(t, read.Body.String(), secret)
	}
	// Detail reads derive current configuration in the same snapshot. Stored
	// capability conclusions remain historical rather than changing into failures.
	var originalConfig, originalCredentials string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT pelican_config::text FROM scheduled_test_results WHERE id=$1`, history[0].ID).Scan(&originalConfig))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT credentials::text FROM accounts WHERE id=$1`, account.ID).Scan(&originalCredentials))
	currentPlan, err := plans.GetByID(ctx, plan.ID)
	require.NoError(t, err)
	proxy := &service.Proxy{Name: "tool-route-proxy-fixture", Protocol: "http", Host: "127.0.0.1", Port: 1, Status: service.StatusActive, FallbackMode: service.FallbackModeNone, ExpiryWarnDays: 7}
	require.NoError(t, repository.NewProxyRepository(client, db).Create(ctx, proxy))
	for _, scenario := range []string{"key", "address", "proxy", "model_mapping", "paused", "rule_changed", "missing_binding", "tampered_sample"} {
		switch scenario {
		case "key":
			_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"rotated-fixture-key"') WHERE id=$1`, account.ID)
		case "address":
			_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{base_url}','"https://different.invalid"') WHERE id=$1`, account.ID)
		case "proxy":
			_, err = db.ExecContext(ctx, `UPDATE accounts SET proxy_id=$2 WHERE id=$1`, account.ID, proxy.ID)
		case "model_mapping":
			_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{model_mapping}','{"fixture-model":"other-model"}') WHERE id=$1`, account.ID)
		case "paused":
			_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, plan.ID)
		case "rule_changed":
			_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET updated_at=updated_at-interval '1 second' WHERE id=$1`, plan.ID)
		case "missing_binding":
			_, err = db.ExecContext(ctx, `UPDATE scheduled_test_results SET pelican_config=pelican_config-'_quality_observed_route' WHERE id=$1`, history[0].ID)
		case "tampered_sample":
			_, err = db.ExecContext(ctx, `UPDATE scheduled_test_results SET pelican_config=jsonb_set(pelican_config,'{tool_call_result,observed_tokens}','999') WHERE id=$1`, history[0].ID)
		}
		require.NoError(t, err)
		changed, readErr := results.GetResult(ctx, plan.ID, history[0].ID)
		require.NoError(t, readErr)
		require.NotNil(t, changed.ToolCallValidity)
		require.NotEqual(t, "matching", changed.ToolCallValidity.Status, scenario)
		require.Equal(t, "pass", changed.PelicanConfig.ToolCallResult.Status, "configuration does not rewrite historical result")
		_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=$2::jsonb,proxy_id=NULL WHERE id=$1`, account.ID, originalCredentials)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=true,updated_at=$2 WHERE id=$1`, plan.ID, currentPlan.UpdatedAt)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `UPDATE scheduled_test_results SET pelican_config=$2::jsonb WHERE id=$1`, history[0].ID, originalConfig)
		require.NoError(t, err)
		restored, readErr := results.GetResult(ctx, plan.ID, history[0].ID)
		require.NoError(t, readErr)
		require.Equal(t, "matching", restored.ToolCallValidity.Status)
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	_, err = results.GetResult(canceled, plan.ID, history[0].ID)
	require.Error(t, err)
	_, err = results.GetResult(ctx, plan.ID, history[0].ID)
	require.NoError(t, err, "a canceled detail read must not poison later reads")
	listed := request(http.MethodGet, fmt.Sprintf("/accounts/%d/plans", account.ID), nil)
	require.Equal(t, http.StatusOK, listed.Code)
	var stored []*service.ScheduledTestPlan
	require.NoError(t, json.Unmarshal(listed.Body.Bytes(), &stored))
	require.Len(t, stored, 1)
	require.Nil(t, stored[0].PelicanConfig.ToolCallResult)
	require.EqualValues(t, 7, calls.Load(), "history and configuration reads must not probe")
	require.Zero(t, invalid.Load())
	usage, err = budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 60, usage.DayTokens)
	require.EqualValues(t, 5, usage.UsageReported)
	require.Zero(t, usage.ActiveRequests)
	require.Zero(t, usage.UsagePending)
}
