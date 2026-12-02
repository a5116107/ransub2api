package service

import (
	"context"
	"encoding/json"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"
)

type newAPIHTTP struct {
	HTTPUpstream
	bodies      map[string]string
	check       func(*http.Request)
	statusCodes map[string]int
	headers     map[string]http.Header
}

func (h *newAPIHTTP) DoWithTLS(r *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	if h.check != nil {
		h.check(r)
	}
	b, ok := h.bodies[r.Method+" "+r.URL.RequestURI()]
	code := 200
	if !ok {
		code = 404
		b = `{}`
	}
	if status, ok := h.statusCodes[r.Method+" "+r.URL.RequestURI()]; ok {
		code = status
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(b)), Header: h.headers[r.Method+" "+r.URL.RequestURI()].Clone()}, nil
}
func TestNewAPICanonicalSiteKeepsTenantAndPort(t *testing.T) {
	for _, tt := range []struct{ in, out string }{{"https://EXAMPLE.com:443/tenant/v1/", "https://example.com/tenant"}, {"http://example.com:8080/v1", "http://example.com:8080"}, {"https://example.com/v10", "https://example.com/v10"}} {
		got, e := CanonicalNewAPISite(tt.in)
		require.NoError(t, e)
		require.Equal(t, tt.out, got)
	}
	for _, bad := range []string{"https://a:b@example.com", "https://example.com/#secret", "file:///tmp/a", "https://example.com/?x=1"} {
		_, e := CanonicalNewAPISite(bad)
		require.Error(t, e)
	}
}
func TestNewAPIWalletAndUserContextAndMaskMatching(t *testing.T) {
	a := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://example.com/tenant/v1", "api_key": "sk-abcd123456789wxyz", "header_override_enabled": true, "header_overrides": map[string]any{"Authorization": "Bearer foreign", "new-api-user": "99", "cookie": "session=foreign"}}}
	h := &newAPIHTTP{bodies: map[string]string{"GET /tenant/api/status": `{"success":true,"data":{"quota_per_unit":500000}}`, "GET /tenant/api/user/self": `{"success":true,"data":{"id":7,"quota":1250000}}`, "GET /tenant/api/pricing": `{"success":true,"group_ratio":{"vip":0.5}}`, "GET /tenant/api/token/?p=0&page_size=100": `{"success":true,"data":{"items":[{"id":3,"key":"abcd**********wxyz","group":"vip","name":"mine","remain_quota":999999999}],"total":1,"p":0,"page_size":100}}`}, check: func(r *http.Request) {
		if strings.Contains(r.URL.Path, "/api/status") {
			return
		}
		require.Equal(t, "Bearer user-secret", r.Header.Get("Authorization"))
		require.Equal(t, "7", r.Header.Get("New-Api-User"))
		for _, name := range []string{"Authorization", "New-Api-User"} {
			count := 0
			for key, values := range r.Header {
				if strings.EqualFold(key, name) {
					count += len(values)
				}
			}
			require.Equal(t, 1, count, name)
		}
		for key := range r.Header {
			require.False(t, strings.EqualFold(key, "Cookie"))
		}
	}}
	h.bodies["GET /tenant/api/user/self/groups"] = `{"success":true,"data":{"vip":{"ratio":0.5}}}`
	s := newUpstreamBillingProbeTestService(nil, h, nil)
	result, e := s.fetchNewAPI(context.Background(), a, "https://example.com/tenant", 7, "user-secret")
	require.NoError(t, e)
	require.Equal(t, 2.5, result.wallet)
	matched := matchNewAPITokens(a, result.tokens)
	require.Len(t, matched, 1)
	require.Equal(t, int64(3), matched[0].ID)
	snapshot := newAPISnapshot(a, matched[0], result, 30, time.Now())
	require.Equal(t, "ok", snapshot.Status)
	require.Equal(t, 2.5, snapshot.Balance.Data["wallet_balance"])
	_, ok := snapshot.CostMultiplierToSync()
	require.False(t, ok)
	result.ratios = map[string]float64{}
	snapshot = newAPISnapshot(a, matched[0], result, 30, time.Now())
	require.Equal(t, "unsupported", snapshot.Status)
	require.Equal(t, "ok", snapshot.Balance.Status)
}
func TestNewAPIRejectsInvalidConversionIdentityAndPagination(t *testing.T) {
	a := &Account{ID: 1, Credentials: map[string]any{}}
	for _, tt := range []struct{ name, status, user, tokens string }{{"no_conversion", `{}`, `{"id":7,"quota":5}`, `[]`}, {"zero_conversion", `{"quota_per_unit":0}`, `{"id":7,"quota":5}`, `[]`}, {"identity", `{"quota_per_unit":1}`, `{"id":8,"quota":5}`, `[]`}, {"truncated_inventory", `{"quota_per_unit":1}`, `{"id":7,"quota":5}`, `{"items":[],"total":1,"p":0,"page_size":100}`}} {
		t.Run(tt.name, func(t *testing.T) {
			h := &newAPIHTTP{bodies: map[string]string{"GET /api/status": `{"success":true,"data":` + tt.status + `}`, "GET /api/user/self": `{"success":true,"data":` + tt.user + `}`, "GET /api/pricing": `{"success":true,"group_ratio":{}}`, "GET /api/token/?p=0&page_size=100": `{"success":true,"data":` + tt.tokens + `}`}}
			s := newUpstreamBillingProbeTestService(nil, h, nil)
			_, e := s.fetchNewAPI(context.Background(), a, "https://example.com", 7, "secret-do-not-leak")
			require.Error(t, e)
			require.NotContains(t, e.Error(), "secret-do-not-leak")
		})
	}
}

