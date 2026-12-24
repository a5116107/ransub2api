package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"time"

	"github.com/tidwall/gjson"
)

const upstreamBillingApplicabilityKey = "rate_applicability"

func parseUpstreamBillingApplicabilityResponse(body []byte, data map[string]any, observedAt time.Time) {
	value := gjson.GetBytes(body, upstreamBillingApplicabilityKey)
	if !value.Exists() {
		return
	}
	// Explicit null, conflicting duplicate envelope fields and malformed
	// declarations remain distinct from a supplier with no such contract.
	data[upstreamBillingApplicabilityKey] = nil
	if _, valid := availabilityJSONObject(gjson.ParseBytes(body)); valid {
		declaration := decodeUpstreamBillingApplicability([]byte(value.Raw), observedAt)
		if declaration != nil {
			// Conclusions are generated once when observing the declaration,
			// not O(entries²) on every request that consumes the snapshot.
			declaration.setConclusions(observedAt)
		}
		data[upstreamBillingApplicabilityKey] = declaration
	}
}

func (d *upstreamBillingApplicability) setConclusions(at time.Time) {
	for i := range d.Entries {
		entry := &d.Entries[i]
		scope := entry.scope()
		entry.Conclusion = d.verdict(&scope, at)
	}
}

// Applicability is a supplier declaration, not independent proof of the billed
// amount or model identity. Exact wire scopes never inherit another entry.
type upstreamBillingApplicability struct {
	SchemaVersion int                                 `json:"schema_version"`
	Source        string                              `json:"source"`
	SourceVersion string                              `json:"source_version"`
	ObservedAt    time.Time                           `json:"observed_at"`
	ExpiresAt     time.Time                           `json:"expires_at"`
	Entries       []upstreamBillingApplicabilityEntry `json:"entries"`
}

type upstreamBillingApplicabilityEntry struct {
	Model                   string                         `json:"model"`
	Protocol                string                         `json:"protocol"`
	ServiceTier             string                         `json:"service_tier"`
	ReasoningEffort         string                         `json:"reasoning_effort"`
	ReasoningSummary        string                         `json:"reasoning_summary,omitempty"`
	IncludeEncryptedContent bool                           `json:"include_encrypted_content,omitempty"`
	TextVerbosity           string                         `json:"text_verbosity,omitempty"`
	ThinkingMode            string                         `json:"thinking_mode,omitempty"`
	ThinkingBudget          int64                          `json:"thinking_budget,omitempty"`
	ProtocolOptions         string                         `json:"protocol_options,omitempty"`
	Speed                   string                         `json:"speed,omitempty"`
	Capability              string                         `json:"capability,omitempty"`
	Context                 string                         `json:"context"`
	GroupRateApplies        *bool                          `json:"group_rate_applies"`
	Conclusion              string                         `json:"conclusion"`
	PriceReference          *upstreamBillingPriceReference `json:"price_reference,omitempty"`
}

