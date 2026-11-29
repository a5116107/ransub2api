package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

const ToolCallQuestionKind = "tool_call"

type toolCallProbeKey struct{}

// ToolCallProbeResult is an independent capability observation, not text
// availability, model authenticity, intelligence or scheduling permission.
// Only allowlisted conclusions and actual usage are retained, never history.
type ToolCallProbeResult struct {
	Scope             *ToolCallProbeScope  `json:"scope,omitempty"`
	RuleVersion       *time.Time           `json:"rule_version,omitempty"`
	ValidForSeconds   int                  `json:"valid_for_seconds,omitempty"`
	Version           int                  `json:"version"`
	Status            string               `json:"status"`
	Reason            string               `json:"reason"`
	Protocol          string               `json:"protocol"`
	Model             string               `json:"model,omitempty"`
	TokenBudget       int                  `json:"token_budget"`
	ObservedTokens    int64                `json:"observed_tokens"`
	ArgumentsVerified bool                 `json:"arguments_verified"`
	ResultVerified    bool                 `json:"result_verified"`
	Rounds            []ToolCallProbeRound `json:"rounds"`
	routes            []*QualityRouteEvidence
	route             *QualityRouteEvidence
}

// This fixed capability scope is deliberately separate from text availability.
// Non-empty tools and tool history remain unsupported by the text scope parser.
type ToolCallProbeScope struct {
	Version         int    `json:"version"`
	Template        string `json:"template"`
	Model           string `json:"model"`
	Protocol        string `json:"protocol"`
	ReasoningEffort string `json:"reasoning_effort"`
	Stream          bool   `json:"stream"`
	MaxOutputTokens int    `json:"max_output_tokens"`
}

type ToolCallProbeValidity struct {
	Version     int                     `json:"version"`
	Status      string                  `json:"status"`
	Reason      string                  `json:"reason"`
	EvaluatedAt time.Time               `json:"evaluated_at"`
	Freshness   *ToolCallProbeFreshness `json:"freshness,omitempty"`
}

// Freshness describes the age of the frozen attempt, including failed attempts.
// It never changes its verdict or grants availability/admission permission.
type ToolCallProbeFreshness struct {
	Status          string    `json:"status"`
	ValidForSeconds int       `json:"valid_for_seconds"`
	ObservedAt      time.Time `json:"observed_at"`
	ExpiresAt       time.Time `json:"expires_at"`
}

func (s *ToolCallProbeScope) valid(model string) bool {
	return s != nil && s.Version == 1 && s.Template == "add_numbers_v1" && s.Model != "" && s.Model == model &&
		s.Protocol == "responses_http" && s.ReasoningEffort == "low" && s.Stream && s.MaxOutputTokens == 512
}

type ToolCallProbeRound struct {
	HTTPStatus   int    `json:"http_status"`
	LatencyMs    int64  `json:"latency_ms"`
	InputTokens  *int64 `json:"input_tokens"`
	OutputTokens *int64 `json:"output_tokens"`
	CachedTokens *int64 `json:"cached_tokens"`
}

func isToolCallPlan(cfg *PelicanTestConfig) bool {
	return cfg != nil && cfg.QuestionKind == ToolCallQuestionKind
}

func validateToolCallPlan(plan *ScheduledTestPlan) error {
	cfg := plan.PelicanConfig
	if !isToolCallPlan(cfg) {
		if cfg.ToolCallTokenBudget != 0 {
			return fmt.Errorf("tool budget requires a tool-call test")
		}
		if cfg.ToolCallEvidenceValidForSeconds != 0 {
			return fmt.Errorf("tool evidence lifetime requires a tool-call test")
		}
		return nil
	}
	if cfg.Quality != nil || cfg.Availability != nil || plan.AutoRecover || cfg.TestChannel == "bps" || cfg.ParallelCount != 1 || len(cfg.ModelIDs) > 1 {
		return fmt.Errorf("tool-call test requires one model, one sample and no quality, availability or auto-recovery actions")
	}
	if cfg.ToolCallTokenBudget == 0 {
		cfg.ToolCallTokenBudget = 1024
	}
	if cfg.ToolCallTokenBudget < 1 || cfg.ToolCallTokenBudget > 1000000 {
		return fmt.Errorf("tool-call token budget must be 1–1000000")
	}
	if cfg.ToolCallEvidenceValidForSeconds != 0 && !validMeasurementEvidenceLifetime(cfg.ToolCallEvidenceValidForSeconds) {
		return fmt.Errorf("tool-call evidence lifetime must be 0 or 60–604800 seconds")
	}
	cfg.Prompt, cfg.ActualPrompt, cfg.ReasoningEffort = "", "", "low"
	return nil
}

