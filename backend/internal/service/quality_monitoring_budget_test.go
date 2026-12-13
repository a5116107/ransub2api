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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service/basispoints"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

func TestAstraGatewayMonitoringBudgetDiagnostics(t *testing.T) {
	denial := &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "key_minute", RetryAt: time.Now().UTC().Add(time.Minute)}
	cfg := &config.Config{}
	cfg.Gateway.CodexGatewayPin = config.CodexGatewayPinConfig{Enabled: true, TargetAccountIDs: []int64{7}}
	a := stateProbeAccount()
	a.Status = StatusActive
	provider := &astraTargetProbeStub{astraSetupUpstream: &astraSetupUpstream{}, err: denial}
	svc := &AccountTestService{cfg: cfg, accountRepo: &stateProbeAccountRepo{account: a}, httpUpstream: provider, openaiGatewayService: &OpenAIGatewayService{}}
	svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(&monitoringBudgetRepoStub{}))
	result, err := svc.TestAstraGateway(t.Context(), "verify", a.ID, 1)
	require.NoError(t, err)
	_, marked := provider.request.Context().Value(monitoringProbeBudgetKey{}).(monitoringProbeBudgetContext)
	require.True(t, marked, "the explicit two-shot diagnostic must opt into physical accounting")
	require.False(t, result.Success)
	require.Equal(t, "monitoring_budget_deferred", result.Reason)
	data, err := json.Marshal(result)
	require.NoError(t, err)
	var decoded struct {
		BudgetDeferral *MonitoringProbeBudgetDenial `json:"budget_deferral"`
	}
	require.NoError(t, json.Unmarshal(data, &decoded))
	require.Equal(t, denial, decoded.BudgetDeferral)
}

func TestAstraGatewayMonitoringBudgetUnifiedAcquisitionUnchanged(t *testing.T) {
	gateway, accounts, _ := unifiedAstraFixture(t)
	provider := &astraTargetProbeStub{astraSetupUpstream: &astraSetupUpstream{}}
	svc := &AccountTestService{cfg: gateway.cfg, accountRepo: accounts, openaiGatewayService: gateway, httpUpstream: provider}
	budget := &monitoringBudgetRepoStub{denyAt: 1, err: ErrMonitoringProbeBudgetUnavailable}
	svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(budget))
	result, err := svc.TestAstraGateway(t.Context(), "verify", 2, 1)
	require.NoError(t, err)
	require.True(t, result.Success, result.Reason)
	_, marked := provider.request.Context().Value(monitoringProbeBudgetKey{}).(monitoringProbeBudgetContext)
	require.False(t, marked, "the separate stored-ticket collector is not this two-shot diagnostic")
	require.Empty(t, budget.requests)
	// The original construction order and its inverse both wire observation.
	other := &AccountTestService{}
	other.SetMonitoringBudget(svc.monitoringBudget)
	otherGateway := &OpenAIGatewayService{}
	other.SetOpenAIGatewayService(otherGateway)
	require.Same(t, svc.monitoringBudget, otherGateway.monitoringBudget)
}

func TestScheduledAstraCandyMonitoringBudgetLeaseLossAndRecovery(t *testing.T) {
	for _, phase := range []string{"read", "close"} {
		t.Run(phase, func(t *testing.T) {
			wallTime := time.Now()
			synctest.Test(t, func(t *testing.T) {
				// Ticket timestamps intentionally reject pre-2020 claims; advance
				// synctest's epoch before constructing a valid current fixture.
				if delta := time.Until(wallTime); delta > 0 {
					time.Sleep(delta)
				}
				s, accounts, account, ticket, headers := candyFixture(t)
				before, err := json.Marshal(accounts.accounts)
				require.NoError(t, err)
				repo := &monitoringBudgetRepoStub{renew: func(context.Context) (bool, error) { return false, nil }}
				calls := 0
				s.httpUpstream = monitoringBudgetHTTP{base: &harvestProxyUpstream{do: func(_ *http.Request, _ string) (*http.Response, error) {
					calls++
					body := qualityBudgetCloseBody{ReadCloser: io.NopCloser(strings.NewReader(candyStream("21"))), close: func() {}}
					if calls == 1 {
						lost := func() { time.Sleep(41 * time.Second); synctest.Wait() }
						if phase == "read" {
							body.read = lost
						} else {
							body.close = lost
						}
					}
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body}, nil
				}}}
				tests := &AccountTestService{openaiGatewayService: s}
				tests.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
				reason, deferred := s.runScheduledAstraCandy(t.Context(), headers, account.ID, ticket)
				require.Equal(t, "candy_budget_deferred", reason)
				require.Equal(t, "budget_unavailable", deferred.Reason)
				repo.renew = nil
				reason, deferred = s.runScheduledAstraCandy(t.Context(), headers, account.ID, ticket)
				require.Equal(t, "candy_passed", reason)
				require.Nil(t, deferred)
				require.Equal(t, 2, repo.released)
				after, err := json.Marshal(accounts.accounts)
				require.NoError(t, err)
				require.Equal(t, string(before), string(after))
				require.NoError(t, t.Context().Err())
			})
		})
	}
}

