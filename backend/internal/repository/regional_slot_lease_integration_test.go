//go:build integration

package repository

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Both Issue and Acquire compare the grant to PostgreSQL's clock. A host
// timestamp can be in the future when the database runs in a separate VM.
func slotGrantTime(t *testing.T) time.Time {
	t.Helper()
	var now time.Time
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), `SELECT clock_timestamp()`).Scan(&now))
	return now.UTC()
}

func slotLeaseFixture(t *testing.T) (*slots.Primary, *slots.Local, slots.Grant) {
	t.Helper()
	user := regionalLedgerUser(t)
	_, err := integrationDB.Exec(`UPDATE users SET concurrency=4 WHERE id=$1`, user)
	require.NoError(t, err)
	r := slots.Resource{Kind: "user", ID: user}
	n := slotGrantTime(t)
	grant := slots.Grant{LeaseID: fmt.Sprintf("slots-%d", user), Region: "us", Resource: r, Slots: 2, Revision: 1, IssuedAt: n, ExpiresAt: n.Add(time.Hour)}
	p := NewRegionalSlotAuthority(integrationDB)
	l := &slots.Local{DB: integrationDB, Region: "us"}
	t.Cleanup(func() {
		_, _ = integrationDB.Exec(`DELETE FROM regional_local_slots WHERE lease_id IN (SELECT lease_id FROM regional_local_slot_grants WHERE kind=$1 AND resource_id=$2)`, r.Kind, r.ID)
		_, _ = integrationDB.Exec(`DELETE FROM regional_local_slot_grants WHERE kind=$1 AND resource_id=$2`, r.Kind, r.ID)
		_, _ = integrationDB.Exec(`DELETE FROM regional_primary_slots WHERE kind=$1 AND resource_id=$2`, r.Kind, r.ID)
		_, _ = integrationDB.Exec(`DELETE FROM regional_slot_grants WHERE kind=$1 AND resource_id=$2`, r.Kind, r.ID)
		_, _ = integrationDB.Exec(`DELETE FROM regional_slot_budgets WHERE kind=$1 AND resource_id=$2`, r.Kind, r.ID)
	})
	return p, l, grant
}

func TestRegionalSlotLeaseBatchUsage(t *testing.T) {
	ctx := t.Context()
	p, l, g := slotLeaseFixture(t)
	id := g.Resource.ID
	require.NoError(t, p.Issue(ctx, g))
	require.NoError(t, l.Install(ctx, g))
	ok, err := p.Acquire(ctx, g.Resource, "primary", 0)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = l.Acquire(ctx, g.LeaseID, "local")
	require.NoError(t, err)
	require.True(t, ok)
	rdb := testRedis(t)
	base := NewConcurrencyCache(rdb, 15, 30)
	for _, tc := range []struct {
		primary *slots.Primary
		local   *slots.Local
		want    int
	}{{p, nil, 3}, {nil, l, 1}, {nil, &slots.Local{DB: l.DB, Region: "other"}, 0}} {
		cache, err := NewRegionalConcurrencyCache(base, tc.primary, tc.local)
		require.NoError(t, err)
		loads, err := cache.GetUsersLoadBatch(ctx, []service.UserWithConcurrency{{ID: id, MaxConcurrency: 1}, {ID: -1}, {ID: id, MaxConcurrency: 4}})
		require.NoError(t, err)
		require.Equal(t, tc.want, loads[id].CurrentConcurrency)
		require.Equal(t, tc.want*25, loads[id].LoadRate)
		require.Zero(t, loads[-1].CurrentConcurrency)
	}
	c := &regionalConcurrencyCache{ConcurrencyCache: base, primary: p}
	account := newUserLiveLoadAccount(t, 4)
	acquireUserLiveLoadResource(t, c, "account", account, "batch-account")
	t.Cleanup(func() {
		require.NoError(t, c.ReleaseAccountSlot(context.Background(), account, "batch-account"))
		_, err := integrationDB.Exec(`DELETE FROM regional_primary_slots WHERE kind='account' AND resource_id=$1 AND released`, account)
		require.NoError(t, err)
		_, err = integrationDB.Exec(`DELETE FROM regional_slot_budgets WHERE kind='account' AND resource_id=$1 AND primary_used=0 AND granted=0`, account)
		require.NoError(t, err)
	})
	accounts := []service.AccountWithConcurrency{{ID: -1}, {ID: account, MaxConcurrency: 4}}
	require.NoError(t, rdb.Set(ctx, accountWaitKey(account), 2, 0).Err())
	loads, err := c.GetAccountsLoadBatch(ctx, accounts)
	require.NoError(t, err)
	require.Equal(t, 1, loads[account].CurrentConcurrency)
	require.Equal(t, 2, loads[account].WaitingCount)
	require.Equal(t, 75, loads[account].LoadRate)
	require.Zero(t, loads[-1].LoadRate)
	require.NoError(t, rdb.Del(ctx, accountWaitKey(account)).Err())
	require.NoError(t, rdb.HSet(ctx, accountWaitKey(account), "field", "wrong-type").Err())
	loads, err = c.GetAccountsLoadBatch(ctx, accounts)
	require.ErrorContains(t, err, "WRONGTYPE")
	require.Nil(t, loads)
	require.NoError(t, rdb.Del(ctx, accountWaitKey(account)).Err())
	loads, err = c.GetAccountsLoadBatch(ctx, accounts)
	require.NoError(t, err)
	require.Equal(t, 25, loads[account].LoadRate)
}