func decodeUpstreamBillingApplicability(raw []byte, observedAt time.Time) *upstreamBillingApplicability {
	var declaration upstreamBillingApplicability
	value := gjson.ParseBytes(raw)
	if !gjson.ValidBytes(raw) || !decodeBillingApplicabilityFields(value, &declaration,
		"schema_version", "source_version", "observed_at", "expires_at") || (declaration.SchemaVersion < 1 || declaration.SchemaVersion > 7) ||
		!billingDeclarationToken(declaration.SourceVersion, 128) || !declaration.ObservedAt.Equal(observedAt) ||
		!declaration.ExpiresAt.After(observedAt) || declaration.ExpiresAt.Sub(observedAt) > 24*time.Hour {
		return nil
	}
	entries := value.Get("entries")
	if !entries.IsArray() || len(entries.Array()) == 0 || len(entries.Array()) > 128 {
		return nil
	}
	for _, rawEntry := range entries.Array() {
		var entry upstreamBillingApplicabilityEntry
		if !decodeBillingApplicabilityFields(rawEntry, &entry, "model", "protocol", "service_tier", "reasoning_effort", "reasoning_summary", "include_encrypted_content", "text_verbosity", "capability", "context", "group_rate_applies", "thinking_mode", "thinking_budget", "protocol_options", "speed") ||
			!billingDeclarationToken(entry.Model, 200) || !billingDeclarationToken(entry.Protocol, 64) ||
			!billingDeclarationToken(entry.ServiceTier, 64) || !billingDeclarationToken(entry.ReasoningEffort, 64) ||
			!billingDeclarationToken(entry.Context, 64) {
			return nil
		}
		if capability := rawEntry.Get("capability"); declaration.SchemaVersion >= 4 {
			if capability.Type != gjson.String || (entry.Capability != "text" && entry.Capability != "client_function") ||
				entry.Capability == "client_function" && entry.Protocol != "responses_http" && entry.Protocol != "responses_ws_v2" {
				return nil
			}
		} else if capability.Exists() {
			return nil // An old version must never silently discard a capability.
		}
		native := rawEntry.Get("thinking_mode").Exists() || rawEntry.Get("thinking_budget").Exists() || rawEntry.Get("protocol_options").Exists()
		gemini := entry.Protocol == "gemini_http"
		if native && (declaration.SchemaVersion < 5 || entry.Protocol != "messages_http" && !gemini) || gemini && declaration.SchemaVersion < 7 {
			return nil // Older contracts must not silently discard native dimensions.
		}
		if speed := rawEntry.Get("speed"); speed.Exists() && (declaration.SchemaVersion < 6 || entry.Protocol != "messages_http" || speed.Type != gjson.String || entry.Speed != "fast" && entry.Speed != "standard") {
			return nil // Old readers must reject the version rather than drop speed.
		}
		if declaration.SchemaVersion >= 5 && entry.Protocol == "messages_http" || gemini {
			if mode := rawEntry.Get("thinking_mode"); mode.Exists() && mode.Type != gjson.String {
				return nil
			}
			if budget := rawEntry.Get("thinking_budget"); budget.Exists() && budget.Type != gjson.Number {
				return nil
			}
			if !billingApplicabilityScopeShapeKnown(entry.scope()) {
				return nil
			}
		}
		if _, valid := availabilityResponsesReasoningSummary(rawEntry.Get("reasoning_summary")); !valid {
			return nil
		}
		if encrypted := rawEntry.Get("include_encrypted_content"); encrypted.Exists() && encrypted.Type != gjson.True && encrypted.Type != gjson.False {
			return nil
		}
		if entry.ReasoningSummary != "" || entry.IncludeEncryptedContent {
			// V1 readers discard new fields. V2 makes them reject the whole
			// declaration instead of silently authorizing a different scope.
			if declaration.SchemaVersion < 2 || (entry.Protocol != "responses_http" && entry.Protocol != "responses_ws_v2") {
				return nil
			}
		}
		if verbosity := rawEntry.Get("text_verbosity"); verbosity.Exists() {
			if _, valid := availabilityOption(verbosity, "low", "medium", "high"); !valid || declaration.SchemaVersion < 3 ||
				(entry.Protocol != "responses_http" && entry.Protocol != "responses_ws_v2") {
				return nil
			}
		}
		if reference := rawEntry.Get("price_reference"); reference.Exists() {
			entry.PriceReference = decodeUpstreamBillingPriceReference(reference)
		}
		declaration.Entries = append(declaration.Entries, entry)
	}
	// Source is assigned locally; never persist an arbitrary supplier URL,
	// credential or unrecognized extra field from the response.
	declaration.Source = "sub2api.key_billing"
	return &declaration
}

// Select exact case-sensitive wire names before Go's case-insensitive struct
// decoder sees them. A differently cased alias must not override a canonical
// scope, boolean or version; unknown fields and supplied conclusions are dropped.
func decodeBillingApplicabilityFields(value gjson.Result, target any, names ...string) bool {
	fields, valid := availabilityJSONObject(value)
	if !valid {
		return false
	}
	selected := make(map[string]json.RawMessage, len(names))
	for _, name := range names {
		if field, present := fields[name]; present {
			selected[name] = json.RawMessage(field.Raw)
		}
	}
	raw, err := json.Marshal(selected)
	return err == nil && json.Unmarshal(raw, target) == nil
}

func billingDeclarationToken(value string, limit int) bool {
	if value == "" || len(value) > limit {
		return false
	}
	for _, r := range value {
		if r <= ' ' || r > '~' || r == '*' {
			return false
		}
	}
	return true
}

func upstreamBillingApplicabilityFromData(data map[string]any) (*upstreamBillingApplicability, bool) {
	value, present := data[upstreamBillingApplicabilityKey]
	if !present {
		return nil, false
	}
	raw, err := json.Marshal(value)
	observed, _ := data["observed_at"].(string)
	at, parseErr := time.Parse(time.RFC3339Nano, observed)
	if err != nil || parseErr != nil {
		return nil, true
	}
	declaration := decodeUpstreamBillingApplicability(raw, at)
	if declaration != nil && data["provider"] == "new_api" && data["object"] == "new_api.group_billing" {
		declaration.Source = "new_api.pricing"
	}
	return declaration, true
}

