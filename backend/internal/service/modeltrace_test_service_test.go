//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/modeltrace"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type modelTraceRepo struct {
	AccountRepository
	account   *Account
	mutations int
	read      func() (*Account, error)
}

func (r *modelTraceRepo) GetByID(context.Context, int64) (*Account, error) {
	if r.read != nil {
		return r.read()
	}
	return r.account, nil
}
func (r *modelTraceRepo) SetError(context.Context, int64, string) error { r.mutations++; return nil }

func modelTraceNativeFixture(protocol string) (*Account, string) {
	text := strings.Repeat("17,83,247,", 100)
	encoded, _ := json.Marshal(text)
	stream := "data: {\"type\":\"response.output_text.delta\",\"delta\":" + string(encoded) + "}\n\ndata: {\"type\":\"response.completed\"}\n\n"
	account := &Account{ID: 77, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "mock-only", "base_url": "https://example.com", "model_mapping": map[string]any{"public-model": "gpt-6-astra"}}}
	if protocol == "chat_completions" {
		account.Extra = map[string]any{"openai_responses_supported": false}
		stream = "data: {\"choices\":[{\"delta\":{\"content\":" + string(encoded) + "},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	}
	if protocol == "messages" {
		account.Platform = PlatformAnthropic
		account.Credentials["model_mapping"] = map[string]any{"public-model": "claude-sonnet-4-6"}
		stream = "data: {\"type\":\"message_start\",\"message\":{\"role\":\"assistant\"}}\n\n" +
			"data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":" + string(encoded) + "}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n"
	}
	if protocol == "generate_content" {
		account.Platform = PlatformGemini
		account.Credentials["model_mapping"] = map[string]any{"public-model": "gemini-3-pro-preview"}
		stream = "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":" + string(encoded) + "}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":4,\"candidatesTokenCount\":3,\"totalTokenCount\":7}}\n\n"
	}
	return account, stream
}

func TestModelTraceNativeProtocolsAndThreeQuestionBudget(t *testing.T) {
	for _, protocol := range []string{"responses", "chat_completions", "messages", "generate_content"} {
		t.Run(protocol, func(t *testing.T) {
			account, stream := modelTraceNativeFixture(protocol)
			repo := &modelTraceRepo{account: account}
			upstream := &queuedHTTPUpstream{}
			for range 3 {
				upstream.responses = append(upstream.responses, newJSONResponse(http.StatusOK, stream))
			}
			svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream, cfg: &config.Config{}}
			c, recorder := newTestContext()
			require.NoError(t, svc.TestModelTraceAccountConnection(c, 77, "public-model", ""))
			require.Len(t, upstream.requests, 3)
			require.Zero(t, repo.mutations, "attribution must not isolate the account")
			var completed ModelTraceResult
			for _, line := range strings.Split(recorder.Body.String(), "\n") {
				var event struct {
					Type string          `json:"type"`
					Data json.RawMessage `json:"data"`
				}
				if data, ok := strings.CutPrefix(line, "data:"); ok && json.Unmarshal([]byte(data), &event) == nil && event.Type == "modeltrace_complete" {
					require.NoError(t, json.Unmarshal(event.Data, &completed))
				}
			}
			require.Equal(t, "complete", completed.Status)
			require.Len(t, completed.Samples, 3)
			require.Equal(t, 3, completed.Analysis.UsedOutputs)
			prompts := make(map[string]bool)
			for i, request := range upstream.requests {
				body, err := io.ReadAll(request.Body)
				require.NoError(t, err)
				var payload map[string]any
				require.NoError(t, json.Unmarshal(body, &payload))
				require.NotContains(t, payload, "system")
				require.NotContains(t, payload, "instructions")
				require.NotContains(t, payload, "systemInstruction")
				require.NotContains(t, payload, "temperature")
				if protocol == "generate_content" {
					generation := assertions.Type[map[string]any](t, payload["generationConfig"])
					require.EqualValues(t, 4096, generation["maxOutputTokens"])
					require.NotContains(t, generation, "temperature")
					require.Equal(t, "mock-only", request.Header.Get("X-Goog-Api-Key"))
					require.Empty(t, request.Header.Get("Authorization"))
				}
				require.NotContains(t, string(body), "HTML")
				require.Equal(t, protocol, completed.Samples[i].Environment.Protocol)
				require.NotEmpty(t, completed.Samples[i].MappedModel)
				prompts[completed.Samples[i].Challenge.Prompt] = true
			}
			require.Len(t, prompts, 3)
		})
	}
}

