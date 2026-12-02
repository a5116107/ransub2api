package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/service/basispoints"
	"github.com/Wei-Shaw/sub2api/internal/util/logredact"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

var excelBPSReplay basispoints.ReplayCache
var excelBPSCatalog basispoints.CatalogCache

// Independently authorized Excel grants never quarantine the primary Codex
// account. Legacy single-grant accounts retain their authentication policy.
func (s *OpenAIGatewayService) handleExcelBPSUnauthorized(ctx context.Context, account *Account, status int, headers http.Header, raw []byte, tokens ...string) {
	if account != nil && account.AuthConnectionID != "" {
		s.handleOpenAIAccountUpstreamError(ctx, account, status, headers, raw)
		return
	}
	if status != http.StatusUnauthorized || isQualityObservation(ctx) {
		return
	}
	if s.excelOAuthReauth != nil && account.GetCredential("client_id") != openai.ExcelClientID {
		if len(tokens) > 0 {
			stateCtx, cancel := openAIAccountStateContext(ctx)
			defer cancel()
			var cache OpenAITokenCache
			if s.openAITokenProvider != nil {
				cache = s.openAITokenProvider.tokenCache
			}
			if err := s.excelOAuthReauth.invalidateExcelAccessToken(stateCtx, account.ID, tokens[0], cache); err != nil {
				logger.LegacyPrintf("service.openai_excel_bps", "Excel grant invalidation failed: account_id=%d", account.ID)
			}
		}
		return
	}
	if s.rateLimitService == nil {
		return
	}
	fields := map[string]string{"message": "Excel BPS authentication failed"}
	code := extractUpstreamErrorCode(raw)
	if code == "token_invalidated" || code == "token_revoked" {
		fields["code"] = code
	}
	authError := map[string]any{"error": fields}
	if gjson.GetBytes(raw, "detail").String() == "Unauthorized" {
		authError["detail"] = "Unauthorized"
	}
	body, _ := json.Marshal(authError)
	stateCtx, cancel := openAIAccountStateContext(ctx)
	defer cancel()
	s.rateLimitService.HandleUpstreamError(stateCtx, account, status, headers, body)
}

func (s *OpenAIGatewayService) moveExcelBPSOn403(ctx context.Context, account *Account) bool {
	if account != nil && account.AuthConnectionID != "" {
		return false
	}
	target, enabled := account.ExcelBPS403GroupTarget()
	if !enabled || isQualityObservation(ctx) {
		return false
	}
	repo, ok := s.accountRepo.(AccountExcelBPSGroupRepository)
	if !ok {
		return false
	}
	stateCtx, cancel := openAIAccountStateContext(ctx)
	defer cancel()
	changed, err := repo.MoveExcelBPSOn403(stateCtx, account)
	if err != nil {
		logger.LegacyPrintf("service.openai_excel_bps", "automatic group action failed: account_id=%d error_type=%T", account.ID, err)
		return false
	}
	if changed {
		logger.LegacyPrintf("service.openai_excel_bps", "automatically updated groups after upstream HTTP 403: account_id=%d target_group_id=%d", account.ID, target)
	}
	return changed
}

func (s *OpenAIGatewayService) disableExcelBPSOn403(ctx context.Context, account *Account) bool {
	if account != nil && account.AuthConnectionID != "" {
		return false
	}
	if !account.IsExcelBPSAutoDisableOn403Enabled() || isQualityObservation(ctx) {
		return false
	}
	repo, ok := s.accountRepo.(AccountExcelBPSRepository)
	if !ok {
		return false
	}
	stateCtx, cancel := openAIAccountStateContext(ctx)
	defer cancel()
	changed, err := repo.DisableExcelBPSOn403(stateCtx, account)
	if err != nil {
		// Do not log upstream bodies, credentials or database query arguments.
		logger.LegacyPrintf("service.openai_excel_bps", "auto-disable failed: account_id=%d error_type=%T", account.ID, err)
		return false
	}
	if changed {
		logger.LegacyPrintf("service.openai_excel_bps", "automatically disabled Excel BPS after upstream HTTP 403: account_id=%d", account.ID)
	}
	return changed
}

func (s *OpenAIGatewayService) excelBPSImageRelay(ctx context.Context) (*basispoints.ImageRelay, error) {
	settings, err := s.settingService.GetExcelBPSImageRelaySettings(ctx)
	if err != nil {
		return nil, err
	}
	return s.excelBPSImageRelayForSettings(settings)
}

func (s *OpenAIGatewayService) excelBPSImageRelayForSettings(settings ExcelBPSImageRelaySettings) (*basispoints.ImageRelay, error) {
	if !settings.Enabled || settings.Mode == ExcelBPSImageModeNative {
		if s != nil {
			s.excelBPSImagesMu.Lock()
			if s.excelBPSImages != nil {
				_ = s.excelBPSImages.Close()
				s.excelBPSImages = nil
			}
			s.excelBPSImagesMu.Unlock()
		}
		return nil, nil
	}
	origin := settings.BaseURL
	if s.cfg != nil && s.cfg.Runtime.ImageRelayOwnerOrigin != "" {
		if err := config.ValidateImageRelayOwnerOrigin(s.cfg.Runtime.ImageRelayOwnerOrigin); err != nil {
			return nil, err
		}
		origin = strings.TrimRight(s.cfg.Runtime.ImageRelayOwnerOrigin, "/")
	}
	var err error
	s.excelBPSImagesMu.Lock()
	defer s.excelBPSImagesMu.Unlock()
	if s.excelBPSImages == nil {
		dataDir := strings.TrimSpace(os.Getenv("DATA_DIR"))
		if dataDir == "" {
			dataDir = "./data"
		}
		s.excelBPSImages, err = basispoints.NewImageRelay(origin, filepath.Join(dataDir, "bps-images"))
		if err == nil && s.settingService != nil && s.settingService.Serverless != nil {
			s.excelBPSImages.SetURLDecorator(s.settingService.Serverless.ImageOwnerURL)
		}
	}
	if err == nil {
		err = s.excelBPSImages.Configure(origin, settings.Limits)
	}
	return s.excelBPSImages, err
}

func (s *OpenAIGatewayService) CloseExcelBPSImages() error {
	if s == nil {
		return nil
	}
	s.excelBPSImagesMu.Lock()
	defer s.excelBPSImagesMu.Unlock()
	return s.excelBPSImages.Close()
}

// ServeExcelBPSImage allows the upstream to retrieve an unguessable temporary URL.
func (s *OpenAIGatewayService) ServeExcelBPSImage(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	relay, err := s.excelBPSImageRelay(c.Request.Context())
	if err != nil || relay == nil {
		http.NotFound(c.Writer, c.Request)
		return
	}
	relay.ServeHTTP(c.Writer, c.Request)
}

func excelBPSAccountID(account *Account, accessToken string) string {
	if accountID := strings.TrimSpace(account.GetChatGPTAccountID()); accountID != "" {
		return accountID
	}
	claims, err := openai.DecodeIDToken(accessToken)
	if err != nil || claims.OpenAIAuth == nil {
		return ""
	}
	return strings.TrimSpace(claims.OpenAIAuth.ChatGPTAccountID)
}

