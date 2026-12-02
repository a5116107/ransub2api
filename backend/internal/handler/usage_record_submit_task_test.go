package handler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func newUsageRecordTestPool(t *testing.T) *service.UsageRecordWorkerPool {
	t.Helper()
	pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
		WorkerCount:           1,
		QueueSize:             8,
		TaskTimeout:           time.Second,
		OverflowPolicy:        "drop",
		OverflowSamplePercent: 0,
		AutoScaleEnabled:      false,
	})
	t.Cleanup(pool.Stop)
	return pool
}

func TestGatewayHandlerSubmitUsageRecordTask_WithPool(t *testing.T) {
	pool := newUsageRecordTestPool(t)
	h := &GatewayHandler{usageRecordWorkerPool: pool}

	done := make(chan struct{})
	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		close(done)
	})

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("task not executed")
	}
}

func TestGatewayHandlerSubmitUsageRecordTask_WithoutPoolSyncFallback(t *testing.T) {
	h := &GatewayHandler{}
	var called atomic.Bool

	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("expected deadline in fallback context")
		}
		called.Store(true)
	})

	require.True(t, called.Load())
}

func TestGatewayHandlerSubmitUsageRecordTask_NilTask(t *testing.T) {
	h := &GatewayHandler{}
	require.NotPanics(t, func() {
		h.submitUsageRecordTask(context.Background(), nil)
	})
}

func TestGatewayHandlerSubmitUsageRecordTask_WithoutPool_TaskPanicRecovered(t *testing.T) {
	h := &GatewayHandler{}
	var called atomic.Bool

	require.NotPanics(t, func() {
		h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
			panic("usage task panic")
		})
	})

	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		called.Store(true)
	})
	require.True(t, called.Load(), "panic 后后续任务应仍可执行")
}

func TestOpenAIGatewayHandlerSubmitUsageRecordTask_WithPool(t *testing.T) {
	pool := newUsageRecordTestPool(t)
	h := &OpenAIGatewayHandler{usageRecordWorkerPool: pool}

	done := make(chan struct{})
	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		close(done)
	})

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("task not executed")
	}
}

func TestOpenAIGatewayHandlerSubmitUsageRecordTask_WithoutPoolSyncFallback(t *testing.T) {
	h := &OpenAIGatewayHandler{}
	var called atomic.Bool

	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("expected deadline in fallback context")
		}
		called.Store(true)
	})

	require.True(t, called.Load())
}

func TestOpenAIGatewayHandlerSubmitUsageRecordTask_NilTask(t *testing.T) {
	h := &OpenAIGatewayHandler{}
	require.NotPanics(t, func() {
		h.submitUsageRecordTask(context.Background(), nil)
	})
}

func TestOpenAIGatewayHandlerSubmitUsageRecordTask_WithoutPool_TaskPanicRecovered(t *testing.T) {
	h := &OpenAIGatewayHandler{}
	var called atomic.Bool

	require.NotPanics(t, func() {
		h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
			panic("usage task panic")
		})
	})

	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		called.Store(true)
	})
	require.True(t, called.Load(), "panic 后后续任务应仍可执行")
}

func TestOpenAIGatewayHandlerSubmitMandatoryUsageRecordTask_DroppedTaskSyncFallback(t *testing.T) {
	pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
		WorkerCount:           1,
		QueueSize:             1,
		TaskTimeout:           time.Second,
		OverflowPolicy:        "drop",
		OverflowSamplePercent: 0,
		AutoScaleEnabled:      false,
	})
	t.Cleanup(pool.Stop)
	h := &OpenAIGatewayHandler{usageRecordWorkerPool: pool}

	block := make(chan struct{})
	release := make(chan struct{})
	pool.Submit(func(ctx context.Context) {
		close(block)
		<-release
	})
	<-block
	pool.Submit(func(ctx context.Context) {})

	var called atomic.Bool
	h.submitMandatoryUsageRecordTask(context.Background(), func(ctx context.Context) {
		called.Store(true)
	})
	close(release)

	require.True(t, called.Load(), "mandatory usage task must run synchronously when async submit is dropped")
}

func TestOpenAIGatewayHandlerSubmitOpenAIUsageRecordTask_ImageResultUsesMandatoryFallback(t *testing.T) {
	pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
		WorkerCount:           1,
		QueueSize:             1,
		TaskTimeout:           time.Second,
		OverflowPolicy:        "drop",
		OverflowSamplePercent: 0,
		AutoScaleEnabled:      false,
	})
	t.Cleanup(pool.Stop)
	h := &OpenAIGatewayHandler{usageRecordWorkerPool: pool}

	block := make(chan struct{})
	release := make(chan struct{})
	pool.Submit(func(ctx context.Context) {
		close(block)
		<-release
	})
	<-block
	pool.Submit(func(ctx context.Context) {})

	var called atomic.Bool
	h.submitOpenAIUsageRecordTask(context.Background(), &service.OpenAIForwardResult{ImageCount: 1}, func(ctx context.Context) {
		called.Store(true)
	})
	close(release)

	require.True(t, called.Load(), "image usage task must be mandatory when async submit is dropped")
}

