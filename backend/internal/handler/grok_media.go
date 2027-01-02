package handler

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/regional/ledger"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// GrokImages handles xAI image generation/editing through Grok groups.
func (h *OpenAIGatewayHandler) GrokImages(c *gin.Context) {
	endpoint := service.GrokMediaEndpointImagesGenerations
	if strings.Contains(c.Request.URL.Path, "/images/edits") {
		endpoint = service.GrokMediaEndpointImagesEdits
	}
	h.handleGrokMedia(c, endpoint, "")
}

// GrokVideoGeneration handles xAI video generation through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoGeneration(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideosGenerations, "")
}

// GrokVideoEdit handles asynchronous xAI video edits through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoEdit(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideosEdits, "")
}

// GrokVideoExtension handles asynchronous xAI video extensions through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoExtension(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideosExtensions, "")
}

// GrokVideoStatus handles xAI video status retrieval through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoStatus(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideoStatus, c.Param("request_id"))
}

// GrokVideoContent proxies downloadable video content through the task's upstream account.
func (h *OpenAIGatewayHandler) GrokVideoContent(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideoContent, c.Param("request_id"))
}

// ForwardRegionalVideoQuery also serves the regional funds gate: only an
// authenticated lookup may leave the receiving node before local admission.
func (h *OpenAIGatewayHandler) ForwardRegionalVideoQuery(c *gin.Context, endpoint service.GrokMediaEndpoint, taskID string) bool {
	if h == nil || h.gatewayService == nil || !endpoint.IsVideoLookupRequest() || strings.TrimSpace(taskID) == "" {
		return false
	}
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		return false
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		return false
	}
	handled, err := h.gatewayService.ForwardRegionalVideoQuery(c, endpoint, taskID, apiKey, subject.UserID)
	if err != nil {
		requestLogger(c, "handler.openai_gateway.grok_media", zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", apiKey.ID), zap.String("endpoint", string(endpoint))).Info("grok_media.regional_query_failed", zap.Error(err))
		if !c.Writer.Written() {
			h.errorResponse(c, http.StatusServiceUnavailable, "upstream_key_admission_unavailable", "Video request origin is temporarily unavailable")
		}
	}
	return handled || err != nil
}

