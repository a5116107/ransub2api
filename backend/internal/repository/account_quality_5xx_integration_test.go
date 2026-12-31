//go:build integration

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/stretchr/testify/require"
)

const exactQualityPoolExtra = `{"upstream_pool_id":9007199254740993,"upstream_pool_concurrency":5,"upstream_pool_quote":{"input":0.01234567890123456789},"explicit_null":null}`

func assertQualityExtraContains(t *testing.T, accountID int64, payload string) {
	t.Helper()
	var intact bool
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT extra @> $2::jsonb FROM accounts WHERE id=$1`, accountID, payload).Scan(&intact))
	require.True(t, intact, "quality actions must preserve exact unrelated data and restored snapshots")
}

func TestQuality5xxImmediateDuringRunningProbe(t *testing.T) {
	ctx := context.Background()
	cfg := service.DefaultOAuthAutoConfig()
	cfg.UpgradeEnabled = true
	cfg.Revision = "immediate-test"
	cfg.MaxConcurrency = 30
	raw, _ := json.Marshal(cfg)
	var prior string
	err := integrationDB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=$1`, service.SettingKeyOAuthAutoConfig).Scan(&prior)
	require.True(t, err == nil || err == sql.ErrNoRows)
	had := err == nil
	t.Cleanup(func() {
		if had {
			_, _ = integrationDB.ExecContext(ctx, `UPDATE settings SET value=$2 WHERE key=$1`, service.SettingKeyOAuthAutoConfig, prior)
		} else {
			_, _ = integrationDB.ExecContext(ctx, `DELETE FROM settings WHERE key=$1`, service.SettingKeyOAuthAutoConfig)
		}
	})
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES($1,$2) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, service.SettingKeyOAuthAutoConfig, string(raw))
	require.NoError(t, err)
	f := newQualityBPSFixture(t, exactQualityPoolExtra, &service.QualityPolicy{Action: service.QualityActionRemoveModel, TriggerOnUpstream5xx: true, RemoveModels: []string{"gpt-6-astra"}, RecoveryConcurrency: 4, AutoRestore: true})
	f.exec(`UPDATE accounts SET concurrency=17 WHERE id=$1`)
	repo := &accountRepository{sql: integrationDB}
	// f already owns a running probe lease; protection must not wait for it.
	require.NoError(t, repo.ApplyQuality5xx(ctx, f.account))
	var concurrency int
	var schedulable bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT concurrency,schedulable FROM accounts WHERE id=$1`, f.account).Scan(&concurrency, &schedulable))
	require.Equal(t, 4, concurrency)
	require.True(t, schedulable)
	extra := f.extra()
	assertQualityExtraContains(t, f.account, exactQualityPoolExtra)
	require.NotContains(t, extra, "model_rate_limits", "5xx lowers concurrency but is not model degradation evidence")
	require.Equal(t, "stale_run", f.apply("passed"), "probe started before 5xx cannot restore")
	require.NoError(t, f.plans.FinishPelican(ctx, f.plan.ID, f.until, time.Now()))
	f.claim()
	require.Positive(t, f.plan.Quality5xxEpisode)
	firstEpisode := f.plan.Quality5xxEpisode
	require.NoError(t, repo.ApplyQuality5xx(ctx, f.account))
	require.Equal(t, "stale_run", f.apply("passed"), "second 5xx must invalidate running recovery probe")
	require.NoError(t, f.plans.FinishPelican(ctx, f.plan.ID, f.until, time.Now()))
	f.claim()
	require.Greater(t, f.plan.Quality5xxEpisode, firstEpisode)
	require.Equal(t, "model_cooldown_refreshed", f.apply("failed"))
	assertQualityExtraContains(t, f.account, exactQualityPoolExtra)
	require.Equal(t, "recovery_started", f.apply("passed"))
	assertQualityExtraContains(t, f.account, exactQualityPoolExtra)
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT concurrency FROM accounts WHERE id=$1`, f.account).Scan(&concurrency))
	require.Equal(t, 4, concurrency, "probe only unlocks native ramp")
	extra = f.extra()
	require.NotContains(t, extra, "model_rate_limits")
	ramp := assertions.Type[map[string]any](t, extra[service.AutoConfigConcurrencyExtraKey])
	require.EqualValues(t, 17, ramp["recovery_target"])
}