func TestNewAPIOfficialOneBasedPageEnvelope(t *testing.T) {
	a := &Account{ID: 1, Credentials: map[string]any{}}
	h := &newAPIHTTP{bodies: map[string]string{"GET /api/status": `{"success":true,"data":{"quota_per_unit":1}}`, "GET /api/user/self": `{"success":true,"data":{"id":7,"quota":5}}`, "GET /api/pricing": `{"success":true,"group_ratio":{"vip":0.2}}`, "GET /api/token/?p=0&page_size=100": `{"success":true,"data":{"items":[{"id":3,"key":"abcd**********wxyz","group":"vip"}],"total":1,"page":1,"page_size":100}}`}}
	s := newUpstreamBillingProbeTestService(nil, h, nil)
	d, e := s.fetchNewAPI(context.Background(), a, "https://example.com", 7, "secret")
	require.NoError(t, e)
	require.Len(t, d.tokens, 1)
}
func TestNewAPISnapshotRequiresFixedMatchingGroup(t *testing.T) {
	now := time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name     string
		token    string
		rate     float64
		admitted bool
	}{
		{"legacy fixed group", `{"group":"vip"}`, 0.5, true},
		{"conflicting billing boundary", `{"group":"vip","billing_group_id":"other"}`, 0.5, false},
		{"matching billing boundary", `{"group":"vip","billing_group_id":"vip"}`, 0.5, true},
		{"explicit matching route", `{"group":"vip","route_groups":["vip"]}`, 0.5, true},
		{"different single route", `{"group":"vip","route_groups":["default"]}`, 0.5, false},
		{"auto route", `{"group":"vip","route_groups":["auto"]}`, 0.5, false},
		{"empty route", `{"group":"vip","route_groups":[""]}`, 0.5, false},
		{"route whitespace is not equivalent", `{"group":"vip","route_groups":[" vip "]}`, 0.5, false},
		{"multiple routes without retry", `{"group":"vip","route_groups":["vip","default"]}`, 0.5, false},
		{"duplicate routes", `{"group":"vip","route_groups":["vip","vip"]}`, 0.5, false},
		{"cross group retry alone", `{"group":"vip","cross_group_retry":true}`, 0.5, false},
		{"cross group retry with matching route", `{"group":"vip","cross_group_retry":true,"route_groups":["vip"]}`, 0.5, false},
		{"empty declared group", `{"group":""}`, 0.5, false},
		{"auto declared group", `{"group":"auto"}`, 0.5, false},
		{"free group remains displayable", `{"group":"vip"}`, 0, true},
		{"negative rate", `{"group":"vip"}`, -0.5, false},
		{"nan rate", `{"group":"vip"}`, math.NaN(), false},
		{"infinite rate", `{"group":"vip"}`, math.Inf(1), false},
		{"excessive rate", `{"group":"vip"}`, 1000001, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var token NewAPIToken
			require.NoError(t, json.Unmarshal([]byte(tt.token), &token))
			token.ID = 3
			snap := newAPISnapshot(nil, token, &newAPIData{wallet: 2.5, ratios: map[string]float64{token.Group: tt.rate}}, 30, now)
			require.Equal(t, UpstreamBillingProbeStatusOK, snap.Balance.Status)
			require.Equal(t, 2.5, snap.Balance.Data["wallet_balance"])
			require.Equal(t, "group", snap.Data["billing_scope"])
			require.GreaterOrEqual(t, snap.NextProbeAt.Sub(now), 25*time.Minute)
			require.LessOrEqual(t, snap.NextProbeAt.Sub(now), 35*time.Minute)
			_, canSync := snap.CostMultiplierToSync()
			require.False(t, canSync, "group declarations never become token rate sync evidence")
			if tt.admitted {
				require.Equal(t, UpstreamBillingProbeStatusOK, snap.Status)
				require.Empty(t, snap.LastError)
				require.Equal(t, tt.rate, snap.Data["resolved_rate_multiplier"])
				require.Equal(t, now, *snap.ReceivedAt)
				require.Equal(t, now.Add(time.Hour), *snap.FreshUntil)
			} else {
				require.Equal(t, UpstreamBillingProbeStatusUnsupported, snap.Status)
				require.Equal(t, "unsupported_group", snap.LastError)
				require.NotContains(t, snap.Data, "resolved_rate_multiplier")
				require.NotContains(t, snap.Data, "effective_rate_multiplier")
				require.Nil(t, snap.ReceivedAt)
				require.Nil(t, snap.FreshUntil)
			}
		})
	}
}
func TestNewAPIOlderArrayInventoryDoesNotStopOnShortPage(t *testing.T) {
	a := &Account{ID: 1, Credentials: map[string]any{}}
	h := &newAPIHTTP{bodies: map[string]string{"GET /api/status": `{"success":true,"data":{"quota_per_unit":1}}`, "GET /api/user/self": `{"success":true,"data":{"id":7,"quota":5}}`, "GET /api/pricing": `{"success":true,"group_ratio":{}}`, "GET /api/token/?p=0&page_size=100": `{"success":true,"data":[{"id":3,"key":"first","group":"vip"}]}`, "GET /api/token/?p=1&page_size=100": `{"success":true,"data":[{"id":4,"key":"second","group":"vip"}]}`, "GET /api/token/?p=2&page_size=100": `{"success":true,"data":[]}`}}
	d, e := newUpstreamBillingProbeTestService(nil, h, nil).fetchNewAPI(context.Background(), a, "https://example.com", 7, "secret")
	require.NoError(t, e)
	require.Len(t, d.tokens, 2)
}
func TestNewAPIPricingFailureCompatibility(t *testing.T) {
	now := time.Date(2026, 11, 14, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		code   int
		header string
		wait   bool
	}{
		{"missing", 404, "", false},
		{"method unsupported", 405, "", false},
		{"gateway failure", 502, "", false},
		{"service failure without wait", 503, "", false},
		{"zero wait", 503, "0", false},
		{"negative wait", 503, "-1", false},
		{"invalid wait", 503, "later", false},
		{"expired wait", 503, now.Add(-time.Minute).Format(http.TimeFormat), false},
		{"explicit wait", 503, "14400", true},
		{"date wait", 503, now.Add(time.Hour).Format(http.TimeFormat), true},
		{"rate limit without header", 429, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, upstream, accounts := newAPIConfigFixture()
			s.now = func() time.Time { return now }
			upstream.statusCodes = map[string]int{"GET /api/pricing": tc.code}
			upstream.headers = map[string]http.Header{"GET /api/pricing": {"Retry-After": []string{tc.header}}}
			var requests []string
			upstream.check = func(req *http.Request) { requests = append(requests, req.Method+" "+req.URL.RequestURI()) }
			data, err := s.fetchNewAPI(t.Context(), accounts.accounts[1], "https://example.com", 7, "fixture-secret")
			if tc.wait {
				require.ErrorIs(t, err, newAPIError("http_error"))
				require.Nil(t, data)
				require.Len(t, requests, 3)
			} else {
				require.NoError(t, err)
				require.Equal(t, 2.5, data.wallet)
				require.Equal(t, 0.5, data.ratios["vip"], "authenticated personal group price remains independent from an unsupported public catalog")
				require.Len(t, data.tokens, 1)
				require.Len(t, requests, 5)
			}
		})
	}
}

