//go:build integration

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/service"
	testassert "github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/stretchr/testify/require"
)

func userLiveLoadSlotAuthority() *slots.Primary {
	accountLimit := NewRegionalSlotAuthority(integrationDB).Limit
	return &slots.Primary{DB: integrationDB, Limit: func(ctx context.Context, tx *sql.Tx, r slots.Resource) (int, error) {
		if r.Kind == "account" {
			return accountLimit(ctx, tx, r)
		}
		return 1, nil // User and downstream Key subjects are synthetic IDs.
	}}
}

func userLiveLoadRegionalCache(t *testing.T, local bool) *regionalConcurrencyCache {
	t.Helper()
	var p *slots.Primary
	var l *slots.Local
	if local {
		l = &slots.Local{DB: integrationDB, Region: fmt.Sprintf("user-load-%d", time.Now().UnixNano())}
	} else {
		p = userLiveLoadSlotAuthority()
	}
	base := NewConcurrencyCache(testRedis(t), 15, 30)
	cache, err := NewRegionalConcurrencyCache(base, p, l)
	require.NoError(t, err)
	return testassert.Type[*regionalConcurrencyCache](t, cache)
}

func newUserLiveLoadAccount(t *testing.T, limit int) int64 {
	t.Helper()
	var id int64
	require.NoError(t, integrationDB.QueryRow(`INSERT INTO accounts (name,platform,type,status,schedulable,concurrency)
VALUES ('user-live-load','openai','oauth','active',true,$1) RETURNING id`, limit).Scan(&id))
	t.Cleanup(func() {
		_, err := integrationDB.Exec(`DELETE FROM accounts WHERE id=$1`, id)
		require.NoError(t, err)
	})
	return id
}

func acquireUnlimitedLiveSource(t *testing.T, c *regionalConcurrencyCache, r *service.LiveLeaseTransferRequest) {
	t.Helper()
	id := newUserLiveLoadAccount(t, 0)
	request := fmt.Sprintf("ordinary-%d", id)
	ok, err := c.TrackAccountRequest(t.Context(), id, request, false, func() (bool, error) { return true, nil })
	require.NoError(t, err)
	require.True(t, ok)
	t.Cleanup(func() { require.NoError(t, c.ReleaseAccountSlot(context.Background(), id, request)) })
	r.AccountID, r.AccountRequestID = id, request
}

func acquireUserLiveLoadResource(t *testing.T, c *regionalConcurrencyCache, kind string, id int64, source string) {
	t.Helper()
	ctx := context.Background()
	if c.local != nil {
		now := slotGrantTime(t)
		g := slots.Grant{LeaseID: fmt.Sprintf("load-%s-%d", kind, id), Region: c.local.Region, Resource: slots.Resource{Kind: kind, ID: id}, Slots: 1, Revision: 1, IssuedAt: now, ExpiresAt: now.Add(time.Hour)}
		require.NoError(t, userLiveLoadSlotAuthority().Issue(ctx, g))
		require.NoError(t, c.local.Install(ctx, g))
	}
	ok, err := c.acquire(ctx, kind, id, source, 0)
	require.NoError(t, err)
	require.True(t, ok)
}

func assertUserLiveLoad(t *testing.T, c *regionalConcurrencyCache, id int64, expected int) {
	t.Helper()
	n, err := c.GetUserConcurrency(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, expected, n)
	loads, err := c.GetUsersLoadBatch(context.Background(), []service.UserWithConcurrency{{ID: id}})
	require.NoError(t, err)
	require.Equal(t, expected, loads[id].CurrentConcurrency)
}

