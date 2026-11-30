package handler

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestOpenAIWSTurnPricingKeepsEachAdmittedTurn(t *testing.T) {
	var p openAIWSTurnPricing
	at := time.Date(2026, time.November, 30, 8, 0, 0, 0, time.UTC)
	original, sale := p.forTurn(1, at)
	require.Equal(t, at, original)
	require.Nil(t, sale)
	svc := &service.OpenAIGatewayService{}
	group := &service.Group{ID: 902, Platform: service.PlatformOpenAI, Status: service.StatusActive, Hydrated: true, RateMultiplier: .4, ProfitControlEnabled: true}
	parent := context.WithValue(context.Background(), ctxkey.Group, group)
	parent = context.WithValue(parent, ctxkey.UserID, int64(55))
	first, _ := svc.WithOpenAIRequestPricingContext(parent, &group.ID)
	p.freeze(1, first, time.Time{})
	initialAt, initialSale := p.forTurn(1, at)
	require.Equal(t, at, initialAt, "passthrough's first frame uses TurnStarted")
	require.Equal(t, .4, svc.ResolveUserGroupRateMultiplier(initialSale, 55, group.ID, .9))
	p.freeze(1, first, at)
	// A later auth snapshot has a different sale. The preceding callback may
	// still be queued when this turn is admitted.
	newer := *group
	newer.RateMultiplier = .7
	nextParent := context.WithValue(parent, ctxkey.Group, &newer)
	second, _ := svc.WithOpenAITurnPricingContext(nextParent, &newer.ID)
	p.freeze(2, second, at.Add(time.Minute))
	p.freeze(1, second, at.Add(time.Hour))
	for turn, rate := range map[int]float64{1: .4, 2: .7} {
		got, ctx := p.forTurn(turn, time.Time{})
		require.Equal(t, at.Add(time.Duration(turn-1)*time.Minute), got)
		require.Equal(t, rate, svc.ResolveUserGroupRateMultiplier(ctx, 55, group.ID, .9))
		require.Nil(t, ctx.Value(ctxkey.Group), "only the primitive snapshot survives")
	}
	type observation struct {
		at   time.Time
		sale float64
	}
	observations := make(chan observation, 32)
	for i := 0; i < cap(observations); i++ {
		go func() {
			got, ctx := p.forTurn(2, time.Time{})
			observations <- observation{got, svc.ResolveUserGroupRateMultiplier(ctx, 55, group.ID, .9)}
		}()
	}
	updated := make(chan struct{})
	go func() { p.freeze(3, second, at.Add(2*time.Minute)); close(updated) }()
	for i := 0; i < cap(observations); i++ {
		got := <-observations
		require.Equal(t, at.Add(time.Minute), got.at)
		require.Equal(t, .7, got.sale)
	}
	<-updated
	_, removed := p.forTurn(1, at)
	require.Nil(t, removed, "completed old turns must not accumulate")
	require.Len(t, p.snapshots, 2)
}
