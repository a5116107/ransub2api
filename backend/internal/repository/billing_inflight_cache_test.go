package repository

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func newInflightTestEnv(t *testing.T, enabled bool, ttlSeconds int) (*miniredis.Miniredis, *billingCache, *service.BillingCacheService) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	cache := &billingCache{rdb: rdb}
	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{
		Enabled:          enabled,
		TTLSeconds:       ttlSeconds,
		DefaultMaxTokens: 8192,
	}
	svc := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(svc.Stop)
	return mr, cache, svc
}

func TestBalanceRefillPermitExpiryAndInvalidation(t *testing.T) {
	ctx := t.Context()
	mr, cache, _ := newInflightTestEnv(t, false, 30)
	const userID = 5
	old, err := cache.StartBalanceRefill(ctx, userID)
	require.NoError(t, err)
	require.NotEmpty(t, old)
	contender, err := cache.StartBalanceRefill(ctx, userID)
	require.NoError(t, err)
	require.Empty(t, contender, "only one refill can hold the permit")
	mr.FastForward(balanceRefillTTL)
	fresh, err := cache.StartBalanceRefill(ctx, userID)
	require.NoError(t, err)
	require.NotEmpty(t, fresh)
	require.NotEqual(t, old, fresh)
	require.NoError(t, cache.RefillUserBalance(ctx, userID, old, 2))
	_, err = cache.GetUserBalance(ctx, userID)
	require.ErrorIs(t, err, redis.Nil)
	require.NoError(t, cache.RefillUserBalance(ctx, userID, fresh, 10))
	balance, err := cache.GetUserBalance(ctx, userID)
	require.NoError(t, err)
	require.Equal(t, 10.0, balance)

	require.NoError(t, cache.InvalidateUserBalance(ctx, userID))
	permit, err := cache.StartBalanceRefill(ctx, userID)
	require.NoError(t, err)
	require.NotEmpty(t, permit)
	require.NoError(t, cache.DeductUserBalance(ctx, userID, 1)) // no cache key to deduct from
	require.NoError(t, cache.RefillUserBalance(ctx, userID, permit, 10))
	_, err = cache.GetUserBalance(ctx, userID)
	require.ErrorIs(t, err, redis.Nil, "a debit on a cache miss still revokes the pending refill")
}

func inflightCount(t *testing.T, cache *billingCache, userID int64) int64 {
	t.Helper()
	zkey, _ := billingInflightKeys(userID)
	n, err := cache.rdb.ZCard(context.Background(), zkey).Result()
	require.NoError(t, err)
	return n
}

func TestInflightReservation_DurableMirrorCoverage(t *testing.T) {
	_, cache, _ := newInflightTestEnv(t, true, 60)
	ctx := t.Context()
	reserve := func(id string, amount, balance float64, want bool) {
		t.Helper()
		ok, other, err := cache.ReserveInflightBalance(ctx, 42, id, amount, balance, time.Minute)
		require.NoError(t, err)
		require.Equal(t, want, ok)
		require.Zero(t, other)
		if want && id != "pg:mirror" {
			require.NoError(t, cache.ReleaseInflightBalance(ctx, 42, id))
		}
	}
	reserve("pg:mirror", 4.5, 0, true)
	reserve("gross", .1, 4.59999999, false)
	reserve("gross", .1, 4.6, true)
	reserve("net:strict", .1, .09999999, false)
	reserve("net:strict", .1, .1, true)

	const scope = "apikey:42"
	for _, tc := range []struct {
		id    string
		other float64
	}{{"pg:first", 0}, {"net:strict", 1}, {"pg:second", 1}, {"ordinary", 3}} {
		other, err := cache.ReserveInflightScope(ctx, scope, tc.id, 1, time.Minute)
		require.NoError(t, err)
		require.Equal(t, tc.other, other, tc.id)
	}
	// A surviving index without its amount is not a live quota hold.
	_, amounts := billingInflightScopeKeys(scope)
	require.NoError(t, cache.rdb.HDel(ctx, amounts, "pg:first").Err())
	alive, err := cache.RenewInflightScope(ctx, scope, "pg:first", time.Minute)
	require.NoError(t, err)
	require.False(t, alive)
}

func TestInflightReservation_ConcurrentAdmitsOnlyWhatBalanceCovers(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 42}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 1.0))

	const n = 20
	var admitted, rejected atomic.Int32
	releases := make(chan func(), n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			release, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 0.3)
			if err != nil {
				if !errors.Is(err, service.ErrInsufficientBalance) {
					t.Errorf("unexpected error: %v", err)
				}
				rejected.Add(1)
				return
			}
			admitted.Add(1)
			releases <- release
		}()
	}
	close(start)
	wg.Wait()
	close(releases)

	// balance 1.0, estimate 0.3: first always admitted, then while 1.0 - inflight >= 0.3 → 3 total.
	require.Equal(t, int32(3), admitted.Load())
	require.Equal(t, int32(n-3), rejected.Load())
	require.Equal(t, int64(3), inflightCount(t, cache, user.ID))

	for release := range releases {
		release()
		release() // idempotent
	}
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))

	// After release, capacity is available again.
	release, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 0.3)
	require.NoError(t, err)
	release()
}