func TestUserLiveLoadRegionalUnlimitedLifecycle(t *testing.T) {
	for _, local := range []bool{false, true} {
		t.Run(fmt.Sprintf("local=%t", local), func(t *testing.T) {
			ctx := context.Background()
			c := userLiveLoadRegionalCache(t, local)
			id := time.Now().UnixNano()
			svc := service.NewConcurrencyService(c)
			slot, err := svc.AcquireUserSlot(ctx, id, 0)
			require.NoError(t, err)
			require.True(t, slot.Acquired)
			assertUserLiveLoad(t, c, id, 1)
			r := service.LiveLeaseTransferRequest{AccountID: newUserLiveLoadAccount(t, 1), AccountMax: 1, AccountRequestID: "account", UserID: id, APIKeyID: id, APIKeyMax: 1, KeyRequestID: "key", UserRequestID: slot.RequestID, LeaseID: fmt.Sprint(id)}
			acquireUserLiveLoadResource(t, c, "account", r.AccountID, r.AccountRequestID)
			acquireUserLiveLoadResource(t, c, "api_key", id, r.KeyRequestID)
			for range 2 {
				ok, err := c.AcquireLiveLeaseTransferring(ctx, r, nil)
				require.NoError(t, err)
				require.True(t, ok)
				assertUserLiveLoad(t, c, id, 1)
			}
			slot.ReleaseFunc() // SDP returns; the call is still active.
			slot.ReleaseFunc()
			require.NoError(t, c.ReleaseAccountSlot(ctx, r.AccountID, r.AccountRequestID))
			require.NoError(t, c.ReleaseAPIKeySlot(ctx, id, r.KeyRequestID))
			ok, err := c.AcquireAPIKeySlot(ctx, id, 1, "extra-key")
			require.NoError(t, err)
			require.False(t, ok, "the positive key budget remains occupied by Live")
			assertUserLiveLoad(t, c, id, 1)
			next := r
			next.ReplacedAccountID = r.AccountID
			next.AccountID = newUserLiveLoadAccount(t, 1)
			next.AccountRequestID = "next-account"
			next.UserRequestID = "" // Migration must retain the joint identity.
			acquireUserLiveLoadResource(t, c, "account", next.AccountID, next.AccountRequestID)
			ok, err = c.MigrateLiveLeaseAccount(ctx, next)
			require.NoError(t, err)
			require.True(t, ok)
			require.ErrorIs(t, c.ReleaseLiveLease(ctx, r.AccountID, id, id, r.LeaseID), slots.ErrConflict)
			assertUserLiveLoad(t, c, id, 1)
			require.NoError(t, c.ReleaseLiveLeaseAccount(ctx, next.AccountID, r.LeaseID))
			ok, err = c.RefreshLiveLease(ctx, next.AccountID, id, id, r.LeaseID)
			require.NoError(t, err)
			require.False(t, ok, "the account member has already left")
			ok, err = c.MigrateLiveLeaseAccount(ctx, next)
			require.ErrorIs(t, err, service.ErrLiveLeaseTransferFenced)
			require.False(t, ok, "a replay must not restore the released account")
			assertUserLiveLoad(t, c, id, 1)
			for range 2 {
				require.NoError(t, c.ReleaseLiveLease(ctx, next.AccountID, id, id, r.LeaseID))
				assertUserLiveLoad(t, c, id, 0)
			}
			// Statistics never create user budget holders or consume local grants.
			n, err := c.count(ctx, "user", id)
			require.NoError(t, err)
			require.Zero(t, n)
		})
	}
}

func TestUserLiveLoadRegionalDetachFencesEarlierMigration(t *testing.T) {
	for _, local := range []bool{false, true} {
		t.Run(fmt.Sprintf("local=%t", local), func(t *testing.T) {
			c := userLiveLoadRegionalCache(t, local)
			ctx := t.Context()
			a, slot := userLiveLoadUnlimitedRequest(t, c)
			defer slot.ReleaseFunc()
			b, d := a, a
			acquireUnlimitedLiveSource(t, c, &b)
			b.ReplacedAccountID = a.AccountID
			acquireUnlimitedLiveSource(t, c, &d)
			d.ReplacedAccountID = b.AccountID
			ok, err := c.AcquireLiveLeaseTransferring(ctx, a, nil)
			require.NoError(t, err)
			require.True(t, ok)
			for _, next := range []service.LiveLeaseTransferRequest{b, d} {
				require.NoError(t, c.ReleaseLiveLeaseAccount(ctx, next.ReplacedAccountID, a.LeaseID))
				ok, err = c.MigrateLiveLeaseAccount(ctx, next)
				require.NoError(t, err)
				require.True(t, ok)
			}
			require.ErrorIs(t, c.AbortLiveLeaseTransfer(ctx, b), slots.ErrConflict)
			require.NoError(t, c.ReleaseLiveLeaseAccount(ctx, d.AccountID, a.LeaseID))
			ok, err = c.MigrateLiveLeaseAccount(ctx, b)
			require.ErrorIs(t, err, service.ErrLiveLeaseSourceLost)
			require.False(t, ok)
			// Unknown migration commit: an abort for the current outgoing edge
			// must clean up even if the new owner never became visible.
			next := d
			acquireUnlimitedLiveSource(t, c, &next)
			next.ReplacedAccountID = d.AccountID
			require.NoError(t, c.AbortLiveLeaseTransfer(ctx, next))
			slot.ReleaseFunc()
			assertUserLiveLoad(t, c, a.UserID, 0)
		})
	}
}

