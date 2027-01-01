//go:build integration

package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/regional"
	"github.com/Wei-Shaw/sub2api/internal/regional/control"
	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestRegionalAdmissionCancellationFencesLateAcquire(t *testing.T) {
	ctx := context.Background()
	p, l, g := slotLeaseFixture(t)
	require.NoError(t, p.Issue(ctx, g))
	require.NoError(t, l.Install(ctx, g))
	require.NoError(t, p.Release(ctx, g.Resource, "late"))
	ok, err := p.Acquire(ctx, g.Resource, "late", 0)
	require.NoError(t, err)
	require.False(t, ok)
	require.NoError(t, l.ReleaseResource(ctx, g.Resource, "late"))
	ok, err = l.AcquireResource(ctx, g.Resource, "late", 0)
	require.NoError(t, err)
	require.False(t, ok)
}
func regionalAdmissionCache(t *testing.T) *regionalConcurrencyCache {
	t.Helper()
	p := &slots.Primary{DB: integrationDB, Limit: func(context.Context, *sql.Tx, slots.Resource) (int, error) { return 1, nil }}
	cache, err := NewRegionalConcurrencyCache(NewConcurrencyCache(testRedis(t), 15, 30), p, nil)
	require.NoError(t, err)
	return assertions.Type[*regionalConcurrencyCache](t, cache)
}
func TestRegionalAdmissionFIFOAtomicCancelAndReplay(t *testing.T) {
	ctx := context.Background()
	c := regionalAdmissionCache(t)
	id := time.Now().UnixNano()
	ok, now, err := c.AcquireAPIKeySlotWithTime(ctx, id, 1, "active")
	require.NoError(t, err)
	require.True(t, ok)
	deadline := now + 30000
	for _, r := range []string{"first", "second"} {
		out, err := c.AdvanceAPIKeyQueue(ctx, id, r, service.APIKeyQueueModeEnter, deadline, 1, 5)
		require.NoError(t, err)
		require.Equal(t, service.APIKeyQueueOutcomeWaiting, out)
	}
	require.NoError(t, c.ReleaseAPIKeySlot(ctx, id, "active"))
	out, err := c.AdvanceAPIKeyQueue(ctx, id, "second", service.APIKeyQueueModePoll, deadline, 1, 5)
	require.NoError(t, err)
	require.Equal(t, service.APIKeyQueueOutcomeWaiting, out)
	out, err = c.AdvanceAPIKeyQueue(ctx, id, "first", service.APIKeyQueueModePoll, deadline, 1, 5)
	require.NoError(t, err)
	require.Equal(t, service.APIKeyQueueOutcomeAcquired, out)
	require.NoError(t, c.AbortAPIKeyQueueAttempt(ctx, id, "first", deadline, true))
	out, err = c.AdvanceAPIKeyQueue(ctx, id, "first", service.APIKeyQueueModePoll, deadline, 1, 5)
	require.NoError(t, err)
	require.Equal(t, service.APIKeyQueueOutcomeAborted, out)
	out, err = c.AdvanceAPIKeyQueue(ctx, id, "second", service.APIKeyQueueModePoll, deadline, 1, 5)
	require.NoError(t, err)
	require.Equal(t, service.APIKeyQueueOutcomeAcquired, out)
	require.NoError(t, c.AbortAPIKeyQueueAttempt(ctx, id, "late", deadline, true))
	ok, _, err = c.AcquireAPIKeySlotWithTime(ctx, id, 1, "late")
	require.NoError(t, err)
	require.False(t, ok)
}
func TestRegionalAdmissionLiveExactTransferMigrationAndAbort(t *testing.T) {
	ctx := context.Background()
	c := regionalAdmissionCache(t)
	id := time.Now().UnixNano()
	r := service.LiveLeaseTransferRequest{AccountID: id, AccountMax: 1, AccountRequestID: "a", UserID: id, UserMax: 1, UserRequestID: "u", APIKeyID: id, APIKeyMax: 1, KeyRequestID: "k", LeaseID: fmt.Sprint(id)}
	for _, m := range liveMembers(r) {
		ok, err := c.acquire(ctx, m.Resource.Kind, m.Resource.ID, m.Source, 0)
		require.NoError(t, err)
		require.True(t, ok)
	}
	ok, err := c.AcquireLiveLeaseTransferring(ctx, r, nil)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = c.AcquireLiveLeaseTransferring(ctx, r, nil)
	require.NoError(t, err)
	require.True(t, ok)
	for _, m := range liveMembers(r) {
		require.NoError(t, c.release(ctx, m.Resource.Kind, m.Resource.ID, m.Source))
		n, err := c.count(ctx, m.Resource.Kind, m.Resource.ID)
		require.NoError(t, err)
		require.Equal(t, 1, n)
	}
	next := r
	next.ReplacedAccountID = id
	next.AccountID++
	next.AccountRequestID = "new-account"
	next.UserMax = 0
	next.APIKeyMax = 0
	next.UserRequestID = ""
	next.KeyRequestID = ""
	ok, err = c.AcquireAccountSlot(ctx, next.AccountID, 1, next.AccountRequestID)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = c.MigrateLiveLeaseAccount(ctx, next)
	require.NoError(t, err)
	require.True(t, ok)
	n, err := c.GetAccountConcurrency(ctx, id)
	require.NoError(t, err)
	require.Zero(t, n)
	require.NoError(t, c.AbortLiveLeaseTransfer(ctx, next))
	ok, err = c.MigrateLiveLeaseAccount(ctx, next)
	require.ErrorIs(t, err, service.ErrLiveLeaseTransferFenced)
	require.False(t, ok)
	n, err = c.GetUserConcurrency(ctx, id)
	require.NoError(t, err)
	require.Zero(t, n)
}