func TestInflightReservation_FirstRequestAlwaysAdmitted(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 7}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 0.01))

	release, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 5)
	require.NoError(t, err, "a lone request keeps legacy behavior even if estimate exceeds balance")
	_, err = svc.ReserveInflightBalance(ctx, user, nil, nil, 0.001)
	require.ErrorIs(t, err, service.ErrInsufficientBalance)
	release()
	release2, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 0.001)
	require.NoError(t, err)
	release2()
}

func TestInflightReservation_TTLExpiryFreesLeakedReservation(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 1)
	ctx := context.Background()
	user := &service.User{ID: 9}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 1.0))

	_, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 0.8) // leaked: never released
	require.NoError(t, err)
	_, err = svc.ReserveInflightBalance(ctx, user, nil, nil, 0.8)
	require.ErrorIs(t, err, service.ErrInsufficientBalance)

	time.Sleep(1100 * time.Millisecond)
	release, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 0.8)
	require.NoError(t, err)
	require.Equal(t, int64(1), inflightCount(t, cache, user.ID))
	release()
}

func TestInflightReservation_MixedTTLGuardsDeposit(t *testing.T) {
	mr, cache, _ := newInflightTestEnv(t, true, 60)
	ctx := t.Context()
	const uid = 42
	ok, _, err := cache.ReserveInflightBalance(ctx, uid, "long", 7, 10, time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	ok, _, err = cache.ReserveInflightBalance(ctx, uid, "short", 1, 10, time.Second)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, cache.ReleaseInflightBalance(ctx, uid, "short"))
	mr.FastForward(2 * time.Second)
	wallet := &teamRepository{rdb: cache.rdb}
	err = wallet.fenceTeamDeposit(ctx, uid, "first", "probe")
	require.ErrorIs(t, err, errDepositInflight)
	ok, sum, err := cache.ReserveInflightBalance(ctx, uid, "next", 4, 10, time.Second)
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, 7.0, sum)
	require.NoError(t, cache.ReleaseInflightBalance(ctx, uid, "long"))
	require.NoError(t, wallet.fenceTeamDeposit(ctx, uid, "second", "probe"))
	wallet.releaseTeamDeposit(uid, "second")
}

func TestInflightScopeReservation_MixedTTLRetainsAmount(t *testing.T) {
	mr, cache, _ := newInflightTestEnv(t, true, 60)
	ctx := t.Context()
	for _, scope := range []string{"apikey:4", "sub:7"} {
		_, err := cache.ReserveInflightScope(ctx, scope, "long", 3, time.Minute)
		require.NoError(t, err)
		_, err = cache.ReserveInflightScope(ctx, scope, "short", 1, time.Second)
		require.NoError(t, err)
		require.NoError(t, cache.ReleaseInflightScope(ctx, scope, "short"))
		mr.FastForward(2 * time.Second)
		sum, err := cache.ReserveInflightScope(ctx, scope, "next", 2, time.Second)
		require.NoError(t, err)
		require.Equal(t, 3.0, sum, scope)
		ok, err := cache.RenewInflightScope(ctx, scope, "long", time.Minute)
		require.NoError(t, err)
		require.True(t, ok)
		mr.FastForward(2 * time.Minute)
		zkey, hkey := billingInflightScopeKeys(scope)
		require.False(t, mr.Exists(zkey) || mr.Exists(hkey))
	}
}

func TestInflightReservation_DisabledKeepsLegacyBehavior(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, false, 60)
	ctx := context.Background()
	user := &service.User{ID: 11}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 0.01))
	require.False(t, svc.InflightReservationEnabled())
	for i := 0; i < 5; i++ {
		_, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 10)
		require.NoError(t, err)
	}
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))
}

func TestInflightReservation_SubscriptionUnaffected(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 12}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 0))
	group := &service.Group{ID: 1, SubscriptionType: service.SubscriptionTypeSubscription}
	sub := &service.UserSubscription{ID: 1}
	for i := 0; i < 5; i++ {
		_, err := svc.ReserveInflightBalance(ctx, user, group, sub, 10)
		require.NoError(t, err)
	}
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))
}

func TestInflightReservation_ZeroEstimateSkips(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 13}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 1))
	_, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 0)
	require.NoError(t, err)
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))
}