func TestModelTraceGeminiCannotBorrowReviewedForeignModelLabel(t *testing.T) {
	account, stream := modelTraceNativeFixture("generate_content")
	account.Credentials["model_mapping"] = map[string]any{"public-model": "gpt-6-astra"}
	upstream := &queuedHTTPUpstream{}
	for range 3 {
		upstream.responses = append(upstream.responses, newJSONResponse(http.StatusOK, stream))
	}
	svc := &AccountTestService{accountRepo: &modelTraceRepo{account: account}, httpUpstream: upstream, cfg: &config.Config{}}
	scheduled, err := svc.RunPelicanBackground(t.Context(), account.ID, "public-model", modelTraceScheduledConfig(t))
	require.NoError(t, err)
	require.Empty(t, upstream.requests, "a Google endpoint does not inherit another protocol's reviewed label")
	require.Equal(t, "skipped", scheduled.Status)
	require.Equal(t, "model_not_in_bank", scheduled.ErrorMessage)
	c, recorder := newTestContext()
	require.NoError(t, svc.TestModelTraceAccountConnection(c, account.ID, "public-model", ""))
	manual, _ := modelTraceBudgetResult(t, recorder.Body.String())
	require.Len(t, upstream.requests, 3)
	require.Equal(t, "not_covered", manual.Assessment.LibraryCoverage)
	require.Equal(t, "model_not_in_bank", manual.Assessment.Reason)
	require.Equal(t, "not_comparable", manual.Assessment.CandidateAlignment)
	require.Equal(t, "unknown", manual.Assessment.Identity)
	require.False(t, manual.Assessment.Dispatchable)
}

func TestModelTraceMonitoringBudgetProtocolsRecoveryAndSpoofing(t *testing.T) {
	for _, protocol := range []string{"responses", "chat_completions", "messages", "generate_content"} {
		for _, spoof := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/provider_spoof=%t", protocol, spoof), func(t *testing.T) {
				account, stream := modelTraceNativeFixture(protocol)
				accounts := &modelTraceRepo{account: account}
				upstream := &queuedHTTPUpstream{}
				for range 6 {
					if spoof {
						upstream.responses = append(upstream.responses, newJSONResponse(http.StatusInternalServerError, `{"error":{"message":"monitoring probe deferred: request_limit"}}`))
					} else {
						upstream.responses = append(upstream.responses, newJSONResponse(http.StatusOK, stream))
					}
				}
				budget := &monitoringBudgetRepoStub{}
				if !spoof {
					budget.denyAt, budget.err = 2, &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "key_minute", RetryAt: time.Now().UTC().Add(time.Minute)}
				}
				svc := &AccountTestService{accountRepo: accounts, httpUpstream: monitoringBudgetHTTP{base: upstream}, cfg: &config.Config{}}
				svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
				c, recorder := newTestContext()
				require.NoError(t, svc.TestModelTraceAccountConnection(c, 77, "public-model", ""))
				result, deferred := modelTraceBudgetResult(t, recorder.Body.String())
				require.Zero(t, accounts.mutations)
				if spoof {
					require.Nil(t, deferred, "provider strings must not impersonate a request-owned budget error")
					require.Len(t, result.Samples, 3)
					require.Len(t, upstream.requests, 3)
					for _, sample := range result.Samples {
						require.Equal(t, "generation_failed", sample.Error)
						require.False(t, sample.Accepted)
					}
					return
				}
				require.Equal(t, "key_minute", deferred.Scope)
				require.Equal(t, "partial", result.Status)
				require.Len(t, upstream.requests, 1)
				require.Len(t, result.Samples, 2)
				budget.denyAt = 0
				c, recorder = newTestContext()
				require.NoError(t, svc.TestModelTraceAccountConnection(c, 77, "public-model", ""), "the prior round must release its busy marker")
				result, deferred = modelTraceBudgetResult(t, recorder.Body.String())
				require.Nil(t, deferred)
				require.Equal(t, "complete", result.Status)
				require.Equal(t, 3, result.Analysis.UsedOutputs)
				require.Len(t, upstream.requests, 4)
				require.Len(t, budget.requests, 5)
				require.Equal(t, 4, budget.released)
				require.Zero(t, accounts.mutations)
			})
		}
	}
}

