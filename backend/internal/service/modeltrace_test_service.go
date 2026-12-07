package service

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/modeltrace"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/gin-gonic/gin"
)

type modelTraceContextKey struct{}

type modelTraceRoundKey struct{}

// A diagnostic round owns one configured route. This private fingerprint is
// never an API field or an identity verdict about the provider's actual model.
type modelTraceRound struct {
	service     *AccountTestService
	accountID   int64
	model       string
	mappedModel string
	fingerprint [32]byte
	environment modelTraceEnvironment
	reason      atomic.Pointer[string]
	scheduled   bool
	nativeWS    bool
	stopOnError bool
	admitted    atomic.Bool
}

func (r *modelTraceRound) changed(reason string) error {
	r.reason.CompareAndSwap(nil, &reason)
	return errors.New("ModelTrace route changed or is unconfirmed")
}

func validateModelTraceRoundAccount(ctx context.Context, account *Account) error {
	round, _ := ctx.Value(modelTraceRoundKey{}).(*modelTraceRound)
	if round == nil {
		return nil
	}
	if round.reason.Load() != nil {
		return errors.New("ModelTrace round is no longer current")
	}
	if account == nil {
		return round.changed("account_unavailable")
	}
	if account.ID != round.accountID || AccountRouteFingerprint(account) != round.fingerprint || account.GetMappedModel(round.model) != round.mappedModel {
		return round.changed("route_changed")
	}
	if round.nativeWS != round.service.modelTraceUsesWS(account) {
		return round.changed("route_changed")
	}
	environment, err := modelTraceEnvironmentForAccount(account, round.model)
	if err != nil || environment != round.environment {
		return round.changed("route_changed")
	}
	return nil
}

func (s *AccountTestService) modelTraceUsesWS(account *Account) bool {
	return account != nil && account.Type == AccountTypeAPIKey && account.IsOpenAI() && s.openaiGatewayService != nil &&
		s.openaiGatewayService.getOpenAIWSProtocolResolver().Resolve(account).Transport == OpenAIUpstreamTransportResponsesWebsocketV2
}

