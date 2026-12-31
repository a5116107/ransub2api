//go:build integration

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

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

func TestUserLiveLoadRegionalTransferUsesRenewedGrant(t *testing.T) {
	ctx := t.Context()
	p, _, g := slotLeaseFixture(t)
	c := userLiveLoadRegionalCache(t, true)
	g.Region = c.region()
	g.ExpiresAt = g.IssuedAt.Add(2 * time.Second)
	local := c.local
	require.NoError(t, p.Issue(ctx, g))
	require.NoError(t, local.Install(ctx, g))
	r := service.LiveLeaseTransferRequest{AccountID: newUserLiveLoadAccount(t, 0), UserID: g.Resource.ID,
		UserMax: 1, UserRequestID: "user", APIKeyID: time.Now().UnixNano(), LeaseID: g.LeaseID}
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
			r.AccountID = newUserLiveLoadAccount(t, 0)
			r.AccountMax = 0
			r.AccountRequestID = ""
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
