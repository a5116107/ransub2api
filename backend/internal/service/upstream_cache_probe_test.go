package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestUpstreamCacheProbeNativeWS(t *testing.T) {
	for _, testCase := range []string{"hit", "functions", "miss", "options", "legacy", "missing_usage", "invalid_usage", "partial", "bad_terminal", "failed", "handshake_failed", "budget_handshake", "budget_generation", "key_changed", "transport_changed", "prewarm", "canceled", "function-failed", "function-budget_generation", "function-missing_usage", "function-canceled", "function-key_changed"} {
		t.Run(testCase, func(t *testing.T) {
			scenario := strings.TrimPrefix(testCase, "function-")
			functions := scenario != testCase || scenario == "functions"
			var sends, handshakes, httpSends atomic.Int32
			var bodies []string
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var mutate func()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					httpSends.Add(1)
					http.Error(w, "unexpected fallback", 400)
					return
				}
				handshakes.Add(1)
				if scenario == "handshake_failed" {
					http.Error(w, "local handshake failure", 502)
					return
				}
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
					n := sends.Add(1)
					bodies = append(bodies, string(raw))
					var payload map[string]any
					require.NoError(t, json.Unmarshal(raw, &payload))
					require.Equal(t, "response.create", payload["type"])
					require.EqualValues(t, 256, payload["max_output_tokens"])
					if scenario == "options" {
						require.Equal(t, "priority", payload["service_tier"])
						require.Equal(t, "low", assertions.Type[map[string]any](t, payload["reasoning"])["effort"])
					}
					if functions {
						require.True(t, upstreamCacheProbeFunctionPayload(raw))
					}
					for _, key := range []string{"instructions", "temperature", "previous_response_id", "generate"} {
						require.NotContains(t, payload, key)
					}
					if mutate != nil && n == 1 {
						mutate()
					}
					if scenario == "failed" {
						_ = conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"error","error":{"type":"server_error","code":"server_error","message":"local failure"}}`))
						return
					}
					if conn.Write(r.Context(), coderws.MessageText, []byte(`{"type":"response.output_text.delta","delta":"CACHE_OK"}`)) != nil {
						return
					}
					status, event := "completed", "response.completed"
					if scenario == "partial" {
						status, event = "incomplete", "response.incomplete"
					} else if scenario == "bad_terminal" {
						status = "incomplete"
					}
					cached := 0
					if n > 1 && scenario != "miss" {
						cached = 1600
					}
					usage := fmt.Sprintf(`,"usage":{"input_tokens":2000,"input_tokens_details":{"cached_tokens":%d},"output_tokens":2,"output_tokens_details":{"reasoning_tokens":0}}`, cached)
					if scenario == "missing_usage" {
						usage = ""
					}
					if scenario == "invalid_usage" {
						usage = `,"usage":{"input_tokens":2000,"input_tokens_details":{"cached_tokens":-1},"output_tokens":2}`
					}
					terminal := fmt.Sprintf(`{"type":%q,"response":{"id":"resp_cache_%d","status":%q,"model":"wire-model"%s}}`, event, n, status, usage)
					if conn.Write(r.Context(), coderws.MessageText, []byte(terminal)) != nil {
						return
					}
				}
			}))
			t.Cleanup(server.Close)
			svc, gateway, account := availabilityWSTestServices(t, server)
			account.Credentials["model_mapping"] = map[string]any{"public-model": "wire-model"}
			gateway.cfg.Gateway.OpenAIWS.PrewarmGenerateEnabled = scenario == "prewarm"
			if scenario == "key_changed" || scenario == "transport_changed" {
				var current atomic.Pointer[Account]
				current.Store(account)
				svc.accountRepo = &upstreamCacheProbeRepo{read: func(context.Context) (*Account, error) { return current.Load(), nil }}
				mutate = func() {
					changed := *account
					changed.Credentials = map[string]any{"api_key": "changed", "base_url": server.URL, "model_mapping": map[string]any{"public-model": "wire-model"}}
					if scenario == "transport_changed" {
						changed = *account
						changed.Extra = map[string]any{"responses_websockets_v2_enabled": false}
					}
					current.Store(&changed)
				}
			} else if scenario == "canceled" {
				mutate = cancel
			}
			budget := &monitoringBudgetRepoStub{}
			if scenario == "budget_handshake" || scenario == "budget_generation" {
				budget.denyAt = 1
				if scenario == "budget_generation" {
					budget.denyAt = 2
				}
				budget.err = &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}
			}
			svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
			input := UpstreamCacheProbeInput{Version: 2, Model: "public-model", IntervalsMS: []int{0, 1}, PrefixBlocks: 16, TimeoutSeconds: 10}
			if scenario == "options" {
				input.ReasoningEffort, input.ServiceTier = "low", "priority"
			}
			if functions {
				input.Version, input.Capability = 3, "client_function"
			}
			if scenario == "legacy" {
				input.Version = 0
			}
			run, err := svc.RunUpstreamCacheProbe(ctx, account.ID, input, nil)
			require.Zero(t, httpSends.Load())
			if scenario == "legacy" {
				require.Error(t, err)
				require.Zero(t, sends.Load())
				require.Zero(t, handshakes.Load())
				return
			}
			require.NoError(t, err)
			if scenario == "hit" || scenario == "miss" || scenario == "prewarm" || scenario == "options" || scenario == "functions" {
				require.Equal(t, "completed", run.Status, "reason=%s rounds=%+v", run.Reason, run.Rounds)
				require.EqualValues(t, 3, sends.Load())
				require.Greater(t, commonCacheProbePrefix(bodies[0], bodies[1]), 7000)
				require.NotNil(t, run.Reuse)
				require.Equal(t, "responses_ws_v2", run.Rounds[0].Scope.Protocol)
				require.Equal(t, input.capability(), run.Rounds[0].Scope.Capability)
				require.Equal(t, "physical_websocket_turn_responses_terminal_usage", run.Rounds[0].Cache.Scope)
				for _, round := range run.Rounds {
					require.NotNil(t, round.Physical)
					require.NotNil(t, round.OutputTokens)
					require.EqualValues(t, 2, *round.OutputTokens)
				}
				if scenario == "miss" {
					require.InDelta(t, 0, *run.TokenHitRate, 1e-12)
				} else {
					require.InDelta(t, .8, *run.TokenHitRate, 1e-12)
				}
				var tokens int64
				for _, usage := range budget.usages {
					tokens += usage.Tokens
				}
				require.EqualValues(t, 6006, tokens)
			} else {
				require.NotEqual(t, "completed", run.Status)
				require.Nil(t, run.TokenHitRate)
				require.LessOrEqual(t, sends.Load(), int32(1))
				require.LessOrEqual(t, handshakes.Load(), int32(1))
			}
			acquired := len(budget.requests)
			if budget.denyAt > 0 {
				acquired--
			}
			require.Equal(t, acquired, budget.released)
		})
	}
}

func TestUpstreamCacheProbeWSFinalPhysicalFence(t *testing.T) {
	for _, testCase := range []string{"valid", "prepared", "legacy", "wrong-key", "wrong-model", "wrong-tier", "wrong-effort", "max-output", "instructions", "tools", "temperature", "generate", "second-send", "account-missing", "canceled", "function-valid", "function-choice", "function-schema", "function-removed", "function-second-send"} {
		t.Run(testCase, func(t *testing.T) {
			scenario := strings.TrimPrefix(testCase, "function-")
			functions := scenario != testCase
			account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
				Credentials: map[string]any{"api_key": "cache-fixture", "base_url": "https://cache-fixture.invalid", "model_mapping": map[string]any{"public-model": "wire-model"}},
				Extra:       map[string]any{"responses_websockets_v2_enabled": true}}
			gateway := &OpenAIGatewayService{cfg: newOpenAIWSExecutionScopeTestConfig()}
			repo := &upstreamCacheProbeRepo{account: account}
			runtime := &upstreamCacheProbeRuntime{service: &AccountTestService{accountRepo: repo, openaiGatewayService: gateway}, accountID: account.ID, model: "public-model", fingerprint: AccountRouteFingerprint(account), nativeWS: true,
				input: UpstreamCacheProbeInput{Version: 2}}
			ctx, cancel := context.WithCancel(context.WithValue(t.Context(), upstreamCacheProbeKey{}, runtime))
			defer cancel()
			header := http.Header{"Authorization": {"Bearer cache-fixture"}}
			if scenario == "wrong-key" {
				header.Set("Authorization", "Bearer another-fixture")
			}
			binding := gateway.bindOpenAIWSHandshake(account, "wire-model", header, "wss://cache-fixture.invalid/v1/responses")
			payload := map[string]any{"type": "response.create", "model": "wire-model", "input": "synthetic prefix", "max_output_tokens": 256}
			if functions {
				runtime.input.Version, runtime.input.Capability = 3, "client_function"
				applyUpstreamCacheProbePayload(ctx, payload, false)
			}
			switch scenario {
			case "choice":
				payload["tool_choice"] = "auto"
			case "schema":
				payload["tools"] = json.RawMessage(`[{"type":"function","name":"other","parameters":{"type":"object"}}]`)
			case "removed":
				delete(payload, "tools")
			case "legacy":
				runtime.input.Version = 0
			case "wrong-model":
				payload["model"] = "another-model"
			case "wrong-tier":
				payload["service_tier"] = "priority"
			case "wrong-effort":
				payload["reasoning"] = map[string]any{"effort": "low"}
			case "max-output":
				payload["max_output_tokens"] = 4096
			case "instructions", "tools", "temperature", "generate":
				payload[scenario] = "unexpected"
			case "account-missing":
				repo.account = nil
			case "canceled":
				cancel()
			}
			var wire any = payload
			if scenario == "prepared" {
				raw, err := json.Marshal(payload)
				require.NoError(t, err)
				wire = openAIWSPreparedJSON(raw)
			}
			err := admitUpstreamCacheProbeWS(ctx, account, binding, wire)
			if scenario == "valid" || scenario == "prepared" || scenario == "second-send" {
				require.NoError(t, err)
				require.EqualValues(t, 1, runtime.physical.Load())
				if scenario == "second-send" {
					require.Error(t, admitUpstreamCacheProbeWS(ctx, account, binding, wire))
				}
			} else {
				require.Error(t, err)
				require.Zero(t, runtime.physical.Load(), "invalid payloads consume no generation allowance")
			}
			require.NoError(t, admitUpstreamCacheProbeWS(t.Context(), account, nil, wire), "ordinary requests retain the original behavior")
		})
	}
}

func TestUpstreamCacheProbeWSPhysicalBounds(t *testing.T) {
	for _, scenario := range []string{"valid", "extra-attempt", "no-terminal", "no-upstream", "failed", "canceled", "late-terminal", "nan"} {
		t.Run(scenario, func(t *testing.T) {
			base, end := time.Now(), 50.0
			snapshot := &requesttiming.Snapshot{TTFTMode: "ws_turn", StartedAt: base, TotalMS: 60, Outcome: "success", Attempts: []requesttiming.Attempt{{Kind: "ws_turn", Terminal: "completed", Number: 1, EndMS: &end, Events: map[string]float64{"first_upstream_event": 10, "terminal": 40}}}}
			switch scenario {
			case "extra-attempt":
				snapshot.Attempts = append(snapshot.Attempts, snapshot.Attempts[0])
			case "no-terminal":
				delete(snapshot.Attempts[0].Events, "terminal")
			case "no-upstream":
				delete(snapshot.Attempts[0].Events, "first_upstream_event")
			case "failed":
				snapshot.Attempts[0].Terminal = "failed"
			case "canceled":
				snapshot.Canceled = true
			case "late-terminal":
				snapshot.Attempts[0].Events["terminal"] = 51
			case "nan":
				snapshot.Attempts[0].Events["terminal"] = math.NaN()
			}
			physical := upstreamCacheProbePhysicalObservation(snapshot, base, base.Add(time.Second))
			if scenario == "valid" {
				require.NotNil(t, physical)
				require.Equal(t, base.UTC(), physical.StartedAt)
				require.Equal(t, base.Add(40*time.Millisecond).UTC(), physical.FinishedAt)
			} else {
				require.Nil(t, physical)
			}
		})
	}
}

func TestUpstreamCacheProbeInput(t *testing.T) {
	valid := UpstreamCacheProbeInput{Model: "public-model", IntervalsMS: []int{0, 1}, PrefixBlocks: 16, TimeoutSeconds: 10}
	require.NoError(t, valid.Validate())
	for _, change := range []func(*UpstreamCacheProbeInput){
		func(p *UpstreamCacheProbeInput) { p.Version = 1 },
		func(p *UpstreamCacheProbeInput) { p.Version = 3 },
		func(p *UpstreamCacheProbeInput) { p.Model = "" },
		func(p *UpstreamCacheProbeInput) { p.IntervalsMS = nil },
		func(p *UpstreamCacheProbeInput) { p.IntervalsMS = []int{-1} },
		func(p *UpstreamCacheProbeInput) { p.IntervalsMS = []int{10001} },
		func(p *UpstreamCacheProbeInput) { p.IntervalsMS = make([]int, 6) },
		func(p *UpstreamCacheProbeInput) { p.PrefixBlocks = 15 },
		func(p *UpstreamCacheProbeInput) { p.TimeoutSeconds = 121 },
		func(p *UpstreamCacheProbeInput) { p.ReasoningEffort = "other" },
		func(p *UpstreamCacheProbeInput) { p.ServiceTier = "other" },
	} {
		input := valid
		change(&input)
		require.Error(t, input.Validate())
	}
}

func TestUpstreamCacheProbeFunctionContract(t *testing.T) {
	input := UpstreamCacheProbeInput{Version: 3, Capability: "client_function", Model: "public-model", IntervalsMS: []int{0}, PrefixBlocks: 16, TimeoutSeconds: 10}
	require.NoError(t, input.Validate())
	for _, version := range []int{0, 1, 2, 4} {
		bad := input
		bad.Version = version
		require.Error(t, bad.Validate())
	}
	for _, capability := range []string{"", "text", "unknown"} {
		bad := input
		bad.Capability = capability
		require.Error(t, bad.Validate())
	}
	for _, scenario := range []string{"valid", "choice", "parallel", "schema", "removed", "service_tool"} {
		t.Run(scenario, func(t *testing.T) {
			runtime := &upstreamCacheProbeRuntime{input: input, platform: PlatformOpenAI}
			ctx := context.WithValue(t.Context(), upstreamCacheProbeKey{}, runtime)
			payload := map[string]any{"model": "wire", "stream": true, "input": "public"}
			applyUpstreamCacheProbePayload(ctx, payload, false)
			switch scenario {
			case "choice":
				payload["tool_choice"] = "auto"
			case "parallel":
				payload["parallel_tool_calls"] = true
			case "schema":
				payload["tools"] = json.RawMessage(`[{"type":"function","name":"different","parameters":{"type":"object"}}]`)
			case "removed":
				delete(payload, "tools")
			case "service_tool":
				payload["tools"] = json.RawMessage(`[{"type":"web_search"}]`)
			}
			raw, err := json.Marshal(payload)
			require.NoError(t, err)
			require.Equal(t, scenario == "valid", upstreamCacheProbeFunctionPayload(raw))
		})
	}
}

func TestUpstreamCacheProbeConfiguredGroupSelector(t *testing.T) {
	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini} {
		for _, scenario := range []string{"none", "same", "wire-lowercase", "missing", "wrong", "unconfigured", "duplicate", "multi", "invalid", "empty", "template"} {
			t.Run(platform+"/"+scenario, func(t *testing.T) {
				account := &Account{ID: 7, Platform: platform, Type: AccountTypeAPIKey, Credentials: map[string]any{
					"api_key": "group-key-fixture", "base_url": "https://group-fixture.example.test", "header_override_enabled": true,
					"header_overrides": map[string]any{APIKeyGroupHeader: "2"},
				}}
				address := "https://group-fixture.example.test/v1/responses"
				if platform == PlatformAnthropic {
					address = "https://group-fixture.example.test/v1/messages?beta=true"
				}
				if platform == PlatformGemini {
					address = "https://group-fixture.example.test/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse"
				}
				request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, address, strings.NewReader(`{}`))
				require.NoError(t, err)
				switch platform {
				case PlatformOpenAI:
					request.Header.Set("Authorization", "Bearer group-key-fixture")
				case PlatformAnthropic:
					setAnthropicAPIKeyAuthHeader(request.Header, account, "group-key-fixture", account.GetBaseURL())
				case PlatformGemini:
					request.Header.Set("X-Goog-Api-Key", "group-key-fixture")
				}
				request.Header.Set(APIKeyGroupHeader, "2")
				switch scenario {
				case "none":
					delete(account.Credentials, "header_overrides")
					request.Header.Del(APIKeyGroupHeader)
				case "wire-lowercase":
					request.Header.Del(APIKeyGroupHeader)
					request.Header[strings.ToLower(APIKeyGroupHeader)] = []string{"2"}
				case "missing":
					request.Header.Del(APIKeyGroupHeader)
				case "wrong":
					request.Header.Set(APIKeyGroupHeader, "3")
				case "unconfigured":
					delete(account.Credentials, "header_overrides")
				case "duplicate":
					request.Header[strings.ToLower(APIKeyGroupHeader)] = []string{"2"}
				case "multi":
					request.Header.Add(APIKeyGroupHeader, "3")
				case "invalid":
					request.Header.Set(APIKeyGroupHeader, "02")
				case "empty":
					request.Header[APIKeyGroupHeader] = []string{""}
				case "template":
					account.Credentials["header_overrides"] = map[string]any{APIKeyGroupHeader: "{{user_id}}"}
				}
				proof := configuredAPIKeyRouteForRequest(account, request, "")
				if scenario == "none" || platform == PlatformGemini && scenario == "missing" || platform != PlatformGemini && (scenario == "same" || scenario == "wire-lowercase") {
					require.NotNil(t, proof)
				} else {
					require.Nil(t, proof, "a final wire group must agree with the account's effective static group")
				}
			})
		}
	}
}

func TestUpstreamCacheProbeFinalGroupAssociation(t *testing.T) {
	for _, protocol := range []string{"responses", "chat", "messages", "gemini"} {
		for _, change := range []string{"valid", "changed", "lost-or-added", "duplicate", "in-place"} {
			t.Run(protocol+"/"+change, func(t *testing.T) {
				var sends atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
					count := sends.Add(1)
					group := "2"
					if protocol == "gemini" {
						group = ""
					}
					require.Equal(t, group, request.Header.Get(APIKeyGroupHeader))
					read := 1600
					if count%3 == 1 {
						read = 0
					}
					w.Header().Set("Content-Type", "text/event-stream")
					switch protocol {
					case "responses":
						_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"CACHE_OK\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":2000,\"input_tokens_details\":{\"cached_tokens\":%d},\"output_tokens\":2,\"total_tokens\":2002}}}\n\n", read)
					case "chat":
						_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"CACHE_OK\"},\"finish_reason\":null}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":2000,\"prompt_tokens_details\":{\"cached_tokens\":%d},\"completion_tokens\":2,\"total_tokens\":2002}}\n\ndata: [DONE]\n\n", read)
					case "messages":
						_, _ = fmt.Fprintf(w, "data: {\"type\":\"message_start\",\"message\":{\"role\":\"assistant\",\"usage\":{\"input_tokens\":%d,\"cache_read_input_tokens\":%d,\"cache_creation_input_tokens\":0,\"output_tokens\":0}}}\n\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"CACHE_OK\"}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\ndata: {\"type\":\"message_stop\"}\n\n", 2000-read, read)
					case "gemini":
						_, _ = fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"CACHE_OK\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":2000,\"cachedContentTokenCount\":%d,\"candidatesTokenCount\":2,\"thoughtsTokenCount\":0,\"totalTokenCount\":2002}}\n\n", read)
					}
				}))
				t.Cleanup(server.Close)
				recovering := false
				svc, budget := cacheProbeHTTPFixture(func(request *http.Request) (*http.Response, error) {
					response, err := server.Client().Do(request)
					if err == nil && !recovering && change != "valid" {
						if change != "in-place" {
							response.Request = response.Request.Clone(request.Context())
						}
						for key := range response.Request.Header {
							if strings.EqualFold(key, APIKeyGroupHeader) {
								delete(response.Request.Header, key)
							}
						}
						if change != "lost-or-added" || protocol == "gemini" {
							response.Request.Header.Set(APIKeyGroupHeader, "3")
						}
						if change == "duplicate" {
							response.Request.Header[strings.ToLower(APIKeyGroupHeader)] = []string{"3"}
						}
					}
					return response, err
				})
				repo := assertions.Type[*upstreamCacheProbeRepo](t, svc.accountRepo)
				account := repo.account
				account.Credentials["base_url"] = server.URL
				if protocol != "gemini" {
					account.Credentials[credKeyHeaderOverrideEnabled] = true
					account.Credentials[credKeyHeaderOverrides] = map[string]any{APIKeyGroupHeader: "2"}
				}
				switch protocol {
				case "chat":
					account.Extra["openai_responses_mode"] = "force_chat_completions"
				case "messages":
					account.Platform = PlatformAnthropic
				case "gemini":
					account.Platform = PlatformGemini
				}
				fingerprint := AccountRouteFingerprint(account)
				input := UpstreamCacheProbeInput{Model: "wire-model", IntervalsMS: []int{0, 0}, PrefixBlocks: 16, TimeoutSeconds: 10}
				run, err := svc.RunUpstreamCacheProbe(t.Context(), 7, input, nil)
				require.NoError(t, err)
				if change == "valid" {
					require.Equal(t, "completed", run.Status)
					require.EqualValues(t, 3, sends.Load())
				} else {
					require.Equal(t, "insufficient", run.Verdict)
					require.NotEqual(t, "same_configured_route", run.RouteContinuity)
					require.Nil(t, run.TokenHitRate)
					require.EqualValues(t, 1, sends.Load(), "no other group or extra round can fill missing source proof")
				}
				recovering = true
				recovered, err := svc.RunUpstreamCacheProbe(t.Context(), 7, input, nil)
				require.NoError(t, err)
				require.Equal(t, "completed", recovered.Status)
				require.Equal(t, "not_observed", recovered.UpstreamGroup, "a matching header is not a supplier execution receipt")
				require.EqualValues(t, sends.Load(), budget.released)
				require.Zero(t, repo.mutations)
				require.Equal(t, fingerprint, AccountRouteFingerprint(account))
				raw, err := json.Marshal(recovered)
				require.NoError(t, err)
				require.NotContains(t, string(raw), APIKeyGroupHeader)
			})
		}
	}
}

func TestUpstreamCacheProbeNativeGemini(t *testing.T) {
	for _, model := range []string{"gemini-2.5-flash", "gemini-3.1-pro-preview"} {
		for _, scenario := range []string{"hit", "miss", "cold-hit", "missing", "invalid", "trailing-usage", "trailing-missing", "trailing-invalid", "trailing-error", "extra-answer", "truncated", "max-tokens", "thought-only", "upstream-error", "budget", "changed-key", "changed-model", "wrong-tier"} {
			t.Run(model+"/"+scenario, func(t *testing.T) {
				var calls atomic.Int32
				var bodies []map[string]any
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					call := calls.Add(1)
					require.Equal(t, "/v1beta/models/"+model+":streamGenerateContent?alt=sse", r.URL.RequestURI())
					require.Equal(t, "cache-fixture", r.Header.Get("X-Goog-Api-Key"))
					require.Empty(t, r.Header.Get("Authorization"))
					require.Empty(t, r.Header.Get("X-Api-Key"))
					var payload map[string]any
					require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
					bodies = append(bodies, payload)
					require.NotContains(t, payload, "cachedContent")
					require.NotContains(t, payload, "service_tier")
					require.NotContains(t, payload, "systemInstruction")
					config := assertions.Type[map[string]any](t, payload["generationConfig"])
					thinking := assertions.Type[map[string]any](t, config["thinkingConfig"])
					if strings.Contains(model, "2.5") {
						require.Equal(t, float64(1024), thinking["thinkingBudget"])
						require.Equal(t, float64(1280), config["maxOutputTokens"])
					} else {
						require.Equal(t, "low", thinking["thinkingLevel"])
						require.Equal(t, float64(4096), config["maxOutputTokens"])
					}
					if scenario == "upstream-error" {
						http.Error(w, "PRIVATE_SUPPLIER_ERROR", http.StatusServiceUnavailable)
						return
					}
					read := 0
					if (call > 1 || scenario == "cold-hit") && scenario != "miss" {
						read = 1600
					}
					readField := fmt.Sprintf(`,"cachedContentTokenCount":%d`, read)
					switch scenario {
					case "missing":
						readField = ""
					case "invalid":
						readField = `,"cachedContentTokenCount":-1`
					}
					w.Header().Set("Content-Type", "text/event-stream")
					thought := scenario == "thought-only"
					_, _ = fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"CACHE_OK\",\"thought\":%t}]}}]}\n\n", thought)
					if scenario == "truncated" {
						return
					}
					finish := "STOP"
					if scenario == "max-tokens" {
						finish = "MAX_TOKENS"
					}
					usage := fmt.Sprintf(`"usageMetadata":{"promptTokenCount":2000%s,"candidatesTokenCount":2,"thoughtsTokenCount":0,"totalTokenCount":2002}`, readField)
					if scenario == "trailing-usage" {
						_, _ = fmt.Fprintf(w, "data: {\"candidates\":[{\"finishReason\":%q}]}\n\ndata: {%s}\n\n", finish, usage)
					} else {
						_, _ = fmt.Fprintf(w, "data: {\"candidates\":[{\"finishReason\":%q}],%s}\n\n", finish, usage)
					}
					switch scenario {
					case "trailing-missing":
						_, _ = io.WriteString(w, "data: {\"usageMetadata\":{\"promptTokenCount\":2000,\"candidatesTokenCount\":2,\"totalTokenCount\":2002}}\n\n")
					case "trailing-invalid":
						_, _ = io.WriteString(w, "data: {\"usageMetadata\":{\"promptTokenCount\":2000,\"cachedContentTokenCount\":-1}}\n\n")
					case "trailing-error":
						_, _ = io.WriteString(w, "data: {\"error\":{\"code\":503,\"message\":\"PRIVATE_TRAILING_FAILURE\"}}\n\n")
					case "extra-answer":
						_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"SECOND_ANSWER\"}]},\"finishReason\":\"STOP\"}]}\n\n")
					}
				}))
				t.Cleanup(server.Close)
				svc, budget := cacheProbeHTTPFixture(server.Client().Do)
				repo := assertions.Type[*upstreamCacheProbeRepo](t, svc.accountRepo)
				account := repo.account
				account.Platform = PlatformGemini
				account.Credentials = map[string]any{"api_key": "cache-fixture", "base_url": server.URL, "model_mapping": map[string]any{"public-model": model}}
				account.Extra = map[string]any{}
				if scenario == "budget" {
					budget.denyAt, budget.err = 2, &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "key_minute", RetryAt: time.Now().Add(time.Minute)}
				}
				input := UpstreamCacheProbeInput{Model: "public-model", IntervalsMS: []int{0, 0}, PrefixBlocks: 16, TimeoutSeconds: 10, ReasoningEffort: "low"}
				if scenario == "wrong-tier" {
					input.ServiceTier = "priority"
				}
				mutated := false
				run, err := svc.RunUpstreamCacheProbe(t.Context(), 7, input, func(run *UpstreamCacheProbeRun) {
					if !mutated && len(run.Rounds) == 1 && run.Rounds[0].Status == "completed" {
						mutated = true
						switch scenario {
						case "changed-key":
							account.Credentials["api_key"] = "PRIVATE_CHANGED_KEY"
						case "changed-model":
							account.Credentials["model_mapping"] = map[string]any{"public-model": "gemini-other"}
						}
					}
				})
				if scenario == "wrong-tier" {
					require.Error(t, err)
					require.Zero(t, calls.Load())
					return
				}
				require.NoError(t, err)
				switch scenario {
				case "hit", "miss", "cold-hit", "trailing-usage":
					require.Equal(t, "completed", run.Status)
					require.EqualValues(t, 3, calls.Load())
					scope := run.Rounds[0].Scope
					require.Equal(t, "gemini_http", scope.Protocol)
					require.Len(t, scope.ProtocolOptions, 64)
					if strings.Contains(model, "2.5") {
						require.Equal(t, "budget", scope.ThinkingMode)
						require.EqualValues(t, 1024, scope.ThinkingBudget)
						require.Equal(t, "unspecified", scope.ReasoningEffort)
					} else {
						require.Equal(t, "level", scope.ThinkingMode)
						require.Equal(t, "low", scope.ReasoningEffort)
					}
					for _, round := range run.Rounds {
						require.EqualValues(t, 2000, *round.Cache.InputTokens)
						require.Nil(t, round.Cache.WriteTokens)
						require.Equal(t, "canonical_gemini_usage_metadata", round.Cache.Source)
						require.NotNil(t, round.FirstTextMS)
					}
					if scenario == "miss" {
						require.Zero(t, *run.TokenHitRate)
					} else {
						require.InDelta(t, .8, *run.TokenHitRate, 1e-12)
					}
					require.Equal(t, []MonitoringProbeTokenUsage{{Tokens: 2002, Reported: true}, {Tokens: 2002, Reported: true}, {Tokens: 2002, Reported: true}}, budget.usages)
					first, marshalErr := json.Marshal(bodies[0]["contents"])
					require.NoError(t, marshalErr)
					second, marshalErr := json.Marshal(bodies[1]["contents"])
					require.NoError(t, marshalErr)
					require.Greater(t, commonCacheProbePrefix(string(first), string(second)), 7000)
				default:
					require.Equal(t, "insufficient", run.Verdict)
					require.Nil(t, run.TokenHitRate)
					require.EqualValues(t, 1, calls.Load())
				}
				require.EqualValues(t, calls.Load(), budget.released)
				require.Zero(t, repo.mutations)
				raw, err := json.Marshal(run)
				require.NoError(t, err)
				for _, private := range []string{"cache-fixture", "PRIVATE_", server.URL, "Reference 1", "CACHE_OK", "fingerprint"} {
					require.NotContains(t, string(raw), private)
				}
			})
		}
	}
}

func TestUpstreamCacheProbeGeminiIdentityDoesNotExpandQuality(t *testing.T) {
	for _, change := range []string{"none", "wrong-key", "extra-auth", "duplicate-auth", "project", "target", "query", "proxy", "oauth", "method", "model", "second-send"} {
		t.Run(change, func(t *testing.T) {
			account := &Account{ID: 7, Platform: PlatformGemini, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
				Credentials: map[string]any{"api_key": "native-fixture", "base_url": "https://upstream.example.test/tenant", "model_mapping": map[string]any{"public-model": "gemini-2.5-flash"}}}
			runtime := &upstreamCacheProbeRuntime{service: &AccountTestService{accountRepo: &upstreamCacheProbeRepo{account: account}}, accountID: 7, model: "public-model", fingerprint: AccountRouteFingerprint(account)}
			ctx := context.WithValue(t.Context(), upstreamCacheProbeKey{}, runtime)
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://upstream.example.test/tenant/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"public fixture"}]}]}`))
			require.NoError(t, err)
			request.Header.Set("X-Goog-Api-Key", "native-fixture")
			proxy := ""
			switch change {
			case "wrong-key":
				request.Header.Set("X-Goog-Api-Key", "other-fixture")
			case "extra-auth":
				request.Header.Set("Authorization", "Bearer native-fixture")
			case "duplicate-auth":
				request.Header["x-goog-api-key"] = []string{"native-fixture"}
			case "project":
				request.Header.Set("X-Goog-User-Project", "other-project")
			case "target":
				request.URL.Host = "other.example.test"
				request.Host = request.URL.Host
			case "query":
				request.URL.RawQuery = "alt=sse&key=other-key"
			case "proxy":
				proxy = "http://unconfirmed-proxy.example.test"
			case "oauth":
				account.Type = AccountTypeOAuth
			case "method":
				request.Method = http.MethodGet
			case "model":
				request.URL.Path = "/tenant/v1beta/models/gemini-other:streamGenerateContent"
			}
			require.Nil(t, qualityRouteForRequest(account, request, proxy))
			switch change {
			case "none", "second-send":
				require.NoError(t, admitUpstreamCacheProbePhysical(request))
				if change == "second-send" {
					require.Error(t, admitUpstreamCacheProbePhysical(request))
					require.Equal(t, "additional_send_blocked", runtime.reason)
				}
			case "proxy":
				require.Error(t, validateUpstreamCacheProbeEgress(request, account, proxy))
			default:
				require.Error(t, admitUpstreamCacheProbePhysical(request))
				require.Zero(t, runtime.physical.Load())
			}
		})
	}
}

