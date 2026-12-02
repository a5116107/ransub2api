package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	gocache "github.com/patrickmn/go-cache"
	"github.com/stretchr/testify/require"
)

type userGroupRateResolverRepoStub struct {
	UserGroupRateRepository

	rate  *float64
	err   error
	calls int
}

func (s *userGroupRateResolverRepoStub) GetByUserAndGroup(ctx context.Context, userID, groupID int64) (*float64, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return s.rate, nil
}

func TestNewUserGroupRateResolver_Defaults(t *testing.T) {
	resolver := newUserGroupRateResolver(nil, nil, 0, nil, "")

	require.NotNil(t, resolver)
	require.NotNil(t, resolver.cache)
	require.Equal(t, defaultUserGroupRateCacheTTL, resolver.cacheTTL)
	require.NotNil(t, resolver.sf)
	require.Equal(t, "service.gateway", resolver.logComponent)
}

func TestUserGroupRateResolverResolve_FallbackForNilResolverAndInvalidIDs(t *testing.T) {
	var nilResolver *userGroupRateResolver
	require.Equal(t, 1.4, nilResolver.Resolve(context.Background(), 101, 202, 1.4))

	resolver := newUserGroupRateResolver(nil, nil, time.Second, nil, "service.test")
	require.Equal(t, 1.4, resolver.Resolve(context.Background(), 0, 202, 1.4))
	require.Equal(t, 1.4, resolver.Resolve(context.Background(), 101, 0, 1.4))
}

func TestUserGroupRateResolverResolve_InvalidCacheEntryLoadsRepoAndCaches(t *testing.T) {
	resetGatewayHotpathStatsForTest()

	rate := 1.7
	repo := &userGroupRateResolverRepoStub{rate: &rate}
	cache := gocache.New(time.Minute, time.Minute)
	cache.Set("101:202", "bad-cache", time.Minute)
	resolver := newUserGroupRateResolver(repo, cache, time.Minute, nil, "service.test")

	got := resolver.Resolve(context.Background(), 101, 202, 1.2)
	require.Equal(t, rate, got)
	require.Equal(t, 1, repo.calls)

	cached, ok := cache.Get("101:202")
	require.True(t, ok)
	require.Equal(t, rate, cached)

	hit, miss, load, _, fallback := GatewayUserGroupRateCacheStats()
	require.Equal(t, int64(0), hit)
	require.Equal(t, int64(1), miss)
	require.Equal(t, int64(1), load)
	require.Equal(t, int64(0), fallback)
}

func TestGatewayServiceGetUserGroupRateMultiplier_FallbacksAndUsesExistingResolver(t *testing.T) {
	var nilSvc *GatewayService
	require.Equal(t, 1.3, nilSvc.getUserGroupRateMultiplier(context.Background(), 101, 202, 1.3))

	rate := 1.9
	repo := &userGroupRateResolverRepoStub{rate: &rate}
	resolver := newUserGroupRateResolver(repo, nil, time.Minute, nil, "service.gateway")
	svc := &GatewayService{userGroupRateResolver: resolver}

	got := svc.getUserGroupRateMultiplier(context.Background(), 101, 202, 1.2)
	require.Equal(t, rate, got)
	require.Equal(t, 1, repo.calls)
}

func TestUserGroupRateSnapshotIsIdentityScopedAndDoesNotChangeLegacyRequests(t *testing.T) {
	for _, mode := range []string{"enabled", "disabled", "suppressed"} {
		t.Run(mode, func(t *testing.T) {
			group := profitControlTestGroup(995, 0, 0)
			rate, changed := .4, .7
			repo := &userGroupRateResolverRepoStub{rate: &rate}
			resolver := newUserGroupRateResolver(repo, nil, time.Minute, nil, "service.test")
			svc := &OpenAIGatewayService{userGroupRateResolver: resolver}
			ctx := context.WithValue(profitControlTestCtx(group), ctxkey.UserID, int64(55))
			if mode == "disabled" {
				group.ProfitControlEnabled = false
			}
			if mode == "suppressed" {
				ctx = WithOpenAIProfitControlSuppressed(ctx)
			}
			ctx, _ = svc.WithOpenAIRequestPricingContext(ctx, &group.ID)
			// First resolve in a legacy request is still served by its cache.
			require.Equal(t, rate, svc.ResolveUserGroupRateMultiplier(ctx, 55, group.ID, group.RateMultiplier))
			repo.rate = &changed
			resolver.cache.Flush()
			expected := changed
			if mode == "enabled" {
				expected = rate
			}
			require.Equal(t, expected, svc.ResolveUserGroupRateMultiplier(ctx, 55, group.ID, group.RateMultiplier))
			require.Equal(t, changed, svc.ResolveUserGroupRateMultiplier(ctx, 56, group.ID, group.RateMultiplier))
			require.Equal(t, changed, svc.ResolveUserGroupRateMultiplier(ctx, 55, group.ID+1, group.RateMultiplier))
			fresh, _ := svc.WithOpenAIRequestPricingContext(ctx, &group.ID)
			require.Equal(t, changed, svc.ResolveUserGroupRateMultiplier(fresh, 55, group.ID, group.RateMultiplier))
		})
	}
}

func TestUserGroupRateSnapshotConcurrentDeferredReadsAreStable(t *testing.T) {
	group := profitControlTestGroup(996, 0, 0)
	group.RateMultiplier = .4
	type privateKey struct{}
	parent := context.WithValue(profitControlTestCtx(group), ctxkey.UserID, int64(55))
	parent = context.WithValue(parent, privateKey{}, "request-body-marker")
	parent, _ = (&OpenAIGatewayService{}).WithOpenAIRequestPricingContext(parent, &group.ID)
	worker, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	copied := WithUsageUserGroupRate(worker, parent)
	require.Nil(t, copied.Value(privateKey{}))
	require.Nil(t, copied.Value(ctxkey.Group))
	expectedDeadline, _ := worker.Deadline()
	gotDeadline, _ := copied.Deadline()
	require.Equal(t, expectedDeadline, gotDeadline)
	values := make(chan float64, 32)
	for i := 0; i < cap(values); i++ {
		go func() { values <- (*userGroupRateResolver)(nil).Resolve(copied, 55, group.ID, .9) }()
	}
	for i := 0; i < cap(values); i++ {
		require.Equal(t, .4, <-values)
	}
	empty := WithUsageUserGroupRate(copied, context.Background())
	require.Equal(t, .9, (*userGroupRateResolver)(nil).Resolve(empty, 55, group.ID, .9), "missing turn never inherits connection pricing")
}
