//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/accounttimer"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type admissionFixture struct {
	t       *testing.T
	account *service.Account
	plan    *service.ScheduledTestPlan
	plans   service.ScheduledTestPlanRepository
	policy  service.OpenAITwoFAAdmissionConfig
	groups  []int64
}

func newAdmissionFixture(t *testing.T) *admissionFixture {
	t.Helper()
	ctx := t.Context()
	f := &admissionFixture{t: t, plans: NewScheduledTestPlanRepository(integrationDB), policy: service.DefaultOpenAITwoFAAdmissionConfig()}
	t.Cleanup(func() {
		ctx := context.Background()
		if f.account != nil {
			_, _ = integrationDB.ExecContext(ctx, `DELETE FROM account_schedulable_timers WHERE account_id=$1`, f.account.ID)
			_, _ = integrationDB.ExecContext(ctx, `DELETE FROM account_schedulable_timer_audit WHERE account_id=$1`, f.account.ID)
			_, _ = integrationDB.ExecContext(ctx, `DELETE FROM scheduler_outbox WHERE account_id=$1`, f.account.ID)
			_, _ = integrationDB.ExecContext(ctx, `DELETE FROM accounts WHERE id=$1`, f.account.ID)
		}
		for _, id := range f.groups {
			_, _ = integrationDB.ExecContext(ctx, `DELETE FROM groups WHERE id=$1`, id)
		}
	})
	for i := range 3 {
		var id int64
		name := fmt.Sprintf("2fa-admission-%d-%d", time.Now().UnixNano(), i)
		require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status) VALUES($1,'openai','active') RETURNING id`, name).Scan(&id))
		f.groups = append(f.groups, id)
	}
	f.policy.Enabled, f.policy.IsolationGroupID = true, f.groups[2]
	now := time.Now().UTC()
	plan := &service.ScheduledTestPlan{ModelID: f.policy.ModelID, CronExpression: "* * * * *", Enabled: true, MaxResults: 100, NextRunAt: &now,
		PelicanConfig: &service.PelicanTestConfig{QuestionKind: "candy", Prompt: service.CandyPrompt, ModelID: f.policy.ModelID, ReasoningEffort: "low", ParallelCount: 1,
			Quality: &service.QualityPolicy{Action: service.QualityActionOpenAITwoFAAdmission, ExpectedAnswer: "21", Admission: &f.policy}}}
	f.account = &service.Account{Name: "2fa-admission-test", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Status: service.StatusActive, Concurrency: 1, Schedulable: false,
		Extra: map[string]any{"keep": "value", service.OpenAITwoFAAdmissionExtraKey: service.OpenAITwoFAAdmissionState{Policy: f.policy, Phase: "pending"}}, InitialAdmissionPlan: plan}

	repo := newAccountRepositoryWithSQL(integrationEntClient, integrationDB, nil)
	require.NoError(t, repo.CreateWithAccountGroups(ctx, f.account, []service.AccountGroup{{GroupID: f.groups[0], Priority: 7}, {GroupID: f.groups[1], Priority: 9}}))
	plans, err := f.plans.ListByAccountID(ctx, f.account.ID)
	require.NoError(t, err)
	require.Len(t, plans, 1)
	f.plan = plans[0]
	require.Equal(t, f.plan.ID, f.state().PlanID)
	return f
}

func (f *admissionFixture) state() service.OpenAITwoFAAdmissionState {
	f.t.Helper()
	var raw []byte
	require.NoError(f.t, integrationDB.QueryRowContext(f.t.Context(), `SELECT extra->'openai_two_fa_admission' FROM accounts WHERE id=$1`, f.account.ID).Scan(&raw))
	var s service.OpenAITwoFAAdmissionState
	require.NoError(f.t, json.Unmarshal(raw, &s))
	return s
}

func (f *admissionFixture) claim() *qualityBPSFixture {
	f.t.Helper()
	ctx := f.t.Context()
	require.NoError(f.t, f.plans.TriggerQuality(ctx, f.plan.ID))
	plan, err := f.plans.GetByID(ctx, f.plan.ID)
	require.NoError(f.t, err)
	now := time.Now().Add(time.Second).Truncate(time.Microsecond)
	until := now.Add(15 * time.Minute)
	claimed, err := f.plans.ClaimPelican(ctx, plan, now, until, now.Add(time.Minute))
	require.NoError(f.t, err)
	require.True(f.t, claimed)
	return &qualityBPSFixture{t: f.t, plans: f.plans, account: f.account.ID, plan: plan, until: until}
}

func (f *admissionFixture) round(outcome string) string {
	f.t.Helper()
	ctx := f.t.Context()
	round := f.claim()
	plan, until := round.plan, round.until
	action, err := f.plans.ApplyQualityOutcome(ctx, plan, until, outcome)
	require.NoError(f.t, err)
	before := f.state()
	// Lost-response retries cannot count the same round a second time.
	_, err = f.plans.ApplyQualityOutcome(ctx, plan, until, outcome)
	require.NoError(f.t, err)
	require.Equal(f.t, before, f.state())
	finished := time.Now().UTC().Truncate(time.Microsecond)
	require.NoError(f.t, f.plans.FinishPelican(ctx, plan.ID, until, finished))
	f.plan, err = f.plans.GetByID(ctx, plan.ID)
	require.NoError(f.t, err)
	require.Equal(f.t, finished.Add(time.Duration(f.policy.WaitSeconds)*time.Second), f.plan.NextRunAt.UTC())
	require.True(f.t, f.plan.Enabled, "admission and isolation never stop background testing")
	return action
}

func TestOpenAITwoFAAdmissionAtomicPassAndIsolation(t *testing.T) {
	f := newAdmissionFixture(t)
	ctx := t.Context()
	var concurrency int
	var schedulable bool
	for range 5 {
		require.Equal(t, "observed", f.round("passed"))
	}
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT concurrency,schedulable FROM accounts WHERE id=$1`, f.account.ID).Scan(&concurrency, &schedulable))
	require.Equal(t, 1, concurrency)
	require.False(t, schedulable)
	require.Equal(t, "admission_passed", f.round("passed"))
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT concurrency,schedulable FROM accounts WHERE id=$1`, f.account.ID).Scan(&concurrency, &schedulable))
	require.Equal(t, 2, concurrency)
	require.True(t, schedulable)
	// Later successful probes cannot reset an ordinary/manual concurrency change.
	_, err := integrationDB.ExecContext(ctx, `UPDATE accounts SET concurrency=7 WHERE id=$1`, f.account.ID)
	require.NoError(t, err)
	require.Equal(t, "observed", f.round("passed"))
	for range 5 {
		require.Equal(t, "observed", f.round("answer_29"))
	}
	require.Equal(t, "admission_isolated", f.round("answer_29"))
	var groupIDs []int64
	rows, err := integrationDB.QueryContext(ctx, `SELECT group_id FROM account_groups WHERE account_id=$1`, f.account.ID)
	require.NoError(t, err)
	for rows.Next() {
		var id int64
		require.NoError(t, rows.Scan(&id))
		groupIDs = append(groupIDs, id)
	}
	require.NoError(t, rows.Close())
	require.Equal(t, []int64{f.groups[2]}, groupIDs)
	for range 7 {
		require.Equal(t, "observed", f.round("passed"))
	}
	require.Equal(t, "isolated", f.state().Phase)
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT concurrency,schedulable FROM accounts WHERE id=$1`, f.account.ID).Scan(&concurrency, &schedulable))
	require.Equal(t, 7, concurrency)
	require.True(t, schedulable)
	var events int
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT count(*) FROM scheduler_outbox WHERE account_id=$1 AND event_type='account_groups_changed' AND payload->'group_ids' @> $2::jsonb`, f.account.ID, "["+qualityIsolationID(f.groups[0])+","+qualityIsolationID(f.groups[1])+","+qualityIsolationID(f.groups[2])+"]").Scan(&events))
	require.Positive(t, events)
}

func TestOpenAITwoFAAdmissionUnavailableGroupCannotUndoIsolation(t *testing.T) {
	f := newAdmissionFixture(t)
	_, err := integrationDB.ExecContext(t.Context(), `UPDATE groups SET status='disabled' WHERE id=$1`, f.groups[2])
	require.NoError(t, err)
	for range 5 {
		f.round("answer_29")
	}
	require.Equal(t, "admission_isolation_pending", f.round("answer_29"))
	for range 6 {
		require.Equal(t, "admission_isolation_pending", f.round("passed"))
	}
	require.Equal(t, "isolation_pending", f.state().Phase)
	_, err = integrationDB.ExecContext(t.Context(), `UPDATE groups SET status='active' WHERE id=$1`, f.groups[2])
	require.NoError(t, err)
	require.Equal(t, "admission_isolated", f.round("passed"))
	require.Equal(t, "isolated", f.state().Phase)
	var schedulable bool
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT schedulable FROM accounts WHERE id=$1`, f.account.ID).Scan(&schedulable))
	require.False(t, schedulable, "an account isolated before admission must never open customer scheduling")
}