func TestUpstreamCacheProbeGeminiUnsupportedOptions(t *testing.T) {
	for _, scenario := range []string{"oauth", "vertex", "antigravity", "parent", "synthetic", "image", "audio", "embedding", "old-thinking", "tiered-thinking", "unmapped-effort", "service-tier"} {
		t.Run(scenario, func(t *testing.T) {
			svc, budget := cacheProbeHTTPFixture(func(*http.Request) (*http.Response, error) {
				t.Error("unsupported Gemini scope attempted a send")
				return nil, errors.New("unexpected send")
			})
			account := assertions.Type[*upstreamCacheProbeRepo](t, svc.accountRepo).account
			account.Platform, account.Extra = PlatformGemini, map[string]any{}
			input := UpstreamCacheProbeInput{Model: "gemini-2.5-flash", IntervalsMS: []int{0}, PrefixBlocks: 16, TimeoutSeconds: 10}
			switch scenario {
			case "oauth":
				account.Type = AccountTypeOAuth
			case "vertex":
				account.Type = AccountTypeServiceAccount
			case "antigravity":
				account.Platform = PlatformAntigravity
			case "parent":
				id := int64(99)
				account.ParentAccountID = &id
			case "synthetic":
				account.Extra["synthetic_ui_test"] = true
			case "image", "audio", "embedding":
				input.Model += "-" + scenario
			case "old-thinking":
				input.Model, input.ReasoningEffort = "gemini-2.0-flash", "low"
			case "tiered-thinking":
				input.Model, input.ReasoningEffort = "gemini-3.1-pro-low", "low"
			case "unmapped-effort":
				input.ReasoningEffort = "xhigh"
			case "service-tier":
				input.ServiceTier = "standard_only"
			}
			run, err := svc.RunUpstreamCacheProbe(t.Context(), 7, input, nil)
			require.Error(t, err)
			require.Nil(t, run)
			require.Empty(t, budget.requests)
		})
	}
}

