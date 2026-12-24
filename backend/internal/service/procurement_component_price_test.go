package service

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

var terminalTextPriceCeilingFixture = strings.NewReplacer(
	`"input":"2.000"`, `"input":"1"`,
	`"output":"10"`, `"output":"5"`,
	`"cache_write":"2.5"`, `"cache_write":"1.25"`,
).Replace(priceCeilingFixture)

func procurementTerminalTextFixture(t *testing.T) (*ChannelService, ProcurementComponentPriceInput) {
	t.Helper()
	channels, in := procurementComponentPriceFixture(t)
	in.Product.Hydrated, in.Product.SubscriptionType = true, SubscriptionTypeStandard
	snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
	entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
	entry["price_reference"] = json.RawMessage(terminalTextPriceCeilingFixture)
	in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
	in.Account.Status, in.Account.Schedulable, in.Account.Concurrency = StatusActive, true, 2
	in.Account.GroupIDs = []int64{in.Product.ID}
	policy := `{"version":8,"revision":1,"min_rate":null,"max_rate":null,"sources":{"account_ids":null},"buckets":{"codes":null},"quality":"not_required","availability":"not_required","source_group_ids":null,"evidence_template":{"version":1,"code":"custom"},"text_cost":"required"}`
	require.NoError(t, json.Unmarshal([]byte(policy), &in.Product.ProcurementPolicy))
	channels.cache.Store(populateChannelCache(nil, map[int64]string{in.Product.ID: PlatformOpenAI}))
	return channels, in
}

func procurementMessagesTextFixture(t *testing.T, speed ...string) (*ChannelService, ProcurementComponentPriceInput) {
	t.Helper()
	channels, in := procurementTerminalTextFixture(t)
	in.Account.Platform, in.Product.Platform = PlatformAnthropic, PlatformAnthropic
	in.Request.PublicModel = "claude-fixture"
	body := `{"model":"claude-fixture","messages":[{"role":"user","content":"fixture"}],"service_tier":"standard_only","thinking":{"type":"disabled"},"stream":true,"max_tokens":8}`
	if len(speed) > 0 {
		in.Request.PublicModel = "claude-opus-5"
		body = strings.Replace(body, "claude-fixture", in.Request.PublicModel, 1)
		body = strings.TrimSuffix(body, "}") + `,"speed":"` + speed[0] + `"}`
	}
	request := httptest.NewRequest(http.MethodPost, "https://scope.invalid/v1/messages?beta=true", strings.NewReader(body))
	request.Header.Set("Anthropic-Version", "2023-06-01")
	scope := availabilityScopeForRequest(request, []byte(body))
	require.NotNil(t, scope)
	in.Request.Scope = *scope
	price := channels.pricingService.pricingData["gpt-fixture"]
	price.LiteLLMProvider = "anthropic"
	channels.pricingService.pricingData = map[string]*LiteLLMModelPricing{in.Request.PublicModel: price}
	snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
	declaration := assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])
	entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, declaration["entries"])[0])
	declaration["schema_version"] = 5
	entry["model"], entry["protocol"], entry["service_tier"], entry["capability"] = scope.Model, scope.Protocol, scope.ServiceTier, scope.Capability
	entry["thinking_mode"], entry["protocol_options"] = scope.ThinkingMode, scope.ProtocolOptions
	if len(speed) > 0 {
		declaration["schema_version"], entry["speed"] = 6, speed[0]
	}
	in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
	channels.cache.Store(populateChannelCache(nil, map[int64]string{in.Product.ID: PlatformAnthropic}))
	return channels, in
}

func TestProcurementMessagesTextCostSpeedBoundaries(t *testing.T) {
	for _, scenario := range []string{"fast", "standard", "undeclared", "wrong-speed", "legacy-version", "wrong-header", "unsupported-model", "discount", "zero-fast", "cheap-fast", "force-cache", "missing-price", "composite", "flex-floor", "context-floor", "cache-ttl"} {
		t.Run(scenario, func(t *testing.T) {
			speed := "fast"
			if scenario == "standard" {
				speed = "standard"
			}
			channels, in := procurementMessagesTextFixture(t, speed)
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			declaration := assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])
			entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, declaration["entries"])[0])
			ctx := context.WithValue(t.Context(), ctxkey.Group, in.Product)
			ctx = WithGatewayMessagesSelection(ctx, in.Request.PublicModel)
			downstream, want := .5, "pass"
			switch scenario {
			case "undeclared":
				delete(entry, "speed")
				want = "unknown"
			case "wrong-speed":
				entry["speed"], want = "standard", "unknown"
			case "legacy-version":
				declaration["schema_version"], want = 5, "unknown"
			case "wrong-header":
				in.Request.Scope.ProtocolOptions, want = strings.Repeat("a", 64), "unknown"
			case "unsupported-model":
				in.Request.Scope.Model, in.Request.PublicModel, entry["model"] = "claude-sonnet-4-6", "claude-sonnet-4-6", "claude-sonnet-4-6"
				ctx, want = WithGatewayMessagesSelection(ctx, in.Request.PublicModel), "unknown"
			case "discount":
				downstream, want = .01, "fail"
			case "zero-fast", "cheap-fast":
				fast := 0.0
				if scenario == "cheap-fast" {
					fast = .01
				}
				in.Product.ModelPricing = []ChannelModelPricing{{Models: []string{in.Request.PublicModel}, Platform: PlatformAnthropic, FastMultiplier: &fast}}
				want = "fail"
			case "force-cache":
				ctx, want = WithForceCacheBilling(ctx), "fail"
			case "missing-price":
				delete(channels.pricingService.pricingData[in.Request.PublicModel].DeclaredTokenPrices, "cache_read_input_token_cost")
				want = "unknown"
			case "composite":
				in.Product.Platform = PlatformComposite
				channels.cache.Store(populateChannelCache(nil, map[int64]string{in.Product.ID: PlatformComposite}))
				ctx = WithResolvedTargetPlatform(ctx, PlatformAnthropic)
			case "flex-floor":
				flex := .001
				in.Product.ModelPricing = []ChannelModelPricing{{Models: []string{in.Request.PublicModel}, Platform: PlatformAnthropic, FlexMultiplier: &flex}}
				want = "fail"
			case "cache-ttl":
				in.Account.Extra["cache_ttl_override_enabled"], in.Account.Extra["cache_ttl_override_target"] = true, "5m"
			case "context-floor":
				price := 1e-9
				in.Product.LongContextPricingEnabled = true
				in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, ModelPricing: []ChannelModelPricing{{Models: []string{in.Request.PublicModel}, Platform: PlatformAnthropic, Intervals: []PricingInterval{{MinTokens: 10, InputPrice: &price}}}}}
				channels.cache.Store(populateChannelCache([]Channel{*in.Channel}, map[int64]string{in.Product.ID: PlatformAnthropic}))
				want = "fail"
			}
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			out := procurementTextCostEvaluator(channels, in.Product, downstream, time.Now(), .1, .1)(ctx, in.Account, &in.Request.Scope)
			require.NotNil(t, out)
			require.Equal(t, want, out.State, "%+v", out)
			if want != "unknown" && downstream == .5 && scenario != "composite" {
				preview := channels.ProcurementComponentPrice(ctx, in)
				require.Equal(t, out.State, preview.State, "admin and terminal must use the same native settlement envelope")
			}
		})
	}
}

func TestProcurementMessagesTextCostNativeSelection(t *testing.T) {
	channels, in := procurementMessagesTextFixture(t)
	ctx := context.WithValue(t.Context(), ctxkey.Group, in.Product)
	ctx = WithGatewayMessagesSelection(ctx, in.Request.PublicModel)
	requirement := procurementTextCostEvaluator(channels, in.Product, .5, time.Now(), .1, .1)
	require.NotNil(t, requirement)
	result := requirement(ctx, in.Account, &in.Request.Scope)
	require.NotNil(t, result, "the original native selection must supply the native billing model")
	require.Equal(t, "pass", result.State, "%+v", result)
	require.Equal(t, 2, result.Version)
	require.Equal(t, in.Request.PublicModel, result.BillingModel)
	forced := requirement(WithForceCacheBilling(ctx), in.Account, &in.Request.Scope)
	require.NotNil(t, forced)
	require.Equal(t, "fail", forced.State, "supplier input cost cannot be compared to full-price input when the bill charges cache reads")
	for _, component := range forced.Components {
		if component.Code == "input" {
			require.Equal(t, "0", *component.Sale)
		}
	}
	preview := channels.ProcurementComponentPrice(t.Context(), in)
	require.Equal(t, "pass", preview.State, "admin previews share the original declared-price calculator")
}

func procurementGeminiTextFixture(t *testing.T, thinking string, stream bool) (*ChannelService, ProcurementComponentPriceInput, []byte) {
	t.Helper()
	channels, in := procurementTerminalTextFixture(t)
	in.Account.Platform, in.Product.Platform = PlatformGemini, PlatformGemini
	in.Account.Credentials = map[string]any{"api_key": "gemini-cost-fixture", "base_url": "https://fixture.example"}
	in.Request.PublicModel = "gemini-fixture"
	body := `{"contents":[{"role":"user","parts":[{"text":"scope"}]}]}`
	if thinking != "" {
		body = strings.TrimSuffix(body, "}") + `,"generationConfig":{"thinkingConfig":` + thinking + `}}`
	}
	action := "generateContent"
	if stream {
		action = "streamGenerateContent"
	}
	address, err := buildGeminiAIStudioModelActionURL("https://fixture.example", in.Request.PublicModel, action, stream)
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, address, strings.NewReader(body))
	scope := availabilityScopeForRequest(request, []byte(body))
	require.NotNil(t, scope)
	in.Request.Scope = *scope
	parsed, err := channels.pricingService.parsePricingData([]byte(`{"gemini-fixture":{"litellm_provider":"gemini","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0.0000002,"cache_creation_input_token_cost":0}}`))
	require.NoError(t, err)
	channels.pricingService.pricingData = parsed
	snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
	delete(snapshot.Data, "selected_group_id")
	declaration := assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])
	declaration["schema_version"] = 7
	entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, declaration["entries"])[0])
	entry["model"], entry["protocol"], entry["capability"] = scope.Model, scope.Protocol, scope.Capability
	entry["reasoning_effort"], entry["thinking_mode"], entry["thinking_budget"], entry["protocol_options"] = scope.ReasoningEffort, scope.ThinkingMode, scope.ThinkingBudget, scope.ProtocolOptions
	entry["price_reference"] = json.RawMessage(`{"version":2,"currency":"USD","unit":"per_1m_tokens_upper_bound_before_group_rate","components":{"input":"1","output":"5","cache_read":"0.1","cache_write":"0"},"coverage":{"context":"all","cache_retention":"all","extra_fees":"none"}}`)
	in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
	channels.cache.Store(populateChannelCache(nil, map[int64]string{in.Product.ID: PlatformGemini}))
	return channels, in, []byte(body)
}

func TestProcurementGeminiTextCostNativeSelection(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, thinking := range []string{"", `{"thinkingLevel":"high"}`, `{"thinkingBudget":-1}`, `{"thinkingBudget":0}`, `{"thinkingBudget":2048}`} {
			t.Run(strconv.FormatBool(stream)+"/"+thinking, func(t *testing.T) {
				channels, in, _ := procurementGeminiTextFixture(t, thinking, stream)
				ctx := WithGatewayGeminiSelection(context.WithValue(t.Context(), ctxkey.Group, in.Product), in.Request.PublicModel)
				out := procurementTextCostEvaluator(channels, in.Product, .5, time.Now(), .1, .1)(ctx, in.Account, &in.Request.Scope)
				require.NotNil(t, out, "native Gemini selection must carry the trusted billing model")
				require.Equal(t, "pass", out.State, "%+v", out)
				require.Equal(t, "pass", channels.ProcurementComponentPrice(ctx, in).State)
			})
		}
	}
}

func TestProcurementGeminiTextCostRejectsForeignPreview(t *testing.T) {
	channels, in, _ := procurementGeminiTextFixture(t, "", true)
	in.Account.Platform, in.Product.Platform = PlatformOpenAI, PlatformOpenAI
	channels.pricingService.pricingData[in.Request.PublicModel].LiteLLMProvider = "openai"
	channels.cache.Store(populateChannelCache(nil, map[int64]string{in.Product.ID: PlatformOpenAI}))
	out := channels.ProcurementComponentPrice(t.Context(), in)
	require.Equal(t, "unknown", out.State)
	require.Equal(t, "scope_unconfirmed", out.Reason)
}

func TestProcurementGeminiTextCostBoundaries(t *testing.T) {
	for _, scenario := range []string{"pass", "force-cache", "zero-sale", "discount", "price-rise", "missing-ceiling", "wrong-scope", "wrong-options", "internal", "missing-model", "foreign-selection", "apikey-mapping", "account-mapping", "response-billing", "channel-mapping-mismatch", "unused-channel-mapping", "composite", "wrong-platform", "oauth", "vertex", "parent", "gateway-view", "expired", "missing-price", "wrong-provider", "context-floor", "cheap-thinking", "zero-thinking", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			channels, in, _ := procurementGeminiTextFixture(t, `{"thinkingLevel":"high"}`, true)
			ctx := WithGatewayGeminiSelection(context.WithValue(t.Context(), ctxkey.Group, in.Product), in.Request.PublicModel)
			downstream, want := .5, "pass"
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
			switch scenario {
			case "force-cache":
				ctx, want = WithForceCacheBilling(ctx), "fail"
			case "zero-sale":
				downstream, want = 0, "fail"
			case "discount":
				downstream, want = .01, "fail"
			case "price-rise":
				entry["price_reference"], want = json.RawMessage(priceCeilingFixture), "fail"
			case "missing-ceiling":
				entry["price_reference"], want = json.RawMessage(priceReferenceFixture), "unknown"
			case "wrong-scope":
				in.Request.Scope.ReasoningEffort, want = "low", "unknown"
			case "wrong-options":
				in.Request.Scope.ProtocolOptions, want = strings.Repeat("a", 64), "unknown"
			case "internal":
				in.Request.Scope.Protocol, want = "gemini_internal_http", "nil"
			case "missing-model":
				ctx, want = t.Context(), "nil"
			case "foreign-selection":
				ctx, want = WithGatewayGeminiSelection(ctx, "other-model"), "nil"
			case "apikey-mapping":
				ctx, want = WithAPIKeyMappedModel(ctx, "other-model"), "nil"
			case "account-mapping":
				in.Account.Credentials["model_mapping"], want = map[string]any{in.Request.PublicModel: "other-model"}, "nil"
			case "response-billing", "channel-mapping-mismatch", "unused-channel-mapping":
				channel := Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, BillingModelSource: BillingModelSourceResponse}
				want = "nil"
				if scenario != "response-billing" {
					channel.BillingModelSource, channel.ModelMapping = BillingModelSourceRequested, map[string]map[string]string{PlatformGemini: {in.Request.PublicModel: "other-model"}}
					if scenario == "unused-channel-mapping" {
						channel.ModelMapping[PlatformGemini] = map[string]string{"other-model": in.Request.PublicModel}
						want = "pass"
					}
				}
				channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformGemini}))
			case "composite":
				in.Product.Platform = PlatformComposite
				ctx = WithGatewayGeminiSelection(WithResolvedTargetPlatform(ctx, PlatformGemini), in.Request.PublicModel)
				channels.cache.Store(populateChannelCache(nil, map[int64]string{in.Product.ID: PlatformComposite}))
			case "wrong-platform":
				in.Product.Platform, want = PlatformOpenAI, "nil"
			case "oauth":
				in.Account.Type, want = AccountTypeOAuth, "nil"
			case "vertex":
				in.Account.Type, want = AccountTypeServiceAccount, "nil"
			case "parent":
				parent := int64(12)
				in.Account.ParentAccountID, want = &parent, "nil"
			case "gateway-view":
				in.Account.gatewayProtocolSource, want = &Account{ID: 12, Type: AccountTypeGateway}, "nil"
			case "expired":
				snapshot.FreshUntil, want = probeTimePtr(time.Now().Add(-time.Second)), "unknown"
			case "missing-price":
				delete(channels.pricingService.pricingData[in.Request.PublicModel].DeclaredTokenPrices, "cache_read_input_token_cost")
				want = "unknown"
			case "wrong-provider":
				channels.pricingService.pricingData[in.Request.PublicModel].LiteLLMProvider, want = "openai", "unknown"
			case "context-floor":
				price := 1e-9
				in.Product.LongContextPricingEnabled = true
				channel := Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, ModelPricing: []ChannelModelPricing{{Models: []string{in.Request.PublicModel}, Platform: PlatformGemini, Intervals: []PricingInterval{{MinTokens: 10, InputPrice: &price}}}}}
				channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformGemini}))
				want = "fail"
			case "cheap-thinking", "zero-thinking":
				multiplier := .01
				if scenario == "zero-thinking" {
					multiplier = 0
				}
				in.Product.ModelPricing = []ChannelModelPricing{{Models: []string{in.Request.PublicModel}, Platform: PlatformGemini, ReasoningEffortMultipliers: map[string]float64{"high": multiplier}}}
				want = "fail"
				if scenario == "zero-thinking" {
					want = "pass"
				} // Native billing treats a non-positive effort multiplier as unset.
			case "cancel":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = "unknown"
			}
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			out := procurementTextCostEvaluator(channels, in.Product, downstream, time.Now(), .1, .1)(ctx, in.Account, &in.Request.Scope)
			if want == "nil" {
				require.Nil(t, out)
				return
			}
			require.NotNil(t, out)
			require.Equal(t, want, out.State, "%+v", out)
		})
	}
}

// Native Messages and Gemini do not have a physical price scope at selection.
// Hydrate the selected account, then withdraw only the current declaration:
// the selected copy must not authorize a subsequent physical send on its own.
func nativeProjectedTextSelection(t *testing.T, ctx context.Context, channels *ChannelService, in *ProcurementComponentPriceInput) (context.Context, *gatewayFinalAdmissionRepo) {
	t.Helper()
	full := in.Account
	projected := *full
	projected.Credentials, projected.Extra = nil, nil
	group := in.Product
	cache := &openAISnapshotCacheStub{snapshotAccounts: []*Account{&projected}, accountsByID: map[int64]*Account{full.ID: full}}
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Gateway.Scheduling.LoadBatchEnabled = true
	svc := &GatewayService{
		cfg: cfg, channelService: channels, concurrencyService: NewConcurrencyService(stubConcurrencyCache{}),
		schedulerSnapshot: &SchedulerSnapshotService{cfg: cfg, cache: cache, groupRepo: multiGroupRepoStub{groups: map[int64]*Group{group.ID: group}}},
	}
	ctx, _ = WithGatewayTokenRequestPricing(ctx)
	selectionCtx := svc.withGatewayProfitControlGate(ctx, &group.ID)
	gate := assertions.Type[*openAIProfitControlGate](t, selectionCtx.Value(openAIProfitControlGateCtxKey{}))
	require.NotNil(t, gate)
	evaluate := gate.textCost
	require.NotNil(t, evaluate)
	gate.textCost = func(ctx context.Context, account *Account, scope *AvailabilityRequestScope) *ProcurementComponentPricePreview {
		if ctx.Value(procurementActualScopeKey{}) == nil {
			t.Error("native candidate was priced before the physical request")
		}
		return evaluate(ctx, account, scope)
	}
	result, err := svc.SelectAccountWithLoadAwareness(selectionCtx, &group.ID, "", in.Request.PublicModel, nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.Acquired)
	require.NotNil(t, result.ReleaseFunc)
	t.Cleanup(result.ReleaseFunc)
	require.NotNil(t, result.Account)
	require.Equal(t, full.ID, result.Account.ID)
	require.True(t, upstreamBillingHasApplicability(result.Account))
	ctx = ContextWithSelectionProfitGate(ctx, result)
	require.Same(t, gate, ctx.Value(openAIProfitControlGateCtxKey{}))
	latest, vetoed, reason := svc.GatewayProfitControlVetoLatest(ctx, result.Account)
	require.False(t, vetoed, reason)
	in.Account = latest
	return ctx, &gatewayFinalAdmissionRepo{latest: full}
}

func checkNativeDeclarationWithdrawal(t *testing.T, repo *gatewayFinalAdmissionRepo, send func(string)) {
	t.Helper()
	full := repo.latest
	withdrawn := *full
	withdrawn.Extra = maps.Clone(full.Extra)
	probe := decodeUpstreamBillingProbeSnapshot(full.Extra)
	delete(probe.Data, upstreamBillingApplicabilityKey)
	withdrawn.Extra[UpstreamBillingProbeExtraKey] = probe
	repo.latest = &withdrawn
	send("procurement_text_cost_unavailable")
	repo.latest = full
	send("")
}

