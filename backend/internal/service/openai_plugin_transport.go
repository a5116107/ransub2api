package service

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
)

func (s *OpenAIGatewayService) SetPluginManager(manager *PluginManager) {
	s.pluginManager = manager
}

// upstreamBillingRequestTargetConfirmed keeps an account-level declaration
// within the API base actually used by the billing probe. A different protocol
// base is not evidence of the same price, even on the same host.
func upstreamBillingRequestTargetConfirmed(account *Account, request *http.Request) bool {
	if account == nil || request == nil || request.URL == nil || request.Method != http.MethodPost {
		return false
	}
	actual := request.URL
	if actual.User != nil || actual.Opaque != "" || actual.Fragment != "" || actual.ForceQuery ||
		(request.Host != "" && !strings.EqualFold(request.Host, actual.Host)) {
		return false
	}
	base := upstreamBillingProbeBaseURL(account)
	if base == "" && account.Platform == PlatformOpenAI {
		base = "https://api.openai.com"
	} else if base == "" && account.Platform == PlatformAnthropic {
		base = "https://api.anthropic.com"
	} else if base == "" && account.IsGemini() {
		base = geminicli.AIStudioBaseURL
	}
	// Derive the namespace from the exact probe builder, rather than guessing
	// that protocol-specific builders preserve the same tenant/version root.
	probe, err := url.Parse(buildOpenAIEndpointURL(base, "/v1/sub2api/billing"))
	if err != nil || (probe.Scheme != "http" && probe.Scheme != "https") || probe.Host == "" || probe.User != nil ||
		!strings.EqualFold(actual.Scheme, probe.Scheme) || !strings.EqualFold(actual.Host, probe.Host) {
		return false
	}
	root := strings.TrimSuffix(probe.EscapedPath(), "/sub2api/billing")
	if account.IsGemini() {
		// The existing Google builder appends v1beta independently of the
		// billing probe's v1 suffix. Match that exact tenant/base and action.
		_, modelAction, ok := strings.Cut(actual.Path, "/models/")
		model, action, valid := strings.Cut(modelAction, ":")
		if !ok || !valid || actual.RawPath != "" || probe.RawQuery != "" || action != "generateContent" && action != "streamGenerateContent" {
			return false
		}
		address, err := buildGeminiAIStudioModelActionURL(base, model, action, action == "streamGenerateContent")
		expected, parseErr := url.Parse(address)
		return err == nil && parseErr == nil && expected.EscapedPath() == actual.EscapedPath() && expected.RawQuery == actual.RawQuery
	}
	if actual.RawQuery != probe.RawQuery {
		// The native Messages builder pins this exact query. Its protocol
		// headers/query digest is still matched by the explicit v5 declaration.
		if !account.IsAnthropic() || actual.EscapedPath() != root+"/messages" || probe.RawQuery != "" || actual.RawQuery != "beta=true" {
			return false
		}
	}
	switch actual.EscapedPath() {
	case root + "/chat/completions", root + "/responses", root + "/responses/compact", root + "/messages":
		return true
	default:
		return false
	}
}

// Only non-secret routing selectors are retained with an established socket.
type openAIWSBillingHandshake struct {
	target            string
	headers           http.Header
	redirectsDisabled bool
}

func newOpenAIWSBillingHandshake(ctx context.Context, target string, headers http.Header) *openAIWSBillingHandshake {
	b := &openAIWSBillingHandshake{target: target, headers: make(http.Header), redirectsDisabled: HTTPUpstreamRedirectsDisabled(ctx)}
	for name, values := range headers {
		if strings.EqualFold(name, APIKeyGroupHeader) || strings.EqualFold(name, "Host") {
			b.headers[name] = append([]string(nil), values...)
		}
	}
	return b
}

func checkOpenAIWSBillingHandshake(ctx context.Context, account *Account, binding *openAIWSBillingHandshake) error {
	target, headers := "", http.Header(nil)
	if binding != nil {
		target, headers = binding.target, binding.headers
	}
	_, err := guardOpenAIWSBillingHandshake(ctx, account, target, headers)
	if err != nil {
		return err
	}
	gate, _ := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
	if gate != nil && account != nil && account.Type == AccountTypeAPIKey && upstreamBillingEvidenceRequired(account) &&
		(binding == nil || !binding.redirectsDisabled) {
		return denyOpenAITurn(openAIProfitFilterReasonUpstreamRateUnavailable)
	}
	return nil
}

