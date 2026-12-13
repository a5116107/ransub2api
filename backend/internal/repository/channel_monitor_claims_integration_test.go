//go:build integration

package repository

import (
	"os"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV1ClaimPreservesOriginalDueOrder(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	repo := NewChannelMonitorRepository(client, db)
	m := v1ConfigSyncMonitor()
	require.NoError(t, repo.Create(t.Context(), m))
	m = readV1ClaimSnapshot(t, repo, m)
	due := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	_, err := db.ExecContext(t.Context(), `UPDATE channel_monitor_probe_claims SET next_due_at=$2 WHERE monitor_id=$1`, m.ID, due)
	require.NoError(t, err)
	claims := assertions.Type[service.ChannelMonitorScheduledRepository](t, repo)
	claim, err := claims.ClaimScheduledCheck(t.Context(), m, time.Minute, 10*time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claim)
	require.Equal(t, due, claim.Order.DueAt, "V1 must retain the original waiting age before advancing its next schedule")
	require.True(t, claim.Order.ReviewAt.IsZero(), "legacy scheduling state is not a same-generation observation")
	require.Greater(t, claim.NextDelay, 9*time.Minute)
	require.NoError(t, claims.ReleaseScheduledCheck(t.Context(), m.ID, claim, false))
}

func TestChannelMonitorV1ReviewRequiresSameGenerationTerminal(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	repo := NewChannelMonitorRepository(client, db)
	claims := assertions.Type[service.ChannelMonitorScheduledRepository](t, repo)
	for _, mode := range []string{"success", "upstream failure", "no results", "manual history", "cancel", "expired lease", "bad save", "same values saved", "ABA", "deferred after success"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			m := v1ConfigSyncMonitor()
			m.Name = "V1 review " + mode
			require.NoError(t, repo.Create(ctx, m))
			m = readV1ClaimSnapshot(t, repo, m)
			first, err := claims.ClaimScheduledCheck(ctx, m, time.Minute, time.Hour)
			require.NoError(t, err)
			require.NotNil(t, first)
			require.True(t, first.Order.ReviewAt.IsZero())
			rows := []*service.ChannelMonitorHistoryRow{{MonitorID: m.ID, Model: m.PrimaryModel, Status: service.MonitorStatusOperational, CheckedAt: time.Now()}}
			wantReview := mode == "success" || mode == "upstream failure" || mode == "deferred after success"
			switch mode {
			case "manual history":
				require.NoError(t, repo.InsertHistoryBatch(ctx, rows))
				require.NoError(t, repo.MarkChecked(ctx, m.ID, time.Now()))
				require.NoError(t, claims.ReleaseScheduledCheck(ctx, m.ID, first, false))
			case "cancel":
				require.NoError(t, claims.ReleaseScheduledCheck(ctx, m.ID, first, true))
			case "expired lease":
				_, err = db.ExecContext(ctx, `UPDATE channel_monitor_probe_claims SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE monitor_id=$1`, m.ID)
				require.NoError(t, err)
				finished, err := claims.FinishScheduledCheck(ctx, m.ID, first, rows)
				require.NoError(t, err)
				require.False(t, finished)
				require.NoError(t, claims.ReleaseScheduledCheck(ctx, m.ID, first, true))
			case "bad save":
				rows[0].Status = "not-a-terminal-status"
				finished, err := claims.FinishScheduledCheck(ctx, m.ID, first, rows)
				require.Error(t, err)
				require.False(t, finished)
				require.NoError(t, claims.ReleaseScheduledCheck(ctx, m.ID, first, false))
			default:
				if mode == "no results" {
					rows = nil
				}
				if mode == "upstream failure" {
					rows[0].Status = service.MonitorStatusFailed
				}
				finished, err := claims.FinishScheduledCheck(ctx, m.ID, first, rows)
				require.NoError(t, err)
				require.True(t, finished)
			}
			if mode == "same values saved" || mode == "ABA" {
				m = readV1ClaimSnapshot(t, repo, m)
				original := m.PrimaryModel
				if mode == "ABA" {
					m.PrimaryModel = "alternate-model"
					require.NoError(t, repo.Update(ctx, m))
					m.PrimaryModel = original
				}
				require.NoError(t, repo.Update(ctx, m))
			}
			m = readV1ClaimSnapshot(t, repo, m)
			if mode == "same values saved" || mode == "ABA" {
				require.Equal(t, first.ConfigurationKey, m.ScheduledConfigurationKey, "only the persisted generation, not a different value hash, invalidates these old observations")
			}
			due := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
			_, err = db.ExecContext(ctx, `UPDATE channel_monitor_probe_claims SET next_due_at=$2 WHERE monitor_id=$1`, m.ID, due)
			require.NoError(t, err)
			second, err := claims.ClaimScheduledCheck(ctx, m, time.Minute, time.Hour)
			require.NoError(t, err)
			require.NotNil(t, second)
			require.Equal(t, due, second.Order.DueAt)
			require.Equal(t, m.LastCheckedAt, readV1ClaimSnapshot(t, repo, m).LastCheckedAt, "queue priority must not renew monitoring freshness")
			if wantReview {
				require.Equal(t, due, second.Order.ReviewAt)
			} else {
				require.True(t, second.Order.ReviewAt.IsZero(), "manual, incomplete, failed saves and old configurations do not establish a review")
			}
			if mode == "deferred after success" {
				finished, err := claims.FinishScheduledCheck(ctx, m.ID, second, nil)
				require.NoError(t, err)
				require.True(t, finished)
				_, err = db.ExecContext(ctx, `UPDATE channel_monitor_probe_claims SET next_due_at=$2 WHERE monitor_id=$1`, m.ID, due)
				require.NoError(t, err)
				second, err = claims.ClaimScheduledCheck(ctx, readV1ClaimSnapshot(t, repo, m), time.Minute, time.Hour)
				require.NoError(t, err)
				require.NotNil(t, second)
				require.Equal(t, due, second.Order.ReviewAt, "deferral must not erase a prior real same-generation terminal observation")
			}
			require.NoError(t, claims.ReleaseScheduledCheck(ctx, m.ID, second, false))
		})
	}
}