// Run at the native frame handoff before the generation budget/slot is taken.
// Reuse the original handshake identity and scope parser, not a prepared green.
func validateModelTraceWSRequest(ctx context.Context, account *Account, binding *openAIWSTurnBinding, payload any) error {
	round, _ := ctx.Value(modelTraceRoundKey{}).(*modelTraceRound)
	if round == nil {
		return nil
	}
	if !round.nativeWS || binding == nil || binding.availability == nil {
		return round.changed("route_unconfirmed")
	}
	current, err := round.service.accountRepo.GetByID(ctx, round.accountID)
	if err != nil || current == nil {
		return round.changed("account_unavailable")
	}
	if err = validateModelTraceRoundAccount(ctx, current); err != nil {
		return err
	}
	scope := binding.availability.scope(account, payload)
	route := binding.availability.route
	if scope == nil || scope.Protocol != "responses_ws_v2" || scope.Model != round.mappedModel || scope.Capability != "text" || scope.ConnectionScope != "" ||
		route == nil || route.AccountID != round.accountID || route.Fingerprint != hex.EncodeToString(round.fingerprint[:]) {
		return round.changed("route_unconfirmed")
	}
	var raw []byte
	switch value := payload.(type) {
	case openAIWSPreparedJSON:
		raw = value
	default:
		raw, err = json.Marshal(payload)
		if err != nil {
			return round.changed("route_unconfirmed")
		}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || string(fields["max_output_tokens"]) != "4096" {
		return round.changed("environment_modified")
	}
	for _, key := range []string{"instructions", "tools", "tool_choice", "temperature", "previous_response_id", "generate"} {
		if _, exists := fields[key]; exists {
			return round.changed("environment_modified")
		}
	}
	return nil
}

func validateModelTraceRoundEgress(request *http.Request, account *Account, proxy string) error {
	round, _ := request.Context().Value(modelTraceRoundKey{}).(*modelTraceRound)
	if round == nil {
		return nil
	}
	if err := validateModelTraceRoundAccount(request.Context(), account); err != nil {
		return err
	}
	// Check current configuration again at the native HTTP handoff, rather than
	// trusting the earlier row used to build the request. OAuth refresh remains
	// the native adapter's responsibility; it is not proof of a fixed API key.
	current, err := round.service.accountRepo.GetByID(request.Context(), round.accountID)
	if err != nil || current == nil {
		return round.changed("account_unavailable")
	}
	if err := validateModelTraceRoundAccount(request.Context(), current); err != nil {
		return err
	}
	expectedProxy := ""
	if current.Proxy != nil {
		expectedProxy = current.Proxy.URL()
	}
	if proxy != expectedProxy {
		return round.changed("route_unconfirmed")
	}
	return nil
}

// A fingerprint ranking is diagnostic evidence, never a verified identity or
// an automatic-product eligibility grant. Missing dimensions stay explicit.
type ModelTraceAssessment struct {
	Version            int    `json:"version"`
	State              string `json:"state"`
	Reason             string `json:"reason"`
	LibraryCoverage    string `json:"library_coverage"`
	CandidateAlignment string `json:"candidate_alignment"`
	RouteContinuity    string `json:"route_continuity"`
	Identity           string `json:"identity"`
	Dispatchable       bool   `json:"dispatchable"`
	MappedModel        string `json:"mapped_model"`
}

type modelTraceEnvironment struct {
	Protocol     string `json:"protocol"`
	SystemPrompt string `json:"system_prompt"`
	OAuth        bool   `json:"oauth"`
}

type ModelTraceSample struct {
	route          *QualityRouteEvidence
	observedAt     time.Time
	budgetAdmitted bool
	Scope          *AvailabilityRequestScope    `json:"scope,omitempty"`
	BudgetDeferral *MonitoringProbeBudgetDenial `json:"budget_deferral,omitempty"`
	Challenge      modeltrace.Challenge         `json:"challenge"`
	Text           string                       `json:"text"`
	MappedModel    string                       `json:"mapped_model"`
	Environment    modelTraceEnvironment        `json:"environment"`
	ParsedNumbers  int                          `json:"parsed_numbers"`
	MinimumNumbers int                          `json:"minimum_numbers"`
	Accepted       bool                         `json:"accepted"`
	Error          string                       `json:"error,omitempty"`
	Analysis       *modeltrace.Analysis         `json:"analysis,omitempty"`
	StartedAt      time.Time                    `json:"started_at"`
	LatencyMs      int64                        `json:"latency_ms"`
}

type ModelTraceResult struct {
	route           *QualityRouteEvidence
	budgetAdmitted  bool
	RuleVersion     *time.Time                   `json:"rule_version,omitempty"`
	ValidForSeconds int                          `json:"valid_for_seconds,omitempty"`
	ObservedAt      *time.Time                   `json:"observed_at,omitempty"`
	FinishedAt      *time.Time                   `json:"finished_at,omitempty"`
	Scope           *AvailabilityRequestScope    `json:"scope,omitempty"`
	BudgetDeferral  *MonitoringProbeBudgetDenial `json:"budget_deferral,omitempty"`
	RequestedModel  string                       `json:"requested_model"`
	ReasoningEffort string                       `json:"reasoning_effort"`
	Bank            modeltrace.Metadata          `json:"bank"`
	Samples         []ModelTraceSample           `json:"samples"`
	Analysis        *modeltrace.Analysis         `json:"analysis,omitempty"`
	Status          string                       `json:"status"`
	Disagreement    bool                         `json:"disagreement"`
	CreatedAt       time.Time                    `json:"created_at"`
	Assessment      *ModelTraceAssessment        `json:"assessment,omitempty"`
}

func modelTraceEnvironmentForAccount(account *Account, model string) (modelTraceEnvironment, error) {
	unsupported := func() (modelTraceEnvironment, error) {
		return modelTraceEnvironment{}, infraerrors.BadRequest("MODELTRACE_UNSUPPORTED", "ModelTrace requires a native OpenAI/Anthropic text account or a Gemini fixed API-key text account; Excel/BPS, Prism, Agent Identity, Gemini OAuth, shadow and service routes are outside this diagnostic scope")
	}
	if account == nil || account.IsSyntheticUITest() || account.IsCredentialShadow() || account.IsBedrock() || (account.Type != AccountTypeAPIKey && !account.IsOAuth()) {
		return unsupported()
	}
	environment := modelTraceEnvironment{OAuth: account.IsOAuth(), SystemPrompt: "none"}
	switch account.Platform {
	case PlatformOpenAI:
		if account.IsExcelOAuth() || account.IsExcelBPSEnabled() || account.IsPrismBrowserEnabledForModel(model) || account.IsOpenAIAgentIdentity() || isOpenAIImageModel(account.GetMappedModel(model)) {
			return unsupported()
		}
		environment.Protocol = "responses"
		if account.IsOAuth() {
			environment.SystemPrompt = "required_responses_instructions"
		}
		if account.Type == AccountTypeAPIKey && !openai_compat.ShouldUseResponsesAPI(account.Extra) {
			environment.Protocol = "chat_completions"
			environment.SystemPrompt = "none"
		}
	case PlatformAnthropic:
		environment.Protocol = "messages"
		if account.IsOAuth() {
			environment.SystemPrompt = "required_claude_code"
		}
	case PlatformGemini:
		if account.Type != AccountTypeAPIKey || isImageGenerationModel(account.GetMappedModel(model)) || !IsSafeGeminiModelPathSegment(account.GetMappedModel(model)) {
			return unsupported()
		}
		environment.Protocol = "generate_content"
	default:
		return unsupported()
	}
	return environment, nil
}

func modelTraceReferenceCoversRoute(bank modeltrace.Metadata, mapped string, environment modelTraceEnvironment) bool {
	// Native Google transport cannot borrow a reviewed OpenAI/Claude label by
	// mapping its public alias to that label. No such Google reference exists
	// in the current pinned bank; future entries still require a bank review.
	return slices.Contains(bank.Models, mapped) && (environment.Protocol != "generate_content" || strings.HasPrefix(mapped, "gemini-"))
}

func modelTraceRequested(ctx context.Context) bool {
	_, ok := ctx.Value(modelTraceContextKey{}).(modelTraceEnvironment)
	return ok
}

// Only the new diagnostic opts into these payload changes. OAuth-required
// instructions remain in place and are disclosed with every stored sample.
func applyModelTracePayload(ctx context.Context, payload map[string]any) {
	environment, ok := ctx.Value(modelTraceContextKey{}).(modelTraceEnvironment)
	if !ok {
		return
	}
	delete(payload, "tools")
	delete(payload, "tool_choice")
	delete(payload, "temperature")
	if environment.Protocol == "messages" {
		payload["max_tokens"] = 4096
		if environment.SystemPrompt == "none" {
			delete(payload, "system")
		}
	} else if environment.Protocol == "responses" && !environment.OAuth {
		delete(payload, "instructions")
		payload["max_output_tokens"] = 4096
	} else if environment.Protocol == "generate_content" {
		delete(payload, "systemInstruction")
		delete(payload, "toolConfig")
		generation, ok := payload["generationConfig"].(map[string]any)
		if !ok {
			generation = map[string]any{}
		}
		delete(generation, "temperature")
		delete(generation, "topP")
		delete(generation, "topK")
		generation["maxOutputTokens"] = 4096
		payload["generationConfig"] = generation
	}
}

// TestModelTraceAccountConnection runs at most three independent prompts, with
// no attribution-driven retries, failover, recovery or scheduling decisions.
// Validation happens before committing SSE headers so normal HTTP errors work.
func (s *AccountTestService) TestModelTraceAccountConnection(c *gin.Context, accountID int64, model, effort string) error {
	var stop func()
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	result, err := s.runModelTraceRound(c.Request.Context(), accountID, model, effort, nil, func(event TestEvent) {
		if stop == nil {
			c.Header("Content-Type", "text/event-stream")
			c.Header("Cache-Control", "no-cache")
			c.Header("X-Accel-Buffering", "no")
			stop = startAccountTestSSEKeepalive(c, 10*time.Second)
		}
		s.sendEvent(c, event)
	})
	if err != nil {
		return err
	}
	s.sendEvent(c, TestEvent{Type: "modeltrace_complete", Data: result, Success: true})
	return c.Request.Context().Err()
}

// The manual SSE endpoint and native scheduled runner share the same sampler,
// account fence and v6 analysis. Scheduling does not create another detector.
func (s *AccountTestService) runModelTraceRound(ctx context.Context, accountID int64, model, effort string, settings *ModelTraceProbeSettings, emit func(TestEvent)) (*ModelTraceResult, error) {
	scheduled := settings != nil
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return nil, err
	}
	environment, err := modelTraceEnvironmentForAccount(account, model)
	if err != nil {
		return nil, err
	}
	if scheduled && s.modelTraceScheduledUnsupported(account, settings) {
		return nil, infraerrors.BadRequest("MODELTRACE_SCHEDULE_UNSUPPORTED", "scheduled ModelTrace requires a native fixed API-key text route")
	}
	round := &modelTraceRound{service: s, accountID: accountID, model: model, mappedModel: account.GetMappedModel(model), fingerprint: AccountRouteFingerprint(account), environment: environment, scheduled: scheduled, nativeWS: s.modelTraceUsesWS(account), stopOnError: scheduled && settings.Version == 2}
	if _, loaded := s.modelTraceAccounts.LoadOrStore(accountID, struct{}{}); loaded {
		return nil, infraerrors.Conflict("MODELTRACE_BUSY", "A ModelTrace test is already running for this account")
	}
	defer s.modelTraceAccounts.Delete(accountID)
	challenges, err := modeltrace.Challenges()
	if err != nil {
		return nil, err
	}
	bank, err := modeltrace.BankMetadata()
	if err != nil {
		return nil, err
	}
	if scheduled && !modelTraceReferenceCoversRoute(bank, round.mappedModel, environment) {
		result := &ModelTraceResult{RequestedModel: model, ReasoningEffort: effort, Bank: bank, CreatedAt: time.Now(), Status: "insufficient"}
		assessModelTraceResult(result, round)
		result.Assessment.Reason = "model_not_in_bank"
		return result, nil
	}
	result := ModelTraceResult{RequestedModel: model, ReasoningEffort: effort, Bank: bank, CreatedAt: time.Now(), Status: "insufficient"}
	if emit != nil {
		emit(TestEvent{Type: "modeltrace_start", Data: gin.H{"challenges": challenges, "bank": bank}})
	}
	roundCtx := context.WithValue(ctx, modelTraceRoundKey{}, round)
	err = runModelTraceSamples(roundCtx, challenges, func(ctx context.Context, challenge modeltrace.Challenge) ModelTraceSample {
		return s.runModelTraceSample(ctx, accountID, model, effort, challenge)
	}, func(sample ModelTraceSample) {
		result.Samples = append(result.Samples, sample)
		result.budgetAdmitted = result.budgetAdmitted || sample.budgetAdmitted
		if emit != nil {
			emit(TestEvent{Type: "modeltrace_sample", Data: sample})
		}
	})
	result.budgetAdmitted = result.budgetAdmitted || round.admitted.Load()
	if err != nil {
		completeModelTraceResult(&result)
		assessModelTraceResult(&result, round)
		return &result, err
	}
	// An edit after the last completed sample also invalidates this round's
	// aggregate. A failed reload never returns the earlier green assumption.
	current, loadErr := s.accountRepo.GetByID(ctx, accountID)
	if loadErr != nil {
		_ = round.changed("account_unavailable")
	} else {
		_ = validateModelTraceRoundAccount(roundCtx, current)
	}
	completeModelTraceResult(&result)
	assessModelTraceResult(&result, round)
	captureModelTraceScope(&result)
	return &result, ctx.Err()
}