// downReserveCache 余额读取正常，但预留走一个已关闭的 Redis。
type downReserveCache struct {
	service.BillingCache
	down *billingCache
}

func (d *downReserveCache) ReserveInflightBalance(ctx context.Context, userID int64, requestID string, amount, balance float64, ttl time.Duration) (bool, float64, error) {
	return d.down.ReserveInflightBalance(ctx, userID, requestID, amount, balance, ttl)
}

func (d *downReserveCache) ReleaseInflightBalance(ctx context.Context, userID int64, requestID string) error {
	return d.down.ReleaseInflightBalance(ctx, userID, requestID)
}

func TestInflightReservation_RedisDownFailsOpen(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	up := &billingCache{rdb: rdb}
	require.NoError(t, up.SetUserBalance(context.Background(), 5, 0.01))

	downMR := miniredis.RunT(t)
	downRDB := redis.NewClient(&redis.Options{Addr: downMR.Addr(), MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { _ = downRDB.Close() })
	downMR.Close()

	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
	svc := service.NewBillingCacheService(&downReserveCache{BillingCache: up, down: &billingCache{rdb: downRDB}}, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(svc.Stop)

	user := &service.User{ID: 5}
	for i := 0; i < 3; i++ {
		release, err := svc.ReserveInflightBalance(context.Background(), user, nil, nil, 100)
		require.NoError(t, err)
		release()
	}
}

func TestInflightReservation_ScriptErrorSurfaces(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	cache := &billingCache{rdb: rdb}
	mr.Close()
	_, _, err := cache.ReserveInflightBalance(context.Background(), 1, "r", 1, 1, time.Second)
	require.Error(t, err)
	require.False(t, errors.Is(err, context.Canceled))
	_ = rdb.Close()
}

// 回归：原实现在 handler 返回时即释放预留，而计费（RecordUsage → 余额缓存扣减）是异步的，
// 窗口内的顺序请求看到「在途=0 且余额未扣」全部放行（余额 $1、5×$0.9 → -4.40）。
// 现在预留由计费任务在余额缓存扣减之后才释放。
func TestInflightReservation_SequentialInBillingWindowAdmitsOnlyWhatBalanceCovers(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 77}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 1.0))

	const cost = 0.9
	var pendingBilling []func()
	admitted := 0
	for i := 0; i < 5; i++ {
		res, err := svc.ReserveInflight(ctx, user, nil, nil, cost)
		if err != nil {
			require.ErrorIs(t, err, service.ErrInsufficientBalance)
			continue
		}
		admitted++
		taskDone := res.Acquire() // handler submits the async billing task
		res.HandlerDone()         // handler returns before billing lands
		pendingBilling = append(pendingBilling, func() {
			require.NoError(t, cache.DeductUserBalance(ctx, user.ID, cost))
			taskDone()
		})
	}
	require.Equal(t, 1, admitted, "requests arriving before billing lands must not be admitted")

	for _, bill := range pendingBilling {
		bill()
	}
	bal, err := cache.GetUserBalance(ctx, user.ID)
	require.NoError(t, err)
	require.InDelta(t, 0.1, bal, 1e-9)
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))
}

func TestInflightReservation_RenewalKeepsStreamingReservationAlive(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 1)
	ctx := context.Background()
	user := &service.User{ID: 78}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 1.0))

	res, err := svc.ReserveInflight(ctx, user, nil, nil, 0.8)
	require.NoError(t, err)
	time.Sleep(2500 * time.Millisecond) // streaming well past the 1s TTL
	_, err = svc.ReserveInflight(ctx, user, nil, nil, 0.8)
	require.ErrorIs(t, err, service.ErrInsufficientBalance, "renewed reservation must still count")
	require.Equal(t, int64(1), inflightCount(t, cache, user.ID))

	res.HandlerDone()
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))

	ok, err := cache.RenewInflightBalance(ctx, user.ID, "missing", time.Second)
	require.NoError(t, err)
	require.False(t, ok, "renew must not resurrect a released reservation")
}

func TestInflightReservation_RenewDoesNotResurrectExpiredMember(t *testing.T) {
	_, cache, _ := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	userID := int64(79)
	zkey, hkey := billingInflightKeys(userID)
	// 已过期但尚未被惰性清理的成员（score 在过去）。
	require.NoError(t, cache.rdb.ZAdd(ctx, zkey, redis.Z{Score: float64(time.Now().UnixMilli() - 1000), Member: "stale"}).Err())
	require.NoError(t, cache.rdb.HSet(ctx, hkey, "stale", "0.5").Err())

	ok, err := cache.RenewInflightBalance(ctx, userID, "stale", time.Minute)
	require.NoError(t, err)
	require.False(t, ok, "renew must not resurrect an expired member")
	require.Equal(t, int64(0), inflightCount(t, cache, userID))
	exists, err := cache.rdb.HExists(ctx, hkey, "stale").Result()
	require.NoError(t, err)
	require.False(t, exists)
}

