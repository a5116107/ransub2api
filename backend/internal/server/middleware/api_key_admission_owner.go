package middleware

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// Funded text routes share the established wallet and usage-journal paths.
func authorizeScopedUsageRoute(c *gin.Context, key *service.APIKey, cfg *config.Config, google bool) bool {
	fundingErr := key.ScopedFundingError()
	if fundingErr == nil {
		return true
	}
	// An application directory reads only the authorized sale group. It
	// grants neither a funded invocation nor access to a team wallet.
	if !google && appModelListing(c) && key.HasAdmittedGatewaySale() && key.TeamID == nil {
		value, _ := c.Get(AppPrincipalKey)
		app, _ := value.(*service.AppPrincipal)
		if app.Has("models:read") && app.Key != nil && app.Key.ID == key.ID && app.Key.UserID == key.UserID &&
			key.GroupID != nil && *key.GroupID == app.App.GroupID && key.Group != nil && key.Group.ID == app.App.GroupID {
			return true
		}
	}
	allowed := false
	if c.Request.Method == http.MethodPost && cfg != nil && cfg.RunMode != config.RunModeSimple &&
		key.Group != nil && key.GroupID != nil && *key.GroupID > 0 && *key.GroupID == key.Group.ID &&
		!key.Group.IsSubscriptionType() && (key.TeamID == nil || (*key.TeamID > 0 && !key.HasAdmittedGatewaySale() && len(key.ConfiguredGroupIDs()) == 1)) {
		switch c.FullPath() {
		case "/v1/messages", "/v1/responses", "/responses", "/v1/chat/completions", "/chat/completions":
			allowed = !google && (key.Group.Platform == service.PlatformOpenAI || key.Group.Platform == service.PlatformAnthropic)
		case "/v1beta/models/*modelAction":
			action := c.Param("modelAction")
			allowed = google && key.Group.Platform == service.PlatformGemini &&
				(strings.HasSuffix(action, ":generateContent") || strings.HasSuffix(action, ":streamGenerateContent"))
		}
	}
	if allowed {
		setPinnedAPIKeyGroup(c, *key.GroupID)
		return true
	}
	return rejectGatewaySale(c, fundingErr, google)
}

// Only the registered cache mutation handlers can recover a held PATCH or
// claim a new, independently funded one. Never infer this from the raw URL.
func isGeminiCacheMutation(c *gin.Context, google bool) bool {
	return google && c.FullPath() == "/v1beta/cachedContents/:cacheID" &&
		(c.Request.Method == http.MethodPatch || c.Request.Method == http.MethodDelete)
}

func captureGatewaySale(c *gin.Context, keyService *service.APIKeyService, key *service.APIKey, google bool) bool {
	ctx, err := keyService.WithGatewaySaleAuthority(c.Request.Context(), key, c.Request.Host, isGeminiCacheMutation(c, google))
	if err != nil {
		return rejectGatewaySale(c, err, google)
	}
	c.Request = c.Request.WithContext(ctx)
	return true
}

func rejectGatewaySale(c *gin.Context, err error, google bool) bool {
	if google {
		abortWithGoogleError(c, infraerrors.Code(err), infraerrors.Message(err))
	} else {
		AbortWithError(c, infraerrors.Code(err), infraerrors.Reason(err), infraerrors.Message(err))
	}
	return false
}

func completeGatewaySale(c *gin.Context, key *service.APIKey, cfg *config.Config, google bool) (*service.APIKey, bool) {
	bound, err := service.BindGatewaySale(c.Request.Context(), key)
	if err != nil {
		return nil, rejectGatewaySale(c, err, google)
	}
	if !authorizeScopedUsageRoute(c, bound, cfg, google) {
		return nil, false
	}
	c.Request = c.Request.WithContext(service.WithAdmittedGatewaySale(c.Request.Context(), bound))
	return bound, true
}