func TestOpenAIGatewayHandlerSubmitOpenAIUsageRecordTask_SearchCountUsesMandatoryFallback(t *testing.T) {
	pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
		WorkerCount:           1,
		QueueSize:             1,
		TaskTimeout:           time.Second,
		OverflowPolicy:        "drop",
		OverflowSamplePercent: 0,
		AutoScaleEnabled:      false,
	})
	t.Cleanup(pool.Stop)
	h := &OpenAIGatewayHandler{usageRecordWorkerPool: pool}

	block := make(chan struct{})
	release := make(chan struct{})
	pool.Submit(func(ctx context.Context) {
		close(block)
		<-release
	})
	<-block
	pool.Submit(func(ctx context.Context) {})

	var called atomic.Bool
	h.submitOpenAIUsageRecordTask(context.Background(), &service.OpenAIForwardResult{SearchCount: 3}, func(ctx context.Context) {
		called.Store(true)
	})
	close(release)

	require.True(t, called.Load(), "search surcharge usage task must be mandatory when async submit is dropped")
}

func TestUsageRecordTaskKeepsAdmittedSaleWithoutRequestContext(t *testing.T) {
	for _, kind := range []string{"openai-sync", "gateway-sync", "openai-worker", "gateway-worker", "mandatory"} {
		t.Run(kind, func(t *testing.T) {
			group := &service.Group{ID: 901, Platform: service.PlatformOpenAI, Status: service.StatusActive, Hydrated: true, RateMultiplier: .4, ProfitControlEnabled: true}
			base, cancel := context.WithCancel(context.Background())
			type privateKey struct{}
			base = context.WithValue(base, privateKey{}, "request-body-marker")
			base = context.WithValue(base, ctxkey.Group, group)
			base = context.WithValue(base, ctxkey.UserID, int64(55))
			base, _ = (&service.OpenAIGatewayService{}).WithOpenAIRequestPricingContext(base, &group.ID)
			cancel()
			var pool *service.UsageRecordWorkerPool
			if kind == "openai-worker" || kind == "gateway-worker" {
				pool = newUsageRecordTestPool(t)
			}
			type observation struct {
				err                    error
				private, group         any
				openai, gateway, other float64
			}
			done := make(chan observation, 1)
			check := func(ctx context.Context) {
				done <- observation{ctx.Err(), ctx.Value(privateKey{}), ctx.Value(ctxkey.Group),
					(&service.OpenAIGatewayService{}).ResolveUserGroupRateMultiplier(ctx, 55, group.ID, .9),
					(&service.GatewayService{}).ResolveUserGroupRateMultiplier(ctx, 55, group.ID, .9),
					(&service.OpenAIGatewayService{}).ResolveUserGroupRateMultiplier(ctx, 56, group.ID, .9)}
			}
			switch kind {
			case "gateway-sync", "gateway-worker":
				(&GatewayHandler{usageRecordWorkerPool: pool}).submitUsageRecordTask(base, check)
			case "mandatory":
				(&OpenAIGatewayHandler{}).submitMandatoryUsageRecordTask(base, check)
			default:
				(&OpenAIGatewayHandler{usageRecordWorkerPool: pool}).submitUsageRecordTask(base, check)
			}
			select {
			case got := <-done:
				require.NoError(t, got.err, "billing outlives client cancellation")
				require.Nil(t, got.private)
				require.Nil(t, got.group, "worker does not inherit prompt or auth context")
				require.Equal(t, .4, got.openai)
				require.Equal(t, .4, got.gateway)
				require.Equal(t, .9, got.other, "never borrow another user sale")
			case <-time.After(5 * time.Second):
				t.Fatal("billing task did not settle")
			}
		})
	}
}

type usageMetadataSnapshotContext struct {
	context.Context
	calls *atomic.Int64
}

func (c usageMetadataSnapshotContext) Value(key any) any { c.calls.Add(1); return c.Context.Value(key) }

func TestUsageRecordTaskCapturesAllowlistedMetadataBeforeQueueing(t *testing.T) {
	calls := &atomic.Int64{}
	parent := usageMetadataSnapshotContext{Context: context.WithValue(context.Background(), ctxkey.RequestID, "request-id"), calls: calls}
	task, abandon := wrapUsageRecordTaskContext(parent, func(ctx context.Context) { require.Equal(t, "request-id", ctx.Value(ctxkey.RequestID)) })
	defer abandon()
	captured := calls.Load()
	require.Positive(t, captured)
	task(context.Background())
	require.Equal(t, captured, calls.Load(), "executing a delayed bill must not visit the original request context")
}