// Only a digest of routing and credential identity becomes cache scope. OAuth
// refresh preserves it when the token identifies the same upstream principal;
// opaque credentials use their own digest instead of guessing ownership.
func excelBPSCacheScope(c *gin.Context, account *Account, model, identity, accountID, token string) string {
	type principalIdentity struct {
		Issuer, Subject, Account, User, LegacyUser, Organization, ClientID, AuthorizedParty, TokenDigest string
		Audience                                                                                         []string
	}
	principal := principalIdentity{}
	if claims, err := openai.DecodeIDToken(token); err == nil {
		principal.Issuer = claims.Iss
		principal.Subject = claims.Sub
		principal.ClientID = claims.ClientID
		principal.AuthorizedParty = claims.AuthorizedParty
		principal.Audience = append([]string(nil), claims.Aud...)
		slices.Sort(principal.Audience)
		principal.Audience = slices.Compact(principal.Audience)
		if claims.OpenAIAuth != nil {
			principal.Account = claims.OpenAIAuth.ChatGPTAccountID
			principal.User = claims.OpenAIAuth.ChatGPTUserID
			principal.LegacyUser = claims.OpenAIAuth.UserID
			principal.Organization = claims.OpenAIAuth.POID
		}
	}
	if strings.TrimSpace(principal.Subject) == "" && strings.TrimSpace(principal.User) == "" && strings.TrimSpace(principal.LegacyUser) == "" {
		principal.TokenDigest = fmt.Sprintf("%x", sha256.Sum256([]byte(token)))
	}
	userID := int64(0)
	if c != nil {
		if key := getAPIKeyFromContext(c); key != nil {
			userID = key.UserID
		}
	}
	encoded, _ := json.Marshal(struct {
		Version, Model, Identity, AccountID, ConnectionID string
		AccountRowID, UserID, KeyID, GroupID              int64
		Route                                             [32]byte
		Principal                                         principalIdentity
	}{"bps-v2", model, identity, accountID, account.AuthConnectionID, account.ID, userID, getAPIKeyIDFromContext(c),
		getOpenAIGroupIDFromContext(c), AccountRouteFingerprint(account), principal})
	return fmt.Sprintf("bps-v2:%x", sha256.Sum256(encoded))
}

func newExcelBPSRequest(ctx context.Context, body []byte, token, accountID string) (*http.Request, error) {
	return newExcelBPSRequestTo(ctx, basispoints.ResponsesURL, "text/event-stream", body, token, accountID)
}

func newExcelBPSRequestTo(ctx context.Context, targetURL, accept string, body []byte, token, accountID string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header = http.Header{
		"Authorization": {"Bearer " + token}, "Chatgpt-Account-Id": {accountID}, "X-Openai-Account-Id": {accountID},
		"X-Basispoints-Auth-Mode": {"chatgpt"}, "Content-Type": {"application/json"}, "Accept": {accept},
		"Origin": {"https://bps.openai.com"}, "User-Agent": {"Mozilla/5.0"},
		"X-Openai-Internal-Basispoints-Client-Product":       {"basispoints-excel-plugin"},
		"X-Openai-Internal-Basispoints-Client-Agent-Profile": {"excel"},
	}
	// Derive the user only from the bearer actually sent on this request. The
	// parent account can retain a different Codex grant or stale user metadata.
	// Decoding projects identity; it does not assert JWT signature validation.
	if claims, decodeErr := openai.DecodeIDToken(token); decodeErr == nil && claims.OpenAIAuth != nil {
		userID := strings.TrimSpace(firstNonEmptyReauth(claims.OpenAIAuth.ChatGPTUserID, claims.OpenAIAuth.UserID))
		if userID != "" && !strings.ContainsAny(userID, "\r\n") {
			req.Header.Set("X-Openai-Account-User-Id", userID)
		}
	}
	return req, nil
}