func TestInflightScopeReservation_ReturnsOthersAndReleases(t *testing.T) {
	mr, cache, _ := newInflightTestEnv(t, true, 60)
	ctx := context.Background()

	others, err := cache.ReserveInflightScope(ctx, "apikey:7", "r1", 3, time.Minute)
	require.NoError(t, err)
	require.Zero(t, others)
	others, err = cache.ReserveInflightScope(ctx, "apikey:7", "r2", 2, time.Minute)
	require.NoError(t, err)
	require.InDelta(t, 3, others, 1e-9, "返回登记前其他在途预留的合计")
	others, err = cache.ReserveInflightScope(ctx, "sub:7", "r3", 5, time.Minute)
	require.NoError(t, err)
	require.Zero(t, others, "不同维度互不影响")

	require.NoError(t, cache.ReleaseInflightScope(ctx, "apikey:7", "r1"))
	require.NoError(t, cache.ReleaseInflightScope(ctx, "apikey:7", "r1"))
	others, err = cache.ReserveInflightScope(ctx, "apikey:7", "r4", 1, time.Minute)
	require.NoError(t, err)
	require.InDelta(t, 2, others, 1e-9)

	mr.FastForward(2 * time.Minute)
	others, err = cache.ReserveInflightScope(ctx, "apikey:7", "r5", 1, time.Minute)
	require.NoError(t, err)
	require.Zero(t, others, "过期预留不再计入")
}

func TestReserveFixedCharge_ConcurrentChargesAdmitOnlyWhatAPIKeyQuotaCovers(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 42}
	apiKey := &service.APIKey{ID: 9, UserID: user.ID, Quota: 1.0}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 100))

	const n = 20
	var admitted atomic.Int32
	reservations := make(chan *service.InflightReservation, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := svc.ReserveFixedCharge(ctx, user, apiKey, nil, nil, 0.3)
			if err != nil {
				if !errors.Is(err, service.ErrAPIKeyQuotaExhausted) {
					t.Errorf("unexpected error: %v", err)
				}
				return
			}
			admitted.Add(1)
			reservations <- res
		}()
	}
	close(start)
	wg.Wait()
	close(reservations)

	require.Equal(t, int32(3), admitted.Load(), "Key 额度 1.0、每笔 0.3：同时在途的不超过 3 笔")
	for res := range reservations {
		res.Release()
	}
	zkey, _ := billingInflightScopeKeys("apikey:9")
	remaining, err := cache.rdb.ZCard(ctx, zkey).Result()
	require.NoError(t, err)
	require.Zero(t, remaining)
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))
}

func TestTeamWalletInflightFence(t *testing.T) {
	mr, cache, _ := newInflightTestEnv(t, true, 30)
	r := &teamRepository{rdb: cache.rdb}
	ctx := t.Context()
	require.NoError(t, r.fenceTeamDeposit(ctx, 17, "original", "probe"))
	reserve := func(want error) {
		t.Helper()
		ok, _, err := cache.ReserveInflightBalance(ctx, 17, "ordinary", 1, 10, time.Minute)
		require.ErrorIs(t, err, want)
		require.Equal(t, want == nil, ok)
	}
	reserve(service.ErrTeamDepositInProgress)
	mr.FastForward(31 * time.Second)
	require.NoError(t, r.fenceTeamDeposit(ctx, 17, "next", "probe"))
	r.releaseTeamDeposit(17, "original")
	reserve(service.ErrTeamDepositInProgress)
	r.releaseTeamDeposit(17, "next")
	reserve(nil)
	require.ErrorIs(t, r.fenceTeamDeposit(ctx, 17, "first", "probe"), errDepositInflight)
	require.False(t, mr.Exists(billingTransferKey(17)))
	require.ErrorIs(t, r.fenceTeamDeposit(ctx, 17, "first", "wait"), errDepositInflight)
	mr.FastForward(4 * time.Second)
	require.ErrorIs(t, r.fenceTeamDeposit(ctx, 17, "second", "wait"), service.ErrTeamUnsettledPersonalBilling)
	require.ErrorIs(t, r.fenceTeamDeposit(ctx, 17, "first", "poll"), errDepositInflight)
	reserve(service.ErrTeamDepositInProgress)
	mr.FastForward(time.Second)
	require.NoError(t, cache.ReleaseInflightBalance(ctx, 17, "ordinary"))
	require.ErrorIs(t, r.fenceTeamDeposit(ctx, 17, "first", "poll"), service.ErrTeamUnsettledPersonalBilling)
	reserve(nil)
}