func TestUpstreamCacheProbeNativeMessages(t *testing.T) {
	for _, auth := range []string{AnthropicAPIKeyAuthSchemeXAPIKey, AnthropicAPIKeyAuthSchemeAuthorizationBearer} {
		for _, scenario := range []string{"hit", "miss", "cold-hit", "missing", "invalid", "truncated", "upstream-error", "forbidden", "budget", "changed-key", "changed-auth", "unsupported-effort", "wrong-tier", "standard", "fast"} {
			t.Run(auth+"/"+scenario, func(t *testing.T) {
				var calls atomic.Int32
				var bodies []map[string]any
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					call := calls.Add(1)
					require.Equal(t, "/v1/messages?beta=true", r.URL.RequestURI())
					if auth == AnthropicAPIKeyAuthSchemeXAPIKey {
						require.Equal(t, "cache-fixture", r.Header.Get("X-Api-Key"))
						require.Empty(t, r.Header.Get("Authorization"))
					} else {
						require.Equal(t, "Bearer cache-fixture", r.Header.Get("Authorization"))
						require.Empty(t, r.Header.Get("X-Api-Key"))
					}
					var payload map[string]any
					require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
					bodies = append(bodies, payload)
					require.Equal(t, "claude-sonnet-4-6", payload["model"])
					require.Equal(t, float64(256), payload["max_tokens"])
					require.Equal(t, "standard_only", payload["service_tier"])
					if scenario == "standard" || scenario == "fast" {
						require.Equal(t, scenario, payload["speed"])
					}
					require.NotContains(t, payload, "system")
					require.NotContains(t, payload, "metadata")
					if scenario == "upstream-error" || scenario == "forbidden" {
						status := http.StatusServiceUnavailable
						if scenario == "forbidden" {
							status = http.StatusForbidden
						}
						http.Error(w, "PRIVATE_SUPPLIER_ERROR", status)
						return
					}
					read, write, uncached := 0, 2000, 0
					if call > 1 || scenario == "cold-hit" {
						read, write, uncached = 1600, 0, 400
						if scenario == "miss" {
							read, uncached = 0, 2000
						}
					}
					readField := fmt.Sprintf(`,"cache_read_input_tokens":%d`, read)
					switch scenario {
					case "missing":
						readField = ""
					case "invalid":
						readField = `,"cache_read_input_tokens":-1`
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "data: {\"type\":\"message_start\",\"message\":{\"role\":\"assistant\",\"model\":\"claude-sonnet-4-6\",\"usage\":{\"input_tokens\":%d%s,\"cache_creation_input_tokens\":%d,\"output_tokens\":0}}}\n\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"CACHE_OK\"}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n", uncached, readField, write)
					if scenario != "truncated" {
						_, _ = io.WriteString(w, "data: {\"type\":\"message_stop\"}\n\n")
					}
				}))
				t.Cleanup(server.Close)
				svc, budget := cacheProbeHTTPFixture(server.Client().Do)
				account := assertions.Type[*upstreamCacheProbeRepo](t, svc.accountRepo).account
				account.Platform = PlatformAnthropic
				account.Credentials = map[string]any{"api_key": "cache-fixture", "base_url": server.URL, "model_mapping": map[string]any{"public-model": "claude-sonnet-4-6"}}
				account.Extra = map[string]any{anthropicAPIKeyAuthSchemeExtraKey: auth}
				if scenario == "budget" {
					budget.denyAt, budget.err = 2, &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "key_minute", RetryAt: time.Now().Add(time.Minute)}
				}
				input := UpstreamCacheProbeInput{Model: "public-model", IntervalsMS: []int{0, 0}, PrefixBlocks: 16, TimeoutSeconds: 10, ServiceTier: "standard_only", ReasoningEffort: "high"}
				if scenario == "standard" || scenario == "fast" {
					input.Speed = scenario
				}
				if scenario == "unsupported-effort" {
					input.ReasoningEffort = "minimal"
				}
				if scenario == "wrong-tier" {
					input.ServiceTier = "priority"
				}
				mutated := false
				run, err := svc.RunUpstreamCacheProbe(t.Context(), 7, input, func(run *UpstreamCacheProbeRun) {
					if mutated || len(run.Rounds) != 1 || run.Rounds[0].Status != "completed" {
						return
					}
					mutated = true
					switch scenario {
					case "changed-key":
						account.Credentials["api_key"] = "PRIVATE_CACHE_CHANGED_KEY"
					case "changed-auth":
						next := AnthropicAPIKeyAuthSchemeXAPIKey
						if auth == next {
							next = AnthropicAPIKeyAuthSchemeAuthorizationBearer
						}
						account.Extra[anthropicAPIKeyAuthSchemeExtraKey] = next
					}
				})
				if scenario == "unsupported-effort" || scenario == "wrong-tier" {
					require.Error(t, err)
					require.Zero(t, calls.Load())
					return
				}
				require.NoError(t, err)
				switch scenario {
				case "hit", "miss", "cold-hit", "standard", "fast":
					require.Equal(t, "completed", run.Status)
					require.EqualValues(t, 3, calls.Load())
					require.EqualValues(t, 2000, *run.Rounds[0].Cache.InputTokens)
					require.Equal(t, "messages_http", run.Rounds[0].Scope.Protocol)
					require.Equal(t, "high", run.Rounds[0].Scope.ReasoningEffort)
					require.Equal(t, "adaptive", run.Rounds[0].Scope.ThinkingMode)
					require.Len(t, run.Rounds[0].Scope.ProtocolOptions, 64)
					content := func(index int) []any {
						messages := assertions.Type[[]any](t, bodies[index]["messages"])
						message := assertions.Type[map[string]any](t, messages[0])
						return assertions.Type[[]any](t, message["content"])
					}
					first, second := content(0), content(1)
					require.Len(t, first, 2)
					require.Equal(t, first[0], second[0], "only the unchanged synthetic prefix is explicitly cacheable")
					require.NotEqual(t, first[1], second[1])
					require.Equal(t, map[string]any{"type": "ephemeral"}, assertions.Type[map[string]any](t, first[0])["cache_control"])
					require.NotContains(t, assertions.Type[map[string]any](t, first[1]), "cache_control")
					if scenario == "miss" {
						require.Zero(t, *run.TokenHitRate)
					} else {
						require.InDelta(t, .8, *run.TokenHitRate, 1e-12)
					}
					require.Equal(t, []MonitoringProbeTokenUsage{{Tokens: 2002, Reported: true}, {Tokens: 2002, Reported: true}, {Tokens: 2002, Reported: true}}, budget.usages)
				default:
					require.Equal(t, "insufficient", run.Verdict)
					require.Nil(t, run.TokenHitRate)
					require.EqualValues(t, 1, calls.Load())
				}
				require.EqualValues(t, calls.Load(), budget.released)
				require.Zero(t, assertions.Type[*upstreamCacheProbeRepo](t, svc.accountRepo).mutations, "manual observation does not disable or recover an account")
				raw, err := json.Marshal(run)
				require.NoError(t, err)
				for _, private := range []string{"cache-fixture", "PRIVATE_", server.URL, "Reference 1", "CACHE_OK", "fingerprint"} {
					require.NotContains(t, string(raw), private)
				}
			})
		}
	}
}

