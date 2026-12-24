package service

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/qualityqueue"
	"github.com/Wei-Shaw/sub2api/internal/pkg/qualityqueue/queuetest"
	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/require"
)

func TestQuality5xxSignalsFilterAndCoalesceAcrossReplicas(t *testing.T) {
	r := miniredis.RunT(t)
	client := queuetest.NewClient(r.Addr())
	defer func() { _ = client.Close() }()
	trigger := &quality5xxTrigger{queue: qualityqueue.NewRedis(client)}
	t.Cleanup(func() { _ = trigger.queue.Close() })
	ctx := context.Background()
	oauth := &Account{ID: 42, Type: AccountTypeOAuth}
	trigger.Observe(ctx, oauth, 429)
	trigger.Observe(ctx, &Account{ID: 43, Type: AccountTypeUpstream}, 503)
	trigger.Observe(ctx, &Account{ID: 44, Type: AccountTypeSetupToken}, 503)
	trigger.Observe(context.WithValue(ctx, qualityProbeContextKey{}, true), oauth, 503)
	require.EqualValues(t, 0, client.ZCard(ctx, quality5xxPendingKey).Val())
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); trigger.Observe(ctx, oauth, 502) }()
	}
	wg.Wait()
	require.Equal(t, []string{"42"}, client.ZRange(ctx, quality5xxPendingKey, 0, -1).Val())
	client.ZRem(ctx, quality5xxPendingKey, "42")
	trigger.Observe(ctx, oauth, 500)
	require.EqualValues(t, 1, client.ZCard(ctx, quality5xxPendingKey).Val(), "a new failure after completion must run immediately")
	r.FastForward(61 * time.Second)
	trigger.Observe(ctx, oauth, 599)
	require.EqualValues(t, 1, client.ZCard(ctx, quality5xxPendingKey).Val())
}

type qualityTriggerPlans struct {
	pelicanPlanRepo
	next     time.Time
	outcomes int
}

func (r *qualityTriggerPlans) ClaimPelican(ctx context.Context, p *ScheduledTestPlan, now, until, next time.Time) (bool, error) {
	r.next = next
	return r.pelicanPlanRepo.ClaimPelican(ctx, p, now, until, next)
}
func (r *qualityTriggerPlans) ApplyQualityOutcome(context.Context, *ScheduledTestPlan, time.Time, string) (string, error) {
	r.outcomes++
	return "inconclusive", nil
}

func TestQuality5xxRunPreservesFutureScheduleAndUsesNormalResults(t *testing.T) {
	future := time.Now().Add(time.Hour).Truncate(time.Microsecond)
	plan := pelicanPlan()
	plan.NextRunAt = &future
	plan.TriggerSource = quality5xxSource
	plan.PelicanConfig.QuestionKind = "candy"
	plan.PelicanConfig.Quality = &QualityPolicy{TriggerOnUpstream5xx: true, ExpectedAnswer: "21", Action: "disable_scheduling"}
	repo := &qualityTriggerPlans{}
	results := &pelicanResults{}
	runner := &ScheduledTestRunnerService{planRepo: repo, scheduledSvc: NewScheduledTestService(repo, results)}
	runner.runPelican = func(ctx context.Context, _ int64, _ string, cfg *PelicanTestConfig) (*ScheduledTestResult, error) {
		require.Equal(t, true, ctx.Value(qualityProbeContextKey{}))
		return &ScheduledTestResult{Status: "failed", ErrorMessage: "upstream_503", PelicanConfig: cfg}, nil
	}
	runner.runOnePlan(context.Background(), plan)
	require.Equal(t, future, repo.next)
	require.Equal(t, 1, repo.outcomes)
	require.Len(t, results.results, 2)
	for _, r := range results.results {
		require.Equal(t, quality5xxSource, r.PelicanConfig.TriggerSource)
		require.Equal(t, "inconclusive", r.QualityAction)
	}
	require.True(t, repo.finished)
}

func (r *qualityTriggerPlans) FinishTriggeredQuality(ctx context.Context, p *ScheduledTestPlan, until, finished, next time.Time) error {
	return r.FinishPelican(ctx, p.ID, until, finished)
}