func TestProcurementGeminiTextCostForwardNativeRecovery(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(strconv.FormatBool(stream), func(t *testing.T) {
			channels, in, body := procurementGeminiTextFixture(t, `{"thinkingLevel":"high"}`, stream)
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sends.Add(1)
				require.Equal(t, in.Account.GetCredential("api_key"), r.Header.Get("X-Goog-Api-Key"))
				require.Contains(t, r.URL.Path, "/models/"+in.Request.Scope.Model+":")
				_, _ = io.Copy(io.Discard, r.Body)
				response := `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":20,"candidatesTokenCount":30,"thoughtsTokenCount":10}}`
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					response = "data: " + response + "\n\n"
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				_, _ = io.WriteString(w, response)
			}))
			defer server.Close()
			in.Account.Credentials["base_url"] = server.URL
			ctx := WithGatewayGeminiSelection(context.WithValue(t.Context(), ctxkey.Group, in.Product), in.Request.PublicModel)
			ctx, repo := nativeProjectedTextSelection(t, ctx, channels, &in)
			cfg := &config.Config{}
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			native := &GeminiMessagesCompatService{cfg: cfg, accountRepo: repo, httpUpstream: availabilityWSHTTPUpstream{client: server.Client()}}
			action := "generateContent"
			if stream {
				action = "streamGenerateContent"
			}
			send := func(callCtx context.Context, payload []byte, reason string) {
				t.Helper()
				before := sends.Load()
				c, _ := newAntigravityCompatContext(http.MethodPost, "/v1beta/models/"+in.Request.PublicModel+":"+action, payload)
				c.Request = c.Request.WithContext(callCtx)
				result, err := native.ForwardNative(callCtx, c, in.Account, in.Request.PublicModel, action, stream, payload)
				if reason != "" {
					var denied *OpenAITurnAdmissionError
					require.ErrorAs(t, err, &denied)
					require.Equal(t, reason, denied.Reason)
					require.Nil(t, result)
					require.Equal(t, before, sends.Load(), "local cost rejection must send nothing")
					return
				}
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, "high", optionalStringValue(result.ReasoningEffort))
				require.Equal(t, 20, result.Usage.CacheReadInputTokens)
				require.Equal(t, before+1, sends.Load())
			}
			checkNativeDeclarationWithdrawal(t, repo, func(reason string) { send(ctx, body, reason) })
			const publicAlias = "public-alias"
			channel := Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, BillingModelSource: BillingModelSourceChannelMapped,
				ModelMapping: map[string]map[string]string{PlatformGemini: {publicAlias: in.Request.Scope.Model}}}
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformGemini}))
			aliasCtx := context.WithValue(ctx, ctxkey.RequestedPublicModel, publicAlias)
			in.Account.Credentials["model_mapping"] = map[string]any{publicAlias: "unused-account-model"}
			send(aliasCtx, body, "")
			in.Account.Credentials["model_mapping"] = map[string]any{in.Request.Scope.Model: "other-model"}
			send(aliasCtx, body, "procurement_text_cost_unavailable")
			in.Account.Credentials["model_mapping"] = map[string]any{in.Request.Scope.Model: in.Request.Scope.Model}
			send(aliasCtx, body, "")
			channel.BillingModelSource = BillingModelSourceUpstream
			channel.ModelMapping[PlatformGemini][publicAlias] = "account-alias"
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformGemini}))
			in.Request.PublicModel = "account-alias"
			in.Account.Credentials["model_mapping"] = map[string]any{"account-alias": in.Request.Scope.Model}
			send(aliasCtx, body, "") // ForwardNative must put the final mapped model in the URL.
			in.Account.Credentials["model_mapping"] = map[string]any{"account-alias": "other-model"}
			send(aliasCtx, body, "procurement_text_cost_unavailable")
			channels.cache.Store(populateChannelCache(nil, map[int64]string{in.Product.ID: PlatformGemini}))
			in.Request.PublicModel = publicAlias
			in.Account.Credentials["model_mapping"] = map[string]any{publicAlias: in.Request.Scope.Model}
			send(aliasCtx, body, "")
			delete(in.Account.Credentials, "model_mapping")
			send(aliasCtx, body, "procurement_text_cost_unavailable")
			in.Request.PublicModel = in.Request.Scope.Model
			channels.cache.Store(populateChannelCache(nil, map[int64]string{in.Product.ID: PlatformGemini}))
			send(WithForceCacheBilling(ctx), body, "procurement_text_cost_failed")
			for _, changed := range []string{
				strings.Replace(string(body), `"high"`, `"low"`, 1),
				strings.TrimSuffix(string(body), "}") + `,"cachedContent":"cachedContents/fixture"}`,
				strings.TrimSuffix(string(body), "}") + `,"tools":[{"functionDeclarations":[{"name":"tool"}]}]}`,
				`{"contents":[{"parts":[{"inlineData":{"mimeType":"image/png","data":"fixture"}}]}]}`,
			} {
				send(ctx, []byte(changed), "procurement_text_cost_unavailable")
			}
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
			original := entry["price_reference"]
			entry["price_reference"] = json.RawMessage(priceCeilingFixture)
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			send(ctx, body, "procurement_text_cost_failed")
			entry["price_reference"] = original
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			send(ctx, body, "")
			require.EqualValues(t, 6, sends.Load())
		})
	}
}

func TestProcurementMessagesTextCostBoundaries(t *testing.T) {
	for _, scenario := range []string{"pass", "force-cache", "zero-sale", "discount", "price-rise", "missing-ceiling", "wrong-scope", "wrong-protocol", "wrong-options", "missing-model", "foreign-selection", "mapped-selection", "apikey-mapping", "account-mapping", "response-billing", "channel-mapping-mismatch", "unused-channel-mapping", "composite", "wrong-platform", "oauth", "managed", "parent", "gateway-view", "expired", "mimic-deduction", "mimic-without-deduction", "cache-ttl", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			channels, in := procurementMessagesTextFixture(t)
			ctx := context.WithValue(t.Context(), ctxkey.Group, in.Product)
			ctx = WithGatewayMessagesSelection(ctx, in.Request.PublicModel)
			downstream, want := .5, "pass"
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			declaration := assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])
			entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, declaration["entries"])[0])
			switch scenario {
			case "force-cache":
				ctx, want = WithForceCacheBilling(ctx), "fail"
			case "zero-sale":
				downstream, want = 0, "fail"
			case "discount":
				downstream, want = .01, "fail"
			case "price-rise":
				entry["price_reference"], want = json.RawMessage(strings.Replace(terminalTextPriceCeilingFixture, `"1"`, `"10"`, 1)), "fail"
			case "missing-ceiling":
				entry["price_reference"], want = json.RawMessage(priceReferenceFixture), "unknown"
			case "wrong-scope":
				in.Request.Scope.ThinkingMode, want = "adaptive", "unknown"
			case "wrong-protocol":
				in.Request.Scope.Protocol, want = "responses_http", "nil"
			case "wrong-options":
				in.Request.Scope.ProtocolOptions, want = strings.Repeat("a", 64), "unknown"
			case "missing-model":
				ctx, want = t.Context(), "nil"
			case "foreign-selection":
				ctx, want = WithGatewayMessagesSelection(ctx, "other-model"), "nil"
			case "mapped-selection":
				ctx, want = WithGatewayOpenAISelection(ctx, in.Request.PublicModel, "other-model"), "nil"
			case "apikey-mapping":
				ctx, want = WithAPIKeyMappedModel(ctx, "other-model"), "nil"
			case "account-mapping":
				in.Account.Credentials["model_mapping"], want = map[string]any{in.Request.PublicModel: "other-model"}, "nil"
			case "response-billing", "channel-mapping-mismatch", "unused-channel-mapping":
				channel := Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, BillingModelSource: BillingModelSourceResponse}
				want = "nil"
				if scenario != "response-billing" {
					channel.BillingModelSource, channel.ModelMapping = BillingModelSourceRequested, map[string]map[string]string{PlatformAnthropic: {in.Request.PublicModel: "other-model"}}
					if scenario == "unused-channel-mapping" {
						channel.ModelMapping[PlatformAnthropic] = map[string]string{"other-model": in.Request.PublicModel}
						want = "pass"
					}
				}
				channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformAnthropic}))
			case "composite":
				in.Product.Platform = PlatformComposite
				ctx = WithResolvedTargetPlatform(ctx, PlatformAnthropic)
				ctx = WithGatewayMessagesSelection(ctx, in.Request.PublicModel)
				channels.cache.Store(populateChannelCache(nil, map[int64]string{in.Product.ID: PlatformComposite}))
			case "wrong-platform":
				in.Product.Platform, want = PlatformOpenAI, "nil"
			case "oauth":
				in.Account.Type, want = AccountTypeOAuth, "nil"
			case "managed":
				in.Account.AuthConnectionID, want = "other-connection", "unknown"
			case "parent":
				parent := int64(12)
				in.Account.ParentAccountID, want = &parent, "nil"
			case "gateway-view":
				in.Account.gatewayProtocolSource, want = &Account{ID: 12, Type: AccountTypeGateway}, "nil"
			case "expired":
				snapshot.FreshUntil, want = probeTimePtr(time.Now().Add(-time.Second)), "unknown"
			case "mimic-deduction":
				in.Account.Extra[anthropicMimicClaudeCodeExtraKey], in.Account.Extra["anthropic_mimic_claude_code_deduct_tokens"] = true, true
				want = "nil"
			case "mimic-without-deduction":
				in.Account.Extra[anthropicMimicClaudeCodeExtraKey] = true
			case "cache-ttl":
				in.Account.Extra["cache_ttl_override_enabled"], in.Account.Extra["cache_ttl_override_target"] = true, "5m"
			case "cancel":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = "unknown"
			}
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			result := procurementTextCostEvaluator(channels, in.Product, downstream, time.Now(), .1, .1)(ctx, in.Account, &in.Request.Scope)
			if want == "nil" {
				require.Nil(t, result)
				if scenario == "mimic-deduction" {
					require.Equal(t, "unknown", channels.ProcurementComponentPrice(t.Context(), in).State, "admin preview must not grant a stronger result than the terminal")
				}
				return
			}
			require.NotNil(t, result)
			require.Equal(t, want, result.State, "%+v", result)
		})
	}
}

func TestProcurementMessagesTextCostPhysicalHTTPRecovery(t *testing.T) {
	for _, speed := range []string{"", "standard", "fast"} {
		t.Run("speed="+speed, func(t *testing.T) {
			channels, in := procurementMessagesTextFixture(t)
			if speed != "" {
				channels, in = procurementMessagesTextFixture(t, speed)
			}
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sends.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				_, _ = w.Write([]byte(`{"fixture":true}`))
			}))
			defer server.Close()
			in.Account.Credentials["base_url"] = server.URL
			ctx := context.WithValue(t.Context(), ctxkey.Group, in.Product)
			ctx = WithGatewayMessagesSelection(ctx, in.Request.PublicModel)
			ctx, repo := nativeProjectedTextSelection(t, ctx, channels, &in)
			native := &GatewayService{cfg: &config.Config{}, accountRepo: repo, httpUpstream: availabilityWSHTTPUpstream{client: server.Client()}}
			body := `{"model":"claude-fixture","messages":[{"role":"user","content":"fixture"}],"service_tier":"standard_only","thinking":{"type":"disabled"},"stream":true,"max_tokens":8}`
			if speed != "" {
				body = strings.Replace(body, "claude-fixture", in.Request.PublicModel, 1)
				body = strings.TrimSuffix(body, "}") + `,"speed":"` + speed + `"}`
			}
			send := func(ctx context.Context, payload, key, reason string) {
				t.Helper()
				before := sends.Load()
				request, err := http.NewRequestWithContext(ctx, http.MethodPost, buildAnthropicMessagesURL(server.URL), strings.NewReader(payload))
				require.NoError(t, err)
				request.Header.Set("Anthropic-Version", "2023-06-01")
				request.Header.Set("X-Api-Key", key)
				request.Header.Set(APIKeyGroupHeader, "42")
				response, err := native.doGatewayUpstream(request, "", in.Account)
				if reason != "" {
					var denied *OpenAITurnAdmissionError
					require.ErrorAs(t, err, &denied)
					require.Equal(t, reason, denied.Reason)
					require.Equal(t, before, sends.Load(), "local policy rejection must not reach the upstream")
					require.Nil(t, response)
					return
				}
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, response.StatusCode)
				require.NoError(t, response.Body.Close())
				require.Equal(t, before+1, sends.Load())
			}
			key := in.Account.GetCredential("api_key")
			checkNativeDeclarationWithdrawal(t, repo, func(reason string) { send(ctx, body, key, reason) })
			const publicAlias = "public-alias"
			channel := Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, BillingModelSource: BillingModelSourceChannelMapped,
				ModelMapping: map[string]map[string]string{PlatformAnthropic: {publicAlias: in.Request.Scope.Model}}}
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformAnthropic}))
			aliasCtx := context.WithValue(ctx, ctxkey.RequestedPublicModel, publicAlias)
			in.Account.Credentials["model_mapping"] = map[string]any{publicAlias: "unused-account-model"}
			send(aliasCtx, body, key, "")
			in.Account.Credentials["model_mapping"] = map[string]any{in.Request.Scope.Model: "other-model"}
			send(aliasCtx, body, key, "procurement_text_cost_unavailable")
			in.Account.Credentials["model_mapping"] = map[string]any{in.Request.Scope.Model: in.Request.Scope.Model}
			send(aliasCtx, body, key, "")
			channel.BillingModelSource = BillingModelSourceUpstream
			channel.ModelMapping[PlatformAnthropic][publicAlias] = "account-alias"
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformAnthropic}))
			in.Account.Credentials["model_mapping"] = map[string]any{"account-alias": in.Request.Scope.Model}
			send(aliasCtx, body, key, "")
			in.Account.Credentials["model_mapping"] = map[string]any{"account-alias": "other-model"}
			send(aliasCtx, body, key, "procurement_text_cost_unavailable")
			channels.cache.Store(populateChannelCache(nil, map[int64]string{in.Product.ID: PlatformAnthropic}))
			in.Account.Credentials["model_mapping"] = map[string]any{publicAlias: in.Request.Scope.Model}
			send(aliasCtx, body, key, "")
			delete(in.Account.Credentials, "model_mapping")
			send(aliasCtx, body, key, "procurement_text_cost_unavailable")
			keyCtx := WithAPIKeyMappedModel(aliasCtx, "key-alias")
			channel.BillingModelSource = BillingModelSourceUpstream
			channel.ModelMapping[PlatformAnthropic] = map[string]string{publicAlias: "shadowed-channel", "key-alias": "account-alias"}
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformAnthropic}))
			keyCtx = WithGatewayChannelMapping(keyCtx, channels.ResolveChannelMapping(keyCtx, in.Product.ID, "key-alias"))
			in.Account.Credentials["model_mapping"] = map[string]any{"account-alias": in.Request.Scope.Model}
			send(keyCtx, body, key, "")
			in.Account.Credentials["model_mapping"] = map[string]any{"account-alias": "other-model"}
			send(keyCtx, body, key, "procurement_text_cost_unavailable")
			in.Account.Credentials["model_mapping"] = map[string]any{"account-alias": in.Request.Scope.Model}
			send(keyCtx, body, key, "")
			delete(channel.ModelMapping[PlatformAnthropic], "key-alias")
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformAnthropic}))
			send(keyCtx, body, key, "procurement_text_cost_unavailable")
			channel.ModelMapping[PlatformAnthropic]["key-alias"] = "account-alias"
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformAnthropic}))
			send(keyCtx, body, key, "")
			channel.BillingModelSource = BillingModelSourceRequested
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformAnthropic}))
			staleCtx := WithGatewayChannelMapping(keyCtx, channels.ResolveChannelMapping(keyCtx, in.Product.ID, "key-alias"))
			channel.BillingModelSource = BillingModelSourceUpstream
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformAnthropic}))
			send(staleCtx, body, key, "procurement_text_cost_unavailable")
			send(keyCtx, body, key, "")
			send(aliasCtx, body, key, "procurement_text_cost_unavailable")
			delete(in.Account.Credentials, "model_mapping")
			channels.cache.Store(populateChannelCache(nil, map[int64]string{in.Product.ID: PlatformAnthropic}))
			send(ctx, body, "other-fixture", "procurement_text_cost_unavailable")
			send(WithForceCacheBilling(ctx), body, key, "procurement_text_cost_failed")
			otherSpeed := "fast"
			if speed == "fast" {
				otherSpeed = "standard"
			}
			if speed != "" {
				otherBody := strings.Replace(body, `"speed":"`+speed+`"`, `"speed":"`+otherSpeed+`"`, 1)
				send(ctx, otherBody, key, "procurement_text_cost_unavailable")
			}
			for _, extra := range []string{`,"speed":"` + otherSpeed + `"`, `,"tools":[{"name":"search"}]`, `,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"fixture"}}]}]`} {
				send(ctx, strings.TrimSuffix(body, "}")+extra+"}", key, "procurement_text_cost_unavailable")
			}
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
			entry["price_reference"] = json.RawMessage(strings.Replace(terminalTextPriceCeilingFixture, `"1"`, `"10"`, 1))
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			send(ctx, body, key, "procurement_text_cost_failed")
			entry["price_reference"] = json.RawMessage(terminalTextPriceCeilingFixture)
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			send(ctx, body, key, "")
			require.EqualValues(t, 10, sends.Load())
		})
	}
}

func TestProcurementClientFunctionPhysicalHTTPAndRecovery(t *testing.T) {
	for _, engine := range []string{"openai", "native"} {
		for _, scenario := range []string{"pass", "history", "legacy-text", "v4-text", "missing-price", "v1-price", "price-rise", "duplicate-conflict", "wrong-group", "stale", "zero", "fast", "free-fast", "composite", "server-tool", "media", "disabled"} {
			t.Run(engine+"/"+scenario, func(t *testing.T) {
				channels, in := procurementTerminalTextFixture(t)
				billingGroup := in.Product
				body := `{"model":"gpt-fixture","input":"fixture","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]}`
				switch scenario {
				case "history":
					body = `{"model":"gpt-fixture","input":[{"type":"function_call_output","call_id":"call_fixture","output":"result"}]}`
				case "server-tool":
					body = strings.TrimSuffix(body, "}") + `,"tool_choice":"required","tools":[{"type":"web_search"}]}`
				case "media":
					body = strings.TrimSuffix(body, "}") + `,"input":[{"role":"user","content":[{"type":"input_image","image_url":"fixture"}]}]}`
				}
				snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
				declaration := assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])
				entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, declaration["entries"])[0])
				declaration["schema_version"], entry["capability"] = 4, "client_function"
				allowed := scenario == "pass" || scenario == "history" || scenario == "zero" || scenario == "fast" || scenario == "free-fast" || scenario == "composite" || scenario == "disabled"
				switch scenario {
				case "legacy-text":
					declaration["schema_version"] = 1
					delete(entry, "capability")
				case "v4-text":
					entry["capability"] = "text"
				case "missing-price":
					delete(entry, "price_reference")
				case "v1-price":
					entry["price_reference"] = json.RawMessage(priceReferenceFixture)
				case "price-rise", "disabled":
					entry["price_reference"] = json.RawMessage(strings.Replace(terminalTextPriceCeilingFixture, `"1"`, `"4"`, 1))
					if scenario == "disabled" {
						in.Product.ProcurementPolicy.TextCost = "not_required"
					}
				case "duplicate-conflict":
					other := map[string]any{}
					for k, v := range entry {
						other[k] = v
					}
					other["price_reference"] = json.RawMessage(priceReferenceFixture)
					declaration["entries"] = []any{entry, other}
				case "wrong-group":
					snapshot.Data["selected_group_id"] = "43"
				case "stale":
					snapshot.FreshUntil = probeTimePtr(time.Now().Add(-time.Second))
				case "zero":
					entry["price_reference"] = json.RawMessage(`{"version":2,"currency":"USD","unit":"per_1m_tokens_upper_bound_before_group_rate","components":{"input":"0","output":"0","cache_read":"0","cache_write":"0"},"coverage":{"context":"all","cache_retention":"all","extra_fees":"none"}}`)
				case "fast", "free-fast":
					body = strings.TrimSuffix(body, "}") + `,"service_tier":"priority"}`
					entry["service_tier"], in.Product.FreeOpenAIFast = "priority", scenario == "free-fast"
				case "composite":
					parent := *in.Product
					parent.ID, parent.Platform, parent.ProcurementPolicy = in.Product.ID+100, PlatformComposite, nil
					billingGroup = &parent
				}
				in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
				var sends atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					sends.Add(1)
					actual, err := io.ReadAll(r.Body)
					if err != nil || string(actual) != body {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					_, _ = w.Write([]byte(`{"fixture":true}`))
				}))
				defer server.Close()
				in.Account.Credentials["base_url"] = server.URL
				gate := &openAIProfitControlGate{groupID: in.Product.ID, platform: PlatformOpenAI, threshold: .4,
					procurementPolicy: in.Product.ProcurementPolicy.Clone(), procurementGroup: func(context.Context) (*Group, error) { return in.Product, nil },
					textCost: procurementTextCostEvaluator(channels, billingGroup, .5, time.Now(), .1, .1)}
				ctx := context.WithValue(t.Context(), ctxkey.RequestedPublicModel, "gpt-fixture")
				ctx = context.WithValue(ctx, openAIProfitControlGateCtxKey{}, gate)
				send := func() error {
					req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/responses", strings.NewReader(body))
					require.NoError(t, err)
					req.Header.Set("Authorization", "Bearer "+in.Account.GetCredential("api_key"))
					req.Header.Set("X-Sub2API-Group-ID", "42")
					upstream := availabilityWSHTTPUpstream{client: server.Client()}
					var res *http.Response
					if engine == "openai" {
						svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: &turnAdmissionRepo{account: in.Account}, httpUpstream: upstream}
						res, err = svc.doOpenAIUpstream(req, "", in.Account)
					} else {
						svc := &GatewayService{cfg: &config.Config{}, accountRepo: gatewayProfitAccountRepo{account: in.Account}, httpUpstream: upstream}
						res, err = svc.doGatewayUpstream(req, "", in.Account)
					}
					if res != nil {
						require.Equal(t, http.StatusOK, res.StatusCode)
						require.NoError(t, res.Body.Close())
					}
					return err
				}
				err := send()
				if allowed {
					require.NoError(t, err)
					require.EqualValues(t, 1, sends.Load())
				} else {
					require.True(t, IsOpenAITurnAdmissionError(err), "%v", err)
					require.Zero(t, sends.Load(), "rejection must produce no upstream generation")
					declaration["schema_version"], declaration["entries"], entry["capability"] = 4, []any{entry}, "client_function"
					entry["price_reference"] = json.RawMessage(terminalTextPriceCeilingFixture)
					snapshot.Data["selected_group_id"], snapshot.FreshUntil = "42", probeTimePtr(time.Now().Add(time.Minute))
					in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
					body = `{"model":"gpt-fixture","input":"fixture","tools":[{"type":"function","name":"lookup"}]}`
					require.NoError(t, send(), "a restored exact contract must recover without a restart")
					require.EqualValues(t, 1, sends.Load())
				}
			})
		}
	}
}

