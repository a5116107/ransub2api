package service

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/stretchr/testify/require"
)

func TestQualityGeminiBehaviorOptInPreservesLegacyReader(t *testing.T) {
	account, _, rule, at := qualityScopeFixture()
	account.Platform = PlatformGemini
	account.Credentials["model_mapping"] = map[string]any{"public-model": "gemini-3-pro-preview"}
	request, err := http.NewRequest(http.MethodPost, "https://fixture.invalid/v1beta/models/gemini-3-pro-preview:streamGenerateContent?alt=sse", nil)
	require.NoError(t, err)
	scope := availabilityScopeForRequest(request, []byte(`{"contents":[{"role":"user","parts":[{"text":"fixture"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"low"}}}`))
	require.NotNil(t, scope)
	rule.Samples[0].PelicanConfig.AvailabilityResult.Scope = scope
	rule.Samples[0].PelicanConfig.QualityMeasurement.Scope = scope
	legacy := AssessQualityScopeEvidence(account, *scope, []QualityEvidenceRule{rule}, at, false)
	require.Equal(t, "unknown", legacy.Status)
	require.Equal(t, "scope_unconfirmed", legacy.Reason)
	current := AssessModelBehaviorQualityEvidence(account, *scope, []QualityEvidenceRule{rule}, at, false)
	require.Equal(t, "pass", current.Status, "evidence=%+v rules=%+v mapped=%s", current, current.Rules, AvailabilityModelForAccount(account, rule.Plan.ModelID))
	require.Equal(t, "unknown", current.ModelIdentity)
	joint := AssessModelBehaviorScopeEvidence(account, *scope, current, nil, at)
	require.Equal(t, "unknown", joint.Status)
	require.Equal(t, "fingerprint_not_confirmed", joint.Reason)
	for _, name := range []string{"model", "protocol", "stream", "thinking", "options"} {
		t.Run(name, func(t *testing.T) {
			other := *scope
			switch name {
			case "model":
				other.Model = "gemini-3-flash-preview"
			case "protocol":
				other.Protocol = "responses_http"
			case "stream":
				other.Stream = false
			case "thinking":
				other.ReasoningEffort = "high"
			case "options":
				other.ProtocolOptions = ""
			}
			require.NotEqual(t, "pass", AssessModelBehaviorQualityEvidence(account, other, []QualityEvidenceRule{rule}, at, false).Status)
		})
	}
}

func TestQualityMessagesBehaviorOptInPreservesLegacyReader(t *testing.T) {
	account, _, rule, at := qualityScopeFixture()
	account.Platform = PlatformAnthropic
	account.Credentials["model_mapping"] = map[string]any{"public-model": "claude-sonnet-4-6"}
	request, err := http.NewRequest(http.MethodPost, "https://fixture.invalid/v1/messages?beta=true", nil)
	require.NoError(t, err)
	request.Header.Set("Anthropic-Version", "2023-06-01")
	scope := availabilityScopeForRequest(request, []byte(`{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"fixture"}],"stream":true,"thinking":{"type":"enabled","budget_tokens":2048},"output_config":{"effort":"high"}}`))
	require.NotNil(t, scope)
	rule.Samples[0].PelicanConfig.AvailabilityResult.Scope = scope
	rule.Samples[0].PelicanConfig.QualityMeasurement.Scope = scope
	legacy := AssessQualityScopeEvidence(account, *scope, []QualityEvidenceRule{rule}, at, false)
	require.Equal(t, "unknown", legacy.Status)
	require.Equal(t, "scope_unconfirmed", legacy.Reason)
	current := AssessModelBehaviorQualityEvidence(account, *scope, []QualityEvidenceRule{rule}, at, false)
	require.Equal(t, "pass", current.Status)
	require.Equal(t, "unknown", current.ModelIdentity)
	otherProtocol := AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Model: scope.Model, Stream: true, ServiceTier: "unspecified", ReasoningEffort: "high", Capability: "text"}
	legacyOther := AssessQualityScopeEvidence(account, otherProtocol, []QualityEvidenceRule{rule}, at, false)
	require.Zero(t, legacyOther.OtherScopeRules, "the legacy reader must not discard an unsupported native sample as a confirmed other scope")
	require.Equal(t, 1, legacyOther.RuleCount)
	currentOther := AssessModelBehaviorQualityEvidence(account, otherProtocol, []QualityEvidenceRule{rule}, at, false)
	require.Equal(t, 1, currentOther.OtherScopeRules, "only the opted-in reader can recognize the native sample as a separate scope")
	for _, name := range []string{"version", "tier", "effort", "budget_without_thinking", "budget_disabled", "budget_missing", "summary", "verbosity", "encrypted", "capability", "connection", "options_missing", "options_uppercase", "options_short", "options_nonhex", "model_space"} {
		t.Run(name, func(t *testing.T) {
			other := *scope
			switch name {
			case "version":
				other.Version++
			case "tier":
				other.ServiceTier = "priority"
			case "effort":
				other.ReasoningEffort = "none"
			case "budget_without_thinking":
				other.ThinkingMode = ""
			case "budget_disabled":
				other.ThinkingMode = "disabled"
			case "budget_missing":
				other.ThinkingBudget = 0
			case "summary":
				other.ReasoningSummary = "auto"
			case "verbosity":
				other.TextVerbosity = "low"
			case "encrypted":
				other.IncludeEncryptedContent = true
			case "capability":
				other.Capability = "client_function"
			case "connection":
				other.ConnectionScope = "private-grant"
			case "options_missing":
				other.ProtocolOptions = ""
			case "options_uppercase":
				other.ProtocolOptions = "ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789"
			case "options_short":
				other.ProtocolOptions = "abcdef"
			case "options_nonhex":
				other.ProtocolOptions = "not-hexadecimal"
			case "model_space":
				other.Model = "not a wire model"
			}
			require.False(t, availabilityEvidenceScopeShapeKnown(other))
			require.Equal(t, "unknown", AssessModelBehaviorQualityEvidence(account, other, []QualityEvidenceRule{rule}, at, false).Status)
		})
	}
	for _, mode := range []string{"", "adaptive", "disabled"} {
		other := *scope
		other.ThinkingMode, other.ThinkingBudget = mode, 0
		require.True(t, availabilityEvidenceScopeShapeKnown(other))
		require.Equal(t, "unknown", AssessModelBehaviorQualityEvidence(account, other, []QualityEvidenceRule{rule}, at, false).Status, "a supported but different thinking mode still cannot reuse the observation")
	}
}