// Verify the request really reached the budget lock before publishing the
// new state. Sleeping would also pass if admission had not started yet.
func rejectAfterBudgetWait(t *testing.T, ctx context.Context, locker *sql.Tx, pid int, acquire func() (bool, error), change func()) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		ok, err := acquire()
		if err == nil && ok {
			err = errors.New("admitted after the owner revoked the request")
		}
		done <- err
	}()
	defer func() {
		_ = locker.Rollback()
		require.NoError(t, <-done)
	}()
	require.Eventually(t, func() bool {
		var blocked bool
		return locker.QueryRowContext(ctx, `SELECT pg_backend_pid()=ANY(pg_blocking_pids($1))`, pid).Scan(&blocked) == nil && blocked
	}, 2*time.Second, 5*time.Millisecond)
	if change != nil {
		change()
	}
	require.NoError(t, locker.Commit())
}

func TestRegionalAdmissionFiniteCancellationAfterBudgetWait(t *testing.T) {
	for _, path := range []string{"primary", "subscriber", "grant"} {
		t.Run(path, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			c := userLiveLoadRegionalCache(t, path != "primary")
			id := newUserLiveLoadAccount(t, 1)
			acquireUserLiveLoadResource(t, c, "account", id, "setup")
			require.NoError(t, c.ReleaseAccountSlot(ctx, id, "setup"))
			db, err := sql.Open("postgres", integrationPostgresDSN)
			require.NoError(t, err)
			defer func() { require.NoError(t, db.Close()) }()
			db.SetMaxOpenConns(1)
			_, err = db.ExecContext(ctx, `SET default_transaction_isolation='repeatable read'`)
			require.NoError(t, err)
			var pid int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
			if c.primary != nil {
				c.primary.DB = db
			} else {
				c.local.DB = db
			}
			locker, err := integrationDB.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = locker.Rollback() }()
			require.NoError(t, c.releaseTx(ctx, locker, slots.Resource{Kind: "account", ID: id}, "cancel-first"))
			rejectAfterBudgetWait(t, ctx, locker, pid, func() (bool, error) {
				if path == "grant" {
					return c.local.Acquire(ctx, fmt.Sprintf("load-account-%d", id), "cancel-first")
				}
				return c.AcquireAccountSlot(ctx, id, 1, "cancel-first")
			}, nil)
			used, err := c.GetAccountConcurrency(ctx, id)
			require.NoError(t, err)
			require.Zero(t, used)
			var inserted bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM regional_local_slots
 WHERE kind='account' AND resource_id=$1 AND request_id='cancel-first')`, id).Scan(&inserted))
			require.False(t, inserted)
		})
	}
}

func TestRegionalAdmissionUnlimitedOwnership(t *testing.T) {
	for _, local := range []bool{false, true} {
		t.Run(fmt.Sprintf("subscriber=%t", local), func(t *testing.T) {
			ctx := t.Context()
			c := userLiveLoadRegionalCache(t, local)
			c.runtimeConfig = &RegionalConcurrencyRuntimeConfig{Epoch: "current", Instance: "gateway"}
			id := newUserLiveLoadAccount(t, 0)
			acquire := func(request string, want bool) {
				t.Helper()
				ok, err := c.TrackAccountRequest(ctx, id, request, false, func() (bool, error) { return true, nil })
				require.NoError(t, err)
				require.Equal(t, want, ok)
			}
			held := func(want int) {
				t.Helper()
				var n, used int
				require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT primary_used,(SELECT count(*) FROM regional_unlimited_account_requests
 WHERE account_id=$1 AND region_id=$2 AND epoch='current' AND instance_id='gateway')
 FROM regional_slot_budgets WHERE kind='account' AND resource_id=$1`, id, c.region()).Scan(&used, &n))
				require.Equal(t, want, n)
				require.Zero(t, used)
			}
			require.NoError(t, c.ReleaseAccountSlot(ctx, id, "cancelled"))
			acquire("cancelled", false)
			acquire("active", true)
			acquire("active", false)
			held(1)
			require.NoError(t, c.ReleaseAccountSlot(ctx, newUserLiveLoadAccount(t, 0), "active"))
			require.NoError(t, c.ReleaseAccountSlot(ctx, id, "wrong"))
			other := userLiveLoadRegionalCache(t, local)
			other.runtimeConfig = c.runtimeConfig
			if local {
				require.NoError(t, other.ReleaseAccountSlot(ctx, id, "active"))
				held(1)
				other.local.Region = c.region()
			}
			for _, owner := range []RegionalConcurrencyRuntimeConfig{{Epoch: "previous", Instance: "gateway"}, {Epoch: "current", Instance: "peer"}} {
				other.runtimeConfig = &owner
				require.NoError(t, other.ReleaseAccountSlot(ctx, id, "active"))
				held(1)
			}
			other.runtimeConfig = c.runtimeConfig // a restart of the same owner
			for range 2 {
				require.NoError(t, other.ReleaseAccountSlot(ctx, id, "active"))
			}
			held(0)
			acquire("active", false)
			_, err := integrationDB.ExecContext(ctx, `UPDATE accounts SET concurrency=1 WHERE id=$1`, id)
			require.NoError(t, err)
			acquireUserLiveLoadResource(t, c, "account", id, "finite")
			require.NoError(t, c.ReleaseAccountSlot(ctx, id, "finite"))
			for _, request := range []string{"active", "cancelled"} {
				ok, err := c.AcquireAccountSlot(ctx, id, 1, request)
				require.NoError(t, err)
				require.False(t, ok)
			}
			_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET concurrency=0 WHERE id=$1`, id)
			require.NoError(t, err)
			acquire("finite", false)
			held(0)
		})
	}
}

func TestRegionalAdmissionAuxiliaryOwner(t *testing.T) {
	ctx := t.Context()
	c := userLiveLoadRegionalCache(t, false)
	id := newUserLiveLoadAccount(t, 0)
	const request = service.AuxiliaryAccountRequestPrefix + "count"
	track := func(finite, want bool) {
		t.Helper()
		ok, err := c.TrackAccountRequest(ctx, id, request, finite, nil)
		require.NoError(t, err)
		require.Equal(t, want, ok)
	}
	track(true, false)
	track(false, true)
	track(false, false) // a duplicate must not trigger compensation of the real owner
	defer func() { require.NoError(t, c.ReleaseAccountSlot(ctx, id, request)) }()
	r := service.LiveLeaseTransferRequest{AccountID: id, AccountRequestID: request, LeaseID: fmt.Sprint(id), UserID: id, APIKeyID: id}
	ok, err := c.AcquireLiveLeaseTransferring(ctx, r, nil)
	require.False(t, ok)
	require.ErrorIs(t, err, service.ErrLiveLeaseSourceLost)
	require.ErrorIs(t, c.AbortLiveLeaseTransfer(ctx, r), service.ErrLiveLeaseSourceLost)
	ok, err = c.AcquireAccountSlot(ctx, id, 1, request)
	require.Error(t, err)
	require.False(t, ok)
	var active, retired bool
	check := func(want bool) {
		t.Helper()
		require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT FROM regional_unlimited_account_requests WHERE account_id=$1 AND request_id=$2),
 EXISTS(SELECT FROM regional_primary_slots WHERE kind='account' AND resource_id=$1 AND request_id=$2)`, id, request).Scan(&active, &retired))
		require.Equal(t, want, active)
		require.False(t, retired)
	}
	check(true)
	require.NoError(t, c.ReleaseAccountSlot(ctx, id, request))
	check(false)
	_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET concurrency=1 WHERE id=$1`, id)
	require.NoError(t, err)
	track(false, false)
	_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, id)
	require.NoError(t, err)
	track(true, false)
	check(false)
}

func TestRegionalAdmissionAuxiliarySubscriberGrant(t *testing.T) {
	ctx := t.Context()
	c := userLiveLoadRegionalCache(t, true)
	id := newUserLiveLoadAccount(t, 1)
	r := slots.Resource{Kind: "account", ID: id}
	const request = service.AuxiliaryAccountRequestPrefix + "count"
	allow := func() (bool, error) { return true, nil }
	track := func(request string, check func() (bool, error), want bool) {
		t.Helper()
		ok, err := c.TrackAccountRequest(ctx, id, request, true, check)
		require.NoError(t, err)
		require.Equal(t, want, ok)
	}
	c.subscriberAccounts = map[int64]bool{id: true}
	c.local.Targets = map[slots.Resource]int{r: 1}
	track(request, allow, false) // assignment is not a grant
	now := slotGrantTime(t)
	install := func(name string, start, end time.Time) string {
		t.Helper()
		lease := fmt.Sprintf("%s-%d", name, id)
		require.NoError(t, c.local.Install(ctx, slots.Grant{LeaseID: lease, Region: c.region(), Resource: r, Slots: 1, Revision: 1, IssuedAt: start, ExpiresAt: end}))
		return lease
	}
	install("expired", now.Add(-time.Hour), now)
	install("future", now.Add(time.Hour), now.Add(2*time.Hour))
	track(request, allow, false)
	lease := install("valid", now, now.Add(time.Hour))
	c.local.Targets[r] = 2
	track(request, allow, false)
	c.local.Targets[r] = 1
	c.subscriberAccounts[id] = false
	track(request, allow, false)
	c.subscriberAccounts[id] = true
	track(request, nil, false)
	track(request, func() (bool, error) { return false, nil }, false)
	ok, err := c.local.Acquire(ctx, lease, "generation")
	require.NoError(t, err)
	require.True(t, ok)
	track(request, allow, true)
	defer func() { require.NoError(t, c.ReleaseAccountSlot(ctx, id, request)) }()
	require.NoError(t, c.local.Drain(ctx, lease))
	track(request+"-late", allow, false)
	require.NoError(t, c.local.Release(ctx, lease, "generation"))
	receipt, err := c.local.Close(ctx, lease)
	require.ErrorIs(t, err, slots.ErrUnavailable)
	require.Empty(t, receipt)
	require.NoError(t, c.ReleaseAccountSlot(ctx, id, request))
	receipt, err = c.local.Close(ctx, lease)
	require.NoError(t, err)
	require.Equal(t, lease, receipt.LeaseID)
	var leftover bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM regional_slot_cancellations
 WHERE kind='account' AND region_id=$1 AND resource_id=$2 AND request_id LIKE 'aux:%')`, c.region(), id).Scan(&leftover))
	require.False(t, leftover)
}

