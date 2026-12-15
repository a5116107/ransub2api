//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func toolProbeWire(round int, usage string) string {
	if round == 1 {
		return "data: {\"type\":\"response.function_call_arguments.done\",\"item_id\":\"fc_1\",\"arguments\":\"{\\\"a\\\":7,\\\"b\\\":11}\"}\n\n" +
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[{\"type\":\"function_call\",\"id\":\"fc_1\",\"call_id\":\"call_1\",\"name\":\"add_numbers\",\"arguments\":\"{\\\"a\\\":7,\\\"b\\\":11}\"}]" + usage + "}}\n\n"
	}
	return "data: {\"type\":\"response.output_text.delta\",\"delta\":\"18\"}\n\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_2\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"18\"}]}]" + usage + "}}\n\n"
}

const toolProbeUsage = `,"usage":{"input_tokens":10,"output_tokens":2,"input_tokens_details":{"cached_tokens":4}}`

func TestToolCallProbeRoundtripAndBudget(t *testing.T) {
	first, second := toolProbeWire(1, toolProbeUsage), toolProbeWire(2, toolProbeUsage)
	argDeltas := `data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{\"b\":11,"}` + "\n\n" +
		`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"\"a\":7}"}` + "\n\n"
	textDeltas := `data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"1"}` + "\n\n" +
		`data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"8"}` + "\n\n" +
		`data: {"type":"response.output_text.done","item_id":"msg_1","output_index":0,"content_index":0,"text":"18"}` + "\n\n"
	_, terminal, _ := strings.Cut(second, "\n\n")
	splitAnswer := textDeltas + strings.Replace(terminal, `"type":"message"`, `"type":"message","id":"msg_1"`, 1)
	frame := func(event string) string { return "data: " + event + "\n\n" }
	reasoning := `{"type":"reasoning","id":"rs_1","encrypted_content":"fixture-secret","summary":[]}`
	reasoningAdded := frame(`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[]}}`)
	reasoningDone := frame(`{"type":"response.output_item.done","output_index":0,"item":` + reasoning + `}`)
	call := `{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add_numbers","arguments":"{\"a\":7,\"b\":11}","status":"completed"}`
	callAdded := frame(`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"add_numbers","arguments":"","status":"in_progress"}}`)
	argsDone := frame(`{"type":"response.function_call_arguments.done","output_index":1,"item_id":"fc_1","name":"add_numbers","arguments":"{\"a\":7,\"b\":11}"}`)
	callDone := frame(`{"type":"response.output_item.done","output_index":1,"item":` + call + `}`)
	fullCall := reasoningAdded + reasoningDone + callAdded + strings.ReplaceAll(argDeltas, `"output_index":0`, `"output_index":1`) + argsDone + callDone +
		frame(`{"type":"response.completed","response":{"status":"completed","output":[`+reasoning+`,`+call+`]`+toolProbeUsage+`}}`)
	part := `{"type":"output_text","text":"18"}`
	message := `{"type":"message","id":"msg_1","role":"assistant","content":[` + part + `],"status":"completed"}`
	messageAdded := frame(`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","content":[],"status":"in_progress"}}`)
	partAdded := frame(`{"type":"response.content_part.added","output_index":0,"item_id":"msg_1","content_index":0,"part":{"type":"output_text","text":""}}`)
	partDone := frame(`{"type":"response.content_part.done","output_index":0,"item_id":"msg_1","content_index":0,"part":` + part + `}`)
	messageDone := frame(`{"type":"response.output_item.done","output_index":0,"item":` + message + `}`)
	fullAnswer := messageAdded + partAdded + textDeltas + partDone + messageDone +
		frame(`{"type":"response.completed","response":{"status":"completed","output":[`+message+`]`+toolProbeUsage+`}}`) + "data: [DONE]\n\n"
	for _, tc := range []struct {
		name, first, second, wantStatus, reason string
		budget, calls                           int
	}{
		{"complete", first, second, "pass", "completed", 1024, 2},
		{"split_deltas", argDeltas + first, splitAnswer, "pass", "completed", 1024, 2},
		{"complete_lifecycle", fullCall, fullAnswer, "pass", "completed", 1024, 2},
		{"reasoning_at_call_index", strings.Replace(fullCall, `"output_index":0`, `"output_index":1`, 1), second, "fail", "invalid_tool_call", 1024, 1},
		{"unrelated_reasoning", strings.Replace(fullCall, `"rs_1"`, `"rs_2"`, 1), second, "fail", "invalid_tool_call", 1024, 1},
		{"reused_output_id", strings.ReplaceAll(fullCall, `"rs_1"`, `"fc_1"`), second, "fail", "invalid_tool_call", 1024, 1},
		{"duplicate_reasoning_done", strings.Replace(fullCall, reasoningDone, reasoningDone+reasoningDone, 1), second, "fail", "invalid_tool_call", 1024, 1},
		{"wrong_added_call_id", strings.Replace(fullCall, `"call_1"`, `"call_2"`, 1), second, "fail", "invalid_tool_call", 1024, 1},
		{"duplicate_arguments_done", strings.Replace(fullCall, argsDone, argsDone+argsDone, 1), second, "fail", "invalid_tool_call", 1024, 1},
		{"late_argument_delta", strings.Replace(fullCall, argsDone, argsDone+frame(`{"type":"response.function_call_arguments.delta","output_index":1,"item_id":"fc_1","delta":" "}`), 1), second, "fail", "invalid_tool_call", 1024, 1},
		{"late_text_delta", first, strings.Replace(fullAnswer, messageDone, messageDone+frame(`{"type":"response.output_text.delta","delta":" "}`), 1), "fail", "invalid_tool_result", 1024, 2},
		{"duplicate_part_done", first, strings.Replace(fullAnswer, partDone, partDone+partDone, 1), "fail", "invalid_tool_result", 1024, 2},
		{"duplicate_message_done", first, strings.Replace(fullAnswer, messageDone, messageDone+messageDone, 1), "fail", "invalid_tool_result", 1024, 2},
		{"conflicting_part_done", first, strings.Replace(fullAnswer, partDone, strings.Replace(partDone, `"18"`, `"19"`, 1), 1), "fail", "invalid_tool_result", 1024, 2},
		{"conflicting_argument_delta", strings.Replace(argDeltas, `\"a\":7`, `\"a\":8`, 1) + first, second, "fail", "invalid_tool_call", 1024, 1},
		{"mixed_argument_items", strings.Replace(argDeltas, "fc_1", "fc_2", 1) + first, second, "fail", "invalid_tool_call", 1024, 1},
		{"wrong_argument_index", strings.ReplaceAll(argDeltas, `"output_index":0`, `"output_index":1`) + first, second, "fail", "invalid_tool_call", 1024, 1},
		{"object_not_argument_string", strings.Replace(first, `"arguments":"{\"a\":7,\"b\":11}"`, `"arguments":{"a":7,"b":11}`, 1), second, "fail", "invalid_tool_call", 1024, 1},
		{"unexpected_first_text", "data: {\"type\":\"response.output_text.delta\",\"delta\":\"18\"}\n\n" + first, second, "fail", "invalid_tool_call", 1024, 1},
		{"split_messages", first, strings.Replace(second, `"text":"18"`, `"text":"1"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"8"`, 1), "fail", "invalid_tool_result", 1024, 2},
		{"conflicting_text_done", first, strings.Replace(splitAnswer, `"text":"18"`, `"text":"19"`, 1), "fail", "invalid_tool_result", 1024, 2},
		{"mixed_answer_items", first, strings.Replace(splitAnswer, "msg_1", "msg_2", 1), "fail", "invalid_tool_result", 1024, 2},
		{"wrong_content_index", first, strings.ReplaceAll(splitAnswer, `"content_index":0`, `"content_index":1`), "fail", "invalid_tool_result", 1024, 2},
		{"numeric_answer", first, strings.Replace(second, `"text":"18"`, `"text":18`, 1), "fail", "invalid_tool_result", 1024, 2},
		{"tool_delta_in_answer", first, argDeltas + second, "fail", "invalid_tool_result", 1024, 2},
		{"duplicate_call_id", strings.Replace(first, `"call_id":"call_1"`, `"call_id":"call_1","call_id":"other"`, 1), second, "fail", "invalid_tool_call", 1024, 1},
		{"duplicate_usage", strings.Replace(first, `"input_tokens":10`, `"input_tokens":10,"input_tokens":20`, 1), second, "deferred", "usage_unavailable", 1024, 1},
		{"conflicting_total", toolProbeWire(1, `,"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":13}`), second, "deferred", "usage_unavailable", 1024, 1},
		{"conflicting_cache", first, strings.Replace(second, `"cached_tokens":4`, `"cached_tokens":11`, 1), "inconclusive", "usage_unavailable", 1024, 2},
		{"budget_reached", toolProbeWire(1, toolProbeUsage), "", "deferred", "token_budget_reached", 12, 1},
		{"inflight_overage", toolProbeWire(1, toolProbeUsage), "", "deferred", "token_budget_reached", 1, 1},
		{"missing_usage", toolProbeWire(1, ""), "", "deferred", "usage_unavailable", 1024, 1},
		{"partial_usage", toolProbeWire(1, `,"usage":{"input_tokens":10}`), "", "deferred", "usage_unavailable", 1024, 1},
		{"invalid_usage", toolProbeWire(1, `,"usage":{"input_tokens":-1,"output_tokens":2}`), "", "deferred", "usage_unavailable", 1024, 1},
		{"missing_terminal", "data: {\"type\":\"response.function_call_arguments.done\",\"arguments\":\"{}\"}\n\n", "", "inconclusive", "incomplete_response", 1024, 1},
		{"wrong_arguments", strings.ReplaceAll(toolProbeWire(1, toolProbeUsage), `\"a\":7`, `\"a\":8`), "", "fail", "invalid_tool_call", 1024, 1},
		{"duplicate_terminal", toolProbeWire(1, toolProbeUsage) + toolProbeWire(1, toolProbeUsage), "", "inconclusive", "invalid_stream", 1024, 1},
		{"text_is_not_tool", toolProbeWire(2, toolProbeUsage), "", "fail", "invalid_tool_call", 1024, 1},
		{"wrong_final", toolProbeWire(1, toolProbeUsage), strings.ReplaceAll(toolProbeWire(2, toolProbeUsage), "18", "19"), "fail", "invalid_tool_result", 1024, 2},
		{"second_missing_usage", toolProbeWire(1, toolProbeUsage), toolProbeWire(2, ""), "inconclusive", "usage_unavailable", 1024, 2},
		{"error_after_complete", toolProbeWire(1, toolProbeUsage) + "data: {\"type\":\"error\",\"message\":\"fixture-secret\"}\n\n", "", "inconclusive", "invalid_stream", 1024, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bodies [][]byte
			var sessions []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				bodies = append(bodies, body)
				sessions = append(sessions, r.Header.Get("Session-Id"))
				require.Equal(t, "/v1/responses", r.URL.Path)
				require.Equal(t, "Bearer fixture-key", r.Header.Get("Authorization"))
				require.Equal(t, "mapped-model", gjson.GetBytes(body, "model").String())
				require.Equal(t, int64(512), gjson.GetBytes(body, "max_output_tokens").Int())
				w.Header().Set("Content-Type", "text/event-stream")
				if len(bodies) == 1 {
					_, _ = io.WriteString(w, tc.first)
				} else {
					_, _ = io.WriteString(w, tc.second)
				}
			}))
			defer server.Close()
			account := &Account{ID: 91, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
				Credentials: map[string]any{"base_url": server.URL, "api_key": "fixture-key", "model_mapping": map[string]any{"public-model": "mapped-model"}}, Extra: map[string]any{"api_protocol": "responses"}}
			upstream := &codexModelsHTTPUpstreamStub{do: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				require.True(t, HTTPUpstreamRedirectsDisabled(req.Context()))
				return server.Client().Do(req)
			}}
			svc := pelicanClaudeTestService(account, upstream)
			svc.cfg = rawChatCompletionsTestConfig()
			result, err := svc.RunPelicanBackground(t.Context(), account.ID, "public-model", &PelicanTestConfig{QuestionKind: ToolCallQuestionKind, ReasoningEffort: "low", ParallelCount: 1, ToolCallTokenBudget: tc.budget})
			require.NoError(t, err)
			require.NotNil(t, result)
			probe := result.PelicanConfig.ToolCallResult
			require.NotNil(t, probe)
			if tc.name == "partial_usage" {
				require.EqualValues(t, 10, probe.ObservedTokens, "retain reported components without estimating missing usage")
			}
			require.Equal(t, tc.wantStatus, probe.Status)
			require.Equal(t, tc.reason, probe.Reason)
			require.Equal(t, tc.calls, len(bodies))
			require.Equal(t, tc.calls, len(probe.Rounds))
			require.NotEmpty(t, sessions[0])
			if tc.calls == 2 {
				require.Equal(t, sessions[0], sessions[1])
				require.Equal(t, gjson.GetBytes(bodies[0], "prompt_cache_key").String(), gjson.GetBytes(bodies[1], "prompt_cache_key").String())
				input := gjson.GetBytes(bodies[1], "input").Array()
				require.GreaterOrEqual(t, len(input), 3)
				if tc.first == fullCall {
					require.Len(t, input, 4)
					require.JSONEq(t, reasoning, input[1].Raw)
				}
				request, reply := input[len(input)-2], input[len(input)-1]
				require.Equal(t, "function_call", request.Get("type").Str)
				require.Equal(t, "call_1", request.Get("call_id").Str)
				require.Equal(t, "function_call_output", reply.Get("type").Str)
				require.Equal(t, request.Get("call_id").Str, reply.Get("call_id").Str)
				require.Equal(t, `{"sum":18}`, reply.Get("output").Str)
			}
			require.Equal(t, "inconclusive", result.PelicanConfig.AvailabilityResult.Status, "tool result must not grant text admission")
			raw, err := json.Marshal(probe)
			require.NoError(t, err)
			for _, secret := range []string{"fixture-key", server.URL, "call_1", "fixture-secret"} {
				require.NotContains(t, string(raw), secret)
			}
			if tc.wantStatus == "pass" {
				require.Equal(t, "success", result.Status)
				require.True(t, probe.ArgumentsVerified)
				require.True(t, probe.ResultVerified)
				require.EqualValues(t, 24, probe.ObservedTokens)
			} else {
				require.NotEqual(t, "success", result.Status)
			}
		})
	}
}