func TestUpstreamCacheProbeMessagesRouteIdentityDoesNotExpandQuality(t *testing.T) {
	for _, scheme := range []string{AnthropicAPIKeyAuthSchemeXAPIKey, AnthropicAPIKeyAuthSchemeAuthorizationBearer} {
		for _, change := range []string{"none", "wrong-key", "extra-auth", "duplicate-auth", "project", "target", "query", "proxy", "oauth"} {
			t.Run(scheme+"/"+change, func(t *testing.T) {
				account := &Account{ID: 7, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "native-fixture", "base_url": "https://upstream.example.test/tenant"}, Extra: map[string]any{anthropicAPIKeyAuthSchemeExtraKey: scheme}}
				request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://upstream.example.test/tenant/v1/messages?beta=true", nil)
				require.NoError(t, err)
				setAnthropicAPIKeyAuthHeader(request.Header, account, "native-fixture", account.GetBaseURL())
				proxy := ""
				switch change {
				case "wrong-key":
					request.Header = make(http.Header)
					setAnthropicAPIKeyAuthHeader(request.Header, account, "other-fixture", account.GetBaseURL())
				case "extra-auth":
					request.Header.Set("Authorization", "Bearer native-fixture")
					request.Header.Set("X-Api-Key", "native-fixture")
				case "duplicate-auth":
					key := "x-api-key"
					if scheme == AnthropicAPIKeyAuthSchemeAuthorizationBearer {
						key = "authorization"
					}
					request.Header[key] = []string{"duplicate-fixture"}
				case "project":
					request.Header.Set("OpenAI-Project", "unknown-tenant")
				case "target":
					request.URL.Host = "other.example.test"
					request.Host = request.URL.Host
				case "query":
					request.URL.RawQuery = "beta=false"
				case "proxy":
					proxy = "http://unconfirmed-proxy.example.test"
				case "oauth":
					account.Type = AccountTypeOAuth
				}
				require.Nil(t, qualityRouteForRequest(account, request, proxy), "manual native cache evidence is not a new quality protocol grant")
				if change == "none" {
					require.NotNil(t, configuredAPIKeyRouteForRequest(account, request, proxy))
				} else {
					require.Nil(t, configuredAPIKeyRouteForRequest(account, request, proxy))
				}
			})
		}
	}
}

