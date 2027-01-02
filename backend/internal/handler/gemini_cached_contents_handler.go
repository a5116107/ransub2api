package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// geminiCachedContentCreateMaxAttempts 限制创建缓存时实际发往上游的账号数。
const geminiCachedContentCreateMaxAttempts = 3

// geminiCachedContentPersistTimeout 是上游操作完成后落库的超时；落库与客户端连接脱钩。
const geminiCachedContentPersistTimeout = 15 * time.Second

const geminiCachedContentUnavailableMessage = "The account holding this cached content is temporarily unavailable"

// geminiCachedContentsPreamble 校验显式缓存管理接口的公共前置条件：gemini 分组、非 composite 分组、功能已装配。
func (h *GatewayHandler) geminiCachedContentsPreamble(c *gin.Context, component string) (*service.APIKey, middleware.AuthSubject, *zap.Logger, bool) {
	apiKey, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil {
		googleError(c, http.StatusUnauthorized, "Invalid API key")
		return nil, middleware.AuthSubject{}, nil, false
	}
	authSubject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		googleError(c, http.StatusInternalServerError, "User context not found")
		return nil, middleware.AuthSubject{}, nil, false
	}
	if h.geminiCachedContentService == nil {
		googlePlatformError(c, http.StatusNotFound, "Explicit context caching is not enabled")
		return nil, middleware.AuthSubject{}, nil, false
	}
	if apiKey.Group == nil || apiKey.GroupID == nil || apiKey.Group.Platform == service.PlatformComposite {
		googleError(c, http.StatusBadRequest, "Explicit context caching is not supported for this API key group")
		return nil, middleware.AuthSubject{}, nil, false
	}
	if effectiveAPIKeyPlatform(c, apiKey) != service.PlatformGemini {
		googleError(c, http.StatusBadRequest, "API key group platform is not gemini")
		return nil, middleware.AuthSubject{}, nil, false
	}
	reqLog := requestLogger(
		c,
		component,
		zap.Int64("user_id", authSubject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
	)
	return apiKey, authSubject, reqLog, true
}

func readGeminiCachedContentBody(c *gin.Context) ([]byte, bool) {
	body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		if middleware.RejectRequestBodyReadError(c, err) {
			return nil, false
		}
		status, message := requestBodyReadFailure(nil, c.Request, err)
		if status == pkghttputil.StatusClientClosedRequest {
			c.Status(status)
		} else {
			googleError(c, status, message)
		}
		return nil, false
	}
	if len(body) == 0 {
		googleError(c, http.StatusBadRequest, "Request body is empty")
		return nil, false
	}
	return body, true
}

func (h *GatewayHandler) checkGeminiCachedContentBilling(c *gin.Context, reqLog *zap.Logger, apiKey *service.APIKey, subscription *service.UserSubscription) bool {
	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
		reqLog.Info("gemini.cached_content.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		googleErrorWithType(c, status, code, "", message)
		return false
	}
	return true
}

