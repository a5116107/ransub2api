package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

const UpstreamBillingProviderExtraKey = "upstream_billing_provider"

var ErrNewAPIConfiguration = infraerrors.BadRequest("NEW_API_CONFIGURATION_INVALID", "New API authorization or account verification failed")
var ErrNewAPIEncryptionKey = infraerrors.ServiceUnavailable("NEW_API_ENCRYPTION_KEY_REQUIRED", "Configure a fixed TOTP encryption key before saving New API authorization")

func newAPIError(reason string) error {
	return infraerrors.BadRequest("NEW_API_VERIFICATION_FAILED", "New API verification failed: "+reason)
}

// Retain only scheduling metadata; response bodies and credentials stay private.
type newAPIHTTPError struct {
	error
	statusCode int
	retryAfter time.Duration
	observedAt time.Time
}

func (e *newAPIHTTPError) Unwrap() error { return e.error }

func newAPIRequestRequiresWait(err error) bool {
	var responseErr *newAPIHTTPError
	return errors.As(err, &responseErr) && (responseErr.statusCode == http.StatusTooManyRequests ||
		(responseErr.statusCode == http.StatusServiceUnavailable && responseErr.retryAfter > 0))
}

// CanonicalNewAPISite preserves the origin and tenant path. Only a terminal v1
// segment, trailing slash and the default port are insignificant.
func CanonicalNewAPISite(raw string) (string, error) {
	u, e := url.Parse(strings.TrimSpace(raw))
	if e != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.Opaque != "" {
		return "", ErrNewAPIConfiguration
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port != "" {
		n, e := strconv.Atoi(port)
		if e != nil || n < 1 || n > 65535 {
			return "", ErrNewAPIConfiguration
		}
		if (u.Scheme == "https" && n == 443) || (u.Scheme == "http" && n == 80) {
			port = ""
		}
	}
	if port != "" {
		u.Host = net.JoinHostPort(host, port)
	} else {
		u.Host = host
		if strings.Contains(host, ":") {
			u.Host = "[" + host + "]"
		}
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	path = strings.TrimSuffix(path, "/v1")
	path = strings.TrimRight(path, "/")
	decoded, e := url.PathUnescape(path)
	if e != nil {
		return "", ErrNewAPIConfiguration
	}
	u.Path = decoded
	u.RawPath = path
	return u.String(), nil
}

// NewAPIAccountSite resolves the management site from the same effective base
// used by billing observation, rather than a possibly stale legacy base_url.
func NewAPIAccountSite(a *Account) (string, error) {
	return CanonicalNewAPISite(upstreamBillingProbeBaseURL(a))
}

func NewAPIAccountFingerprint(a *Account) string {
	b, _ := json.Marshal(upstreamBillingProbeIdentity(a))
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func newAPIKey(raw string) string { return strings.TrimPrefix(strings.TrimSpace(raw), "sk-") }
func maskNewAPIKey(raw string) string {
	k := newAPIKey(raw)
	if len(k) < 8 {
		return ""
	}
	return k[:4] + "**********" + k[len(k)-4:]
}

type NewAPIToken struct {
	ID              int64    `json:"id"`
	Name            string   `json:"name"`
	Key             string   `json:"key"`
	Group           string   `json:"group"`
	BillingGroupID  string   `json:"billing_group_id"`
	CrossGroupRetry bool     `json:"cross_group_retry"`
	RouteGroups     []string `json:"route_groups"`
}
type newAPIData struct {
	wallet       float64
	walletUnit   string
	rawWallet    float64
	walletRate   float64
	ratios       map[string]float64
	publicRatios map[string]float64
	publicOK     bool
	tokens       []NewAPIToken
	pricing      json.RawMessage
	catalog      []UpstreamGroupQuote
	catalogOK    bool
}

func matchNewAPITokens(a *Account, tokens []NewAPIToken) []NewAPIToken {
	key := newAPIKey(a.GetCredential("api_key"))
	mask := maskNewAPIKey(key)
	matches := []NewAPIToken{}
	for _, t := range tokens {
		if t.ID > 0 && key != "" && (newAPIKey(t.Key) == key || (mask != "" && newAPIKey(t.Key) == mask)) {
			matches = append(matches, t)
		}
	}
	return matches
}

// User credentials are applied last, so account relay-key header overrides
// cannot impersonate a different management user.
func (s *UpstreamBillingProbeService) newAPIRequest(ctx context.Context, a *Account, site string, userID int64, secret, method, path string, out any) error {
	if _, marked := ctx.Value(monitoringProbeBudgetKey{}).(monitoringProbeBudgetContext); !marked {
		ctx = s.monitoringBudget.Context(ctx, site, false)
	}
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if s.accountTestService == nil || s.accountTestService.httpUpstream == nil {
		return newAPIError("transport_unavailable")
	}
	if _, e := s.accountTestService.validateUpstreamBaseURL(site); e != nil {
		return newAPIError("invalid_site_url")
	}
	proxy := ""
	if a.ProxyID != nil {
		if a.Proxy == nil || a.Proxy.ID != *a.ProxyID {
			return newAPIError("proxy_unavailable")
		}
		proxy = a.Proxy.URL()
	}
	reqCtx, cancel := context.WithTimeout(ctx, upstreamBillingProbeRequestTimeout)
	defer cancel()
	req, e := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(WithHTTPUpstreamProfile(reqCtx, HTTPUpstreamProfileDefault)), method, site+path, bytes.NewReader(nil))
	if e != nil {
		return newAPIError("request_build_failed")
	}
	applyNewAPIManagementHeaders(req.Context(), req.Header, a, userID, secret)
	var tlsProfile *tlsfingerprint.Profile
	if s.accountTestService.tlsFPProfileService != nil {
		tlsProfile = s.accountTestService.tlsFPProfileService.ResolveTLSProfile(a)
	}
	resp, e := s.accountTestService.httpUpstream.DoWithTLS(req, proxy, a.ID, a.Concurrency, tlsProfile)
	if e != nil {
		if monitoringProbeDeferral(e, s.currentTime()) != nil {
			return e
		}
		return newAPIError("request_failed")
	}
	if resp == nil || resp.Body == nil {
		return newAPIError("empty_response")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		now := s.currentTime().UTC()
		return &newAPIHTTPError{error: newAPIError("http_error"), statusCode: resp.StatusCode, retryAfter: retryAfter(resp.Header, now), observedAt: now}
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024+1))
	if monitoringProbeDeferral(e, s.currentTime()) != nil {
		return e
	}
	if e != nil || len(b) > 2*1024*1024 {
		return newAPIError("invalid_body")
	}
	if e = json.Unmarshal(b, out); e != nil {
		return newAPIError("invalid_response")
	}
	return nil
}

func applyNewAPIManagementHeaders(ctx context.Context, headers http.Header, a *Account, userID int64, secret string) {
	headers.Set("User-Agent", "Sub2API-Upstream-Probe/1.0")
	a.ApplyHeaderOverridesWithContext(withoutHeaderOverrideRequestScope(ctx), headers)
	for key := range headers {
		if strings.EqualFold(key, "Authorization") || strings.EqualFold(key, "New-Api-User") || strings.EqualFold(key, "Cookie") {
			delete(headers, key)
		}
	}
	headers.Set("Accept", "application/json")
	headers.Set("Authorization", "Bearer "+secret)
	headers.Set("New-Api-User", strconv.FormatInt(userID, 10))
}
func (s *UpstreamBillingProbeService) fetchNewAPI(ctx context.Context, a *Account, site string, userID int64, secret string) (*newAPIData, error) {
	if userID <= 0 || secret == "" {
		return nil, ErrNewAPIConfiguration
	}
	var status struct {
		Success bool                 `json:"success"`
		Data    newAPIWalletSettings `json:"data"`
	}
	if e := s.newAPIRequest(ctx, a, site, userID, secret, "GET", "/api/status", &status); e != nil {
		return nil, e
	}
	unit := status.Data.QuotaPerUnit
	if !status.Success || unit == nil || !newAPIFinite(*unit) || *unit <= 0 || *unit > 1e15 {
		return nil, newAPIError("invalid_quota_conversion")
	}
	var user struct {
		Success bool `json:"success"`
		Data    struct {
			ID    int64    `json:"id"`
			Quota *float64 `json:"quota"`
		} `json:"data"`
	}
	if e := s.newAPIRequest(ctx, a, site, userID, secret, "GET", "/api/user/self", &user); e != nil {
		return nil, e
	}
	if !user.Success || user.Data.ID != userID || user.Data.Quota == nil || !newAPIFinite(*user.Data.Quota) || math.Abs(*user.Data.Quota) > 1e18 {
		return nil, newAPIError("invalid_user_wallet")
	}
	wallet := *user.Data.Quota / *unit
	if !newAPIFinite(wallet) || math.Abs(wallet) > 1e12 {
		return nil, newAPIError("invalid_user_wallet")
	}
	amount, currency, exchangeRate := status.Data.displayWallet(wallet)
	result := &newAPIData{wallet: amount, walletUnit: currency, rawWallet: wallet, walletRate: exchangeRate, ratios: map[string]float64{}, publicRatios: map[string]float64{}, tokens: []NewAPIToken{}}
	// A missing pricing endpoint does not erase a successfully verified wallet.
	var pricing json.RawMessage
	if e := s.newAPIRequest(ctx, a, site, userID, secret, "GET", "/api/pricing", &pricing); e == nil {
		fields, valid := availabilityJSONObject(gjson.ParseBytes(pricing))
		_, ratiosValid := availabilityJSONObject(fields["group_ratio"])
		var ratios map[string]*float64
		if valid && fields["success"].Type == gjson.True && ratiosValid && json.Unmarshal([]byte(fields["group_ratio"].Raw), &ratios) == nil {
			result.pricing = pricing
			result.publicOK = true
			for g, r := range ratios {
				if r != nil && validNewAPIGroupRate(g, *r) {
					result.publicRatios[g] = *r
				} else if g != "auto" {
					result.publicOK = false
				}
			}
		}
	} else if newAPIRequestRequiresWait(e) || monitoringProbeDeferral(e, s.currentTime()) != nil {
		return nil, e
	}
	// Public pricing may ignore bearer authentication on templates whose
	// optional login middleware only checks a browser session. A verified wallet
	// is not evidence that the pricing handler used this user's group override.
	// Read the UserAuth-protected endpoint with the same final management headers.
	var groups json.RawMessage
	err := s.newAPIRequest(ctx, a, site, userID, secret, "GET", "/api/user/self/groups", &groups)
	var httpErr *newAPIHTTPError
	if errors.As(err, &httpErr) && (httpErr.statusCode == http.StatusNotFound || httpErr.statusCode == http.StatusMethodNotAllowed) {
		err = s.newAPIRequest(ctx, a, site, userID, secret, "GET", "/api/user/groups", &groups)
	}
	if err == nil {
		result.catalog, result.catalogOK = parseNewAPIGroupCatalog(groups, result.publicRatios)
		// An unrelated group's invalid price makes the whole directory
		// incomplete, but must not erase a valid bound group's own evidence.
		for _, group := range result.catalog {
			result.ratios[group.ID] = *group.PersonalRate
		}
	} else if newAPIRequestRequiresWait(err) || monitoringProbeDeferral(err, s.currentTime()) != nil {
		return nil, err
	}
	seen := map[int64]bool{}
	queryPage := 0
	expectedTotal := -1
	for iteration := 0; iteration < 100; iteration++ {
		p := queryPage
		queryPage++
		var inventory struct {
			Success bool            `json:"success"`
			Data    json.RawMessage `json:"data"`
		}
		if e := s.newAPIRequest(ctx, a, site, userID, secret, "GET", fmt.Sprintf("/api/token/?p=%d&page_size=100", p), &inventory); e != nil {
			return nil, e
		}
		if !inventory.Success {
			return nil, newAPIError("invalid_inventory")
		}
		var items []NewAPIToken
		total := -1
		if len(inventory.Data) > 0 && inventory.Data[0] == '[' {
			if e := json.Unmarshal(inventory.Data, &items); e != nil {
				return nil, newAPIError("invalid_inventory")
			}
		} else {
			var page struct {
				Items    []NewAPIToken `json:"items"`
				Total    *int          `json:"total"`
				P        *int          `json:"p"`
				Page     *int          `json:"page"`
				PageSize *int          `json:"page_size"`
			}
			if e := json.Unmarshal(inventory.Data, &page); e != nil {
				return nil, newAPIError("invalid_inventory_pagination")
			}
			if page.P == nil {
				page.P = page.Page
			}
			if page.Total == nil || page.P == nil || page.PageSize == nil || (*page.P != p && (iteration != 0 || p != 0 || *page.P != 1)) || *page.PageSize <= 0 || *page.PageSize > 100 || *page.Total < 0 || *page.Total > 10000 || len(page.Items) > *page.PageSize || (expectedTotal >= 0 && expectedTotal != *page.Total) {
				return nil, newAPIError("invalid_inventory_pagination")
			}
			items = page.Items
			total = *page.Total
			expectedTotal = total
			queryPage = *page.P + 1
		}
		if len(items) > 1000 {
			return nil, newAPIError("inventory_limit")
		}
		for _, t := range items {
			if t.ID <= 0 || seen[t.ID] || len(t.Key) > 512 || len(t.Group) > 128 || len(t.BillingGroupID) > 128 || len(t.Name) > 1024 {
				return nil, newAPIError("invalid_inventory_pagination")
			}
			seen[t.ID] = true
			result.tokens = append(result.tokens, t)
		}
		if total >= 0 {
			if len(result.tokens) == total {
				return result, nil
			}
			if len(result.tokens) > total || len(items) == 0 {
				return nil, newAPIError("incomplete_inventory")
			}
		} else if len(items) == 0 {
			return result, nil
		}
		if len(result.tokens) > 10000 {
			return nil, newAPIError("inventory_limit")
		}
	}
	return nil, newAPIError("incomplete_inventory")
}
func newAPIFinite(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) }

