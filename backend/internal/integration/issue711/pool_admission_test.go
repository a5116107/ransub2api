//go:build integration

package issue711_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/redis/go-redis/v9"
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
	ok, err := transfer.AcquireLiveLeaseTransferring(ctx, request, nil)
	require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
	require.False(t, ok)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{}' WHERE id=$1`, id)
	require.NoError(t, err)
	ok, err = transfer.AcquireLiveLeaseTransferring(ctx, request, nil)
	require.NoError(t, err)
	require.True(t, ok, "refusal must leave the exact source available")
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{"upstream_pool_id":1}' WHERE id=$1`, id)
	require.NoError(t, err)
	ok, err = transfer.AcquireLiveLeaseTransferring(ctx, request, nil)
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

func TestIssue711RegionalAccountAdmissionRespectsRequestedCeiling(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	primary := repository.NewRegionalSlotAuthority(f.db)
	for index, mode := range []string{"primary", "subscriber"} {
		t.Run(mode, func(t *testing.T) {
			id := f.ids[len(f.ids)-1-index]
			_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=4 WHERE id=$1`, id)
			require.NoError(t, err)
			var authority *slots.Primary
			var local *slots.Local
			if mode == "primary" {
				authority = primary
			} else {
				local = &slots.Local{DB: f.db, Region: "west"}
				var now time.Time
				require.NoError(t, f.db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now))
				for i := range 2 {
					g := slots.Grant{Resource: slots.Resource{Kind: "account", ID: id}, LeaseID: fmt.Sprintf("ceiling-%d-%d", now.UnixMicro(), i), Region: local.Region, Slots: 2, Revision: 1, IssuedAt: now, ExpiresAt: now.Add(time.Minute)}
					require.NoError(t, primary.Issue(ctx, g))
					require.NoError(t, local.Install(ctx, g))
				}
			}
			var caches [2]service.ConcurrencyCache
			var gateways [2]*service.ConcurrencyService
			for i, rdb := range f.redis {
				caches[i], err = repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(rdb, 15, 30), authority, local)
				require.NoError(t, err)
				gateways[i] = service.NewConcurrencyService(caches[i])
				t.Cleanup(gateways[i].StopAPIKeyQueue)
			}
			first, err := gateways[0].AcquireAccountSlot(ctx, id, 2)
			require.NoError(t, err)
			require.True(t, first.Acquired)
			defer first.ReleaseFunc()
			// Retrying the exact held member must not create or lose capacity.
			replay, err := caches[1].AcquireAccountSlot(ctx, id, 1, first.RequestID)
			require.NoError(t, err)
			require.True(t, replay)
			second, err := gateways[1].AcquireAccountSlot(ctx, id, 1)
			require.NoError(t, err)
			if second.Acquired {
				defer second.ReleaseFunc()
			}
			require.False(t, second.Acquired, "region must enforce the caller's stricter account ceiling")
			live := caches[1].(service.LiveConcurrencyCache)
			liveID := fmt.Sprintf("ceiling-live-%d", id)
			admitted, err := live.AcquireLiveLease(ctx, id, 1, 11, 0, 12, 0, liveID, false)
			require.NoError(t, err)
			if admitted {
				defer func() { require.NoError(t, live.ReleaseLiveLease(ctx, id, 11, 12, liveID)) }()
			}
			require.False(t, admitted, "fresh Live admission must use the same account ceiling")

			third, err := gateways[1].AcquireAccountSlot(ctx, id, 2)
			require.NoError(t, err)
			require.True(t, third.Acquired)
			defer third.ReleaseFunc()
			blocked, err := gateways[0].AcquireAccountSlot(ctx, id, 2)
			require.NoError(t, err)
			if blocked.Acquired {
				defer blocked.ReleaseFunc()
			}
			require.False(t, blocked.Acquired, "a second grant must not reset the requested ceiling")
			first.ReleaseFunc()
			third.ReleaseFunc()
			used, err := caches[1].GetAccountConcurrency(ctx, id)
			require.NoError(t, err)
			require.Zero(t, used)
			replay, err = caches[1].AcquireAccountSlot(ctx, id, 1, first.RequestID)
			require.NoError(t, err)
			require.False(t, replay, "released identity must not reopen")
			fresh, err := gateways[1].AcquireAccountSlot(ctx, id, 1)
			require.NoError(t, err)
			require.True(t, fresh.Acquired)
			fresh.ReleaseFunc()

			// A higher caller ceiling cannot expand the SQL authority or grants.
			for range 4 {
				slot, err := gateways[0].AcquireAccountSlot(ctx, id, 8)
				require.NoError(t, err)
				require.True(t, slot.Acquired)
				defer slot.ReleaseFunc()
			}
			over, err := gateways[1].AcquireAccountSlot(ctx, id, 8)
			require.NoError(t, err)
			if over.Acquired {
				defer over.ReleaseFunc()
			}
			require.False(t, over.Acquired, "a call may narrow but never increase available capacity")
		})
	}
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
		WithLiveAccount(context.Context, int64, int, func() (bool, error)) (bool, error)
	})
	request := service.LiveLeaseTransferRequest{AccountID: id, AccountMax: 1, AccountRequestID: "source", UserID: 11, APIKeyID: 12, LeaseID: "redis-live"}
	ok, err := cache.AcquireAccountSlot(ctx, id, 1, request.AccountRequestID)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = guard.WithLiveAccount(ctx, id, request.AccountMax, func() (bool, error) {
		// An independent writer cannot rebind the account mid-transfer.
		var locked int64
		err := f.db.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id=$1 FOR UPDATE NOWAIT`, id).Scan(&locked)
		var conflict *pq.Error
		require.ErrorAs(t, err, &conflict)
		require.Equal(t, pq.ErrorCode("55P03"), conflict.Code)
		return transfer.AcquireLiveLeaseTransferring(ctx, request, nil)
	})
	require.NoError(t, err)
	require.True(t, ok)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{"upstream_pool_concurrency":null}' WHERE id=$1`, id)
	require.NoError(t, err)
	ok, err = guard.WithLiveAccount(ctx, id, request.AccountMax, func() (bool, error) {
		t.Fatal("binding change reached the Redis transfer")
		return true, nil
	})
	require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
	require.False(t, ok)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{}',schedulable=false WHERE id=$1`, id)
	require.NoError(t, err)
	ok, err = guard.WithLiveAccount(ctx, id, request.AccountMax, func() (bool, error) {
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

func TestIssue711LiveRejectsStaleUnlimitedAccount(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	f.db.SetMaxOpenConns(1)
	primary := repository.NewRegionalSlotAuthority(f.db)
	for i, rdb := range f.redis {
		for _, regional := range []bool{false, true} {
			t.Run(fmt.Sprintf("redis%d/regional=%t", i, regional), func(t *testing.T) {
				var cache service.ConcurrencyCache
				var err error
				if regional {
					cache, err = repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(rdb, 15, 30), primary, nil)
				} else {
					cache, err = repository.ProvideConcurrencyCache(rdb, &config.Config{}, f.db)
				}
				require.NoError(t, err)
				live := cache.(service.LiveConcurrencyCache)
				transfer := cache.(service.LiveLeaseTransferCache)
				setMax := func(id int64, max int) {
					t.Helper()
					_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=$1 WHERE id=$2`, max, id)
					require.NoError(t, err)
				}
				index := 4 * i
				if regional {
					index += 2
				}
				id, nextID := f.ids[index], f.ids[index+1]
				lease := fmt.Sprintf("live-change-%d", index)
				r := service.LiveLeaseTransferRequest{AccountID: id, UserID: id, APIKeyID: id, LeaseID: lease}
				acquire := func(r service.LiveLeaseTransferRequest, op func(context.Context, service.LiveLeaseTransferRequest) (bool, error)) (bool, error) {
					if guard, ok := cache.(interface {
						WithLiveAccount(context.Context, int64, int, func() (bool, error)) (bool, error)
					}); ok {
						return guard.WithLiveAccount(ctx, r.AccountID, r.AccountMax, func() (bool, error) { return op(ctx, r) })
					}
					return op(ctx, r)
				}
				moves := 0
				firstMove := func(ctx context.Context, r service.LiveLeaseTransferRequest) (bool, error) {
					return transfer.AcquireLiveLeaseTransferring(ctx, r, func() { moves++ })
				}
				setMax(id, 0)
				setMax(nextID, 0)
				allowed, err := cache.(interface {
					AllowUnlimitedAccount(context.Context, int64) (bool, error)
				}).AllowUnlimitedAccount(ctx, id)
				require.NoError(t, err)
				require.True(t, allowed)
				setMax(id, 1)
				ok, err := acquire(r, firstMove)
				require.ErrorIs(t, err, service.ErrLiveAccountIneligible, "stale unlimited selection must not create a joint lease without an account slot")
				require.False(t, ok)
				require.Zero(t, moves, "the original Key owner stays active after a definite refusal")
				ok, err = cache.AcquireAccountSlot(ctx, id, 1, "original-slot")
				require.NoError(t, err)
				require.True(t, ok)
				r.AccountMax, r.AccountRequestID = 1, "original-slot"
				ok, err = acquire(r, firstMove)
				require.NoError(t, err)
				require.True(t, ok, "rejection must not commit a partial handoff")
				require.Equal(t, 1, moves)
				next := service.LiveLeaseTransferRequest{AccountID: nextID, UserID: id, APIKeyID: id, LeaseID: lease, ReplacedAccountID: id}
				setMax(nextID, 1)
				ok, err = acquire(next, transfer.MigrateLiveLeaseAccount)
				require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
				require.False(t, ok)
				n, err := cache.GetAccountConcurrency(ctx, id)
				require.NoError(t, err)
				require.Equal(t, 1, n, "refused migration must preserve the existing lease")
				n, err = cache.GetAccountConcurrency(ctx, nextID)
				require.NoError(t, err)
				require.Zero(t, n)
				ok, err = cache.AcquireAccountSlot(ctx, nextID, 1, "next-slot")
				require.NoError(t, err)
				require.True(t, ok)
				next.AccountMax, next.AccountRequestID = 1, "next-slot"
				ok, err = acquire(next, transfer.MigrateLiveLeaseAccount)
				require.NoError(t, err)
				require.True(t, ok)
				require.NoError(t, live.ReleaseLiveLease(ctx, nextID, id, id, lease))
				for _, account := range []int64{id, nextID} {
					n, err = cache.GetAccountConcurrency(ctx, account)
					require.NoError(t, err)
					require.Zero(t, n)
				}
			})
		}
	}
}

func TestIssue711PausedAccountAdmission(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	f.db.SetMaxOpenConns(1)
	primary := repository.NewRegionalSlotAuthority(f.db)
	var userID int64
	require.NoError(t, f.db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,status) VALUES('issue711-pause@test.invalid','synthetic','active') RETURNING id`).Scan(&userID))
	t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM users WHERE id=$1`, userID) })
	for i, rdb := range f.redis {
		for _, regional := range []bool{false, true} {
			for source, pause := range []string{
				`INSERT INTO account_performance_monitors(account_id,paused) VALUES($1,$2) ON CONFLICT(account_id) DO UPDATE SET paused=EXCLUDED.paused`,
				`INSERT INTO ai_ops_controls(account_id,ai_paused) VALUES($1,$2) ON CONFLICT(account_id) DO UPDATE SET ai_paused=EXCLUDED.ai_paused`,
			} {
				t.Run(fmt.Sprintf("redis%d/regional=%t/%s", i, regional, []string{"performance", "ai"}[source]), func(t *testing.T) {
					index := 4*i + source
					if regional {
						index += 2
					}
					id := f.ids[index]
					lease := fmt.Sprintf("pause-%d", id)
					var keyID int64
					require.NoError(t, f.db.QueryRowContext(ctx, `INSERT INTO api_keys(user_id,key,name,status,concurrency_limit) VALUES($1,$2,'issue711','active',1) RETURNING id`, userID, lease).Scan(&keyID))
					t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM api_keys WHERE id=$1`, keyID) })
					var cache service.ConcurrencyCache
					var err error
					if regional {
						cache, err = repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(rdb, 15, 30), primary, nil)
					} else {
						cache, err = repository.ProvideConcurrencyCache(rdb, &config.Config{}, f.db)
					}
					require.NoError(t, err)
					live := cache.(service.LiveConcurrencyCache)
					transfer := cache.(service.LiveLeaseTransferCache)
					keys := cache.(interface {
						AcquireAPIKeySlot(context.Context, int64, int, string) (bool, error)
						ReleaseAPIKeySlot(context.Context, int64, string) error
					})
					svc := service.NewConcurrencyService(cache)
					defer svc.StopAPIKeyQueue()
					setPaused := func(paused bool) {
						t.Helper()
						_, err := f.db.ExecContext(ctx, pause, id, paused)
						require.NoError(t, err)
					}
					setMax := func(maximum int) {
						t.Helper()
						_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=$2 WHERE id=$1`, id, maximum)
						require.NoError(t, err)
					}
					setMax(2)
					ok, err := cache.AcquireAccountSlot(ctx, id, 2, lease+"-account")
					require.NoError(t, err)
					require.True(t, ok)
					ok, err = keys.AcquireAPIKeySlot(ctx, keyID, 1, lease+"-key")
					require.NoError(t, err)
					require.True(t, ok)
					request := service.LiveLeaseTransferRequest{AccountID: id, AccountMax: 2, AccountRequestID: lease + "-account", UserID: userID, APIKeyID: keyID, APIKeyMax: 1, KeyRequestID: lease + "-key", LeaseID: lease}
					moves := 0
					handoff := func(r service.LiveLeaseTransferRequest) (bool, error) {
						move := func() (bool, error) { return transfer.AcquireLiveLeaseTransferring(ctx, r, func() { moves++ }) }
						if guard, ok := cache.(interface {
							WithLiveAccount(context.Context, int64, int, func() (bool, error)) (bool, error)
						}); ok {
							return guard.WithLiveAccount(ctx, id, r.AccountMax, move)
						}
						return move()
					}
					var grant slots.Grant
					if regional {
						var now time.Time
						require.NoError(t, f.db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now))
						grant = slots.Grant{Resource: slots.Resource{Kind: "account", ID: id}, LeaseID: lease + "-grant", Region: "west", Slots: 1, Revision: 1, IssuedAt: now, ExpiresAt: now.Add(time.Minute)}
						require.NoError(t, primary.Issue(ctx, grant))
					}
					setPaused(true)
					if regional {
						// Remove the outstanding grant after proving it cannot renew, so
						// the next denial is not attributable to exhausted capacity.
						renew := grant
						renew.Revision++
						renew.ExpiresAt = renew.ExpiresAt.Add(time.Second)
						require.ErrorIs(t, primary.Renew(ctx, renew), slots.ErrUnavailable)
						require.NoError(t, primary.BeginDrain(ctx, grant.Region, grant.LeaseID))
						require.NoError(t, primary.Close(ctx, grant.Region, slots.DrainReceipt{LeaseID: grant.LeaseID, Region: grant.Region, Revision: grant.Revision}))
						grant.LeaseID += "-new"
						require.ErrorIs(t, primary.Issue(ctx, grant), slots.ErrUnavailable)
					}
					ok, err = cache.AcquireAccountSlot(ctx, id, 2, lease+"-new")
					require.NoError(t, err)
					require.False(t, ok, "a committed pause must deny a stale limited selection")
					ok, err = handoff(request)
					require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
					require.False(t, ok)
					setMax(0)
					result, err := svc.AcquireAccountSlot(ctx, id, 0)
					require.NoError(t, err)
					require.False(t, result.Acquired, "a committed pause must deny an unlimited selection")
					unlimited := request
					unlimited.AccountMax, unlimited.AccountRequestID = 0, ""
					ok, err = handoff(unlimited)
					require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
					require.False(t, ok)
					require.Zero(t, moves, "a definite refusal must not stop Key renewal")
					setMax(2)
					setPaused(false)
					ok, err = handoff(request)
					require.NoError(t, err)
					require.True(t, ok, "both original sources must survive refusal")
					require.Equal(t, 1, moves)
					setPaused(true)
					if regional {
						ok, err = handoff(request)
						require.NoError(t, err)
						require.True(t, ok, "a committed identity replay does not allocate a new lease")
						require.Equal(t, 1, moves)
					}
					require.NoError(t, live.ReleaseLiveLease(ctx, id, userID, keyID, lease))
					count, err := cache.GetAccountConcurrency(ctx, id)
					require.NoError(t, err)
					require.Zero(t, count)
					ok, err = keys.AcquireAPIKeySlot(ctx, keyID, 1, lease+"-key-after-release")
					require.NoError(t, err)
					require.True(t, ok, "pause must not prevent release of the old Key slot")
					require.NoError(t, keys.ReleaseAPIKeySlot(ctx, keyID, lease+"-key-after-release"))
				})
			}
		}
	}
}

func TestIssue711RedisRegularPoolAdmission(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	f.db.SetMaxOpenConns(1)
	id := f.ids[0]
	configure := func(extra string, limit int) {
		t.Helper()
		_, err := f.db.ExecContext(ctx, `UPDATE accounts SET extra=$1::jsonb,concurrency=$2 WHERE id=$3`, extra, limit, id)
		require.NoError(t, err)
	}
	var caches [2]service.ConcurrencyCache
	var services [2]*service.ConcurrencyService
	for i, client := range f.redis {
		cache, err := repository.ProvideConcurrencyCache(client, &config.Config{}, f.db)
		require.NoError(t, err)
		caches[i] = cache
		services[i] = service.NewConcurrencyService(cache)
		t.Cleanup(services[i].StopAPIKeyQueue)
	}
	for _, extra := range []string{
		`{"upstream_pool_id":7,"upstream_pool_concurrency":2}`,
		`{"upstream_pool_id":null}`,
		`{"upstream_pool_concurrency":"invalid"}`,
	} {
		for _, limit := range []int{1, 0} {
			configure(extra, limit)
			for i, svc := range services {
				admission, err := svc.AcquireAccountSlot(ctx, id, limit)
				require.NoError(t, err)
				require.False(t, admission.Acquired, "Redis %d: %s must never bypass the pool", i, extra)
				count, err := caches[i].GetAccountConcurrency(ctx, id)
				require.NoError(t, err)
				require.Zero(t, count)
			}
		}
	}

	configure(`{}`, 1)
	for _, svc := range services {
		stale, err := svc.AcquireAccountSlot(ctx, id, 0)
		require.NoError(t, err)
		require.False(t, stale.Acquired, "a stale unlimited snapshot may not bypass the live cap")
		first, err := svc.AcquireAccountSlot(ctx, id, 9)
		require.NoError(t, err)
		require.True(t, first.Acquired)
		second, err := svc.AcquireAccountSlot(ctx, id, 9)
		require.NoError(t, err)
		require.False(t, second.Acquired, "stale caller must not increase the cap")
		first.ReleaseFunc()
	}
	configure(`{}`, 0)
	unlimited, err := services[0].AcquireAccountSlot(ctx, id, 0)
	require.NoError(t, err)
	require.True(t, unlimited.Acquired)
	unlimited.ReleaseFunc()

	configure(`{}`, 1)
	f.db.SetMaxOpenConns(2)
	checkedAdmission, checkedIndex := false, false
	f.redis[0].AddHook(regularPoolLockHook{check: func(cmd redis.Cmder) {
		switch cmd.Name() {
		case "eval", "evalsha":
			if checkedAdmission {
				return
			}
			checkedAdmission = true
			var locked int64
			err := f.db.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id=$1 FOR NO KEY UPDATE NOWAIT`, id).Scan(&locked)
			var conflict *pq.Error
			require.ErrorAs(t, err, &conflict)
			require.Equal(t, pq.ErrorCode("55P03"), conflict.Code, "a non-key binding update must conflict during Redis admission")
		case "zadd":
			if checkedIndex || len(cmd.Args()) < 2 || cmd.Args()[1] != "concurrency:account:active_index" {
				return
			}
			checkedIndex = true
			var locked int64
			err := f.db.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id=$1 FOR NO KEY UPDATE NOWAIT`, id).Scan(&locked)
			require.NoError(t, err, "best-effort indexing must not hold the binding lock")
		}
	}})
	first, err := services[0].AcquireAccountSlot(ctx, id, 1)
	require.NoError(t, err)
	require.True(t, first.Acquired)
	require.True(t, checkedAdmission)
	require.True(t, checkedIndex)
	configure(`{"upstream_pool_id":7,"upstream_pool_concurrency":2}`, 1)
	// Release must not reauthorize the old owner against the new binding.
	first.ReleaseFunc()
	count, err := caches[0].GetAccountConcurrency(ctx, id)
	require.NoError(t, err)
	require.Zero(t, count)
	configure(`{}`, 1)
	approved, err := services[0].AcquireAccountSlot(ctx, id, 1)
	require.NoError(t, err)
	require.True(t, approved.Acquired)
	approved.ReleaseFunc()
}

func TestIssue711RedisRegularPoolLostReply(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f.db.SetMaxOpenConns(1)
	id := f.ids[0]
	_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=1 WHERE id=$1`, id)
	require.NoError(t, err)
	cache, err := repository.ProvideConcurrencyCache(f.redis[0], &config.Config{}, f.db)
	require.NoError(t, err)
	svc := service.NewConcurrencyService(cache)
	t.Cleanup(svc.StopAPIKeyQueue)
	requestCtx, cancelRequest := context.WithCancel(ctx)
	defer cancelRequest()
	lostReply := errors.New("synthetic lost reply after committed Redis reservation")
	lost := false
	key := fmt.Sprintf("concurrency:account:%d", id)
	f.redis[0].AddHook(regularPoolLockHook{after: func(cmd redis.Cmder) error {
		if lost || (cmd.Name() != "eval" && cmd.Name() != "evalsha") {
			return nil
		}
		lost = true
		cancelRequest()
		return lostReply
	}})
	result, err := svc.AcquireAccountSlot(requestCtx, id, 1)
	require.ErrorIs(t, err, lostReply)
	require.Nil(t, result)
	require.True(t, lost)
	count, err := f.redis[0].ZCard(ctx, key).Result()
	require.NoError(t, err)
	require.Zero(t, count, "ambiguous ordinary reservation must be released even with request canceled")
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{"upstream_pool_id":null}' WHERE id=$1`, id)
	require.NoError(t, err, "the single database connection and binding lock must be returned")
	denied, err := svc.AcquireAccountSlot(ctx, id, 1)
	require.NoError(t, err)
	require.False(t, denied.Acquired)
}