func TestModelTraceCancellationDoesNotStartRemainingQuestions(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls, emissions := 0, 0
	challenges := make([]modeltrace.Challenge, 3)
	err := runModelTraceSamples(ctx, challenges, func(ctx context.Context, _ modeltrace.Challenge) ModelTraceSample {
		calls++
		_, hasDeadline := ctx.Deadline()
		require.True(t, hasDeadline)
		cancel()
		return ModelTraceSample{}
	}, func(ModelTraceSample) { emissions++ })
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, calls)
	require.Zero(t, emissions)
}

func TestModelTraceMonitoringBudgetDeferralStopsRound(t *testing.T) {
	for _, denyAt := range []int{1, 2} {
		for _, reason := range []string{"request_limit", "recovery_reserve", "concurrency_limit", "unavailable"} {
			t.Run(fmt.Sprintf("%s/attempt=%d", reason, denyAt), func(t *testing.T) {
				denial := &MonitoringProbeBudgetDenial{Reason: reason, Scope: "global_day", RetryAt: time.Now().UTC().Add(time.Hour)}
				var cause error = denial
				if reason == "unavailable" {
					cause = errors.New("PRIVATE_DATABASE_FAILURE")
				}
				repo := &monitoringBudgetRepoStub{denyAt: denyAt, err: cause}
				text := strings.Repeat("17,83,247,", 100)
				svc, upstream := qualityBudgetTestService(repo, qualityBudgetReply(text), qualityBudgetReply(text), qualityBudgetReply(text))
				c, recorder := newTestContext()
				require.NoError(t, svc.TestModelTraceAccountConnection(c, 2, "public-model", ""))
				result, deferred := modelTraceBudgetResult(t, recorder.Body.String())
				require.Len(t, upstream.requests, denyAt-1, "a local deferral stops this round before another paid request")
				require.Len(t, repo.requests, denyAt)
				require.Equal(t, denyAt-1, repo.released)
				require.Len(t, result.Samples, denyAt)
				require.Equal(t, "monitoring_budget_deferred", result.Samples[denyAt-1].Error)
				require.False(t, result.Samples[denyAt-1].Accepted)
				require.NotNil(t, deferred, "completed SSE must explain the local pause structurally")
				if reason == "unavailable" {
					require.Equal(t, "budget_unavailable", deferred.Reason)
					require.Equal(t, "system", deferred.Scope)
				} else {
					require.Equal(t, denial, deferred)
				}
				require.NotContains(t, recorder.Body.String(), "PRIVATE_DATABASE_FAILURE")
				if denyAt == 1 {
					require.Equal(t, "insufficient", result.Status)
					require.Nil(t, result.Analysis)
				} else {
					require.Equal(t, "partial", result.Status)
					require.Equal(t, 1, result.Analysis.UsedOutputs, "the earlier completed answer remains usable, not a passing three-question round")
				}
				require.NoError(t, c.Request.Context().Err())
			})
		}
	}
}

func modelTraceBudgetResult(t *testing.T, stream string) (ModelTraceResult, *MonitoringProbeBudgetDenial) {
	t.Helper()
	for _, line := range strings.Split(stream, "\n") {
		var event struct {
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		}
		if data, ok := strings.CutPrefix(line, "data:"); ok && json.Unmarshal([]byte(data), &event) == nil && event.Type == "modeltrace_complete" {
			var result ModelTraceResult
			var extra struct {
				BudgetDeferral *MonitoringProbeBudgetDenial `json:"budget_deferral"`
			}
			require.NoError(t, json.Unmarshal(event.Data, &result))
			require.NoError(t, json.Unmarshal(event.Data, &extra))
			return result, extra.BudgetDeferral
		}
	}
	t.Fatal("ModelTrace completed event missing")
	return ModelTraceResult{}, nil
}