func TestToolCallPlanValidation(t *testing.T) {
	valid := func() *ScheduledTestPlan {
		return &ScheduledTestPlan{ModelID: "public-model", CronExpression: "*/30 * * * *", MaxResults: 20, PelicanConfig: &PelicanTestConfig{QuestionKind: ToolCallQuestionKind, ReasoningEffort: "low", ParallelCount: 1, ToolCallTokenBudget: 1024}}
	}
	plan := valid()
	plan.PelicanConfig.ToolCallResult = &ToolCallProbeResult{Status: "pass"}
	_, err := nextPlanRun(plan, time.Now())
	require.NoError(t, err)
	require.Nil(t, plan.PelicanConfig.ToolCallResult)
	for _, mutate := range []func(*ScheduledTestPlan){
		func(p *ScheduledTestPlan) { p.AutoRecover = true },
		func(p *ScheduledTestPlan) { p.PelicanConfig.Availability = &AvailabilityPolicy{ValidForSeconds: 120} },
		func(p *ScheduledTestPlan) { p.PelicanConfig.Quality = &QualityPolicy{Action: QualityActionObserveOnly} },
		func(p *ScheduledTestPlan) { p.PelicanConfig.ParallelCount = 2 },
		func(p *ScheduledTestPlan) { p.PelicanConfig.ModelIDs = []string{"a", "b"} },
		func(p *ScheduledTestPlan) { p.PelicanConfig.ToolCallTokenBudget = -1 },
		func(p *ScheduledTestPlan) { p.PelicanConfig.ToolCallTokenBudget = 1000001 },
		func(p *ScheduledTestPlan) { p.PelicanConfig.TestChannel = "bps" },
	} {
		p := valid()
		mutate(p)
		_, err := nextPlanRun(p, time.Now())
		require.Error(t, err)
	}
}