func TestUpstreamCacheProbeMessagesPreservesNormalForbiddenHandling(t *testing.T) {
	svc, _ := cacheProbeHTTPFixture(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusForbidden, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("local fixture forbidden"))}, nil
	})
	repo := assertions.Type[*upstreamCacheProbeRepo](t, svc.accountRepo)
	repo.account.Platform = PlatformAnthropic
	c, _ := newTestContext()
	require.Error(t, svc.TestAccountConnection(c, 7, "claude-sonnet-4-6", "", AccountTestModeDefault))
	require.Equal(t, 1, repo.mutations, "a normal connection test retains its original 403 account handling")
}

// Exercise the real account test entry point, parsers and HTTP observer. Only
// the transport and authoritative repository are local fixtures.
func TestUpstreamCacheProbeHTTP(t *testing.T) {
	for _, protocol := range []string{"responses", "chat"} {
		for _, scenario := range []string{"hit", "functions", "miss", "missing-usage", "invalid-usage", "cold-hit", "disconnect", "warm-disconnect", "warm-missing-usage", "warm-invalid-usage", "incomplete", "missing-terminal", "changed-key", "changed-route", "changed-model", "changed-protocol", "disabled", "budget", "settlement", "cancel", "wrong-identity"} {
			t.Run(protocol+"/"+scenario, func(t *testing.T) {
				calls := 0
				var bodies []map[string]any
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++
					require.Equal(t, "Bearer cache-probe-fixture", r.Header.Get("Authorization"))
					var body map[string]any
					require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
					bodies = append(bodies, body)
					require.Equal(t, "wire-model", body["model"])
					if scenario == "functions" {
						raw, e := json.Marshal(body)
						require.NoError(t, e)
						require.True(t, upstreamCacheProbeFunctionPayload(raw))
					}
					require.Equal(t, "priority", body["service_tier"])
					read := 0
					if scenario == "cold-hit" || calls > 1 && scenario != "miss" {
						read = 1600
					}
					if scenario == "invalid-usage" || scenario == "warm-invalid-usage" && calls > 1 {
						read = 4000
					}
					usage := fmt.Sprintf(`,"usage":{"input_tokens":2000,"input_tokens_details":{"cached_tokens":%d},"output_tokens":2,"total_tokens":2002}`, read)
					if protocol == "chat" {
						usage = fmt.Sprintf(`,"usage":{"prompt_tokens":2000,"prompt_tokens_details":{"cached_tokens":%d},"completion_tokens":2,"total_tokens":2002}`, read)
					}
					if scenario == "missing-usage" || scenario == "warm-missing-usage" && calls > 1 {
						usage = ""
					}
					w.Header().Set("Content-Type", "text/event-stream")
					disconnect := scenario == "disconnect" || scenario == "warm-disconnect" && calls > 1
					if protocol == "responses" {
						require.Equal(t, "/v1/responses", r.URL.Path)
						_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"CACHE_OK\"}\n\n")
						if !disconnect {
							if scenario == "missing-terminal" {
								_, _ = io.WriteString(w, "data: [DONE]\n\n")
							} else {
								status := "completed"
								if scenario == "incomplete" {
									status = "incomplete"
								}
								_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":%q,\"model\":\"wire-model\"%s}}\n\n", status, usage)
							}
						}
					} else {
						require.Equal(t, "/v1/chat/completions", r.URL.Path)
						_, _ = io.WriteString(w, "data: {\"model\":\"wire-model\",\"choices\":[{\"delta\":{\"content\":\"CACHE_OK\"},\"finish_reason\":null}]}\n\n")
						if !disconnect {
							if scenario != "missing-terminal" {
								finish := "stop"
								if scenario == "incomplete" {
									finish = "length"
								}
								_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":%q}]}\n\n", finish)
							}
							_, _ = fmt.Fprintf(w, "data: {\"choices\":[]%s}\n\ndata: [DONE]\n\n", usage)
						}
					}
				}))
				t.Cleanup(server.Close)
				account := &Account{ID: 931, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 2,
					Credentials: map[string]any{"api_key": "cache-probe-fixture", "base_url": server.URL, "model_mapping": map[string]any{"public-model": "wire-model"}},
					Extra:       map[string]any{"openai_responses_mode": "force_responses"}}
				if protocol == "chat" {
					account.Extra["openai_responses_mode"] = "force_chat_completions"
				}
				repo := &upstreamCacheProbeRepo{account: account}
				budget := &monitoringBudgetRepoStub{}
				if scenario == "budget" {
					budget.denyAt = 2
					budget.err = &MonitoringProbeBudgetDenial{Reason: "token_limit", Scope: "key_minute", RetryAt: time.Now().Add(time.Minute)}
				}
				if scenario == "settlement" {
					budget.releaseErr = ErrMonitoringProbeBudgetUnavailable
				}
				transport := &codexModelsHTTPUpstreamStub{do: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
					req, trace := requesttiming.StartTransport(req)
					response, err := server.Client().Do(req)
					trace.Response(response, err)
					return response, err
				}}
				svc := &AccountTestService{accountRepo: repo, cfg: rawChatCompletionsTestConfig(), httpUpstream: monitoringBudgetHTTP{base: transport}}
				svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				input := UpstreamCacheProbeInput{Model: "public-model", PrefixBlocks: 16, IntervalsMS: []int{0, 0}, TimeoutSeconds: 10, ServiceTier: "priority", ReasoningEffort: "low"}
				if scenario == "functions" {
					input.Version, input.Capability = 3, "client_function"
					if protocol == "chat" {
						_, err := svc.RunUpstreamCacheProbe(ctx, account.ID, input, nil)
						require.Error(t, err)
						require.Zero(t, calls)
						return
					}
				}
				mutated := false
				result, err := svc.RunUpstreamCacheProbe(ctx, account.ID, input, func(run *UpstreamCacheProbeRun) {
					if mutated || len(run.Rounds) == 0 || run.Rounds[0].Status == "running" {
						return
					}
					mutated = true
					switch scenario {
					case "changed-key":
						account.Credentials["api_key"] = "replacement-fixture"
					case "changed-route":
						account.Credentials["base_url"] = "https://changed.invalid"
					case "changed-model":
						account.Credentials["model_mapping"] = map[string]any{"public-model": "other-model"}
					case "changed-protocol":
						account.Extra["openai_responses_mode"] = "auto"
					case "disabled":
						account.Schedulable = false
					case "cancel":
						cancel()
					case "wrong-identity":
						account.Credentials["header_overrides"] = map[string]any{"Authorization": "Bearer other-fixture"}
					}
				})
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, "not_verified", result.ModelIdentity)
				require.Equal(t, "not_observed", result.UpstreamGroup)
				require.Equal(t, "not_verified", result.CacheDomain)
				require.Nil(t, result.ValidUntil)
				switch scenario {
				case "hit", "functions", "miss", "cold-hit":
					rawResult, _ := json.Marshal(result)
					require.Contains(t, string(rawResult), `"reuse":`, "completed native HTTP observations need physical idle evidence")
					require.Equal(t, 3, calls, "%s", rawResult)
					require.Equal(t, "completed", result.Status)
					require.Equal(t, 2, result.ObservedWarmRounds)
					require.NotNil(t, result.TokenHitRate)
					expected := "hit_observed"
					if scenario == "miss" {
						expected = "no_hit_observed"
					}
					require.Equal(t, expected, result.Verdict)
					cold := "zero_read_observed"
					if scenario == "cold-hit" {
						cold = "cold_not_confirmed"
					}
					require.Equal(t, cold, result.ColdBaseline)
					require.NotNil(t, result.Reuse)
					require.Equal(t, 2, result.Reuse.MeasuredWarmRounds)
					for index, round := range result.Rounds {
						require.NotNil(t, round.Physical)
						if index == 0 {
							require.Nil(t, round.Physical.IdleMS)
						} else {
							require.NotNil(t, round.Physical.IdleMS)
							require.GreaterOrEqual(t, *round.Physical.IdleMS, float64(0))
						}
					}
					if scenario == "miss" {
						require.Zero(t, result.Reuse.HitWarmRounds)
						require.Nil(t, result.Reuse.LongestHitIdleMS)
					} else {
						require.Equal(t, 2, result.Reuse.HitWarmRounds)
						require.NotNil(t, result.Reuse.LongestHitIdleMS)
					}
				case "missing-usage", "invalid-usage":
					require.Equal(t, 1, calls)
					require.Equal(t, "insufficient", result.Verdict)
					require.Nil(t, result.TokenHitRate)
				case "disconnect":
					require.Equal(t, 1, calls)
					require.Equal(t, "failed", result.Status)
				case "warm-disconnect", "warm-missing-usage", "warm-invalid-usage":
					require.Equal(t, 2, calls)
					require.Equal(t, 2, len(result.Rounds))
					require.Equal(t, "completed", result.Rounds[0].Status)
					require.Equal(t, "insufficient", result.Verdict)
					require.Zero(t, result.ObservedWarmRounds)
					require.Nil(t, result.TokenHitRate)
				default:
					require.Equal(t, 1, calls, "no other account or changed route may fill a missing round")
					require.NotEqual(t, "completed", result.Status)
					require.Nil(t, result.TokenHitRate)
				}
				require.Equal(t, calls, budget.released, "all physically admitted calls are settled")
				if result.Status != "completed" {
					require.Nil(t, result.Reuse, "partial/changed/canceled observations are not a reuse conclusion")
				}
				if scenario == "hit" {
					require.Equal(t, []MonitoringProbeTokenUsage{{Tokens: 2002, Reported: true}, {Tokens: 2002, Reported: true}, {Tokens: 2002, Reported: true}}, budget.usages)
					require.Equal(t, bodies[0]["max_output_tokens"], bodies[1]["max_output_tokens"])
					field := "input"
					if protocol == "chat" {
						field = "messages"
					}
					first, _ := json.Marshal(bodies[0][field])
					second, _ := json.Marshal(bodies[1][field])
					require.Greater(t, len(first), 7000)
					require.Greater(t, commonCacheProbePrefix(string(first), string(second)), 7000)
				}
				raw, err := json.Marshal(result)
				require.NoError(t, err)
				for _, secret := range []string{"cache-probe-fixture", "replacement-fixture", "Bearer ", server.URL, "Reference 1", "identity_reference", "fingerprint", "CACHE_OK"} {
					require.NotContains(t, string(raw), secret)
				}
			})
		}
	}
}

