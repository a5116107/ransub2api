//go:build unit

package service

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/modeltrace"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

func TestModelTraceScheduledNativeWS(t *testing.T) {
	for _, scenario := range []string{"complete", "prewarm_enabled", "legacy", "failed", "partial", "bad_terminal", "handshake_failed", "key_changed", "transport_changed", "global_transport_changed", "canceled", "budget_handshake", "budget_generation"} {
		t.Run(scenario, func(t *testing.T) {
			var frames, handshakes, httpSends atomic.Int32
			var mutate func()
			text, err := json.Marshal(strings.Repeat("17,83,247,", 110))
			require.NoError(t, err)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					httpSends.Add(1)
					http.Error(w, "not a websocket probe", http.StatusBadRequest)
					return
				}
				handshakes.Add(1)
				if scenario == "handshake_failed" {
					http.Error(w, "local handshake failure", http.StatusBadGateway)
					return
				}
				conn, e := coderws.Accept(w, r, nil)
				if e != nil {
					return
				}
				defer func() { _ = conn.CloseNow() }()
				for {
					_, raw, e := conn.Read(r.Context())
					if e != nil {
						return
					}
					var payload map[string]any
					if json.Unmarshal(raw, &payload) != nil {
						return
					}
					n := frames.Add(1)
					require.Equal(t, "response.create", payload["type"])
					require.Equal(t, "gpt-6-astra", payload["model"])
					require.EqualValues(t, 4096, payload["max_output_tokens"])
					for _, forbidden := range []string{"instructions", "tools", "tool_choice", "temperature", "previous_response_id", "generate"} {
						require.NotContains(t, payload, forbidden)
					}
					if mutate != nil && n == 1 {
						mutate()
					}
					if scenario == "failed" {
						_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"error","error":{"type":"server_error","code":"server_error","message":"local modeltrace failure"}}`))
						return
					}
					if e = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.output_text.delta","delta":`+string(text)+`}`)); e != nil {
						return
					}
					status, event := "completed", "response.completed"
					if scenario == "partial" {
						status, event = "incomplete", "response.incomplete"
					} else if scenario == "bad_terminal" {
						status = "incomplete"
					}
					terminal := fmt.Sprintf(`{"type":%q,"response":{"id":"resp_mt_%d","status":%q,"model":"gpt-6-astra","usage":{"input_tokens":4,"output_tokens":3}}}`, event, n, status)
					if e = conn.Write(r.Context(), coderws.MessageText, []byte(terminal)); e != nil {
						return
					}
				}
			}))
			t.Cleanup(server.Close)
			tests, gateway, account := availabilityWSTestServices(t, server)
			account.Credentials["model_mapping"] = map[string]any{"public-model": "gpt-6-astra", "gpt-6-astra": "wrong-double-map"}
			if scenario == "key_changed" || scenario == "transport_changed" {
				changed := *account
				changed.Credentials, changed.Extra = maps.Clone(account.Credentials), maps.Clone(account.Extra)
				if scenario == "key_changed" {
					changed.Credentials["api_key"] = "changed-after-first"
				} else {
					changed.Extra["responses_websockets_v2_enabled"] = false
				}
				var current atomic.Pointer[Account]
				current.Store(account)
				tests.accountRepo = &modelTraceRepo{read: func() (*Account, error) { return current.Load(), nil }}
				mutate = func() { current.Store(&changed) }
			}
			gateway.cfg.Gateway.OpenAIWS.PrewarmGenerateEnabled = scenario == "prewarm_enabled"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if scenario == "canceled" {
				mutate = cancel
			} else if scenario == "global_transport_changed" {
				mutate = func() { gateway.cfg.Gateway.OpenAIWS.Enabled = false }
			}
			budget := &monitoringBudgetRepoStub{err: &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}}
			if scenario == "budget_handshake" {
				budget.denyAt = 1
			} else if scenario == "budget_generation" {
				budget.denyAt = 2
			}
			tests.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
			cfg := modelTraceScheduledConfig(t)
			cfg.ModelTrace.Version = 2
			if scenario == "legacy" {
				cfg.ModelTrace.Version = 1
			}
			result, e := tests.RunPelicanBackground(ctx, account.ID, "public-model", cfg)
			require.NoError(t, e)
			require.Zero(t, httpSends.Load(), "native WS diagnostics never fall back to HTTP")
			run := result.PelicanConfig.ModelTraceResult
			if scenario == "complete" || scenario == "prewarm_enabled" {
				var errors []string
				for _, sample := range run.Samples {
					errors = append(errors, sample.Error)
				}
				require.Equal(t, "success", result.Status, "reason=%s samples=%v frames=%d", result.ErrorMessage, errors, frames.Load())
				require.EqualValues(t, 3, frames.Load())
				require.True(t, modelTraceCompleteScope(run))
				require.Equal(t, "responses_ws_v2", run.Scope.Protocol)
				plan := &ScheduledTestPlan{AccountID: account.ID, ModelID: "public-model", UpdatedAt: result.StartedAt.Add(-time.Second), PelicanConfig: cfg}
				recordModelTraceRuleEvidence(plan, result)
				require.NotNil(t, result.QualityRouteEvidence)
				require.True(t, result.QualityRouteEvidence.MatchesResult(result))
			} else {
				require.LessOrEqual(t, frames.Load(), int32(1), "no retry or replacement challenge on failure")
				require.LessOrEqual(t, handshakes.Load(), int32(1), "failed samples never redial")
				require.Nil(t, result.QualityRouteEvidence)
				if scenario == "legacy" || strings.HasPrefix(scenario, "budget_") {
					require.Zero(t, frames.Load())
				}
				if scenario == "legacy" || scenario == "budget_handshake" {
					require.Zero(t, handshakes.Load())
				}
			}
			var tokens int64
			for _, usage := range budget.usages {
				tokens += usage.Tokens
			}
			if scenario == "complete" || scenario == "prewarm_enabled" {
				require.EqualValues(t, 21, tokens)
			}
			acquired := len(budget.requests)
			if budget.denyAt > 0 {
				acquired--
			}
			require.Equal(t, acquired, budget.released)
		})
	}
}

