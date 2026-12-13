//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func cacheEvidenceFixture() (*ScheduledTestPlan, *ScheduledTestResult, time.Time) {
	start := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	revision := start.Add(-time.Hour)
	input := &UpstreamCacheProbeInput{Model: "fixture-model", IntervalsMS: []int{1000}, PrefixBlocks: 16, TimeoutSeconds: 10}
	cfg := &PelicanTestConfig{QuestionKind: UpstreamCacheQuestionKind, ModelID: input.Model, CacheProbe: input, ParallelCount: 1, CacheProbeEvidenceValidForSeconds: 60}
	plan := &ScheduledTestPlan{ID: 1, AccountID: 91, ModelID: input.Model, UpdatedAt: revision, Enabled: true, PelicanConfig: cfg}
	finished := start.Add(5 * time.Second)
	run := newUpstreamCacheProbeRun(plan.AccountID, *input, start)
	run.Status, run.Verdict, run.Reason, run.ColdBaseline, run.RouteContinuity, run.ObservedWarmRounds = "completed", "hit_observed", "completed_observations", "zero_read_observed", "same_configured_route", 1
	run.FinishedAt, run.RuleVersion, run.ValidForSeconds = &finished, &revision, 60
	scope := &AvailabilityRequestScope{Version: 2, Protocol: "responses_http", Stream: true, Model: input.Model, Capability: "text", ServiceTier: "unspecified", ReasoningEffort: "unspecified"}
	for i, read := range []int64{0, 1600} {
		from, to := start.Add(time.Duration(i*3)*time.Second), start.Add(time.Duration(i*3+1)*time.Second)
		inputTokens, ratio, hit := int64(2000), float64(read)/2000, read > 0
		physical := &UpstreamCacheProbePhysical{Version: 1, StartedAt: from, FinishedAt: to}
		interval := 0
		if i > 0 {
			idle := 2000.0
			physical.IdleMS, interval = &idle, 1000
		}
		run.Rounds = append(run.Rounds, UpstreamCacheProbeRound{Index: i + 1, IntervalMS: interval, StartedAt: from, FinishedAt: &to, Status: "completed", Scope: scope, Physical: physical,
			Cache: &requesttiming.CacheObservation{Status: "observed", Source: "canonical_responses_terminal_usage", Scope: "final_physical_http_responses_terminal_usage", InputTokens: &inputTokens, ReadTokens: &read, ReadRatio: &ratio, Hit: &hit}})
	}
	requestRate, tokenRate := 1.0, 0.8
	run.RequestHitRate, run.TokenHitRate = &requestRate, &tokenRate
	snapshot := *cfg
	snapshot.CacheProbeResult = run
	result := &ScheduledTestResult{ID: 2, PlanID: 1, Status: "success", StartedAt: start, FinishedAt: finished, PelicanConfig: &snapshot}
	return plan, result, start.Add(6 * time.Second)
}