type upstreamCacheProbeRepo struct {
	AccountRepository
	account   *Account
	read      func(context.Context) (*Account, error)
	mutations int
}

func (r *upstreamCacheProbeRepo) SetError(context.Context, int64, string) error {
	r.mutations++
	return nil
}

func (r *upstreamCacheProbeRepo) GetByID(ctx context.Context, _ int64) (*Account, error) {
	if r.read != nil {
		return r.read(ctx)
	}
	return r.account, nil
}

type cacheProbeRouteCloseBody struct {
	io.ReadCloser
	change func()
}

func (b *cacheProbeRouteCloseBody) Close() error {
	b.change()
	return b.ReadCloser.Close()
}

func TestUpstreamCacheProbeFinalRouteEvidence(t *testing.T) {
	for _, protocol := range []string{"responses", "gemini"} {
		t.Run(protocol, func(t *testing.T) {
			for _, phase := range []string{"response_close", "last_progress"} {
				for _, field := range []string{"unchanged", "api_key", "base_url", "model_mapping", "proxy", "platform", "disabled", "read_failed", "missing", "read_failed_once", "missing_once", "cancel"} {
					t.Run(phase+"/"+field, func(t *testing.T) {
						ctx, cancel := context.WithCancel(t.Context())
						defer cancel()
						var sends, sequence atomic.Int32
						var mutate func()
						server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
							sends.Add(1)
							read := 0
							if sequence.Add(1) > 1 {
								read = 1600
							}
							body := fmt.Sprintf("data: {\"type\":\"response.output_text.delta\",\"delta\":\"CACHE_OK\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"model\":\"public-model\",\"usage\":{\"input_tokens\":2000,\"input_tokens_details\":{\"cached_tokens\":%d},\"output_tokens\":2,\"total_tokens\":2002}}}\n\n", read)
							if protocol == "gemini" {
								body = fmt.Sprintf("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"CACHE_OK\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":2000,\"cachedContentTokenCount\":%d,\"candidatesTokenCount\":2,\"totalTokenCount\":2002}}\n\n", read)
							}
							w.Header().Set("Content-Type", "text/event-stream")
							_, _ = io.WriteString(w, body)
						}))
						t.Cleanup(server.Close)
						svc, budget := cacheProbeHTTPFixture(func(request *http.Request) (*http.Response, error) {
							response, err := server.Client().Do(request)
							if err == nil && phase == "response_close" && sends.Load() == 1 {
								response.Body = &cacheProbeRouteCloseBody{ReadCloser: response.Body, change: func() { mutate() }}
							}
							return response, err
						})
						repo := assertions.Type[*upstreamCacheProbeRepo](t, svc.accountRepo)
						account := repo.account
						account.Credentials["base_url"] = server.URL
						if protocol == "gemini" {
							account.Platform = PlatformGemini
						}
						original := *account
						original.Credentials = map[string]any{"api_key": "cache-fixture", "base_url": server.URL}
						mutate = func() {
							switch field {
							case "api_key":
								account.Credentials["api_key"] = "PRIVATE_CACHE_REPLACED_KEY"
							case "base_url":
								account.Credentials["base_url"] = "https://changed.invalid"
							case "model_mapping":
								account.Credentials["model_mapping"] = map[string]any{"public-model": "other-model"}
							case "proxy":
								id := int64(99)
								account.ProxyID = &id
							case "platform":
								account.Platform = PlatformAnthropic
							case "disabled":
								account.Schedulable = false
							case "read_failed":
								repo.read = func(context.Context) (*Account, error) { return nil, errors.New("PRIVATE_CACHE_DATABASE_FAILURE") }
							case "missing":
								repo.read = func(context.Context) (*Account, error) { return nil, nil }
							case "read_failed_once", "missing_once":
								repo.read = func(context.Context) (*Account, error) {
									repo.read = nil
									if field == "read_failed_once" {
										return nil, errors.New("PRIVATE_CACHE_TRANSIENT_FAILURE")
									}
									return nil, nil
								}
							case "cancel":
								cancel()
							}
						}
						input := UpstreamCacheProbeInput{Model: "public-model", PrefixBlocks: 16, IntervalsMS: []int{0, 0}, TimeoutSeconds: 10}
						run, err := svc.RunUpstreamCacheProbe(ctx, 7, input, func(run *UpstreamCacheProbeRun) {
							if phase == "last_progress" && sends.Load() == 3 && run.FinishedAt == nil && len(run.Rounds) == 3 && run.Rounds[2].Status == "completed" {
								mutate()
							}
						})
						require.NoError(t, err)
						if field == "unchanged" {
							require.Equal(t, "completed", run.Status)
							require.Equal(t, "hit_observed", run.Verdict)
							return
						}
						require.Equal(t, "stopped", run.Status)
						switch {
						case field == "cancel":
							require.Equal(t, "canceled", run.Reason)
						case strings.HasPrefix(field, "read_failed"), strings.HasPrefix(field, "missing"):
							require.Equal(t, "account_unavailable", run.Reason)
							require.Equal(t, "unconfirmed", run.RouteContinuity)
						default:
							require.Equal(t, "route_changed", run.Reason)
							require.Equal(t, "changed", run.RouteContinuity)
						}
						require.Equal(t, "insufficient", run.Verdict, "a changed final configuration must not publish a current cache comparison")
						require.Nil(t, run.RequestHitRate)
						require.Nil(t, run.TokenHitRate)
						if phase == "response_close" {
							require.Len(t, run.Rounds, 1)
							require.Equal(t, "stopped", run.Rounds[0].Status)
						} else {
							require.Equal(t, 2, run.ObservedWarmRounds, "valid raw observations remain historical evidence")
						}
						raw, err := json.Marshal(run)
						require.NoError(t, err)
						require.NotContains(t, string(raw), "PRIVATE_CACHE_")
						require.EqualValues(t, sends.Load(), budget.released)
						repo.account, repo.read = &original, nil
						sequence.Store(0)
						recovered, err := svc.RunUpstreamCacheProbe(t.Context(), 7, input, nil)
						require.NoError(t, err)
						require.Equal(t, "completed", recovered.Status)
						require.Equal(t, "same_configured_route", recovered.RouteContinuity)
						require.Equal(t, "hit_observed", recovered.Verdict)
						require.EqualValues(t, sends.Load(), budget.released)
					})
				}
			}
		})
	}
}