func TestRegionalSlotLeaseSharedPoolPrimaryAndUSCannotOversubscribe(t *testing.T) {
	ctx := context.Background()
	p, l, g := slotLeaseFixture(t)
	require.NoError(t, p.Issue(ctx, g))
	require.NoError(t, p.Issue(ctx, g))
	require.NoError(t, l.Install(ctx, g))
	type result struct {
		id  string
		ok  bool
		err error
	}
	primary := make(chan result, 12)
	local := make(chan result, 12)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("primary-%d", i)
			ok, err := p.Acquire(ctx, g.Resource, id, 0)
			primary <- result{id, ok, err}
		}(i)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("us-%d", i)
			ok, err := l.Acquire(ctx, g.LeaseID, id)
			local <- result{id, ok, err}
		}(i)
	}
	wg.Wait()
	close(primary)
	close(local)
	pn, ln := 0, 0
	for r := range primary {
		require.NoError(t, r.err)
		if r.ok {
			pn++
		}
	}
	localIDs := []string{}
	for r := range local {
		require.NoError(t, r.err)
		if r.ok {
			ln++
			localIDs = append(localIDs, r.id)
		}
	}
	require.Equal(t, 2, pn)
	require.Equal(t, 2, ln)
	// Restore the process: occupied regional slots remain occupied.
	l = &slots.Local{DB: integrationDB, Region: "us"}
	ok, err := l.Acquire(ctx, g.LeaseID, "post-crash")
	require.NoError(t, err)
	require.False(t, ok)
	require.NoError(t, p.BeginDrain(ctx, "us", g.LeaseID))
	require.NoError(t, l.Drain(ctx, g.LeaseID))
	_, err = l.Close(ctx, g.LeaseID)
	require.ErrorIs(t, err, slots.ErrUnavailable)
	for _, id := range localIDs {
		require.NoError(t, l.Release(ctx, g.LeaseID, id))
		require.NoError(t, l.Release(ctx, g.LeaseID, id))
	}
	receipt, err := l.Close(ctx, g.LeaseID)
	require.NoError(t, err)
	require.ErrorIs(t, p.Close(ctx, "eu", receipt), slots.ErrConflict)
	require.NoError(t, p.Close(ctx, "us", receipt))
	require.NoError(t, p.Close(ctx, "us", receipt))
	ok, err = p.Acquire(ctx, g.Resource, "primary-after-drain", 0)
	require.NoError(t, err)
	require.True(t, ok)
	// An old authenticated token cannot resurrect the closed local grant.
	require.NoError(t, l.Install(ctx, g))
	_, err = l.Acquire(ctx, g.LeaseID, "old-token")
	require.ErrorIs(t, err, slots.ErrUnavailable)
}

