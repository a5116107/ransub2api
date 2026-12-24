//go:build unit

package service

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type procurementCacheTestReader func(context.Context, *Account, AvailabilityRequestScope) (*ProcurementCacheScopeEvidence, error)

func TestProcurementCacheNativeWSZeroSendAndRecovery(t *testing.T) {
	server, _, frames := qualityBudgetWSServer(t)
	_, gateway, account := availabilityWSTestServices(t, server)
	rate := .5
	account.RateMultiplier = &rate
	group := profitControlTestGroup(7, 0, 0)
	group.ProcurementPolicy = procurementCachePolicy()
	for _, state := range []string{"unknown", "current", "http_evidence", "expired", "current"} {
		gate := &openAIProfitControlGate{groupID: group.ID, platform: group.Platform, threshold: 1, procurementPolicy: group.ProcurementPolicy,
			procurementGroup: func(context.Context) (*Group, error) { return group, nil }, cacheEvidence: &sync.Map{}}
		gate.cacheReader = procurementCacheTestReader(func(_ context.Context, a *Account, scope AvailabilityRequestScope) (*ProcurementCacheScopeEvidence, error) {
			_, e := procurementCacheFixture()
			e.AccountID, e.Scope = a.ID, scope
			if state == "unknown" {
				e.State = "unknown"
			}
			if state == "http_evidence" {
				e.Scope.Protocol = "responses_http"
			}
			if state == "expired" {
				e.ValidUntil = &e.EvaluatedAt
			}
			return e, nil
		})
		ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, gate)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
		before := frames.Load()
		result, err := gateway.Forward(ctx, c, account, []byte(`{"model":"target","input":"local cache gate acceptance","stream":true}`))
		if state == "current" {
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, before+1, frames.Load())
		} else {
			require.Error(t, err)
			require.Equal(t, before, frames.Load(), "unconfirmed or HTTP cache evidence sends no WS generation")
		}
	}
	require.EqualValues(t, 2, frames.Load())
}

func (f procurementCacheTestReader) ReadProcurementCacheScopeEvidence(ctx context.Context, a *Account, s AvailabilityRequestScope) (*ProcurementCacheScopeEvidence, error) {
	return f(ctx, a, s)
}

func procurementCachePolicy() *ProcurementPolicy {
	rate, rounds := .8, 1
	return &ProcurementPolicy{Version: 10, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, Quality: "not_required", Availability: "not_required", TextCost: "not_required", ModelBehavior: "not_required", EvidenceTemplate: &domain.ProcurementEvidenceTemplate{Version: 1, Code: "custom"}, Cache: &domain.ProcurementCacheRequirement{Mode: "current_probe", MinTokenHitRate: &rate, MinWarmRounds: &rounds}}
}

