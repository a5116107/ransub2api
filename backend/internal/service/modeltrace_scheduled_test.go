//go:build unit

package service

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/modeltrace"
	"github.com/stretchr/testify/require"
)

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
	for _, name := range []string{"scope_missing", "scope_model", "scope_unknown", "future_finish", "samples_missing", "sample_failed", "sample_model", "sample_environment", "rule_paused", "rule_changed", "bank_changed", "disagreement", "deferred", "historical_only", "analysis_incomplete", "identity_claim", "route_changed"} {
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
				copy.PelicanConfig.ModelTrace.Version = 2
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
