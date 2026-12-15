package service

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"go.uber.org/zap"
)

const (
	defaultOpenAIProxyStreamFailureThreshold  = 2
	defaultOpenAIProxyStreamFailureWindow     = time.Minute
	defaultOpenAIProxyStreamQuarantineTTL     = 10 * time.Minute
	defaultOpenAIProxyStreamCircuitMaxEntries = 4096
	// defaultOpenAIProxyStreamFailureCollapse merges disconnects that land
	// within this interval into a single failure event. One proxy or HTTP/2
	// connection loss kills every stream multiplexed on it at the same
	// moment; counting each stream separately would trip the breaker from a
	// single upstream event (#5056).
	defaultOpenAIProxyStreamFailureCollapse = 3 * time.Second
	// openAIProxyStreamFailOpenLogInterval rate-limits the fail-open warning
	// so an outage-mode burst does not flood the log.
	openAIProxyStreamFailOpenLogInterval = 5 * time.Second
)

type openAIProxyStreamCircuitSettings struct {
	disabled         bool
	failureThreshold int
	failureWindow    time.Duration
	quarantineTTL    time.Duration
	collapseInterval time.Duration
	maxEntries       int
}

type openAIProxyStreamCircuitEntry struct {
	failureCount  int
	windowStart   time.Time
	lastFailureAt time.Time
	blockedUntil  time.Time
	lastTouched   time.Time
}

// openAIProxyStreamCircuitKey scopes a circuit entry to one account on one
// proxy. The fault domain must stay per account: a single account whose
// streams disconnect repeatedly cannot be trusted, but other accounts sharing
// the same egress proxy are still healthy and must remain schedulable (#5010).
type openAIProxyStreamCircuitKey struct {
	accountID int64
	proxyID   int64
}

// openAIProxyStreamCircuit is an in-process, account+proxy keyed circuit. It
// is intentionally bounded and ephemeral: a restart clears observations,
// while a tripped entry expires automatically after its TTL.
type openAIProxyStreamCircuit struct {
	mu       sync.Mutex
	settings openAIProxyStreamCircuitSettings
	entries  map[openAIProxyStreamCircuitKey]openAIProxyStreamCircuitEntry
}

func resolveOpenAIProxyStreamCircuitSettings(s *OpenAIGatewayService) openAIProxyStreamCircuitSettings {
	settings := openAIProxyStreamCircuitSettings{
		failureThreshold: defaultOpenAIProxyStreamFailureThreshold,
		failureWindow:    defaultOpenAIProxyStreamFailureWindow,
		quarantineTTL:    defaultOpenAIProxyStreamQuarantineTTL,
		collapseInterval: defaultOpenAIProxyStreamFailureCollapse,
		maxEntries:       defaultOpenAIProxyStreamCircuitMaxEntries,
	}
	if s == nil || s.cfg == nil {
		return settings
	}
	cfg := s.cfg.Gateway.OpenAIProxyStreamCircuit
	settings.disabled = cfg.Disabled
	if cfg.FailureThreshold > 0 {
		settings.failureThreshold = cfg.FailureThreshold
	}
	if cfg.WindowSeconds > 0 {
		settings.failureWindow = time.Duration(cfg.WindowSeconds) * time.Second
	}
	if cfg.TTLSeconds > 0 {
		settings.quarantineTTL = time.Duration(cfg.TTLSeconds) * time.Second
	}
	return settings
}

func newOpenAIProxyStreamCircuit(settings openAIProxyStreamCircuitSettings) *openAIProxyStreamCircuit {
	if settings.failureThreshold <= 0 {
		settings.failureThreshold = defaultOpenAIProxyStreamFailureThreshold
	}
	if settings.failureWindow <= 0 {
		settings.failureWindow = defaultOpenAIProxyStreamFailureWindow
	}
	if settings.quarantineTTL <= 0 {
		settings.quarantineTTL = defaultOpenAIProxyStreamQuarantineTTL
	}
	if settings.maxEntries <= 0 {
		settings.maxEntries = defaultOpenAIProxyStreamCircuitMaxEntries
	}
	if settings.collapseInterval < 0 {
		settings.collapseInterval = 0
	}
	return &openAIProxyStreamCircuit{
		settings: settings,
		entries:  make(map[openAIProxyStreamCircuitKey]openAIProxyStreamCircuitEntry),
	}
}

func (s *OpenAIGatewayService) getOpenAIProxyStreamCircuit() *openAIProxyStreamCircuit {
	if s == nil {
		return nil
	}
	s.openaiProxyStreamCircuitOnce.Do(func() {
		if s.openaiProxyStreamCircuit == nil {
			s.openaiProxyStreamCircuit = newOpenAIProxyStreamCircuit(resolveOpenAIProxyStreamCircuitSettings(s))
		}
	})
	return s.openaiProxyStreamCircuit
}