func TestModelTraceMonitoringBudgetLeaseLossExcludesPartialAnswer(t *testing.T) {
	for _, phase := range []string{"read", "close"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				response := qualityBudgetReply(strings.Repeat("17,83,247,", 100))
				loseLease := func() { time.Sleep(41 * time.Second); synctest.Wait() }
				body := qualityBudgetCloseBody{ReadCloser: response.Body, close: func() {}}
				if phase == "read" {
					body.read = loseLease
				} else {
					body.close = loseLease
				}
				response.Body = body
				repo := &monitoringBudgetRepoStub{renew: func(context.Context) (bool, error) { return false, nil }}
				svc, upstream := qualityBudgetTestService(repo, response)
				c, recorder := newTestContext()
				c.Request = c.Request.WithContext(t.Context())
				require.NoError(t, svc.TestModelTraceAccountConnection(c, 2, "public-model", ""))
				result, deferred := modelTraceBudgetResult(t, recorder.Body.String())
				require.Len(t, upstream.requests, 1)
				require.Len(t, repo.requests, 1)
				require.Equal(t, 1, repo.released)
				require.Len(t, result.Samples, 1)
				require.Equal(t, "monitoring_budget_deferred", result.Samples[0].Error)
				require.False(t, result.Samples[0].Accepted)
				require.Nil(t, result.Analysis)
				require.NotNil(t, deferred)
				require.Equal(t, "budget_unavailable", deferred.Reason)
				require.NoError(t, c.Request.Context().Err())
			})
		})
	}
}

func TestModelTraceIncompleteAnswersAndRefusalsAreExcluded(t *testing.T) {
	for _, protocol := range []string{"responses", "chat_completions", "messages"} {
		t.Run(protocol, func(t *testing.T) {
			c, rec := newTestContext()
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), modelTraceContextKey{}, modelTraceEnvironment{Protocol: protocol}))
			svc := &AccountTestService{}
			var err error
			switch protocol {
			case "responses":
				err = svc.processOpenAIStream(c, strings.NewReader("data: {\"type\":\"response.done\",\"response\":{\"status\":\"incomplete\"}}\n\n"))
			case "chat_completions":
				err = svc.processOpenAIChatCompletionsStream(c, strings.NewReader("data: {\"choices\":[{\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n"), nil)
			case "messages":
				c.Request = c.Request.WithContext(withPelicanTestOptions(c.Request.Context(), pelicanTestOptions{}))
				err = svc.processClaudeStream(c, strings.NewReader("data: {\"type\":\"message_start\",\"message\":{\"role\":\"assistant\"}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"max_tokens\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n"))
			}
			require.Error(t, err)
			_, message := parsePelicanOutput(rec.Body.String())
			require.NotEmpty(t, message)
		})
	}
	result := ModelTraceResult{Samples: []ModelTraceSample{
		{Accepted: true, Text: strings.Repeat("17,", 200), Challenge: modeltrace.Challenge{ExpectedCount: 300}},
		{Accepted: false, Text: strings.Repeat("83,", 300), Error: "generation_failed"},
		{Accepted: false, Text: "refused", Error: "too_few_numbers"},
	}}
	completeModelTraceResult(&result)
	require.Equal(t, "partial", result.Status)
	require.Equal(t, 1, result.Analysis.UsedOutputs)
	completeModelTraceResult(&ModelTraceResult{})
}