// GeminiCachedContentsCreate POST /v1beta/cachedContents
// 创建请求内一次性收取缓存 token 的输入费与整个有效期的存储费。
func (h *GatewayHandler) GeminiCachedContentsCreate(c *gin.Context) {
	apiKey, authSubject, reqLog, ok := h.geminiCachedContentsPreamble(c, "handler.gemini_v1beta.cached_contents.create")
	if !ok {
		return
	}
	svc := h.geminiCachedContentService

	body, ok := readGeminiCachedContentBody(c)
	if !ok {
		return
	}
	req, err := service.ParseGeminiCachedContentCreateRequest(body, svc.Now(), svc.MaxTTL())
	if err != nil {
		googleError(c, http.StatusBadRequest, err.Error())
		return
	}
	modelName := req.Model
	reqLog = reqLog.With(zap.String("model", modelName))

	setOpsRequestContext(c, modelName, false)
	setOpsEndpointContext(c, "", int16(service.RequestTypeFromLegacy(false, false)))
	pricingCtx, pricingAt := service.WithGatewayTokenRequestPricing(c.Request.Context())
	c.Request = c.Request.WithContext(pricingCtx)

	if decision := h.checkSecurityAudit(c, reqLog, apiKey, authSubject, service.ContentModerationProtocolGemini, modelName, body); decision != nil && !decision.AllowNextStage {
		googleSecurityAuditError(c, decision)
		return
	}

	channelMapping, _ := h.gatewayService.ResolveChannelMappingAndRestrict(c.Request.Context(), apiKey.GroupID, modelName)
	reqModel := modelName
	if channelMapping.Mapped {
		modelName = channelMapping.MappedModel
	}

	subscription, _ := middleware.GetSubscriptionFromContext(c)
	geminiConcurrency := NewConcurrencyHelper(h.concurrencyHelper.concurrencyService, SSEPingFormatNone, 0)
	streamStarted := false
	userReleaseFunc, err := geminiConcurrency.AcquireUserSlotWithWait(c, authSubject.UserID, authSubject.Concurrency, apiKey.ID, apiKey.ConcurrencyLimit, false, &streamStarted)
	if err != nil {
		reqLog.Warn("gemini.cached_content.user_slot_acquire_failed", zap.Error(err))
		googleConcurrencyError(c, err, "user")
		return
	}
	userReleaseFunc = wrapReleaseOnDone(c.Request.Context(), userReleaseFunc)
	if userReleaseFunc != nil {
		defer userReleaseFunc()
	}

	if !h.checkGeminiCachedContentBilling(c, reqLog, apiKey, subscription) {
		return
	}
	inflightRelease, err := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription, tokenInflightEstimate(modelName, body))
	if err != nil {
		reqLog.Info("gemini.cached_content.inflight_reservation_rejected", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		googleErrorWithType(c, status, code, "", message)
		return
	}
	defer inflightRelease()

	excluded, err := h.gatewayService.GeminiExplicitCacheExclusions(c.Request.Context(), apiKey.GroupID, 0)
	if err != nil {
		reqLog.Warn("gemini.cached_content.list_accounts_failed", zap.Error(err))
		googleError(c, http.StatusServiceUnavailable, "No available Gemini accounts support explicit context caching")
		return
	}

	var lastUpstreamErr *service.GeminiCachedContentUpstreamError
	var keyAdmissionRejected bool
	var ttlRejectedLimit time.Duration
	for attempts := 0; attempts < geminiCachedContentCreateMaxAttempts; {
		selection, err := h.gatewayService.SelectAccountWithLoadAwareness(c.Request.Context(), apiKey.GroupID, "", modelName, excluded, "", int64(0))
		if err != nil {
			if failoverClientGone(c) {
				return
			}
			reqLog.Info("gemini.cached_content.account_select_exhausted", zap.Error(err))
			break
		}
		account := selection.Account
		if !service.IsGeminiExplicitCacheAccount(account) {
			if selection.Acquired && selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
			excluded[account.ID] = struct{}{}
			continue
		}
		ttl, ttlAllowed := req.TTLForAccount(account)
		if !ttlAllowed {
			if selection.Acquired && selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
			excluded[account.ID] = struct{}{}
			ttlRejectedLimit = max(ttlRejectedLimit, account.GeminiExplicitCacheUpstreamMaxTTL())
			continue
		}
		accountReleaseFunc, ok := h.acquireGeminiCachedContentAccountSlot(c, reqLog, geminiConcurrency, selection)
		if !ok {
			return
		}
		defer accountReleaseFunc()
		admissionCtx := service.ContextWithSelectionProfitGate(c.Request.Context(), selection)
		latest, vetoed, reason := h.gatewayService.GatewayProfitControlVetoLatest(admissionCtx, account)
		if vetoed {
			accountReleaseFunc()
			reqLog.Debug("gemini.cached_content.account_profit_vetoed", zap.Int64("account_id", account.ID), zap.String("reason", reason))
			excluded[account.ID] = struct{}{}
			continue
		}
		account = latest
		attempts++
		setOpsSelectedAccount(c, account.ID, account.Platform)

		mappedModel := account.GetMappedModel(modelName)
		// Account selection may lower the context boundary after ingress admission.
		// Recheck before creating an upstream cache or incurring storage charges.
		currentAPIKey := apiKey
		if latestKey, ok := middleware.GetAPIKeyFromContext(c); ok && latestKey != nil {
			currentAPIKey = latestKey
		}
		outboundBody, err := geminiCachedContentContextPolicyBody(body, mappedModel)
		if err != nil {
			accountReleaseFunc()
			googleError(c, http.StatusBadRequest, "Invalid cached content payload")
			return
		}
		if err := h.CheckAPIKeyLongContext(c.Request.Context(), currentAPIKey, outboundBody, mappedModel); err != nil {
			accountReleaseFunc()
			service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalPolicyDenied)
			middleware.MarkIngressRejected(c, middleware.IngressRejectLongContextDisabled)
			googleErrorWithType(c, http.StatusBadRequest, "invalid_request_error", service.APIKeyContextLengthExceededCode, service.APIKeyContextLengthExceededMessage)
			return
		}
		usageFields := clientRequestedUsageFields(c, channelMapping, reqModel, mappedModel)
		if !h.gatewayService.CacheStoragePriced(c.Request.Context(), &service.RecordUsageInput{
			Result:             &service.ForwardResult{Model: modelName, UpstreamModel: mappedModel, CacheStorageTokenHours: 1},
			APIKey:             apiKey,
			ChannelUsageFields: usageFields,
		}) {
			accountReleaseFunc()
			googlePlatformError(c, http.StatusBadRequest, fmt.Sprintf("Explicit context caching is not available for model %s: storage pricing is not configured", modelName))
			return
		}
		upstreamModel, err := service.GeminiCachedContentUpstreamModelResource(account, mappedModel)
		if err != nil {
			accountReleaseFunc()
			reqLog.Warn("gemini.cached_content.upstream_model_invalid", zap.Int64("account_id", account.ID), zap.Error(err))
			excluded[account.ID] = struct{}{}
			continue
		}
		publicID, err := service.NewGeminiCachedContentPublicID()
		if err != nil {
			accountReleaseFunc()
			googleError(c, http.StatusInternalServerError, "Failed to allocate cached content id")
			return
		}

		routeFingerprint := service.GeminiCachedContentRouteFingerprint(account)
		if gateErr := service.CheckUpstreamModeration(c.Request.Context(), c, account); gateErr != nil {
			accountReleaseFunc()
			return
		}
		upstream, err := svc.CreateUpstream(c.Request.Context(), account, req, mappedModel, publicID, ttl)
		// Region drain includes compensation for an unusable response or
		// a rejected charge. Redis-only admission still ends at CreateUpstream.
		if !geminiConcurrency.concurrencyService.TracksAccountRequests() {
			accountReleaseFunc()
		}
		if err != nil {
			if service.IsUpstreamKeyAdmissionFailure(err) {
				keyAdmissionRejected = true
				excluded[account.ID] = struct{}{}
				accountReleaseFunc()
				continue
			}
			var upErr *service.GeminiCachedContentUpstreamError
			if errors.As(err, &upErr) {
				reqLog.Info("gemini.cached_content.upstream_create_failed", zap.Int64("account_id", account.ID), zap.Int("status", upErr.StatusCode))
				if upErr.RetryableOnOtherAccount() {
					lastUpstreamErr = upErr
					excluded[account.ID] = struct{}{}
					accountReleaseFunc()
					continue
				}
				h.writeGeminiCachedContentUpstreamError(c, upErr)
				return
			}
			// 上游已返回成功但响应不可用：不换号重建，能识别出资源名时删除上游缓存。
			var malformed *service.GeminiCachedContentMalformedResponseError
			if errors.As(err, &malformed) {
				reqLog.Error("gemini.cached_content.upstream_create_malformed", zap.Int64("account_id", account.ID), zap.Error(err))
				if malformed.Name != "" {
					h.cleanupGeminiCachedContentUpstream(reqLog, account, malformed.Name, routeFingerprint)
				}
				googleError(c, http.StatusBadGateway, "Upstream returned an invalid cached content response")
				return
			}
			if failoverClientGone(c) {
				return
			}
			reqLog.Warn("gemini.cached_content.upstream_create_error", zap.Int64("account_id", account.ID), zap.Error(err))
			excluded[account.ID] = struct{}{}
			accountReleaseFunc()
			continue
		}

		// 缓存 token 数在上游创建后才确定：按确定金额校验余额 / 额度并预留，不足时删除上游缓存，
		// 只收取已发生的缓存 token 输入费。
		tokens := upstream.TotalTokenCount
		usage := h.geminiCachedContentUsage(c, apiKey, account, subscription, pricingAt, &service.ForwardResult{
			RequestID: service.GeminiCachedContentCreateUsageRequestID(publicID), Model: modelName, UpstreamModel: mappedModel,
			Usage: service.ClaudeUsage{InputTokens: int(tokens)}, CacheStorageTokenHours: service.GeminiCachedContentStorageTokenHours(tokens, ttl),
		}, usageFields, body)
		chargeDone, err := h.reserveGeminiCachedContentCharge(c, usage, inflightRelease)
		if err != nil {
			reqLog.Info("gemini.cached_content.storage_charge_rejected", zap.Error(err))
			h.cleanupGeminiCachedContentUpstream(reqLog, account, upstream.Name, routeFingerprint)
			usage.Result.CacheStorageTokenHours = 0
			_ = h.submitGeminiCachedContentUsage(c, usage, nil)
			writeGeminiCachedContentBillingError(c, err)
			return
		}
		defer chargeDone()

		expireTime := service.ClampGeminiCachedContentExpire(upstream.ExpireTime, svc.Now().Add(ttl))
		record := &service.GeminiCachedContent{
			PublicID:         publicID,
			UserID:           authSubject.UserID,
			APIKeyID:         apiKey.ID,
			GroupID:          *apiKey.GroupID,
			AccountID:        account.ID,
			RouteFingerprint: routeFingerprint,
			UpstreamName:     upstream.Name,
			Model:            modelName,
			UpstreamModel:    upstreamModel,
			DisplayName:      req.DisplayName,
			TotalTokenCount:  tokens,
			ExpireTime:       expireTime,
			ChannelUsage:     usageFields,
		}
		err = h.submitGeminiCachedContentUsage(c, usage, &service.GeminiCacheWrite{Record: record})
		if err != nil {
			reqLog.Error("gemini.cached_content.save_failed", zap.Int64("account_id", account.ID), zap.Error(err))
			// A duplicate may already own this upstream resource. Do not
			// compensate a committed create or an unresolved transaction.
			if !errors.Is(err, service.ErrUsageBillingOutcomeUnknown) &&
				!errors.Is(err, service.ErrUsageBillingRequestConflict) && !errors.Is(err, service.ErrGeminiCachedContentExists) {
				h.cleanupGeminiCachedContentUpstream(reqLog, account, record.UpstreamName, routeFingerprint)
			}
			googleError(c, http.StatusInternalServerError, "Failed to persist cached content")
			return
		}

		c.JSON(http.StatusOK, service.GeminiCachedContentView(record))
		return
	}

	if lastUpstreamErr != nil {
		h.writeGeminiCachedContentUpstreamError(c, lastUpstreamErr)
		return
	}
	if keyAdmissionRejected {
		writeGeminiCachedContentKeyAdmissionError(c)
		return
	}
	if ttlRejectedLimit > 0 {
		googleError(c, http.StatusBadRequest, fmt.Sprintf("ttl exceeds the maximum allowed %ds by the upstream accounts", int64(ttlRejectedLimit.Seconds())))
		return
	}
	markOpsRoutingCapacityLimited(c)
	googleError(c, http.StatusServiceUnavailable, "No available Gemini accounts support explicit context caching")
}