func TestAnthropicCacheAffinityCandidateRequiresNativeTextStream(t *testing.T) {
	groupID := int64(7)
	account := &Account{ID: 71, Platform: PlatformAnthropic, Type: AccountTypeAPIKey}
	gate := &openAIProfitControlGate{groupID: groupID, platform: PlatformAnthropic, procurementPolicy: procurementCachePolicy()}
	testCandidate := func(body string) (context.Context, bool) {
		request := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
		request.Header.Set("Anthropic-Version", "2023-06-01")
		group := &Group{ID: groupID, Platform: PlatformAnthropic, Status: StatusActive, Hydrated: true}
		base := WithGatewayMessagesSelection(context.WithValue(t.Context(), ctxkey.Group, group), "claude-sonnet-4-5")
		ctx := WithNativeTextCacheAffinityCandidate(base, &groupID, request, []byte(body))
		ctx = context.WithValue(ctx, openAIProfitControlGateCtxKey{}, gate)
		return ctx, deferNativeTextCacheSessionBinding(ctx, &groupID, account)
	}
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{name: "text streaming", body: `{"model":"claude-sonnet-4-5","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"fixture"}]}`, want: true},
		{name: "standard speed", body: `{"model":"claude-sonnet-4-5","stream":true,"speed":"standard","messages":[{"role":"user","content":"fixture"}]}`, want: true},
		{name: "fast speed", body: `{"model":"claude-opus-4-6","stream":true,"speed":"fast","messages":[{"role":"user","content":"fixture"}]}`, want: true},
		{name: "visible text history", body: `{"model":"claude-sonnet-4-5","stream":true,"messages":[{"role":"user","content":"fixture"},{"role":"assistant","content":"prior answer"},{"role":"user","content":"continue"}]}`, want: true},
		{name: "nonstream", body: `{"model":"claude-sonnet-4-5","stream":false,"max_tokens":16,"messages":[{"role":"user","content":"fixture"}]}`},
		{name: "tool field", body: `{"model":"claude-sonnet-4-5","stream":true,"max_tokens":16,"tools":[],"messages":[{"role":"user","content":"fixture"}]}`},
		{name: "tool choice", body: `{"model":"claude-sonnet-4-5","stream":true,"max_tokens":16,"tool_choice":{"type":"none"},"messages":[{"role":"user","content":"fixture"}]}`},
		{name: "file input", body: `{"model":"claude-sonnet-4-5","stream":true,"max_tokens":16,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"fixture"}}]}]}`},
		{name: "opaque history", body: `{"model":"claude-sonnet-4-5","stream":true,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"private","signature":"opaque"}]},{"role":"user","content":"continue"}]}`},
		{name: "unknown request option", body: `{"model":"claude-sonnet-4-5","stream":true,"max_tokens":16,"future_option":true,"messages":[{"role":"user","content":"fixture"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, got := testCandidate(tc.body)
			if tc.name == "text streaming" {
				candidate, ok := ctx.Value(nativeTextCacheAffinityCandidateKey{}).(nativeTextCacheAffinityCandidate)
				require.True(t, ok)
				require.True(t, candidate.supported)
			}
			require.Equal(t, tc.want, got)
			require.False(t, procurementPreservesSession(ctx, &groupID), "native Messages never grants OpenAI binding or scoring behavior")
		})
	}
}

func TestGeminiCacheAffinityCandidateRequiresNativeTextStream(t *testing.T) {
	group := &Group{ID: 7, Platform: PlatformGemini, Status: StatusActive, Hydrated: true}
	const body = `{"contents":[{"role":"user","parts":[{"text":"fixture"}]}]}`
	const path = "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse"
	for _, tc := range []struct {
		name, payload, path string
		want                bool
	}{
		{"text", body, path, true},
		{"text-history", `{"contents":[{"role":"user","parts":[{"text":"fixture"}]},{"role":"model","parts":[{"text":"prior"}]},{"role":"user","parts":[{"text":"continue"}]}]}`, path, true},
		{"system", `{"contents":[{"parts":[{"text":"fixture"}]}],"systemInstruction":{"parts":[{"text":"system"}]}}`, path, true},
		{"thinking", `{"contents":[{"parts":[{"text":"fixture"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":1024}}}`, path, true},
		{"unary", body, "/v1beta/models/gemini-2.5-flash:generateContent", false},
		{"tokens", body, "/v1beta/models/gemini-2.5-flash:countTokens", false},
		{"internal", body, "/v1internal:streamGenerateContent?alt=sse", false},
		{"extra-query", body, path + "&unknown=true", false},
		{"no-sse", body, strings.TrimSuffix(path, "?alt=sse"), false},
		{"tool-field", `{"contents":[{"parts":[{"text":"fixture"}]}],"tools":[]}`, path, false},
		{"tool-config", `{"contents":[{"parts":[{"text":"fixture"}]}],"toolConfig":{"functionCallingConfig":{"mode":"NONE"}}}`, path, false},
		{"tool-result", `{"contents":[{"parts":[{"functionResponse":{"name":"fixture","response":{}}}]}]}`, path, false},
		{"signature", `{"contents":[{"parts":[{"text":"fixture","thoughtSignature":"opaque"}]}]}`, path, false},
		{"file", `{"contents":[{"parts":[{"fileData":{"fileUri":"files/fixture"}}]}]}`, path, false},
		{"cached-content", `{"contents":[{"parts":[{"text":"fixture"}]}],"cachedContent":"cachedContents/fixture"}`, path, false},
		{"unknown-option", `{"contents":[{"parts":[{"text":"fixture"}]}],"future":true}`, path, false},
		{"malformed", `{`, path, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := WithGatewayGeminiSelection(context.WithValue(t.Context(), ctxkey.Group, group), "gemini-2.5-flash")
			request := httptest.NewRequest(http.MethodPost, tc.path, nil)
			ctx = WithNativeTextCacheAffinityCandidate(ctx, &group.ID, request, []byte(tc.payload))
			ctx = context.WithValue(ctx, openAIProfitControlGateCtxKey{}, &openAIProfitControlGate{groupID: group.ID, platform: PlatformGemini, procurementPolicy: procurementCachePolicy()})
			require.Equal(t, tc.want, deferNativeTextCacheSessionBinding(ctx, &group.ID, &Account{ID: 72, Platform: PlatformGemini, Type: AccountTypeAPIKey}))
			require.False(t, procurementPreservesSession(ctx, &group.ID), "native Gemini cannot grant OpenAI binding or score privileges")
		})
	}
}

type nativeTextCacheBindingCAS struct {
	*stubGatewayCache
	swaps []SessionAccountBindingSwap
	err   error
}

func (c *nativeTextCacheBindingCAS) CompareAndSwapSessionAccountID(_ context.Context, _ int64, swap SessionAccountBindingSwap) (bool, error) {
	c.swaps = append(c.swaps, swap)
	return c.err == nil, c.err
}

func TestNativeTextCacheSessionBindingPoliciesAndCAS(t *testing.T) {
	for _, platform := range []string{PlatformAnthropic, PlatformGemini} {
		for _, scenario := range []string{"new", "takeover", "canceled", "read-only-cache", "write-failed", "negative-owner", "no-cache", "off", "invalid-policy", "unknown-config", "no-gate", "wrong-group", "wrong-platform", "oauth", "parent", "other-account-platform", "no-route-authority", "unknown-request", "other-protocol", "managed-credential", "service-account"} {
			t.Run(platform+"/"+scenario, func(t *testing.T) {
				group := profitControlTestGroup(7, 1, 0)
				group.Platform, group.ProcurementPolicy = platform, procurementCachePolicy()
				gate := &openAIProfitControlGate{groupID: group.ID, platform: group.Platform, procurementPolicy: group.ProcurementPolicy}
				base := WithGatewayMessagesSelection(context.WithValue(t.Context(), ctxkey.Group, group), "claude-fixture")
				request := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
				body := []byte(`{"model":"claude-fixture","stream":true,"messages":[{"role":"user","content":"fixture"}]}`)
				if platform == PlatformGemini {
					base = WithGatewayGeminiSelection(context.WithValue(t.Context(), ctxkey.Group, group), "gemini-fixture")
					request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-fixture:streamGenerateContent?alt=sse", nil)
					body = []byte(`{"contents":[{"role":"user","parts":[{"text":"fixture"}]}]}`)
				}
				if scenario == "no-route-authority" {
					base = t.Context()
				}
				ctx := WithNativeTextCacheAffinityCandidate(base, &group.ID, request, body)
				if scenario == "unknown-request" || scenario == "other-protocol" {
					if scenario == "other-protocol" {
						request.URL.Path = "/v1/chat/completions"
					} else {
						body = []byte(`{"model":"claude-fixture","stream":true,"future":true}`)
					}
					ctx = WithNativeTextCacheAffinityCandidate(ctx, &group.ID, request, body)
				}
				ctx = context.WithValue(ctx, openAIProfitControlGateCtxKey{}, gate)
				account := &Account{ID: 72, Platform: platform, Type: AccountTypeAPIKey}
				cache := &nativeTextCacheBindingCAS{stubGatewayCache: &stubGatewayCache{}}
				svc := &GatewayService{cache: cache}
				expectedAccountID := int64(71)
				groupID := group.ID
				wantSwap, wantErr := false, false
				switch scenario {
				case "new", "takeover":
					wantSwap = true
					if scenario == "new" {
						expectedAccountID = 0
					}
				case "canceled":
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
					wantErr = true
				case "read-only-cache":
					svc.cache = cache.stubGatewayCache
					wantErr = true
				case "write-failed":
					cache.err, wantSwap, wantErr = errors.New("synthetic CAS failure"), true, true
				case "negative-owner":
					expectedAccountID = -1
				case "no-cache":
					svc.cache = nil
				case "off":
					gate.procurementPolicy.Cache = &domain.ProcurementCacheRequirement{Mode: "not_required"}
				case "invalid-policy":
					gate.procurementPolicy.Revision = 0
				case "unknown-config":
					gate.configUnavailable = true
				case "no-gate":
					ctx = context.WithValue(ctx, openAIProfitControlGateCtxKey{}, (*openAIProfitControlGate)(nil))
				case "wrong-group":
					groupID++
				case "wrong-platform":
					gate.platform = PlatformOpenAI
				case "oauth":
					account.Type = AccountTypeOAuth
				case "parent":
					parentID := int64(90)
					account.ParentAccountID = &parentID
				case "other-account-platform":
					account.Platform = PlatformOpenAI
				case "managed-credential":
					account.AuthConnectionID = "managed-fixture"
				case "service-account":
					account.Type = AccountTypeServiceAccount
				}
				applied, err := svc.CommitNativeTextCacheSessionBinding(ctx, &groupID, "native-session", expectedAccountID, account)
				require.Equal(t, wantErr, err != nil)
				require.Equal(t, wantSwap && !wantErr, applied)
				if !wantSwap {
					require.Empty(t, cache.swaps)
					return
				}
				require.Equal(t, []SessionAccountBindingSwap{{SessionHash: "native-session", ExpectedAccountID: expectedAccountID, AccountID: account.ID, TTL: stickySessionTTL}}, cache.swaps,
					"native text reuses the exact single-key CAS, never OpenAI prefixes or a fresh owner read")
			})
		}
	}
}

func procurementCacheFixture() (*Account, *ProcurementCacheScopeEvidence) {
	plan, result, at := cacheEvidenceFixture()
	result.CacheProbeValidity = AssessUpstreamCacheProbeValidity(result, plan.UpdatedAt, plan.Enabled, at, &QualityMeasurementRouteValidity{Status: "matching", Reason: "route_matches"})
	account := &Account{ID: plan.AccountID}
	return account, AssessProcurementCacheScopeEvidence(account, *result.PelicanConfig.CacheProbeResult.Rounds[0].Scope, result, at)
}

func TestProcurementCacheCurrentExactThreshold(t *testing.T) {
	for _, scenario := range []string{"pass", "low", "no-hit", "few-rounds", "expired", "superseded", "future-version", "missing-source", "nan", "overflow", "no-deadline", "different-clock", "function", "ws", "off", "old"} {
		t.Run(scenario, func(t *testing.T) {
			_, e := procurementCacheFixture()
			policy, at, want := procurementCachePolicy(), e.EvaluatedAt, "procurement_cache_unavailable"
			switch scenario {
			case "pass":
				want = ""
			case "low":
				*e.TokenHitRate, want = .79, "procurement_cache_failed"
			case "no-hit":
				*e.TokenHitRate, *e.RequestHitRate, want = 0, 0, "procurement_cache_failed"
			case "few-rounds":
				*policy.Cache.MinWarmRounds = 2
			case "expired":
				e.ValidUntil = &at
			case "superseded":
				e.State, e.Reason = "unknown", "measurement_superseded"
			case "future-version":
				e.Version = 2
			case "missing-source":
				e.Source = "downstream_key_traffic"
			case "nan":
				*e.TokenHitRate = math.NaN()
			case "overflow":
				*e.RequestHitRate = 2
			case "no-deadline":
				e.ValidUntil = nil
			case "different-clock":
				at = at.Add(time.Second)
			case "function":
				e.Scope.Capability = "client_function"
			case "ws":
				e.Scope.Protocol = "responses_ws_v2"
				want = ""
			case "off", "old":
				if scenario == "off" {
					policy.Cache = &domain.ProcurementCacheRequirement{Mode: "not_required"}
				} else {
					policy.Version, policy.Cache = 9, nil
				}
				require.Nil(t, ProcurementCache(policy, e, at))
				return
			}
			require.Equal(t, want, procurementCacheReason(policy.Cache, e, at))
			preview := ProcurementCache(policy, e, at)
			require.NotNil(t, preview)
			expected := "unknown"
			switch want {
			case "":
				expected = "pass"
			case "procurement_cache_failed":
				expected = "fail"
			}
			require.Equal(t, expected, preview.State)
			*preview.Requirement.MinTokenHitRate = 1
			require.Equal(t, .8, *policy.Cache.MinTokenHitRate, "preview must not mutate product authority")
		})
	}
}

func TestProcurementCacheCandidateNeverAuthorizesFinalSend(t *testing.T) {
	for _, scenario := range []string{"new-failure", "other-account", "other-model", "other-tier", "wire-unconfirmed", "nil-scope", "read-error", "slow-read"} {
		t.Run(scenario, func(t *testing.T) {
			account, evidence := procurementCacheFixture()
			gate := &openAIProfitControlGate{procurementPolicy: procurementCachePolicy(), cacheEvidence: &sync.Map{}}
			calls := 0
			gate.cacheReader = procurementCacheTestReader(func(context.Context, *Account, AvailabilityRequestScope) (*ProcurementCacheScopeEvidence, error) {
				calls++
				if calls == 1 {
					return evidence, nil
				}
				copy := *evidence
				switch scenario {
				case "new-failure":
					copy.State = "unknown"
				case "other-account":
					copy.AccountID++
				case "other-model":
					copy.Scope.Model = "other"
				case "other-tier":
					copy.Scope.ServiceTier = "priority"
				case "read-error":
					return nil, errors.New("authority offline")
				case "slow-read":
					until := copy.EvaluatedAt.Add(time.Millisecond)
					copy.ValidUntil = &until
					time.Sleep(3 * time.Millisecond)
				}
				return &copy, nil
			})
			require.Empty(t, procurementCacheScopeVetoReason(t.Context(), gate, account, &evidence.Scope))
			require.Empty(t, procurementCacheScopeVetoReason(t.Context(), gate, account, &evidence.Scope))
			require.Equal(t, 1, calls)
			ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, gate)
			ctx = context.WithValue(ctx, procurementActualScopeKey{}, func() *AvailabilityRequestScope {
				if scenario == "nil-scope" {
					return nil
				}
				return &evidence.Scope
			})
			if scenario == "wire-unconfirmed" {
				ctx = context.WithValue(ctx, procurementQualityWireConfirmedKey{}, func() bool { return false })
			}
			require.Equal(t, "procurement_cache_unavailable", procurementCacheCandidateVetoReason(ctx, account))
		})
	}
}

type procurementCacheGroupAuthority struct {
	GroupRepository
	ProcurementCacheScopeEvidenceReader
}

func TestProcurementCachePostSlotAndRegionalAuthority(t *testing.T) {
	account := billingCandidateAccount(t, 901, billingApplicabilityEntry("responses_http", "priority", true))
	group := profitControlTestGroup(7, 0, 0)
	group.ProcurementPolicy = procurementCachePolicy()
	ctx := billingCandidateContext(t, &OpenAIGatewayService{}, group, `{"model":"gpt-fixture","input":"fixture","stream":true,"service_tier":"priority"}`)
	gate := assertions.Type[*openAIProfitControlGate](t, ctx.Value(openAIProfitControlGateCtxKey{}))
	gate.procurementGroup = func(context.Context) (*Group, error) { return group, nil }
	state, calls := "current", 0
	reader := procurementCacheTestReader(func(_ context.Context, a *Account, scope AvailabilityRequestScope) (*ProcurementCacheScopeEvidence, error) {
		calls++
		_, e := procurementCacheFixture()
		e.AccountID, e.Scope, e.State = a.ID, scope, state
		return e, nil
	})
	gate.cacheReader, gate.cacheEvidence = reader, &sync.Map{}
	for _, next := range []string{"current", "unknown", "current"} {
		state, calls = next, 0
		_, vetoed, reason := profitControlVetoLatest(ctx, account, nil)
		require.Equal(t, state != "current", vetoed, reason)
		require.Equal(t, 1, calls)
	}
	repo := &procurementCacheGroupAuthority{ProcurementCacheScopeEvidenceReader: reader}
	snapshot := &SchedulerSnapshotService{groupRepo: repo, localSnapshotReader: &LocalSchedulerSnapshotStore{}}
	require.Nil(t, procurementCacheReader(snapshot, repo), "regions do not borrow primary evidence")
	snapshot.localSnapshotReader = nil
	require.Same(t, repo, procurementCacheReader(snapshot, nil))
	require.Same(t, repo, procurementCacheReader(nil, repo))
}

func TestProcurementCacheBothSchedulersKeepBinding(t *testing.T) {
	for _, engine := range []string{"true", "false"} {
		t.Run(engine, func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
			entry := billingApplicabilityEntry("responses_http", "priority", true)
			first, second := billingCandidateAccount(t, 901, entry), billingCandidateAccount(t, 902, entry)
			cache := &stubGatewayCache{sessionBindings: map[string]int64{"cache-sticky": first.ID}}
			concurrency := &upstreamCostTrackingConcurrencyCache{loadMap: map[int64]*AccountLoadInfo{first.ID: {AccountID: first.ID}, second.ID: {AccountID: second.ID}}}
			svc := &OpenAIGatewayService{cache: cache, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{*first, *second}}, rateLimitService: newOpenAIAdvancedSchedulerRateLimitService(engine), concurrencyService: NewConcurrencyService(concurrency)}
			group := profitControlTestGroup(7, 0, 0)
			group.ProcurementPolicy = procurementCachePolicy()
			for _, state := range []string{"first-low", "first-recovers"} {
				ctx := billingCandidateContext(t, svc, group, `{"model":"gpt-fixture","input":"fixture","stream":true,"service_tier":"priority"}`)
				gate := assertions.Type[*openAIProfitControlGate](t, ctx.Value(openAIProfitControlGateCtxKey{}))
				gate.cacheReader = procurementCacheTestReader(func(_ context.Context, a *Account, scope AvailabilityRequestScope) (*ProcurementCacheScopeEvidence, error) {
					_, e := procurementCacheFixture()
					e.AccountID, e.Scope = a.ID, scope
					if state == "first-low" && a.ID == first.ID {
						*e.TokenHitRate = .1
					}
					return e, nil
				})
				for _, session := range []string{"", "cache-sticky"} {
					selected, _, err := svc.SelectAccountWithScheduler(ctx, &group.ID, "", session, "gpt-fixture", nil, OpenAIUpstreamTransportAny, false)
					require.NoError(t, err)
					require.NotNil(t, selected)
					if state == "first-low" {
						require.Equal(t, second.ID, selected.Account.ID)
					}
					if selected.ReleaseFunc != nil {
						selected.ReleaseFunc()
					}
				}
				require.Equal(t, first.ID, cache.sessionBindings["cache-sticky"])
				require.Zero(t, cache.deletedSessions["cache-sticky"])
			}
		})
	}
}

func TestProcurementCacheNativeGeminiShape(t *testing.T) {
	for _, settings := range []string{``, `,"generationConfig":{"thinkingConfig":{"thinkingBudget":0}}`, `,"generationConfig":{"thinkingConfig":{"thinkingLevel":"high"}}`} {
		request := httptest.NewRequest(http.MethodPost, "https://scope.invalid/v1beta/models/gemini-fixture:streamGenerateContent?alt=sse", nil)
		payload := []byte(`{"contents":[{"role":"user","parts":[{"text":"scope"}]}]` + settings + `}`)
		scope := availabilityScopeForRequest(request, payload)
		require.NotNil(t, scope)
		require.True(t, billingApplicabilityScopeShapeKnown(*scope))
		require.True(t, availabilityEvidenceScopeShapeKnown(*scope), "the shared native Gemini wire shape is known; legacy answer readers still require the explicit behavior opt-in")
		for _, field := range []string{"tier", "summary", "verbosity", "thinking", "version", "options", "connection"} {
			other := *scope
			switch field {
			case "tier":
				other.ServiceTier = "priority"
			case "summary":
				other.ReasoningSummary = "auto"
			case "verbosity":
				other.TextVerbosity = "low"
			case "thinking":
				other.ThinkingMode = "adaptive"
			case "version":
				other.Version = 3
			case "options":
				other.ProtocolOptions = "unknown"
			case "connection":
				other.ConnectionScope = "other"
			}
			require.False(t, billingApplicabilityScopeShapeKnown(other), field)
		}
	}
}

func TestProcurementCacheHTTPZeroSendAndRecovery(t *testing.T) {
	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini} {
		t.Run(platform, func(t *testing.T) {
			var sends int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sends++; w.WriteHeader(http.StatusOK) }))
			defer server.Close()
			account := billingCandidateAccount(t, 901, billingApplicabilityEntry("responses_http", "priority", true))
			account.Extra, account.Credentials["base_url"] = map[string]any{}, server.URL
			account.Platform = platform
			svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: &turnAdmissionRepo{account: account}}
			group := profitControlTestGroup(7, 0, 0)
			group.Platform = platform
			group.ProcurementPolicy = procurementCachePolicy()
			gate := &openAIProfitControlGate{groupID: group.ID, platform: group.Platform, threshold: 1, procurementPolicy: group.ProcurementPolicy, procurementGroup: func(context.Context) (*Group, error) { return group, nil }, cacheEvidence: &sync.Map{}}
			state := "unknown"
			gate.cacheReader = procurementCacheTestReader(func(_ context.Context, a *Account, s AvailabilityRequestScope) (*ProcurementCacheScopeEvidence, error) {
				require.True(t, billingApplicabilityScopeShapeKnown(s), "%+v", s)
				_, e := procurementCacheFixture()
				e.AccountID, e.Scope, e.State = a.ID, s, state
				// One retained account may supply multiple models. The good
				// model's cache observation must never authorize another model.
				if s.Model == "gpt-other" {
					e.Scope.Model = "gpt-fixture"
				}
				return e, nil
			})
			ctx := context.WithValue(t.Context(), openAIProfitControlGateCtxKey{}, gate)
			for _, next := range []string{"unknown", "current", "other_model", "unknown", "current"} {
				state = next
				if next == "other_model" {
					state = "current"
				}
				engines := []string{"native"}
				if platform == PlatformOpenAI {
					engines = append(engines, "openai")
				}
				for _, engine := range engines {
					before := sends
					path, body := "/v1/responses", `{"model":"gpt-fixture","input":"fixture","stream":true,"service_tier":"priority"}`
					if platform == PlatformAnthropic {
						path, body = strings.TrimPrefix(buildAnthropicMessagesURL(server.URL), server.URL), `{"model":"gpt-fixture","messages":[{"role":"user","content":"fixture"}],"stream":true,"max_tokens":8}`
					}
					if platform == PlatformGemini {
						path, body = "/v1beta/models/gpt-fixture:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"fixture"}]}]}`
					}
					if next == "other_model" {
						path = strings.ReplaceAll(path, "gpt-fixture", "gpt-other")
						body = strings.ReplaceAll(body, "gpt-fixture", "gpt-other")
					}
					req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+path, strings.NewReader(body))
					require.NoError(t, err)
					switch platform {
					case PlatformAnthropic:
						req.Header.Set("X-Api-Key", account.GetCredential("api_key"))
					case PlatformGemini:
						req.Header.Set("X-Goog-Api-Key", account.GetCredential("api_key"))
					default:
						req.Header.Set("Authorization", "Bearer "+account.GetCredential("api_key"))
					}
					require.NotNil(t, configuredAPIKeyRouteForRequest(account, req, ""), "physical identity for %s", platform)
					var guarded *http.Request
					if engine == "native" {
						guarded, err = guardGatewayUpstreamRequest(req, account, &gatewayFinalAdmissionRepo{latest: account}, svc.cfg)
					} else {
						guarded, err = svc.guardOpenAIProfitRequest(req, account)
					}
					if next == "unknown" || next == "other_model" {
						var denied *OpenAITurnAdmissionError
						require.ErrorAs(t, err, &denied)
						require.Equal(t, "procurement_cache_unavailable", denied.Reason)
						require.Equal(t, before, sends)
						continue
					}
					require.NoError(t, err)
					response, sendErr := server.Client().Do(guarded)
					require.NoError(t, sendErr)
					require.NoError(t, response.Body.Close())
				}
			}
			expected := 2
			if platform == PlatformOpenAI {
				expected = 4
			}
			require.Equal(t, expected, sends)
		})
	}
}