func TestModelTraceWSRequestEnvironmentFence(t *testing.T) {
	for _, scenario := range []string{"valid", "prepared", "binding_missing", "instructions", "tools", "tool_choice", "temperature", "previous_response_id", "generate", "max_output_tokens", "model", "key_changed", "account_missing"} {
		t.Run(scenario, func(t *testing.T) {
			account := &Account{ID: 901, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "fixture", "base_url": "https://fixture.invalid"}, Extra: map[string]any{"responses_websockets_v2_enabled": true}}
			gateway := &OpenAIGatewayService{cfg: newOpenAIWSExecutionScopeTestConfig()}
			repo := &modelTraceRepo{account: account}
			svc := &AccountTestService{accountRepo: repo, openaiGatewayService: gateway}
			environment, err := modelTraceEnvironmentForAccount(account, "gpt-6-astra")
			require.NoError(t, err)
			round := &modelTraceRound{service: svc, accountID: account.ID, model: "gpt-6-astra", mappedModel: "gpt-6-astra", fingerprint: AccountRouteFingerprint(account), environment: environment, nativeWS: true}
			ctx := context.WithValue(t.Context(), modelTraceRoundKey{}, round)
			binding := gateway.bindOpenAIWSHandshake(account, round.model, http.Header{"Authorization": {"Bearer fixture"}}, "wss://fixture.invalid/v1/responses")
			payload := map[string]any{"type": "response.create", "model": round.model, "input": "independent sample", "max_output_tokens": 4096}
			switch scenario {
			case "valid", "prepared":
			case "binding_missing":
				binding = nil
			case "model":
				payload["model"] = "another-model"
			case "key_changed":
				changed := *account
				changed.Credentials = maps.Clone(account.Credentials)
				changed.Credentials["api_key"] = "replaced-fixture"
				repo.account = &changed
			case "account_missing":
				repo.account = nil
			default:
				payload[scenario] = 1
			}
			var wire any = payload
			if scenario == "prepared" {
				raw, err := json.Marshal(payload)
				require.NoError(t, err)
				wire = openAIWSPreparedJSON(raw)
			}
			err = validateModelTraceWSRequest(ctx, account, binding, wire)
			if scenario == "valid" || scenario == "prepared" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				require.NotNil(t, round.reason.Load())
			}
			require.NoError(t, validateModelTraceWSRequest(t.Context(), account, nil, wire), "ordinary gateway requests retain their existing behavior")
		})
	}
}

func modelBehaviorAdmissionEvidence(account *Account, scope AvailabilityRequestScope, state string) *QualityScopeEvidence {
	at := time.Now()
	until := at.Add(time.Minute)
	q := &QualityScopeEvidence{Version: 1, Status: "pass", Reason: "all_rules_passed", ModelIdentity: "unknown", EvaluatedAt: at, ValidUntil: &until, RuleCount: 1, ConfirmedRules: 1, Samples: 1, ValidSamples: 1}
	q.ModelBehavior = &ModelBehaviorScopeEvidence{Version: 1, AccountID: account.ID, Scope: &scope, Status: state, Reason: "answer_fingerprint_passed", AnswerState: "pass", FingerprintState: "consistent", FingerprintPlanID: 3, FingerprintResultID: 31, ModelIdentity: "unknown", EvaluatedAt: at, ValidUntil: &until}
	switch state {
	case "fail":
		q.ModelBehavior.Reason, q.ModelBehavior.FingerprintState = "fingerprint_different", "different"
	case "unknown":
		q.ModelBehavior.Reason, q.ModelBehavior.FingerprintState, q.ModelBehavior.ValidUntil = "fingerprint_not_confirmed", "unknown", nil
		q.ModelBehavior.FingerprintPlanID, q.ModelBehavior.FingerprintResultID = 0, 0
	}
	return q
}

func TestProcurementModelBehaviorNativeMessagesScope(t *testing.T) {
	account, _, answer, result, at := modelBehaviorFixture(t)
	account.Platform = PlatformAnthropic
	account.Credentials["model_mapping"] = map[string]any{"public-model": "claude-sonnet-4-6"}
	request, err := http.NewRequest(http.MethodPost, "https://fixture.invalid/v1/messages?beta=true", nil)
	require.NoError(t, err)
	request.Header.Set("Anthropic-Version", "2023-06-01")
	request.Header.Set("Anthropic-Beta", "fixture-options")
	body := []byte(`{"model":"claude-sonnet-4-6","stream":true,"messages":[{"role":"user","content":"fixture"}],"thinking":{"type":"adaptive"},"output_config":{"effort":"high"}}`)
	scope := availabilityScopeForRequest(request, body)
	require.NotNil(t, scope)
	run := result.PelicanConfig.ModelTraceResult
	run.Scope, run.Assessment.MappedModel, run.Analysis.Prediction = scope, scope.Model, scope.Model
	for i := range run.Samples {
		run.Samples[i].Scope, run.Samples[i].MappedModel = scope, scope.Model
		run.Samples[i].Environment.Protocol = "messages"
	}
	result.ModelTraceValidity = AssessModelTraceProbeValidity(result, *run.RuleVersion, true, at, &QualityMeasurementRouteValidity{Status: "matching", Reason: "route_matches"})
	require.Equal(t, "consistent", result.ModelTraceValidity.State, "the scheduled v6 contract already supports native Messages")
	out := AssessModelBehaviorScopeEvidence(account, *scope, answer, result, at)
	require.Equal(t, "pass", out.Status, "native behavior proof must not be checked with the OpenAI-only billing scope grammar")
	answer.ModelBehavior = out
	reader := &modelBehaviorTestReader{read: func(context.Context, *Account, AvailabilityRequestScope) (*QualityScopeEvidence, error) {
		return answer, nil
	}}
	gate := &openAIProfitControlGate{procurementPolicy: modelBehaviorPolicy(), qualityReader: reader}
	require.Empty(t, procurementQualityScopeVetoReason(t.Context(), gate, account, scope))
	require.Equal(t, 1, reader.jointCalls)
	for _, name := range []string{"headers", "tier", "effort", "thinking", "budget", "stream", "model", "openai", "missing_options"} {
		t.Run(name, func(t *testing.T) {
			other := *scope
			switch name {
			case "headers":
				other.ProtocolOptions = strings.Repeat("a", 64)
			case "tier":
				other.ServiceTier = "standard_only"
			case "effort":
				other.ReasoningEffort = "low"
			case "thinking":
				other.ThinkingMode = "disabled"
			case "budget":
				other.ThinkingMode, other.ThinkingBudget = "enabled", 2048
			case "stream":
				other.Stream = false
			case "model":
				other.Model = "another-model"
			case "openai":
				other.Protocol = "responses_http"
			case "missing_options":
				other.ProtocolOptions = ""
			}
			require.Equal(t, "unknown", AssessModelBehaviorScopeEvidence(account, other, answer, result, at).Status)
		})
	}
}

