//go:build integration

package repository

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/stretchr/testify/require"
)

func TestQualityMeasurementValidityReadsDatabaseTimeAndRule(t *testing.T) {
	ctx := t.Context()
	var account int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status) VALUES('validity-fixture','openai','apikey','active') RETURNING id`).Scan(&account))
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM accounts WHERE id=$1`, account)
	})
	plans, results := NewScheduledTestPlanRepository(integrationDB), NewScheduledTestResultRepository(integrationDB)
	svc := service.NewScheduledTestService(plans, results)
	for _, scenario := range []string{"within", "expired", "paused", "edited", "unknown-answer"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := &service.PelicanTestConfig{QuestionKind: "candy", ModelID: "fixture-model", Prompt: "42", ReasoningEffort: "high", ParallelCount: 1,
				Quality: &service.QualityPolicy{Action: service.QualityActionObserveOnly, ExpectedAnswer: "42", EvidenceValidForSeconds: 60}}
			plan, err := svc.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: cfg.ModelID, Enabled: true, CronExpression: "*/5 * * * *", MaxResults: 20, PelicanConfig: cfg})
			require.NoError(t, err)
			t.Cleanup(func() {
				_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM scheduled_test_plans WHERE id=$1`, plan.ID)
			})
			now := time.Now().UTC()
			observed := now.Add(-10 * time.Second)
			if scenario == "expired" {
				observed = now.Add(-61 * time.Second)
			}
			started, completed := observed.Add(-time.Second), observed.Add(time.Second)
			deadline := observed.Add(time.Minute)
			cfg = plan.PelicanConfig
			cfg.AvailabilityResult = &service.AvailabilityProbeResult{Version: 1, Status: "pass", StartedAt: started, FinishedAt: observed}
			policyJSON, err := json.Marshal([]any{1, cfg.Quality, cfg.ModelIDs, cfg.ParallelCount})
			require.NoError(t, err)
			zero, one := 0.0, 1.0
			measurement := &service.QualityMeasurement{Version: 1, MeasurementHash: strings.Repeat("a", 64), PolicyHash: fmt.Sprintf("%x", sha256.Sum256(policyJSON)), RuleVersion: plan.UpdatedAt,
				RequestedModel: cfg.ModelID, QuestionKind: cfg.QuestionKind, ObservedAt: observed, CompletedAt: completed, ValidForSeconds: 60, ValidUntil: &deadline,
				Dimensions: map[string]service.QualityDimensionMeasurement{
					"answer_correctness": {Status: "fail", Reason: "graded_incorrect", Score: &zero, SampleCount: 1},
					"grading":            {Status: "pass", Reason: "grading_completed", Score: &one, SampleCount: 1},
				}}
			want, reason := "within_window", "within_window"
			switch scenario {
			case "expired":
				want, reason = "expired", "expired"
			case "paused":
				_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, plan.ID)
				want, reason = "unknown", "rule_paused"
			case "edited":
				_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET updated_at=updated_at+interval '1 microsecond' WHERE id=$1`, plan.ID)
				want, reason = "unknown", "rule_changed"
			case "unknown-answer":
				measurement.Dimensions["answer_correctness"] = service.QualityDimensionMeasurement{Status: "unknown", Reason: "grading_inconclusive"}
				measurement.ValidUntil = nil
				want, reason = "unknown", "answer_not_observed"
			}
			require.NoError(t, err)
			cfg.QualityMeasurement = measurement
			created, err := results.Create(ctx, &service.ScheduledTestResult{PlanID: plan.ID, Status: "failed", ErrorMessage: "answer_mismatch", StartedAt: started, FinishedAt: completed, PelicanConfig: cfg})
			require.NoError(t, err)
			read, err := NewScheduledTestResultRepository(integrationDB).GetResult(ctx, plan.ID, created.ID)
			require.NoError(t, err)
			require.Equal(t, want, read.QualityMeasurementValidity.Status, "reason=%s observed=%s completed=%s sql-start=%s sql-finish=%s", read.QualityMeasurementValidity.Reason, observed.Format(time.RFC3339Nano), completed.Format(time.RFC3339Nano), read.StartedAt.Format(time.RFC3339Nano), read.FinishedAt.Format(time.RFC3339Nano))
			require.Equal(t, reason, read.QualityMeasurementValidity.Reason, "observed=%s completed=%s sql-start=%s sql-finish=%s", observed.Format(time.RFC3339Nano), completed.Format(time.RFC3339Nano), read.StartedAt.Format(time.RFC3339Nano), read.FinishedAt.Format(time.RFC3339Nano))
			require.WithinDuration(t, time.Now(), read.QualityMeasurementValidity.EvaluatedAt, 3*time.Second)
			require.Equal(t, measurement, read.PelicanConfig.QualityMeasurement, "read-only assessment preserves frozen JSON")
			require.Equal(t, "failed", read.Status, "an unexpired wrong answer stays wrong")
			var raw []byte
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT pelican_config FROM scheduled_test_results WHERE id=$1`, created.ID).Scan(&raw))
			require.NotContains(t, string(raw), "quality_measurement_validity", "read assessments are never persisted as evidence")
		})
	}
}

func TestQualityMeasurementPersistenceAndLegacyHistory(t *testing.T) {
	ctx := t.Context()
	var account int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status)
 VALUES('measurement-fixture','openai','apikey','active') RETURNING id`).Scan(&account))
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM accounts WHERE id=$1`, account)
	})
	plans := NewScheduledTestPlanRepository(integrationDB)
	results := NewScheduledTestResultRepository(integrationDB)
	svc := service.NewScheduledTestService(plans, results)
	config := &service.PelicanTestConfig{Prompt: "fixture", ReasoningEffort: "high", ParallelCount: 1,
		QualityMeasurement: &service.QualityMeasurement{Version: 999, MeasurementHash: "forged"}}
	plan, err := svc.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "public-model",
		CronExpression: "*/5 * * * *", MaxResults: 20, PelicanConfig: config})
	require.NoError(t, err)
	require.Nil(t, plan.PelicanConfig.QualityMeasurement, "management inputs cannot configure measured results")
	storedPlan, err := plans.GetByID(ctx, plan.ID)
	require.NoError(t, err)
	require.Nil(t, storedPlan.PelicanConfig.QualityMeasurement)
	now := time.Now().UTC().Truncate(time.Microsecond)
	zero, one := 0.0, 1.0
	measurement := &service.QualityMeasurement{Version: 1, MeasurementHash: strings.Repeat("a", 64), PolicyHash: strings.Repeat("b", 64),
		RuleVersion: now.Add(-time.Hour), RequestedModel: "public-model", QuestionKind: "candy",
		ObservedAt: now, CompletedAt: now.Add(time.Second),
		Scope: &service.AvailabilityRequestScope{Version: 4, Model: "wire-model", Protocol: "responses", ServiceTier: "priority", ReasoningEffort: "high", Capability: "text"},
		Dimensions: map[string]service.QualityDimensionMeasurement{
			"answer_correctness": {Status: "fail", Reason: "graded_incorrect", Score: &zero, SampleCount: 1},
			"transport":          {Status: "pass", Reason: "completed_response", Score: &one, SampleCount: 1},
			"grading":            {Status: "pass", Reason: "grading_completed", Score: &one, SampleCount: 1},
			"model_identity":     {Status: "unknown", Reason: "independent_baseline_not_observed"},
		}}
	cfg := *plan.PelicanConfig
	cfg.Quality = &service.QualityPolicy{Action: service.QualityActionObserveOnly, ExpectedAnswer: "42"}
	cfg.ModelID, cfg.QualityMeasurement = "public-model", measurement
	result, err := results.Create(ctx, &service.ScheduledTestResult{PlanID: plan.ID, Status: "failed", ResponseText: "41",
		ErrorMessage: "answer_mismatch", StartedAt: now.Add(-time.Second), FinishedAt: measurement.CompletedAt,
		PelicanConfig: &cfg, QualityJudgment: &service.QualityJudgment{Verdict: "incorrect"}})
	require.NoError(t, err)
	// Reconstruct the repository to exercise persisted JSON, not the original pointers.
	restarted := NewScheduledTestResultRepository(integrationDB)
	detail, err := restarted.GetResult(ctx, plan.ID, result.ID)
	require.NoError(t, err)
	require.Equal(t, measurement, detail.PelicanConfig.QualityMeasurement)
	require.Equal(t, "incorrect", detail.QualityJudgment.Verdict)
	require.Equal(t, "failed", detail.Status)
	require.Nil(t, detail.PelicanConfig.QualityMeasurement.ValidUntil)
	summaries, err := restarted.ListByPlanID(ctx, plan.ID, 20, false)
	require.NoError(t, err)
	require.Len(t, summaries, 1)
	require.Empty(t, summaries[0].ResponseText)
	require.Equal(t, measurement, summaries[0].PelicanConfig.QualityMeasurement)
	operations, err := restarted.ListQualityHistory(ctx, 0, 100)
	require.NoError(t, err)
	var operationFound bool
	for _, operation := range operations {
		if operation.ID == result.ID {
			operationFound = true
			require.Equal(t, measurement, operation.PelicanConfig.QualityMeasurement)
		}
	}
	require.True(t, operationFound)
	cfg.QualityMeasurement = nil
	legacy, err := results.Create(ctx, &service.ScheduledTestResult{PlanID: plan.ID, Status: "success", ResponseText: "42",
		StartedAt: now, FinishedAt: now, PelicanConfig: &cfg, QualityJudgment: &service.QualityJudgment{Verdict: "correct"}})
	require.NoError(t, err)
	old, err := restarted.GetResult(ctx, plan.ID, legacy.ID)
	require.NoError(t, err)
	require.Nil(t, old.PelicanConfig.QualityMeasurement, "old history is never backfilled from current config")
	require.Equal(t, "correct", old.QualityJudgment.Verdict)
}

func TestQualityMeasurementRoundCurrentness(t *testing.T) {
	for _, scenario := range []string{"complete", "wrong-answer", "partial", "missing-model", "duplicate-model", "conflicting-config", "running", "expired-lease", "pending-comparison", "late-old-result", "legacy", "future-marker", "legacy-finish", "untracked-finish", "untracked-running", "untracked-result", "finished-before-samples", "paused", "edited", "pruned", "quota-skip", "lost-claim"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			var account int64
			require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status) VALUES('round-fixture','openai','apikey','active') RETURNING id`).Scan(&account))
			t.Cleanup(func() {
				_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM accounts WHERE id=$1`, account)
			})
			plans, results := NewScheduledTestPlanRepository(integrationDB), NewScheduledTestResultRepository(integrationDB)
			cfg := &service.PelicanTestConfig{QuestionKind: "candy", ModelID: "model-a", Prompt: "42", ReasoningEffort: "high", ParallelCount: 1,
				Quality: &service.QualityPolicy{Action: service.QualityActionObserveOnly, ExpectedAnswer: "42", EvidenceValidForSeconds: 60}}
			if scenario == "partial" || scenario == "conflicting-config" || scenario == "pruned" {
				cfg.ParallelCount = 2
			}
			if scenario == "missing-model" || scenario == "duplicate-model" {
				cfg.ModelIDs = []string{"model-a", "model-b"}
			}
			plan, err := service.NewScheduledTestService(plans, results).CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: cfg.ModelID, Enabled: true, CronExpression: "*/5 * * * *", MaxResults: 20, PelicanConfig: cfg})
			require.NoError(t, err)
			now := time.Now().UTC().Truncate(time.Microsecond)
			until := now.Add(15 * time.Minute)
			exec := func(query string, args ...any) {
				t.Helper()
				_, err := integrationDB.ExecContext(ctx, query, args...)
				require.NoError(t, err)
			}
			claim := func(at, lease time.Time) {
				t.Helper()
				due := at.Add(-time.Second)
				exec(`UPDATE scheduled_test_plans SET running_until=NULL,next_run_at=$2 WHERE id=$1`, plan.ID, due)
				plan.NextRunAt = &due
				ok, err := plans.ClaimPelican(ctx, plan, at, lease, at.Add(30*time.Minute))
				require.NoError(t, err)
				require.True(t, ok)
			}
			claim(now.Add(-20*time.Second), until)
			save := func(round time.Time, verdict, action string) *service.ScheduledTestResult {
				t.Helper()
				config := *plan.PelicanConfig
				observed := now.Add(-5 * time.Second)
				started, completed := observed.Add(-time.Second), observed.Add(time.Second)
				deadline := observed.Add(time.Minute)
				config.AvailabilityResult = &service.AvailabilityProbeResult{Version: 1, Status: "pass", StartedAt: started, FinishedAt: observed}
				raw, err := json.Marshal([]any{1, config.Quality, config.ModelIDs, config.ParallelCount})
				require.NoError(t, err)
				score, status, reason := 1.0, "pass", "graded_correct"
				if verdict == "incorrect" {
					score, status, reason = 0, "fail", "graded_incorrect"
				}
				one := 1.0
				config.QualityMeasurement = &service.QualityMeasurement{Version: 1, MeasurementHash: strings.Repeat("a", 64), PolicyHash: fmt.Sprintf("%x", sha256.Sum256(raw)), RuleVersion: plan.UpdatedAt,
					RequestedModel: config.ModelID, QuestionKind: config.QuestionKind, ObservedAt: observed, CompletedAt: completed, ValidForSeconds: 60, ValidUntil: &deadline,
					Dimensions: map[string]service.QualityDimensionMeasurement{"answer_correctness": {Status: status, Reason: reason, Score: &score, SampleCount: 1}, "grading": {Status: "pass", Reason: "grading_completed", Score: &one, SampleCount: 1}}}
				result := &service.ScheduledTestResult{PlanID: plan.ID, Status: "success", StartedAt: started, FinishedAt: completed, PelicanConfig: &config, QualityRoundID: round.Format(time.RFC3339Nano), QualityAction: action, QualityJudgment: &service.QualityJudgment{Verdict: verdict}}
				if verdict == "incorrect" {
					result.Status, result.ErrorMessage = "failed", "answer_mismatch"
				}
				created, err := results.Create(ctx, result)
				require.NoError(t, err)
				return created
			}
			verdict := "correct"
			if scenario == "wrong-answer" {
				verdict = "incorrect"
			}
			action := "no_change"
			if scenario == "pending-comparison" {
				action = "comparison_pending"
			}
			created := save(until, verdict, action)
			want, reason, count, expected := "latest_complete", "latest_complete", int64(1), int64(1)
			if scenario != "running" && scenario != "expired-lease" && scenario != "legacy-finish" {
				require.NoError(t, plans.FinishPelican(ctx, plan.ID, until, now.Add(-time.Second)))
			}
			switch scenario {
			case "partial", "missing-model":
				want, reason, expected = "incomplete", "round_incomplete", 2
			case "duplicate-model":
				save(until, "correct", "no_change")
				want, reason, count, expected = "incomplete", "round_incomplete", 2, 2
			case "conflicting-config":
				plan.PelicanConfig.ParallelCount = 1
				save(until, "correct", "no_change")
				want, reason, count, expected = "incomplete", "round_incomplete", 2, 0
			case "running":
				want, reason = "running", "round_running"
			case "expired-lease":
				// Preserve the same registered identity, but make its lease expire.
				exec(`UPDATE scheduled_test_plans SET running_until=$2,pelican_config=jsonb_set(pelican_config,'{_quality_latest_round,lease_until}',to_jsonb($2::timestamptz)) WHERE id=$1`, plan.ID, now.Add(-time.Second))
				exec(`UPDATE scheduled_test_results SET quality_round_id=$2 WHERE id=$1`, created.ID, now.Add(-time.Second).Format(time.RFC3339Nano))
				want, reason = "incomplete", "lease_expired"
			case "pending-comparison":
				want, reason = "incomplete", "comparison_pending"
			case "late-old-result":
				newer := until.Add(time.Second)
				claim(now.Add(-10*time.Second), newer)
				newResult := save(newer, "incorrect", "inconclusive")
				require.NoError(t, plans.FinishTriggeredQuality(ctx, plan, newer, now.Add(-time.Second), now.Add(time.Minute)))
				created = save(until, "correct", "no_change")
				require.Greater(t, created.ID, newResult.ID, "old result arrives after the new failure")
				fresh, err := results.GetResult(ctx, plan.ID, newResult.ID)
				require.NoError(t, err)
				require.Equal(t, "latest_complete", fresh.QualityMeasurementValidity.Round.Status)
				require.Equal(t, "within_window", fresh.QualityMeasurementValidity.Status)
				require.Equal(t, "incorrect", fresh.QualityJudgment.Verdict)
				want, reason, count, expected = "superseded", "different_claim", 2, 1
			case "legacy":
				exec(`UPDATE scheduled_test_plans SET pelican_config=pelican_config-'_quality_latest_round' WHERE id=$1`, plan.ID)
				want, reason = "unknown", "round_not_tracked"
			case "future-marker":
				exec(`UPDATE scheduled_test_plans SET pelican_config=jsonb_set(pelican_config,'{_quality_latest_round,version}','99') WHERE id=$1`, plan.ID)
				want, reason = "unknown", "round_not_tracked"
			case "legacy-finish", "untracked-finish":
				exec(`UPDATE scheduled_test_plans SET running_until=NULL,last_run_at=$2 WHERE id=$1`, plan.ID, now)
				want, reason = "incomplete", "round_not_finished"
				if scenario == "untracked-finish" {
					want, reason = "unknown", "untracked_run"
				}
			case "paused":
				exec(`UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, plan.ID)
				want, reason = "unknown", "rule_paused"
			case "untracked-running", "untracked-result":
				exec(`UPDATE scheduled_test_plans SET running_until=$2 WHERE id=$1`, plan.ID, until.Add(time.Second))
				if scenario == "untracked-result" {
					created = save(until.Add(time.Second), "correct", "no_change")
				}
				want, reason = "unknown", "untracked_run"
			case "finished-before-samples":
				exec(`UPDATE scheduled_test_plans SET last_run_at=$2,pelican_config=jsonb_set(pelican_config,'{_quality_latest_round,completed_at}',to_jsonb($2::timestamptz)) WHERE id=$1`, plan.ID, now.Add(-10*time.Second))
				want, reason = "unknown", "untracked_run"
			case "edited":
				exec(`UPDATE scheduled_test_plans SET updated_at=updated_at+interval '1 microsecond' WHERE id=$1`, plan.ID)
				want, reason = "unknown", "rule_changed"
			case "pruned":
				save(until, "correct", "no_change")
				require.NoError(t, results.PruneOldResults(ctx, plan.ID, 1))
				latest, listErr := results.ListByPlanID(ctx, plan.ID, 1)
				require.NoError(t, listErr)
				created = latest[0]
				want, reason, expected = "incomplete", "round_incomplete", 2
			case "quota-skip":
				newer := until.Add(time.Second)
				claim(now.Add(-10*time.Second), newer)
				require.NoError(t, assertions.Type[service.QualityQuotaSkipRepository](t, plans).FinishQuotaSkippedPelican(ctx, plan, newer, now.Add(-time.Second)))
				want, reason = "superseded", "different_claim"
			case "lost-claim":
				plan.NextRunAt = &now
				ok, claimErr := plans.ClaimPelican(ctx, plan, now, until.Add(time.Second), now.Add(time.Hour))
				require.NoError(t, claimErr)
				require.False(t, ok)
			}
			read, err := NewScheduledTestResultRepository(integrationDB).GetResult(ctx, plan.ID, created.ID)
			require.NoError(t, err)
			require.NotNil(t, read.QualityMeasurementValidity.Round)
			round := read.QualityMeasurementValidity.Round
			require.Equal(t, want, round.Status)
			require.Equal(t, reason, round.Reason)
			require.Equal(t, count, round.SampleCount)
			if expected == 0 {
				require.Nil(t, round.ExpectedSampleCount)
			} else {
				require.Equal(t, &expected, round.ExpectedSampleCount)
			}
			require.Equal(t, created.PelicanConfig.QualityMeasurement, read.PelicanConfig.QualityMeasurement, "read assessment must not rewrite frozen evidence")
			storedPlan, err := plans.GetByID(ctx, plan.ID)
			require.NoError(t, err)
			raw, err := json.Marshal(storedPlan)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "_quality_latest_round", "claim marker is repository-private, not rule input/output")
			var saved []byte
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT pelican_config FROM scheduled_test_results WHERE id=$1`, created.ID).Scan(&saved))
			require.NotContains(t, string(saved), "quality_measurement_validity")
			require.NotContains(t, string(saved), "_quality_latest_round")
		})
	}
}

func TestQualityMeasurementConcurrentClaims(t *testing.T) {
	ctx := t.Context()
	var account int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status) VALUES('claim-fixture','openai','apikey','active') RETURNING id`).Scan(&account))
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM accounts WHERE id=$1`, account)
	})
	plans := NewScheduledTestPlanRepository(integrationDB)
	now := time.Now().UTC().Truncate(time.Microsecond)
	due := now.Add(-time.Minute)
	plan, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "fixture", Enabled: true, NextRunAt: &due, CronExpression: "*/5 * * * *", MaxResults: 20,
		PelicanConfig: &service.PelicanTestConfig{ParallelCount: 1, Quality: &service.QualityPolicy{Action: service.QualityActionObserveOnly}}})
	require.NoError(t, err)
	type claimResult struct {
		until time.Time
		ok    bool
		err   error
	}
	start, outcomes := make(chan struct{}), make(chan claimResult, 2)
	for index := range 2 {
		go func() {
			local := *plan
			until := now.Add(15*time.Minute + time.Duration(index)*time.Microsecond)
			<-start
			ok, err := plans.ClaimPelican(ctx, &local, now, until, now.Add(time.Hour))
			outcomes <- claimResult{until, ok, err}
		}()
	}
	close(start)
	var winner, loser time.Time
	winners := 0
	for range 2 {
		result := <-outcomes
		require.NoError(t, result.err)
		if result.ok {
			winner = result.until
			winners++
		} else {
			loser = result.until
		}
	}
	require.Equal(t, 1, winners)
	// A stale completion must not finish or replace the winning claim marker.
	require.NoError(t, plans.FinishPelican(ctx, plan.ID, loser, now))
	var lease time.Time
	var completed bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT (pelican_config->'_quality_latest_round'->>'lease_until')::timestamptz,
 pelican_config->'_quality_latest_round' ? 'completed_at' FROM scheduled_test_plans WHERE id=$1`, plan.ID).Scan(&lease, &completed))
	require.Equal(t, winner, lease)
	require.False(t, completed)
	require.NoError(t, plans.FinishPelican(ctx, plan.ID, winner, now))
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT (pelican_config->'_quality_latest_round'->>'completed_at')::timestamptz=last_run_at
 FROM scheduled_test_plans WHERE id=$1`, plan.ID).Scan(&completed))
	require.True(t, completed)
}

func TestPelicanSchedulePersistenceLeaseAndRetention(t *testing.T) {
	ctx := context.Background()
	var account int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO accounts (name,platform,type,status) VALUES ('pelican-integration','openai','apikey','active') RETURNING id`).Scan(&account))
	defer func() { _, _ = integrationDB.ExecContext(ctx, `DELETE FROM accounts WHERE id=$1`, account) }()
	plans := NewScheduledTestPlanRepository(integrationDB)
	results := NewScheduledTestResultRepository(integrationDB)
	svc := service.NewScheduledTestService(plans, results)
	config := &service.PelicanTestConfig{RuleName: "Saved test rule", Prompt: "<pelican>", ReasoningEffort: "medium", ParallelCount: 2}
	plan, err := svc.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "gpt-6-astra", CronExpression: "*/30 * * * *", Enabled: true, MaxResults: 2, PelicanConfig: config})
	require.NoError(t, err)
	require.Equal(t, config, plan.PelicanConfig)
	second, err := svc.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "gpt-6-astra", CronExpression: "*/30 * * * *", Enabled: true, PelicanConfig: config})
	require.NoError(t, err, "multiple cron plans per account are supported")
	legacy, err := svc.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: account, CronExpression: "*/30 * * * *", Enabled: true})
	require.NoError(t, err)
	require.Nil(t, legacy.PelicanConfig)
	now := time.Now().Truncate(time.Microsecond)
	_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET next_run_at=$2 WHERE id=$1`, plan.ID, now.Add(-time.Minute))
	require.NoError(t, err)
	stalePlan := *plan
	plan, err = plans.GetByID(ctx, plan.ID)
	require.NoError(t, err)
	until := now.Add(15 * time.Minute)
	claimed, err := plans.ClaimPelican(ctx, &stalePlan, now, until, now.Add(30*time.Minute))
	require.NoError(t, err)
	require.False(t, claimed, "a changed due time invalidates the stale plan snapshot")
	claimed, err = plans.ClaimPelican(ctx, plan, now, until, now.Add(30*time.Minute))
	require.NoError(t, err)
	require.True(t, claimed)
	_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET next_run_at=$2 WHERE id=$1`, second.ID, now.Add(-time.Minute))
	require.NoError(t, err)
	second, err = plans.GetByID(ctx, second.ID)
	require.NoError(t, err)
	claimed, err = plans.ClaimPelican(ctx, second, now, until, now.Add(30*time.Minute))
	require.NoError(t, err)
	require.False(t, claimed, "another plan for the same account must wait for the active lease")

	claimed, err = plans.ClaimPelican(ctx, plan, now, until, now.Add(30*time.Minute))
	require.NoError(t, err)
	require.False(t, claimed)
	plan.Enabled = false
	_, err = svc.UpdatePlan(ctx, plan)
	require.NoError(t, err)
	require.NoError(t, plans.FinishPelican(ctx, plan.ID, until, now))
	stored, err := plans.GetByID(ctx, plan.ID)
	require.NoError(t, err)
	require.False(t, stored.Enabled)
	require.Nil(t, stored.RunningUntil)
	for i := 0; i < 3; i++ {
		require.NoError(t, svc.SaveResult(ctx, plan.ID, 2, &service.ScheduledTestResult{Status: "success", ResponseText: "<html></html>", StartedAt: now, FinishedAt: now, PelicanConfig: config}))
	}
	saved, err := results.ListByPlanID(ctx, plan.ID, 50)
	require.NoError(t, err)
	require.Len(t, saved, 2)
	require.Equal(t, config, saved[0].PelicanConfig)
	summaries, err := results.ListByPlanID(ctx, plan.ID, 50, false)
	require.NoError(t, err)
	require.Len(t, summaries, 2)
	require.Empty(t, summaries[0].ResponseText)
	detail, err := results.GetResult(ctx, plan.ID, summaries[0].ID)
	require.NoError(t, err)
	require.Equal(t, "<html></html>", detail.ResponseText)
	_, err = results.GetResult(ctx, legacy.ID, summaries[0].ID)
	require.Error(t, err)
	_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_results SET created_at=$2 WHERE plan_id=$1`, plan.ID, now.Add(-8*24*time.Hour))
	require.NoError(t, err)
	_, err = results.Create(ctx, &service.ScheduledTestResult{PlanID: legacy.ID, Status: "success", StartedAt: now, FinishedAt: now})
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_results SET created_at=$2 WHERE plan_id=$1`, legacy.ID, now.Add(-8*24*time.Hour))
	require.NoError(t, err)
	require.NoError(t, results.PruneExpiredPelican(ctx, now.Add(-7*24*time.Hour)))
	saved, err = results.ListByPlanID(ctx, plan.ID, 50)
	require.NoError(t, err)
	require.Empty(t, saved)
	saved, err = results.ListByPlanID(ctx, legacy.ID, 50)
	require.NoError(t, err)
	require.Len(t, saved, 1, "do not expire connectivity history")
}