func TestQualityMessagesSpeedRulesAreIndependent(t *testing.T) {
	account, _, rule, at := qualityScopeFixture()
	account.Platform = PlatformAnthropic
	account.Credentials["model_mapping"] = map[string]any{"public-model": "claude-sonnet-4-6"}
	request := httptest.NewRequest(http.MethodPost, "https://fixture.invalid/v1/messages", nil)
	request.Header.Set("Anthropic-Version", "2023-06-01")
	scope := availabilityScopeForRequest(request, []byte(`{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"sample"}],"stream":true,"speed":"fast"}`))
	require.NotNil(t, scope)
	rule.Plan.PelicanConfig.MessagesSpeed = "fast"
	rule.Samples[0].PelicanConfig.MessagesSpeed = "fast"
	rule.Samples[0].PelicanConfig.AvailabilityResult.Scope, rule.Samples[0].PelicanConfig.QualityMeasurement.Scope = scope, scope
	rule.Samples[0].PelicanConfig.QualityMeasurement.PolicyHash = qualityMeasurementPolicyHash(rule.Samples[0].PelicanConfig)
	other := rule
	otherPlan := *rule.Plan
	otherConfig := *otherPlan.PelicanConfig
	otherConfig.MessagesSpeed = "standard"
	otherPlan.ID, otherPlan.PelicanConfig = otherPlan.ID+1, &otherConfig
	other.Plan, other.Samples = &otherPlan, nil
	actual := AssessModelBehaviorQualityEvidence(account, *scope, []QualityEvidenceRule{rule, other}, at, false)
	require.Equal(t, "pass", actual.Status)
	require.Equal(t, 1, actual.OtherScopeRules)
	require.Equal(t, 1, actual.RuleCount)
	legacy := qualityMeasurementHash([]any{qualityMeasurementVersion, otherConfig.Quality, otherConfig.ModelIDs, otherConfig.ParallelCount})
	otherConfig.MessagesSpeed = ""
	require.Equal(t, legacy, qualityMeasurementPolicyHash(&otherConfig), "omitted speed preserves the historical policy hash byte-for-byte")
	rule.Samples[0].PelicanConfig.MessagesSpeed = "standard"
	require.NotEqual(t, "pass", AssessModelBehaviorQualityEvidence(account, *scope, []QualityEvidenceRule{rule}, at, false).Status)
}