// Unknown is scoped to the requested combination, never to an entire account.
// Context-limited declarations stay unknown until a trustworthy token/context
// classifier exists; JSON byte size is not a context-token measurement.
func (d *upstreamBillingApplicability) verdict(scope *AvailabilityRequestScope, at time.Time) string {
	if d == nil {
		return "invalid"
	}
	if at.Before(d.ObservedAt) || !at.Before(d.ExpiresAt) {
		return "expired"
	}
	if scope == nil || (scope.Capability != "text" && scope.Capability != "client_function") {
		return "unknown"
	}
	if scope.Protocol == "messages_http" {
		if d.SchemaVersion < 5 || scope.Speed != "" && d.SchemaVersion < 6 || !availabilityEvidenceScopeShapeKnown(*scope) {
			return "unknown"
		}
	} else if scope.Protocol == "gemini_http" {
		if d.SchemaVersion < 7 || !availabilityGeminiEvidenceScopeShapeKnown(*scope) {
			return "unknown"
		}
	} else if scope.ThinkingMode != "" || scope.ThinkingBudget != 0 || scope.ProtocolOptions != "" || scope.Speed != "" {
		return "unknown"
	}
	verdict, matched, limitedContext := "unknown", false, false
	for _, entry := range d.Entries {
		if !entry.matchesScope(scope) {
			continue
		}
		if entry.Context != "all" {
			// A specific context exception can overlap an "all" entry. Without
			// measured context, neither may silently take precedence.
			limitedContext = true
			continue
		}
		current := "unknown"
		if entry.GroupRateApplies != nil {
			current = "excluded"
			if *entry.GroupRateApplies {
				current = "covered"
			}
		}
		if matched && current != verdict {
			return "conflict"
		}
		matched, verdict = true, current
	}
	if limitedContext {
		return "unknown"
	}
	return verdict
}

func (e upstreamBillingApplicabilityEntry) matchesScope(scope *AvailabilityRequestScope) bool {
	return scope != nil && e.Model == scope.Model && e.Protocol == scope.Protocol && e.ServiceTier == scope.ServiceTier &&
		e.ReasoningEffort == scope.ReasoningEffort && e.ReasoningSummary == scope.ReasoningSummary &&
		e.IncludeEncryptedContent == scope.IncludeEncryptedContent && e.TextVerbosity == scope.TextVerbosity && e.capability() == scope.Capability &&
		e.ThinkingMode == scope.ThinkingMode && e.ThinkingBudget == scope.ThinkingBudget && e.ProtocolOptions == scope.ProtocolOptions && e.Speed == scope.Speed
}

func (e upstreamBillingApplicabilityEntry) scope() AvailabilityRequestScope {
	scope := AvailabilityRequestScope{Version: availabilityRequestScopeVersion, Model: e.Model, Protocol: e.Protocol, Stream: e.Protocol == "responses_ws_v2",
		ServiceTier: e.ServiceTier, ReasoningEffort: e.ReasoningEffort, ReasoningSummary: e.ReasoningSummary, IncludeEncryptedContent: e.IncludeEncryptedContent,
		TextVerbosity: e.TextVerbosity, Capability: e.capability(), ThinkingMode: e.ThinkingMode, ThinkingBudget: e.ThinkingBudget, ProtocolOptions: e.ProtocolOptions, Speed: e.Speed}
	if scope.ReasoningSummary != "" || scope.IncludeEncryptedContent {
		scope.Version = availabilityResponsesOutputScopeVersion
	}
	if scope.TextVerbosity != "" {
		scope.Version = availabilityResponsesTextScopeVersion
	}
	if scope.Capability == "client_function" {
		scope.Version = availabilityClientFunctionScopeVersion
	}
	if scope.Speed != "" {
		scope.Version = availabilityMessagesSpeedScopeVersion
	}
	return scope
}

func (e upstreamBillingApplicabilityEntry) capability() string {
	if e.Capability == "" {
		return "text" // Legacy declarations remain text-only across persistence.
	}
	return e.Capability
}

func guardUpstreamBillingApplicability(account *Account, scope *AvailabilityRequestScope) error {
	if !upstreamBillingHasApplicability(account) {
		return nil // Legacy routing remains compatible, not qualified for managed supply.
	}
	if _, reason := upstreamBillingScopeVerdictAt(account, scope, time.Now()); reason != "" {
		return denyOpenAITurn(reason)
	}
	return nil
}

func upstreamBillingEvidenceRequired(account *Account) bool {
	return account != nil && (upstreamBillingRateSyncEnabled(account) || upstreamBillingHasApplicability(account))
}