func TestRegionalAdmissionUnlimitedCloseRequiresLocalDrain(t *testing.T) {
	ctx := t.Context()
	c := userLiveLoadRegionalCache(t, true)
	id := newUserLiveLoadAccount(t, 1)
	grant := fmt.Sprintf("load-account-%d", id)
	acquireUserLiveLoadResource(t, c, "account", id, "finite")
	require.NoError(t, c.ReleaseAccountSlot(ctx, id, "finite"))
	require.NoError(t, c.local.Drain(ctx, grant))
	_, err := integrationDB.ExecContext(ctx, `UPDATE accounts SET concurrency=0 WHERE id=$1`, id)
	require.NoError(t, err)
	other := userLiveLoadRegionalCache(t, true)
	for _, owner := range []*regionalConcurrencyCache{c, other} {
		ok, err := owner.TrackAccountRequest(ctx, id, "ordinary", false, func() (bool, error) { return true, nil })
		require.NoError(t, err)
		require.True(t, ok)
		t.Cleanup(func() { require.NoError(t, owner.ReleaseAccountSlot(context.Background(), id, "ordinary")) })
	}
	receipt, err := c.local.Close(ctx, grant)
	require.ErrorIs(t, err, slots.ErrUnavailable)
	require.Empty(t, receipt)
	require.NoError(t, c.ReleaseAccountSlot(ctx, id, "ordinary"))
	receipt, err = c.local.Close(ctx, grant)
	require.NoError(t, err)
	require.Equal(t, grant, receipt.LeaseID)
	var region string
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT region_id FROM regional_unlimited_account_requests WHERE account_id=$1`, id).Scan(&region))
	require.Equal(t, other.region(), region)
}

func TestRegionalAdmissionUnlimitedLiveConsumesOnlyCommittedSource(t *testing.T) {
	ctx := t.Context()
	c := userLiveLoadRegionalCache(t, false)
	c.runtimeConfig = &RegionalConcurrencyRuntimeConfig{Epoch: "current", Instance: "gateway"}
	subject := time.Now().UnixNano()
	r := service.LiveLeaseTransferRequest{UserID: subject, APIKeyID: subject, LeaseID: fmt.Sprint(subject)}
	acquireUnlimitedLiveSource(t, c, &r)
	held := func(want bool) {
		t.Helper()
		var active bool
		require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM regional_unlimited_account_requests WHERE account_id=$1 AND request_id=$2)`, r.AccountID, r.AccountRequestID).Scan(&active))
		require.Equal(t, want, active)
	}
	peer := userLiveLoadRegionalCache(t, false)
	peer.runtimeConfig = &RegionalConcurrencyRuntimeConfig{Epoch: "current", Instance: "peer"}
	for _, tc := range []struct {
		cache   *regionalConcurrencyCache
		request string
	}{{c, ""}, {c, "wrong"}, {peer, r.AccountRequestID}} {
		wrong := r
		wrong.AccountRequestID = tc.request
		ok, err := tc.cache.AcquireLiveLeaseTransferring(ctx, wrong, func() { t.Fatal("paused Key without an owned account source") })
		require.ErrorIs(t, err, service.ErrLiveLeaseSourceLost)
		require.False(t, ok)
		held(true)
	}
	missingKey := r
	missingKey.APIKeyMax, missingKey.KeyRequestID = 1, "absent"
	ok, err := c.AcquireLiveLeaseTransferring(ctx, missingKey, nil)
	require.ErrorIs(t, err, service.ErrLiveLeaseSourceLost)
	require.False(t, ok)
	held(true)
	ok, err = c.AcquireLiveLeaseTransferring(ctx, r, func() { c.runtimeFailed.Store(true) })
	require.ErrorIs(t, err, service.ErrLiveUnavailable)
	require.False(t, ok)
	held(true)
	c.runtimeFailed.Store(false)
	moves := 0
	for range 2 {
		ok, err = c.AcquireLiveLeaseTransferring(ctx, r, func() { moves++ })
		require.NoError(t, err)
		require.True(t, ok)
		held(false)
	}
	require.Equal(t, 1, moves)
	wrong := r
	wrong.AccountRequestID = "not-the-committed-source"
	require.ErrorIs(t, c.AbortLiveLeaseTransfer(ctx, wrong), slots.ErrConflict)
	require.NoError(t, c.ReleaseAccountSlot(ctx, r.AccountID, r.AccountRequestID))
	ok, err = c.RefreshLiveLease(ctx, r.AccountID, r.UserID, r.APIKeyID, r.LeaseID)
	require.NoError(t, err)
	require.True(t, ok)
	next := r
	next.ReplacedAccountID, next.AccountID, next.AccountMax, next.AccountRequestID = r.AccountID, newUserLiveLoadAccount(t, 1), 1, "finite"
	acquireUserLiveLoadResource(t, c, "account", next.AccountID, next.AccountRequestID)
	ok, err = c.MigrateLiveLeaseAccount(ctx, next)
	require.NoError(t, err)
	require.True(t, ok)
	r.ReplacedAccountID = next.AccountID
	acquireUnlimitedLiveSource(t, c, &r)
	ok, err = c.MigrateLiveLeaseAccount(ctx, r)
	require.NoError(t, err)
	require.True(t, ok)
	held(false)
	used, err := c.GetAccountConcurrency(ctx, next.AccountID)
	require.NoError(t, err)
	require.Zero(t, used)
	require.NoError(t, c.AbortLiveLeaseTransfer(ctx, r))
	r.LeaseID += "-aborted"
	r.ReplacedAccountID = 0
	acquireUnlimitedLiveSource(t, c, &r)
	held(true)
	require.NoError(t, c.AbortLiveLeaseTransfer(ctx, r))
	held(false)
	ok, err = c.AcquireLiveLeaseTransferring(ctx, r, nil)
	require.ErrorIs(t, err, service.ErrLiveLeaseTransferFenced)
	require.False(t, ok)
}