func TestAstraGatewayMonitoringBudgetWSPhysicalAttempts(t *testing.T) {
	for _, denyAt := range []int{0, 1, 2, 3} {
		t.Run(strconv.Itoa(denyAt), func(t *testing.T) {
			var handshakes, frames atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handshakes.Add(1)
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer func() { _ = conn.CloseNow() }()
				for {
					_, _, err := conn.Read(r.Context())
					if err != nil {
						return
					}
					n := frames.Add(1)
					event := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_astra_%d","model":"gpt-6-astra","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"21"}]}],"usage":{"input_tokens":1,"output_tokens":1}}}`, n)
					if conn.Write(r.Context(), coderws.MessageText, []byte(event)) != nil {
						return
					}
				}
			}))
			t.Cleanup(server.Close)
			gateway, account := anchorTestService()
			account.Credentials["base_url"] = "https://unused.invalid/tenant"
			account.Status, account.Schedulable, account.GroupIDs = StatusActive, true, []int64{11}
			accounts := &astraValidationAccountRepo{turnAdmissionRepo: &turnAdmissionRepo{account: account}}
			gateway.accountRepo, gateway.requireLatestTurnAdmission = accounts, true
			gateway.cache, gateway.toolCorrector = &stubGatewayCache{}, NewCodexToolCorrector()
			gateway.cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 2
			gateway.cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 2
			pool := newOpenAIWSConnPool(gateway.cfg)
			dialer := newDefaultOpenAIWSClientDialer()
			pool.setClientDialerForTest(qualityBudgetWSDialer(func(ctx context.Context, _ string, headers http.Header, _ string) (openAIWSClientConn, int, http.Header, error) {
				return dialer.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), headers, "")
			}))
			gateway.openaiWSPool = pool
			t.Cleanup(pool.Close)
			svc := &AccountTestService{cfg: gateway.cfg, accountRepo: accounts, openaiGatewayService: gateway}
			denial := &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}
			repo := &monitoringBudgetRepoStub{denyAt: denyAt, err: denial}
			svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
			result, err := svc.TestAstraGateway(t.Context(), "ws", account.ID, 1)
			require.NoError(t, err)
			if denyAt == 0 {
				require.True(t, result.Success, result.Reason)
				require.EqualValues(t, 2, frames.Load())
				require.Len(t, repo.requests, 3)
			} else {
				require.False(t, result.Success)
				require.Equal(t, "monitoring_budget_deferred", result.Reason)
				require.Len(t, repo.requests, denyAt)
				require.EqualValues(t, max(0, denyAt-2), frames.Load())
			}
			require.EqualValues(t, min(1, max(0, len(repo.requests)-1)), handshakes.Load())
			require.Equal(t, int(frames.Load()+handshakes.Load()), repo.released)
			for _, request := range repo.requests {
				require.False(t, request.Recovery)
				require.Equal(t, monitoringProbeHash("https://chatgpt.com"), request.SiteHash)
				require.Equal(t, []string{config.UpstreamKeyFingerprint("test-token")}, request.KeyHashes)
			}
			require.NoError(t, t.Context().Err())
		})
	}
}

func TestScheduledAstraCandyMonitoringBudgetDefersLocally(t *testing.T) {
	resetCodexHarvestFlow()
	t.Cleanup(resetCodexHarvestFlow)
	s, accounts, account, ticket, headers := candyFixture(t)
	before, err := json.Marshal(accounts.accounts)
	require.NoError(t, err)
	denial := &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}
	repo := &monitoringBudgetRepoStub{denyAt: 1, err: denial}
	var calls atomic.Int32
	s.httpUpstream = monitoringBudgetHTTP{base: &harvestProxyUpstream{do: func(_ *http.Request, _ string) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(candyStream("21")))}, nil
	}}}
	tests := &AccountTestService{openaiGatewayService: s}
	tests.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
	s.observeScheduledAstraCandy(t.Context(), headers, account, ticket)
	waitCandy(t, s)
	require.Zero(t, calls.Load())
	require.Len(t, repo.requests, 1)
	snapshot := BuildCodexHarvestFlow(t.Context(), s.cfg, nil, []Account{*account})
	require.Equal(t, "candy_deferred", snapshot.Events[0].Kind)
	require.Equal(t, "warn", snapshot.Stages[4].Status)
	require.Zero(t, snapshot.Counts.SelectFail)
	data, err := json.Marshal(snapshot.Events[0])
	require.NoError(t, err)
	require.Contains(t, string(data), `"budget_deferral"`)
	// A later business completion must not spin on the same deferred ticket.
	s.observeScheduledAstraCandy(t.Context(), headers, account, ticket)
	waitCandy(t, s)
	require.Len(t, repo.requests, 1)
	after, err := json.Marshal(accounts.accounts)
	require.NoError(t, err)
	require.Equal(t, string(before), string(after))
	require.False(t, s.ticketProbeCoolingDown(account.ID, ticket.Model, time.Now()))
}

func TestStateProbeMonitoringBudgetStopsAndRecovers(t *testing.T) {
	for _, denyAt := range []int{1, 2} {
		for _, reason := range []string{"request_limit", "concurrency_limit", "recovery_reserve", "unavailable"} {
			t.Run(fmt.Sprintf("%s/shot=%d", reason, denyAt), func(t *testing.T) {
				denial := &MonitoringProbeBudgetDenial{Reason: reason, Scope: "global_day", RetryAt: time.Now().UTC().Add(time.Hour)}
				var cause error = denial
				if reason == "unavailable" {
					cause = errors.New("PRIVATE_BUDGET_COORDINATION_ERROR")
				}
				repo := &monitoringBudgetRepoStub{denyAt: denyAt, err: cause}
				upstream := &stateProbeUpstream{replies: []stateProbeReply{stateProbeMint("fixture-ticket"), stateProbeMint("fixture-ticket"), stateProbeMint("fixture-ticket")}}
				svc := stateProbeTestService(upstream)
				svc.openaiGatewayService.httpUpstream = monitoringBudgetHTTP{base: upstream}
				svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
				account := assertions.Type[*stateProbeAccountRepo](t, svc.accountRepo).account
				before, err := json.Marshal(account)
				require.NoError(t, err)
				result, err := svc.ProbeOpenAICodexState(t.Context(), 7, "")
				require.NoError(t, err)
				require.Len(t, upstream.calls, denyAt-1, "local refusal stops before the next physical shot")
				require.Len(t, repo.requests, denyAt)
				require.Equal(t, denyAt-1, repo.released)
				require.Equal(t, OpenAICodexStateInconclusive, result.Verdict)
				require.Equal(t, "monitoring_budget_deferred", result.Failure)
				data, err := json.Marshal(result)
				require.NoError(t, err)
				var extra struct {
					BudgetDeferral *MonitoringProbeBudgetDenial `json:"budget_deferral"`
				}
				require.NoError(t, json.Unmarshal(data, &extra))
				require.NotNil(t, extra.BudgetDeferral)
				if reason == "unavailable" {
					require.Equal(t, "budget_unavailable", extra.BudgetDeferral.Reason)
				} else {
					require.Equal(t, denial, extra.BudgetDeferral)
				}
				require.NotContains(t, string(data), "PRIVATE_BUDGET_COORDINATION_ERROR")
				for _, request := range repo.requests {
					require.False(t, request.Recovery, "quality restoration does not consume billing recovery reserve")
					require.Equal(t, monitoringProbeHash("https://chatgpt.com"), request.SiteHash)
				}
				repo.denyAt = 0
				result, err = svc.ProbeOpenAICodexState(t.Context(), 7, "")
				require.NoError(t, err)
				require.Equal(t, OpenAICodexStateHealthy, result.Verdict)
				require.Len(t, upstream.calls, denyAt+1)
				require.Equal(t, denyAt+1, repo.released)
				after, err := json.Marshal(account)
				require.NoError(t, err)
				require.Equal(t, string(before), string(after), "diagnostics do not mutate credentials, groups or health")
			})
		}
	}
}

func TestStateProbeMonitoringBudgetScheduledDeferral(t *testing.T) {
	repo := &monitoringBudgetRepoStub{denyAt: 2, err: &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "key_minute", RetryAt: time.Now().Add(time.Minute)}}
	upstream := &stateProbeUpstream{replies: []stateProbeReply{stateProbeMint("fixture-ticket")}}
	svc := stateProbeTestService(upstream)
	svc.openaiGatewayService.httpUpstream = monitoringBudgetHTTP{base: upstream}
	svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
	cfg := stateProbePlanConfig()
	cfg.Quality = &QualityPolicy{Action: QualityActionEnableBPS, AutoRestore: true}
	result, err := svc.RunPelicanBackground(t.Context(), 7, "gpt-6-astra", cfg)
	require.NoError(t, err)
	require.Equal(t, "failed", result.Status)
	require.Equal(t, "answer_budget_deferred", result.ErrorMessage)
	require.NotNil(t, result.QualityJudgment.BudgetDeferral)
	require.Equal(t, "key_minute", result.QualityJudgment.BudgetDeferral.Scope)
	require.Equal(t, "unknown", result.QualityJudgment.Verdict)
	require.EqualValues(t, 7, result.QualityJudgment.AccountID)
	require.Equal(t, "inconclusive", qualityOutcome([]*ScheduledTestResult{result}))
	require.Equal(t, "inconclusive", result.PelicanConfig.AvailabilityResult.Status)
	require.Len(t, upstream.calls, 1)
}

func TestStateProbeMonitoringBudgetLeaseLossAndUnmarkedTraffic(t *testing.T) {
	for _, phase := range []string{"read", "close"} {
		for _, shot := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/shot=%d", phase, shot), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					upstream := &queuedHTTPUpstreamStub{}
					for n := 1; n <= 4; n++ {
						response := newJSONResponse(http.StatusOK, stateProbeCompletedStream)
						response.Header.Set(openAICodexTurnStateHeader, "fixture-ticket")
						if n == shot {
							loseLease := func() { time.Sleep(41 * time.Second); synctest.Wait() }
							body := qualityBudgetCloseBody{ReadCloser: response.Body, close: func() {}}
							if phase == "read" {
								body.read = loseLease
							} else {
								body.close = loseLease
							}
							response.Body = body
						}
						upstream.responses = append(upstream.responses, response)
					}
					repo := &monitoringBudgetRepoStub{renew: func(context.Context) (bool, error) { return false, nil }}
					svc := stateProbeTestService(&stateProbeUpstream{})
					svc.openaiGatewayService.httpUpstream = monitoringBudgetHTTP{base: upstream}
					svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
					result, err := svc.ProbeOpenAICodexState(t.Context(), 7, "")
					require.NoError(t, err)
					require.Equal(t, OpenAICodexStateInconclusive, result.Verdict)
					require.Equal(t, "monitoring_budget_deferred", result.Failure)
					require.NotNil(t, result.BudgetDeferral)
					require.Equal(t, "system", result.BudgetDeferral.Scope)
					require.Equal(t, shot, upstream.callCount)
					require.Equal(t, shot, repo.released)
					repo.renew = nil
					result, err = svc.ProbeOpenAICodexState(t.Context(), 7, "")
					require.NoError(t, err)
					require.Equal(t, OpenAICodexStateHealthy, result.Verdict)
					require.Nil(t, result.BudgetDeferral, "a new round must not inherit a previous local failure")
					require.Equal(t, shot+2, upstream.callCount)
				})
			})
		}
	}
	// Wiring the account-test budget must not impose it on business route
	// validation or direct unmarked gateway calls.
	upstream := &stateProbeUpstream{replies: []stateProbeReply{stateProbeMint("ticket"), stateProbeMint("ticket")}}
	svc := stateProbeTestService(upstream)
	svc.openaiGatewayService.httpUpstream = monitoringBudgetHTTP{base: upstream}
	repo := &monitoringBudgetRepoStub{denyAt: 1, err: ErrMonitoringProbeBudgetUnavailable}
	svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
	result := svc.openaiGatewayService.ProbeOpenAICodexState(t.Context(), stateProbeAccount(), "")
	require.Equal(t, OpenAICodexStateHealthy, result.Verdict)
	require.Empty(t, repo.requests)
}

func TestStateProbeMonitoringBudgetDoesNotTrustProviderStrings(t *testing.T) {
	upstream := &stateProbeUpstream{replies: []stateProbeReply{{status: http.StatusServiceUnavailable, body: `{"error":{"message":"monitoring probe deferred: request_limit"}}`}}}
	svc := stateProbeTestService(upstream)
	svc.openaiGatewayService.httpUpstream = monitoringBudgetHTTP{base: upstream}
	repo := &monitoringBudgetRepoStub{}
	svc.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
	result, err := svc.ProbeOpenAICodexState(t.Context(), 7, "")
	require.NoError(t, err)
	require.Equal(t, OpenAICodexStateFailureUpstreamError, result.Failure)
	require.Nil(t, result.BudgetDeferral)
	require.Equal(t, OpenAICodexStateInconclusive, result.Verdict)
	require.Len(t, upstream.calls, 1)
	require.Equal(t, 1, repo.released)
}

func qualityBudgetTestService(repo *monitoringBudgetRepoStub, responses ...*http.Response) (*AccountTestService, *queuedHTTPUpstream) {
	upstream := &queuedHTTPUpstream{responses: responses}
	account := &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 2,
		Credentials: map[string]any{"api_key": "quality-budget-fixture", "base_url": "https://quality.example/tenant/v1"}}
	tests := &AccountTestService{cfg: &config.Config{}, httpUpstream: monitoringBudgetHTTP{base: upstream},
		accountRepo: &openAIAccountTestRepo{mockAccountRepoForGemini: mockAccountRepoForGemini{accountsByID: map[int64]*Account{2: account}}}}
	tests.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
	return tests, upstream
}

func qualityBudgetReply(answer string) *http.Response {
	response := newJSONResponse(http.StatusOK, "")
	response.Header.Set("Content-Type", "text/event-stream")
	response.Body = io.NopCloser(strings.NewReader("data: {\"type\":\"response.output_text.delta\",\"delta\":" + strconv.Quote(answer) + "}\n\ndata: {\"type\":\"response.completed\"}\n\n"))
	return response
}

func TestQualityMonitoringBudgetPreservesLocalErrorThroughSSE(t *testing.T) {
	denial := &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}
	repo := &monitoringBudgetRepoStub{denyAt: 1, err: denial}
	tests, upstream := qualityBudgetTestService(repo)
	ctx := NewMonitoringProbeBudgetService(repo).Context(t.Context(), "https://quality.example/tenant", false)
	_, err := tests.runQualityJudgeRequest(ctx, 2, "test-model", "compare")
	var got *MonitoringProbeBudgetDenial
	require.ErrorAs(t, err, &got, "SSE must not erase the local budget error identity")
	require.Equal(t, denial, got)
	require.Empty(t, upstream.requests)
}

func TestQualityMonitoringBudgetAnswerDeferral(t *testing.T) {
	denial := &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}
	repo := &monitoringBudgetRepoStub{denyAt: 1, err: denial}
	tests, upstream := qualityBudgetTestService(repo)
	ctx := NewMonitoringProbeBudgetService(repo).Context(t.Context(), "https://quality.example/tenant", false)
	plan := qualityAnswerRetryPlan()
	plan.AccountID = 2
	runner := &ScheduledTestRunnerService{runPelican: tests.RunPelicanBackground, judgeQuality: func(context.Context, int64, *PelicanTestConfig, string) *QualityJudgment {
		t.Fatal("an answer blocked locally must not invoke a grader")
		return nil
	}}
	result := runner.runPelicanSample(ctx, plan)
	require.Equal(t, "inconclusive", qualityOutcome([]*ScheduledTestResult{result}))
	require.NotNil(t, result.QualityJudgment, "persist a structured local deferral in the existing result JSON")
	require.Equal(t, "answer_budget_deferred", result.QualityJudgment.Reason)
	require.Equal(t, denial, result.QualityJudgment.BudgetDeferral)
	require.Equal(t, "inconclusive", result.PelicanConfig.AvailabilityResult.Status)
	require.Empty(t, upstream.requests)
	require.Len(t, repo.requests, 1, "local budget denial must not retry the same answer")
}

func TestQualityMonitoringBudgetLLMRequiresZeroSendProof(t *testing.T) {
	for _, scope := range []string{"key", "key_minute", "site", "site_minute"} {
		for _, mode := range []string{"zero_send", "admitted", "missing_record", "partial", "swallowed", "cancel", "all_local"} {
			t.Run(scope+"/"+mode, func(t *testing.T) {
				denial := &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: scope, RetryAt: time.Now().Add(time.Minute)}
				repo := &monitoringBudgetRepoStub{}
				judge, cfg, _, slots := judgeFixture()
				judge.monitoringBudget = NewMonitoringProbeBudgetService(repo)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				calls := 0
				judge.request = func(ctx context.Context, _ int64, _ string, _ string) (string, error) {
					calls++
					if calls > 1 && mode != "all_local" {
						return `{"verdict":"correct","reason":"independent reply"}`, nil
					}
					probe := assertions.Type[monitoringProbeBudgetContext](t, ctx.Value(monitoringProbeBudgetKey{}))
					if mode != "missing_record" {
						probe.local.record(denial)
					}
					if mode == "admitted" {
						probe.local.mu.Lock()
						probe.local.admitted = true
						probe.local.mu.Unlock()
					}
					if mode == "partial" {
						return "partial grader answer", denial
					}
					if mode == "swallowed" {
						return `{"verdict":"correct","reason":"must not override local failure"}`, nil
					}
					if mode == "cancel" {
						cancel()
					}
					return "", denial
				}
				got := judge.Judge(ctx, 1, cfg, "21")
				wantCalls := 1
				if mode == "zero_send" {
					wantCalls = 2
					require.Equal(t, "correct", got.Verdict)
					require.Nil(t, got.BudgetDeferral)
				} else {
					if mode == "all_local" {
						wantCalls = 2
					}
					require.Equal(t, "unknown", got.Verdict, "an already admitted, unproven or partial call must not be replayed on the next grader")
					require.Equal(t, "judge_budget_deferred", got.Reason)
					require.Equal(t, denial, got.BudgetDeferral)
				}
				require.Equal(t, wantCalls, calls)
				require.Equal(t, slots.acquired, slots.released)
				require.Equal(t, wantCalls, got.Dependency.RequestCalls)
				wantDeferred := 1
				if mode == "all_local" {
					wantDeferred = 2
				}
				require.Equal(t, wantDeferred, got.Dependency.BudgetDeferredCalls)
				require.Zero(t, got.Dependency.FailedCalls)
			})
		}
	}
}

func TestQualityMonitoringBudgetLLMAttemptDeadlineStopsLocalRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		judge, cfg, _, slots := judgeFixture()
		judge.monitoringBudget = NewMonitoringProbeBudgetService(&monitoringBudgetRepoStub{})
		calls := 0
		judge.request = func(ctx context.Context, _ int64, _ string, _ string) (string, error) {
			calls++
			<-ctx.Done()
			denial := &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "key_minute", RetryAt: time.Now().Add(time.Minute)}
			recordMonitoringProbeLocalError(ctx, denial)
			return "", denial
		}
		got := judge.Judge(t.Context(), 1, cfg, "21")
		require.Equal(t, "unknown", got.Verdict)
		require.Equal(t, "judge_budget_deferred", got.Reason)
		require.NotNil(t, got.BudgetDeferral)
		require.Equal(t, 1, calls, "an expired attempt must not renew work through a local-looking error")
		require.Equal(t, slots.acquired, slots.released)
	})
}

func TestQualityMonitoringBudgetLLMPanicReleasesAttempt(t *testing.T) {
	judge, cfg, _, slots := judgeFixture()
	var attempt context.Context
	judge.request = func(ctx context.Context, _ int64, _ string, _ string) (string, error) {
		attempt = ctx
		panic("fixture grader panic")
	}
	require.Panics(t, func() { judge.Judge(t.Context(), 1, cfg, "21") })
	require.NotNil(t, attempt)
	require.ErrorIs(t, attempt.Err(), context.Canceled)
	require.Equal(t, []int64{2}, slots.acquired)
	require.Equal(t, slots.acquired, slots.released)
}

func TestQualityMonitoringBudgetLLMCountsAndStopsBeforeGlobalLimit(t *testing.T) {
	denial := &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}
	repo := &monitoringBudgetRepoStub{denyAt: 1, err: denial}
	tests, upstream := qualityBudgetTestService(repo, qualityBudgetReply(`{"verdict":"correct","reason":"equal"}`))
	judge, cfg, accounts, slots := judgeFixture()
	accounts.accounts[1].Platform, accounts.accounts[1].Type = PlatformOpenAI, AccountTypeAPIKey
	accounts.accounts[1].Credentials = map[string]any{"api_key": "quality-budget-fixture", "base_url": "https://quality.example/tenant/v1"}
	judge.monitoringBudget = NewMonitoringProbeBudgetService(repo)
	judge.request = tests.runQualityJudgeRequest
	got := judge.Judge(t.Context(), 1, cfg, "21")
	require.Equal(t, "unknown", got.Verdict)
	require.Equal(t, "judge_budget_deferred", got.Reason)
	require.Equal(t, denial, got.BudgetDeferral)
	require.Empty(t, upstream.requests)
	require.Equal(t, slots.acquired, slots.released)
	require.Len(t, repo.requests, 1, "global exhaustion ends the grading operation")
}

func TestQualityMonitoringBudgetLLMFailoverAndFinalCredentials(t *testing.T) {
	for _, scope := range []string{"upstream_503", "global_day", "key_minute", "site", "system"} {
		t.Run(scope, func(t *testing.T) {
			denial := &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: scope, RetryAt: time.Now().Add(time.Minute)}
			repo := &monitoringBudgetRepoStub{acquire: func(_ MonitoringProbeBudgetRequest, n int) (string, error) {
				if scope == "global_day" && n == 2 || (scope == "key_minute" || scope == "site" || scope == "system") && n == 1 {
					return "", denial
				}
				return "fixture-lease", nil
			}}
			responses := []*http.Response{qualityBudgetReply(`{"verdict":"correct","reason":"equal"}`)}
			if scope == "upstream_503" || scope == "global_day" {
				responses = append([]*http.Response{newJSONResponse(503, `{"error":"busy"}`)}, responses...)
			}
			tests, upstream := qualityBudgetTestService(repo, responses...)
			loaded := assertions.Type[*openAIAccountTestRepo](t, tests.accountRepo).accountsByID
			second := *loaded[2]
			second.ID = 3
			second.Credentials = map[string]any{"api_key": "second-quality-fixture", "base_url": "https://second.example/another/v1"}
			loaded[3] = &second
			judge, cfg, accounts, slots := judgeFixture()
			// Selection snapshots deliberately differ: the physical transport
			// must use the reloaded account and final outgoing credential.
			accounts.accounts[1].Credentials = map[string]any{"base_url": "https://stale.example", "api_key": "stale-fixture"}
			judge.monitoringBudget, judge.request = NewMonitoringProbeBudgetService(repo), tests.runQualityJudgeRequest
			got := judge.Judge(t.Context(), 1, cfg, "21")
			require.Equal(t, slots.acquired, slots.released)
			for _, request := range repo.requests {
				require.False(t, request.Recovery, "grader failover cannot consume billing recovery reserves")
			}
			switch scope {
			case "global_day", "system":
				require.Equal(t, "judge_budget_deferred", got.Reason)
				require.Equal(t, "unknown", got.Verdict)
				require.Equal(t, denial, got.BudgetDeferral)
				require.Len(t, upstream.requests, len(repo.requests)-1)
			default:
				require.Equal(t, "correct", got.Verdict)
				require.Nil(t, got.BudgetDeferral)
				require.EqualValues(t, 3, got.AccountID)
				require.Len(t, repo.requests, 2)
				require.Equal(t, monitoringProbeHash("https://quality.example/tenant"), repo.requests[0].SiteHash)
				require.Equal(t, monitoringProbeHash("https://second.example/another"), repo.requests[1].SiteHash)
				require.Equal(t, config.UpstreamCredentialFingerprints(upstream.requests[len(upstream.requests)-1]), repo.requests[1].KeyHashes)
			}
			require.Equal(t, len(upstream.requests), repo.released, "only admitted physical attempts hold a lease")
		})
	}
}

func TestQualityMonitoringBudgetAnswerRetriesCountEachPhysicalAttempt(t *testing.T) {
	for rejects := 0; rejects < 3; rejects++ {
		t.Run(strconv.Itoa(rejects), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				repo := &monitoringBudgetRepoStub{}
				responses := make([]*http.Response, 0, rejects+1)
				for range rejects {
					responses = append(responses, newJSONResponse(503, `{"error":"busy"}`))
				}
				responses = append(responses, qualityBudgetReply("21"))
				tests, upstream := qualityBudgetTestService(repo, responses...)
				plan := qualityAnswerRetryPlan()
				plan.AccountID = 2
				runner := &ScheduledTestRunnerService{runPelican: tests.RunPelicanBackground, judgeQuality: func(context.Context, int64, *PelicanTestConfig, string) *QualityJudgment {
					return &QualityJudgment{Verdict: "correct"}
				}}
				result := runner.runPelicanSample(t.Context(), plan)
				require.Equal(t, "passed", qualityOutcome([]*ScheduledTestResult{result}))
				require.Len(t, upstream.requests, rejects+1)
				require.Len(t, repo.requests, rejects+1)
				require.Equal(t, rejects+1, repo.released)
				for _, request := range repo.requests {
					require.False(t, request.Recovery)
					require.Equal(t, monitoringProbeHash("https://quality.example/tenant"), request.SiteHash)
				}
			})
		})
	}
}

func TestQualityMonitoringBudgetUnavailableAndUnmarkedConnection(t *testing.T) {
	for _, cause := range []error{ErrMonitoringProbeBudgetUnavailable, errors.New("PRIVATE_DATABASE_FAILURE")} {
		repo := &monitoringBudgetRepoStub{denyAt: 1, err: cause}
		tests, upstream := qualityBudgetTestService(repo, qualityBudgetReply("21"))
		plan := qualityAnswerRetryPlan()
		plan.AccountID = 2
		runner := &ScheduledTestRunnerService{runPelican: tests.RunPelicanBackground}
		result := runner.runPelicanSample(t.Context(), plan)
		require.Equal(t, "answer_budget_deferred", result.ErrorMessage)
		require.Equal(t, "budget_unavailable", result.QualityJudgment.BudgetDeferral.Reason)
		require.NotContains(t, result.ErrorMessage, "PRIVATE")
		require.Empty(t, upstream.requests)
		// The connection endpoint is outside quality generation; merely wiring
		// this service must not put unmarked traffic into the monitoring budget.
		c, _ := newTestContext()
		require.NoError(t, tests.TestAccountConnection(c, 2, "test-model", "hi", AccountTestModeDefault))
		require.Len(t, upstream.requests, 1)
		require.Len(t, repo.requests, 1)
	}
}

func TestQualityMonitoringBudgetNativeInvocation(t *testing.T) {
	for _, provider := range []string{"vertex", "bedrock_apikey", "bedrock_sigv4"} {
		for _, outcome := range []string{"usage", "token_limit", "settlement_failure", "unmarked"} {
			t.Run(provider+"/"+outcome, func(t *testing.T) {
				account := &Account{ID: 512, Platform: PlatformAnthropic, Type: AccountTypeBedrock, Status: StatusActive, Concurrency: 1,
					Credentials: map[string]any{"auth_mode": "apikey", "api_key": "fixture-bedrock-key", "aws_region": "us-east-1"}}
				body := `{"type":"message","content":[{"type":"text","text":"answer"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":2,"cache_read_input_tokens":5,"cache_creation_input_tokens":4}}`
				response := newJSONResponse(http.StatusOK, body)
				switch provider {
				case "vertex":
					account.Type = AccountTypeServiceAccount
					account.Credentials = map[string]any{
						"service_account_json": `{"type":"service_account","project_id":"vertex-proj","private_key_id":"kid","private_key":"-----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----\n","client_email":"svc@vertex-proj.iam.gserviceaccount.com"}`,
						"location":             "global",
					}
					response.Header.Set("Content-Type", "text/event-stream")
					response.Body = io.NopCloser(strings.NewReader("data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":0,\"cache_read_input_tokens\":5,\"cache_creation_input_tokens\":4}}}\n\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"answer\"}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\ndata: {\"type\":\"message_stop\"}\n\n"))
				case "bedrock_sigv4":
					account.Credentials = map[string]any{"aws_access_key_id": "AKIAFIXTUREBUDGET1234", "aws_secret_access_key": "fixture-secret", "aws_region": "us-east-1"}
				}
				upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{response}}
				tests := pelicanClaudeTestService(account, monitoringBudgetHTTP{base: upstream})
				if provider == "vertex" {
					key, err := parseVertexServiceAccountKey(account)
					require.NoError(t, err)
					cache := newClaudeTokenCacheStub()
					cache.tokens[vertexServiceAccountCacheKey(account, key)] = "fixture-vertex-token"
					tests.claudeTokenProvider = NewClaudeTokenProvider(nil, cache, nil)
				}
				denial := &MonitoringProbeBudgetDenial{Reason: "token_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}
				repo := &monitoringBudgetRepoStub{}
				switch outcome {
				case "token_limit", "unmarked":
					repo.acquire = func(request MonitoringProbeBudgetRequest, _ int) (string, error) {
						if request.MeterTokens {
							return "", denial
						}
						return "fixture-lease", nil
					}
				case "settlement_failure":
					repo.releaseErr = errors.New("fixture SQL failure")
				}
				tests.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
				c, _ := newTestContext()
				var err error
				if outcome == "unmarked" {
					err = tests.TestAccountConnection(c, account.ID, "claude-sonnet-4-5", "hi", AccountTestModeDefault)
				} else {
					err = tests.TestPelicanAccountConnection(c, account.ID, "claude-sonnet-4-5", "answer", "high")
				}
				switch outcome {
				case "token_limit":
					require.ErrorIs(t, err, denial)
					require.Zero(t, upstream.callCount, "token exhaustion must reject before physical generation")
					require.Zero(t, repo.released)
				case "unmarked":
					require.NoError(t, err)
					require.Equal(t, 1, upstream.callCount)
					require.Empty(t, repo.requests, "wiring must not put normal tests into monitoring budgets")
				default:
					if outcome == "settlement_failure" {
						require.ErrorIs(t, err, ErrMonitoringProbeBudgetUnavailable)
					} else {
						require.NoError(t, err)
					}
					require.Equal(t, 1, upstream.callCount)
					require.Len(t, repo.requests, 1)
					require.True(t, repo.requests[0].MeterTokens)
					require.False(t, repo.requests[0].Recovery)
					require.Equal(t, []MonitoringProbeTokenUsage{{Tokens: 14, Reported: true}}, repo.usages)
				}
			})
		}
	}
}