func TestProcurementTextCostPhysicalHTTPAndRecovery(t *testing.T) {
	for _, engine := range []string{"openai", "native", "openai-chat", "native-chat"} {
		t.Run(engine, func(t *testing.T) {
			channels, in := procurementTerminalTextFixture(t)
			body, path := `{"model":"gpt-fixture","input":"fixture"}`, "/v1/responses"
			if strings.HasSuffix(engine, "-chat") {
				body, path = `{"model":"gpt-fixture","messages":[{"role":"user","content":"fixture"}]}`, "/v1/chat/completions"
				in.Request.Scope.Protocol = "chat_http"
				snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
				entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
				entry["protocol"] = in.Request.Scope.Protocol
				in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			}
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sends.Add(1)
				payload, err := io.ReadAll(r.Body)
				if err != nil || string(payload) != body {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_, _ = w.Write([]byte(`{"fixture":true}`))
			}))
			defer server.Close()
			in.Account.Credentials["base_url"] = server.URL
			gate := &openAIProfitControlGate{groupID: in.Product.ID, platform: PlatformOpenAI, threshold: .4,
				procurementPolicy: in.Product.ProcurementPolicy.Clone(),
				procurementGroup:  func(context.Context) (*Group, error) { return in.Product, nil },
				textCost:          procurementTextCostEvaluator(channels, in.Product, .5, time.Now(), .1, .1)}
			ctx := context.WithValue(t.Context(), ctxkey.RequestedPublicModel, "gpt-fixture")
			ctx = context.WithValue(ctx, openAIProfitControlGateCtxKey{}, gate)
			upstream := availabilityWSHTTPUpstream{client: server.Client()}
			openai := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: &turnAdmissionRepo{account: in.Account}, httpUpstream: upstream}
			native := &GatewayService{cfg: &config.Config{}, accountRepo: gatewayProfitAccountRepo{account: in.Account}, httpUpstream: upstream}
			send := func(body, key, reason string) {
				t.Helper()
				before := sends.Load()
				request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+path, strings.NewReader(body))
				require.NoError(t, err)
				request.Header.Set("Authorization", "Bearer "+key)
				request.Header.Set("X-Sub2API-Group-ID", "42")
				var response *http.Response
				if strings.HasPrefix(engine, "openai") {
					response, err = openai.doOpenAIUpstream(request, "", in.Account)
				} else {
					response, err = native.doGatewayUpstream(request, "", in.Account)
				}
				if reason != "" {
					var denied *OpenAITurnAdmissionError
					require.ErrorAs(t, err, &denied)
					require.Equal(t, reason, denied.Reason)
					require.False(t, IsOpenAIInitialAdmissionRejection(err), "a physical-send veto does not certify that no earlier work occurred")
					require.Nil(t, response)
					require.Equal(t, before, sends.Load(), "denial must precede physical transport")
					return
				}
				require.NoError(t, err)
				require.NotNil(t, response)
				require.Equal(t, http.StatusOK, response.StatusCode)
				require.NoError(t, response.Body.Close())
				require.Equal(t, before+1, sends.Load())
			}
			key := in.Account.GetCredential("api_key")
			send(body, key, "")
			const publicModel = "public-alias"
			channel := Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, BillingModelSource: BillingModelSourceChannelMapped,
				ModelMapping: map[string]map[string]string{PlatformOpenAI: {publicModel: "gpt-fixture"}}}
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
			ctx = context.WithValue(ctx, ctxkey.RequestedPublicModel, publicModel)
			// The physical target did not change, but the response can now lower
			// the sale after the send. Recheck the source even on a warm route.
			channel.BillingModelSource = BillingModelSourceResponse
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
			send(body, key, "procurement_text_cost_unavailable")
			channel.BillingModelSource = BillingModelSourceChannelMapped
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
			send(body, key, "")
			in.Account.Credentials["model_mapping"] = map[string]any{publicModel: "unused-account-model"}
			send(body, key, "")
			in.Account.Credentials["model_mapping"] = map[string]any{"gpt-fixture": "other-model"}
			send(body, key, "procurement_text_cost_unavailable")
			in.Account.Credentials["model_mapping"] = map[string]any{"gpt-*": "other-model"}
			send(body, key, "procurement_text_cost_unavailable")
			in.Account.Credentials["model_mapping"] = map[string]any{"gpt-fixture": "gpt-fixture"}
			send(body, key, "")
			channel.BillingModelSource = BillingModelSourceUpstream
			channel.ModelMapping[PlatformOpenAI][publicModel] = "account-alias"
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
			in.Account.Credentials["model_mapping"] = map[string]any{"account-alias": "gpt-fixture"}
			send(body, key, "")
			in.Account.Credentials["model_mapping"] = map[string]any{"account-alias": "other-model"}
			send(body, key, "procurement_text_cost_unavailable")
			channels.cache.Store(populateChannelCache(nil, map[int64]string{in.Product.ID: PlatformOpenAI}))
			in.Account.Credentials["model_mapping"] = map[string]any{publicModel: "gpt-fixture"}
			send(body, key, "")
			delete(in.Account.Credentials, "model_mapping")
			send(body, key, "procurement_text_cost_unavailable")
			channel.BillingModelSource = BillingModelSourceChannelMapped
			channel.ModelMapping[PlatformOpenAI][publicModel] = "other-model"
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
			send(body, key, "procurement_text_cost_unavailable")
			channel.ModelMapping[PlatformOpenAI][publicModel] = "gpt-fixture"
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
			baseCtx := ctx
			ctx = WithAPIKeyMappedModel(ctx, "key-alias")
			channel.BillingModelSource = BillingModelSourceUpstream
			channel.ModelMapping[PlatformOpenAI] = map[string]string{publicModel: "shadowed-channel", "key-alias": "account-alias"}
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
			ctx = WithGatewayChannelMapping(ctx, channels.ResolveChannelMapping(ctx, in.Product.ID, "key-alias"))
			in.Account.Credentials["model_mapping"] = map[string]any{"account-alias": "gpt-fixture"}
			send(body, key, "")
			in.Account.Credentials["model_mapping"] = map[string]any{"account-alias": "other-model"}
			send(body, key, "procurement_text_cost_unavailable")
			in.Account.Credentials["model_mapping"] = map[string]any{"account-alias": "gpt-fixture"}
			send(body, key, "")
			delete(channel.ModelMapping[PlatformOpenAI], "key-alias")
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
			send(body, key, "procurement_text_cost_unavailable")
			channel.ModelMapping[PlatformOpenAI]["key-alias"] = "account-alias"
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
			send(body, key, "")
			admittedKeyCtx := ctx
			channel.BillingModelSource = BillingModelSourceRequested
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
			ctx = WithGatewayChannelMapping(ctx, channels.ResolveChannelMapping(ctx, in.Product.ID, "key-alias"))
			channel.BillingModelSource = BillingModelSourceUpstream
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
			send(body, key, "procurement_text_cost_unavailable")
			ctx = admittedKeyCtx
			send(body, key, "")
			ctx = baseCtx
			send(body, key, "procurement_text_cost_unavailable")
			delete(in.Account.Credentials, "model_mapping")
			channel.BillingModelSource = BillingModelSourceChannelMapped
			channel.ModelMapping[PlatformOpenAI] = map[string]string{publicModel: "gpt-fixture"}
			channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
			send(body, "different-fixture-key", "procurement_text_cost_unavailable")
			send(strings.TrimSuffix(body, "}")+`,"tools":[{"type":"web_search"}]}`, key, "procurement_text_cost_unavailable")
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
			entry["price_reference"] = json.RawMessage(strings.Replace(terminalTextPriceCeilingFixture, `"1"`, `"3.200000001"`, 1))
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			send(body, key, "procurement_text_cost_failed")
			entry["price_reference"] = json.RawMessage(priceReferenceFixture)
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			send(body, key, "procurement_text_cost_unavailable")
			entry["price_reference"] = json.RawMessage(terminalTextPriceCeilingFixture)
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			send(body, key, "")
			channels.pricingService.mu.Lock()
			channels.pricingService.pricingData = nil
			channels.pricingService.mu.Unlock()
			send(body, key, "procurement_text_cost_unavailable")
			in.Product.ProcurementPolicy.TextCost = "not_required"
			send(body, key, "") // Turning the requirement off preserves legacy sends without a catalog.
			require.EqualValues(t, 12, sends.Load())
		})
	}
}

func TestProcurementTextCostInitialSendReselectRequiresZeroEarlierSends(t *testing.T) {
	for _, state := range []string{"first", "after-send", "recovery", "no-scope", "unknown"} {
		t.Run(state, func(t *testing.T) {
			channels, in := procurementTerminalTextFixture(t)
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				sends.Add(1)
				_, _ = w.Write([]byte(`{"fixture":true}`))
			}))
			defer server.Close()
			in.Account.Credentials["base_url"] = server.URL
			ctx := context.WithValue(t.Context(), ctxkey.RequestedPublicModel, "gpt-fixture")
			ctx = context.WithValue(ctx, openAIProfitControlGateCtxKey{}, &openAIProfitControlGate{
				groupID: in.Product.ID, platform: PlatformOpenAI, threshold: .4,
				procurementPolicy: in.Product.ProcurementPolicy.Clone(),
				procurementGroup:  func(context.Context) (*Group, error) { return in.Product, nil },
				textCost:          procurementTextCostEvaluator(channels, in.Product, .5, time.Now(), .1, .1)})
			if state != "no-scope" {
				var scope *priorityAttemptScope
				ctx, scope = withPriorityAttemptScope(ctx, "gpt-fixture", "/v1/responses")
				defer scope.finish(nil)
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: &turnAdmissionRepo{account: in.Account},
				httpUpstream: availabilityWSHTTPUpstream{client: server.Client()}}
			send := func() (*http.Response, error) {
				request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-fixture","input":"fixture"}`))
				require.NoError(t, err)
				request.Header.Set("Authorization", "Bearer "+in.Account.GetCredential("api_key"))
				request.Header.Set("X-Sub2API-Group-ID", "42")
				return svc.doOpenAIUpstream(request, "", in.Account)
			}
			if state == "after-send" {
				response, err := send()
				require.NoError(t, err)
				require.NoError(t, response.Body.Close())
			}
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
			entry["price_reference"] = json.RawMessage(strings.Replace(terminalTextPriceCeilingFixture, `"1"`, `"3.200000001"`, 1))
			if state == "unknown" {
				entry["price_reference"] = json.RawMessage(priceReferenceFixture)
			}
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			if state == "recovery" {
				ctx = markAgentIdentityTaskRecoveryTried(ctx)
			}
			response, err := send()
			require.Nil(t, response)
			var denied *OpenAITurnAdmissionError
			require.ErrorAs(t, err, &denied)
			want := "procurement_text_cost_failed"
			if state == "unknown" {
				want = "procurement_text_cost_unavailable"
			}
			require.Equal(t, want, denied.Reason)
			require.Equal(t, state == "first", IsOpenAIInitialAdmissionRejection(err))
			if state == "after-send" {
				require.EqualValues(t, 1, sends.Load(), "a successful earlier attempt must not be replayed")
			} else {
				require.Zero(t, sends.Load())
			}
		})
	}
}

func TestProcurementCompositeTextCostUsesParentSaleAndMemberPolicy(t *testing.T) {
	for _, engine := range []string{"openai", "native"} {
		for _, scenario := range []string{"catalog", "parent-card-cheap", "member-card-cheap", "parent-channel-cheap", "member-channel-cheap", "other-provider-card", "foreign-group-cheap", "foreign-group-high-first", "foreign-group-request", "foreign-exact-own-wildcard", "wrong-target", "wrong-forced-target", "invalid-forced-target", "zero-sale", "user-discount", "free-fast", "stale", "wrong-key", "wrong-group", "tools", "disabled"} {
			t.Run(engine+"/"+scenario, func(t *testing.T) {
				channels, in := procurementTerminalTextFixture(t)
				member := in.Product
				parent := *member
				parent.ID, parent.Platform, parent.ProcurementPolicy = member.ID+100, PlatformComposite, nil
				member.RateMultiplier = 99
				parent.ProfitMinMargin, parent.ProfitSafetyBuffer = .49, .49 // Only the member owns these constraints.
				var sends atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					sends.Add(1)
					_, _ = w.Write([]byte(`{"fixture":true}`))
				}))
				defer server.Close()
				in.Account.Credentials["base_url"] = server.URL
				body, key, want := `{"model":"gpt-fixture","input":"fixture"}`, in.Account.GetCredential("api_key"), ""
				cheap, high, perRequest := .01e-6, 100e-6, 99.0
				card := ChannelModelPricing{Models: []string{"gpt-fixture"}, Platform: PlatformOpenAI, InputPrice: &cheap}
				var configured []Channel
				switch scenario {
				case "parent-card-cheap":
					parent.ModelPricing, want = []ChannelModelPricing{card}, "procurement_text_cost_failed"
				case "member-card-cheap":
					member.ModelPricing = []ChannelModelPricing{card}
				case "parent-channel-cheap":
					configured = []Channel{{ID: 2, Status: StatusActive, GroupIDs: []int64{parent.ID}, ModelPricing: []ChannelModelPricing{card}}}
					want = "procurement_text_cost_failed"
				case "member-channel-cheap":
					configured = []Channel{{ID: 2, Status: StatusActive, GroupIDs: []int64{member.ID}, ModelPricing: []ChannelModelPricing{card}}}
				case "other-provider-card":
					card.Platform = PlatformAnthropic
					configured = []Channel{{ID: 2, Status: StatusActive, GroupIDs: []int64{parent.ID}, ModelPricing: []ChannelModelPricing{card}}}
				case "foreign-group-cheap", "foreign-group-high-first", "foreign-group-request", "foreign-exact-own-wildcard":
					foreign := card.Clone()
					foreign.Platform = PlatformAnthropic
					parent.ModelPricing = []ChannelModelPricing{foreign}
					switch scenario {
					case "foreign-group-high-first", "foreign-exact-own-wildcard":
						foreign.InputPrice = &high
						if scenario == "foreign-exact-own-wildcard" {
							card.Models = []string{"gpt-*"}
						}
						parent.ModelPricing, want = []ChannelModelPricing{foreign, card}, "procurement_text_cost_failed"
					case "foreign-group-request":
						parent.ModelPricing[0].BillingMode, parent.ModelPricing[0].PerRequestPrice = BillingModePerRequest, &perRequest
					}
				case "zero-sale", "user-discount":
					parent.RateMultiplier, want = 0, openAIProfitFilterReasonThreshold
					if scenario == "user-discount" {
						parent.RateMultiplier = .1
					}
				case "free-fast":
					parent.FreeOpenAIFast = true
					body = strings.TrimSuffix(body, "}") + `,"service_tier":"priority"}`
				case "wrong-key":
					key, want = "not-the-wire-key", "procurement_text_cost_unavailable"
				case "wrong-group":
					// Fixed-group wire evidence is withdrawn before account rebinding.
					want = "procurement_text_cost_unavailable"
				case "tools":
					body, want = strings.TrimSuffix(body, "}")+`,"tools":[{"type":"web_search"}]}`, "procurement_text_cost_unavailable"
				case "disabled":
					member.ProcurementPolicy.TextCost = "not_required"
				}
				snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
				entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
				if scenario == "free-fast" {
					entry["service_tier"] = "priority"
				}
				if scenario == "stale" {
					snapshot.FreshUntil, want = probeTimePtr(time.Now().Add(-time.Second)), "profit_upstream_rate_unavailable"
				}
				in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
				channels.cache.Store(populateChannelCache(configured, map[int64]string{parent.ID: PlatformComposite, member.ID: PlatformOpenAI}))
				ctx := context.WithValue(profitControlTestCtx(&parent), ctxkey.RequestedPublicModel, "gpt-fixture")
				switch scenario {
				case "wrong-target":
					ctx, want = WithResolvedTargetPlatform(ctx, PlatformAnthropic), "procurement_text_cost_unavailable"
				case "wrong-forced-target", "invalid-forced-target":
					forced := PlatformAnthropic
					if scenario == "invalid-forced-target" {
						forced = PlatformComposite
					}
					ctx, want = context.WithValue(ctx, ctxkey.ForcePlatform, forced), "procurement_text_cost_unavailable"
				}
				snapshotService := NewSchedulerSnapshotService(nil, nil, nil, profitControlGroupRepo{group: member}, nil)
				upstream := availabilityWSHTTPUpstream{client: server.Client()}
				openai := &OpenAIGatewayService{cfg: &config.Config{}, schedulerSnapshot: snapshotService, channelService: channels, accountRepo: &turnAdmissionRepo{account: in.Account}, httpUpstream: upstream}
				native := &GatewayService{cfg: &config.Config{}, schedulerSnapshot: snapshotService, channelService: channels, accountRepo: gatewayProfitAccountRepo{account: in.Account}, httpUpstream: upstream}
				if engine == "openai" {
					ctx, _ = openai.WithOpenAIRequestPricingContext(ctx, &member.ID)
				} else {
					ctx, _ = WithGatewayTokenRequestPricing(ctx)
					ctx = native.withGatewayProfitControlGate(ctx, &member.ID)
				}
				// The selection snapshot owns group policy; this physical-send
				// fixture reads its account directly through the original repo.
				openai.schedulerSnapshot, native.schedulerSnapshot = nil, nil
				gate, _ := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
				require.NotNil(t, gate)
				require.Equal(t, member.ID, gate.groupID)
				require.Equal(t, parent.ID, gate.userGroupRate.groupID)
				require.InDelta(t, parent.RateMultiplier*.8, gate.threshold, 1e-12)
				request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/responses", strings.NewReader(body))
				require.NoError(t, err)
				request.Header.Set("Authorization", "Bearer "+key)
				request.Header.Set("X-Sub2API-Group-ID", "42")
				if scenario == "wrong-group" {
					request.Header.Set("X-Sub2API-Group-ID", "43")
				}
				var response *http.Response
				if engine == "openai" {
					response, err = openai.doOpenAIUpstream(request, "", in.Account)
				} else {
					response, err = native.doGatewayUpstream(request, "", in.Account)
				}
				if want != "" {
					var denied *OpenAITurnAdmissionError
					require.ErrorAs(t, err, &denied)
					require.Equal(t, want, denied.Reason)
					require.Nil(t, response)
					require.Zero(t, sends.Load())
					return
				}
				require.NoError(t, err, "a fully priced composite request must use its parent sale, not reject the parent platform")
				require.NoError(t, response.Body.Close())
				require.EqualValues(t, 1, sends.Load())
			})
		}
	}
}

func TestProcurementTextCostUsesRequestPricingInstant(t *testing.T) {
	channels, in := procurementTerminalTextFixture(t)
	at := time.Now().UTC().Truncate(time.Minute).Add(-30 * time.Second)
	price := 4e-6
	card := ChannelModelPricing{Models: []string{"gpt-fixture"}, Platform: PlatformOpenAI, InputPrice: &price,
		TimePricing: &ChannelTimePricing{Timezone: "UTC", Periods: []ChannelTimePricingPeriod{{StartTime: at.Add(-time.Second).Format("15:04:05"), EndTime: at.Add(time.Second).Format("15:04:05"), Multiplier: .1}}}}
	channels.cache.Store(populateChannelCache([]Channel{{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, ModelPricing: []ChannelModelPricing{card}}}, map[int64]string{in.Product.ID: PlatformOpenAI}))
	ctx := context.WithValue(t.Context(), ctxkey.RequestedPublicModel, "gpt-fixture")
	evaluate := procurementTextCostEvaluator(channels, in.Product, .5, at, .1, .1)
	result := evaluate(ctx, in.Account, &in.Request.Scope)
	require.NotNil(t, result)
	require.Equal(t, "fail", result.State, "%+v", result)
	require.Equal(t, "0.1", *result.Components[0].Sale, "use the admitted time, not the later physical send time")
	result = procurementTextCostEvaluator(channels, in.Product, .5, time.Now(), .1, .1)(ctx, in.Account, &in.Request.Scope)
	require.Equal(t, "pass", result.State, "%+v", result)
}

