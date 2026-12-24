package service

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/google/uuid"
)

var (
	ErrTeamFundingUnavailable = infraerrors.ServiceUnavailable("TEAM_FUNDING_UNAVAILABLE", "Team funding is unavailable for this request")
	ErrTeamFundingForbidden   = infraerrors.Forbidden("TEAM_FUNDING_FORBIDDEN", "The team key is not eligible for this request")
	ErrTeamFundingBalance     = infraerrors.Forbidden("TEAM_BALANCE_INSUFFICIENT", "The team balance does not cover this request")
	ErrTeamFundingBudget      = infraerrors.TooManyRequests("TEAM_BUDGET_EXCEEDED", "The request would exceed a team budget")
)

// TeamUsageFundingScope is derived only from the authenticated key and its sale group.
type TeamUsageFundingScope struct {
	LeaseID                           string
	CredentialDigest                  string `json:"-"`
	TeamID, UserID, APIKeyID, GroupID int64
}

// UsageKeyLimits are the authoritative limits for a scoped wallet admission.
// Accounting uses them even when the credential cache predates a limit change.
type UsageKeyLimits struct {
	Quota, RateLimit5h, RateLimit1d, RateLimit7d float64
}

// Apply only to a request-local key: auth caches can outlive an operator limit change.
func (l UsageKeyLimits) applyTo(key *APIKey) {
	key.Quota, key.RateLimit5h, key.RateLimit1d, key.RateLimit7d = l.Quota, l.RateLimit5h, l.RateLimit1d, l.RateLimit7d
}

type teamUsageFundingStore interface {
	ReserveTeamUsageFunding(context.Context, TeamUsageFundingScope, float64) (UsageKeyLimits, error)
	ReleaseTeamUsageFunding(context.Context, TeamUsageFundingScope) error
}

type teamUsageFundingKey struct{}

type teamUsageFunding struct {
	store     teamUsageFundingStore
	scope     TeamUsageFundingScope
	limits    UsageKeyLimits
	rate      requestUserGroupRate
	pricingAt time.Time
	handedOff atomic.Bool
	done      sync.Once
}

func teamUsageFundingFromContext(ctx context.Context) *teamUsageFunding {
	if ctx == nil {
		return nil
	}
	funding, _ := ctx.Value(teamUsageFundingKey{}).(*teamUsageFunding)
	return funding
}

// CopyTeamUsageFunding carries only the bound settlement identity into a worker.
func CopyTeamUsageFunding(dst, src context.Context) context.Context {
	if funding := teamUsageFundingFromContext(src); funding != nil {
		return context.WithValue(dst, teamUsageFundingKey{}, funding)
	}
	return dst
}

// HandOffTeamUsageFunding is called before scheduling non-droppable settlement.
// Once handed off only the transaction/recovery worker may release the reservation.
func HandOffTeamUsageFunding(ctx context.Context) bool {
	funding := teamUsageFundingFromContext(ctx)
	if funding == nil {
		return false
	}
	funding.handedOff.Store(true)
	return true
}

func (f *teamUsageFunding) handlerDone() {
	f.done.Do(func() {
		if f.handedOff.Load() {
			return
		}
		// Client cancellation must not leave an undispatched reservation.
		ctx, stop := detachedBillingContext(context.Background())
		defer stop()
		if err := f.store.ReleaseTeamUsageFunding(ctx, f.scope); err != nil {
			logger.LegacyPrintf("team.funding", "release failed: team=%d key=%d lease=%s: %v",
				f.scope.TeamID, f.scope.APIKeyID, f.scope.LeaseID, err)
		}
	})
}

func bindTeamUsageFunding(ctx context.Context, key *APIKey) (*APIKey, error) {
	funding := teamUsageFundingFromContext(ctx)
	if funding == nil {
		// An explicitly admitted lease can be supplied by a durable replay.
		if key != nil && key.TeamID != nil && key.FundingLeaseID == "" {
			return nil, ErrTeamFundingUnavailable
		}
		return key, nil
	}
	scope := funding.scope
	if key == nil || valueOrZero(key.TeamID) != scope.TeamID || key.UserID != scope.UserID ||
		key.ID != scope.APIKeyID || valueOrZero(key.GroupID) != scope.GroupID ||
		(key.FundingLeaseID != "" && key.FundingLeaseID != scope.LeaseID) {
		return nil, ErrUsageBillingRequestConflict
	}
	copy := *key
	copy.FundingLeaseID = scope.LeaseID
	funding.limits.applyTo(&copy)
	return &copy, nil
}

