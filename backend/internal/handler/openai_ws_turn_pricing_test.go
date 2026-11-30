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
		at, sendAt     time.Time
		sale, sendSale float64
		err            error
	}
	observations := make(chan observation, 32)
	for i := 0; i < cap(observations); i++ {
		go func() {
			got, ctx := p.forTurn(2, time.Time{})
			send, err := p.forSend(2, context.Background())
			observations <- observation{at: got, sale: svc.ResolveUserGroupRateMultiplier(ctx, 55, group.ID, .9),
				sendAt: service.OpenAIPricingAtFromContext(send), sendSale: svc.ResolveUserGroupRateMultiplier(send, 55, group.ID, .9), err: err}
		}()
	}
	updated := make(chan struct{})
	go func() { p.freeze(3, second, at.Add(2*time.Minute)); close(updated) }()
	for i := 0; i < cap(observations); i++ {
		got := <-observations
		require.Equal(t, at.Add(time.Minute), got.at)
		require.Equal(t, .7, got.sale)
		require.NoError(t, got.err)
		require.Equal(t, service.OpenAIPricingAtFromContext(second), got.sendAt)
		require.Equal(t, got.sale, got.sendSale)
	}
	<-updated
	_, removed := p.forTurn(1, at)
	require.Nil(t, removed, "completed old turns must not accumulate")
	require.Len(t, p.snapshots, 2)
	_, err := p.forSend(1, context.Background())
	require.Error(t, err, "retired send pricing must not borrow the current turn")
	for turn, rate := range map[int]float64{2: .7, 3: .7} {
		live, cancel := context.WithCancel(context.Background())
		got, err := p.forSend(turn, live)
		require.NoError(t, err)
		require.Equal(t, rate, svc.ResolveUserGroupRateMultiplier(got, 55, group.ID, 9))
		require.Nil(t, got.Value(ctxkey.Group))
		cancel()
		require.ErrorIs(t, got.Err(), context.Canceled)
	}
	// Detached asynchronous usage keeps only the primitive sale, never a gate
	// or original request context from the new send-pricing handoff.
	_, bill := p.forTurn(3, at)
	require.True(t, service.OpenAIPricingAtFromContext(bill).IsZero())
	account := &service.Account{ID: 5}
	vetoed, _ := service.OpenAIProfitControlVeto(bill, account)
	require.False(t, vetoed)
}

func TestOpenAIWSTurnSendSnapshotKeepsPriceAndDisableDecisions(t *testing.T) {
	var p openAIWSTurnPricing
	svc := &service.OpenAIGatewayService{}
	group := &service.Group{ID: 902, Platform: service.PlatformOpenAI, Status: service.StatusActive, Hydrated: true, RateMultiplier: .3, ProfitControlEnabled: true}
	base := context.WithValue(context.Background(), ctxkey.Group, group)
	first, at := svc.WithOpenAIRequestPricingContext(base, &group.ID)
	p.freeze(1, first, time.Time{}) // passthrough's original first-frame fallback
	send, err := p.forSend(1, context.Background())
	require.NoError(t, err)
	require.Equal(t, at, service.OpenAIPricingAtFromContext(send))
	rate := .4
	account := &service.Account{ID: 5, RateMultiplier: &rate}
	vetoed, _ := service.OpenAIProfitControlVeto(send, account)
	require.True(t, vetoed)
	off := *group
	off.ProfitControlEnabled = false
	next, nextAt := svc.WithOpenAITurnPricingContext(context.WithValue(base, ctxkey.Group, &off), &group.ID)
	p.freeze(2, next, nextAt)
	send, err = p.forSend(2, send)
	require.NoError(t, err)
	vetoed, _ = service.OpenAIProfitControlVeto(send, account)
	require.False(t, vetoed, "an earlier enabled gate must not survive the next turn's explicit disable")
	// A second freeze of the same admitted turn never replaces its decision.
	p.freeze(2, first, at.Add(time.Hour))
	send, err = p.forSend(2, context.Background())
	require.NoError(t, err)
	require.Equal(t, nextAt, service.OpenAIPricingAtFromContext(send))
	vetoed, _ = service.OpenAIProfitControlVeto(send, account)
	require.False(t, vetoed)
	_, err = p.forSend(3, send)
	require.True(t, service.IsOpenAITurnAdmissionError(err))
}

func TestOpenAIWSTurnPricingTransfersOnlyItsOwnBillingModels(t *testing.T) {
	var p openAIWSTurnPricing
	svc := &service.OpenAIGatewayService{}
	for turn, model := range []string{"public-first", "public-second"} {
		source := context.WithValue(t.Context(), ctxkey.RequestedPublicModel, model)
		source = service.WithAPIKeyMappedModel(source, model+"-key-mapped")
		priced, at := svc.WithOpenAITurnPricingContext(source, nil)
		p.freeze(turn+1, priced, at)
	}
	for turn, model := range map[int]string{1: "public-first", 2: "public-second"} {
		live := service.WithAPIKeyMappedModel(context.WithValue(t.Context(), ctxkey.RequestedPublicModel, "connection-model"), "connection-key-model")
		send, err := p.forSend(turn, live)
		require.NoError(t, err)
		public, known := service.RequestedPublicModelFromContext(send)
		require.True(t, known)
		require.Equal(t, model, public)
		require.Equal(t, model+"-key-mapped", service.APIKeyMappedModelFromContext(send))
		_, bill := p.forTurn(turn, time.Time{})
		_, known = service.RequestedPublicModelFromContext(bill)
		require.False(t, known, "deferred billing retains no request model or full gate")
		require.Empty(t, service.APIKeyMappedModelFromContext(bill))
	}
}