func TestChannelMonitorV1OrderCrashClockAndUnknown(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	repo := NewChannelMonitorRepository(client, db)
	claims := assertions.Type[service.ChannelMonitorScheduledRepository](t, repo)
	for _, mode := range []string{"expired before cadence", "expired after cadence", "legacy missing row", "nonfinite age"} {
		t.Run(mode, func(t *testing.T) {
			m := v1ConfigSyncMonitor()
			m.Name = "V1 crash " + mode
			require.NoError(t, repo.Create(t.Context(), m))
			m = readV1ClaimSnapshot(t, repo, m)
			first, err := claims.ClaimScheduledCheck(t.Context(), m, time.Minute, time.Hour)
			require.NoError(t, err)
			require.NotNil(t, first)
			now := time.Now().UTC().Truncate(time.Microsecond)
			due, expired := now.Add(time.Hour), now.Add(-time.Minute)
			if mode == "expired after cadence" {
				due = expired.Add(-time.Hour)
			}
			_, err = db.ExecContext(t.Context(), `UPDATE channel_monitor_probe_claims SET next_due_at=$2,lease_expires_at=$3 WHERE monitor_id=$1`, m.ID, due, expired)
			require.NoError(t, err)
			switch mode {
			case "legacy missing row":
				_, err = db.ExecContext(t.Context(), `DELETE FROM channel_monitor_probe_claims WHERE monitor_id=$1`, m.ID)
				require.NoError(t, err)
			case "nonfinite age":
				_, err = db.ExecContext(t.Context(), `UPDATE channel_monitor_probe_claims SET next_due_at='-infinity' WHERE monitor_id=$1`, m.ID)
				require.NoError(t, err)
			}
			second, err := claims.ClaimScheduledCheck(t.Context(), m, time.Minute, time.Hour)
			require.NoError(t, err)
			require.NotNil(t, second)
			require.True(t, second.Order.ReviewAt.IsZero(), "an expired claim alone is not a completed observation")
			switch mode {
			case "expired before cadence":
				require.Equal(t, expired, second.Order.DueAt)
			case "expired after cadence":
				require.Equal(t, due, second.Order.DueAt)
			default:
				require.True(t, second.Order.DueAt.IsZero(), "missing or damaged clocks stay neutral")
			}
			require.NoError(t, claims.ReleaseScheduledCheck(t.Context(), m.ID, second, false))
		})
	}
}