// guardUpstreamBillingRequest ties automatically synced rates to the actual
// prepared request. Callers retain their existing authoritative account checks.
func guardUpstreamBillingRequest(ctx context.Context, account *Account, request *http.Request) (context.Context, error) {
	ctx, err := guardUpstreamBillingTarget(ctx, account, request)
	if err != nil || account == nil || account.Type != AccountTypeAPIKey || !upstreamBillingEvidenceRequired(account) {
		return ctx, err
	}
	if err := guardUpstreamBillingHTTPApplicability(account, request); err != nil {
		return ctx, err
	}
	return ctx, nil
}

func guardUpstreamBillingTarget(ctx context.Context, account *Account, request *http.Request) (context.Context, error) {
	if account == nil || account.Type != AccountTypeAPIKey || !upstreamBillingEvidenceRequired(account) {
		return ctx, nil
	}
	if !upstreamBillingRequestTargetConfirmed(account, request) {
		return ctx, denyOpenAITurn(openAIProfitFilterReasonUpstreamRateUnavailable)
	}
	expected, expectedErr := upstreamBillingRequestGroup(account)
	actual, actualErr := ParseAPIKeyRequestGroup(request.Header)
	if expectedErr != nil || actualErr != nil || expected != actual {
		return ctx, denyOpenAITurn("account_binding_changed")
	}
	return WithHTTPUpstreamRedirectsDisabled(ctx), nil
}

// guardOpenAIWSBillingHandshake applies the HTTP billing namespace and pin
// checks to the actual WS handshake. It returns a redirect-fenced context only
// for requests governed by the automatic-rate profit gate.
func guardOpenAIWSBillingHandshake(ctx context.Context, account *Account, target string, headers http.Header) (context.Context, error) {
	gate, _ := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
	if gate == nil || account == nil || account.Type != AccountTypeAPIKey || !upstreamBillingEvidenceRequired(account) {
		return ctx, nil
	}
	if gate.configUnavailable {
		return ctx, denyOpenAITurn(openAIProfitFilterReasonGroupConfigUnavailable)
	}
	u, err := url.Parse(target)
	if err != nil {
		return ctx, denyOpenAITurn(openAIProfitFilterReasonUpstreamRateUnavailable)
	}
	switch u.Scheme {
	case "ws":
		u.Scheme = "http"
	case "wss":
		u.Scheme = "https"
	default:
		return ctx, denyOpenAITurn(openAIProfitFilterReasonUpstreamRateUnavailable)
	}
	request := &http.Request{Method: http.MethodPost, URL: u, Host: headers.Get("Host"), Header: headers}
	return guardUpstreamBillingTarget(ctx, account, request)
}

// guardOpenAIProfitRequest shares the authoritative final account and billing
// checks with adapters that send outside the ordinary OpenAI transport.
func (s *OpenAIGatewayService) guardOpenAIProfitRequest(request *http.Request, account *Account) (*http.Request, error) {
	if !gatewayProfitControlGateActive(request.Context()) {
		return request, nil
	}
	checked, err := s.checkOpenAIProfitRequest(request, account)
	if err != nil {
		if request.Body != nil {
			_ = request.Body.Close()
		}
		return nil, err
	}
	// Install once at entry, including SIWC, BPS and attachment uploads. A
	// proxy recheck inherits the guard; never capture a prior request body.
	if checked.Context().Value(httpProfitSendGuardKey{}) == nil {
		checked = checked.WithContext(context.WithValue(checked.Context(), httpProfitSendGuardKey{}, func(actual *http.Request) (*http.Request, error) {
			return s.checkOpenAIProfitRequest(actual, account)
		}))
	}
	return checked, nil
}

