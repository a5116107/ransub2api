package service

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUpstreamRequestIDFromHeaders_UnconfiguredAccountRecordsNothing(t *testing.T) {
	h := http.Header{}
	h.Set("X-Client-Request-ID", "sub2api-client")
	h.Set("X-Request-ID", "sub2api-local")
	h.Set("X-Oneapi-Request-Id", "oneapi-1")
	h.Set("Request-Id", "req_official")
	h.Set("xai-request-id", "xai-1")
	h.Set("x-goog-request-id", "goog-1")

	require.Equal(t, "", UpstreamRequestIDFromHeaders(nil, h))
	for _, platform := range []string{PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity, PlatformGrok} {
		require.Equal(t, "", UpstreamRequestIDFromHeaders(&Account{Platform: platform}, h), platform)
	}
	blank := &Account{Platform: PlatformOpenAI, Extra: map[string]any{AccountExtraUpstreamRequestIDHeader: "   "}}
	require.Equal(t, "", UpstreamRequestIDFromHeaders(blank, h))
}

func TestUpstreamRequestIDFromHeaders_ReadsOnlyConfiguredHeader(t *testing.T) {
	account := &Account{
		Platform: PlatformOpenAI,
		Extra:    map[string]any{AccountExtraUpstreamRequestIDHeader: " x-oneapi-request-id "},
	}
	h := http.Header{}
	h.Set("X-Request-ID", "passthrough-from-real-upstream")
	require.Equal(t, "", UpstreamRequestIDFromHeaders(account, h))

	h.Set("X-Oneapi-Request-Id", " oneapi-2 ")
	require.Equal(t, "oneapi-2", UpstreamRequestIDFromHeaders(account, h))
	require.Equal(t, "", UpstreamRequestIDFromHeaders(account, nil))

	official := &Account{Platform: PlatformAnthropic, Extra: map[string]any{AccountExtraUpstreamRequestIDHeader: "request-id"}}
	only := http.Header{}
	only.Set("Request-Id", "req_official")
	require.Equal(t, "req_official", UpstreamRequestIDFromHeaders(official, only))
}

func TestUsageUpstreamRequestIDPtr(t *testing.T) {
	account := &Account{Extra: map[string]any{AccountExtraUpstreamRequestIDHeader: "X-Request-ID"}}
	h := http.Header{}
	h.Set("X-Request-ID", strings.Repeat("a", 200))
	require.Nil(t, usageUpstreamRequestIDPtr(account, h, true))
	require.Nil(t, usageUpstreamRequestIDPtr(account, http.Header{}, false))
	require.Nil(t, usageUpstreamRequestIDPtr(nil, h, false))
	require.Nil(t, usageUpstreamRequestIDPtr(&Account{}, h, false))

	got := usageUpstreamRequestIDPtr(account, h, false)
	require.NotNil(t, got)
	require.Len(t, *got, maxUsageUpstreamRequestIDLen)
}

func TestImportedSub2APIUsageReadsOnlyDirectReceiptID(t *testing.T) {
	a := &Account{Type: AccountTypeAPIKey, Extra: map[string]any{"provider_binding": map[string]any{"site_type": "sub2api"}}}
	h := http.Header{}
	h.Set("X-Request-Id", "vendor-trace")
	require.Nil(t, usageUpstreamRequestIDPtr(a, h, false))
	h.Set(ProviderUsageIDHeader, "client:fixture-id")
	require.Equal(t, "client:fixture-id", *usageUpstreamRequestIDPtr(a, h, false))
	require.Nil(t, usageUpstreamRequestIDPtr(a, h, true))
	h.Add(ProviderUsageIDHeader, "different")
	require.Nil(t, usageUpstreamRequestIDPtr(a, h, false))
	a.Extra[AccountExtraUpstreamRequestIDHeader] = strings.ToLower(ProviderUsageIDHeader)
	require.Nil(t, usageUpstreamRequestIDPtr(a, h, false), "explicitly naming the same header cannot select its first value")
	h.Set(ProviderUsageIDHeader, "first,second")
	require.Nil(t, usageUpstreamRequestIDPtr(a, h, false))
	delete(a.Extra, AccountExtraUpstreamRequestIDHeader)
	require.Nil(t, usageUpstreamRequestIDPtr(a, h, false))
	h.Set(ProviderUsageIDHeader, strings.Repeat("x", 129))
	require.Nil(t, usageUpstreamRequestIDPtr(a, h, false))
	a.Extra[AccountExtraUpstreamRequestIDHeader] = "X-Request-Id"
	require.Equal(t, "vendor-trace", *usageUpstreamRequestIDPtr(a, h, false))
	delete(a.Extra, AccountExtraUpstreamRequestIDHeader)
	a.Extra["provider_binding"] = map[string]any{"site_type": "newapi"}
	require.Nil(t, usageUpstreamRequestIDPtr(a, h, false))
}

