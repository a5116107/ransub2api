package handler

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestSubmitUsageRecordTaskCopiesRequestContext(t *testing.T) {
	parent := context.WithValue(context.Background(), ctxkey.ClientRequestID, "client-request-123")
	parent = context.WithValue(parent, ctxkey.RequestID, "request-456")

	var gotClientRequestID string
	var gotRequestID string
	h := &GatewayHandler{}
	h.submitUsageRecordTask(parent, func(ctx context.Context) {
		gotClientRequestID, _ = ctx.Value(ctxkey.ClientRequestID).(string)
		gotRequestID, _ = ctx.Value(ctxkey.RequestID).(string)
	})

	require.Equal(t, "client-request-123", gotClientRequestID)
	require.Equal(t, "request-456", gotRequestID)
}

func TestOpenAISubmitUsageRecordTaskCopiesRequestContext(t *testing.T) {
	parent := context.WithValue(context.Background(), ctxkey.ClientRequestID, "openai-client-request-123")
	parent = context.WithValue(parent, ctxkey.RequestID, "openai-request-456")

	var gotClientRequestID string
	var gotRequestID string
	h := &OpenAIGatewayHandler{}
	h.submitUsageRecordTask(parent, func(ctx context.Context) {
		gotClientRequestID, _ = ctx.Value(ctxkey.ClientRequestID).(string)
		gotRequestID, _ = ctx.Value(ctxkey.RequestID).(string)
	})

	require.Equal(t, "openai-client-request-123", gotClientRequestID)
	require.Equal(t, "openai-request-456", gotRequestID)
}

func TestUsageRecordTaskKeepsOnlyBillingPlatformScalars(t *testing.T) {
	type privateBodyKey struct{}
	for _, mode := range []string{"resolved", "forced", "both", "none"} {
		t.Run(mode, func(t *testing.T) {
			parent, cancel := context.WithDeadline(t.Context(), time.Now().Add(time.Minute))
			defer cancel()
			parent = context.WithValue(parent, privateBodyKey{}, "private prompt and authentication graph")
			parent = context.WithValue(parent, ctxkey.Group, &service.Group{ID: 55, Platform: service.PlatformComposite})
			resolved, forced := "", ""
			if mode == "resolved" || mode == "both" {
				resolved = service.PlatformAnthropic
				parent = service.WithResolvedTargetPlatform(parent, resolved)
			}
			if mode == "forced" || mode == "both" {
				forced = service.PlatformOpenAI
				parent = context.WithValue(parent, ctxkey.ForcePlatform, forced)
			}
			runs := 0
			task, abandon := wrapUsageRecordTaskContext(parent, func(ctx context.Context) {
				runs++
				require.NoError(t, ctx.Err(), "a canceled client must not cancel the bill")
				_, deadline := ctx.Deadline()
				require.False(t, deadline)
				require.Nil(t, ctx.Value(privateBodyKey{}))
				require.Nil(t, ctx.Value(ctxkey.Group))
				got, _ := service.ResolvedTargetPlatformFromContext(ctx)
				require.Equal(t, resolved, got)
				force, _ := ctx.Value(ctxkey.ForcePlatform).(string)
				require.Equal(t, forced, force)
			})
			defer abandon()
			cancel()
			worker := service.WithResolvedTargetPlatform(context.Background(), service.PlatformGemini)
			worker = context.WithValue(worker, ctxkey.ForcePlatform, service.PlatformGemini)
			task(worker) // A new task must also retire a previous worker's platform.
			require.Equal(t, 1, runs)
		})
	}
}