func TestModelTraceGeminiCompletionAndTrailingUsage(t *testing.T) {
	text, err := json.Marshal(strings.Repeat("17,83,247,", 100))
	require.NoError(t, err)
	answer := "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":" + string(text) + "}]},\"finishReason\":\"STOP\"}]}\n\n"
	for _, scenario := range []string{"complete", "trailing_usage", "trailing_error", "trailing_candidate", "max_tokens", "bare_eof", "thought_only", "media", "tool", "blocked", "missing_usage"} {
		t.Run(scenario, func(t *testing.T) {
			account, _ := modelTraceNativeFixture("generate_content")
			stream := answer
			switch scenario {
			case "complete":
				stream += "data: {\"usageMetadata\":{\"promptTokenCount\":4,\"candidatesTokenCount\":3}}\n\n"
			case "trailing_usage":
				stream += "data: {\"usageMetadata\":{\"promptTokenCount\":4,\"candidatesTokenCount\":3,\"thoughtsTokenCount\":2,\"totalTokenCount\":9}}\n\n"
			case "trailing_error":
				stream += "data: {\"error\":{\"code\":503,\"message\":\"PRIVATE_GEMINI_ERROR\"}}\n\n"
			case "trailing_candidate":
				stream += answer
			case "max_tokens":
				stream = strings.ReplaceAll(answer, "STOP", "MAX_TOKENS")
			case "bare_eof":
				stream = strings.ReplaceAll(answer, ",\"finishReason\":\"STOP\"", "")
			case "thought_only":
				stream = strings.ReplaceAll(answer, "\"text\":", "\"thought\":true,\"text\":")
			case "media":
				stream = "data: {\"candidates\":[{\"content\":{\"parts\":[{\"inlineData\":{\"mimeType\":\"image/png\",\"data\":\"QUJD\"}}]},\"finishReason\":\"STOP\"}]}\n\n"
			case "tool":
				stream = "data: {\"candidates\":[{\"content\":{\"parts\":[{\"functionCall\":{\"name\":\"fixture\"}}]},\"finishReason\":\"STOP\"}]}\n\n"
			case "blocked":
				stream = "data: {\"promptFeedback\":{\"blockReason\":\"SAFETY\"}}\n\n"
			}
			upstream := &queuedHTTPUpstream{}
			for range 3 {
				response := newJSONResponse(http.StatusOK, stream)
				response.Header.Set("Content-Type", "text/event-stream")
				upstream.responses = append(upstream.responses, response)
			}
			budget := &monitoringBudgetRepoStub{}
			svc := &AccountTestService{accountRepo: &modelTraceRepo{account: account}, httpUpstream: monitoringBudgetHTTP{base: upstream}, cfg: &config.Config{}}
			svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
			c, recorder := newTestContext()
			require.NoError(t, svc.TestModelTraceAccountConnection(c, account.ID, "public-model", "low"))
			result, deferred := modelTraceBudgetResult(t, recorder.Body.String())
			require.Nil(t, deferred)
			require.Len(t, upstream.requests, 3)
			require.Len(t, budget.requests, 3)
			require.Equal(t, 3, budget.released)
			for _, usage := range budget.usages {
				switch scenario {
				case "complete":
					require.True(t, usage.Reported)
					require.EqualValues(t, 7, usage.Tokens)
				case "trailing_usage":
					require.True(t, usage.Reported)
					require.EqualValues(t, 9, usage.Tokens)
				case "missing_usage":
					require.False(t, usage.Reported, "missing usage stays unknown, never an estimated zero")
				}
			}
			require.NotContains(t, recorder.Body.String(), "PRIVATE_GEMINI_ERROR")
			complete := scenario == "complete" || scenario == "trailing_usage" || scenario == "missing_usage"
			for _, sample := range result.Samples {
				require.Equal(t, complete, sample.Accepted)
			}
			if complete {
				require.Equal(t, "complete", result.Status)
				require.Equal(t, "model_not_in_bank", result.Assessment.Reason)
			} else {
				require.Equal(t, "insufficient", result.Status)
				require.Nil(t, result.Analysis)
			}
			require.Equal(t, "unknown", result.Assessment.Identity)
			require.False(t, result.Assessment.Dispatchable)
		})
	}
}

func TestModelTraceBareEOFIsNotAnAnthropicCompletion(t *testing.T) {
	c, rec := newTestContext()
	ctx := context.WithValue(c.Request.Context(), modelTraceContextKey{}, modelTraceEnvironment{Protocol: "messages"})
	c.Request = c.Request.WithContext(withPelicanTestOptions(ctx, pelicanTestOptions{}))
	stream := "data: {\"type\":\"message_start\",\"message\":{\"role\":\"assistant\"}}\n\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"17,83,247\"}}\n\n"
	err := (&AccountTestService{}).processClaudeStream(c, strings.NewReader(stream))
	require.Error(t, err)
	_, message := parsePelicanOutput(rec.Body.String())
	require.Contains(t, message, "Stream ended before message_stop")
}

func TestModelTraceOAuthInstructionsAreRetainedAndOtherRoutesRejected(t *testing.T) {
	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic} {
		account := &Account{Platform: platform, Type: AccountTypeOAuth}
		env, err := modelTraceEnvironmentForAccount(account, "gpt-6-astra")
		require.NoError(t, err)
		ctx := context.WithValue(context.Background(), modelTraceContextKey{}, env)
		payload := map[string]any{"system": "required", "instructions": "required", "temperature": 1}
		applyModelTracePayload(ctx, payload)
		require.Equal(t, "required", payload["system"])
		require.Equal(t, "required", payload["instructions"])
		require.NotEqual(t, "none", env.SystemPrompt)
		account.Extra = map[string]any{"responses_websockets_v2_enabled": true}
		cfg := newOpenAIWSExecutionScopeTestConfig()
		svc := &AccountTestService{openaiGatewayService: &OpenAIGatewayService{cfg: cfg}}
		require.False(t, svc.usesNativeResponsesWS(account), "manual OAuth diagnostics retain their original HTTP adapter and required instructions")
	}
	_, err := modelTraceEnvironmentForAccount(&Account{Platform: PlatformGemini, Type: AccountTypeOAuth}, "gemini")
	require.Error(t, err)
	svc := &AccountTestService{accountRepo: &modelTraceRepo{account: &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}}}
	svc.modelTraceAccounts.Store(int64(77), struct{}{})
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	require.Error(t, svc.TestModelTraceAccountConnection(c, 77, "gpt-6-astra", ""))
	require.Empty(t, rec.Body.String(), "busy validation must precede SSE headers")
}