type lostRegionalBrokerReply struct {
	p    *slots.Primary
	lost bool
}

func (r *lostRegionalBrokerReply) IssueSlots(ctx context.Context, g slots.Grant) error {
	if err := r.p.Issue(ctx, g); err != nil {
		return err
	}
	if !r.lost {
		r.lost = true
		return errors.New("simulated lost acknowledgement")
	}
	return nil
}
func (r *lostRegionalBrokerReply) RenewSlots(ctx context.Context, g slots.Grant) error {
	return r.p.Renew(ctx, g)
}
func (r *lostRegionalBrokerReply) IssueQuota(context.Context, regional.Lease) error {
	return errors.New("not used")
}
func TestRegionalAdmissionBrokerLostReplyReplaysOriginalIdentity(t *testing.T) {
	ctx := context.Background()
	p, l, g := slotLeaseFixture(t)
	remote := &lostRegionalBrokerReply{p: p}
	b := &control.Broker{DB: integrationDB, Remote: remote, Slots: l}
	require.NoError(t, b.Queue(ctx, g.LeaseID, "slots/issue", g))
	require.Error(t, b.Replay(ctx, g.LeaseID))
	restarted := &control.Broker{DB: integrationDB, Remote: remote, Slots: l}
	require.NoError(t, restarted.RunOnce(ctx))
	var granted int
	require.NoError(t, integrationDB.QueryRow("SELECT granted FROM regional_slot_budgets WHERE kind=$1 AND resource_id=$2", g.Resource.Kind, g.Resource.ID).Scan(&granted))
	require.Equal(t, g.Slots, granted)
	changed := g
	changed.Slots++
	require.ErrorIs(t, b.Queue(ctx, g.LeaseID, "slots/issue", changed), slots.ErrConflict)
	ok, err := l.AcquireResource(ctx, g.Resource, "after-restart", 0)
	require.NoError(t, err)
	require.True(t, ok)
}