func (s *OpenAIGatewayService) checkOpenAIProfitRequest(request *http.Request, account *Account) (*http.Request, error) {
	request = withProcurementHTTPRequest(request, account)
	if gate, _ := request.Context().Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate); gate != nil {
		if gate.configUnavailable {
			return nil, denyOpenAITurn(openAIProfitFilterReasonGroupConfigUnavailable)
		}
		// Some protocol adapters build their request after initial admission.
		// Re-read here as well so a prepared request cannot cross a rate/key or
		// group-membership change before reaching any egress implementation.
		latest, err := s.latestOpenAITurnAccountForGroup(request.Context(), account, gate.groupID, true)
		if err != nil {
			return nil, err
		}
		if account.AuthConnectionID != "" && account.IsExcelBPSEnabled() {
			if account.excelBPSParentRoute == nil || *account.excelBPSParentRoute != excelBPSParentRouteFingerprint(latest) {
				return nil, denyOpenAITurn("account_binding_changed")
			}
			if vetoed, reason := openAIProfitControlLatestPolicyVetoReason(request.Context(), latest); vetoed {
				return nil, denyOpenAITurn(reason)
			}
		} else if err := checkOpenAITurnBindingAndRate(request.Context(), account, latest); err != nil {
			return nil, err
		}
		guardedCtx, err := guardUpstreamBillingRequest(request.Context(), latest, request)
		if err != nil {
			return nil, err
		}
		request = request.WithContext(guardedCtx)
	}
	return request, nil
}