func runModelTraceSamples(ctx context.Context, challenges []modeltrace.Challenge, run func(context.Context, modeltrace.Challenge) ModelTraceSample, emit func(ModelTraceSample)) error {
	for _, challenge := range challenges {
		if err := ctx.Err(); err != nil {
			return err
		}
		// The total round is bounded by three per-sample deadlines. Each sample
		// completes before the next one starts, including releasing its body.
		sampleCtx, cancel := context.WithTimeout(ctx, 240*time.Second)
		sample := run(sampleCtx, challenge)
		cancel()
		if err := ctx.Err(); err != nil {
			return err
		}
		emit(sample)
		if round, _ := ctx.Value(modelTraceRoundKey{}).(*modelTraceRound); round != nil && round.stopOnError && !sample.Accepted {
			return nil
		}
		if sample.BudgetDeferral != nil || sample.Error == "route_changed" || sample.Error == "route_unconfirmed" || sample.Error == "account_unavailable" {
			// All questions target the same account. A local refusal or lost
			// lease ends this round, rather than producing more failed samples.
			return nil
		}
	}
	return nil
}

func completeModelTraceResult(result *ModelTraceResult) {
	var outputs []modeltrace.Output
	predictions := make(map[string]bool)
	result.BudgetDeferral = nil
	for _, sample := range result.Samples {
		if sample.BudgetDeferral != nil {
			if result.BudgetDeferral == nil {
				denial := *sample.BudgetDeferral
				result.BudgetDeferral = &denial
			}
			continue
		}
		if sample.Accepted {
			outputs = append(outputs, modeltrace.Output{Text: sample.Text, ExpectedCount: sample.Challenge.ExpectedCount})
			if sample.Analysis != nil && sample.Analysis.Algorithm == modeltrace.Algorithm && sample.Analysis.Decision == "accept" && sample.Analysis.Prediction != "" {
				predictions[sample.Analysis.Prediction] = true
			}
		}
	}
	result.Analysis, _ = modeltrace.Analyze(outputs)
	result.Status = "insufficient"
	if result.Analysis != nil {
		result.Status = "partial"
		if result.Analysis.UsedOutputs == 3 {
			result.Status = "complete"
		}
	}
	result.Disagreement = len(predictions) > 1
}