func TestMessagesSpeedQualityPhysicalHTTP(t *testing.T) {
	for _, speed := range []string{"standard", "fast"} {
		t.Run(speed, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var body map[string]any
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				require.Equal(t, speed, body["speed"])
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"role\":\"assistant\",\"usage\":{\"input_tokens\":4}}}\n\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"21\"}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\ndata: {\"type\":\"message_stop\"}\n\n")
			}))
			t.Cleanup(server.Close)
			svc, budget := cacheProbeHTTPFixture(server.Client().Do)
			account := assertions.Type[*upstreamCacheProbeRepo](t, svc.accountRepo).account
			account.Platform = PlatformAnthropic
			account.Credentials = map[string]any{"api_key": "speed-fixture", "base_url": server.URL, "model_mapping": map[string]any{"public-model": "claude-sonnet-4-6"}}
			cfg := &PelicanTestConfig{QuestionKind: "candy", Prompt: "bounded question", ReasoningEffort: "high", ParallelCount: 1, MessagesSpeed: speed}
			result, err := svc.RunPelicanBackground(t.Context(), account.ID, "public-model", cfg)
			require.NoError(t, err)
			require.Equal(t, "success", result.Status)
			require.Equal(t, 1, calls)
			require.Equal(t, speed, result.PelicanConfig.AvailabilityResult.Scope.Speed)
			require.Equal(t, 6, result.PelicanConfig.AvailabilityResult.Scope.Version)
			require.Len(t, budget.usages, 1)
			require.EqualValues(t, 7, budget.usages[0].Tokens)
			require.True(t, budget.usages[0].Reported)
			// Grading is unchanged: reuse its existing isolated known-grader
			// fixture, while the transport/usage/private binding above is real.
			plan, graded := qualityMeasurementFixture()
			cfg.Quality = plan.PelicanConfig.Quality
			cfg.Quality.EvidenceValidForSeconds = 300
			plan.PelicanConfig, plan.AccountID = result.PelicanConfig, account.ID
			result.PelicanConfig.Quality, result.QualityJudgment = cfg.Quality, graded.QualityJudgment
			recordQualityMeasurement(plan, result)
			require.NotNil(t, result.QualityRouteEvidence)
			require.True(t, result.QualityRouteEvidence.MatchesResult(result))
			valid := AssessQualityMeasurementValidity(result, plan.UpdatedAt, true, result.FinishedAt.Add(time.Second))
			require.Equal(t, "within_window", valid.Status)
		})
	}
}

func qualityScopeFixture() (*Account, AvailabilityRequestScope, QualityEvidenceRule, time.Time) {
	plan, sample := qualityMeasurementFixture()
	plan.ID, plan.AccountID, plan.ModelID, plan.Enabled = 12, 7, "public-model", true
	plan.PelicanConfig.Quality.EvidenceValidForSeconds = 300
	scope := AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Model: "wire-model", Stream: true, ServiceTier: "priority", ReasoningEffort: "high", Capability: "text"}
	plan.PelicanConfig.AvailabilityResult.Scope = &scope
	sample.ID, sample.PlanID = 21, plan.ID
	recordQualityMeasurement(plan, sample)
	at := sample.FinishedAt.Add(time.Second)
	sample.QualityMeasurementValidity = AssessQualityMeasurementValidity(sample, plan.UpdatedAt, true, at)
	sample.QualityMeasurementValidity.Round = &QualityMeasurementRoundValidity{Status: "latest_complete", Reason: "latest_complete"}
	sample.QualityMeasurementValidity.Route = &QualityMeasurementRouteValidity{Status: "matching", Reason: "route_matches"}
	sample.QualityMeasurementValidity.Fault = &QualityMeasurementFaultValidity{Status: "unchanged", Reason: "no_new_registered_fault"}
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"public-model": "wire-model"}}}
	return account, scope, QualityEvidenceRule{Plan: plan, Samples: []*ScheduledTestResult{sample}}, at
}

func TestQualityReportedModelDoesNotAuthorizeOrReplaceAnswerEvidence(t *testing.T) {
	for _, declaration := range []string{"match", "mismatch", "unknown"} {
		for _, answer := range []string{"pass", "fail", "unknown"} {
			t.Run(declaration+"/"+answer, func(t *testing.T) {
				account, scope, rule, at := qualityScopeFixture()
				sample := rule.Samples[0]
				measurement := sample.PelicanConfig.QualityMeasurement
				measurement.Dimensions["reported_model"] = QualityDimensionMeasurement{Status: "unknown", Reason: "model_declaration_not_observed"}
				switch declaration {
				case "match":
					measurement.Dimensions["reported_model"] = measuredQualityDimension("pass", "upstream_model_matches_request", 1)
				case "mismatch":
					measurement.Dimensions["reported_model"] = measuredQualityDimension("fail", "upstream_model_differs_from_request", 0)
				}
				switch answer {
				case "fail":
					measurement.Dimensions["answer_correctness"] = measuredQualityDimension("fail", "graded_incorrect", 0)
				case "unknown":
					measurement.Dimensions["answer_correctness"] = QualityDimensionMeasurement{Status: "unknown", Reason: "grading_inconclusive"}
				}
				out := AssessQualityScopeEvidence(account, scope, []QualityEvidenceRule{rule}, at, false)
				require.Equal(t, answer, out.Status, "declarations are diagnostic; the existing answer evidence contract remains authoritative")
				require.Equal(t, "unknown", out.ModelIdentity)
			})
		}
	}
}