// Match the final account model while preserving visible input for admission.
// Canonicalization prevents a duplicate or case-variant public model from
// replacing the unknown upstream model's default context boundary.
func geminiCachedContentContextPolicyBody(body []byte, mappedModel string) ([]byte, error) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	for field := range payload {
		if strings.EqualFold(field, "model") {
			delete(payload, field)
		}
	}
	payload["model"], _ = json.Marshal(mappedModel)
	return json.Marshal(payload)
}

// GeminiCachedContentsList GET /v1beta/cachedContents
// 只返回当前 API Key 在当前分组下仍有效的缓存，不透传上游 list（同一账号上其他租户的缓存不可见）。
func (h *GatewayHandler) GeminiCachedContentsList(c *gin.Context) {
	apiKey, _, reqLog, ok := h.geminiCachedContentsPreamble(c, "handler.gemini_v1beta.cached_contents.list")
	if !ok {
		return
	}
	pageSize := service.GeminiCachedContentListDefaultPageSize
	if raw := strings.TrimSpace(c.Query("pageSize")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			googleError(c, http.StatusBadRequest, "pageSize must be a non-negative integer")
			return
		}
		if n > 0 {
			pageSize = min(n, service.GeminiCachedContentListMaxPageSize)
		}
	}
	beforeID := int64(0)
	if raw := strings.TrimSpace(c.Query("pageToken")); raw != "" {
		id, ok := decodeGeminiCachedContentPageToken(raw)
		if !ok {
			googleError(c, http.StatusBadRequest, "Invalid pageToken")
			return
		}
		beforeID = id
	}
	records, err := h.geminiCachedContentService.List(c.Request.Context(), apiKey.ID, *apiKey.GroupID, beforeID, pageSize+1)
	if err != nil {
		reqLog.Error("gemini.cached_content.list_failed", zap.Error(err))
		googleError(c, http.StatusInternalServerError, "Failed to list cached contents")
		return
	}
	resp := gin.H{}
	if len(records) > pageSize {
		records = records[:pageSize]
		resp["nextPageToken"] = encodeGeminiCachedContentPageToken(records[len(records)-1].ID)
	}
	if len(records) > 0 {
		views := make([]map[string]any, 0, len(records))
		for _, record := range records {
			views = append(views, service.GeminiCachedContentView(record))
		}
		resp["cachedContents"] = views
	}
	c.JSON(http.StatusOK, resp)
}

