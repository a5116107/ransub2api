//go:build integration

package repository_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestUpstreamCacheProbePostgresHTTPFinalRouteChange(t *testing.T) {
	fixtures := map[string]any{}
	for _, protocol := range []string{"responses", "ws", "chat", "messages", "messages-bearer", "gemini", "responses-group", "chat-group", "messages-group", "messages-bearer-group", "messages-standard", "messages-fast", "responses-function-group", "ws-function"} {
		t.Run(protocol, func(t *testing.T) {
			transport := strings.TrimSuffix(protocol, "-group")
			pinnedGroup := transport != protocol
			functions := strings.HasSuffix(transport, "-function")
			transport = strings.TrimSuffix(transport, "-function")
			speed := ""
			if protocol == "messages-standard" || protocol == "messages-fast" {
				speed, transport = strings.TrimPrefix(protocol, "messages-"), "messages"
				pinnedGroup = true
			}
			messages := strings.HasPrefix(transport, "messages")
			db, client := repository.UpstreamChannelsTestDatabase(t)
			ctx := t.Context()
			var sends, rejected, handshakes atomic.Int32
			var writeError atomic.Pointer[error]
			var accountID int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if transport == "ws" {
					if r.Method != http.MethodGet || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer cache-route-private-fixture" {
						rejected.Add(1)
						http.Error(w, "invalid native WS cache fixture", 400)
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
						call := sends.Add(1)
						var payload map[string]any
						if json.Unmarshal(raw, &payload) != nil || payload["type"] != "response.create" || payload["model"] != "wire-model" || payload["max_output_tokens"] != float64(256) {
							rejected.Add(1)
							return
						}
						if functions {
							require.Equal(t, "none", payload["tool_choice"])
							require.Len(t, payload["tools"], 1)
						}
						for _, key := range []string{"instructions", "temperature", "previous_response_id", "generate"} {
							if _, ok := payload[key]; ok {
								rejected.Add(1)
								return
							}
						}
						if call == 3 {
							if _, err := db.ExecContext(r.Context(), `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"cache-route-private-replaced"') WHERE id=$1`, accountID); err != nil {
								writeError.Store(&err)
							}
						}
						read := 1600
						if (call-1)%3 == 0 {
							read = 0
						}
						if conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.output_text.delta","delta":"CACHE_OK"}`)) != nil {
							return
						}
						terminal := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_cache_%d","model":"wire-model","status":"completed","usage":{"input_tokens":2000,"input_tokens_details":{"cached_tokens":%d},"output_tokens":2}}}`, call, read)
						if conn.Write(r.Context(), coderws.MessageText, []byte(terminal)) != nil {
							return
						}
					}
				}
				call := sends.Add(1)
				path := "/v1/responses"
				if transport == "chat" {
					path = "/v1/chat/completions"
				}
				validAuth := r.Header.Get("Authorization") == "Bearer cache-route-private-fixture" && r.Header.Get("X-Api-Key") == ""
				if messages {
					path = "/v1/messages"
					if transport == "messages" {
						validAuth = r.Header.Get("X-Api-Key") == "cache-route-private-fixture" && r.Header.Get("Authorization") == ""
					}
				}
				if transport == "gemini" {
					path = "/v1beta/models/gemini-2.5-flash:streamGenerateContent"
					validAuth = r.Header.Get("X-Goog-Api-Key") == "cache-route-private-fixture" && r.Header.Get("Authorization") == "" && r.Header.Get("X-Api-Key") == "" && r.URL.RawQuery == "alt=sse"
				}
				if pinnedGroup && r.Header.Get(service.APIKeyGroupHeader) != "2" {
					validAuth = false
				}
				if r.URL.Path != path || !validAuth {
					rejected.Add(1)
					http.Error(w, "invalid local probe fixture", http.StatusBadRequest)
					return
				}
				// Generation begins only after this fixture has received the
				// complete long prefix. Returning success before reading it can
				// legitimately produce an unconfirmed physical write boundary.
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					http.Error(w, "incomplete local probe input", http.StatusBadRequest)
					return
				}
				if fmt.Sprint(payload["speed"]) != speed && (speed != "" || payload["speed"] != nil) {
					rejected.Add(1)
					http.Error(w, "explicit probe speed was not preserved", http.StatusBadRequest)
					return
				}
				if call == 3 {
					var err error
					if pinnedGroup {
						_, err = db.ExecContext(r.Context(), `UPDATE accounts SET credentials=jsonb_set(credentials,'{header_overrides,X-Sub2API-Group-ID}','"3"') WHERE id=$1`, accountID)
					} else {
						_, err = db.ExecContext(r.Context(), `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"cache-route-private-replaced"') WHERE id=$1`, accountID)
					}
					if err != nil {
						writeError.Store(&err)
					}
				}
				read := 1600
				if (call-1)%3 == 0 {
					read = 0
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if messages {
					input, write := 400, 0
					if read == 0 {
						input, write = 0, 2000
					}
					_, _ = fmt.Fprintf(w, "data: {\"type\":\"message_start\",\"message\":{\"role\":\"assistant\",\"model\":\"claude-sonnet-4-6\",\"usage\":{\"input_tokens\":%d,\"cache_read_input_tokens\":%d,\"cache_creation_input_tokens\":%d,\"output_tokens\":0}}}\n\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"CACHE_OK\"}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\ndata: {\"type\":\"message_stop\"}\n\n", input, read, write)
				} else if transport == "gemini" {
					_, _ = fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"CACHE_OK\"}]},\"finishReason\":\"STOP\"}]}\n\ndata: {\"usageMetadata\":{\"promptTokenCount\":2000,\"cachedContentTokenCount\":%d,\"candidatesTokenCount\":2,\"totalTokenCount\":2002}}\n\n", read)
				} else if transport == "chat" {
					_, _ = fmt.Fprintf(w, "data: {\"model\":\"wire-model\",\"choices\":[{\"delta\":{\"content\":\"CACHE_OK\"},\"finish_reason\":null}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":2000,\"prompt_tokens_details\":{\"cached_tokens\":%d},\"completion_tokens\":2,\"total_tokens\":2002}}\n\ndata: [DONE]\n\n", read)
				} else {
					_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"CACHE_OK\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"wire-model\",\"status\":\"completed\",\"usage\":{\"input_tokens\":2000,\"input_tokens_details\":{\"cached_tokens\":%d},\"output_tokens\":2,\"total_tokens\":2002}}}\n\n", read)
				}
			}))
			t.Cleanup(server.Close)
			mode := "force_responses"
			if transport == "chat" {
				mode = "force_chat_completions"
			}
			accounts := repository.NewAccountRepository(client, db, nil)
			account := &service.Account{Name: "cache-route-probe", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 2, Extra: map[string]any{"openai_responses_mode": mode},
				Credentials: map[string]any{"base_url": server.URL, "api_key": "cache-route-private-fixture", "model_mapping": map[string]any{"public-model": "wire-model"}}}
			if transport == "ws" {
				account.Extra["responses_websockets_v2_enabled"] = true
			}
			if messages {
				account.Platform = service.PlatformAnthropic
				account.Credentials["model_mapping"] = map[string]any{"public-model": "claude-sonnet-4-6"}
				account.Extra = map[string]any{}
				if transport == "messages-bearer" {
					account.Extra["anthropic_apikey_auth_scheme"] = service.AnthropicAPIKeyAuthSchemeAuthorizationBearer
				}
			}
			if transport == "gemini" {
				account.Platform = service.PlatformGemini
				account.Credentials["model_mapping"] = map[string]any{"public-model": "gemini-2.5-flash"}
				account.Extra = map[string]any{}
			}
			if pinnedGroup {
				account.Credentials["header_override_enabled"] = true
				account.Credentials["header_overrides"] = map[string]any{service.APIKeyGroupHeader: "2"}
			}
			require.NoError(t, accounts.Create(ctx, account))
			accountID = account.ID
			var sourceMapping *service.ProcurementSourceMapping
			if speed != "" || functions && pinnedGroup {
				var sourceGroup int64
				require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES('speed-cache-source',$1) RETURNING id`, account.Platform).Scan(&sourceGroup))
				_, err := db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, accountID, sourceGroup)
				require.NoError(t, err)
				at, fresh := time.Now().UTC().Add(-time.Second), time.Now().UTC().Add(time.Hour)
				snapshot := service.UpstreamBillingProbeSnapshot{Status: "ok", LastAttemptAt: at, ReceivedAt: &at, FreshUntil: &fresh,
					Data: map[string]any{"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "selected_group_id": "2", "resolved_rate_multiplier": .5, "peak_rate_enabled": false, "observed_at": at.Format(time.RFC3339Nano)}}
				raw, err := json.Marshal(snapshot)
				require.NoError(t, err)
				_, err = db.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(COALESCE(extra,'{}'),'{upstream_billing_probe}',$2) WHERE id=$1`, accountID, string(raw))
				require.NoError(t, err)
				sources := repository.RequireFixtureType[service.ProcurementSourceMappingRepository](t, repository.NewChannelRepository(db))
				sourceMapping, err = sources.CreateProcurementSourceMapping(ctx, domain.ProcurementSourceMappingCommand{Version: 1, SiteCode: "speed-cache-source", SiteName: "Speed cache source", Platform: account.Platform, ExternalGroupID: "2", LocalGroupID: sourceGroup, AccountID: accountID, Confirm: true})
				require.NoError(t, err)
			}
			var accountBefore string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(a)::text FROM accounts a WHERE id=$1`, accountID).Scan(&accountBefore))
			cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
			budget := repository.NewMonitoringProbeBudgetRepository(db)
			policy := service.DefaultMonitoringProbeBudgetSettings()
			policy.Enabled, policy.RecoveryReservePercent = true, 0
			_, err := budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			upstream := repository.NewHTTPUpstream(cfg)
			tests := service.NewAccountTestService(accounts, nil, nil, nil, nil, upstream, cfg, nil)
			if transport == "ws" {
				cfg.Gateway.OpenAIWS.Enabled = true
				cfg.Gateway.OpenAIWS.APIKeyEnabled = true
				cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
				cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
				cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
				cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
				cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3
				gateway := service.NewOpenAIGatewayService(accounts, nil, nil, nil, nil, nil, nil, nil, cfg, nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil)
				t.Cleanup(gateway.CloseOpenAIWSPool)
				t.Cleanup(gateway.StopOpenAICodexTicketHarvester)
				tests.SetOpenAIGatewayService(gateway)
			}
			tests.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(budget))
			input := service.UpstreamCacheProbeInput{Model: "public-model", PrefixBlocks: 16, IntervalsMS: []int{0, 0}, TimeoutSeconds: 10, Speed: speed}
			if transport == "ws" {
				input.Version = 2
			}
			if functions {
				input.Version, input.Capability = 3, "client_function"
			}
			if messages {
				input.ServiceTier = "standard_only"
			}
			changed, err := tests.RunUpstreamCacheProbe(ctx, accountID, input, nil)
			require.NoError(t, err)
			require.Nil(t, writeError.Load())
			require.EqualValues(t, 3, sends.Load())
			require.Equal(t, "stopped", changed.Status)
			require.Equal(t, "route_changed", changed.Reason)
			require.Equal(t, "changed", changed.RouteContinuity)
			require.Equal(t, "insufficient", changed.Verdict)
			require.Nil(t, changed.TokenHitRate)
			require.Equal(t, 1, changed.ObservedWarmRounds)
			require.EqualValues(t, 1600, *changed.Rounds[2].Cache.ReadTokens, "keep the actual reported usage when current attribution is withdrawn")
			if pinnedGroup {
				_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{header_overrides,X-Sub2API-Group-ID}','"2"') WHERE id=$1`, accountID)
			} else {
				_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"cache-route-private-fixture"') WHERE id=$1`, accountID)
			}
			require.NoError(t, err)
			recovered, err := tests.RunUpstreamCacheProbe(ctx, accountID, input, nil)
			require.NoError(t, err)
			require.Equal(t, "completed", recovered.Status)
			require.Equal(t, "hit_observed", recovered.Verdict)
			require.Equal(t, "same_configured_route", recovered.RouteContinuity)
			require.Equal(t, 2, recovered.ObservedWarmRounds)
			require.NotNil(t, recovered.Reuse)
			require.Equal(t, 2, recovered.Reuse.MeasuredWarmRounds)
			require.Equal(t, 2, recovered.Reuse.HitWarmRounds)
			require.NotNil(t, recovered.Reuse.LongestHitIdleMS)
			require.InDelta(t, .8, *recovered.TokenHitRate, 1e-12)
			if messages {
				require.Equal(t, "messages_http", recovered.Rounds[0].Scope.Protocol)
				require.Equal(t, "disabled", recovered.Rounds[0].Scope.ThinkingMode)
				require.Equal(t, "canonical_messages_cumulative_usage", recovered.Rounds[0].Cache.Source)
				require.EqualValues(t, 2000, *recovered.Rounds[0].Cache.WriteTokens)
				require.EqualValues(t, 2000, *recovered.Rounds[1].Cache.InputTokens)
			}
			if transport == "gemini" {
				require.Equal(t, "gemini_http", recovered.Rounds[0].Scope.Protocol)
				require.Empty(t, recovered.Rounds[0].Scope.ThinkingMode, "unspecified native thinking is not reported as disabled")
				require.Equal(t, "canonical_gemini_usage_metadata", recovered.Rounds[0].Cache.Source)
				require.Nil(t, recovered.Rounds[0].Cache.WriteTokens)
				require.EqualValues(t, 2000, *recovered.Rounds[1].Cache.InputTokens)
			}
			require.EqualValues(t, 6, sends.Load())
			require.Zero(t, rejected.Load())
			summary, err := budget.Summary(ctx)
			require.NoError(t, err)
			require.EqualValues(t, 6+handshakes.Load(), summary.DayUsed)
			require.EqualValues(t, 12012, summary.DayTokens)
			require.Zero(t, summary.ActiveRequests)
			var usage, memberships int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&usage))
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_groups`).Scan(&memberships))
			require.Zero(t, usage)
			if sourceMapping != nil {
				require.Equal(t, 1, memberships)
			} else {
				require.Zero(t, memberships)
			}
			var accountAfter string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(a)::text FROM accounts a WHERE id=$1`, accountID).Scan(&accountAfter))
			var changedFields string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(b.key ORDER BY b.key),'[]'::jsonb)::text
 FROM jsonb_each($1::jsonb) b JOIN jsonb_each($2::jsonb) a USING(key) WHERE a.value IS DISTINCT FROM b.value`, accountBefore, accountAfter).Scan(&changedFields))
			require.Equal(t, `["ai_ops_revision"]`, changedFields, "only the two explicit fixture route edits advance the native configuration fence")
			var expectedAccount bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT $2::jsonb = jsonb_set($1::jsonb,'{ai_ops_revision}',
 to_jsonb(($1::jsonb->>'ai_ops_revision')::bigint+2))`, accountBefore, accountAfter).Scan(&expectedAccount))
			require.True(t, expectedAccount, "compare the complete account row, including exactly two native revision increments, without disclosing values")
			fixtures[protocol] = map[string]any{"changed": changed, "recovered": recovered}
			raw, err := json.Marshal(fixtures[protocol])
			require.NoError(t, err)
			for _, private := range []string{"cache-route-private", server.URL, "CACHE_OK", "Reference 1", "fingerprint"} {
				require.NotContains(t, string(raw), private)
			}
			// Reuse this same real provider/SQL/budget fixture for account
			// schedules rather than starting another cache execution pipeline.
			plans := repository.NewScheduledTestPlanRepository(db)
			results := repository.NewScheduledTestResultRepository(db)
			scheduled := service.NewScheduledTestService(plans, results)
			handler := admin.NewScheduledTestHandler(scheduled)
			router := gin.New()
			router.POST("/plans", handler.Create)
			router.PUT("/plans/:id", handler.Update)
			router.GET("/plans/:id/results/:resultID", handler.GetResult)
			request := func(method, path string, value any) *httptest.ResponseRecorder {
				payload, marshalErr := json.Marshal(value)
				require.NoError(t, marshalErr)
				req := httptest.NewRequest(method, path, bytes.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				response := httptest.NewRecorder()
				router.ServeHTTP(response, req)
				return response
			}
			created := request(http.MethodPost, "/plans", map[string]any{"account_id": accountID, "model_id": input.Model,
				"cron_expression": "0 * * * *", "enabled": false, "max_results": 10,
				"pelican_config": &service.PelicanTestConfig{QuestionKind: service.UpstreamCacheQuestionKind, ParallelCount: 1,
					CacheProbe: &input, CacheProbeEvidenceValidForSeconds: 7200, CacheProbeResult: &service.UpstreamCacheProbeRun{Status: "completed", Verdict: "hit_observed"}}})
			require.Equal(t, http.StatusOK, created.Code, created.Body.String())
			var plan service.ScheduledTestPlan
			require.NoError(t, json.Unmarshal(created.Body.Bytes(), &plan))
			require.False(t, plan.Enabled)
			require.Nil(t, plan.PelicanConfig.CacheProbeResult, "rule writes cannot inject cache evidence")
			require.EqualValues(t, 6, sends.Load(), "creating a disabled schedule never sends a probe")
			policy, err = budget.GetSettings(ctx)
			require.NoError(t, err)
			policy.TokensPerDay = 1
			_, err = budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			enabled := request(http.MethodPut, fmt.Sprintf("/plans/%d", plan.ID), map[string]any{"enabled": true})
			require.Equal(t, http.StatusOK, enabled.Code, enabled.Body.String())
			runSchedule := func(want int) []*service.ScheduledTestResult {
				t.Helper()
				_, updateErr := db.ExecContext(ctx, `UPDATE scheduled_test_plans SET next_run_at=clock_timestamp()-interval '1 minute' WHERE id=$1`, plan.ID)
				require.NoError(t, updateErr)
				runner := service.NewScheduledTestRunnerService(plans, scheduled, tests, nil, cfg)
				t.Cleanup(runner.Stop)
				due, listErr := plans.ListDue(ctx, time.Now())
				require.NoError(t, listErr)
				require.Len(t, due, 1)
				require.True(t, runner.RunQuotaScheduledPlanForTesting(ctx, due[0]), "drive the original claim/executor/finish path without waiting for the next wall-clock minute")
				runner.Stop()
				history, readErr := repository.NewScheduledTestResultRepository(db).ListByPlanID(ctx, plan.ID, 10)
				require.NoError(t, readErr)
				require.Len(t, history, want)
				current, readErr := plans.GetByID(ctx, plan.ID)
				require.NoError(t, readErr)
				require.Nil(t, current.RunningUntil)
				require.NotNil(t, current.LastRunAt)
				return history
			}
			history := runSchedule(1)
			require.NotNil(t, history[0].BudgetDeferral)
			require.Equal(t, "skipped", history[0].Status)
			require.Equal(t, "deferred", history[0].PelicanConfig.CacheProbeResult.Status)
			require.Nil(t, history[0].PelicanConfig.CacheProbeResult.Reuse)
			require.Nil(t, history[0].PelicanConfig.CacheProbeResult.TokenHitRate)
			require.EqualValues(t, 6, sends.Load(), "the exhausted actual-usage budget stops the first scheduled physical call")
			policy, err = budget.GetSettings(ctx)
			require.NoError(t, err)
			policy.TokensPerDay = 100000
			_, err = budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			history = runSchedule(2)
			require.Equal(t, "success", history[0].Status)
			require.Equal(t, "hit_observed", history[0].PelicanConfig.CacheProbeResult.Verdict)
			require.InDelta(t, .8, *history[0].PelicanConfig.CacheProbeResult.TokenHitRate, 1e-12)
			require.Nil(t, history[0].QualityJudgment)
			require.Empty(t, history[0].QualityAction)
			require.Empty(t, history[0].ResponseText)
			// Windows captures and Docker's database clock are independent.
			// Wait for the SQL authority to reach this real capture rather than
			// altering timestamps or accepting a future observation as current.
			require.Eventually(t, func() bool {
				var reached bool
				err := db.QueryRowContext(ctx, `SELECT clock_timestamp()>=$1::timestamptz`, history[0].FinishedAt).Scan(&reached)
				return err == nil && reached
			}, 2*time.Second, 10*time.Millisecond)
			detail := request(http.MethodGet, fmt.Sprintf("/plans/%d/results/%d", plan.ID, history[0].ID), nil)
			require.Equal(t, http.StatusOK, detail.Code, detail.Body.String())
			var loaded service.ScheduledTestResult
			require.NoError(t, json.Unmarshal(detail.Body.Bytes(), &loaded))
			require.Equal(t, "completed", loaded.PelicanConfig.CacheProbeResult.Status)
			require.NotNil(t, loaded.PelicanConfig.CacheProbeResult.Reuse)
			require.Equal(t, history[0].PelicanConfig.CacheProbeResult.Reuse, loaded.PelicanConfig.CacheProbeResult.Reuse)
			for index, round := range loaded.PelicanConfig.CacheProbeResult.Rounds {
				require.NotNil(t, round.Physical)
				require.Equal(t, history[0].PelicanConfig.CacheProbeResult.Rounds[index].Physical, round.Physical)
				if index > 0 {
					require.NotNil(t, round.Physical.IdleMS)
				}
			}
			require.Nil(t, loaded.QualityMeasurementValidity)
			require.Nil(t, loaded.ToolCallValidity)
			fixture := map[string]any{"changed": changed, "recovered": recovered, "scheduled": &loaded}
			fixtures[protocol] = fixture
			require.NotNil(t, loaded.CacheProbeValidity)
			var persistedRoute json.RawMessage
			require.NoError(t, db.QueryRowContext(ctx, `SELECT pelican_config->'_quality_observed_route' FROM scheduled_test_results WHERE id=$1`, loaded.ID).Scan(&persistedRoute))
			var proof service.QualityRouteEvidence
			require.NoError(t, json.Unmarshal(persistedRoute, &proof))
			require.Equal(t, "matching", loaded.CacheProbeValidity.Route.Status, "reason=%s; stored proof matches=%v, capture ahead of SQL clock=%v", loaded.CacheProbeValidity.Route.Reason, proof.MatchesResult(&loaded), proof.ObservedAt.After(loaded.CacheProbeValidity.EvaluatedAt))
			require.Equal(t, 2, loaded.CacheProbeValidity.Version)
			require.Equal(t, "current", loaded.CacheProbeValidity.State, "%+v; JSON run before SQL start=%v, after SQL finish=%v", loaded.CacheProbeValidity, loaded.PelicanConfig.CacheProbeResult.StartedAt.Before(loaded.StartedAt), loaded.PelicanConfig.CacheProbeResult.FinishedAt.After(loaded.FinishedAt))
			require.Equal(t, "observation_current", loaded.CacheProbeValidity.Reason)
			require.Equal(t, 7200, loaded.PelicanConfig.CacheProbeResult.ValidForSeconds)
			require.NotNil(t, loaded.PelicanConfig.CacheProbeResult.RuleVersion)
			require.Equal(t, loaded.PelicanConfig.CacheProbeResult.Rounds[0].Physical.FinishedAt.Add(2*time.Hour), *loaded.CacheProbeValidity.ValidUntil)
			require.Nil(t, loaded.PelicanConfig.CacheProbeResult.ValidUntil, "a current measurement is not a supplier cache TTL")
			cacheReader, supported := repository.NewGroupRepository(client, db).(service.ProcurementCacheScopeEvidenceReader)
			require.True(t, supported)
			actualScope := *loaded.PelicanConfig.CacheProbeResult.Rounds[0].Scope
			var productPolicy service.ProcurementPolicy
			require.NoError(t, json.Unmarshal([]byte(`{"version":10,"revision":1,"min_rate":null,"max_rate":null,"sources":{"account_ids":null},"buckets":{"codes":null},"quality":"not_required","availability":"not_required","source_group_ids":null,"evidence_template":{"version":1,"code":"custom"},"text_cost":"not_required","model_behavior":"not_required","cache":{"mode":"current_probe","min_token_hit_rate":0.8,"min_warm_rounds":2}}`), &productPolicy))
			readCache := func() *service.ProcurementCacheScopeEvidence {
				t.Helper()
				selected, readErr := accounts.GetByID(ctx, accountID)
				require.NoError(t, readErr)
				evidence, readErr := cacheReader.ReadProcurementCacheScopeEvidence(ctx, selected, actualScope)
				require.NoError(t, readErr)
				return evidence
			}
			measured := readCache()
			require.Equal(t, "current", measured.State, "%+v", measured)
			require.Equal(t, loaded.ID, measured.ResultID)
			require.Equal(t, "pass", service.ProcurementCache(&productPolicy, measured, measured.EvaluatedAt).State)
			if sourceMapping != nil {
				var storedSnapshot string
				require.NoError(t, db.QueryRowContext(ctx, `SELECT extra->'upstream_billing_probe' FROM accounts WHERE id=$1`, accountID).Scan(&storedSnapshot))
				var snapshot service.UpstreamBillingProbeSnapshot
				require.NoError(t, json.Unmarshal([]byte(storedSnapshot), &snapshot))
				entry := map[string]any{"model": input.Model, "protocol": actualScope.Protocol, "capability": actualScope.Capability, "context": "all", "group_rate_applies": true, "service_tier": actualScope.ServiceTier, "reasoning_effort": actualScope.ReasoningEffort}
				if speed != "" {
					entry["speed"], entry["thinking_mode"], entry["protocol_options"] = speed, actualScope.ThinkingMode, actualScope.ProtocolOptions
				}
				declaration := map[string]any{"schema_version": 6, "source_version": "speed-cache-source", "observed_at": snapshot.LastAttemptAt, "expires_at": snapshot.FreshUntil, "entries": []any{entry}}
				raw, err := json.Marshal(declaration)
				require.NoError(t, err)
				_, err = db.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(extra,'{upstream_billing_probe,data,rate_applicability}',$2::jsonb) WHERE id=$1`, accountID, string(raw))
				require.NoError(t, err)
				// This explicit fixture declaration is not a diagnostic mutation.
				require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(a)::text FROM accounts a WHERE id=$1`, accountID).Scan(&accountAfter))
				requestScope := actualScope
				requestScope.Model = input.Model
				command := &service.ProcurementPreviewCommand{SourceMapping: &service.ProcurementSourceObservationSelection{ID: sourceMapping.ID, Revision: sourceMapping.Revision, GroupRevision: sourceMapping.SourceGroupRevision, SiteRevision: sourceMapping.SiteRevision},
					Requests: []service.ProfitPreviewRequestScope{{AccountID: accountID, PublicModel: input.Model, Scope: requestScope}}}
				preview := repository.RequireFixtureType[service.ProcurementCatalogRepository](t, repository.NewChannelRepository(db))
				before := sends.Load()
				view, err := preview.PreviewProcurementClassification(ctx, command)
				require.NoError(t, err)
				require.Len(t, view.Results, 1)
				observation := view.Results[0].CacheProbe
				require.NotNil(t, observation)
				require.Equal(t, "matching", observation.ScopeStatus)
				require.Equal(t, loaded.ID, observation.ResultID)
				require.Equal(t, "current", observation.Validity.State)
				fixture["registered_source"] = view
				require.Equal(t, before, sends.Load(), "source and product reads must not trigger new probes")
			}
			*productPolicy.Cache.MinTokenHitRate = .81
			require.Equal(t, "fail", service.ProcurementCache(&productPolicy, measured, measured.EvaluatedAt).State)
			*productPolicy.Cache.MinTokenHitRate = .8
			selected, readErr := accounts.GetByID(ctx, accountID)
			require.NoError(t, readErr)
			wrongScope := actualScope
			if transport == "ws" {
				wrongScope.Protocol = "responses_http"
			} else {
				wrongScope.Stream = false
			}
			wrong, readErr := cacheReader.ReadProcurementCacheScopeEvidence(ctx, selected, wrongScope)
			require.NoError(t, readErr)
			require.Equal(t, "unknown", wrong.State)
			previewService := service.NewChannelService(repository.NewChannelRepository(db), nil, nil, nil, nil)
			previewRouter := gin.New()
			previewRouter.POST("/preview", admin.NewChannelHandler(previewService, nil, nil).ProcurementClassificationPreview)
			var productID int64
			policyJSON, encodeErr := json.Marshal(productPolicy)
			require.NoError(t, encodeErr)
			require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform,rate_multiplier,profit_control_enabled,procurement_policy) VALUES('cache-product',$1,0.5,true,$2::jsonb) RETURNING id`, account.Platform, string(policyJSON)).Scan(&productID))
			publicScope := actualScope
			publicScope.Model = input.Model
			previewCommand := service.ProcurementPreviewCommand{ProductGroupID: &productID, Requests: []service.ProfitPreviewRequestScope{{AccountID: accountID, PublicModel: input.Model, Scope: publicScope}}}
			if sourceMapping != nil {
				previewCommand.EvaluateCandidate = true
				previewCommand.SourceMapping = &service.ProcurementSourceObservationSelection{ID: sourceMapping.ID, Revision: sourceMapping.Revision, GroupRevision: sourceMapping.SourceGroupRevision, SiteRevision: sourceMapping.SiteRevision}
			}
			commandJSON, encodeErr := json.Marshal(previewCommand)
			require.NoError(t, encodeErr)
			previewResponse := httptest.NewRecorder()
			previewRouter.ServeHTTP(previewResponse, httptest.NewRequest(http.MethodPost, "/preview", bytes.NewReader(commandJSON)))
			require.Equal(t, http.StatusOK, previewResponse.Code, previewResponse.Body.String())
			var preview struct {
				Data service.ProcurementClassificationPreview `json:"data"`
			}
			require.NoError(t, json.Unmarshal(previewResponse.Body.Bytes(), &preview))
			require.Len(t, preview.Data.Results, 1)
			projected := preview.Data.Results[0].Product
			require.NotNil(t, projected)
			require.NotNil(t, projected.Cache)
			require.Equal(t, "pass", projected.Cache.State, "%+v", projected.Cache)
			require.Equal(t, measured.ResultID, projected.Cache.Evidence.ResultID)
			require.Equal(t, "not_evaluated", preview.Data.Results[0].Qualification)
			if sourceMapping != nil {
				result := preview.Data.Results[0]
				require.Equal(t, "matching", result.SourceObservation.State)
				require.False(t, result.SourceObservation.Dispatchable)
				require.Equal(t, "matching", result.CacheProbe.ScopeStatus)
				require.Equal(t, projected.Cache.Evidence.ResultID, result.CacheProbe.ResultID)
				require.Equal(t, preview.Data.ObservedAt, result.CacheProbe.Validity.EvaluatedAt)
				require.Equal(t, "current", result.CacheProbe.Validity.State)
			}
			fixture["cache_product_preview"] = preview.Data
			var savedConfig string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT pelican_config::text FROM scheduled_test_results WHERE id=$1`, loaded.ID).Scan(&savedConfig))
			require.Contains(t, savedConfig, "_quality_observed_route")
			for _, variant := range []string{"legacy", "tampered", "changed"} {
				switch variant {
				case "legacy":
					_, err = db.ExecContext(ctx, `UPDATE scheduled_test_results SET pelican_config=pelican_config-'_quality_observed_route' WHERE id=$1`, loaded.ID)
				case "tampered":
					_, err = db.ExecContext(ctx, `UPDATE scheduled_test_results SET pelican_config=jsonb_set(pelican_config,'{cache_probe_result,token_hit_rate}','0.99') WHERE id=$1`, loaded.ID)
				case "changed":
					_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=jsonb_set(credentials,'{api_key}','"changed-after-cache-fixture"') WHERE id=$1`, accountID)
				}
				require.NoError(t, err)
				stale, readErr := repository.NewScheduledTestResultRepository(db).GetResult(ctx, plan.ID, loaded.ID)
				require.NoError(t, readErr)
				require.NotEqual(t, "matching", stale.CacheProbeValidity.Route.Status, variant)
				require.Equal(t, "unknown", stale.CacheProbeValidity.State, variant)
				require.Equal(t, "unknown", readCache().State, variant)
				_, err = db.ExecContext(ctx, `UPDATE scheduled_test_results SET pelican_config=$2::jsonb WHERE id=$1`, loaded.ID, savedConfig)
				require.NoError(t, err)
				if variant == "changed" {
					_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=($2::jsonb)->'credentials' WHERE id=$1`, accountID, accountAfter)
					require.NoError(t, err)
					// Account revisions change only because of these two explicit fixture edits.
					require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(a)::text FROM accounts a WHERE id=$1`, accountID).Scan(&accountAfter))
				}
				restored, readErr := repository.NewScheduledTestResultRepository(db).GetResult(ctx, plan.ID, loaded.ID)
				require.NoError(t, readErr)
				require.Equal(t, "matching", restored.CacheProbeValidity.Route.Status)
				require.Equal(t, "current", restored.CacheProbeValidity.State)
				require.Equal(t, "current", readCache().State)
			}
			for _, boundary := range []string{"paused", "rule", "running", "new-failure", "new-deferral"} {
				t.Run("current-evidence/"+boundary, func(t *testing.T) {
					current, getErr := plans.GetByID(ctx, plan.ID)
					require.NoError(t, getErr)
					var newerID int64
					switch boundary {
					case "paused":
						_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, plan.ID)
					case "rule":
						_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET updated_at=updated_at+interval '1 second' WHERE id=$1`, plan.ID)
					case "running":
						_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET running_until=clock_timestamp()+interval '1 minute' WHERE id=$1`, plan.ID)
					default:
						status := "failed"
						if boundary == "new-deferral" {
							status = "skipped"
						}
						cfg, encodeErr := json.Marshal(map[string]any{"question_kind": service.UpstreamCacheQuestionKind, "model_id": input.Model})
						require.NoError(t, encodeErr)
						err = db.QueryRowContext(ctx, `INSERT INTO scheduled_test_results(plan_id,status,started_at,finished_at,pelican_config) VALUES($1,$2,clock_timestamp(),clock_timestamp(),$3::jsonb) RETURNING id`, plan.ID, status, string(cfg)).Scan(&newerID)
					}
					require.NoError(t, err)
					stale, getErr := results.GetResult(ctx, plan.ID, loaded.ID)
					require.NoError(t, getErr)
					require.Equal(t, "unknown", stale.CacheProbeValidity.State)
					require.Equal(t, "unknown", readCache().State)
					if newerID > 0 {
						require.Equal(t, "measurement_superseded", stale.CacheProbeValidity.Reason)
						_, err = db.ExecContext(ctx, `DELETE FROM scheduled_test_results WHERE id=$1`, newerID)
						require.NoError(t, err)
					}
					_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=$2,updated_at=$3,running_until=NULL WHERE id=$1`, plan.ID, current.Enabled, current.UpdatedAt)
					require.NoError(t, err)
					restored, getErr := results.GetResult(ctx, plan.ID, loaded.ID)
					require.NoError(t, getErr)
					require.Equal(t, "current", restored.CacheProbeValidity.State)
				})
			}
			boundaries := []string{"same-model-failure", "same-model-running", "other-model-failure"}
			if transport == "responses" || transport == "ws" {
				boundaries = append(boundaries, "other-capability-failure", "other-capability-running", "invalid-capability-running")
			}
			if messages {
				boundaries = append(boundaries, "other-speed-failure", "other-speed-running", "unspecified-speed-failure", "null-speed-running", "invalid-speed-running")
			}
			for _, boundary := range boundaries {
				t.Run("another-plan/"+boundary, func(t *testing.T) {
					sibling, getErr := plans.GetByID(ctx, plan.ID)
					require.NoError(t, getErr)
					if strings.HasPrefix(boundary, "other-capability-") {
						if functions {
							sibling.PelicanConfig.CacheProbe.Version, sibling.PelicanConfig.CacheProbe.Capability = 2, ""
						} else {
							sibling.PelicanConfig.CacheProbe.Version, sibling.PelicanConfig.CacheProbe.Capability = 3, "client_function"
						}
					}
					otherSpeed := "standard"
					if speed == otherSpeed {
						otherSpeed = "fast"
					}
					if strings.HasPrefix(boundary, "other-speed-") {
						sibling.PelicanConfig.CacheProbe.Speed = otherSpeed
					} else if boundary == "unspecified-speed-failure" {
						sibling.PelicanConfig.CacheProbe.Speed = ""
					}
					createdSibling, createErr := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: accountID, ModelID: input.Model, CronExpression: "0 * * * *", Enabled: false, MaxResults: 10, PelicanConfig: sibling.PelicanConfig})
					require.NoError(t, createErr)
					defer func() {
						_, _ = db.ExecContext(context.Background(), `DELETE FROM scheduled_test_plans WHERE id=$1`, createdSibling.ID)
					}()
					if boundary == "invalid-capability-running" {
						_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET pelican_config=jsonb_set(pelican_config,'{cache_probe,capability}','null'::jsonb) WHERE id=$1`, createdSibling.ID)
						require.NoError(t, err)
					}
					if boundary == "null-speed-running" || boundary == "invalid-speed-running" {
						value := "null"
						if boundary == "invalid-speed-running" {
							value = `"priority"`
						}
						_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET pelican_config=jsonb_set(pelican_config,'{cache_probe,speed}',$2::jsonb) WHERE id=$1`, createdSibling.ID, value)
						require.NoError(t, err)
					}
					if strings.HasSuffix(boundary, "-running") {
						_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET running_until=clock_timestamp()+interval '1 minute' WHERE id=$1`, createdSibling.ID)
					} else {
						model := input.Model
						if boundary == "other-model-failure" {
							model = "other-model-fixture"
						}
						cfg, encodeErr := json.Marshal(map[string]any{"question_kind": service.UpstreamCacheQuestionKind, "model_id": model})
						require.NoError(t, encodeErr)
						_, err = db.ExecContext(ctx, `INSERT INTO scheduled_test_results(plan_id,status,started_at,finished_at,pelican_config) VALUES($1,'failed',clock_timestamp(),clock_timestamp(),$2::jsonb)`, createdSibling.ID, string(cfg))
					}
					require.NoError(t, err)
					observed, getErr := results.GetResult(ctx, plan.ID, loaded.ID)
					require.NoError(t, getErr)
					otherScope := strings.HasPrefix(boundary, "other-capability-") || boundary == "other-model-failure" || strings.HasPrefix(boundary, "other-speed-") || boundary == "unspecified-speed-failure" && speed != ""
					if otherScope {
						require.Equal(t, "current", observed.CacheProbeValidity.State)
						require.Equal(t, "current", readCache().State)
					} else {
						require.Equal(t, "unknown", observed.CacheProbeValidity.State)
						require.Equal(t, "unknown", readCache().State)
						want := "measurement_superseded"
						if strings.HasSuffix(boundary, "-running") {
							want = "measurement_running"
						}
						require.Equal(t, want, observed.CacheProbeValidity.Reason)
					}
					if sourceMapping != nil {
						before := sends.Load()
						response := httptest.NewRecorder()
						previewRouter.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/preview", bytes.NewReader(commandJSON)))
						require.Equal(t, http.StatusOK, response.Code, response.Body.String())
						var view struct {
							Data service.ProcurementClassificationPreview `json:"data"`
						}
						require.NoError(t, json.Unmarshal(response.Body.Bytes(), &view))
						require.Len(t, view.Data.Results, 1)
						result := view.Data.Results[0]
						require.Equal(t, "matching", result.SourceObservation.State)
						if otherScope {
							require.Equal(t, "historical", result.CacheProbe.Status)
							require.Equal(t, loaded.ID, result.CacheProbe.ResultID, "another speed must not replace this source observation")
							require.Equal(t, "matching", result.CacheProbe.ScopeStatus)
							require.Equal(t, "current", result.CacheProbe.Validity.State)
							require.Equal(t, "pass", result.Product.Cache.State)
							require.Equal(t, result.CacheProbe.ResultID, result.Product.Cache.Evidence.ResultID)
						} else {
							require.NotEqual(t, "pass", result.Product.Cache.State)
							if result.CacheProbe.Validity != nil {
								require.NotEqual(t, "current", result.CacheProbe.Validity.State)
							}
						}
						require.Equal(t, before, sends.Load(), "reading scope-specific evidence does not execute a probe")
					}
				})
			}
			require.EqualValues(t, 9, sends.Load())
			if speed != "" {
				require.Equal(t, speed, actualScope.Speed)
				require.Equal(t, 6, actualScope.Version)
				for _, otherSpeed := range []string{"", "standard", "fast"} {
					if otherSpeed == speed {
						continue
					}
					otherScope := actualScope
					otherScope.Speed = otherSpeed
					if otherSpeed == "" {
						otherScope.Version = 2
					}
					other, readErr := cacheReader.ReadProcurementCacheScopeEvidence(ctx, selected, otherScope)
					require.NoError(t, readErr)
					require.NotEqual(t, "current", other.State, "another speed must not borrow this cache observation")
				}
			}
			summary, err = budget.Summary(ctx)
			require.NoError(t, err)
			require.EqualValues(t, 9+handshakes.Load(), summary.DayUsed)
			require.EqualValues(t, 18018, summary.DayTokens)
			require.Zero(t, summary.ActiveRequests)
			require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(a)::text FROM accounts a WHERE id=$1`, accountID).Scan(&accountBefore))
			require.Equal(t, accountAfter, accountBefore, "automatic observation must preserve the entire account row")
			for _, private := range []string{"cache-route-private", server.URL, "CACHE_OK", "Reference 1", "fingerprint"} {
				require.NotContains(t, detail.Body.String(), private)
			}
			paused := request(http.MethodPut, fmt.Sprintf("/plans/%d", plan.ID), map[string]any{"enabled": false})
			require.Equal(t, http.StatusOK, paused.Code, paused.Body.String())
			_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET next_run_at=clock_timestamp()-interval '1 minute' WHERE id=$1`, plan.ID)
			require.NoError(t, err)
			due, err := repository.NewScheduledTestPlanRepository(db).ListDue(ctx, time.Now())
			require.NoError(t, err)
			require.Empty(t, due, "a paused cache plan remains paused after repository reconstruction")
			require.EqualValues(t, 9, sends.Load())
		})
	}
	if path := os.Getenv("SUB2API_TEST_CACHE_ROUTE_FIXTURE"); path != "" {
		raw, err := json.Marshal(fixtures)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, raw, 0600))
	}
}

func TestUpstreamCacheProbeWaitsForConnectivityLease(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var sends, active, maximum atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		number := sends.Add(1)
		current := active.Add(1)
		defer active.Add(-1)
		for old := maximum.Load(); current > old && !maximum.CompareAndSwap(old, current); old = maximum.Load() {
		}
		if number == 1 {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"CACHE_OK\"}\n\n")
		read := 0
		if number > 2 {
			read = 1600
		}
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"model\":\"fixture-model\",\"usage\":{\"input_tokens\":2000,\"input_tokens_details\":{\"cached_tokens\":%d},\"output_tokens\":2,\"total_tokens\":2002}}}\n\n", read)
	}))
	t.Cleanup(server.Close)
	cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
	accounts := repository.NewAccountRepository(client, db, nil)
	account := &service.Account{Name: "connectivity-cache-runner", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 2,
		Credentials: map[string]any{"api_key": "lease-private-fixture", "base_url": server.URL}, Extra: map[string]any{"openai_responses_mode": "force_responses"}}
	require.NoError(t, accounts.Create(ctx, account))
	budget := repository.NewMonitoringProbeBudgetRepository(db)
	policy := service.DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RecoveryReservePercent = true, 0
	_, err := budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	tester := service.NewAccountTestService(accounts, nil, nil, nil, nil, repository.NewHTTPUpstream(cfg), cfg, nil)
	tester.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(budget))
	plans := repository.NewScheduledTestPlanRepository(db)
	results := repository.NewScheduledTestResultRepository(db)
	scheduled := service.NewScheduledTestService(plans, results)
	now := time.Now().UTC().Truncate(time.Microsecond)
	due := now.Add(-time.Minute)
	connectivity, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: account.ID, ModelID: "fixture-model", CronExpression: "* * * * *", Enabled: true, MaxResults: 10, NextRunAt: &due})
	require.NoError(t, err)
	cache, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: account.ID, ModelID: "fixture-model", CronExpression: "* * * * *", Enabled: true, MaxResults: 10, NextRunAt: &due,
		PelicanConfig: &service.PelicanTestConfig{QuestionKind: service.UpstreamCacheQuestionKind, ModelID: "fixture-model", ParallelCount: 1, CacheProbe: &service.UpstreamCacheProbeInput{Model: "fixture-model", IntervalsMS: []int{0}, PrefixBlocks: 16, TimeoutSeconds: 10}}})
	require.NoError(t, err)
	runner := service.NewScheduledTestRunnerService(plans, scheduled, tester, nil, cfg)
	peer := service.NewScheduledTestRunnerService(repository.NewScheduledTestPlanRepository(db), service.NewScheduledTestService(repository.NewScheduledTestPlanRepository(db), repository.NewScheduledTestResultRepository(db)), tester, nil, cfg)
	t.Cleanup(runner.Stop)
	t.Cleanup(peer.Stop)
	completed := make(chan bool, 1)
	finished := make(chan struct{})
	go func() { defer close(finished); completed <- runner.RunQuotaScheduledPlanForTesting(ctx, connectivity) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-release:
		default:
			close(release)
		}
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
		}
	})
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("connectivity request did not reach local upstream")
	}
	var before string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(a)::text FROM accounts a WHERE id=$1`, account.ID).Scan(&before))
	require.False(t, peer.RunQuotaScheduledPlanForTesting(ctx, cache), "in-flight connectivity prevents the peer cache runner from sending")
	require.EqualValues(t, 1, sends.Load())
	history, err := results.ListByPlanID(ctx, cache.ID, 10)
	require.NoError(t, err)
	require.Empty(t, history)
	stillDue, err := plans.GetByID(ctx, cache.ID)
	require.NoError(t, err)
	require.Equal(t, due, *stillDue.NextRunAt)
	require.Nil(t, stillDue.RunningUntil)
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, summary.DayUsed)
	require.EqualValues(t, 1, summary.ActiveRequests)
	close(release)
	select {
	case ok := <-completed:
		require.True(t, ok)
	case <-time.After(10 * time.Second):
		t.Fatal("connectivity did not finish after release")
	}
	require.True(t, peer.RunQuotaScheduledPlanForTesting(ctx, stillDue), "same due cache plan resumes after original finish")
	require.EqualValues(t, 3, sends.Load())
	require.EqualValues(t, 1, maximum.Load())
	require.Zero(t, active.Load())
	history, err = results.ListByPlanID(ctx, cache.ID, 10)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, "success", history[0].Status)
	require.Equal(t, "hit_observed", history[0].PelicanConfig.CacheProbeResult.Verdict)
	loaded, err := repository.NewScheduledTestResultRepository(db).GetResult(ctx, cache.ID, history[0].ID)
	require.NoError(t, err)
	require.Equal(t, "matching", loaded.CacheProbeValidity.Route.Status)
	summary, err = budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 3, summary.DayUsed)
	require.Zero(t, summary.ActiveRequests)
	connectivityHistory, err := results.ListByPlanID(ctx, connectivity.ID, 10)
	require.NoError(t, err)
	require.Len(t, connectivityHistory, 1)
	require.Equal(t, "success", connectivityHistory[0].Status)
	var after string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(a)::text FROM accounts a WHERE id=$1`, account.ID).Scan(&after))
	require.Equal(t, before, after, "lease contention does not mutate account state")
	var usage int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs WHERE account_id=$1`, account.ID).Scan(&usage))
	require.Zero(t, usage)
}
