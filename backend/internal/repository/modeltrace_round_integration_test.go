//go:build integration

package repository_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/modeltrace"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestModelTraceRoundPostgresHTTPRouteChangeAndRecovery(t *testing.T) {
	for _, protocol := range []string{"responses", "generate_content"} {
		t.Run(protocol, func(t *testing.T) { testModelTraceRoundPostgresHTTPRouteChangeAndRecovery(t, protocol) })
	}
}

func testModelTraceRoundPostgresHTTPRouteChangeAndRecovery(t *testing.T, protocol string) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	var calls atomic.Int32
	var rejected atomic.Int32
	var supplierWrite atomic.Bool
	var updateError atomic.Pointer[error]
	var accountID int64
	numbers := strings.Repeat("17,83,247,", 100)
	encoded, err := json.Marshal(numbers)
	require.NoError(t, err)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		valid := r.URL.Path == "/v1/responses" && r.Header.Get("Authorization") == "Bearer modeltrace-private-fixture"
		if protocol == "generate_content" {
			valid = r.URL.Path == "/v1beta/models/gemini-3-pro-preview:streamGenerateContent" && r.URL.RawQuery == "alt=sse" && r.Header.Get("X-Goog-Api-Key") == "modeltrace-private-fixture" && r.Header.Get("Authorization") == ""
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["systemInstruction"] != nil {
				valid = false
			}
		}
		if !valid {
			rejected.Add(1)
			http.Error(w, "unexpected local fixture request", 400)
			return
		}
		if supplierWrite.CompareAndSwap(true, false) {
			_, err := db.ExecContext(r.Context(), `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"modeltrace-private-replaced"') WHERE id=$1`, accountID)
			if err != nil {
				updateError.Store(&err)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if protocol == "generate_content" {
			_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":"+string(encoded)+"}]},\"finishReason\":\"STOP\"}]}\n\ndata: {\"usageMetadata\":{\"promptTokenCount\":4,\"candidatesTokenCount\":3,\"totalTokenCount\":7}}\n\n")
			return
		}
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":"+string(encoded)+"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":3,\"total_tokens\":7}}}\n\n")
	}))
	t.Cleanup(server.Close)
	accounts := repository.NewAccountRepository(client, db, nil)
	account := &service.Account{Name: "fingerprint-round", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 2,
		Credentials: map[string]any{"base_url": server.URL, "api_key": "modeltrace-private-fixture", "model_mapping": map[string]any{"public-model": "gpt-6-astra"}}}
	if protocol == "generate_content" {
		account.Platform = service.PlatformGemini
		account.Credentials["model_mapping"] = map[string]any{"public-model": "gemini-3-pro-preview"}
	}
	require.NoError(t, accounts.Create(ctx, account))
	accountID = account.ID
	cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
	budget := repository.NewMonitoringProbeBudgetRepository(db)
	policy := service.DefaultMonitoringProbeBudgetSettings()
	policy.Enabled = true
	policy.RecoveryReservePercent = 0
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	tests := service.NewAccountTestService(accounts, nil, nil, nil, nil, repository.NewHTTPUpstream(cfg), cfg, nil)
	tests.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(budget))
	run := func() service.ModelTraceResult {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
		require.NoError(t, tests.TestModelTraceAccountConnection(c, accountID, "public-model", ""))
		for _, secret := range []string{"modeltrace-private-fixture", "modeltrace-private-replaced", "fingerprint\""} {
			require.NotContains(t, rec.Body.String(), secret)
		}
		for _, line := range strings.Split(rec.Body.String(), "\n") {
			raw, ok := strings.CutPrefix(line, "data:")
			if !ok {
				continue
			}
			var event struct {
				Type string          `json:"type"`
				Data json.RawMessage `json:"data"`
			}
			if json.Unmarshal([]byte(raw), &event) == nil && event.Type == "modeltrace_complete" {
				var result service.ModelTraceResult
				require.NoError(t, json.Unmarshal(event.Data, &result))
				return result
			}
		}
		t.Fatal("completed fingerprint evidence was not returned")
		return service.ModelTraceResult{}
	}
	supplierWrite.Store(true)
	changed := run()
	require.Nil(t, updateError.Load())
	require.EqualValues(t, 1, calls.Load())
	require.Nil(t, changed.Analysis)
	require.Equal(t, "route_changed", changed.Assessment.Reason)
	require.Equal(t, "unknown", changed.Assessment.Identity)
	require.False(t, changed.Assessment.Dispatchable)
	firstBudget, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, firstBudget.DayUsed)
	require.EqualValues(t, 7, firstBudget.DayTokens)
	require.Zero(t, firstBudget.ActiveRequests)
	_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"modeltrace-private-fixture"') WHERE id=$1`, accountID)
	require.NoError(t, err)
	recovered := run()
	require.EqualValues(t, 4, calls.Load())
	require.Zero(t, rejected.Load(), "count all physical sends, including an invalid changed credential")
	require.Equal(t, "complete", recovered.Status)
	require.Equal(t, "configuration_consistent", recovered.Assessment.RouteContinuity)
	require.Equal(t, "unknown", recovered.Assessment.Identity)
	require.False(t, recovered.Assessment.Dispatchable)
	if protocol == "generate_content" {
		require.Equal(t, "model_not_in_bank", recovered.Assessment.Reason)
		require.Equal(t, "not_comparable", recovered.Assessment.CandidateAlignment)
		require.Equal(t, "not_covered", recovered.Assessment.LibraryCoverage)
		require.NotNil(t, recovered.Scope, "manual diagnosis retains the actual Gemini wire scope, not an inferred protocol")
		require.Equal(t, "gemini_http", recovered.Scope.Protocol)
		require.Equal(t, "gemini-3-pro-preview", recovered.Scope.Model)
		require.Equal(t, "unspecified", recovered.Scope.ReasoningEffort)
		for _, sample := range recovered.Samples {
			require.Equal(t, recovered.Scope, sample.Scope)
		}
		if fixture := os.Getenv("SUB2API_TEST_GEMINI_MODELTRACE_MANUAL"); fixture != "" {
			raw, encodeErr := json.Marshal(map[string]any{"changed": changed, "recovered": recovered})
			require.NoError(t, encodeErr)
			require.NoError(t, os.WriteFile(fixture, raw, 0600))
		}
	}
	if fixture := os.Getenv("SUB2API_TEST_MODELTRACE_FIXTURE"); fixture != "" && protocol == "responses" {
		data, err := json.Marshal(map[string]any{"changed": changed, "recovered": recovered})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(fixture, data, 0600))
	}
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 4, summary.DayUsed)
	require.EqualValues(t, 28, summary.DayTokens)
	require.Zero(t, summary.ActiveRequests)
	var usage, memberships int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&usage))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_groups`).Scan(&memberships))
	require.Zero(t, usage)
	require.Zero(t, memberships)
}

func TestModelTraceScheduledPostgresHistoryBudgetAndRouteRecovery(t *testing.T) {
	for _, protocol := range []string{"responses_http", "responses_ws_v2"} {
		t.Run(protocol, func(t *testing.T) { testModelTraceScheduledPostgresHistoryBudgetAndRouteRecovery(t, protocol) })
	}
}

func testModelTraceScheduledPostgresHistoryBudgetAndRouteRecovery(t *testing.T, protocol string) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	var calls, invalid atomic.Int32
	var handshakes atomic.Int32
	var changeGroup atomic.Bool
	var referenceMode atomic.Bool
	var referenceCalls atomic.Int32
	rawReference, err := os.ReadFile("../pkg/modeltrace/testdata/astra-reference.json")
	require.NoError(t, err)
	var reference struct {
		Outputs []modeltrace.Output `json:"outputs"`
	}
	require.NoError(t, json.Unmarshal(rawReference, &reference))
	var accountID int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tenant/v1/responses" || r.Header.Get("Authorization") != "Bearer scheduled-fingerprint-fixture" || r.Header.Get(service.APIKeyGroupHeader) != "42" {
			invalid.Add(1)
			http.Error(w, "invalid local fixture request", http.StatusBadRequest)
			return
		}
		respond := func() (string, bool) {
			calls.Add(1)
			if changeGroup.CompareAndSwap(true, false) {
				_, err := db.ExecContext(r.Context(), `UPDATE accounts SET credentials=jsonb_set(credentials,'{header_overrides,X-Sub2API-Group-ID}','"43"') WHERE id=$1`, accountID)
				if err != nil {
					invalid.Add(1)
				}
			}
			answer := strings.Repeat("17,83,247,", 100)
			if referenceMode.Load() {
				index := int(referenceCalls.Add(1)) - 1
				if index >= len(reference.Outputs) {
					invalid.Add(1)
					return "", false
				}
				answer = reference.Outputs[index].Text
			}
			text, _ := json.Marshal(answer)
			return string(text), true
		}
		if protocol == "responses_ws_v2" {
			if r.Method != http.MethodGet {
				invalid.Add(1)
				http.Error(w, "unexpected HTTP fallback", http.StatusBadRequest)
				return
			}
			handshakes.Add(1)
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			for {
				_, raw, err := conn.Read(r.Context())
				if err != nil {
					return
				}
				var payload map[string]any
				if json.Unmarshal(raw, &payload) != nil || payload["type"] != "response.create" || payload["model"] != "gpt-6-astra" || payload["max_output_tokens"] != float64(4096) {
					invalid.Add(1)
					return
				}
				for _, key := range []string{"instructions", "tools", "tool_choice", "temperature", "previous_response_id", "generate"} {
					if _, exists := payload[key]; exists {
						invalid.Add(1)
						return
					}
				}
				text, ok := respond()
				if !ok {
					return
				}
				if err = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.output_text.delta","delta":`+text+`}`)); err != nil {
					return
				}
				terminal := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_mt_%d","status":"completed","model":"gpt-6-astra","usage":{"input_tokens":4,"output_tokens":3}}}`, calls.Load())
				if err = conn.Write(r.Context(), coderws.MessageText, []byte(terminal)); err != nil {
					return
				}
			}
		}
		text, ok := respond()
		if !ok {
			http.Error(w, "extra reference request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%s}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":3,\"total_tokens\":7}}}\n\n", text)
	}))
	t.Cleanup(server.Close)
	accounts := repository.NewAccountRepository(client, db, nil)
	account := &service.Account{Name: "scheduled-fingerprint", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: protocol == "responses_ws_v2", Concurrency: 2,
		Credentials: map[string]any{"base_url": server.URL + "/tenant", "api_key": "scheduled-fingerprint-fixture", "model_mapping": map[string]any{"public-model": "gpt-6-astra"}, "header_override_enabled": true, "header_overrides": map[string]any{service.APIKeyGroupHeader: "42"}},
		Extra:       map[string]any{"manual_note": "preserve me"}}
	if protocol == "responses_ws_v2" {
		account.Extra["responses_websockets_v2_enabled"] = true
	}
	require.NoError(t, accounts.Create(ctx, account))
	accountID = account.ID
	row := func() string {
		var raw string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, accountID).Scan(&raw))
		return raw
	}
	// A source registry entry binds the exact key, fixed supplier group and
	// public alias. Reading it consumes this same history, never another probe.
	var sourceGroup int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('fingerprint-source','openai') RETURNING id`).Scan(&sourceGroup))
	_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, accountID, sourceGroup)
	require.NoError(t, err)
	quoteAt, fresh := time.Now().UTC().Add(-time.Second), time.Now().UTC().Add(time.Hour)
	declaration := map[string]any{"schema_version": 1, "source_version": "fingerprint-fixture", "observed_at": quoteAt, "expires_at": fresh,
		"entries": []any{map[string]any{"model": "public-model", "protocol": protocol, "service_tier": "unspecified", "reasoning_effort": "low", "context": "all", "group_rate_applies": true}}}
	snapshot := service.UpstreamBillingProbeSnapshot{Status: "ok", LastAttemptAt: quoteAt, ReceivedAt: &quoteAt, FreshUntil: &fresh,
		Data: map[string]any{"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "selected_group_id": "42", "resolved_rate_multiplier": 0.5, "peak_rate_enabled": false, "observed_at": quoteAt.Format(time.RFC3339Nano), "rate_applicability": declaration}}
	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe}',$2) WHERE id=$1`, accountID, string(raw))
	require.NoError(t, err)
	channel := repository.NewChannelRepository(db)
	sources := assertions.Type[service.ProcurementSourceMappingRepository](t, channel)
	preview := assertions.Type[service.ProcurementCatalogRepository](t, channel)
	mapping, err := sources.CreateProcurementSourceMapping(ctx, domain.ProcurementSourceMappingCommand{Version: 1, SiteCode: "fingerprint-source", SiteName: "Fingerprint source", Platform: "openai", ExternalGroupID: "42", LocalGroupID: sourceGroup, AccountID: accountID, Confirm: true})
	require.NoError(t, err)
	command := &service.ProcurementPreviewCommand{SourceMapping: &service.ProcurementSourceObservationSelection{ID: mapping.ID, Revision: mapping.Revision, GroupRevision: mapping.SourceGroupRevision, SiteRevision: mapping.SiteRevision},
		Requests: []service.ProfitPreviewRequestScope{{AccountID: accountID, PublicModel: "public-model", Scope: service.AvailabilityRequestScope{Version: 2, Protocol: protocol, Model: "public-model", Stream: true, Capability: "text", ServiceTier: "unspecified", ReasoningEffort: "low"}}}}
	readTrend := func() *service.ProcurementPerformanceObservation {
		t.Helper()
		view, readErr := preview.PreviewProcurementClassification(ctx, command)
		require.NoError(t, readErr)
		require.Len(t, view.Results, 1)
		return view.Results[0].Performance
	}
	readSource := func() *service.ProcurementModelTraceObservation {
		t.Helper()
		view, readErr := preview.PreviewProcurementClassification(ctx, command)
		require.NoError(t, readErr)
		require.Len(t, view.Results, 1)
		require.Equal(t, "not_evaluated", view.Results[0].Qualification)
		return view.Results[0].ModelTrace
	}
	require.Equal(t, "not_observed", readSource().Status)
	before := row()
	cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3
	budget := repository.NewMonitoringProbeBudgetRepository(db)
	policy := service.DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RecoveryReservePercent, policy.TokensPerDay = true, 0, 1
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	newTester := func() *service.AccountTestService {
		accounts := repository.NewAccountRepository(client, db, nil)
		upstream := repository.NewHTTPUpstream(cfg)
		tests := service.NewAccountTestService(accounts, nil, nil, nil, nil, upstream, cfg, nil)
		if protocol == "responses_ws_v2" {
			gateway := service.NewOpenAIGatewayService(accounts, nil, nil, nil, nil, nil, nil, nil, cfg, nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil)
			t.Cleanup(gateway.CloseOpenAIWSPool)
			t.Cleanup(gateway.StopOpenAICodexTicketHarvester)
			tests.SetOpenAIGatewayService(gateway)
		}
		tests.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(repository.NewMonitoringProbeBudgetRepository(db)))
		return tests
	}
	plans, results := repository.NewScheduledTestPlanRepository(db), repository.NewScheduledTestResultRepository(db)
	scheduled := service.NewScheduledTestService(plans, results)
	h := admin.NewScheduledTestHandler(scheduled)
	router := gin.New()
	router.POST("/plans", h.Create)
	router.PUT("/plans/:id", h.Update)
	router.GET("/plans/:id/results/:resultID", h.GetResult)
	request := func(method, path string, payload any) *httptest.ResponseRecorder {
		var body io.Reader
		if payload != nil {
			raw, encodeErr := json.Marshal(payload)
			require.NoError(t, encodeErr)
			body = strings.NewReader(string(raw))
		}
		req := httptest.NewRequest(method, path, body)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	input := map[string]any{"account_id": accountID, "model_id": "public-model", "enabled": false, "cron_expression": "0 0 1 1 *", "max_results": 20,
		"pelican_config": &service.PelicanTestConfig{QuestionKind: service.ModelTraceQuestionKind, ParallelCount: 1, ReasoningEffort: "low", ModelTrace: &service.ModelTraceProbeSettings{Version: 1, EvidenceValidForSeconds: 3600},
			ModelTraceResult: &service.ModelTraceResult{Status: "complete"}}}
	if protocol == "responses_ws_v2" {
		input["pelican_config"].(*service.PelicanTestConfig).ModelTrace.Version = 2
	}
	created := request(http.MethodPost, "/plans", input)
	require.Equal(t, http.StatusOK, created.Code, created.Body.String())
	var plan service.ScheduledTestPlan
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &plan))
	require.Nil(t, plan.PelicanConfig.ModelTraceResult, "rule writes strip caller-supplied evidence")
	require.Zero(t, calls.Load())
	first, err := newTester().RunPelicanBackground(ctx, accountID, plan.ModelID, plan.PelicanConfig)
	require.NoError(t, err)
	require.Equal(t, "skipped", first.Status, "%s: %+v", first.ErrorMessage, first.PelicanConfig.ModelTraceResult.Assessment)
	require.NotNil(t, first.BudgetDeferral)
	require.EqualValues(t, 1, calls.Load(), "actual usage may overshoot, but remaining challenges stop")
	require.NoError(t, scheduled.SaveResult(ctx, plan.ID, 20, first))
	policy.TokensPerDay = 1000
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	enabled := request(http.MethodPut, fmt.Sprintf("/plans/%d", plan.ID), map[string]any{"enabled": true})
	require.Equal(t, http.StatusOK, enabled.Code, enabled.Body.String())
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET next_run_at=now()-interval '1 minute' WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	runner := service.NewScheduledTestRunnerService(plans, scheduled, newTester(), nil, cfg)
	t.Cleanup(runner.Stop)
	runner.Start()
	require.Eventually(t, func() bool {
		current, loadErr := plans.GetByID(ctx, plan.ID)
		return loadErr == nil && current.LastRunAt != nil && current.RunningUntil == nil
	}, 75*time.Second, 50*time.Millisecond)
	runner.Stop()
	history, err := results.ListByPlanID(ctx, plan.ID, 20)
	require.NoError(t, err)
	require.Len(t, history, 2)
	last := history[0]
	require.Equal(t, "complete", last.PelicanConfig.ModelTraceResult.Status)
	require.NotNil(t, last.PelicanConfig.ModelTraceResult.Scope)
	require.Equal(t, protocol, last.PelicanConfig.ModelTraceResult.Scope.Protocol)
	var proof int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COALESCE((pelican_config->'_quality_observed_route'->>'version')::int,0) FROM scheduled_test_results WHERE id=$1`, last.ID).Scan(&proof))
	require.Equal(t, service.QualityRouteEvidenceVersion, proof)
	read := func() *service.ScheduledTestResult {
		w := request(http.MethodGet, fmt.Sprintf("/plans/%d/results/%d", plan.ID, last.ID), nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		for _, private := range []string{"scheduled-fingerprint-fixture", "_quality_observed_route", "measurement_hash", "fingerprint\"", "这是一次独立"} {
			require.NotContains(t, w.Body.String(), private)
		}
		var result service.ScheduledTestResult
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
		return &result
	}
	detail := read()
	require.Equal(t, "matching", detail.ModelTraceValidity.Route.Status, "%+v", detail.ModelTraceValidity)
	require.Equal(t, "unknown", detail.ModelTraceValidity.Identity)
	require.Equal(t, "unknown", detail.ModelTraceValidity.State, "a repetitive local sequence is not a certified model")
	linked := readSource()
	require.NotNil(t, linked)
	require.Equal(t, "historical", linked.Status)
	require.Equal(t, "matching", linked.ScopeStatus)
	require.Equal(t, "matching", linked.Validity.Route.Status)
	require.Equal(t, last.ID, linked.ResultID)
	trend := readTrend()
	require.Equal(t, "ready", trend.Status)
	require.Len(t, trend.Points, 1)
	require.Equal(t, "modeltrace", trend.Points[0].Kind)
	require.Equal(t, "unknown", trend.Points[0].State, "a complete call alone is not a match")
	require.EqualValues(t, 4, calls.Load(), "reading source history makes no supplier calls")
	command.Requests[0].Scope.Stream = false
	require.Equal(t, "different", readSource().ScopeStatus)
	require.Empty(t, readTrend().Points)
	command.Requests[0].Scope.Stream = true
	command.SourceMapping.Revision++
	require.Nil(t, readSource(), "a changed source registration retains no linked conclusion")
	command.SourceMapping.Revision--
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET running_until=clock_timestamp()+interval '1 minute' WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	require.Equal(t, "measurement_running", read().ModelTraceValidity.Reason)
	require.Equal(t, "measurement_running", readSource().Validity.Reason)
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET running_until=NULL WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	require.Empty(t, detail.PelicanConfig.ModelTraceResult.Samples[0].Text)
	require.Equal(t, before, row(), "diagnostics preserve the original account scheduling state")
	_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"replaced-fixture"') WHERE id=$1`, accountID)
	require.NoError(t, err)
	require.Equal(t, "changed", read().ModelTraceValidity.Route.Status)
	require.Nil(t, readSource(), "source route invalidation also withdraws linked evidence")
	require.Nil(t, readTrend())
	_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"scheduled-fingerprint-fixture"') WHERE id=$1`, accountID)
	require.NoError(t, err)
	require.Equal(t, "matching", read().ModelTraceValidity.Route.Status)
	require.Equal(t, "matching", readSource().ScopeStatus)
	paused := request(http.MethodPut, fmt.Sprintf("/plans/%d", plan.ID), map[string]any{"enabled": false})
	require.Equal(t, http.StatusOK, paused.Code)
	require.Equal(t, "rule_paused", read().ModelTraceValidity.Reason)
	// A later failed attempt on this model withdraws the earlier diagnostic;
	// detail and source readers must not search backwards for a green result.
	later := *first
	later.ID, later.PlanID, later.StartedAt, later.FinishedAt = 0, plan.ID, time.Now().UTC(), time.Now().UTC()
	require.NoError(t, scheduled.SaveResult(ctx, plan.ID, 20, &later))
	require.Equal(t, "measurement_superseded", read().ModelTraceValidity.Reason)
	require.Equal(t, "partial", readSource().Run.Status)
	require.Equal(t, "unknown", readSource().Validity.State)
	changeGroup.Store(true)
	changed, err := newTester().RunPelicanBackground(ctx, accountID, plan.ModelID, plan.PelicanConfig)
	require.NoError(t, err)
	require.Equal(t, "route_changed", changed.PelicanConfig.ModelTraceResult.Assessment.Reason)
	require.Nil(t, changed.PelicanConfig.ModelTraceResult.Analysis)
	require.EqualValues(t, 5, calls.Load(), "a fixed group change stops all remaining challenges")
	// Exercise a positive persisted v6 conclusion with the pinned public
	// reference answers. This proves behavior plumbing, not provider accuracy.
	_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{header_overrides,X-Sub2API-Group-ID}','"42"') WHERE id=$1`, accountID)
	require.NoError(t, err)
	restored := row()
	enabled = request(http.MethodPut, fmt.Sprintf("/plans/%d", plan.ID), map[string]any{"enabled": true})
	require.Equal(t, http.StatusOK, enabled.Code)
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET next_run_at=now()-interval '1 minute',last_run_at=NULL WHERE id=$1`, plan.ID)
	require.NoError(t, err)
	referenceMode.Store(true)
	positiveRunner := service.NewScheduledTestRunnerService(plans, scheduled, newTester(), nil, cfg)
	t.Cleanup(positiveRunner.Stop)
	positiveRunner.Start()
	require.Eventually(t, func() bool {
		current, loadErr := plans.GetByID(ctx, plan.ID)
		return loadErr == nil && current.LastRunAt != nil && current.RunningUntil == nil
	}, 75*time.Second, 50*time.Millisecond)
	positiveRunner.Stop()
	history, err = results.ListByPlanID(ctx, plan.ID, 20)
	require.NoError(t, err)
	last = history[0]
	detail = read()
	require.Equal(t, "consistent", detail.ModelTraceValidity.State, "%+v", detail.ModelTraceValidity)
	require.Equal(t, "fingerprint_consistent", detail.ModelTraceValidity.Reason)
	require.Equal(t, "unknown", detail.ModelTraceValidity.Identity)
	require.False(t, detail.PelicanConfig.ModelTraceResult.Assessment.Dispatchable)
	require.Equal(t, "consistent", readSource().Validity.State)
	trend = readTrend()
	require.Len(t, trend.Points, 2)
	require.Equal(t, "pass", trend.Points[1].State)
	require.Equal(t, restored, row(), "positive behavioral evidence still preserves manual account state")
	var stored string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT pelican_config::text FROM scheduled_test_results WHERE id=$1`, last.ID).Scan(&stored))
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_results SET pelican_config=jsonb_set(pelican_config,'{modeltrace_result,analysis,used_outputs}','1') WHERE id=$1`, last.ID)
	require.NoError(t, err)
	require.Equal(t, "unknown", read().ModelTraceValidity.State)
	require.Equal(t, "unknown", readTrend().Points[1].State)
	require.Equal(t, "invalid_route_evidence", read().ModelTraceValidity.Route.Reason)
	_, err = db.ExecContext(ctx, `UPDATE scheduled_test_results SET pelican_config=$2::jsonb WHERE id=$1`, last.ID, stored)
	require.NoError(t, err)
	require.Equal(t, "consistent", read().ModelTraceValidity.State, "exact private evidence recovers after a transient invalid read")
	require.EqualValues(t, 8, calls.Load())
	require.Zero(t, invalid.Load())
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 8+handshakes.Load(), summary.DayUsed)
	require.EqualValues(t, 56, summary.DayTokens)
	require.Zero(t, summary.ActiveRequests)
	require.Zero(t, summary.UsagePending)
	var usage, memberships int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&usage))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_groups`).Scan(&memberships))
	require.Zero(t, usage)
	require.Equal(t, 1, memberships, "detection preserves the original source relationship")
	if protocol == "responses_ws_v2" {
		_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, accountID)
		require.NoError(t, err)
		pausedRow, sent := row(), calls.Load()
		blocked, err := newTester().RunPelicanBackground(ctx, accountID, plan.ModelID, plan.PelicanConfig)
		require.NoError(t, err)
		require.NotEqual(t, "success", blocked.Status, "native diagnostics must not bypass the gateway's manual pause")
		require.Equal(t, sent, calls.Load(), "a manually paused native route sends no generation")
		require.Equal(t, pausedRow, row(), "a diagnostic cannot recover a manual pause")
		_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=true WHERE id=$1`, accountID)
		require.NoError(t, err)
	}
	if path := os.Getenv("SUB2API_TEST_MODELTRACE_SCHEDULED_FIXTURE"); path != "" {
		if protocol == "responses_ws_v2" {
			path = strings.TrimSuffix(path, ".json") + "-ws.json"
		}
		view, readErr := preview.PreviewProcurementClassification(ctx, command)
		require.NoError(t, readErr)
		raw, encodeErr := json.Marshal(map[string]any{"detail": detail, "plan": plan, "source": view, "mapping": mapping, "command": command})
		require.NoError(t, encodeErr)
		require.NoError(t, os.WriteFile(path, raw, 0600))
	}
}

func TestModelTraceScheduledNativeProtocolsPostgres(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	var calls, invalid atomic.Int32
	text, err := json.Marshal(strings.Repeat("17,83,247,", 100))
	require.NoError(t, err)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer protocol-fixture" && r.Header.Get("X-Api-Key") != "protocol-fixture" {
			invalid.Add(1)
			http.Error(w, "invalid local identity", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch r.URL.Path {
		case "/v1/responses":
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%s}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":3}}}\n\n", text)
		case "/v1/chat/completions":
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":3}}\n\ndata: [DONE]\n\n", text)
		case "/v1/messages":
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				invalid.Add(1)
				http.Error(w, "invalid local request body", http.StatusBadRequest)
				return
			}
			if speed, exists := body["speed"]; exists && speed != "standard" && speed != "fast" {
				invalid.Add(1)
				http.Error(w, "invalid local speed", http.StatusBadRequest)
				return
			}
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"message_start\",\"message\":{\"role\":\"assistant\",\"usage\":{\"input_tokens\":4}}}\n\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":%s}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\ndata: {\"type\":\"message_stop\"}\n\n", text)
		default:
			invalid.Add(1)
		}
	}))
	t.Cleanup(server.Close)
	accounts := repository.NewAccountRepository(client, db, nil)
	plans, results := repository.NewScheduledTestPlanRepository(db), repository.NewScheduledTestResultRepository(db)
	scheduled := service.NewScheduledTestService(plans, results)
	type expected struct {
		plan     *service.ScheduledTestPlan
		protocol string
	}
	var saved []expected
	var messagesAccount int64
	for _, protocol := range []string{"responses_http", "chat_http", "messages_http", "gemini_http", "messages_standard", "messages_fast"} {
		speed := ""
		a := &service.Account{Name: protocol, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Concurrency: 1,
			Credentials: map[string]any{"base_url": server.URL, "api_key": "protocol-fixture", "model_mapping": map[string]any{"public-model": "gpt-6-astra"}}}
		if protocol == "chat_http" {
			a.Extra = map[string]any{"openai_responses_supported": false}
		}
		if strings.HasPrefix(protocol, "messages_") {
			a.Platform = service.PlatformAnthropic
			a.Credentials["model_mapping"] = map[string]any{"public-model": "claude-sonnet-4-6"}
			if protocol != "messages_http" {
				speed = strings.TrimPrefix(protocol, "messages_")
			}
		}
		if protocol == "gemini_http" {
			a.Platform = service.PlatformGemini
			a.Credentials["model_mapping"] = map[string]any{"public-model": "gemini-3-pro-preview"}
		}
		require.NoError(t, accounts.Create(ctx, a))
		if protocol == "messages_http" {
			messagesAccount = a.ID
		}
		plan, createErr := scheduled.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: a.ID, ModelID: "public-model", Enabled: true, CronExpression: "0 0 1 1 *", MaxResults: 10,
			PelicanConfig: &service.PelicanTestConfig{QuestionKind: service.ModelTraceQuestionKind, ParallelCount: 1, ReasoningEffort: "low", MessagesSpeed: speed, ModelTrace: &service.ModelTraceProbeSettings{Version: 1, EvidenceValidForSeconds: 3600}}})
		require.NoError(t, createErr)
		saved = append(saved, expected{plan, protocol})
		_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET next_run_at=now()-interval '1 minute' WHERE id=$1`, plan.ID)
		require.NoError(t, err)
	}
	for _, speed := range []string{"", "standard", "fast"} {
		plan, createErr := scheduled.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: messagesAccount, ModelID: "public-model", Enabled: true, CronExpression: "0 0 1 1 *", MaxResults: 10,
			PelicanConfig: &service.PelicanTestConfig{QuestionKind: "candy", Prompt: "bounded question", ParallelCount: 1, ReasoningEffort: "low", MessagesSpeed: speed, Availability: &service.AvailabilityPolicy{ValidForSeconds: 3600}}})
		require.NoError(t, createErr)
		saved = append(saved, expected{plan, "availability_" + speed})
		_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET next_run_at=now()-interval '1 minute' WHERE id=$1`, plan.ID)
		require.NoError(t, err)
	}
	cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowPrivateHosts: true, AllowInsecureHTTP: true}}}
	budget := repository.NewMonitoringProbeBudgetRepository(db)
	policy := service.DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RecoveryReservePercent = true, 0
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	tester := service.NewAccountTestService(accounts, nil, nil, nil, nil, repository.NewHTTPUpstream(cfg), cfg, nil)
	tester.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(budget))
	runner := service.NewScheduledTestRunnerService(plans, scheduled, tester, nil, cfg)
	t.Cleanup(runner.Stop)
	for _, item := range saved {
		// The native same-account lease deliberately skips concurrent due
		// plans. Drive the original claim/execute/finish sequentially rather
		// than waiting three wall-clock minutes for this isolated fixture.
		due, loadErr := plans.GetByID(ctx, item.plan.ID)
		require.NoError(t, loadErr)
		require.True(t, runner.RunQuotaScheduledPlanForTesting(ctx, due), "original claim for %s", item.protocol)
		current, loadErr := plans.GetByID(ctx, item.plan.ID)
		require.NoError(t, loadErr)
		require.NotNil(t, current.LastRunAt)
		require.Nil(t, current.RunningUntil)
	}
	runner.Stop()
	for _, item := range saved {
		history, readErr := results.ListByPlanID(ctx, item.plan.ID, 10)
		require.NoError(t, readErr)
		require.Len(t, history, 1)
		detail, readErr := repository.NewScheduledTestResultRepository(db).GetResult(ctx, item.plan.ID, history[0].ID)
		require.NoError(t, readErr)
		if strings.HasPrefix(item.protocol, "availability_") {
			require.Equal(t, "success", detail.Status)
			require.Equal(t, strings.TrimPrefix(item.protocol, "availability_"), detail.PelicanConfig.AvailabilityResult.Scope.Speed)
			continue
		}
		run := detail.PelicanConfig.ModelTraceResult
		if item.protocol == "gemini_http" {
			require.Equal(t, "skipped", detail.Status)
			require.Equal(t, "model_not_in_bank", detail.ErrorMessage)
			require.Empty(t, run.Samples)
			require.Nil(t, run.Scope)
			require.Equal(t, "model_not_in_bank", detail.ModelTraceValidity.Reason)
			require.Equal(t, "unknown", detail.ModelTraceValidity.State)
			require.Nil(t, detail.ModelTraceValidity.ValidUntil)
			if fixture := os.Getenv("SUB2API_TEST_GEMINI_MODELTRACE_SCHEDULED"); fixture != "" {
				raw, encodeErr := json.Marshal(detail)
				require.NoError(t, encodeErr)
				for _, private := range []string{"protocol-fixture", "_quality_observed_route", "measurement_hash"} {
					require.NotContains(t, string(raw), private)
				}
				require.NoError(t, os.WriteFile(fixture, raw, 0600))
			}
			continue
		}
		require.Equal(t, "complete", run.Status)
		require.NotNil(t, run.Scope, item.protocol)
		if item.protocol == "messages_standard" || item.protocol == "messages_fast" {
			require.Equal(t, "messages_http", run.Scope.Protocol)
			require.Equal(t, strings.TrimPrefix(item.protocol, "messages_"), run.Scope.Speed)
			require.Equal(t, 6, run.Scope.Version)
			require.Equal(t, run.Scope.Speed, detail.PelicanConfig.MessagesSpeed)
			if fixture := os.Getenv("SUB2API_TEST_MESSAGES_SPEED_FINGERPRINT"); fixture != "" && item.protocol == "messages_fast" {
				raw, encodeErr := json.Marshal(detail)
				require.NoError(t, encodeErr)
				require.NoError(t, os.WriteFile(fixture, raw, 0600))
			}
		} else {
			require.Equal(t, item.protocol, run.Scope.Protocol)
		}
		require.Equal(t, "matching", detail.ModelTraceValidity.Route.Status)
		require.Equal(t, "unknown", detail.ModelTraceValidity.Identity)
		require.Equal(t, "unknown", detail.ModelTraceValidity.State)
	}
	require.EqualValues(t, 18, calls.Load())
	require.Zero(t, invalid.Load())
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 18, summary.DayUsed)
	require.EqualValues(t, 126, summary.DayTokens)
	require.Zero(t, summary.ActiveRequests)
	account, err := accounts.GetByID(ctx, messagesAccount)
	require.NoError(t, err)
	var reports []*service.AvailabilityReport
	require.Eventually(t, func() bool {
		reports, err = plans.ReadAccountAvailability(ctx, account)
		if err != nil {
			return false
		}
		for _, report := range reports {
			if report.Configured && (len(report.Models) == 0 || report.Models[0].Status != "pass") {
				return false
			}
		}
		return true
	}, 10*time.Second, 50*time.Millisecond)
	for _, report := range reports {
		if !report.Configured {
			continue
		}
		require.NotNil(t, report.MessagesSpeed)
		scope := report.Models[0].Decision.Scope
		evidence := service.AssessAvailabilityScopeEvidence(account, scope, reports, report.EvaluatedAt)
		require.Equal(t, "pass", evidence.Status)
		require.Equal(t, 1, evidence.RuleCount, "the three speed plans must remain independent on the same account")
	}
}