func TestProcurementSessionBindingScope(t *testing.T) {
	for _, scenario := range []string{"cache-text", "disabled", "legacy", "invalid", "unknown-config", "wrong-group", "other-platform", "no-scope", "unknown-policy", "unary", "chat-text", "chat-tools", "chat-file", "ws", "ws-tools", "ws-file", "ws-provider-pointer", "function", "opaque-history", "provider-pointer", "file", "unknown-version"} {
		t.Run(scenario, func(t *testing.T) {
			groupID := int64(7)
			cache := &schedulerTestGatewayCache{}
			svc := &OpenAIGatewayService{cache: cache}
			group := profitControlTestGroup(groupID, 0, 0)
			group.ProcurementPolicy = procurementCachePolicy()
			ctx := billingCandidateContext(t, svc, group, `{"model":"gpt-fixture","input":"fixture","stream":true}`)
			gate := assertions.Type[*openAIProfitControlGate](t, ctx.Value(openAIProfitControlGateCtxKey{}))
			candidate := assertions.Type[upstreamBillingCandidate](t, ctx.Value(upstreamBillingCandidateKey{}))
			switch scenario {
			case "disabled":
				gate.procurementPolicy.Cache = &domain.ProcurementCacheRequirement{Mode: "not_required"}
			case "legacy":
				gate.procurementPolicy.Version, gate.procurementPolicy.Cache = 9, nil
			case "invalid":
				gate.procurementPolicy.Revision = 0
			case "unknown-config":
				gate.configUnavailable = true
			case "wrong-group":
				groupID++
			case "other-platform":
				gate.platform = PlatformGemini
			case "no-scope":
				candidate.scope = nil
			case "unknown-policy":
				candidate.policyKnown = false
			case "unary":
				candidate.scope.Stream = false
			case "chat-text", "chat-tools", "chat-file":
				body := `{"model":"gpt-fixture","stream":true,"messages":[{"role":"user","content":"fixture"}]}`
				if scenario == "chat-tools" {
					body = `{"model":"gpt-fixture","stream":true,"messages":[{"role":"user","content":"fixture"}],"tools":[{"type":"function","function":{"name":"fixture","parameters":{"type":"object"}}}]}`
				}
				if scenario == "chat-file" {
					body = `{"model":"gpt-fixture","stream":true,"messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"file_fixture"}}]}]}`
				}
				ctx = svc.WithUpstreamBillingCandidateRequest(ctx, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil), []byte(body))
				candidate = assertions.Type[upstreamBillingCandidate](t, ctx.Value(upstreamBillingCandidateKey{}))
			case "ws", "ws-tools", "ws-file", "ws-provider-pointer":
				body := `{"type":"response.create","model":"gpt-fixture","input":"fixture","stream":true}`
				switch scenario {
				case "ws-tools":
					body = `{"type":"response.create","model":"gpt-fixture","input":"fixture","stream":true,"tools":[{"type":"function","name":"fixture","parameters":{"type":"object","properties":{}}}]}`
				case "ws-file":
					body = `{"type":"response.create","model":"gpt-fixture","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_file","file_id":"file_fixture"}]}]}`
				case "ws-provider-pointer":
					body = `{"type":"response.create","model":"gpt-fixture","stream":true,"previous_response_id":"resp_fixture","input":"continue"}`
				}
				request := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
				request.Header.Set("Upgrade", "websocket")
				svc.cfg = &config.Config{}
				svc.cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
				ctx = svc.WithUpstreamBillingWSCandidateRequest(ctx, request, []byte(body), "gpt-fixture", nil)
				candidate = assertions.Type[upstreamBillingCandidate](t, ctx.Value(upstreamBillingCandidateKey{}))
			case "function":
				candidate.scope.Capability = "client_function"
			case "unknown-version":
				candidate.scope.Version = 999
			case "opaque-history", "provider-pointer", "file":
				input := `{"model":"gpt-fixture","stream":true,"input":[{"type":"reasoning","encrypted_content":"fixture"}]}`
				if scenario == "provider-pointer" {
					input = `{"model":"gpt-fixture","stream":true,"previous_response_id":"resp_fixture","input":"continue"}`
				}
				if scenario == "file" {
					input = `{"model":"gpt-fixture","stream":true,"input":[{"role":"user","content":[{"type":"input_file","file_id":"file_fixture"}]}]}`
				}
				ctx = svc.WithUpstreamBillingCandidateRequest(ctx, httptest.NewRequest(http.MethodPost, "/v1/responses", nil), []byte(input))
				candidate = assertions.Type[upstreamBillingCandidate](t, ctx.Value(upstreamBillingCandidateKey{}))
			}
			ctx = context.WithValue(ctx, upstreamBillingCandidateKey{}, candidate)
			require.Equal(t, scenario == "cache-text" || scenario == "chat-text" || scenario == "ws", procurementPreservesSession(ctx, &groupID))
			ctx = svc.WithOpenAISessionBinding(ctx, &groupID, "cache-product")
			require.Equal(t, scenario == "cache-text" || scenario == "chat-text" || scenario == "ws", openAISessionBindingDeferred(ctx, &groupID, "cache-product"))
			require.False(t, procurementPreservesSession(ctx, nil))
			require.Empty(t, cache.sessionBindings)
		})
	}
}