func TestModelTraceRoundRejectsChangedRouteBeforeNextQuestion(t *testing.T) {
	account, stream := modelTraceNativeFixture("responses")
	accounts := &modelTraceRepo{account: account}
	upstream := &queuedHTTPUpstream{}
	for range 3 {
		upstream.responses = append(upstream.responses, newJSONResponse(http.StatusOK, stream))
	}
	service := &AccountTestService{accountRepo: accounts, httpUpstream: upstream, cfg: &config.Config{}}
	c, recorder := newTestContext()
	calls := 0
	c.Writer = &modelTraceChangeWriter{ResponseWriter: c.Writer, afterSample: func() {
		calls++
		if calls == 1 {
			account.Credentials["api_key"] = "changed-static-key"
		}
	}}
	require.NoError(t, service.TestModelTraceAccountConnection(c, account.ID, "public-model", ""))
	result, _ := modelTraceBudgetResult(t, recorder.Body.String())
	require.Len(t, upstream.requests, 1, "a new static key must not be mixed into the original three-question round")
	require.Nil(t, result.Analysis, "a changed round must not return a joint model attribution")
}

func TestModelTraceRoundStopsOnUnconfirmedAccountRead(t *testing.T) {
	for _, phase := range []string{"read_failed", "missing", "unsupported"} {
		t.Run(phase, func(t *testing.T) {
			account, stream := modelTraceNativeFixture("responses")
			accounts := &modelTraceRepo{account: account}
			upstream := &queuedHTTPUpstream{}
			for range 3 {
				upstream.responses = append(upstream.responses, newJSONResponse(http.StatusOK, stream))
			}
			svc := &AccountTestService{accountRepo: accounts, httpUpstream: upstream, cfg: &config.Config{}}
			c, recorder := newTestContext()
			emissions := 0
			c.Writer = &modelTraceChangeWriter{ResponseWriter: c.Writer, afterSample: func() {
				emissions++
				if emissions != 1 {
					return
				}
				accounts.read = func() (*Account, error) {
					accounts.read = nil // The final reload succeeds; it must not revive this round.
					switch phase {
					case "read_failed":
						return nil, errors.New("PRIVATE_MODELTRACE_TRANSIENT_ERROR")
					case "missing":
						return nil, nil
					default:
						account.Platform = PlatformGemini
						return account, nil
					}
				}
			}}
			require.NoError(t, svc.TestModelTraceAccountConnection(c, account.ID, "public-model", ""))
			result, _ := modelTraceBudgetResult(t, recorder.Body.String())
			require.Len(t, result.Samples, 2, "a route failure ends the round, not just physical sends")
			require.Len(t, upstream.requests, 1)
			require.Nil(t, result.Analysis, "a successful final reload must not revive unconfirmed attribution")
			reason := "account_unavailable"
			if phase == "unsupported" {
				reason = "route_changed"
			}
			require.Equal(t, reason, result.Assessment.Reason)
			require.NotContains(t, recorder.Body.String(), "PRIVATE_MODELTRACE_TRANSIENT_ERROR")
		})
	}
}

type modelTraceChangeWriter struct {
	gin.ResponseWriter
	afterSample func()
}

func (w *modelTraceChangeWriter) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	if strings.Contains(string(data), `"type":"modeltrace_sample"`) {
		w.afterSample()
	}
	return n, err
}