func nextWithAPIKeyAdmissionOwner(c *gin.Context, apiKeyService *service.APIKeyService, credential string, trustedClientIP string, key *service.APIKey, googleStyle bool) {
	var lookup func(context.Context, string) (*service.APIKey, error)
	if apiKeyService != nil {
		lookup = apiKeyService.GetByKey
		if isResponsesWebSocketRoute(c) {
			lookup = apiKeyService.GetByKeyUncached
		}
	}
	_, app := c.Get(AppPrincipalKey)
	if app && key.ConcurrencyLimit > 0 {
		host, origin := c.Request.Host, c.GetHeader("Origin")
		listing := appModelListing(c)
		lookup = func(ctx context.Context, token string) (*service.APIKey, error) {
			site, err := apiKeyService.AppOAuth.WithRequestSite(ctx, host)
			if err != nil {
				return nil, err
			}
			p, err := apiKeyService.AppOAuth.AuthenticateGateway(site, token, origin)
			if err != nil || listing && !p.Has("models:read") || !listing && !p.Has("inference:invoke") {
				return nil, service.ErrAPIKeyNotFound
			}
			return p.Key, nil
		}
	}
	if lookup != nil && (key.ConcurrencyLimit > 0 || isResponsesWebSocketRoute(c)) {
		baseLookup, host, initial := lookup, c.Request.Host, key
		cacheMutation := isGeminiCacheMutation(c, googleStyle)
		pinGroup := len(key.ConfiguredGroupIDs()) > 1 && key.GroupID != nil
		lookup = func(ctx context.Context, credential string) (*service.APIKey, error) {
			latest, err := baseLookup(ctx, credential)
			if err != nil {
				return nil, err
			}
			ctx, err = apiKeyService.WithGatewaySaleAuthority(ctx, latest, host, cacheMutation)
			if err != nil {
				return nil, err
			}
			if pinGroup {
				latest, err = apiKeyService.PinAPIKeyGroup(ctx, latest, *initial.GroupID)
				if err != nil {
					return nil, err
				}
			}
			latest, err = service.BindGatewaySale(ctx, latest)
			if err != nil {
				return nil, err
			}
			if !initial.SameGatewaySaleOwner(latest) {
				return nil, service.ErrGatewaySaleUnavailable
			}
			return latest, nil
		}
		if app && appModelListing(c) {
			// Refresh the managed key through the original application credential
			// and sale owner after acquiring a directory slot.
			c.Set(modelListingRefreshKey, modelListingRefresh(func(ctx context.Context) ([]*service.APIKey, error) {
				latest, err := lookup(ctx, credential)
				if err != nil {
					return nil, err
				}
				if !validModelListingRefresh(key, latest) || latest.Group == nil || key.Group == nil || latest.Group.ID != key.Group.ID {
					return nil, service.ErrAPIKeyNotFound
				}
				return []*service.APIKey{latest}, nil
			}))
		}
	}
	nextWithAPIKeyAdmissionLookup(c, lookup, credential, trustedClientIP, key, googleStyle)
}

// A regional lookup uses the authenticated local stream directly. Sharing the
// owner/revalidation lifecycle preserves revocation and key-slot cancellation
// without introducing the primary-backed API Key middleware.
func nextWithAPIKeyAdmissionLookup(c *gin.Context, lookup func(context.Context, string) (*service.APIKey, error), credential string, trustedClientIP string, key *service.APIKey, googleStyle bool) {
	c.Request = c.Request.WithContext(service.WithAPIKeyGroupConstraint(c.Request.Context(), key))
	var writer *apiKeyAdmissionWriter
	// A WS connection outlives one capacity decision: install the revalidator
	// (and its lightweight control owner) even when the handshake key is
	// unlimited, so every turn still runs one bounded fresh authorization check.
	// HTTP non-queue requests keep their existing shape.
	installRevalidator := key.ConcurrencyLimit > 0 || isResponsesWebSocketRoute(c)
	if installRevalidator {
		revalidate := newAPIKeyAuthRevalidator(lookup, credential, trustedClientIP, key)
		base := service.WithAPIKeyQueueAuthRevalidator(
			c.Request.Context(),
			revalidate,
		)
		base = service.WithAPIKeyQueueImagePermission(base, service.NewAPIKeyQueueImagePermission())
		ctx, cancel := service.WithAPIKeyAdmissionOwner(base)
		defer cancel()
		c.Request = c.Request.WithContext(ctx)
		if key.ConcurrencyLimit > 0 {
			writer = &apiKeyAdmissionWriter{ResponseWriter: c.Writer, ctx: ctx, googleStyle: googleStyle, head: c.Request.Method == http.MethodHead}
			c.Writer = writer
		}
	}
	c.Next()
	// Gin finalizes its internal writer after middleware returns. Handle a blank
	// return here, while lease loss is distinguishable from normal owner cleanup.
	if writer != nil {
		writer.rejectIfLost()
	}
}