// AuthorizeRegionalVideoFundsRequest requires a ready financial authority for
// creation; the adapter must still reserve and start before sending. Existing
// tasks authenticate their permanent owner independently of new admission.
func (h *OpenAIGatewayHandler) AuthorizeRegionalVideoFundsRequest(c *gin.Context, endpoint service.GrokMediaEndpoint, taskID string) bool {
	if h == nil || h.gatewayService == nil || h.gatewayService.RegionalFundsReadiness() == nil || c == nil || c.Request == nil {
		return false
	}
	key, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok || key == nil || key.GroupID == nil || key.Group == nil || *key.GroupID != key.Group.ID {
		return false
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID != key.UserID {
		return false
	}
	if endpoint.IsAsyncVideoCreate() {
		// The adapter installs an exact SQL-derived tariff, then Reserve and
		// Start revalidate it. An auth snapshot is not a price authority.
		funds := h.gatewayService.RegionalFundsReadiness()
		_, supported := funds.Ledger.(ledger.VideoTaskLedger)
		return supported && funds.Check(c.Request.Context()) == nil
	}
	if !endpoint.IsVideoLookupRequest() || strings.TrimSpace(taskID) == "" {
		return false
	}
	accountID, err := h.gatewayService.ResolveMediaVideoRequestAccount(c.Request.Context(), key.GroupID, taskID, subject.UserID, key.ID, endpoint)
	return err == nil && accountID > 0
}

func (h *OpenAIGatewayHandler) handleGrokMedia(c *gin.Context, endpoint service.GrokMediaEndpoint, requestID string) {
	platform := service.PlatformGrok
	noAccountCode, noAccountMessage := "grok_media_no_eligible_account", "No eligible Grok media accounts"
	if endpoint.IsSeedance() {
		platform = service.PlatformOpenAI
		noAccountCode, noAccountMessage = "seedance_no_eligible_account", "No eligible Seedance accounts"
	}
	if endpoint.IsOpenAIVideo() {
		platform = service.PlatformOpenAI
		noAccountCode, noAccountMessage = "openai_video_no_eligible_account", "No eligible OpenAI Videos accounts"
	}
	if endpoint.IsMiniMaxH3() {
		platform = service.PlatformMiniMax
		noAccountCode, noAccountMessage = "minimax_h3_no_eligible_account", "No eligible MiniMax-H3 accounts"
	}
	streamStarted := false
	defer h.recoverResponsesPanic(c, &streamStarted)

	requestStart := time.Now()
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	if endpoint.IsOpenAIVideo() && apiKey.Group != nil && apiKey.Group.Platform == service.PlatformQwen {
		platform = service.PlatformQwen
		noAccountCode, noAccountMessage = "qwen_video_unavailable", "No eligible Qwen video account"
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}

	reqLog := requestLogger(
		c,
		"handler.openai_gateway.grok_media",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
		zap.String("endpoint", string(endpoint)),
	)
	if !h.ensureResponsesDependencies(c, reqLog) {
		return
	}

	var body []byte
	var err error
	if endpoint.RequiresRequestBody() {
		body, err = pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		if err != nil {
			if middleware2.RejectRequestBodyReadError(c, err) {
				return
			}
			if maxErr, ok := extractMaxBytesError(err); ok {
				h.errorResponse(c, http.StatusRequestEntityTooLarge, "invalid_request_error", buildBodyTooLargeMessage(maxErr.Limit))
				return
			}
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to read request body")
			return
		}
		if len(body) == 0 {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
			return
		}
	}

	contentType := c.GetHeader("Content-Type")
	var requestInfo service.GrokMediaRequestInfo
	var wanUnitPrice *float64
	if platform == service.PlatformQwen && endpoint == service.OpenAIVideoEndpointCreate {
		requestInfo, err = service.ParseWanVideoRequest(contentType, body)
		if err != nil {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		wanUnitPrice = h.gatewayService.WanVideoUnitPrice(c.Request.Context(), apiKey, requestInfo.Model, requestInfo.Resolution)
		if wanUnitPrice == nil || *wanUnitPrice <= 0 {
			h.errorResponse(c, http.StatusBadRequest, "video_price_missing", "Configure a Wan price for this resolution")
			return
		}
	} else if endpoint == service.OpenAIVideoEndpointCreate {
		requestInfo, err = service.ParseOpenAIVideoRequest(contentType, body)
		if err != nil {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
	} else {
		requestInfo = service.ParseGrokMediaRequest(contentType, body)
	}
	var miniMaxH3BaseCost *float64
	var miniMaxH3RateMultiplier *float64
	if endpoint.IsMiniMaxH3() {
		requestInfo = service.GrokMediaRequestInfo{}
		if endpoint == service.MiniMaxH3EndpointCreate {
			requestInfo, err = service.ParseMiniMaxH3Request(body)
			if err != nil {
				h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
				return
			}
			// Coordinated funds use the immutable SQL tariff below instead of
			// the legacy floating-point quote and its pending-billing snapshot.
			if h.gatewayService.RegionalFundsReadiness() == nil {
				if apiKey.Group == nil {
					h.errorResponse(c, http.StatusForbidden, "permission_error", "MiniMax-H3 requires a group video price")
					return
				}
				if math.IsNaN(apiKey.Group.RateMultiplier) || math.IsInf(apiKey.Group.RateMultiplier, 0) {
					h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Invalid MiniMax-H3 group multiplier")
					return
				}
				rate := math.Max(0, apiKey.Group.RateMultiplier)
				base, quoteErr := service.QuoteMiniMaxH3Video(apiKey.Group.VideoModelPrices, requestInfo.DurationSeconds)
				if quoteErr != nil {
					h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", quoteErr.Error())
					return
				}
				if math.IsInf(base*rate, 0) {
					h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "MiniMax-H3 price exceeds the supported range")
					return
				}
				miniMaxH3BaseCost = &base
				miniMaxH3RateMultiplier = &rate
			}
		}
	}
	if endpoint == service.SeedanceEndpointCreate {
		requestInfo, err = service.ParseSeedanceRequest(body)
		if err != nil {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
	}
	requestModel := requestInfo.Model
	routingModel := service.NormalizeGrokMediaModelForEndpoint(endpoint, requestModel, requestInfo.HasInputImage())
	if endpoint.IsGenerationRequest() && strings.TrimSpace(requestModel) == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	if endpoint.IsVideoLookupRequest() && strings.TrimSpace(requestID) == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "request_id is required")
		return
	}
	reqLog = reqLog.With(zap.String("model", requestModel))
	setOpsRequestContext(c, requestModel, false)
	setOpsEndpointContext(c, "", int16(service.RequestTypeSync))

	if endpoint.IsGenerationRequest() {
		if !endpoint.IsMiniMaxH3() && !service.GroupAllowsImageGeneration(apiKey.Group) {
			h.errorResponse(c, http.StatusForbidden, "permission_error", service.ImageGenerationPermissionMessage())
			return
		}
		requireAPIKeyQueueCapability(c, service.APIKeyQueueCapabilityImageGeneration)
		if moderationBody := requestInfo.ModerationBody(); len(moderationBody) > 0 {
			decision := h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIImages, requestModel, moderationBody)
			if decision != nil && !decision.AllowNextStage {
				h.openAISecurityAuditError(c, decision)
				return
			}
		}
		imageReleaseFunc, acquired := h.acquireImageGenerationSlot(c, streamStarted)
		if !acquired {
			return
		}
		if imageReleaseFunc != nil {
			defer imageReleaseFunc()
		}
	}

	if h.ForwardRegionalVideoQuery(c, endpoint, requestID) {
		return
	}

	if h.errorPassthroughService != nil {
		service.BindErrorPassthroughService(c, h.errorPassthroughService)
	}
	sessionSeed := body
	if len(sessionSeed) == 0 && strings.TrimSpace(requestID) != "" {
		sessionSeed = []byte(requestID)
	}
	sessionHash := h.gatewayService.GenerateExplicitSessionHash(c, sessionSeed)
	boundLookupAccountID := int64(0)
	var upstreamVideoTaskID string
	var lookupSnapshot *service.GrokVideoPendingBilling
	primaryVideo := endpoint.IsOpenAIVideo() && platform == service.PlatformOpenAI && h.gatewayService.RegionalFundsReadiness() == nil && h.cfg != nil && strings.TrimSpace(h.cfg.Runtime.RegionalFundsFile) == ""
	prechargeCreate := primaryVideo && endpoint == service.OpenAIVideoEndpointCreate && h.cfg.RunMode != config.RunModeSimple
	var prepaid *service.VideoPrecharge
	if endpoint.IsVideoLookupRequest() {
		sessionHash = service.GrokMediaVideoRequestSessionHash(requestID, subject.UserID, apiKey.ID)
		if primaryVideo {
			prepaid, err = h.loadPrechargedVideo(c, apiKey, requestID)
			if err != nil {
				return
			}
		}
		if prepaid != nil {
			boundLookupAccountID = prepaid.Task.AccountID
			upstreamVideoTaskID = prepaid.UpstreamID
		} else {
			boundLookupAccountID, err = h.gatewayService.ResolveMediaVideoRequestAccount(
				c.Request.Context(), apiKey.GroupID, requestID, subject.UserID, apiKey.ID, endpoint,
			)
			if err != nil || boundLookupAccountID <= 0 {
				reqLog.Info("grok_media.video_lookup_owner_binding_missing", zap.Error(err))
				if service.IsUpstreamKeyAdmissionFailure(err) {
					h.handleGrokMediaFailoverExhausted(c, endpoint, &service.UpstreamFailoverError{StatusCode: http.StatusServiceUnavailable, Reason: service.UpstreamKeyAdmissionReason}, false)
					return
				}
				h.errorResponse(c, http.StatusNotFound, "not_found_error", "Video request not found")
				return
			}
			if endpoint.IsOpenAIVideo() {
				task, loadErr := h.gatewayService.LoadGrokVideoPendingBilling(c.Request.Context(), requestID, subject.UserID, apiKey.ID)
				if loadErr != nil || task == nil || task.UpstreamTaskID == "" {
					h.errorResponse(c, http.StatusNotFound, "not_found_error", "Video request not found")
					return
				}
				if platform == service.PlatformQwen {
					if task.WanUnitPrice == nil || *task.WanUnitPrice <= 0 {
						h.errorResponse(c, http.StatusBadGateway, "video_price_missing", "Missing Wan task quote")
						return
					}
					requestInfo.Resolution = task.VideoResolution
					requestInfo.DurationSeconds = task.VideoDurationSeconds
				}
				lookupSnapshot = task
				upstreamVideoTaskID = task.UpstreamTaskID
			}
		}
	}
	fundedVideoRequest := h.gatewayService.RegionalFundsReadiness() != nil && (boundLookupAccountID > 0 || endpoint.IsAsyncVideoCreate())

	subscription, _ := middleware2.GetSubscriptionFromContext(c)
	service.SetOpsLatencyMs(c, service.OpsAuthLatencyMsKey, time.Since(requestStart).Milliseconds())

	userReleaseFunc, acquired := h.acquireResponsesUserSlot(c, subject.UserID, subject.Concurrency, apiKey.ID, apiKey.ConcurrencyLimit, false, &streamStarted, reqLog)
	if !acquired {
		return
	}
	if userReleaseFunc != nil {
		defer userReleaseFunc()
	}

	// Coordinated requests use the SQL funds authority, never the legacy balance
	// cache. Creation reserves before send; existing tasks remain queryable while
	// new admission is paused.
	if prepaid != nil {
		if err := h.billingCacheService.CheckVideoReadRPM(c.Request.Context(), apiKey.User, apiKey.Group); err != nil {
			status, code, message, _ := billingErrorDetails(err)
			h.errorResponse(c, status, code, message)
			return
		}
	} else if !fundedVideoRequest {
		if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
			reqLog.Info("grok_media.billing_eligibility_check_failed", zap.Error(err))
			status, code, message, retryAfter := billingErrorDetails(err)
			if retryAfter > 0 {
				c.Header("Retry-After", strconv.Itoa(retryAfter))
			}
			h.errorResponse(c, status, code, message)
			return
		}

	}
	if !fundedVideoRequest && !prechargeCreate && prepaid == nil {
		inflightEstimate := grokMediaInflightEstimate(endpoint, routingModel, requestInfo, body)
		inflightEstimate.MiniMaxH3BaseCost = miniMaxH3BaseCost
		inflightDone, inflightErr := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription, inflightEstimate)
		if inflightErr != nil {
			status, code, message, retryAfter := billingErrorDetails(inflightErr)
			if retryAfter > 0 {
				c.Header("Retry-After", strconv.Itoa(retryAfter))
			}
			h.errorResponse(c, status, code, message)
			return
		}
		defer inflightDone()
	}
	// Grok 媒体（图片/视频生成与视频查询）按媒体倍率计费，不在 token 利润门
	// 范围内：显式豁免，防止 service 层防御性装门按文本 D 误过滤媒体请求，
	// 也防止已计费的在途视频任务因绑定账号被门排除而查询返回伪 404。
	requestCtx := service.WithOpenAIProfitControlSuppressed(c.Request.Context())
	profitVetoCount := 0
	failedAccountIDs := make(map[int64]struct{})
	sameAccountRetryCount := make(map[int64]int)
	var lastFailoverErr *service.UpstreamFailoverError
	var lastAdmissionErr error
	var oauth429FailoverState service.OpenAIOAuth429FailoverState
	mediaEligibilityRejected := false
	switchCount := 0
	var forbiddenBudget grokForbiddenFailoverBudget
	videoCreateStartedAt := ""
	if endpoint.IsAsyncVideoCreate() {
		videoCreateStartedAt = service.GrokVideoPendingCreatedAtNow()
	}
	maxAccountSwitches := h.maxAccountSwitches
	if maxAccountSwitches <= 0 {
		maxAccountSwitches = 3
	}
	routingStart := time.Now()
	requiredCapability := grokMediaRequiredCapability(endpoint)
	var accountReleaseFunc func()
	releaseAccount := func() {
		if accountReleaseFunc != nil {
			accountReleaseFunc()
			accountReleaseFunc = nil
		}
	}
	defer releaseAccount()

	for {
		releaseAccount()
		if failoverClientGone(c) {
			return
		}
		var selection *service.AccountSelectionResult
		var scheduleDecision service.OpenAIAccountScheduleDecision
		if boundLookupAccountID > 0 {
			selection, scheduleDecision, err = h.gatewayService.SelectMediaVideoRequestAccount(
				requestCtx, apiKey.GroupID, sessionHash, boundLookupAccountID, routingModel, platform,
			)
		} else {
			selection, scheduleDecision, err = h.gatewayService.SelectAccountWithSchedulerForCapability(
				requestCtx,
				apiKey.GroupID,
				"",
				sessionHash,
				routingModel,
				failedAccountIDs,
				service.OpenAIUpstreamTransportHTTPSSE,
				requiredCapability,
				false,
				false,
				false,
				platform,
			)
		}
		// Own an eagerly acquired slot before any rejection or eligibility probe.
		// Forwarding takes over the same once-only release after admission.
		if selection != nil && selection.Acquired {
			selection.ReleaseFunc = h.concurrencyHelper.wrapAccountRelease(requestCtx, selection.ReleaseFunc)
			accountReleaseFunc = selection.ReleaseFunc
		}
		if err != nil {
			if failoverClientGone(c) {
				reqLog.Info("grok_media.account_select_aborted_client_disconnected", zap.Error(err))
				return
			}
			if lastAdmissionErr != nil {
				h.handleTurnAdmissionError(c, lastAdmissionErr, false)
				return
			}
			if boundLookupAccountID > 0 && errors.Is(err, service.ErrNoAvailableAccounts) {
				h.errorResponse(c, http.StatusNotFound, "not_found_error", "Video request not found")
				return
			}
			reqLog.Warn("grok_media.account_select_failed",
				zap.Error(err),
				zap.Int("excluded_account_count", len(failedAccountIDs)),
			)
			if endpoint.IsGenerationRequest() && errors.Is(err, service.ErrNoAvailableAccounts) &&
				(len(failedAccountIDs) == 0 || (mediaEligibilityRejected && lastFailoverErr == nil)) {
				markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				h.errorResponse(c, http.StatusServiceUnavailable, noAccountCode, noAccountMessage)
				return
			}
			if len(failedAccountIDs) == 0 {
				cls := classifyNoAccountErrorFromGin(c, h.gatewayService, apiKey, requestModel, routingModel, platform)
				if !cls.ModelNotFound {
					markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				}
				h.errorResponse(c, cls.Status, cls.ErrType, cls.Message)
				return
			}
			if lastFailoverErr != nil {
				h.handleGrokMediaFailoverExhausted(c, endpoint, lastFailoverErr, false)
			} else {
				h.errorResponse(c, http.StatusBadGateway, "api_error", "Upstream request failed")
			}
			return
		}
		if selection == nil || selection.Account == nil {
			if lastAdmissionErr != nil {
				h.handleTurnAdmissionError(c, lastAdmissionErr, false)
				return
			}
			if endpoint.IsGenerationRequest() {
				markOpsRoutingCapacityLimited(c)
				h.errorResponse(c, http.StatusServiceUnavailable, noAccountCode, noAccountMessage)
				return
			}
			cls := classifyNoAccountErrorFromGin(c, h.gatewayService, apiKey, requestModel, routingModel, platform)
			if !cls.ModelNotFound {
				markOpsRoutingCapacityLimited(c)
			}
			h.errorResponse(c, cls.Status, cls.ErrType, cls.Message)
			return
		}
		if failoverClientGone(c) {
			return
		}
		if boundLookupAccountID > 0 && (selection.Account.ID != boundLookupAccountID || prepaid != nil && !prepaid.MatchesAccount(selection.Account)) {
			reqLog.Warn("grok_media.video_lookup_bound_account_unavailable",
				zap.Int64("bound_account_id", boundLookupAccountID),
				zap.Int64("selected_account_id", selection.Account.ID),
			)
			h.errorResponse(c, http.StatusNotFound, "not_found_error", "Video request not found")
			return
		}

		reqLog.Debug("grok_media.account_schedule_decision",
			zap.String("layer", scheduleDecision.Layer),
			zap.Bool("sticky_session_hit", scheduleDecision.StickySessionHit),
			zap.Int("candidate_count", scheduleDecision.CandidateCount),
			zap.Int("top_k", scheduleDecision.TopK),
			zap.Int64("latency_ms", scheduleDecision.LatencyMs),
			zap.Float64("load_skew", scheduleDecision.LoadSkew),
		)

		account := selection.Account
		if endpoint.IsGenerationRequest() && platform == service.PlatformGrok {
			eligible, eligibilityReason, eligibilityErr := h.ensureGrokMediaAccountEligibility(requestCtx, account)
			if !eligible {
				releaseAccount()
				mediaEligibilityRejected = true
				failedAccountIDs[account.ID] = struct{}{}
				reqLog.Warn("grok_media.account_eligibility_rejected",
					zap.Int64("account_id", account.ID),
					zap.String("reason", eligibilityReason),
					zap.Bool("probe_failed", eligibilityErr != nil),
				)
				if switchCount >= maxAccountSwitches {
					markOpsRoutingCapacityLimited(c)
					h.errorResponse(c, http.StatusServiceUnavailable, "grok_media_no_eligible_account", "No eligible Grok media accounts")
					return
				}
				switchCount++
				continue
			}
		}
		if failoverClientGone(c) {
			return
		}
		sessionHash = ensureOpenAIPoolModeSessionHash(sessionHash, account)
		setOpsSelectedAccount(c, account.ID, account.Platform)

		admissionSessionHash := sessionHash
		if boundLookupAccountID > 0 {
			// Waiting must not replace the video ownership TTL with text sticky TTL.
			admissionSessionHash = ""
		}
		var slotResult openAISlotAcquireResult
		accountReleaseFunc, slotResult = h.acquireResponsesAccountSlot(c, apiKey.GroupID, admissionSessionHash, selection, false, &streamStarted, reqLog)
		if slotResult == openAISlotAcquireProfitVetoed {
			// 媒体路径已显式豁免利润门（suppress 标记），此分支仅防御性兜底，
			// 同样受否决上限约束。
			if !recordOpenAIProfitVeto(failedAccountIDs, account.ID, &profitVetoCount) {
				h.handleOpenAIProfitVetoExhausted(c, streamStarted, reqLog, profitVetoCount)
				return
			}
			continue
		}
		if slotResult != openAISlotAcquireOK {
			return
		}

		service.SetOpsLatencyMs(c, service.OpsRoutingLatencyMsKey, time.Since(routingStart).Milliseconds())
		forwardStart := time.Now()
		writerSizeBeforeForward := c.Writer.Size()
		forwardCtx := requestCtx
		if provider := endpoint.AsyncVideoProvider(); provider != "" {
			var groupID int64
			if apiKey.GroupID != nil {
				groupID = *apiKey.GroupID
			}
			forwardCtx = service.WithAsyncVideoKeyOwner(forwardCtx, service.AsyncVideoKeyOwner{
				UserID: subject.UserID, APIKeyID: apiKey.ID, GroupID: groupID,
				AccountID: account.ID, Provider: provider, RouteFingerprint: service.AccountRouteFingerprint(account),
			})
		}
		if prechargeCreate {
			h.createPrechargedVideo(forwardCtx, c, apiKey, account, subscription, requestInfo, body, contentType, videoCreateStartedAt, service.QuotaPlatform(forwardCtx, apiKey), releaseAccount)
			return
		}
		var videoCreation *service.OpenAIVideoCreation
		result, err := func() (*service.OpenAIForwardResult, error) {
			defer releaseAccount()
			if endpoint.IsOpenAIVideo() {
				result, response, err := h.gatewayService.ForwardOpenAIVideo(forwardCtx, c, account, endpoint, requestID, upstreamVideoTaskID, body, contentType, requestInfo)
				videoCreation = response
				return result, err
			}
			if endpoint.IsSeedance() {
				return h.gatewayService.ForwardSeedance(forwardCtx, c, account, endpoint, requestID, body)
			}
			if endpoint.IsMiniMaxH3() {
				return h.gatewayService.ForwardMiniMaxH3(forwardCtx, c, account, endpoint, requestID, body)
			}
			return h.gatewayService.ForwardGrokMedia(forwardCtx, c, account, endpoint, requestID, body, contentType)
		}()
		if service.IsUpstreamModerationDenied(err) {
			return
		}

		forwardDurationMs := time.Since(forwardStart).Milliseconds()
		upstreamLatencyMs, _ := getContextInt64(c, service.OpsUpstreamLatencyMsKey)
		responseLatencyMs := forwardDurationMs
		if upstreamLatencyMs > 0 && forwardDurationMs > upstreamLatencyMs {
			responseLatencyMs = forwardDurationMs - upstreamLatencyMs
		}
		service.SetOpsLatencyMs(c, service.OpsResponseLatencyMsKey, responseLatencyMs)

		if err != nil {
			if errors.Is(err, service.ErrRegionalVideoSettlement) {
				if !service.IsResponseCommitted(c) && c.Writer.Size() == writerSizeBeforeForward {
					message := "Video settlement is temporarily unavailable; retry this task query"
					if endpoint.IsAsyncVideoCreate() {
						message = "Video request funds are temporarily unavailable"
					}
					h.errorResponse(c, http.StatusServiceUnavailable, "regional_video_settlement_unavailable", message)
				}
				reqLog.Warn("grok_media.video_settlement_unavailable", zap.Int64("account_id", account.ID), zap.Error(err))
				return
			}
			if service.IsAsyncVideoSubmissionUnconfirmed(err) {
				if failoverClientGone(c) {
					return
				}
				h.gatewayService.ReportOpenAIAccountScheduleResult(account, grokMediaScheduleModel(account, routingModel, nil), false, nil, err)
				if !service.IsResponseCommitted(c) && c.Writer.Size() == writerSizeBeforeForward {
					h.handleAsyncVideoSubmissionUnconfirmed(c)
				}
				reqLog.Warn("grok_media.video_submission_unconfirmed", zap.Int64("account_id", account.ID), zap.Error(err))
				return
			}
			if boundLookupAccountID > 0 && service.IsUpstreamKeyAdmissionFailure(err) {
				h.handleGrokMediaFailoverExhausted(c, endpoint, &service.UpstreamFailoverError{StatusCode: http.StatusServiceUnavailable, Reason: service.UpstreamKeyAdmissionReason}, service.IsResponseCommitted(c) || c.Writer.Size() != writerSizeBeforeForward)
				return
			}
			if service.IsOpenAITurnAdmissionError(err) {
				lastAdmissionErr = err
				failedAccountIDs[account.ID] = struct{}{}
				if boundLookupAccountID > 0 {
					h.handleTurnAdmissionError(c, err, false)
					return
				}
				continue
			}
			var validationErr *service.GrokMediaInputValidationError
			if errors.As(err, &validationErr) {
				h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", validationErr.Error())
				return
			}
			var failoverErr *service.UpstreamFailoverError
			if errors.As(err, &failoverErr) {
				if failoverClientGone(c) {
					reqLog.Info("grok_media.failover_aborted_client_disconnected",
						zap.Int64("account_id", account.ID),
						zap.Int("upstream_status", failoverErr.StatusCode),
					)
					return
				}
				if failoverErr.ShouldReportAccountScheduleFailure() {
					h.gatewayService.ReportOpenAIAccountScheduleResult(account, grokMediaScheduleModel(account, routingModel, nil), false, nil, err)
				}
				if c.Writer.Size() != writerSizeBeforeForward {
					h.handleGrokMediaFailoverExhausted(c, endpoint, failoverErr, true)
					return
				}
				// A video create can continue remotely after a lost response or 5xx.
				// Keep explicit rejection and pre-send failover; never replay an
				// ambiguous transport failure or server error.
				if !grokMediaMayRetryFailure(endpoint, failoverErr) {
					h.handleAsyncVideoSubmissionUnconfirmed(c)
					return
				}
				if !forbiddenBudget.canRetry(failoverErr, switchCount) {
					h.handleGrokMediaFailoverExhausted(c, endpoint, failoverErr, false)
					return
				}
				if endpoint.IsVideoLookupRequest() {
					h.handleGrokMediaFailoverExhausted(c, endpoint, failoverErr, false)
					return
				}
				if failoverErr.RetryableOnSameAccount {
					retryLimit := effectiveSameAccountRetryLimit(failoverErr, account)
					if sameAccountRetryAllowed(failoverErr, sameAccountRetryCount[account.ID], retryLimit) {
						sameAccountRetryCount[account.ID]++
						retryDelay := sameAccountRetryDelayFor(failoverErr, sameAccountRetryCount[account.ID])
						reqLog.Warn("grok_media.pool_mode_same_account_retry",
							zap.Int64("account_id", account.ID),
							zap.Int("upstream_status", failoverErr.StatusCode),
							zap.Int("retry_limit", retryLimit),
							zap.Int("retry_count", sameAccountRetryCount[account.ID]),
							zap.Duration("retry_delay", retryDelay),
						)
						select {
						case <-requestCtx.Done():
							return
						case <-time.After(retryDelay):
						}
						continue
					}
				}
				h.gatewayService.RecordOpenAIAccountSwitch()
				failedAccountIDs[account.ID] = struct{}{}
				lastFailoverErr = failoverErr
				if switchCount >= maxAccountSwitches {
					h.handleGrokMediaFailoverExhausted(c, endpoint, failoverErr, false)
					return
				}
				switchCount++
				if h.gatewayService.ShouldStopOpenAIOAuth429Failover(account, failoverErr.StatusCode, switchCount, &oauth429FailoverState) {
					h.handleGrokMediaFailoverExhausted(c, endpoint, failoverErr, false)
					return
				}
				reqLog.Warn("grok_media.upstream_failover_switching",
					zap.Int64("account_id", account.ID),
					zap.Int("upstream_status", failoverErr.StatusCode),
					zap.Int("switch_count", switchCount),
					zap.Int("max_switches", maxAccountSwitches),
				)
				continue
			}
			h.gatewayService.ReportOpenAIAccountScheduleResult(account, grokMediaScheduleModel(account, routingModel, nil), false, nil, err)
			if !service.IsResponseCommitted(c) && c.Writer.Size() == writerSizeBeforeForward {
				h.errorResponse(c, http.StatusBadGateway, "upstream_error", "Upstream request failed")
			}
			reqLog.Warn("grok_media.forward_failed",
				zap.Int64("account_id", account.ID),
				zap.Error(err),
			)
			return
		}

		h.gatewayService.ReportOpenAIAccountScheduleResult(account, grokMediaScheduleModel(account, routingModel, result), true, nil)
		if prepaid != nil {
			h.observePrechargedResult(forwardCtx, prepaid, result, endpoint)
			return // A failed observation must never fall through to legacy billing.
		}
		if miniMaxH3BaseCost != nil {
			result.MiniMaxH3BaseCost = miniMaxH3BaseCost
			result.MiniMaxH3RateMultiplier = miniMaxH3RateMultiplier
		}
		if endpoint.IsVideoLookupRequest() && result.AsyncVideoTerminal {
			if err := h.gatewayService.ReleaseAsyncVideoTaskLease(forwardCtx, requestID); err != nil {
				reqLog.Warn("grok_media.release_video_key_lease_failed",
					zap.String("request_id", requestID),
					zap.Error(err),
				)
			}
		}
		if endpoint.IsAsyncVideoCreate() && !result.RegionalMetered && strings.TrimSpace(result.ResponseID) != "" {
			if err := h.gatewayService.BindGrokMediaVideoRequestAccount(
				requestCtx, apiKey.GroupID, result.ResponseID, subject.UserID, apiKey.ID, account.ID,
			); err != nil {
				reqLog.Warn("grok_media.bind_video_request_account_failed",
					zap.Int64("account_id", account.ID),
					zap.String("request_id", result.ResponseID),
					zap.Error(err),
				)
				if videoCreation != nil {
					h.errorResponse(c, http.StatusBadGateway, "api_error", "Could not save video task")
					return
				}
			}
			// Defer billing until status polling observes video.url. Persist create-time
			// model/duration/resolution so status can still price if upstream omits them.
			// Retry once: missing pending causes silent underpricing (status omits resolution).
			pending := service.GrokVideoPendingBilling{
				WanUnitPrice:            wanUnitPrice,
				MiniMaxH3BaseCost:       result.MiniMaxH3BaseCost,
				MiniMaxH3RateMultiplier: result.MiniMaxH3RateMultiplier,
				Model:                   requestModel,
				BillingModel:            firstNonEmptyString(result.BillingModel, requestModel),
				UpstreamModel:           result.UpstreamModel,
				VideoResolution:         result.VideoResolution,
				VideoDurationSeconds:    result.VideoDurationSeconds,
				OriginalModel:           clientRequestedModel(c, requestModel),
				// Wall-clock start for usage duration_ms: create accepted → first done discovery.
				CreatedAt: videoCreateStartedAt,
			}
			if videoCreation != nil {
				pending.UpstreamTaskID = videoCreation.UpstreamTaskID
			}
			if err := h.gatewayService.StoreGrokVideoPendingBilling(requestCtx, result.ResponseID, subject.UserID, apiKey.ID, pending); err != nil {
				reqLog.Warn("grok_media.store_video_pending_billing_failed_retrying",
					zap.Int64("account_id", account.ID),
					zap.String("request_id", result.ResponseID),
					zap.Error(err),
				)
				if err2 := h.gatewayService.StoreGrokVideoPendingBilling(requestCtx, result.ResponseID, subject.UserID, apiKey.ID, pending); err2 != nil {
					// Response body may already be committed; completion path will fail-closed
					// when pending is still missing and status cannot price duration.
					reqLog.Error("grok_media.store_video_pending_billing_failed",
						zap.Int64("account_id", account.ID),
						zap.String("request_id", result.ResponseID),
						zap.Error(err2),
					)
					if videoCreation != nil {
						h.errorResponse(c, http.StatusBadGateway, "api_error", "Could not save video task")
						return
					}
				}
			}
			if videoCreation != nil {
				videoCreation.WriteResponse()
			}
		}
		// Status poll OR content download can observe official done+video.url.
		// Both paths share the same claim key so the customer is charged once.
		if endpoint == service.MiniMaxH3EndpointStatus || endpoint == service.MiniMaxH3EndpointContent {
			if billResult := prepareMiniMaxH3CompletionBilling(requestCtx, h, apiKey, subject, requestID, result); billResult != nil {
				recordGrokMediaUsage(c, h, reqLog, apiKey, subject, subscription, account, billResult, billResult.Model, body, requestID)
			}
		} else if endpoint == service.SeedanceEndpointStatus {
			if billResult := prepareSeedanceCompletionBilling(requestCtx, h, apiKey, subject, requestID, result); billResult != nil {
				recordGrokMediaUsage(c, h, reqLog, apiKey, subject, subscription, account, billResult, billResult.Model, body, requestID)
			}
		} else if endpoint.IsVideoLookupRequest() {
			taskID := strings.TrimSpace(requestID)
			if billResult := prepareGrokVideoCompletionBilling(requestCtx, h, reqLog, apiKey, subject, taskID, result, lookupSnapshot); billResult != nil {
				recordGrokMediaUsage(c, h, reqLog, apiKey, subject, subscription, account, billResult, billResult.Model, body, taskID)
			}
		} else if shouldRecordGrokMediaUsage(endpoint, requestModel, result) {
			recordGrokMediaUsage(c, h, reqLog, apiKey, subject, subscription, account, result, requestModel, body, requestID)
		}
		reqLog.Debug("grok_media.request_completed",
			zap.Int64("account_id", account.ID),
			zap.Int("switch_count", switchCount),
		)
		return
	}
}

