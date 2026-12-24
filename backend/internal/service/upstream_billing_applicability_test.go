package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestBillingApplicabilityNativeMessagesSpeedContract(t *testing.T) {
	at := time.Now().UTC().Add(-time.Second)
	request := httptest.NewRequest(http.MethodPost, "https://fixture.invalid/v1/messages", nil)
	for _, speed := range []string{"standard", "fast"} {
		t.Run(speed, func(t *testing.T) {
			body := []byte(`{"model":"gpt-fixture","stream":true,"speed":"` + speed + `","messages":[{"role":"user","content":"scope"}]}`)
			scope := availabilityScopeForRequest(request, body)
			require.NotNil(t, scope)
			entry := billingApplicabilityEntry("messages_http", "unspecified", true)
			entry["capability"], entry["protocol_options"], entry["speed"] = "text", scope.ProtocolOptions, speed
			fixture := billingApplicabilityFixture(at, entry)
			decode := func(version int) *upstreamBillingApplicability {
				fixture["schema_version"] = version
				raw, err := json.Marshal(fixture)
				require.NoError(t, err)
				return decodeUpstreamBillingApplicability(raw, at)
			}
			declaration := decode(6)
			require.NotNil(t, declaration)
			require.Equal(t, "covered", declaration.verdict(scope, at))
			for _, version := range []int{1, 2, 3, 4, 5, 8} {
				require.Nil(t, decode(version), "version %d must not silently lose speed", version)
			}
			plain := availabilityScopeForRequest(request, []byte(`{"model":"gpt-fixture","stream":true,"messages":[{"role":"user","content":"scope"}]}`))
			require.NotNil(t, plain)
			require.Equal(t, "unknown", declaration.verdict(plain, at))
			for _, value := range []any{nil, "", "FAST", true, 1} {
				entry["speed"] = value
				require.Nil(t, decode(6), "%v", value)
			}
			entry["speed"], entry["protocol"] = speed, "responses_http"
			require.Nil(t, decode(6), "speed only applies to native Messages")
		})
	}
}

func TestBillingApplicabilityGeminiExactContract(t *testing.T) {
	for _, thinking := range []string{"", `{"thinkingLevel":"high"}`, `{"thinkingBudget":-1}`, `{"thinkingBudget":0}`, `{"thinkingBudget":2048}`} {
		t.Run(thinking, func(t *testing.T) {
			_, in, _ := procurementGeminiTextFixture(t, thinking, true)
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			fixture := assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])
			entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, fixture["entries"])[0])
			decode := func() *upstreamBillingApplicability {
				raw, err := json.Marshal(fixture)
				require.NoError(t, err)
				return decodeUpstreamBillingApplicability(raw, *snapshot.ReceivedAt)
			}
			declaration := decode()
			require.NotNil(t, declaration)
			require.True(t, billingApplicabilityScopeShapeKnown(in.Request.Scope))
			require.Equal(t, "covered", declaration.verdict(&in.Request.Scope, in.EvaluatedAt))
			// Price, cache and native diagnostics recognize the same wire shape.
			// Check authorization at the readers, not at the shared shape parser.
			legacy := AssessQualityScopeEvidence(in.Account, in.Request.Scope, nil, in.EvaluatedAt, false)
			require.Equal(t, "scope_unconfirmed", legacy.Reason)
			require.Equal(t, "unknown", legacy.Status)
			require.Equal(t, "unknown", legacy.ModelIdentity)
			answer := AssessModelBehaviorQualityEvidence(in.Account, in.Request.Scope, nil, in.EvaluatedAt, false)
			require.Equal(t, "not_configured", answer.Status)
			joint := AssessModelBehaviorScopeEvidence(in.Account, in.Request.Scope, answer, nil, in.EvaluatedAt)
			require.Equal(t, "unknown", joint.Status)
			require.Equal(t, "unknown", joint.ModelIdentity)
			require.Nil(t, joint.ValidUntil)
			for _, version := range []int{1, 2, 3, 4, 5, 6, 8} {
				fixture["schema_version"] = version
				require.Nil(t, decode(), "old/future version %d must not authorize native Gemini", version)
			}
			fixture["schema_version"] = 7
			for _, field := range []string{"model", "protocol", "options", "thinking", "level", "budget", "speed"} {
				other := in.Request.Scope
				switch field {
				case "model":
					other.Model = "other-model"
				case "protocol":
					other.Protocol = "gemini_internal_http"
				case "options":
					other.ProtocolOptions = strings.Repeat("b", 64)
				case "thinking":
					other.ThinkingMode = "adaptive"
				case "level":
					other.ReasoningEffort = "low"
				case "budget":
					other.ThinkingBudget++
				case "speed":
					other.Speed = "fast"
				}
				require.Equal(t, "unknown", declaration.verdict(&other, in.EvaluatedAt), field)
			}
			entry["protocol_options"] = "not-a-digest"
			require.Nil(t, decode())
			for _, model := range []string{"../other", "...", "other:model", "other?query", "other%2fmodel", strings.Repeat("x", 129)} {
				other := in.Request.Scope
				other.Model = model
				require.False(t, billingApplicabilityScopeShapeKnown(other), model)
			}
		})
	}
}

func TestUpstreamBillingGeminiTargetAndIdentity(t *testing.T) {
	for _, base := range []string{"https://relay.example", "https://relay.example/tenant/v4", ""} {
		for _, stream := range []bool{false, true} {
			account := &Account{ID: 9, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "key-fixture", "base_url": base}}
			resolved := base
			if resolved == "" {
				resolved = "https://generativelanguage.googleapis.com"
			}
			action := "generateContent"
			if stream {
				action = "streamGenerateContent"
			}
			address, err := buildGeminiAIStudioModelActionURL(resolved, "gemini-fixture", action, stream)
			require.NoError(t, err)
			request := httptest.NewRequest(http.MethodPost, address, nil)
			request.Header.Set("X-Goog-Api-Key", "key-fixture")
			require.True(t, upstreamBillingRequestTargetConfirmed(account, request), address)
			require.NotNil(t, configuredAPIKeyRouteForRequest(account, request, ""), address)
			for _, variant := range []string{"other-host", "other-base", "extra-query", "count-tokens", "userinfo", "fragment", "wrong-key", "extra-auth", "extra-group", "duplicate-key", "routing-header"} {
				other := request.Clone(t.Context())
				switch variant {
				case "other-host":
					other.URL.Host, other.Host = "other.example", "other.example"
				case "other-base":
					other.URL.Path = "/unobserved" + other.URL.Path
				case "extra-query":
					other.URL.RawQuery += "&other=route"
				case "count-tokens":
					other.URL.Path = strings.TrimSuffix(other.URL.Path, action) + "countTokens"
				case "userinfo":
					other.URL.User = url.User("untrusted")
				case "fragment":
					other.URL.Fragment = "other"
				case "wrong-key":
					other.Header.Set("X-Goog-Api-Key", "other-key")
				case "extra-auth":
					other.Header.Set("Authorization", "Bearer other")
				case "extra-group":
					other.Header.Set(APIKeyGroupHeader, "2")
				case "duplicate-key":
					other.Header.Add("X-Goog-Api-Key", "key-fixture")
				case "routing-header":
					other.Header.Set("X-Goog-User-Project", "other-project")
				}
				require.Nil(t, configuredAPIKeyRouteForRequest(account, other, ""), variant)
				if !strings.Contains(variant, "key") && !slices.Contains([]string{"extra-auth", "extra-group", "routing-header"}, variant) {
					require.False(t, upstreamBillingRequestTargetConfirmed(account, other), variant)
				}
			}
		}
	}
}