// GeminiCachedContentsGet GET /v1beta/cachedContents/:cacheID
func (h *GatewayHandler) GeminiCachedContentsGet(c *gin.Context) {
	apiKey, _, reqLog, ok := h.geminiCachedContentsPreamble(c, "handler.gemini_v1beta.cached_contents.get")
	if !ok {
		return
	}
	record, ok := h.resolveGeminiCachedContentOrWrite(c, reqLog, apiKey, c.Param("cacheID"))
	if !ok {
		return
	}
	c.JSON(http.StatusOK, service.GeminiCachedContentView(record))
}

// GeminiCachedContentsPatch PATCH /v1beta/cachedContents/:cacheID
// 只允许修改有效期；延长部分在本次请求内按增量时长收取存储费，缩短不退费。
// 同一缓存的修改串行执行：上游修改、本地写回与计费都在修改意图的租约内完成，并发的修改返回 409。
// 上游结果未知或本地写回失败的修改不计费，租约过期后由恢复流程把上游有效期回滚到修改前的到期时间。
func (h *GatewayHandler) GeminiCachedContentsPatch(c *gin.Context) {
	apiKey, _, reqLog, ok := h.geminiCachedContentsPreamble(c, "handler.gemini_v1beta.cached_contents.patch")
	if !ok {
		return
	}
	svc := h.geminiCachedContentService
	body, ok := readGeminiCachedContentBody(c)
	if !ok {
		return
	}
	record, ok := h.resolveGeminiCachedContentOrWrite(c, reqLog, apiKey, c.Param("cacheID"))
	if !ok {
		return
	}
	account, err := svc.BoundAccount(c.Request.Context(), record)
	if errors.Is(err, service.ErrGeminiCachedContentRouteMismatch) {
		markOpsRoutingCapacityLimited(c)
		googleError(c, http.StatusServiceUnavailable, geminiCachedContentUnavailableMessage)
		return
	}
	if err != nil {
		reqLog.Error("gemini.cached_content.load_account_failed", zap.Int64("account_id", record.AccountID), zap.Error(err))
		googleError(c, http.StatusInternalServerError, "Failed to load cached content account")
		return
	}
	if account == nil {
		googleError(c, http.StatusServiceUnavailable, geminiCachedContentUnavailableMessage)
		return
	}
	now := svc.Now()
	ttl, err := service.ParseGeminiCachedContentPatchRequest(body, c.Query("updateMask"), now, svc.MaxTTLForAccount(account))
	if err != nil {
		googleError(c, http.StatusBadRequest, err.Error())
		return
	}
	setOpsRequestContext(c, record.Model, false)
	pricingCtx, pricingAt := service.WithGatewayTokenRequestPricing(c.Request.Context())
	c.Request = c.Request.WithContext(pricingCtx)

	subscription, _ := middleware.GetSubscriptionFromContext(c)
	// 预留和结算共用同一上限，租约等待和上游耗时不得增加收费时长。
	expiryLimit := now.Add(ttl).Truncate(time.Microsecond)
	var usage *service.RecordUsageInput
	if expiryLimit.After(record.ExpireTime) {
		usage = h.geminiCachedContentUsage(c, apiKey, account, subscription, pricingAt, &service.ForwardResult{
			Model: record.Model, UpstreamModel: record.UpstreamModelID(),
		}, record.ChannelUsage, body)
		err := h.gatewayService.PinCacheExtensionPrice(c.Request.Context(), usage, record, expiryLimit)
		if errors.Is(err, service.ErrModelPricingUnavailable) {
			googlePlatformError(c, http.StatusBadRequest, fmt.Sprintf("Explicit context caching is not available for model %s: storage pricing is not configured", record.Model))
			return
		}
		if err != nil {
			writeGeminiCachedContentBillingError(c, err)
			return
		}
		if !h.checkGeminiCachedContentBilling(c, reqLog, apiKey, subscription) {
			return
		}
	}
	setOpsSelectedAccount(c, account.ID, account.Platform)
	mutation, err := svc.BeginPatch(c.Request.Context(), record, h.gatewayService, usage)
	if err != nil {
		writeGeminiMutationBeginError(c, reqLog, record.AccountID, err)
		return
	}
	if usage != nil {
		chargeDone, err := h.reserveGeminiCachedContentCharge(c, usage, nil)
		if err != nil {
			ctx, cancel := geminiCachedContentPersistContext(c)
			defer cancel()
			if releaseErr := svc.ReleaseMutation(ctx, mutation); releaseErr != nil {
				reqLog.Warn("gemini.cached_content.release_rejected_extension_failed", zap.Error(releaseErr))
			}
			reqLog.Info("gemini.cached_content.storage_charge_rejected", zap.Error(err))
			writeGeminiCachedContentBillingError(c, err)
			return
		}
		defer chargeDone()
	}
	upstream, err := svc.PatchUpstream(c.Request.Context(), account, record, ttl)
	if err != nil {
		h.writeGeminiMutationError(c, reqLog, record, mutation, err)
		return
	}
	write := &service.GeminiCacheWrite{Record: record, Mutation: mutation,
		ExpireTime: service.ClampGeminiCachedContentExpire(upstream.ExpireTime, expiryLimit).Truncate(time.Microsecond)}
	// Charge only the actual extension relative to the persisted baseline.
	if usage != nil {
		usage.Result.CacheStorageTokenHours = write.ExtensionTokenHours()
		if usage.Result.CacheStorageTokenHours == 0 {
			usage = nil
		}
	}
	err = h.submitGeminiCachedContentUsage(c, usage, write)
	if err != nil {
		reqLog.Error("gemini.cached_content.commit_mutation_failed", zap.Int64("account_id", account.ID), zap.Error(err))
		if errors.Is(err, service.ErrGeminiCachedContentMutationConflict) {
			writeGeminiCachedContentMutationConflict(c)
			return
		}
		googleError(c, http.StatusInternalServerError, "Failed to persist cached content expiration")
		return
	}
	c.JSON(http.StatusOK, service.GeminiCachedContentView(record))
}