func TestProcurementFixedSourceSessionBinding(t *testing.T) {
	const session = "fixed-source"
	const key = "openai:" + session
	for _, scenario := range []string{"new", "existing", "newer-success", "canceled", "other-group", "cache-takeover", "encrypted-history"} {
		t.Run(scenario, func(t *testing.T) {
			groupID := int64(7)
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{}}
			svc := &OpenAIGatewayService{cache: cache}
			group := profitControlTestGroup(groupID, 0, 0)
			group.ProcurementPolicy = procurementCachePolicy()
			group.ProcurementPolicy.SourceGroupIDs = []int64{9}
			if scenario != "cache-takeover" && scenario != "encrypted-history" {
				group.ProcurementPolicy.Cache = &domain.ProcurementCacheRequirement{Mode: "not_required"}
			}
			if scenario == "existing" || scenario == "cache-takeover" || scenario == "encrypted-history" {
				cache.sessionBindings[key] = 1
			}
			ctx := billingCandidateContext(t, svc, group, `{"model":"gpt-fixture","stream":true,"input":"fixture"}`)
			if scenario == "other-group" {
				other := groupID + 1
				ctx = svc.WithOpenAISessionBinding(ctx, &other, session)
				require.False(t, openAISessionBindingDeferred(ctx, &other, session))
				return
			}
			if scenario == "encrypted-history" {
				ctx = WithOpenAIEncryptedReasoningAffinity(ctx, []byte(`{"input":[{"type":"reasoning","encrypted_content":"fixture"}]}`))
			}
			original := cache.sessionBindings[key]
			ctx = svc.WithOpenAISessionBinding(ctx, &groupID, session)
			require.True(t, openAISessionBindingDeferred(ctx, &groupID, session))
			require.NoError(t, svc.BindStickySessionAfterProfitAdmission(ctx, &groupID, session, 2))
			require.Equal(t, original, cache.sessionBindings[key])
			want := int64(2)
			switch scenario {
			case "existing", "encrypted-history":
				want = original // Source approval alone does not permit takeover.
			case "newer-success":
				cache.sessionBindings[key], want = 3, 3
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = 0
			}
			require.NoError(t, svc.BindOpenAISessionAfterSuccess(ctx, &groupID, session, 2))
			require.Equal(t, want, cache.sessionBindings[key])
		})
	}
}