func TestModelTraceRoundRouteAndRecoveryVariants(t *testing.T) {
	for _, protocol := range []string{"responses", "chat_completions", "messages"} {
		for _, field := range []string{"api_key", "base_url", "model_mapping", "protocol", "proxy"} {
			t.Run(protocol+"/"+field, func(t *testing.T) {
				account, stream := modelTraceNativeFixture(protocol)
				accounts := &modelTraceRepo{account: account}
				upstream := &queuedHTTPUpstream{}
				for range 6 {
					upstream.responses = append(upstream.responses, newJSONResponse(http.StatusOK, stream))
				}
				svc := &AccountTestService{accountRepo: accounts, httpUpstream: upstream, cfg: &config.Config{}}
				c, recorder := newTestContext()
				changed := false
				c.Writer = &modelTraceChangeWriter{ResponseWriter: c.Writer, afterSample: func() {
					if changed {
						return
					}
					changed = true
					switch field {
					case "api_key":
						account.Credentials["api_key"] = "private-changed-static-key"
					case "base_url":
						account.Credentials["base_url"] = "https://changed.invalid/tenant"
					case "model_mapping":
						account.Credentials["model_mapping"] = map[string]any{"public-model": "other-model"}
					case "protocol":
						account.Platform = PlatformGemini
					case "proxy":
						id := int64(90)
						account.ProxyID = &id
					}
				}}
				require.NoError(t, svc.TestModelTraceAccountConnection(c, account.ID, "public-model", ""))
				result, _ := modelTraceBudgetResult(t, recorder.Body.String())
				require.Len(t, upstream.requests, 1)
				require.Nil(t, result.Analysis)
				require.Equal(t, "insufficient", result.Status)
				require.Equal(t, "route_changed", result.Assessment.Reason)
				require.Equal(t, "changed", result.Assessment.RouteContinuity)
				require.Equal(t, "unknown", result.Assessment.Identity)
				require.False(t, result.Assessment.Dispatchable)
				require.NotContains(t, recorder.Body.String(), "private-changed-static-key")
				require.Zero(t, accounts.mutations)
				fresh, _ := modelTraceNativeFixture(protocol)
				accounts.account = fresh
				c, recorder = newTestContext()
				require.NoError(t, svc.TestModelTraceAccountConnection(c, fresh.ID, "public-model", ""))
				recovered, _ := modelTraceBudgetResult(t, recorder.Body.String())
				require.Equal(t, "complete", recovered.Status)
				require.Equal(t, "configuration_consistent", recovered.Assessment.RouteContinuity)
				require.Len(t, upstream.requests, 4, "a new round may use the restored route; no old round is replayed")
			})
		}
	}
}

func TestModelTraceRoundInnerReloadAndInflightChanges(t *testing.T) {
	for _, phase := range []string{"inner_reload", "egress_reload", "inner_read_failed", "inner_missing", "egress_read_failed", "egress_missing", "body_close", "last_sample", "final_read_failed"} {
		t.Run(phase, func(t *testing.T) {
			account, stream := modelTraceNativeFixture("responses")
			reads, emissions := 0, 0
			accounts := &modelTraceRepo{account: account}
			accounts.read = func() (*Account, error) {
				reads++
				if (phase == "inner_read_failed" || phase == "inner_missing") && reads == 3 || (phase == "egress_read_failed" || phase == "egress_missing") && reads == 4 {
					if strings.HasSuffix(phase, "read_failed") {
						return nil, errors.New("PRIVATE_MODELTRACE_DATABASE_ERROR")
					}
					return nil, nil
				}
				if phase == "inner_reload" && reads == 3 || phase == "egress_reload" && reads == 4 {
					account.Credentials["api_key"] = "private-after-build-key"
				}
				if phase == "final_read_failed" && emissions == 3 {
					return nil, errors.New("PRIVATE_MODELTRACE_DATABASE_ERROR")
				}
				return account, nil
			}
			upstream := &queuedHTTPUpstream{}
			for i := range 3 {
				resp := newJSONResponse(http.StatusOK, stream)
				if phase == "body_close" && i == 0 {
					resp.Body = &codexProbeCloseBody{ReadCloser: resp.Body, onClose: func() { account.Credentials["api_key"] = "private-inflight-key" }}
				}
				upstream.responses = append(upstream.responses, resp)
			}
			svc := &AccountTestService{accountRepo: accounts, httpUpstream: upstream, cfg: &config.Config{}}
			c, recorder := newTestContext()
			c.Writer = &modelTraceChangeWriter{ResponseWriter: c.Writer, afterSample: func() {
				emissions++
				if phase == "last_sample" && emissions == 3 {
					account.Credentials["base_url"] = "https://changed.invalid"
				}
			}}
			require.NoError(t, svc.TestModelTraceAccountConnection(c, account.ID, "public-model", ""))
			result, _ := modelTraceBudgetResult(t, recorder.Body.String())
			require.Nil(t, result.Analysis)
			require.Equal(t, "insufficient", result.Status)
			require.Equal(t, "unknown", result.Assessment.Identity)
			require.False(t, result.Assessment.Dispatchable)
			switch phase {
			case "inner_reload", "egress_reload", "inner_read_failed", "inner_missing", "egress_read_failed", "egress_missing":
				require.Empty(t, upstream.requests)
				require.Len(t, result.Samples, 1)
			case "body_close":
				require.Len(t, upstream.requests, 1)
				require.False(t, result.Samples[0].Accepted)
			case "last_sample", "final_read_failed":
				require.Len(t, upstream.requests, 3)
			}
			require.NotContains(t, recorder.Body.String(), "PRIVATE_MODELTRACE_DATABASE_ERROR")
			require.NotContains(t, recorder.Body.String(), "private-inflight-key")
		})
	}
}