func TestIssue711RedisCanceledAccountGrant(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f.db.SetMaxOpenConns(1)
	id := f.ids[0]
	_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=2 WHERE id=$1`, id)
	require.NoError(t, err)
	for _, client := range f.redis {
		cache, err := repository.ProvideConcurrencyCache(client, &config.Config{}, f.db)
		require.NoError(t, err)
		svc := service.NewConcurrencyService(cache)
		t.Cleanup(svc.StopAPIKeyQueue)
		peer, err := svc.AcquireAccountSlot(ctx, id, 2)
		require.NoError(t, err)
		require.True(t, peer.Acquired)
		t.Cleanup(peer.ReleaseFunc)

		request, stop := context.WithCancelCause(ctx)
		cause := errors.New("forwarding stopped before adopting account slot")
		t.Cleanup(func() { stop(nil) })
		canceled := false
		client.AddHook(regularPoolLockHook{after: func(cmd redis.Cmder) error {
			// Cancel only after Redis reports the successful reservation.
			if !canceled && (cmd.Name() == "eval" || cmd.Name() == "evalsha") && cmd.Err() == nil {
				canceled = true
				stop(cause)
			}
			return nil
		}})
		grant, err := svc.AcquireAccountSlot(request, id, 2)
		require.True(t, canceled)
		require.ErrorIs(t, err, cause)
		require.Nil(t, grant)
		key := fmt.Sprintf("concurrency:account:%d", id)
		members, err := client.ZRange(ctx, key, 0, -1).Result()
		require.NoError(t, err)
		require.Equal(t, []string{peer.RequestID}, members)
		peer.ReleaseFunc()
		count, err := client.ZCard(ctx, key).Result()
		require.NoError(t, err)
		require.Zero(t, count)
	}
}

type regularPoolLockHook struct {
	check func(redis.Cmder)
	after func(redis.Cmder) error
}

func (h regularPoolLockHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h regularPoolLockHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h regularPoolLockHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if h.check != nil {
			h.check(cmd)
		}
		if err := next(ctx, cmd); err != nil || h.after == nil {
			return err
		}
		return h.after(cmd)
	}
}

// An ordinary account save must neither manufacture pool membership nor turn a
// pooled account back into an independent source of capacity.
func TestIssue711PoolFieldOwnership(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	f.db.SetMaxOpenConns(1)
	id := f.ids[0]
	repo := f.repo[0]
	stale, err := repo.GetByID(ctx, id)
	require.NoError(t, err)
	const managed = `{"upstream_pool_id":9007199254740993,"upstream_pool_concurrency":2,"upstream_cost_first":true,"upstream_model_costs":{"m":0.123456789012345678},"upstream_capability_hold":{"mode":"model"},"upstream_pool_quote":{"revision":3},"upstream_model_routes":[{"model":"m"}],"upstream_pool_scheduling":{"window_minutes":5}}`
	patch := map[string]any{"upstream_pool_id": 99, "upstream_pool_concurrency": nil, "upstream_cost_first": false, "upstream_model_costs": nil, "upstream_capability_hold": nil, "upstream_pool_quote": nil, "upstream_model_routes": nil, "upstream_pool_scheduling": nil, "ordinary": "ok"}
	check := func(id int64, want string) {
		t.Helper()
		var same bool
		require.NoError(t, f.db.QueryRowContext(ctx, `SELECT extra->>'ordinary'='ok' AND
			(SELECT COALESCE(jsonb_object_agg(key,value),'{}'::jsonb) FROM jsonb_each(extra) WHERE $2::jsonb ? key)=$3::jsonb
			FROM accounts WHERE id=$1`, id, managed, want).Scan(&same))
		require.True(t, same, "pool fields changed on ordinary write for %d", id)
	}
	a := &service.Account{Name: "pool-ownership", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Concurrency: 2, Extra: patch}
	require.NoError(t, repo.Create(ctx, a))
	check(a.ID, `{}`)
	require.Contains(t, patch, "upstream_pool_id")
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra=$2::jsonb WHERE id=$1`, id, managed)
	require.NoError(t, err)
	stale.Extra = map[string]any{"ordinary": "ok"}
	require.NoError(t, repo.Update(ctx, stale))
	check(id, managed)
	require.NoError(t, f.repo[1].UpdateExtra(ctx, id, patch))
	check(id, managed)
	_, err = repo.BulkUpdate(ctx, []int64{id, a.ID}, service.AccountBulkUpdate{Extra: patch})
	require.NoError(t, err)
	check(id, managed)
	check(a.ID, `{}`)
	patch["codex_5h_used_percent"] = 42
	require.NoError(t, repo.UpdateExtra(ctx, id, patch))
	check(id, managed)
	var taskID int64
	require.NoError(t, f.db.QueryRowContext(ctx, `INSERT INTO openai_oauth_reauth_tasks
        (account_id,status,worker_id,expected_credentials_hash) VALUES ($1,'callback_processing','worker','synthetic') RETURNING id`, id).Scan(&taskID))
	applied, err := repo.(service.OpenAIOAuthReauthCredentialUpdater).ApplyOpenAIOAuthReauth(ctx, taskID, "worker", id, stale.Credentials, stale.Credentials, patch)
	require.NoError(t, err)
	require.True(t, applied)
	check(id, managed)
	for i, client := range f.redis {
		require.NoError(t, f.publish(ctx, i, []int64{id}, nil))
		cached, err := f.cache[i].GetAccount(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, cached)
		require.Contains(t, cached.Extra, "upstream_pool_id")
		require.False(t, cached.IsSchedulable())
		cache, err := repository.ProvideConcurrencyCache(client, &config.Config{}, f.db)
		require.NoError(t, err)
		ok, err := cache.AcquireAccountSlot(ctx, id, 1, "must-not-admit")
		require.NoError(t, err)
		require.False(t, ok)
	}
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{"upstream_pool_concurrency":null}' WHERE id=$1`, id)
	require.NoError(t, err)
	stale.Extra = patch
	require.NoError(t, repo.Update(ctx, stale))
	check(id, `{"upstream_pool_concurrency":null}`)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{}' WHERE id=$1`, id)
	require.NoError(t, err)
	require.NoError(t, repo.Update(ctx, stale))
	check(id, `{}`)
}