func TestRegionalAdmissionMultipleGrantsOneRequest(t *testing.T) {
	ctx := context.Background()
	p, l, g := slotLeaseFixture(t)
	require.NoError(t, p.Issue(ctx, g))
	require.NoError(t, l.Install(ctx, g))
	other := g
	other.LeaseID += "-second"
	require.NoError(t, p.Issue(ctx, other))
	require.NoError(t, l.Install(ctx, other))
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := l.AcquireResource(ctx, g.Resource, "same-request", 0)
			if err == nil && !ok {
				err = errors.New("same request was unexpectedly rejected")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	n, err := l.Count(ctx, g.Resource)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.NoError(t, l.Release(ctx, g.LeaseID, "cancel-direct"))
	ok, err := l.Acquire(ctx, g.LeaseID, "cancel-direct")
	require.NoError(t, err)
	require.False(t, ok)
}

func TestRegionalAdmissionGrantGuardRequiresCompleteFleetAndRevocation(t *testing.T) {
	ctx := context.Background()
	rdb := testRedis(t)
	epoch := fmt.Sprint(time.Now().UnixNano())
	legacy := "legacy-" + epoch
	require.NoError(t, rdb.Do(ctx, "ACL", "SETUSER", legacy, "on", "nopass", "~*", "+@all").Err())
	t.Cleanup(func() { _ = rdb.Do(ctx, "ACL", "DELUSER", legacy).Err() })
	cfg := RegionalConcurrencyRuntimeConfig{Mode: "primary", Epoch: epoch, Instance: "pod-a", PrimaryInstances: []string{"pod-a", "pod-b"}, LegacyRedisUser: legacy}
	guard := regionalLegacyGuard(rdb, cfg)
	check := func() error {
		tx, err := integrationDB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		return guard(ctx, tx)
	}
	require.Error(t, check())
	require.NoError(t, rdb.Do(ctx, "ACL", "SETUSER", legacy, "off").Err())
	require.Error(t, check())
	_, err := integrationDB.Exec("INSERT INTO regional_runtime_members(epoch,instance_id,role) VALUES($1,'pod-a','primary'),($1,'pod-b','primary')", epoch)
	require.NoError(t, err)
	require.NoError(t, check())
	require.NoError(t, rdb.ZAdd(ctx, accountSlotKey(123), redis.Z{Score: 1, Member: "undrained"}).Err())
	require.Error(t, check())
	require.NoError(t, rdb.Del(ctx, accountSlotKey(123)).Err())
	_, err = integrationDB.Exec("UPDATE regional_runtime_members SET heartbeat_at=clock_timestamp()-interval '1 minute' WHERE epoch=$1 AND instance_id='pod-b'", epoch)
	require.NoError(t, err)
	require.Error(t, check())
}

func TestRegionalAdmissionBrokerExpiredUnissuedHasDurableRejection(t *testing.T) {
	ctx := context.Background()
	p, l, g := slotLeaseFixture(t)
	g.IssuedAt = g.IssuedAt.Add(-time.Minute)
	b := &control.Broker{DB: integrationDB, Remote: &lostRegionalBrokerReply{p: p, lost: true}, Slots: l}
	require.NoError(t, b.Queue(ctx, g.LeaseID, "slots/issue", g))
	require.NoError(t, b.Replay(ctx, g.LeaseID))
	var state string
	require.NoError(t, integrationDB.QueryRow("SELECT state FROM regional_broker_operations WHERE operation_id=$1", g.LeaseID).Scan(&state))
	require.Equal(t, "rejected", state)
	require.ErrorIs(t, p.Issue(ctx, g), slots.ErrExpiredUnissued)
	altered := g
	altered.IssuedAt = altered.IssuedAt.Add(time.Second)
	require.ErrorIs(t, p.Issue(ctx, altered), slots.ErrConflict)
	n, err := p.Count(ctx, g.Resource)
	require.NoError(t, err)
	require.Zero(t, n)
}

func TestRegionalAdmissionBrokerCurrentGrantAlongsideOldCapacity(t *testing.T) {
	ctx := t.Context()
	p, local, old := slotLeaseFixture(t)
	old.LeaseID = "a-" + old.LeaseID
	current := old
	current.LeaseID = "z-" + old.LeaseID
	current.Slots = 1
	current.ExpiresAt = current.IssuedAt.Add(25 * time.Second)
	for _, g := range []slots.Grant{old, current} {
		require.NoError(t, p.Issue(ctx, g))
		require.NoError(t, local.Install(ctx, g))
	}
	ok, err := local.Acquire(ctx, old.LeaseID, "original")
	require.NoError(t, err)
	require.True(t, ok)
	restarted := &slots.Local{DB: integrationDB, Region: old.Region, Targets: map[slots.Resource]int{current.Resource: current.Slots}}
	b := &control.Broker{DB: integrationDB, Slots: restarted, Remote: &lostRegionalBrokerReply{p: p, lost: true}}
	t.Cleanup(func() {
		_, err := integrationDB.Exec(`DELETE FROM regional_broker_operations WHERE payload->>'lease_id' IN ($1,$2)`, old.LeaseID, current.LeaseID)
		require.NoError(t, err)
	})
	t.Run("acquire", func(t *testing.T) {
		ok, err := restarted.AcquireResource(ctx, current.Resource, "fresh", 0)
		require.NoError(t, err)
		require.True(t, ok)
		ok, err = restarted.AcquireResource(ctx, current.Resource, "original", 0)
		require.ErrorIs(t, err, slots.ErrUnavailable)
		require.False(t, ok)
		var id string
		require.NoError(t, integrationDB.QueryRow(`SELECT lease_id FROM regional_local_slots WHERE resource_id=$1 AND kind='user' AND request_id='fresh'`, current.Resource.ID).Scan(&id))
		require.Equal(t, current.LeaseID, id)
		require.NoError(t, restarted.Release(ctx, current.LeaseID, "fresh"))
	})
	t.Run("renew", func(t *testing.T) {
		require.NoError(t, b.EnsureSlots(ctx, current.Resource, 1, time.Minute))
		require.NoError(t, b.RunOnce(ctx))
		for id, want := range map[string]int{current.LeaseID: 2, old.LeaseID: 1} {
			var revision int
			require.NoError(t, integrationDB.QueryRow(`SELECT revision FROM regional_slot_grants WHERE lease_id=$1`, id).Scan(&revision))
			require.Equal(t, want, revision)
		}
	})
	require.NoError(t, restarted.Release(ctx, old.LeaseID, "original"))
	require.NoError(t, restarted.Drain(ctx, current.LeaseID))
	require.ErrorIs(t, b.EnsureSlots(ctx, current.Resource, 1, time.Minute), slots.ErrConflict, "never issue a replacement on top of a conflicting old grant")
}