func TestOpenAITwoFAAdmissionCustomerUpgradeStartsAfterPassAndStopsAfterIsolation(t *testing.T) {
	f := newAdmissionFixture(t)
	ctx := t.Context()
	repo := newAccountRepositoryWithSQL(integrationEntClient, integrationDB, nil)
	cfg := service.DefaultOAuthAutoConfig()
	cfg.UpgradeEnabled, cfg.UpgradeGroupIDs, cfg.Revision, cfg.SuccessesPerStep = true, append([]int64(nil), f.groups...), "2fa-upgrade-test", 2
	cfg.UpdatedAt = time.Now().UTC().Add(-time.Minute)
	var previous string
	previousErr := integrationDB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=$1`, service.SettingKeyOAuthAutoConfig).Scan(&previous)
	t.Cleanup(func() {
		ctx := context.Background()
		if previousErr == nil {
			_, _ = integrationDB.ExecContext(ctx, `UPDATE settings SET value=$2 WHERE key=$1`, service.SettingKeyOAuthAutoConfig, previous)
		} else {
			_, _ = integrationDB.ExecContext(ctx, `DELETE FROM settings WHERE key=$1`, service.SettingKeyOAuthAutoConfig)
		}
		_, _ = integrationDB.ExecContext(ctx, `DELETE FROM account_auto_config_events WHERE account_id=$1`, f.account.ID)
	})
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES($1,$2) ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value`, service.SettingKeyOAuthAutoConfig, string(raw))
	require.NoError(t, err)
	old := time.Now().UTC().Add(-time.Second)
	for range 6 {
		f.round("passed")
	}
	for range 3 {
		require.NoError(t, repo.RecordConcurrencyResult(ctx, service.AccountConcurrencyResult{AccountID: f.account.ID, StartedAt: old, Success: true}, cfg))
	}
	var concurrency int
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT concurrency FROM accounts WHERE id=$1`, f.account.ID).Scan(&concurrency))
	require.Equal(t, 2, concurrency)
	// Only customer completions after admission fill the ordinary upgrade tier.
	for range 2 {
		require.NoError(t, repo.RecordConcurrencyResult(ctx, service.AccountConcurrencyResult{AccountID: f.account.ID, StartedAt: time.Now().UTC(), Success: true}, cfg))
	}
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT concurrency FROM accounts WHERE id=$1`, f.account.ID).Scan(&concurrency))
	require.Equal(t, 3, concurrency)
	for range 6 {
		f.round("answer_29")
	}
	for range 4 {
		require.NoError(t, repo.RecordConcurrencyResult(ctx, service.AccountConcurrencyResult{AccountID: f.account.ID, StartedAt: time.Now().UTC().Add(time.Hour), Success: true}, cfg))
	}
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT concurrency FROM accounts WHERE id=$1`, f.account.ID).Scan(&concurrency))
	require.Equal(t, 3, concurrency)
}

func TestOpenAITwoFAAdmissionKeepsImportScheduling(t *testing.T) {
	for _, manualResume := range []bool{false, true} {
		t.Run(fmt.Sprintf("manual_resume=%t", manualResume), func(t *testing.T) {
			f := newAdmissionFixture(t)
			ctx := t.Context()
			_, err := integrationDB.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(extra,'{openai_two_fa_admission,keep_scheduling_on_pass}','true'), schedulable=$2 WHERE id=$1`, f.account.ID, manualResume)
			require.NoError(t, err)
			for range f.policy.PassCount - 1 {
				require.Equal(t, "observed", f.round("passed"))
			}
			require.Equal(t, "admission_passed", f.round("passed"))
			var schedulable bool
			var concurrency int
			require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT schedulable,concurrency FROM accounts WHERE id=$1", f.account.ID).Scan(&schedulable, &concurrency))
			require.Equal(t, manualResume, schedulable)
			require.Equal(t, f.policy.PassedConcurrency, concurrency)
		})
	}
}