func TestScheduledAccountLeaseIncludesConnectivity(t *testing.T) {
	for _, holderKind := range []string{"connectivity", "candy", "cache"} {
		for _, candidateKind := range []string{"connectivity", "candy", "cache"} {
			t.Run(holderKind+"/"+candidateKind, func(t *testing.T) {
				ctx := t.Context()
				var accountID int64
				require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status) VALUES('account-lease-fixture','openai','apikey','active') RETURNING id`).Scan(&accountID))
				t.Cleanup(func() {
					_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM accounts WHERE id=$1`, accountID)
				})
				plans := NewScheduledTestPlanRepository(integrationDB)
				now := time.Now().UTC().Truncate(time.Microsecond)
				until, next, due := now.Add(time.Minute), now.Add(time.Hour), now.Add(-time.Minute)
				create := func(account int64, kind string) *service.ScheduledTestPlan {
					t.Helper()
					var cfg *service.PelicanTestConfig
					switch kind {
					case "candy":
						cfg = &service.PelicanTestConfig{QuestionKind: "candy", ModelID: "fixture-model", Prompt: "42", ParallelCount: 1}
					case "cache":
						cfg = &service.PelicanTestConfig{QuestionKind: service.UpstreamCacheQuestionKind, ModelID: "fixture-model", ParallelCount: 1,
							CacheProbe: &service.UpstreamCacheProbeInput{Model: "fixture-model", IntervalsMS: []int{0}, PrefixBlocks: 16, TimeoutSeconds: 10}}
					}
					plan, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: account, ModelID: "fixture-model", CronExpression: "* * * * *", Enabled: true, MaxResults: 10, NextRunAt: &due, PelicanConfig: cfg})
					require.NoError(t, err)
					return plan
				}
				holder, candidate := create(accountID, holderKind), create(accountID, candidateKind)
				claimed, err := plans.ClaimPelican(ctx, holder, now, until, next)
				require.NoError(t, err)
				require.True(t, claimed)
				peer := NewScheduledTestPlanRepository(integrationDB)
				claimed, err = peer.ClaimPelican(ctx, candidate, now, until, next)
				require.NoError(t, err)
				require.False(t, claimed, "every active same-account plan lease must block another claim, including NULL configuration")
				_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET enabled=false WHERE id=$1`, holder.ID)
				require.NoError(t, err)
				claimed, err = peer.ClaimPelican(ctx, candidate, now, until, next)
				require.NoError(t, err)
				require.False(t, claimed, "pausing a running plan does not release its in-flight account lease")
				var otherAccount int64
				require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status) VALUES('independent-lease-fixture','openai','apikey','active') RETURNING id`).Scan(&otherAccount))
				t.Cleanup(func() {
					_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM accounts WHERE id=$1`, otherAccount)
				})
				independent := create(otherAccount, candidateKind)
				claimed, err = peer.ClaimPelican(ctx, independent, now, until, next)
				require.NoError(t, err)
				require.True(t, claimed, "unrelated accounts keep their independent parallelism")
				require.NoError(t, peer.FinishPelican(ctx, independent.ID, until, now))
				require.NoError(t, plans.FinishPelican(ctx, holder.ID, until, now))
				claimed, err = peer.ClaimPelican(ctx, candidate, now, until, next)
				require.NoError(t, err)
				require.True(t, claimed, "explicit release restores the original due candidate")
				require.NoError(t, peer.FinishPelican(ctx, candidate.ID, until, now))
			})
		}
	}
}

func TestPelicanHistoryReturnsEveryRetainedOutputAcrossAccounts(t *testing.T) {
	ctx := context.Background()
	plans := NewScheduledTestPlanRepository(integrationDB)
	results := NewScheduledTestResultRepository(integrationDB)
	svc := service.NewScheduledTestService(plans, results)
	var accountIDs []int64
	defer func() {
		for _, id := range accountIDs {
			_, _ = integrationDB.ExecContext(ctx, `DELETE FROM accounts WHERE id=$1`, id)
		}
	}()
	var ids []int64
	now := time.Now()
	for i := 0; i < 2; i++ {
		var accountID int64
		require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO accounts (name,platform,type,status) VALUES ('pelican-history','openai','apikey','active') RETURNING id`).Scan(&accountID))
		accountIDs = append(accountIDs, accountID)
		plan, err := svc.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: accountID, ModelID: "gpt-6-astra", CronExpression: "*/3 * * * *", Enabled: false, MaxResults: 6, PelicanConfig: &service.PelicanTestConfig{Prompt: "draw", ReasoningEffort: "medium", ParallelCount: 1}})
		require.NoError(t, err)
		count := 6
		if i == 1 {
			count = 1
		}
		for j := 0; j < count; j++ {
			status := "success"
			if j == 5 {
				status = "failed"
			}
			result, err := results.Create(ctx, &service.ScheduledTestResult{PlanID: plan.ID, Status: status, ResponseText: "<html>saved</html>", StartedAt: now, FinishedAt: now, PelicanConfig: plan.PelicanConfig})
			require.NoError(t, err)
			ids = append(ids, result.ID)
		}
		// Ordinary connection records must not leak into Pelican history.
		legacy, err := svc.CreatePlan(ctx, &service.ScheduledTestPlan{AccountID: accountID, CronExpression: "*/3 * * * *"})
		require.NoError(t, err)
		_, err = results.Create(ctx, &service.ScheduledTestResult{PlanID: legacy.ID, Status: "success", StartedAt: now, FinishedAt: now})
		require.NoError(t, err)
	}
	collect := func(accountID int64) []*service.PelicanHistoryResult {
		var found []*service.PelicanHistoryResult
		cursor := int64(0)
		for {
			page, err := svc.ListPelicanHistory(ctx, cursor, 2, accountID)
			require.NoError(t, err)
			found = append(found, page.Items...)
			if page.NextCursor == 0 {
				break
			}
			if cursor > 0 {
				require.Less(t, page.NextCursor, cursor)
			}
			cursor = page.NextCursor
		}
		return found
	}
	// The IQ test's records window pages one account with the same cursor.
	for i, want := range [][]int64{ids[:6], ids[6:]} {
		scoped := collect(accountIDs[i])
		scopedIDs := make([]int64, 0, len(scoped))
		for _, result := range scoped {
			require.Equal(t, accountIDs[i], result.AccountID)
			scopedIDs = append(scopedIDs, result.ID)
		}
		require.ElementsMatch(t, want, scopedIDs)
	}
	found := collect(0)
	require.Len(t, found, 7)
	actual := make([]int64, 0)
	failed := 0
	for _, result := range found {
		actual = append(actual, result.ID)
		require.Empty(t, result.ResponseText)
		require.Equal(t, "pelican-history", result.AccountName)
		if result.Status == "failed" {
			failed++
		}
	}
	require.ElementsMatch(t, ids, actual)
	require.Equal(t, 1, failed)
}