func TestQualityMonitoringBudgetJevActualUsage(t *testing.T) {
	for _, outcome := range []string{"reported", "zero", "missing", "partial", "token_limit", "settlement_failure"} {
		t.Run(outcome, func(t *testing.T) {
			usage := `,"usage":{"input_tokens":3,"output_tokens":2}`
			want := MonitoringProbeTokenUsage{Tokens: 5, Reported: true}
			switch outcome {
			case "zero":
				usage, want = `,"usage":{"input_tokens":0,"output_tokens":0}`, MonitoringProbeTokenUsage{Reported: true}
			case "missing":
				usage, want = "", MonitoringProbeTokenUsage{}
			case "partial":
				usage, want = `,"usage":{"input_tokens":3}`, MonitoringProbeTokenUsage{Tokens: 3}
			}
			calls := 0
			svc, cfg, audit, _ := qualityJevFixture(t, func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, "/v1/systemone", req.URL.Path)
				body := strings.TrimSuffix(qualityJevReply("correct", .99), "}") + usage + "}"
				return newJSONResponse(http.StatusOK, body), nil
			})
			repo := &monitoringBudgetRepoStub{}
			denial := &MonitoringProbeBudgetDenial{Reason: "token_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}
			switch outcome {
			case "token_limit":
				repo.acquire = func(request MonitoringProbeBudgetRequest, _ int) (string, error) {
					if request.MeterTokens {
						return "", denial
					}
					return "fixture-lease", nil
				}
			case "settlement_failure":
				repo.releaseErr = errors.New("PRIVATE_FIXTURE_SQL_FAILURE")
			}
			svc.monitoringBudget = NewMonitoringProbeBudgetService(repo)
			got := svc.Judge(t.Context(), 1, cfg, "21")
			if outcome == "token_limit" || outcome == "settlement_failure" {
				require.Equal(t, "judge_budget_deferred", got.Reason)
				require.Equal(t, "unknown", got.Verdict)
				require.NotNil(t, got.BudgetDeferral)
				if outcome == "token_limit" {
					require.Zero(t, calls)
					require.Zero(t, repo.released)
				} else {
					require.Equal(t, "budget_unavailable", got.BudgetDeferral.Reason)
					require.Equal(t, []MonitoringProbeTokenUsage{want}, repo.usages)
				}
			} else {
				require.Equal(t, "correct", got.Verdict)
				require.Nil(t, got.BudgetDeferral)
				require.Equal(t, 1, calls)
				require.Equal(t, []MonitoringProbeTokenUsage{want}, repo.usages)
			}
			require.Len(t, repo.requests, 1)
			require.True(t, repo.requests[0].MeterTokens)
			require.False(t, repo.requests[0].Recovery)
			require.Empty(t, audit.keyHealth)
			require.Empty(t, svc.jev.slots)
		})
	}
}