func TestUpstreamCacheScheduledCurrentObservationBoundaries(t *testing.T) {
	for _, scenario := range []string{"current", "functions", "function-text", "ws", "legacy-ws", "http-usage-ws", "sql-precision", "paused", "rule", "route", "expired", "physical", "counter", "scope", "late", "future", "legacy", "missing-rule", "no-hit"} {
		t.Run(scenario, func(t *testing.T) {
			plan, result, at := cacheEvidenceFixture()
			run := result.PelicanConfig.CacheProbeResult
			route := &QualityMeasurementRouteValidity{Status: "matching", Reason: "route_matches"}
			want, reason := "unknown", "measurement_unconfirmed"
			switch scenario {
			case "current":
				want, reason = "current", "observation_current"
			case "functions", "function-text":
				run.Settings.Version, run.Settings.Capability = 3, "client_function"
				result.PelicanConfig.CacheProbe.Version, result.PelicanConfig.CacheProbe.Capability = 3, "client_function"
				if scenario == "functions" {
					for _, round := range run.Rounds {
						round.Scope.Version, round.Scope.Capability = 5, "client_function"
					}
					want, reason = "current", "observation_current"
				}
			case "ws", "legacy-ws", "http-usage-ws":
				run.Settings.Version = 2
				result.PelicanConfig.CacheProbe.Version = 2
				for i := range run.Rounds {
					run.Rounds[i].Scope.Protocol = "responses_ws_v2"
					run.Rounds[i].Cache.Scope = "physical_websocket_turn_responses_terminal_usage"
				}
				if scenario == "ws" {
					want, reason = "current", "observation_current"
				}
				if scenario == "legacy-ws" {
					run.Settings.Version, result.PelicanConfig.CacheProbe.Version = 0, 0
				}
				if scenario == "http-usage-ws" {
					run.Rounds[1].Cache.Scope = "final_physical_http_responses_terminal_usage"
				}
			case "sql-precision":
				end := result.FinishedAt.Add(300 * time.Nanosecond)
				run.FinishedAt = &end
				want, reason = "current", "observation_current"
			case "paused":
				plan.Enabled, reason = false, "rule_paused"
			case "rule":
				plan.UpdatedAt, reason = plan.UpdatedAt.Add(time.Second), "rule_changed"
			case "route":
				route.Status, route.Reason, reason = "changed", "route_changed", "route_changed"
			case "expired":
				at, reason = run.Rounds[0].Physical.FinishedAt.Add(time.Minute), "measurement_expired"
			case "physical":
				run.Rounds[0].Physical = nil
			case "counter":
				n := int64(3000)
				run.Rounds[1].Cache.ReadTokens = &n
			case "scope":
				other := *run.Rounds[1].Scope
				other.ServiceTier = "priority"
				run.Rounds[1].Scope = &other
			case "late":
				result.FinishedAt = at.Add(time.Hour)
				at, reason = result.FinishedAt, "measurement_expired"
			case "future":
				at = result.StartedAt.Add(-time.Second)
			case "legacy":
				result.PelicanConfig.CacheProbeEvidenceValidForSeconds, reason = 0, "historical_only"
			case "missing-rule":
				run.RuleVersion, reason = nil, "rule_changed"
			case "no-hit":
				zero, miss := int64(0), false
				ratio := 0.0
				run.Rounds[1].Cache.ReadTokens, run.Rounds[1].Cache.Hit, run.Rounds[1].Cache.ReadRatio = &zero, &miss, &ratio
				run.TokenHitRate, run.RequestHitRate, run.Verdict, want, reason = &ratio, &ratio, "no_hit_observed", "current", "observation_current"
			}
			got := AssessUpstreamCacheProbeValidity(result, plan.UpdatedAt, plan.Enabled, at, route)
			require.Equal(t, 2, got.Version)
			require.Equal(t, want, got.State)
			require.Equal(t, reason, got.Reason)
			require.Nil(t, run.ValidUntil, "observation lifetime is not cache TTL")
			if want == "current" || reason == "measurement_expired" {
				require.Equal(t, run.Rounds[0].Physical.FinishedAt.Add(time.Minute), *got.ValidUntil, "later warm calls and saving must not renew a cold baseline")
			}
		})
	}
}

func TestUpstreamCacheScheduledPlanConfiguration(t *testing.T) {
	var cfg PelicanTestConfig
	require.NoError(t, json.Unmarshal([]byte(`{"question_kind":"upstream_cache","parallel_count":1,"cache_probe":{"model":"fixture-model","intervals_ms":[0,1],"prefix_blocks":16,"timeout_seconds":10},"cache_probe_result":{"status":"completed","verdict":"hit_observed"}}`), &cfg))
	plan := &ScheduledTestPlan{AccountID: 91, ModelID: "fixture-model", CronExpression: "*/30 * * * *", MaxResults: 10, PelicanConfig: &cfg}
	_, err := nextPlanRun(plan, time.Now())
	require.NoError(t, err)
	raw, err := json.Marshal(plan.PelicanConfig)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(raw, "cache_probe_result").Exists(), "result injection must be stripped from reusable plans")
	require.Equal(t, "fixture-model", gjson.GetBytes(raw, "cache_probe.model").String())
}