func TestUserLiveLoadRegionalRetryGapRecovery(t *testing.T) {
	for _, migrate := range []bool{false, true} {
		t.Run(fmt.Sprintf("migrated=%t", migrate), func(t *testing.T) {
			ctx := t.Context()
			c := userLiveLoadRegionalCache(t, true)
			id := time.Now().UnixNano()
			r := service.LiveLeaseTransferRequest{LeaseID: fmt.Sprint(id),
				UserID: id, UserMax: 1, UserRequestID: "user", APIKeyID: id, APIKeyMax: 1, KeyRequestID: "key"}
			acquireUnlimitedLiveSource(t, c, &r)
			acquireUserLiveLoadResource(t, c, "user", id, r.UserRequestID)
			acquireUserLiveLoadResource(t, c, "api_key", id, r.KeyRequestID)
			ok, err := c.AcquireLiveLeaseTransferring(ctx, r, nil)
			require.NoError(t, err)
			require.True(t, ok)
			require.NoError(t, c.ReleaseLiveLeaseAccount(ctx, r.AccountID, r.LeaseID))
			require.NoError(t, c.ReleaseLiveLeaseAccount(ctx, r.AccountID, r.LeaseID))
			other, err := NewRegionalConcurrencyCache(c.ConcurrencyCache, nil, c.local)
			require.NoError(t, err)
			worker := other.(*regionalConcurrencyCache)
			require.NoError(t, worker.recoverLiveMedia(ctx))
			assertUserLiveLoad(t, c, id, 1)
			if migrate {
				next := service.LiveLeaseTransferRequest{ReplacedAccountID: r.AccountID, UserID: id, APIKeyID: id, LeaseID: r.LeaseID}
				acquireUnlimitedLiveSource(t, c, &next)
				ok, err = c.MigrateLiveLeaseAccount(ctx, next)
				require.NoError(t, err)
				require.True(t, ok)
				require.ErrorIs(t, worker.finishLive(ctx, r, liveMediaReplay), slots.ErrConflict, "stale worker must not reclaim a new account")
				r = next
			}
			result, err := integrationDB.ExecContext(ctx, `UPDATE regional_live_media_receipts SET retry_at=now() WHERE region_id=$1 AND lease_id=$2 AND retry_at>now()`, c.region(), r.LeaseID)
			require.NoError(t, err)
			count, err := result.RowsAffected()
			require.NoError(t, err)
			if migrate {
				require.Zero(t, count, "migration must cancel recovery in the same transaction")
			} else {
				require.EqualValues(t, 1, count, "detached foreground has a recovery deadline")
			}
			require.NoError(t, worker.recoverLiveMedia(ctx))
			if migrate {
				assertUserLiveLoad(t, c, id, 1)
				require.NoError(t, c.ReleaseLiveLease(ctx, r.AccountID, id, id, r.LeaseID))
			}
			assertUserLiveLoad(t, c, id, 0)
			n, err := c.count(ctx, "api_key", id)
			require.NoError(t, err)
			require.Zero(t, n)
		})
	}
}

func TestUserLiveLoadRegionalConfirmedMediaSurvivesRestart(t *testing.T) {
	ctx := t.Context()
	c := userLiveLoadRegionalCache(t, true)
	r, slot := userLiveLoadUnlimitedRequest(t, c)
	defer slot.ReleaseFunc()
	ok, err := c.AcquireLiveLeaseTransferring(ctx, r, nil)
	require.NoError(t, err)
	require.True(t, ok)
	call := &service.LiveCallRecord{MediaAuthority: c.LiveMediaAuthority(), AccountID: r.AccountID, UserID: r.UserID, APIKeyID: r.APIKeyID, LeaseID: r.LeaseID}
	require.NoError(t, c.FinishLiveMedia(ctx, call, false))
	pending := func() bool {
		var held bool
		err := integrationDB.QueryRowContext(ctx, `SELECT identity ? '_media_unconfirmed' FROM regional_live_handoffs
 WHERE region_id=$1 AND lease_id=$2`, c.region(), r.LeaseID).Scan(&held)
		return err != nil || held
	}
	require.True(t, pending())
	lock, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = lock.Rollback() }()
	_, err = lock.ExecContext(ctx, `SELECT 1 FROM regional_live_handoffs WHERE region_id=$1 AND lease_id=$2 FOR UPDATE`, c.region(), r.LeaseID)
	require.NoError(t, err)
	short, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stop()
	require.Error(t, c.FinishLiveMedia(short, call, true))
	require.ErrorIs(t, short.Err(), context.DeadlineExceeded)
	require.True(t, pending())
	require.NoError(t, lock.Rollback())

	// No second event: a new runtime using a single connection must finish it.
	db, err := sql.Open("postgres", integrationPostgresDSN)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	db.SetMaxOpenConns(1)
	other, err := NewRegionalConcurrencyCache(c.ConcurrencyCache, nil, &slots.Local{DB: db, Region: c.region()})
	require.NoError(t, err)
	restarted := other.(*regionalConcurrencyCache)
	restarted.runtimeConfig = &RegionalConcurrencyRuntimeConfig{Mode: "regional", Region: c.region()}
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); restarted.RunRegionalRuntime(run) }()
	defer func() { cancel(); <-done }()
	require.Eventually(t, func() bool { return !pending() }, 2*time.Second, 20*time.Millisecond)
	assertUserLiveLoad(t, c, r.UserID, 0)
}