// Share all identity, permission and expiry gates between cached HTTP queue
// revalidation and authoritative WS turn revalidation.
func newAPIKeyAuthRevalidator(lookup func(context.Context, string) (*service.APIKey, error), credential string, trustedClientIP string, initial *service.APIKey) service.APIKeyQueueAuthRevalidator {
	identity := captureAPIKeyQueueIdentity(initial)
	return func(ctx context.Context) (int, error) {
		if lookup == nil || credential == "" || initial == nil {
			return 0, service.NewAPIKeyQueueAuthRejected(infraerrors.ServiceUnavailable("API_KEY_AUTH_UNAVAILABLE", "API key authentication is temporarily unavailable"))
		}
		latest, err := lookup(ctx, credential)
		if err != nil {
			if errors.Is(err, service.ErrAPIKeyNotFound) {
				return 0, service.NewAPIKeyQueueAuthRejected(infraerrors.Unauthorized("INVALID_API_KEY", "Invalid API key"))
			}
			return 0, service.NewAPIKeyQueueAuthRejected(infraerrors.ServiceUnavailable("API_KEY_AUTH_UNAVAILABLE", "API key authentication is temporarily unavailable"))
		}
		if latest == nil || latest.ID != identity.keyID {
			return 0, service.NewAPIKeyQueueAuthRejected(infraerrors.Unauthorized("INVALID_API_KEY", "Invalid API key"))
		}
		if (latest.TeamID == nil && identity.teamID != 0) || (latest.TeamID != nil && (*latest.TeamID <= 0 || *latest.TeamID != identity.teamID)) {
			return 0, service.NewAPIKeyQueueAuthRejected(service.ErrTeamFundingUnavailable)
		}
		// disabled / deleted / unknown status are unconditional rejections; an
		// prepaid lookup can consume no further quota. Expiry still applies.
		if !latest.IsActive() &&
			latest.Status != service.StatusAPIKeyExpired &&
			latest.Status != service.StatusAPIKeyQuotaExhausted {
			return 0, service.NewAPIKeyQueueAuthRejected(infraerrors.Unauthorized("API_KEY_DISABLED", "API key is disabled"))
		}
		if latest.Status == service.StatusAPIKeyExpired || latest.IsExpired() {
			return 0, service.NewAPIKeyQueueAuthRejected(service.ErrAPIKeyExpired)
		}
		paid, _ := ctx.Value(prepaidVideoRead{}).(*service.VideoPrecharge)
		if (latest.Status == service.StatusAPIKeyQuotaExhausted || latest.IsQuotaExhausted()) && (paid == nil || paid.Task.APIKeyID != latest.ID || paid.Task.UserID != latest.UserID) {
			return 0, service.NewAPIKeyQueueAuthRejected(service.ErrAPIKeyQuotaExhausted)
		}
		if latest.User == nil || !latest.User.IsActive() {
			return 0, service.NewAPIKeyQueueAuthRejected(infraerrors.Unauthorized("USER_INACTIVE", "User account is not active"))
		}
		if code, message, ok := validateAPIKeyGroupAvailable(latest); !ok {
			return 0, service.NewAPIKeyQueueAuthRejected(infraerrors.Forbidden(code, message))
		}
		if !validateAPIKeyGroupAllowed(latest) {
			return 0, service.NewAPIKeyQueueAuthRejected(infraerrors.Forbidden("GROUP_NOT_ALLOWED", "API Key 所属专属分组不再允许当前用户使用"))
		}
		// IP ACL: re-run the existing rule check with the trusted IP captured at
		// authentication time. Raw request headers must not be re-parsed here.
		if len(latest.IPWhitelist) > 0 || len(latest.IPBlacklist) > 0 {
			allowed, _ := ip.CheckIPRestrictionWithCompiledRules(trustedClientIP, latest.CompiledIPWhitelist, latest.CompiledIPBlacklist)
			if !allowed {
				return 0, service.NewAPIKeyQueueAuthRejected(infraerrors.Forbidden("ACCESS_DENIED", "Access denied"))
			}
		}
		// A changed key binding, platform or charging mode must not keep the old
		// route and the new authorization mixed; report a retryable configuration
		// change instead of forwarding under stale premises. The reason code is
		// kept for existing callers.
		if identity.contextTokenLimit != latest.ContextTokenLimit || identity.allowLongContext != latest.AllowLongContext {
			return 0, service.NewAPIKeyQueueAuthRejected(infraerrors.ServiceUnavailable(service.APIKeyContextPolicyChangedReason, service.APIKeyContextPolicyRetryMessage))
		}
		if apiKeyQueueCoreIdentityChanged(identity, latest) {
			return 0, service.NewAPIKeyQueueAuthRejected(infraerrors.ServiceUnavailable("API_KEY_GROUP_CHANGED", "API key configuration changed; please retry"))
		}
		// Publish the freshest image permission for forwarding gates; a
		// revalidation may have relaxed or revoked it since handshake.
		if permission := service.APIKeyQueueImagePermissionFromContext(ctx); permission != nil {
			permission.Set(service.GroupAllowsImageGeneration(latest.Group))
		}
		permissions := service.APIKeyQueueRequestPermissionsFromContext(ctx)
		if blocked := apiKeyQueueBlockedModel(latest, permissions); blocked != "" {
			return 0, service.NewAPIKeyQueueAuthRejected(infraerrors.NotFound("MODEL_NOT_ALLOWED", fmt.Sprintf("Model %q is not available for this group", blocked)))
		}
		if denied := service.FirstUserGroupDeniedModel(latest.DeniedModelsInGroup(), permissions.Models); denied != "" {
			return 0, service.NewAPIKeyQueueAuthRejected(infraerrors.NotFound("MODEL_NOT_ALLOWED", fmt.Sprintf("Model %q is not available for your account in this group", denied)))
		}
		if capabilityErr := apiKeyQueueRevokedCapability(latest, permissions); capabilityErr != nil {
			return 0, service.NewAPIKeyQueueAuthRejected(capabilityErr)
		}
		return latest.ConcurrencyLimit, nil
	}
}