// GeminiCachedContentsDelete DELETE /v1beta/cachedContents/:cacheID
// 删除不退还已收取的存储费。
func (h *GatewayHandler) GeminiCachedContentsDelete(c *gin.Context) {
	apiKey, _, reqLog, ok := h.geminiCachedContentsPreamble(c, "handler.gemini_v1beta.cached_contents.delete")
	if !ok {
		return
	}
	svc := h.geminiCachedContentService
	record, ok := h.resolveGeminiCachedContentOrWrite(c, reqLog, apiKey, c.Param("cacheID"))
	if !ok {
		return
	}
	account, err := svc.BoundAccount(c.Request.Context(), record)
	if errors.Is(err, service.ErrGeminiCachedContentRouteMismatch) {
		markOpsRoutingCapacityLimited(c)
		googleError(c, http.StatusServiceUnavailable, geminiCachedContentUnavailableMessage)
		return
	}
	if err != nil {
		reqLog.Error("gemini.cached_content.load_account_failed", zap.Int64("account_id", record.AccountID), zap.Error(err))
		googleError(c, http.StatusInternalServerError, "Failed to load cached content account")
		return
	}
	mutation, err := svc.BeginDeleteMutation(c.Request.Context(), record)
	if err != nil {
		writeGeminiMutationBeginError(c, reqLog, record.AccountID, err)
		return
	}
	if account != nil {
		setOpsSelectedAccount(c, account.ID, account.Platform)
		if err := svc.DeleteUpstream(c.Request.Context(), account, record); err != nil {
			var upErr *service.GeminiCachedContentUpstreamError
			if !errors.As(err, &upErr) || !upErr.NotFound() {
				h.writeGeminiMutationError(c, reqLog, record, mutation, err)
				return
			}
		}
	}
	persistCtx, cancelPersist := geminiCachedContentPersistContext(c)
	err = svc.DeleteMutation(persistCtx, record, mutation)
	cancelPersist()
	if err != nil {
		reqLog.Error("gemini.cached_content.forget_failed", zap.Error(err))
		googleError(c, http.StatusInternalServerError, "Failed to delete cached content")
		return
	}
	c.JSON(http.StatusOK, gin.H{})
}

func writeGeminiMutationBeginError(c *gin.Context, reqLog *zap.Logger, accountID int64, err error) {
	switch {
	case errors.Is(err, service.ErrInsufficientBalance), errors.Is(err, service.ErrBillingServiceUnavailable),
		errors.Is(err, service.ErrAPIKeyQuotaExhausted), errors.Is(err, service.ErrAPIKeyRateLimit5hExceeded),
		errors.Is(err, service.ErrAPIKeyRateLimit1dExceeded), errors.Is(err, service.ErrAPIKeyRateLimit7dExceeded):
		writeGeminiCachedContentBillingError(c, err)
	case errors.Is(err, service.ErrGeminiCachedContentNotFound):
		googleError(c, http.StatusForbidden, service.GeminiCachedContentNotFoundMessage)
	case errors.Is(err, service.ErrGeminiCachedContentMutationConflict):
		reqLog.Info("gemini.cached_content.mutation_conflict", zap.Int64("account_id", accountID), zap.Error(err))
		writeGeminiCachedContentMutationConflict(c)
	default:
		reqLog.Error("gemini.cached_content.begin_mutation_failed", zap.Int64("account_id", accountID), zap.Error(err))
		googleError(c, http.StatusInternalServerError, "Failed to change cached content")
	}
}