func TestProcurementModelBehaviorNativeMessagesPhysicalSend(t *testing.T) {
	var sends atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		sends.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	account := billingCandidateAccount(t, 901, billingApplicabilityEntry("responses_http", "priority", true))
	account.Platform, account.Extra = PlatformAnthropic, map[string]any{}
	account.Credentials["base_url"] = upstream.URL
	account.Credentials["model_mapping"] = map[string]any{"gpt-fixture": "claude-sonnet-4-6"}
	group := profitControlTestGroup(7, 0, 0)
	group.Platform, group.ProcurementPolicy = PlatformAnthropic, modelBehaviorPolicy()
	group.ProcurementPolicy.SourceGroupIDs = nil
	body := `{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"fixture"}],"stream":true,"thinking":{"type":"adaptive"},"output_config":{"effort":"high"}}`
	build := func(ctx context.Context, text string) *http.Request {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, buildAnthropicMessagesURL(upstream.URL), strings.NewReader(text))
		require.NoError(t, err)
		setAnthropicAPIKeyAuthHeader(req.Header, account, account.GetCredential("api_key"), upstream.URL)
		req.Header.Set("Anthropic-Version", "2023-06-01")
		return req
	}
	observed := availabilityScopeForRequest(build(t.Context(), body), []byte(body))
	require.NotNil(t, observed)
	state := "pass"
	reader := &modelBehaviorTestReader{read: func(_ context.Context, a *Account, _ AvailabilityRequestScope) (*QualityScopeEvidence, error) {
		return modelBehaviorAdmissionEvidence(a, *observed, state), nil
	}}
	gate := &openAIProfitControlGate{groupID: group.ID, platform: group.Platform, threshold: 1, procurementPolicy: procurementAnswerPolicy(), qualityReader: reader, procurementGroup: func(context.Context) (*Group, error) { return group, nil }}
	ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, gate)
	for _, scenario := range []string{"pass", "missing", "different", "headers", "tier", "thinking", "tools", "media", "wrong-key", "pass"} {
		state = "pass"
		text := body
		switch scenario {
		case "missing":
			state = "unknown"
		case "different":
			state = "fail"
		case "tier":
			text = strings.Replace(body, `"stream":true`, `"stream":true,"service_tier":"standard_only"`, 1)
		case "thinking":
			text = strings.Replace(body, `"adaptive"`, `"disabled"`, 1)
		case "tools":
			text = strings.Replace(body, `"stream":true`, `"stream":true,"tools":[{"name":"fixture","input_schema":{"type":"object"}}]`, 1)
		case "media":
			text = strings.Replace(body, `"content":"fixture"`, `"content":[{"type":"image","source":{"type":"url","url":"https://fixture.invalid/image"}}]`, 1)
		}
		req := build(ctx, text)
		if scenario == "headers" {
			req.Header.Set("Anthropic-Beta", "different-options")
		}
		if scenario == "wrong-key" {
			req.Header.Set("X-Api-Key", "different-fixture")
		}
		before := sends.Load()
		guarded, err := guardGatewayUpstreamRequest(req, account, &gatewayFinalAdmissionRepo{latest: account}, &config.Config{})
		if scenario != "pass" {
			require.True(t, IsOpenAITurnAdmissionError(err), "%s: %v", scenario, err)
			require.Nil(t, guarded)
			require.Equal(t, before, sends.Load())
			continue
		}
		require.NoError(t, err)
		response, err := upstream.Client().Do(guarded)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
		require.Equal(t, before+1, sends.Load())
	}
	require.EqualValues(t, 2, sends.Load())
	require.Zero(t, reader.answerCalls, "native sends only use the explicitly enabled joint reader")
	// Disabling the new gate does not quietly broaden the old answer-only mode.
	group.ProcurementPolicy.ModelBehavior = "not_required"
	_, err := guardGatewayUpstreamRequest(build(ctx, body), account, &gatewayFinalAdmissionRepo{latest: account}, &config.Config{})
	require.True(t, IsOpenAITurnAdmissionError(err))
}

func TestProcurementModelBehaviorBothSchedulersPreserveStickyBinding(t *testing.T) {
	for _, engine := range []string{"true", "false"} {
		t.Run(engine, func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
			entry := billingApplicabilityEntry("responses_http", "priority", true)
			first, second := billingCandidateAccount(t, 901, entry), billingCandidateAccount(t, 902, entry)
			cache := &stubGatewayCache{sessionBindings: map[string]int64{"behavior-sticky": first.ID}}
			concurrency := &upstreamCostTrackingConcurrencyCache{loadMap: map[int64]*AccountLoadInfo{first.ID: {AccountID: first.ID}, second.ID: {AccountID: second.ID}}}
			svc := &OpenAIGatewayService{cache: cache, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{*first, *second}}, rateLimitService: newOpenAIAdvancedSchedulerRateLimitService(engine), concurrencyService: NewConcurrencyService(concurrency)}
			group := profitControlTestGroup(7, 0, 0)
			group.ProcurementPolicy = modelBehaviorPolicy()
			group.ProcurementPolicy.SourceGroupIDs = nil
			for _, state := range []string{"fail", "unknown", "pass"} {
				ctx := billingCandidateContext(t, svc, group, `{"model":"gpt-fixture","input":"fixture","service_tier":"priority"}`)
				gate := assertions.Type[*openAIProfitControlGate](t, ctx.Value(openAIProfitControlGateCtxKey{}))
				gate.qualityReader = &modelBehaviorTestReader{read: func(_ context.Context, a *Account, scope AvailabilityRequestScope) (*QualityScopeEvidence, error) {
					current := "pass"
					if a.ID == first.ID {
						current = state
					}
					return modelBehaviorAdmissionEvidence(a, scope, current), nil
				}}
				for _, session := range []string{"", "behavior-sticky"} {
					selected, _, err := svc.SelectAccountWithScheduler(ctx, &group.ID, "", session, "gpt-fixture", nil, OpenAIUpstreamTransportAny, false)
					require.NoError(t, err)
					require.NotNil(t, selected)
					if state != "pass" {
						require.Equal(t, second.ID, selected.Account.ID)
					}
					if selected.ReleaseFunc != nil {
						selected.ReleaseFunc()
					}
				}
				require.Equal(t, first.ID, cache.sessionBindings["behavior-sticky"], "an evidence veto must not destroy the original healthy session's cache affinity")
				require.Zero(t, cache.deletedSessions["behavior-sticky"])
			}
		})
	}
}