func TestUpstreamCacheProbeInnerReadFailureIsSticky(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing=%t", missing), func(t *testing.T) {
			svc, budget := cacheProbeHTTPFixture(func(*http.Request) (*http.Response, error) {
				t.Error("no request may follow an unconfirmed native account reload")
				return nil, errors.New("unexpected local send")
			})
			repo := assertions.Type[*upstreamCacheProbeRepo](t, svc.accountRepo)
			reads := 0
			var captured *upstreamCacheProbeRuntime
			repo.read = func(ctx context.Context) (*Account, error) {
				reads++
				if reads == 2 {
					captured, _ = ctx.Value(upstreamCacheProbeKey{}).(*upstreamCacheProbeRuntime)
					repo.read = nil
					if missing {
						return nil, nil
					}
					return nil, errors.New("PRIVATE_CACHE_INNER_READ_ERROR")
				}
				return repo.account, nil
			}
			run, err := svc.RunUpstreamCacheProbe(t.Context(), 7, UpstreamCacheProbeInput{Model: "public-model", PrefixBlocks: 16, IntervalsMS: []int{0}, TimeoutSeconds: 10}, nil)
			require.NoError(t, err)
			require.Equal(t, "account_unavailable", run.Reason)
			require.Equal(t, "unconfirmed", run.RouteContinuity)
			require.Equal(t, "stopped", run.Status)
			require.Len(t, run.Rounds, 1)
			require.Empty(t, budget.requests)
			require.NotNil(t, captured)
			require.Error(t, captured.validateAccount(repo.account), "the restored row cannot revive this round")
			_, err = captured.currentAccount(t.Context())
			require.Error(t, err)
			require.Equal(t, 2, reads)
			require.NoError(t, validateUpstreamCacheProbeAccount(t.Context(), nil), "normal tests have no probe route state")
		})
	}
}

func commonCacheProbePrefix(a, b string) int {
	for i := 0; i < min(len(a), len(b)); i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

func TestUpstreamCacheProbeFinalPhysicalFence(t *testing.T) {
	for _, scenario := range []string{"valid", "wrong-key", "extra-identity", "wrong-model", "wrong-proxy", "changed-after-build", "unknown-body", "canceled", "second-send"} {
		t.Run(scenario, func(t *testing.T) {
			account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
				Credentials: map[string]any{"base_url": "https://upstream.example.test", "api_key": "cache-fixture", "model_mapping": map[string]any{"public-model": "wire-model"}}}
			svc := &AccountTestService{accountRepo: &upstreamCacheProbeRepo{account: account}}
			runtime := &upstreamCacheProbeRuntime{service: svc, accountID: 7, model: "public-model", fingerprint: AccountRouteFingerprint(account)}
			ctx, cancel := context.WithCancel(context.WithValue(t.Context(), upstreamCacheProbeKey{}, runtime))
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, "POST", "https://upstream.example.test/v1/responses", bytes.NewReader([]byte(`{"model":"wire-model","input":"public","stream":true}`)))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer cache-fixture")
			switch scenario {
			case "wrong-key":
				req.Header.Set("Authorization", "Bearer other-fixture")
			case "extra-identity":
				req.Header.Set("OpenAI-Project", "not-owned-by-key")
			case "wrong-model":
				runtime.expectedScope = &AvailabilityRequestScope{Version: 2, Model: "other"}
			case "changed-after-build":
				account.Credentials["api_key"] = "new-key-fixture"
			case "unknown-body":
				req.GetBody = nil
			case "canceled":
				cancel()
			}
			if scenario == "wrong-proxy" {
				require.Error(t, validateUpstreamCacheProbeEgress(req, account, "http://other.example.test"))
				require.Zero(t, runtime.physical.Load())
				return
			}
			if scenario == "valid" || scenario == "second-send" {
				require.NoError(t, admitUpstreamCacheProbePhysical(req))
				require.EqualValues(t, 1, runtime.physical.Load())
				if scenario == "second-send" {
					require.Error(t, admitUpstreamCacheProbePhysical(req))
					require.Equal(t, "additional_send_blocked", runtime.reason)
				}
			} else {
				require.Error(t, admitUpstreamCacheProbePhysical(req))
				require.Zero(t, runtime.physical.Load())
			}
		})
	}
}

func TestUpstreamCacheProbeWaitCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- upstreamCacheProbeWait(ctx, 10*time.Second) }()
		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
	})
}

func TestUpstreamCacheProbeRejectsUnsupportedWithoutSending(t *testing.T) {
	for _, scenario := range []string{"oauth", "managed", "parent", "bps", "synthetic", "disabled", "passthrough", "missing-key", "image", "no-budget"} {
		t.Run(scenario, func(t *testing.T) {
			account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"base_url": "https://upstream.example.test", "api_key": "fixture"}, Extra: map[string]any{}}
			model := "gpt-test"
			switch scenario {
			case "oauth":
				account.Type = AccountTypeOAuth
			case "managed":
				account.Extra["openai_connections_managed"] = true
			case "parent":
				id := int64(99)
				account.ParentAccountID = &id
			case "bps":
				account.Type = AccountTypeOAuth
				account.Extra["openai_excel_bps"] = true
			case "synthetic":
				account.Extra["synthetic_ui_test"] = true
			case "disabled":
				account.Schedulable = false
			case "passthrough":
				account.Extra["openai_passthrough"] = true
			case "missing-key":
				delete(account.Credentials, "api_key")
			case "image":
				model = "gpt-image-1"
			}
			upstream := &codexModelsHTTPUpstreamStub{do: func(*http.Request, string, int64, int) (*http.Response, error) {
				t.Error("unsupported probe attempted a send")
				return nil, nil
			}}
			svc := &AccountTestService{accountRepo: &upstreamCacheProbeRepo{account: account}, httpUpstream: upstream}
			budget := &monitoringBudgetRepoStub{}
			if scenario != "no-budget" {
				svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
			}
			result, err := svc.RunUpstreamCacheProbe(t.Context(), 7, UpstreamCacheProbeInput{Model: model, IntervalsMS: []int{0}, PrefixBlocks: 16, TimeoutSeconds: 10}, nil)
			require.Error(t, err)
			require.Nil(t, result)
			require.Empty(t, budget.requests)
		})
	}
}

func cacheProbeHTTPFixture(do func(*http.Request) (*http.Response, error)) (*AccountTestService, *monitoringBudgetRepoStub) {
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"api_key": "cache-fixture", "base_url": "https://upstream.example.test"},
		Extra:       map[string]any{"openai_responses_mode": "force_responses"}}
	budget := &monitoringBudgetRepoStub{}
	transport := &codexModelsHTTPUpstreamStub{do: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
		req, trace := requesttiming.StartTransport(req)
		response, err := do(req)
		trace.Response(response, err)
		return response, err
	}}
	svc := &AccountTestService{accountRepo: &upstreamCacheProbeRepo{account: account}, cfg: rawChatCompletionsTestConfig(), httpUpstream: monitoringBudgetHTTP{base: transport}}
	svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
	return svc, budget
}

func TestUpstreamCacheProbeHeartbeatPreservesNoStore(t *testing.T) {
	for _, cacheControl := range []string{"", "public, max-age=600", "no-store", "private, No-Store"} {
		t.Run(cacheControl, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodGet, "/cache-probe", nil)
			c.Header("Cache-Control", cacheControl)
			stop := startAccountTestSSEKeepalive(c, time.Minute)
			stop()
			expected := "no-cache"
			if strings.Contains(strings.ToLower(cacheControl), "no-store") {
				expected = cacheControl
			}
			require.Equal(t, expected, w.Result().Header.Get("Cache-Control"))
		})
	}
}

func TestUpstreamCacheProbeTimeoutAndInFlightCancel(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", canceled), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				calls := 0
				svc, budget := cacheProbeHTTPFixture(func(req *http.Request) (*http.Response, error) {
					calls++
					if canceled {
						cancel()
					}
					<-req.Context().Done()
					return nil, req.Context().Err()
				})
				input := UpstreamCacheProbeInput{Model: "public-model", PrefixBlocks: 16, IntervalsMS: []int{10000, 0}, TimeoutSeconds: 10}
				run, err := svc.RunUpstreamCacheProbe(ctx, 7, input, nil)
				require.NoError(t, err)
				require.Equal(t, 1, calls)
				require.Equal(t, 1, budget.released)
				require.Len(t, run.Rounds, 1)
				require.Equal(t, "insufficient", run.Verdict)
				require.Nil(t, run.TokenHitRate)
				require.Equal(t, []MonitoringProbeTokenUsage{{Reported: false}}, budget.usages)
				if canceled {
					require.Equal(t, "canceled", run.Reason)
					require.Equal(t, "stopped", run.Status)
				} else {
					require.Equal(t, "timeout", run.Reason)
					require.Equal(t, "failed", run.Status)
				}
			})
		})
	}
}