func (s *AccountTestService) runToolCallBackground(ctx context.Context, accountID int64, model string, cfg *PelicanTestConfig) (*ScheduledTestResult, error) {
	started := time.Now()
	snapshot := *cfg
	snapshot.ModelID, snapshot.ActualPrompt = model, ""
	probe := &ToolCallProbeResult{Version: 1, Status: "inconclusive", Reason: "not_observed", Protocol: "responses_http", TokenBudget: cfg.ToolCallTokenBudget, Rounds: []ToolCallProbeRound{}}
	probe.ValidForSeconds = cfg.ToolCallEvidenceValidForSeconds
	if probe.TokenBudget == 0 {
		probe.TokenBudget = 1024
	}
	snapshot.ToolCallResult = probe
	observation := &availabilityProbeObservation{}
	ctx = context.WithValue(ctx, availabilityProbeSnapshotKey{}, observation)
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, toolCallProbeKey{}, probe), 90*time.Second)
	defer cancel()
	w := &pelicanRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
	err := s.TestPelicanAccountConnection(c, accountID, model, "", "low")
	denial := monitoringProbeDeferral(err, time.Now())
	if denial != nil {
		probe.Status, probe.Reason = "deferred", "monitoring_budget_deferred"
	} else if ctx.Err() != nil {
		probe.Status, probe.Reason = "inconclusive", "canceled"
		if ctx.Err() == context.DeadlineExceeded {
			probe.Reason = "timeout"
		}
	} else if err != nil && probe.Reason == "not_observed" {
		probe.Reason = "local_admission"
	}
	finished := time.Now()
	confirmToolCallScope(probe, observation.snapshot)
	snapshot.AvailabilityResult = &AvailabilityProbeResult{Version: 1, Status: "inconclusive", Reason: "tool_probe_not_text", StartedAt: started, FinishedAt: finished}
	status, message := "failed", probe.Reason
	if probe.Status == "pass" {
		status, message = "success", ""
	}
	return &ScheduledTestResult{monitoringBudgetAdmitted: monitoringProbeWasAdmitted(c.Request.Context()), BudgetDeferral: denial,
		Status: status, ErrorMessage: message, LatencyMs: finished.Sub(started).Milliseconds(), StartedAt: started, FinishedAt: finished, PelicanConfig: &snapshot}, nil
}

func (s *AccountTestService) toolCallUnsupportedReason(ctx context.Context, account *Account, model string) string {
	if s.pluginManager != nil && s.pluginManager.ShouldRouteOpenAIOAuth(account) {
		return "metering_unavailable"
	}
	if account.Platform != PlatformOpenAI || account.Type != AccountTypeAPIKey || account.IsCredentialShadow() || account.HasManagedOpenAIConnections() || account.IsSyntheticUITest() || account.IsSIWCEnabled() || account.IsExcelBPSEnabled() || account.IsPrismBrowserEnabledForModel(model) || isOpenAIImageModel(account.GetMappedModel(model)) || !openai_compat.ShouldUseResponsesAPI(account.Extra) {
		return "unsupported_route"
	}
	if s.openaiGatewayService != nil && s.openaiGatewayService.getOpenAIWSProtocolResolver().Resolve(account).Transport == OpenAIUpstreamTransportResponsesWebsocketV2 {
		return "unsupported_route"
	}
	if ctx.Err() != nil {
		return "canceled"
	}
	return ""
}