func TestQualityMonitoringBudgetDeferralNeverChangesAccountQuality(t *testing.T) {
	for _, tc := range []struct{ phase, reason, scope string }{
		{"answer", "request_limit", "global_day"}, {"llm", "request_limit", "global_day"},
		{"answer", "plugin_metering_unavailable", "plugin"}, {"llm", "plugin_metering_unavailable", "plugin"},
	} {
		t.Run(tc.phase+"/"+tc.reason, func(t *testing.T) {
			phase := tc.phase
			plan, result := qualityMeasurementFixture()
			plan.PelicanConfig.Quality.EvidenceValidForSeconds = 120
			plan.PelicanConfig.Quality.Judge = &QualityJudgeConfig{Kind: "llm", GroupID: 8, ModelID: "fixture-model", Prompt: "compare"}
			judgment := &QualityJudgment{Verdict: "unknown", Reason: phase + "_budget_deferred",
				BudgetDeferral: &MonitoringProbeBudgetDenial{Reason: tc.reason, Scope: tc.scope, RetryAt: time.Now().Add(time.Minute)}}
			if phase == "llm" {
				judgment.Kind, judgment.Reason, judgment.RulesVersion = "llm", "judge_budget_deferred", qualityLLMRulesVersion
				judgment.GroupID, judgment.ModelID = 8, "fixture-model"
			}
			applyQualityJudgment(result, judgment)
			recordQualityMeasurement(plan, result)
			require.Nil(t, result.PelicanConfig.QualityMeasurement.ValidUntil)
			require.Equal(t, "unknown", result.PelicanConfig.QualityMeasurement.Dimensions["grading"].Status)
			require.Equal(t, "unknown", result.PelicanConfig.QualityMeasurement.Dimensions["answer_correctness"].Status)
			plans, results := &qualityPlanRepo{}, &pelicanResults{}
			runner := &ScheduledTestRunnerService{planRepo: plans, scheduledSvc: NewScheduledTestService(plans, results)}
			runner.runPelican = func(context.Context, int64, string, *PelicanTestConfig) (*ScheduledTestResult, error) {
				if phase == "answer" {
					sample := *result
					config := *result.PelicanConfig
					sample.PelicanConfig = &config
					return &sample, nil
				}
				return &ScheduledTestResult{Status: "success", ResponseText: "42"}, nil
			}
			runner.judgeQuality = func(context.Context, int64, *PelicanTestConfig, string) *QualityJudgment { return judgment }
			scheduled := pelicanPlan()
			scheduled.PelicanConfig.QuestionKind = "candy"
			scheduled.PelicanConfig.Quality = plan.PelicanConfig.Quality
			require.True(t, runner.runOnePlan(t.Context(), scheduled))
			require.Equal(t, []string{"inconclusive"}, plans.outcomes)
			require.NotEmpty(t, results.results)
			for _, saved := range results.results {
				require.Equal(t, judgment.BudgetDeferral, saved.QualityJudgment.BudgetDeferral)
			}
		})
	}
}

type qualityBudgetCloseBody struct {
	io.ReadCloser
	close func()
	read  func()
}

func (b qualityBudgetCloseBody) Read(p []byte) (int, error) {
	if b.read != nil {
		b.read()
	}
	return b.ReadCloser.Read(p)
}

func (b qualityBudgetCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.close()
	return err
}