func TestQualityModelResultsRemainIndependentInTransaction(t *testing.T) {
	f := newQualityBPSFixture(t, `{"unrelated":"kept"}`, &service.QualityPolicy{Action: service.QualityActionRemoveModel, RemoveModels: []string{"gpt-6-astra", "gpt-6.1-sol"}, AutoRestore: true, RecoveryConcurrency: 4})
	f.exec(`UPDATE accounts SET concurrency=20 WHERE id=$1`)
	f.plan.QualityModelOutcomes = map[string]string{"gpt-6-astra": "failed", "gpt-6.1-sol": "passed"}
	require.Equal(t, "models_cooled", f.apply("failed"))
	limits := assertions.Type[map[string]any](t, f.extra()["model_rate_limits"])
	require.Contains(t, limits, "gpt-6-astra")
	require.NotContains(t, limits, "gpt-6.1-sol")
	f.plan.QualityModelOutcomes = map[string]string{"gpt-6-astra": "failed", "gpt-6.1-sol": "failed"}
	f.apply("failed")
	require.Len(t, assertions.Type[map[string]any](t, f.extra()["model_rate_limits"]), 2)
	f.plan.QualityModelOutcomes = map[string]string{"gpt-6-astra": "passed", "gpt-6.1-sol": "failed"}
	f.apply("failed")
	limits = assertions.Type[map[string]any](t, f.extra()["model_rate_limits"])
	require.NotContains(t, limits, "gpt-6-astra")
	require.Contains(t, limits, "gpt-6.1-sol")
	f.plan.QualityModelOutcomes = map[string]string{"gpt-6-astra": "passed", "gpt-6.1-sol": "passed"}
	require.Equal(t, "restored", f.apply("passed"))
	require.NotContains(t, f.extra(), "model_rate_limits")
}

func TestQualityModelOutcomePreservesExactPoolBinding(t *testing.T) {
	f := newQualityBPSFixture(t, exactQualityPoolExtra, &service.QualityPolicy{Action: service.QualityActionRemoveModel, RemoveModels: []string{"gpt-6-astra"}, AutoRestore: true})
	assertQualityExtraContains(t, f.account, exactQualityPoolExtra)
	require.Equal(t, "models_cooled", f.apply("failed"))
	require.Contains(t, f.extra(), "model_rate_limits")
	assertQualityExtraContains(t, f.account, exactQualityPoolExtra)
	require.Equal(t, "restored", f.apply("passed"))
	require.NotContains(t, f.extra(), "model_rate_limits")
	assertQualityExtraContains(t, f.account, exactQualityPoolExtra)

	// No existing restriction means a healthy verdict is not an account edit.
	var before, after time.Time
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT updated_at FROM accounts WHERE id=$1`, f.account).Scan(&before))
	outbox := f.count(`SELECT count(*) FROM scheduler_outbox WHERE account_id=$1`)
	require.Equal(t, "passed", f.apply("passed"))
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT updated_at FROM accounts WHERE id=$1`, f.account).Scan(&after))
	require.Equal(t, before, after)
	require.Equal(t, outbox, f.count(`SELECT count(*) FROM scheduler_outbox WHERE account_id=$1`))
}

func TestQualityModelOutcomeRestoresExactNativeSnapshot(t *testing.T) {
	const native = `{"model_rate_limits":{"gpt-6-astra":{"rate_limit_reset_at":"2099-01-01T00:00:00Z","native_id":9007199254740993},"peer":{"value":0.01234567890123456789}}}`
	f := newQualityBPSFixture(t, native, &service.QualityPolicy{Action: service.QualityActionRemoveModel, RemoveModels: []string{"gpt-6-astra"}, AutoRestore: true})
	require.Equal(t, "models_cooled", f.apply("failed"))
	assertQualityExtraContains(t, f.account, `{"model_rate_limits":{"peer":{"value":0.01234567890123456789}}}`)
	require.Equal(t, "restored", f.apply("passed"))
	assertQualityExtraContains(t, f.account, native)
}