func (s *AccountTestService) runOpenAIToolCallProbe(c *gin.Context, template *http.Request, account *Account, proxy string, probe *ToolCallProbeResult) error {
	modelBody, ok := availabilityRequestPayload(template)
	if !ok {
		return s.sendErrorAndEnd(c, "local_admission")
	}
	probe.Model = gjson.GetBytes(modelBody, "model").String()
	if probe.Model == "" || probe.TokenBudget < 1 || probe.TokenBudget > 1000000 {
		return s.sendErrorAndEnd(c, "local_admission")
	}
	session := "tool-probe-" + uuid.NewString()
	question := json.RawMessage(`{"role":"user","content":[{"type":"input_text","text":"Use add_numbers to compute 7 + 11. After its result, answer with only the integer 18."}]}`)
	payload := map[string]any{
		"model": probe.Model, "input": []json.RawMessage{question}, "stream": true, "store": false,
		"instructions": "Complete the fixed function call and return its integer result.",
		"tools":        json.RawMessage(`[{"type":"function","name":"add_numbers","description":"Add two integers.","strict":true,"parameters":{"type":"object","properties":{"a":{"type":"integer","enum":[7]},"b":{"type":"integer","enum":[11]}},"required":["a","b"],"additionalProperties":false}}]`),
		"tool_choice":  map[string]string{"type": "function", "name": "add_numbers"}, "parallel_tool_calls": false,
		"max_output_tokens": 512, "reasoning": map[string]string{"effort": "low"}, "include": []string{"reasoning.encrypted_content"}, "prompt_cache_key": session,
	}
	fingerprint := AccountRouteFingerprint(account)
	finish := func(status, reason string) error {
		probe.Status, probe.Reason = status, reason
		return s.sendErrorAndEnd(c, reason)
	}
	for round := 0; round < 2; round++ {
		current, err := s.accountRepo.GetByID(template.Context(), account.ID)
		if err != nil || current == nil || AccountRouteFingerprint(current) != fingerprint {
			return finish("deferred", "route_changed")
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return finish("inconclusive", "local_admission")
		}
		req := template.Clone(WithHTTPUpstreamRedirectsDisabled(template.Context()))
		req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		req.Header.Set("Session-Id", session)
		candidate := qualityRouteForRequest(account, req, proxy)
		start := time.Now()
		// No application retry, credential fallback or TLS retry. Every physical
		// call uses the original test transport, shared Key admission and proxy.
		resp, err := s.doOpenAIAccountTestUpstream(req, proxy, account, false, body)
		if err != nil {
			return finish("inconclusive", "transport_error")
		}
		if resp == nil || resp.Body == nil {
			return finish("inconclusive", "incomplete_response")
		}
		observation := ToolCallProbeRound{HTTPStatus: resp.StatusCode}
		sourceConfirmed := false
		stream, reason := func() (toolCallStream, string) {
			defer func() { _ = resp.Body.Close() }()
			stop := context.AfterFunc(req.Context(), func() { _ = resp.Body.Close() })
			defer stop()
			sentIdentity, sentOK := availabilityRequestIdentity(req)
			gotIdentity, gotOK := availabilityRequestIdentity(resp.Request)
			if !sentOK || !gotOK || sentIdentity != gotIdentity || resp.Request.URL == nil || resp.Request.URL.String() != req.URL.String() || resp.Request.Method != req.Method || resp.Request.Host != req.Host {
				return toolCallStream{}, "response_source_unconfirmed"
			}
			// Body is already consumed by the transport. Verify its immutable
			// replay copy, as the existing physical route observer does.
			if resp.Request.GetBody == nil || resp.Request.Response != nil {
				return toolCallStream{}, "response_source_unconfirmed"
			}
			replay, replayErr := resp.Request.GetBody()
			if replayErr != nil || replay == nil {
				if replay != nil {
					_ = replay.Close()
				}
				return toolCallStream{}, "response_source_unconfirmed"
			}
			returnedBody, replayErr := io.ReadAll(io.LimitReader(replay, int64(len(body))+1))
			closeErr := replay.Close()
			if replayErr != nil || closeErr != nil || !bytes.Equal(body, returnedBody) {
				return toolCallStream{}, "response_source_unconfirmed"
			}
			sourceConfirmed = true
			if resp.StatusCode != http.StatusOK {
				return toolCallStream{}, "request_rejected"
			}
			if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
				return toolCallStream{}, "invalid_stream"
			}
			return readToolCallStream(resp.Body)
		}()
		observation.LatencyMs = time.Since(start).Milliseconds()
		observation.InputTokens, observation.OutputTokens, observation.CachedTokens = toolCallUsage(stream.response)
		probe.Rounds = append(probe.Rounds, observation)
		if !sourceConfirmed {
			candidate = nil
		}
		probe.routes = append(probe.routes, candidate)
		if observation.InputTokens != nil {
			probe.ObservedTokens += *observation.InputTokens
		}
		if observation.OutputTokens != nil {
			probe.ObservedTokens += *observation.OutputTokens
		}
		if reason != "" {
			return finish("inconclusive", reason)
		}
		if round == 0 {
			call, valid := toolCallArguments(stream)
			if !valid {
				return finish("fail", "invalid_tool_call")
			}
			probe.ArgumentsVerified = true
			if observation.InputTokens == nil || observation.OutputTokens == nil {
				return finish("deferred", "usage_unavailable")
			}
			if probe.ObservedTokens >= int64(probe.TokenBudget) {
				return finish("deferred", "token_budget_reached")
			}
			input := []json.RawMessage{question}
			for _, item := range stream.response.Get("output").Array() {
				input = append(input, json.RawMessage(item.Raw))
			}
			result, _ := json.Marshal(map[string]string{"type": "function_call_output", "call_id": call.Get("call_id").String(), "output": `{"sum":18}`})
			payload["input"], payload["tool_choice"] = append(input, result), "none"
		} else {
			if !toolCallFinalAnswer(stream) {
				return finish("fail", "invalid_tool_result")
			}
			probe.ResultVerified = true
			if observation.InputTokens == nil || observation.OutputTokens == nil {
				return finish("inconclusive", "usage_unavailable")
			}
		}
	}
	probe.Status, probe.Reason = "pass", "completed"
	s.sendEvent(c, TestEvent{Type: "test_complete", Success: true})
	return nil
}