// DELETE 的资源不存在已由调用方按成功处理。PATCH 遇到该错误时也须持原租约软删。
// 仅明确未发送或上游明确拒绝时释放；5xx 和传输结果未知时留给恢复任务。
func (h *GatewayHandler) writeGeminiMutationError(c *gin.Context, reqLog *zap.Logger, record *service.GeminiCachedContent, mutation *service.GeminiCachedContentMutation, err error) {
	var upErr *service.GeminiCachedContentUpstreamError
	hasResponse := errors.As(err, &upErr)
	switch {
	case hasResponse && upErr.NotFound():
		ctx, cancel := geminiCachedContentPersistContext(c)
		defer cancel()
		if forgetErr := h.geminiCachedContentService.DeleteMutation(ctx, record, mutation); forgetErr != nil {
			reqLog.Warn("gemini.cached_content.forget_failed", zap.Error(forgetErr))
		}
	case errors.Is(err, service.ErrGeminiCachedContentRequestNotSent) || (hasResponse && upErr.StatusCode >= 400 && upErr.StatusCode < 500):
		ctx, cancel := geminiCachedContentPersistContext(c)
		defer cancel()
		if releaseErr := h.geminiCachedContentService.ReleaseMutation(ctx, mutation); releaseErr != nil {
			reqLog.Warn("gemini.cached_content.release_mutation_failed", zap.Error(releaseErr))
		}
	}
	switch {
	case errors.Is(err, service.ErrGeminiCachedContentRouteMismatch):
		markOpsRoutingCapacityLimited(c)
		googleError(c, http.StatusServiceUnavailable, geminiCachedContentUnavailableMessage)
	case errors.Is(err, service.ErrGeminiAuxiliaryUnavailable):
		writeGeminiAuxiliaryUnavailable(c)
	case service.IsUpstreamKeyAdmissionFailure(err):
		writeGeminiCachedContentKeyAdmissionError(c)
	case hasResponse:
		h.writeGeminiCachedContentUpstreamError(c, upErr)
	default:
		reqLog.Warn("gemini.cached_content.upstream_mutation_error", zap.Int64("account_id", record.AccountID), zap.Error(err))
		googleError(c, http.StatusBadGateway, "Upstream request failed")
	}
}

func (h *GatewayHandler) resolveGeminiCachedContentOrWrite(c *gin.Context, reqLog *zap.Logger, apiKey *service.APIKey, cacheID string) (*service.GeminiCachedContent, bool) {
	record, err := h.geminiCachedContentService.Resolve(c.Request.Context(), apiKey.ID, apiKey.GroupID, cacheID)
	if err != nil {
		if errors.Is(err, service.ErrGeminiCachedContentNotFound) {
			googleError(c, http.StatusForbidden, service.GeminiCachedContentNotFoundMessage)
			return nil, false
		}
		reqLog.Error("gemini.cached_content.lookup_failed", zap.Error(err))
		googleError(c, http.StatusInternalServerError, "Failed to load cached content")
		return nil, false
	}
	return record, true
}

// resolveGeminiCachedContentBinding 处理 generateContent / countTokens 请求对显式缓存的引用：
// 校验归属与模型后把引用改写为上游资源名，返回绑定记录；请求未引用缓存时返回 nil。
// 返回 false 表示已写出错误响应。
func (h *GatewayHandler) resolveGeminiCachedContentBinding(c *gin.Context, reqLog *zap.Logger, apiKey *service.APIKey, modelName string, body []byte) (*service.GeminiCachedContent, []byte, bool) {
	ref, err := service.FindGeminiCachedContentReference(body)
	if err != nil {
		googleError(c, http.StatusBadRequest, err.Error())
		return nil, nil, false
	}
	if ref == nil {
		return nil, body, true
	}
	if middleware.HasForcePlatform(c) || h.geminiCachedContentService == nil ||
		apiKey.Group == nil || apiKey.Group.Platform == service.PlatformComposite {
		googleError(c, http.StatusBadRequest, "cachedContent is not supported on this route")
		return nil, nil, false
	}
	record, err := h.geminiCachedContentService.Resolve(c.Request.Context(), apiKey.ID, apiKey.GroupID, ref.Name)
	if err != nil {
		if errors.Is(err, service.ErrGeminiCachedContentNotFound) {
			googleError(c, http.StatusForbidden, service.GeminiCachedContentNotFoundMessage)
			return nil, nil, false
		}
		reqLog.Error("gemini.cached_content.lookup_failed", zap.Error(err))
		googleError(c, http.StatusInternalServerError, "Failed to load cached content")
		return nil, nil, false
	}
	if record.Model != modelName {
		googleError(c, http.StatusBadRequest, fmt.Sprintf(
			"Model used by GenerateContent request (models/%s) and CachedContent (models/%s) has to be the same.", modelName, record.Model))
		return nil, nil, false
	}
	rewritten, err := service.RewriteGeminiCachedContentReference(body, ref, record.UpstreamName)
	if err != nil {
		googleError(c, http.StatusBadRequest, "Invalid cachedContent reference")
		return nil, nil, false
	}
	return record, rewritten, true
}