func TestProcurementModelBehaviorFinalHTTPAndWSTurns(t *testing.T) {
	var sends atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		sends.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	account := billingCandidateAccount(t, 901, billingApplicabilityEntry("responses_http", "priority", true))
	account.Extra = map[string]any{}
	account.Credentials["base_url"] = upstream.URL
	group := profitControlTestGroup(7, 0, 0)
	group.ProcurementPolicy = modelBehaviorPolicy()
	group.ProcurementPolicy.SourceGroupIDs = nil
	gate := &openAIProfitControlGate{groupID: group.ID, platform: group.Platform, threshold: 1, procurementPolicy: procurementAnswerPolicy(), procurementGroup: func(context.Context) (*Group, error) { return group, nil }}
	state := "pass"
	reader := &modelBehaviorTestReader{read: func(_ context.Context, a *Account, scope AvailabilityRequestScope) (*QualityScopeEvidence, error) {
		q := modelBehaviorAdmissionEvidence(a, scope, state)
		if scope.Protocol == "responses_ws_v2" {
			q.ModelBehavior.Scope.Protocol = "responses_http"
		}
		return q, nil
	}}
	gate.qualityReader = reader
	ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, gate)
	svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: &turnAdmissionRepo{account: account}}
	for _, current := range []string{"pass", "fail", "unknown", "pass"} {
		state = current
		for _, engine := range []string{"openai", "native"} {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, upstream.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-fixture","input":"fixture","service_tier":"priority"}`))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+account.GetCredential("api_key"))
			var guarded *http.Request
			if engine == "openai" {
				guarded, err = svc.guardOpenAIProfitRequest(req, account)
			} else {
				guarded, err = guardGatewayUpstreamRequest(req, account, &gatewayFinalAdmissionRepo{latest: account}, svc.cfg)
			}
			before := sends.Load()
			if state != "pass" {
				var denied *OpenAITurnAdmissionError
				require.ErrorAs(t, err, &denied)
				require.Equal(t, "procurement_model_behavior_"+map[string]string{"fail": "failed", "unknown": "unavailable"}[state], denied.Reason)
				require.Equal(t, before, sends.Load())
				continue
			}
			require.NoError(t, err)
			response, err := upstream.Client().Do(guarded)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			require.Equal(t, before+1, sends.Load())
		}
	}
	require.EqualValues(t, 4, sends.Load())
	require.Zero(t, reader.answerCalls, "actual sends must use the freshly enabled joint policy, not the original answer-only gate")
	account = billingCandidateAccount(t, 901, billingApplicabilityEntry("responses_ws_v2", "unspecified", true))
	account.Extra = map[string]any{}
	binding := svc.bindOpenAIWSHandshake(account, "gpt-fixture", http.Header{"Authorization": []string{"Bearer " + account.GetCredential("api_key")}}, strings.Replace(account.GetOpenAIBaseURL(), "https://", "wss://", 1)+"/v1/responses")
	frame := []byte(`{"type":"response.create","model":"gpt-fixture","input":"fixture","stream":true}`)
	wsCtx := context.WithValue(ctx, procurementActualScopeKey{}, func() *AvailabilityRequestScope { return binding.availability.scope(account, frame) })
	for range 2 {
		var denied *OpenAITurnAdmissionError
		require.ErrorAs(t, svc.checkOpenAIWSBinding(wsCtx, account, "gpt-fixture", binding, frame), &denied)
		require.Equal(t, "procurement_model_behavior_unavailable", denied.Reason, "HTTP fingerprints do not authorize a different WS scope or a later turn")
	}
}

type modelBehaviorTestReader struct {
	answerCalls, jointCalls int
	read                    procurementQualityTestReader
}

func (r *modelBehaviorTestReader) ReadQualityScopeEvidence(ctx context.Context, account *Account, scope AvailabilityRequestScope) (*QualityScopeEvidence, error) {
	r.answerCalls++
	return r.read(ctx, account, scope)
}

func (r *modelBehaviorTestReader) ReadModelBehaviorScopeEvidence(ctx context.Context, account *Account, scope AvailabilityRequestScope) (*QualityScopeEvidence, error) {
	r.jointCalls++
	return r.read(ctx, account, scope)
}

func modelBehaviorPolicy() *ProcurementPolicy {
	return &ProcurementPolicy{Version: 9, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{},
		Quality: "current_answer", Availability: "not_required", SourceGroupIDs: []int64{11},
		EvidenceTemplate: &domain.ProcurementEvidenceTemplate{Version: 1, Code: "custom"}, TextCost: "not_required", ModelBehavior: "answer_fingerprint"}
}

func modelBehaviorFixture(t *testing.T) (*Account, AvailabilityRequestScope, *QualityScopeEvidence, *ScheduledTestResult, time.Time) {
	t.Helper()
	plan, result, at := modelTraceScheduledEvidence(t)
	result.ID, result.PlanID = 31, plan.ID
	result.ModelTraceValidity = AssessModelTraceProbeValidity(result, plan.UpdatedAt, true, at, &QualityMeasurementRouteValidity{Status: "matching", Reason: "route_matches"})
	account := &Account{ID: plan.AccountID, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"public-model": "gpt-6-astra"}}}
	until := at.Add(time.Minute)
	answer := &QualityScopeEvidence{Version: 1, Status: "pass", Reason: "all_rules_passed", ModelIdentity: "unknown", EvaluatedAt: at, ValidUntil: &until,
		RuleCount: 1, ConfirmedRules: 1, Samples: 1, ValidSamples: 1}
	return account, *result.PelicanConfig.ModelTraceResult.Scope, answer, result, at
}

func TestProcurementModelBehaviorRequiresJointAuthority(t *testing.T) {
	account, scope, answer, _, at := modelBehaviorFixture(t)
	policy := modelBehaviorPolicy()
	require.NoError(t, policy.Validate())
	gate := &openAIProfitControlGate{procurementPolicy: policy,
		qualityReader: procurementQualityTestReader(func(context.Context, *Account, AvailabilityRequestScope) (*QualityScopeEvidence, error) {
			return answer, nil
		})}
	require.Equal(t, "procurement_model_behavior_unavailable", procurementQualityScopeVetoReason(t.Context(), gate, account, &scope), "answer-only authority must not silently omit the v9 fingerprint requirement")
	answer.ModelBehavior = &ModelBehaviorScopeEvidence{Version: 1, AccountID: account.ID, Scope: &scope, Status: "pass", Reason: "answer_fingerprint_passed",
		AnswerState: "pass", FingerprintState: "consistent", FingerprintPlanID: 3, FingerprintResultID: 31, ModelIdentity: "unknown", EvaluatedAt: at, ValidUntil: answer.ValidUntil}
	reader := &modelBehaviorTestReader{read: func(context.Context, *Account, AvailabilityRequestScope) (*QualityScopeEvidence, error) {
		return answer, nil
	}}
	gate.qualityReader = reader
	require.Empty(t, procurementQualityScopeVetoReason(t.Context(), gate, account, &scope))
	require.Equal(t, 1, reader.jointCalls)
	require.Zero(t, reader.answerCalls)
	gate.procurementPolicy.ModelBehavior = "not_required"
	require.Empty(t, procurementQualityScopeVetoReason(t.Context(), gate, account, &scope))
	require.Equal(t, 1, reader.answerCalls, "legacy/off mode keeps the existing reader without an extra dependency")
}