func TestQualityMonitoringBudgetLeaseLostOnCloseIsNotSuccessfulSSE(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		response := qualityBudgetReply("21")
		// Lose only the real budget lease's child context via its renewal.
		// Canceling the caller instead would correctly prohibit all SSE writes.
		response.Body = qualityBudgetCloseBody{ReadCloser: response.Body, close: func() {
			time.Sleep(41 * time.Second)
			synctest.Wait()
		}}
		repo := &monitoringBudgetRepoStub{renew: func(context.Context) (bool, error) { return false, nil }}
		tests, upstream := qualityBudgetTestService(repo, response)
		c, recorder := newTestContext()
		c.Request = c.Request.WithContext(t.Context())
		err := tests.TestPelicanAccountConnection(c, 2, "fixture-model", "answer", "medium")
		require.ErrorIs(t, err, ErrMonitoringProbeBudgetLeaseLost)
		require.NoError(t, c.Request.Context().Err(), "budget loss must not cancel the downstream caller")
		_, message := parsePelicanOutput(recorder.Body.String())
		require.NotEmpty(t, message, "the interactive SSE consumer must also see the lease loss after the body closed")
		require.Len(t, upstream.requests, 1)
		require.Equal(t, 1, repo.released)
	})
}

func TestQualityMonitoringBudgetAdaptiveNativeBases(t *testing.T) {
	for _, platform := range []string{PlatformKimi, PlatformDeepseek, PlatformZhipu, PlatformMiniMax} {
		for _, bases := range []string{"separate_hosts", "tenant_paths", "defaults"} {
			t.Run(platform+"/"+bases, func(t *testing.T) {
				account := adaptiveCNAccountTestAccount(2, platform)
				switch bases {
				case "defaults":
					delete(account.Credentials, "api_base_urls")
				case "tenant_paths":
					account.Credentials["api_base_urls"] = map[string]any{
						APIProtocolChatCompletions: "https://quality.example/chat/v1",
						APIProtocolAnthropic:       "https://quality.example/anthropic",
						APIProtocolResponses:       "https://quality.example/responses/v1",
					}
				}
				account.Credentials["api_key"] = "final-quality-fixture"
				responses := []*http.Response{adaptiveCNChatTestResponse(), adaptiveCNAnthropicTestResponse()}
				protocols := []string{APIProtocolChatCompletions, APIProtocolAnthropic}
				if account.SupportsNativeCNResponses() {
					responses = append(responses, adaptiveCNResponsesTestResponse())
					protocols = append(protocols, APIProtocolResponses)
				}
				tests, upstream := adaptiveCNAccountTestService(account, responses...)
				repo := &monitoringBudgetRepoStub{}
				tests.httpUpstream = monitoringBudgetHTTP{base: tests.httpUpstream}
				tests.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
				c, _ := newTestContext()
				require.NoError(t, tests.TestPelicanAccountConnection(c, 2, account.providerDefaultTestModel(), "answer", "medium"))
				require.Len(t, upstream.requests, len(protocols))
				require.Len(t, repo.requests, len(protocols))
				require.Equal(t, len(protocols), repo.released)
				for i, protocol := range protocols {
					site, err := CanonicalNewAPISite(account.GetCNProtocolBaseURL(protocol))
					require.NoError(t, err)
					require.Equal(t, monitoringProbeHash(site), repo.requests[i].SiteHash)
					require.Equal(t, config.UpstreamCredentialFingerprints(upstream.requests[i]), repo.requests[i].KeyHashes)
					credential := upstream.requests[i].Header.Get("Authorization")
					if protocol == APIProtocolAnthropic {
						credential = upstream.requests[i].Header.Get("x-api-key")
					}
					require.Contains(t, credential, "final-quality-fixture")
					require.False(t, repo.requests[i].Recovery)
				}
			})
		}
	}
}

func TestQualityMonitoringBudgetAdaptiveDenialStopsAnswer(t *testing.T) {
	for _, at := range []int{1, 2, 3} {
		t.Run(strconv.Itoa(at), func(t *testing.T) {
			account := adaptiveCNAccountTestAccount(2, PlatformKimi)
			tests, upstream := adaptiveCNAccountTestService(account, adaptiveCNChatTestResponse(), adaptiveCNAnthropicTestResponse(), adaptiveCNResponsesTestResponse())
			denial := &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}
			repo := &monitoringBudgetRepoStub{denyAt: at, err: denial}
			tests.httpUpstream = monitoringBudgetHTTP{base: tests.httpUpstream}
			tests.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
			plan := qualityAnswerRetryPlan()
			plan.AccountID = 2
			runner := &ScheduledTestRunnerService{runPelican: tests.RunPelicanBackground, judgeQuality: func(context.Context, int64, *PelicanTestConfig, string) *QualityJudgment {
				t.Fatal("a partially completed answer deferred locally must not invoke a grader")
				return nil
			}}
			result := runner.runPelicanSample(t.Context(), plan)
			require.Equal(t, "inconclusive", qualityOutcome([]*ScheduledTestResult{result}))
			require.Equal(t, "answer_budget_deferred", result.QualityJudgment.Reason)
			require.Equal(t, denial, result.QualityJudgment.BudgetDeferral)
			if at > 1 {
				require.NotEmpty(t, result.ResponseText, "retain the answer already observed before local deferral")
			} else {
				require.Empty(t, result.ResponseText)
			}
			require.Equal(t, at > 1, result.monitoringBudgetAdmitted, "only actual physical admission consumes a queue turn")
			require.Len(t, upstream.requests, at-1)
			require.Len(t, repo.requests, at, "local deferral must not restart the multi-protocol answer")
			require.Equal(t, at-1, repo.released)
		})
	}
}

func TestQualityMonitoringBudgetNativeWSPhysicalAttempts(t *testing.T) {
	for _, tc := range []struct {
		name               string
		denyAt             int
		prewarm            bool
		handshakes, frames int32
		acquires, releases int
	}{
		{"denied_handshake", 1, false, 0, 0, 1, 0},
		{"denied_answer", 2, false, 1, 0, 2, 1},
		{"answer", 0, false, 1, 1, 2, 2},
		{"denied_prewarm", 2, true, 1, 0, 2, 1},
		{"denied_after_prewarm", 3, true, 1, 1, 3, 2},
		{"prewarm_and_answer", 0, true, 1, 2, 3, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, handshakes, frames := qualityBudgetWSServer(t)
			tests, gateway, account := availabilityWSTestServices(t, server)
			gateway.cfg.Gateway.OpenAIWS.PrewarmGenerateEnabled = tc.prewarm
			denial := &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}
			repo := &monitoringBudgetRepoStub{denyAt: tc.denyAt, err: denial}
			tests.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
			result, err := tests.RunPelicanBackground(t.Context(), account.ID, "target", &PelicanTestConfig{
				QuestionKind: "candy", Prompt: CandyPrompt, ReasoningEffort: "high", ParallelCount: 1,
				Availability: &AvailabilityPolicy{ValidForSeconds: 60},
			})
			require.NoError(t, err)
			if tc.denyAt > 0 {
				require.Equal(t, "answer_budget_deferred", result.ErrorMessage)
				require.Equal(t, "unknown", result.QualityJudgment.Verdict)
				require.Equal(t, denial, result.QualityJudgment.BudgetDeferral)
				require.Equal(t, "inconclusive", result.PelicanConfig.AvailabilityResult.Status)
			} else {
				require.Equal(t, "success", result.Status, result.ErrorMessage)
				require.Nil(t, result.QualityJudgment)
			}
			require.Equal(t, tc.handshakes, handshakes.Load())
			require.Equal(t, tc.frames, frames.Load())
			require.Len(t, repo.requests, tc.acquires)
			require.Equal(t, tc.releases, repo.released)
			var returnedTokens int64
			for _, usage := range repo.usages {
				returnedTokens += usage.Tokens
			}
			require.Equal(t, int64(tc.frames)*2, returnedTokens, "handshakes have no generation usage; prewarm and answer each return their own actual usage")
			for _, request := range repo.requests {
				require.Equal(t, monitoringProbeHash(server.URL), request.SiteHash)
				require.Equal(t, []string{config.UpstreamKeyFingerprint("fixture")}, request.KeyHashes)
				require.False(t, request.Recovery)
			}
		})
	}
}

func TestQualityMonitoringBudgetNativeWSHoldsTurnSlot(t *testing.T) {
	entered, proceed := make(chan struct{}), make(chan struct{})
	server, handshakes, frames := qualityBudgetWSServer(t, func(int32) { close(entered); <-proceed })
	defer close(proceed)
	tests, _, account := availabilityWSTestServices(t, server)
	repo := &monitoringBudgetRepoStub{}
	tests.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan *ScheduledTestResult, 1)
	go func() {
		result, _ := tests.RunPelicanBackground(ctx, account.ID, "target", &PelicanTestConfig{QuestionKind: "candy", Prompt: CandyPrompt})
		done <- result
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("the admitted turn did not reach the upstream")
	}
	repo.mu.Lock()
	acquired, released := len(repo.requests), repo.released
	repo.mu.Unlock()
	require.Equal(t, 2, acquired, "one handshake plus one generation attempt")
	require.Equal(t, 1, released, "the handshake is complete; the generation slot must still be held")
	require.EqualValues(t, 1, handshakes.Load())
	require.EqualValues(t, 1, frames.Load())
	cancel()
	select {
	case result := <-done:
		require.NotEqual(t, "success", result.Status)
	case <-time.After(2 * time.Second):
		t.Fatal("a canceled monitoring request must stop without detached draining")
	}
	repo.mu.Lock()
	released = repo.released
	repo.mu.Unlock()
	require.Equal(t, 2, released, "cancellation returns the remaining generation slot")
}

type qualityBudgetWSDialer func(context.Context, string, http.Header, string) (openAIWSClientConn, int, http.Header, error)

func (dial qualityBudgetWSDialer) Dial(ctx context.Context, target string, headers http.Header, proxy string) (openAIWSClientConn, int, http.Header, error) {
	return dial(ctx, target, headers, proxy)
}