func TestBillingApplicabilityGeminiWithdrawnQuote(t *testing.T) {
	for _, stream := range []bool{false, true} {
		action := "generateContent"
		if stream {
			action = "streamGenerateContent"
		}
		t.Run(action, func(t *testing.T) {
			_, in, body := procurementGeminiTextFixture(t, "", stream)
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sends.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(server.Close)
			selected := in.Account
			selected.Credentials["base_url"] = server.URL
			latest := *selected
			latest.Extra = mergeMap(nil, selected.Extra)
			probe := decodeUpstreamBillingProbeSnapshot(latest.Extra)
			probe.Data = mergeMap(nil, probe.Data)
			delete(probe.Data, upstreamBillingApplicabilityKey)
			latest.Extra[UpstreamBillingProbeExtraKey] = probe
			require.True(t, upstreamBillingRateSyncEnabled(&latest))
			require.False(t, upstreamBillingHasApplicability(&latest))
			require.True(t, upstreamBillingHasApplicability(selected))
			ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, &openAIProfitControlGate{groupID: in.Product.ID, platform: PlatformGemini, threshold: 1})
			target, err := buildGeminiAIStudioModelActionURL(server.URL, in.Request.PublicModel, action, stream)
			require.NoError(t, err)
			for _, account := range []*Account{&latest, selected, &latest} {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
				require.NoError(t, err)
				req.Header.Set("X-Goog-Api-Key", selected.GetCredential("api_key"))
				guarded, err := guardGatewayUpstreamRequest(req, selected, &gatewayFinalAdmissionRepo{latest: account}, nil)
				if account == &latest {
					require.ErrorContains(t, err, openAIProfitFilterReasonUpstreamRateUnavailable)
					require.False(t, IsOpenAIInitialAdmissionRejection(err))
					require.Nil(t, guarded)
					continue
				}
				require.NoError(t, err)
				response, err := server.Client().Do(guarded)
				require.NoError(t, err)
				require.NoError(t, response.Body.Close())
			}
			require.EqualValues(t, 1, sends.Load())
		})
	}
}

func TestBillingApplicabilityNativeMessagesExactContract(t *testing.T) {
	at := time.Now().UTC().Add(-time.Second)
	req := httptest.NewRequest(http.MethodPost, "https://fixture.invalid/v1/messages?beta=true", nil)
	req.Header.Set("Anthropic-Version", "2023-06-01")
	scope := availabilityScopeForRequest(req, []byte(`{"model":"gpt-fixture","stream":true,"messages":[{"role":"user","content":"fixture"}],"thinking":{"type":"enabled","budget_tokens":2048},"output_config":{"effort":"high"}}`))
	require.NotNil(t, scope)
	entry := billingApplicabilityEntry("messages_http", "unspecified", true)
	entry["capability"], entry["reasoning_effort"], entry["thinking_mode"], entry["thinking_budget"], entry["protocol_options"] = "text", "high", scope.ThinkingMode, scope.ThinkingBudget, scope.ProtocolOptions
	fixture := billingApplicabilityFixture(at, entry)
	fixture["schema_version"] = 5
	decode := func() *upstreamBillingApplicability {
		raw, err := json.Marshal(fixture)
		require.NoError(t, err)
		return decodeUpstreamBillingApplicability(raw, at)
	}
	declaration := decode()
	require.NotNil(t, declaration, "native scopes need an explicit v5 declaration rather than losing their dimensions")
	require.True(t, billingApplicabilityScopeShapeKnown(*scope))
	require.Equal(t, "covered", declaration.verdict(scope, at.Add(time.Second)))
	declaration.setConclusions(at)
	require.Equal(t, "covered", declaration.Entries[0].Conclusion)
	for _, name := range []string{"tier", "effort", "thinking", "budget", "headers", "protocol", "model"} {
		t.Run(name, func(t *testing.T) {
			other := *scope
			switch name {
			case "tier":
				other.ServiceTier = "standard_only"
			case "effort":
				other.ReasoningEffort = "low"
			case "thinking":
				other.ThinkingMode, other.ThinkingBudget = "disabled", 0
			case "budget":
				other.ThinkingBudget++
			case "headers":
				other.ProtocolOptions = strings.Repeat("a", 64)
			case "protocol":
				other.Protocol = "responses_http"
			case "model":
				other.Model = "other-model"
			}
			require.Equal(t, "unknown", declaration.verdict(&other, at.Add(time.Second)))
		})
	}
	for _, version := range []int{1, 2, 3, 4, 8} {
		fixture["schema_version"] = version
		require.Nil(t, decode(), "version %d must not drop native dimensions", version)
	}
	fixture["schema_version"] = 5
	for _, name := range []string{"missing_options", "invalid_options", "wrong_capability", "foreign_dimension", "wrong_protocol"} {
		t.Run(name, func(t *testing.T) {
			before, _ := json.Marshal(entry)
			defer func() {
				require.NoError(t, json.Unmarshal(before, &entry))
				fixture["entries"] = []map[string]any{entry}
			}()
			switch name {
			case "missing_options":
				delete(entry, "protocol_options")
			case "invalid_options":
				entry["protocol_options"] = "unknown"
			case "wrong_capability":
				entry["capability"] = "client_function"
			case "foreign_dimension":
				entry["text_verbosity"] = "low"
			case "wrong_protocol":
				entry["protocol"] = "responses_http"
			}
			fixture["entries"] = []map[string]any{entry}
			require.Nil(t, decode())
		})
	}
}