// doOpenAIUpstream 只在 OpenAI OAuth 能力绑定已启用时把真实请求交给插件。
// 插件返回标准 http.Response，响应解析、错误映射、SSE 和计费仍由现有核心链处理。
func (s *OpenAIGatewayService) doOpenAIUpstream(request *http.Request, proxyURL string, account *Account) (result *http.Response, resultErr error) {
	request = bindOpenAIAgentPublicKey(request, s.accountRepo, account)
	if err := s.guardOpenAIResponseContinuation(request.Context(), account); err != nil {
		return nil, err
	}
	var err error
	requestContext := request.Context()
	request, err = s.guardOpenAIProfitRequest(request, account)
	if err != nil {
		return nil, markOpenAIInitialAdmissionError(requestContext, err)
	}
	route, scoped := openAIRequestProxyFromContext(request.Context(), account.ID)
	// A fresh admission snapshot may disable request routing after acquisition.
	// Reject before send rather than bypassing the scope's cancellation/body fence.
	if route != nil && !account.OpenAIRequestProxyEnabled() {
		return nil, denyOpenAITurn("account_binding_changed")
	}
	if account.OpenAIRequestProxyEnabled() {
		if !scoped {
			return nil, errOpenAIRequestProxyUnavailable
		}
		var bindErr error
		request, bindErr = route.bind(request)
		if bindErr != nil {
			return nil, bindErr
		}
		proxyURL = route.proxy
		defer func() { route.track(result) }()
		if s.codexTicketPinsEgress(request, account) || account.AuthConnectionID != "" {
			return nil, errOpenAIRequestProxyUnavailable
		}
	}
	if s.excelOAuthReauth != nil {
		if err := s.excelOAuthReauth.validateAuthConnectionPolicy(request.Context(), account); err != nil {
			return nil, err
		}
	}
	if account != nil && account.AuthConnectionID != "" {
		if s.excelOAuthReauth == nil {
			return nil, fmt.Errorf("authorization connection service unavailable")
		}
		if err := s.excelOAuthReauth.ValidateAuthConnectionSend(request.Context(), account); err != nil {
			return nil, err
		}
	}
	var phaseGuard *openAIHTTPPhaseGuard
	request, phaseGuard = s.guardOpenAIHTTPRequest(request, account)
	request, finishHeaderTimeout := guardOpenAIResponseHeaderTimeout(request, account)
	defer func() {
		if result != nil && result.Request == nil {
			result.Request = request
		}
		if result != nil && result.Request != nil {
			result.Request = result.Request.WithContext(context.WithValue(result.Request.Context(), openAI429WeeklyObservedAtKey{}, time.Now()))
		}
		result, resultErr = phaseGuard.finish(result, resultErr)
		resultErr = finishHeaderTimeout(result, resultErr)
	}()
	if phaseGuard != nil && phaseGuard.ctx.Err() != nil {
		return nil, context.Cause(phaseGuard.ctx)
	}
	request, safetyInfo := s.applySafetyPromptToRequest(request, account)
	defer func() {
		if result != nil {
			result = s.wrapSafetyPromptResponse(result, safetyInfo)
		}
	}()
	if account.IsSIWCEnabled() {
		if request.URL == nil || request.URL.Scheme != "https" || request.URL.Host != "api.openai.com" || request.URL.Path != "/v1/responses" {
			return nil, fmt.Errorf("SIWC request must use the official Responses endpoint")
		}
		// Compatibility adapters can add internal headers after building a request.
		// Enforce SIWC headers at the final send boundary as well.
		authorization := request.Header.Get("Authorization")
		applySIWCRequestHeaders(request)
		request.Host = ""
		request, err = s.preparePriorityLatencyHTTPSend(request, account)
		if err != nil {
			return nil, err
		}
		if err := s.fenceAuthConnectionEgress(request.Context(), request, account); err != nil {
			return nil, err
		}
		if err := s.admitAvailabilityRequest(request.Context(), request, account); err != nil {
			return nil, err
		}
		observeAttempt := s.observePriorityAttempt(request, account)
		request, observeTransport := s.rateLimitService.beginAvailabilityTransport(request, account)
		var probeTrace *requesttiming.Trace
		observeScope := func(*http.Response) {}
		if request.Context().Value(availabilityProbeSnapshotKey{}) != nil {
			request, probeTrace = requesttiming.StartAttempt(request, account.ID, 0)
			observeScope = observeAvailabilityProbeRequest(request, probeTrace, account, proxyURL)
		}
		resp, err := s.httpUpstream.Do(request, proxyURL, account.ID, account.Concurrency)
		observeScope(resp)
		if probeTrace != nil {
			probeTrace.Response(resp, err)
			accountTestResponseMode(request, resp)
		}
		observeTransport(resp, err)
		observeAttempt(resp, err)
		s.rateLimitService.observeQualityResponse(request.Context(), account, resp, err)
		if err == nil && resp != nil && resp.StatusCode == http.StatusUnauthorized && s.excelOAuthReauth != nil {
			var cache OpenAITokenCache
			if s.openAITokenProvider != nil {
				cache = s.openAITokenProvider.tokenCache
			}
			s.excelOAuthReauth.rejectSIWCAccessToken(request.Context(), account, strings.TrimPrefix(authorization, "Bearer "), cache)
		}
		return resp, err
	}
	request = s.stickBoundCodexTicketRequest(request, account)
	boundTicket := s.codexTicketRequestBound(request, account)
	observationTicket := s.boundCodexTicket(request, account)
	observationHeaders := request.Header.Clone()
	releaseChat := func() {}
	if boundTicket {
		releaseChat = s.holdCodexTicketChat(account)
	}
	proxyURL, release, err := s.pinCodexTicketEgress(request, account, proxyURL)
	if err != nil {
		releaseChat()
		return nil, err
	}
	defer func() {
		observe := resultErr == nil && result != nil && result.StatusCode == http.StatusOK
		result, resultErr = attachCodexTicketEgressRelease(result, resultErr, func() {
			release()
			releaseChat()
			if observe {
				s.observeScheduledAstraCandy(request.Context(), observationHeaders, account, observationTicket)
			}
		})
	}()
	defer func() {
		if resultErr == nil {
			// Fast admission may have installed the ticket inside the upstream
			// adapter. Capture the binding before observation can revoke it.
			observedRequest := request
			if result != nil && result.Request != nil && s.UnifiedAstraTicketsEnabled(request.Context()) && s.codexTicketRequestBound(result.Request, account) {
				// Timing/fallback layers clone request headers before the routing
				// adapter installs a newly acquired bundle. Observe the sent copy.
				observedRequest = result.Request
			}
			if ticket := s.boundCodexTicket(observedRequest, account); ticket != nil {
				observationTicket = ticket
				observationHeaders = observedRequest.Header.Clone()
			}
			responseBound := boundTicket || s.codexTicketRequestBound(observedRequest, account)
			s.observeCodexTicketResponse(observedRequest, result, account)
			if responseBound && codexResponseMismatches(observedRequest, result, account) && s.settingService.CodexTicketStrictResponse(request.Context()) {
				if result.Body != nil {
					_ = result.Body.Close()
				}
				result = nil
				resultErr = ErrCodexTicketResponseRejected
			}
		}
	}()
	// Keep ticket observation/strict validation around the final response,
	// while every egress attempt retains its own plugin routing and trace.
	return s.doUpstreamWithProxyFallback(request.Context(), request, account, proxyURL)
}