func TestImportedNewAPIUsageReadsOnlyDirectRequestID(t *testing.T) {
	account := &Account{Type: AccountTypeAPIKey, Extra: map[string]any{"provider_binding": map[string]any{"site_type": "newapi"}}}
	const receiptHeader = "X-Oneapi-Request-Id"
	h := http.Header{}
	h.Set(ProviderUsageIDHeader, "client:other-site")
	h.Set("X-Request-Id", "vendor-trace")
	require.Nil(t, usageUpstreamRequestIDPtr(account, h, false))

	for _, tc := range []struct {
		name   string
		values []string
	}{
		{"duplicate", []string{"one", "one"}},
		{"folded", []string{"one,two"}},
		{"oversize", []string{strings.Repeat("a", maxUsageUpstreamRequestIDLen+1)}},
		{"invalid utf8", []string{"one\xff"}},
		{"empty", []string{""}},
		{"whitespace", []string{" one"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h[http.CanonicalHeaderKey(receiptHeader)] = tc.values
			require.Nil(t, usageUpstreamRequestIDPtr(account, h, false))
		})
	}

	h.Set(receiptHeader, "20261211124500123fixture")
	require.Equal(t, "20261211124500123fixture", UpstreamRequestIDFromHeaders(account, h))
	require.Equal(t, new("20261211124500123fixture"), usageUpstreamRequestIDPtr(account, h, false))
	require.Nil(t, usageUpstreamRequestIDPtr(account, h, true))

	account.Extra[AccountExtraUpstreamRequestIDHeader] = " x-request-id "
	require.Equal(t, new("vendor-trace"), usageUpstreamRequestIDPtr(account, h, false))
	h.Add("X-Request-Id", "second")
	require.Nil(t, usageUpstreamRequestIDPtr(account, h, false))
	h.Del("X-Request-Id")
	require.Nil(t, usageUpstreamRequestIDPtr(account, h, false), "a missing override must not fall back")
	delete(account.Extra, AccountExtraUpstreamRequestIDHeader)
	account.Type = AccountTypeOAuth
	require.Nil(t, usageUpstreamRequestIDPtr(account, h, false))
	account.Type = AccountTypeAPIKey
	delete(account.Extra, "provider_binding")
	h.Del(ProviderUsageIDHeader)
	require.Nil(t, usageUpstreamRequestIDPtr(account, h, false))
}

func TestAuthorizedNewAPIUsageReadsDirectRequestID(t *testing.T) {
	account := &Account{Type: AccountTypeAPIKey, Extra: map[string]any{UpstreamBillingProviderExtraKey: "new_api"}}
	h := http.Header{}
	h.Set("X-Oneapi-Request-Id", "oneapi-authorized")
	h.Set(ProviderUsageIDHeader, "client:other-provider")
	require.Equal(t, new("oneapi-authorized"), usageUpstreamRequestIDPtr(account, h, false))

	account.Extra[AccountExtraUpstreamRequestIDHeader] = "X-Custom-Receipt"
	h.Set("X-Custom-Receipt", "explicit")
	require.Equal(t, new("explicit"), usageUpstreamRequestIDPtr(account, h, false))
	delete(account.Extra, AccountExtraUpstreamRequestIDHeader)

	// The authorization marker is removed by the repository when the binding
	// or account identity changes. Preserve the unconfigured key contract.
	delete(account.Extra, UpstreamBillingProviderExtraKey)
	require.Equal(t, "client:other-provider", UpstreamRequestIDFromHeaders(account, h))
	h.Del(ProviderUsageIDHeader)
	require.Nil(t, usageUpstreamRequestIDPtr(account, h, false))
}

func TestHandEnteredAPIKeyReadsDirectUsageIdentifier(t *testing.T) {
	a := &Account{Type: AccountTypeAPIKey}
	h := http.Header{}
	h.Set("X-Request-Id", "trace-not-a-bill")
	require.Nil(t, usageUpstreamRequestIDPtr(a, h, false))
	h.Set(ProviderUsageIDHeader, "client:manual-fixture")
	require.Equal(t, "client:manual-fixture", *usageUpstreamRequestIDPtr(a, h, false))
	require.Nil(t, usageUpstreamRequestIDPtr(a, h, true))
	for _, values := range [][]string{{"one", "two"}, {"one,two"}, {" leading-space"}, {strings.Repeat("x", 125)}} {
		h[http.CanonicalHeaderKey(ProviderUsageIDHeader)] = values
		require.Nil(t, usageUpstreamRequestIDPtr(a, h, false))
	}
	a.Extra = map[string]any{AccountExtraUpstreamRequestIDHeader: "X-Request-Id"}
	require.Equal(t, "trace-not-a-bill", *usageUpstreamRequestIDPtr(a, h, false))
}

func TestValidateUpstreamRequestIDHeaderExtra(t *testing.T) {
	require.NoError(t, ValidateUpstreamRequestIDHeaderExtra(nil))
	require.NoError(t, ValidateUpstreamRequestIDHeaderExtra(map[string]any{}))

	blank := map[string]any{AccountExtraUpstreamRequestIDHeader: "   "}
	require.NoError(t, ValidateUpstreamRequestIDHeaderExtra(blank))
	_, present := blank[AccountExtraUpstreamRequestIDHeader]
	require.False(t, present, "blank header name must be removed")

	valid := map[string]any{AccountExtraUpstreamRequestIDHeader: " X-Oneapi-Request-Id "}
	require.NoError(t, ValidateUpstreamRequestIDHeaderExtra(valid))
	require.Equal(t, "X-Oneapi-Request-Id", valid[AccountExtraUpstreamRequestIDHeader])

	require.Error(t, ValidateUpstreamRequestIDHeaderExtra(map[string]any{AccountExtraUpstreamRequestIDHeader: 1}))
	require.Error(t, ValidateUpstreamRequestIDHeaderExtra(map[string]any{AccountExtraUpstreamRequestIDHeader: "X Request Id"}))
	require.Error(t, ValidateUpstreamRequestIDHeaderExtra(map[string]any{AccountExtraUpstreamRequestIDHeader: "X-Request-Id:"}))
	require.Error(t, ValidateUpstreamRequestIDHeaderExtra(map[string]any{AccountExtraUpstreamRequestIDHeader: strings.Repeat("x", 65)}))
}