// BPS deliberately bypasses Codex ticket/cookie injection and OAuth plugins:
// only the selected account's bearer and ChatGPT account ID belong on this host.
func (s *OpenAIGatewayService) forwardExcelBPS(ctx context.Context, c *gin.Context, account *Account, body []byte, start time.Time) (forwardResult *OpenAIForwardResult, forwardErr error) {
	ctx = withAccountTestMonitoringSite(ctx, "https://bps.openai.com")
	defer func() {
		// A budget can be lost while an adapter reads or closes an otherwise
		// complete response. Keep that local outcome after all body cleanup.
		if local := monitoringProbeLocalError(ctx); local != nil {
			forwardErr = local
		}
	}()
	var compactUsage OpenAIUsage
	var compactID string
	originalImagePolicyModel := gjson.GetBytes(body, "model").String()
	var compactEffort string
	defer func() {
		if compactID == "" || !openAIUsageHasTokens(&compactUsage) {
			return
		}
		if forwardResult == nil {
			forwardResult = &OpenAIForwardResult{Model: originalImagePolicyModel, ReasoningEffort: &compactEffort, UpstreamModel: gjson.GetBytes(body, "model").String(), UpstreamEndpoint: "/basispoints/api/responses", RequestID: compactID, Stream: gjson.GetBytes(body, "stream").Bool(), Duration: time.Since(start)}
		}
		addImagePolicyUsage(&forwardResult.Usage, compactUsage)
	}()
	fail := func(status int, code, message string, param ...string) (*OpenAIForwardResult, error) {
		// A compact keepalive may already have committed SSE headers. Otherwise
		// finish a single JSON response so the handler cannot append another error.
		committed := StopOpenAICompactSSEKeepaliveCommitted(c)
		MarkResponseCommitted(c)
		if committed {
			failureParam := ""
			if len(param) > 0 {
				failureParam = param[0]
			}
			writeOpenAICompactSSEFailureMessageParam(c, status, code, message, failureParam)
		} else {
			errorType := "invalid_request_error"
			if status >= 500 {
				errorType = "server_error"
			}
			errorBody := gin.H{"type": errorType, "code": code, "message": message}
			if len(param) > 0 && param[0] != "" {
				errorBody["param"] = param[0]
			}
			c.JSON(status, gin.H{"error": errorBody})
		}
		return nil, &excelBPSForwardError{code: code}
	}
	originalModel := gjson.GetBytes(body, "model").String()
	model := account.GetMappedModel(originalModel)
	stream := gjson.GetBytes(body, "stream").Bool()
	clientCanceled := func() (*OpenAIForwardResult, error) {
		StopOpenAICompactSSEKeepaliveCommitted(c)
		MarkResponseCommitted(c)
		MarkOpsClientCancellation(c, stream)
		// No response or metered usage exists before headers; do not create a usage row.
		return nil, context.Canceled
	}
	// No output exists yet, so the handler may replay the request on another
	// account within its switch budget unless the client is already gone.
	failoverRateLimited := func(retryAfter string, responseHeaders ...http.Header) (*OpenAIForwardResult, error) {
		if !isQualityObservation(ctx) {
			s.coolDownExcelBPS(ctx, account, retryAfter, responseHeaders...)
		}
		if isExcelBPSClientCancellation(c, ctx.Err()) {
			return clientCanceled()
		}
		return nil, newExcelBPSRateLimitedFailoverError(retryAfter)
	}
	// BPS returns before the native forwarder's tier policy. Apply that same
	// administrator policy before building the BPS wire body.
	body, err := s.applyOpenAIFastPolicyToBody(ctx, account, model, body)
	if err != nil {
		var blocked *OpenAIFastBlockedError
		if errors.As(err, &blocked) {
			MarkResponseCommitted(c)
			writeOpenAIFastPolicyBlockedResponse(c, blocked)
		}
		return nil, err
	}
	imageSettings, err := s.settingService.GetExcelBPSImageRelaySettings(ctx)
	if err != nil {
		if isExcelBPSClientCancellation(c, err) {
			return clientCanceled()
		}
		return fail(503, "basispoints_image_settings_unavailable", "Excel BPS image settings are unavailable")
	}
	// Reserve before the body is rewritten or converted. A rejection has not
	// written anything yet, so the handler may switch to another account.
	releaseImageAdmission, err := s.admitExcelBPSImageRequest(c, imageSettings, len(body))
	if err != nil {
		return nil, err
	}
	defer releaseImageAdmission()
	body, err = sjson.SetBytes(body, "model", model)
	if err != nil {
		return fail(400, "basispoints_request_invalid", "Invalid model request")
	}
	identity, transient := resolveExcelBPSIdentity(c, body, getAPIKeyIDFromContext(c), account.IsExcelBPSMihomoEnabled())
	if account.AuthConnectionID != "" && identity != "" {
		identity = isolateOpenAIUpstreamSessionID(getAPIKeyIDFromContext(c), account, identity)
	}

	if identity != "" {
		body, err = sjson.SetBytes(body, "prompt_cache_key", identity)
		if err != nil {
			return nil, err
		}
	}
	if isOpenAIResponsesCompactPath(c) {
		var request map[string]any
		if err = json.Unmarshal(body, &request); err != nil {
			return fail(400, "basispoints_request_invalid", "Invalid compact request")
		}
		var input []any
		switch v := request["input"].(type) {
		case []any:
			input = v
		case string:
			input = []any{map[string]any{"role": "user", "content": v}}
		default:
			return fail(400, "basispoints_request_invalid", "Compact requires input")
		}
		request["input"] = append(input, map[string]any{"type": "compaction_trigger"})
		request["tool_choice"] = "none"
		body, err = json.Marshal(request)
		if err != nil {
			return nil, err
		}
	}
	sessionScope := fmt.Sprintf("account:%d/key:%d/thread:%s", account.ID, getAPIKeyIDFromContext(c), identity)
	if account.AuthConnectionID != "" {
		sessionScope += "/connection:" + account.AuthConnectionID
	}
	if transient {
		sessionScope = "transient:" + sessionScope
	}
	if err = basispoints.ValidateNewAgentMessage(body); err != nil {
		return fail(400, "basispoints_request_invalid", err.Error())
	}
	if account.IsExcelBPSIgnoreEncryptedContentEnabled() {
		body, err = basispoints.StripEncryptedContent(body)
		if err != nil {
			return fail(400, "basispoints_request_invalid", err.Error())
		}
	}
	var searchPlan *basispoints.SearchPlan
	body, searchPlan, err = basispoints.NormalizeWebSearchRequest(body, account.IsExcelBPSSearchEnabled() && !isControlledExperiment(ctx), account.IsExcelBPSSearchAutoEnabled())
	if err != nil {
		return fail(400, "basispoints_request_invalid", err.Error())
	}
	// Capture client references before native-image preparation installs its
	// internal preflight placeholder or image policy rewrites the body.
	clientFileIDs, err := basispoints.ImageFileReferences(body)
	if err != nil {
		return fail(400, "basispoints_request_invalid", "Invalid image references")
	}
	clientEncrypted, err := basispoints.EncryptedHistoryReferences(body)
	if err != nil {
		return fail(400, "basispoints_request_invalid", "Invalid encrypted history")
	}
	// Acquire the logical request exit before token lookup: an expired Excel
	// grant must refresh through the same lease as attachments and generation.
	if c != nil {
		c.Set(openAIRequestProxyOpsKey, (*openAIRequestProxyRoute)(nil))
	}
	proxyCtx, releaseProxy, proxyErr := s.beginOpenAIRequestProxy(ctx, nil, account)
	if proxyErr != nil {
		if isExcelBPSClientCancellation(c, proxyErr) {
			return clientCanceled()
		}
		return fail(503, "basispoints_proxy_unavailable", "No healthy BPS session proxy is available; retry later")
	}
	defer releaseProxy()
	ctx = proxyCtx
	if route, ok := openAIRequestProxyFromContext(ctx, account.ID); ok && c != nil {
		c.Set(openAIRequestProxyOpsKey, route)
	}
	token, err := s.getExcelBPSAccessToken(ctx, account)
	if err != nil {
		if isExcelBPSClientCancellation(c, err) {
			return clientCanceled()
		}
		if IsExcelAuthorizationError(err) {
			code := "basispoints_auth_" + strings.ToLower(strings.TrimPrefix(infraerrors.Reason(err), "OPENAI_EXCEL_AUTH_"))
			return fail(503, code, infraerrors.Message(err))
		}
		return fail(502, "basispoints_auth_unavailable", "Excel OAuth credential is unavailable; see Credential Operations")
	}
	accountID := excelBPSAccountID(account, token)
	if accountID == "" {
		return fail(400, "basispoints_account_id_missing", "Excel BPS requires chatgpt_account_id")
	}
	scope := excelBPSCacheScope(c, account, strings.TrimSpace(model), identity, accountID, token)
	imagePolicy, err := s.prepareExcelImagePolicy(ctx, c, body, imageSettings, scope, identity != "" && !transient)
	if err != nil {
		var policyErr *excelImagePolicyError
		if errors.As(err, &policyErr) {
			return fail(policyErr.Status, policyErr.Code, policyErr.Message)
		}
		return fail(400, "basispoints_request_invalid", err.Error())
	}
	if len(imagePolicy.reconciledBody) > 0 {
		maxImageMiB, maxTotalMiB := imageSettings.Limits.MaxImageMiB, imageSettings.Limits.MaxTotalMiB
		if imageSettings.Mode == ExcelBPSImageModeNative {
			maxImageMiB, maxTotalMiB = 20, 32
		}
		if err = basispoints.ValidateImageBudget(body, maxImageMiB, maxTotalMiB); err != nil {
			return fail(400, "basispoints_request_invalid", err.Error())
		}
		body = imagePolicy.reconciledBody
	}
	var compactOutput []any
	var compactUsageWire map[string]any
	var images *basispoints.NativeImages
	if imageSettings.Enabled && imageSettings.Mode == ExcelBPSImageModeNative {
		images, err = basispoints.PrepareNativeImagesWithLimit(body, imagePolicy.maxImages)
		if err == nil {
			body, err = images.Body()
		}
	} else {
		var relay *basispoints.ImageRelay
		relay, err = s.excelBPSImageRelayForSettings(imageSettings)
		if err != nil {
			return fail(503, "basispoints_image_relay_unavailable", "Excel BPS image relay is unavailable")
		}
		body, err = relay.RewriteWithImageLimit(body, scope, imagePolicy.maxImages)
	}
	if err != nil {
		if errors.Is(err, basispoints.ErrImageRelayFull) {
			return fail(503, "basispoints_image_relay_full", err.Error())
		}
		if errors.Is(err, basispoints.ErrImageRelayStorage) {
			return fail(503, "basispoints_image_relay_unavailable", err.Error())
		}
		return fail(400, "basispoints_request_invalid", err.Error())
	}
	// Validate the complete request before uploading any attachments. The native
	// plan contains valid placeholder IDs until all local protocol checks pass.
	var replay *basispoints.ReplayCache
	var catalog *basispoints.CatalogCache
	fileCatalog := &excelBPSCatalog
	var sharedReplay *basispoints.ReplayCache
	var fileStore basispoints.StateStore
	if s.cfg != nil && s.cfg.Gateway.ExcelBPSStateRedisEnabled {
		store, ok := s.cache.(basispoints.StateStore)
		if !ok {
			fileCatalog = nil
		} else {
			fileStore = store
			sharedReplay, fileCatalog = basispoints.NewPersistentCaches(ctx, store)
		}
	}
	if identity != "" {
		replay, catalog = &excelBPSReplay, &excelBPSCatalog
		if s.cfg != nil && s.cfg.Gateway.ExcelBPSStateRedisEnabled && !transient {
			if fileCatalog == nil {
				return fail(503, "basispoints_state_unavailable", basispoints.ErrStateUnavailable.Error())
			}
			replay, catalog = sharedReplay, fileCatalog
		}
	}
	var upstreamBody []byte
	var bridge *basispoints.Bridge
	if images != nil {
		upstreamBody, bridge, err = images.PrepareWithCatalog(scope, replay, catalog)
	} else {
		upstreamBody, bridge, err = basispoints.PrepareWithCatalog(body, scope, replay, catalog)
	}
	if err != nil {
		if errors.Is(err, basispoints.ErrStateUnavailable) {
			return fail(503, "basispoints_state_unavailable", basispoints.ErrStateUnavailable.Error())
		}
		var schemaErr *basispoints.ToolSchemaValidationError
		if errors.As(err, &schemaErr) {
			return fail(400, "basispoints_request_invalid", schemaErr.Error(), schemaErr.Path)
		}
		var contentErr *basispoints.ContentValidationError
		if errors.As(err, &contentErr) {
			return fail(400, "basispoints_request_invalid", err.Error(), contentErr.Path)
		}
		return fail(400, "basispoints_request_invalid", err.Error())
	}
	groupID, enforceGroup := openAITurnAdmissionGroupFromContext(c)
	originGuard := &excelBPSOriginGuard{cache: fileCatalog, store: fileStore, origin: excelBPSRouteOrigin(account, accountID, token), groupID: groupID, enforceGroup: enforceGroup}
	if _, err := originGuard.check(ctx, clientFileIDs); err != nil {
		return fail(503, "admission_unavailable", "Excel BPS file origin is unavailable for this route")
	}
	if _, err := originGuard.encrypted(ctx, clientEncrypted, false); err != nil {
		return fail(503, "admission_unavailable", "Excel BPS encrypted history is unavailable for this route")
	}
	if images != nil && images.HasImages() && fileCatalog == nil {
		return fail(503, "admission_unavailable", "Excel BPS file origin is unavailable for this route")
	}
	// Plain text requests cannot acquire an origin-bound reference later in this
	// preparation path, except when automatic image compaction creates one.
	if len(clientFileIDs) > 0 || len(clientEncrypted) > 0 || imagePolicy.split > 0 || images != nil && images.HasImages() {
		ctx = context.WithValue(ctx, excelBPSOriginKey{}, originGuard)
	}
	ctx = withAvailabilityBPSSource(ctx, body, bridge)
	requestAcquire := s.excelBPSAcquireFor(account)
	attachmentProxy := ""
	if account.Proxy != nil {
		attachmentProxy = account.Proxy.URL()
	}
	if images != nil && images.HasImages() && (account.IsExcelBPSMihomoEnabled() || account.ExcelBPSRequestProxyEnabled()) {
		var lease excelBPSLease
		// Pin the attachment upload and the Responses request to the same exit,
		// whichever pool the account chose.
		attachmentProxy, lease, err = acquireExcelBPSAttachmentProxy(ctx, c, account, sessionScope, requestAcquire)
		if err != nil {
			if isExcelBPSClientCancellation(c, err) {
				return clientCanceled()
			}
			return fail(503, "basispoints_proxy_unavailable", "No healthy BPS session proxy is available; retry later")
		}
		defer lease.Release()
		requestAcquire = pinnedExcelBPSAcquire(attachmentProxy, lease)
	}
	if images != nil && images.HasImages() {
		attachmentScope := ""
		if identity != "" {
			attachmentScope = scope + "\x00" + accountID + "\x00" + token
		}
		body, err = images.Upload(ctx, &s.excelBPSAttachments, attachmentScope, func(uploadCtx context.Context, img basispoints.InlineAttachment) (string, error) {
			SetActualOpenAIUpstreamEndpoint(c, "/basispoints/api/attachments")
			id, uploadErr := s.uploadExcelBPSAttachment(uploadCtx, account, token, accountID, attachmentProxy, img)
			if uploadErr != nil {
				return "", uploadErr
			}
			if err := originGuard.remember(uploadCtx, id); err != nil {
				return "", err
			}
			return id, nil
		})
		if err != nil {
			if monitoringProbeDeferral(err, time.Now()) != nil {
				return nil, err
			}
			if isExcelBPSClientCancellation(c, err) {
				return clientCanceled()
			}
			if IsOpenAITurnAdmissionError(err) {
				return fail(503, "admission_unavailable", "Excel BPS request admission is unavailable; retry later")
			}
			status, code := http.StatusBadGateway, "basispoints_attachment_error"
			var uploadError *excelBPSAttachmentError
			if errors.As(err, &uploadError) {
				status = uploadError.status
			}
			if errors.Is(err, basispoints.ErrAttachmentBusy) {
				status = http.StatusServiceUnavailable
			}
			if status == http.StatusTooManyRequests && uploadError != nil {
				recordExcelBPSAttachmentFailure(ctx, c, account, err, true)
				return failoverRateLimited(uploadError.retryAfter)
			}
			recordExcelBPSAttachmentFailure(ctx, c, account, err, false)
			if status == http.StatusUnauthorized {
				return fail(status, code, "Excel BPS attachment authentication failed; request was not replayed")
			}
			return fail(status, code, "Excel BPS attachment upload failed; request was not replayed and account scheduling was not changed")
		}
		upstreamBody, bridge, err = bridge.Reprepare(body)
		if err != nil {
			return fail(400, "basispoints_request_invalid", err.Error())
		}
	}
	requestCtx := WithHTTPUpstreamRedirectsDisabled(WithHTTPUpstreamProfile(ctx, HTTPUpstreamProfileExcelBPS))
	readFaults := &availabilityReadFaultTracker{}
	requestCtx = context.WithValue(requestCtx, availabilityReadFaultTrackerKey{}, readFaults)

	if imagePolicy.split > 0 {
		logger.LegacyPrintf("service.openai_excel_bps", "image policy auto compact: account_id=%d history_images=%d new_images=%d limit=%d", account.ID, basispoints.CountInlineImages(imagePolicy.history.Input[:imagePolicy.split]), basispoints.CountInlineImages(imagePolicy.history.Input[imagePolicy.split:]), imageSettings.Limits.MaxImages)
		uploaded, inspectErr := basispoints.InspectImageHistory(body)
		if inspectErr != nil {
			return fail(400, "basispoints_request_invalid", inspectErr.Error())
		}
		compactBody, buildErr := uploaded.WithInput(uploaded.Input[:imagePolicy.split], true)
		if buildErr != nil {
			return fail(400, "basispoints_request_invalid", "Could not prepare image compaction")
		}
		compactWire, _, buildErr := bridge.Reprepare(compactBody)
		if buildErr != nil {
			return fail(400, "basispoints_request_invalid", buildErr.Error())
		}
		SetActualOpenAIUpstreamEndpoint(c, "/basispoints/api/responses")
		cr, cl, cp, compactErr := s.doExcelBPSRequest(requestCtx, c, account, sessionScope, compactWire, token, accountID, requestAcquire)
		if cl != nil {
			defer cl.Release()
		}
		if compactErr != nil {
			if monitoringProbeDeferral(compactErr, time.Now()) != nil {
				return nil, compactErr
			}
			if IsOpenAITurnAdmissionError(compactErr) {
				return fail(503, "admission_unavailable", "Excel BPS request admission is unavailable; retry later")
			}
			return fail(502, "basispoints_image_compaction_failed", "Image history compaction connection failed; generation was not started")
		}
		compactID = cr.Header.Get("x-request-id")
		if compactID == "" {
			compactID = "image-compaction"
		}
		if cr.StatusCode < 200 || cr.StatusCode >= 300 {
			raw, _ := io.ReadAll(io.LimitReader(cr.Body, 512<<10))
			_ = cr.Body.Close()
			s.handleExcelBPSUnauthorized(ctx, account, cr.StatusCode, cr.Header, raw, token)
			if cr.StatusCode == 403 {
				s.moveExcelBPSOn403(ctx, account)
				s.disableExcelBPSOn403(ctx, account)
			}
			return fail(cr.StatusCode, "basispoints_image_compaction_failed", "Image history compaction was rejected; generation was not started")
		}
		s.UpdateCodexUsageSnapshotFromHeaders(ctx, account.ID, cr.Header)
		compactEffort = bridge.Effort
		compactResponse, compactErr := basispoints.ReadImageCompaction(cr.Body, func(payload []byte) { s.parseSSEUsageBytes(payload, &compactUsage) })
		_ = cr.Body.Close()
		if compactResponse != nil {
			encoded, _ := json.Marshal(map[string]any{"type": "response.completed", "response": compactResponse})
			s.parseSSEUsageBytes(encoded, &compactUsage)
			compactUsageWire, _ = compactResponse["usage"].(map[string]any)
		}
		if compactErr != nil {
			if errors.Is(compactErr, basispoints.ErrImageCompactionIncomplete) {
				readFaults.observeIncomplete(ctx, s.rateLimitService, account)
			}
			return fail(502, "basispoints_image_compaction_failed", "Image history compaction did not complete; generation was not started")
		}
		window, _, compactErr := basispoints.CompactWindow(compactResponse)
		if compactErr != nil {
			return fail(502, "basispoints_image_compaction_failed", compactErr.Error())
		}
		windowJSON, compactErr := json.Marshal(map[string]any{"input": window})
		if compactErr != nil {
			return fail(502, "basispoints_image_compaction_failed", "Could not inspect compacted history")
		}
		windowEncrypted, compactErr := basispoints.EncryptedHistoryReferences(windowJSON)
		if compactErr != nil {
			return fail(502, "basispoints_image_compaction_failed", "Could not inspect compacted history")
		}
		if _, compactErr = originGuard.encrypted(ctx, windowEncrypted, true); compactErr != nil {
			return fail(503, "admission_unavailable", "Excel BPS encrypted history origin is unavailable")
		}
		next := append(append([]any{}, window...), uploaded.Input[imagePolicy.split:]...)
		// Count retained inline tool images, not the uploaded attachment placeholders.
		if basispoints.CountInlineImages(window)+basispoints.CountInlineImages(imagePolicy.history.Input[imagePolicy.split:]) > imageSettings.Limits.MaxImages {
			return fail(400, "basispoints_image_compaction_insufficient", "Compacted history still exceeds the image limit; reduce new images or compact manually")
		}
		body, compactErr = uploaded.WithInput(next, false)
		if compactErr != nil {
			return fail(400, "basispoints_request_invalid", "Could not prepare compacted continuation")
		}
		upstreamBody, bridge, compactErr = bridge.Reprepare(body)
		if compactErr != nil {
			return fail(400, "basispoints_request_invalid", compactErr.Error())
		}
		if compactErr = imagePolicy.checkpoint(ctx, window); compactErr != nil {
			return fail(503, "basispoints_image_checkpoint_unavailable", "Could not save compacted history safely; retry or run compact manually")
		}
		compactOutput = window
		if cl != nil {
			requestAcquire = pinnedExcelBPSAcquire(cp, cl)
		}
	}
	SetActualOpenAIUpstreamEndpoint(c, "/basispoints/api/responses")
	SetOpsUpstreamModel(c, model)
	upstreamBody, err = searchPlan.Attach(upstreamBody, bridge)
	if err != nil {
		return fail(400, "basispoints_request_invalid", err.Error())
	}
	sent := time.Now()
	resp, lease, proxyURL, err := s.doExcelBPSRequest(requestCtx, c, account, sessionScope, upstreamBody, token, accountID, requestAcquire)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(sent).Milliseconds())
	if err != nil {
		if monitoringProbeDeferral(err, time.Now()) != nil {
			return nil, err
		}
		if isExcelBPSClientCancellation(c, err) {
			return clientCanceled()
		}
		if IsOpenAITurnAdmissionError(err) {
			return fail(503, "admission_unavailable", "Excel BPS request admission is unavailable; retry later")
		}
		if errors.Is(err, errExcelBPSProxyUnavailable) {
			return fail(503, "basispoints_proxy_unavailable", "No healthy BPS session proxy is available; retry later")
		}
		return fail(502, "basispoints_transport_error", "Excel BPS connection failed; request was not replayed after sending")
	}
	if lease != nil {
		defer lease.Release()
	}
	defer func() {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
	}()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		observeBPSTestResponse(ctx, resp, model, token, "")
	}
	if resp.StatusCode == http.StatusBadRequest {
		// Read and close before retrying: the HTTP body owns the account's
		// concurrency slot. Keep the proxy lease for the exact same exit.
		const maxRejectionBytes = 512 << 10
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxRejectionBytes+1))
		_ = resp.Body.Close()
		if local := monitoringProbeLocalError(requestCtx); local != nil {
			return nil, local
		}
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		if retryBody, retry := prepareExcelBPSInvalidEncryptedRetry(upstreamBody, raw); !isControlledExperiment(ctx) && retry && readErr == nil && len(raw) <= maxRejectionBytes && ctx.Err() == nil {
			retryReq, retryErr := newExcelBPSRequest(requestCtx, retryBody, token, accountID)
			if retryErr != nil {
				return fail(502, "basispoints_transport_error", "Excel BPS recovery request could not be prepared")
			}
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
				ProxyID: opsUpstreamProxyID(account), ProxyName: opsUpstreamProxyName(account),
				UpstreamStatusCode: resp.StatusCode, UpstreamRequestID: resp.Header.Get("x-request-id"),
				UpstreamURL: basispoints.ResponsesURL, Kind: "invalid_encrypted_content_retry",
				Message: "Excel BPS rejected encrypted reasoning; retrying once without opaque reasoning on the same route",
			})
			logger.LegacyPrintf("service.openai_excel_bps", "retrying invalid encrypted reasoning once: account_id=%d", account.ID)
			c.Set("excel_bps_upstream_attempt", c.GetInt("excel_bps_upstream_attempt")+1)
			// Do not re-enter proxy acquisition or transport retries after sending.
			resp, err = s.doPriorityObservedHTTP(retryReq, proxyURL, account)
			if err == nil {
				s.guardExcelBPSProgress(requestCtx, resp)
			}
			SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(sent).Milliseconds())
			if err != nil {
				if monitoringProbeDeferral(err, time.Now()) != nil {
					return nil, err
				}
				if isExcelBPSClientCancellation(c, err) {
					return clientCanceled()
				}
				if IsOpenAITurnAdmissionError(err) {
					return fail(503, "admission_unavailable", "Excel BPS request admission is unavailable; retry later")
				}
				if lease != nil && ctx.Err() == nil {
					lease.ReportFailure()
				}
				return fail(502, "basispoints_transport_error", "Excel BPS recovery connection failed; request was not replayed again")
			}
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				observeBPSTestResponse(ctx, resp, model, token, "")
			}
			upstreamBody = retryBody
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if lease != nil && resp.StatusCode >= 500 && ctx.Err() == nil {
			lease.ReportUpstreamFailure()
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
		// A BPS 5xx is a transient server failure, not a connection credential
		// failure. Like a legacy BPS account, fail only this request and keep the
		// managed connection schedulable; cooling it would stop every request on
		// the account until the cooldown expires.
		if account.AuthConnectionID != "" && resp.StatusCode < http.StatusInternalServerError {
			s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, raw, model)
		}

		observeBPSTestResponse(ctx, resp, model, token, gjson.GetBytes(raw, "error.code").String())
		// BPS throttles its own endpoint. A BPS 429 must not write Codex
		// quota/cooldown state; it cools only the BPS route and fails over.
		// Preserve the original rejection for Ops without exposing it to clients.
		// BPS errors can echo request fields, so redact before storing diagnostics.
		upstreamMessage := fmt.Sprintf("Excel BPS returned HTTP %d", resp.StatusCode)
		upstreamDetail := ""
		if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
			safeBody := excelBPSSanitizeErrorBody(string(raw), token, account)
			maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
			if maxBytes <= 0 {
				maxBytes = 2048
			}
			upstreamDetail, _ = sanitizeErrorBodyForStorage(safeBody, maxBytes)
			if message := strings.TrimSpace(extractUpstreamErrorMessage([]byte(safeBody))); message != "" {
				upstreamMessage = truncateString(message, 2048)
			}
		}
		// A failover attempt is only an event; the handler records the final state.
		kind := "failover"
		if resp.StatusCode != http.StatusTooManyRequests {
			kind = "http_error"
			setOpsUpstreamError(c, resp.StatusCode, upstreamMessage, upstreamDetail)
		}
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
			ProxyID: opsUpstreamProxyID(account), ProxyName: opsUpstreamProxyName(account),
			UpstreamStatusCode: resp.StatusCode, UpstreamRequestID: resp.Header.Get("x-request-id"),
			UpstreamURL: basispoints.ResponsesURL, Kind: kind,
			Message: upstreamMessage, Detail: upstreamDetail, UpstreamResponseBody: upstreamDetail,
		})
		if resp.StatusCode == http.StatusTooManyRequests {
			return failoverRateLimited(resp.Header.Get("Retry-After"), resp.Header)
		}
		if resp.StatusCode == http.StatusUnauthorized {
			s.handleExcelBPSUnauthorized(ctx, account, resp.StatusCode, resp.Header, raw, token)
			return fail(resp.StatusCode, "basispoints_upstream_error", "Excel BPS authentication failed; request was not replayed")
		}
		code := gjson.GetBytes(raw, "error.code").String()
		if isExcelBPSModelPermissionError(resp.StatusCode, code) {
			if !isQualityObservation(ctx) {
				s.coolDownExcelBPSModel(account, model)
			}
			return fail(resp.StatusCode, code, "This model is not available on the account's Excel BPS endpoint")
		}
		message := "Excel BPS rejected this request; account scheduling was not changed"
		errorCode := "basispoints_upstream_error"
		if resp.StatusCode == http.StatusBadRequest && isExcelBPSInvalidEncryptedContent(raw) {
			errorCode = "invalid_encrypted_content"
			message = "Excel BPS could not verify encrypted conversation state; resend the original plaintext history or start a new conversation"
		}
		if resp.StatusCode == http.StatusForbidden {
			// Apply group routing before the independent protocol switch is disabled.
			moved := s.moveExcelBPSOn403(ctx, account)
			disabled := s.disableExcelBPSOn403(ctx, account)
			switch {
			case moved && disabled:
				message = "Excel BPS rejected this request; Excel BPS was automatically disabled and account groups were updated; request was not replayed"
			case disabled:
				message = "Excel BPS rejected this request; Excel BPS was automatically disabled for this account; request was not replayed"
			case moved:
				message = "Excel BPS rejected this request; account groups were automatically updated; request was not replayed"
			}
		}
		return fail(resp.StatusCode, errorCode, message)
	}
	// BPS and Codex share quota. Refresh at the HTTP boundary even if the client
	// disconnects or a later stream/protocol error prevents normal completion.
	s.UpdateCodexUsageSnapshotFromHeaders(ctx, account.ID, resp.Header)
	serviceTier := extractOpenAIServiceTierFromBody(upstreamBody)
	var converted io.ReadCloser
	if searchPlan != nil {
		converted = bridge.StreamWithSearch(requestCtx, resp.Body, upstreamBody, searchPlan,
			func(searchCtx context.Context, query string) (basispoints.SearchResult, error) {
				return s.executeExcelBPSSearch(searchCtx, account, searchPlan, token, accountID, proxyURL, model, query)
			}, func(nextCtx context.Context, nextBody []byte) (io.ReadCloser, error) {
				return s.continueExcelBPSSearch(nextCtx, account, nextBody, token, accountID, proxyURL)
			})
	} else {
		// Both repair callbacks run serially on the bridge goroutine. Their
		// evolving request body must not replace the caller's immutable body,
		// which is still read below when constructing result metadata.
		repairUpstreamBody := upstreamBody
		converted = bridge.StreamWithRepairs(requestCtx, resp.Body, func(repairCtx context.Context, failed map[string]any, validation error) (map[string]any, error) {
			if isControlledExperiment(ctx) {
				return nil, errors.New("controlled experiment disables BPS tool repair submissions")
			}
			markPriorityAttemptFailure(repairCtx)
			correctedBody, err := basispoints.BuildToolRepairRequest(repairUpstreamBody, failed, validation)
			if err != nil {
				return nil, err
			}
			repairReq, err := newExcelBPSRequest(repairCtx, correctedBody, token, accountID)
			if err != nil {
				return nil, err
			}
			repairResp, err := s.doPriorityObservedHTTP(repairReq, proxyURL, account)
			if err == nil {
				s.guardExcelBPSProgress(repairCtx, repairResp)
			}
			s.rateLimitService.observeQualityResponse(repairReq.Context(), account, repairResp, err)
			if err != nil {
				if monitoringProbeDeferral(err, time.Now()) != nil {
					return nil, err
				}
				if repairCtx.Err() != nil {
					return nil, repairCtx.Err()
				}
				return nil, fmt.Errorf("excel BPS correction connection failed")
			}
			defer func() { _ = repairResp.Body.Close() }()
			stop := context.AfterFunc(repairCtx, func() { _ = repairResp.Body.Close() })
			defer stop()
			if repairResp.StatusCode >= 200 && repairResp.StatusCode < 300 {
				observeBPSTestResponse(repairCtx, repairResp, model, token, "")
			}
			if repairResp.StatusCode < 200 || repairResp.StatusCode >= 300 {
				raw, _ := io.ReadAll(io.LimitReader(repairResp.Body, 512<<10))
				observeBPSTestResponse(repairCtx, repairResp, model, token, gjson.GetBytes(raw, "error.code").String())
				if repairResp.StatusCode == http.StatusTooManyRequests {
					// Output was already accepted: cool the route, never replay the request.
					s.coolDownExcelBPS(repairCtx, account, repairResp.Header.Get("Retry-After"), repairResp.Header)
				}
				s.handleExcelBPSUnauthorized(repairCtx, account, repairResp.StatusCode, repairResp.Header, raw, token)
				if isExcelBPSModelPermissionError(repairResp.StatusCode, gjson.GetBytes(raw, "error.code").String()) && !isQualityObservation(repairCtx) {
					s.coolDownExcelBPSModel(account, model)
				}
				if repairResp.StatusCode == http.StatusForbidden && !isExcelBPSModelPermissionError(http.StatusForbidden, gjson.GetBytes(raw, "error.code").String()) {
					s.moveExcelBPSOn403(repairCtx, account)
					s.disableExcelBPSOn403(repairCtx, account)
				}
				return nil, fmt.Errorf("excel BPS correction returned HTTP %d", repairResp.StatusCode)
			}
			s.UpdateCodexUsageSnapshotFromHeaders(repairCtx, account.ID, repairResp.Header)
			repairUpstreamBody = correctedBody
			return basispoints.ReadToolRepairResponse(repairResp.Body)
		}, func(repairCtx context.Context) (io.ReadCloser, error) {
			markPriorityAttemptFailure(repairCtx)
			repairBody, err := basispoints.RepairRequest(repairUpstreamBody)
			if err != nil {
				return nil, err
			}
			retry, err := newExcelBPSRequest(repairCtx, repairBody, token, accountID)
			if err != nil {
				return nil, err
			}
			if isControlledExperiment(ctx) {
				return nil, errors.New("controlled experiment disables BPS correction submissions")
			}
			repaired, err := s.doPriorityObservedHTTP(retry, proxyURL, account)
			if err == nil {
				s.guardExcelBPSProgress(repairCtx, repaired)
			}
			s.rateLimitService.observeQualityResponse(retry.Context(), account, repaired, err)
			if err != nil {
				if monitoringProbeDeferral(err, time.Now()) != nil {
					return nil, err
				}
				return nil, fmt.Errorf("excel BPS tool correction transport failed")
			}
			if repaired.StatusCode >= 200 && repaired.StatusCode < 300 {
				observeBPSTestResponse(repairCtx, repaired, model, token, "")
			}
			if repaired.StatusCode < 200 || repaired.StatusCode >= 300 {
				raw, _ := io.ReadAll(io.LimitReader(repaired.Body, 512<<10))
				observeBPSTestResponse(repairCtx, repaired, model, token, gjson.GetBytes(raw, "error.code").String())
				_ = repaired.Body.Close()
				if repaired.StatusCode == http.StatusTooManyRequests {
					s.coolDownExcelBPS(repairCtx, account, repaired.Header.Get("Retry-After"), repaired.Header)
				}
				s.handleExcelBPSUnauthorized(repairCtx, account, repaired.StatusCode, repaired.Header, raw, token)
				if isExcelBPSModelPermissionError(repaired.StatusCode, gjson.GetBytes(raw, "error.code").String()) && !isQualityObservation(repairCtx) {
					s.coolDownExcelBPSModel(account, model)
				}
				if repaired.StatusCode == http.StatusForbidden && !isExcelBPSModelPermissionError(http.StatusForbidden, gjson.GetBytes(raw, "error.code").String()) {
					s.moveExcelBPSOn403(repairCtx, account)
					s.disableExcelBPSOn403(repairCtx, account)
				}
				return nil, fmt.Errorf("excel BPS tool correction returned HTTP %d", repaired.StatusCode)
			}
			s.UpdateCodexUsageSnapshotFromHeaders(repairCtx, account.ID, repaired.Header)
			return repaired.Body, nil
		})
	}

	if len(compactOutput) > 0 {
		converted = basispoints.WithCompactedWindow(requestCtx, converted, compactOutput, compactUsageWire)
	}
	if account.ExcelBPSRequestProxyEnabled() {
		converted = ownExcelBPSRequestBody(ctx, converted, lease)
	}
	defer func() { _ = converted.Close() }()
	// The bridge sees the body after group policy mapping. Keep the original
	// client effort for usage display, and the BPS-normalized effort for billing.
	requestedEffort := coalesceRequestedReasoningEffort(RequestedReasoningEffortFromContext(ctx), &bridge.RequestedEffort)
	result := &OpenAIForwardResult{Model: originalModel, UpstreamModel: model, UpstreamEndpoint: "/basispoints/api/responses", Stream: stream, ReasoningEffort: &bridge.Effort, RequestedReasoningEffort: requestedEffort, ServiceTier: serviceTier, RequestID: resp.Header.Get("x-request-id")}
	if stream {
		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
		c.Header("X-Accel-Buffering", "no")
	}
	scanner := newOpenAISSEReadPump(converted, 16<<20)
	defer scanner.Close()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	keepalive := func() {
		if stream && ctx.Err() == nil {
			_, _ = c.Writer.WriteString(": keepalive\n\n")
			c.Writer.Flush()
		}
	}
	var completed []byte
	var upstreamFailure *basispoints.UpstreamFailure
	var bridgeFailure *basispoints.BridgeFailure
	terminal := ""
	terminalSuccessful := false
	cacheCreationAsInput := account.IsExcelBPSCacheCreationAsInputEnabled()
	for scanner.Next(ctx, 0, heartbeat.C, keepalive) {
		if local := monitoringProbeLocalError(requestCtx); local != nil {
			return result, local
		}
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") {
			payload := []byte(strings.TrimPrefix(line, "data: "))
			kind := gjson.GetBytes(payload, "type").String()
			s.parseSSEUsageBytes(payload, &result.Usage)
			if len(compactOutput) > 0 && (kind == "response.completed" || kind == "response.failed" || kind == "response.cancelled" || kind == "response.incomplete") {
				subtractImagePolicyUsage(&result.Usage, compactUsage)
			}
			if cacheCreationAsInput {
				payload, err = excelBPSDownstreamUsage(payload)
				if err != nil {
					return fail(http.StatusBadGateway, "basispoints_usage_invalid", "Excel BPS usage could not be normalized")
				}
				line = "data: " + string(payload)
			}
			// Streaming items can reach the client before the terminal response.
			// Record the immutable route before exposing each such item; for JSON,
			// only the successful terminal response is actually returned.
			inspectOrigin := kind == "response.completed" || stream && (kind == "response.output_item.added" ||
				kind == "response.output_item.done" || kind == "response.created" || kind == "response.in_progress" ||
				kind == "response.incomplete" || kind == "response.failed" || kind == "response.cancelled")
			if inspectOrigin {
				values, originErr := basispoints.EncryptedResponseReferences(payload)
				if originErr == nil {
					_, originErr = originGuard.encrypted(ctx, values, true)
				}
				if originErr != nil {
					result.Duration = time.Since(start)
					if stream {
						MarkResponseCommitted(c)
						MarkOpsStreamError(c, "basispoints_origin_unavailable", "Encrypted response origin is unavailable", http.StatusServiceUnavailable)
						_, _ = c.Writer.WriteString("event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"type\":\"server_error\",\"code\":\"basispoints_origin_unavailable\",\"message\":\"Encrypted response origin is unavailable\"}}}\n\n")
						c.Writer.Flush()
						return result, originErr
					}
					_, failure := fail(http.StatusServiceUnavailable, "basispoints_origin_unavailable", "Encrypted response origin is unavailable")
					return result, failure
				}
			}
			if result.FirstTokenMs == nil && (kind == "response.output_text.delta" || kind == "response.output_item.added") {
				ms := int(time.Since(start).Milliseconds())
				result.FirstTokenMs = &ms
			}
			switch kind {
			case "response.completed", "response.failed", "response.cancelled", "response.incomplete", "error":
				bridgeFailure = basispoints.ParseBridgeFailure(payload)
				if kind != "response.completed" && bridgeFailure == nil {
					s.rateLimitService.observeQualityStatus(ctx, account, openAIStreamFailedEventSemanticStatus(payload, extractOpenAISSEErrorMessage(payload)))
				}
				if kind == "response.completed" && lease != nil {
					lease.ReportSuccess()
				}
				terminal = kind
				terminalSuccessful = IsSuccessfulStreamTerminal(payload)
				completed = []byte(gjson.GetBytes(payload, "response").Raw)
				result.ResponseID = gjson.GetBytes(payload, "response.id").String()
				result.UpstreamResponseModel = gjson.GetBytes(payload, "response.model").String()
				result.UpstreamResponseServiceTier = normalizeObservedOpenAIServiceTier(gjson.GetBytes(payload, "response.service_tier").String())
				upstreamFailure = basispoints.ParseNormalizedUpstreamFailure(payload)
				if bridgeFailure != nil {
					markPriorityAttemptFailure(ctx)
					setOpsUpstreamError(c, resp.StatusCode, "", "")
					appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
						Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
						ProxyID: opsUpstreamProxyID(account), ProxyName: opsUpstreamProxyName(account),
						UpstreamStatusCode: resp.StatusCode, UpstreamRequestID: resp.Header.Get("x-request-id"),
						UpstreamURL: basispoints.ResponsesURL, Kind: "bridge_error", Stage: bridgeFailure.FailureStage,
						Reason: bridgeFailure.RepairSkippedReason, Message: bridgeFailure.Message,
					})
					MarkOpsStreamErrorValue(c, OpsStreamError{
						ErrType: "server_error", Code: "basispoints_protocol_error", Message: bridgeFailure.Message,
						IntendedStatus: http.StatusBadGateway, CountTowardsSLA: true, NonStream: !stream,
						BridgeFailure: bridgeFailure,
					})
				}
				if upstreamFailure != nil {
					// Preserve the actual HTTP status separately from the event's
					// semantic status. An accepted generation is never replayed.
					safeDetail := ""
					if upstreamFailure.Search != nil {
						raw, _ := json.Marshal(upstreamFailure.Details())
						safeDetail = string(raw)
					}
					setOpsUpstreamError(c, resp.StatusCode, upstreamFailure.Message, safeDetail)
					MarkOpsStreamErrorValue(c, OpsStreamError{
						ErrType: upstreamFailure.Type, Code: upstreamFailure.Code, Message: upstreamFailure.Message,
						IntendedStatus: upstreamFailure.Status, CountTowardsSLA: true, NonStream: !stream,
					})
					if upstreamFailure.Status == http.StatusTooManyRequests && !isQualityObservation(ctx) {
						s.coolDownExcelBPS(ctx, account, resp.Header.Get("Retry-After"), resp.Header)
					}
				}
			}
		}
		if stream {
			if _, err = c.Writer.WriteString(line + "\n"); err != nil {
				result.ClientDisconnect = true
				if isExcelBPSClientCancellation(c, c.Request.Context().Err()) {
					MarkOpsClientCancellation(c, stream)
				}
				result.Duration = time.Since(start)
				return result, err
			}
			if line == "" {
				c.Writer.Flush()
			}
		}
	}
	result.Duration = time.Since(start)
	result.UpstreamTerminalEvent = terminal
	if local := monitoringProbeLocalError(requestCtx); local != nil {
		return result, local
	}
	if err = scanner.Err(); err != nil || terminal == "" {
		if ctx.Err() != nil {
			if isExcelBPSClientCancellation(c, ctx.Err()) {
				MarkOpsClientCancellation(c, stream)
			}
			result.ClientDisconnect = true
			return result, ctx.Err()
		}
		// Do not replay an incomplete response. Mark the exit for the next
		// request only; a client cancellation never penalizes the node.
		if lease != nil {
			lease.ReportStreamFailure()
		}
		recordExcelBPSTransportFailure(ctx, c, account, sessionScope, proxyURL, err, "stream", c.GetInt("excel_bps_upstream_attempt"), false)
		MarkOpsStreamError(c, "basispoints_stream_incomplete", "Excel BPS stream ended before completion", http.StatusBadGateway)
		// A body read failure was already observed by the HTTP wrapper. A clean
		// EOF or a nonterminal bridge failure needs its own availability observation,
		// but neither case is an observed upstream HTTP 5xx.
		readFaults.observeIncomplete(ctx, s.rateLimitService, account)
		MarkResponseCommitted(c)
		if stream {
			_, _ = c.Writer.WriteString("event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"type\":\"server_error\",\"code\":\"basispoints_stream_incomplete\",\"message\":\"Upstream stream ended before completion\"}}}\n\n")
			c.Writer.Flush()
		} else {
			c.JSON(502, gin.H{"error": gin.H{"type": "server_error", "code": "basispoints_stream_incomplete", "message": "Excel BPS stream ended before completion"}})
		}
		return result, fmt.Errorf("excel BPS stream incomplete")
	}
	if terminal != "response.completed" {
		MarkResponseCommitted(c)
	}
	if !stream {
		if upstreamFailure != nil {
			if StopOpenAICompactSSEKeepaliveCommitted(c) {
				writeOpenAICompactSSEFailureMessage(c, upstreamFailure.Status, upstreamFailure.Code, upstreamFailure.Message)
			} else {
				c.JSON(upstreamFailure.Status, gin.H{"error": upstreamFailure.Details()})
			}
		} else if terminal != "response.completed" {
			message := "Excel BPS did not complete the response"
			detail := map[string]any{"code": "basispoints_protocol_error", "message": message}
			if bridgeFailure != nil {
				detail = bridgeFailure.Details()
				message = bridgeFailure.Message
			}
			if StopOpenAICompactSSEKeepaliveCommitted(c) {
				writeOpenAICompactSSEFailureMessage(c, http.StatusBadGateway, "basispoints_protocol_error", message)
			} else {
				c.JSON(http.StatusBadGateway, gin.H{"error": detail})
			}
		} else {
			c.Data(200, "application/json", completed)
		}
	}
	if terminal != "response.completed" {
		return result, fmt.Errorf("excel BPS terminal: %s", terminal)
	}
	imagePolicy.finish(ctx, imagePolicy.compact || len(compactOutput) > 0 || (imagePolicy.history != nil && imagePolicy.history.Count < imageSettings.Limits.MaxImages-imageSettings.WarningRemaining))
	s.bindResponseAccount(ctx, c, account, result.ResponseID, openAIResponseCreationScope(c))
	if stream && terminalSuccessful && !result.ClientDisconnect {
		MarkOpsStreamCompleted(c, account.ID)
	}
	return result, nil
}