func TestScheduledConnectivityLeaseExpiryAndLateCompletion(t *testing.T) {
	ctx := t.Context()
	var accountID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status) VALUES('expired-connectivity-lease','openai','apikey','active') RETURNING id`).Scan(&accountID))
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM accounts WHERE id=$1`, accountID)
	})
	now := time.Now().UTC().Truncate(time.Microsecond)
	due, oldUntil, until, next := now.Add(-time.Minute), now.Add(-time.Microsecond), now.Add(time.Minute), now.Add(time.Hour)
	plans := NewScheduledTestPlanRepository(integrationDB)
	plan, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: accountID, ModelID: "fixture-model", CronExpression: "* * * * *", Enabled: true, MaxResults: 10, NextRunAt: &due})
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET running_until=$2 WHERE id=$1`, plan.ID, oldUntil)
	require.NoError(t, err)
	claimed, err := plans.ClaimPelican(ctx, plan, now, until, next)
	require.NoError(t, err)
	require.True(t, claimed, "an expired connectivity lease is recoverable")
	peer := NewScheduledTestPlanRepository(integrationDB)
	old := *plan
	old.NextRunAt = &next
	require.NoError(t, peer.FinishConnectivity(ctx, &old, oldUntil, &now, due))
	stored, err := peer.GetByID(ctx, plan.ID)
	require.NoError(t, err)
	require.NotNil(t, stored.RunningUntil)
	require.Equal(t, until, *stored.RunningUntil, "an old finisher cannot release the successor")
	require.Equal(t, next, *stored.NextRunAt)
	require.Nil(t, stored.LastRunAt)
	require.NoError(t, peer.FinishConnectivity(ctx, &old, until, &now, next))
	stored, err = peer.GetByID(ctx, plan.ID)
	require.NoError(t, err)
	require.Nil(t, stored.RunningUntil)
	require.Equal(t, now, *stored.LastRunAt)
}

func TestScheduledMixedAccountLeaseConcurrentClaims(t *testing.T) {
	for _, first := range []string{"connectivity", "candy", "cache"} {
		t.Run(first, func(t *testing.T) {
			ctx := t.Context()
			var accountID int64
			require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status) VALUES('competing-account-lease','openai','apikey','active') RETURNING id`).Scan(&accountID))
			t.Cleanup(func() {
				_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM accounts WHERE id=$1`, accountID)
			})
			plans := NewScheduledTestPlanRepository(integrationDB)
			now := time.Now().UTC().Truncate(time.Microsecond)
			until, next, due := now.Add(time.Minute), now.Add(time.Hour), now.Add(-time.Minute)
			var config *service.PelicanTestConfig
			if first == "candy" {
				config = &service.PelicanTestConfig{QuestionKind: "candy", ModelID: "fixture-model", Prompt: "42", ParallelCount: 1}
			}
			if first == "cache" {
				config = &service.PelicanTestConfig{QuestionKind: service.UpstreamCacheQuestionKind, ModelID: "fixture-model", ParallelCount: 1, CacheProbe: &service.UpstreamCacheProbeInput{Model: "fixture-model", IntervalsMS: []int{0}, PrefixBlocks: 16, TimeoutSeconds: 10}}
			}
			a, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: accountID, ModelID: "fixture-model", CronExpression: "* * * * *", Enabled: true, MaxResults: 10, NextRunAt: &due, PelicanConfig: config})
			require.NoError(t, err)
			b, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: accountID, ModelID: "fixture-model", CronExpression: "* * * * *", Enabled: true, MaxResults: 10, NextRunAt: &due})
			require.NoError(t, err)
			type outcome struct {
				claimed bool
				err     error
			}
			start, outcomes := make(chan struct{}), make(chan outcome, 2)
			for _, plan := range []*service.ScheduledTestPlan{a, b} {
				go func(p *service.ScheduledTestPlan) {
					<-start
					ok, err := NewScheduledTestPlanRepository(integrationDB).ClaimPelican(ctx, p, now, until, next)
					outcomes <- outcome{ok, err}
				}(plan)
			}
			close(start)
			winners := 0
			for range 2 {
				result := <-outcomes
				require.NoError(t, result.err)
				if result.claimed {
					winners++
				}
			}
			require.Equal(t, 1, winners, "simultaneous claims for any same-account plan must elect only one holder")
			for _, plan := range []*service.ScheduledTestPlan{a, b} {
				require.NoError(t, plans.FinishPelican(ctx, plan.ID, until, now))
			}
		})
	}
}

func TestScheduledClaimUsesDatabaseLeaseClock(t *testing.T) {
	for _, kind := range []string{"connectivity", "candy", "cache"} {
		for _, scenario := range []string{"expired-target", "fast-clock-active-peer", "fast-clock-active-self", "slow-clock-expired-self", "slow-clock-expired-peer"} {
			t.Run(kind+"/"+scenario, func(t *testing.T) {
				ctx := t.Context()
				var accountID int64
				require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status) VALUES('claim-clock-fixture','openai','apikey','active') RETURNING id`).Scan(&accountID))
				t.Cleanup(func() {
					_, _ = integrationDB.ExecContext(context.Background(), `DELETE FROM accounts WHERE id=$1`, accountID)
				})
				plans := NewScheduledTestPlanRepository(integrationDB)
				var at time.Time
				require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&at))
				due, caller, until, next := at.Add(-time.Hour), at, at.Add(time.Minute), at.Add(time.Hour)
				var cfg *service.PelicanTestConfig
				switch kind {
				case "candy":
					cfg = &service.PelicanTestConfig{QuestionKind: "candy", ModelID: "fixture-model", Prompt: "42", ParallelCount: 1}
				case "cache":
					cfg = &service.PelicanTestConfig{QuestionKind: service.UpstreamCacheQuestionKind, ModelID: "fixture-model", ParallelCount: 1, CacheProbe: &service.UpstreamCacheProbeInput{Model: "fixture-model", IntervalsMS: []int{0}, PrefixBlocks: 16, TimeoutSeconds: 10}}
				}
				plan, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: accountID, ModelID: "fixture-model", Enabled: true, CronExpression: "* * * * *", MaxResults: 10, NextRunAt: &due, PelicanConfig: cfg})
				require.NoError(t, err)
				want := false
				switch scenario {
				case "expired-target":
					until = at.Add(-time.Microsecond)
				case "fast-clock-active-peer":
					caller = at.Add(2 * time.Minute)
					until = caller.Add(time.Minute)
					peer, createErr := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: accountID, ModelID: "fixture-model", Enabled: true, CronExpression: "* * * * *", MaxResults: 10, NextRunAt: &due})
					require.NoError(t, createErr)
					_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET running_until=$2 WHERE id=$1`, peer.ID, at.Add(time.Minute))
					require.NoError(t, err)
				case "slow-clock-expired-self":
					caller = at.Add(-2 * time.Minute)
					want = true
					_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET running_until=$2 WHERE id=$1`, plan.ID, at.Add(-time.Microsecond))
					require.NoError(t, err)
				case "fast-clock-active-self":
					caller = at.Add(2 * time.Minute)
					until = caller.Add(time.Minute)
					_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET running_until=$2 WHERE id=$1`, plan.ID, at.Add(time.Minute))
					require.NoError(t, err)
				case "slow-clock-expired-peer":
					caller = at.Add(-2 * time.Minute)
					want = true
					peer, createErr := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: accountID, ModelID: "fixture-model", Enabled: true, CronExpression: "* * * * *", MaxResults: 10, NextRunAt: &due})
					require.NoError(t, createErr)
					_, err = integrationDB.ExecContext(ctx, `UPDATE scheduled_test_plans SET running_until=$2 WHERE id=$1`, peer.ID, at.Add(-time.Microsecond))
					require.NoError(t, err)
				}
				var before string
				require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT to_jsonb(p)::text FROM scheduled_test_plans p WHERE id=$1`, plan.ID).Scan(&before))
				claimed, err := plans.ClaimPelican(ctx, plan, caller, until, next)
				require.NoError(t, err)
				require.Equal(t, want, claimed, "lease validity comes from the database, not the worker wall clock")
				if !want {
					var after string
					require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT to_jsonb(p)::text FROM scheduled_test_plans p WHERE id=$1`, plan.ID).Scan(&after))
					require.Equal(t, before, after, "denied claims retain the complete saved plan")
				}
			})
		}
	}
}

func TestScheduledClaimRollsBackWhenWriteExceedsLease(t *testing.T) {
	for _, kind := range []string{"connectivity", "quality", "cache", "oauth401"} {
		t.Run(kind, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			ctx := t.Context()
			var accountID int64
			require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status) VALUES('late-claim-fixture','openai','apikey','active') RETURNING id`).Scan(&accountID))
			var at time.Time
			require.NoError(t, db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&at))
			due, next := at.Add(-time.Minute), at.Add(time.Hour)
			var cfg *service.PelicanTestConfig
			switch kind {
			case "quality":
				cfg = &service.PelicanTestConfig{QuestionKind: "candy", ModelID: "fixture-model", Prompt: "42", ParallelCount: 1, Quality: &service.QualityPolicy{Action: service.QualityActionObserveOnly}}
			case "cache":
				cfg = &service.PelicanTestConfig{QuestionKind: service.UpstreamCacheQuestionKind, ModelID: "fixture-model", ParallelCount: 1, CacheProbe: &service.UpstreamCacheProbeInput{Model: "fixture-model", IntervalsMS: []int{0}, PrefixBlocks: 16, TimeoutSeconds: 10}}
			case "oauth401":
				_, err := db.ExecContext(ctx, `UPDATE accounts SET type='oauth' WHERE id=$1`, accountID)
				require.NoError(t, err)
				cfg = &service.PelicanTestConfig{QuestionKind: "candy", ModelID: "fixture-model", Prompt: "42", ParallelCount: 1,
					Quality: &service.QualityPolicy{Action: service.QualityActionObserveOnly, OAuth401MaxRounds: 3}}
			}
			plans := NewScheduledTestPlanRepository(db)
			plan, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: accountID, ModelID: "fixture-model", Enabled: true, CronExpression: "* * * * *", MaxResults: 10, NextRunAt: &due, PelicanConfig: cfg})
			require.NoError(t, err)
			if kind == "quality" {
				_, err = db.ExecContext(ctx, `UPDATE scheduled_test_plans SET pelican_config=pelican_config || '{"_manual_quality_run":true,"_manual_quality_run_id":"claim-rollback-fixture"}'::jsonb WHERE id=$1`, plan.ID)
				require.NoError(t, err)
				plan.ManualQualityRun, plan.ManualQualityRunID = true, "claim-rollback-fixture"
			}
			_, err = db.ExecContext(ctx, `CREATE SEQUENCE scheduled_claim_wait;
 CREATE FUNCTION scheduled_claim_expire() RETURNS trigger LANGUAGE plpgsql AS $$
 DECLARE remaining double precision;
 BEGIN
 IF NEW.running_until IS NOT NULL THEN
 PERFORM nextval('scheduled_claim_wait');
 remaining := extract(epoch FROM (NEW.running_until-clock_timestamp()));
 PERFORM pg_sleep(GREATEST(remaining,0)+0.02);
 END IF;
 RETURN NEW;
 END $$;
 CREATE TRIGGER scheduled_claim_wait BEFORE UPDATE ON scheduled_test_plans FOR EACH ROW EXECUTE FUNCTION scheduled_claim_expire()`)
			require.NoError(t, err)
			var before string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(p)::text FROM scheduled_test_plans p WHERE id=$1`, plan.ID).Scan(&before))
			require.NoError(t, db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&at))
			claimed, err := plans.ClaimPelican(ctx, plan, at, at.Add(250*time.Millisecond), next)
			require.NoError(t, err)
			require.False(t, claimed, "a real SQL write that outlives its lease must not publish a claim")
			var waited bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT is_called FROM scheduled_claim_wait`).Scan(&waited))
			require.True(t, waited, "prove the mutation crossed the database deadline")
			var after string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(p)::text FROM scheduled_test_plans p WHERE id=$1`, plan.ID).Scan(&after))
			require.Equal(t, before, after, "rollback includes next_run_at, lease, round counter and private quality marker")
			var streaks int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM quality_oauth_401_streaks WHERE plan_id=$1`, plan.ID).Scan(&streaks))
			require.Zero(t, streaks, "private OAuth claim writes must roll back with the expired lease")
			_, err = db.ExecContext(ctx, `DROP TRIGGER scheduled_claim_wait ON scheduled_test_plans;DROP FUNCTION scheduled_claim_expire();DROP SEQUENCE scheduled_claim_wait`)
			require.NoError(t, err)
			require.NoError(t, db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&at))
			claimed, err = plans.ClaimPelican(ctx, plan, at, at.Add(time.Minute), next)
			require.NoError(t, err)
			require.True(t, claimed, "a new valid claim succeeds after the database delay is removed")
		})
	}
}