func TestUpstreamCacheScheduledEvidenceLifetimeConfiguration(t *testing.T) {
	for _, seconds := range []int{-1, 0, 1, 59, 60, 7200, 604800, 604801} {
		plan, _, at := cacheEvidenceFixture()
		plan.PelicanConfig.CacheProbeEvidenceValidForSeconds = seconds
		err := validateUpstreamCachePlan(plan)
		if seconds == 0 || seconds >= 60 && seconds <= 604800 {
			require.NoError(t, err)
			plan.CronExpression = "0 * * * *"
			cadence := AssessMonitoringProbeEvidenceCadence(plan, at)
			require.Equal(t, seconds, cadence.ValidForSeconds)
		} else {
			require.Error(t, err)
		}
	}
	plan, _, _ := cacheEvidenceFixture()
	plan.PelicanConfig.QuestionKind, plan.PelicanConfig.CacheProbe = "pelican", nil
	require.Error(t, validateUpstreamCachePlan(plan), "an unrelated rule must not ignore a cache evidence requirement")
}

func TestUpstreamCacheScheduledRejectsUnsafeConfiguration(t *testing.T) {
	for _, scenario := range []string{"missing", "wrong_model", "multiple_models", "parallel", "quality", "availability", "recover", "bps", "random", "foreign_kind", "bad_interval", "too_long", "tool_budget", "bad_tier", "bad_prefix"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := &PelicanTestConfig{QuestionKind: UpstreamCacheQuestionKind, ParallelCount: 1,
				CacheProbe: &UpstreamCacheProbeInput{Model: "fixture-model", IntervalsMS: []int{0, 1}, PrefixBlocks: 16, TimeoutSeconds: 10}}
			plan := &ScheduledTestPlan{ModelID: "fixture-model", CronExpression: "*/30 * * * *", PelicanConfig: cfg}
			switch scenario {
			case "missing":
				cfg.CacheProbe = nil
			case "wrong_model":
				cfg.CacheProbe.Model = "other-model"
			case "multiple_models":
				cfg.ModelIDs = []string{"fixture-model", "other-model"}
			case "parallel":
				cfg.ParallelCount = 2
			case "quality":
				cfg.Quality = &QualityPolicy{Action: QualityActionObserveOnly}
			case "availability":
				cfg.Availability = &AvailabilityPolicy{ValidForSeconds: 60}
			case "recover":
				plan.AutoRecover = true
			case "bps":
				cfg.TestChannel = "bps"
			case "random":
				cfg.PromptMode = PelicanPromptModeRandom
			case "foreign_kind":
				cfg.QuestionKind = "pelican"
			case "bad_interval":
				cfg.CacheProbe.IntervalsMS = []int{-1}
			case "too_long":
				cfg.CacheProbe.TimeoutSeconds, cfg.CacheProbe.IntervalsMS = 120, []int{10000, 10000, 10000, 10000, 10000}
			case "tool_budget":
				cfg.ToolCallTokenBudget = 1024
			case "bad_tier":
				cfg.CacheProbe.ServiceTier = "unsupported-tier"
			case "bad_prefix":
				cfg.CacheProbe.PrefixBlocks = 1
			}
			_, err := nextPlanRun(plan, time.Now())
			require.Error(t, err)
		})
	}
}