func TestProcurementSessionBindingSuccessAndRaces(t *testing.T) {
	for _, scenario := range []string{"new", "takeover", "failed", "canceled", "newer-success", "no-longer-cache", "wrong-group", "unknown-owner"} {
		t.Run(scenario, func(t *testing.T) {
			groupID := int64(7)
			const session = "cache-takeover"
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:" + session: 1}}
			if scenario == "new" {
				delete(cache.sessionBindings, "openai:"+session)
			}
			svc := &OpenAIGatewayService{cache: cache}
			group := profitControlTestGroup(groupID, 0, 0)
			group.ProcurementPolicy = procurementCachePolicy()
			ctx := billingCandidateContext(t, svc, group, `{"model":"gpt-fixture","stream":true,"input":"fixture"}`)
			ctx = svc.WithOpenAISessionBinding(ctx, &groupID, session)
			original := cache.sessionBindings["openai:"+session]
			require.True(t, openAISessionBindingDeferred(ctx, &groupID, session))
			require.NoError(t, svc.bindOpenAIStickySessionDuringSelection(ctx, &groupID, session, 2))
			require.NoError(t, svc.BindStickySessionAfterProfitAdmission(ctx, &groupID, session, 2))
			require.NoError(t, svc.deleteStickySessionAccountID(ctx, &groupID, session))
			require.Equal(t, original, cache.sessionBindings["openai:"+session], "selection and admission remain provisional")
			if scenario == "failed" {
				return
			}
			want := int64(2)
			switch scenario {
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = 1
			case "newer-success":
				cache.sessionBindings["openai:"+session] = 3
				want = 3
			case "no-longer-cache":
				gate := assertions.Type[*openAIProfitControlGate](t, ctx.Value(openAIProfitControlGateCtxKey{}))
				gate.procurementPolicy.Cache = &domain.ProcurementCacheRequirement{Mode: "not_required"}
				want = 1
			case "wrong-group":
				groupID++
				want = 1
			case "unknown-owner":
				openAIStickyBindingSnapshotFromContext(ctx, &groupID, session).known = false
				want = 1
			}
			retry := withOpenAIStickyBindingSnapshot(ctx, &groupID, session, 3, true)
			if scenario != "wrong-group" {
				require.Same(t, openAIStickyBindingSnapshotFromContext(ctx, &groupID, session), openAIStickyBindingSnapshotFromContext(retry, &groupID, session))
			}
			require.NoError(t, svc.BindOpenAISessionAfterSuccess(ctx, &groupID, session, 2))
			require.Equal(t, want, cache.sessionBindings["openai:"+session])
		})
	}
}

