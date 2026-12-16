package service

import (
	"context"
	"math"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/shopspring/decimal"
)

// Equal compares optional site IDs by value, including after decoding a journal event.
func (a *AgentBillingSnapshot) Equal(b *AgentBillingSnapshot) bool {
	if a == nil || b == nil {
		return a == b
	}
	if (a.SubsiteID == nil) != (b.SubsiteID == nil) || (a.SubsiteID != nil && *a.SubsiteID != *b.SubsiteID) {
		return false
	}
	x, y := *a, *b
	x.SubsiteID, y.SubsiteID = nil, nil
	return x == y
}

func (a AgentBillingSnapshot) validTerms() bool {
	if a.AgentUserID <= 0 || a.GroupID <= 0 || (a.SubsiteID != nil && *a.SubsiteID <= 0) ||
		a.PurchaseMultiplier > a.SellMultiplier || a.SellMultiplier > 100 {
		return false
	}
	for _, v := range []float64{a.CustomerRateMultiplier, a.PurchaseMultiplier, a.SellMultiplier} {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	for _, v := range []float64{a.PurchaseMultiplier, a.SellMultiplier} {
		rate := decimal.NewFromFloat(v)
		if !rate.Equal(rate.Round(6)) {
			return false
		}
	}
	return true
}

// Funding settles in NUMERIC(20,8). Fail before staging an unrepresentable debit.
func validUsageFundingAmount(amount float64) bool {
	return amount >= 0 && amount < 1e12
}

// WithBaseCost prices a copy of the admitted terms. Quotes, execution and
// recovery use identical NUMERIC(20,8) rounding, including half-quantum ties.
func (a AgentBillingSnapshot) WithBaseCost(cost float64) (AgentBillingSnapshot, error) {
	if !a.validTerms() || !validUsageFundingAmount(cost) {
		return AgentBillingSnapshot{}, ErrUsageBillingRequestConflict
	}
	base := decimal.NewFromFloat(cost).Round(UsageBillingMonetaryScale)
	buy := base.Mul(decimal.NewFromFloat(a.PurchaseMultiplier)).Round(UsageBillingMonetaryScale)
	sell := base.Mul(decimal.NewFromFloat(a.SellMultiplier)).Round(UsageBillingMonetaryScale)
	a.BaseCost, a.CustomerCost = base.InexactFloat64(), sell.InexactFloat64()
	a.PurchaseAmount, a.CommissionAmount = buy.InexactFloat64(), sell.Sub(buy).InexactFloat64()
	if !validUsageFundingAmount(a.BaseCost) || !validUsageFundingAmount(a.CustomerCost) {
		return AgentBillingSnapshot{}, ErrUsageBillingRequestConflict
	}
	if a.SubsiteID != nil {
		id := *a.SubsiteID
		a.SubsiteID = &id
	}
	return a, nil
}

func (k *APIKey) hasUsageFunding() bool {
	return k != nil && (k.TeamID != nil || k.AgentPricing != nil || k.FundingLeaseID != "")
}

func (k *APIKey) validateUsageFunding(user *User, subscription, simple bool) error {
	if user == nil || user.ID <= 0 || k.UserID != user.ID || k.ID <= 0 || simple ||
		(k.TeamID != nil && *k.TeamID <= 0) || k.FundingLeaseID != strings.TrimSpace(k.FundingLeaseID) {
		return ErrUsageBillingRequestConflict
	}
	a := k.AgentPricing
	if (k.TeamID != nil || a != nil) && (subscription || (k.Group != nil && k.Group.IsSubscriptionType())) {
		return ErrUsageBillingRequestConflict
	}
	if a != nil && (!a.validTerms() || a.AgentUserID == user.ID || k.GroupID == nil || *k.GroupID != a.GroupID ||
		k.Group == nil || k.Group.ID != a.GroupID) {
		return ErrUsageBillingRequestConflict
	}
	return nil
}

// Use the existing request-scoped customer rate for both gateway families.
// Account, peak and model factors apply afterwards. The agent sale is last.
func usageFundingContext(ctx context.Context, key *APIKey, user *User, sub *UserSubscription, cfg *config.Config) (context.Context, error) {
	if !key.hasUsageFunding() {
		return ctx, nil
	}
	if err := key.validateUsageFunding(user, sub != nil, cfg != nil && cfg.RunMode == config.RunModeSimple); err != nil {
		return ctx, err
	}
	a := key.AgentPricing
	if a == nil {
		if funding := teamUsageFundingFromContext(ctx); funding != nil {
			return context.WithValue(ctx, requestUserGroupRateKey{}, funding.rate), nil
		}
		return ctx, nil
	}
	rate := requestUserGroupRate{userID: user.ID, groupID: a.GroupID, multiplier: a.CustomerRateMultiplier}
	if frozen := requestUserGroupRateFromContext(ctx); frozen.userID == user.ID && frozen.groupID == a.GroupID && frozen.multiplier != rate.multiplier {
		return ctx, ErrUsageBillingRequestConflict
	}
	return context.WithValue(ctx, requestUserGroupRateKey{}, rate), nil
}

// Keep immutable price components and account procurement on their original basis.
func (u *UsageLog) applyAgentSale(a AgentBillingSnapshot) error {
	if u.GroupID == nil || *u.GroupID != a.GroupID {
		return ErrUsageBillingRequestConflict
	}
	if u.AgentPricing != nil {
		if !u.AgentPricing.Equal(&a) || u.ActualCost != a.CustomerCost {
			return ErrUsageBillingRequestConflict
		}
		return nil
	}
	u.AgentPricing = &a
	u.ActualCost = a.CustomerCost
	u.RateMultiplier *= a.SellMultiplier
	if u.CustomerCostDetails != nil {
		d := *u.CustomerCostDetails
		d.ActualCost = a.CustomerCost
		d.Multiplier *= a.SellMultiplier
		d.ImageMinimumCharge *= a.SellMultiplier
		d.ImageMinimumChargeAdjustment *= a.SellMultiplier
		if d.ProbePenalty != nil {
			penalty := *d.ProbePenalty
			penalty.ActualCost, penalty.MinimumCharge = a.CustomerCost, a.CustomerCost
			penalty.Adjustment = QuantizeUsageBillingAmount(a.CustomerCost - QuantizeUsageBillingAmount(d.TotalCost*d.Multiplier))
			penalty.OutputTokenPrice *= a.SellMultiplier
			if a.SellMultiplier == 0 {
				penalty.BillingOutputTokens = penalty.OriginalOutputTokens
			}
			d.ProbePenalty = &penalty
		}
		u.CustomerCostDetails = &d
	}
	return nil
}