func confirmToolCallScope(probe *ToolCallProbeResult, snapshot *requesttiming.Snapshot) {
	probe.Scope, probe.route = nil, nil
	if snapshot == nil || snapshot.Truncated || len(probe.Rounds) == 0 || len(probe.routes) != len(probe.Rounds) {
		return
	}
	physical, egress := 0, 0
	for _, attempt := range snapshot.Attempts {
		if attempt.Kind == "http" {
			physical++
		}
		if attempt.Kind != "egress" {
			continue
		}
		if egress >= len(probe.routes) || probe.routes[egress] == nil || probe.routes[0] == nil ||
			probe.routes[egress].AccountID != attempt.AccountID || probe.routes[egress].Fingerprint != probe.routes[0].Fingerprint ||
			attempt.Status != http.StatusOK || attempt.Error != "" || !qualityRouteAttemptObserved(snapshot, &attempt, "responses_http") {
			return
		}
		egress++
	}
	if physical != len(probe.Rounds) || egress != len(probe.Rounds) {
		return
	}
	probe.Scope = &ToolCallProbeScope{Version: 1, Template: "add_numbers_v1", Model: probe.Model, Protocol: probe.Protocol,
		ReasoningEffort: "low", Stream: true, MaxOutputTokens: 512}
	probe.route = probe.routes[0]
}