func TestModelTraceAssessmentNeverCertifiesIdentity(t *testing.T) {
	for _, name := range []string{"matching", "different", "absent", "partial", "budget", "environment", "disagreement", "no_samples", "historical"} {
		t.Run(name, func(t *testing.T) {
			round := &modelTraceRound{mappedModel: "gpt-6-astra", environment: modelTraceEnvironment{SystemPrompt: "none"}}
			result := &ModelTraceResult{Status: "complete", Bank: modeltrace.Metadata{Algorithm: modeltrace.Algorithm, Models: []string{"gpt-6-astra"}}, Analysis: &modeltrace.Analysis{Algorithm: modeltrace.Algorithm, Decision: "accept", Prediction: "gpt-6-astra", Probability: 1, UsedOutputs: 3}}
			reason := "fingerprint_reference_only"
			switch name {
			case "historical":
				result.Analysis.Algorithm = "modeltrace-ordered-block-nuisance-hellinger-v1"
				reason = "algorithm_unreviewed"
			case "different":
				result.Analysis.Prediction = "other-model"
			case "absent":
				round.mappedModel = "gpt-6.2-astra"
				reason = "model_not_in_bank"
			case "partial":
				result.Analysis.UsedOutputs = 2
				reason = "samples_incomplete"
			case "budget":
				result.BudgetDeferral = &MonitoringProbeBudgetDenial{}
				reason = "budget_deferred"
			case "environment":
				round.environment.SystemPrompt = "required_claude_code"
				reason = "environment_modified"
			case "disagreement":
				result.Disagreement = true
				reason = "sample_disagreement"
			case "no_samples":
				result.Analysis = nil
				reason = "no_valid_samples"
			}
			assessModelTraceResult(result, round)
			require.Equal(t, reason, result.Assessment.Reason)
			require.Equal(t, "unconfirmed", result.Assessment.State)
			require.Equal(t, "unknown", result.Assessment.Identity)
			require.False(t, result.Assessment.Dispatchable)
			switch name {
			case "matching":
				require.Equal(t, "matching", result.Assessment.CandidateAlignment)
			case "different":
				require.Equal(t, "different", result.Assessment.CandidateAlignment)
			default:
				require.Equal(t, "not_comparable", result.Assessment.CandidateAlignment)
			}
		})
	}
}

func TestModelTraceV6RejectDoesNotBecomeModelMismatch(t *testing.T) {
	for _, reason := range []string{"outside_library_or_incompatible", "insufficient_margin_over_rival", "below_absolute_probability_floor"} {
		t.Run(reason, func(t *testing.T) {
			result := &ModelTraceResult{Status: "complete", Bank: modeltrace.Metadata{Algorithm: modeltrace.Algorithm, Models: []string{"gpt-6-astra"}}, Analysis: &modeltrace.Analysis{Algorithm: modeltrace.Algorithm, Decision: "reject", RejectReason: reason, TopCandidate: "other-model", UsedOutputs: 3}}
			assessModelTraceResult(result, &modelTraceRound{mappedModel: "gpt-6-astra", environment: modelTraceEnvironment{SystemPrompt: "none"}})
			require.Equal(t, reason, result.Assessment.Reason)
			require.Equal(t, "not_comparable", result.Assessment.CandidateAlignment)
			require.Equal(t, "unknown", result.Assessment.Identity)
			require.False(t, result.Assessment.Dispatchable)
			require.Empty(t, result.Analysis.Prediction)
		})
	}
}