func TestChannelMonitorV1OrderMigrationRecovery(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	repo := NewChannelMonitorRepository(client, db)
	claims := assertions.Type[service.ChannelMonitorScheduledRepository](t, repo)
	m := v1ConfigSyncMonitor()
	require.NoError(t, repo.Create(t.Context(), m))
	m = readV1ClaimSnapshot(t, repo, m)
	prior, err := claims.ClaimScheduledCheck(t.Context(), m, time.Minute, time.Hour)
	require.NoError(t, err)
	require.NotNil(t, prior)
	_, err = db.ExecContext(t.Context(), `ALTER TABLE channel_monitor_probe_claims DROP CONSTRAINT channel_monitor_observation_revision_nonnegative,
 DROP COLUMN last_observation_revision`)
	require.NoError(t, err)
	finished, err := claims.FinishScheduledCheck(t.Context(), m.ID, prior, []*service.ChannelMonitorHistoryRow{{
		MonitorID: m.ID, Model: m.PrimaryModel, Status: service.MonitorStatusOperational, CheckedAt: time.Now()}})
	require.Error(t, err)
	require.False(t, finished)
	history, err := repo.ListHistory(t.Context(), m.ID, "", 10)
	require.NoError(t, err)
	require.Empty(t, history, "a failed provenance write must roll back both terminal history and freshness")
	require.Nil(t, readV1ClaimSnapshot(t, repo, m).LastCheckedAt)
	require.NoError(t, claims.ReleaseScheduledCheck(t.Context(), m.ID, prior, true))
	claim, err := claims.ClaimScheduledCheck(t.Context(), m, time.Minute, time.Hour)
	require.Error(t, err, "missing scheduling provenance schema must not issue a claim or silently bypass coordination")
	require.Nil(t, claim)
	var unclaimed bool
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT lease_id IS NULL FROM channel_monitor_probe_claims WHERE monitor_id=$1`, m.ID).Scan(&unclaimed))
	require.True(t, unclaimed)
	ddl, err := os.ReadFile("../../migrations/405_channel_monitor_observation_revision.sql")
	require.NoError(t, err)
	for range 2 {
		_, err = db.ExecContext(t.Context(), string(ddl))
		require.NoError(t, err)
	}
	_, err = db.ExecContext(t.Context(), `UPDATE channel_monitor_probe_claims SET last_observation_revision=-1 WHERE monitor_id=$1`, m.ID)
	require.Error(t, err)
	claim, err = claims.ClaimScheduledCheck(t.Context(), m, time.Minute, time.Hour)
	require.NoError(t, err)
	require.NotNil(t, claim)
	require.True(t, claim.Order.ReviewAt.IsZero(), "a migration replay does not certify historical observations")
	require.NoError(t, claims.ReleaseScheduledCheck(t.Context(), m.ID, claim, false))
	var downstream int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM usage_logs`).Scan(&downstream))
	require.Zero(t, downstream)
}

func readV1ClaimSnapshot(t *testing.T, repo service.ChannelMonitorRepository, m *service.ChannelMonitor) *service.ChannelMonitor {
	t.Helper()
	current, err := repo.GetByID(t.Context(), m.ID)
	require.NoError(t, err)
	return current
}