func TestQualityMonitoringBudgetNativeWSLeaseLoss(t *testing.T) {
	for _, phase := range []string{"handshake", "prewarm", "answer"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tests, gateway, account := availabilityWSTestServices(t, &httptest.Server{URL: "https://fixture.invalid"})
				gateway.cfg.Gateway.OpenAIWS.PrewarmGenerateEnabled = phase == "prewarm"
				gateway.cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 300
				gateway.cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 300
				repo := &monitoringBudgetRepoStub{renew: func(context.Context) (bool, error) { return false, nil }}
				tests.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
				conn := &openAIWSCaptureConn{events: [][]byte{[]byte(`{"type":"response.completed"}`)}, readDelays: []time.Duration{100 * time.Second}}
				dials := 0
				gateway.getOpenAIWSConnPool().setClientDialerForTest(qualityBudgetWSDialer(func(ctx context.Context, _ string, _ http.Header, _ string) (openAIWSClientConn, int, http.Header, error) {
					dials++
					require.True(t, HTTPUpstreamRedirectsDisabled(ctx))
					if phase == "handshake" {
						// Even a dialer that returns a connection after losing its
						// lease must not publish that socket or a passing result.
						time.Sleep(41 * time.Second)
					}
					return conn, 0, nil, nil
				}))
				started := time.Now()
				result, err := tests.RunPelicanBackground(t.Context(), account.ID, "target", &PelicanTestConfig{QuestionKind: "candy", Prompt: CandyPrompt})
				require.NoError(t, err)
				require.Equal(t, "answer_budget_deferred", result.ErrorMessage)
				require.Equal(t, "unknown", result.QualityJudgment.Verdict)
				require.Equal(t, "budget_unavailable", result.QualityJudgment.BudgetDeferral.Reason)
				require.Equal(t, "inconclusive", result.PelicanConfig.AvailabilityResult.Status)
				require.Less(t, time.Since(started), 45*time.Second, "local lease loss must not enter the business drain/reconnect path")
				require.NoError(t, t.Context().Err(), "the downstream parent is still valid")
				require.Equal(t, 1, dials)
				require.True(t, conn.closed)
				require.Equal(t, len(repo.requests), repo.released)
			})
		})
	}
}

func TestQualityMonitoringBudgetNativeWSFrozenCredentialsAndReuse(t *testing.T) {
	repo := &monitoringBudgetRepoStub{}
	ctx := NewMonitoringProbeBudgetService(repo).Context(t.Context(), "https://fixture.invalid/tenant", false)
	pool := newOpenAIWSConnPool(newOpenAIWSExecutionScopeTestConfig())
	t.Cleanup(pool.Close)
	dialer := &openAIWSCaptureDialer{conn: &openAIWSCaptureConn{}}
	pool.setClientDialerForTest(dialer)
	req := openAIWSAcquireRequest{Account: &Account{ID: 42}, WSURL: "wss://fixture.invalid/tenant/v1/responses?key=query-fixture",
		Headers: http.Header{"Authorization": {"Bearer old-fixture"}},
		HeadersFactory: func(_ context.Context, h http.Header) (http.Header, error) {
			h.Set("Authorization", "Bearer final-fixture")
			return h, nil
		}}
	lease, err := pool.Acquire(ctx, req)
	require.NoError(t, err)
	connID := lease.ConnID()
	for turn := 0; turn < 2; turn++ {
		turnCtx, finish, err := lease.beginMonitoringProbeRequest(ctx)
		require.NoError(t, err)
		require.NoError(t, finishMonitoringProbeWSRequest(turnCtx, finish))
		require.NoError(t, ctx.Err())
		require.False(t, lease.conn.isClosed(), "finishing a turn must not close the reusable socket")
		lease.Release()
		if turn == 0 {
			lease, err = pool.Acquire(ctx, req)
			require.NoError(t, err)
			require.Equal(t, connID, lease.ConnID())
		}
	}
	require.Equal(t, 1, dialer.DialCount())
	require.Len(t, repo.requests, 3, "one handshake and two independently accounted turns")
	require.Equal(t, 3, repo.released)
	for _, request := range repo.requests {
		require.Equal(t, monitoringProbeHash("https://fixture.invalid/tenant"), request.SiteHash)
		require.ElementsMatch(t, []string{config.UpstreamKeyFingerprint("final-fixture"), config.UpstreamKeyFingerprint("query-fixture")}, request.KeyHashes)
		require.NotContains(t, request.KeyHashes, config.UpstreamKeyFingerprint("old-fixture"))
	}
}

func TestQualityMonitoringBudgetNativeWSBackgroundPrewarm(t *testing.T) {
	for _, denied := range []bool{false, true} {
		t.Run(strconv.FormatBool(denied), func(t *testing.T) {
			repo := &monitoringBudgetRepoStub{}
			ctx, cancel := context.WithCancel(NewMonitoringProbeBudgetService(repo).Context(t.Context(), "https://fixture.invalid/tenant", false))
			defer cancel()
			pool := newOpenAIWSConnPool(newOpenAIWSExecutionScopeTestConfig())
			t.Cleanup(pool.Close)
			dialer := qualityBudgetWSDialer(func(ctx context.Context, _ string, _ http.Header, _ string) (openAIWSClientConn, int, http.Header, error) {
				require.True(t, HTTPUpstreamRedirectsDisabled(ctx))
				return &openAIWSCaptureConn{}, 0, nil, nil
			})
			pool.setClientDialerForTest(dialer)
			req := openAIWSAcquireRequest{Account: &Account{ID: 42}, WSURL: "wss://fixture.invalid/tenant/v1/responses", Headers: http.Header{"Authorization": {"Bearer final-fixture"}}}
			lease, err := pool.Acquire(ctx, req)
			require.NoError(t, err)
			lease.Release()
			ap, ok := pool.getAccountPool(42)
			require.True(t, ok)
			ap.mu.Lock()
			background := cloneOpenAIWSAcquireRequest(*ap.lastAcquire)
			generation := ap.generation
			ap.mu.Unlock()
			if denied {
				repo.denyAt, repo.err = 2, &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}
			}
			cancel()
			pool.prewarmConns(42, background, 1, generation)
			require.Len(t, repo.requests, 2, "the delayed dial must retain its originating budget")
			require.Nil(t, monitoringProbeLocalError(ctx), "background results must not mutate an already completed quality test")
			ap.mu.Lock()
			failures := ap.prewarmFails
			ap.mu.Unlock()
			require.Zero(t, failures, "a local deferral is not an upstream failure")
			if denied {
				require.Equal(t, 1, repo.released)
			} else {
				require.Equal(t, 2, repo.released)
			}
		})
	}
}

func TestQualityMonitoringBudgetBPSPhysicalAttempts(t *testing.T) {
	for _, denied := range []bool{false, true} {
		t.Run(strconv.FormatBool(denied), func(t *testing.T) {
			repo := &monitoringBudgetRepoStub{}
			if denied {
				repo.denyAt, repo.err = 1, &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}
			}
			upstream := &httpUpstreamRecorder{resp: qualityBudgetReply("21")}
			gateway := openAIClientToolsTestService(upstream)
			gateway.httpUpstream = monitoringBudgetHTTP{base: upstream}
			account := excelAccount()
			// A native Codex base does not change the fixed BPS destination.
			account.Credentials["base_url"] = "https://native.example/tenant"
			tests := &AccountTestService{cfg: gateway.cfg, accountRepo: &stateProbeAccountRepo{account: account}, httpUpstream: gateway.httpUpstream, openaiGatewayService: gateway}
			tests.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
			result, err := tests.RunPelicanBackground(t.Context(), account.ID, "gpt-6-astra", bpsObservationConfig())
			require.NoError(t, err)
			if denied {
				require.Equal(t, "answer_budget_deferred", result.ErrorMessage)
				require.Equal(t, "unknown", result.QualityJudgment.Verdict)
				require.Equal(t, repo.err, result.QualityJudgment.BudgetDeferral)
				require.Empty(t, upstream.requests)
				require.Zero(t, repo.released)
			} else {
				require.Equal(t, "success", result.Status, result.ErrorMessage)
				require.Equal(t, "21", result.ResponseText)
				require.Len(t, upstream.requests, 1)
				require.True(t, HTTPUpstreamRedirectsDisabled(upstream.requests[0].Context()))
				require.Equal(t, []string{config.UpstreamKeyFingerprint("test-token")}, repo.requests[0].KeyHashes)
				require.Equal(t, 1, repo.released)
			}
			require.Len(t, repo.requests, 1)
			require.Equal(t, monitoringProbeHash("https://bps.openai.com"), repo.requests[0].SiteHash)
			require.False(t, repo.requests[0].Recovery)
			require.True(t, account.IsExcelBPSEnabled())
			require.True(t, account.Schedulable)
		})
	}
}

func TestQualityMonitoringBudgetBPSImages(t *testing.T) {
	for _, denied := range []bool{false, true} {
		t.Run(strconv.FormatBool(denied), func(t *testing.T) {
			repo := &monitoringBudgetRepoStub{}
			if denied {
				repo.denyAt, repo.err = 1, &MonitoringProbeBudgetDenial{Reason: "token_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}
			}
			upstream := &httpUpstreamRecorder{resp: openAIImagesJSONResponse()}
			gateway := newOpenAIImagesTestService(t, monitoringBudgetHTTP{base: upstream})
			account := excelBPSImagesAccount()
			account.Credentials["base_url"] = "https://native.example/tenant"
			tests := &AccountTestService{cfg: gateway.cfg, accountRepo: &stateProbeAccountRepo{account: account}, httpUpstream: gateway.httpUpstream, openaiGatewayService: gateway}
			tests.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
			c, output := newTestContext()
			err := tests.TestPelicanAccountConnection(c, account.ID, "gpt-image-2", "draw", "")
			if denied {
				require.ErrorIs(t, err, repo.err)
				require.Empty(t, upstream.requests, "a local image deferral must not fall back to native Codex")
				require.NotContains(t, output.Body.String(), `"success":true`)
			} else {
				require.NoError(t, err)
				require.Len(t, upstream.requests, 1)
				require.Equal(t, basispoints.ImagesGenerationsURL, upstream.requests[0].URL.String())
				require.True(t, HTTPUpstreamRedirectsDisabled(upstream.requests[0].Context()))
				require.Equal(t, []MonitoringProbeTokenUsage{{Tokens: 30, Reported: true}}, repo.usages)
				require.Contains(t, output.Body.String(), `"success":true`)
			}
			require.Len(t, repo.requests, 1)
			require.Equal(t, monitoringProbeHash("https://bps.openai.com"), repo.requests[0].SiteHash)
			require.Equal(t, []string{config.UpstreamKeyFingerprint("test-token")}, repo.requests[0].KeyHashes)
			require.True(t, repo.requests[0].MeterTokens)
			require.False(t, repo.requests[0].Recovery)
		})
	}
}

func TestQualityMonitoringBudgetBPSAccountImageFormatFallback(t *testing.T) {
	repo := &monitoringBudgetRepoStub{}
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		newJSONResponse(http.StatusUnprocessableEntity, `{"error":{"message":"unsupported format"}}`), openAIImagesJSONResponse(),
	}}
	gateway := newOpenAIImagesTestService(t, monitoringBudgetHTTP{base: upstream})
	account := excelBPSImagesAccount()
	account.Credentials["base_url"] = "https://native.example/tenant"
	tests := &AccountTestService{cfg: gateway.cfg, accountRepo: &stateProbeAccountRepo{account: account}, httpUpstream: gateway.httpUpstream, openaiGatewayService: gateway}
	tests.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
	c, output := newTestContext()
	require.NoError(t, tests.TestPelicanAccountConnection(c, account.ID, "gpt-image-2", "draw", ""))
	require.Contains(t, output.Body.String(), `"success":true`)
	require.Len(t, repo.requests, 2)
	require.Equal(t, monitoringProbeHash("https://bps.openai.com"), repo.requests[0].SiteHash)
	require.Equal(t, monitoringProbeHash("https://chatgpt.com"), repo.requests[1].SiteHash)
	require.Len(t, upstream.requests, 2)
	require.Equal(t, []MonitoringProbeTokenUsage{{}, {Tokens: 30, Reported: true}}, repo.usages)
}