func TestProcurementTextCostIncludesNativeResponseTierFloor(t *testing.T) {
	for _, requested := range []string{"unspecified", "priority"} {
		t.Run(requested, func(t *testing.T) {
			channels, in := procurementTerminalTextFixture(t)
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
			entry["service_tier"], in.Request.Scope.ServiceTier = requested, requested
			entry["price_reference"] = json.RawMessage(priceCeilingFixture)
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			named := in
			product := *in.Product
			product.ProcurementPolicy = nil
			named.Product = &product
			preview := channels.ProcurementComponentPrice(t.Context(), named)
			require.Equal(t, "pass", preview.State, "the named-tier administrative preview remains its original contract")
			require.Equal(t, "fail", channels.ProcurementComponentPrice(t.Context(), in).State, "required-policy previews must not display a misleading pass for admission")
			tier := requested
			if tier == "unspecified" {
				tier = ""
			}
			result := &OpenAIForwardResult{ServiceTier: &tier, UpstreamResponseServiceTier: "flex"}
			resolution := ApplyOpenAIServiceTierBillingResolution(in.Account, result)
			require.True(t, resolution.Downgraded)
			require.Equal(t, "flex", *result.ServiceTier, "the actual native bill may settle below the requested tier")
			ctx := context.WithValue(t.Context(), ctxkey.RequestedPublicModel, "gpt-fixture")
			strict := procurementTextCostEvaluator(channels, in.Product, .5, time.Now(), .1, .1)(ctx, in.Account, &in.Request.Scope)
			require.NotNil(t, strict)
			require.Equal(t, "fail", strict.State, "do not authorize a cost that exceeds the lower native settlement price")
		})
	}
	for _, responseBilling := range []bool{false, true} {
		t.Run("custom_fast_price/response_billing="+strconv.FormatBool(responseBilling), func(t *testing.T) {
			channels, in := procurementTerminalTextFixture(t)
			in.Account.Extra[OpenAIResponseTierBillingEnabledKey] = responseBilling
			fast := .1
			in.Product.ModelPricing = []ChannelModelPricing{{Models: []string{"gpt-fixture"}, Platform: PlatformOpenAI, FastMultiplier: &fast}}
			ctx := context.WithValue(t.Context(), ctxkey.RequestedPublicModel, "gpt-fixture")
			strict := procurementTextCostEvaluator(channels, in.Product, .5, time.Now(), .1, .1)(ctx, in.Account, &in.Request.Scope)
			require.Equal(t, "fail", strict.State, "native price settings may invert tier ranks; do not assume Flex is always the minimum")
			require.Equal(t, responseBilling, in.Account.Extra[OpenAIResponseTierBillingEnabledKey], "the conservative calculation must not enable response-tier billing")
		})
	}
}

func TestProcurementTextCostSchedulerProjectedCandidates(t *testing.T) {
	for _, path := range []struct {
		name            string
		advanced, batch bool
	}{
		{"advanced", true, true}, {"legacy_batch", false, true}, {"legacy_single", false, false},
	} {
		t.Run(path.name, func(t *testing.T) {
			svc, _, _, _ := ticketSchedulerFixture(t, path.advanced, path.batch)
			channels, in := procurementTerminalTextFixture(t)
			full := in.Account
			full.Extra["openai_passthrough"] = true
			projected := *full
			projected.Credentials = nil
			projected.Extra = map[string]any{"openai_passthrough": true}
			cache := &ticketCountingSnapshotCache{openAISnapshotCacheStub: &openAISnapshotCacheStub{snapshotAccounts: []*Account{&projected}, accountsByID: map[int64]*Account{full.ID: full}}}
			svc.cfg.Gateway.OpenAICodexTicket.Enabled = false
			svc.channelService = channels
			svc.accountRepo = schedulerTestOpenAIAccountRepo{accounts: []Account{*full}}
			svc.schedulerSnapshot = &SchedulerSnapshotService{cfg: svc.cfg, cache: cache, groupRepo: guardianAffinityGroupRepo{group: in.Product}, accountRepo: svc.accountRepo}
			ctx := context.WithValue(profitControlTestCtx(in.Product), ctxkey.RequestedPublicModel, "gpt-fixture")
			ctx, _ = svc.WithOpenAIRequestPricingContext(ctx, &in.Product.ID)
			ctx = svc.WithUpstreamBillingCandidateRequest(ctx, httptest.NewRequest(http.MethodPost, "/v1/responses", nil), []byte(`{"model":"gpt-fixture","input":"fixture"}`))
			selected, _, err := svc.SelectAccountWithScheduler(ctx, &in.Product.ID, "", "", "gpt-fixture", nil, OpenAIUpstreamTransportAny, false)
			require.NoError(t, err)
			require.NotNil(t, selected)
			if selected.ReleaseFunc != nil {
				defer selected.ReleaseFunc()
			}
			require.Equal(t, full.ID, selected.Account.ID)
			require.True(t, upstreamBillingRateSyncEnabled(selected.Account))
			require.Equal(t, 1, cache.batchReads)
			require.False(t, upstreamBillingRateSyncEnabled(&projected))
		})
	}
}

func TestProcurementTextCostCandidateHydration(t *testing.T) {
	for _, name := range []string{
		"not_required", "excluded", "gateway_view", "mixed_tickets", "lost_group", "changed_platform",
		"changed_type", "paused", "missing", "partial_batch", "read_failure", "cancelled",
	} {
		t.Run(name, func(t *testing.T) {
			svc, snapshot, ticket, groupID := ticketSchedulerFixture(t, true, true)
			_, in := procurementTerminalTextFixture(t)
			full := in.Account
			full.GroupIDs = []int64{groupID}
			projected := ticketSchedulerProjection(t, full)
			if name != "mixed_tickets" && name != "partial_batch" {
				snapshot.snapshotAccounts = nil
			}
			snapshot.snapshotAccounts = append(snapshot.snapshotAccounts, projected)
			snapshot.accountsByID[full.ID] = full
			cache := &ticketCountingSnapshotCache{openAISnapshotCacheStub: snapshot}
			svc.schedulerSnapshot.cache = cache
			gate := &openAIProfitControlGate{groupID: groupID, procurementPolicy: in.Product.ProcurementPolicy}
			ctx := context.WithValue(context.Background(), openAIProfitControlGateCtxKey{}, gate)
			var excluded map[int64]struct{}
			switch name {
			case "not_required":
				gate.procurementPolicy.TextCost = "not_required"
			case "excluded":
				excluded = map[int64]struct{}{full.ID: {}}
			case "gateway_view":
				projected.gatewayProtocolSource = full
			case "lost_group":
				full.GroupIDs = []int64{groupID + 1}
			case "changed_platform":
				full.Platform = PlatformAnthropic
			case "changed_type":
				full.Type = AccountTypeOAuth
			case "paused":
				full.Schedulable = false
			case "partial_batch":
				// Leave the projected account missing, with valid accounts in both batches.
				for i := range schedulerAccountReadBatchSize {
					account, view := *full, *projected
					account.ID = int64(10000 + i)
					view.ID = account.ID
					snapshot.snapshotAccounts = append(snapshot.snapshotAccounts, &view)
					snapshot.accountsByID[account.ID] = &account
				}
				fallthrough
			case "missing":
				delete(snapshot.accountsByID, full.ID)
				svc.schedulerSnapshot.accountRepo = &schedulerBatchRepoStub{}
			case "read_failure":
				cache.err = ErrSchedulerCacheNotReady
				svc.schedulerSnapshot.cfg = svc.cfg // Disable database fallback.
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			got, err := svc.listSchedulableAccountsForRequest(ctx, &groupID, PlatformOpenAI, "gpt-6-astra", false, excluded)
			switch name {
			case "not_required", "excluded", "gateway_view":
				require.NoError(t, err)
				require.Zero(t, cache.batchReads)
				require.Len(t, got, 1)
				require.False(t, upstreamBillingRateSyncEnabled(&got[0]))
				require.Same(t, projected.gatewayProtocolSource, got[0].gatewayProtocolSource)
			case "partial_batch":
				require.NoError(t, err)
				require.Equal(t, 2, cache.batchReads)
				require.Len(t, got, schedulerAccountReadBatchSize+1)
				require.Contains(t, got[0].Extra, openAICodexTicketExtraKey("gpt-6-astra"))
				for i, a := range got[1:] {
					require.Equal(t, int64(10000+i), a.ID)
					require.True(t, upstreamBillingRateSyncEnabled(&a))
				}
			case "mixed_tickets":
				require.NoError(t, err)
				require.Equal(t, 1, cache.batchReads)
				require.Len(t, got, 2)
				require.Equal(t, ticket.ID, got[0].ID)
				require.Contains(t, got[0].Extra, openAICodexTicketExtraKey("gpt-6-astra"))
				require.True(t, upstreamBillingRateSyncEnabled(&got[1]))
			case "cancelled":
				require.ErrorIs(t, err, context.Canceled)
				require.Zero(t, cache.batchReads)
				require.Empty(t, got)
			case "read_failure":
				require.ErrorIs(t, err, ErrSchedulerCacheNotReady)
				require.Equal(t, 1, cache.batchReads)
				require.Empty(t, got)
			default:
				require.NoError(t, err)
				require.Equal(t, 1, cache.batchReads)
				require.Empty(t, got)
			}
		})
	}
}

func TestProcurementTextCostSchedulersPreserveHealthyStickyAndRelease(t *testing.T) {
	for _, engine := range []string{"true", "false"} {
		t.Run(engine, func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
			channels, in := procurementTerminalTextFixture(t)
			_, other := procurementTerminalTextFixture(t)
			first, second := in.Account, other.Account
			first.ID, second.ID = 901, 902
			var sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sends.Add(1); _, _ = w.Write([]byte(`{"fixture":true}`)) }))
			defer server.Close()
			first.Credentials["base_url"], second.Credentials["base_url"] = server.URL, server.URL
			second.Credentials["api_key"] = "standby-fixture-key"
			first.Extra["openai_passthrough"], second.Extra["openai_passthrough"] = true, true
			cache := &stubGatewayCache{sessionBindings: map[string]int64{"openai:text-cost-sticky": first.ID}}
			concurrency := &upstreamCostTrackingConcurrencyCache{loadMap: map[int64]*AccountLoadInfo{first.ID: {AccountID: first.ID}, second.ID: {AccountID: second.ID}}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, channelService: channels, cache: cache, httpUpstream: availabilityWSHTTPUpstream{client: server.Client()},
				rateLimitService: newOpenAIAdvancedSchedulerRateLimitService(engine), concurrencyService: NewConcurrencyService(concurrency)}
			for _, state := range []string{"healthy", "over", "missing", "recovered"} {
				snapshot := decodeUpstreamBillingProbeSnapshot(first.Extra)
				entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
				entry["price_reference"] = json.RawMessage(terminalTextPriceCeilingFixture)
				switch state {
				case "over":
					entry["price_reference"] = json.RawMessage(strings.Replace(terminalTextPriceCeilingFixture, `"1"`, `"4"`, 1))
				case "missing":
					entry["price_reference"] = nil
				}
				first.Extra[UpstreamBillingProbeExtraKey] = snapshot
				svc.accountRepo = schedulerTestOpenAIAccountRepo{accounts: []Account{*first, *second}}
				ctx := context.WithValue(profitControlTestCtx(in.Product), ctxkey.RequestedPublicModel, "gpt-fixture")
				ctx, _ = svc.WithOpenAIRequestPricingContext(ctx, &in.Product.ID)
				gate := assertions.Type[*openAIProfitControlGate](t, ctx.Value(openAIProfitControlGateCtxKey{}))
				gate.procurementGroup = func(context.Context) (*Group, error) { return in.Product, nil }
				body := `{"model":"gpt-fixture","input":"fixture"}`
				ctx = svc.WithUpstreamBillingCandidateRequest(ctx, httptest.NewRequest(http.MethodPost, "/v1/responses", nil), []byte(body))
				selected, _, err := svc.SelectAccountWithScheduler(ctx, &in.Product.ID, "", "text-cost-sticky", "gpt-fixture", nil, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				require.NotNil(t, selected)
				want := first.ID
				if state == "over" || state == "missing" {
					want = second.ID
				}
				require.Equal(t, want, selected.Account.ID, state)
				require.True(t, selected.Acquired)
				require.NotNil(t, selected.ReleaseFunc)
				svc.accountRepo = &turnAdmissionRepo{account: selected.Account}
				request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/responses", strings.NewReader(body))
				require.NoError(t, err)
				request.Header.Set("Authorization", "Bearer "+selected.Account.GetCredential("api_key"))
				request.Header.Set("X-Sub2API-Group-ID", "42")
				response, err := svc.doOpenAIUpstream(request, "", selected.Account)
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, response.StatusCode)
				require.NoError(t, response.Body.Close())
				if selected.ReleaseFunc != nil {
					selected.ReleaseFunc()
				}
				require.Equal(t, first.ID, cache.sessionBindings["openai:text-cost-sticky"], "candidate checks must not replace the existing session binding")
				require.Zero(t, cache.deletedSessions["openai:text-cost-sticky"])
			}
			require.EqualValues(t, 4, sends.Load(), "only the selected eligible supplier is physically called")
			require.Equal(t, 4, concurrency.totalAcquires())
			require.Equal(t, 2, concurrency.releaseCount(first.ID))
			require.Equal(t, 2, concurrency.releaseCount(second.ID))
		})
	}
}

func TestProcurementTextCostWSBridgeSelection(t *testing.T) {
	for _, engine := range []string{"true", "false"} {
		t.Run(engine, func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
			channels, in := procurementTerminalTextFixture(t)
			_, standby := procurementTerminalTextFixture(t)
			first, second := in.Account, standby.Account
			first.ID, second.ID = 901, 902
			setQuote := func(account *Account, httpPrice bool) {
				account.Extra["openai_responses_supported"] = true
				snapshot := decodeUpstreamBillingProbeSnapshot(account.Extra)
				ws := billingApplicabilityEntry("responses_ws_v2", "unspecified", true)
				httpEntry := billingApplicabilityEntry("responses_http", "unspecified", true)
				ws["price_reference"] = json.RawMessage(terminalTextPriceCeilingFixture)
				if httpPrice {
					httpEntry["price_reference"] = json.RawMessage(terminalTextPriceCeilingFixture)
				}
				snapshot.Data[upstreamBillingApplicabilityKey] = billingApplicabilityFixture(*snapshot.ReceivedAt, ws, httpEntry)
				account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			}
			const modeKey = "openai_apikey_responses_websockets_v2_mode"
			const binding = "openai:ws-text-cost"
			cache := &stubGatewayCache{sessionBindings: map[string]int64{binding: first.ID}}
			slots := &upstreamCostTrackingConcurrencyCache{loadMap: map[int64]*AccountLoadInfo{first.ID: {AccountID: first.ID}, second.ID: {AccountID: second.ID}}}
			svc := &OpenAIGatewayService{cfg: passthroughLifecycleConfig(), channelService: channels, cache: cache,
				rateLimitService: newOpenAIAdvancedSchedulerRateLimitService(engine), concurrencyService: NewConcurrencyService(slots)}
			request := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
			request.Header.Set("Upgrade", "websocket")
			const target = "gpt-fixture"
			for _, tc := range []struct {
				name, primary, backup string
				threshold             int64
				smart, options        string
				noHTTP, noBackupHTTP  bool
				changeTo              string
				want                  int64
			}{
				{name: "healthy", primary: OpenAIWSIngressModeCtxPool, backup: OpenAIWSIngressModePassthrough, want: first.ID},
				// An applicable HTTP route alone is not a text price. Never borrow the WS ceiling.
				{name: "bridge", primary: OpenAIWSIngressModeHTTPBridge, backup: OpenAIWSIngressModePassthrough, noHTTP: true, want: second.ID},
				{name: "empty", primary: OpenAIWSIngressModeHTTPBridge, backup: OpenAIWSIngressModeHTTPBridge, noHTTP: true, noBackupHTTP: true},
				{name: "fixed-priced", primary: OpenAIWSIngressModeHTTPBridge, backup: OpenAIWSIngressModePassthrough, want: first.ID},
				{name: "fixed-backup", primary: OpenAIWSIngressModeHTTPBridge, backup: OpenAIWSIngressModeHTTPBridge, noHTTP: true, want: second.ID},
				{name: "fixed-to-native", primary: OpenAIWSIngressModeHTTPBridge, backup: OpenAIWSIngressModePassthrough, changeTo: OpenAIWSIngressModeCtxPool, want: first.ID},
				// Only passthrough knows the final routing size before normalization.
				{name: "size", primary: OpenAIWSIngressModePassthrough, backup: OpenAIWSIngressModeCtxPool, threshold: 1, want: second.ID},
				{name: "smart", primary: OpenAIWSIngressModeCtxPool, backup: OpenAIWSIngressModePassthrough, threshold: 1 << 20, smart: "auto", options: `,"store":true,"max_output_tokens":8000`},
				{name: "shadow", primary: OpenAIWSIngressModePassthrough, backup: OpenAIWSIngressModeHTTPBridge, threshold: 1 << 20, smart: "shadow", options: `,"store":true,"max_output_tokens":8000`, want: first.ID},
				{name: "stateless", primary: OpenAIWSIngressModePassthrough, backup: OpenAIWSIngressModeHTTPBridge, threshold: 1 << 20, smart: "http", options: `,"store":false`, want: first.ID},
				{name: "recovered", primary: OpenAIWSIngressModeCtxPool, backup: OpenAIWSIngressModePassthrough, changeTo: OpenAIWSIngressModeHTTPBridge, want: first.ID},
			} {
				t.Run(tc.name, func(t *testing.T) {
					svc.schedulerSnapshot = nil
					setQuote(first, !tc.noHTTP)
					setQuote(second, !tc.noBackupHTTP)
					ws := &svc.cfg.Gateway.OpenAIWS
					ws.HTTPBridgeEnabled, ws.HTTPBridgeThresholdBytes = tc.threshold > 0, tc.threshold
					ws.SmartProtocol = config.GatewayOpenAIWSSmartProtocolConfig{Enabled: tc.smart != "", Mode: tc.smart}
					body := `{"type":"response.create","model":"public-alias","input":"fixture"` + tc.options + `}`
					first.Extra[modeKey], second.Extra[modeKey] = tc.primary, tc.backup
					svc.accountRepo = schedulerTestOpenAIAccountRepo{accounts: []Account{*first, *second}}
					ctx := WithOpenAIWSTurnBillingModel(profitControlTestCtx(in.Product), "public-alias", target, ChannelMappingResult{MappedModel: target})
					ctx, _ = svc.WithOpenAIRequestPricingContext(ctx, &in.Product.ID)
					gate := assertions.Type[*openAIProfitControlGate](t, ctx.Value(openAIProfitControlGateCtxKey{}))
					gate.procurementGroup = func(context.Context) (*Group, error) { return in.Product, nil }
					ctx = svc.WithUpstreamBillingWSCandidateRequest(ctx, request, []byte(body), target, nil)
					acquired, released := slots.totalAcquires(), slots.releaseCount(tc.want)
					selected, _, err := svc.SelectAccountWithSchedulerForCapability(ctx, &in.Product.ID, "", "ws-text-cost", target, nil,
						OpenAIUpstreamTransportResponsesWebsocketV2Ingress, OpenAIEndpointCapabilityChatCompletions, false, false, true, PlatformOpenAI)
					if tc.want == 0 {
						require.ErrorIs(t, err, ErrNoAvailableAccounts)
						require.Nil(t, selected)
						require.Equal(t, acquired, slots.totalAcquires())
					} else {
						require.NoError(t, err)
						require.NotNil(t, selected)
						require.True(t, selected.Acquired)
						require.NotNil(t, selected.ReleaseFunc)
						selected.ReleaseFunc()
						require.Equal(t, tc.want, selected.Account.ID)
						require.Equal(t, acquired+1, slots.totalAcquires())
						require.Equal(t, released+1, slots.releaseCount(tc.want))
					}
					if tc.changeTo != "" {
						// A mode change while waiting for a slot invalidates the original quote.
						changed := *first
						changed.Extra = maps.Clone(first.Extra)
						changed.Extra[modeKey] = tc.changeTo
						svc.schedulerSnapshot = NewSchedulerSnapshotService(&gatewayProfitSnapshotCache{account: &changed}, nil, gatewayProfitAccountRepo{}, nil, nil)
						latest, vetoed, reason := svc.ProfitControlVetoLatest(ctx, selected.Account)
						require.Same(t, &changed, latest)
						require.True(t, vetoed)
						require.Equal(t, "procurement_text_cost_unavailable", reason)

						// The rejection is specific to the old mapped WS selection. A fresh
						// selection, direct WS, HTTP and a non-strict product remain eligible.
						_, vetoed, reason = svc.ProfitControlVetoLatest(ctx, &changed)
						require.False(t, vetoed, reason)
						direct := WithOpenAIWSTurnBillingModel(ctx, target, target, ChannelMappingResult{MappedModel: target})
						// Only the original account mapped the public model. Removing that
						// rule during a transport change must not erase the old selection.
						prior := *selected.Account
						prior.Credentials = maps.Clone(prior.Credentials)
						prior.Credentials["model_mapping"] = map[string]any{target: "gpt-prior"}
						prior.Extra = maps.Clone(prior.Extra)
						previous := decodeUpstreamBillingProbeSnapshot(prior.Extra)
						previous.Data = maps.Clone(previous.Data)
						protocol := "responses_ws_v2"
						if tc.primary == OpenAIWSIngressModeHTTPBridge {
							protocol = "responses_http"
						}
						entry := billingApplicabilityEntry(protocol, "unspecified", true)
						entry["model"], entry["price_reference"] = "gpt-prior", json.RawMessage(terminalTextPriceCeilingFixture)
						previous.Data[upstreamBillingApplicabilityKey] = billingApplicabilityFixture(*previous.ReceivedAt, entry)
						prior.Extra[UpstreamBillingProbeExtraKey] = previous
						channels.pricingService.pricingData["gpt-prior"] = channels.pricingService.pricingData[target]
						vetoed, reason = openAIProfitControlVetoReason(direct, &prior)
						require.False(t, vetoed, reason)
						_, vetoed, reason = svc.ProfitControlVetoLatest(direct, &prior)
						require.True(t, vetoed)
						require.Equal(t, "procurement_text_cost_unavailable", reason)
						_, vetoed, reason = svc.ProfitControlVetoLatest(direct, &changed)
						require.False(t, vetoed, reason)
						_, vetoed, reason = svc.ProfitControlVetoLatest(direct, selected.Account)
						require.False(t, vetoed, reason)
						if tc.primary == OpenAIWSIngressModeCtxPool {
							// Old account inherited HTTP and sent A directly. A fresh
							// explicit native account now remaps it to B.
							inherited := changed
							inherited.Extra = maps.Clone(changed.Extra)
							delete(inherited.Extra, modeKey)
							ws.IngressModeDefault = OpenAIWSIngressModeHTTPBridge
							require.Equal(t, OpenAIWSIngressModeHTTPBridge, inherited.ResolveOpenAIResponsesWebSocketV2Mode(ws.IngressModeDefault))
							vetoed, reason = openAIProfitControlVetoReason(direct, &inherited)
							require.False(t, vetoed, reason)
							snapshot := svc.schedulerSnapshot
							svc.schedulerSnapshot = NewSchedulerSnapshotService(&gatewayProfitSnapshotCache{account: &prior}, nil, gatewayProfitAccountRepo{}, nil, nil)
							_, vetoed, reason = svc.ProfitControlVetoLatest(direct, &inherited)
							require.True(t, vetoed)
							require.Equal(t, "procurement_text_cost_unavailable", reason)
							_, vetoed, reason = svc.ProfitControlVetoLatest(direct, &prior)
							require.False(t, vetoed, reason)
							svc.schedulerSnapshot = snapshot
						}
						post := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
						ordinary := svc.WithUpstreamBillingCandidateRequest(ctx, post, []byte(`{"model":"gpt-fixture","input":"fixture"}`))
						_, vetoed, reason = svc.ProfitControlVetoLatest(ordinary, selected.Account)
						require.False(t, vetoed, reason)
						relaxed := *in.Product
						relaxed.ProcurementPolicy = nil
						gate.procurementGroup = func(context.Context) (*Group, error) { return &relaxed, nil }
						_, vetoed, reason = svc.ProfitControlVetoLatest(ctx, selected.Account)
						require.False(t, vetoed, reason)
					}
					require.Equal(t, first.ID, cache.sessionBindings[binding])
					require.Zero(t, cache.deletedSessions[binding])
				})
			}
		})
	}
}