func validNewAPIGroupRate(group string, rate float64) bool {
	return group != "" && group != "auto" && len(group) <= 128 && newAPIFinite(rate) && rate >= 0 && rate <= 1000000
}

func newAPIFixedGroupRate(t NewAPIToken, d *newAPIData) (float64, bool) {
	// A single route is fixed only when it names the declared group. Older
	// inventories omit route_groups; their fixed group remains usable. Never
	// substitute a different group's ratio or mutate upstream key configuration.
	fixedGroup := !t.CrossGroupRetry && (t.BillingGroupID == "" || t.BillingGroupID == t.Group) && (len(t.RouteGroups) == 0 ||
		(len(t.RouteGroups) == 1 && t.RouteGroups[0] == t.Group))
	rate, ok := d.ratios[t.Group]
	return rate, ok && fixedGroup && validNewAPIGroupRate(t.Group, rate)
}

func newAPISnapshot(a *Account, t NewAPIToken, d *newAPIData, interval int, now time.Time) *UpstreamBillingProbeSnapshot {
	fresh := now.Add(2 * time.Duration(interval) * time.Minute)
	unit := d.walletUnit
	if unit == "" {
		unit = "USD"
	}
	balance := map[string]any{"is_valid": true, "mode": "unrestricted", "wallet_balance": d.wallet, "remaining": d.wallet, "unit": unit, "source": "new_api"}
	if d.walletRate > 0 {
		balance["raw_wallet_balance"] = d.rawWallet
		balance["raw_unit"] = "USD"
		balance["display_exchange_rate"] = d.walletRate
	}
	snap := &UpstreamBillingProbeSnapshot{
		Status:        UpstreamBillingProbeStatusUnsupported,
		LastAttemptAt: now,
		NextProbeAt:   now.Add(nextProbeDelay(interval, 0)),
		LastError:     "unsupported_group",
		Data: map[string]any{
			"provider": "new_api", "group": sanitizeUpstreamBalanceText(t.Group, 128),
			"group_rate_source": "unconfirmed",
			"token_id":          t.ID, "object": "new_api.group_billing", "schema_version": 1, "billing_scope": "group",
		},
		Balance: &UpstreamBalanceSnapshot{
			Status: UpstreamBillingProbeStatusOK, LastAttemptAt: now,
			ReceivedAt: probeTimePtr(now), FreshUntil: probeTimePtr(fresh),
			Data: balance,
		},
	}
	if rate, ok := d.publicRatios[t.Group]; ok {
		snap.Data["public_group_rate_multiplier"] = rate
	}
	if rate, ok := newAPIFixedGroupRate(t, d); ok {
		snap.Status = UpstreamBillingProbeStatusOK
		snap.LastError = ""
		snap.ReceivedAt = probeTimePtr(now)
		snap.FreshUntil = probeTimePtr(fresh)
		snap.Data["group_rate_source"] = "user_groups"
		for _, k := range []string{"group_rate_multiplier", "resolved_rate_multiplier", "effective_rate_multiplier"} {
			snap.Data[k] = rate
		}
		snap.Data["peak_rate_enabled"] = false
		applyNewAPIBillingApplicability(snap.Data, d.pricing, t.Group, rate, now)
	}
	if scale := NewAPICostScale(a); NewAPICostSyncEnabled(a) {
		if cost, ok := NewAPICostToSync(snap, scale); ok {
			snap.Data["cost_multiplier_scale"] = scale
			snap.Data["cost_multiplier"] = cost
		}
	}
	return snap
}