func (c *openAIProxyStreamCircuit) recordFailure(key openAIProxyStreamCircuitKey, now time.Time) (bool, time.Time) {
	if c == nil || c.settings.disabled || key.accountID <= 0 || key.proxyID <= 0 {
		return false, time.Time{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	entry, exists := c.entries[key]
	if exists && now.Before(entry.blockedUntil) {
		entry.lastTouched = now
		c.entries[key] = entry
		return false, entry.blockedUntil
	}
	if !exists {
		c.ensureCapacityLocked(now)
	}
	// An in-flight stream may report the first failure after expiry before
	// isBlocked has had a chance to discard the previous quarantine.
	if !entry.blockedUntil.IsZero() || entry.windowStart.IsZero() || now.Before(entry.windowStart) || now.Sub(entry.windowStart) > c.settings.failureWindow {
		entry = openAIProxyStreamCircuitEntry{windowStart: now}
	}
	// Collapse a burst of disconnects into one failure event: when a proxy or
	// a multiplexed HTTP/2 connection dies, every in-flight stream reports the
	// same underlying incident within moments of each other.
	if c.settings.collapseInterval > 0 && !entry.lastFailureAt.IsZero() &&
		now.Sub(entry.lastFailureAt) >= 0 && now.Sub(entry.lastFailureAt) < c.settings.collapseInterval {
		entry.lastTouched = now
		c.entries[key] = entry
		return false, time.Time{}
	}
	entry.failureCount++
	entry.lastFailureAt = now
	entry.lastTouched = now
	tripped := entry.failureCount >= c.settings.failureThreshold
	if tripped {
		entry.blockedUntil = now.Add(c.settings.quarantineTTL)
	}
	c.entries[key] = entry
	return tripped, entry.blockedUntil
}

func (c *openAIProxyStreamCircuit) recordSuccess(key openAIProxyStreamCircuitKey) bool {
	if c == nil || key.accountID <= 0 || key.proxyID <= 0 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; !ok {
		return false
	}
	delete(c.entries, key)
	return true
}

func (c *openAIProxyStreamCircuit) isBlocked(key openAIProxyStreamCircuitKey, now time.Time) bool {
	if c == nil || c.settings.disabled || key.accountID <= 0 || key.proxyID <= 0 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || entry.blockedUntil.IsZero() {
		return false
	}
	if !now.Before(entry.blockedUntil) {
		delete(c.entries, key)
		return false
	}
	return true
}

// Count affected pairs separately from distinct proxies so existing log
// consumers still see a proxy count when several accounts share an exit.
func (c *openAIProxyStreamCircuit) activeBlockCounts(now time.Time) (pairs, proxies int) {
	if c == nil || c.settings.disabled {
		return 0, 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := make(map[int64]struct{})
	for key, entry := range c.entries {
		if now.Before(entry.blockedUntil) {
			pairs++
			seen[key.proxyID] = struct{}{}
		}
	}
	return pairs, len(seen)
}

func (c *openAIProxyStreamCircuit) ensureCapacityLocked(now time.Time) {
	if len(c.entries) < c.settings.maxEntries {
		return
	}
	for key, entry := range c.entries {
		staleObservation := entry.blockedUntil.IsZero() && now.Sub(entry.lastTouched) > c.settings.failureWindow
		expiredQuarantine := !entry.blockedUntil.IsZero() && !now.Before(entry.blockedUntil)
		if staleObservation || expiredQuarantine {
			delete(c.entries, key)
		}
	}
	if len(c.entries) < c.settings.maxEntries {
		return
	}
	var oldestKey openAIProxyStreamCircuitKey
	var oldest time.Time
	found := false
	for key, entry := range c.entries {
		if !found || entry.lastTouched.Before(oldest) {
			oldestKey = key
			oldest = entry.lastTouched
			found = true
		}
	}
	if found {
		delete(c.entries, oldestKey)
	}
}

type openAIResponseEgressKey struct{}
type openAIResponseSyntheticRequestKey struct{}

// Attach local-only metadata to the response's request, never to HTTP headers
// or the shared Account snapshot. A fallback response must not heal/blame the
// bound primary proxy. A negative ID means the caller cannot identify egress.
func markOpenAIResponseEgress(resp *http.Response, req *http.Request, proxyID int64) *http.Response {
	if resp == nil || req == nil || proxyID < 0 {
		return resp
	}
	responseRequest := resp.Request
	if responseRequest == nil {
		// Egress metadata remains available, but this reconstructed request is
		// not independent evidence of which credential the transport sent.
		responseRequest = req.WithContext(context.WithValue(req.Context(), openAIResponseSyntheticRequestKey{}, true))
	}
	resp.Request = responseRequest.WithContext(context.WithValue(responseRequest.Context(), openAIResponseEgressKey{}, proxyID))
	return resp
}

func openAIResponseEgressProxyID(account *Account, responses ...*http.Response) (int64, bool) {
	if account == nil || account.Platform != PlatformOpenAI || account.ID <= 0 {
		return 0, false
	}
	if len(responses) > 0 && responses[0] != nil && responses[0].Request != nil {
		if id, known := responses[0].Request.Context().Value(openAIResponseEgressKey{}).(int64); known {
			return id, id > 0
		}
	}
	if account.ProxyID == nil || *account.ProxyID <= 0 {
		return 0, false
	}
	return *account.ProxyID, true
}

// Selection starts with the configured proxy. Stream outcomes use the actual
// egress, including an explicit direct connection that must not affect it.
func openAIProxyStreamCircuitKeyForAccount(account *Account, responses ...*http.Response) (openAIProxyStreamCircuitKey, bool) {
	proxyID, ok := openAIResponseEgressProxyID(account, responses...)
	if !ok {
		return openAIProxyStreamCircuitKey{}, false
	}
	return openAIProxyStreamCircuitKey{accountID: account.ID, proxyID: proxyID}, true
}

func (s *OpenAIGatewayService) recordOpenAIProxyStreamDisconnect(account *Account, streamErr error, upstreamRequestID string, responses ...*http.Response) {
	key, ok := openAIProxyStreamCircuitKeyForAccount(account, responses...)
	if !ok || streamErr == nil || errors.Is(streamErr, context.Canceled) || errors.Is(streamErr, context.DeadlineExceeded) {
		return
	}
	tripped, until := s.getOpenAIProxyStreamCircuit().recordFailure(key, time.Now())
	if !tripped {
		return
	}
	logger.L().With(zap.String("component", "service.openai_gateway")).Warn(
		"openai.proxy_quarantined_stream_disconnect",
		zap.Int64("proxy_id", key.proxyID),
		zap.Int64("account_id", key.accountID),
		zap.Time("until", until),
		zap.String("upstream_request_id", upstreamRequestID),
		zap.String("error", sanitizeUpstreamErrorMessage(streamErr.Error())),
	)
}

func (s *OpenAIGatewayService) clearOpenAIProxyStreamDisconnect(account *Account, responses ...*http.Response) {
	if key, ok := openAIProxyStreamCircuitKeyForAccount(account, responses...); ok {
		s.getOpenAIProxyStreamCircuit().recordSuccess(key)
	}
}

// openAIProxyStreamQuarantineBypassKey marks a selection pass that must ignore
// proxy quarantine. It is set for the second, fail-open selection attempt when
// the first pass found no available account while the circuit was withholding
// proxies: a degraded proxy is strictly better than answering 502 (#5056).
type openAIProxyStreamQuarantineBypassKey struct{}

type openAIProxyQuarantineNativeTransportKey struct{}

// HTTP egress fallback is not a reconnect/replay implementation for native WS.
func withOpenAIProxyQuarantineTransport(ctx context.Context, transport OpenAIUpstreamTransport) context.Context {
	if transport == OpenAIUpstreamTransportAny || transport == OpenAIUpstreamTransportHTTPSSE {
		return ctx
	}
	return context.WithValue(ctx, openAIProxyQuarantineNativeTransportKey{}, true)
}

func withOpenAIProxyStreamQuarantineBypass(ctx context.Context) context.Context {
	return context.WithValue(ctx, openAIProxyStreamQuarantineBypassKey{}, true)
}

func openAIProxyStreamQuarantineBypassed(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	bypassed, _ := ctx.Value(openAIProxyStreamQuarantineBypassKey{}).(bool)
	return bypassed
}

func (s *OpenAIGatewayService) isOpenAIProxyStreamQuarantined(ctx context.Context, account *Account) bool {
	key, ok := openAIProxyStreamCircuitKeyForAccount(account)
	if !ok {
		return false
	}
	if openAIProxyStreamQuarantineBypassed(ctx) {
		return false
	}
	circuit := s.getOpenAIProxyStreamCircuit()
	if circuit == nil || !circuit.isBlocked(key, time.Now()) {
		return false
	}
	if ctx == nil {
		return true
	}
	if native, _ := ctx.Value(openAIProxyQuarantineNativeTransportKey{}).(bool); native {
		return true
	}
	// Quarantine an egress, not an otherwise eligible account. Forwarding
	// independently rechecks the circuit and chooses the same authorized
	// alternative. All other account eligibility gates remain in force.
	_, canFallback := s.resolveRuntimeProxyFallback(ctx, account)
	return !canFallback
}

// logOpenAIProxyStreamQuarantineFailOpen emits a rate-limited warning when a
// selection pass had to re-admit quarantined account and proxy pairs.
func (s *OpenAIGatewayService) logOpenAIProxyStreamQuarantineFailOpen(requestedModel string, blockedPairs, blockedProxies int) {
	now := time.Now().UnixNano()
	last := s.openaiProxyStreamFailOpenLogAt.Load()
	if now-last < int64(openAIProxyStreamFailOpenLogInterval) ||
		!s.openaiProxyStreamFailOpenLogAt.CompareAndSwap(last, now) {
		return
	}
	logger.L().With(zap.String("component", "service.openai_gateway")).Warn(
		"openai.proxy_stream_quarantine_fail_open",
		zap.Int("blocked_proxies", blockedProxies),
		zap.Int("blocked_account_proxy_pairs", blockedPairs),
		zap.String("model", requestedModel),
	)
}
