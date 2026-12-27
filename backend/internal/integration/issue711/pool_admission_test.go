//go:build integration

package issue711_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestIssue711RegionalPoolAdmission(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f.db.SetMaxOpenConns(1)
	primary := repository.NewRegionalSlotAuthority(f.db)
	id := f.ids[0]
	_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=1,extra=extra || '{"upstream_pool_id":7,"upstream_pool_concurrency":2}'::jsonb WHERE id=$1`, id)
	require.NoError(t, err)
	for i, rdb := range f.redis {
		cache, err := repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(rdb, 15, 30), primary, nil)
		require.NoError(t, err)
		svc := service.NewConcurrencyService(cache)
		defer svc.StopAPIKeyQueue()
		for _, limit := range []int{1, 0} {
			got, err := svc.AcquireAccountSlot(ctx, id, limit)
			require.NoError(t, err)
			require.False(t, got.Acquired, "gateway %d must not admit a pooled account as independent", i)
		}
		require.NoError(t, f.publish(ctx, i, []int64{id}, nil))
		accounts, hit, err := f.cache[i].GetSnapshot(ctx, f.bucket)
		require.NoError(t, err)
		require.True(t, hit)
		require.Len(t, accounts, 1)
		require.Contains(t, accounts[0].Extra, "upstream_pool_id")
		require.Contains(t, accounts[0].Extra, "upstream_pool_concurrency")
	}
	var now time.Time
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now))
	grant := slots.Grant{Resource: slots.Resource{Kind: "account", ID: id}, LeaseID: fmt.Sprintf("pool-%d", now.UnixMicro()), Region: "west", Slots: 1, Revision: 1, IssuedAt: now, ExpiresAt: now.Add(time.Minute)}
	require.ErrorIs(t, primary.Issue(ctx, grant), slots.ErrUnavailable)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{}' WHERE id=$1`, id)
	require.NoError(t, err)
	cache, err := repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(f.redis[0], 15, 30), primary, nil)
	require.NoError(t, err)
	svc := service.NewConcurrencyService(cache)
	defer svc.StopAPIKeyQueue()
	got, err := svc.AcquireAccountSlot(ctx, id, 1)
	require.NoError(t, err)
	require.True(t, got.Acquired)
	defer got.ReleaseFunc()
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{"upstream_pool_id":null}' WHERE id=$1`, id)
	require.NoError(t, err)
	transfer := cache.(service.LiveLeaseTransferCache)
	request := service.LiveLeaseTransferRequest{AccountID: id, AccountMax: 1, AccountRequestID: got.RequestID, UserID: 11, APIKeyID: 12, LeaseID: grant.LeaseID}
	ok, err := transfer.AcquireLiveLeaseTransferring(ctx, request)
	require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
	require.False(t, ok)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{}' WHERE id=$1`, id)
	require.NoError(t, err)
	ok, err = transfer.AcquireLiveLeaseTransferring(ctx, request)
	require.NoError(t, err)
	require.True(t, ok, "refusal must leave the exact source available")
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{"upstream_pool_id":1}' WHERE id=$1`, id)
	require.NoError(t, err)
	ok, err = transfer.AcquireLiveLeaseTransferring(ctx, request)
	require.NoError(t, err)
	require.True(t, ok, "replaying a committed transfer must not allocate a new slot")
	require.NoError(t, cache.(service.LiveConcurrencyCache).ReleaseLiveLease(ctx, id, 11, 12, request.LeaseID))
	count, err := cache.GetAccountConcurrency(ctx, id)
	require.NoError(t, err)
	require.Zero(t, count)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{}',concurrency=0 WHERE id=$1`, id)
	require.NoError(t, err)
	unlimited, err := svc.AcquireAccountSlot(ctx, id, 0)
	require.NoError(t, err)
	require.True(t, unlimited.Acquired)
	unlimited.ReleaseFunc()
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=1 WHERE id=$1`, id)
	require.NoError(t, err)
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&grant.IssuedAt))
	grant.ExpiresAt = grant.IssuedAt.Add(time.Minute)
	require.NoError(t, primary.Issue(ctx, grant))
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{"upstream_pool_concurrency":"invalid"}' WHERE id=$1`, id)
	require.NoError(t, err)
	renewed := grant
	renewed.Revision++
	renewed.ExpiresAt = renewed.ExpiresAt.Add(time.Minute)
	require.ErrorIs(t, primary.Renew(ctx, renewed), slots.ErrUnavailable)
	require.NoError(t, primary.BeginDrain(ctx, grant.Region, grant.LeaseID))
	require.NoError(t, primary.Close(ctx, grant.Region, slots.DrainReceipt{LeaseID: grant.LeaseID, Region: grant.Region, Revision: grant.Revision}))

}

func TestIssue711RedisLiveBindingLock(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	id := f.ids[0]
	cache, err := repository.ProvideConcurrencyCache(f.redis[0], &config.Config{}, f.db)
	require.NoError(t, err)
	live := cache.(service.LiveConcurrencyCache)
	transfer := cache.(service.LiveLeaseTransferCache)
	guard := cache.(interface {
		WithLiveAccount(context.Context, int64, func() (bool, error)) (bool, error)
	})
	request := service.LiveLeaseTransferRequest{AccountID: id, AccountMax: 1, AccountRequestID: "source", UserID: 11, APIKeyID: 12, LeaseID: "redis-live"}
	ok, err := cache.AcquireAccountSlot(ctx, id, 1, request.AccountRequestID)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = guard.WithLiveAccount(ctx, id, func() (bool, error) {
		// An independent writer cannot rebind the account mid-transfer.
		var locked int64
		err := f.db.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id=$1 FOR UPDATE NOWAIT`, id).Scan(&locked)
		var conflict *pq.Error
		require.ErrorAs(t, err, &conflict)
		require.Equal(t, pq.ErrorCode("55P03"), conflict.Code)
		return transfer.AcquireLiveLeaseTransferring(ctx, request)
	})
	require.NoError(t, err)
	require.True(t, ok)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{"upstream_pool_concurrency":null}' WHERE id=$1`, id)
	require.NoError(t, err)
	ok, err = guard.WithLiveAccount(ctx, id, func() (bool, error) {
		t.Fatal("binding change reached the Redis transfer")
		return true, nil
	})
	require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
	require.False(t, ok)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{}',schedulable=false WHERE id=$1`, id)
	require.NoError(t, err)
	ok, err = guard.WithLiveAccount(ctx, id, func() (bool, error) {
		t.Fatal("disabled account reached the Redis transfer")
		return true, nil
	})
	require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
	require.False(t, ok)
	require.NoError(t, live.ReleaseLiveLease(ctx, id, request.UserID, request.APIKeyID, request.LeaseID))
	count, err := cache.GetAccountConcurrency(ctx, id)
	require.NoError(t, err)
	require.Zero(t, count)
}