// InstallMediaVideoForwarding attaches the complete authenticated router only
// after route registration. The private listener is provisioned independently.
func (h *OpenAIGatewayHandler) InstallMediaVideoForwarding(router http.Handler) {
	if h != nil && h.gatewayService != nil {
		h.gatewayService.InstallMediaVideoForwarding(router)
	}
}

func (h *OpenAIGatewayHandler) handleAsyncVideoSubmissionUnconfirmed(c *gin.Context) {
	h.handleStreamingAwareErrorWithCode(c, http.StatusBadGateway, "upstream_error", "async_video_submission_unconfirmed",
		"Upstream video submission may have been accepted; verify its status before retrying", false, false)
}

func grokMediaMayRetryFailure(endpoint service.GrokMediaEndpoint, err *service.UpstreamFailoverError) bool {
	if !endpoint.IsAsyncVideoCreate() || service.IsUpstreamKeyAdmissionFailure(err) || err.IsCredentialFailure() {
		return true
	}
	if err == nil {
		return false
	}
	// These statuses explicitly reject the request; 408 and server errors do
	// not establish whether the provider already created a task.
	switch err.StatusCode {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden,
		http.StatusMethodNotAllowed, http.StatusUnprocessableEntity, http.StatusTooManyRequests:
		return true
	default:
		return false
	}
}