func TestUserLiveLoadRegionalUnknownMediaSlowOwner(t *testing.T) {
	ctx := t.Context()
	c := userLiveLoadRegionalCache(t, true)
	// Force the foreground to leave two pending closes for a replacement
	// worker. The first handoff remains locked throughout the first pass.
	queue := func() (service.LiveLeaseTransferRequest, *sql.Tx) {
		t.Helper()
		id := time.Now().UnixNano()
		r := service.LiveLeaseTransferRequest{LeaseID: fmt.Sprint(id),
			UserID: id, UserMax: 1, UserRequestID: "u", APIKeyID: id, APIKeyMax: 1, KeyRequestID: "k"}
		acquireUnlimitedLiveSource(t, c, &r)
		acquireUserLiveLoadResource(t, c, "user", id, r.UserRequestID)
		acquireUserLiveLoadResource(t, c, "api_key", id, r.KeyRequestID)
		ok, err := c.AcquireLiveLeaseTransferring(ctx, r, nil)
		require.NoError(t, err)
		require.True(t, ok)
		require.ErrorIs(t, c.finishLive(ctx, r, liveMediaReplay), sql.ErrNoRows, "no receipt cannot close an active lease")
		lock, err := integrationDB.BeginTx(ctx, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = lock.Rollback() })
		_, err = lock.ExecContext(ctx, `SELECT 1 FROM regional_live_handoffs WHERE region_id=$1 AND lease_id=$2 FOR UPDATE`, c.region(), r.LeaseID)
		require.NoError(t, err)
		short, stop := context.WithTimeout(ctx, 250*time.Millisecond)
		defer stop()
		call := &service.LiveCallRecord{MediaAuthority: c.LiveMediaAuthority(), AccountID: r.AccountID, UserID: id, APIKeyID: id, LeaseID: r.LeaseID}
		require.Error(t, c.FinishLiveMedia(short, call, false))
		require.ErrorIs(t, short.Err(), context.DeadlineExceeded)
		return r, lock
	}
	first, blocked := queue()
	second, ready := queue()
	require.NoError(t, ready.Rollback())
	db, err := sql.Open("postgres", integrationPostgresDSN)
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	db.SetMaxOpenConns(1)
	other, err := NewRegionalConcurrencyCache(c.ConcurrencyCache, nil, &slots.Local{DB: db, Region: c.region()})
	require.NoError(t, err)
	worker := other.(*regionalConcurrencyCache)
	pass, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	require.Error(t, worker.recoverLiveMedia(pass))
	require.NoError(t, pass.Err(), "one blocked handoff must not exhaust the batch")
	assertUserLiveLoad(t, c, first.UserID, 1)
	assertUserLiveLoad(t, c, second.UserID, 0)
	require.NoError(t, blocked.Rollback())
	// Simulate the next due time, not a second client event.
	res, err := db.ExecContext(ctx, `UPDATE regional_live_media_receipts SET retry_at=now() WHERE region_id=$1 AND lease_id=$2 AND retry_at>now()`, c.region(), first.LeaseID)
	require.NoError(t, err)
	n, err := res.RowsAffected()
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	require.NoError(t, worker.recoverLiveMedia(ctx))
	for _, r := range []service.LiveLeaseTransferRequest{first, second} {
		assertUserLiveLoad(t, c, r.UserID, 0)
		n, err := c.count(ctx, "api_key", r.APIKeyID)
		require.NoError(t, err)
		require.Zero(t, n)
		require.NoError(t, c.finishLive(ctx, r, liveMediaReplay), "a concurrent consumer already won")
		var unknown bool
		require.NoError(t, db.QueryRowContext(ctx, `SELECT state='closed' AND identity ? '_media_unconfirmed' FROM regional_live_handoffs WHERE region_id=$1 AND lease_id=$2`, c.region(), r.LeaseID).Scan(&unknown))
		require.True(t, unknown)
		call := &service.LiveCallRecord{MediaAuthority: c.LiveMediaAuthority(), AccountID: r.AccountID, UserID: r.UserID, APIKeyID: r.APIKeyID, LeaseID: r.LeaseID}
		require.NoError(t, c.FinishLiveMedia(ctx, call, true))
		require.NoError(t, c.FinishLiveMedia(ctx, call, false))
		require.NoError(t, db.QueryRowContext(ctx, `SELECT identity ? '_media_unconfirmed' FROM regional_live_handoffs WHERE region_id=$1 AND lease_id=$2`, c.region(), r.LeaseID).Scan(&unknown))
		require.False(t, unknown, "late local close must not revive a confirmed hold")
	}
}

