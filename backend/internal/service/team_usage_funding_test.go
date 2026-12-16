//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type teamFundingLifetimeStore struct {
	scope    TeamUsageFundingScope
	amount   float64
	releases int
}

func (*teamFundingLifetimeStore) GetRateLimitData(context.Context, int64) (*APIKeyRateLimitData, error) {
	panic("team estimates must not read personal/cache quota")
}
func (s *teamFundingLifetimeStore) ReserveTeamUsageFunding(_ context.Context, scope TeamUsageFundingScope, amount float64) (TeamUsageKeyLimits, error) {
	s.scope, s.amount = scope, amount
	return TeamUsageKeyLimits{Quota: 1, RateLimit5h: 2, RateLimit1d: 3, RateLimit7d: 4}, nil
}
func (s *teamFundingLifetimeStore) ReleaseTeamUsageFunding(ctx context.Context, scope TeamUsageFundingScope) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if scope != s.scope {
		return ErrUsageBillingRequestConflict
	}
	s.releases++
	return nil
}

func TestTeamUsageFundingCancellationAndHandoff(t *testing.T) {
	for _, handedOff := range []bool{false, true} {
		name := "cancelled-before-submit"
		if handedOff {
			name = "detached-worker-owns-lease"
		}
		t.Run(name, func(t *testing.T) {
			team, group := int64(34), int64(56)
			user := &User{ID: 12}
			key := &APIKey{ID: 33, User: user, UserID: user.ID, TeamID: &team, GroupID: &group, Group: &Group{ID: group, RateMultiplier: .75}}
			store := &teamFundingLifetimeStore{}
			s := &BillingCacheService{apiKeyRateLimitLoader: store}
			parent, stop := context.WithCancel(t.Context())
			defer stop()
			priced, err := s.WithTeamUsagePricing(parent, key)
			require.NoError(t, err)
			admitted, done, err := s.ReserveTeamUsageFunds(priced, key, .0123456789)
			require.NoError(t, err)
			require.Equal(t, .01234568, store.amount)
			require.Empty(t, key.FundingLeaseID)

			if handedOff {
				require.True(t, HandOffTeamUsageFunding(admitted))
				frozenAt := OpenAIPricingAtFromContext(priced)
				next, at := (&OpenAIGatewayService{}).WithOpenAIRequestPricingContext(admitted, &group)
				require.Equal(t, frozenAt, at)
				require.Equal(t, .75, requestUserGroupRateFromContext(next).multiplier)

				detached := CopyTeamUsageFunding(t.Context(), admitted)
				overlay, err := bindTeamUsageFunding(detached, key)
				require.NoError(t, err)
				require.NotSame(t, key, overlay)
				require.Equal(t, store.scope.LeaseID, overlay.FundingLeaseID)
				require.Equal(t, []float64{1, 2, 3, 4}, []float64{overlay.Quota, overlay.RateLimit5h, overlay.RateLimit1d, overlay.RateLimit7d})
				require.Zero(t, key.Quota, "shared auth snapshot is immutable")
				exactPricing, err := usageFundingContext(detached, overlay, user, nil, nil)
				require.NoError(t, err)
				require.Equal(t, .75, requestUserGroupRateFromContext(exactPricing).multiplier)
				moved := *key
				wrongGroup := group + 1
				moved.GroupID = &wrongGroup
				_, err = bindTeamUsageFunding(detached, &moved)
				require.ErrorIs(t, err, ErrUsageBillingRequestConflict)
			}
			stop()
			done()
			done()
			if handedOff {
				require.Zero(t, store.releases, "request cancellation cannot release a submitted debit")
			} else {
				require.Equal(t, 1, store.releases, "cancellation releases its exact unsent reservation once")
			}
			_, err = bindTeamUsageFunding(t.Context(), key)
			require.ErrorIs(t, err, ErrTeamFundingUnavailable)
		})
	}
}
