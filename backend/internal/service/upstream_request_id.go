package service

import (
	"net/http"
	"strings"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"golang.org/x/net/http/httpguts"
)

// AccountExtraUpstreamRequestIDHeader 是账户 extra 中的键，值为直接上游声明请求标识的响应头名。
// 未指定时使用已识别站点的专用标识头。
const AccountExtraUpstreamRequestIDHeader = "upstream_request_id_header"

// ProviderUsageIDHeader advertises a correlation key for ordinary HTTP usage, not
// evidence that a usage record exists or that any money moved.
const ProviderUsageIDHeader = "X-Sub2api-Usage-Id"

func ClientUsageRequestID(id string) string { return "client:" + strings.TrimSpace(id) }

const (
	maxUpstreamRequestIDHeaderNameLen = 64
	newAPIRequestIDHeader             = "X-Oneapi-Request-Id"
	// maxUsageUpstreamRequestIDLen 与 usage_logs.upstream_request_id VARCHAR(128) 对齐。
	maxUsageUpstreamRequestIDLen = 128
)

// UpstreamRequestIDFromHeaders reads the direct upstream's configured or
// site-specific response header. The identifier is only a lookup key.
func UpstreamRequestIDFromHeaders(account *Account, h http.Header) string {
	if account == nil || len(h) == 0 {
		return ""
	}
	name := strings.TrimSpace(account.GetExtraString(AccountExtraUpstreamRequestIDHeader))
	var defaultHeader string
	if account.Type == AccountTypeAPIKey {
		rawBinding, bound := account.Extra["provider_binding"]
		binding, _ := rawBinding.(map[string]any)
		switch {
		case account.Extra[UpstreamBillingProviderExtraKey] == "new_api" || binding["site_type"] == "newapi":
			defaultHeader = newAPIRequestIDHeader
		case binding["site_type"] == "sub2api" || !bound:
			defaultHeader = ProviderUsageIDHeader
		}
	}
	if defaultHeader != "" {
		if name == "" {
			name = defaultHeader
		}
		values := h.Values(name)
		// Reject duplicates, including values folded by a proxy. Keep exact IDs
		// for reconciliation and reject any possible truncated prefix.
		if len(values) != 1 || !utf8.ValidString(values[0]) || !ProviderProfitRequestIDUsable(values[0]) {
			return ""
		}
		return values[0]
	}
	if name == "" {
		return ""
	}
	return strings.TrimSpace(h.Get(name))
}

// usageUpstreamRequestIDPtr builds the existing usage-log field. WebSocket
// turns have their own identifiers and omit the HTTP receipt.
func usageUpstreamRequestIDPtr(account *Account, h http.Header, wsMode bool) *string {
	if wsMode {
		return nil
	}
	id := UpstreamRequestIDFromHeaders(account, h)
	if id == "" {
		return nil
	}
	if len(id) > maxUsageUpstreamRequestIDLen {
		id = id[:maxUsageUpstreamRequestIDLen]
		for len(id) > 0 && !utf8.ValidString(id) {
			id = id[:len(id)-1]
		}
	}
	if id == "" {
		return nil
	}
	return &id
}

// ValidateUpstreamRequestIDHeaderExtra 校验并规范化 extra 中的上游请求标识头名：
// 必须是合法的 HTTP 头字段名且不超过 64 字节；空白值视为未指定并从 extra 中移除。
func ValidateUpstreamRequestIDHeaderExtra(extra map[string]any) error {
	if extra == nil {
		return nil
	}
	raw, ok := extra[AccountExtraUpstreamRequestIDHeader]
	if !ok || raw == nil {
		return nil
	}
	name, ok := raw.(string)
	if !ok {
		return infraerrors.BadRequest("INVALID_UPSTREAM_REQUEST_ID_HEADER",
			"upstream_request_id_header must be a string")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		delete(extra, AccountExtraUpstreamRequestIDHeader)
		return nil
	}
	if len(name) > maxUpstreamRequestIDHeaderNameLen || !httpguts.ValidHeaderFieldName(name) {
		return infraerrors.BadRequest("INVALID_UPSTREAM_REQUEST_ID_HEADER",
			"upstream_request_id_header must be a valid HTTP header name of at most 64 bytes")
	}
	extra[AccountExtraUpstreamRequestIDHeader] = name
	return nil
}