func TestProcurementTextCostRequiresCompleteTerminalEvidence(t *testing.T) {
	for _, mode := range []string{"pass", "fail", "v1", "expired", "unknown", "missing-evaluator", "missing-deadline", "wrong-reason", "missing-scope", "missing-wire-proof", "wire-changed", "websocket", "ws-http-bridge", "websocket-admitted", "bridge-admitted", "websocket-no-model", "websocket-no-time", "unsupported-admitted", "disabled", "candidate-unknown"} {
		t.Run(mode, func(t *testing.T) {
			_, in := procurementTerminalTextFixture(t)
			result := &ProcurementComponentPricePreview{Version: 2, State: "pass", Reason: "text_charge_envelope_covered", ValidUntil: probeTimePtr(time.Now().Add(time.Minute))}
			calls := 0
			gate := &openAIProfitControlGate{procurementPolicy: in.Product.ProcurementPolicy, textCost: func(context.Context, *Account, *AvailabilityRequestScope) *ProcurementComponentPricePreview {
				calls++
				return result
			}}
			ctx := context.WithValue(t.Context(), procurementActualScopeKey{}, func() *AvailabilityRequestScope { return &in.Request.Scope })
			ctx = context.WithValue(ctx, procurementPhysicalHTTPKey{}, true)
			ctx = context.WithValue(ctx, procurementQualityWireConfirmedKey{}, func() bool { return true })
			want := "procurement_text_cost_unavailable"
			switch mode {
			case "pass":
				want = ""
			case "fail":
				result.State = "fail"
				want = "procurement_text_cost_failed"
			case "v1":
				result.Version = 1
			case "expired":
				result.ValidUntil = probeTimePtr(time.Now().Add(-time.Second))
			case "unknown":
				result.State = "unknown"
			case "missing-evaluator":
				gate.textCost = nil
			case "missing-deadline":
				result.ValidUntil = nil
			case "wrong-reason":
				result.Reason = "base_components_covered"
			case "missing-scope":
				ctx = context.WithValue(ctx, procurementActualScopeKey{}, (func() *AvailabilityRequestScope)(nil))
			case "missing-wire-proof":
				ctx = context.WithValue(ctx, procurementQualityWireConfirmedKey{}, (func() bool)(nil))
			case "wire-changed":
				ctx = context.WithValue(ctx, procurementQualityWireConfirmedKey{}, func() bool { return false })
			case "websocket":
				ctx = context.WithValue(ctx, procurementPhysicalHTTPKey{}, false)
			case "ws-http-bridge":
				ctx = context.WithValue(ctx, procurementPhysicalHTTPKey{}, false)
				ctx = context.WithValue(ctx, openAIProfitControlGateCtxKey{}, gate)
				request := httptest.NewRequest(http.MethodPost, "https://fixture.example/v1/responses", strings.NewReader(`{"model":"gpt-fixture","input":"fixture"}`)).WithContext(ctx)
				request.Header.Set("Authorization", "Bearer "+in.Account.GetCredential("api_key"))
				ctx = withProcurementHTTPRequest(request, in.Account).Context()
			case "websocket-admitted", "bridge-admitted", "websocket-no-model", "websocket-no-time", "unsupported-admitted":
				ctx = context.WithValue(ctx, procurementPhysicalHTTPKey{}, false)
				in.Request.Scope.Protocol = "responses_ws_v2"
				if mode == "bridge-admitted" {
					in.Request.Scope.Protocol = "responses_http"
				}
				if mode == "unsupported-admitted" {
					in.Request.Scope.Protocol = "chat_http"
				}
				source := WithOpenAIWSTurnBillingModel(t.Context(), "gpt-fixture", "gpt-fixture", ChannelMappingResult{})
				if mode == "websocket-no-model" {
					source = t.Context()
				}
				if mode != "websocket-no-time" {
					source, _ = (&OpenAIGatewayService{}).WithOpenAITurnPricingContext(source, nil)
				}
				ctx = WithOpenAIAdmittedTurnPricing(ctx, source)
				if mode == "websocket-admitted" || mode == "bridge-admitted" {
					want = ""
				}
			case "disabled":
				gate.procurementPolicy.TextCost = "not_required"
				want = ""
			case "candidate-unknown":
				ctx = t.Context()
				want = ""
			}
			require.Equal(t, want, procurementTextCostVetoReason(ctx, gate, in.Account))
			if mode == "disabled" || mode == "candidate-unknown" || mode == "websocket" || mode == "ws-http-bridge" || mode == "websocket-no-model" || mode == "websocket-no-time" || mode == "unsupported-admitted" || mode == "missing-wire-proof" || mode == "wire-changed" || mode == "missing-scope" {
				require.Zero(t, calls)
			}
		})
	}
}

func TestProcurementTextCostNativeResponsesSelection(t *testing.T) {
	for _, mode := range []string{"native", "missing-selection", "wrong-group", "changed-selection", "missing-key-source", "wrong-channel", "ws-bridge", "composite"} {
		t.Run(mode, func(t *testing.T) {
			channels, in := procurementTerminalTextFixture(t)
			group := *in.Product
			model := in.Request.PublicModel
			mapping := ChannelMappingResult{MappedModel: model}
			transport := OpenAIClientTransportHTTP
			switch mode {
			case "wrong-group":
				group.ID++
			case "changed-selection":
				model = "other"
			case "wrong-channel":
				mapping.ChannelID = 99
			case "ws-bridge":
				transport = OpenAIClientTransportWS
			case "composite":
				group.Platform, in.Product.Platform = PlatformComposite, PlatformComposite
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequestWithContext(profitControlTestCtx(&group), http.MethodPost, "/v1/responses", nil)
			SetOpenAIClientTransport(c, transport)
			ctx := WithGatewayChannelMapping(c.Request.Context(), mapping)
			if mode != "missing-selection" {
				ctx = WithGatewayOpenAISelection(ctx, in.Request.PublicModel, model)
			}
			if mode == "missing-key-source" {
				ctx = WithAPIKeyMappedModel(ctx, model)
			}
			price := procurementTextCostEvaluator(channels, in.Product, .5, time.Now(), .1, .1)(ctx, in.Account, &in.Request.Scope)
			if mode != "native" {
				require.Nil(t, price)
				return
			}
			require.NotNil(t, price)
			require.Equal(t, "pass", price.State)
		})
	}
}

func TestProcurementTextCostNativeEvaluatorBoundaries(t *testing.T) {
	for _, mode := range []string{"standard", "fast", "free-fast", "zero-sale", "user-discount", "user-premium", "missing-model", "mapped-model", "key-model-cycle", "account-billing-model", "response-billing", "channel-mapping", "channel-mapping-mismatch", "composite", "wrong-provider", "oauth", "managed", "websocket", "cancel", "expired", "baseline-only", "missing-price"} {
		t.Run(mode, func(t *testing.T) {
			channels, in := procurementTerminalTextFixture(t)
			ctx := context.WithValue(t.Context(), ctxkey.RequestedPublicModel, "gpt-fixture")
			downstream, want := .5, "pass"
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
			switch mode {
			case "fast", "free-fast":
				entry["service_tier"], in.Request.Scope.ServiceTier = "priority", "priority"
				in.Product.FreeOpenAIFast = mode == "free-fast"
			case "zero-sale":
				downstream, want = 0, "fail"
			case "user-discount":
				downstream, want = .1, "fail"
			case "user-premium":
				downstream = 1.5
			case "missing-model":
				ctx = t.Context()
				want = "nil"
			case "mapped-model":
				in.Request.Scope.Model = "other-model"
				want = "nil"
			case "key-model-cycle":
				ctx = WithAPIKeyMappedModel(ctx, "other-model")
				want = "nil"
			case "account-billing-model":
				in.Account.Credentials["model_mapping"] = map[string]any{"gpt-fixture": "other-model"}
				want = "nil"
			case "response-billing":
				channel := Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, BillingModelSource: BillingModelSourceResponse}
				channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
				want = "nil"
			case "channel-mapping", "channel-mapping-mismatch":
				const publicModel = "public-alias"
				mappedModel := in.Request.Scope.Model
				if mode == "channel-mapping-mismatch" {
					mappedModel = "other-model"
					want = "nil"
				}
				in.Request.PublicModel = publicModel
				ctx = context.WithValue(ctx, ctxkey.RequestedPublicModel, publicModel)
				channel := Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, BillingModelSource: BillingModelSourceChannelMapped,
					ModelMapping: map[string]map[string]string{PlatformOpenAI: {publicModel: mappedModel}}}
				channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
			case "composite":
				in.Product.Platform = PlatformComposite
			case "wrong-provider":
				in.Account.Platform = PlatformAnthropic
				want = "nil"
			case "oauth":
				in.Account.Type = AccountTypeOAuth
				want = "nil"
			case "managed":
				in.Account.AuthConnectionID = "fixture-connection"
				want = "unknown"
			case "websocket":
				in.Request.Scope.Protocol = "responses_ws_v2"
				want = "unknown" // An HTTP declaration is not a WS procurement quote.
			case "cancel":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = "unknown"
			case "expired":
				snapshot.FreshUntil = probeTimePtr(time.Now().Add(-time.Second))
				want = "unknown"
			case "baseline-only":
				entry["price_reference"] = json.RawMessage(priceReferenceFixture)
				want = "unknown"
			case "missing-price":
				channels.pricingService.pricingData = nil
				want = "unknown"
			}
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			evaluate := procurementTextCostEvaluator(channels, in.Product, downstream, time.Now(), .1, .1)
			require.NotNil(t, evaluate)
			result := evaluate(ctx, in.Account, &in.Request.Scope)
			if want == "nil" {
				require.Nil(t, result)
				return
			}
			require.NotNil(t, result)
			require.Equal(t, want, result.State, "%+v", result)
		})
	}
	channels, in := procurementTerminalTextFixture(t)
	require.Nil(t, procurementTextCostEvaluator(nil, in.Product, .5, time.Now(), 0, 0))
	require.Nil(t, procurementTextCostEvaluator(channels, nil, .5, time.Now(), 0, 0))
	require.Nil(t, procurementTextCostEvaluator(channels, in.Product, .5, time.Time{}, 0, 0))
}

func TestProcurementTextCostPreviewUsesTerminalScope(t *testing.T) {
	for _, provider := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini} {
		for _, mode := range []string{"native", "mapped", "response-billing", "channel-mapping", "channel-mapping-mismatch", "oauth", "foreign-protocol"} {
			t.Run(provider+"/"+mode, func(t *testing.T) {
				channels, in := procurementTerminalTextFixture(t)
				if provider == PlatformAnthropic {
					channels, in = procurementMessagesTextFixture(t)
				} else if provider == PlatformGemini {
					channels, in, _ = procurementGeminiTextFixture(t, "", true)
				}
				ctx := context.WithValue(t.Context(), ctxkey.RequestedPublicModel, in.Request.PublicModel)
				switch mode {
				case "mapped":
					in.Account.Credentials["model_mapping"] = map[string]any{in.Request.PublicModel: "other-model"}
				case "response-billing":
					in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, BillingModelSource: BillingModelSourceResponse}
					channels.cache.Store(populateChannelCache([]Channel{*in.Channel}, map[int64]string{in.Product.ID: provider}))
				case "channel-mapping", "channel-mapping-mismatch":
					const publicModel = "public-alias"
					mappedModel := in.Request.Scope.Model
					if mode == "channel-mapping-mismatch" {
						mappedModel = "other-model"
					}
					in.Request.PublicModel = publicModel
					ctx = context.WithValue(ctx, ctxkey.RequestedPublicModel, publicModel)
					in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, BillingModelSource: BillingModelSourceChannelMapped,
						ModelMapping: map[string]map[string]string{provider: {publicModel: mappedModel}}}
					channels.cache.Store(populateChannelCache([]Channel{*in.Channel}, map[int64]string{in.Product.ID: provider}))
				case "oauth":
					in.Account.Type = AccountTypeOAuth
				case "foreign-protocol":
					in.Request.Scope.Protocol = "responses_http"
					if provider == PlatformOpenAI {
						in.Request.Scope.Protocol = "gemini_http"
					}
				}
				preview := channels.ProcurementComponentPrice(ctx, in)
				terminal := procurementTextCostEvaluator(channels, in.Product, in.ProductPreview.DefaultD, in.EvaluatedAt, in.Product.ProfitMinMargin, in.Product.ProfitSafetyBuffer)(ctx, in.Account, &in.Request.Scope)
				if mode == "native" || mode == "channel-mapping" {
					require.Equal(t, "pass", preview.State)
					require.NotNil(t, terminal)
					require.Equal(t, "pass", terminal.State)
				} else {
					require.Equal(t, "unknown", preview.State)
					require.Equal(t, "scope_unconfirmed", preview.Reason)
					require.Nil(t, terminal)
				}
			})
		}
	}
}

func TestProcurementTextCostChannelThenAccountMapping(t *testing.T) {
	for _, provider := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini} {
		for _, mode := range []string{"native", "shadowed-alias", "target-identity", "target-remapped", "target-wildcard", "target-cycle"} {
			t.Run(provider+"/"+mode, func(t *testing.T) {
				channels, in := procurementTerminalTextFixture(t)
				if provider == PlatformAnthropic {
					channels, in = procurementMessagesTextFixture(t)
				} else if provider == PlatformGemini {
					channels, in, _ = procurementGeminiTextFixture(t, "", true)
				}
				const publicModel = "public-alias"
				target := in.Request.Scope.Model
				in.Request.PublicModel = publicModel
				in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, BillingModelSource: BillingModelSourceChannelMapped,
					ModelMapping: map[string]map[string]string{provider: {publicModel: target}}}
				channels.cache.Store(populateChannelCache([]Channel{*in.Channel}, map[int64]string{in.Product.ID: provider}))
				want := "pass"
				switch mode {
				case "shadowed-alias":
					in.Account.Credentials["model_mapping"] = map[string]any{publicModel: "unused-account-model"}
				case "target-identity":
					in.Account.Credentials["model_mapping"] = map[string]any{target: target}
				case "target-remapped":
					in.Account.Credentials["model_mapping"] = map[string]any{target: "other-model"}
					want = "unknown"
				case "target-wildcard":
					in.Account.Credentials["model_mapping"] = map[string]any{strings.SplitN(target, "-", 2)[0] + "-*": "other-model"}
					want = "unknown"
				case "target-cycle":
					in.Account.Credentials["model_mapping"] = map[string]any{target: publicModel, publicModel: target}
					want = "unknown"
				}
				ctx := context.WithValue(t.Context(), ctxkey.RequestedPublicModel, publicModel)
				preview := channels.ProcurementComponentPrice(ctx, in)
				require.Equal(t, want, preview.State, "%+v", preview)
				terminal := procurementTextCostEvaluator(channels, in.Product, in.ProductPreview.DefaultD, in.EvaluatedAt, in.Product.ProfitMinMargin, in.Product.ProfitSafetyBuffer)(ctx, in.Account, &in.Request.Scope)
				if want == "unknown" {
					require.Equal(t, "scope_unconfirmed", preview.Reason)
					require.Nil(t, terminal, "an unpriced second mapping grants no terminal send permission")
					return
				}
				require.NotNil(t, terminal)
				require.Equal(t, "pass", terminal.State, "%+v", terminal)
				require.Equal(t, target, preview.BillingModel)
				require.Equal(t, preview.BillingModel, terminal.BillingModel)
				require.Equal(t, preview.Components, terminal.Components, "preview and final send must use the same native charge envelope")
			})
		}
	}
}

func procurementAccountMappedTextFixture(t *testing.T, provider, chain, source string) (*ChannelService, ProcurementComponentPriceInput) {
	t.Helper()
	channels, in := procurementTerminalTextFixture(t)
	if provider == PlatformAnthropic {
		channels, in = procurementMessagesTextFixture(t)
	} else if provider == PlatformGemini {
		channels, in, _ = procurementGeminiTextFixture(t, "", true)
	}
	const public, intermediate = "alias-public", "channel-alias"
	in.Request.PublicModel = public
	forward := public
	if chain == "channel" {
		forward = intermediate
	}
	key := forward
	if chain == "wildcard" {
		key = "alias-*"
	}
	in.Account.Credentials["model_mapping"] = map[string]any{key: in.Request.Scope.Model}
	if source != "" || chain == "channel" {
		in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, BillingModelSource: source}
		if chain == "channel" {
			in.Channel.ModelMapping = map[string]map[string]string{provider: {public: intermediate}}
		}
		channels.cache.Store(populateChannelCache([]Channel{*in.Channel}, map[int64]string{in.Product.ID: provider}))
	}
	// Deliberately price the aliases below the physical supplier cost.
	// Choosing the wire model for every sales source would incorrectly pass.
	for model, factor := range map[string]float64{public: .1, intermediate: .2, "key-alias": .3} {
		price := *channels.pricingService.pricingData[in.Request.Scope.Model]
		price.InputCostPerToken *= factor
		price.OutputCostPerToken *= factor
		price.CacheCreationInputTokenCost *= factor
		price.CacheReadInputTokenCost *= factor
		price.InputCostPerTokenPriority *= factor
		price.OutputCostPerTokenPriority *= factor
		price.CacheCreationInputTokenCostPriority *= factor
		price.CacheReadInputTokenCostPriority *= factor
		channels.pricingService.pricingData[model] = &price
	}
	return channels, in
}