func TestUpstreamCacheScheduledNativeHTTPAndBudget(t *testing.T) {
	for _, protocol := range []string{"responses", "messages", "gemini"} {
		scenarios := []string{"hit", "miss", "budget", "canceled", "route_changed"}
		if protocol == "responses" {
			scenarios = append(scenarios, "unknown_usage")
		}
		for _, scenario := range scenarios {
			t.Run(protocol+"/"+scenario, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var sends atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					call := sends.Add(1)
					read := 1600
					if call == 1 || scenario == "miss" {
						read = 0
					}
					w.Header().Set("Content-Type", "text/event-stream")
					switch protocol {
					case "responses":
						usage := fmt.Sprintf(`,"usage":{"input_tokens":2000,"input_tokens_details":{"cached_tokens":%d},"output_tokens":2,"total_tokens":2002}`, read)
						if scenario == "unknown_usage" {
							usage = ""
						}
						_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"CACHE_OK\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"%s}}\n\n", usage)
					case "messages":
						_, _ = fmt.Fprintf(w, "data: {\"type\":\"message_start\",\"message\":{\"role\":\"assistant\",\"usage\":{\"input_tokens\":%d,\"cache_read_input_tokens\":%d,\"cache_creation_input_tokens\":0,\"output_tokens\":0}}}\n\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"CACHE_OK\"}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\ndata: {\"type\":\"message_stop\"}\n\n", 2000-read, read)
					case "gemini":
						_, _ = fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"CACHE_OK\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":2000,\"cachedContentTokenCount\":%d,\"candidatesTokenCount\":2,\"thoughtsTokenCount\":0,\"totalTokenCount\":2002}}\n\n", read)
					}
				}))
				t.Cleanup(server.Close)
				var account *Account
				svc, budget := cacheProbeHTTPFixture(func(request *http.Request) (*http.Response, error) {
					response, err := server.Client().Do(request)
					switch scenario {
					case "canceled":
						cancel()
					case "route_changed":
						account.Credentials["api_key"] = "rotated-cache-private"
					}
					return response, err
				})
				account = assertions.Type[*upstreamCacheProbeRepo](t, svc.accountRepo).account
				account.Credentials["base_url"] = server.URL
				model := "fixture-model"
				switch protocol {
				case "messages":
					account.Platform, model = PlatformAnthropic, "claude-sonnet-4-6"
				case "gemini":
					account.Platform, model = PlatformGemini, "gemini-2.5-flash"
				}
				if scenario == "budget" {
					budget.denyAt, budget.err = 2, &MonitoringProbeBudgetDenial{Reason: "token_budget", Scope: "global_day", RetryAt: time.Now().Add(time.Minute)}
				}
				cfg := &PelicanTestConfig{QuestionKind: UpstreamCacheQuestionKind, ParallelCount: 1,
					CacheProbe: &UpstreamCacheProbeInput{Model: model, IntervalsMS: []int{0, 0}, PrefixBlocks: 16, TimeoutSeconds: 10}}
				result, err := svc.RunPelicanBackground(withAutomaticMonitoringProbe(ctx), account.ID, model, cfg)
				require.NoError(t, err)
				require.NotNil(t, result.PelicanConfig.CacheProbeResult)
				run := result.PelicanConfig.CacheProbeResult
				if scenario == "hit" || scenario == "miss" {
					require.Equal(t, "success", result.Status)
					require.EqualValues(t, 3, sends.Load())
					require.NotNil(t, run.TokenHitRate)
					if scenario == "miss" {
						require.Equal(t, "no_hit_observed", run.Verdict)
						require.Zero(t, *run.TokenHitRate)
					} else {
						require.Equal(t, "hit_observed", run.Verdict)
						require.InDelta(t, .8, *run.TokenHitRate, 1e-12)
					}
				} else {
					require.NotEqual(t, "success", result.Status)
					require.EqualValues(t, 1, sends.Load())
					require.Equal(t, "insufficient", run.Verdict)
					require.Nil(t, run.TokenHitRate)
				}
				require.True(t, result.monitoringBudgetAdmitted)
				require.EqualValues(t, sends.Load(), budget.released)
				require.Nil(t, result.QualityJudgment)
				if result.Status == "success" {
					require.NotNil(t, result.QualityRouteEvidence, "a complete cache sample needs a private persisted route proof")
					require.True(t, result.QualityRouteEvidence.MatchesResult(result))
					proof := *result.QualityRouteEvidence
					data, err := json.Marshal(result)
					require.NoError(t, err)
					var copy ScheduledTestResult
					require.NoError(t, json.Unmarshal(data, &copy))
					require.True(t, proof.MatchesResult(&copy), "SQL/JSON roundtrip keeps the sample binding")
					copy.PelicanConfig.CacheProbeResult.Settings.PrefixBlocks++
					require.False(t, proof.MatchesResult(&copy), "editing public probe settings cannot reuse private proof")
					recordQualityMeasurement(&ScheduledTestPlan{AccountID: account.ID, ModelID: model, PelicanConfig: cfg}, result)
					require.NotNil(t, result.QualityRouteEvidence, "the original runner recorder preserves host-captured cache proof")
				} else {
					require.Nil(t, result.QualityRouteEvidence)
				}
				require.Empty(t, result.QualityAction)
				require.False(t, retryableQualityAnswer(cfg, result))
				require.Empty(t, result.ResponseText)
				require.Empty(t, result.PelicanConfig.ActualPrompt)
				require.Nil(t, cfg.CacheProbeResult, "the result does not mutate reusable plan inputs")
				raw, err := json.Marshal(result)
				require.NoError(t, err)
				for _, private := range []string{server.URL, "cache-fixture", "rotated-cache-private", "CACHE_OK", "Reference 1", "fingerprint"} {
					require.NotContains(t, string(raw), private)
				}
				require.NotContains(t, strings.ToLower(result.ErrorMessage), "private")
			})
		}
	}
}

