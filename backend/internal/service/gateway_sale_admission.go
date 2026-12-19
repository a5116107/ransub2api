package service

import (
	"context"
	"net"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
)

var (
	ErrGatewaySaleUnavailable = infraerrors.ServiceUnavailable("SCOPED_BILLING_UNAVAILABLE", "Scoped pricing is unavailable for this request")
	ErrGatewaySaleForbidden   = infraerrors.Forbidden("SITE_ACCESS_DENIED", "This account or sale group does not belong to this site")
)

// GatewaySalePrices is a non-cached result of one authoritative price read.
// A site must have explicit terms for every selected group. On the main site,
// a group without a resale contract retains its ordinary price.
type GatewaySalePrices struct {
	SubsiteID, PrimaryGroupID int64
	// BoundGroups also includes live, authorized groups without resale terms.
	// This distinguishes a legitimate ordinary group from a stale binding.
	BoundGroups map[int64]string
	ByGroup     map[int64]AgentBillingSnapshot
	KeyLimits   UsageKeyLimits
}

type gatewaySalePriceStore interface {
	ReadGatewaySalePrices(context.Context, int64, int64, []int64, string) (*GatewaySalePrices, error)
}

type gatewaySaleAuthorityKey struct{}
type gatewaySaleAuthority struct {
	keyID, userID int64
	prices        *GatewaySalePrices
	pricingAt     time.Time
}

type admittedGatewaySaleKey struct{}
type admittedGatewaySaleTerms struct {
	userID    int64
	terms     AgentBillingSnapshot
	pricingAt time.Time
}