func TestToolCallEvidenceLifetimeValidation(t *testing.T) {
	for _, seconds := range []int{0, 60, 604800, -1, 1, 59, 604801} {
		t.Run(strconv.Itoa(seconds), func(t *testing.T) {
			var cfg PelicanTestConfig
			require.NoError(t, json.Unmarshal(fmt.Appendf(nil, `{"question_kind":"tool_call","parallel_count":1,"tool_call_evidence_valid_for_seconds":%d}`, seconds), &cfg))
			p := &ScheduledTestPlan{ModelID: "fixture-model", CronExpression: "*/30 * * * *", MaxResults: 20, PelicanConfig: &cfg}
			_, err := nextPlanRun(p, time.Now())
			if seconds != 0 && (seconds < 60 || seconds > 604800) {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			raw, err := json.Marshal(p.PelicanConfig)
			require.NoError(t, err)
			require.Equal(t, int64(seconds), gjson.GetBytes(raw, "tool_call_evidence_valid_for_seconds").Int())
			if seconds != 0 {
				cfg.QuestionKind, cfg.Prompt, cfg.ToolCallTokenBudget = "candy", "fixture question", 0
				_, err = nextPlanRun(p, time.Now())
				require.Error(t, err, "a non-tool rule must reject a residual tool lifetime")
			}
		})
	}
}

func TestToolCallEvidenceLifetimeFrozenWindow(t *testing.T) {
	finished := time.Date(2026, 11, 29, 1, 0, 0, 123000000, time.UTC)
	version := finished.Add(-time.Hour)
	for _, seconds := range []int{0, 60, 604800} {
		t.Run(strconv.Itoa(seconds), func(t *testing.T) {
			var cfg PelicanTestConfig
			require.NoError(t, json.Unmarshal(fmt.Appendf(nil, `{"question_kind":"tool_call","model_id":"fixture-model","parallel_count":1,"tool_call_evidence_valid_for_seconds":%d,"tool_call_result":{"version":1,"status":"pass","reason":"completed","model":"wire-model","protocol":"responses_http","valid_for_seconds":%d,"scope":{"version":1,"template":"add_numbers_v1","model":"wire-model","protocol":"responses_http","reasoning_effort":"low","stream":true,"max_output_tokens":512},"token_budget":1024,"observed_tokens":24,"arguments_verified":true,"result_verified":true,"rounds":[]}}`, seconds, seconds), &cfg))
			cfg.ToolCallResult.route = &QualityRouteEvidence{Version: 1, AccountID: 91, Fingerprint: strings.Repeat("a", 64)}
			result := &ScheduledTestResult{PelicanConfig: &cfg, StartedAt: finished.Add(-time.Second), FinishedAt: finished}
			plan := &ScheduledTestPlan{AccountID: 91, ModelID: "fixture-model", UpdatedAt: version, PelicanConfig: &cfg}
			recordToolCallRoute(plan, result)
			require.NotNil(t, result.QualityRouteEvidence)
			require.Equal(t, 1, result.QualityRouteEvidence.Version, "persisting a legacy sample must not promote its proof version")
			require.True(t, result.QualityRouteEvidence.MatchesResult(result))
			if seconds == 0 {
				legacyProbe := `{"scope":{"version":1,"template":"add_numbers_v1","model":"wire-model","protocol":"responses_http","reasoning_effort":"low","stream":true,"max_output_tokens":512},"rule_version":"2026-11-29T00:00:00.123Z","version":1,"status":"pass","reason":"completed","protocol":"responses_http","model":"wire-model","token_budget":1024,"observed_tokens":24,"arguments_verified":true,"result_verified":true,"rounds":[]}`
				require.Equal(t, qualityMeasurementHash([]any{"tool-call-route-v1", "fixture-model", json.RawMessage(legacyProbe), result.StartedAt.UTC(), finished}), toolCallMeasurementHash(result), "unset lifetime must preserve the pre-lifetime private binding")
			}
			for _, delta := range []time.Duration{0, time.Duration(seconds)*time.Second - time.Nanosecond, time.Duration(seconds) * time.Second, time.Duration(seconds)*time.Second + time.Second} {
				if delta < 0 {
					continue
				}
				at := finished.Add(delta)
				v := AssessToolCallProbeValidity(result, version, true, at, &QualityMeasurementRouteValidity{Status: "matching", Reason: "route_matches"})
				require.Equal(t, "matching", v.Status)
				raw, err := json.Marshal(v)
				require.NoError(t, err)
				fresh := gjson.GetBytes(raw, "freshness")
				if seconds == 0 {
					require.False(t, fresh.Exists(), "no implicit default lifetime")
					continue
				}
				want := "within_window"
				if delta >= time.Duration(seconds)*time.Second {
					want = "expired"
				}
				require.Equal(t, want, fresh.Get("status").String())
				require.Equal(t, int64(seconds), fresh.Get("valid_for_seconds").Int())
				require.Equal(t, finished.Format(time.RFC3339Nano), fresh.Get("observed_at").String())
				require.Equal(t, finished.Add(time.Duration(seconds)*time.Second).Format(time.RFC3339Nano), fresh.Get("expires_at").String(), "reading never extends the frozen window")
			}
			for _, state := range []string{"paused", "rule_changed", "route_changed", "future_sample"} {
				route := &QualityMeasurementRouteValidity{Status: "matching", Reason: "route_matches"}
				current, enabled, at := version, true, finished
				switch state {
				case "paused":
					enabled = false
				case "rule_changed":
					current = version.Add(time.Second)
				case "route_changed":
					route.Status, route.Reason = "changed", "route_changed"
				case "future_sample":
					at = finished.Add(-time.Nanosecond)
				}
				v := AssessToolCallProbeValidity(result, current, enabled, at, route)
				raw, err := json.Marshal(v)
				require.NoError(t, err)
				require.False(t, gjson.GetBytes(raw, "freshness").Exists(), state)
			}
			if seconds > 0 {
				raw, err := json.Marshal(result)
				require.NoError(t, err)
				var tampered ScheduledTestResult
				require.NoError(t, json.Unmarshal(bytes.ReplaceAll(raw, []byte(fmt.Sprintf(`"valid_for_seconds":%d`, seconds)), []byte(fmt.Sprintf(`"valid_for_seconds":%d`, seconds+60))), &tampered))
				require.False(t, result.QualityRouteEvidence.MatchesResult(&tampered), "editing public lifetime cannot renew a sample")
			}
		})
	}
}

func TestToolCallProbeUnsupportedAndCanceledNeverSend(t *testing.T) {
	for _, platform := range []string{PlatformAnthropic, PlatformGemini, PlatformOpenAI} {
		t.Run(platform, func(t *testing.T) {
			account := &Account{ID: 91, Platform: platform, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "fixture-key"}}
			calls := 0
			upstream := &codexModelsHTTPUpstreamStub{do: func(*http.Request, string, int64, int) (*http.Response, error) { calls++; return nil, context.Canceled }}
			svc := pelicanClaudeTestService(account, upstream)
			result, err := svc.RunPelicanBackground(t.Context(), account.ID, "target", &PelicanTestConfig{QuestionKind: ToolCallQuestionKind, ReasoningEffort: "low", ParallelCount: 1, ToolCallTokenBudget: 1024})
			require.NoError(t, err)
			require.Zero(t, calls)
			require.Equal(t, "deferred", result.PelicanConfig.ToolCallResult.Status)
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	account := &Account{ID: 91, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": "https://example.com", "api_key": "fixture-key"}, Extra: map[string]any{"api_protocol": "responses"}}
	calls := 0
	upstream := &codexModelsHTTPUpstreamStub{do: func(*http.Request, string, int64, int) (*http.Response, error) { calls++; return nil, context.Canceled }}
	result, err := pelicanClaudeTestService(account, upstream).RunPelicanBackground(ctx, account.ID, "target", &PelicanTestConfig{QuestionKind: ToolCallQuestionKind, ParallelCount: 1})
	require.NoError(t, err)
	require.Zero(t, calls)
	require.Equal(t, "canceled", result.PelicanConfig.ToolCallResult.Reason)
	require.Equal(t, "inconclusive", result.PelicanConfig.ToolCallResult.Status)
}

func TestToolCallSchedulePersistsEvidenceWithoutQualityActions(t *testing.T) {
	plans, results := &pelicanPlanRepo{}, &pelicanResults{}
	runner := &ScheduledTestRunnerService{planRepo: plans, scheduledSvc: NewScheduledTestService(plans, results)}
	runner.judgeQuality = func(context.Context, int64, *PelicanTestConfig, string) *QualityJudgment {
		t.Fatal("tool monitoring must not invoke an intelligence judge")
		return nil
	}
	calls := 0
	runner.runPelican = func(_ context.Context, _ int64, model string, cfg *PelicanTestConfig) (*ScheduledTestResult, error) {
		calls++
		snapshot := *cfg
		snapshot.ModelID = model
		snapshot.ToolCallResult = &ToolCallProbeResult{Version: 1, Status: "deferred", Reason: "token_budget_reached", ObservedTokens: 12}
		return &ScheduledTestResult{Status: "failed", ErrorMessage: "token_budget_reached", PelicanConfig: &snapshot}, nil
	}
	plan := &ScheduledTestPlan{ID: 1, AccountID: 91, ModelID: "target", Enabled: true, MaxResults: 20, CronExpression: "*/30 * * * *", PelicanConfig: &PelicanTestConfig{QuestionKind: ToolCallQuestionKind, ReasoningEffort: "low", ParallelCount: 1, ToolCallTokenBudget: 12}}
	require.True(t, runner.runOnePlan(t.Context(), plan))
	require.True(t, plans.finished)
	require.Equal(t, 1, calls, "budget deferral must not enter answer retries")
	require.Len(t, results.results, 1)
	saved := results.results[0]
	require.Nil(t, saved.QualityJudgment)
	require.Empty(t, saved.QualityAction)
	require.Equal(t, "target", saved.PelicanConfig.ModelID)
	require.Equal(t, "deferred", saved.PelicanConfig.ToolCallResult.Status)
	require.Nil(t, plan.PelicanConfig.ToolCallResult, "result evidence must not mutate the plan")
}

func TestToolCallStreamBoundaries(t *testing.T) {
	for _, wire := range []string{
		toolProbeWire(1, toolProbeUsage) + "data: {}",
		toolProbeWire(1, toolProbeUsage) + "data: [DONE]\n\ndata: {}\n\n",
		strings.Repeat(": heartbeat\n\n", 180000),
		"data: " + strings.Repeat("a", 1<<20) + "\n\n",
	} {
		_, reason := readToolCallStream(strings.NewReader(wire))
		require.NotEmpty(t, reason, "truncation, trailing data and size limits must not produce a pass")
	}
}

func TestToolCallProbeStopsAfterRouteChange(t *testing.T) {
	account := &Account{ID: 91, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive,
		Credentials: map[string]any{"base_url": "https://example.com", "api_key": "fixture-key"}, Extra: map[string]any{"api_protocol": "responses"}}
	calls := 0
	upstream := &codexModelsHTTPUpstreamStub{do: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
		calls++
		account.Credentials["api_key"] = "rotated-fixture-key"
		return &http.Response{StatusCode: http.StatusOK, Request: req, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(toolProbeWire(1, toolProbeUsage)))}, nil
	}}
	svc := pelicanClaudeTestService(account, upstream)
	result, err := svc.RunPelicanBackground(t.Context(), account.ID, "target", &PelicanTestConfig{QuestionKind: ToolCallQuestionKind, ParallelCount: 1})
	require.NoError(t, err)
	require.Equal(t, 1, calls)
	require.Equal(t, "route_changed", result.PelicanConfig.ToolCallResult.Reason)
	require.Equal(t, "deferred", result.PelicanConfig.ToolCallResult.Status)
	require.True(t, result.PelicanConfig.ToolCallResult.ArgumentsVerified)
	require.False(t, result.PelicanConfig.ToolCallResult.ResultVerified)
}

func TestToolCallMonitorAvailableInSupplyWorkspace(t *testing.T) {
	plan := &ScheduledTestPlan{
		ModelID: "public-model", CronExpression: "*/30 * * * *", MaxResults: 20,
		PelicanConfig: &PelicanTestConfig{QuestionKind: "tool_call", ReasoningEffort: "low", ParallelCount: 1},
	}
	_, err := nextPlanRun(plan, time.Now())
	require.NoError(t, err, "the supply development workspace must retain the existing stable tool monitor")
	require.False(t, plan.Enabled, "adding a supported kind does not activate detection")
	require.False(t, plan.AutoRecover)
	require.Nil(t, plan.PelicanConfig.Quality)
	require.Nil(t, plan.PelicanConfig.Availability)
}

func TestToolCallProbeMonitoringBudgetAndQueue(t *testing.T) {
	for _, scenario := range []string{"complete", "before_first", "before_second", "settlement_failure"} {
		t.Run(scenario, func(t *testing.T) {
			repo := &monitoringBudgetRepoStub{acquire: func(_ MonitoringProbeBudgetRequest, n int) (string, error) {
				if scenario == "before_first" || (scenario == "before_second" && n == 2) {
					return "", &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Minute)}
				}
				return "fixture-lease", nil
			}}
			if scenario == "settlement_failure" {
				repo.releaseErr = errors.New("private persistence details")
			}
			calls := 0
			upstream := &codexModelsHTTPUpstreamStub{do: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Request: req,
					Body: io.NopCloser(strings.NewReader(toolProbeWire(calls, toolProbeUsage)))}, nil
			}}
			account := &Account{ID: 91, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive,
				Credentials: map[string]any{"base_url": "https://example.com", "api_key": "fixture-key"}, Extra: map[string]any{"api_protocol": "responses"}}
			svc := pelicanClaudeTestService(account, monitoringBudgetHTTP{base: upstream})
			svc.cfg = rawChatCompletionsTestConfig()
			svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
			result, err := svc.RunPelicanBackground(t.Context(), account.ID, "target", &PelicanTestConfig{QuestionKind: ToolCallQuestionKind, ParallelCount: 1})
			require.NoError(t, err)
			require.Nil(t, result.QualityJudgment)
			require.Equal(t, calls > 0, result.monitoringBudgetAdmitted, "queue fairness retains actual physical admission")
			require.Equal(t, calls, repo.released)
			for _, usage := range repo.usages {
				require.Equal(t, MonitoringProbeTokenUsage{Tokens: 12, Reported: true}, usage, "each physical round settles actual usage once")
			}
			if scenario == "complete" {
				require.Equal(t, "pass", result.PelicanConfig.ToolCallResult.Status)
				require.Equal(t, 2, calls)
				require.Nil(t, result.BudgetDeferral)
				return
			}
			wantCalls := 1
			if scenario == "before_first" {
				wantCalls = 0
			}
			require.Equal(t, wantCalls, calls, "no retry or follow-up after a local deferral")
			require.Equal(t, "deferred", result.PelicanConfig.ToolCallResult.Status)
			require.Equal(t, "monitoring_budget_deferred", result.PelicanConfig.ToolCallResult.Reason)
			require.NotNil(t, result.BudgetDeferral)
			stopCtx, _ := withMonitoringProbeDispatchStop(t.Context())
			stopMonitoringProbeDispatch(stopCtx, monitoringProbeResultDeferral(result))
			require.True(t, monitoringProbeDispatchStopped(stopCtx))
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "private persistence details")
		})
	}
}