func TestUpstreamCacheScheduledCoverageCountsPhysicalRounds(t *testing.T) {
	var cfg PelicanTestConfig
	require.NoError(t, json.Unmarshal([]byte(`{"question_kind":"upstream_cache","parallel_count":1,"cache_probe":{"model":"fixture-model","intervals_ms":[0,1],"prefix_blocks":16,"timeout_seconds":10}}`), &cfg))
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	next := now.Add(time.Hour)
	policy := DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RecoveryReservePercent = true, 0
	billing := UpstreamBillingProbeSettings{}
	plans := []MonitoringProbeCoveragePlan{{Plan: ScheduledTestPlan{AccountID: 91, ModelID: "fixture-model", CronExpression: "0 * * * *", Enabled: true, NextRunAt: &next, PelicanConfig: &cfg}}}
	coverage := CompileMonitoringProbeCoverage(policy, billing, nil, true, plans, true, nil, true, nil, true, now)
	require.Positive(t, coverage.ScheduledRuns)
	require.Equal(t, coverage.ScheduledRuns*3, coverage.MinimumScheduledRequests, "cold and both warm calls each consume physical request capacity")
	policy.RequestsPerDay = coverage.MinimumScheduledRequests - 1
	coverage = CompileMonitoringProbeCoverage(policy, billing, nil, true, plans, true, nil, true, nil, true, now)
	require.Error(t, coverage.ValidateSave(), "an insufficient physical-call budget cannot be saved as achievable")
	plans[0].Group = true
	coverage = CompileMonitoringProbeCoverage(policy, billing, nil, true, plans, true, nil, true, nil, true, now)
	require.EqualValues(t, 1, coverage.UnresolvedPlans, "a sales-group test is not a fixed upstream-account probe")
}

func TestUpstreamCacheScheduledRuntimeValidationAndCancellation(t *testing.T) {
	svc, budget := cacheProbeHTTPFixture(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid or pre-canceled cache schedules must not send")
		return nil, context.Canceled
	})
	for _, scenario := range []string{"invalid", "canceled"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := &PelicanTestConfig{QuestionKind: UpstreamCacheQuestionKind, ParallelCount: 1,
				CacheProbe: &UpstreamCacheProbeInput{Model: "fixture-model", IntervalsMS: []int{0}, PrefixBlocks: 16, TimeoutSeconds: 10}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if scenario == "invalid" {
				cfg.Quality = &QualityPolicy{Action: "disable_scheduling"}
			} else {
				cancel()
			}
			result, err := svc.RunPelicanBackground(ctx, 7, "fixture-model", cfg)
			require.NoError(t, err)
			require.Equal(t, "failed", result.Status)
			require.Nil(t, result.QualityJudgment)
			require.False(t, result.monitoringBudgetAdmitted)
			if scenario == "canceled" {
				require.Equal(t, "canceled", result.ErrorMessage)
				require.Equal(t, "insufficient", result.PelicanConfig.CacheProbeResult.Verdict)
				require.Empty(t, result.PelicanConfig.CacheProbeResult.Rounds)
			} else {
				require.Nil(t, result.PelicanConfig.CacheProbeResult)
			}
		})
	}
	require.Empty(t, budget.requests)
}