func TestQualityMonitoringBudgetBPSAccountImageFallbackLocalFailure(t *testing.T) {
	for _, phase := range []string{"read", "close", "settlement"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				repo := &monitoringBudgetRepoStub{}
				response := openAIImagesJSONResponse()
				body := qualityBudgetCloseBody{ReadCloser: response.Body, close: func() {}}
				if phase == "settlement" {
					body.close = func() { repo.releaseErr = errors.New("private settlement failure") }
				} else {
					repo.renew = func(context.Context) (bool, error) { return false, nil }
					lost := sync.OnceFunc(func() { time.Sleep(41 * time.Second); synctest.Wait() })
					if phase == "read" {
						body.read = lost
					} else {
						body.close = lost
					}
				}
				response.Body = body
				upstream := &httpUpstreamRecorder{responses: []*http.Response{
					newJSONResponse(http.StatusUnprocessableEntity, `{"error":{"message":"unsupported format"}}`), response,
				}}
				gateway := newOpenAIImagesTestService(t, monitoringBudgetHTTP{base: upstream})
				account := excelBPSImagesAccount()
				account.Credentials["base_url"] = "https://native.example/tenant"
				tests := &AccountTestService{cfg: gateway.cfg, accountRepo: &stateProbeAccountRepo{account: account}, httpUpstream: gateway.httpUpstream, openaiGatewayService: gateway}
				tests.SetMonitoringBudget(NewMonitoringProbeBudgetService(repo))
				c, output := newTestContext()
				err := tests.TestPelicanAccountConnection(c, account.ID, "gpt-image-2", "draw", "")
				require.NotNil(t, monitoringProbeDeferral(err, time.Now()))
				require.NotContains(t, output.Body.String(), `"success":true`)
				require.NotContains(t, output.Body.String(), `"type":"image"`)
				require.Len(t, upstream.requests, 2)
				require.Equal(t, 2, repo.released)
			})
		})
	}
}

func TestQualityMonitoringBudgetBPSLargeImageUsage(t *testing.T) {
	image := `"data":[{"b64_json":"` + strings.Repeat("YQ==", monitoringProbeUsageMaxBytes/4+1) + `"}]`
	for _, tc := range []struct {
		name, body string
		want       MonitoringProbeTokenUsage
	}{
		{"usage_last", `{` + image + `,"usage":{"input_tokens":10,"output_tokens":20,"total_tokens":30}}`, MonitoringProbeTokenUsage{Tokens: 30, Reported: true}},
		{"usage_first", `{"usage":{"input_tokens":10,"output_tokens":20},` + image + `}`, MonitoringProbeTokenUsage{Tokens: 30, Reported: true}},
		{"zero", `{` + image + `,"usage":{"total_tokens":0}}`, MonitoringProbeTokenUsage{Reported: true}},
		{"duplicate_usage", `{` + image + `,"usage":{"total_tokens":30},"usage":{"total_tokens":0}}`, MonitoringProbeTokenUsage{}},
		{"duplicate_counter", `{` + image + `,"usage":{"total_tokens":30,"total_tokens":0}}`, MonitoringProbeTokenUsage{}},
		{"nested_usage", `{` + image + `,"extra":{"usage":{"total_tokens":30}}}`, MonitoringProbeTokenUsage{}},
		{"missing", `{` + image + `}`, MonitoringProbeTokenUsage{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &monitoringBudgetRepoStub{}
			upstream := &httpUpstreamRecorder{resp: newJSONResponse(http.StatusOK, tc.body)}
			gateway := newOpenAIImagesTestService(t, monitoringBudgetHTTP{base: upstream})
			ctx := NewMonitoringProbeBudgetService(repo).qualityContext(t.Context())
			c, _ := newTestContext()
			c.Request = c.Request.WithContext(ctx)
			parsed := &OpenAIImagesRequest{Endpoint: openAIImagesGenerationsEndpoint, Model: "gpt-image-2", Prompt: "draw", N: 1}
			_, fallback, err := gateway.forwardExcelBPSImages(ctx, c, excelBPSImagesAccount(), parsed, parsed.Model, parsed.Model, time.Now())
			require.NoError(t, err)
			require.False(t, fallback)
			require.Equal(t, []MonitoringProbeTokenUsage{tc.want}, repo.usages)
			require.Equal(t, 1, repo.released)
		})
	}
}

func TestQualityMonitoringBudgetBPSImagesLocalFailure(t *testing.T) {
	for _, status := range []int{200, 401, 403, 422, 429, 503} {
		for _, phase := range []string{"read", "close", "settlement"} {
			t.Run(fmt.Sprintf("%d/%s", status, phase), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					repo := &monitoringBudgetRepoStub{}
					response := openAIImagesJSONResponse()
					response.StatusCode = status
					if phase == "settlement" {
						repo.releaseErr = errors.New("private settlement failure")
					} else {
						repo.renew = func(context.Context) (bool, error) { return false, nil }
						lost := sync.OnceFunc(func() { time.Sleep(41 * time.Second); synctest.Wait() })
						body := qualityBudgetCloseBody{ReadCloser: response.Body, close: func() {}}
						if phase == "read" {
							body.read = lost
						} else {
							body.close = lost
						}
						response.Body = body
					}
					upstream := &httpUpstreamRecorder{resp: response}
					gateway := newOpenAIImagesTestService(t, monitoringBudgetHTTP{base: upstream})
					ctx := NewMonitoringProbeBudgetService(repo).qualityContext(t.Context())
					c, _ := newTestContext()
					c.Request = c.Request.WithContext(ctx)
					parsed := &OpenAIImagesRequest{Endpoint: openAIImagesGenerationsEndpoint, Model: "gpt-image-2", Prompt: "draw", N: 1}
					_, fallback, err := gateway.forwardExcelBPSImages(ctx, c, excelBPSImagesAccount(), parsed, parsed.Model, parsed.Model, time.Now())
					require.NotNil(t, monitoringProbeDeferral(err, time.Now()))
					require.False(t, fallback)
					require.Len(t, upstream.requests, 1)
					require.Equal(t, 1, repo.released)
					_, recorded := c.Get(OpsUpstreamErrorsKey)
					require.False(t, recorded, "a local interruption must not become an image upstream failure")
					require.NoError(t, ctx.Err())
				})
			})
		}
	}
}

func TestQualityMonitoringBudgetBPSImageEditsAndFallback(t *testing.T) {
	for _, mode := range []string{"edits", "format_fallback", "format_fallback_denied", "provider_error_text"} {
		t.Run(mode, func(t *testing.T) {
			repo := &monitoringBudgetRepoStub{}
			if mode == "format_fallback_denied" {
				repo.denyAt, repo.err = 2, &MonitoringProbeBudgetDenial{Reason: "token_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}
			}
			upstream := &httpUpstreamRecorder{responses: []*http.Response{openAIImagesJSONResponse()}}
			if strings.HasPrefix(mode, "format_fallback") {
				upstream.responses = []*http.Response{newJSONResponse(http.StatusUnprocessableEntity, `{"error":{"message":"unsupported format"}}`), openAIImagesJSONResponse()}
			} else if mode == "provider_error_text" {
				upstream.responses = []*http.Response{newJSONResponse(http.StatusServiceUnavailable, `{"error":{"message":"monitoring probe deferred: token_limit"}}`)}
			}
			gateway := newOpenAIImagesTestService(t, monitoringBudgetHTTP{base: upstream})
			account := excelBPSImagesAccount()
			account.Credentials["base_url"] = "https://native.example/tenant"
			ctx := NewMonitoringProbeBudgetService(repo).qualityContext(t.Context())
			ctx = withPelicanTestOptions(ctx, pelicanTestOptions{observeOnly: true})
			probe := assertions.Type[monitoringProbeBudgetContext](t, ctx.Value(monitoringProbeBudgetKey{}))
			probe.sites = []string{"https://native.example/tenant"}
			ctx = context.WithValue(ctx, monitoringProbeBudgetKey{}, probe)
			c, _ := newTestContext()
			c.Request = c.Request.WithContext(ctx)
			parsed := &OpenAIImagesRequest{Endpoint: openAIImagesGenerationsEndpoint, Model: "gpt-image-2", Prompt: "draw", N: 1}
			if mode == "edits" {
				parsed.Endpoint = openAIImagesEditsEndpoint
				parsed.Uploads = []OpenAIImagesUpload{{FileName: "fixture.png", ContentType: "image/png", Data: []byte("fixture")}}
			}
			_, err := gateway.ForwardImages(ctx, c, account, nil, parsed, "")
			switch mode {
			case "format_fallback_denied":
				require.ErrorIs(t, err, repo.err)
				require.Len(t, upstream.requests, 1)
				require.Len(t, repo.requests, 2)
			case "provider_error_text":
				require.Error(t, err)
				require.Nil(t, monitoringProbeDeferral(err, time.Now()), "supplier text is not a local budget identity")
				require.Nil(t, monitoringProbeLocalError(ctx))
				require.Len(t, upstream.requests, 1)
			default:
				require.NoError(t, err)
				if mode == "edits" {
					require.Len(t, upstream.requests, 1)
					require.Equal(t, basispoints.ImagesEditsURL, upstream.requests[0].URL.String())
					require.Contains(t, upstream.requests[0].Header.Get("Content-Type"), "multipart/form-data")
				} else {
					require.Len(t, upstream.requests, 2)
					require.Equal(t, "chatgpt.com", upstream.requests[1].URL.Host)
					require.Equal(t, monitoringProbeHash("https://chatgpt.com"), repo.requests[1].SiteHash)
				}
			}
			require.Equal(t, monitoringProbeHash("https://bps.openai.com"), repo.requests[0].SiteHash)
			for _, request := range repo.requests {
				require.True(t, request.MeterTokens)
				require.False(t, request.Recovery)
			}
			require.Equal(t, len(upstream.requests), repo.released)
		})
	}
}

func TestQualityMonitoringBudgetBPSAttachments(t *testing.T) {
	for _, denyAt := range []int{0, 1, 2} {
		t.Run(strconv.Itoa(denyAt), func(t *testing.T) {
			t.Setenv("DATA_DIR", t.TempDir())
			repo := &monitoringBudgetRepoStub{denyAt: denyAt, err: &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}}
			upstream := &httpUpstreamRecorder{responses: []*http.Response{
				newJSONResponse(http.StatusOK, `{"openai_file_id":"file-budget123"}`), qualityBudgetReply("21"),
			}}
			gateway := openAIClientToolsTestService(upstream)
			enableNativeAttachments(gateway)
			gateway.httpUpstream = monitoringBudgetHTTP{base: upstream}
			ctx := NewMonitoringProbeBudgetService(repo).qualityContext(t.Context())
			ctx = withPelicanTestOptions(ctx, pelicanTestOptions{observeOnly: true})
			c, _ := newTestContext()
			c.Request = c.Request.WithContext(ctx)
			body, _ := nativeGatewayBody(t)
			_, err := gateway.Forward(ctx, c, excelAccount(), body)
			if denyAt > 0 {
				require.ErrorIs(t, err, repo.err)
				require.Len(t, upstream.requests, denyAt-1)
				require.Len(t, repo.requests, denyAt)
				require.Equal(t, denyAt-1, repo.released)
				_, recorded := c.Get(OpsUpstreamErrorsKey)
				require.False(t, recorded, "an attachment budget deferral must not create a provider error")
			} else {
				require.NoError(t, err)
				require.Len(t, upstream.requests, 2, "duplicate inline images share an upload, not a generation budget")
				require.Len(t, repo.requests, 2)
				require.Equal(t, 2, repo.released)
			}
			for i, request := range repo.requests {
				require.Equal(t, monitoringProbeHash("https://bps.openai.com"), request.SiteHash)
				require.Equal(t, []string{config.UpstreamKeyFingerprint("test-token")}, request.KeyHashes)
				require.Equal(t, i > 0, request.MeterTokens, "upload counts as a call, only generation meters tokens")
				require.False(t, request.Recovery)
			}
		})
	}
}