func TestQuality5xxOnlyObservesActualHTTPFailures(t *testing.T) {
	r := miniredis.RunT(t)
	client := queuetest.NewClient(r.Addr())
	defer func() { _ = client.Close() }()
	limiter := &RateLimitService{qualityTrigger: &quality5xxTrigger{queue: qualityqueue.NewRedis(client)}}
	t.Cleanup(func() { _ = limiter.qualityTrigger.queue.Close() })
	ctx := context.Background()
	account := &Account{ID: 21, Type: AccountTypeOAuth}
	limiter.observeQualityResponse(ctx, account, nil, errors.New("network"))
	limiter.observeQualityResponse(ctx, account, &http.Response{StatusCode: 200}, nil)
	limiter.observeQualityResponse(ctx, account, &http.Response{StatusCode: 502}, errors.New("transport error"))
	require.Zero(t, client.ZCard(ctx, quality5xxPendingKey).Val())
	limiter.observeQualityResponse(ctx, account, &http.Response{StatusCode: 503}, nil)
	limiter.observeQualityResponse(ctx, account, &http.Response{StatusCode: 200}, nil)
	require.Equal(t, []string{"21"}, client.ZRange(ctx, quality5xxPendingKey, 0, -1).Val(), "successful retry must not erase initial 503")
}

func TestQuality5xxTriggeredPlanDoesNotProbeDuringTempUnschedulableWindow(t *testing.T) {
	account := &Account{ID: 42, Type: AccountTypeOAuth, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true}
	until := time.Now().Add(time.Minute)
	account.TempUnschedulableUntil = &until
	plan := pelicanPlan()
	plan.AccountID = account.ID
	plan.TriggerSource = quality5xxSource
	plan.PelicanConfig.QuestionKind = OpenAICodexStateProbeQuestionKind
	plan.PelicanConfig.Quality = &QualityPolicy{TriggerOnUpstream5xx: true, Action: "disable_scheduling"}
	repo := &qualityClaimFailureRepo{plan: plan}
	accountRepo := &stateProbeAccountRepo{account: account}
	limiter := &RateLimitService{accountRepo: accountRepo}
	runner := &ScheduledTestRunnerService{
		planRepo:       repo,
		accountTestSvc: &AccountTestService{accountRepo: accountRepo},
		rateLimitSvc:   limiter,
	}
	runner.runPelican = func(context.Context, int64, string, *PelicanTestConfig) (*ScheduledTestResult, error) {
		t.Fatal("quality probe must wait for the official temp-unschedulable window")
		return nil, nil
	}

	require.Error(t, runner.runQualityTriggeredAccount(context.Background(), account.ID, time.Now()))
	require.NotNil(t, account.TempUnschedulableUntil)
	require.True(t, account.TempUnschedulableUntil.After(time.Now()))
}

type qualityClaimFailureRepo struct {
	ScheduledTestPlanRepository
	plan   *ScheduledTestPlan
	claims atomic.Int32
}

func (r *qualityClaimFailureRepo) ListByAccountID(context.Context, int64) ([]*ScheduledTestPlan, error) {
	p := *r.plan
	return []*ScheduledTestPlan{&p}, nil
}
func (r *qualityClaimFailureRepo) GetByID(context.Context, int64) (*ScheduledTestPlan, error) {
	p := *r.plan
	return &p, nil
}
func (r *qualityClaimFailureRepo) ClaimPelican(context.Context, *ScheduledTestPlan, time.Time, time.Time, time.Time) (bool, error) {
	r.claims.Add(1)
	return false, errors.New("database unavailable")
}
func TestQuality5xxWorkerRetainsSignalAfterClaimFailure(t *testing.T) {
	r := miniredis.RunT(t)
	client := queuetest.NewClient(r.Addr())
	defer func() { _ = client.Close() }()
	plan := pelicanPlan()
	future := time.Now().Add(time.Hour)
	plan.NextRunAt = &future
	plan.PelicanConfig.QuestionKind = "candy"
	plan.PelicanConfig.Quality = &QualityPolicy{TriggerOnUpstream5xx: true, Action: "disable_scheduling", ExpectedAnswer: "21"}
	repo := &qualityClaimFailureRepo{plan: plan}
	runner := &ScheduledTestRunnerService{planRepo: repo, qualityTrigger: &quality5xxTrigger{queue: qualityqueue.NewRedis(client)}}
	t.Cleanup(func() { _ = runner.qualityTrigger.queue.Close() })
	runner.qualityTrigger.Observe(context.Background(), &Account{ID: 42, Type: AccountTypeOAuth}, 503)
	runner.startQualityTriggers()
	defer func() { runner.triggerCancel(); runner.triggerWG.Wait() }()
	require.Eventually(t, func() bool { return repo.claims.Load() > 0 }, 3*time.Second, 20*time.Millisecond)
	require.Equal(t, []string{"42"}, client.ZRange(context.Background(), quality5xxPendingKey, 0, -1).Val())
}