func TestModelBehaviorScopeIntersection(t *testing.T) {
	for _, name := range []string{"pass", "fingerprint_shorter", "answer_fail", "fingerprint_different", "missing_fingerprint", "missing_answer", "expired_answer", "expired_fingerprint", "scope_tier", "scope_model", "scope_protocol", "scope_stream", "rule_paused", "superseded", "wrong_read", "wrong_identity", "bank_changed"} {
		t.Run(name, func(t *testing.T) {
			account, scope, answer, sample, at := modelBehaviorFixture(t)
			want := "unknown"
			switch name {
			case "pass":
				want = "pass"
			case "fingerprint_shorter":
				want = "pass"
				until := at.Add(2 * time.Hour)
				answer.ValidUntil = &until
			case "answer_fail":
				want = "fail"
				answer.Status, answer.Reason = "fail", "answer_incorrect"
			case "fingerprint_different":
				want = "fail"
				sample.PelicanConfig.ModelTraceResult.Analysis.Prediction = "different-model"
				sample.PelicanConfig.ModelTraceResult.Assessment.CandidateAlignment = "different"
				sample.ModelTraceValidity.State, sample.ModelTraceValidity.Reason = "different", "fingerprint_different"
			case "missing_fingerprint":
				sample = nil
			case "missing_answer":
				answer = nil
			case "expired_answer":
				until := at
				answer.ValidUntil = &until
			case "expired_fingerprint":
				at = *sample.ModelTraceValidity.ValidUntil
			case "scope_tier":
				scope.ServiceTier = "priority"
			case "scope_model":
				scope.Model = "other-model"
			case "scope_protocol":
				scope.Protocol = "responses_ws_v2"
			case "scope_stream":
				scope.Stream = false
			case "rule_paused", "superseded":
				sample.ModelTraceValidity.State, sample.ModelTraceValidity.Reason = "unknown", name
			case "wrong_read":
				sample.ModelTraceValidity.EvaluatedAt = at.Add(time.Second)
			case "wrong_identity":
				sample.ModelTraceValidity.Identity = "verified"
			case "bank_changed":
				sample.PelicanConfig.ModelTraceResult.Bank.SHA256 = "unreviewed"
			}
			out := AssessModelBehaviorScopeEvidence(account, scope, answer, sample, at)
			require.Equal(t, want, out.Status)
			require.Equal(t, "unknown", out.ModelIdentity)
			if want == "pass" {
				expected := answer.ValidUntil
				if sample.ModelTraceValidity.ValidUntil.Before(*expected) {
					expected = sample.ModelTraceValidity.ValidUntil
				}
				require.Equal(t, expected, out.ValidUntil)
			}
		})
	}
}

func modelTraceScheduledConfig(t *testing.T) *PelicanTestConfig {
	t.Helper()
	var cfg PelicanTestConfig
	require.NoError(t, json.Unmarshal([]byte(`{"question_kind":"modeltrace","prompt":"","reasoning_effort":"low","parallel_count":1,"modeltrace":{"version":1,"evidence_valid_for_seconds":3600}}`), &cfg))
	return &cfg
}

func modelTraceScheduledEvidence(t *testing.T) (*ScheduledTestPlan, *ScheduledTestResult, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	plan := &ScheduledTestPlan{ID: 3, AccountID: 77, ModelID: "public-model", Enabled: true, UpdatedAt: now.Add(-time.Hour), PelicanConfig: modelTraceScheduledConfig(t)}
	cfg := *plan.PelicanConfig
	cfg.ModelID = plan.ModelID
	bank, err := modeltrace.BankMetadata()
	require.NoError(t, err)
	challenges, err := modeltrace.Challenges()
	require.NoError(t, err)
	finished := now.Add(-time.Minute)
	run := &ModelTraceResult{RequestedModel: plan.ModelID, ReasoningEffort: cfg.ReasoningEffort, Bank: bank, Status: "complete", CreatedAt: now.Add(-2 * time.Minute),
		FinishedAt: &finished, ValidForSeconds: cfg.ModelTrace.EvidenceValidForSeconds,
		Assessment: &ModelTraceAssessment{Version: 1, State: "unconfirmed", Reason: "fingerprint_reference_only", Identity: "unknown", MappedModel: "gpt-6-astra", CandidateAlignment: "matching", LibraryCoverage: "covered", RouteContinuity: "configuration_consistent"},
		Analysis:   &modeltrace.Analysis{Algorithm: modeltrace.Algorithm, Decision: "accept", Prediction: "gpt-6-astra", UsedOutputs: 3}}
	for i, challenge := range challenges {
		challenge.Prompt = ""
		run.Samples = append(run.Samples, ModelTraceSample{Challenge: challenge, Accepted: true, MappedModel: "gpt-6-astra", StartedAt: run.CreatedAt.Add(time.Duration(i) * time.Second),
			Environment: modelTraceEnvironment{Protocol: "responses", SystemPrompt: "none"}, ParsedNumbers: challenge.ExpectedCount, MinimumNumbers: modeltrace.MinimumNumbers(challenge.ExpectedCount),
			Scope: &AvailabilityRequestScope{Version: availabilityRequestScopeVersion, Protocol: "responses_http", Model: "gpt-6-astra", Stream: true, Capability: "text", ServiceTier: "unspecified", ReasoningEffort: "low"},
			route: &QualityRouteEvidence{Version: QualityRouteEvidenceVersion, AccountID: 77, Fingerprint: hex.EncodeToString(make([]byte, 32))}, observedAt: run.CreatedAt.Add(time.Duration(i+1) * time.Second)})
	}
	cfg.ModelTraceResult = run
	result := &ScheduledTestResult{Status: "success", StartedAt: run.CreatedAt, FinishedAt: finished, PelicanConfig: &cfg}
	captureModelTraceScope(run)
	recordQualityMeasurement(plan, result)
	return plan, result, now
}

