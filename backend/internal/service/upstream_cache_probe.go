package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

type UpstreamCacheProbeInput struct {
	Version         int    `json:"version,omitempty"`
	Capability      string `json:"capability,omitempty"`
	Model           string `json:"model"`
	IntervalsMS     []int  `json:"intervals_ms"`
	PrefixBlocks    int    `json:"prefix_blocks"`
	TimeoutSeconds  int    `json:"timeout_seconds"`
	ReasoningEffort string `json:"reasoning_effort"`
	ServiceTier     string `json:"service_tier"`
	Speed           string `json:"speed,omitempty"`
}

func (p UpstreamCacheProbeInput) Validate() error {
	if (p.Version != 0 && p.Version != 2 && p.Version != 3) || (p.Version == 3) != (p.Capability == "client_function") || p.Capability != "" && p.Capability != "client_function" || p.Capability != "" && p.Speed != "" || strings.TrimSpace(p.Model) == "" || len(p.Model) > 200 || strings.ContainsAny(p.Model, "\r\n\x00") ||
		len(p.IntervalsMS) < 1 || len(p.IntervalsMS) > 5 || p.PrefixBlocks < 16 || p.PrefixBlocks > 128 ||
		p.TimeoutSeconds < 10 || p.TimeoutSeconds > 120 ||
		p.ReasoningEffort == "ultra" || p.ReasoningEffort != "" && normalizePelicanReasoningEffort(p.ReasoningEffort) != p.ReasoningEffort ||
		p.ServiceTier != "" && p.ServiceTier != "default" && p.ServiceTier != "priority" && p.ServiceTier != "auto" && p.ServiceTier != "standard_only" || !validMessagesProbeSpeed(p.Speed) {
		return infraerrors.BadRequest("INVALID_UPSTREAM_CACHE_PROBE", "invalid upstream cache probe settings")
	}
	for _, interval := range p.IntervalsMS {
		if interval < 0 || interval > 10000 {
			return infraerrors.BadRequest("INVALID_UPSTREAM_CACHE_PROBE", "invalid upstream cache probe interval")
		}
	}
	return nil
}

func (p UpstreamCacheProbeInput) capability() string {
	if p.Capability == "client_function" {
		return p.Capability
	}
	return "text"
}

// The fixed descriptor is only a cache-prefix fixture; no tool is executed.
const upstreamCacheFunctionDefinition = `[{"type":"function","name":"cache_probe_note","description":"Return a public reference note.","strict":true,"parameters":{"type":"object","properties":{"note":{"type":"string"}},"required":["note"],"additionalProperties":false}}]`

func upstreamCacheProbeScopeKnown(scope AvailabilityRequestScope) bool {
	return ((scope.Capability == "text" && (scope.Version == availabilityRequestScopeVersion || scope.Version == availabilityMessagesSpeedScopeVersion)) ||
		(scope.Capability == "client_function" && scope.Version == availabilityClientFunctionScopeVersion && (scope.Protocol == "responses_http" || scope.Protocol == "responses_ws_v2"))) && billingApplicabilityScopeShapeKnown(scope)
}

// This is a synthetic observation, not a capability grant. No prompt, credential,
// route digest or provider response text crosses this public allowlist.
type UpstreamCacheProbeRun struct {
	monitoringBudgetAdmitted bool
	route                    *QualityRouteEvidence

	Version            int                          `json:"version"`
	RuleVersion        *time.Time                   `json:"rule_version,omitempty"`
	ValidForSeconds    int                          `json:"valid_for_seconds,omitempty"`
	AccountID          int64                        `json:"account_id"`
	Settings           UpstreamCacheProbeInput      `json:"settings"`
	StartedAt          time.Time                    `json:"started_at"`
	FinishedAt         *time.Time                   `json:"finished_at"`
	Status             string                       `json:"status"`
	Verdict            string                       `json:"verdict"`
	Reason             string                       `json:"reason"`
	Source             string                       `json:"source"`
	ColdBaseline       string                       `json:"cold_baseline"`
	RouteContinuity    string                       `json:"route_continuity"`
	UpstreamGroup      string                       `json:"upstream_group"`
	ModelIdentity      string                       `json:"model_identity"`
	CacheDomain        string                       `json:"cache_domain"`
	ValidUntil         *time.Time                   `json:"valid_until"`
	PlannedWarmRounds  int                          `json:"planned_warm_rounds"`
	ObservedWarmRounds int                          `json:"observed_warm_rounds"`
	RequestHitRate     *float64                     `json:"request_hit_rate"`
	TokenHitRate       *float64                     `json:"token_hit_rate"`
	BudgetDeferral     *MonitoringProbeBudgetDenial `json:"budget_deferral,omitempty"`
	Reuse              *UpstreamCacheProbeReuse     `json:"reuse,omitempty"`
	Rounds             []UpstreamCacheProbeRound    `json:"rounds"`
}