func TestQuality5xxQueueFencesNewerEpisode(t *testing.T) {
	r := miniredis.RunT(t)
	client := queuetest.NewClient(r.Addr())
	defer func() { _ = client.Close() }()
	trigger := &quality5xxTrigger{queue: qualityqueue.NewRedis(client)}
	t.Cleanup(func() { _ = trigger.queue.Close() })
	ctx := context.Background()
	observedAt := time.Now().UnixMilli()
	require.NoError(t, trigger.queue.Enqueue(ctx, 9, time.UnixMilli(observedAt)))
	first := client.ZScore(ctx, quality5xxPendingKey, "9").Val()
	// Reuse the exact clock value to prove same-millisecond events are distinct.
	require.NoError(t, trigger.queue.Enqueue(ctx, 9, time.UnixMilli(observedAt)))
	second := client.ZScore(ctx, quality5xxPendingKey, "9").Val()
	require.Greater(t, second, first)
	require.False(t, trigger.signalIsCurrent(9, time.UnixMilli(int64(first))))
	require.True(t, trigger.signalIsCurrent(9, time.UnixMilli(int64(second))))
	removed, err := client.Eval(ctx, `if tonumber(redis.call('ZSCORE',KEYS[1],ARGV[1])) == tonumber(ARGV[2]) then return redis.call('ZREM',KEYS[1],ARGV[1]) end return 0`, []string{quality5xxPendingKey}, "9", first).Int()
	require.NoError(t, err)
	require.Zero(t, removed, "an older completion cannot remove the newer signal")
	require.Equal(t, second, client.ZScore(ctx, quality5xxPendingKey, "9").Val())
}

func TestQuality5xxKeepsSignalWhileAnExistingLeaseCouldBeInterrupted(t *testing.T) {
	plan := pelicanPlan()
	until := time.Now().Add(time.Minute)
	plan.RunningUntil = &until
	plan.PelicanConfig.Quality = &QualityPolicy{TriggerOnUpstream5xx: true}
	runner := &ScheduledTestRunnerService{planRepo: &qualityClaimFailureRepo{plan: plan}}
	require.Error(t, runner.runQualityTriggeredAccount(context.Background(), plan.AccountID, time.Now()))
}

func TestQuality5xxAPIKeySignalsAndExclusions(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		probe        bool
		transportErr error
		want         bool
	}{
		{name: "upstream_500", status: 500, want: true},
		{name: "upstream_503", status: 503, want: true},
		{name: "upstream_599", status: 599, want: true},
		{name: "success", status: 200},
		{name: "request_error", status: 400},
		{name: "credential", status: 401},
		{name: "rate_limit", status: 429},
		{name: "invalid_status", status: 600},
		{name: "probe_recursion", status: 503, probe: true},
		{name: "local_capacity", status: 503, transportErr: ErrUpstreamKeyCapacity},
		{name: "local_policy", status: 503, transportErr: ErrUpstreamKeyPolicy},
		{name: "client_cancel", status: 503, transportErr: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limiter, mr := qualitySignalTestLimiter(t)
			ctx := t.Context()
			if tc.probe {
				ctx = context.WithValue(ctx, qualityProbeContextKey{}, true)
			}
			limiter.observeQualityResponse(ctx, &Account{ID: 43, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, &http.Response{StatusCode: tc.status}, tc.transportErr)
			require.Equal(t, tc.want, mr.Exists(quality5xxPendingKey))
		})
	}
}