func TestRegionalSlotLeaseRejectsFutureGrant(t *testing.T) {
	p, _, grant := slotLeaseFixture(t)
	future := grant
	future.IssuedAt = grant.IssuedAt.Add(time.Minute)
	require.ErrorIs(t, p.Issue(t.Context(), future), slots.ErrUnavailable)
	// A future timestamp is not an expired issuance or a reservation. A
	// corrected grant for the same lease must still fit its original budget.
	require.NoError(t, p.Issue(t.Context(), grant))
}

func TestRegionalSlotLeaseRenewalConflictAndExpiry(t *testing.T) {
	ctx := context.Background()
	p, l, g := slotLeaseFixture(t)
	g.ExpiresAt = g.IssuedAt.Add(10 * time.Second)
	require.NoError(t, p.Issue(ctx, g))
	require.NoError(t, l.Install(ctx, g))
	conflict := g
	conflict.Slots++
	require.ErrorIs(t, p.Issue(ctx, conflict), slots.ErrConflict)
	require.ErrorIs(t, l.Install(ctx, conflict), slots.ErrConflict)
	renewed := g
	renewed.Revision++
	renewed.ExpiresAt = g.ExpiresAt.Add(time.Minute)
	require.NoError(t, p.Renew(ctx, renewed))
	require.NoError(t, p.Renew(ctx, renewed))
	require.NoError(t, l.Install(ctx, renewed))
	require.ErrorIs(t, l.Install(ctx, g), slots.ErrConflict)
	// No duplicate global capacity was created by renewal.
	var held int
	require.NoError(t, integrationDB.QueryRow(`SELECT granted FROM regional_slot_budgets WHERE kind=$1 AND resource_id=$2`, g.Resource.Kind, g.Resource.ID).Scan(&held))
	require.Equal(t, 2, held)
	// A different region cannot use an otherwise valid grant.
	require.ErrorIs(t, (&slots.Local{DB: integrationDB, Region: "eu"}).Install(ctx, renewed), slots.ErrConflict)
	require.NoError(t, p.BeginDrain(ctx, "us", g.LeaseID))
	next := renewed
	next.Revision++
	next.ExpiresAt = next.ExpiresAt.Add(time.Minute)
	require.ErrorIs(t, p.Renew(ctx, next), slots.ErrConflict)
	expired := renewed
	expired.LeaseID += "-expired"
	expired.Revision = 1
	expired.IssuedAt = g.IssuedAt.Add(-time.Minute)
	expired.ExpiresAt = g.IssuedAt.Add(-time.Second)
	require.NoError(t, l.Install(ctx, expired))
	_, err := l.Acquire(ctx, expired.LeaseID, "expired")
	require.ErrorIs(t, err, slots.ErrUnavailable)
	// A draining/expired grant remains deducted from primary capacity until its
	// exact closed receipt arrives; no TTL-based reuse by the primary.
	ok, err := p.Acquire(ctx, g.Resource, "main-1", 0)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = p.Acquire(ctx, g.Resource, "main-2", 0)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = p.Acquire(ctx, g.Resource, "main-3", 0)
	require.NoError(t, err)
	require.False(t, ok)
	require.NoError(t, p.Release(ctx, g.Resource, "main-1"))
	require.NoError(t, p.Release(ctx, g.Resource, "main-1"))
	ok, err = p.Acquire(ctx, g.Resource, "main-1", 0)
	require.NoError(t, err)
	require.False(t, ok)
}

