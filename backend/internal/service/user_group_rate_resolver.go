package service

import (
	"context"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	gocache "github.com/patrickmn/go-cache"
	"golang.org/x/sync/singleflight"
)

type userGroupRateResolver struct {
	repo         UserGroupRateRepository
	cache        *gocache.Cache
	cacheTTL     time.Duration
	sf           *singleflight.Group
	logComponent string
}

// Only primitive billing identity and the already resolved base rate survive
// into a deferred bill. No request, gate, credential or prompt is retained.
type requestUserGroupRate struct {
	userID, groupID int64
	multiplier      float64
}

type requestUserGroupRateKey struct{}

func requestUserGroupRateFromContext(ctx context.Context) requestUserGroupRate {
	if ctx == nil {
		return requestUserGroupRate{}
	}
	if rate, present := ctx.Value(requestUserGroupRateKey{}).(requestUserGroupRate); present {
		return rate // An explicit empty value ends a preceding turn's snapshot.
	}
	if gate, _ := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate); gate != nil {
		return gate.userGroupRate
	}
	return requestUserGroupRate{}
}

// WithUsageUserGroupRate copies only the admitted sale-rate value to a new
// context. The receiver's cancellation/deadline and unrelated values remain its
// own; an empty source never borrows an earlier turn's sale.
func WithUsageUserGroupRate(ctx, source context.Context) context.Context {
	return context.WithValue(ctx, requestUserGroupRateKey{}, requestUserGroupRateFromContext(source))
}

func withProfitControlSaleGate(ctx context.Context, gate *openAIProfitControlGate) context.Context {
	ctx = context.WithValue(ctx, openAIProfitControlGateCtxKey{}, gate)
	if gate != nil && gate.userGroupRate.userID > 0 && gate.userGroupRate.groupID > 0 {
		ctx = context.WithValue(ctx, requestUserGroupRateKey{}, gate.userGroupRate)
	}
	return ctx
}

func newUserGroupRateResolver(repo UserGroupRateRepository, cache *gocache.Cache, cacheTTL time.Duration, sf *singleflight.Group, logComponent string) *userGroupRateResolver {
	if cacheTTL <= 0 {
		cacheTTL = defaultUserGroupRateCacheTTL
	}
	if cache == nil {
		cache = gocache.New(cacheTTL, time.Minute)
	}
	if logComponent == "" {
		logComponent = "service.gateway"
	}
	if sf == nil {
		sf = &singleflight.Group{}
	}

	return &userGroupRateResolver{
		repo:         repo,
		cache:        cache,
		cacheTTL:     cacheTTL,
		sf:           sf,
		logComponent: logComponent,
	}
}

func (r *userGroupRateResolver) Resolve(ctx context.Context, userID, groupID int64, groupDefaultMultiplier float64) float64 {
	if rate := requestUserGroupRateFromContext(ctx); userID > 0 && groupID > 0 && rate.userID == userID && rate.groupID == groupID {
		return rate.multiplier
	}
	if r == nil || userID <= 0 || groupID <= 0 {
		return groupDefaultMultiplier
	}

	key := fmt.Sprintf("%d:%d", userID, groupID)
	if r.cache != nil {
		if cached, ok := r.cache.Get(key); ok {
			if multiplier, castOK := cached.(float64); castOK {
				userGroupRateCacheHitTotal.Add(1)
				return multiplier
			}
		}
	}
	if r.repo == nil {
		return groupDefaultMultiplier
	}
	userGroupRateCacheMissTotal.Add(1)

	value, err, shared := r.sf.Do(key, func() (any, error) {
		if r.cache != nil {
			if cached, ok := r.cache.Get(key); ok {
				if multiplier, castOK := cached.(float64); castOK {
					userGroupRateCacheHitTotal.Add(1)
					return multiplier, nil
				}
			}
		}

		userGroupRateCacheLoadTotal.Add(1)
		userRate, repoErr := r.repo.GetByUserAndGroup(ctx, userID, groupID)
		if repoErr != nil {
			return nil, repoErr
		}

		multiplier := groupDefaultMultiplier
		if userRate != nil {
			multiplier = *userRate
		}
		if r.cache != nil {
			r.cache.Set(key, multiplier, r.cacheTTL)
		}
		return multiplier, nil
	})
	if shared {
		userGroupRateCacheSFSharedTotal.Add(1)
	}
	if err != nil {
		userGroupRateCacheFallbackTotal.Add(1)
		logger.LegacyPrintf(r.logComponent, "get user group rate failed, fallback to group default: user=%d group=%d err=%v", userID, groupID, err)
		return groupDefaultMultiplier
	}

	multiplier, ok := value.(float64)
	if !ok {
		userGroupRateCacheFallbackTotal.Add(1)
		return groupDefaultMultiplier
	}
	return multiplier
}