func TestQualityMonitoringBudgetBPSAttachmentLocalFailure(t *testing.T) {
	for _, status := range []int{200, 401, 429, 503} {
		for _, phase := range []string{"read", "close", "settlement"} {
			t.Run(fmt.Sprintf("%d/%s", status, phase), func(t *testing.T) {
				t.Setenv("DATA_DIR", t.TempDir())
				synctest.Test(t, func(t *testing.T) {
					repo := &monitoringBudgetRepoStub{}
					response := newJSONResponse(http.StatusOK, `{"openai_file_id":"file-budget123"}`)
					response.StatusCode = status
					if phase == "settlement" {
						repo.releaseErr = errors.New("private settlement failure")
					} else {
						repo.renew = func(context.Context) (bool, error) { return false, nil }
						lost := sync.OnceFunc(func() { time.Sleep(41 * time.Second); synctest.Wait() })
						body := qualityBudgetCloseBody{ReadCloser: response.Body, close: func() {}}
						if phase == "read" {
							body.read = lost
						} else {
							body.close = lost
						}
						response.Body = body
					}
					upstream := &httpUpstreamRecorder{resp: response}
					gateway := openAIClientToolsTestService(upstream)
					enableNativeAttachments(gateway)
					gateway.httpUpstream = monitoringBudgetHTTP{base: upstream}
					ctx := NewMonitoringProbeBudgetService(repo).qualityContext(t.Context())
					ctx = withPelicanTestOptions(ctx, pelicanTestOptions{observeOnly: true})
					c, _ := newTestContext()
					c.Request = c.Request.WithContext(ctx)
					c.Request.Header.Set("Session-Id", "attachment-budget-fixture")
					body, _ := nativeGatewayBody(t)
					_, err := gateway.Forward(ctx, c, excelAccount(), body)
					require.NotNil(t, monitoringProbeDeferral(err, time.Now()))
					require.Len(t, upstream.requests, 1, "a locally interrupted upload must not start generation")
					require.Len(t, repo.requests, 1)
					require.Equal(t, 1, repo.released)
					_, recorded := c.Get(OpsUpstreamErrorsKey)
					require.False(t, recorded)
					require.NoError(t, ctx.Err())
					// A returned file ID from a locally interrupted upload is not
					// remembered as a usable session attachment. Explicit recovery
					// must upload again before starting generation.
					repo.renew, repo.releaseErr = nil, nil
					upstream.responses = []*http.Response{newJSONResponse(http.StatusOK, `{"openai_file_id":"file-recovered123"}`), qualityBudgetReply("21")}
					fresh := NewMonitoringProbeBudgetService(repo).qualityContext(t.Context())
					fresh = withPelicanTestOptions(fresh, pelicanTestOptions{observeOnly: true})
					recovered, _ := newTestContext()
					recovered.Request = recovered.Request.WithContext(fresh)
					recovered.Request.Header.Set("Session-Id", "attachment-budget-fixture")
					_, err = gateway.Forward(fresh, recovered, excelAccount(), body)
					require.NoError(t, err)
					require.Len(t, upstream.requests, 3)
					require.Equal(t, basispoints.AttachmentsURL, upstream.requests[1].URL.String())
					require.Equal(t, basispoints.ResponsesURL, upstream.requests[2].URL.String())
					require.Equal(t, 3, repo.released)
				})
			})
		}
	}
}

func TestQualityMonitoringBudgetBPSLeaseLossIsLocal(t *testing.T) {
	for _, phase := range []string{"read", "close"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				repo := &monitoringBudgetRepoStub{renew: func(context.Context) (bool, error) { return false, nil }}
				response := qualityBudgetReply("21")
				delay := sync.OnceFunc(func() { time.Sleep(41 * time.Second); synctest.Wait() })
				body := qualityBudgetCloseBody{ReadCloser: response.Body, close: func() {}}
				if phase == "read" {
					body.read = delay
				} else {
					body.close = delay
				}
				response.Body = body
				upstream := &httpUpstreamRecorder{resp: response}
				gateway := openAIClientToolsTestService(upstream)
				gateway.httpUpstream = monitoringBudgetHTTP{base: upstream}
				ctx := NewMonitoringProbeBudgetService(repo).Context(t.Context(), "https://bps.openai.com", false)
				ctx = withPelicanTestOptions(ctx, pelicanTestOptions{observeOnly: true})
				c, _ := newTestContext()
				c.Request = c.Request.WithContext(ctx)
				_, err := gateway.Forward(ctx, c, excelAccount(), []byte(`{"model":"gpt-6-astra","stream":true,"input":"Return 21"}`))
				require.ErrorIs(t, err, ErrMonitoringProbeBudgetLeaseLost)
				require.ErrorIs(t, monitoringProbeLocalError(ctx), ErrMonitoringProbeBudgetLeaseLost)
				require.NoError(t, ctx.Err(), "lease loss only cancels its budget child")
				_, fault := c.Get(OpsUpstreamErrorsKey)
				require.False(t, fault, "local lease loss must not be recorded as an upstream stream failure")
				require.Len(t, upstream.requests, 1)
				require.Len(t, repo.requests, 1)
				require.Equal(t, 1, repo.released)
			})
		})
	}
}

func TestQualityMonitoringBudgetBPSRetriesAndRepairs(t *testing.T) {
	for _, phase := range []string{"encrypted_retry", "tool_repair", "unknown_tool"} {
		for _, denied := range []bool{false, true} {
			t.Run(phase+"/denied="+strconv.FormatBool(denied), func(t *testing.T) {
				repo := &monitoringBudgetRepoStub{}
				if denied {
					repo.denyAt, repo.err = 2, &MonitoringProbeBudgetDenial{Reason: "request_limit", Scope: "global_day", RetryAt: time.Now().Add(time.Hour)}
				}
				first := newJSONResponse(http.StatusOK, excelBPSRepairWire(t, "original", "Run client tool", "text(42);"))
				second := newJSONResponse(http.StatusOK, excelBPSRepairWire(t, "fixed", "codex2api.custom/functions.exec", "text(42);"))
				body := []byte(`{"model":"gpt-6-astra","stream":true,"input":"Return a tool call","tools":[{"type":"namespace","name":"functions","tools":[{"type":"custom","name":"exec"}]}]}`)
				switch phase {
				case "encrypted_retry":
					body = excelBPSEncryptedHistoryRequest(true)
					first = newJSONResponse(http.StatusBadRequest, excelBPSInvalidCiphertext)
					second = qualityBudgetReply("21")
				case "unknown_tool":
					body = []byte(`{"model":"gpt-6-astra","stream":false,"input":"Return a tool call","tools":[{"type":"function","name":"shell"}]}`)
					first = newJSONResponse(http.StatusOK, excelBPSRepairWire(t, "original", "Run", `{"name":"missing","arguments":{}}`))
					second = newJSONResponse(http.StatusOK, excelBPSRepairWire(t, "fixed", "Run", `{"name":"shell","arguments":{"cmd":"fixture"}}`))
				}
				upstream := &httpUpstreamRecorder{responses: []*http.Response{first, second}}
				gateway := openAIClientToolsTestService(upstream)
				gateway.httpUpstream = monitoringBudgetHTTP{base: upstream}
				ctx := NewMonitoringProbeBudgetService(repo).Context(t.Context(), "https://bps.openai.com", false)
				ctx = withPelicanTestOptions(ctx, pelicanTestOptions{observeOnly: true})
				c, recorder := newTestContext()
				c.Request = c.Request.WithContext(ctx)
				_, err := gateway.Forward(ctx, c, excelAccount(), body)
				if denied {
					require.ErrorIs(t, err, repo.err)
					require.Len(t, upstream.requests, 1, "a deferred correction must not send or try another route")
					require.Equal(t, 1, repo.released)
					require.NotContains(t, recorder.Body.String(), "response.completed")
				} else {
					require.NoError(t, err)
					require.Len(t, upstream.requests, 2)
					require.Equal(t, 2, repo.released)
				}
				require.Len(t, repo.requests, 2, "each original and retry/correction is a physical attempt")
				for _, request := range repo.requests {
					require.Equal(t, monitoringProbeHash("https://bps.openai.com"), request.SiteHash)
					require.Equal(t, []string{config.UpstreamKeyFingerprint("test-token")}, request.KeyHashes)
					require.False(t, request.Recovery)
				}
			})
		}
	}
}
