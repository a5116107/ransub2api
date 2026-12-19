//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestQuality429RoundAccountingAndActions(t *testing.T) {
	for _, action := range []string{service.QualityActionObserveOnly, "disable_scheduling"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			reviewRepo, policy := degradationPolicyFixture(t)
			account := degradationAccountFixture(t, 20, nil, nil, time.Minute)
			plans := &scheduledTestPlanRepository{db: integrationDB}
			plan, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: account.ID, ModelID: "gpt-6-luna", CronExpression: "*/5 * * * *", Enabled: true, MaxResults: 100,
				PelicanConfig: &service.PelicanTestConfig{QuestionKind: "candy", Prompt: service.CandyPrompt, Quality: &service.QualityPolicy{Action: action}, ParallelCount: 1}})
			require.NoError(t, err)
			for i := 1; i <= 5; i++ {
				plan, until := claimQuality429Plan(t, plan.ID)
				cfg := *plan.PelicanConfig
				cfg.ModelID, cfg.QualityHTTPStatus = plan.ModelID, 429
				samples := []*service.ScheduledTestResult{{Status: "failed", ErrorMessage: "API returned 429: route_rate_limit_exceeded", StartedAt: testDatabaseNow(t), FinishedAt: testDatabaseNow(t), PelicanConfig: &cfg}}
				got, err := plans.SaveQuality429Round(ctx, plan, until, samples, "inconclusive")
				require.NoError(t, err)
				if action == "disable_scheduling" && i == 3 {
					require.Equal(t, "scheduling_disabled", got)
				}
				history, historyErr := (&scheduledTestResultRepository{db: integrationDB}).ListQualityHistory(ctx, 0, 100)
				require.NoError(t, historyErr)
				current := history[0]
				require.Equal(t, plan.ID, current.PlanID)
				require.Equal(t, min(3, i), current.Quality429Streak)
				require.True(t, current.RoundComplete, "custom complete-round evidence must survive upstream integration")
				require.Equal(t, "API returned 429: route_rate_limit_exceeded", current.ErrorMessage)
				// Redelivery through a fresh repository instance cannot write another sample/action.
				duplicate, err := (&scheduledTestPlanRepository{db: integrationDB}).SaveQuality429Round(ctx, plan, until, samples, "inconclusive")
				require.NoError(t, err)
				require.Equal(t, "stale_run", duplicate)
				var raw, scored int
				require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE pelican_config->>'quality_429_streak'='3') FROM scheduled_test_results WHERE plan_id=$1 AND quality_judgment IS NULL AND error_message='API returned 429: route_rate_limit_exceeded'`, plan.ID).Scan(&raw, &scored))
				require.Equal(t, i, raw)
				want := 0
				if i >= 3 {
					want = i
				}
				require.Equal(t, want, scored)
				metrics, err := readAccountPerformance(ctx, integrationDB, []int64{account.ID}, testDatabaseNow(t), nil)
				require.NoError(t, err)
				require.EqualValues(t, want, metrics[account.ID].QualitySamples)
				if i >= 3 {
					require.Equal(t, 100.0, *metrics[account.ID].DegradationPercent)
				}
				var schedulable bool
				require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT schedulable FROM accounts WHERE id=$1", account.ID).Scan(&schedulable))
				require.Equal(t, action == service.QualityActionObserveOnly || i < 3, schedulable)
				if i == 3 || i == 5 {
					review := service.OAuthDegradationCandyReview{PlanID: plan.ID, ModelID: plan.ModelID, LeaseUntil: until, PlanUpdatedAt: plan.UpdatedAt, StartedAt: samples[0].StartedAt}
					revision, err := reviewRepo.ReviewOAuthDegradationCandy(ctx, account.ID, review)
					require.NoError(t, err)
					if action == service.QualityActionObserveOnly {
						require.Empty(t, revision)
					} else {
						require.Equal(t, policy.Revision, revision)
					}
					var events int
					require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT count(*) FROM account_auto_config_events WHERE account_id=$1 AND kind='degradation_applied'`, account.ID).Scan(&events))
					require.Zero(t, events, "permission for independent retests is not confirmation")
					if i == 5 && revision != "" {
						review.Revision, review.Incorrect = revision, 2
						for range 2 {
							_, err = reviewRepo.ReviewOAuthDegradationCandy(ctx, account.ID, review)
							require.NoError(t, err)
						}
						require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT count(*) FROM account_auto_config_events WHERE account_id=$1 AND kind='degradation_applied'`, account.ID).Scan(&events))
						require.Equal(t, 1, events, "authorized action after two independent wrong answers")
					}
				}
				require.NoError(t, plans.FinishPelican(ctx, plan.ID, until, testDatabaseNow(t)))
			}
		})
	}
}

func newQuality429Plan(t *testing.T) *service.ScheduledTestPlan {
	t.Helper()
	f := newChannelOperationsFixture(t)
	plans := &scheduledTestPlanRepository{db: integrationDB}
	plan, err := plans.Create(t.Context(), &service.ScheduledTestPlan{AccountID: f.account, ModelID: "fixture-rate-model", CronExpression: "*/5 * * * *", Enabled: true, MaxResults: 20, PelicanConfig: &service.PelicanTestConfig{QuestionKind: "candy", Prompt: service.CandyPrompt, ParallelCount: 1, Quality: &service.QualityPolicy{Action: service.QualityActionObserveOnly}}})
	require.NoError(t, err)
	return plan
}

func claimQuality429Plan(t *testing.T, planID int64) (*service.ScheduledTestPlan, time.Time) {
	t.Helper()
	plans := &scheduledTestPlanRepository{db: integrationDB}
	now := testDatabaseNow(t)
	until := now.Add(15 * time.Minute)
	_, err := integrationDB.ExecContext(t.Context(), `UPDATE scheduled_test_plans SET next_run_at=$2 WHERE id=$1`, planID, now)
	require.NoError(t, err)
	plan, err := plans.GetByID(t.Context(), planID)
	require.NoError(t, err)
	claimed, err := plans.ClaimPelican(t.Context(), plan, now, until, now.Add(time.Hour))
	require.NoError(t, err)
	require.True(t, claimed)
	return plan, until
}

func TestQuality429RoundResetsOnRuleChangeAndMissedRound(t *testing.T) {
	ctx := t.Context()
	plans := &scheduledTestPlanRepository{db: integrationDB}
	id := newQuality429Plan(t).ID
	run := func(want int) {
		t.Helper()
		plan, until := claimQuality429Plan(t, id)
		if want > 0 {
			cfg := *plan.PelicanConfig
			cfg.ModelID, cfg.QualityHTTPStatus = plan.ModelID, 429
			sample := &service.ScheduledTestResult{Status: "failed", StartedAt: testDatabaseNow(t), FinishedAt: testDatabaseNow(t), PelicanConfig: &cfg}
			_, err := plans.SaveQuality429Round(ctx, plan, until, []*service.ScheduledTestResult{sample}, "inconclusive")
			require.NoError(t, err)
			require.Equal(t, want, cfg.Quality429Streak)
		}
		require.NoError(t, plans.FinishPelican(ctx, id, until, testDatabaseNow(t)))
	}
	run(1)
	run(2)
	// Keep the state to exercise the revision check independently of Update.
	_, err := integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET pelican_config=jsonb_set(pelican_config,'{quality,trigger_on_upstream_5xx}','true') WHERE id=$1`, id)
	require.NoError(t, err)
	run(1)
	run(2)
	run(0) // A claim without 429 evidence breaks the sequence.
	run(1)
	var backfilled int
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT count(*) FROM scheduled_test_results WHERE plan_id=$1 AND pelican_config->>'quality_429_streak'='3'`, id).Scan(&backfilled))
	require.Zero(t, backfilled)
}

func TestQuality429RoundConcurrentDelivery(t *testing.T) {
	plan, until := claimQuality429Plan(t, newQuality429Plan(t).ID)
	now := testDatabaseNow(t)
	type answer struct {
		action string
		err    error
	}
	start := make(chan struct{})
	done := make(chan answer, 2)
	for range 2 {
		copyPlan := *plan
		cfg := *plan.PelicanConfig
		copyPlan.PelicanConfig = &cfg
		go func(p *service.ScheduledTestPlan) {
			<-start
			savedCfg := *p.PelicanConfig
			savedCfg.ModelID = p.ModelID
			savedCfg.QualityHTTPStatus = 429
			sample := &service.ScheduledTestResult{Status: "failed", ErrorMessage: "API returned 429: fixture", StartedAt: now, FinishedAt: now.Add(time.Millisecond), PelicanConfig: &savedCfg}
			action, saveErr := (&scheduledTestPlanRepository{db: integrationDB}).SaveQuality429Round(t.Context(), p, until, []*service.ScheduledTestResult{sample}, "inconclusive")
			done <- answer{action, saveErr}
		}(&copyPlan)
	}
	close(start)
	stale := 0
	for range 2 {
		got := <-done
		require.NoError(t, got.err)
		if got.action == "stale_run" {
			stale++
		}
	}
	require.Equal(t, 1, stale, "only one independent writer owns the same completed round")
	var samples int
	require.NoError(t, integrationDB.QueryRow(`SELECT count(*) FROM scheduled_test_results WHERE plan_id=$1`, plan.ID).Scan(&samples))
	require.Equal(t, 1, samples)
	var streak int
	require.NoError(t, integrationDB.QueryRow(`SELECT (quality_429_state->'models'->>'fixture-rate-model')::int FROM scheduled_test_plans WHERE id=$1`, plan.ID).Scan(&streak))
	require.Equal(t, 1, streak, "concurrent redelivery must not fabricate a second rate-limit round")
}