func procurementKeyMappedTextFixture(t *testing.T, protocol, chain, source string) (*ChannelService, ProcurementComponentPriceInput, context.Context) {
	t.Helper()
	provider := PlatformOpenAI
	if protocol == "messages_http" {
		provider = PlatformAnthropic
	} else if protocol == "gemini_http" {
		provider = PlatformGemini
	}
	channels, in := procurementAccountMappedTextFixture(t, provider, "account", source)
	in.Request.Scope.Protocol = protocol
	snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
	entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
	entry["protocol"] = protocol
	in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
	keyModel := "key-alias"
	if chain == "key" {
		keyModel = in.Request.Scope.Model
	}
	forward := keyModel
	in.Channel = nil
	if source != "" || strings.Contains(chain, "channel") {
		in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, BillingModelSource: source}
		if strings.Contains(chain, "channel") {
			forward = "channel-alias"
			if chain == "key-channel-public" {
				forward = in.Request.PublicModel
			}
			// Only the key target is looked up. The original alias must not
			// restart channel mapping, even when it is the explicit target.
			in.Channel.ModelMapping = map[string]map[string]string{provider: {in.Request.PublicModel: "shadowed-channel", keyModel: forward}}
		}
	}
	in.Account.Credentials["model_mapping"] = map[string]any{in.Request.PublicModel: "shadowed-account", forward: in.Request.Scope.Model}
	var list []Channel
	if in.Channel != nil {
		list = []Channel{*in.Channel}
	}
	channels.cache.Store(populateChannelCache(list, map[int64]string{in.Product.ID: provider}))
	ctx := context.WithValue(t.Context(), ctxkey.RequestedPublicModel, in.Request.PublicModel)
	ctx = WithAPIKeyMappedModel(ctx, keyModel)
	return channels, in, WithGatewayChannelMapping(ctx, channels.ResolveChannelMapping(ctx, in.Product.ID, keyModel))
}

func TestProcurementTextCostAPIKeyMappedHTTPChannelSnapshot(t *testing.T) {
	for _, protocol := range []string{"responses_http", "chat_http", "messages_http"} {
		for _, scenario := range []string{"missing", "source-edit", "route-edit", "channel-edit", "response-billing", "restored"} {
			t.Run(protocol+"/"+scenario, func(t *testing.T) {
				channels, in, ctx := procurementKeyMappedTextFixture(t, protocol, "key-channel-account", BillingModelSourceRequested)
				evaluate := procurementTextCostEvaluator(channels, in.Product, .5, in.EvaluatedAt, .1, .1)
				switch scenario {
				case "missing":
					ctx = context.WithValue(ctx, gatewayChannelMappingKey{}, nil)
				case "source-edit", "restored":
					in.Channel.BillingModelSource = BillingModelSourceUpstream
				case "route-edit":
					in.Channel.ModelMapping[in.Account.Platform]["key-alias"] = in.Request.Scope.Model
				case "channel-edit":
					in.Channel.ID++
				case "response-billing":
					response := channels.ResolveChannelMapping(ctx, in.Product.ID, "key-alias")
					response.BillingModelSource = BillingModelSourceResponse
					ctx = WithGatewayChannelMapping(ctx, response)
				}
				channels.cache.Store(populateChannelCache([]Channel{*in.Channel}, map[int64]string{in.Product.ID: in.Product.Platform}))
				require.Nil(t, evaluate(ctx, in.Account, &in.Request.Scope), "current cache must not reprice an already captured request mapping")
				if scenario == "restored" {
					in.Channel.BillingModelSource = BillingModelSourceRequested
					channels.cache.Store(populateChannelCache([]Channel{*in.Channel}, map[int64]string{in.Product.ID: in.Product.Platform}))
					quote := evaluate(ctx, in.Account, &in.Request.Scope)
					require.NotNil(t, quote)
					require.Equal(t, "fail", quote.State, "restoring the original cheap key price must restore a cost veto, not an expensive wire-model sale")
					require.Equal(t, "key-alias", quote.BillingModel)
				}
			})
		}
	}
}

func TestProcurementTextCostCapturedChannelSnapshot(t *testing.T) {
	for _, provider := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini} {
		t.Run(provider, func(t *testing.T) {
			channels, in := procurementAccountMappedTextFixture(t, provider, "channel", BillingModelSourceUpstream)
			channels.pricingService.pricingData["channel-alias"] = channels.pricingService.pricingData[in.Request.Scope.Model]
			ctx := context.WithValue(t.Context(), ctxkey.RequestedPublicModel, in.Request.PublicModel)
			ctx = WithGatewayChannelMapping(ctx, channels.ResolveChannelMapping(ctx, in.Product.ID, in.Request.PublicModel))
			evaluate := procurementTextCostEvaluator(channels, in.Product, .5, in.EvaluatedAt, .1, .1)
			quote := evaluate(ctx, in.Account, &in.Request.Scope)
			require.NotNil(t, quote)
			require.Equal(t, "pass", quote.State)
			original := in.Channel.Clone()
			for _, scenario := range []string{"source", "channel", "route"} {
				in.Channel = original.Clone()
				switch scenario {
				case "source":
					in.Channel.BillingModelSource = BillingModelSourceRequested
				case "channel":
					in.Channel.ID++
				case "route":
					in.Channel.ModelMapping[provider][in.Request.PublicModel] = in.Request.Scope.Model
				}
				channels.cache.Store(populateChannelCache([]Channel{*in.Channel}, map[int64]string{in.Product.ID: provider}))
				require.Nil(t, evaluate(ctx, in.Account, &in.Request.Scope), scenario)
			}
			channels.cache.Store(populateChannelCache([]Channel{*original}, map[int64]string{in.Product.ID: provider}))
			quote = evaluate(ctx, in.Account, &in.Request.Scope)
			require.NotNil(t, quote)
			require.Equal(t, "pass", quote.State, "an unchanged restored mapping remains usable without a key alias")
		})
	}
}

func TestProcurementTextCostAPIKeyMappedHTTP(t *testing.T) {
	for _, protocol := range []string{"responses_http", "chat_http", "messages_http"} {
		for _, chain := range []string{"key", "key-account", "key-channel-account", "key-channel-public"} {
			for _, source := range []string{"", BillingModelSourceUpstream, BillingModelSourceRequested, BillingModelSourceChannelMapped} {
				t.Run(protocol+"/"+chain+"/"+source, func(t *testing.T) {
					channels, in, ctx := procurementKeyMappedTextFixture(t, protocol, chain, source)
					effectiveSource := source
					if in.Channel != nil && effectiveSource == "" {
						effectiveSource = BillingModelSourceChannelMapped
					}
					wantModel := in.Request.Scope.Model
					forward := APIKeyMappedModelFromContext(ctx)
					if chain == "key-channel-account" {
						forward = "channel-alias"
					} else if chain == "key-channel-public" {
						forward = in.Request.PublicModel
					}
					if protocol == "messages_http" {
						wantModel = forward
					}
					if effectiveSource == BillingModelSourceRequested {
						wantModel = APIKeyMappedModelFromContext(ctx)
					} else if effectiveSource == BillingModelSourceChannelMapped && strings.Contains(chain, "channel") {
						wantModel = forward
					} else if effectiveSource == BillingModelSourceChannelMapped && protocol == "messages_http" {
						wantModel = APIKeyMappedModelFromContext(ctx)
					}
					wantState := "pass"
					if wantModel != in.Request.Scope.Model {
						wantState = "fail"
					}
					quote := procurementTextCostEvaluator(channels, in.Product, .5, in.EvaluatedAt, .1, .1)(ctx, in.Account, &in.Request.Scope)
					require.NotNil(t, quote, "a confirmed native key rewrite needs its actual downstream billing model")
					require.Equal(t, wantState, quote.State, "%+v", quote)
					require.Equal(t, wantModel, quote.BillingModel)
					require.Equal(t, "unknown", channels.ProcurementComponentPrice(ctx, in).State, "administrative input without the private applied-key witness must not borrow request context")
				})
			}
		}
	}
}

func TestProcurementTextCostAPIKeyMappedHTTPBoundaries(t *testing.T) {
	for _, protocol := range []string{"responses_http", "chat_http", "messages_http"} {
		for _, scenario := range []string{"no-applied-key", "wrong-key-target", "missing-public", "wrong-wire", "removed-account-map", "removed-channel-map", "wrong-channel-map", "wrong-supplier-model", "expired", "missing-price", "legacy-ceiling", "client-function", "native-ws", "http-bridge", "oauth", "managed", "parent", "gateway-view", "response-billing", "cancel", "zero-sale", "force-cache"} {
			t.Run(protocol+"/"+scenario, func(t *testing.T) {
				channels, in, ctx := procurementKeyMappedTextFixture(t, protocol, "key-channel-account", BillingModelSourceUpstream)
				// Native Messages bills its pre-account input, not the wire model.
				// Give that input the same sales price to start every case profitable.
				channels.pricingService.pricingData["channel-alias"] = channels.pricingService.pricingData[in.Request.Scope.Model]
				downstream, want := .5, "nil"
				snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
				entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
				switch scenario {
				case "no-applied-key":
					ctx = context.WithValue(ctx, apiKeyMappedModelContextKey{}, "")
				case "wrong-key-target":
					ctx = WithAPIKeyMappedModel(ctx, "wrong-key-target")
				case "missing-public":
					ctx = WithAPIKeyMappedModel(context.WithValue(t.Context(), ctxkey.Group, in.Product), "key-alias")
					ctx = WithGatewayMessagesSelection(ctx, "key-alias")
				case "wrong-wire":
					in.Request.Scope.Model = "wrong-wire"
				case "removed-account-map":
					delete(in.Account.Credentials, "model_mapping")
				case "removed-channel-map":
					delete(in.Channel.ModelMapping[in.Account.Platform], "key-alias")
				case "wrong-channel-map":
					in.Channel.ModelMapping[in.Account.Platform]["key-alias"] = "wrong-channel"
				case "wrong-supplier-model":
					entry["model"], want = "key-alias", "unknown"
				case "expired":
					snapshot.FreshUntil, want = probeTimePtr(time.Now().Add(-time.Second)), "unknown"
				case "missing-price":
					channels.pricingService.pricingData, want = nil, "unknown"
				case "legacy-ceiling":
					entry["price_reference"], want = json.RawMessage(priceReferenceFixture), "unknown"
				case "client-function":
					in.Request.Scope.Capability = "client_function"
				case "native-ws":
					in.Request.Scope.Protocol = "responses_ws_v2"
				case "http-bridge":
					ctx = context.WithValue(ctx, procurementPhysicalHTTPKey{}, false)
				case "oauth":
					in.Account.Type = AccountTypeOAuth
				case "managed":
					in.Account.AuthConnectionID, want = "fixture-managed", "unknown"
				case "parent":
					parent := int64(19)
					in.Account.ParentAccountID = &parent
				case "gateway-view":
					in.Account.gatewayProtocolSource = &Account{ID: 19, Type: AccountTypeGateway}
				case "response-billing":
					in.Channel.BillingModelSource = BillingModelSourceResponse
				case "cancel":
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
					want = "unknown"
				case "zero-sale":
					downstream, want = 0, "fail"
				case "force-cache":
					ctx, want = WithForceCacheBilling(ctx), "pass"
					if protocol == "messages_http" {
						want = "fail" // This context changes native Messages billing only.
					}
				}
				in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
				channels.cache.Store(populateChannelCache([]Channel{*in.Channel}, map[int64]string{in.Product.ID: in.Product.Platform}))
				quote := procurementTextCostEvaluator(channels, in.Product, downstream, in.EvaluatedAt, .1, .1)(ctx, in.Account, &in.Request.Scope)
				if want == "nil" {
					require.Nil(t, quote)
				} else {
					require.NotNil(t, quote)
					require.Equal(t, want, quote.State, "%+v", quote)
				}
			})
		}
	}
	channels, in, ctx := procurementKeyMappedTextFixture(t, "gemini_http", "key", "")
	require.Nil(t, procurementTextCostEvaluator(channels, in.Product, .5, in.EvaluatedAt, .1, .1)(ctx, in.Account, &in.Request.Scope), "native Gemini has no applied key rewrite ingress")
}

func TestProcurementTextCostAccountMappedHTTP(t *testing.T) {
	for _, provider := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini} {
		for _, chain := range []string{"account", "wildcard", "channel"} {
			for _, source := range []string{"", BillingModelSourceUpstream, BillingModelSourceRequested, BillingModelSourceChannelMapped} {
				if chain == "channel" && source == "" {
					continue
				}
				t.Run(provider+"/"+chain+"/"+source, func(t *testing.T) {
					channels, in := procurementAccountMappedTextFixture(t, provider, chain, source)
					wantModel := in.Request.Scope.Model
					if provider != PlatformOpenAI {
						wantModel = in.Request.PublicModel
						if chain == "channel" {
							wantModel = "channel-alias"
						}
					}
					if source == BillingModelSourceRequested {
						wantModel = in.Request.PublicModel
					} else if source == BillingModelSourceChannelMapped && chain == "channel" {
						wantModel = "channel-alias"
					}
					wantState := "pass"
					if wantModel != in.Request.Scope.Model {
						wantState = "fail"
					}
					ctx := context.WithValue(t.Context(), ctxkey.RequestedPublicModel, in.Request.PublicModel)
					preview := channels.ProcurementComponentPrice(ctx, in)
					require.Equal(t, wantState, preview.State, "%+v", preview)
					require.Equal(t, wantModel, preview.BillingModel)
					terminal := procurementTextCostEvaluator(channels, in.Product, in.ProductPreview.DefaultD, in.EvaluatedAt, in.Product.ProfitMinMargin, in.Product.ProfitSafetyBuffer)(ctx, in.Account, &in.Request.Scope)
					require.NotNil(t, terminal)
					require.Equal(t, preview.State, terminal.State)
					require.Equal(t, preview.BillingModel, terminal.BillingModel)
					require.Equal(t, preview.Components, terminal.Components)
					billing := NewBillingService(nil, channels.pricingService)
					tier := "flex"
					if provider == PlatformGemini {
						tier = ""
					}
					cost, err := billing.CalculateCostWithServiceTier(wantModel, UsageTokens{InputTokens: 1000000}, in.ProductPreview.DefaultD, tier)
					require.NoError(t, err)
					sale, err := strconv.ParseFloat(*preview.Components[0].Sale, 64)
					require.NoError(t, err)
					require.InDelta(t, cost.ActualCost, sale, 1e-12, "the quote must retain the native sales-model price at its lowest possible settlement tier")
				})
			}
		}
	}
}

func TestProcurementTextCostAccountMappedHTTPBoundaries(t *testing.T) {
	for _, provider := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini} {
		for _, scenario := range []string{"removed-map", "wrong-wire-model", "wrong-supplier-model", "expired", "missing-price", "client-function", "parent", "managed", "api-key-map"} {
			t.Run(provider+"/"+scenario, func(t *testing.T) {
				channels, in := procurementAccountMappedTextFixture(t, provider, "account", "")
				ctx := context.WithValue(t.Context(), ctxkey.RequestedPublicModel, in.Request.PublicModel)
				terminalUnknown := true
				snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
				switch scenario {
				case "removed-map":
					delete(in.Account.Credentials, "model_mapping")
					terminalUnknown = false
				case "wrong-wire-model":
					in.Request.Scope.Model = "wrong-wire-model"
					terminalUnknown = false
				case "wrong-supplier-model":
					entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
					entry["model"] = in.Request.PublicModel
				case "expired":
					snapshot.FreshUntil = probeTimePtr(time.Now().Add(-time.Second))
				case "missing-price":
					channels.pricingService.pricingData = nil
				case "client-function":
					in.Request.Scope.Capability = "client_function"
					terminalUnknown = false
				case "parent":
					id := int64(8)
					in.Account.ParentAccountID = &id
					terminalUnknown = false
				case "managed":
					in.Account.AuthConnectionID = "mapped-fixture-connection"
				case "api-key-map":
					ctx = WithAPIKeyMappedModel(ctx, "key-alias")
					terminalUnknown = false
				}
				in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
				if scenario != "api-key-map" {
					require.Equal(t, "unknown", channels.ProcurementComponentPrice(ctx, in).State)
				}
				out := procurementTextCostEvaluator(channels, in.Product, .5, in.EvaluatedAt, .1, .1)(ctx, in.Account, &in.Request.Scope)
				if terminalUnknown {
					require.NotNil(t, out)
					require.Equal(t, "unknown", out.State)
				} else {
					require.Nil(t, out)
				}
			})
		}
	}
}

func TestProcurementTextCostAccountMappingRequiresWebSocketTurnEvidence(t *testing.T) {
	channels, in := procurementAccountMappedTextFixture(t, PlatformOpenAI, "account", "")
	ctx := context.WithValue(t.Context(), ctxkey.RequestedPublicModel, in.Request.PublicModel)
	evaluate := procurementTextCostEvaluator(channels, in.Product, .5, in.EvaluatedAt, .1, .1)
	for _, protocol := range []string{"responses_http", "responses_ws_v2"} {
		t.Run(protocol, func(t *testing.T) {
			scope := in.Request.Scope
			scope.Protocol = protocol
			bridge := context.WithValue(ctx, procurementPhysicalHTTPKey{}, false)
			require.Nil(t, evaluate(bridge, in.Account, &scope), "HTTP/account mappings must not borrow a WS turn's price witness")
		})
	}
}

func procurementAdmittedWSPriceFixture(t *testing.T, channels *ChannelService, in *ProcurementComponentPriceInput, keyModel string) (context.Context, *openAIProfitControlGate) {
	t.Helper()
	in.Request.Scope.Protocol = "responses_ws_v2"
	if in.Account.ResolveOpenAIResponsesWebSocketV2Mode(OpenAIWSIngressModeOff) == OpenAIWSIngressModeHTTPBridge {
		in.Request.Scope.Protocol = "responses_http"
	}
	snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
	entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
	entry["protocol"] = in.Request.Scope.Protocol
	in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
	ctx := context.WithValue(t.Context(), ctxkey.Group, in.Product)
	ctx = WithOpenAIWSTurnBillingModel(ctx, in.Request.PublicModel, keyModel, channels.ResolveChannelMapping(ctx, in.Product.ID, keyModel))
	ctx, _ = (&OpenAIGatewayService{}).WithOpenAIRequestPricingContext(ctx, &in.Product.ID)
	ctx = WithOpenAIAdmittedTurnPricing(ctx, ctx)
	ctx = context.WithValue(ctx, procurementPhysicalHTTPKey{}, false)
	ctx = context.WithValue(ctx, procurementActualScopeKey{}, func() *AvailabilityRequestScope { return &in.Request.Scope })
	ctx = context.WithValue(ctx, procurementQualityWireConfirmedKey{}, func() bool { return true })
	gate := &openAIProfitControlGate{groupID: in.Product.ID, procurementPolicy: in.Product.ProcurementPolicy,
		textCost: procurementTextCostEvaluator(channels, in.Product, .5, in.EvaluatedAt, .1, .1)}
	return ctx, gate
}

func TestProcurementTextCostWebSocketAccountMapping(t *testing.T) {
	for _, scenario := range []string{"account", "wildcard", "channel", "key-account", "key-channel-account", "response", "passthrough", "http-flag", "http-bridge", "no-mode", "legacy-enabled", "shared", "dedicated", "no-capture", "wrong-wire", "low-sale", "missing-declaration", "managed", "parent", "function"} {
		t.Run(scenario, func(t *testing.T) {
			source, chain := BillingModelSourceUpstream, "account"
			switch scenario {
			case "account":
				source = ""
			case "wildcard", "channel":
				chain = scenario
			case "response":
				source = BillingModelSourceResponse
			}
			var channels *ChannelService
			var in ProcurementComponentPriceInput
			key := "key-alias"
			if strings.HasPrefix(scenario, "key-") {
				channels, in, _ = procurementKeyMappedTextFixture(t, "responses_ws_v2", scenario, source)
			} else {
				channels, in = procurementAccountMappedTextFixture(t, PlatformOpenAI, chain, source)
				key = in.Request.PublicModel
			}
			const mode = "openai_apikey_responses_websockets_v2_mode"
			in.Account.Extra[mode] = OpenAIWSIngressModeCtxPool
			ctx, gate := procurementAdmittedWSPriceFixture(t, channels, &in, key)
			want := "procurement_text_cost_unavailable"
			switch scenario {
			case "account", "wildcard", "channel", "key-account", "key-channel-account":
				want = ""
			case "passthrough":
				in.Account.Extra[mode] = OpenAIWSIngressModePassthrough
			case "http-flag":
				in.Account.Extra["openai_passthrough"] = true
			case "http-bridge":
				in.Account.Extra[mode] = OpenAIWSIngressModeHTTPBridge
			case "no-mode":
				delete(in.Account.Extra, mode)
			case "legacy-enabled":
				delete(in.Account.Extra, mode)
				in.Account.Extra["openai_apikey_responses_websockets_v2_enabled"] = true
				want = ""
			case "shared", "dedicated":
				in.Account.Extra[mode] = scenario
			case "no-capture":
				ctx = context.WithValue(ctx, gatewayChannelMappingKey{}, nil)
			case "wrong-wire":
				in.Account.Credentials["model_mapping"] = map[string]any{key: "unexpected"}
			case "low-sale":
				channels.pricingService.pricingData[in.Request.Scope.Model] = channels.pricingService.pricingData[key]
				want = "procurement_text_cost_failed"
			case "missing-declaration":
				snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
				snapshot.Data[upstreamBillingApplicabilityKey] = billingApplicabilityFixture(*snapshot.ReceivedAt)
				in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			case "managed":
				in.Account.AuthConnectionID = "managed"
			case "parent":
				id := int64(7)
				in.Account.ParentAccountID = &id
			case "function":
				in.Request.Scope.Capability = "client_function"
			}
			require.Equal(t, want, procurementTextCostVetoReason(ctx, gate, in.Account))
			if want == "" {
				quote := gate.textCost(ctx, in.Account, &in.Request.Scope)
				require.Equal(t, in.Request.Scope.Model, quote.BillingModel)
				in.apiKeyMappedModel = key
				preview := channels.ProcurementComponentPrice(ctx, in)
				require.Equal(t, quote.State, preview.State)
				require.Equal(t, quote.BillingModel, preview.BillingModel)
			}
		})
	}
}