func (s *AccountTestService) runModelTraceSample(ctx context.Context, accountID int64, model, effort string, challenge modeltrace.Challenge) (sample ModelTraceSample) {
	started := time.Now()
	sample = ModelTraceSample{Challenge: challenge, StartedAt: started, MinimumNumbers: modeltrace.MinimumNumbers(challenge.ExpectedCount)}
	defer func() { sample.LatencyMs = time.Since(started).Milliseconds() }()
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil || account == nil {
		_ = validateModelTraceRoundAccount(ctx, nil)
		sample.Error = "account_unavailable"
		return sample
	}
	if err := validateModelTraceRoundAccount(ctx, account); err != nil {
		sample.Error = "route_changed"
		return sample
	}
	environment, err := modelTraceEnvironmentForAccount(account, model)
	if err != nil {
		sample.Error = "unsupported"
		return sample
	}
	sample.Environment = environment
	var observation *availabilityProbeObservation
	if round, _ := ctx.Value(modelTraceRoundKey{}).(*modelTraceRound); round != nil && (round.scheduled || round.nativeWS || environment.Protocol == "generate_content") {
		observation = &availabilityProbeObservation{}
		ctx = context.WithValue(ctx, availabilityProbeSnapshotKey{}, observation)
	}
	ctx = context.WithValue(ctx, modelTraceContextKey{}, environment)
	options, _ := pelicanTestOptionsFromContext(ctx)
	options.observeOnly = true
	ctx = withPelicanTestOptions(ctx, options)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := &pelicanRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
	c, _ := gin.CreateTestContext(w)
	c.Request = (&http.Request{Header: make(http.Header)}).WithContext(ctx)
	err = s.TestPelicanAccountConnection(c, accountID, model, challenge.Prompt, effort)
	finished := time.Now().UTC()
	sample.budgetAdmitted = monitoringProbeWasAdmitted(c.Request.Context())
	if round, _ := ctx.Value(modelTraceRoundKey{}).(*modelTraceRound); round != nil && sample.budgetAdmitted {
		round.admitted.Store(true)
	}
	text, message := parsePelicanOutput(w.Body.String())
	if observation != nil {
		// A prepared header/body is only a candidate. Reuse the native
		// observer's physical request/response association before retaining it.
		probe := availabilityProbeResult(started, finished, observation, err == nil && message == "" && strings.TrimSpace(text) != "", w.overflow, ctx.Err())
		if probe.Status == "pass" && probe.AttemptCount == 1 && probe.Scope != nil && probe.Scope.ConnectionScope == "" && probe.identityRoute != nil {
			sample.Scope, sample.route, sample.observedAt = probe.Scope, probe.identityRoute, finished
		}
	}
	if round, _ := ctx.Value(modelTraceRoundKey{}).(*modelTraceRound); round != nil {
		current, reloadErr := s.accountRepo.GetByID(ctx, accountID)
		if reloadErr != nil {
			_ = round.changed("account_unavailable")
		} else {
			_ = validateModelTraceRoundAccount(ctx, current)
		}
		if reason := round.reason.Load(); reason != nil {
			sample.Error = *reason
			return sample
		}
		if round.nativeWS && (sample.Scope == nil || sample.Scope.Protocol != "responses_ws_v2") && err == nil && message == "" {
			sample.Error = "route_unconfirmed"
			return sample
		}
	}
	// SSE adapters intentionally expose only a neutral message. Recover the
	// request-owned error from the final context, never from provider strings.
	sample.BudgetDeferral = monitoringProbeDeferral(monitoringProbeLocalError(c.Request.Context()), time.Now())
	if w.overflow || len(text) > 64<<10 {
		sample.Error = "output_limit"
		if sample.BudgetDeferral != nil {
			sample.Error = "monitoring_budget_deferred"
		}
		return sample
	}
	// Only normal completion is eligible; partial output remains visible but
	// never enters the aggregate, even if it contains enough integers.
	sample.Text = text
	for _, line := range strings.Split(w.Body.String(), "\n") {
		var event TestEvent
		if data, ok := strings.CutPrefix(line, "data:"); ok && json.Unmarshal([]byte(data), &event) == nil && event.Type == "test_start" {
			sample.MappedModel = event.Model
		}
	}
	sample.ParsedNumbers = len(modeltrace.ParseNumbers(text))
	switch {
	case sample.BudgetDeferral != nil:
		sample.Error = "monitoring_budget_deferred"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		sample.Error = "timeout"
	case err != nil || message != "":
		// Do not persist provider error bodies, which may echo credentials.
		sample.Error = "generation_failed"
	case sample.ParsedNumbers < sample.MinimumNumbers:
		sample.Error = "too_few_numbers"
	default:
		sample.Analysis, err = modeltrace.Analyze([]modeltrace.Output{{Text: text, ExpectedCount: challenge.ExpectedCount}})
		if err != nil {
			sample.Error = "analysis_failed"
		} else {
			sample.Accepted = true
		}
	}
	return sample
}