func toolCallMeasurementHash(result *ScheduledTestResult) string {
	return qualityMeasurementHash([]any{"tool-call-route-v1", result.PelicanConfig.ModelID, result.PelicanConfig.ToolCallResult,
		qualityMeasurementSQLTime(result.StartedAt).UTC(), qualityMeasurementSQLTime(result.FinishedAt).UTC()})
}

func recordToolCallRoute(plan *ScheduledTestPlan, result *ScheduledTestResult) {
	result.QualityRouteEvidence, result.ToolCallValidity = nil, nil
	probe := result.PelicanConfig.ToolCallResult
	if plan == nil || !isToolCallPlan(plan.PelicanConfig) || result.PelicanConfig.ModelID != plan.ModelID ||
		probe == nil || probe.Version != 1 || probe.Protocol != "responses_http" || !probe.Scope.valid(probe.Model) || probe.route == nil || probe.route.AccountID != plan.AccountID || plan.UpdatedAt.IsZero() ||
		probe.ValidForSeconds != plan.PelicanConfig.ToolCallEvidenceValidForSeconds || probe.ValidForSeconds != result.PelicanConfig.ToolCallEvidenceValidForSeconds ||
		(probe.ValidForSeconds != 0 && !validMeasurementEvidenceLifetime(probe.ValidForSeconds)) {
		return
	}
	version := plan.UpdatedAt
	probe.RuleVersion = &version
	evidence := *probe.route
	evidence.MeasurementHash, evidence.ObservedAt = toolCallMeasurementHash(result), result.FinishedAt
	evidence.FaultVersion, evidence.FaultRound = nil, ""
	if evidence.MatchesResult(result) {
		result.QualityRouteEvidence = &evidence
	}
}

// Read-time route/rule validity and optional sample age remain independent of
// historical success, current admission and model identity.
func AssessToolCallProbeValidity(result *ScheduledTestResult, ruleVersion time.Time, enabled bool, at time.Time, route *QualityMeasurementRouteValidity) *ToolCallProbeValidity {
	if result == nil || !isToolCallPlan(result.PelicanConfig) {
		return nil
	}
	out := &ToolCallProbeValidity{Version: 1, Status: "unknown", Reason: "scope_not_observed", EvaluatedAt: at}
	p := result.PelicanConfig.ToolCallResult
	if p == nil || !p.Scope.valid(p.Model) || p.RuleVersion == nil || p.RuleVersion.IsZero() || result.StartedAt.IsZero() || result.FinishedAt.IsZero() || result.FinishedAt.Before(result.StartedAt) || at.Before(result.FinishedAt) || route == nil ||
		p.ValidForSeconds != result.PelicanConfig.ToolCallEvidenceValidForSeconds || (p.ValidForSeconds != 0 && !validMeasurementEvidenceLifetime(p.ValidForSeconds)) {
		return out
	}
	if route.Status != "matching" {
		out.Status, out.Reason = route.Status, route.Reason
		return out
	}
	switch {
	case !enabled:
		out.Reason = "rule_paused"
	case !qualityMeasurementSQLTime(*p.RuleVersion).Equal(qualityMeasurementSQLTime(ruleVersion)):
		out.Status, out.Reason = "changed", "rule_changed"
	default:
		out.Status, out.Reason = "matching", "historical_only"
		if p.ValidForSeconds != 0 {
			expires := result.FinishedAt.Add(time.Duration(p.ValidForSeconds) * time.Second)
			status := "within_window"
			if !at.Before(expires) {
				status = "expired"
			}
			out.Freshness = &ToolCallProbeFreshness{Status: status, ValidForSeconds: p.ValidForSeconds, ObservedAt: result.FinishedAt, ExpiresAt: expires}
		}
	}
	return out
}

type toolCallStream struct {
	response  gjson.Result
	arguments []gjson.Result
	text      strings.Builder
}