// WithTeamUsagePricing resolves the base customer rate once, before a team
// estimate. The caller carries the same context into billing and routing.
func (s *BillingCacheService) WithTeamUsagePricing(ctx context.Context, key *APIKey) (context.Context, error) {
	if s == nil || (s.cfg != nil && s.cfg.RunMode == config.RunModeSimple) ||
		key == nil || valueOrZero(key.TeamID) <= 0 || key.User == nil || key.User.ID != key.UserID ||
		key.Group == nil || key.Group.ID <= 0 || key.Group.ID != valueOrZero(key.GroupID) || key.Group.IsSubscriptionType() {
		return ctx, ErrTeamFundingUnavailable
	}
	rate := key.Group.RateMultiplier
	frozen := requestUserGroupRateFromContext(ctx)
	if frozen.userID == key.UserID && frozen.groupID == key.Group.ID {
		rate = frozen.multiplier
	} else if s.userGroupRateRepo != nil {
		overridden, err := s.userGroupRateRepo.GetByUserAndGroup(ctx, key.UserID, key.Group.ID)
		if err != nil {
			return ctx, ErrTeamFundingUnavailable.WithCause(err)
		}
		if overridden != nil {
			rate = *overridden
		}
	}
	if rate < 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
		return ctx, ErrTeamFundingUnavailable
	}
	ctx = context.WithValue(ctx, requestUserGroupRateKey{}, requestUserGroupRate{key.UserID, key.Group.ID, rate})
	if !GatewayTokenRequestPricingAtFromContext(ctx).IsZero() {
		return ctx, nil
	}
	if OpenAIPricingAtFromContext(ctx).IsZero() {
		ctx = context.WithValue(ctx, openAIPricingAtCtxKey{}, timezone.Now())
	}
	return ctx, nil
}

// ReserveTeamUsageFunds does not use the personal Redis availability or its
// fail-open config. Only a committed, bounded team reservation permits a send.
func (s *BillingCacheService) ReserveTeamUsageFunds(ctx context.Context, key *APIKey, amount float64) (context.Context, func(), error) {
	if s == nil || key == nil || valueOrZero(key.TeamID) <= 0 || key.UserID <= 0 || key.ID <= 0 ||
		valueOrZero(key.GroupID) <= 0 || !validUsageFundingAmount(amount) || teamUsageFundingFromContext(ctx) != nil {
		return ctx, nil, ErrTeamFundingUnavailable
	}
	store, ok := s.apiKeyRateLimitLoader.(teamUsageFundingStore)
	if !ok {
		return ctx, nil, ErrTeamFundingUnavailable
	}
	rate := requestUserGroupRateFromContext(ctx)
	if rate.userID != key.UserID || rate.groupID != *key.GroupID {
		return ctx, nil, ErrTeamFundingUnavailable
	}
	pricingAt := GatewayTokenRequestPricingAtFromContext(ctx)
	if pricingAt.IsZero() {
		pricingAt = OpenAIPricingAtFromContext(ctx)
	}
	funding := &teamUsageFunding{
		store: store,
		scope: TeamUsageFundingScope{LeaseID: uuid.NewString(), TeamID: *key.TeamID, UserID: key.UserID, APIKeyID: key.ID, GroupID: *key.GroupID},
		rate:  rate, pricingAt: pricingAt,
	}
	// Recheck the credential after queuing. A completed rotation must not
	// authorize another send using the previous credential.
	if isTeamCredential(key.Key) {
		funding.scope.CredentialDigest = teamStoredKey(key.Key)
	}
	limits, err := store.ReserveTeamUsageFunding(ctx, funding.scope, QuantizeUsageBillingAmount(amount))
	if err != nil {
		return ctx, nil, err
	}
	funding.limits = limits
	return context.WithValue(ctx, teamUsageFundingKey{}, funding), funding.handlerDone, nil
}