func gatewaySaleHost(host string) string {
	if bare, _, err := net.SplitHostPort(host); err == nil {
		host = bare
	}
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

// WithGatewaySaleAuthority reads only after credential and principal checks.
// Host only narrows an already authenticated scope. No forwarded header enters.
func (s *APIKeyService) WithGatewaySaleAuthority(ctx context.Context, key *APIKey, host string) (context.Context, error) {
	if s == nil || key == nil {
		return ctx, ErrGatewaySaleUnavailable
	}
	store, ok := s.apiKeyRepo.(gatewaySalePriceStore)
	if !ok {
		// Local/in-memory repository implementations have no reseller catalog.
		return ctx, nil
	}
	if s.localAuth != nil || key.User == nil || key.User.ID != key.UserID {
		return ctx, ErrGatewaySaleUnavailable
	}
	release, err := s.acquireAPIKeyAuthLookup(ctx)
	if err != nil {
		return ctx, ErrGatewaySaleUnavailable.WithCause(err)
	}
	defer release()
	queryCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	prices, err := store.ReadGatewaySalePrices(queryCtx, key.ID, key.UserID, key.ConfiguredGroupIDs(), gatewaySaleHost(host))
	if err != nil {
		return ctx, err
	}
	if prices == nil {
		if ctx.Value(gatewaySaleAuthorityKey{}) != nil {
			return context.WithValue(ctx, gatewaySaleAuthorityKey{}, nil), nil
		}
		return ctx, nil
	}
	if valueOrZero(key.GroupID) != prices.PrimaryGroupID {
		return ctx, ErrGatewaySaleForbidden
	}
	return context.WithValue(ctx, gatewaySaleAuthorityKey{}, gatewaySaleAuthority{key.ID, key.UserID, prices, timezone.Now()}), nil
}

// BindGatewaySale binds the candidate or final group without mutating an auth
// cache entry. Both selection and forwarding use the same database snapshot.
func BindGatewaySale(ctx context.Context, key *APIKey) (*APIKey, error) {
	authority, ok := ctx.Value(gatewaySaleAuthorityKey{}).(gatewaySaleAuthority)
	if !ok {
		return key, nil
	}
	if key == nil || key.ID != authority.keyID || key.UserID != authority.userID || key.User == nil || key.User.ID != authority.userID {
		return nil, ErrGatewaySaleForbidden
	}
	groupID := valueOrZero(key.GroupID)
	if platform, bound := authority.prices.BoundGroups[groupID]; !bound || key.Group == nil || key.Group.Platform != platform {
		return nil, ErrGatewaySaleForbidden
	}
	terms, present := authority.prices.ByGroup[groupID]
	if !present {
		if authority.prices.SubsiteID != 0 {
			return nil, ErrGatewaySaleForbidden
		}
		return key, nil
	}
	out := *key
	out.AgentPricing = &terms
	limits := authority.prices.KeyLimits
	out.Quota, out.RateLimit5h, out.RateLimit1d, out.RateLimit7d = limits.Quota, limits.RateLimit5h, limits.RateLimit1d, limits.RateLimit7d
	if valueOrZero(terms.SubsiteID) != authority.prices.SubsiteID {
		return nil, ErrGatewaySaleForbidden
	}
	if out.TeamID != nil {
		return nil, ErrGatewaySaleUnavailable
	}
	if err := out.validateUsageFunding(out.User, false, false); err != nil {
		return nil, ErrGatewaySaleUnavailable.WithCause(err)
	}
	out.gatewaySaleAdmitted = true
	return &out, nil
}

// HasAdmittedGatewaySale reports an authority-created, request-local price.
func (k *APIKey) HasAdmittedGatewaySale() bool {
	return k != nil && k.gatewaySaleAdmitted && k.AgentPricing != nil
}

// ScopedFundingError names the wallets restricted to the funded text path.
func (k *APIKey) ScopedFundingError() error {
	if k.HasAdmittedGatewaySale() {
		return ErrGatewaySaleUnavailable
	}
	if k != nil && k.TeamID != nil {
		return ErrTeamFundingUnavailable
	}
	return nil
}

// SameGatewaySaleOwner rechecks access, not the price of an admitted request.
// A newly funded WS turn must not keep using an old personal authorization.
func (k *APIKey) SameGatewaySaleOwner(latest *APIKey) bool {
	if !k.HasAdmittedGatewaySale() || !latest.HasAdmittedGatewaySale() {
		return k.HasAdmittedGatewaySale() == latest.HasAdmittedGatewaySale()
	}
	a, b := k.AgentPricing, latest.AgentPricing
	return a.GroupID == b.GroupID && a.AgentUserID == b.AgentUserID && valueOrZero(a.SubsiteID) == valueOrZero(b.SubsiteID)
}

// WithAdmittedGatewaySale publishes only the selected terms to pricing and
// profitability. The usage task receives the same request-local Key copy.
func WithAdmittedGatewaySale(ctx context.Context, key *APIKey) context.Context {
	if !key.HasAdmittedGatewaySale() {
		if ctx.Value(admittedGatewaySaleKey{}) != nil {
			return context.WithValue(ctx, admittedGatewaySaleKey{}, nil)
		}
		return ctx
	}
	authority, ok := ctx.Value(gatewaySaleAuthorityKey{}).(gatewaySaleAuthority)
	if !ok || authority.keyID != key.ID || authority.userID != key.UserID {
		return ctx
	}
	return context.WithValue(ctx, admittedGatewaySaleKey{}, admittedGatewaySaleTerms{key.UserID, *key.AgentPricing, authority.pricingAt})
}

func admittedGatewaySale(ctx context.Context, userID, groupID int64) (admittedGatewaySaleTerms, bool) {
	sale, ok := ctx.Value(admittedGatewaySaleKey{}).(admittedGatewaySaleTerms)
	return sale, ok && sale.userID == userID && sale.terms.GroupID == groupID
}

// gatewaySaleProfitBasis separates the customer's base rate (for usage) from
// the platform's purchase revenue (for procurement admission).
func gatewaySaleProfitBasis(ctx context.Context, userID int64, group *Group, resolve func(context.Context, int64, int64, float64) float64) (float64, float64) {
	if sale, ok := admittedGatewaySale(ctx, userID, group.ID); ok {
		return sale.terms.CustomerRateMultiplier, sale.terms.CustomerRateMultiplier * sale.terms.PurchaseMultiplier
	}
	rate := group.RateMultiplier
	if userID > 0 {
		rate = resolve(ctx, userID, group.ID, rate)
	}
	return rate, rate
}