func (h *OpenAIGatewayHandler) handleGrokMediaFailoverExhausted(c *gin.Context, endpoint service.GrokMediaEndpoint, err *service.UpstreamFailoverError, streamStarted bool) {
	if err != nil && err.Reason == service.UpstreamKeyAdmissionReason {
		message := "No shared upstream Key capacity is available"
		if endpoint.IsAsyncVideoCreate() {
			message = "Async video creation is unavailable because shared upstream Key admission or remote task ownership is unavailable"
		}
		h.handleStreamingAwareErrorWithCode(c, http.StatusServiceUnavailable, "server_error", string(service.UpstreamKeyAdmissionReason),
			message, streamStarted, false)
		return
	}
	h.handleFailoverExhausted(c, err, streamStarted)
}

func (h *OpenAIGatewayHandler) ensureGrokMediaAccountEligibility(ctx context.Context, account *service.Account) (bool, string, error) {
	if account == nil {
		return false, "missing_account", errors.New("grok media account is required")
	}
	eligible, reason := account.GrokMediaGenerationEligibility()
	if eligible || reason != "billing_unobserved" {
		return eligible, reason, nil
	}
	if h == nil || h.grokMediaEligibilityProber == nil {
		return false, "billing_probe_unavailable", errors.New("grok media eligibility probe is not configured")
	}
	return h.grokMediaEligibilityProber.ProbeMediaEligibility(ctx, account.ID)
}