func TestRegionalSlotLeaseReducedAuthorityLimitStopsRenewal(t *testing.T) {
	ctx := context.Background()
	p, l, g := slotLeaseFixture(t)
	require.NoError(t, p.Issue(ctx, g))
	require.NoError(t, l.Install(ctx, g))
	_, err := integrationDB.Exec(`UPDATE users SET concurrency=1 WHERE id=$1`, g.Resource.ID)
	require.NoError(t, err)
	renewed := g
	renewed.Revision++
	renewed.ExpiresAt = renewed.ExpiresAt.Add(time.Minute)
	require.ErrorIs(t, p.Renew(ctx, renewed), slots.ErrUnavailable)
	ok, err := p.Acquire(ctx, g.Resource, "primary-reduced", 0)
	require.NoError(t, err)
	require.False(t, ok)
	// Reduction does not confiscate occupied regional grants or invent free
	// capacity. Existing tokens have bounded expiry; their drain is explicit.
	var held int
	require.NoError(t, integrationDB.QueryRow(`SELECT granted FROM regional_slot_budgets WHERE kind=$1 AND resource_id=$2`, g.Resource.Kind, g.Resource.ID).Scan(&held))
	require.Equal(t, 2, held)
}

func TestRegionalSlotLeaseConcurrencyCacheAdapter(t *testing.T) {
	ctx := context.Background()
	p, l, g := slotLeaseFixture(t)
	require.NoError(t, p.Issue(ctx, g))
	require.NoError(t, l.Install(ctx, g))
	rdb := testRedis(t)
	primary, err := NewRegionalConcurrencyCache(NewConcurrencyCache(rdb, 15, 30), p, nil)
	require.NoError(t, err)
	local, err := NewRegionalConcurrencyCache(NewConcurrencyCache(rdb, 15, 30), nil, l)
	require.NoError(t, err)
	// The caller's stale or inflated cap cannot override the authority or a
	// regional grant. Both adapters use their own persistent budget.
	for i := 0; i < 3; i++ {
		ok, err := primary.AcquireUserSlot(ctx, g.Resource.ID, 100, fmt.Sprintf("adapter-primary-%d", i))
		require.NoError(t, err)
		require.Equal(t, i < 2, ok)
		ok, err = local.AcquireUserSlot(ctx, g.Resource.ID, 100, fmt.Sprintf("adapter-us-%d", i))
		require.NoError(t, err)
		require.Equal(t, i < 2, ok)
	}
	count, err := primary.GetUserConcurrency(ctx, g.Resource.ID)
	require.NoError(t, err)
	require.Equal(t, 4, count)
	count, err = local.GetUserConcurrency(ctx, g.Resource.ID)
	require.NoError(t, err)
	require.Equal(t, 2, count)
	require.NoError(t, local.ReleaseUserSlot(ctx, g.Resource.ID, "adapter-us-0"))
	count, err = local.GetUserConcurrency(ctx, g.Resource.ID)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	require.NoError(t, primary.ReleaseUserSlot(ctx, g.Resource.ID, "adapter-primary-0"))
	count, err = primary.GetUserConcurrency(ctx, g.Resource.ID)
	require.NoError(t, err)
	require.Equal(t, 3, count)
	// Unlimited statistics stay in the auxiliary Redis set; releasing them must
	// not release an unrelated persistent regional reservation.
	statsSlot, err := service.NewConcurrencyService(local).AcquireUserSlot(ctx, g.Resource.ID, 0)
	require.NoError(t, err)
	require.True(t, statsSlot.Acquired)
	count, err = primary.GetUserConcurrency(ctx, g.Resource.ID)
	require.NoError(t, err)
	require.Equal(t, 4, count)
	statsSlot.ReleaseFunc()
	count, err = primary.GetUserConcurrency(ctx, g.Resource.ID)
	require.NoError(t, err)
	require.Equal(t, 3, count)
	// Optional legacy acquisition implementations must not leak through the
	// embedded auxiliary cache and bypass SQL. FIFO/Live now use SQL transactions.
	_, fifo := local.(service.APIKeySlotQueueCache)
	require.True(t, fifo)
	_, live := local.(service.LiveConcurrencyCache)
	require.True(t, live)
	_, keys := local.(service.APIKeySlotLeaseCache)
	require.True(t, keys)
	_, err = NewRegionalConcurrencyCache(NewConcurrencyCache(rdb, 15, 30), p, l)
	require.Error(t, err)
}