func upstreamBillingHasApplicability(account *Account) bool {
	if account == nil || account.Type != AccountTypeAPIKey {
		return false
	}
	if _, present := account.Extra[UpstreamBillingManualApplicabilityExtraKey]; present && !manualApplicabilityRevoked(account.Extra) {
		return true
	}
	if upstreamBillingRateSyncEnabled(account) {
		if snapshot := decodeUpstreamBillingProbeSnapshot(account.Extra); snapshot != nil {
			_, present := snapshot.Data[upstreamBillingApplicabilityKey]
			return present
		}
	}
	return false
}

// The offline preview and final send consume one contract at one explicit
// instant. Legacy/manual routing compatibility is NOT strict scope evidence.
func upstreamBillingScopeVerdictAt(account *Account, scope *AvailabilityRequestScope, at time.Time) (string, string) {
	declaration, status, reason := upstreamBillingScopeDeclarationAt(account, at)
	if reason != "" {
		return status, reason
	}
	status = declaration.verdict(scope, at)
	if status != "covered" {
		return status, "profit_upstream_scope_" + status
	}
	return status, ""
}

func upstreamBillingScopeDeclarationAt(account *Account, at time.Time) (*upstreamBillingApplicability, string, string) {
	if account == nil || account.Type != AccountTypeAPIKey {
		return nil, "not_declared", "profit_upstream_scope_not_declared"
	}
	if _, reason := profitControlAccountRateAt(account, at); reason != "" {
		return nil, "unavailable", reason
	}
	var declaration *upstreamBillingApplicability
	present := false
	if upstreamBillingRateSyncEnabled(account) {
		if snapshot := decodeUpstreamBillingProbeSnapshot(account.Extra); snapshot != nil {
			declaration, present = upstreamBillingApplicabilityFromData(snapshot.Data)
		}
	}
	// A manual attestation fills only missing supplier support. An explicit
	// supplier exclusion, invalid declaration or expiry never falls back to it.
	if !present {
		if _, manual := account.Extra[UpstreamBillingManualApplicabilityExtraKey]; !manual || manualApplicabilityRevoked(account.Extra) {
			return nil, "not_declared", "profit_upstream_scope_not_declared"
		}
		stored, status := manualBillingApplicabilityAt(account, at)
		if status != "active" {
			return nil, status, "profit_upstream_scope_" + status
		}
		declaration = &stored.upstreamBillingApplicability
	}
	return declaration, "", ""
}

func guardUpstreamBillingHTTPApplicability(account *Account, request *http.Request) error {
	if !upstreamBillingHasApplicability(account) {
		// The native Messages builder can add a query absent from the billing
		// probe. Recognizing its URL does not extend a synced base rate to it.
		if account != nil && account.IsAnthropic() && request != nil && request.URL != nil &&
			request.URL.RawQuery == "beta=true" && upstreamBillingRateSyncEnabled(account) {
			return denyOpenAITurn(openAIProfitFilterReasonUpstreamRateUnavailable)
		}
		// Native Gemini generation has its own API path and a stricter model/scope
		// quote contract. A synchronized base multiplier alone does not price it.
		if account != nil && account.IsGemini() && upstreamBillingRateSyncEnabled(account) &&
			upstreamBillingRequestTargetConfirmed(account, request) {
			return denyOpenAITurn(openAIProfitFilterReasonUpstreamRateUnavailable)
		}
		return nil
	}
	payload, confirmed := availabilityRequestPayload(request)
	var scope *AvailabilityRequestScope
	if confirmed {
		scope = availabilityScopeForRequest(request, payload)
	}
	if scope != nil && (scope.Protocol == "messages_http" || scope.Protocol == "gemini_http") {
		proxy := ""
		if account.Proxy != nil {
			proxy = account.Proxy.URL()
		}
		// A native quote belongs to the configured key, not merely to this URL.
		// Reuse the native identity fence even when no quality gate is enabled.
		if configuredAPIKeyRouteForRequest(account, request, proxy) == nil {
			return denyOpenAITurn("account_binding_changed")
		}
	}
	return guardUpstreamBillingApplicability(account, scope)
}

func guardUpstreamBillingWSApplicability(ctx context.Context, account *Account, binding *openAIWSTurnBinding, payload any) error {
	if !gatewayProfitControlGateActive(ctx) || account == nil || account.Type != AccountTypeAPIKey || !upstreamBillingEvidenceRequired(account) {
		return nil
	}
	if !upstreamBillingHasApplicability(account) {
		return nil
	}
	var scope *AvailabilityRequestScope
	if binding != nil {
		scope = binding.availability.scope(account, payload)
	}
	return guardUpstreamBillingApplicability(account, scope)
}