func TestBillingApplicabilityNativeMessagesPhysicalHTTP(t *testing.T) {
	for _, source := range []string{"supplier", "manual"} {
		t.Run(source, func(t *testing.T) {
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				sends.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			at := time.Now().UTC().Add(-time.Second)
			const body = `{"model":"gpt-fixture","messages":[{"role":"user","content":"fixture"}],"stream":true,"thinking":{"type":"enabled","budget_tokens":2048},"output_config":{"effort":"high"}}`
			build := func(ctx context.Context, payload string) *http.Request {
				r, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/messages?beta=true", strings.NewReader(payload))
				require.NoError(t, err)
				r.Header.Set("Anthropic-Version", "2023-06-01")
				r.Header.Set("X-Api-Key", "fixture-key")
				return r
			}
			scope := availabilityScopeForRequest(build(t.Context(), body), []byte(body))
			require.NotNil(t, scope)
			entry := billingApplicabilityEntry("messages_http", "unspecified", true)
			entry["capability"], entry["reasoning_effort"], entry["thinking_mode"], entry["thinking_budget"], entry["protocol_options"] = "text", "high", "enabled", int64(2048), scope.ProtocolOptions
			fixture := billingApplicabilityFixture(at, entry)
			fixture["schema_version"] = 5
			account := billingManualAccount()
			account.Platform, account.Credentials["base_url"] = PlatformAnthropic, server.URL
			if source == "supplier" {
				account = billingApplicabilityAccount(t, at, fixture)
				account.Platform, account.Credentials["base_url"] = PlatformAnthropic, server.URL
			} else {
				_, err := prepareUpstreamBillingManualApplicability(t.Context(), account, billingManualCommand(t, account, at, entry), at)
				require.NoError(t, err)
			}
			account.Status, account.Schedulable, account.GroupIDs = StatusActive, true, []int64{41}
			repo := &gatewayFinalAdmissionRepo{latest: account}
			ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, &openAIProfitControlGate{groupID: 41, platform: PlatformAnthropic, threshold: 1})
			for _, scenario := range []string{"pass", "tier", "effort", "thinking", "budget", "headers", "wrong-key", "extra-auth", "duplicate-key", "query", "namespace", "model", "tools", "media", "missing-replay", "pass"} {
				t.Run(scenario, func(t *testing.T) {
					payload := body
					switch scenario {
					case "tier":
						payload = strings.Replace(body, `"stream":true`, `"stream":true,"service_tier":"standard_only"`, 1)
					case "effort":
						payload = strings.Replace(body, `"high"`, `"low"`, 1)
					case "thinking":
						payload = strings.Replace(body, `"type":"enabled","budget_tokens":2048`, `"type":"disabled"`, 1)
					case "budget":
						payload = strings.Replace(body, "2048", "2049", 1)
					case "model":
						payload = strings.Replace(body, "gpt-fixture", "other-model", 1)
					case "tools":
						payload = strings.Replace(body, `"stream":true`, `"stream":true,"tools":[{"name":"fixture","input_schema":{"type":"object"}}]`, 1)
					case "media":
						payload = strings.Replace(body, `"content":"fixture"`, `"content":[{"type":"image","source":{"type":"url","url":"https://fixture.invalid/image"}}]`, 1)
					}
					req := build(ctx, payload)
					switch scenario {
					case "headers":
						req.Header.Set("Anthropic-Beta", "different-scope")
					case "wrong-key":
						req.Header.Set("X-Api-Key", "other-fixture-key")
					case "extra-auth":
						req.Header.Set("Authorization", "Bearer fixture-key")
					case "duplicate-key":
						req.Header["x-api-key"] = []string{"fixture-key"}
					case "query":
						req.URL.RawQuery = "beta=false"
					case "namespace":
						req.URL.Path = "/other/v1/messages"
					case "missing-replay":
						req.GetBody = nil
					}
					before := sends.Load()
					guarded, err := guardGatewayUpstreamRequest(req, account, repo, nil)
					if scenario != "pass" {
						require.True(t, IsOpenAITurnAdmissionError(err), "%s: %v", scenario, err)
						require.False(t, IsOpenAIInitialAdmissionRejection(err), "final denial does not authorize replay")
						require.Nil(t, guarded)
						require.Equal(t, before, sends.Load())
						return
					}
					require.NoError(t, err)
					response, err := server.Client().Do(guarded)
					require.NoError(t, err)
					require.NoError(t, response.Body.Close())
					require.Equal(t, before+1, sends.Load())
				})
			}
			require.EqualValues(t, 2, sends.Load())
		})
	}
}

func TestBillingApplicabilityNativeMessagesWithdrawnQuote(t *testing.T) {
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, &openAIProfitControlGate{groupID: 41, platform: PlatformAnthropic, threshold: 1})
	const body = `{"model":"gpt-fixture","messages":[{"role":"user","content":"fixture"}],"stream":true}`
	build := func() *http.Request {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, buildAnthropicMessagesURL(server.URL), strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Anthropic-Version", "2023-06-01")
		req.Header.Set("X-Api-Key", "fixture-key")
		return req
	}
	scope := availabilityScopeForRequest(build(), []byte(body))
	require.NotNil(t, scope)
	at := time.Now().UTC().Add(-time.Second)
	entry := billingApplicabilityEntry("messages_http", "unspecified", true)
	entry["capability"], entry["thinking_mode"], entry["protocol_options"] = "text", scope.ThinkingMode, scope.ProtocolOptions
	fixture := billingApplicabilityFixture(at, entry)
	fixture["schema_version"] = 5
	selected := billingApplicabilityAccount(t, at, fixture)
	selected.Platform, selected.Credentials["base_url"] = PlatformAnthropic, server.URL
	selected.Status, selected.Schedulable, selected.GroupIDs = StatusActive, true, []int64{41}
	// The scheduler's copy remains covered. Only the authoritative final read
	// sees that the upstream retained its base rate but withdrew the scope.
	latest := *selected
	latest.Extra = mergeMap(nil, selected.Extra)
	probe := decodeUpstreamBillingProbeSnapshot(latest.Extra)
	probe.Data = mergeMap(nil, probe.Data)
	delete(probe.Data, upstreamBillingApplicabilityKey)
	latest.Extra[UpstreamBillingProbeExtraKey] = probe
	require.False(t, upstreamBillingHasApplicability(&latest))
	require.True(t, upstreamBillingHasApplicability(selected))
	for _, account := range []*Account{&latest, selected, &latest} {
		guarded, err := guardGatewayUpstreamRequest(build(), selected, &gatewayFinalAdmissionRepo{latest: account}, nil)
		if account == &latest {
			require.ErrorContains(t, err, openAIProfitFilterReasonUpstreamRateUnavailable)
			require.False(t, IsOpenAIInitialAdmissionRejection(err))
			require.Nil(t, guarded)
			continue
		}
		require.NoError(t, err)
		response, err := server.Client().Do(guarded)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
	}
	require.EqualValues(t, 1, sends.Load())
}