func TestModelTraceScheduledPrivateEvidenceAndFreshness(t *testing.T) {
	plan, result, now := modelTraceScheduledEvidence(t)
	require.NotNil(t, result.QualityRouteEvidence)
	require.True(t, result.QualityRouteEvidence.MatchesResult(result))
	route := &QualityMeasurementRouteValidity{Status: "matching", Reason: "route_matches"}
	valid := AssessModelTraceProbeValidity(result, plan.UpdatedAt, true, now, route)
	require.Equal(t, "consistent", valid.State)
	require.Equal(t, "unknown", valid.Identity)
	require.Equal(t, result.PelicanConfig.ModelTraceResult.Samples[0].observedAt.Add(time.Hour), *valid.ValidUntil, "later analysis and saving must not renew evidence")
	expired := AssessModelTraceProbeValidity(result, plan.UpdatedAt, true, *valid.ValidUntil, route)
	require.Equal(t, "unknown", expired.State)
	require.Equal(t, "measurement_expired", expired.Reason)
	public, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(public), "fingerprint\"")
	var loaded ScheduledTestResult
	require.NoError(t, json.Unmarshal(public, &loaded))
	require.Nil(t, loaded.QualityRouteEvidence, "public JSON never recreates forwarding proof")
	// The repository supplies private proof after restart, not the browser.
	require.True(t, result.QualityRouteEvidence.MatchesResult(&loaded))
}

func TestModelTraceScheduledCannotPromoteMalformedOrStaleEvidence(t *testing.T) {
	for _, name := range []string{"scope_missing", "scope_model", "scope_unknown", "client_function_scope", "settings_missing", "legacy_ws", "future_finish", "samples_missing", "sample_failed", "sample_model", "sample_environment", "rule_paused", "rule_changed", "bank_changed", "disagreement", "deferred", "historical_only", "analysis_incomplete", "identity_claim", "route_changed"} {
		t.Run(name, func(t *testing.T) {
			plan, result, now := modelTraceScheduledEvidence(t)
			run := result.PelicanConfig.ModelTraceResult
			route := &QualityMeasurementRouteValidity{Status: "matching", Reason: "route_matches"}
			switch name {
			case "scope_missing":
				run.Scope = nil
			case "scope_model":
				run.Scope.Model = "other-model"
			case "scope_unknown":
				run.Scope.Capability = "unknown"
			case "client_function_scope":
				run.Scope.Capability = "client_function"
				for i := range run.Samples {
					run.Samples[i].Scope.Capability = "client_function"
				}
			case "settings_missing":
				result.PelicanConfig.ModelTrace = nil
			case "legacy_ws":
				run.Scope.Protocol = "responses_ws_v2"
				for i := range run.Samples {
					run.Samples[i].Scope.Protocol = "responses_ws_v2"
				}
			case "future_finish":
				now = result.FinishedAt.Add(-time.Nanosecond)
			case "samples_missing":
				run.Samples = run.Samples[:2]
			case "sample_failed":
				run.Samples[1].Accepted = false
			case "sample_model":
				run.Samples[1].MappedModel = "other-model"
			case "sample_environment":
				run.Samples[1].Environment.SystemPrompt = "modified"
			case "rule_paused":
				plan.Enabled = false
			case "rule_changed":
				plan.UpdatedAt = plan.UpdatedAt.Add(time.Second)
			case "bank_changed":
				run.Bank.SHA256 = "unreviewed"
			case "disagreement":
				run.Disagreement = true
			case "deferred":
				result.BudgetDeferral = &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day"}
			case "historical_only":
				run.ValidForSeconds, result.PelicanConfig.ModelTrace.EvidenceValidForSeconds = 0, 0
			case "analysis_incomplete":
				run.Analysis.UsedOutputs = 1
			case "identity_claim":
				run.Assessment.Identity = "verified"
			case "route_changed":
				route.Status, route.Reason = "changed", "route_changed"
			}
			valid := AssessModelTraceProbeValidity(result, plan.UpdatedAt, plan.Enabled, now, route)
			require.Equal(t, "unknown", valid.State, "a route status alone is not sufficient behavioral evidence")
			require.Equal(t, "unknown", valid.Identity)
		})
	}
}

func TestModelTraceScheduledBudgetAndUnsupportedRoutes(t *testing.T) {
	for _, denyAt := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("deny_%d", denyAt), func(t *testing.T) {
			account, stream := modelTraceNativeFixture("responses")
			accounts := &modelTraceRepo{account: account}
			upstream := &queuedHTTPUpstream{}
			for range 3 {
				upstream.responses = append(upstream.responses, newJSONResponse(http.StatusOK, stream))
			}
			budget := &monitoringBudgetRepoStub{denyAt: denyAt, err: &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}}
			svc := &AccountTestService{accountRepo: accounts, httpUpstream: monitoringBudgetHTTP{base: upstream}, cfg: &config.Config{}}
			svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
			result, err := svc.RunPelicanBackground(context.Background(), 77, "public-model", modelTraceScheduledConfig(t))
			require.NoError(t, err)
			require.Equal(t, "skipped", result.Status)
			require.NotNil(t, result.BudgetDeferral)
			require.Len(t, upstream.requests, denyAt-1)
			require.Equal(t, denyAt > 1, result.monitoringBudgetAdmitted)
			require.Equal(t, denyAt == 1, result.monitoringBudgetDeniedBeforeSend)
			require.Zero(t, accounts.mutations)
			require.Nil(t, result.QualityRouteEvidence)
		})
	}
	account, _ := modelTraceNativeFixture("responses")
	account.Credentials["model_mapping"] = map[string]any{"public-model": "not-in-reviewed-bank"}
	svc := &AccountTestService{accountRepo: &modelTraceRepo{account: account}, cfg: &config.Config{}}
	result, err := svc.RunPelicanBackground(t.Context(), 77, "public-model", modelTraceScheduledConfig(t))
	require.NoError(t, err)
	require.Equal(t, "model_not_in_bank", result.ErrorMessage)
	require.Empty(t, result.PelicanConfig.ModelTraceResult.Samples, "uncovered model schedules do not spend three paid calls")
}