func grokMediaRequiredCapability(endpoint service.GrokMediaEndpoint) service.OpenAIEndpointCapability {
	if endpoint.IsMiniMaxH3() {
		return service.OpenAIEndpointCapabilityMiniMaxH3
	}
	if endpoint.IsSeedance() {
		return service.OpenAIEndpointCapabilitySeedance
	}
	if endpoint.IsOpenAIVideo() {
		return service.OpenAIEndpointCapabilityVideos
	}
	if endpoint.IsGenerationRequest() {
		return service.OpenAIEndpointCapabilityGrokMediaGeneration
	}
	return ""
}

func grokMediaScheduleModel(account *service.Account, routingModel string, result *service.OpenAIForwardResult) string {
	if result != nil && strings.TrimSpace(result.UpstreamModel) != "" {
		return result.UpstreamModel
	}
	if account == nil {
		return strings.TrimSpace(routingModel)
	}
	return account.GetMappedModel(routingModel)
}

// shouldRecordGrokMediaUsage gates usage writes for immediate (image) generation.
// Async video create never bills here — status polling does on official
// status=done with video.url (docs.x.ai Video Generation).
// Status/content polls, empty model, and failed generations with zero billable
// image units never bill via this helper.
func shouldRecordGrokMediaUsage(endpoint service.GrokMediaEndpoint, requestModel string, result *service.OpenAIForwardResult) bool {
	if result == nil {
		return false
	}
	if endpoint.IsAsyncVideoCreate() || endpoint.IsVideoLookupRequest() {
		return false
	}
	if !endpoint.IsGenerationRequest() || strings.TrimSpace(requestModel) == "" {
		return false
	}
	return result.ImageCount > 0
}