func TestUserLiveLoadRegionalMediaKeyRecovery(t *testing.T) {
	for _, mode := range []string{"primary", "regional"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("SUB2API_REGIONAL_TEST_DSN", integrationPostgresDSN)
			ctx := t.Context()
			rdb := regionalKeyRedis(t)
			cfg := upstreamKeyTestConfig(1, 2)
			cfg.Gateway.UpstreamKeyConcurrency.Limits[config.UpstreamKeyFingerprint("second-fixture")] = 2
			c := regionalAsyncVideoAuthority(t, cfg, rdb, mode)
			upstream := liveKeyTestUpstream(t, cfg, rdb, c)
			req := httptest.NewRequest(http.MethodPost, "http://fixture/v1/realtime/calls", nil)
			req.Header.Set("Authorization", "Bearer supplier-fixture")
			req.Header.Set("X-Api-Key", "second-fixture")
			call := &service.LiveCallRecord{MediaAuthority: c.LiveMediaAuthority(), AccountID: 1, UserID: 2, APIKeyID: 3, LeaseID: "replay"}
			db := c.database()
			_, err := db.ExecContext(ctx, `INSERT INTO regional_live_handoffs(region_id,lease_id,identity,state)
 SELECT $1,id,jsonb_build_object('AccountID',1,'UserID',2,'APIKeyID',3,'LeaseID',id),'active'
 FROM unnest(ARRAY['replay','reject','retry']) id`, c.region())
			require.NoError(t, err)
			other, err := upstream.AcquirePersistentUpstreamKeySlots(ctx, req)
			require.NoError(t, err)
			require.Len(t, other.Resources, 2)
			defer func() { require.NoError(t, upstream.ReleasePersistentUpstreamKeySlots(context.Background(), other)) }()
			table := "regional_primary_slots"
			if c.local != nil {
				table = "regional_local_slots"
			}
			second := max(other.Resources[0].ResourceID, other.Resources[1].ResourceID)
			// Abort after taking the first member. Both its budget and the
			// handoff must roll back without any compensating client request.
			_, err = db.ExecContext(ctx, fmt.Sprintf(`CREATE FUNCTION fail_second() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'second member'; END $$;
 CREATE TRIGGER fail_second BEFORE INSERT ON %s FOR EACH ROW WHEN (NEW.resource_id=%d) EXECUTE FUNCTION fail_second()`, table, second))
			require.NoError(t, err)
			acquire := func(r *service.LiveCallRecord) (*service.PersistentUpstreamKeyLease, error) {
				return upstream.AcquirePersistentUpstreamKeySlots(service.WithLiveMediaKeyOwner(ctx, r), req)
			}
			_, err = acquire(call)
			require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy)
			var members int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM `+table+` WHERE kind='upstream_key' AND NOT released`).Scan(&members))
			require.Equal(t, 2, members, "only the other call remains")
			_, err = db.ExecContext(ctx, `DROP TRIGGER fail_second ON `+table)
			require.NoError(t, err)
			call.UpstreamKeyLease, err = acquire(call)
			require.NoError(t, err)
			require.Len(t, call.UpstreamKeyLease.Resources, 2)
			_, err = acquire(call)
			require.ErrorIs(t, err, slots.ErrConflict)
			require.ErrorIs(t, c.ReleaseLiveLeaseAccount(ctx, call.AccountID, call.LeaseID), slots.ErrConflict)
			require.ErrorIs(t, c.ReleaseLiveLease(ctx, call.AccountID, call.UserID, call.APIKeyID, call.LeaseID), slots.ErrConflict)
			wrong := *call
			wrong.MediaAuthority = "regional:local:another"
			require.ErrorIs(t, c.FinishLiveMedia(ctx, &wrong, true), slots.ErrConflict)
			wrong = *call
			wrong.UpstreamKeyLease = other
			require.ErrorIs(t, c.FinishLiveMedia(ctx, &wrong, true), slots.ErrConflict, "another member cannot own the first confirmation")
			require.NoError(t, upstream.CheckPersistentUpstreamKeySlots(ctx, other))
			wrong = *call
			wrong.AccountID++
			require.ErrorIs(t, c.FinishLiveMedia(ctx, &wrong, true), slots.ErrConflict)
			require.NoError(t, c.FinishLiveMedia(ctx, call, false))
			require.NoError(t, upstream.CheckPersistentUpstreamKeySlots(ctx, call.UpstreamKeyLease))
			wrong = *call
			wrong.UpstreamKeyLease = other
			require.ErrorIs(t, c.FinishLiveMedia(ctx, &wrong, true), slots.ErrConflict, "wrong member must not block the valid receipt")
			lock, err := c.database().BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = lock.Rollback() }()
			res := call.UpstreamKeyLease.Resources
			var locked int64
			require.NoError(t, lock.QueryRowContext(ctx, `SELECT resource_id FROM regional_slot_budgets WHERE kind='upstream_key' AND resource_id=$1 FOR UPDATE`, max(res[0].ResourceID, res[1].ResourceID)).Scan(&locked))
			short, stop := context.WithTimeout(ctx, 300*time.Millisecond)
			defer stop()
			require.Error(t, c.FinishLiveMedia(short, call, true))
			require.ErrorIs(t, short.Err(), context.DeadlineExceeded)
			require.NoError(t, lock.Rollback())
			require.NoError(t, upstream.CheckPersistentUpstreamKeySlots(ctx, call.UpstreamKeyLease), "no partial release")
			wrong = *call
			wrong.UpstreamKeyLease = other
			require.ErrorIs(t, c.FinishLiveMedia(ctx, &wrong, true), slots.ErrConflict, "never replace a queued receipt")
			// In this test's private schema only, make the second update slow
			// without lock contention. A lock timeout is not a work deadline.
			_, err = c.database().ExecContext(ctx, fmt.Sprintf(`CREATE FUNCTION slow_media_release() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN PERFORM pg_sleep(0.25); RETURN NEW; END $$;
 CREATE TRIGGER slow_media BEFORE UPDATE OF released ON %s FOR EACH ROW
 WHEN (NEW.resource_id=%d AND NEW.released) EXECUTE FUNCTION slow_media_release()`, table, locked))
			require.NoError(t, err)
			restarted, err := NewRegionalConcurrencyCache(c.ConcurrencyCache, c.primary, c.local)
			require.NoError(t, err)
			require.NoError(t, restarted.(*regionalConcurrencyCache).recoverLiveMedia(ctx))
			require.ErrorIs(t, upstream.CheckPersistentUpstreamKeySlots(ctx, call.UpstreamKeyLease), service.ErrUpstreamKeyLease)
			require.NoError(t, c.FinishLiveMedia(ctx, call, true))
			require.NoError(t, c.FinishLiveMedia(ctx, &wrong, true), "already finalized, no new owner")
			require.NoError(t, upstream.CheckPersistentUpstreamKeySlots(ctx, other), "late duplicate must not release another member")
			// The same two Keys back a refusal. Lock the second budget and
			// restart after the foreground timeout. Do not retry the SDP.
			denied := *call
			denied.LeaseID = "reject"
			denied.UpstreamKeyLease, err = acquire(&denied)
			require.NoError(t, err)
			block, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = block.Rollback() }()
			require.NoError(t, block.QueryRowContext(ctx, `SELECT resource_id FROM regional_slot_budgets WHERE kind='upstream_key' AND resource_id=$1 FOR UPDATE`, second).Scan(&locked))
			short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
			defer cancel()
			require.Error(t, c.RejectLiveMediaKey(short, &denied))
			require.ErrorIs(t, short.Err(), context.DeadlineExceeded)
			require.NoError(t, block.Rollback())
			require.NoError(t, upstream.CheckPersistentUpstreamKeySlots(ctx, denied.UpstreamKeyLease))
			require.NoError(t, restarted.(*regionalConcurrencyCache).recoverLiveMedia(ctx))
			require.NoError(t, upstream.CheckPersistentUpstreamKeySlots(ctx, denied.UpstreamKeyLease), "a running foreground gets its full single-release window")
			require.NoError(t, checkLiveMediaWrite(db.ExecContext(ctx, `UPDATE regional_live_media_receipts SET retry_at=now() WHERE region_id=$1 AND lease_id=$2 AND retry_at>now()`, c.region(), denied.LeaseID)))
			require.NoError(t, restarted.(*regionalConcurrencyCache).recoverLiveMedia(ctx))
			require.ErrorIs(t, upstream.CheckPersistentUpstreamKeySlots(ctx, denied.UpstreamKeyLease), service.ErrUpstreamKeyLease)
			require.NoError(t, upstream.CheckPersistentUpstreamKeySlots(ctx, other))
			var ended bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT state='closed' AND NOT (identity ? '_media_key' OR identity ? '_media_unconfirmed') FROM regional_live_handoffs WHERE region_id=$1 AND lease_id=$2`, c.region(), denied.LeaseID).Scan(&ended))
			require.True(t, ended)
			denied.LeaseID = "retry"
			denied.UpstreamKeyLease, err = acquire(&denied)
			require.NoError(t, err)
			require.NoError(t, c.RejectLiveMediaKey(ctx, &denied))
			var detached bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT state='active' AND identity ? '_account_released' AND NOT (identity ? '_media_key') FROM regional_live_handoffs WHERE region_id=$1 AND lease_id=$2`, c.region(), denied.LeaseID).Scan(&detached))
			require.True(t, detached, "only an acknowledged foreground refusal retains the joint seats")
			require.NoError(t, c.ReleaseLiveLease(ctx, denied.AccountID, denied.UserID, denied.APIKeyID, denied.LeaseID))
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM `+table+` WHERE kind='upstream_key' AND NOT released`).Scan(&members))
			require.Equal(t, 2, members)
			var pending int
			require.NoError(t, c.database().QueryRowContext(ctx, `SELECT count(*) FROM regional_live_media_receipts`).Scan(&pending))
			require.Zero(t, pending)
		})
	}
}