// A late supplier response must not roll back an already observed declaration.
// Repository CAS independently fences concurrent probe, route and key changes.
func upstreamBillingApplicabilityReplay(previous, next map[string]any) bool {
	_, oldPresent := previous[upstreamBillingApplicabilityKey]
	_, newPresent := next[upstreamBillingApplicabilityKey]
	if !oldPresent && !newPresent {
		return false
	}
	oldAt, _ := time.Parse(time.RFC3339Nano, stringMapValue(previous, "observed_at"))
	newAt, _ := time.Parse(time.RFC3339Nano, stringMapValue(next, "observed_at"))
	if newAt.Before(oldAt) || oldPresent && !newPresent {
		return true
	}
	if newAt.Equal(oldAt) {
		oldDeclaration, _ := upstreamBillingApplicabilityFromData(previous)
		newDeclaration, _ := upstreamBillingApplicabilityFromData(next)
		if !reflect.DeepEqual(oldDeclaration, newDeclaration) {
			return true
		}
		// Applicability and the price it qualifies are one observation. The
		// same timestamp must not silently acquire another price or group pin.
		for _, key := range []string{"group_rate_multiplier", "user_rate_multiplier", "resolved_rate_multiplier", "peak_rate_enabled", "peak_start", "peak_end", "peak_rate_multiplier", "applied_peak_multiplier", "effective_rate_multiplier", "timezone", "selected_group_id", "provider", "object", "billing_scope", "group"} {
			if !reflect.DeepEqual(previous[key], next[key]) {
				return true
			}
		}
	}
	return false
}

func stringMapValue(data map[string]any, key string) string {
	value, _ := data[key].(string)
	return value
}

// Validate the supplied descriptor with the existing wire parser, rather than
// keeping a second list of accepted tier/effort options. This constructs no
// generation request and supplies no evidence of a real upstream send.
func billingApplicabilityScopeShapeKnown(scope AvailabilityRequestScope) bool {
	if scope.Protocol == "gemini_http" {
		return availabilityGeminiEvidenceScopeShapeKnown(scope)
	}
	if scope.Protocol == "messages_http" {
		return availabilityEvidenceScopeShapeKnown(scope)
	}
	request, payload := billingApplicabilityScopeRequest(scope)
	parsed := availabilityScopeForRequest(request, payload)
	return parsed != nil && *parsed == scope
}

// Construct only scope metadata for preview and conservative candidate checks.
// The returned request is never sent and is not physical upstream evidence.
func billingApplicabilityScopeRequest(scope AvailabilityRequestScope) (*http.Request, []byte) {
	body := map[string]any{"model": scope.Model, "stream": scope.Stream}
	method, scheme, path := http.MethodPost, "https", "/v1/responses"
	switch scope.Protocol {
	case "responses_http":
	case "responses_ws_v2":
		method, scheme = http.MethodGet, "wss"
		body["type"] = "response.create"
	case "chat_http":
		path = "/v1/chat/completions"
	default:
		return nil, nil
	}
	if scope.ServiceTier != "unspecified" {
		body["service_tier"] = scope.ServiceTier
	}
	if scope.Protocol != "chat_http" && (scope.ReasoningEffort != "unspecified" || scope.ReasoningSummary != "") {
		reasoning := make(map[string]any)
		if scope.ReasoningEffort != "unspecified" {
			reasoning["effort"] = scope.ReasoningEffort
		}
		if scope.ReasoningSummary != "" {
			reasoning["summary"] = scope.ReasoningSummary
		}
		body["reasoning"] = reasoning
	} else if scope.Protocol == "chat_http" && scope.ReasoningEffort != "unspecified" {
		body["reasoning_effort"] = scope.ReasoningEffort
	}
	if scope.IncludeEncryptedContent {
		body["include"] = []string{"reasoning.encrypted_content"}
	}
	if scope.TextVerbosity != "" {
		body["text"] = map[string]any{"verbosity": scope.TextVerbosity}
	}
	if scope.Capability == "client_function" {
		// Metadata-only round-trip through the original parser. No real tool
		// schema, arguments, output or prompt is retained or sent.
		body["tools"] = []any{map[string]any{"type": "function", "name": "scope_check"}}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, nil
	}
	return &http.Request{Method: method, URL: &url.URL{Scheme: scheme, Host: "preview.invalid", Path: path}, Header: make(http.Header)}, payload
}