// prepareGrokVideoCompletionBilling claims one-shot billing for official done+video.url
// observations (status poll or content download). Duration/model prefer status body;
// resolution uses create-time request (status response does not document resolution).
func prepareGrokVideoCompletionBilling(
	ctx context.Context,
	h *OpenAIGatewayHandler,
	reqLog *zap.Logger,
	apiKey *service.APIKey,
	subject middleware2.AuthSubject,
	taskRequestID string,
	statusResult *service.OpenAIForwardResult,
	pending *service.GrokVideoPendingBilling,
) *service.OpenAIForwardResult {
	if h == nil || h.gatewayService == nil || apiKey == nil || statusResult == nil || statusResult.RegionalMetered {
		return nil
	}
	// Forward already set VideoCount only when status=done && video.url (official).
	if statusResult.VideoCount <= 0 {
		return nil
	}
	taskRequestID = strings.TrimSpace(firstNonEmptyString(taskRequestID, statusResult.ResponseID))
	if taskRequestID == "" {
		return nil
	}
	// Wan must use the quote that identified the upstream task, never a
	// second cache read or the generic video tariff after eviction.
	merged := *statusResult
	if statusResult.WanBilledSeconds != 0 || (pending != nil && pending.WanUnitPrice != nil) || (apiKey.Group != nil && apiKey.Group.Platform == service.PlatformQwen) {
		if pending == nil || pending.WanUnitPrice == nil || *pending.WanUnitPrice <= 0 || statusResult.WanBilledSeconds <= 0 {
			reqLog.Error("grok_media.wan_quote_or_usage_missing", zap.String("request_id", taskRequestID))
			return nil
		}
		cost := statusResult.WanBilledSeconds * *pending.WanUnitPrice
		if !(cost > 0) || math.IsInf(cost, 0) {
			reqLog.Error("grok_media.wan_invalid_cost", zap.String("request_id", taskRequestID))
			return nil
		}
		merged.WanBaseCost = &cost
	} else if pending == nil {
		var loadErr error
		pending, loadErr = h.gatewayService.LoadGrokVideoPendingBilling(ctx, taskRequestID, subject.UserID, apiKey.ID)
		if loadErr != nil {
			reqLog.Warn("grok_media.video_pending_billing_load_failed", zap.String("request_id", taskRequestID), zap.Error(loadErr))
		}
	}
	if pending == nil {
		// Status omits resolution; without pending we would silently default to 480p and underbill.
		// Allow billing only when official status carries duration (still may default resolution).
		if statusResult.VideoDurationSeconds <= 0 {
			reqLog.Error("grok_media.video_billing_skipped_missing_pending",
				zap.String("request_id", taskRequestID),
				zap.String("reason", "no create-time snapshot and status has no video.duration"),
			)
			return nil
		}
		reqLog.Error("grok_media.video_billing_without_pending",
			zap.String("request_id", taskRequestID),
			zap.Int("status_duration_seconds", statusResult.VideoDurationSeconds),
			zap.String("note", "resolution falls back to default 480p; investigate pending store failures"),
		)
	}
	claimed, err := h.gatewayService.ClaimGrokVideoBilling(ctx, taskRequestID, subject.UserID, apiKey.ID)
	if err != nil {
		reqLog.Warn("grok_media.video_billing_claim_failed", zap.String("request_id", taskRequestID), zap.Error(err))
		return nil
	}
	if !claimed {
		reqLog.Debug("grok_media.video_billing_already_claimed", zap.String("request_id", taskRequestID))
		return nil
	}
	// Re-merge with pending: resolution is request-only; model/duration fill gaps.
	if pending != nil {
		if strings.TrimSpace(merged.Model) == "" {
			merged.Model = firstNonEmptyString(pending.BillingModel, pending.Model, pending.OriginalModel)
		}
		if strings.TrimSpace(merged.BillingModel) == "" {
			merged.BillingModel = firstNonEmptyString(pending.BillingModel, pending.Model, merged.Model)
		}
		if strings.TrimSpace(merged.UpstreamModel) == "" {
			merged.UpstreamModel = pending.UpstreamModel
		}
		// Official status omits resolution — always prefer create request.
		if strings.TrimSpace(pending.VideoResolution) != "" {
			merged.VideoResolution = pending.VideoResolution
		}
		if merged.VideoDurationSeconds <= 0 {
			merged.VideoDurationSeconds = pending.VideoDurationSeconds
		}
		if strings.TrimSpace(merged.ResponseID) == "" {
			merged.ResponseID = taskRequestID
		}
	}
	if strings.TrimSpace(merged.Model) == "" {
		merged.Model = "grok-imagine-video"
	}
	if strings.TrimSpace(merged.BillingModel) == "" {
		merged.BillingModel = merged.Model
	}
	// Always force durable task id so usage_billing_dedup survives multi-poll +
	// context-local request ids (do not prefer empty-only fill).
	merged.RequestID = service.StableGrokVideoBillingRequestID(firstNonEmptyString(merged.ResponseID, taskRequestID))
	merged.ResponseID = firstNonEmptyString(merged.ResponseID, taskRequestID)
	merged.VideoCount = 1
	// Pure video: do not keep legacy ImageCount (avoids image-path heuristics).
	merged.ImageCount = 0
	// Official default resolution is 480p when the create request omitted it.
	merged.VideoResolution = service.NormalizeVideoBillingResolutionOrDefault(merged.VideoResolution)
	// Official default duration is 8s when neither status nor create provided it.
	merged.VideoDurationSeconds = merged.VideoBillingDuration()
	// E2E latency for async video: create accept → this discovery of done+url.
	// Bill on discovery (status/content), not after further client polls; duration
	// must not be only the single discovery hop (~hundreds of ms).
	if pending != nil {
		if e2e := service.GrokVideoE2EDuration(pending.CreatedAt, time.Now()); e2e > 0 {
			merged.Duration = e2e
		}
	}
	return &merged
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// Seedance bills completion tokens, not a per-video count, but it has the same
// once-only task claim and must never be treated as droppable text usage.
func isAsyncVideoUsage(result *service.OpenAIForwardResult) bool {
	return result != nil && (result.VideoCount > 0 || strings.HasPrefix(result.ResponseID, service.SeedanceTaskKey("")))
}

func recordGrokMediaUsage(
	c *gin.Context,
	h *OpenAIGatewayHandler,
	reqLog *zap.Logger,
	apiKey *service.APIKey,
	subject middleware2.AuthSubject,
	subscription *service.UserSubscription,
	account *service.Account,
	result *service.OpenAIForwardResult,
	requestModel string,
	body []byte,
	requestID string,
) {
	userAgent := c.GetHeader("User-Agent")
	clientIP := ip.GetClientIP(c)
	sessionID := service.ExtractClientSessionID(c)
	payloadForHash := body
	if len(payloadForHash) == 0 && strings.TrimSpace(requestID) != "" {
		payloadForHash = []byte(requestID)
	}
	inboundEndpoint := GetInboundEndpoint(c)
	upstreamEndpoint := GetUpstreamEndpoint(c, account.Platform)
	quotaPlatform := service.QuotaPlatform(c.Request.Context(), apiKey)
	// OriginalModel 记录客户端请求的模型：composite 分组下 body 已被改写为具体模型，
	// 公开别名需从 context 取回，与其他端点的用量归因口径一致（计费不受影响：
	// BillingModelSource 为空不会触发来源覆盖）。
	channelUsageFields := service.ChannelUsageFields{
		OriginalModel:      clientRequestedModel(c, requestModel),
		ChannelMappedModel: requestModel,
	}
	// Async video: force durable task request id and release claim if billing fails.
	videoTaskID := ""
	if isAsyncVideoUsage(result) {
		videoTaskID = strings.TrimSpace(firstNonEmptyString(requestID, result.ResponseID))
		if stable := service.StableGrokVideoBillingRequestID(firstNonEmptyString(result.ResponseID, requestID)); stable != "" {
			result.RequestID = stable
		}
		// Prefer task id hash for payload fingerprint stability across status/content.
		if len(body) == 0 && videoTaskID != "" {
			payloadForHash = []byte(videoTaskID)
		}
	}
	h.submitOpenAIUsageRecordTask(c.Request.Context(), result, func(ctx context.Context) {
		if err := h.gatewayService.RecordUsage(ctx, &service.OpenAIRecordUsageInput{
			Result:             result,
			APIKey:             apiKey,
			User:               apiKey.User,
			Account:            account,
			Subscription:       subscription,
			InboundEndpoint:    inboundEndpoint,
			UpstreamEndpoint:   upstreamEndpoint,
			UserAgent:          userAgent,
			IPAddress:          clientIP,
			RequestPayloadHash: service.HashUsageRequestPayload(payloadForHash),
			APIKeyService:      h.apiKeyService,
			QuotaPlatform:      quotaPlatform,
			SessionID:          sessionID,
			ChannelUsageFields: channelUsageFields,
		}); err != nil {
			if videoTaskID != "" {
				// The billing worker deadline may already have expired while the
				// detached billing transaction was running. Give claim cleanup its
				// own bounded context so a later poll can retry the same task.
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				releaseErr := h.gatewayService.ReleaseGrokVideoBilling(cleanup, videoTaskID, subject.UserID, apiKey.ID)
				cancel()
				if releaseErr != nil {
					reqLog.Warn("grok_media.video_billing_claim_release_failed",
						zap.String("request_id", videoTaskID),
						zap.Error(releaseErr),
					)
				}
			}
			logger.L().With(
				zap.String("component", "handler.openai_gateway.grok_media"),
				zap.Int64("user_id", subject.UserID),
				zap.Int64("api_key_id", apiKey.ID),
				zap.Any("group_id", apiKey.GroupID),
				zap.String("model", requestModel),
				zap.Int64("account_id", account.ID),
			).Error("grok_media.record_usage_failed", zap.Error(err))
			reqLog.Debug("grok_media.record_usage_failed", zap.Error(err))
		}
	})
}