func TestUserLiveLoadRegionalTransferUsesRenewedGrant(t *testing.T) {
	ctx := t.Context()
	p, _, g := slotLeaseFixture(t)
	c := userLiveLoadRegionalCache(t, true)
	g.Region = c.region()
	g.ExpiresAt = g.IssuedAt.Add(2 * time.Second)
	local := c.local
	require.NoError(t, p.Issue(ctx, g))
	require.NoError(t, local.Install(ctx, g))
	r := service.LiveLeaseTransferRequest{UserID: g.Resource.ID,
		UserMax: 1, UserRequestID: "user", APIKeyID: time.Now().UnixNano(), LeaseID: g.LeaseID}
	acquireUnlimitedLiveSource(t, c, &r)
	ok, err := local.Acquire(ctx, g.LeaseID, r.UserRequestID)
	require.NoError(t, err)
	require.True(t, ok)
	firstExpiry := g.ExpiresAt
	g.Revision++
	g.ExpiresAt = g.ExpiresAt.Add(time.Hour)
	require.NoError(t, p.Renew(ctx, g))
	// An expired local token may be replaced by an already authorized renewal.
	_, err = integrationDB.ExecContext(ctx, `SELECT pg_sleep(GREATEST(0,EXTRACT(EPOCH FROM ($1::timestamptz - clock_timestamp()))))`, firstExpiry)
	require.NoError(t, err)
	ok, err = c.AcquireLiveLeaseTransferring(ctx, r, nil)
	require.ErrorIs(t, err, service.ErrLiveLeaseSourceLost)
	require.False(t, ok)
	require.NoError(t, local.Install(ctx, g))
	ok, err = c.AcquireLiveLeaseTransferring(ctx, r, nil)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, p.BeginDrain(ctx, g.Region, g.LeaseID))
	require.NoError(t, local.Drain(ctx, g.LeaseID))
	ok, err = c.RefreshLiveLease(ctx, r.AccountID, r.UserID, r.APIKeyID, r.LeaseID)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, c.ReleaseLiveLease(ctx, r.AccountID, r.UserID, r.APIKeyID, r.LeaseID))
	receipt, err := local.Close(ctx, g.LeaseID)
	require.NoError(t, err)
	require.Equal(t, g.Revision, receipt.Revision)
	require.NoError(t, p.Close(ctx, g.Region, receipt))
}