func readToolCallStream(body io.Reader) (toolCallStream, string) {
	stream := toolCallStream{}
	limited := &io.LimitedReader{R: body, N: (2 << 20) + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 32<<10), 1<<20)
	var data []string
	completed, ended := false, false
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			continue
		}
		if line != "" || len(data) == 0 {
			continue
		}
		raw := strings.Join(data, "\n")
		data = nil
		if ended {
			return stream, "invalid_stream"
		}
		if raw == "[DONE]" {
			ended = true
			continue
		}
		if !gjson.Valid(raw) || !gjson.Parse(raw).IsObject() {
			return stream, "invalid_stream"
		}
		event := gjson.Parse(raw)
		switch event.Get("type").String() {
		case "error", "response.failed", "response.incomplete":
			return stream, "invalid_stream"
		case "response.completed":
			if completed {
				return stream, "invalid_stream"
			}
			completed, stream.response = true, event.Get("response")
			if stream.response.Get("status").String() != "completed" || !stream.response.Get("output").IsArray() {
				return stream, "invalid_stream"
			}
		case "response.function_call_arguments.done":
			if completed {
				return stream, "invalid_stream"
			}
			stream.arguments = append(stream.arguments, event)
		case "response.output_text.delta":
			if completed {
				return stream, "invalid_stream"
			}
			if _, err := stream.text.WriteString(event.Get("delta").String()); err != nil {
				return stream, "invalid_stream"
			}
		}
	}
	if scanner.Err() != nil || limited.N == 0 || len(data) != 0 {
		return stream, "invalid_stream"
	}
	if !completed {
		return stream, "incomplete_response"
	}
	return stream, ""
}

func toolCallArguments(stream toolCallStream) (gjson.Result, bool) {
	var call gjson.Result
	for _, item := range stream.response.Get("output").Array() {
		if !item.IsObject() {
			return call, false
		}
		if item.Get("type").String() == "function_call" {
			if call.Exists() {
				return call, false
			}
			call = item
		} else if item.Get("type").String() != "reasoning" {
			return call, false
		}
	}
	validArguments := func(raw string) bool {
		if !gjson.Valid(raw) {
			return false
		}
		fields, valid := availabilityJSONObject(gjson.Parse(raw))
		count := 0
		gjson.Parse(raw).ForEach(func(_, _ gjson.Result) bool { count++; return true })
		return valid && len(fields) == 2 && count == 2 && fields["a"].Raw == "7" && fields["b"].Raw == "11"
	}
	return call, call.Get("name").String() == "add_numbers" && call.Get("call_id").String() != "" && call.Get("id").String() != "" && validArguments(call.Get("arguments").String()) && len(stream.arguments) == 1 && stream.arguments[0].Get("item_id").String() == call.Get("id").String() && validArguments(stream.arguments[0].Get("arguments").String())
}

func toolCallFinalAnswer(stream toolCallStream) bool {
	var text strings.Builder
	for _, item := range stream.response.Get("output").Array() {
		if !item.IsObject() {
			return false
		}
		switch item.Get("type").String() {
		case "reasoning":
		case "message":
			if item.Get("role").String() != "assistant" || !item.Get("content").IsArray() {
				return false
			}
			for _, part := range item.Get("content").Array() {
				if part.Get("type").String() != "output_text" {
					return false
				}
				if _, err := text.WriteString(part.Get("text").String()); err != nil {
					return false
				}
			}
		default:
			return false
		}
	}
	return len(stream.arguments) == 0 && strings.TrimSpace(text.String()) == "18" && strings.TrimSpace(stream.text.String()) == "18"
}

func toolCallUsage(response gjson.Result) (*int64, *int64, *int64) {
	integer := func(value gjson.Result) *int64 {
		if value.Type != gjson.Number {
			return nil
		}
		n, err := strconv.ParseInt(value.Raw, 10, 64)
		if err != nil || n < 0 || n > 1<<50 {
			return nil
		}
		return &n
	}
	input, output := integer(response.Get("usage.input_tokens")), integer(response.Get("usage.output_tokens"))
	cached := integer(response.Get("usage.input_tokens_details.cached_tokens"))
	if cached != nil && (input == nil || *cached > *input) {
		cached = nil
	}
	return input, output, cached
}