func assessModelTraceResult(result *ModelTraceResult, round *modelTraceRound) {
	assessment := &ModelTraceAssessment{Version: 1, State: "unconfirmed", Reason: "fingerprint_reference_only", LibraryCoverage: "not_covered", CandidateAlignment: "not_comparable", RouteContinuity: "configuration_consistent", Identity: "unknown", MappedModel: round.mappedModel}
	result.Assessment = assessment
	if modelTraceReferenceCoversRoute(result.Bank, round.mappedModel, round.environment) {
		assessment.LibraryCoverage = "covered"
	}
	switch {
	case round.reason.Load() != nil:
		assessment.Reason = *round.reason.Load()
		assessment.RouteContinuity = "changed"
		if assessment.Reason != "route_changed" {
			assessment.RouteContinuity = "unconfirmed"
		}
		result.Analysis, result.Status = nil, "insufficient"
	case result.BudgetDeferral != nil:
		assessment.Reason = "budget_deferred"
	case result.Analysis == nil:
		assessment.Reason = "no_valid_samples"
	case result.Bank.Algorithm != modeltrace.Algorithm || result.Analysis.Algorithm != modeltrace.Algorithm:
		assessment.Reason = "algorithm_unreviewed"
	case result.Analysis.UsedOutputs != 3:
		assessment.Reason = "samples_incomplete"
	case assessment.LibraryCoverage != "covered":
		assessment.Reason = "model_not_in_bank"
	case round.environment.SystemPrompt != "none":
		assessment.Reason = "environment_modified"
	case result.Analysis.Decision != "accept" || result.Analysis.Prediction == "":
		assessment.Reason = "algorithm_unreviewed"
		if result.Analysis.Decision == "reject" {
			switch result.Analysis.RejectReason {
			case "outside_library_or_incompatible", "insufficient_margin_over_rival", "below_absolute_probability_floor":
				assessment.Reason = result.Analysis.RejectReason
			}
		}
	case result.Disagreement:
		assessment.Reason = "sample_disagreement"
	default:
		assessment.CandidateAlignment = "different"
		if result.Analysis.Prediction == round.mappedModel {
			assessment.CandidateAlignment = "matching"
		}
	}
}