func TestBillingApplicabilityNativeMessagesRejectsMalformedDimensions(t *testing.T) {
	at := time.Now().UTC().Add(-time.Second)
	for _, mode := range []string{"", "disabled", "adaptive", "enabled"} {
		for _, field := range []string{"valid", "null-mode", "null-budget", "string-budget", "negative-budget", "fraction-budget", "unknown-mode", "uppercase-options", "short-options", "missing-capability"} {
			t.Run(mode+"/"+field, func(t *testing.T) {
				entry := billingApplicabilityEntry("messages_http", "unspecified", true)
				entry["capability"], entry["protocol_options"] = "text", strings.Repeat("a", 64)
				if mode != "" {
					entry["thinking_mode"] = mode
				}
				if mode == "enabled" {
					entry["thinking_budget"] = 2048
				}
				switch field {
				case "null-mode":
					entry["thinking_mode"] = nil
				case "null-budget":
					entry["thinking_budget"] = nil
				case "string-budget":
					entry["thinking_budget"] = "2048"
				case "negative-budget":
					entry["thinking_budget"] = -1
				case "fraction-budget":
					entry["thinking_budget"] = 2048.5
				case "unknown-mode":
					entry["thinking_mode"] = "unknown"
				case "uppercase-options":
					entry["protocol_options"] = strings.Repeat("A", 64)
				case "short-options":
					entry["protocol_options"] = "a"
				case "missing-capability":
					delete(entry, "capability")
				}
				fixture := billingApplicabilityFixture(at, entry)
				fixture["schema_version"] = 5
				raw, err := json.Marshal(fixture)
				require.NoError(t, err)
				declaration := decodeUpstreamBillingApplicability(raw, at)
				if field == "valid" {
					require.NotNil(t, declaration)
					declaration.setConclusions(at)
					require.Equal(t, "covered", declaration.Entries[0].Conclusion)
				} else {
					require.Nil(t, declaration)
				}
			})
		}
	}
}

func TestBillingApplicabilityClientFunctionsRequireExplicitContract(t *testing.T) {
	at := time.Now().UTC().Add(-time.Second)
	for _, protocol := range []string{"responses_http", "responses_ws_v2"} {
		for _, capability := range []any{"text", "client_function", "", "web_search", nil, true} {
			for _, version := range []int{1, 2, 3, 4} {
				entry := billingApplicabilityEntry(protocol, "unspecified", true)
				entry["capability"] = capability
				fixture := billingApplicabilityFixture(at, entry)
				fixture["schema_version"] = version
				raw, err := json.Marshal(fixture)
				require.NoError(t, err)
				declaration := decodeUpstreamBillingApplicability(raw, at)
				valid := version == 4 && (capability == "text" || capability == "client_function")
				if !valid {
					require.Nil(t, declaration, fmt.Sprintf("v%d capability=%v must not erase capability", version, capability))
					continue
				}
				require.NotNil(t, declaration)
				declaration.setConclusions(at)
				require.Equal(t, "covered", declaration.Entries[0].Conclusion)
				for _, requested := range []string{"text", "client_function"} {
					scope := AvailabilityRequestScope{Version: 2, Protocol: protocol, Stream: protocol == "responses_ws_v2", Model: "gpt-fixture", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: requested}
					if requested == "client_function" {
						scope.Version = 5
					}
					want := "unknown"
					if requested == capability {
						want = "covered"
					}
					require.Equal(t, want, declaration.verdict(&scope, at), "same-name capabilities must not borrow declarations")
				}
			}
		}
	}
	entry := billingApplicabilityEntry("responses_http", "unspecified", true)
	fixture := billingApplicabilityFixture(at, entry)
	raw, err := json.Marshal(fixture)
	require.NoError(t, err)
	declaration := decodeUpstreamBillingApplicability(raw, at)
	require.NotNil(t, declaration, "legacy declarations remain text-only")
	scope := AvailabilityRequestScope{Model: "gpt-fixture", Protocol: "responses_http", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "client_function"}
	require.Equal(t, "unknown", declaration.verdict(&scope, at))
	fixture["schema_version"] = 4
	raw, err = json.Marshal(fixture)
	require.NoError(t, err)
	require.Nil(t, decodeUpstreamBillingApplicability(raw, at), "v4 requires an explicit capability, not implicit text")
}

func TestBillingApplicabilityResponsesOutputScope(t *testing.T) {
	for _, protocol := range []string{"responses_http", "responses_ws_v2"} {
		for _, summary := range []string{"", "none", "auto", "concise", "detailed"} {
			for _, encrypted := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/summary=%s/encrypted=%v", protocol, summary, encrypted), func(t *testing.T) {
					body := map[string]any{"model": "gpt-fixture", "input": "private prompt", "reasoning": map[string]any{"effort": "high"}}
					method, target := http.MethodPost, "https://fixture.invalid/v1/responses"
					if protocol == "responses_ws_v2" {
						method, target = http.MethodGet, "wss://fixture.invalid/v1/responses"
						body["type"] = "response.create"
					}
					if summary != "" {
						assertions.Type[map[string]any](t, body["reasoning"])["summary"] = summary
					}
					if encrypted {
						body["include"] = []string{"reasoning.encrypted_content"}
					}
					payload, err := json.Marshal(body)
					require.NoError(t, err)
					request := httptest.NewRequest(method, target, nil)
					scope := availabilityScopeForRequest(request, payload)
					require.NotNil(t, scope)
					raw, err := json.Marshal(scope)
					require.NoError(t, err)
					require.Equal(t, summary, gjson.GetBytes(raw, "reasoning_summary").String())
					require.Equal(t, encrypted, gjson.GetBytes(raw, "include_encrypted_content").Bool())
					version := int64(2)
					if summary != "" || encrypted {
						version = 3 // An older reader must not erase the new scope dimensions.
					}
					require.Equal(t, version, gjson.GetBytes(raw, "version").Int())
					require.NotContains(t, string(raw), "private prompt")
					require.True(t, billingApplicabilityScopeShapeKnown(*scope))
				})
			}
		}
	}
}

func TestBillingApplicabilityResponsesVerbosityDeclaration(t *testing.T) {
	at := time.Now().UTC().Add(-time.Second)
	for _, version := range []int{1, 2, 3} {
		for _, verbosity := range []any{"low", "medium", "high", "", "future", nil, 1, true} {
			t.Run(fmt.Sprintf("v%d/%v", version, verbosity), func(t *testing.T) {
				entry := billingApplicabilityEntry("responses_http", "unspecified", true)
				entry["text_verbosity"] = verbosity
				fixture := billingApplicabilityFixture(at, entry)
				fixture["schema_version"] = version
				raw, err := json.Marshal(fixture)
				require.NoError(t, err)
				declaration := decodeUpstreamBillingApplicability(raw, at)
				valid := version == 3 && (verbosity == "low" || verbosity == "medium" || verbosity == "high")
				if !valid {
					require.Nil(t, declaration, "invalid/old declarations must not erase an explicit verbosity")
					return
				}
				require.NotNil(t, declaration)
				for _, requested := range []string{"", "low", "medium", "high"} {
					body := `{"model":"gpt-fixture","input":"hi"`
					if requested != "" {
						body += `,"text":{"verbosity":"` + requested + `"}`
					}
					scope := availabilityScopeForRequest(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), []byte(body+`}`))
					require.NotNil(t, scope)
					want := "unknown"
					if requested == verbosity {
						want = "covered"
					}
					require.Equal(t, want, declaration.verdict(scope, at.Add(time.Second)))
				}
			})
		}
	}
}