func TestIssue711RedisCanceledKeyGrant(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for i, client := range f.redis {
		svc := service.NewConcurrencyService(repository.NewConcurrencyCache(client, 1, 60))
		t.Cleanup(svc.StopAPIKeyQueue)
		peer, stopPeer := service.WithAPIKeyAdmissionOwner(ctx)
		t.Cleanup(stopPeer)
		active, err := svc.AcquireAPIKeySlot(peer, 17, 2)
		require.NoError(t, err)
		require.True(t, active.Acquired)
		t.Cleanup(active.ReleaseFunc)
		request, stop := service.WithAPIKeyAdmissionOwner(ctx)
		t.Cleanup(stop)
		// Redis has already executed the grant. Cancel just before the caller
		// sees the successful reply, once per immediate admission path.
		canceled := false
		client.AddHook(regularPoolLockHook{after: func(cmd redis.Cmder) error {
			if !canceled && (cmd.Name() == "evalsha" || cmd.Name() == "eval") {
				canceled = true
				stop()
			}
			return nil
		}})
		acquire := svc.AcquireAPIKeySlot
		if i == 1 {
			svc.SetAPIKeyQueuePolicy(service.APIKeyQueuePolicy{MaxWaiting: 1})
			acquire = svc.AcquireAPIKeySlotWithWait
		}
		grant, err := acquire(request, 17, 2)
		require.True(t, canceled)
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, grant)
		for _, want := range []int{1, 0} {
			counts, err := svc.GetAPIKeyConcurrencyBatch(ctx, []int64{17})
			require.NoError(t, err)
			require.Contains(t, counts, int64(17))
			require.Equal(t, want, counts[17])
			active.ReleaseFunc()
		}
	}
}