// acquireGeminiCachedContentAccountSlot 获取选中账号的并发槽（含等待计划）；返回 false 表示已写出错误响应。
func (h *GatewayHandler) acquireGeminiCachedContentAccountSlot(c *gin.Context, reqLog *zap.Logger, helper *ConcurrencyHelper, selection *service.AccountSelectionResult) (func(), bool) {
	if selection.Acquired {
		release := selection.ReleaseFunc
		if release == nil {
			release = func() {}
		}
		return helper.wrapAccountRelease(c.Request.Context(), release), true
	}
	account := selection.Account
	if selection.WaitPlan == nil {
		markOpsRoutingCapacityLimited(c)
		googleError(c, http.StatusServiceUnavailable, "No available Gemini accounts")
		return nil, false
	}
	canWait, err := helper.IncrementAccountWaitCount(c.Request.Context(), account.ID, selection.WaitPlan.MaxWaiting)
	if err != nil {
		reqLog.Warn("gemini.cached_content.account_wait_counter_increment_failed", zap.Int64("account_id", account.ID), zap.Error(err))
	} else if !canWait {
		googleError(c, http.StatusTooManyRequests, "Too many pending requests, please retry later")
		return nil, false
	}
	streamStarted := false
	release, acquireErr := helper.AcquireAccountSlotWithWaitTimeout(c, account.ID, selection.WaitPlan.MaxConcurrency, selection.WaitPlan.Timeout, false, &streamStarted)
	if err == nil {
		helper.DecrementAccountWaitCount(c.Request.Context(), account.ID)
	}
	if acquireErr != nil {
		reqLog.Warn("gemini.cached_content.account_slot_acquire_failed", zap.Int64("account_id", account.ID), zap.Error(acquireErr))
		googleConcurrencyError(c, acquireErr, "account")
		return nil, false
	}
	if release == nil {
		release = func() {}
	}
	return helper.wrapAccountRelease(c.Request.Context(), release), true
}

// Prepare one usage input for reservation and settlement. Retain only the payload hash.
func (h *GatewayHandler) geminiCachedContentUsage(
	c *gin.Context,
	apiKey *service.APIKey,
	account *service.Account,
	subscription *service.UserSubscription,
	pricingAt time.Time,
	result *service.ForwardResult,
	usageFields service.ChannelUsageFields,
	payload []byte,
) *service.RecordUsageInput {
	result.UpstreamPriceMultiplier = service.VertexUpstreamPriceMultiplier(account, result.UpstreamModel, "")
	if result.UpstreamModel == result.Model {
		result.UpstreamModel = ""
	}
	return &service.RecordUsageInput{
		Result:             result,
		APIKey:             apiKey,
		User:               apiKey.User,
		Account:            account,
		Subscription:       subscription,
		PricingAt:          pricingAt,
		InboundEndpoint:    GetInboundEndpoint(c),
		UpstreamEndpoint:   GetUpstreamEndpoint(c, account.Platform),
		UserAgent:          c.GetHeader("User-Agent"),
		IPAddress:          ip.GetClientIP(c),
		RequestPayloadHash: service.HashUsageRequestPayload(payload),
		APIKeyService:      h.apiKeyService,
		QuotaPlatform:      service.QuotaPlatform(c.Request.Context(), apiKey),
		ChannelUsageFields: usageFields,
	}
}

func (h *GatewayHandler) submitGeminiCachedContentUsage(c *gin.Context, input *service.RecordUsageInput, write *service.GeminiCacheWrite) error {
	if write != nil {
		ctx, cancel := geminiCachedContentPersistContext(c)
		defer cancel()
		if err := h.geminiCachedContentService.PersistUsage(ctx, h.gatewayService, write, input); err != nil {
			return err
		}
		if write.Staged() {
			return nil
		}
	}
	if input == nil {
		return nil
	}
	h.submitMandatoryUsageRecordTask(c.Request.Context(), func(ctx context.Context) {
		if err := h.gatewayService.RecordUsage(ctx, input); err != nil {
			logger.L().With(
				zap.String("component", "handler.gemini_v1beta.cached_contents"),
				zap.Int64("api_key_id", input.APIKey.ID),
				zap.Int64("account_id", input.Account.ID),
				zap.String("request_id", input.Result.RequestID),
			).Error("gemini.cached_content.record_usage_failed", zap.Error(err))
		}
	})
	return nil
}

// geminiCachedContentPersistContext 返回与客户端连接脱钩的落库 context：上游操作已生效时，客户端断开不应让本地记录缺失。
func geminiCachedContentPersistContext(c *gin.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(c.Request.Context()), geminiCachedContentPersistTimeout)
}

// cleanupGeminiCachedContentUpstream 尽力删除已在上游创建、但网关不会登记的缓存，避免其持续产生存储费。
func (h *GatewayHandler) cleanupGeminiCachedContentUpstream(reqLog *zap.Logger, account *service.Account, upstreamName, routeFingerprint string) {
	ctx, cancel := context.WithTimeout(context.Background(), geminiCachedContentPersistTimeout)
	defer cancel()
	if err := h.geminiCachedContentService.CleanupCreatedUpstream(ctx, account, upstreamName, routeFingerprint); err != nil {
		reqLog.Error("gemini.cached_content.orphan_cleanup_failed", zap.Int64("account_id", account.ID), zap.String("upstream_name", upstreamName), zap.Error(err))
	}
}

