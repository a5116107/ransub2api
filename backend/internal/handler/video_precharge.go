package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func (h *OpenAIGatewayHandler) loadPrechargedVideo(c *gin.Context, key *service.APIKey, taskID string) (*service.VideoPrecharge, error) {
	repo := h.videoPrecharges
	if h.cfg != nil && h.cfg.RunMode == config.RunModeSimple && repo == nil {
		return nil, nil
	}
	if repo == nil {
		h.errorResponse(c, 503, "api_error", "Video billing unavailable")
		return nil, service.ErrBillingServiceUnavailable
	}
	v, found := middleware.PrepaidVideoRead(c.Request.Context(), key, taskID)
	var err error
	if !found {
		v, err = repo.FindVideo(c.Request.Context(), key.UserID, key.ID, taskID)
	}
	if err != nil {
		h.errorResponse(c, 503, "api_error", "Video billing unavailable")
		return nil, err
	}
	if v == nil {
		return nil, nil
	}
	if v.Task.Protocol != string(service.OpenAIVideoEndpointCreate) || v.Task.UserID != key.UserID || v.Task.APIKeyID != key.ID || v.Task.TaskID != taskID || v.UpstreamID == "" || v.Task.Platform != service.PlatformOpenAI || !sameVideoGroup(key.GroupID, v.Task.GroupID) {
		h.errorResponse(c, 404, "not_found_error", "Video request not found")
		return nil, service.ErrUsageBillingRequestConflict
	}
	return v, nil
}