type triggeredCandyAccounts struct{ candyReviewAccounts }

func (r *triggeredCandyAccounts) GetByID(_ context.Context, id int64) (*Account, error) {
	return &Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}, nil
}

type triggeredCleanupPlans struct {
	qualityTriggerPlans
	cleanup           int
	expired, released bool
}

func (r *triggeredCleanupPlans) ApplyQualityOutcome(ctx context.Context, p *ScheduledTestPlan, until time.Time, outcome string) (string, error) {
	if r.expired {
		return "stale_run", nil
	}
	return r.qualityTriggerPlans.ApplyQualityOutcome(ctx, p, until, outcome)
}

func (r *triggeredCleanupPlans) FinishAvailabilityCoverage(context.Context, *ScheduledTestPlan, time.Time) error {
	r.finished, r.released = true, true
	return nil
}

func (r *triggeredCleanupPlans) CompleteQualityOAuth401Round(context.Context, *ScheduledTestPlan, time.Time, *QualityOAuth401Round) (bool, error) {
	r.cleanup++
	return false, nil
}

func TestQuality5xxSupersededCandyOnlyRetainsEvidence(t *testing.T) {
	for _, tc := range []string{"new signal", "queue error", "expired action", "current"} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			server := miniredis.RunT(t)
			client := queuetest.NewClient(server.Addr())
			defer func() { _ = client.Close() }()
			trigger := &quality5xxTrigger{queue: qualityqueue.NewRedis(client)}
			t.Cleanup(func() { _ = trigger.queue.Close() })
			observed := time.Now().UTC().Truncate(time.Millisecond)
			plan := qualityAnswerRetryPlan()
			plan.TriggerSource, plan.TriggerObservedAt = quality5xxSource, &observed
			plan.PelicanConfig.Quality.TriggerOnUpstream5xx = true
			require.NoError(t, trigger.queue.Enqueue(ctx, plan.AccountID, observed))
			accounts := &triggeredCandyAccounts{}
			plans := &triggeredCleanupPlans{expired: tc == "expired action"}
			results := &pelicanResults{}
			runner := &ScheduledTestRunnerService{qualityTrigger: trigger, planRepo: plans, accountTestSvc: &AccountTestService{accountRepo: accounts}, scheduledSvc: NewScheduledTestService(plans, results)}
			runner.runPelican = func(ctx context.Context, _ int64, _ string, cfg *PelicanTestConfig) (*ScheduledTestResult, error) {
				switch tc {
				case "new signal":
					require.NoError(t, trigger.queue.Enqueue(ctx, plan.AccountID, observed))
				case "queue error":
					server.SetError("ERR unavailable")
				}
				return &ScheduledTestResult{Status: "success", ResponseText: "20", PelicanConfig: cfg, StartedAt: observed, FinishedAt: time.Now()}, nil
			}
			runner.runOnePlan(ctx, plan)
			require.True(t, plans.finished)
			require.Len(t, results.results, 1)
			sample := results.results[0]
			require.True(t, wrongCandyAnswer(sample))
			if tc == "current" {
				require.Equal(t, "inconclusive", sample.QualityAction)
				require.Equal(t, 1, plans.outcomes)
				require.Len(t, accounts.requests, 1)
				return
			}
			require.Equal(t, "stale_run", sample.QualityAction, "reviews=%d cleanup=%d", len(accounts.requests), plans.cleanup)
			require.Zero(t, plans.outcomes)
			require.Empty(t, accounts.requests)
			require.Zero(t, plans.cleanup)
			require.True(t, plans.released, "a rejected action must only release its lease")
			if tc == "new signal" {
				require.False(t, trigger.signalIsCurrent(plan.AccountID, observed))
			}
		})
	}
}