func TestAdmissionRespectsSwitchDecisions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		wantOn bool
	}{
		{"repeat close", false}, {"open then close", false}, {"timer executed", false}, {"future plan", true}, {"manual open", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAdmissionFixture(t)
			ctx := accounttimer.WithManualIntent(t.Context(), 9)
			repo := newAccountRepositoryWithSQL(integrationEntClient, integrationDB, nil)
			for range f.policy.PassCount - 1 {
				require.Equal(t, "observed", f.round("passed"))
			}
			switch tc.name {
			case "timer executed", "future plan":
				_, err := integrationDB.ExecContext(ctx, `INSERT INTO account_schedulable_timers(account_id,action,version,execute_at,timezone,requested_by,status,next_attempt_at)
 SELECT $1,'close',1,due,'UTC',9,'pending',due FROM (SELECT now()+CASE WHEN $2 THEN interval '1 day' ELSE -interval '1 second' END AS due) d`, f.account.ID, tc.wantOn)
				require.NoError(t, err)
				require.NoError(t, RequireFixtureType[*accounttimer.Store](t, repo.SchedulableTimers()).RunDue(ctx))
			default:
				if tc.name == "open then close" {
					require.NoError(t, repo.SetSchedulable(ctx, f.account.ID, true))
				}
				require.NoError(t, repo.SetSchedulable(ctx, f.account.ID, tc.wantOn))
			}
			require.Equal(t, "admission_passed", f.round("passed"))
			require.Equal(t, "passed", f.state().Phase)
			var on, pending bool
			var concurrency int
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT schedulable,concurrency, EXISTS(SELECT FROM account_schedulable_timers WHERE account_id=$1 AND status='pending') FROM accounts WHERE id=$1`, f.account.ID).Scan(&on, &concurrency, &pending))
			require.Equal(t, tc.wantOn, on)
			require.Equal(t, tc.name == "future plan", pending)
			require.Equal(t, f.policy.PassedConcurrency, concurrency)
		})
	}
}

func TestAdmissionDelayedIsolationDoesNotReplayOldSwitch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		wantOn bool
	}{
		{"no change", true}, {"earlier operation", true}, {"repeat close", false}, {"legacy pending", false}, {"update while waiting", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAdmissionFixture(t)
			ctx := accounttimer.WithManualIntent(t.Context(), 9)
			repo := newAccountRepositoryWithSQL(integrationEntClient, integrationDB, nil)
			for range f.policy.PassCount {
				f.round("passed")
			}
			if tc.name == "earlier operation" || tc.name == "legacy pending" {
				require.NoError(t, repo.SetSchedulable(ctx, f.account.ID, true))
			}
			if tc.name == "update while waiting" {
				require.NoError(t, repo.SetSchedulable(ctx, f.account.ID, false))
			}
			_, err := integrationDB.ExecContext(ctx, `UPDATE groups SET status='disabled' WHERE id=$1`, f.groups[2])
			require.NoError(t, err)
			for range f.policy.IsolationCount - 1 {
				f.round("answer_29")
			}
			require.Equal(t, "admission_isolation_pending", f.round("answer_29"))
			switch tc.name {
			case "repeat close":
				require.NoError(t, repo.SetSchedulable(ctx, f.account.ID, false))
				require.Equal(t, "admission_isolation_pending", f.round("passed"), "retry must not refresh the saved switch decision")
			case "update while waiting":
				require.NoError(t, repo.SetSchedulable(ctx, f.account.ID, true))
			case "legacy pending":
				_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET extra=extra #- '{openai_two_fa_admission,isolation_switch_event_id}' WHERE id=$1`, f.account.ID)
				require.NoError(t, err)
			}
			_, err = integrationDB.ExecContext(ctx, `UPDATE groups SET status='active' WHERE id=$1`, f.groups[2])
			require.NoError(t, err)
			require.Equal(t, "admission_isolated", f.round("passed"))
			var on, moved bool
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT schedulable,(SELECT array_agg(group_id)=ARRAY[$2::bigint] FROM account_groups WHERE account_id=$1) FROM accounts WHERE id=$1`, f.account.ID, f.groups[2]).Scan(&on, &moved))
			require.True(t, moved)
			require.Equal(t, tc.wantOn, on)
		})
	}
}

func TestAdmissionSwitchLockAndRollback(t *testing.T) {
	for _, scenario := range []string{"manual first", "admission first", "outbox rollback"} {
		t.Run(scenario, func(t *testing.T) {
			f := newAdmissionFixture(t)
			for range f.policy.PassCount - 1 {
				f.round("passed")
			}
			round := f.claim()
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			manual := accounttimer.WithManualIntent(ctx, 9)
			repo := newAccountRepositoryWithSQL(integrationEntClient, integrationDB, nil)
			var pid int
			var commit func() error
			done := make(chan error, 1)
			if scenario == "manual first" {
				tx, err := integrationEntClient.Tx(ctx)
				require.NoError(t, err)
				defer func() { _ = tx.Rollback() }()
				require.NoError(t, scanSingleRow(ctx, tx, `SELECT pg_backend_pid()`, nil, &pid))
				off := false
				n, err := repo.BulkUpdate(dbent.NewTxContext(manual, tx), []int64{f.account.ID}, service.AccountBulkUpdate{Schedulable: &off})
				require.NoError(t, err)
				require.EqualValues(t, 1, n)
				commit = tx.Commit
				go func() { _, err := f.plans.ApplyQualityOutcome(ctx, round.plan, round.until, "passed"); done <- err }()
			} else {
				tx, err := integrationDB.BeginTx(ctx, nil)
				require.NoError(t, err)
				defer func() { _ = tx.Rollback() }()
				require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
				if scenario == "outbox rollback" {
					_, err = tx.ExecContext(ctx, `CREATE TEMP TABLE scheduler_outbox (LIKE public.scheduler_outbox INCLUDING ALL, CONSTRAINT reject_notice CHECK(false)) ON COMMIT DROP`)
					require.NoError(t, err)
				}
				ok := false
				action, err := applyQualityOutcomeTx(ctx, tx, round.plan, round.until, "passed", &ok)
				if scenario == "outbox rollback" {
					require.ErrorContains(t, err, "reject_notice")
					require.False(t, ok)
					require.NoError(t, tx.Rollback())
					require.Equal(t, "pending", f.state().Phase)
					require.Equal(t, 1, round.count(`SELECT count(*) FROM accounts WHERE id=$1 AND NOT schedulable AND concurrency=1`))
					require.NoError(t, repo.SetSchedulable(manual, f.account.ID, false))
					require.Equal(t, "admission_passed", round.apply("passed"))
				} else {
					require.NoError(t, err)
					require.True(t, ok)
					require.Equal(t, "admission_passed", action)
					commit = tx.Commit
					go func() { done <- repo.SetSchedulable(manual, f.account.ID, false) }()
				}
			}
			if commit != nil {
				require.Eventually(t, func() bool {
					var waiting bool
					err := integrationDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting)
					return err == nil && waiting
				}, 3*time.Second, 20*time.Millisecond)
				require.NoError(t, commit())
				require.NoError(t, <-done)
			}
			require.Equal(t, "passed", f.state().Phase)
			require.Equal(t, "observed", round.apply("passed"))
			require.Equal(t, 1, round.count(`SELECT count(*) FROM accounts WHERE id=$1 AND NOT schedulable AND concurrency=2`))
		})
	}
}

func TestAdmissionRepeatedLeaseCannotCompleteDelayedMove(t *testing.T) {
	f := newAdmissionFixture(t)
	for range f.policy.IsolationCount - 1 {
		f.round("answer_29")
	}
	ctx := t.Context()
	_, err := integrationDB.ExecContext(ctx, `UPDATE groups SET status='disabled' WHERE id=$1`, f.groups[2])
	require.NoError(t, err)
	round := f.claim()
	require.Equal(t, "admission_isolation_pending", round.apply("answer_29"))
	_, err = integrationDB.ExecContext(ctx, `UPDATE groups SET status='active' WHERE id=$1`, f.groups[2])
	require.NoError(t, err)
	require.Equal(t, "observed", round.apply("answer_29"))
	require.Equal(t, "isolation_pending", f.state().Phase)
	require.Equal(t, 2, round.count(`SELECT count(*) FROM account_groups WHERE account_id=$1`))
	require.NoError(t, f.plans.FinishPelican(ctx, round.plan.ID, round.until, time.Now()))
	require.Equal(t, "admission_isolated", f.round("passed"))
}