func TestScheduledClaimRejectsLeaseExpiredWhileLocked(t *testing.T) {
	for _, lockedRow := range []string{"plan", "account"} {
		t.Run(lockedRow, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			var accountID int64
			require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status) VALUES('claim-lock-fixture','openai','apikey','active') RETURNING id`).Scan(&accountID))
			var at time.Time
			require.NoError(t, db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&at))
			due, next := at.Add(-time.Minute), at.Add(time.Hour)
			var cfg *service.PelicanTestConfig
			if lockedRow == "account" {
				cfg = &service.PelicanTestConfig{QuestionKind: "candy", ModelID: "fixture-model", Prompt: "42", ParallelCount: 1,
					Quality: &service.QualityPolicy{Action: service.QualityActionIsolateModels, ExpectedAnswer: "42"}}
			}
			plans := NewScheduledTestPlanRepository(db)
			plan, err := plans.Create(ctx, &service.ScheduledTestPlan{AccountID: accountID, ModelID: "fixture-model", Enabled: true, CronExpression: "* * * * *", MaxResults: 10, NextRunAt: &due, PelicanConfig: cfg})
			require.NoError(t, err)
			var before, after string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(p)::text FROM scheduled_test_plans p WHERE id=$1`, plan.ID).Scan(&before))
			blocker, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = blocker.Rollback() }()
			query, id := `SELECT id FROM scheduled_test_plans WHERE id=$1 FOR UPDATE`, plan.ID
			if lockedRow == "account" {
				query, id = `SELECT id FROM accounts WHERE id=$1 FOR UPDATE`, accountID
			}
			var lockedID int64
			require.NoError(t, blocker.QueryRowContext(ctx, query, id).Scan(&lockedID))
			require.Equal(t, id, lockedID)
			require.NoError(t, db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&at))
			until := at.Add(250 * time.Millisecond)
			type outcome struct {
				claimed bool
				err     error
			}
			result, done := make(chan outcome, 1), make(chan struct{})
			go func() {
				defer close(done)
				claimed, err := plans.ClaimPelican(ctx, plan, at, until, next)
				result <- outcome{claimed, err}
			}()
			t.Cleanup(func() {
				cancel()
				_ = blocker.Rollback()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Error("claim did not exit after releasing its task-owned lock")
				}
			})
			require.Eventually(t, func() bool {
				var waiting bool
				err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
 WHERE datname=current_database() AND wait_event_type='Lock')`).Scan(&waiting)
				return err == nil && waiting
			}, time.Second, 5*time.Millisecond, "prove a real SQL lock wait rather than simulating caller time")
			_, err = db.ExecContext(ctx, `SELECT pg_sleep(GREATEST(extract(epoch FROM ($1::timestamptz-clock_timestamp())),0)+0.02)`, until)
			require.NoError(t, err)
			require.NoError(t, blocker.Rollback())
			select {
			case got := <-result:
				require.NoError(t, got.err)
				require.False(t, got.claimed)
			case <-ctx.Done():
				t.Fatal("claim did not resume after the database lock was released")
			}
			require.Nil(t, plan.QualityAccountFingerprint, "expired claims must not publish private route grants")
			require.Nil(t, plan.AvailabilityAccountFingerprint)
			require.Nil(t, plan.QualityFaultVersion)
			require.Empty(t, plan.QualityFaultRound)
			require.NoError(t, db.QueryRowContext(ctx, `SELECT to_jsonb(p)::text FROM scheduled_test_plans p WHERE id=$1`, plan.ID).Scan(&after))
			require.Equal(t, before, after)
			require.NoError(t, db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&at))
			claimed, err := plans.ClaimPelican(ctx, plan, at, at.Add(time.Minute), next)
			require.NoError(t, err)
			require.True(t, claimed, "the original due plan remains recoverable")
		})
	}
}
