//go:build unit

package repository

import (
	"math"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestBalanceSettlementScope(t *testing.T) {
	amount := 1.0
	id := int64(7)
	mode := string(service.BillingModeToken)
	base := service.UsageBillingCommand{BalanceCost: amount, QuotedActualCost: &amount}
	usage := service.UsageLog{BillingMode: &mode}
	require.True(t, canQueueBalance(&base, &usage))
	require.False(t, canQueueBalance(&base, nil), "direct Apply must stay synchronous")
	for name, mutate := range map[string]func(*service.UsageBillingCommand){
		"team":                func(c *service.UsageBillingCommand) { c.TeamID = &id },
		"funding lease":       func(c *service.UsageBillingCommand) { c.FundingLeaseID = "lease" },
		"agent":               func(c *service.UsageBillingCommand) { c.AgentPricing = &service.AgentBillingSnapshot{} },
		"subscription":        func(c *service.UsageBillingCommand) { c.SubscriptionID = &id },
		"subscription cost":   func(c *service.UsageBillingCommand) { c.SubscriptionCost = 1 },
		"subscription wallet": func(c *service.UsageBillingCommand) { c.BillingType = service.BillingTypeSubscription },
		"unquoted":            func(c *service.UsageBillingCommand) { c.QuotedActualCost = nil },
		"free":                func(c *service.UsageBillingCommand) { c.BalanceCost = 0 },
		"negative":            func(c *service.UsageBillingCommand) { c.BalanceCost = -1 },
		"infinite":            func(c *service.UsageBillingCommand) { c.BalanceCost = math.Inf(1) },
		"nan":                 func(c *service.UsageBillingCommand) { c.BalanceCost = math.NaN() },
		"image":               func(c *service.UsageBillingCommand) { c.ImageCount = 1 },
		"media":               func(c *service.UsageBillingCommand) { c.MediaType = "video" },
	} {
		t.Run(name, func(t *testing.T) {
			c := base
			mutate(&c)
			require.False(t, canQueueBalance(&c, &usage))
		})
	}
	for name, mutate := range map[string]func(*service.UsageLog){
		"agent":       func(u *service.UsageLog) { u.AgentPricing = &service.AgentBillingSnapshot{} },
		"video":       func(u *service.UsageLog) { u.VideoCount = 1 },
		"image":       func(u *service.UsageLog) { u.ImageCount = 1 },
		"media":       func(u *service.UsageLog) { media := "audio"; u.MediaType = &media },
		"per request": func(u *service.UsageLog) { mode := "per_request"; u.BillingMode = &mode },
	} {
		t.Run("usage "+name, func(t *testing.T) {
			u := usage
			mutate(&u)
			require.False(t, canQueueBalance(&base, &u))
		})
	}
}