func TestQualityScopeEvidenceConservativeIntersection(t *testing.T) {
	for _, scenario := range []string{"pass", "incorrect", "expired", "paused", "rule-changed", "running", "partial-round", "route-changed", "new-fault", "wrong-scope", "unknown-sample", "other-model", "invalid-plan", "wrong-plan", "duplicate-rule", "duplicate-sample", "future-read", "limited", "absent-account", "not-configured"} {
		t.Run(scenario, func(t *testing.T) {
			account, scope, rule, at := qualityScopeFixture()
			rules := []QualityEvidenceRule{rule}
			sample := rule.Samples[0]
			want := "unknown"
			switch scenario {
			case "pass":
				want = "pass"
			case "incorrect":
				sample.PelicanConfig.QualityMeasurement.Dimensions["answer_correctness"] = measuredQualityDimension("fail", "graded_incorrect", 0)
				want = "fail"
			case "expired":
				at = *sample.PelicanConfig.QualityMeasurement.ValidUntil
			case "paused":
				rule.Plan.Enabled = false
			case "rule-changed":
				rule.Plan.UpdatedAt = rule.Plan.UpdatedAt.Add(time.Second)
			case "running", "partial-round":
				sample.QualityMeasurementValidity.Round.Status = scenario
			case "route-changed":
				sample.QualityMeasurementValidity.Route.Status = "changed"
			case "new-fault":
				sample.QualityMeasurementValidity.Fault.Status = "invalidated"
			case "wrong-scope":
				scope.ReasoningEffort = "low"
			case "unknown-sample":
				rules[0].Samples = append(rules[0].Samples, nil)
			case "other-model":
				scope.Model = "another-model"
			case "invalid-plan":
				rule.Plan.AccountID++
			case "wrong-plan":
				sample.PlanID++
			case "duplicate-rule":
				rules = append(rules, rule)
			case "duplicate-sample":
				rules[0].Samples = append(rules[0].Samples, sample)
			case "future-read":
				sample.QualityMeasurementValidity.EvaluatedAt = at.Add(time.Second)
			case "absent-account":
				account = nil
			case "not-configured":
				rules, want = nil, "not_configured"
			}
			out := AssessQualityScopeEvidence(account, scope, rules, at, scenario == "limited")
			require.Equal(t, want, out.Status)
			require.Equal(t, "unknown", out.ModelIdentity)
			require.Equal(t, at, out.EvaluatedAt)
			if scenario == "pass" {
				require.Equal(t, 1, out.ConfirmedRules)
				require.Equal(t, 1, out.ValidSamples)
				require.Equal(t, sample.PelicanConfig.QualityMeasurement.ValidUntil, out.ValidUntil)
			}
		})
	}
}