func TestUserLiveLoadRegionalDrainingUserBlocksNewHandoffsOnly(t *testing.T) {
	for _, migrate := range []bool{false, true} {
		t.Run(fmt.Sprintf("migrate=%t", migrate), func(t *testing.T) {
			ctx := t.Context()
			c := userLiveLoadRegionalCache(t, true)
			id := time.Now().UnixNano()
			r := service.LiveLeaseTransferRequest{
				AccountID: newUserLiveLoadAccount(t, 1), AccountMax: 1, AccountRequestID: "account",
				APIKeyID: id, APIKeyMax: 1, KeyRequestID: "key", UserID: id, UserMax: 1, UserRequestID: "user", LeaseID: fmt.Sprint(id),
			}
			for _, m := range liveMembers(r) {
				acquireUserLiveLoadResource(t, c, m.Resource.Kind, m.Resource.ID, m.Source)
			}
			if migrate {
				ok, err := c.AcquireLiveLeaseTransferring(ctx, r, nil)
				require.NoError(t, err)
				require.True(t, ok)
			}
			grant := fmt.Sprintf("load-user-%d", id)
			require.NoError(t, c.local.Drain(ctx, grant))
			ok, err := c.AcquireLiveLeaseTransferring(ctx, r, func() { t.Fatal("rejection or replay must not pause the Key") })
			if migrate {
				require.NoError(t, err)
				require.True(t, ok, "a completed transfer remains idempotent")
				next := service.LiveLeaseTransferRequest{AccountID: newUserLiveLoadAccount(t, 1), AccountMax: 1, AccountRequestID: "next",
					ReplacedAccountID: r.AccountID, LeaseID: r.LeaseID, UserID: id, APIKeyID: id}
				acquireUserLiveLoadResource(t, c, "account", next.AccountID, next.AccountRequestID)
				ok, err = c.MigrateLiveLeaseAccount(ctx, next)
				require.NoError(t, c.ReleaseAccountSlot(ctx, next.AccountID, next.AccountRequestID))
			}
			require.ErrorIs(t, err, service.ErrLiveLeaseSourceLost)
			require.False(t, ok)
			for _, m := range liveMembers(r) {
				source := m.Source
				if migrate {
					source = "live:" + r.LeaseID
				}
				held, err := c.local.Held(ctx, m.Resource, source)
				require.NoError(t, err)
				require.True(t, held, "original %s must stay with its owner", m.Resource.Kind)
			}
			_, err = c.local.Close(ctx, grant)
			require.ErrorIs(t, err, slots.ErrUnavailable)
			require.NoError(t, c.AbortLiveLeaseTransfer(ctx, r))
			_, err = c.local.Close(ctx, grant)
			require.NoError(t, err)
		})
	}
}