var excelBPSBearerPattern = regexp.MustCompile(`(?i)\bBearer\s+[^\s"',;<>]+`)
var excelBPSURLCredentialsPattern = regexp.MustCompile(`(https?://)[^/\s@]+@`)
var excelBPSAttachmentIDPattern = regexp.MustCompile(`\bfile-[A-Za-z0-9_-]+`)
var excelBPSImageCapabilityPattern = regexp.MustCompile(`/api/bps-images/[A-Za-z0-9_-]+`)

func excelBPSSanitizeErrorBody(raw, token string, account *Account) string {
	if !json.Valid([]byte(raw)) {
		return ""
	}
	secrets := append([]string{token}, excelBPSAccountSecrets(account)...)
	fields := make(map[string]string)
	for _, key := range []string{"message", "code", "type", "param"} {
		value := gjson.Get(raw, "error."+key)
		if value.Type != gjson.String {
			continue
		}
		clean := value.String()
		for _, secret := range secrets {
			if secret != "" {
				clean = strings.ReplaceAll(clean, secret, "[redacted]")
			}
		}
		clean = excelBPSBearerPattern.ReplaceAllString(clean, "Bearer [redacted]")
		clean = excelBPSURLCredentialsPattern.ReplaceAllString(clean, "${1}[redacted]@")
		clean = excelBPSImageCapabilityPattern.ReplaceAllString(clean, "/api/bps-images/[redacted]")
		clean = excelBPSAttachmentIDPattern.ReplaceAllString(clean, "file-[redacted]")
		clean = sanitizeUpstreamErrorMessage(clean)
		fields[key] = truncateString(logredact.RedactText(clean, "authorization", "api_key", "apikey", "token", "secret", "key", "cookie", "ticket", "recovery_ticket"), 2048)
	}
	encoded, _ := json.Marshal(map[string]any{"error": fields})
	return string(encoded)
}

func excelBPSAccountSecrets(account *Account) []string {
	var secrets []string
	for _, key := range []string{"access_token", "refresh_token", "id_token", "api_key", "session_key", "cookie"} {
		if value := account.GetCredential(key); value != "" {
			secrets = append(secrets, value)
		}
	}
	if account.Proxy != nil && account.Proxy.Password != "" {
		secrets = append(secrets, account.Proxy.Password)
	}
	return secrets
}

// Explicit conversation identity remains sticky. Anonymous requests get a
// request-local identity reused across internal retries, never across callers.
func resolveExcelBPSIdentity(c *gin.Context, body []byte, apiKeyID int64, managed bool) (string, bool) {
	if identity, _ := resolveOpenAIWSExecutionScope(c, body, apiKeyID); identity != "" {
		return identity, false
	}
	if !managed {
		return "", false
	}
	const key = "excel_bps_transient_identity"
	if identity := c.GetString(key); identity != "" {
		return identity, true
	}
	identity := uuid.NewString()
	c.Set(key, identity)
	return identity, true
}