func TestToolCallPhysicalScopeAndPrivateBinding(t *testing.T) {
	for _, scenario := range []string{"native", "mapped", "synthetic", "rewrite_body", "extra_identity", "redirect_chain", "same_group", "rewrite_group", "remove_group", "mutate_group_in_place", "mutate_target_in_place", "mutate_method_in_place", "mutate_host_in_place"} {
		t.Run(scenario, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if strings.Contains(scenario, "group") {
					require.Equal(t, "2", r.Header.Get(APIKeyGroupHeader))
				}
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, toolProbeWire(calls, toolProbeUsage))
			}))
			t.Cleanup(server.Close)
			upstream := &codexModelsHTTPUpstreamStub{do: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
				if scenario == "synthetic" {
					calls++
					return &http.Response{StatusCode: 200, Request: req, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(toolProbeWire(calls, toolProbeUsage)))}, nil
				}
				req, trace := requesttiming.StartTransport(req)
				response, err := server.Client().Do(req)
				trace.Response(response, err)
				if response != nil && scenario == "rewrite_body" {
					response.Request = response.Request.Clone(req.Context())
					response.Request.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(`{"model":"other-model"}`)), nil }
				}
				if response != nil && scenario == "redirect_chain" {
					response.Request = response.Request.Clone(req.Context())
					response.Request.Response = &http.Response{StatusCode: 307}
				}
				if response != nil {
					switch scenario {
					case "rewrite_group", "remove_group":
						response.Request = response.Request.Clone(req.Context())
						for name := range response.Request.Header {
							if strings.EqualFold(name, APIKeyGroupHeader) {
								delete(response.Request.Header, name)
							}
						}
						if scenario != "remove_group" {
							response.Request.Header.Set(APIKeyGroupHeader, "3")
						}
					case "mutate_group_in_place":
						for name := range req.Header {
							if strings.EqualFold(name, APIKeyGroupHeader) {
								delete(req.Header, name)
							}
						}
						req.Header.Set(APIKeyGroupHeader, "3")
					case "mutate_target_in_place":
						req.URL.Path = "/other/responses"
					case "mutate_method_in_place":
						req.Method = http.MethodPut
					case "mutate_host_in_place":
						req.Host = "other.example.test"
					}
				}
				return response, err
			}}
			account := &Account{ID: 91, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"base_url": server.URL, "api_key": "fixture-key"}, Extra: map[string]any{"api_protocol": "responses"}}
			if strings.Contains(scenario, "group") {
				account.Credentials[credKeyHeaderOverrideEnabled] = true
				account.Credentials[credKeyHeaderOverrides] = map[string]any{APIKeyGroupHeader: "2"}
			}
			if scenario == "extra_identity" {
				account.Credentials[credKeyHeaderOverrideEnabled] = true
				account.Credentials[credKeyHeaderOverrides] = map[string]any{"OpenAI-Project": "unconfirmed-project"}
			}
			if scenario == "mapped" {
				account.Credentials["model_mapping"] = map[string]any{"fixture-model": "wire-model"}
			}
			cfg := &PelicanTestConfig{QuestionKind: ToolCallQuestionKind, ParallelCount: 1}
			plan := &ScheduledTestPlan{ID: 1, AccountID: 91, ModelID: "fixture-model", UpdatedAt: time.Now().Add(-time.Minute), PelicanConfig: cfg}
			tester := pelicanClaudeTestService(account, upstream)
			tester.cfg = rawChatCompletionsTestConfig()
			result, err := tester.RunPelicanBackground(t.Context(), 91, plan.ModelID, cfg)
			require.NoError(t, err)
			recordQualityMeasurement(plan, result)
			require.Nil(t, result.PelicanConfig.QualityMeasurement)
			if scenario != "native" && scenario != "mapped" && scenario != "same_group" {
				require.Nil(t, result.PelicanConfig.ToolCallResult.Scope, "unproven request/body/identity cannot grant source scope")
				require.Nil(t, result.QualityRouteEvidence)
				return
			}
			require.NotNil(t, result.PelicanConfig.ToolCallResult.Scope, "status=%s reason=%s", result.PelicanConfig.ToolCallResult.Status, result.PelicanConfig.ToolCallResult.Reason)
			if scenario == "mapped" {
				require.Equal(t, "wire-model", result.PelicanConfig.ToolCallResult.Scope.Model)
			}
			require.NotNil(t, result.QualityRouteEvidence)
			require.True(t, result.QualityRouteEvidence.MatchesResult(result))
			copy := *result
			require.Equal(t, QualityRouteEvidenceVersion, result.QualityRouteEvidence.Version)
			copy.StartedAt, copy.FinishedAt = result.StartedAt.UTC(), result.FinishedAt.UTC()
			require.True(t, result.QualityRouteEvidence.MatchesResult(&copy), "database timezone normalization preserves the frozen binding")
			for _, state := range []string{"matching", "paused", "rule_changed", "route_changed", "unknown"} {
				route := &QualityMeasurementRouteValidity{Status: "matching", Reason: "route_matches"}
				version, enabled := plan.UpdatedAt, true
				want := state
				switch state {
				case "paused":
					enabled, want = false, "unknown"
				case "rule_changed":
					version, want = version.Add(time.Second), "changed"
				case "route_changed":
					route.Status, route.Reason, want = "changed", "route_changed", "changed"
				case "unknown":
					route.Status, route.Reason = "unknown", "route_not_observed"
				}
				validity := AssessToolCallProbeValidity(result, version, enabled, time.Now(), route)
				require.Equal(t, want, validity.Status, state)
			}
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			for _, private := range []string{"fixture-key", server.URL, "fingerprint", "measurement_hash"} {
				require.NotContains(t, string(raw), private)
			}
			var decoded ScheduledTestResult
			require.NoError(t, json.Unmarshal(raw, &decoded))
			recordQualityMeasurement(plan, &decoded)
			require.Nil(t, decoded.QualityRouteEvidence, "public JSON cannot provide physical route observation")
			result.PelicanConfig.ToolCallResult.ObservedTokens++
			require.False(t, result.QualityRouteEvidence.MatchesResult(result), "private binding includes the immutable observed sample")
		})
	}
}