func TestBillingApplicabilityResponsesOutputDeclaration(t *testing.T) {
	at := time.Now().UTC().Add(-time.Second)
	entry := billingApplicabilityEntry("responses_http", "unspecified", true)
	entry["reasoning_effort"], entry["reasoning_summary"], entry["include_encrypted_content"] = "high", "auto", true
	fixture := billingApplicabilityFixture(at, entry)
	fixture["schema_version"] = 2
	for _, tc := range []struct{ name, body, want string }{
		{"exact", `{"model":"gpt-fixture","input":"hi","include":["reasoning.encrypted_content"],"reasoning":{"effort":"high","summary":"auto"}}`, "covered"},
		{"no summary", `{"model":"gpt-fixture","input":"hi","include":["reasoning.encrypted_content"],"reasoning":{"effort":"high"}}`, "unknown"},
		{"no encrypted output", `{"model":"gpt-fixture","input":"hi","reasoning":{"effort":"high","summary":"auto"}}`, "unknown"},
		{"other summary", `{"model":"gpt-fixture","input":"hi","include":["reasoning.encrypted_content"],"reasoning":{"effort":"high","summary":"detailed"}}`, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := billingApplicabilityAccount(t, at, fixture)
			scope := availabilityScopeForRequest(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), []byte(tc.body))
			require.NotNil(t, scope)
			status, _ := upstreamBillingScopeVerdictAt(account, scope, at.Add(time.Second))
			require.Equal(t, tc.want, status)
		})
	}
	// Reusing v1 would let an old decoder discard the output fields and grant
	// a different request. Extended declarations require a fail-closed version.
	fixture["schema_version"] = 1
	raw, err := json.Marshal(fixture)
	require.NoError(t, err)
	require.Nil(t, decodeUpstreamBillingApplicability(raw, at))
}

func TestBillingApplicabilityResponsesOutputRejectsUnprovenShapes(t *testing.T) {
	for _, options := range []string{
		`"include":null`, `"include":"reasoning.encrypted_content"`,
		`"include":["reasoning.encrypted_content","reasoning.encrypted_content"]`,
		`"include":["reasoning.encrypted_content", "other"]`,
		`"include":[null]`, `"include":["Reasoning.encrypted_content"]`,
		`"reasoning":{"summary":""}`, `"reasoning":{"summary":null}`,
		`"reasoning":{"summary":"Auto"}`, `"reasoning":{"summary":true}`,
		`"reasoning":{"summary":"auto","summary":"none"}`,
		`"reasoning":{"summary":"auto","other":true}`,
		`"input":[{"type":"reasoning","encrypted_content":"private-history"}],"include":["reasoning.encrypted_content"]`,
	} {
		t.Run(options, func(t *testing.T) {
			body := []byte(`{"model":"gpt-fixture",` + options + `}`)
			require.Nil(t, availabilityScopeForRequest(httptest.NewRequest(http.MethodPost, "/v1/responses", nil), body))
		})
	}
	at := time.Now().UTC().Add(-time.Second)
	for _, tc := range []struct {
		name, field string
		value       any
	}{
		{"unknown summary", "reasoning_summary", "other"},
		{"empty summary", "reasoning_summary", ""},
		{"null summary", "reasoning_summary", nil},
		{"numeric summary", "reasoning_summary", 1},
		{"null encrypted flag", "include_encrypted_content", nil},
		{"numeric encrypted flag", "include_encrypted_content", 1},
		{"string encrypted flag", "include_encrypted_content", "true"},
		{"Chat output not inferred", "protocol", "chat_http"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := billingApplicabilityEntry("responses_http", "unspecified", true)
			entry["include_encrypted_content"] = true
			entry[tc.field] = tc.value
			fixture := billingApplicabilityFixture(at, entry)
			fixture["schema_version"] = 2
			raw, err := json.Marshal(fixture)
			require.NoError(t, err)
			require.Nil(t, decodeUpstreamBillingApplicability(raw, at))
		})
	}
}

func billingApplicabilityFixture(at time.Time, entries ...map[string]any) map[string]any {
	return map[string]any{
		"schema_version": 1, "source_version": "fixture-1",
		"observed_at": at.Format(time.RFC3339Nano), "expires_at": at.Add(10 * time.Minute).Format(time.RFC3339Nano),
		"entries": entries,
	}
}

func billingApplicabilityEntry(protocol, tier string, applies any) map[string]any {
	return map[string]any{"model": "gpt-fixture", "protocol": protocol, "service_tier": tier,
		"reasoning_effort": "unspecified", "context": "all", "group_rate_applies": applies}
}

func billingApplicabilityBody(t *testing.T, at time.Time, declaration any) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token",
		"group_rate_multiplier": 0.4, "resolved_rate_multiplier": 0.4, "effective_rate_multiplier": 0.4,
		"peak_rate_enabled": false, "observed_at": at.Format(time.RFC3339Nano), "rate_applicability": declaration,
	})
	require.NoError(t, err)
	return body
}

func billingApplicabilityAccount(t *testing.T, at time.Time, declaration any) *Account {
	t.Helper()
	account := profitControlSyncedTestAccount(at)
	account.Credentials = map[string]any{"api_key": "fixture-key", "base_url": "https://relay.example"}
	snapshot, rate := upstreamBillingRateSnapshotFromResult(account, 30, at, upstreamBillingProbeHTTPResult{
		statusCode: 200, body: billingApplicabilityBody(t, at, declaration),
	}, 0.4)
	require.Equal(t, UpstreamBillingProbeStatusOK, snapshot.Status)
	require.NotNil(t, rate)
	account.Extra[UpstreamBillingProbeExtraKey] = snapshot
	return account
}

func TestBillingManualApplicabilityInvalidEvidenceStopsFinalSend(t *testing.T) {
	account := &Account{ID: 91, Type: AccountTypeAPIKey, Platform: PlatformOpenAI,
		Credentials: map[string]any{"base_url": "https://relay.example", "api_key": "fixture-key"},
		Extra:       map[string]any{"upstream_billing_manual_applicability": map[string]any{"expires_at": "2020-01-01T00:00:00Z"}}}
	req, err := http.NewRequest(http.MethodPost, "https://relay.example/v1/responses", strings.NewReader(`{"model":"gpt-fixture","input":"hello"}`))
	require.NoError(t, err)
	_, err = guardUpstreamBillingRequest(t.Context(), account, req)
	require.True(t, IsOpenAITurnAdmissionError(err), "an explicit invalid manual declaration must not silently become legacy admission")
}