// apiKeyQueueInitialIdentity is the stable authorization identity captured by
// value when the revalidator is installed. It deliberately excludes everything
// that may legitimately change without affecting this request's permissions.
type apiKeyQueueInitialIdentity struct {
	keyID              int64
	userID             int64
	teamID             int64
	groupID            *int64
	platform           string
	subscriptionType   string
	codexCLIOnly       bool
	blockSubagents     bool
	maxReasoningEffort string
	reasoningOverLimit string
	reasoningMappings  []service.ReasoningEffortMapping
	modelMapping       map[string]string
	forcedReasoning    string
	contextTokenLimit  int
	allowLongContext   bool
	primaryOnlyGroupID int64
	allowedAccountIDs  []int64
}

func captureAPIKeyQueueIdentity(initial *service.APIKey) apiKeyQueueInitialIdentity {
	identity := apiKeyQueueInitialIdentity{}
	if initial == nil {
		return identity
	}
	identity.keyID = initial.ID
	if initial.TeamID != nil {
		identity.teamID = *initial.TeamID
	}
	identity.primaryOnlyGroupID = initial.PrimaryOnlyGroupID()
	identity.allowedAccountIDs = slices.Clone(initial.AllowedAccountIDs)
	identity.userID = initial.UserID
	identity.modelMapping = maps.Clone(initial.ModelMapping)
	identity.forcedReasoning = initial.ReasoningEffort
	identity.allowLongContext = initial.AllowLongContext
	identity.contextTokenLimit = initial.ContextTokenLimit
	if initial.GroupID != nil {
		groupID := *initial.GroupID
		identity.groupID = &groupID
	}
	if initial.Group != nil {
		identity.platform = initial.Group.Platform
		identity.subscriptionType = initial.Group.SubscriptionType
		identity.codexCLIOnly = initial.Group.CodexCLIOnly
		identity.blockSubagents = initial.Group.BlockSubagents
		identity.maxReasoningEffort = initial.Group.MaxReasoningEffort
		identity.reasoningOverLimit = initial.Group.MaxReasoningEffortOverLimit
		identity.reasoningMappings = append([]service.ReasoningEffortMapping(nil), initial.Group.ReasoningEffortMappings...)
	}
	return identity
}

