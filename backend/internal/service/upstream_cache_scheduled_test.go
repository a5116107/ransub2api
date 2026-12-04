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

	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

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