func TestBillingApplicabilityFinalHTTP(t *testing.T) {
	at := time.Now().UTC().Add(-time.Second)
	decl := billingApplicabilityFixture(at, billingApplicabilityEntry("responses_http", "unspecified", true),
		billingApplicabilityEntry("responses_http", "priority", false))
	account := billingApplicabilityAccount(t, at, decl)
	for _, tc := range []struct {
		name, payload string
		allowed       bool
	}{
		{"covered standard", `{"model":"gpt-fixture","input":"hello"}`, true},
		{"fast exception", `{"model":"gpt-fixture","input":"hello","service_tier":"priority"}`, false},
		{"other model", `{"model":"other","input":"hello"}`, false},
		{"other effort", `{"model":"gpt-fixture","input":"hello","reasoning":{"effort":"high"}}`, false},
		{"tools not covered", `{"model":"gpt-fixture","input":"hello","tools":[{"type":"web_search"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://relay.example/v1/responses", bytes.NewBufferString(tc.payload))
			require.NoError(t, err)
			ctx, err := guardUpstreamBillingRequest(req.Context(), account, req)
			if tc.allowed {
				require.NoError(t, err)
				require.True(t, HTTPUpstreamRedirectsDisabled(ctx))
			} else {
				require.True(t, IsOpenAITurnAdmissionError(err), "uncovered physical scope must be rejected before send")
			}
			body, readErr := io.ReadAll(req.Body)
			require.NoError(t, readErr)
			require.Equal(t, tc.payload, string(body), "admission must preserve the physical request body")
		})
	}
}

func TestBillingApplicabilityFinalWS(t *testing.T) {
	at := time.Now().UTC().Add(-time.Second)
	account := billingApplicabilityAccount(t, at, billingApplicabilityFixture(at,
		billingApplicabilityEntry("responses_ws_v2", "unspecified", true),
		billingApplicabilityEntry("responses_ws_v2", "priority", false)))
	ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, &openAIProfitControlGate{threshold: 1})
	ctx = WithHTTPUpstreamRedirectsDisabled(ctx)
	headers := http.Header{"Authorization": {"Bearer fixture-key"}}
	svc := &OpenAIGatewayService{}
	b := svc.bindOpenAIWSHandshake(account, "gpt-fixture", headers, "wss://relay.example/v1/responses")
	b.billingHandshake = newOpenAIWSBillingHandshake(ctx, "wss://relay.example/v1/responses", headers)
	require.NoError(t, checkOpenAIWSBillingHandshake(ctx, account, b.billingHandshake), "handshake is not evidence of a priced turn")
	require.NoError(t, svc.checkOpenAIWSBinding(ctx, account, "gpt-fixture", b,
		[]byte(`{"type":"response.create","model":"gpt-fixture","input":"hello"}`)))
	err := svc.checkOpenAIWSBinding(ctx, account, "gpt-fixture", b,
		[]byte(`{"type":"response.create","model":"gpt-fixture","input":"hello","service_tier":"priority"}`))
	require.True(t, IsOpenAITurnAdmissionError(err), "an open standard socket must not authorize an uncovered fast turn")
}

func TestBillingApplicabilityContract(t *testing.T) {
	at := time.Now().UTC().Add(-time.Second)
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
		want   string
	}{
		{"covered", func(map[string]any) {}, "covered"},
		{"explicit exception", func(d map[string]any) {
			assertions.Type[[]map[string]any](t, d["entries"])[0]["group_rate_applies"] = false
		}, "excluded"},
		{"explicit unknown", func(d map[string]any) {
			assertions.Type[[]map[string]any](t, d["entries"])[0]["group_rate_applies"] = nil
		}, "unknown"},
		{"missing is not false", func(d map[string]any) {
			delete(assertions.Type[[]map[string]any](t, d["entries"])[0], "group_rate_applies")
		}, "unknown"},
		{"limited context not measured", func(d map[string]any) { assertions.Type[[]map[string]any](t, d["entries"])[0]["context"] = "long" }, "unknown"},
		{"context exception blocks generic borrowing", func(d map[string]any) {
			exception := billingApplicabilityEntry("responses_http", "unspecified", false)
			exception["context"] = "long"
			d["entries"] = append(assertions.Type[[]map[string]any](t, d["entries"]), exception)
		}, "unknown"},
		{"protocol not inherited", func(d map[string]any) {
			assertions.Type[[]map[string]any](t, d["entries"])[0]["protocol"] = "chat_http"
		}, "unknown"},
		{"tier not normalized", func(d map[string]any) {
			assertions.Type[[]map[string]any](t, d["entries"])[0]["service_tier"] = "default"
		}, "unknown"},
		{"effort not inherited", func(d map[string]any) {
			assertions.Type[[]map[string]any](t, d["entries"])[0]["reasoning_effort"] = "high"
		}, "unknown"},
		{"expired exact boundary", func(d map[string]any) { d["expires_at"] = at.Add(time.Second).Format(time.RFC3339Nano) }, "expired"},
		{"v3 plain remains compatible", func(d map[string]any) { d["schema_version"] = 3 }, "covered"},
		{"version unsupported", func(d map[string]any) { d["schema_version"] = 4 }, "invalid"},
		{"source version absent", func(d map[string]any) { delete(d, "source_version") }, "invalid"},
		{"observation mismatch", func(d map[string]any) { d["observed_at"] = at.Add(-time.Second).Format(time.RFC3339Nano) }, "invalid"},
		{"expiry missing", func(d map[string]any) { delete(d, "expires_at") }, "invalid"},
		{"ttl exceeds cap", func(d map[string]any) { d["expires_at"] = at.Add(24*time.Hour + time.Second).Format(time.RFC3339Nano) }, "invalid"},
		{"empty entries", func(d map[string]any) { d["entries"] = []map[string]any{} }, "invalid"},
		{"wildcard not a proof", func(d map[string]any) { assertions.Type[[]map[string]any](t, d["entries"])[0]["model"] = "*" }, "invalid"},
		{"conflicting entries", func(d map[string]any) {
			d["entries"] = append(assertions.Type[[]map[string]any](t, d["entries"]), billingApplicabilityEntry("responses_http", "unspecified", false))
		}, "conflict"},
		{"unknown conflicts with pass", func(d map[string]any) {
			d["entries"] = append(assertions.Type[[]map[string]any](t, d["entries"]), billingApplicabilityEntry("responses_http", "unspecified", nil))
		}, "conflict"},
		{"unrelated exception local only", func(d map[string]any) {
			d["entries"] = append(assertions.Type[[]map[string]any](t, d["entries"]), billingApplicabilityEntry("responses_http", "priority", false))
		}, "covered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := billingApplicabilityFixture(at, billingApplicabilityEntry("responses_http", "unspecified", true))
			tc.mutate(fixture)
			data, err := parseUpstreamBillingProbeResponse(billingApplicabilityBody(t, at, fixture))
			require.NoError(t, err, "bad scope does not erase a valid group-level observation")
			declaration, present := upstreamBillingApplicabilityFromData(data)
			require.True(t, present, "invalid evidence must stay distinct from absent legacy support")
			scope := &AvailabilityRequestScope{Protocol: "responses_http", Model: "gpt-fixture", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text"}
			require.Equal(t, tc.want, declaration.verdict(scope, at.Add(time.Second)))
		})
	}
}

func TestBillingApplicabilitySanitizesAndDoesNotRejuvenate(t *testing.T) {
	at := time.Now().UTC().Add(-time.Second)
	fixture := billingApplicabilityFixture(at, billingApplicabilityEntry("responses_http", "unspecified", true))
	fixture["source"], fixture["api_key"] = "https://private.example/TOKEN", "secret-field-fixture"
	assertions.Type[[]map[string]any](t, fixture["entries"])[0]["api_key"] = "secret-entry-fixture"
	data, err := parseUpstreamBillingProbeResponse(billingApplicabilityBody(t, at, fixture))
	require.NoError(t, err)
	encoded, err := json.Marshal(data)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "private.example")
	require.NotContains(t, string(encoded), "secret-")
	declaration, present := upstreamBillingApplicabilityFromData(data)
	require.True(t, present)
	require.Equal(t, "sub2api.key_billing", declaration.Source)
	require.Equal(t, "fixture-1", declaration.SourceVersion)
	require.True(t, declaration.ExpiresAt.Equal(at.Add(10*time.Minute)))
	account := billingApplicabilityAccount(t, at, fixture)
	// Receiving the same old result later never extends the declared TTL.
	snapshot, _ := upstreamBillingRateSnapshotFromResult(account, 30, at.Add(11*time.Minute), upstreamBillingProbeHTTPResult{statusCode: 200, body: billingApplicabilityBody(t, at, fixture)}, 0.4)
	declaration, _ = upstreamBillingApplicabilityFromData(snapshot.Data)
	require.Equal(t, "expired", declaration.verdict(nil, at.Add(11*time.Minute)))
	// A previous snapshot in JSON-map form is semantically identical.
	var roundTrip map[string]any
	require.NoError(t, json.Unmarshal(encoded, &roundTrip))
	require.False(t, upstreamBillingApplicabilityReplay(roundTrip, data))
}

func TestBillingApplicabilityCanonicalFieldsAndBounds(t *testing.T) {
	at := time.Now().UTC().Add(-time.Second)
	for _, tc := range []struct {
		name, replace, with string
		valid               bool
	}{
		{"case alias cannot change model", `"model":"gpt-fixture"`, `"model":"gpt-fixture","MODEL":"other"`, true},
		{"case alias cannot change boolean", `"group_rate_applies":true`, `"group_rate_applies":true,"GROUP_RATE_APPLIES":false`, true},
		{"case alias cannot change version", `"schema_version":1`, `"schema_version":1,"SCHEMA_VERSION":2`, true},
		{"supplied conclusion is not trusted", `"group_rate_applies":true`, `"group_rate_applies":true,"conclusion":"excluded"`, true},
		{"case alias alone is missing", `"model":"gpt-fixture"`, `"MODEL":"gpt-fixture"`, false},
		{"conflicting repeated field", `"model":"gpt-fixture"`, `"model":"gpt-fixture","model":"other"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(billingApplicabilityFixture(at, billingApplicabilityEntry("responses_http", "unspecified", true)))
			require.NoError(t, err)
			modified := strings.Replace(string(raw), tc.replace, tc.with, 1)
			require.NotEqual(t, string(raw), modified)
			declaration := decodeUpstreamBillingApplicability([]byte(modified), at)
			if !tc.valid {
				require.Nil(t, declaration)
				return
			}
			require.NotNil(t, declaration)
			require.Equal(t, "gpt-fixture", declaration.Entries[0].Model)
			require.Empty(t, declaration.Entries[0].Conclusion, "supplier-provided conclusion must be dropped")
			require.Equal(t, "covered", declaration.verdict(&AvailabilityRequestScope{
				Model: "gpt-fixture", Protocol: "responses_http", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text",
			}, at))
		})
	}
	entries := make([]map[string]any, 129)
	for i := range entries {
		entries[i] = billingApplicabilityEntry("responses_http", "unspecified", true)
	}
	raw, err := json.Marshal(billingApplicabilityFixture(at, entries...))
	require.NoError(t, err)
	require.Nil(t, decodeUpstreamBillingApplicability(raw, at), "bounded contract must reject oversized entry lists")
	decl, err := json.Marshal(billingApplicabilityFixture(at, entries[0]))
	require.NoError(t, err)
	data := make(map[string]any)
	parseUpstreamBillingApplicabilityResponse([]byte(`{"rate_applicability":`+string(decl)+`,"rate_applicability":null}`), data, at)
	value, present := data[upstreamBillingApplicabilityKey]
	require.True(t, present)
	require.Nil(t, value, "an ambiguous envelope must not silently select either declaration")
}