// doOpenAIAccountTestUpstream applies the same stored ticket and transport lifecycle
// as production forwarding. Use the final payload model, after mapping/normalization;
// a self-harvested ticket must not depend on membership in the gateway-reuse target list.
func (s *AccountTestService) doOpenAIAccountTestUpstream(
	request *http.Request,
	proxyURL string,
	account *Account,
	useTLSFallback bool,
	body []byte,
) (result *http.Response, resultErr error) {
	request = bindOpenAIAgentPublicKey(request, s.accountRepo, account)
	gateway := s.openaiGatewayService
	if gateway != nil && gateway.excelOAuthReauth != nil {
		if err := gateway.excelOAuthReauth.validateAuthConnectionPolicy(request.Context(), account); err != nil {
			return nil, err
		}
	}
	if account.AuthConnectionID != "" {
		if gateway == nil {
			return nil, fmt.Errorf("authorization connection fence unavailable")
		}
		if err := gateway.fenceAuthConnectionEgress(request.Context(), request, account); err != nil {
			return nil, err
		}
	}
	if account.OpenAIRequestProxyEnabled() {
		if account.AuthConnectionID != "" {
			return nil, errOpenAIRequestProxyUnavailable
		}
		// Scope acquisition is independent of optional plugin/ticket services.
		scopeService := gateway
		if scopeService == nil {
			scopeService = &OpenAIGatewayService{}
		}
		ctx, release, err := scopeService.beginOpenAIRequestProxy(request.Context(), nil, account)
		if err != nil {
			return nil, err
		}
		request = request.WithContext(ctx)
		route, _ := openAIRequestProxyFromContext(ctx, account.ID)
		request, err = route.bind(request)
		if err != nil {
			release()
			return nil, err
		}
		proxyURL = route.proxy
		defer func() {
			if resultErr != nil || result == nil || result.Body == nil {
				release()
				return
			}
			route.track(result)
			result.Body = &openAIRequestProxyOwnedBody{ReadCloser: result.Body, finish: release}
		}()
	}
	model := extractOpenAICodexTicketModel(body)
	if gateway != nil && !IsAstraSourceAcquisition(request.Context()) && request.URL != nil && request.URL.String() == chatgptCodexAPIURL &&
		isOpenAICodexTicketAccount(account, model) && gateway.openAICodexTicketEnabledContext(request.Context()) &&
		gateway.openAICodexTicketGatedModel(model) {
		if err := gateway.applyOpenAICodexTicket(request.Context(), account, model, request.Header, "sse"); err != nil {
			return nil, err
		}
		if expected, independent := request.Context().Value(oauth429ExecutionKey{}).(*oauth429Execution); independent {
			ticket := gateway.boundCodexTicket(request, account)
			if ticket == nil || ticket.AccountID != expected.AccountID || (ticket.SourceAccountID != 0 && ticket.SourceAccountID != expected.AccountID) {
				return nil, fmt.Errorf("independent test cannot use another account's ticket")
			}
		}
		// This restores the complete cookie/egress bundle, holds it until body close,
		// observes replacements and enforces the configured strict response policy.
		request = request.WithContext(context.WithValue(request.Context(), astraCandySkipObservationKey{}, true))
		resp, err := gateway.doOpenAIUpstream(request, proxyURL, account)
		recordOAuth429TestStatus(request, account.ID, resp, err)
		return resp, err
	}
	_, independent429 := request.Context().Value(oauth429ExecutionKey{}).(*oauth429Execution)
	if s.pluginManager != nil && !account.OpenAIRequestProxyEnabled() && !independent429 && account.AuthConnectionID == "" {
		response, handled, err := s.pluginManager.RoundTripOpenAIOAuth(pluginUpstreamKeyPolicyContext(request.Context(), s.cfg), request, proxyURL, account)
		if handled {
			if options, ok := pelicanTestOptionsFromContext(request.Context()); ok && options.nativeOAuthTransport != nil && !IsAstraSourceAcquisition(request.Context()) {
				*options.nativeOAuthTransport = false
			}
			return response, err
		}
	}
	// Ticket admission (including donor tickets) and handled plugin requests
	// returned above. Only this native transport may certify an own OAuth 401.
	if options, ok := pelicanTestOptionsFromContext(request.Context()); ok && options.nativeOAuthTransport != nil && !IsAstraSourceAcquisition(request.Context()) {
		*options.nativeOAuthTransport = true
	}
	if useTLSFallback {
		return timedAccountTestUpstream(s.httpUpstream, account).DoWithTLS(
			request,
			proxyURL,
			account.ID,
			account.Concurrency,
			s.tlsFPProfileService.ResolveTLSProfile(account),
		)
	}
	return timedAccountTestUpstream(s.httpUpstream, account).Do(request, proxyURL, account.ID, account.Concurrency)
}