// Native pricing catalogs do not declare tier/effort/context applicability.
// Only an explicit extension for this verified fixed group can fill that gap.
// Bind its version and rate to the same pricing response, never another group
// or a model's unrelated ratio. Raw pricing bodies remain request-local.
func applyNewAPIBillingApplicability(data map[string]any, pricing []byte, group string, rate float64, now time.Time) {
	fields, valid := availabilityJSONObject(gjson.ParseBytes(pricing))
	if !valid {
		return
	}
	groups, present := fields[upstreamBillingApplicabilityKey]
	if !present {
		return
	}
	data[upstreamBillingApplicabilityKey] = nil
	declarations, valid := availabilityJSONObject(groups)
	if !valid || len(declarations) > 1024 {
		return
	}
	selected, present := declarations[group]
	if !present {
		return
	}
	entryFields, valid := availabilityJSONObject(selected)
	version := fields["pricing_version"]
	boundRate := entryFields["group_rate_multiplier"]
	catalog, catalogValid := availabilityJSONObject(fields["group_ratio"])
	catalogRate := catalog[group]
	if !valid || version.Type != gjson.String || !billingDeclarationToken(version.String(), 128) ||
		!catalogValid || catalogRate.Type != gjson.Number || !equalBillingMultiplier(catalogRate.Float(), rate) ||
		boundRate.Type != gjson.Number || !equalBillingMultiplier(boundRate.Float(), rate) {
		return
	}
	observed, err := time.Parse(time.RFC3339Nano, entryFields["observed_at"].String())
	if err != nil || observed.IsZero() || observed.After(now) {
		return
	}
	declaration := decodeUpstreamBillingApplicability([]byte(selected.Raw), observed)
	if declaration == nil || declaration.SourceVersion != version.String() {
		return
	}
	declaration.Source = "new_api.pricing"
	declaration.setConclusions(now)
	data["observed_at"] = observed.UTC().Format(time.RFC3339Nano)
	data[upstreamBillingApplicabilityKey] = declaration
}