func TestBillingApplicabilityReplayAndDowngrade(t *testing.T) {
	at := time.Now().UTC().Add(-time.Minute)
	for _, tc := range []struct {
		name           string
		offset         time.Duration
		remove, change bool
		allowed        bool
	}{
		{"same observation", 0, false, false, true},
		{"new observation", time.Second, false, true, true},
		{"late observation", -time.Second, false, false, false},
		{"same-time conflict", 0, false, true, false},
		{"silent support downgrade", time.Second, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := billingApplicabilityAccount(t, at, billingApplicabilityFixture(at, billingApplicabilityEntry("responses_http", "unspecified", true)))
			nextAt := at.Add(tc.offset)
			fixture := billingApplicabilityFixture(nextAt, billingApplicabilityEntry("responses_http", "unspecified", !tc.change))
			body := billingApplicabilityBody(t, nextAt, fixture)
			if tc.remove {
				var raw map[string]any
				require.NoError(t, json.Unmarshal(body, &raw))
				delete(raw, "rate_applicability")
				var err error
				body, err = json.Marshal(raw)
				require.NoError(t, err)
			}
			snapshot, rate := upstreamBillingRateSnapshotFromResult(account, 30, at.Add(time.Minute), upstreamBillingProbeHTTPResult{statusCode: 200, body: body}, 0.4)
			if tc.allowed {
				require.Equal(t, "ok", snapshot.Status)
				require.NotNil(t, rate)
			} else {
				require.Equal(t, "failed", snapshot.Status)
				require.Equal(t, "applicability_declaration_replayed", snapshot.LastError)
				require.Nil(t, rate)
				require.Equal(t, "fixture-1", stringMapValue(assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey]), "source_version"))
			}
		})
	}
}

func TestBillingApplicabilitySameObservationPriceConflict(t *testing.T) {
	at := time.Now().UTC().Add(-time.Second)
	fixture := billingApplicabilityFixture(at, billingApplicabilityEntry("responses_http", "unspecified", true))
	account := billingApplicabilityAccount(t, at, fixture)
	body := billingApplicabilityBody(t, at, fixture)
	var changed map[string]any
	require.NoError(t, json.Unmarshal(body, &changed))
	for _, key := range []string{"group_rate_multiplier", "resolved_rate_multiplier", "effective_rate_multiplier"} {
		changed[key] = 0.2
	}
	body, err := json.Marshal(changed)
	require.NoError(t, err)
	snapshot, rate := upstreamBillingRateSnapshotFromResult(account, 30, at.Add(time.Second), upstreamBillingProbeHTTPResult{statusCode: 200, body: body}, 0.4)
	require.Nil(t, rate)
	require.Equal(t, "applicability_declaration_replayed", snapshot.LastError)
	require.Equal(t, 0.4, snapshot.Data["resolved_rate_multiplier"])
}

