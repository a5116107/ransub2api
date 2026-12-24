//go:build integration

package repository

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/accounttimer"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func legacyQualityActionFixture(t *testing.T, action string) (*qualityBPSFixture, int64, int64) {
	t.Helper()
	f, group, other := newQualityIsolationFixture(t)
	f.plan.PelicanConfig.Quality.Action = action
	f.plan.PelicanConfig.Quality.AutoRestore = false
	plan, err := f.plans.Update(context.Background(), f.plan)
	require.NoError(t, err)
	f.plan = plan
	want := "groups_removed"
	if action == "disable_scheduling" {
		want = "scheduling_disabled"
	}
	require.Equal(t, want, f.apply("failed"))
	return f, group, other
}

func TestQualityIsolationSwitchRestoresLegacyAccountActionAtomically(t *testing.T) {
	ctx := context.Background()
	for _, action := range []string{"remove_groups", "disable_scheduling"} {
		t.Run(action, func(t *testing.T) {
			f, group, other := legacyQualityActionFixture(t, action)
			// Independent restrictions and settings must survive the policy change.
			f.exec(`UPDATE accounts SET extra='{"openai_excel_bps":true,"model_rate_limits":{"native":{"reason":"native"}}}'::jsonb WHERE id=$1`)
			f.exec(`DELETE FROM scheduler_outbox WHERE account_id=$1`)
			var originalCreated string
			if action == "remove_groups" {
				require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT state->'removed'->0->>'created_at' FROM account_quality_states WHERE plan_id=$1`, f.plan.ID).Scan(&originalCreated))
			}
			stale := *f.plan
			plan, err := f.plans.GetByID(ctx, f.plan.ID)
			require.NoError(t, err)
			plan.PelicanConfig.Quality.Action = service.QualityActionIsolateModels
			// Restore the old targets, even when the new policy selects another group.
			plan.PelicanConfig.Quality.RemoveGroupIDs = []int64{other}
			updated, err := f.plans.Update(ctx, plan)
			require.NoError(t, err)
			require.Equal(t, service.QualityActionIsolateModels, updated.PelicanConfig.Quality.Action)
			require.False(t, updated.PelicanConfig.Quality.AutoRestore)
			var remainingStates int
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT count(*) FROM account_quality_states WHERE plan_id=$1`, plan.ID).Scan(&remainingStates))
			require.Zero(t, remainingStates)
			require.Equal(t, 2, f.count(`SELECT count(*) FROM account_groups WHERE account_id=$1`))
			var priority, concurrency int
			var allowed string
			var schedulable bool
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT priority,allowed_models::text FROM account_groups WHERE account_id=$1 AND group_id=$2`, f.account, group).Scan(&priority, &allowed))
			require.Equal(t, 7, priority)
			require.JSONEq(t, `["sol","astra"]`, allowed)
			if action == "remove_groups" {
				var sameCreated bool
				require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT created_at=$3::timestamptz FROM account_groups WHERE account_id=$1 AND group_id=$2`, f.account, group, originalCreated).Scan(&sameCreated))
				require.True(t, sameCreated)
			}
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT schedulable,concurrency FROM accounts WHERE id=$1`, f.account).Scan(&schedulable, &concurrency))
			require.True(t, schedulable)
			require.Equal(t, 20, concurrency)
			require.Equal(t, true, f.extra()["openai_excel_bps"])
			require.Contains(t, f.extra()["model_rate_limits"], "native")
			require.NotContains(t, f.extra(), service.QualityModelIsolationKey, "saving must not replay historical failures")
			require.Positive(t, f.count(`SELECT count(*) FROM scheduler_outbox WHERE account_id=$1 AND payload->'group_ids' @> '[`+qualityIsolationID(group)+`]'::jsonb`))
			got, err := f.plans.ApplyQualityOutcome(ctx, &stale, f.until, "failed")
			require.NoError(t, err)
			require.Equal(t, "stale_run", got)
			require.NoError(t, f.plans.FinishPelican(ctx, f.plan.ID, f.until, time.Now()))
			f.plan = updated
			// A new policy starts a new execution; API reads do not carry the
			// previous worker's private route fence into a restarted worker.
			require.NoError(t, f.plans.FinishPelican(ctx, f.plan.ID, f.until, time.Now()))
			f.claim()
			require.Equal(t, "models_isolated", isolationRound(f, "failed", "passed"))
			require.Equal(t, 2, f.count(`SELECT count(*) FROM account_groups WHERE account_id=$1`))
		})
	}
}

func TestQualityIsolationSwitchConflictsPreserveOldPolicyAndOwnership(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, action, mutation, message string
	}{
		{"manual membership", "remove_groups", `INSERT INTO account_groups(account_id,group_id,priority) VALUES($1,$2,99)`, "人工修改"},
		{"deleted group", "remove_groups", `UPDATE groups SET deleted_at=NOW() WHERE id=$2 AND $1::bigint>0`, "原分组已删除"},
		{"inactive account", "disable_scheduling", `UPDATE accounts SET status='error' WHERE id=$1 AND $2::bigint>0`, "账号不是正常状态"},
		{"expired account", "disable_scheduling", `UPDATE accounts SET expires_at=NOW()-interval '1 hour' WHERE id=$1 AND $2::bigint>0`, "账号已过期"},
		{"expired while already open", "disable_scheduling", `UPDATE accounts SET schedulable=true,expires_at=NOW()-interval '1 hour' WHERE id=$1 AND $2::bigint>0`, "账号已过期"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, group, _ := legacyQualityActionFixture(t, tc.action)
			f.exec(tc.mutation, group)
			var before string
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT state::text FROM account_quality_states WHERE plan_id=$1`, f.plan.ID).Scan(&before))
			f.exec(`DELETE FROM scheduler_outbox WHERE account_id=$1`)
			plan, err := f.plans.GetByID(ctx, f.plan.ID)
			require.NoError(t, err)
			plan.PelicanConfig.Quality.Action = service.QualityActionIsolateModels
			_, err = f.plans.Update(ctx, plan)
			require.ErrorContains(t, err, tc.message)
			saved, err := f.plans.GetByID(ctx, f.plan.ID)
			require.NoError(t, err)
			require.Equal(t, tc.action, saved.PelicanConfig.Quality.Action)
			require.True(t, saved.UpdatedAt.Equal(f.plan.UpdatedAt))
			var after string
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT state::text FROM account_quality_states WHERE plan_id=$1`, f.plan.ID).Scan(&after))
			require.JSONEq(t, before, after)
			require.Zero(t, f.count(`SELECT count(*) FROM scheduler_outbox WHERE account_id=$1`))
			if tc.name == "expired while already open" {
				require.Equal(t, 1, f.count(`SELECT count(*) FROM accounts WHERE id=$1 AND schedulable`))
			} else if tc.action == "disable_scheduling" {
				require.Equal(t, 1, f.count(`SELECT count(*) FROM accounts WHERE id=$1 AND NOT schedulable`))
			} else if tc.name == "manual membership" {
				require.Equal(t, 1, f.count(`SELECT count(*) FROM account_groups WHERE account_id=$1 AND priority=99`))
			} else {
				require.Equal(t, 1, f.count(`SELECT count(*) FROM account_groups WHERE account_id=$1`))
			}
		})
	}
}

func TestQualitySchedulingRespectsLaterSwitch(t *testing.T) {
	repo := newAccountRepositoryWithSQL(integrationEntClient, integrationDB, nil)
	fixture := func(t *testing.T) *qualityBPSFixture {
		t.Helper()
		f := newQualityBPSFixture(t, `{}`, &service.QualityPolicy{Action: "disable_scheduling", AutoRestore: true})
		t.Cleanup(func() {
			f.exec(`DELETE FROM account_schedulable_timers WHERE account_id=$1`)
			f.exec(`DELETE FROM account_schedulable_timer_audit WHERE account_id=$1`)
		})
		return f
	}
	const isOff = `SELECT count(*) FROM accounts WHERE id=$1 AND NOT schedulable`
	const addTimer = `INSERT INTO account_schedulable_timers(account_id,action,version,execute_at,timezone,requested_by,status,next_attempt_at)
	 VALUES($1,'close',1,now()-interval '1 second','UTC',9,'pending',now()-interval '1 second')`
	for _, scenario := range []string{"same value", "manual open then close", "manual with pending plan", "executed timer", "record predates quality pause", "scheduled only", "rolled back", "cancelled plan", "failed timer", "skipped timer", "legacy owner"} {
		t.Run(scenario, func(t *testing.T) {
			f := fixture(t)
			ctx := accounttimer.WithManualIntent(t.Context(), 9)
			if scenario == "record predates quality pause" || scenario == "legacy owner" {
				require.NoError(t, repo.SetSchedulable(ctx, f.account, true))
			}
			require.Equal(t, "scheduling_disabled", f.apply("failed"))
			store := RequireFixtureType[*accounttimer.Store](t, repo.SchedulableTimers())
			switch scenario {
			case "record predates quality pause":
				f.exec(`UPDATE accounts SET name='renamed', updated_at=clock_timestamp() WHERE id=$1`)
			case "scheduled only":
				f.exec(addTimer)
			case "cancelled plan", "failed timer", "skipped timer":
				result := map[string]string{"cancelled plan": "cancelled", "failed timer": "failed", "skipped timer": "skipped"}[scenario]
				f.exec(`INSERT INTO account_schedulable_timer_audit(account_id,action,version,actor_id,execute_at,timezone,actual_at,result,reason)
				 VALUES($1,'open',1,9,now(),'UTC',now(),$2,'')`, result)
			case "legacy owner":
				f.exec(`UPDATE account_quality_states s SET state=state-'switch_event_id' FROM scheduled_test_plans p WHERE s.plan_id=p.id AND p.account_id=$1`)
			case "executed timer":
				f.exec(addTimer)
				require.NoError(t, store.RunDue(t.Context()))
			case "rolled back":
				store.Enqueue = func(context.Context, *sql.Tx, int64) error { return errors.New("notification failed") }
				require.ErrorContains(t, store.Manual(ctx, f.account, 9, false), "notification failed")
				require.Zero(t, f.count(`SELECT count(*) FROM account_schedulable_timer_audit WHERE account_id=$1`))
			default:
				if scenario == "manual with pending plan" {
					f.exec(addTimer)
				}
				if scenario == "manual open then close" {
					require.NoError(t, repo.SetSchedulable(ctx, f.account, true))
				}
				require.NoError(t, repo.SetSchedulable(ctx, f.account, false))
			}
			require.Equal(t, 1, f.count(isOff))
			switch scenario {
			case "record predates quality pause", "scheduled only", "rolled back", "cancelled plan", "failed timer", "skipped timer":
				require.Equal(t, "restored", f.apply("passed"))
				require.Zero(t, f.count(isOff))
				return
			}
			var before string
			require.NoError(t, integrationDB.QueryRow(`SELECT state::text FROM account_quality_states WHERE plan_id=$1`, f.plan.ID).Scan(&before))
			f.exec(`DELETE FROM scheduler_outbox WHERE account_id=$1`)
			for range 2 {
				require.Equal(t, "restore_conflict", f.apply("passed"))
				require.NotNil(t, f.plan.QualityRestoreDiagnostic)
				require.Equal(t, "scheduling_changed", f.plan.QualityRestoreDiagnostic.Reason)
				require.True(t, f.plan.QualityRestoreDiagnostic.OwnershipRetained)
			}
			require.Equal(t, 1, f.count(isOff))
			require.Zero(t, f.count(`SELECT count(*) FROM scheduler_outbox WHERE account_id=$1`))
			var after string
			require.NoError(t, integrationDB.QueryRow(`SELECT state::text FROM account_quality_states WHERE plan_id=$1`, f.plan.ID).Scan(&after))
			require.JSONEq(t, before, after)
			snapshot, err := store.List(t.Context(), f.account)
			require.NoError(t, err)
			if scenario == "manual with pending plan" || scenario == "executed timer" {
				require.Len(t, snapshot.History, 1)
			} else {
				require.Empty(t, snapshot.History)
			}
		})
	}
	t.Run("policy edits respect manual close", func(t *testing.T) {
		f, _, _ := legacyQualityActionFixture(t, "disable_scheduling")
		t.Cleanup(func() { f.exec(`DELETE FROM account_schedulable_timer_audit WHERE account_id=$1`) })
		ctx := accounttimer.WithManualIntent(t.Context(), 9)
		require.NoError(t, repo.SetSchedulable(ctx, f.account, false))
		plan, err := f.plans.GetByID(ctx, f.plan.ID)
		require.NoError(t, err)
		plan.PelicanConfig.Quality.Action = service.QualityActionIsolateModels
		_, err = f.plans.Update(ctx, plan)
		require.ErrorContains(t, err, "调度开关")
		saved, err := f.plans.GetByID(ctx, plan.ID)
		require.NoError(t, err)
		require.Equal(t, "disable_scheduling", saved.PelicanConfig.Quality.Action)
		require.Equal(t, 1, f.count(isOff))
	})
	for _, manualFirst := range []bool{true, false} {
		name := "quality restore holds lock first"
		if manualFirst {
			name = "bulk close holds lock first"
		}
		t.Run(name, func(t *testing.T) {
			f := fixture(t)
			require.Equal(t, "scheduling_disabled", f.apply("failed"))
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			manual := accounttimer.WithManualIntent(ctx, 9)
			var pid int
			var commit func() error
			type result struct {
				action string
				err    error
			}
			done := make(chan result, 1)
			if manualFirst {
				tx, err := integrationEntClient.Tx(ctx)
				require.NoError(t, err)
				defer func() { _ = tx.Rollback() }()
				require.NoError(t, scanSingleRow(ctx, tx, `SELECT pg_backend_pid()`, nil, &pid))
				off := false
				n, err := repo.BulkUpdate(dbent.NewTxContext(manual, tx), []int64{f.account}, service.AccountBulkUpdate{Schedulable: &off})
				require.NoError(t, err)
				require.EqualValues(t, 1, n)
				commit = tx.Commit
				go func() {
					action, err := f.plans.ApplyQualityOutcome(ctx, f.plan, f.until, "passed")
					done <- result{action, err}
				}()
			} else {
				tx, err := integrationDB.BeginTx(ctx, nil)
				require.NoError(t, err)
				defer func() { _ = tx.Rollback() }()
				require.NoError(t, tx.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid))
				ok := false
				action, err := applyQualityOutcomeTx(ctx, tx, f.plan, f.until, "passed", &ok)
				require.NoError(t, err)
				require.True(t, ok)
				require.Equal(t, "restored", action)
				commit = tx.Commit
				go func() { done <- result{err: repo.SetSchedulable(manual, f.account, false)} }()
			}
			require.Eventually(t, func() bool {
				var waiting bool
				err := integrationDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting)
				return err == nil && waiting
			}, 3*time.Second, 20*time.Millisecond)
			require.NoError(t, commit())
			got := <-done
			require.NoError(t, got.err)
			if manualFirst {
				require.Equal(t, "restore_conflict", got.action)
			}
			require.Equal(t, 1, f.count(isOff))
		})
	}
}