func TestUserLiveLoadRegionalFailureCancellationAndFailOpen(t *testing.T) {
	for _, local := range []bool{false, true} {
		t.Run(fmt.Sprintf("local=%t", local), func(t *testing.T) {
			ctx := context.Background()
			c := userLiveLoadRegionalCache(t, local)
			id := time.Now().UnixNano()
			svc := service.NewConcurrencyService(c)
			slot, err := svc.AcquireUserSlot(ctx, id, 0)
			require.NoError(t, err)
			r := service.LiveLeaseTransferRequest{AccountID: newUserLiveLoadAccount(t, 1), AccountMax: 1, AccountRequestID: "missing", UserID: id, APIKeyID: id, UserRequestID: slot.RequestID, LeaseID: fmt.Sprint(id)}
			ok, err := c.AcquireLiveLeaseTransferring(ctx, r, nil)
			require.ErrorIs(t, err, service.ErrLiveLeaseSourceLost)
			require.False(t, ok)
			assertUserLiveLoad(t, c, id, 1)
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			_, err = c.AcquireLiveLeaseTransferring(cancelled, r, nil)
			require.Error(t, err)
			slot.ReleaseFunc()
			assertUserLiveLoad(t, c, id, 0)
			acquireUnlimitedLiveSource(t, c, &r)
			r.AccountMax = 0
			r.LeaseID += "-abort"
			abortSlot, err := svc.AcquireUserSlot(ctx, id, 0)
			require.NoError(t, err)
			r.UserRequestID = abortSlot.RequestID
			ok, err = c.AcquireLiveLeaseTransferring(ctx, r, nil)
			require.NoError(t, err)
			require.True(t, ok)
			assertUserLiveLoad(t, c, id, 1)
			for range 2 {
				require.NoError(t, c.AbortLiveLeaseTransfer(ctx, r))
				assertUserLiveLoad(t, c, id, 0)
			}
			abortSlot.ReleaseFunc()
			assertUserLiveLoad(t, c, id, 0)
			_, err = c.AcquireLiveLeaseTransferring(ctx, r, nil)
			require.ErrorIs(t, err, service.ErrLiveLeaseTransferFenced)
			// A failed tracking write must not prevent SQL Live admission, and a
			// failed read must report unavailable rather than manufacture zero.
			base, baseOK := c.ConcurrencyCache.(*concurrencyCache)
			require.True(t, baseOK)
			require.NoError(t, base.rdb.Close())
			untracked, err := svc.AcquireUserSlot(ctx, id, 0)
			require.NoError(t, err)
			require.True(t, untracked.Acquired)
			r.LeaseID += "-offline"
			acquireUnlimitedLiveSource(t, c, &r)
			r.UserRequestID = untracked.RequestID
			ok, err = c.AcquireLiveLeaseTransferring(ctx, r, nil)
			require.NoError(t, err)
			require.True(t, ok)
			_, err = c.GetUsersLoadBatch(ctx, []service.UserWithConcurrency{{ID: id}})
			require.Error(t, err)
			untracked.ReleaseFunc()
			require.NoError(t, c.ReleaseLiveLease(ctx, r.AccountID, id, id, r.LeaseID))
		})
	}
}