func TestProcurementTextCostWebSocketAccountSale(t *testing.T) {
	const public, key, channel, wire = "alias-public", "key-alias", "channel-alias", "gpt-fixture"
	for _, mode := range []string{OpenAIWSIngressModeCtxPool, OpenAIWSIngressModeHTTPBridge} {
		for _, tc := range []struct{ name, keyModel, target, channelSale string }{
			{"unmatched", public, "", wire},
			{"identity", public, public, wire},
			{"channel", public, channel, channel},
			{"key", key, "", wire},
			{"key-identity", key, key, key},
			{"key-return", key, public, public},
			{"key-channel", key, channel, channel},
		} {
			for _, source := range []string{BillingModelSourceRequested, BillingModelSourceChannelMapped} {
				t.Run(mode+"/"+tc.name+"/"+source, func(t *testing.T) {
					channels, in := procurementAccountMappedTextFixture(t, PlatformOpenAI, "account", source)
					in.Account.Extra["openai_apikey_responses_websockets_v2_mode"] = mode
					forward := tc.keyModel
					if tc.target != "" {
						forward = tc.target
						in.Channel.ModelMapping = map[string]map[string]string{PlatformOpenAI: {tc.keyModel: forward}}
					}
					in.Account.Credentials["model_mapping"] = map[string]any{forward: wire}
					channels.cache.Store(populateChannelCache([]Channel{*in.Channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
					ctx, gate := procurementAdmittedWSPriceFixture(t, channels, &in, tc.keyModel)
					want := tc.channelSale
					if source == BillingModelSourceRequested {
						want = tc.keyModel
					}
					quote := gate.textCost(ctx, in.Account, &in.Request.Scope)
					require.NotNil(t, quote)
					require.Equal(t, want, quote.BillingModel)
					prices := channels.pricingService.pricingData
					if want != wire {
						require.Equal(t, "procurement_text_cost_failed", procurementTextCostVetoReason(ctx, gate, in.Account))
						prices[want] = prices[wire]
					}
					require.Empty(t, procurementTextCostVetoReason(ctx, gate, in.Account))
					if mode == OpenAIWSIngressModeCtxPool {
						in.apiKeyMappedModel = tc.keyModel
						preview := channels.ProcurementComponentPrice(ctx, in)
						require.Equal(t, want, preview.BillingModel)
						require.Equal(t, "pass", preview.State)
					}
					delete(prices, want)
					require.Equal(t, "procurement_text_cost_unavailable", procurementTextCostVetoReason(ctx, gate, in.Account))
				})
			}
		}
	}
}

func TestProcurementTextCostAdmittedWebSocketMappedTurn(t *testing.T) {
	for _, mode := range []string{OpenAIWSIngressModeOff, OpenAIWSIngressModeHTTPBridge} {
		setup := func(t *testing.T, chain, source string) (*ChannelService, *ProcurementComponentPriceInput, context.Context, *openAIProfitControlGate) {
			t.Helper()
			var channels *ChannelService
			var in ProcurementComponentPriceInput
			keyModel := "key-alias"
			if chain == "channel" {
				channels, in = procurementAccountMappedTextFixture(t, PlatformOpenAI, "channel", source)
				keyModel = in.Request.PublicModel
			} else {
				channels, in, _ = procurementKeyMappedTextFixture(t, "responses_http", "key", source)
				if chain == "key" {
					keyModel = in.Request.Scope.Model
				}
			}
			if chain != "key" {
				in.Channel.ModelMapping = map[string]map[string]string{PlatformOpenAI: {keyModel: in.Request.Scope.Model}}
			}
			channels.cache.Store(populateChannelCache([]Channel{*in.Channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
			in.Account.Extra["openai_apikey_responses_websockets_v2_mode"] = mode
			ctx, gate := procurementAdmittedWSPriceFixture(t, channels, &in, keyModel)
			return channels, &in, ctx, gate
		}
		for _, chain := range []string{"key", "channel", "key-channel"} {
			for _, source := range []string{BillingModelSourceRequested, BillingModelSourceChannelMapped, BillingModelSourceUpstream} {
				t.Run(mode+"/"+chain+"/"+source, func(t *testing.T) {
					_, in, ctx, gate := setup(t, chain, source)
					wantModel, want := in.Request.Scope.Model, ""
					if source == BillingModelSourceRequested && chain != "key" {
						wantModel, want = APIKeyMappedModelFromContext(ctx), "procurement_text_cost_failed"
					}
					quote := gate.textCost(ctx, in.Account, &in.Request.Scope)
					require.NotNil(t, quote)
					require.Equal(t, wantModel, quote.BillingModel)
					require.Equal(t, want, procurementTextCostVetoReason(ctx, gate, in.Account))
				})
			}
		}
		scenarios := []string{"missing-mapping", "missing-billing", "missing-admitted", "missing-time", "missing-wire-proof", "wrong-model", "wrong-protocol", "changed-source", "changed-channel", "changed-mapping", "response-billing", "client-function", "parent", "gateway-view", "managed", "expired", "dynamic-bridge", "cancel"}
		if mode == OpenAIWSIngressModeHTTPBridge {
			scenarios = append(scenarios, "http-passthrough", "no-mode")
		} else {
			scenarios = append(scenarios, "account-remap")
		}
		for _, scenario := range scenarios {
			t.Run(mode+"/"+scenario, func(t *testing.T) {
				channels, in, ctx, gate := setup(t, "key-channel", BillingModelSourceUpstream)
				snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
				entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
				switch scenario {
				case "missing-mapping":
					ctx = context.WithValue(ctx, gatewayChannelMappingKey{}, nil)
				case "missing-billing":
					ctx = context.WithValue(ctx, openAIWSTurnBillingSourceCtxKey{}, false)
				case "missing-admitted":
					ctx = context.WithValue(ctx, openAIAdmittedTurnPricingCtxKey{}, false)
				case "missing-time":
					ctx = WithOpenAIAdmittedTurnPricing(ctx, context.WithValue(ctx, openAIPricingAtCtxKey{}, time.Time{}))
				case "missing-wire-proof":
					ctx = context.WithValue(ctx, procurementQualityWireConfirmedKey{}, func() bool { return false })
				case "wrong-model":
					in.Request.Scope.Model = "wrong-model"
				case "wrong-protocol":
					entry["protocol"] = "responses_http"
					if mode == OpenAIWSIngressModeHTTPBridge {
						entry["protocol"] = "responses_ws_v2"
					}
				case "changed-source":
					in.Channel.BillingModelSource = BillingModelSourceRequested
				case "changed-channel":
					in.Channel.ID++
				case "changed-mapping":
					in.Channel.ModelMapping[PlatformOpenAI]["key-alias"] = "wrong-model"
				case "response-billing":
					mapping := channels.ResolveChannelMapping(ctx, in.Product.ID, "key-alias")
					mapping.BillingModelSource = BillingModelSourceResponse
					ctx = WithOpenAIAdmittedTurnPricing(ctx, WithOpenAIWSTurnBillingModel(ctx, in.Request.PublicModel, "key-alias", mapping))
				case "client-function":
					in.Request.Scope.Capability = "client_function"
				case "http-passthrough":
					in.Account.Extra["openai_passthrough"] = true
				case "no-mode":
					delete(in.Account.Extra, "openai_apikey_responses_websockets_v2_mode")
				case "account-remap":
					in.Account.Credentials["model_mapping"] = map[string]any{in.Request.Scope.Model: "account-model"}
					channels.pricingService.pricingData["account-model"] = channels.pricingService.pricingData[in.Request.Scope.Model]
					in.Request.Scope.Model, entry["model"] = "account-model", "account-model"
				case "parent":
					id := int64(29)
					in.Account.ParentAccountID = &id
				case "gateway-view":
					in.Account.gatewayProtocolSource = &Account{ID: 29, Type: AccountTypeGateway}
				case "managed":
					in.Account.AuthConnectionID = "fixture-managed"
				case "expired":
					snapshot.FreshUntil = probeTimePtr(time.Now().Add(-time.Second))
				case "dynamic-bridge":
					in.Account.Extra["openai_apikey_responses_websockets_v2_mode"] = OpenAIWSIngressModeCtxPool
					in.Request.Scope.Protocol, entry["protocol"] = "responses_http", "responses_http"
				case "cancel":
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
				}
				in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
				channels.cache.Store(populateChannelCache([]Channel{*in.Channel}, map[int64]string{in.Product.ID: PlatformOpenAI}))
				require.Equal(t, "procurement_text_cost_unavailable", procurementTextCostVetoReason(ctx, gate, in.Account))
			})
		}
	}
}

func procurementComponentPriceFixture(t *testing.T) (*ChannelService, ProcurementComponentPriceInput) {
	t.Helper()
	s, _ := procurementSourcePricingFixture(t, `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0.0000025,"input_cost_per_token_priority":0.000004,"output_cost_per_token_priority":0.00002,"cache_read_input_token_cost_priority":0,"cache_creation_input_token_cost_priority":0.000005}}`)
	_, account, _, at := procurementEvidenceFixture(t)
	rate := .25
	account.RateMultiplier = &rate
	account.Extra[UpstreamBillingRateSyncEnabledExtraKey] = true
	account.Extra[UpstreamBillingProbeEnabledExtraKey] = true
	snapshot := decodeUpstreamBillingProbeSnapshot(account.Extra)
	// Use the original fixed-group confirmation path, rather than synthesizing
	// a second price or binding contract for this evaluator.
	account.Credentials = map[string]any{"api_key": "fixture-key", "base_url": "https://fixture.example/v1", "header_override_enabled": true, "header_overrides": map[string]any{"X-Sub2API-Group-ID": "42"}}
	snapshot.Data = map[string]any{"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "selected_group_id": "42", "resolved_rate_multiplier": rate, "peak_rate_enabled": false, "observed_at": snapshot.ReceivedAt.Format(time.RFC3339Nano)}
	entry := billingApplicabilityEntry("responses_http", "unspecified", true)
	entry["price_reference"] = json.RawMessage(priceReferenceFixture)
	snapshot.Data[upstreamBillingApplicabilityKey] = billingApplicabilityFixture(*snapshot.ReceivedAt, entry)
	account.Extra[UpstreamBillingProbeExtraKey] = snapshot
	group := &Group{ID: 7, Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: .5, ProfitControlEnabled: true, ProfitMinMargin: .1, ProfitSafetyBuffer: .1}
	return s, ProcurementComponentPriceInput{Account: account, Product: group,
		Request:        ProfitPreviewRequestScope{AccountID: account.ID, PublicModel: "gpt-fixture", Scope: AvailabilityRequestScope{Version: 2, Model: "gpt-fixture", Protocol: "responses_http", ServiceTier: "unspecified", ReasoningEffort: "unspecified", Capability: "text"}},
		ProductPreview: &ProcurementProductPreview{Version: 1, GroupID: group.ID, State: "constraints_passed", DefaultD: .5, PriceValidUntil: probeTimePtr(at.Add(20 * time.Second))}, EvaluatedAt: at, ReadStarted: time.Now()}
}

func TestProcurementComponentPriceUsesNativeBillingAndExactLimits(t *testing.T) {
	for _, mode := range []string{"catalog", "group", "channel", "zero", "missing", "over", "precision", "equal", "priority", "effort", "surcharge", "time", "provider", "expired", "invalid", "conflict", "response", "per-request", "catalog-missing", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			s, in := procurementComponentPriceFixture(t)
			price := 4e-6
			config := ChannelModelPricing{Models: []string{"gpt-fixture"}, Platform: PlatformOpenAI, InputPrice: &price}
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
			ctx := t.Context()
			want := "pass"
			switch mode {
			case "group":
				in.Product.ModelPricing = []ChannelModelPricing{config}
			case "channel":
				in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{7}, ModelPricing: []ChannelModelPricing{config}}
			case "zero":
				entry["price_reference"] = json.RawMessage(strings.Replace(priceReferenceFixture, `"2.000"`, `"0"`, 1))
				price = 0
				in.Product.ModelPricing = []ChannelModelPricing{config}
			case "missing":
				entry["price_reference"] = json.RawMessage(strings.Replace(priceReferenceFixture, `,"cache_write":"2.5"`, "", 1))
				want = "unknown"
			case "over", "precision":
				entry["price_reference"] = json.RawMessage(strings.Replace(priceReferenceFixture, `"2.000"`, `"3.200000000001"`, 1))
				want = "fail"
			case "equal":
				entry["price_reference"] = json.RawMessage(strings.Replace(priceReferenceFixture, `"2.000"`, `"3.2"`, 1))
			case "provider":
				s.pricingService.pricingData["gpt-fixture"].LiteLLMProvider = "anthropic"
				want = "unknown"
			case "priority":
				entry["service_tier"] = "priority"
				in.Request.Scope.ServiceTier = "priority"
			case "effort":
				entry["reasoning_effort"] = "high"
				in.Request.Scope.ReasoningEffort = "high"
				config.ReasoningEffortMultipliers = map[string]float64{"high": 2}
				in.Product.ModelPricing = []ChannelModelPricing{config}
			case "surcharge":
				in.ModelBilling = ModelBillingConfig{Enabled: true, Rules: []ModelBillingRule{{Model: "gpt-fixture", Multiplier: 2, GroupIDs: []int64{7}}}}
			case "time":
				in.EvaluatedAt = in.EvaluatedAt.Truncate(time.Minute).Add(10 * time.Second)
				in.ProductPreview.PriceValidUntil = probeTimePtr(in.EvaluatedAt.Add(30 * time.Second))
				start := in.EvaluatedAt.Add(-10 * time.Second).Format("15:04:05")
				end := in.EvaluatedAt.Add(10 * time.Second).Format("15:04:05")
				config.TimePricing = &ChannelTimePricing{Timezone: "UTC", Periods: []ChannelTimePricingPeriod{{StartTime: start, EndTime: end, Multiplier: 2}}}
				in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{7}, ModelPricing: []ChannelModelPricing{config}}
			case "expired":
				in.ReadStarted = time.Now().Add(-time.Minute)
				want = "unknown"
			case "invalid":
				entry["price_reference"] = nil
				want = "unknown"
			case "conflict":
				other := billingApplicabilityEntry("responses_http", "unspecified", true)
				assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"] = []map[string]any{entry, other}
				want = "unknown"
			case "response":
				in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{7}, BillingModelSource: BillingModelSourceResponse}
				want = "unknown"
			case "per-request":
				config.BillingMode = BillingModePerRequest
				in.Product.ModelPricing = []ChannelModelPricing{config}
				want = "unknown"
			case "catalog-missing":
				delete(s.pricingService.pricingData["gpt-fixture"].DeclaredTokenPrices, "cache_read_input_token_cost")
				want = "unknown"
			case "cancel":
				var cancel func()
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = "unknown"
			}
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			before, err := json.Marshal(in.Account)
			require.NoError(t, err)
			result := s.ProcurementComponentPrice(ctx, in)
			require.Equal(t, want, result.State, "%+v", result)
			after, err := json.Marshal(in.Account)
			require.NoError(t, err)
			require.Equal(t, before, after)
			if len(result.Components) == 0 {
				require.Nil(t, result.ValidUntil)
				return
			}
			require.Len(t, result.Components, 4)
			require.NotNil(t, result.ValidUntil)
			if mode == "catalog" {
				require.Equal(t, "0.5", *result.Components[0].Purchase)
				require.Equal(t, "1", *result.Components[0].Sale)
				require.Equal(t, "0.8", *result.Components[0].Limit)
			}
			if mode == "group" || mode == "channel" || mode == "priority" || mode == "surcharge" {
				require.Equal(t, "2", *result.Components[0].Sale)
			}
			if mode == "effort" {
				require.Equal(t, "4", *result.Components[0].Sale)
			}
			if mode == "time" {
				require.Equal(t, "4", *result.Components[0].Sale)
				require.Equal(t, in.EvaluatedAt.Add(10*time.Second), *result.ValidUntil)
			}
			if mode == "zero" {
				require.Equal(t, "0", *result.Components[0].Sale)
				require.Equal(t, "0", *result.Components[0].Purchase)
			}
			if mode == "missing" {
				require.Nil(t, result.Components[3].Purchase)
			}
			if mode == "catalog-missing" {
				require.Nil(t, result.Components[2].Sale)
			}
		})
	}
}

func TestProcurementComponentDecimalProductPreservesSmallValues(t *testing.T) {
	for _, tc := range []struct{ a, b, want string }{{"0", "100", "0"}, {"2.5", "0.25", "0.625"}, {"0.000000000001", "0.000000000001", "0.000000000000000000000001"}} {
		require.Equal(t, tc.want, *procurementDecimalProduct(tc.a, tc.b))
	}
	require.Nil(t, procurementDecimalProduct("-1", "2"))
	require.Equal(t, "2", decodeUpstreamBillingPriceReference(gjson.Parse(priceReferenceFixture)).Components["input"])
}

func TestProcurementComponentPriceFreeFastUsesCustomerStandardCharge(t *testing.T) {
	for _, mode := range []string{"enabled", "disabled", "grok", "zero", "ambiguous-tier", "fast-multiplier", "reasoning", "model-billing"} {
		t.Run(mode, func(t *testing.T) {
			s, in := procurementComponentPriceFixture(t)
			in.Product.FreeOpenAIFast = mode != "disabled"
			in.Request.Scope.ServiceTier = "priority"
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
			entry["service_tier"] = "priority"
			entry["price_reference"] = json.RawMessage(strings.Replace(priceReferenceFixture, `"2.000"`, `"3.200000000001"`, 1))
			want, sale := "fail", "1"
			switch mode {
			case "disabled":
				want, sale = "pass", "2"
			case "grok":
				in.Product.Platform, in.Account.Platform = PlatformGrok, PlatformGrok
				s.pricingService.pricingData["gpt-fixture"].LiteLLMProvider = "xai"
				want, sale = "pass", "2"
			case "zero":
				zero := 0.0
				in.Product.ModelPricing = []ChannelModelPricing{{Models: []string{"gpt-fixture"}, Platform: PlatformOpenAI, InputPrice: &zero}}
				sale = "0"
			case "ambiguous-tier":
				s.pricingService.pricingData["gpt-fixture"].DeclaredTokenPrices["input_cost_per_token_priority"] = false
			case "fast-multiplier", "reasoning":
				price, fast := 4e-6, 3.0
				card := ChannelModelPricing{Models: []string{"gpt-fixture"}, Platform: PlatformOpenAI, InputPrice: &price, FastMultiplier: &fast}
				want, sale = "pass", "2"
				if mode == "reasoning" {
					in.Request.Scope.ReasoningEffort, entry["reasoning_effort"] = "high", "high"
					card.ReasoningEffortMultipliers, sale = map[string]float64{"high": 2}, "4"
				}
				in.Product.ModelPricing = []ChannelModelPricing{card}
			case "model-billing":
				in.ModelBilling = ModelBillingConfig{Enabled: true, Rules: []ModelBillingRule{{Model: "gpt-fixture", Multiplier: 2, GroupIDs: []int64{in.Product.ID}}}}
				want, sale = "pass", "2"
			}
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			before, err := json.Marshal(in)
			require.NoError(t, err)
			result := s.ProcurementComponentPrice(t.Context(), in)
			require.Equal(t, want, result.State)
			require.Equal(t, sale, *result.Components[0].Sale)
			require.Equal(t, "priority", in.Request.Scope.ServiceTier, "the purchase contract remains on the actual upstream tier")
			after, err := json.Marshal(in)
			require.NoError(t, err)
			require.Equal(t, string(before), string(after), "the projection must not alter billing inputs or supplier evidence")
		})
	}
}

func TestProcurementComponentPriceCeilingUsesEveryNativeSaleBand(t *testing.T) {
	for _, mode := range []string{"flat", "long-discount", "account-long", "interval-discount", "interval-gap", "one-token-tier", "cache-1h", "cache-12h", "zero", "missing", "free-fast", "invalid-boundary", "output-zero-context", "incomplete-fail", "disabled-interval", "tiny", "invalid-long", "too-many-intervals", "expired-ceiling", "cancel-ceiling"} {
		t.Run(mode, func(t *testing.T) {
			s, in := procurementComponentPriceFixture(t)
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
			entry["price_reference"] = json.RawMessage(priceCeilingFixture)
			price, end := .5e-6, 10
			card := ChannelModelPricing{Models: []string{"gpt-fixture"}, Platform: PlatformOpenAI}
			want := "pass"
			ctx := t.Context()
			switch mode {
			case "output-zero-context":
				delete(s.pricingService.pricingData["gpt-fixture"].DeclaredTokenPrices, "input_cost_per_token")
				s.pricingService.pricingData["gpt-fixture"].OutputCostPerToken = .5e-6
				in.Product.LongContextPricingEnabled = true
				high := 20e-6
				card.Intervals = []PricingInterval{{MinTokens: 0, OutputPrice: &high}}
				in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{7}, ModelPricing: []ChannelModelPricing{card}}
				want = "fail"
			case "incomplete-fail":
				delete(s.pricingService.pricingData["gpt-fixture"].DeclaredTokenPrices, "cache_read_input_token_cost")
				card.CacheWrite12hPrice = &price
				in.Product.ModelPricing = []ChannelModelPricing{card}
				want = "fail"
			case "disabled-interval":
				card.Intervals = []PricingInterval{{MinTokens: 10, InputPrice: &price}}
				in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{7}, ModelPricing: []ChannelModelPricing{card}}
			case "tiny":
				s.pricingService.pricingData["gpt-fixture"].InputCostPerToken = 1e-100
				entry["price_reference"] = json.RawMessage(strings.Replace(priceCeilingFixture, `"input":"2.000"`, `"input":"0"`, 1))
			case "invalid-long":
				in.Product.LongContextPricingEnabled = true
				s.pricingService.pricingData["gpt-fixture"].DeclaredTokenPrices["long_context_input_cost_multiplier"] = false
				want = "unknown"
			case "too-many-intervals":
				in.Product.LongContextPricingEnabled = true
				for i := 0; i < 65; i++ {
					card.Intervals = append(card.Intervals, PricingInterval{MinTokens: i, InputPrice: &price})
				}
				in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{7}, ModelPricing: []ChannelModelPricing{card}}
				want = "unknown"
			case "expired-ceiling":
				in.ReadStarted = time.Now().Add(-time.Hour)
				want = "unknown"
			case "cancel-ceiling":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = "unknown"
			case "long-discount", "account-long":
				catalog := s.pricingService.pricingData["gpt-fixture"]
				catalog.LongContextInputTokenThreshold, catalog.LongContextInputCostMultiplier, catalog.LongContextOutputCostMultiplier = 10, .1, 2
				catalog.DeclaredTokenPrices["long_context_input_token_threshold"], catalog.DeclaredTokenPrices["long_context_input_cost_multiplier"], catalog.DeclaredTokenPrices["long_context_output_cost_multiplier"] = true, true, true
				in.Product.LongContextPricingEnabled = mode == "long-discount"
				if mode == "account-long" {
					in.Account.Extra["openai_long_context_billing_enabled"] = true
				}
				want = "fail"
			case "interval-discount", "interval-gap", "one-token-tier", "invalid-boundary":
				in.Product.LongContextPricingEnabled = true
				card.Intervals = []PricingInterval{{MinTokens: 10, MaxTokens: nil, InputPrice: &price}}
				if mode == "interval-gap" {
					card.Intervals[0].MaxTokens = &end
					card.Intervals[0].MinTokens = 1
				}
				if mode == "one-token-tier" {
					card.Intervals[0].MinTokens = 9
					card.Intervals[0].MaxTokens = &end
				}
				if mode == "invalid-boundary" {
					card.Intervals[0].MinTokens = -1
					want = "unknown"
				} else {
					want = "fail"
				}
				in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{7}, ModelPricing: []ChannelModelPricing{card}}
			case "cache-1h", "cache-12h":
				if mode == "cache-1h" {
					card.CacheWrite1hPrice = &price
				} else {
					card.CacheWrite12hPrice = &price
				}
				in.Product.ModelPricing = []ChannelModelPricing{card}
				want = "fail"
			case "zero":
				zero := 0.0
				card.CacheWrite12hPrice = &zero
				in.Product.ModelPricing = []ChannelModelPricing{card}
				want = "fail"
			case "missing":
				delete(s.pricingService.pricingData["gpt-fixture"].DeclaredTokenPrices, "cache_read_input_token_cost")
				want = "unknown"
			case "free-fast":
				in.Product.FreeOpenAIFast = true
				in.Request.Scope.ServiceTier = "priority"
				entry["service_tier"] = "priority"
			}
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			result := s.ProcurementComponentPrice(ctx, in)
			require.Equal(t, want, result.State, "%+v", result)
			if mode == "invalid-boundary" || mode == "invalid-long" || mode == "too-many-intervals" || mode == "expired-ceiling" || mode == "cancel-ceiling" {
				require.Empty(t, result.Components)
				return
			}
			require.Equal(t, 2, result.Version)
			require.Equal(t, "group_default_text_charge_envelope", result.Basis)
			require.Len(t, result.Components, 4)
			if mode == "output-zero-context" {
				require.Equal(t, 0, result.Components[1].Witness.ContextTokens)
			}
			if mode == "long-discount" || mode == "account-long" {
				require.Equal(t, 11, result.Components[0].Witness.ContextTokens)
			}
			if mode == "tiny" {
				require.NotEqual(t, "0", *result.Components[0].Sale)
			}
			require.NotNil(t, result.ValidUntil)
			in.ProductPreview.ComponentPrice = result
			in.ProductPreview.AssessEvidence(nil, nil, nil, nil, in.EvaluatedAt)
			if want != "pass" {
				require.Equal(t, want, in.ProductPreview.EvaluatedGates.State)
			}
			require.Equal(t, 5, in.ProductPreview.EvaluatedGates.Version)
		})
	}
}