type UpstreamCacheProbeRound struct {
	Physical     *UpstreamCacheProbePhysical     `json:"physical,omitempty"`
	Index        int                             `json:"index"`
	IntervalMS   int                             `json:"interval_ms"`
	StartedAt    time.Time                       `json:"started_at"`
	FinishedAt   *time.Time                      `json:"finished_at"`
	Status       string                          `json:"status"`
	Reason       string                          `json:"reason"`
	Scope        *AvailabilityRequestScope       `json:"scope"`
	Cache        *requesttiming.CacheObservation `json:"cache"`
	OutputTokens *int64                          `json:"output_tokens"`
	FirstTextMS  *float64                        `json:"first_text_ms"`
	DurationMS   *float64                        `json:"duration_ms"`
}

// Local attempt boundaries are not a supplier TTL or evidence of a shared cache.
type UpstreamCacheProbePhysical struct {
	started, finished time.Time

	Version    int       `json:"version"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	IdleMS     *float64  `json:"idle_ms"`
}

type UpstreamCacheProbeReuse struct {
	Version             int      `json:"version"`
	MeasuredWarmRounds  int      `json:"measured_warm_rounds"`
	HitWarmRounds       int      `json:"hit_warm_rounds"`
	LongestTestedIdleMS float64  `json:"longest_tested_idle_ms"`
	LongestHitIdleMS    *float64 `json:"longest_hit_idle_ms"`
}

func upstreamCacheProbePhysicalObservation(snapshot *requesttiming.Snapshot, started, finished time.Time) *UpstreamCacheProbePhysical {
	if snapshot == nil || snapshot.TTFTMode == requesttiming.WSHTTPBridgeMode || snapshot.StartedAt.IsZero() ||
		snapshot.Truncated || snapshot.Canceled || snapshot.ClientDisconnect || snapshot.Outcome != "success" {
		return nil
	}
	var physical *requesttiming.Attempt
	var egress *requesttiming.Attempt
	websocket := snapshot.TTFTMode == "ws_turn"
	for index := range snapshot.Attempts {
		attempt := &snapshot.Attempts[index]
		if websocket {
			if len(snapshot.Attempts) != 1 || attempt.Kind != "ws_turn" || attempt.Terminal != "completed" {
				return nil
			}
			physical = attempt
			continue
		}
		if attempt.Kind == "egress" {
			if egress != nil {
				return nil
			}
			egress = attempt
		}
		if attempt.Kind != "http" {
			continue
		}
		if physical != nil {
			return nil
		}
		physical = attempt
	}
	if physical == nil || physical.EndMS == nil || physical.Error != "" || !websocket && (egress == nil || physical.Parent != egress.Number || physical.AccountID != egress.AccountID || snapshot.FinalResponseAttempt != egress.Number ||
		physical.Status < 200 || physical.Status >= 300 || !physical.BodyEOF && physical.Terminal != "completed") {
		return nil
	}
	written, sent := physical.Events["request_written"]
	firstByte, received := physical.Events["first_byte"]
	endOffset := *physical.EndMS
	if websocket {
		// The native turn starts immediately before its one physical write;
		// typed upstream/terminal events are not HTTP first-byte evidence.
		written, sent = physical.StartMS, true
		firstByte, received = physical.Events["first_upstream_event"]
		var terminal bool
		endOffset, terminal = physical.Events["terminal"]
		if !terminal || endOffset > *physical.EndMS {
			return nil
		}
	}
	for _, value := range []float64{snapshot.TotalMS, physical.StartMS, written, firstByte, endOffset, *physical.EndMS} {
		// Bound conversions to the existing maximum single-round timeout.
		if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > 120000 {
			return nil
		}
	}
	if !sent || !received || written < physical.StartMS || firstByte < written || endOffset < firstByte || snapshot.TotalMS < *physical.EndMS {
		return nil
	}
	start := snapshot.StartedAt.Add(time.Duration(physical.StartMS * float64(time.Millisecond)))
	end := snapshot.StartedAt.Add(time.Duration(endOffset * float64(time.Millisecond)))
	if start.Before(started) || end.After(finished) || end.Before(start) {
		return nil
	}
	return &UpstreamCacheProbePhysical{Version: 1, StartedAt: start.UTC(), FinishedAt: end.UTC(), started: start, finished: end}
}

func upstreamCacheProbeIdle(previous, current *UpstreamCacheProbePhysical) *float64 {
	if previous == nil || current == nil || previous.finished.IsZero() || current.started.IsZero() {
		return nil
	}
	idle := current.started.Sub(previous.finished)
	wallIdle := current.StartedAt.Sub(previous.FinishedAt)
	// Retain the monotonic interval; a wall-clock discontinuity cannot support
	// a durable, independently readable timestamp comparison.
	if idle < 0 || wallIdle < 0 || math.Abs(float64(idle-wallIdle)) > float64(time.Millisecond) {
		return nil
	}
	value := float64(idle) / float64(time.Millisecond)
	return &value
}

func upstreamCacheProbeReuse(run *UpstreamCacheProbeRun) *UpstreamCacheProbeReuse {
	if run.Status != "completed" || run.RouteContinuity != "same_configured_route" || run.PlannedWarmRounds < 1 || len(run.Rounds) != run.PlannedWarmRounds+1 {
		return nil
	}
	result := &UpstreamCacheProbeReuse{Version: 1}
	for index, round := range run.Rounds {
		if round.Status != "completed" || round.Physical == nil || round.Scope == nil || round.Cache == nil || round.Cache.Hit == nil || *run.Rounds[0].Scope != *round.Scope {
			return nil
		}
		if index == 0 {
			continue
		}
		if round.Physical.IdleMS == nil {
			return nil
		}
		idle := *round.Physical.IdleMS
		result.MeasuredWarmRounds++
		result.LongestTestedIdleMS = math.Max(result.LongestTestedIdleMS, idle)
		if *round.Cache.Hit {
			result.HitWarmRounds++
			if result.LongestHitIdleMS == nil || idle > *result.LongestHitIdleMS {
				value := idle
				result.LongestHitIdleMS = &value
			}
		}
	}
	return result
}

func newUpstreamCacheProbeRun(accountID int64, input UpstreamCacheProbeInput, started time.Time) *UpstreamCacheProbeRun {
	return &UpstreamCacheProbeRun{Version: 1, AccountID: accountID, Settings: input, StartedAt: started, Status: "running", Verdict: "running", Reason: "collecting",
		Source: "synthetic_upstream_reported_usage", ColdBaseline: "not_observed", RouteContinuity: "not_observed", UpstreamGroup: "not_observed", ModelIdentity: "not_verified", CacheDomain: "not_verified",
		PlannedWarmRounds: len(input.IntervalsMS), Rounds: make([]UpstreamCacheProbeRound, 0, len(input.IntervalsMS)+1)}
}

type upstreamCacheProbeKey struct{}
type upstreamCacheProbeRuntime struct {
	service       *AccountTestService
	accountID     int64
	model         string
	fingerprint   [32]byte
	expectedScope *AvailabilityRequestScope
	input         UpstreamCacheProbeInput
	platform      string
	prefix        string
	round         int
	physical      atomic.Int32
	nativeWS      bool
	wsCaptures    atomic.Int32
	wsSnapshot    atomic.Pointer[requesttiming.Snapshot]
	reason        string
}

var errUpstreamCacheProbeRoute = errors.New("upstream cache probe route is unsupported or changed")

func (r *upstreamCacheProbeRuntime) stop(reason string) error {
	if r.reason == "" {
		r.reason = reason
	}
	return errUpstreamCacheProbeRoute
}

func (r *upstreamCacheProbeRuntime) validateAccount(account *Account) error {
	if r.reason != "" {
		return errUpstreamCacheProbeRoute
	}
	if account == nil {
		return r.stop("account_unavailable")
	}
	if !r.service.upstreamCacheProbeAccount(account, r.model) || account.ID != r.accountID || AccountRouteFingerprint(account) != r.fingerprint || r.nativeWS != r.service.usesNativeResponsesWS(account) {
		return r.stop("route_changed")
	}
	return nil
}

// Keep a failed recheck sticky for this round. A later successful repository
// read must not turn an unconfirmed observation into a current comparison.
func (r *upstreamCacheProbeRuntime) currentAccount(ctx context.Context) (*Account, error) {
	if r.reason != "" {
		return nil, errUpstreamCacheProbeRoute
	}
	account, err := r.service.accountRepo.GetByID(ctx, r.accountID)
	if err != nil {
		return nil, r.stop("account_unavailable")
	}
	if err := r.validateAccount(account); err != nil {
		return nil, err
	}
	return account, nil
}

func (s *AccountTestService) upstreamCacheProbeAccount(account *Account, model string) bool {
	if account == nil || account.ID <= 0 || (!account.IsOpenAI() && !account.IsAnthropic() && !account.IsGemini()) || account.Type != AccountTypeAPIKey ||
		account.ParentAccountID != nil || account.AuthConnectionID != "" || account.HasManagedOpenAIConnections() ||
		account.Status != StatusActive || !account.Schedulable || account.GetCredential("api_key") == "" ||
		account.IsSyntheticUITest() || account.IsCredentialShadow() || account.gatewayProtocolsPending() ||
		account.IsSIWCEnabled() || account.IsCopilotSDKEnabled() || account.IsOpenAIPersonalAccessToken() || account.IsOpenAIPassthroughEnabled() ||
		account.ProxyID != nil && account.Proxy == nil || s.pluginManager != nil && s.pluginManager.ShouldRouteOpenAIOAuth(account) ||
		account.IsAnthropicMimicClaudeCodeEnabled() || account.IsAnthropicStripClaudeCodeIdentityEnabled() {
		return false
	}
	if account.IsGemini() {
		mapped := strings.ToLower(account.GetMappedModel(model))
		for _, kind := range []string{"image", "tts", "embedding", "live", "audio"} {
			if strings.Contains(mapped, kind) {
				return false
			}
		}
		return IsSafeGeminiModelPathSegment(account.GetMappedModel(model)) && account.IsModelSupported(model)
	}
	_, err := modelTraceEnvironmentForAccount(account, model)
	return err == nil && account.IsModelSupported(model)
}

func upstreamCacheProbeOptionsSupported(account *Account, input UpstreamCacheProbeInput) bool {
	if input.Capability == "client_function" {
		environment, err := modelTraceEnvironmentForAccount(account, input.Model)
		if !account.IsOpenAI() || err != nil || environment.Protocol != "responses" {
			return false
		}
	}
	if input.Speed != "" && !account.IsAnthropic() {
		return false
	}
	if account.IsGemini() {
		model := account.GetMappedModel(input.Model)
		return input.ServiceTier == "" && (input.ReasoningEffort == "" ||
			geminiThinkingParamForModel(model) != geminiThinkingParamNone && !geminiModelNameCarriesThinkingTier(model) &&
				(input.ReasoningEffort == "minimal" || input.ReasoningEffort == "low" || input.ReasoningEffort == "medium" || input.ReasoningEffort == "high"))
	}
	if account.IsAnthropic() {
		return (input.ServiceTier == "" || input.ServiceTier == "auto" || input.ServiceTier == "standard_only") &&
			(input.ReasoningEffort == "" || pelicanClaudeEffort(account.GetMappedModel(input.Model), input.ReasoningEffort) == input.ReasoningEffort)
	}
	return input.ServiceTier == "" || input.ServiceTier == "default" || input.ServiceTier == "priority"
}

// Check again after the original entry point reloads an account, before it can
// resolve a managed credential or enter a different adapter.
func validateUpstreamCacheProbeAccount(ctx context.Context, account *Account) error {
	runtime, _ := ctx.Value(upstreamCacheProbeKey{}).(*upstreamCacheProbeRuntime)
	if runtime == nil {
		return nil
	}
	return runtime.validateAccount(account)
}

func validateUpstreamCacheProbeEgress(request *http.Request, account *Account, proxy string) error {
	runtime, _ := request.Context().Value(upstreamCacheProbeKey{}).(*upstreamCacheProbeRuntime)
	if runtime == nil {
		return nil
	}
	if err := validateUpstreamCacheProbeAccount(request.Context(), account); err != nil {
		return err
	}
	expectedProxy := ""
	if account.Proxy != nil {
		expectedProxy = account.Proxy.URL()
	}
	if proxy != expectedProxy {
		return runtime.stop("scope_or_identity_unconfirmed")
	}
	return nil
}

// Native HTTP payload builders use this same bounded probe option. All
// normal account/Pelican tests retain their original payloads.
func applyUpstreamCacheProbePayload(ctx context.Context, payload map[string]any, chat bool) {
	runtime, _ := ctx.Value(upstreamCacheProbeKey{}).(*upstreamCacheProbeRuntime)
	if runtime == nil {
		return
	}
	if runtime.platform == PlatformGemini {
		delete(payload, "systemInstruction")
		payload["contents"] = []map[string]any{{"role": "user", "parts": []map[string]any{
			{"text": runtime.prefix},
			{"text": fmt.Sprintf("Round %d. Reply with only CACHE_OK. Do not summarize the notes.", runtime.round)},
		}}}
		config, _ := payload["generationConfig"].(map[string]any)
		if config == nil {
			config = make(map[string]any)
		}
		maxOutput := 4096
		if thinking, ok := config["thinkingConfig"].(map[string]any); ok {
			if budget, ok := thinking["thinkingBudget"].(float64); ok && budget >= 0 {
				maxOutput = int(budget) + 256
			}
		}
		config["maxOutputTokens"] = maxOutput
		payload["generationConfig"] = config
	} else if runtime.platform == PlatformAnthropic {
		payload["max_tokens"] = 256
		delete(payload, "system")
		delete(payload, "metadata")
		payload["messages"] = []map[string]any{{"role": "user", "content": []map[string]any{
			{"type": "text", "text": runtime.prefix, "cache_control": map[string]any{"type": "ephemeral"}},
			{"type": "text", "text": fmt.Sprintf("Round %d. Reply with only CACHE_OK. Do not summarize the notes.", runtime.round)},
		}}}
		if runtime.input.ReasoningEffort == "" {
			payload["thinking"] = map[string]any{"type": "disabled"}
		}
	} else if chat {
		payload["max_completion_tokens"] = 256
		payload["stream_options"] = map[string]any{"include_usage": true}
	} else {
		payload["max_output_tokens"] = 256
		if runtime.nativeWS {
			for _, key := range []string{"instructions", "tools", "tool_choice", "temperature", "previous_response_id"} {
				delete(payload, key)
			}
			if runtime.input.ReasoningEffort == "" {
				delete(payload, "reasoning")
			}
		}
	}
	if runtime.input.ServiceTier != "" {
		payload["service_tier"] = runtime.input.ServiceTier
	}
	if runtime.input.Capability == "client_function" {
		payload["tools"] = json.RawMessage(upstreamCacheFunctionDefinition)
		payload["tool_choice"], payload["parallel_tool_calls"] = "none", false
	}
}

func upstreamCacheProbeFunctionPayload(payload []byte) bool {
	var actual, expected any
	return json.Unmarshal([]byte(gjson.GetBytes(payload, "tools").Raw), &actual) == nil && json.Unmarshal([]byte(upstreamCacheFunctionDefinition), &expected) == nil &&
		reflect.DeepEqual(actual, expected) && gjson.GetBytes(payload, "tool_choice").String() == "none" &&
		gjson.GetBytes(payload, "parallel_tool_calls").Type == gjson.False
}

// This is called by the existing physical monitoring-budget hook, so a TLS
// fallback or compatibility retry cannot spend another generation unnoticed.
func admitUpstreamCacheProbePhysical(request *http.Request) error {
	runtime, _ := request.Context().Value(upstreamCacheProbeKey{}).(*upstreamCacheProbeRuntime)
	if runtime == nil {
		return nil
	}
	if runtime.nativeWS {
		return runtime.stop("scope_or_identity_unconfirmed")
	}
	if err := request.Context().Err(); err != nil {
		_ = runtime.stop("canceled")
		return err
	}
	account, err := runtime.currentAccount(request.Context())
	if err != nil {
		return err
	}
	proxy := ""
	if account.Proxy != nil {
		proxy = account.Proxy.URL()
	}
	route := configuredAPIKeyRouteForRequest(account, request, proxy)
	payload, confirmed := availabilityRequestPayload(request)
	scope := availabilityScopeForRequest(request, payload)
	if !confirmed || route == nil || route.Fingerprint != hex.EncodeToString(runtime.fingerprint[:]) || scope == nil ||
		scope.Model != account.GetMappedModel(runtime.model) || !scope.Stream || scope.Capability != runtime.input.capability() || scope.Speed != runtime.input.Speed ||
		runtime.input.Capability == "client_function" && !upstreamCacheProbeFunctionPayload(payload) ||
		(scope.Protocol != "responses_http" && scope.Protocol != "chat_http" && scope.Protocol != "messages_http" && scope.Protocol != "gemini_http") ||
		runtime.expectedScope != nil && *runtime.expectedScope != *scope {
		return runtime.stop("scope_or_identity_unconfirmed")
	}
	if !runtime.physical.CompareAndSwap(0, 1) {
		return runtime.stop("additional_send_blocked")
	}
	return nil
}

// A cache round is one generation on the immutable, independently verified
// socket. Handshake admission remains owned by the existing budget hook.
func admitUpstreamCacheProbeWS(ctx context.Context, account *Account, binding *openAIWSTurnBinding, value any) error {
	runtime, _ := ctx.Value(upstreamCacheProbeKey{}).(*upstreamCacheProbeRuntime)
	if runtime == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		_ = runtime.stop("canceled")
		return err
	}
	current, err := runtime.currentAccount(ctx)
	if err != nil {
		return err
	}
	if !runtime.nativeWS || runtime.input.Version < 2 || binding == nil || binding.availability == nil || binding.availability.route == nil {
		return runtime.stop("scope_or_identity_unconfirmed")
	}
	scope := binding.availability.scope(account, value)
	route := binding.availability.route
	tier, effort := runtime.input.ServiceTier, runtime.input.ReasoningEffort
	if tier == "" {
		tier = "unspecified"
	}
	if effort == "" {
		effort = "unspecified"
	}
	if scope == nil || scope.Protocol != "responses_ws_v2" || scope.Model != current.GetMappedModel(runtime.model) || !scope.Stream || scope.Capability != runtime.input.capability() || scope.ConnectionScope != "" ||
		scope.ServiceTier != tier || scope.ReasoningEffort != effort || scope.Speed != "" ||
		route.AccountID != runtime.accountID || route.Fingerprint != hex.EncodeToString(runtime.fingerprint[:]) || runtime.expectedScope != nil && *runtime.expectedScope != *scope {
		return runtime.stop("scope_or_identity_unconfirmed")
	}
	var raw []byte
	if prepared, ok := value.(openAIWSPreparedJSON); ok {
		raw = prepared
	} else {
		raw, err = json.Marshal(value)
	}
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &fields) != nil || string(fields["max_output_tokens"]) != "256" {
		return runtime.stop("scope_or_identity_unconfirmed")
	}
	if runtime.input.Capability == "client_function" && !upstreamCacheProbeFunctionPayload(raw) {
		return runtime.stop("scope_or_identity_unconfirmed")
	}
	for _, key := range []string{"instructions", "temperature", "previous_response_id", "generate"} {
		if _, exists := fields[key]; exists {
			return runtime.stop("scope_or_identity_unconfirmed")
		}
	}
	if runtime.input.Capability == "" && (fields["tools"] != nil || fields["tool_choice"] != nil) {
		return runtime.stop("scope_or_identity_unconfirmed")
	}
	if !runtime.physical.CompareAndSwap(0, 1) {
		return runtime.stop("additional_send_blocked")
	}
	return nil
}

// Stream through the same SSE writer/keepalive as the account tests. Its only
// events are safe, structured snapshots; upstream output is never relayed.
func (s *AccountTestService) TestUpstreamCacheProbe(c *gin.Context, accountID int64, input UpstreamCacheProbeInput) error {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Accel-Buffering", "no")
	stop := startAccountTestSSEKeepalive(c, 10*time.Second)
	defer stop()
	_, err := s.RunUpstreamCacheProbe(c.Request.Context(), accountID, input, func(run *UpstreamCacheProbeRun) {
		s.sendEvent(c, TestEvent{Type: "cache_probe", Data: run})
	})
	if err != nil {
		s.sendEvent(c, TestEvent{Type: "error", Code: "UPSTREAM_CACHE_PROBE_UNAVAILABLE"})
	}
	return err
}

func (s *AccountTestService) RunUpstreamCacheProbe(ctx context.Context, accountID int64, input UpstreamCacheProbeInput, changed func(*UpstreamCacheProbeRun)) (*UpstreamCacheProbeRun, error) {
	if err := input.Validate(); err != nil {
		return nil, err
	}
	if s == nil || s.accountRepo == nil || s.monitoringBudget == nil || s.monitoringBudget.repo == nil || s.httpUpstream == nil {
		return nil, ErrMonitoringProbeBudgetUnavailable
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if account == nil || account.ID != accountID || !s.upstreamCacheProbeAccount(account, strings.TrimSpace(input.Model)) {
		return nil, infraerrors.BadRequest("UPSTREAM_CACHE_PROBE_UNSUPPORTED", "select a schedulable native OpenAI, Anthropic or Gemini API key and text model")
	}
	nativeWS := s.usesNativeResponsesWS(account)
	if nativeWS && input.Version < 2 {
		return nil, infraerrors.BadRequest("UPSTREAM_CACHE_PROBE_UNSUPPORTED", "native WebSocket cache measurement requires an explicit version 2 plan")
	}
	input.Model = strings.TrimSpace(input.Model)
	if !upstreamCacheProbeOptionsSupported(account, input) {
		return nil, infraerrors.BadRequest("INVALID_UPSTREAM_CACHE_PROBE_OPTIONS", "selected effort or service tier is not supported by this native account and model")
	}
	input.IntervalsMS = append([]int(nil), input.IntervalsMS...)
	fingerprint := AccountRouteFingerprint(account)
	marker := make([]byte, 24)
	if _, err = rand.Read(marker); err != nil {
		return nil, err
	}
	prefix := "Cache probe " + hex.EncodeToString(marker) + ". Synthetic public reference notes.\n"
	for block := 1; block <= input.PrefixBlocks; block++ {
		prefix += fmt.Sprintf("Reference %d: The observatory keeps a daily ledger of weather, instrument calibration, and maintenance. Each entry records the local date, temperature, wind direction, cloud cover, and the name of the instrument. Reviewers compare measurements against the previous week, mark uncertain observations for another review, and preserve the original values. A missing measurement is recorded as unknown rather than zero. This synthetic reference contains no personal information.\n", block)
	}
	run := newUpstreamCacheProbeRun(accountID, input, time.Now().UTC())
	notify := func() {
		if changed != nil {
			changed(run)
		}
	}
	notify()
	var expectedScope *AvailabilityRequestScope
	var observedRoute *QualityRouteEvidence
	for index := 0; index <= len(input.IntervalsMS); index++ {
		interval := 0
		if index > 0 {
			interval = input.IntervalsMS[index-1]
		}
		if err := upstreamCacheProbeWait(ctx, time.Duration(interval)*time.Millisecond); err != nil {
			run.Status, run.Reason = "stopped", "canceled"
			break
		}
		round := UpstreamCacheProbeRound{Index: index + 1, IntervalMS: interval, StartedAt: time.Now().UTC(), Status: "running", Reason: "collecting"}
		run.Rounds = append(run.Rounds, round)
		notify()
		probeCtx, cancel := context.WithTimeout(ctx, time.Duration(input.TimeoutSeconds)*time.Second)
		runtime := &upstreamCacheProbeRuntime{service: s, accountID: accountID, model: input.Model, fingerprint: fingerprint, input: input, expectedScope: expectedScope, platform: account.Platform, prefix: prefix, round: index + 1, nativeWS: nativeWS}
		if nativeWS {
			parent := probeCtx
			probeCtx = requesttiming.WithIndependentTurnObserver(probeCtx, func(collector *requesttiming.Collector) {
				requesttiming.ObserveIndependentTurn(parent, collector)
				collector.WhenFinished(func(snapshot requesttiming.Snapshot) {
					if snapshot.TTFTMode == "ws_turn" {
						runtime.wsCaptures.Add(1)
						runtime.wsSnapshot.Store(&snapshot)
					}
				})
			})
		}
		probeCtx = context.WithValue(probeCtx, upstreamCacheProbeKey{}, runtime)
		observation := &availabilityProbeObservation{}
		probeCtx = context.WithValue(probeCtx, availabilityProbeSnapshotKey{}, observation)
		probeCtx = context.WithValue(probeCtx, pelicanTestUsageKey{}, &pelicanTestUsageCollector{})
		probeCtx = withPelicanTestOptions(probeCtx, pelicanTestOptions{observeOnly: true, messagesSpeed: input.Speed})
		recorder := &pelicanRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
		c, _ := gin.CreateTestContext(recorder)
		c.Request = (&http.Request{Header: make(http.Header)}).WithContext(probeCtx)
		prompt := prefix + fmt.Sprintf("\nRound %d. Reply with only CACHE_OK. Do not summarize the notes.", index+1)
		testErr := s.TestPelicanAccountConnection(c, accountID, input.Model, prompt, input.ReasoningEffort)
		run.monitoringBudgetAdmitted = run.monitoringBudgetAdmitted || monitoringProbeWasAdmitted(c.Request.Context())
		if probeCtx.Err() == nil {
			_, _ = runtime.currentAccount(probeCtx)
		}
		finished := time.Now().UTC()
		output, message := parsePelicanOutput(recorder.Body.String())
		probe := availabilityProbeResult(round.StartedAt, finished, observation, testErr == nil && message == "" && strings.TrimSpace(output) != "", recorder.overflow, probeCtx.Err())
		round.FinishedAt, round.Scope = &finished, probe.Scope
		round.Status, round.Reason = "unknown", "usage_not_observed"
		rawSnapshot := observation.snapshot
		if nativeWS {
			rawSnapshot = runtime.wsSnapshot.Load()
		}
		if rawSnapshot != nil {
			snapshot := *rawSnapshot
			content := requesttiming.DeriveContentObservation(snapshot)
			round.Cache = &content.Cache
			round.FirstTextMS = content.VisibleTextFirstMS
			round.DurationMS = &snapshot.TotalMS
			for _, attempt := range snapshot.Attempts {
				if (attempt.Kind == "http" && !nativeWS || attempt.Kind == "ws_turn" && nativeWS) && attempt.OutputUsage != nil && attempt.OutputUsage.Status == "observed" && (attempt.OutputUsage.Protocol == "" || attempt.OutputUsage.Final) {
					value := attempt.OutputUsage.OutputTokens
					round.OutputTokens = &value
				}
			}
		}
		denial := monitoringProbeDeferral(testErr, finished)
		physical := upstreamCacheProbePhysicalObservation(rawSnapshot, round.StartedAt, finished)
		if denial == nil {
			denial = monitoringProbeDeferral(monitoringProbeLocalError(c.Request.Context()), finished)
		}
		switch {
		case ctx.Err() != nil:
			round.Status, round.Reason = "stopped", "canceled"
		case errors.Is(probeCtx.Err(), context.DeadlineExceeded):
			round.Status, round.Reason = "failed", "timeout"
		case runtime.reason != "":
			round.Status, round.Reason = "stopped", runtime.reason
		case denial != nil:
			round.Status, round.Reason = "deferred", "budget_deferred"
			run.BudgetDeferral = denial
		case testErr != nil || probe.Status != "pass":
			round.Status, round.Reason = "failed", probe.Reason
		case probe.AttemptCount != 1 || runtime.physical.Load() != 1 || nativeWS && runtime.wsCaptures.Load() != 1 || probe.route == nil || probe.route.Fingerprint != hex.EncodeToString(fingerprint[:]) || round.Scope == nil || round.Scope.Speed != input.Speed || round.Scope.Capability != input.capability():
			round.Reason = "scope_or_identity_unconfirmed"
		case expectedScope != nil && *expectedScope != *round.Scope:
			round.Reason = "scope_changed"
		case round.Cache == nil || round.Cache.Status != "observed" || round.Cache.ReadRatio == nil:
			round.Reason = "usage_not_observed"
		case nativeWS && physical == nil:
			round.Reason = "scope_or_identity_unconfirmed"
		default:
			round.Status, round.Reason = "completed", "usage_observed"
			run.RouteContinuity = "same_configured_route"
			if expectedScope == nil {
				copy := *round.Scope
				expectedScope = &copy
			}
		}
		if round.Status == "completed" {
			if observedRoute == nil {
				copy := *probe.route
				observedRoute = &copy
			}
			round.Physical = physical
			if index > 0 && round.Physical != nil && run.Rounds[index-1].Status == "completed" && run.Rounds[index-1].Scope != nil && *run.Rounds[index-1].Scope == *round.Scope {
				round.Physical.IdleMS = upstreamCacheProbeIdle(run.Rounds[index-1].Physical, round.Physical)
			}
		}
		cancel()
		run.Rounds[index] = round
		if index > 0 && round.Status == "completed" {
			run.ObservedWarmRounds++
		}
		notify()
		if round.Status != "completed" {
			run.Status, run.Reason = round.Status, round.Reason
			break
		}
	}
	// Recheck after the last progress event as well. Publishing three historical
	// observations does not authorize a comparison for a changed configuration.
	if run.Status == "running" {
		finalCtx, cancel := context.WithTimeout(ctx, time.Duration(input.TimeoutSeconds)*time.Second)
		runtime := &upstreamCacheProbeRuntime{service: s, accountID: accountID, model: input.Model, fingerprint: fingerprint, nativeWS: nativeWS}
		_, err := runtime.currentAccount(finalCtx)
		cancel()
		if ctx.Err() != nil {
			run.Status, run.Reason = "stopped", "canceled"
		} else if err != nil {
			run.Status, run.Reason = "stopped", runtime.reason
		}
	}
	switch run.Reason {
	case "route_changed":
		run.RouteContinuity = "changed"
	case "account_unavailable", "scope_or_identity_unconfirmed", "additional_send_blocked":
		run.RouteContinuity = "unconfirmed"
	}
	finished := time.Now().UTC()
	run.FinishedAt, run.Verdict = &finished, "insufficient"
	if len(run.Rounds) > 0 && run.Rounds[0].Status == "completed" && run.Rounds[0].Cache.ReadTokens != nil {
		run.ColdBaseline = "zero_read_observed"
		if *run.Rounds[0].Cache.ReadTokens != 0 {
			run.ColdBaseline = "cold_not_confirmed"
		}
	}
	hits := 0
	run.ObservedWarmRounds = 0
	var inputTokens, readTokens int64
	for index, round := range run.Rounds {
		if index == 0 {
			continue
		}
		if round.Status == "completed" {
			run.ObservedWarmRounds++
			inputTokens += *round.Cache.InputTokens
			readTokens += *round.Cache.ReadTokens
			if *round.Cache.Hit {
				hits++
			}
		}
	}
	if run.Status == "running" && len(run.Rounds) == len(input.IntervalsMS)+1 && run.ObservedWarmRounds == len(input.IntervalsMS) {
		run.Status, run.Reason, run.Verdict = "completed", "completed_observations", "no_hit_observed"
		if hits > 0 {
			run.Verdict = "hit_observed"
		}
		requestRate, tokenRate := float64(hits)/float64(run.ObservedWarmRounds), float64(readTokens)/float64(inputTokens)
		run.RequestHitRate, run.TokenHitRate = &requestRate, &tokenRate
	}
	run.Reuse = upstreamCacheProbeReuse(run)
	if run.Status == "completed" {
		run.route = observedRoute
	}
	notify()
	return run, nil
}

func upstreamCacheProbeWait(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if delay == 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func observeUpstreamCacheProbeEvent(ctx context.Context, data []byte, chat bool) {
	if runtime, _ := ctx.Value(upstreamCacheProbeKey{}).(*upstreamCacheProbeRuntime); runtime != nil {
		if chat {
			requesttiming.ChatContent(ctx, data, true)
		} else {
			if requesttiming.Content(ctx, data) {
				requesttiming.Output(ctx, false, false, timingTerminal(gjson.GetBytes(data, "type").String()))
			}
		}
	}
}