func TestChannelMonitorV1ScheduledClaimsPostgresBoundaries(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	repo := NewChannelMonitorRepository(client, db)
	claims := assertions.Type[service.ChannelMonitorScheduledRepository](t, repo)
	m := &service.ChannelMonitor{Name: "V1 claims", Provider: service.MonitorProviderOpenAI,
		APIMode: service.MonitorAPIModeChatCompletions, Endpoint: "https://example.com/tenant/v1", APIKey: "fixture-encrypted",
		PrimaryModel: "model-a", Enabled: true, IntervalSeconds: 60, ExtraHeaders: map[string]string{}}
	require.NoError(t, repo.Create(ctx, m))
	m = readV1ClaimSnapshot(t, repo, m)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var won []*service.ChannelMonitorScheduledClaim
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claim, err := claims.ClaimScheduledCheck(ctx, m, 2*time.Minute, time.Minute)
			if claim == nil {
				var wait *service.ChannelMonitorScheduledWait
				require.ErrorAs(t, err, &wait)
			} else {
				require.NoError(t, err)
			}
			if claim != nil {
				mu.Lock()
				won = append(won, claim)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	require.Len(t, won, 1)
	first := won[0]
	other := *m
	other.ID, other.Name = 0, "V1 independent monitor"
	require.NoError(t, repo.Create(ctx, &other))
	other = *readV1ClaimSnapshot(t, repo, &other)
	otherClaim, err := claims.ClaimScheduledCheck(ctx, &other, 2*time.Minute, 75*time.Second)
	require.NoError(t, err)
	require.NotNil(t, otherClaim, "one monitor's in-flight owner must not serialize independent monitors")
	require.InDelta(t, 75, otherClaim.NextDelay.Seconds(), 2)
	other.PrimaryModel = "model-b"
	require.NoError(t, repo.Update(ctx, &other))
	other.PrimaryModel = "model-a"
	require.NoError(t, repo.Update(ctx, &other))
	otherRenewed, err := claims.RenewScheduledCheck(ctx, other.ID, otherClaim, 2*time.Minute)
	require.NoError(t, err)
	require.False(t, otherRenewed, "A-to-B-to-A configuration saves must not resurrect the A owner's evidence")
	require.NoError(t, claims.ReleaseScheduledCheck(ctx, other.ID, otherClaim, false))
	require.NoError(t, repo.Delete(ctx, other.ID))
	before, err := repo.GetByID(ctx, m.ID)
	require.NoError(t, err)
	require.Nil(t, before.LastCheckedAt, "claiming is not freshness")
	renewed, err := claims.RenewScheduledCheck(ctx, m.ID, first, 2*time.Minute)
	require.NoError(t, err)
	require.True(t, renewed)
	old := time.Now().Add(-time.Hour)
	rows := []*service.ChannelMonitorHistoryRow{{MonitorID: m.ID, Model: "model-a", Status: service.MonitorStatusOperational, CheckedAt: old}}
	finished, err := claims.FinishScheduledCheck(ctx, m.ID, first, rows)
	require.NoError(t, err)
	require.True(t, finished)
	finished, err = claims.FinishScheduledCheck(ctx, m.ID, first, rows)
	require.NoError(t, err)
	require.False(t, finished, "a duplicate completion cannot duplicate history")
	after, err := repo.GetByID(ctx, m.ID)
	require.NoError(t, err)
	require.NotNil(t, after.LastCheckedAt)
	next, err := claims.ClaimScheduledCheck(ctx, after, 2*time.Minute, time.Minute)
	var wait *service.ChannelMonitorScheduledWait
	require.ErrorAs(t, err, &wait)
	require.Positive(t, wait.After)
	require.Nil(t, next, "quick completion or restart must preserve the shared due time")
	_, err = db.ExecContext(ctx, `UPDATE channel_monitor_probe_claims SET next_due_at=clock_timestamp()-interval '1 second' WHERE monitor_id=$1`, m.ID)
	require.NoError(t, err)
	second, err := claims.ClaimScheduledCheck(ctx, after, 2*time.Minute, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, second)
	require.NotEqual(t, first.ID, second.ID)
	require.Equal(t, first.ConfigurationKey, second.ConfigurationKey, "history and internal scope observations cannot change scheduling configuration")
	// A lease that expires inside the finish transaction must roll back both
	// newly inserted history and its freshness update, not just reject later work.
	_, err = db.ExecContext(ctx, `CREATE FUNCTION fixture_expire_v1_claim() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN UPDATE channel_monitor_probe_claims SET lease_expires_at=clock_timestamp()-interval '1 second'
 WHERE monitor_id=NEW.id; RETURN NEW; END $$;
 CREATE TRIGGER fixture_expire_v1 BEFORE UPDATE OF last_checked_at ON channel_monitors
 FOR EACH ROW EXECUTE FUNCTION fixture_expire_v1_claim()`)
	require.NoError(t, err)
	finished, err = claims.FinishScheduledCheck(ctx, m.ID, second, rows)
	require.NoError(t, err)
	require.False(t, finished)
	_, err = db.ExecContext(ctx, `DROP TRIGGER fixture_expire_v1 ON channel_monitors; DROP FUNCTION fixture_expire_v1_claim()`)
	require.NoError(t, err)
	still, err := repo.GetByID(ctx, m.ID)
	require.NoError(t, err)
	require.Equal(t, after.LastCheckedAt, still.LastCheckedAt)
	rolledBackHistory, err := repo.ListHistory(ctx, m.ID, "", 20)
	require.NoError(t, err)
	require.Len(t, rolledBackHistory, 1)
	require.NoError(t, claims.ReleaseScheduledCheck(ctx, m.ID, first, true))
	renewed, err = claims.RenewScheduledCheck(ctx, m.ID, second, 2*time.Minute)
	require.NoError(t, err)
	require.True(t, renewed, "stale owner must not release successor")
	// A committed model change supersedes a still-live claim; the old response
	// is fenced before its history or freshness transaction can commit.
	after.PrimaryModel = "model-b"
	require.NoError(t, repo.Update(ctx, after))
	after = readV1ClaimSnapshot(t, repo, after)
	renewed, err = claims.RenewScheduledCheck(ctx, m.ID, second, 2*time.Minute)
	require.NoError(t, err)
	require.False(t, renewed)
	third, err := claims.ClaimScheduledCheck(ctx, after, 2*time.Minute, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, third)
	require.NotEqual(t, second.ConfigurationKey, third.ConfigurationKey)
	finished, err = claims.FinishScheduledCheck(ctx, m.ID, second, rows)
	require.NoError(t, err)
	require.False(t, finished)
	require.NoError(t, claims.ReleaseScheduledCheck(ctx, m.ID, second, true))
	renewed, err = claims.RenewScheduledCheck(ctx, m.ID, third, 2*time.Minute)
	require.NoError(t, err)
	require.True(t, renewed)
	// Explicitly expire only this isolated fixture's lease, retaining its
	// future due time: crash recovery must wait for lease expiry, not an hour.
	_, err = db.ExecContext(ctx, `UPDATE channel_monitor_probe_claims SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE monitor_id=$1`, m.ID)
	require.NoError(t, err)
	renewed, err = claims.RenewScheduledCheck(ctx, m.ID, third, 2*time.Minute)
	require.NoError(t, err)
	require.False(t, renewed, "renew must not resurrect an expired claim")
	fourth, err := claims.ClaimScheduledCheck(ctx, after, 2*time.Minute, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, fourth)
	badRows := []*service.ChannelMonitorHistoryRow{{MonitorID: m.ID + 1}}
	finished, err = claims.FinishScheduledCheck(ctx, m.ID, fourth, badRows)
	require.Error(t, err)
	require.False(t, finished)
	require.NoError(t, claims.ReleaseScheduledCheck(ctx, m.ID, fourth, true))
	fifth, err := claims.ClaimScheduledCheck(ctx, after, 2*time.Minute, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, fifth, "cancel/drain permits the original task to recover immediately")
	_, err = db.ExecContext(ctx, `UPDATE channel_monitors SET enabled=false WHERE id=$1`, m.ID)
	require.NoError(t, err)
	finished, err = claims.FinishScheduledCheck(ctx, m.ID, fifth, rows)
	require.NoError(t, err)
	require.False(t, finished)
	history, err := repo.ListHistory(ctx, m.ID, "", 20)
	require.NoError(t, err)
	require.Len(t, history, 1, "only the first valid completion published history")
	require.NoError(t, repo.Delete(ctx, m.ID))
	var count int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM channel_monitor_probe_claims WHERE monitor_id=$1`, m.ID).Scan(&count))
	require.Zero(t, count, "monitor deletion must cascade private scheduling state")
}

func TestChannelMonitorV1ClaimMigrationRollbackPreservesData(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	repo := NewChannelMonitorRepository(client, db)
	m := &service.ChannelMonitor{Name: "V1 rollback", Provider: service.MonitorProviderOpenAI, APIMode: service.MonitorAPIModeChatCompletions,
		Endpoint: "https://example.com/v1", APIKey: "fixture-encrypted", PrimaryModel: "model", Enabled: true, IntervalSeconds: 60}
	require.NoError(t, repo.Create(ctx, m))
	m = readV1ClaimSnapshot(t, repo, m)
	require.NoError(t, repo.InsertHistoryBatch(ctx, []*service.ChannelMonitorHistoryRow{{MonitorID: m.ID, Model: "model", Status: service.MonitorStatusOperational, CheckedAt: time.Now()}}))
	before := func() string {
		t.Helper()
		var row string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(m)::text FROM channel_monitors m WHERE id=$1`, m.ID).Scan(&row))
		return row
	}()
	claim, err := assertions.Type[service.ChannelMonitorScheduledRepository](t, repo).ClaimScheduledCheck(ctx, m, 2*time.Minute, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claim)
	migration, err := os.ReadFile("../../migrations/351_channel_monitor_probe_claims.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(migration))
	require.NoError(t, err, "migration must be idempotent")
	_, err = db.ExecContext(ctx, v1ScheduleRevisionRollbackSQL)
	require.NoError(t, err, "drain and remove 352 triggers before reverting 351")
	_, err = db.ExecContext(ctx, `DROP TABLE channel_monitor_probe_claims`)
	require.NoError(t, err, "rollback applies only inside this task's disposable private database")
	var after string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(m)::text FROM channel_monitors m WHERE id=$1`, m.ID).Scan(&after))
	require.Equal(t, before, after)
	rows, err := repo.ListHistory(ctx, m.ID, "", 20)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	_, err = db.ExecContext(ctx, string(migration))
	require.NoError(t, err)
	revisionMigration, err := os.ReadFile("../../migrations/352_channel_monitor_schedule_revision.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(revisionMigration))
	require.NoError(t, err)
	observationMigration, err := os.ReadFile("../../migrations/405_channel_monitor_observation_revision.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(observationMigration))
	require.NoError(t, err)
	_, err = assertions.Type[service.ChannelMonitorScheduledRepository](t, repo).ClaimScheduledCheck(ctx, m, 2*time.Minute, time.Minute)
	require.NoError(t, err)
}

func TestChannelMonitorV1TemplateApplyInvalidatesOnlyOwnedClaims(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	templates := NewChannelMonitorRequestTemplateRepository(client, db)
	tpl := &service.ChannelMonitorRequestTemplate{Name: "V1 claim template", Provider: service.MonitorProviderOpenAI,
		APIMode: service.MonitorAPIModeChatCompletions, BodyOverrideMode: service.MonitorBodyOverrideModeOff,
		ExtraHeaders: map[string]string{"X-Fixture": "template"}}
	require.NoError(t, templates.Create(ctx, tpl))
	repo := NewChannelMonitorRepository(client, db)
	claims := assertions.Type[service.ChannelMonitorScheduledRepository](t, repo)
	linked := &service.ChannelMonitor{Name: "V1 linked", Provider: service.MonitorProviderOpenAI,
		APIMode: service.MonitorAPIModeChatCompletions, Endpoint: "https://example.com/v1", APIKey: "fixture-encrypted",
		PrimaryModel: "model", Enabled: true, IntervalSeconds: 60, TemplateID: &tpl.ID}
	require.NoError(t, repo.Create(ctx, linked))
	unrelated := *linked
	unrelated.ID, unrelated.TemplateID, unrelated.Name = 0, nil, "V1 unrelated"
	require.NoError(t, repo.Create(ctx, &unrelated))
	linked = readV1ClaimSnapshot(t, repo, linked)
	unrelated = *readV1ClaimSnapshot(t, repo, &unrelated)
	linkedClaim, err := claims.ClaimScheduledCheck(ctx, linked, 2*time.Minute, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, linkedClaim)
	unrelatedClaim, err := claims.ClaimScheduledCheck(ctx, &unrelated, 2*time.Minute, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, unrelatedClaim)
	ids := []int64{linked.ID, unrelated.ID}
	count, err := templates.ApplyToMonitors(ctx, tpl.ID, ids)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	owned, err := claims.RenewScheduledCheck(ctx, linked.ID, linkedClaim, 2*time.Minute)
	require.NoError(t, err)
	require.False(t, owned)
	owned, err = claims.RenewScheduledCheck(ctx, unrelated.ID, unrelatedClaim, 2*time.Minute)
	require.NoError(t, err)
	require.True(t, owned, "unrelated selected IDs must not lose their scheduling ownership")
	linked, err = repo.GetByID(ctx, linked.ID)
	require.NoError(t, err)
	newClaim, err := claims.ClaimScheduledCheck(ctx, linked, 2*time.Minute, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, newClaim)
	_, err = templates.ApplyToMonitors(ctx, tpl.ID, ids)
	require.NoError(t, err)
	owned, err = claims.RenewScheduledCheck(ctx, linked.ID, newClaim, 2*time.Minute)
	require.NoError(t, err)
	require.False(t, owned, "re-applying identical template values is a new original schedule generation")
}