func TestQualitySkippedRoundHistoryCountsOnlyTestedModels(t *testing.T) {
	for _, tc := range []struct {
		name     string
		statuses []string
		status   string
		passed   int
		total    int
		skipped  int
		complete bool
	}{
		{"supported_peer", []string{"success", "skipped"}, "success", 1, 1, 1, true},
		{"all_skipped", []string{"skipped", "skipped"}, "skipped", 0, 0, 2, true},
		{"partial_skipped", []string{"skipped"}, "failed", 0, 1, 1, false},
		{"failed_peer", []string{"failed", "skipped"}, "failed", 0, 1, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newQualityBPSFixture(t, `{}`, &service.QualityPolicy{Action: service.QualityActionRemoveModel, RemoveModels: []string{"gpt-6-astra"}, AutoRestore: true})
			results := NewScheduledTestResultRepository(integrationDB)
			svc := service.NewScheduledTestService(f.plans, results)
			cfg := *f.plan.PelicanConfig
			cfg.ModelIDs = []string{"gpt-6-astra", "gpt-6.1-sol"}
			cfg.ParallelCount = 1
			now := time.Now()
			for i, status := range tc.statuses {
				sample := cfg
				sample.ModelID = cfg.ModelIDs[i]
				result := &service.ScheduledTestResult{PlanID: f.plan.ID, QualityRoundID: "supported-model-round", Status: status, QualityAction: "skipped", PelicanConfig: &sample, StartedAt: now, FinishedAt: now}
				switch status {
				case "success":
					result.QualityAction = "passed"
					result.QualityJudgment = &service.QualityJudgment{Verdict: "correct"}
				case "failed":
					result.QualityAction = "failure_counted:1/2"
					result.QualityJudgment = &service.QualityJudgment{Verdict: "incorrect"}
					result.ErrorMessage = "answer_mismatch"
				}
				_, err := results.Create(context.Background(), result)
				require.NoError(t, err)
			}
			page, err := svc.ListQualityHistory(context.Background(), 0)
			require.NoError(t, err)
			require.NotEmpty(t, page.Items)
			require.Equal(t, f.plan.ID, page.Items[0].PlanID)
			require.Equal(t, tc.passed, page.Items[0].PassedCount)
			require.Equal(t, tc.total, page.Items[0].TotalCount)
			require.Equal(t, tc.skipped, page.Items[0].SkippedCount)
			require.Equal(t, tc.status, page.Items[0].Status)
			require.Equal(t, tc.complete, page.Items[0].RoundComplete)
			require.NotNil(t, page.Items[0].ExpectedCount)
			require.Equal(t, 2, *page.Items[0].ExpectedCount)
			require.Len(t, page.Items[0].ResultIDs, len(tc.statuses))
		})
	}
}

func TestQualityLegacyModelOwnershipDoesNotBlockCurrentRound(t *testing.T) {
	for _, peerVerdict := range []string{"passed", "skipped", "failed"} {
		t.Run(peerVerdict, func(t *testing.T) {
			f := newQualityBPSFixture(t, `{"unrelated":"kept"}`, &service.QualityPolicy{Action: service.QualityActionRemoveModel, RemoveModels: []string{"gpt-6-astra", "gpt-5.6-sol", "gpt-6.1-sol"}, AutoRestore: true})
			f.exec(`UPDATE accounts SET type='apikey',concurrency=15 WHERE id=$1`)
			require.Equal(t, "stale_run", f.apply("failed"), "the old credential-type observation must not mutate the new route")
			require.NoError(t, f.plans.FinishPelican(context.Background(), f.plan.ID, f.until, time.Now()))
			f.claim()
			require.Equal(t, "models_cooled", f.apply("failed"))
			var raw []byte
			require.NoError(t, integrationDB.QueryRow(`SELECT state FROM account_quality_states WHERE plan_id=$1`, f.plan.ID).Scan(&raw))
			var state qualityState
			require.NoError(t, json.Unmarshal(raw, &state))
			for model := range state.ModelApplied {
				state.ModelApplied[model] = json.RawMessage(`{"reason":"quality_rule:old","rate_limit_reset_at":"2026-01-01T00:00:00Z"}`)
			}
			raw, err := json.Marshal(state)
			require.NoError(t, err)
			_, err = integrationDB.Exec(`UPDATE account_quality_states SET state=$2::jsonb WHERE plan_id=$1`, f.plan.ID, string(raw))
			require.NoError(t, err)
			f.exec(`UPDATE accounts SET extra=extra-'model_rate_limits' WHERE id=$1`)
			f.plan.QualityModelOutcomes = map[string]string{"gpt-6-astra": "passed", "gpt-5.6-sol": "skipped", "gpt-6.1-sol": peerVerdict}
			outcome := "passed"
			if peerVerdict == "failed" {
				outcome = "failed"
			}
			action := f.apply(outcome)
			require.NotContains(t, action, "conflict")
			extra := f.extra()
			require.Equal(t, "kept", extra["unrelated"])
			if peerVerdict == "failed" {
				limits := assertions.Type[map[string]any](t, extra["model_rate_limits"])
				require.Len(t, limits, 1)
				require.Contains(t, limits, "gpt-6.1-sol")
			} else {
				require.Equal(t, "restored", action)
				require.NotContains(t, extra, "model_rate_limits")
				var n int
				require.NoError(t, integrationDB.QueryRow(`SELECT count(*) FROM account_quality_states WHERE plan_id=$1`, f.plan.ID).Scan(&n))
				require.Zero(t, n)
			}
		})
	}
}