// apiKeyQueueCoreIdentityChanged reports binding, platform, charging or employee
// usage policy changes that require fresh admission. Names, pricing, routing,
// other permissions and nil/empty collection shapes remain outside this
// identity. A WS session opened before enforcement must re-enter admission.
func apiKeyQueueCoreIdentityChanged(initial apiKeyQueueInitialIdentity, latest *service.APIKey) bool {
	if latest == nil {
		return true
	}
	if initial.primaryOnlyGroupID != latest.PrimaryOnlyGroupID() || len(initial.allowedAccountIDs) != len(latest.AllowedAccountIDs) {
		return true
	}
	// Account selection is unordered. Keep the common unchanged path allocation-free
	// and never sort a shared auth snapshot in place.
	if !slices.Equal(initial.allowedAccountIDs, latest.AllowedAccountIDs) &&
		!slices.Equal(slices.Sorted(slices.Values(initial.allowedAccountIDs)), slices.Sorted(slices.Values(latest.AllowedAccountIDs))) {
		return true
	}
	// A queued request or persistent socket has already resolved its route
	// and request policy. Re-enter authentication after an administrator changes
	// any setting rather than forwarding an old policy under a fresh key.
	if initial.contextTokenLimit != latest.ContextTokenLimit || initial.forcedReasoning != latest.ReasoningEffort || initial.allowLongContext != latest.AllowLongContext || !maps.Equal(initial.modelMapping, latest.ModelMapping) {
		return true
	}
	if initial.userID != 0 && latest.UserID != initial.userID {
		return true
	}
	if (initial.groupID == nil) != (latest.GroupID == nil) {
		return true
	}
	if initial.groupID != nil && *initial.groupID != *latest.GroupID {
		return true
	}
	platform, subscriptionType := "", ""
	codexCLIOnly := false
	blockSubagents := false
	if latest.Group != nil {
		platform = latest.Group.Platform
		subscriptionType = latest.Group.SubscriptionType
		codexCLIOnly = latest.Group.CodexCLIOnly
		blockSubagents = latest.Group.BlockSubagents
		if initial.maxReasoningEffort != latest.Group.MaxReasoningEffort || initial.reasoningOverLimit != latest.Group.MaxReasoningEffortOverLimit || !slices.Equal(initial.reasoningMappings, latest.Group.ReasoningEffortMappings) {
			return true
		}
	}
	// A queued request or persistent WS connection must re-enter the public
	// client gate after this policy changes, including off -> on transitions.
	return initial.platform != platform || initial.subscriptionType != subscriptionType || initial.codexCLIOnly != codexCLIOnly || initial.blockSubagents != blockSubagents
}

// apiKeyQueueBlockedModel re-checks only the client-written model candidates
// this request may bind, and only when the latest group has the allowlist on.
func apiKeyQueueBlockedModel(latest *service.APIKey, permissions service.APIKeyQueueRequestPermissions) string {
	if latest == nil || latest.Group == nil || !latest.Group.ModelAllowlistEnabled() {
		return ""
	}
	for _, candidate := range permissions.Models {
		if !latest.Group.ModelAllowlist.Allows(candidate) {
			return candidate
		}
	}
	return ""
}