func TestProcurementComponentPriceConfirmsSelectedNativePriceSource(t *testing.T) {
	const catalog = `{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0.0000025,"input_cost_per_token_priority":0.000004,"output_cost_per_token_priority":0.00002,"cache_read_input_token_cost_priority":0,"cache_creation_input_token_cost_priority":0.000005}}`
	for _, mode := range []string{"ambiguous-priority", "missing-standard-priority", "zero-priority-without-standard", "standard-fallback", "explicit-fast-multiplier", "channel-inherited-ratio", "group-inherited-ratio", "interval-explicit", "interval-inherited-ratio", "interval-unmatched"} {
		t.Run(mode, func(t *testing.T) {
			s, in := procurementComponentPriceFixture(t)
			raw, tier, want := catalog, "priority", "pass"
			price, end := 4e-6, 128
			config := ChannelModelPricing{Platform: PlatformOpenAI, Models: []string{"gpt-fixture"}}
			switch mode {
			case "ambiguous-priority", "explicit-fast-multiplier", "channel-inherited-ratio", "group-inherited-ratio", "interval-inherited-ratio":
				raw = strings.Replace(raw, `"input_cost_per_token_priority":0.000004`, `"input_cost_per_token_priority":0.000004,"INPUT_COST_PER_TOKEN_PRIORITY":0.000008`, 1)
				want = "unknown"
				if mode == "explicit-fast-multiplier" {
					fast := 3.0
					config.FastMultiplier, want = &fast, "pass"
				}
				if mode == "channel-inherited-ratio" || mode == "group-inherited-ratio" {
					config.InputPrice = &price
				}
				if mode == "interval-inherited-ratio" {
					config.Intervals = []PricingInterval{{MinTokens: 0, MaxTokens: &end, InputPrice: &price}}
				}
			case "missing-standard-priority", "zero-priority-without-standard", "interval-explicit", "interval-unmatched":
				raw = strings.Replace(raw, `"input_cost_per_token":0.000002,`, "", 1)
				if mode == "zero-priority-without-standard" {
					raw = strings.Replace(raw, `"input_cost_per_token_priority":0.000004`, `"input_cost_per_token_priority":0`, 1)
					want = "unknown"
				}
				if mode == "interval-explicit" || mode == "interval-unmatched" {
					tier = "unspecified"
					config.Intervals = []PricingInterval{{MinTokens: 0, MaxTokens: &end, InputPrice: &price}}
					if mode == "interval-unmatched" {
						config.Intervals[0].MinTokens, want = 2, "unknown"
					}
				}
			case "standard-fallback":
				var object map[string]map[string]any
				require.NoError(t, json.Unmarshal([]byte(raw), &object))
				for _, key := range []string{"input_cost_per_token_priority", "output_cost_per_token_priority", "cache_read_input_token_cost_priority", "cache_creation_input_token_cost_priority"} {
					delete(object["gpt-fixture"], key)
				}
				encoded, err := json.Marshal(object)
				require.NoError(t, err)
				raw = string(encoded)
			}
			parsed, err := s.pricingService.parsePricingData([]byte(raw))
			require.NoError(t, err)
			s.pricingService.pricingData = parsed
			if mode == "group-inherited-ratio" {
				in.Product.ModelPricing = []ChannelModelPricing{config}
			} else if mode != "ambiguous-priority" && mode != "missing-standard-priority" && mode != "zero-priority-without-standard" && mode != "standard-fallback" {
				in.Channel = &Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{7}, ModelPricing: []ChannelModelPricing{config}}
			}
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])["service_tier"] = tier
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			in.Request.Scope.ServiceTier = tier
			result := s.ProcurementComponentPrice(t.Context(), in)
			require.Equal(t, want, result.State, "%+v", result)
			require.Len(t, result.Components, 4)
			if want == "unknown" {
				require.Nil(t, result.Components[0].Sale, "an unconfirmed source must not supply a sale price")
				require.Nil(t, result.Components[0].Limit)
			} else {
				require.NotNil(t, result.Components[0].Sale)
			}
		})
	}
}

func TestProcurementComponentPriceNativePolicyDependencies(t *testing.T) {
	for _, mode := range []string{"fixed-fast-ratio", "implicit-cache-write-input", "explicit-cache-write"} {
		t.Run(mode, func(t *testing.T) {
			s, in := procurementComponentPriceFixture(t)
			const model = "gpt-5.6-sol"
			in.Request.PublicModel, in.Request.Scope.Model = model, model
			in.Request.Scope.ServiceTier = "priority"
			data := `{"gpt-5.6-sol":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000002,"output_cost_per_token":0.00001,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0,"input_cost_per_token_priority":0.000004,"INPUT_COST_PER_TOKEN_PRIORITY":0.000008,"output_cost_per_token_priority":0.00002,"cache_read_input_token_cost_priority":0,"cache_creation_input_token_cost_priority":0}}`
			if mode != "fixed-fast-ratio" {
				data = strings.Replace(data, `"input_cost_per_token":0.000002`, `"input_cost_per_token":0.000002,"INPUT_COST_PER_TOKEN":0.000004`, 1)
			}
			if mode == "explicit-cache-write" {
				price := 2.5e-6
				in.Product.ModelPricing = []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{model}, CacheWritePrice: &price}}
			}
			parsed, err := s.pricingService.parsePricingData([]byte(data))
			require.NoError(t, err)
			s.pricingService.pricingData = parsed
			snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
			entry := assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])
			entry["model"], entry["service_tier"] = model, "priority"
			in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			result := s.ProcurementComponentPrice(t.Context(), in)
			if mode == "fixed-fast-ratio" {
				require.Equal(t, "pass", result.State, "native fixed Fast ratio does not use the conflicting raw tier")
				require.Equal(t, "2", *result.Components[0].Sale)
				billing := NewBillingService(nil, s.pricingService)
				cost, err := billing.CalculateTokenCostForRequest(TokenCostRequest{Ctx: t.Context(), Model: model, Group: in.Product, Tokens: UsageTokens{CacheCreationTokens: 1},
					RateMultiplier: in.ProductPreview.DefaultD, PricingAt: in.EvaluatedAt, ServiceTier: "priority", Resolver: NewModelPricingResolver(nil, billing)})
				require.NoError(t, err)
				require.Equal(t, procurementDecimalProduct(strconv.FormatFloat(cost.ActualCost, 'f', -1, 64), "1000000"), result.Components[3].Sale, "retain the native decimal spelling, without display rounding")
			} else {
				require.Equal(t, "unknown", result.State)
				require.Nil(t, result.Components[0].Sale)
				if mode == "explicit-cache-write" {
					require.NotNil(t, result.Components[3].Sale, "an explicit cache-write card removes the implicit input dependency")
				} else {
					require.Nil(t, result.Components[3].Sale, "implicit write premium inherits the unconfirmed input price")
				}
			}
		})
	}
}

func TestProcurementComponentPriceProvenanceEachComponent(t *testing.T) {
	for _, field := range procurementTextPriceComponents {
		for _, tier := range []string{"unspecified", "priority"} {
			for _, override := range []bool{false, true} {
				t.Run(field.code+"/"+tier+"/override="+strconv.FormatBool(override), func(t *testing.T) {
					s, in := procurementComponentPriceFixture(t)
					catalog := s.pricingService.pricingData["gpt-fixture"]
					key := field.catalogKey
					if tier != "unspecified" {
						key += "_priority"
						// Ensure this component actually uses its explicit tier,
						// rather than the native zero-tier Standard fallback.
						if field.code == "cache_read" {
							catalog.CacheReadInputTokenCostPriority = 1e-6
						}
					}
					catalog.DeclaredTokenPrices[key] = false
					snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
					assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])["service_tier"] = tier
					in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
					in.Request.Scope.ServiceTier = tier
					if override {
						price, fast := 4e-6, 2.0
						card := ChannelModelPricing{Models: []string{"gpt-fixture"}, Platform: PlatformOpenAI, FastMultiplier: &fast}
						*map[string]**float64{"input": &card.InputPrice, "output": &card.OutputPrice, "cache_read": &card.CacheReadPrice, "cache_write": &card.CacheWritePrice}[field.code] = &price
						in.Product.ModelPricing = []ChannelModelPricing{card}
					}
					result := s.ProcurementComponentPrice(t.Context(), in)
					var row ProcurementComponentPrice
					for _, candidate := range result.Components {
						if candidate.Code == field.code {
							row = candidate
						}
					}
					if override {
						require.NotNil(t, row.Sale, "explicit card plus Fast multiplier has an independent source")
					} else {
						require.Nil(t, row.Sale)
						require.Equal(t, "unknown", row.State)
					}
					if tier == "priority" {
						// Billing accepts Fast as an internal alias, while the
						// observed OpenAI wire scope must still say priority.
						billing := NewBillingService(nil, s.pricingService)
						original, err := billing.GetModelPricing("gpt-fixture")
						require.NoError(t, err)
						resolver := NewModelPricingResolver(nil, billing)
						resolved := resolver.Resolve(t.Context(), PricingInput{Model: "gpt-fixture", Group: in.Product})
						selected := resolver.GetIntervalPricing(resolved, 1)
						require.Equal(t, override, field.declared(catalog, original, resolved, selected, "gpt-fixture", "fast", 1))
					}
				})
			}
		}
	}
}

func TestProcurementComponentSummaryIncludesRejectionUnknownAndExpiry(t *testing.T) {
	for _, state := range []string{"pass", "fail", "unknown", "expired"} {
		t.Run(state, func(t *testing.T) {
			s, in := procurementComponentPriceFixture(t)
			result := s.ProcurementComponentPrice(t.Context(), in)
			result.State = state
			result.Reason = map[string]string{"pass": "base_components_covered", "fail": "component_exceeds_limit", "unknown": "components_unconfirmed"}[state]
			if state == "expired" {
				result.ValidUntil = probeTimePtr(in.EvaluatedAt)
			}
			product := in.ProductPreview
			product.ComponentPrice = result
			product.AccountControls = &ProcurementAccountControlsPreview{Version: 1, State: "pass", Reason: "account_controls_passed", EvaluatedAt: in.EvaluatedAt, ValidUntil: in.ProductPreview.PriceValidUntil}
			product.AssessEvidence(nil, nil, nil, nil, in.EvaluatedAt)
			gates := product.EvaluatedGates
			require.Equal(t, 5, gates.Version)
			require.Len(t, gates.Gates, 3)
			want := state
			if state == "expired" {
				want = "unknown"
			}
			require.Equal(t, want, gates.State)
			require.Equal(t, "component_price", gates.Gates[2].Key)
			if want != "pass" {
				require.Equal(t, "component_price_"+map[string]string{"fail": "failed", "unknown": "unavailable"}[want], gates.Reason)
			}
			product.AccountControls.State, product.AccountControls.Reason = "fail", "scheduling_disabled"
			product.AssessEvidence(nil, nil, nil, nil, in.EvaluatedAt)
			require.Equal(t, "fail", product.EvaluatedGates.State)
			require.Equal(t, "account_controls_failed", product.EvaluatedGates.Reason, "the first known failure still wins")
		})
	}
}

func TestProcurementComponentCatalogReloadCannotMixRows(t *testing.T) {
	s, in := procurementComponentPriceFixture(t)
	one := s.pricingService.pricingData
	two, err := s.pricingService.parsePricingData([]byte(`{"gpt-fixture":{"litellm_provider":"openai","mode":"chat","input_cost_per_token":0.000004,"output_cost_per_token":0.00002,"cache_read_input_token_cost":0,"cache_creation_input_token_cost":0.000005}}`))
	require.NoError(t, err)
	var wait sync.WaitGroup
	wait.Add(1)
	go func() {
		defer wait.Done()
		for i := 0; i < 100; i++ {
			s.pricingService.mu.Lock()
			if i%2 == 0 {
				s.pricingService.pricingData = one
			} else {
				s.pricingService.pricingData = two
			}
			s.pricingService.mu.Unlock()
		}
	}()
	for i := 0; i < 100; i++ {
		result := s.ProcurementComponentPrice(t.Context(), in)
		require.Equal(t, "pass", result.State)
		input, err := strconv.ParseFloat(*result.Components[0].Sale, 64)
		require.NoError(t, err)
		output, err := strconv.ParseFloat(*result.Components[1].Sale, 64)
		require.NoError(t, err)
		require.Equal(t, input*5, output)
	}
	wait.Wait()
}

func TestProcurementComponentNativeModelPeakDeadline(t *testing.T) {
	for _, peak := range []bool{false, true} {
		s, in := procurementComponentPriceFixture(t)
		at := time.Date(2026, time.November, 30, 0, 59, 50, 0, time.UTC)
		if peak {
			at = at.Add(10 * time.Second)
		}
		in.EvaluatedAt = at
		in.Product.Platform, in.Account.Platform = PlatformDeepseek, PlatformDeepseek
		in.Request.PublicModel, in.Request.Scope.Model = "deepseek-v4-pro", "deepseek-v4-pro"
		in.ProductPreview.PriceValidUntil = probeTimePtr(at.Add(ProcurementPreviewTTL))
		catalog := s.pricingService.pricingData["gpt-fixture"]
		catalog.LiteLLMProvider = "deepseek"
		s.pricingService.pricingData = map[string]*LiteLLMModelPricing{"deepseek-v4-pro": catalog}
		snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
		observed, until := at.Add(-time.Minute), at.Add(time.Hour)
		snapshot.LastAttemptAt, snapshot.ReceivedAt, snapshot.FreshUntil = observed, &observed, &until
		snapshot.Data["observed_at"] = observed.Format(time.RFC3339Nano)
		entry := billingApplicabilityEntry("responses_http", "unspecified", true)
		entry["model"] = "deepseek-v4-pro"
		entry["price_reference"] = json.RawMessage(strings.Replace(priceReferenceFixture, `"output":"10"`, `"output":"0.1"`, 1))
		snapshot.Data[upstreamBillingApplicabilityKey] = billingApplicabilityFixture(observed, entry)
		in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
		result := s.ProcurementComponentPrice(t.Context(), in)
		if peak {
			require.Equal(t, "pass", result.State)
			require.Equal(t, "0.66", *result.Components[0].Sale)
			require.Equal(t, at.Add(ProcurementPreviewTTL), *result.ValidUntil)
		} else {
			require.Equal(t, "fail", result.State)
			require.Equal(t, "0.33", *result.Components[0].Sale)
			require.Equal(t, at.Add(10*time.Second), *result.ValidUntil)
		}
	}
}

func TestProcurementComponentPriceLabelsUserSaleAndUnknownScope(t *testing.T) {
	for _, ceiling := range []bool{false, true} {
		for _, invalid := range []bool{false, true} {
			s, in := procurementComponentPriceFixture(t)
			id := int64(55)
			in.ProductPreview.SaleUserID = &id
			in.ProductPreview.PriceBasis = "user_group"
			if ceiling {
				snapshot := decodeUpstreamBillingProbeSnapshot(in.Account.Extra)
				assertions.Type[map[string]any](t, assertions.Type[[]any](t, assertions.Type[map[string]any](t, snapshot.Data[upstreamBillingApplicabilityKey])["entries"])[0])["price_reference"] = json.RawMessage(priceCeilingFixture)
				in.Account.Extra[UpstreamBillingProbeExtraKey] = snapshot
			}
			if invalid {
				in.Request.Scope.Protocol = "unknown"
			}
			out := s.ProcurementComponentPrice(t.Context(), in)
			require.True(t, strings.HasPrefix(out.Basis, "user_group_"))
			if invalid {
				require.Equal(t, "unknown", out.State)
			} else {
				require.Equal(t, "pass", out.State)
			}
		}
	}
}