func videoRequestIdempotencyKey(c *gin.Context) string {
	raw := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if raw == "" {
		raw = strings.TrimSpace(c.GetHeader("X-Client-Request-ID"))
	}
	if raw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func sameVideoGroup(a, b *int64) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func (h *OpenAIGatewayHandler) createPrechargedVideo(ctx context.Context, c *gin.Context, key *service.APIKey, account *service.Account, sub *service.UserSubscription, info service.GrokMediaRequestInfo, body []byte, contentType, startedAt, platform string, releaseAccount func()) {
	repo := h.videoPrecharges
	if repo == nil || account.Platform != service.PlatformOpenAI {
		h.errorResponse(c, 503, "api_error", "Video precharge unavailable")
		return
	}
	created, err := time.Parse(time.RFC3339Nano, startedAt)
	if err != nil {
		created = time.Now()
	}
	task := service.VideoTask{ID: uuid.NewString(), TaskID: "video_proxy_" + uuid.NewString(), UserID: key.UserID, APIKeyID: key.ID, AccountID: account.ID, GroupID: key.GroupID, Platform: account.Platform, Model: clientRequestedModel(c, info.Model), Protocol: string(service.OpenAIVideoEndpointCreate), Endpoint: GetInboundEndpoint(c), CreatedAt: created.UTC(), RequestedResolution: &info.Resolution, RequestedDurationSeconds: &info.DurationSeconds}
	v, err := h.gatewayService.QuoteVideo(ctx, task, key, account, sub, info.Model, platform, h.apiKeyService)
	if err != nil {
		if errors.Is(err, service.ErrModelPricingUnavailable) {
			h.errorResponse(c, 400, "video_price_missing", "Configure a video price for this model and resolution")
			return
		}
		h.errorResponse(c, 503, "api_error", "Could not confirm video price")
		return
	}
	var reservation *service.InflightReservation
	if h.billingCacheService != nil && h.billingCacheService.InflightReservationEnabled() {
		reservation, err = h.billingCacheService.ReserveFixedCharge(ctx, key.User, key, key.Group, sub, v.Amount)
		if err != nil {
			status, code, message, _ := billingErrorDetails(err)
			h.errorResponse(c, status, code, message)
			return
		}
		defer reservation.Release()
	}
	idem := videoRequestIdempotencyKey(c)
	reserveCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = repo.ReserveVideo(reserveCtx, v, idem)
	cancel()
	if err != nil {
		switch {
		case errors.Is(err, service.ErrVideoDuplicate):
			h.errorResponse(c, 409, "duplicate_video", "Video submission already recorded; check the existing task before retrying")
		case errors.Is(err, service.ErrAPIKeyNotFound):
			h.errorResponse(c, http.StatusUnauthorized, "invalid_api_key", "API key is no longer active")
		case errors.Is(err, service.ErrAPIKeyRateLimit5hExceeded), errors.Is(err, service.ErrAPIKeyRateLimit1dExceeded),
			errors.Is(err, service.ErrAPIKeyRateLimit7dExceeded), errors.Is(err, service.ErrInsufficientBalance),
			errors.Is(err, service.ErrAPIKeyQuotaExhausted), errors.Is(err, service.ErrUserPlatformDailyQuotaExhausted),
			errors.Is(err, service.ErrUserPlatformWeeklyQuotaExhausted), errors.Is(err, service.ErrUserPlatformMonthlyQuotaExhausted):
			status, code, msg, _ := billingErrorDetails(err)
			h.errorResponse(c, status, code, msg)
		default:
			h.errorResponse(c, 503, "api_error", "Could not confirm video precharge; contact support before retrying")
		}
		return
	}
	if !h.invalidateVideoFunding(ctx, repo, v) {
		write, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		_ = h.recordVideoOutcome(write, repo, v, "rejected")
		h.errorResponse(c, 503, "video_billing_sync_pending", "Video was not sent; refund confirmation pending")
		return
	}
	reservation.Release() // The SQL hold is now visible; do not count it twice in flight.
	dispatch := &service.VideoDispatch{TaskID: task.TaskID, BeforeSend: func() error {
		return repo.BeginVideoDispatch(ctx, task.ID)
	}}
	result, ack, forwardErr := h.gatewayService.ForwardOpenAIVideo(service.WithVideoDispatch(ctx, dispatch), c, account, service.OpenAIVideoEndpointCreate, "", "", body, contentType, info)
	releaseAccount()
	// Do not let cancellation erase evidence of a paid upstream submission.
	write, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
	defer cancelWrite()
	if dispatch.UpstreamID != "" {
		err = repo.AcceptVideo(write, task.ID, dispatch.UpstreamID)
		if err != nil && write.Err() == nil {
			err = repo.AcceptVideo(write, task.ID, dispatch.UpstreamID)
		}
		if err == nil {
			v.UpstreamID, v.State = dispatch.UpstreamID, "submitted"
			h.observePrechargedResult(write, v, result, service.OpenAIVideoEndpointCreate)
		}
	} else {
		outcome := "unknown"
		if !dispatch.Sent || dispatch.Rejected {
			outcome = "rejected"
		}
		err = h.recordVideoOutcome(write, repo, v, outcome)
	}
	if err != nil {
		slog.Error("video submission needs reconciliation", "task_uuid", task.ID)
	}
	if forwardErr != nil || ack == nil || err != nil {
		if !service.IsUpstreamModerationDenied(forwardErr) && !c.Writer.Written() && !service.IsResponseCommitted(c) {
			h.errorResponse(c, http.StatusBadGateway, "video_submission_unconfirmed", "Video submission could not be confirmed. Contact support before retrying")
		}
		return
	}
	h.gatewayService.ReportOpenAIAccountScheduleResult(account, result.UpstreamModel, true, nil, nil)
	ack.WriteResponse()
}

func (h *OpenAIGatewayHandler) observePrechargedResult(ctx context.Context, v *service.VideoPrecharge, result *service.OpenAIForwardResult, endpoint service.GrokMediaEndpoint) {
	repo := h.videoPrecharges
	if repo == nil || result == nil || result.ResponseID != v.Task.TaskID {
		return
	}
	status := result.VideoTaskTerminalStatus
	if endpoint == service.OpenAIVideoEndpointContent && result.VideoCount == 1 {
		status = "completed"
	}
	// A later GET can supply missing metadata but must never repeat settlement.
	switch v.State {
	case "submitted":
	case "settled":
		if status != "completed" {
			return
		}
	case "refunded":
		if status != "failed" {
			return
		}
	default:
		return
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if v.State == "submitted" && status != "" {
		if err := h.recordVideoOutcome(write, repo, v, status); err != nil {
			slog.Warn("video settlement pending", "task_uuid", v.Task.ID)
		}
	}
	if len(result.VideoTaskReceiptBody) > 0 {
		receipt, err := service.ParseVideoTaskReceipt(&v.Task, service.OpenAIVideoEndpointStatus, result.VideoTaskReceiptBody)
		if err == nil && repo.SaveVideoReceipt(write, v.Task.ID, receipt) != nil {
			slog.Warn("video task receipt persistence failed", "task_uuid", v.Task.ID)
		}
	}
}

func (h *OpenAIGatewayHandler) recordVideoOutcome(ctx context.Context, repo service.VideoPrechargeRepository, v *service.VideoPrecharge, outcome string) error {
	if err := repo.ObserveVideo(ctx, v.Task.ID, outcome); err != nil {
		return err
	}
	if outcome == "unknown" {
		slog.Warn("video submission needs review", "task_uuid", v.Task.ID)
		return nil
	}
	// A competing observer may have committed the opposite decision.
	state, err := repo.FinalizeVideo(ctx, v.Task.ID)
	if err != nil {
		return err
	}
	v.State = state
	if !h.invalidateVideoFunding(ctx, repo, v) {
		return service.ErrBillingServiceUnavailable
	}
	return nil
}

func (h *OpenAIGatewayHandler) invalidateVideoFunding(ctx context.Context, repo service.VideoPrechargeRepository, v *service.VideoPrecharge) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	c := &v.Event.Command
	var err error
	if cache := h.billingCacheService; cache != nil {
		if c.BalanceCost > 0 {
			err = errors.Join(err, cache.InvalidateUserBalance(ctx, c.UserID))
		}
		if c.SubscriptionID != nil && v.Task.GroupID != nil {
			err = errors.Join(err, cache.InvalidateSubscription(ctx, c.UserID, *v.Task.GroupID))
		}
		if c.APIKeyRateLimitCost > 0 {
			err = errors.Join(err, cache.InvalidateAPIKeyRateLimit(ctx, c.APIKeyID))
		}
		if c.PlatformQuotaCost > 0 {
			err = errors.Join(err, cache.InvalidateDurablePlatformQuota(ctx, c.UserID, c.PlatformQuotaPlatform))
		}
	}
	if h.apiKeyService != nil {
		err = errors.Join(err, h.apiKeyService.InvalidateAuthCacheByUserIDChecked(ctx, c.UserID))
	}
	if err == nil {
		err = repo.AckVideoCache(ctx, v.Task.ID, v.State)
	}
	if err != nil {
		slog.Warn("video billing cache refresh pending", "task_uuid", v.Task.ID)
	}
	return err == nil
}
