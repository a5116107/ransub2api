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
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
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
		if err != nil || r.URL.Path != "/tenant/v1/responses" || r.Header.Get("Authorization") != "Bearer tool-fixture-key" || r.Header.Get(service.APIKeyGroupHeader) != "42" ||
			r.Header.Get("Session-Id") == "" || gjson.GetBytes(body, "model").String() != "fixture-model" {
			invalid.Add(1)
			http.Error(w, "invalid tool fixture", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if mode.Load() == 2 {
			w.WriteHeader(http.StatusOK)
			assertions.Type[http.Flusher](t, w).Flush()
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
			args := `{"a":7,"b":11}`
			if mode.Load() == 4 {
				args = `{"a":8,"b":11}`
			}
			write(map[string]any{"type": "response.function_call_arguments.delta", "item_id": "fc_fixture", "output_index": 0, "delta": args})
			write(map[string]any{"type": "response.function_call_arguments.done", "item_id": "fc_fixture", "arguments": `{"a":7,"b":11}`})
			output = []any{map[string]any{"type": "function_call", "id": "fc_fixture", "call_id": "call_fixture", "name": "add_numbers", "arguments": `{"a":7,"b":11}`}}
			if mode.Load() == 3 {
				assertions.Type[map[string]any](t, output[0])["arguments"] = `{"a":8,"b":11}`
			}
		} else {
			if gjson.GetBytes(body, "input.2.call_id").String() != "call_fixture" || gjson.GetBytes(body, "input.2.output").String() != `{"sum":18}` {
				invalid.Add(1)
			}
			write(map[string]any{"type": "response.output_text.delta", "delta": "18"})
			write(map[string]any{"type": "response.output_text.done", "text": "18"})
		}
		response := map[string]any{"id": "resp_fixture", "status": "completed", "output": output}
		if mode.Load() != 1 {
			cached := 4
			if mode.Load() == 5 && gjson.GetBytes(body, "tool_choice").Str == "none" {
				cached = 11
			}
			response["usage"] = map[string]any{"input_tokens": 10, "output_tokens": 2, "total_tokens": 12, "input_tokens_details": map[string]any{"cached_tokens": cached}}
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
		Credentials: map[string]any{"api_key": "tool-fixture-key", "base_url": server.URL + "/tenant/v1", "header_override_enabled": true, "header_overrides": map[string]any{"X-Sub2API-Group-ID": "42"}}, Extra: map[string]any{"api_protocol": "responses"}}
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
		"pelican_config": &service.PelicanTestConfig{QuestionKind: "tool_call", ReasoningEffort: "low", ParallelCount: 1, ToolCallTokenBudget: 1024, ToolCallEvidenceValidForSeconds: 60,
			ToolCallResult: &service.ToolCallProbeResult{Version: 1, Status: "pass"}}}
	created := request(http.MethodPost, "/plans", input)
	require.Equal(t, http.StatusOK, created.Code, created.Body.String())
	var plan service.ScheduledTestPlan
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &plan))
	require.False(t, plan.Enabled)
	require.Nil(t, plan.PelicanConfig.ToolCallResult, "a configuration write strips injected evidence")
	require.Equal(t, 60, plan.PelicanConfig.ToolCallEvidenceValidForSeconds)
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
	authority := assertions.Type[service.UpstreamKeyConcurrency](t, repository.ProvideHTTPUpstream(cfg, nil, rdb, nil))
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
	var storedProofVersion int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COALESCE((pelican_config->'_quality_observed_route'->>'version')::int,0)
 FROM scheduled_test_results WHERE id=$1`, history[0].ID).Scan(&storedProofVersion))
	require.Equal(t, service.QualityRouteEvidenceVersion, storedProofVersion, "the scheduled native HTTP result persists the checked identity contract")
	// The runner uses the host clock and detail assessments use PostgreSQL's
	// clock. Observe the DB passing the real sample time; never relax freshness.
	require.Eventually(t, func() bool {
		var reached bool
		err := db.QueryRowContext(ctx, `SELECT clock_timestamp()>=$1`, history[0].FinishedAt).Scan(&reached)
		return err == nil && reached
	}, 3*time.Second, 20*time.Millisecond)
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
	require.Equal(t, 60, detail.PelicanConfig.ToolCallResult.ValidForSeconds, "the actual HTTP sample freezes the configured lifetime")
	require.NotNil(t, detail.ToolCallValidity.Freshness)
	require.Equal(t, "within_window", detail.ToolCallValidity.Freshness.Status)
	require.Equal(t, detail.FinishedAt.Add(time.Minute), detail.ToolCallValidity.Freshness.ExpiresAt)
	for _, secret := range []string{"tool-fixture-key", server.URL, "call_fixture", "fc_fixture", "fingerprint", "_quality_observed_route", "measurement_hash"} {
		require.NotContains(t, read.Body.String(), secret)
	}
	// Detail reads derive current configuration in the same snapshot. Stored
	// capability conclusions remain historical rather than changing into failures.
	var originalConfig, originalCredentials string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT pelican_config::text FROM scheduled_test_results WHERE id=$1`, history[0].ID).Scan(&originalConfig))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT credentials::text FROM accounts WHERE id=$1`, account.ID).Scan(&originalCredentials))
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_results SET pelican_config=jsonb_set(pelican_config,'{_quality_observed_route,version}','1') WHERE id=$1`, history[0].ID)
	require.NoError(t, err)
	legacy, err := repository.NewScheduledTestResultRepository(db).GetResult(ctx, plan.ID, history[0].ID)
	require.NoError(t, err)
	require.Equal(t, "pass", legacy.PelicanConfig.ToolCallResult.Status, "old group proof does not change the observed tool result")
	require.Equal(t, "unknown", legacy.ToolCallValidity.Status)
	require.Equal(t, "route_not_observed", legacy.ToolCallValidity.Reason)
	require.Nil(t, legacy.ToolCallValidity.Freshness, "old group proof cannot borrow the v2 lifetime")
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_results SET pelican_config=$2::jsonb WHERE id=$1`, history[0].ID, originalConfig)
	require.NoError(t, err)
	current, err := repository.NewScheduledTestResultRepository(db).GetResult(ctx, plan.ID, history[0].ID)
	require.NoError(t, err)
	require.Equal(t, "matching", current.ToolCallValidity.Status, "a fresh repository instance reads the original v2 proof")
	require.Equal(t, detail.ToolCallValidity.Freshness.ExpiresAt, current.ToolCallValidity.Freshness.ExpiresAt)
	require.EqualValues(t, 7, calls.Load(), "evidence reads never perform an upstream request")
	require.Equal(t, before, row(), "legacy/current reads preserve the complete account row")
	currentPlan, err := plans.GetByID(ctx, plan.ID)
	require.NoError(t, err)
	proxy := &service.Proxy{Name: "tool-route-proxy-fixture", Protocol: "http", Host: "127.0.0.1", Port: 1, Status: service.StatusActive, FallbackMode: service.FallbackModeNone, ExpiryWarnDays: 7}
	require.NoError(t, repository.NewProxyRepository(client, db).Create(ctx, proxy))
	for _, scenario := range []string{"key", "address", "proxy", "model_mapping", "paused", "rule_changed", "missing_binding", "tampered_sample", "tampered_lifetime", "tampered_config", "tampered_pair"} {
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
		case "tampered_lifetime":
			_, err = db.ExecContext(ctx, `UPDATE scheduled_test_results SET pelican_config=jsonb_set(pelican_config,'{tool_call_result,valid_for_seconds}','120') WHERE id=$1`, history[0].ID)
		case "tampered_config":
			_, err = db.ExecContext(ctx, `UPDATE scheduled_test_results SET pelican_config=jsonb_set(pelican_config,'{tool_call_evidence_valid_for_seconds}','120') WHERE id=$1`, history[0].ID)
		case "tampered_pair":
			_, err = db.ExecContext(ctx, `UPDATE scheduled_test_results SET pelican_config=jsonb_set(jsonb_set(pelican_config,'{tool_call_evidence_valid_for_seconds}','120'),'{tool_call_result,valid_for_seconds}','120') WHERE id=$1`, history[0].ID)
		}
		require.NoError(t, err)
		changed, readErr := results.GetResult(ctx, plan.ID, history[0].ID)
		require.NoError(t, readErr)
		require.NotNil(t, changed.ToolCallValidity)
		require.NotEqual(t, "matching", changed.ToolCallValidity.Status, scenario)
		require.Nil(t, changed.ToolCallValidity.Freshness, scenario)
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
		require.Equal(t, detail.ToolCallValidity.Freshness.ExpiresAt, restored.ToolCallValidity.Freshness.ExpiresAt)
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
	require.Equal(t, 60, stored[0].PelicanConfig.ToolCallEvidenceValidForSeconds)
	require.EqualValues(t, 7, calls.Load(), "history and configuration reads must not probe")
	require.Zero(t, invalid.Load())
	usage, err = budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 60, usage.DayTokens)
	require.EqualValues(t, 5, usage.UsageReported)
	require.Zero(t, usage.ActiveRequests)
	require.Zero(t, usage.UsagePending)
	t.Run("source monitoring links independent tool history without a probe", func(t *testing.T) {
		var groupID int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('tool source','openai') RETURNING id`).Scan(&groupID))
		_, err := db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, account.ID, groupID)
		require.NoError(t, err)
		var at time.Time
		require.NoError(t, db.QueryRowContext(ctx, `SELECT clock_timestamp()-interval '1 second'`).Scan(&at))
		fresh := at.Add(time.Hour)
		snapshot := service.UpstreamBillingProbeSnapshot{Status: "ok", LastAttemptAt: at, ReceivedAt: &at, FreshUntil: &fresh, Data: map[string]any{
			"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "selected_group_id": "42", "resolved_rate_multiplier": 0.5, "peak_rate_enabled": false, "observed_at": at.Format(time.RFC3339Nano),
			"rate_applicability": map[string]any{"schema_version": 2, "source_version": "tool-source-fixture", "observed_at": at, "expires_at": fresh, "entries": []any{map[string]any{"model": plan.ModelID, "protocol": "responses_http", "service_tier": "unspecified", "reasoning_effort": "low", "include_encrypted_content": true, "context": "all", "group_rate_applies": true}}}}}
		raw, err := json.Marshal(snapshot)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe}',$2::jsonb) WHERE id=$1`, account.ID, string(raw))
		require.NoError(t, err)
		channel := repository.NewChannelRepository(db)
		mapping, err := assertions.Type[service.ProcurementSourceMappingRepository](t, channel).CreateProcurementSourceMapping(ctx, domain.ProcurementSourceMappingCommand{Version: 1, SiteCode: "tool-source", SiteName: "Tool source", Platform: "openai", ExternalGroupID: "42", LocalGroupID: groupID, AccountID: account.ID, Confirm: true})
		require.NoError(t, err)
		command := &service.ProcurementPreviewCommand{SourceMapping: &service.ProcurementSourceObservationSelection{ID: mapping.ID, Revision: mapping.Revision, GroupRevision: mapping.SourceGroupRevision, SiteRevision: mapping.SiteRevision}, Requests: []service.ProfitPreviewRequestScope{{AccountID: account.ID, PublicModel: plan.ModelID,
			Scope: service.AvailabilityRequestScope{Version: 3, Protocol: "responses_http", Model: plan.ModelID, Stream: true, ServiceTier: "unspecified", ReasoningEffort: "low", IncludeEncryptedContent: true, Capability: "text"}}}}
		callsBefore, accountBefore := calls.Load(), row()
		router.POST("/source-preview", admin.NewChannelHandler(service.NewChannelService(channel, nil, nil, nil, nil), nil, nil).ProcurementClassificationPreview)
		readSource := func(t *testing.T) *service.ProcurementClassificationPreview {
			t.Helper()
			w := request(http.MethodPost, "/source-preview", command)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			var data struct {
				Data service.ProcurementClassificationPreview `json:"data"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &data))
			require.Len(t, data.Data.Results, 1)
			return &data.Data
		}
		out := readSource(t)
		require.Equal(t, "matching", out.Results[0].SourceObservation.State, "reason=%s evidence=%+v", out.Results[0].SourceObservation.Reason, mapping.Evidence)
		raw, err = json.Marshal(out)
		require.NoError(t, err)
		observation := gjson.GetBytes(raw, "results.0.tool_call_observation")
		require.True(t, observation.Exists(), "source monitoring must link the independently stored tool result")
		require.Equal(t, "historical", observation.Get("status").String())
		require.Equal(t, "pass", observation.Get("probe.status").String())
		require.Equal(t, "historical_only", observation.Get("validity.reason").String())
		require.Equal(t, "within_window", observation.Get("validity.freshness.status").String())
		require.Equal(t, detail.ToolCallValidity.Freshness.ExpiresAt.Format(time.RFC3339Nano), observation.Get("validity.freshness.expires_at").String())
		require.Equal(t, callsBefore, calls.Load(), "read must not contact supplier")
		require.Equal(t, accountBefore, row(), "read must not modify account or renew evidence")
		for _, secret := range []string{"tool-fixture-key", server.URL, "_quality_observed_route", "measurement_hash", "fingerprint", "call_fixture"} {
			require.NotContains(t, string(raw), secret)
		}
		t.Run("a fixed tool success does not cover client functions", func(t *testing.T) {
			repository.DeclareProcurementFunctionQuoteForTest(t, db, account.ID)
			text := command.Requests[0].Scope
			defer func() { command.Requests[0].Scope = text }()
			command.Requests[0].Scope.Version, command.Requests[0].Scope.Capability = 5, "client_function"
			other := readSource(t).Results[0]
			require.NotNil(t, other.SourceObservation)
			require.NotNil(t, other.ToolCall)
			require.Equal(t, "matching", other.SourceObservation.State)
			require.Equal(t, "scope_not_covered", other.ToolCall.Status)
			require.Nil(t, other.ToolCall.Probe)
			require.Nil(t, other.ToolCall.Validity)
			command.Requests[0].Scope = text
			restored := readSource(t).Results[0].ToolCall
			require.NotNil(t, restored)
			require.NotNil(t, restored.Probe)
			require.Equal(t, history[0].ID, restored.ResultID)
			require.Equal(t, "pass", restored.Probe.Status)
			require.Equal(t, callsBefore, calls.Load())
		})
		for _, scenario := range []string{"paused", "rule_changed", "missing_binding", "tampered_sample"} {
			switch scenario {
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
			changed := readSource(t).Results[0].ToolCall
			require.NotEqual(t, "matching", changed.Validity.Status, scenario)
			require.Nil(t, changed.Validity.Freshness)
			require.Equal(t, "pass", changed.Probe.Status)
			_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=true,updated_at=$2 WHERE id=$1`, plan.ID, currentPlan.UpdatedAt)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, `UPDATE scheduled_test_results SET pelican_config=$2::jsonb WHERE id=$1`, history[0].ID, originalConfig)
			require.NoError(t, err)
			require.Equal(t, "matching", readSource(t).Results[0].ToolCall.Validity.Status)
		}
		command.Requests[0].Scope.Stream = false
		require.Equal(t, "scope_not_covered", readSource(t).Results[0].ToolCall.Status)
		command.Requests[0].Scope.Stream = true
		command.SourceMapping.Revision++
		require.Nil(t, readSource(t).Results[0].ToolCall)
		command.SourceMapping.Revision--
		selection := command.SourceMapping
		command.SourceMapping = nil
		require.Nil(t, readSource(t).Results[0].ToolCall, "ordinary preview does not expose or load source tool history")
		command.SourceMapping = selection
		for _, scenario := range []string{"snapshot", "cancel", "expires_while_reading"} {
			t.Run(scenario, func(t *testing.T) {
				gate, err := db.BeginTx(ctx, nil)
				require.NoError(t, err)
				defer func() { _ = gate.Rollback() }()
				var gatePID int
				require.NoError(t, gate.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&gatePID))
				_, err = gate.ExecContext(ctx, `LOCK TABLE scheduled_test_results IN ACCESS EXCLUSIVE MODE`)
				require.NoError(t, err)
				timeout := 10 * time.Second
				if scenario == "expires_while_reading" {
					timeout = 75 * time.Second
				}
				readCtx, stop := context.WithTimeout(ctx, timeout)
				defer stop()
				type outcome struct {
					result *service.ProcurementClassificationPreview
					err    error
				}
				finished := make(chan outcome, 1)
				go func() {
					data, readErr := assertions.Type[service.ProcurementCatalogRepository](t, channel).PreviewProcurementClassification(readCtx, command)
					finished <- outcome{data, readErr}
				}()
				require.Eventually(t, func() bool {
					var waiting bool
					err := db.QueryRowContext(readCtx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE state='active' AND wait_event_type='Lock' AND query LIKE '%scheduled_test_results%' AND $1=ANY(pg_blocking_pids(pid)))`, gatePID).Scan(&waiting)
					return err == nil && waiting
				}, 5*time.Second, 10*time.Millisecond)
				var changedAt time.Time
				switch scenario {
				case "cancel":
					stop()
				case "expires_while_reading":
					_, err = gate.ExecContext(readCtx, `SELECT pg_sleep(GREATEST(0,EXTRACT(EPOCH FROM ($1::timestamptz-clock_timestamp()))))`, detail.ToolCallValidity.Freshness.ExpiresAt)
					require.NoError(t, err)
					require.NoError(t, gate.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&changedAt))
					require.NoError(t, gate.Rollback())
				default:
					_, err = gate.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, plan.ID)
					require.NoError(t, err)
					require.NoError(t, gate.QueryRowContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"snapshot-rotated-key"') WHERE id=$1 RETURNING clock_timestamp()`, account.ID).Scan(&changedAt))
					require.NoError(t, gate.Commit())
				}
				var read outcome
				select {
				case read = <-finished:
				case <-time.After(5 * time.Second):
					t.Fatal("source tool read did not release its database wait")
				}
				switch scenario {
				case "cancel":
					require.Error(t, read.err)
					require.Nil(t, read.result)
					require.NoError(t, gate.Rollback())
				case "expires_while_reading":
					require.NoError(t, read.err)
					v := read.result.Results[0].ToolCall.Validity
					require.Equal(t, "matching", v.Status)
					require.Equal(t, "expired", v.Freshness.Status, "the DB end-of-read clock must expire a sample while a read is blocked")
					require.False(t, v.EvaluatedAt.Before(changedAt))
					require.Equal(t, detail.ToolCallValidity.Freshness.ExpiresAt, v.Freshness.ExpiresAt, "refresh must never renew the sample")
					again, err := results.GetResult(ctx, plan.ID, history[0].ID)
					require.NoError(t, err)
					require.Equal(t, "expired", again.ToolCallValidity.Freshness.Status)
					require.Equal(t, "pass", again.PelicanConfig.ToolCallResult.Status, "expiration is not a rewritten historical verdict")
				default:
					require.NoError(t, read.err)
					require.Equal(t, "matching", read.result.Results[0].SourceObservation.State)
					require.Equal(t, "matching", read.result.Results[0].ToolCall.Validity.Status, "source and tool detail must use one snapshot")
					require.False(t, read.result.ObservedAt.Before(changedAt), "assessment clock follows the blocked read")
					require.Nil(t, readSource(t).Results[0].ToolCall, "a new snapshot must withdraw changed-source history")
					_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=$2::jsonb WHERE id=$1`, account.ID, originalCredentials)
					require.NoError(t, err)
					_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=true WHERE id=$1`, plan.ID)
					require.NoError(t, err)
				}
				require.Equal(t, "matching", readSource(t).Results[0].ToolCall.Validity.Status)
			})
		}
		_, err = assertions.Type[service.ProcurementCatalogRepository](t, channel).PreviewProcurementClassification(service.WithObserverScope(ctx, []int64{groupID}), command)
		require.ErrorIs(t, err, service.ErrObserverScope)
		_, err = assertions.Type[service.ProcurementCatalogRepository](t, channel).PreviewProcurementClassification(canceled, command)
		require.Error(t, err)
		require.Equal(t, "historical", readSource(t).Results[0].ToolCall.Status)
		require.Equal(t, callsBefore, calls.Load(), "all source reads are free of supplier calls")
		for _, step := range []struct {
			mode, rounds   int32
			status, reason string
		}{
			{3, 1, "fail", "invalid_tool_call"},
			{4, 1, "fail", "invalid_tool_call"},
			{5, 2, "inconclusive", "usage_unavailable"},
			{0, 2, "pass", "completed"},
		} {
			mode.Store(step.mode)
			sample := run(ctx, plan.PelicanConfig)
			callsBefore += step.rounds
			var savedID int64
			require.NoError(t, db.QueryRowContext(ctx, `SELECT id FROM scheduled_test_results WHERE plan_id=$1 AND started_at=$2 ORDER BY id DESC LIMIT 1`, plan.ID, sample.StartedAt).Scan(&savedID))
			latest := readSource(t).Results[0].ToolCall
			require.NotNil(t, latest)
			require.Equal(t, savedID, latest.ResultID, "the newest sample must supersede earlier verdicts")
			result := request(http.MethodGet, fmt.Sprintf("/plans/%d/results/%d", plan.ID, savedID), nil)
			require.Equal(t, http.StatusOK, result.Code)
			var saved service.ScheduledTestResult
			require.NoError(t, json.Unmarshal(result.Body.Bytes(), &saved))
			require.NotNil(t, saved.PelicanConfig)
			require.NotNil(t, latest.Probe)
			require.Equal(t, saved.PelicanConfig.ToolCallResult, latest.Probe)
			require.Equal(t, step.status, latest.Probe.Status)
			require.Equal(t, step.reason, latest.Probe.Reason)
			require.Len(t, latest.Probe.Rounds, int(step.rounds))
			require.EqualValues(t, 12*step.rounds, latest.Probe.ObservedTokens)
			require.Equal(t, callsBefore, calls.Load(), "no retries or probes on reads")
			require.NotContains(t, result.Body.String(), "fc_fixture")
		}
		require.Zero(t, invalid.Load())
		_, err = db.ExecContext(ctx, `DELETE FROM scheduled_test_results WHERE plan_id=$1`, plan.ID)
		require.NoError(t, err)
		require.Equal(t, "not_observed", readSource(t).Results[0].ToolCall.Status)
		var billed int64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs WHERE account_id=$1`, account.ID).Scan(&billed))
		require.Zero(t, billed, "tool monitoring never enters downstream usage")
	})
}