func TestNewAPICostSyncRejectsGroupScopeEvenWithoutProvider(t *testing.T) {
	snap := &UpstreamBillingProbeSnapshot{Status: UpstreamBillingProbeStatusOK, LastAttemptAt: time.Now(), Data: map[string]any{"billing_scope": "group", "resolved_rate_multiplier": 0.5, "effective_rate_multiplier": 0.5, "peak_rate_enabled": false}}
	_, ok := snap.CostMultiplierToSync()
	require.False(t, ok)
}

func TestNewAPIPersonalGroupQuoteDoesNotTrustPublicPricing(t *testing.T) {
	for _, tc := range []struct {
		name, groups string
		want         *float64
	}{
		{"personal discount", `{"success":true,"data":{"vip":{"ratio":0.08,"desc":"private"}}}`, probeFloat(0.08)},
		{"confirmed free", `{"success":true,"data":{"vip":{"ratio":0}}}`, probeFloat(0)},
		{"missing groups endpoint", ``, nil},
		{"missing group", `{"success":true,"data":{"other":{"ratio":0.02}}}`, nil},
		{"null ratio", `{"success":true,"data":{"vip":{"ratio":null}}}`, nil},
		{"string ratio", `{"success":true,"data":{"vip":{"ratio":"0.08"}}}`, nil},
		{"duplicate selected group", `{"success":true,"data":{"vip":{"ratio":0.08},"vip":{"ratio":0.01}}}`, nil},
		{"duplicate ratio", `{"success":true,"data":{"vip":{"ratio":0.08,"ratio":0.01}}}`, nil},
		{"negative ratio", `{"success":true,"data":{"vip":{"ratio":-1}}}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, upstream, accounts := newAPIConfigFixture()
			upstream.bodies["GET /api/pricing"] = `{"success":true,"group_ratio":{"vip":0.2}}`
			delete(upstream.bodies, "GET /api/user/self/groups")
			if tc.groups != "" {
				upstream.bodies["GET /api/user/self/groups"] = tc.groups
			}
			d, err := s.fetchNewAPI(t.Context(), accounts.accounts[1], "https://example.com", 7, "fixture-secret")
			require.NoError(t, err)
			snap := newAPISnapshot(accounts.accounts[1], d.tokens[0], d, 30, time.Now())
			require.Equal(t, 0.2, snap.Data["public_group_rate_multiplier"])
			require.Equal(t, "ok", snap.Balance.Status)
			if tc.want == nil {
				require.Equal(t, "unsupported", snap.Status)
				require.NotContains(t, snap.Data, "resolved_rate_multiplier")
				require.Equal(t, "unconfirmed", snap.Data["group_rate_source"])
			} else {
				require.Equal(t, "ok", snap.Status)
				require.Equal(t, *tc.want, snap.Data["resolved_rate_multiplier"])
				require.Equal(t, "user_groups", snap.Data["group_rate_source"])
			}
		})
	}
}

func probeFloat(value float64) *float64 { return &value }

func TestNewAPIPersonalGroupsAliasWaitAndRecovery(t *testing.T) {
	s, _, upstream, accounts := newAPIConfigFixture()
	delete(upstream.bodies, "GET /api/user/self/groups")
	upstream.bodies["GET /api/user/groups"] = `{"success":true,"data":{"vip":{"ratio":0.08}}}`
	data, err := s.fetchNewAPI(t.Context(), accounts.accounts[1], "https://example.com", 7, "fixture-secret")
	require.NoError(t, err)
	require.Equal(t, 0.08, data.ratios["vip"])
	for _, path := range []string{"GET /api/user/self/groups", "GET /api/user/groups"} {
		t.Run(path, func(t *testing.T) {
			upstream.statusCodes = map[string]int{path: 429}
			var requests []string
			upstream.check = func(req *http.Request) { requests = append(requests, req.Method+" "+req.URL.Path) }
			data, err := s.fetchNewAPI(t.Context(), accounts.accounts[1], "https://example.com", 7, "fixture-secret")
			require.Error(t, err)
			require.Nil(t, data)
			require.NotContains(t, requests, "GET /api/token/")
			require.Equal(t, path, requests[len(requests)-1])
			upstream.statusCodes = nil
			upstream.check = nil
			data, err = s.fetchNewAPI(t.Context(), accounts.accounts[1], "https://example.com", 7, "fixture-secret")
			require.NoError(t, err)
			require.Equal(t, 0.08, data.ratios["vip"])
		})
	}
}

func TestNewAPILegacyPublicQuoteDoesNotRetainPriceEligibility(t *testing.T) {
	now := time.Now().UTC()
	body := newAPIPricingApplicabilityFixture(t, now)
	data := map[string]any{"provider": "new_api", "object": "new_api.group_billing", "billing_scope": "group", "resolved_rate_multiplier": 0.5, "peak_rate_enabled": false}
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	applyNewAPIBillingApplicability(data, raw, "vip", 0.5, now)
	_, ok := upstreamBillingRateAt(data, now)
	require.False(t, ok, "legacy source-less group snapshots must not regain strict eligibility")
	data["group_rate_source"] = "unconfirmed"
	_, ok = upstreamBillingRateAt(data, now)
	require.False(t, ok)
	data["group_rate_source"] = "user_groups"
	_, ok = upstreamBillingRateAt(data, now)
	require.True(t, ok)
}