func TestUpstreamCacheProbeSSEAndDisconnectStopsWarmRounds(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"CACHE_OK\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":2000,\"input_tokens_details\":{\"cached_tokens\":0},\"output_tokens\":2,\"total_tokens\":2002}}}\n\n"
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(upstream.Close)
	svc, budget := cacheProbeHTTPFixture(upstream.Client().Do)
	assertions.Type[*upstreamCacheProbeRepo](t, svc.accountRepo).account.Credentials["base_url"] = upstream.URL
	done := make(chan error, 1)
	router := gin.New()
	router.POST("/cache-probe", func(c *gin.Context) {
		done <- svc.TestUpstreamCacheProbe(c, 7, UpstreamCacheProbeInput{Model: "public-model", PrefixBlocks: 16, IntervalsMS: []int{10000, 10000}, TimeoutSeconds: 10})
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/cache-probe", nil)
	require.NoError(t, err)
	response, err := server.Client().Do(req)
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()
	require.Equal(t, "no-store", response.Header.Get("Cache-Control"))
	require.Equal(t, "text/event-stream", response.Header.Get("Content-Type"))
	reader := bufio.NewReader(response.Body)
	for {
		line, err := reader.ReadString('\n')
		require.NoError(t, err)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var event struct {
			Type string                `json:"type"`
			Data UpstreamCacheProbeRun `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &event))
		require.Equal(t, "cache_probe", event.Type)
		require.Equal(t, "running", event.Data.Status, "unexpected terminal run: %s", line)
		for _, secret := range []string{"CACHE_OK", "cache-fixture", "Bearer", "Reference 1", "fingerprint"} {
			require.NotContains(t, line, secret)
		}
		if len(event.Data.Rounds) == 1 && event.Data.Rounds[0].Status == "completed" {
			break
		}
	}
	require.NoError(t, response.Body.Close())
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("disconnect did not cancel the pending warm-round wait")
	}
	require.EqualValues(t, 1, calls.Load())
	require.Equal(t, 1, budget.released)
	require.Equal(t, []MonitoringProbeTokenUsage{{Tokens: 2002, Reported: true}}, budget.usages)
}

func TestUpstreamCacheProbePhysicalBounds(t *testing.T) {
	base := time.Now()
	fixture := func() *requesttiming.Snapshot {
		end := 50.789
		return &requesttiming.Snapshot{StartedAt: base, Outcome: "success", TotalMS: 60, FinalResponseAttempt: 1,
			Attempts: []requesttiming.Attempt{{Kind: "egress", Number: 1, AccountID: 7},
				{Kind: "http", Number: 2, Parent: 1, AccountID: 7, Status: 200, StartMS: 10.125, EndMS: &end, Terminal: "completed",
					Events: map[string]float64{"request_written": 11, "first_byte": 12}}}}
	}
	got := upstreamCacheProbePhysicalObservation(fixture(), base, base.Add(100*time.Millisecond))
	require.NotNil(t, got)
	require.Equal(t, base.Add(10125*time.Microsecond).UTC(), got.StartedAt)
	require.Equal(t, base.Add(50789*time.Microsecond).UTC(), got.FinishedAt)
	require.Nil(t, got.IdleMS)
	for name, mutate := range map[string]func(*requesttiming.Snapshot){
		"bridge":             func(s *requesttiming.Snapshot) { s.TTFTMode = requesttiming.WSHTTPBridgeMode },
		"zero-clock":         func(s *requesttiming.Snapshot) { s.StartedAt = time.Time{} },
		"truncated":          func(s *requesttiming.Snapshot) { s.Truncated = true },
		"canceled":           func(s *requesttiming.Snapshot) { s.Canceled = true },
		"disconnect":         func(s *requesttiming.Snapshot) { s.ClientDisconnect = true },
		"failed":             func(s *requesttiming.Snapshot) { s.Outcome = "error" },
		"total-nan":          func(s *requesttiming.Snapshot) { s.TotalMS = math.NaN() },
		"total-short":        func(s *requesttiming.Snapshot) { s.TotalMS = 20 },
		"none":               func(s *requesttiming.Snapshot) { s.Attempts = nil },
		"two-sends":          func(s *requesttiming.Snapshot) { s.Attempts = append(s.Attempts, s.Attempts[1]) },
		"two-egress":         func(s *requesttiming.Snapshot) { s.Attempts = append(s.Attempts, s.Attempts[0]) },
		"no-egress":          func(s *requesttiming.Snapshot) { s.Attempts[0].Kind = "other" },
		"foreign-parent":     func(s *requesttiming.Snapshot) { s.Attempts[1].Parent = 99 },
		"foreign-account":    func(s *requesttiming.Snapshot) { s.Attempts[1].AccountID++ },
		"foreign-final":      func(s *requesttiming.Snapshot) { s.FinalResponseAttempt = 99 },
		"no-end":             func(s *requesttiming.Snapshot) { s.Attempts[1].EndMS = nil },
		"error":              func(s *requesttiming.Snapshot) { s.Attempts[1].Error = "transport_error" },
		"bad-status":         func(s *requesttiming.Snapshot) { s.Attempts[1].Status = 500 },
		"open-body":          func(s *requesttiming.Snapshot) { s.Attempts[1].Terminal = "" },
		"negative-start":     func(s *requesttiming.Snapshot) { s.Attempts[1].StartMS = -1 },
		"nan-start":          func(s *requesttiming.Snapshot) { s.Attempts[1].StartMS = math.NaN() },
		"infinite-end":       func(s *requesttiming.Snapshot) { *s.Attempts[1].EndMS = math.Inf(1) },
		"overflow-end":       func(s *requesttiming.Snapshot) { *s.Attempts[1].EndMS = 1e30 },
		"no-write":           func(s *requesttiming.Snapshot) { delete(s.Attempts[1].Events, "request_written") },
		"no-byte":            func(s *requesttiming.Snapshot) { delete(s.Attempts[1].Events, "first_byte") },
		"write-before-start": func(s *requesttiming.Snapshot) { s.Attempts[1].Events["request_written"] = 5 },
		"byte-before-write":  func(s *requesttiming.Snapshot) { s.Attempts[1].Events["first_byte"] = 5 },
		"byte-after-end":     func(s *requesttiming.Snapshot) { s.Attempts[1].Events["first_byte"] = 55 },
		"before-round":       func(s *requesttiming.Snapshot) { s.StartedAt = base.Add(-time.Second) },
		"after-round":        func(s *requesttiming.Snapshot) { s.StartedAt = base.Add(time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			snapshot := fixture()
			mutate(snapshot)
			require.Nil(t, upstreamCacheProbePhysicalObservation(snapshot, base, base.Add(100*time.Millisecond)))
		})
	}
	require.Nil(t, upstreamCacheProbePhysicalObservation(nil, base, base))
	next := fixture()
	next.StartedAt = base.Add(300 * time.Millisecond)
	current := upstreamCacheProbePhysicalObservation(next, base, base.Add(time.Second))
	require.NotNil(t, current)
	require.InDelta(t, 259.336, *upstreamCacheProbeIdle(got, current), 1e-6)
	require.Nil(t, upstreamCacheProbeIdle(current, got), "overlapping/reversed requests stay unknown")
	require.Nil(t, upstreamCacheProbeIdle(nil, current))
	current.StartedAt = current.StartedAt.Add(time.Second)
	require.Nil(t, upstreamCacheProbeIdle(got, current), "monotonic and wall clocks must not silently disagree")
	current.StartedAt = current.started.UTC()
	current.started = got.finished
	current.StartedAt = got.FinishedAt
	require.Zero(t, *upstreamCacheProbeIdle(got, current), "a measured zero is different from missing evidence")
}

func TestUpstreamCacheProbeIdleIncludesPreparation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		svc, budget := cacheProbeHTTPFixture(func(req *http.Request) (*http.Response, error) {
			calls++
			trace := httptrace.ContextClientTrace(req.Context())
			trace.WroteRequest(httptrace.WroteRequestInfo{})
			time.Sleep(7 * time.Millisecond)
			trace.GotFirstResponseByte()
			read := 0
			if calls > 1 {
				read = 1600
			}
			body := fmt.Sprintf("data: {\"type\":\"response.output_text.delta\",\"delta\":\"CACHE_OK\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":2000,\"input_tokens_details\":{\"cached_tokens\":%d},\"output_tokens\":2,\"total_tokens\":2002}}}\n\n", read)
			return &http.Response{StatusCode: 200, Request: req, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		repo, ok := svc.accountRepo.(*upstreamCacheProbeRepo)
		require.True(t, ok)
		repo.read = func(context.Context) (*Account, error) { time.Sleep(25 * time.Millisecond); return repo.account, nil }
		input := UpstreamCacheProbeInput{Model: "public-model", IntervalsMS: []int{1, 2}, PrefixBlocks: 16, TimeoutSeconds: 10}
		run, err := svc.RunUpstreamCacheProbe(t.Context(), 7, input, nil)
		require.NoError(t, err)
		require.Equal(t, "completed", run.Status)
		require.NotNil(t, run.Reuse)
		require.Equal(t, 3, calls)
		require.Equal(t, 3, budget.released)
		for _, round := range run.Rounds[1:] {
			require.NotNil(t, round.Physical)
			require.NotNil(t, round.Physical.IdleMS)
			require.Greater(t, *round.Physical.IdleMS, float64(round.IntervalMS+25), "include repository/budget preparation outside the physical request")
		}
		require.Greater(t, run.Reuse.LongestTestedIdleMS, float64(2))
		require.NotNil(t, run.Reuse.LongestHitIdleMS)
	})
}