func TestModelTraceGeminiScheduledReferenceDeferral(t *testing.T) {
	account, _ := modelTraceNativeFixture("generate_content")
	accounts := &modelTraceRepo{account: account}
	upstream := &queuedHTTPUpstream{}
	budget := &monitoringBudgetRepoStub{}
	svc := &AccountTestService{accountRepo: accounts, httpUpstream: monitoringBudgetHTTP{base: upstream}, cfg: &config.Config{}}
	svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
	cfg := modelTraceScheduledConfig(t)
	result, err := svc.RunPelicanBackground(t.Context(), account.ID, "public-model", cfg)
	require.NoError(t, err)
	require.Equal(t, "skipped", result.Status)
	require.Equal(t, "model_not_in_bank", result.ErrorMessage)
	require.Empty(t, upstream.requests)
	require.Empty(t, budget.requests, "a missing reference must not spend or reserve physical quota")
	require.Zero(t, accounts.mutations)
	require.Nil(t, result.QualityRouteEvidence)
	run := result.PelicanConfig.ModelTraceResult
	require.NotNil(t, run)
	require.Equal(t, "model_not_in_bank", run.Assessment.Reason)
	require.Equal(t, "not_covered", run.Assessment.LibraryCoverage)
	require.Equal(t, "unknown", run.Assessment.Identity)
	require.False(t, run.Assessment.Dispatchable)
	require.Empty(t, run.Samples)
	plan := &ScheduledTestPlan{ID: 9, AccountID: account.ID, ModelID: "public-model", Enabled: true, UpdatedAt: time.Now().Add(-time.Hour), PelicanConfig: cfg}
	recordModelTraceRuleEvidence(plan, result)
	valid := AssessModelTraceProbeValidity(result, plan.UpdatedAt, true, result.FinishedAt.Add(time.Second), nil)
	require.Equal(t, "unknown", valid.State)
	require.Equal(t, "model_not_in_bank", valid.Reason)
	require.Nil(t, valid.ValidUntil)
	require.Equal(t, "unknown", valid.Route.Status)
	for _, route := range []*QualityMeasurementRouteValidity{{Status: "changed", Reason: "route_changed"}, {Status: "unavailable", Reason: "account_unavailable"}} {
		current := AssessModelTraceProbeValidity(result, plan.UpdatedAt, true, result.FinishedAt.Add(time.Second), route)
		require.Equal(t, route.Reason, current.Reason, "a no-call diagnostic must not hide a newer route failure")
		require.Equal(t, "unknown", current.State)
		require.Nil(t, current.ValidUntil)
	}
}

func TestModelTraceScheduledSourceScopeAndRuleInputs(t *testing.T) {
	plan, result, _ := modelTraceScheduledEvidence(t)
	run := result.PelicanConfig.ModelTraceResult
	account := &Account{ID: 77, Credentials: map[string]any{"model_mapping": map[string]any{"public-model": "gpt-6-astra"}}}
	request := ProfitPreviewRequestScope{AccountID: 77, PublicModel: "public-model", Scope: *run.Scope}
	request.Scope.Model = request.PublicModel
	require.Equal(t, "matching", ProcurementModelTraceScopeStatus(run, account, request))
	for _, dimension := range []string{"model", "stream", "effort", "tier", "protocol", "encrypted", "summary"} {
		t.Run(dimension, func(t *testing.T) {
			other := request
			switch dimension {
			case "model":
				other.Scope.Model = "another-public-model"
			case "stream":
				other.Scope.Stream = false
			case "effort":
				other.Scope.ReasoningEffort = "high"
			case "tier":
				other.Scope.ServiceTier = "priority"
			case "protocol":
				other.Scope.Protocol = "chat_http"
			case "encrypted":
				other.Scope.IncludeEncryptedContent = true
			case "summary":
				other.Scope.ReasoningSummary = "auto"
			}
			require.NotEqual(t, "matching", ProcurementModelTraceScopeStatus(run, account, other))
		})
	}
	for _, name := range []string{"recover", "quality", "availability", "multi_model", "parallel", "channel", "no_settings", "version", "ttl"} {
		t.Run(name, func(t *testing.T) {
			copy := *plan
			copy.PelicanConfig = modelTraceScheduledConfig(t)
			copy.CronExpression = "0 * * * *"
			switch name {
			case "recover":
				copy.AutoRecover = true
			case "quality":
				copy.PelicanConfig.Quality = &QualityPolicy{}
			case "availability":
				copy.PelicanConfig.Availability = &AvailabilityPolicy{}
			case "multi_model":
				copy.PelicanConfig.ModelIDs = []string{"public-model"}
			case "parallel":
				copy.PelicanConfig.ParallelCount = 2
			case "channel":
				copy.PelicanConfig.TestChannel = "bps"
			case "no_settings":
				copy.PelicanConfig.ModelTrace = nil
			case "version":
				copy.PelicanConfig.ModelTrace.Version = 3
			case "ttl":
				copy.PelicanConfig.ModelTrace.EvidenceValidForSeconds = 59
			}
			_, err := nextPlanRun(&copy, time.Now())
			require.Error(t, err)
		})
	}
}

func TestModelTraceScheduledNativePlan(t *testing.T) {
	cfg := modelTraceScheduledConfig(t)
	plan := &ScheduledTestPlan{AccountID: 77, ModelID: "public-model", CronExpression: "0 * * * *", Enabled: true, PelicanConfig: cfg}
	_, err := nextPlanRun(plan, time.Now())
	require.NoError(t, err, "v6 must run through the existing native plan rather than a second detector")
	account, stream := modelTraceNativeFixture("responses")
	repo := &modelTraceRepo{account: account}
	upstream := &queuedHTTPUpstream{}
	for range 3 {
		upstream.responses = append(upstream.responses, newJSONResponse(http.StatusOK, stream))
	}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream, cfg: &config.Config{}}
	result, err := svc.RunPelicanBackground(t.Context(), 77, "public-model", cfg)
	require.NoError(t, err)
	require.Len(t, upstream.requests, 3, "all three native challenges must finish on the same account")
	require.Zero(t, repo.mutations, "fingerprint outcomes never isolate or recover an account")
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	var snapshot struct {
		Config struct {
			Result *ModelTraceResult `json:"modeltrace_result"`
		} `json:"pelican_config"`
	}
	require.NoError(t, json.Unmarshal(raw, &snapshot))
	require.NotNil(t, snapshot.Config.Result, "the original result history must retain the v6 measurement")
	require.Equal(t, "complete", snapshot.Config.Result.Status)
	require.Equal(t, "unknown", snapshot.Config.Result.Assessment.Identity)
	require.False(t, snapshot.Config.Result.Assessment.Dispatchable)
}

func TestModelTraceMessagesSpeedSelection(t *testing.T) {
	for _, speed := range []string{"standard", "fast"} {
		t.Run(speed, func(t *testing.T) {
			cfg := modelTraceScheduledConfig(t)
			require.NoError(t, json.Unmarshal([]byte(`{"messages_speed":"`+speed+`"}`), cfg))
			account, stream := modelTraceNativeFixture("messages")
			upstream := &queuedHTTPUpstream{}
			for range 3 {
				upstream.responses = append(upstream.responses, newJSONResponse(http.StatusOK, stream))
			}
			svc := &AccountTestService{accountRepo: &modelTraceRepo{account: account}, httpUpstream: upstream, cfg: &config.Config{}}
			result, err := svc.RunPelicanBackground(t.Context(), account.ID, "public-model", cfg)
			require.NoError(t, err)
			require.Equal(t, "complete", result.PelicanConfig.ModelTraceResult.Status)
			require.Len(t, upstream.requests, 3)
			for _, request := range upstream.requests {
				var payload map[string]any
				require.NoError(t, json.NewDecoder(request.Body).Decode(&payload))
				require.Equal(t, speed, payload["speed"], "a selected speed must survive the original sampler and native payload")
			}
		})
	}
}