func TestQualityScopeEvidenceMultipleRulesAndOptions(t *testing.T) {
	for _, scenario := range []string{"all-pass", "one-fails", "one-unknown", "one-paused", "other-scope", "other-model", "state-probe", "min-expiry", "stream", "protocol", "tier", "effort", "summary", "verbosity", "encrypted"} {
		t.Run(scenario, func(t *testing.T) {
			account, scope, first, at := qualityScopeFixture()
			_, _, second, _ := qualityScopeFixture()
			second.Plan.ID++
			second.Samples[0].PlanID = second.Plan.ID
			second.Samples[0].QualityMeasurementValidity.EvaluatedAt = at
			want := "unknown"
			switch scenario {
			case "all-pass", "min-expiry":
				want = "pass"
			case "one-fails":
				second.Samples[0].PelicanConfig.QualityMeasurement.Dimensions["answer_correctness"] = measuredQualityDimension("fail", "graded_incorrect", 0)
				want = "fail"
			case "one-unknown":
				second.Samples[0].QualityMeasurementValidity.Fault.Status = "unknown"
			case "one-paused":
				second.Plan.Enabled = false
			case "other-scope":
				second.Samples[0].PelicanConfig.QualityMeasurement.Scope.ServiceTier = "default"
				want = "pass"
			case "other-model":
				second.Plan.ModelID = "another-model"
				want = "pass"
			case "state-probe":
				second.Plan.PelicanConfig.QuestionKind = OpenAICodexStateProbeQuestionKind
				want = "pass"
			case "stream":
				scope.Stream = false
			case "protocol":
				scope.Protocol = "responses_ws_v2"
			case "tier":
				scope.ServiceTier = "default"
			case "effort":
				scope.ReasoningEffort = "low"
			case "summary":
				scope.Version, scope.ReasoningSummary = 3, "auto"
			case "verbosity":
				scope.Version, scope.TextVerbosity = 4, "high"
			case "encrypted":
				scope.Version, scope.IncludeEncryptedContent = 3, true
			}
			out := AssessQualityScopeEvidence(account, scope, []QualityEvidenceRule{first, second}, at, false)
			require.Equal(t, want, out.Status)
			if scenario == "min-expiry" {
				require.Equal(t, first.Samples[0].PelicanConfig.QualityMeasurement.ValidUntil, out.ValidUntil)
			}
			require.Equal(t, "unknown", out.ModelIdentity)
		})
	}
}

func TestQualityScopeEvidenceAllRulesAndScopes(t *testing.T) {
	account, scope, first, at := qualityScopeFixture()
	_, _, second, _ := qualityScopeFixture()
	second.Plan.ID++
	second.Samples[0].ID++
	second.Samples[0].PlanID = second.Plan.ID
	second.Samples[0].QualityMeasurementValidity.EvaluatedAt = at
	for _, status := range []string{"pass", "fail", "unknown"} {
		t.Run(status, func(t *testing.T) {
			second.Samples[0].PelicanConfig.QualityMeasurement.Dimensions["answer_correctness"] = measuredQualityDimension(status, map[string]string{"pass": "graded_correct", "fail": "graded_incorrect", "unknown": "grading_not_observed"}[status], map[string]float64{"pass": 1}[status])
			out := AssessQualityScopeEvidence(account, scope, []QualityEvidenceRule{first, second}, at, false)
			require.Equal(t, status, out.Status, "one passing rule must not conceal another configured rule")
			require.Equal(t, 2, out.RuleCount)
		})
	}
	second.Samples[0].PelicanConfig.QualityMeasurement.Scope.ReasoningEffort = "low"
	out := AssessQualityScopeEvidence(account, scope, []QualityEvidenceRule{first, second}, at, false)
	require.Equal(t, "pass", out.Status, "a confirmed different actual scope must not borrow or veto this scope's answer")
	require.Equal(t, 1, out.OtherScopeRules)
	second.Samples[0].QualityMeasurementValidity.Route.Status = "changed"
	out = AssessQualityScopeEvidence(account, scope, []QualityEvidenceRule{first, second}, at, false)
	require.Equal(t, "unknown", out.Status, "changed routes cannot certify a different scope")
}

func TestQualityScopeEvidenceMultipleModelsKeepExactDenominator(t *testing.T) {
	account, scope, rule, at := qualityScopeFixture()
	rule.Plan.PelicanConfig.ModelIDs = []string{"public-model", "other-model"}
	first := rule.Samples[0]
	recordQualityMeasurement(rule.Plan, first)
	second := *first
	second.ID++
	cfg, probe := *first.PelicanConfig, *first.PelicanConfig.AvailabilityResult
	other := scope
	other.Model = "other-model"
	probe.Scope, cfg.ModelID, cfg.AvailabilityResult = &other, "other-model", &probe
	second.PelicanConfig = &cfg
	recordQualityMeasurement(rule.Plan, &second)
	rule.Samples = append(rule.Samples, &second)
	for _, sample := range rule.Samples {
		sample.QualityMeasurementValidity = AssessQualityMeasurementValidity(sample, rule.Plan.UpdatedAt, true, at)
		sample.QualityMeasurementValidity.Round = &QualityMeasurementRoundValidity{Status: "latest_complete"}
		sample.QualityMeasurementValidity.Route = &QualityMeasurementRouteValidity{Status: "matching"}
		sample.QualityMeasurementValidity.Fault = &QualityMeasurementFaultValidity{Status: "unchanged"}
	}
	out := AssessQualityScopeEvidence(account, scope, []QualityEvidenceRule{rule}, at, false)
	require.Equal(t, "pass", out.Status)
	require.Equal(t, 1, out.Samples, "a different configured model must not pollute the requested model's denominator")
	require.Equal(t, 1, out.ValidSamples)
}