// apiKeyQueueRevokedCapability denies only capabilities the current request
// actually uses. An unrelated permission flip is ignored.
func apiKeyQueueRevokedCapability(latest *service.APIKey, permissions service.APIKeyQueueRequestPermissions) error {
	if latest == nil || latest.Group == nil || permissions.Capabilities == 0 {
		return nil
	}
	group := latest.Group
	if permissions.Capabilities&service.APIKeyQueueCapabilityForbiddenWhenClaudeCodeOnly != 0 && group.ClaudeCodeOnly {
		return infraerrors.Forbidden("CLAUDE_CODE_ONLY", "This group is restricted to Claude Code clients (/v1/messages only)")
	}
	if permissions.Capabilities&service.APIKeyQueueCapabilityMessagesDispatch != 0 && !group.AllowMessagesDispatch {
		return infraerrors.Forbidden("MESSAGES_DISPATCH_NOT_ALLOWED", "This group does not allow /v1/messages dispatch")
	}
	if permissions.Capabilities&service.APIKeyQueueCapabilityLive != 0 && !group.AllowLive {
		return infraerrors.Forbidden("LIVE_NOT_ALLOWED", "Live is not enabled for this group")
	}
	if permissions.Capabilities&service.APIKeyQueueCapabilityImageGeneration != 0 && !service.GroupAllowsImageGeneration(group) {
		return infraerrors.Forbidden("IMAGE_GENERATION_NOT_ALLOWED", service.ImageGenerationPermissionMessage())
	}
	return nil
}

type apiKeyAdmissionWriter struct {
	gin.ResponseWriter
	ctx         context.Context
	googleStyle bool
	head        bool
	rejected    bool
	writeErr    error
}

// Once headers are committed, preserve streaming behavior. Before that point,
// replace the representation entirely; upstream bytes must never follow the 503.
func (w *apiKeyAdmissionWriter) rejectIfLost() bool {
	if w.rejected {
		return true
	}
	if w.Written() || !service.APIKeySlotLeaseLost(w.ctx) {
		return false
	}
	w.rejected = true
	body := `{"type":"error","error":{"type":"api_error","message":"API key concurrency lease lost; please retry later"}}`
	if w.googleStyle {
		body = `{"error":{"code":503,"status":"UNAVAILABLE","message":"API key concurrency lease lost; please retry later"}}`
	}
	headers := w.Header()
	for _, name := range []string{"Content-Encoding", "Content-Range", "Content-Disposition", "ETag", "Last-Modified", "Trailer", "Transfer-Encoding"} {
		headers.Del(name)
	}
	headers.Set("Content-Type", "application/json; charset=utf-8")
	headers.Set("Content-Length", strconv.Itoa(len(body)))
	headers.Set("Cache-Control", "no-store")
	w.ResponseWriter.WriteHeader(http.StatusServiceUnavailable)
	if w.head {
		w.ResponseWriter.WriteHeaderNow()
	} else {
		_, w.writeErr = w.ResponseWriter.WriteString(body)
	}
	return true
}

func (w *apiKeyAdmissionWriter) WriteHeader(status int) {
	if !w.rejectIfLost() {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *apiKeyAdmissionWriter) WriteHeaderNow() {
	if !w.rejectIfLost() {
		w.ResponseWriter.WriteHeaderNow()
	}
}

func (w *apiKeyAdmissionWriter) Write(data []byte) (int, error) {
	if w.rejectIfLost() {
		if w.writeErr != nil {
			return 0, w.writeErr
		}
		return len(data), nil // Consume discarded upstream bytes without mixing bodies.
	}
	return w.ResponseWriter.Write(data)
}

func (w *apiKeyAdmissionWriter) WriteString(data string) (int, error) {
	if w.rejectIfLost() {
		if w.writeErr != nil {
			return 0, w.writeErr
		}
		return len(data), nil
	}
	return w.ResponseWriter.WriteString(data)
}

func (w *apiKeyAdmissionWriter) Flush() { _ = w.FlushError() }
func (w *apiKeyAdmissionWriter) FlushError() error {
	w.rejectIfLost()
	if w.writeErr != nil {
		return w.writeErr
	}
	return service.FlushGatewayResponse(w.ResponseWriter)
}