func TestMessagesSpeedDetectionDefersUnsupportedRoutes(t *testing.T) {
	for _, kind := range []string{"modeltrace", "candy"} {
		for _, scenario := range []string{"openai", "gemini", "oauth", "parent", "mimic", "managed", "bad_speed", "bps"} {
			t.Run(kind+"/"+scenario, func(t *testing.T) {
				cfg := modelTraceScheduledConfig(t)
				cfg.MessagesSpeed = "fast"
				cfg.QuestionKind, cfg.Prompt = kind, "bounded question"
				if kind == "candy" {
					cfg.ModelTrace = nil
				}
				account, _ := modelTraceNativeFixture("messages")
				switch scenario {
				case "openai":
					account.Platform = PlatformOpenAI
				case "gemini":
					account.Platform = PlatformGemini
				case "oauth":
					account.Type = AccountTypeOAuth
				case "parent":
					id := int64(99)
					account.ParentAccountID = &id
				case "mimic":
					account.Extra = map[string]any{"anthropic_mimic_claude_code": true}
				case "managed":
					account.AuthConnectionID = "private-grant"
				case "bad_speed":
					cfg.MessagesSpeed = "FAST"
				case "bps":
					cfg.TestChannel = "bps"
				}
				upstream := &queuedHTTPUpstream{}
				budget := &monitoringBudgetRepoStub{}
				svc := &AccountTestService{accountRepo: &modelTraceRepo{account: account}, httpUpstream: monitoringBudgetHTTP{base: upstream}, cfg: &config.Config{}}
				svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
				result, err := svc.RunPelicanBackground(t.Context(), account.ID, "public-model", cfg)
				require.NoError(t, err)
				require.Equal(t, "skipped", result.Status)
				require.Contains(t, result.ErrorMessage, "messages_speed_")
				require.Empty(t, upstream.requests)
				require.Empty(t, budget.requests)
				require.Nil(t, result.QualityRouteEvidence)
				require.Nil(t, result.QualityJudgment)
				require.Equal(t, "inconclusive", result.PelicanConfig.AvailabilityResult.Status)
			})
		}
	}
}

func TestModelTraceScheduledPinnedReferenceBehavior(t *testing.T) {
	raw, err := os.ReadFile("../pkg/modeltrace/testdata/astra-reference.json")
	require.NoError(t, err)
	var reference struct {
		Outputs []modeltrace.Output `json:"outputs"`
	}
	require.NoError(t, json.Unmarshal(raw, &reference))
	account, _ := modelTraceNativeFixture("responses")
	upstream := &queuedHTTPUpstream{}
	for _, output := range reference.Outputs {
		text, encodeErr := json.Marshal(output.Text)
		require.NoError(t, encodeErr)
		stream := "data: {\"type\":\"response.output_text.delta\",\"delta\":" + string(text) + "}\n\ndata: {\"type\":\"response.completed\"}\n\n"
		upstream.responses = append(upstream.responses, newJSONResponse(http.StatusOK, stream))
	}
	svc := &AccountTestService{accountRepo: &modelTraceRepo{account: account}, httpUpstream: upstream, cfg: &config.Config{}}
	result, err := svc.RunPelicanBackground(t.Context(), 77, "public-model", modelTraceScheduledConfig(t))
	require.NoError(t, err)
	run := result.PelicanConfig.ModelTraceResult
	require.Equal(t, "complete", run.Status)
	require.Equal(t, "matching", run.Assessment.CandidateAlignment, "%+v", run.Assessment)
	require.Equal(t, "unknown", run.Assessment.Identity, "a public training fixture never proves provider identity")
}

func TestModelTraceScheduledThreeCallCoverage(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	next := now.Add(time.Minute)
	policy := DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RequestsPerMinute, policy.RequestsPerDay, policy.RecoveryReservePercent = true, 2, 100000, 0
	plan := MonitoringProbeCoveragePlan{Plan: ScheduledTestPlan{AccountID: 77, Enabled: true, ModelID: "public-model", CronExpression: "* * * * *", NextRunAt: &next, PelicanConfig: modelTraceScheduledConfig(t)}}
	compile := func() *MonitoringProbeCoverage {
		return CompileMonitoringProbeCoverage(policy, UpstreamBillingProbeSettings{IntervalMinutes: 30}, nil, true, []MonitoringProbeCoveragePlan{plan}, true, nil, true, nil, true, now)
	}
	view := compile()
	require.EqualValues(t, 4320, view.MinimumTotalRequestsPerDay, "three fingerprint calls are physical attempts, not one synthetic test")
	require.False(t, view.CanSave)
	policy.RequestsPerMinute = 3
	require.True(t, compile().CanSave)
}

func TestModelTraceScheduledCadenceUsesOriginalEvidenceLifetime(t *testing.T) {
	plan, _, at := modelTraceScheduledEvidence(t)
	plan.CronExpression = "*/30 * * * *"
	plan.PelicanConfig.ModelTrace.EvidenceValidForSeconds = 120
	view := AssessMonitoringProbeEvidenceCadence(plan, at)
	require.NotNil(t, view)
	require.Equal(t, 120, view.ValidForSeconds)
	require.Equal(t, "gap", view.Status, "affordable requests do not imply continuously fresh evidence")
}

func TestProcurementPerformanceUsesOriginalFingerprintAssessment(t *testing.T) {
	plan, result, _ := modelTraceScheduledEvidence(t)
	run := result.PelicanConfig.ModelTraceResult
	require.Equal(t, "pass", result.ProcurementPerformanceState(result.QualityRouteEvidence, false))
	run.Assessment.CandidateAlignment, run.Analysis.Prediction = "different", "other"
	require.Equal(t, "unknown", result.ProcurementPerformanceState(result.QualityRouteEvidence, false), "changed sample")
	recordQualityMeasurement(plan, result)
	require.Equal(t, "mismatch", result.ProcurementPerformanceState(result.QualityRouteEvidence, false))
	run.RuleVersion = nil
	require.Equal(t, "unknown", result.ProcurementPerformanceState(result.QualityRouteEvidence, false))
}