func TestBillingApplicabilityPhysicalHTTP(t *testing.T) {
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.JSONEq(t, `{"model":"gpt-fixture","input":"hello"}`, string(body))
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(server.Close)
	at := time.Now().UTC().Add(-time.Second)
	account := billingApplicabilityAccount(t, at, billingApplicabilityFixture(at, billingApplicabilityEntry("responses_http", "unspecified", true)))
	account.Credentials["base_url"] = server.URL
	account.Status, account.Schedulable, account.GroupIDs = StatusActive, true, []int64{41}
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, &openAIProfitControlGate{groupID: 41, threshold: 0.5})
	for _, payload := range []string{`{"model":"gpt-fixture","input":"hello"}`, `{"model":"gpt-fixture","input":"hello","service_tier":"priority"}`} {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/responses", bytes.NewBufferString(payload))
		require.NoError(t, err)
		guarded, err := guardGatewayUpstreamRequest(req, account, repo, nil)
		if strings.Contains(payload, "priority") {
			require.True(t, IsOpenAITurnAdmissionError(err))
			require.False(t, IsOpenAIInitialAdmissionRejection(err), "a final-send denial does not authorize replay after earlier work")
			continue
		}
		require.NoError(t, err)
		resp, err := server.Client().Do(guarded)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusOK, resp.StatusCode)
	}
	require.EqualValues(t, 1, sends.Load(), "uncovered fast request must never reach the physical upstream")
}

func TestBillingApplicabilityReplayBodyAndLegacy(t *testing.T) {
	at := time.Now().UTC().Add(-time.Second)
	account := billingApplicabilityAccount(t, at, billingApplicabilityFixture(at, billingApplicabilityEntry("responses_http", "unspecified", true)))
	for _, tc := range []string{"mismatched replay", "missing replay", "encoded body", "legacy", "manual"} {
		t.Run(tc, func(t *testing.T) {
			candidate := *account
			candidate.Extra = mergeMap(nil, account.Extra)
			const body = `{"model":"gpt-fixture","input":"hello"}`
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://relay.example/v1/responses", bytes.NewBufferString(body))
			require.NoError(t, err)
			switch tc {
			case "mismatched replay":
				req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(`{"model":"other"}`)), nil }
			case "missing replay":
				req.GetBody = nil
			case "encoded body":
				req.Header.Set("Content-Encoding", "gzip")
			case "legacy":
				snapshot := decodeUpstreamBillingProbeSnapshot(candidate.Extra)
				delete(snapshot.Data, upstreamBillingApplicabilityKey)
				candidate.Extra[UpstreamBillingProbeExtraKey] = snapshot
				req.GetBody = nil
			case "manual":
				candidate.Extra[UpstreamBillingRateSyncEnabledExtraKey] = false
				req.GetBody = nil
			}
			_, err = guardUpstreamBillingRequest(t.Context(), &candidate, req)
			if tc == "legacy" || tc == "manual" {
				require.NoError(t, err)
			} else {
				require.True(t, IsOpenAITurnAdmissionError(err))
			}
			actual, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.Equal(t, body, string(actual))
		})
	}
}

func TestBillingApplicabilityZeroIsNotMissing(t *testing.T) {
	at := time.Now().UTC().Add(-time.Second)
	body := billingApplicabilityBody(t, at, billingApplicabilityFixture(at, billingApplicabilityEntry("responses_http", "unspecified", true)))
	var raw map[string]any
	require.NoError(t, json.Unmarshal(body, &raw))
	for _, key := range []string{"group_rate_multiplier", "resolved_rate_multiplier", "effective_rate_multiplier"} {
		raw[key] = 0
	}
	body, err := json.Marshal(raw)
	require.NoError(t, err)
	account := profitControlSyncedTestAccount(at)
	snapshot, rate := upstreamBillingRateSnapshotFromResult(account, 30, at, upstreamBillingProbeHTTPResult{statusCode: 200, body: body}, 0.4)
	require.Equal(t, "ok", snapshot.Status)
	require.Equal(t, 0.0, snapshot.Data["resolved_rate_multiplier"])
	require.Nil(t, rate, "explicit zero remains visible but does not silently disable quota cost accounting")
	account.Extra[UpstreamBillingProbeExtraKey] = snapshot
	require.True(t, IsOpenAITurnAdmissionError(guardUpstreamBillingApplicability(account, &AvailabilityRequestScope{
		Model: "gpt-fixture", Protocol: "responses_http", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text",
	})))
	preview := previewAccountProfitAdmission(account, true, 1, 1, at, nil)
	require.Equal(t, ProfitPreviewClassRejectedUpstreamRate, preview.Class)
	require.Contains(t, preview.Warnings, ProfitPreviewWarningScopeNotEvaluated)
}

func TestBillingApplicabilityPhysicalRetryRechecksExpiry(t *testing.T) {
	for _, source := range []string{"automatic", "manual"} {
		t.Run(source, func(t *testing.T) {
			at := time.Now().UTC().Add(-time.Minute)
			account := billingApplicabilityAccount(t, at, billingApplicabilityFixture(at, billingApplicabilityEntry("responses_http", "unspecified", true)))
			if source == "manual" {
				account = billingManualAccount()
				_, err := prepareUpstreamBillingManualApplicability(t.Context(), account, billingManualCommand(t, account, at, billingApplicabilityEntry("responses_http", "unspecified", true)), at)
				require.NoError(t, err)
			}
			account.GroupIDs = []int64{41}
			ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, &openAIProfitControlGate{groupID: 41, threshold: 0.5})
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://relay.example/v1/responses", bytes.NewBufferString(`{"model":"gpt-fixture","input":"hello"}`))
			require.NoError(t, err)
			svc := &OpenAIGatewayService{}
			req, err = svc.guardOpenAIProfitRequest(req, account)
			require.NoError(t, err, "entry admission has valid evidence")
			if source == "manual" {
				stored := assertions.Type[upstreamBillingManualApplicability](t, account.Extra[UpstreamBillingManualApplicabilityExtraKey])
				stored.ExpiresAt = time.Now().Add(-time.Second)
				account.Extra[UpstreamBillingManualApplicabilityExtraKey] = stored
			} else {
				snapshot := decodeUpstreamBillingProbeSnapshot(account.Extra)
				assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["expires_at"] = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
				account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			}
			// No HTTPUpstream is installed: a stale physical attempt must stop before
			// transport, submission accounting, or supplier-fault attribution.
			response, err := svc.doOpenAIProxyAttempt(req, account, runtimeProxyEgress{})
			require.Nil(t, response)
			var denied *OpenAITurnAdmissionError
			require.ErrorAs(t, err, &denied)
			require.Equal(t, "profit_upstream_scope_expired", denied.Reason)
			require.False(t, IsOpenAIInitialAdmissionRejection(err))
		})
	}
}