// reserveGeminiCachedContentCharge 按实际选中账号报价，释放创建阶段的估算预留后再登记确切金额。
// 返回的 done 须在 handler 结束时调用；预留随计费任务交接，落库后释放。
func (h *GatewayHandler) reserveGeminiCachedContentCharge(c *gin.Context, usage *service.RecordUsageInput, releaseEstimate func()) (func(), error) {
	ctx := c.Request.Context()
	amount, err := h.gatewayService.QuoteUsageCost(ctx, usage)
	if releaseEstimate != nil {
		releaseEstimate()
	}
	if err != nil {
		return inflightNoop, err
	}
	res, err := h.billingCacheService.ReserveCacheCharge(ctx, usage, amount)
	if err != nil {
		return inflightNoop, err
	}
	if res == nil {
		return inflightNoop, nil
	}
	c.Request = c.Request.WithContext(service.WithInflightReservation(ctx, res))
	return res.HandlerDone, nil
}

// writeGeminiCachedContentMutationConflict 回写同一缓存的修改冲突（Google 并发冲突语义 ABORTED），客户端可稍后重试。
func writeGeminiCachedContentMutationConflict(c *gin.Context) {
	c.JSON(http.StatusConflict, gin.H{
		"error": gin.H{
			"code":    http.StatusConflict,
			"message": "Another change to this cached content is in progress, please retry later",
			"status":  "ABORTED",
		},
	})
}

func writeGeminiCachedContentKeyAdmissionError(c *gin.Context) {
	markOpsRoutingCapacityLimited(c)
	googleErrorWithType(c, http.StatusServiceUnavailable, "api_error", string(service.UpstreamKeyAdmissionReason), "No shared upstream Key capacity is available")
}

func writeGeminiCachedContentBillingError(c *gin.Context, err error) {
	status, code, message, retryAfter := billingErrorDetails(err)
	if retryAfter > 0 {
		c.Header("Retry-After", strconv.Itoa(retryAfter))
	}
	googleErrorWithType(c, status, code, "", message)
}

// writeGeminiCachedContentUpstreamError 回写上游错误：缓存不存在统一返回标准 403（各上游形态不同且可能含上游资源 ID）；
// 账号凭据或权限类错误不是客户端问题，统一改为 502；限流 / 不可用按普通 Gemini 路径处理（透传规则、通用映射），
// 只有上游网关账号的这类响应反映持有缓存的上游账号状态，原样回写。
func (h *GatewayHandler) writeGeminiCachedContentUpstreamError(c *gin.Context, upErr *service.GeminiCachedContentUpstreamError) {
	status := upErr.StatusCode
	message := strings.TrimSpace(extractGoogleErrorMessage(upErr.Body))
	service.SetOpsUpstreamError(c, status, message, "")
	if upErr.NotFound() {
		service.MarkOpsRequestScopedError(c, "permission_error")
		c.Data(http.StatusForbidden, "application/json", []byte(service.GeminiCachedContentNotFoundResponse))
		return
	}
	if (status == http.StatusTooManyRequests || status >= http.StatusInternalServerError) && !upErr.UpstreamGateway {
		h.handleGeminiFailoverExhausted(c, &service.UpstreamFailoverError{StatusCode: status, ResponseBody: upErr.Body})
		return
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		googleError(c, http.StatusBadGateway, "Upstream account rejected the cached content request")
		return
	}
	if len(upErr.Body) == 0 || !json.Valid(upErr.Body) {
		if message == "" {
			message = http.StatusText(status)
		}
		googleError(c, status, message)
		return
	}
	c.Data(status, "application/json", upErr.Body)
}

func extractGoogleErrorMessage(body []byte) string {
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return ""
	}
	return envelope.Error.Message
}

func encodeGeminiCachedContentPageToken(id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(id, 10)))
}

func decodeGeminiCachedContentPageToken(raw string) (int64, bool) {
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0, false
	}
	id, err := strconv.ParseInt(string(decoded), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// mergeAccountIDSets 返回两个账号 ID 集合的并集（不修改入参）。
func mergeAccountIDSets(a, b map[int64]struct{}) map[int64]struct{} {
	out := make(map[int64]struct{}, len(a)+len(b))
	for id := range a {
		out[id] = struct{}{}
	}
	for id := range b {
		out[id] = struct{}{}
	}
	return out
}

// handleGeminiCachedContentFailoverExhausted 处理绑定缓存的请求在持有账号上重试耗尽：没有其他账号可换。
// 上游网关账号的限流 / 不可用响应反映持有缓存的上游账号状态，原样返回供客户端判断；
// 其余（含官方账号）仍按普通 Gemini 路径处理：透传规则、通用映射。
func (h *GatewayHandler) handleGeminiCachedContentFailoverExhausted(c *gin.Context, failoverErr *service.UpstreamFailoverError) {
	if failoverErr == nil || !failoverErr.BoundUpstreamPassthrough || len(failoverErr.ResponseBody) == 0 || !json.Valid(failoverErr.ResponseBody) {
		h.handleGeminiFailoverExhausted(c, failoverErr)
		return
	}
	service.SetOpsUpstreamError(c, failoverErr.StatusCode, service.ExtractUpstreamErrorMessage(failoverErr.ResponseBody), "")
	c.Data(failoverErr.StatusCode, "application/json", failoverErr.ResponseBody)
}
