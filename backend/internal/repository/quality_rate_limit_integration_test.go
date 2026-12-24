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
				now := time.Now().UTC().Truncate(time.Microsecond)
				until := now.Add(15 * time.Minute)
				_, err = integrationDB.ExecContext(ctx, "UPDATE scheduled_test_plans SET next_run_at=$2 WHERE id=$1", plan.ID, now)
				require.NoError(t, err)
				plan, err = plans.GetByID(ctx, plan.ID)
				require.NoError(t, err)
				claimed, err := plans.ClaimPelican(ctx, plan, now, until, now.Add(time.Hour))
				require.NoError(t, err)
				require.True(t, claimed)
				cfg := *plan.PelicanConfig
				cfg.ModelID, cfg.QualityHTTPStatus = plan.ModelID, 429
				samples := []*service.ScheduledTestResult{{Status: "failed", ErrorMessage: "API returned 429: route_rate_limit_exceeded", StartedAt: time.Now(), FinishedAt: time.Now(), PelicanConfig: &cfg}}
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
				metrics, err := readAccountPerformance(ctx, integrationDB, []int64{account.ID}, time.Now(), nil)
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
				require.NoError(t, plans.FinishPelican(ctx, plan.ID, until, time.Now()))
			}
		})
	}
}

func TestQuality429RoundConcurrentDelivery(t *testing.T) {
	f := newChannelOperationsFixture(t)
	plans := &scheduledTestPlanRepository{db: integrationDB}
	plan, err := plans.Create(t.Context(), &service.ScheduledTestPlan{AccountID: f.account, ModelID: "fixture-rate-model", CronExpression: "*/5 * * * *", Enabled: true, MaxResults: 20, PelicanConfig: &service.PelicanTestConfig{QuestionKind: "candy", Prompt: service.CandyPrompt, ParallelCount: 1, Quality: &service.QualityPolicy{Action: service.QualityActionObserveOnly}}})
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	until := now.Add(15 * time.Minute)
	_, err = integrationDB.Exec(`UPDATE scheduled_test_plans SET next_run_at=$2 WHERE id=$1`, plan.ID, now)
	require.NoError(t, err)
	plan, err = plans.GetByID(t.Context(), plan.ID)
	require.NoError(t, err)
	claimed, err := plans.ClaimPelican(t.Context(), plan, now, until, now.Add(time.Hour))
	require.NoError(t, err)
	require.True(t, claimed)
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

func TestQuality429ExecutionAndRetention(t *testing.T) {
	ctx := t.Context()
	plans := &scheduledTestPlanRepository{db: integrationDB}
	// TriggerQuality and rule versions are timestamped by PostgreSQL. Use
	// that clock for eligibility, sample order and the reporting window.
	databaseNow := func(t *testing.T) time.Time {
		t.Helper()
		var now time.Time
		require.NoError(t, integrationDB.QueryRowContext(t.Context(), "SELECT clock_timestamp()").Scan(&now))
		return now.UTC()
	}
	claim := func(t *testing.T, id int64, source string) (*service.ScheduledTestPlan, time.Time) {
		t.Helper()
		ctx := t.Context()
		if source == "manual" {
			require.NoError(t, plans.TriggerQuality(ctx, id))
		}
		current, err := plans.GetByID(ctx, id)
		require.NoError(t, err)
		if source == "upstream_5xx" {
			current.TriggerSource = source
		}
		now := databaseNow(t)
		until := now.Add(15 * time.Minute)
		claimed, err := plans.ClaimPelican(ctx, current, now, until, now)
		require.NoError(t, err)
		require.True(t, claimed)
		require.Equal(t, source == "manual", current.ManualQualityRun)
		return current, until
	}

	newPlan := func(t *testing.T, keep int) *service.ScheduledTestPlan {
		t.Helper()
		f := newChannelOperationsFixture(t)
		due := databaseNow(t).Add(-time.Minute)
		p, err := plans.Create(ctx, &service.ScheduledTestPlan{
			AccountID: f.account, ModelID: "a", CronExpression: "*/5 * * * *", Enabled: true, NextRunAt: &due, MaxResults: keep,
			PelicanConfig: &service.PelicanTestConfig{QuestionKind: "candy", Prompt: "What is 2 + 2?", ParallelCount: 1,
				Quality: &service.QualityPolicy{Action: service.QualityActionObserveOnly, ExpectedAnswer: "4", TriggerOnUpstream5xx: true}},
		})
		require.NoError(t, err)
		return p
	}
	save := func(t *testing.T, current *service.ScheduledTestPlan, until time.Time, want int) []*service.ScheduledTestResult {
		t.Helper()
		var samples []*service.ScheduledTestResult
		for range current.PelicanConfig.ParallelCount {
			cfg := *current.PelicanConfig
			cfg.ModelID, cfg.QualityHTTPStatus = current.ModelID, 429
			samples = append(samples, &service.ScheduledTestResult{Status: "failed", StartedAt: databaseNow(t), FinishedAt: databaseNow(t), PelicanConfig: &cfg})
		}
		got, err := plans.SaveQuality429Round(ctx, current, until, samples, "inconclusive")
		require.NoError(t, err)
		require.Equal(t, "observed", got)
		for _, sample := range samples {
			require.Equal(t, want, sample.PelicanConfig.Quality429Streak)
		}
		require.NoError(t, plans.FinishPelican(ctx, current.ID, until, databaseNow(t)))
		return samples
	}
	t.Run("manual vs save", func(t *testing.T) {
		p := newPlan(t, 10)
		// Manual rechecks must preserve both the denominator and earlier 429s.
		for range 2 {
			current, until := claim(t, p.ID, "")
			cfg := *current.PelicanConfig
			cfg.ModelID = current.ModelID
			_, err := (&scheduledTestResultRepository{db: integrationDB}).Create(ctx, &service.ScheduledTestResult{
				PlanID: current.ID, QualityRoundID: until.Format(time.RFC3339Nano), QualityAction: "observed",
				Status: "success", StartedAt: databaseNow(t), FinishedAt: databaseNow(t), PelicanConfig: &cfg,
				QualityJudgment: &service.QualityJudgment{Verdict: "correct"},
			})
			require.NoError(t, err)
			require.NoError(t, plans.FinishPelican(ctx, p.ID, until, databaseNow(t)))
		}
		for i := 1; i <= 3; i++ {
			current, until := claim(t, p.ID, "manual")
			require.True(t, current.UpdatedAt.After(p.UpdatedAt))
			save(t, current, until, i)
		}
		metrics, err := readAccountPerformance(ctx, integrationDB, []int64{p.AccountID}, databaseNow(t), nil)
		require.NoError(t, err)
		require.Equal(t, 5, metrics[p.AccountID].QualitySamples)
		require.NotNil(t, metrics[p.AccountID].DegradationPercent)
		require.Equal(t, 60.0, *metrics[p.AccountID].DegradationPercent)
		_, err = plans.Update(ctx, p)
		require.NoError(t, err)
		current, until := claim(t, p.ID, "manual")
		save(t, current, until, 1)
		metrics, err = readAccountPerformance(ctx, integrationDB, []int64{p.AccountID}, databaseNow(t), nil)
		require.NoError(t, err)
		require.Zero(t, metrics[p.AccountID].QualitySamples)
	})
	t.Run("execution changes", func(t *testing.T) {
		p := newPlan(t, 12)
		for _, step := range []struct {
			source, prompt, answer string
			judge                  bool
			count, want            int
		}{
			{"", "What is 2 + 2?", "4", false, 1, 1}, {"", "What is 2 + 2?", "4", false, 1, 2},
			// The API-key 5xx probe replaces even a one-sample candy rule with candy.
			{"upstream_5xx", service.CandyPrompt, "21", false, 1, 1}, {"upstream_5xx", service.CandyPrompt, "21", false, 1, 2},
			{"", service.CandyPrompt, "21", true, 1, 1}, {"upstream_5xx", service.CandyPrompt, "21", false, 1, 1},
			{"", "What is 3 * 7?", "21", false, 1, 1}, {"", "What is 3 * 7?", "twenty-one", false, 1, 1},
			{"", "What is 3 * 7?", "twenty-one", false, 2, 1}, {"", "What is 3 * 7?", "twenty-one", false, 2, 2},
		} {
			current, until := claim(t, p.ID, step.source)
			cfg := current.PelicanConfig
			cfg.Prompt, cfg.Quality.ExpectedAnswer, cfg.ParallelCount = step.prompt, step.answer, step.count
			if step.judge {
				cfg.Quality.Judge = &service.QualityJudgeConfig{Kind: "jev", Prompt: "Compare answers"}
			}
			save(t, current, until, step.want)
		}
		for _, kind := range []string{service.QualityRandomQuestionKind, "pelican"} {
			for i := 1; i <= 2; i++ {
				current, until := claim(t, p.ID, "")
				cfg := current.PelicanConfig
				cfg.QuestionKind, cfg.Prompt, cfg.Quality.ExpectedAnswer = kind, until.String(), until.String()
				if kind == "pelican" {
					cfg.PromptMode = service.PelicanPromptModeRandom
				}
				save(t, current, until, i)
			}
		}
	})
	t.Run("mixed writers", func(t *testing.T) {
		p := newPlan(t, 2)
		first, old := claim(t, p.ID, "")
		samples := save(t, first, old, 1)
		current, latest := claim(t, p.ID, "")
		save(t, current, latest, 2)
		results := NewScheduledTestResultRepository(integrationDB)
		require.NoError(t, results.PruneOldResults(ctx, p.ID, 1))
		action, err := plans.SaveQuality429Round(ctx, first, old, samples, "inconclusive")
		require.NoError(t, err)
		require.Equal(t, "stale_run", action)
		history, err := results.ListByPlanID(ctx, p.ID, 10)
		require.NoError(t, err)
		require.Len(t, history, 2, "late history remains visible when space permits")
		require.Equal(t, "stale_run", history[0].QualityAction)
		svc := service.NewScheduledTestService(plans, results)
		require.NoError(t, svc.SaveResult(ctx, p.ID, p.MaxResults, &service.ScheduledTestResult{
			Status: "success", StartedAt: databaseNow(t), FinishedAt: databaseNow(t), QualityAction: "observed", PelicanConfig: p.PelicanConfig}))
		history, err = results.ListByPlanID(ctx, p.ID, 10)
		require.NoError(t, err)
		require.Len(t, history, 2)
		require.Equal(t, latest.Format(time.RFC3339Nano), history[1].QualityRoundID, "redelivery must not evict a valid round")
	})
	t.Run("normal save after limit change", func(t *testing.T) {
		p := newPlan(t, 10)
		current, until := claim(t, p.ID, "")
		save(t, current, until, 1)
		current, _ = claim(t, p.ID, "")
		p.MaxResults = 1
		_, err := plans.Update(ctx, p)
		require.NoError(t, err)
		svc := service.NewScheduledTestService(plans, NewScheduledTestResultRepository(integrationDB))
		require.NoError(t, svc.SaveResult(ctx, p.ID, current.MaxResults, &service.ScheduledTestResult{
			Status: "failed", StartedAt: databaseNow(t), FinishedAt: databaseNow(t), QualityAction: "stale_run", PelicanConfig: current.PelicanConfig}))
		history, err := svc.ListResults(ctx, p.ID, 10)
		require.NoError(t, err)
		require.Len(t, history, 1)
		require.Equal(t, until.Format(time.RFC3339Nano), history[0].QualityRoundID)
	})
	t.Run("late ordinary write after expansion", func(t *testing.T) {
		p := newPlan(t, 1)
		stale, old := claim(t, p.ID, "")
		require.NoError(t, plans.FinishPelican(ctx, p.ID, old, databaseNow(t)))
		p.MaxResults = 2
		p.PelicanConfig.ModelIDs = []string{"a", "b"}
		_, err := plans.Update(ctx, p)
		require.NoError(t, err)
		current, until := claim(t, p.ID, "")
		results := NewScheduledTestResultRepository(integrationDB)
		svc := service.NewScheduledTestService(plans, results)
		for _, model := range current.PelicanConfig.ModelIDs {
			cfg := *current.PelicanConfig
			cfg.ModelID = model
			require.NoError(t, svc.SaveResult(ctx, p.ID, current.MaxResults, &service.ScheduledTestResult{
				Status: "success", StartedAt: databaseNow(t), FinishedAt: databaseNow(t), QualityAction: "observed", QualityRoundID: until.Format(time.RFC3339Nano), PelicanConfig: &cfg}))
		}
		require.NoError(t, svc.SaveResult(ctx, p.ID, stale.MaxResults, &service.ScheduledTestResult{
			Status: "failed", StartedAt: databaseNow(t), FinishedAt: databaseNow(t), QualityAction: "stale_run", QualityRoundID: old.Format(time.RFC3339Nano), PelicanConfig: stale.PelicanConfig}))
		history, err := results.ListByPlanID(ctx, p.ID, 10)
		require.NoError(t, err)
		require.Len(t, history, 2)
		require.ElementsMatch(t, []string{"a", "b"}, []string{history[0].PelicanConfig.ModelID, history[1].PelicanConfig.ModelID})
	})
	t.Run("pruned redelivery", func(t *testing.T) {
		p := newPlan(t, 1)
		first, old := claim(t, p.ID, "")
		samples := save(t, first, old, 1)
		for i := 2; i <= 4; i++ {
			current, until := claim(t, p.ID, "")
			save(t, current, until, min(i, 3))
			got, err := plans.SaveQuality429Round(ctx, first, old, samples, "inconclusive")
			require.NoError(t, err)
			require.Equal(t, "stale_run", got)
			history, err := (&scheduledTestResultRepository{db: integrationDB}).ListByPlanID(ctx, p.ID, 10)
			require.NoError(t, err)
			require.Len(t, history, 1)
			require.Equal(t, until.Format(time.RFC3339Nano), history[0].QualityRoundID)
			require.Equal(t, "observed", history[0].QualityAction)
		}
		metrics, err := readAccountPerformance(ctx, integrationDB, []int64{p.AccountID}, databaseNow(t), nil)
		require.NoError(t, err)
		require.Equal(t, 1, metrics[p.AccountID].QualitySamples)
	})
}

func TestQuality429And401ExpiryWhileWaitingForAccount(t *testing.T) {
	for _, test := range []string{"429", "401", "models", "model conflict"} {
		t.Run(test, func(t *testing.T) {
			ctx := t.Context()
			repo := &scheduledTestPlanRepository{db: integrationDB}
			multi := test == "models" || test == "model conflict"
			var f *qualityBPSFixture
			save := func() (string, error) {
				cfg := *f.plan.PelicanConfig
				cfg.ModelID, cfg.QualityHTTPStatus = f.plan.ModelID, 429
				samples := []*service.ScheduledTestResult{{Status: "failed", StartedAt: time.Now(), FinishedAt: time.Now(), PelicanConfig: &cfg}}
				if multi {
					peer := *f.plan.PelicanConfig
					peer.ModelID = "astra"
					samples = append(samples, &service.ScheduledTestResult{Status: "success", StartedAt: time.Now(), FinishedAt: time.Now(), PelicanConfig: &peer, QualityJudgment: &service.QualityJudgment{Verdict: "correct"}})
					f.plan.QualityModelOutcomes = map[string]string{"sol": "inconclusive", "astra": "passed"}
				}
				return repo.SaveQuality429Round(ctx, f.plan, f.until, samples, "inconclusive")
			}
			if test == "401" {
				f = oauth401Fixture(t, 1)
			} else {
				if multi {
					f, _, _ = newQualityIsolationFixture(t)
				} else {
					f = newQualityBPSFixture(t, `{}`, &service.QualityPolicy{Action: "disable_scheduling"})
				}
				for range 2 {
					_, err := save()
					require.NoError(t, err)
					oauth401Next(t, f)
				}
			}
			blocker, err := integrationDB.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = blocker.Rollback() }()
			var pid int
			require.NoError(t, blocker.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM accounts WHERE id=$1 FOR UPDATE`, f.account).Scan(&pid))
			require.NoError(t, integrationDB.QueryRowContext(ctx, `UPDATE scheduled_test_plans SET running_until=clock_timestamp()+interval '1 second' WHERE id=$1 RETURNING running_until`, f.plan.ID).Scan(&f.until))
			if test == "401" {
				_, err = integrationDB.ExecContext(ctx, `UPDATE quality_oauth_401_streaks SET claimed_until=$2 WHERE plan_id=$1`, f.plan.ID, f.until)
				require.NoError(t, err)
			}
			type reply struct {
				action  string
				deleted bool
				err     error
			}
			done := make(chan reply, 1)
			go func() {
				var got reply
				if test == "401" {
					got.deleted, got.err = repo.CompleteQualityOAuth401Round(ctx, f.plan, f.until, oauth401Evidence())
				} else {
					got.action, got.err = save()
				}
				done <- got
			}()
			waitForBlockedQualityLeaseExpiry(t, pid, f.until)
			if test == "model conflict" {
				_, err = blocker.ExecContext(ctx, `UPDATE accounts SET status='error' WHERE id=$1`, f.account)
				require.NoError(t, err)
				require.NoError(t, blocker.Commit())
			} else {
				require.NoError(t, blocker.Rollback())
			}
			got := <-done
			require.NoError(t, got.err)
			if test == "401" {
				require.False(t, got.deleted)
				require.Zero(t, oauth401Failures(t, f))
				return
			}
			require.Equal(t, "stale_run", got.action)
			require.Equal(t, 1, f.count(`SELECT count(*) FROM accounts WHERE id=$1 AND schedulable`))
			if multi {
				history, err := NewScheduledTestResultRepository(integrationDB).ListByPlanID(ctx, f.plan.ID, 2)
				require.NoError(t, err)
				require.Len(t, history, 2)
				for _, sample := range history {
					require.Equal(t, "stale_run", sample.QualityAction)
					require.Zero(t, sample.PelicanConfig.Quality429Streak)
					require.Empty(t, sample.PelicanConfig.QualityModelActions)
					require.Equal(t, map[string]string{"sol": "inconclusive", "astra": "passed"}, sample.PelicanConfig.QualityModelOutcomes)
				}
			}
			var streak, scored int
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT (p.quality_429_state->'models'->>p.model_id)::int,
 (SELECT count(*) FROM scheduled_test_results WHERE plan_id=p.id AND pelican_config->>'quality_429_streak'='3') FROM scheduled_test_plans p WHERE p.id=$1`, f.plan.ID).Scan(&streak, &scored))
			require.Equal(t, 2, streak)
			require.Zero(t, scored)
		})
	}
}

func waitForBlockedQualityLeaseExpiry(t *testing.T, pid int, until time.Time) {
	t.Helper()
	ctx := t.Context()
	require.Eventually(t, func() bool {
		var waiting bool
		err := integrationDB.QueryRowContext(ctx, `SELECT clock_timestamp()<$2 AND EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid)))`, pid, until).Scan(&waiting)
		return err == nil && waiting
	}, 2*time.Second, 10*time.Millisecond, "writer must wait before its lease expires")
	require.Eventually(t, func() bool {
		var expired bool
		return integrationDB.QueryRowContext(ctx, `SELECT clock_timestamp()>=$1`, until).Scan(&expired) == nil && expired
	}, 3*time.Second, 20*time.Millisecond)
}