// A WS connection keeps one deferred context across turns. Each completed
// takeover must advance the observed owner, or later turns silently lose CAS.
func TestProcurementSessionBindingAdvancesAcrossTurns(t *testing.T) {
	groupID := int64(7)
	const session = "cache-ws-turns"
	cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:" + session: 1}}
	svc := &OpenAIGatewayService{cache: cache}
	group := profitControlTestGroup(groupID, 0, 0)
	group.ProcurementPolicy = procurementCachePolicy()
	ctx := billingCandidateContext(t, svc, group, `{"model":"gpt-fixture","stream":true,"input":"fixture"}`)
	ctx = svc.WithOpenAISessionBinding(ctx, &groupID, session)
	require.True(t, openAISessionBindingDeferred(ctx, &groupID, session))

	require.NoError(t, svc.BindOpenAISessionAfterSuccess(ctx, &groupID, session, 2))
	require.Equal(t, int64(2), cache.sessionBindings["openai:"+session], "turn 1 takeover")
	require.NoError(t, svc.BindOpenAISessionAfterSuccess(ctx, &groupID, session, 3))
	require.Equal(t, int64(3), cache.sessionBindings["openai:"+session], "turn 2 takeover on the same connection")

	// A newer owner written elsewhere still wins over a stale connection.
	cache.sessionBindings["openai:"+session] = 9
	require.NoError(t, svc.BindOpenAISessionAfterSuccess(ctx, &groupID, session, 4))
	require.Equal(t, int64(9), cache.sessionBindings["openai:"+session])
}
