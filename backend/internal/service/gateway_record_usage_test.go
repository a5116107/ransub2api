//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/stretchr/testify/require"
)

func newGatewayRecordUsageServiceForTest(usageRepo UsageLogRepository, userRepo UserRepository, subRepo UserSubscriptionRepository) *GatewayService {
	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1.1
	return NewGatewayService(
		nil,
		nil,
		usageRepo,
		nil,
		userRepo,
		subRepo,
		nil,
		nil,
		cfg,
		nil,
		nil,
		NewBillingService(cfg, nil),
		nil,
		&BillingCacheService{},
		nil,
		nil,
		&DeferredService{},
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil, // userPlatformQuotaRepo
	)
}

func TestGatewayRecordUsageProcurementAccountMappedHTTP(t *testing.T) {
	for _, provider := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini} {
		for _, chain := range []string{"account", "channel", "key", "key-account", "key-channel-account", "key-channel-public"} {
			if provider == PlatformGemini && strings.HasPrefix(chain, "key") {
				continue // The native Gemini ingress does not apply API key aliases.
			}
			for _, source := range []string{BillingModelSourceUpstream, BillingModelSourceRequested, BillingModelSourceChannelMapped} {
				for _, composite := range []bool{false, true} {
					t.Run(provider+"/"+chain+"/"+source+"/composite="+strconv.FormatBool(composite), func(t *testing.T) {
						var channels *ChannelService
						var in ProcurementComponentPriceInput
						ctx := WithResolvedTargetPlatform(t.Context(), provider)
						if strings.HasPrefix(chain, "key") {
							protocol := "responses_http"
							if provider == PlatformAnthropic {
								protocol = "messages_http"
							}
							channels, in, ctx = procurementKeyMappedTextFixture(t, protocol, chain, source)
							ctx = WithResolvedTargetPlatform(ctx, provider)
						} else {
							channels, in = procurementAccountMappedTextFixture(t, provider, chain, source)
						}
						if composite {
							in.Product.Platform = PlatformComposite
							in.settlementTiers = procurementTextSettlementTiers(in.Product, in.Account, in.Request.Scope)
						}
						var quote *ProcurementComponentPricePreview
						keyModel := APIKeyMappedModelFromContext(ctx)
						if keyModel != "" {
							quote = procurementTextCostEvaluator(channels, in.Product, .5, in.EvaluatedAt, .1, .1)(ctx, in.Account, &in.Request.Scope)
							require.NotNil(t, quote)
						} else {
							quote = channels.ProcurementComponentPrice(ctx, in)
						}
						require.Contains(t, []string{"pass", "fail"}, quote.State)
						forward := in.Request.PublicModel
						if keyModel != "" {
							forward = keyModel
						}
						mapping := channels.ResolveChannelMapping(ctx, in.Product.ID, forward)
						fields := mapping.ToUsageFields(in.Request.PublicModel, in.Request.Scope.Model)
						fields.APIKeyMappedModel = keyModel
						if mapping.Mapped {
							forward = mapping.MappedModel
						}
						usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
						userRepo := &openAIRecordUsageUserRepoStub{}
						subRepo := &openAIRecordUsageSubRepoStub{}
						billing := NewBillingService(nil, channels.pricingService)
						resolver := NewModelPricingResolver(channels, billing)
						key := &APIKey{ID: 10, GroupID: &in.Product.ID, Group: in.Product}
						if keyModel != "" {
							// Configuration may change after forwarding. Both price and
							// settlement must retain the actually applied one-hop rewrite.
							key.ModelMapping = map[string]string{in.Request.PublicModel: "edited-after-forwarding", keyModel: "do-not-follow-another-hop"}
						}
						user := &User{ID: 20}
						var err error
						observedTier := "flex"
						if provider == PlatformGemini {
							observedTier = ""
						}
						if provider == PlatformOpenAI {
							native := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, subRepo, nil)
							native.billingService, native.resolver = billing, resolver
							err = native.RecordUsage(ctx, &OpenAIRecordUsageInput{APIKey: key, User: user, Account: in.Account, PricingAt: in.EvaluatedAt, ChannelUsageFields: fields,
								Result: &OpenAIForwardResult{RequestID: t.Name(), Model: forward, BillingModel: in.Request.Scope.Model, UpstreamModel: in.Request.Scope.Model,
									Usage: OpenAIUsage{InputTokens: 1000000}, Duration: time.Second, UpstreamResponseServiceTier: observedTier}})
						} else {
							native := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, subRepo)
							native.billingService, native.resolver = billing, resolver
							err = native.RecordUsage(ctx, &RecordUsageInput{APIKey: key, User: user, Account: in.Account, PricingAt: in.EvaluatedAt, ChannelUsageFields: fields,
								Result: &ForwardResult{RequestID: t.Name(), Model: forward, UpstreamModel: in.Request.Scope.Model,
									Usage: ClaudeUsage{InputTokens: 1000000}, Duration: time.Second, UpstreamResponseServiceTier: observedTier}})
						}
						require.NoError(t, err)
						require.NotNil(t, usageRepo.lastLog)
						sale, err := strconv.ParseFloat(*quote.Components[0].Sale, 64)
						require.NoError(t, err)
						require.InDelta(t, sale, usageRepo.lastLog.ActualCost, 1e-12, "the protected sales price must match the original stored bill")
						require.InDelta(t, sale, userRepo.lastAmount, 1e-12, "the quote must match the original balance deduction")
					})
				}
			}
		}
	}
}

func newGatewayRecordUsageServiceWithBillingRepoForTest(usageRepo UsageLogRepository, billingRepo UsageBillingRepository, userRepo UserRepository, subRepo UserSubscriptionRepository) *GatewayService {
	svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, subRepo)
	svc.usageBillingRepo = billingRepo
	return svc
}

func TestRecordUsageMessagesCostGateMatchesNativeBuckets(t *testing.T) {
	for _, scenario := range []string{"standard", "flex", "force-cache", "force-cache-flex", "cache-5m", "cache-1h", "ttl-override", "fast", "fast-standard", "fast-flex", "fast-cheap", "fast-force-cache", "fast-cache-1h"} {
		for _, component := range []string{"input", "output", "cache_read", "cache_write"} {
			t.Run(scenario+"/"+component, func(t *testing.T) {
				channels, in := procurementMessagesTextFixture(t)
				fast := strings.HasPrefix(scenario, "fast")
				if fast {
					channels, in = procurementMessagesTextFixture(t, "fast")
				}
				if scenario == "fast-cheap" {
					multiplier := .01
					in.Product.ModelPricing = []ChannelModelPricing{{Models: []string{in.Request.PublicModel}, Platform: PlatformAnthropic, FastMultiplier: &multiplier}}
				}
				ctx := context.WithValue(t.Context(), ctxkey.Group, in.Product)
				ctx = WithGatewayMessagesSelection(ctx, in.Request.PublicModel)
				forced := strings.Contains(scenario, "force-cache")
				if forced {
					ctx = WithForceCacheBilling(ctx)
				}
				if scenario == "ttl-override" {
					in.Account.Extra["cache_ttl_override_enabled"], in.Account.Extra["cache_ttl_override_target"] = true, "5m"
				}
				quote := procurementTextCostEvaluator(channels, in.Product, .5, time.Now(), .1, .1)(ctx, in.Account, &in.Request.Scope)
				require.NotNil(t, quote)
				var floor *string
				for _, row := range quote.Components {
					if row.Code == component {
						floor = row.Sale
					}
				}
				require.NotNil(t, floor)
				usage := ClaudeUsage{}
				switch component {
				case "input":
					usage.InputTokens = 1000
				case "output":
					usage.OutputTokens = 1000
				case "cache_read":
					usage.CacheReadInputTokens = 1000
				case "cache_write":
					usage.CacheCreationInputTokens = 1000
					if scenario == "cache-1h" || scenario == "fast-cache-1h" || scenario == "ttl-override" {
						usage.CacheCreation1hTokens = 1000
					} else if scenario == "cache-5m" {
						usage.CacheCreation5mTokens = 1000
					}
				}
				logs, money := &openAIRecordUsageLogRepoStub{}, &openAIRecordUsageBillingRepoStub{}
				svc := newGatewayRecordUsageServiceWithBillingRepoForTest(logs, money, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
				svc.billingService = NewBillingService(nil, channels.pricingService)
				svc.channelService, svc.resolver = channels, NewModelPricingResolver(channels, svc.billingService)
				result := &ForwardResult{RequestID: "native-cost-bucket", Model: in.Request.PublicModel, UpstreamModel: in.Request.PublicModel, Usage: usage}
				if fast {
					tier := "fast"
					result.ServiceTier = &tier
				}
				if scenario == "fast-standard" {
					result.UpstreamResponseServiceTier = "standard"
				}
				if scenario == "flex" || scenario == "force-cache-flex" || scenario == "fast-flex" {
					result.UpstreamResponseServiceTier = "flex"
				}
				require.NoError(t, svc.RecordUsage(ctx, &RecordUsageInput{Result: result, APIKey: &APIKey{ID: 51, GroupID: &in.Product.ID, Group: in.Product}, User: &User{ID: 61}, Account: in.Account, ForceCacheBilling: forced}))
				require.NotNil(t, logs.lastLog)
				lower, err := strconv.ParseFloat(*floor, 64)
				require.NoError(t, err)
				require.GreaterOrEqual(t, logs.lastLog.ActualCost*1000+1e-12, lower, "the cost gate must never assume a larger unit sale than RecordUsage")
				if forced && component == "input" {
					require.Zero(t, logs.lastLog.InputTokens)
					require.Equal(t, 1000, logs.lastLog.CacheReadTokens)
					require.Zero(t, lower)
				}
			})
		}
	}
}

func TestRecordUsageGeminiCostGateMatchesNativeBuckets(t *testing.T) {
	for _, scenario := range []string{"plain", "level", "budget", "force-cache", "cheap-thinking", "zero-thinking", "context-floor", "ttl-override"} {
		for _, component := range []string{"input", "output", "cache_read", "cache_write"} {
			t.Run(scenario+"/"+component, func(t *testing.T) {
				thinking := ""
				if scenario == "level" || strings.HasSuffix(scenario, "thinking") {
					thinking = `{"thinkingLevel":"high"}`
				}
				if scenario == "budget" {
					thinking = `{"thinkingBudget":2048}`
				}
				channels, in, _ := procurementGeminiTextFixture(t, thinking, true)
				if strings.HasSuffix(scenario, "thinking") {
					factor := .01
					if scenario == "zero-thinking" {
						factor = 0
					}
					in.Product.ModelPricing = []ChannelModelPricing{{Models: []string{in.Request.PublicModel}, Platform: PlatformGemini, ReasoningEffortMultipliers: map[string]float64{"high": factor}}}
				}
				if scenario == "context-floor" {
					price := 1e-9
					in.Product.LongContextPricingEnabled = true
					channel := Channel{ID: 2, Status: StatusActive, GroupIDs: []int64{in.Product.ID}, ModelPricing: []ChannelModelPricing{{Models: []string{in.Request.PublicModel}, Platform: PlatformGemini, Intervals: []PricingInterval{{MinTokens: 10, InputPrice: &price}}}}}
					channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{in.Product.ID: PlatformGemini}))
				}
				if scenario == "ttl-override" {
					in.Account.Extra["cache_ttl_override_enabled"], in.Account.Extra["cache_ttl_override_target"] = true, "5m"
				}
				ctx := WithGatewayGeminiSelection(context.WithValue(t.Context(), ctxkey.Group, in.Product), in.Request.PublicModel)
				forced := scenario == "force-cache"
				if forced {
					ctx = WithForceCacheBilling(ctx)
				}
				quote := procurementTextCostEvaluator(channels, in.Product, .5, time.Now(), .1, .1)(ctx, in.Account, &in.Request.Scope)
				require.NotNil(t, quote)
				var floor *string
				for _, row := range quote.Components {
					if row.Code == component {
						floor = row.Sale
					}
				}
				require.NotNil(t, floor)
				usage := ClaudeUsage{}
				switch component {
				case "input":
					usage.InputTokens = 1000
				case "output":
					usage.OutputTokens = 1000
				case "cache_read":
					usage.CacheReadInputTokens = 1000
				case "cache_write":
					usage.CacheCreationInputTokens = 1000
				}
				logs, money := &openAIRecordUsageLogRepoStub{}, &openAIRecordUsageBillingRepoStub{}
				billing := newGatewayRecordUsageServiceWithBillingRepoForTest(logs, money, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
				billing.billingService = NewBillingService(nil, channels.pricingService)
				billing.channelService, billing.resolver = channels, NewModelPricingResolver(channels, billing.billingService)
				result := &ForwardResult{RequestID: "gemini-cost-bucket", Model: in.Request.PublicModel, UpstreamModel: in.Request.PublicModel, Usage: usage}
				if in.Request.Scope.ThinkingMode == "level" {
					result.ReasoningEffort = &in.Request.Scope.ReasoningEffort
				}
				require.NoError(t, billing.RecordUsage(ctx, &RecordUsageInput{Result: result, APIKey: &APIKey{ID: 51, GroupID: &in.Product.ID, Group: in.Product}, User: &User{ID: 61}, Account: in.Account, ForceCacheBilling: forced}))
				require.NotNil(t, logs.lastLog)
				lower, err := strconv.ParseFloat(*floor, 64)
				require.NoError(t, err)
				require.GreaterOrEqual(t, logs.lastLog.ActualCost*1000+1e-12, lower, "the cost gate must not assume more revenue than the original Gemini bill")
				if forced && component == "input" {
					require.Zero(t, logs.lastLog.InputTokens)
					require.Equal(t, 1000, logs.lastLog.CacheReadTokens)
				}
			})
		}
	}
}

func TestRecordUsageKeepsProviderScopedParentPricing(t *testing.T) {
	for _, engine := range []string{"openai", "native"} {
		for _, source := range []string{"group", "channel"} {
			for _, scope := range []string{"account", "resolved", "forced", "both", "quota-only", "canceled"} {
				t.Run(engine+"/"+source+"/"+scope, func(t *testing.T) {
					channels, _ := procurementTerminalTextFixture(t)
					input, output, foreignInput, foreignOutput := 1e-6, 2e-6, 9e-6, 18e-6
					cards := []ChannelModelPricing{
						{Platform: PlatformAnthropic, Models: []string{"gpt-fixture"}, InputPrice: &foreignInput, OutputPrice: &foreignOutput},
						{Platform: PlatformOpenAI, Models: []string{"gpt-fixture"}, InputPrice: &input, OutputPrice: &output},
					}
					group := &Group{ID: 55, Platform: PlatformComposite, RateMultiplier: .5, ModelPricing: cards}
					var configured []Channel
					if source == "channel" {
						group.ModelPricing = nil
						configured = []Channel{{ID: 9, Status: StatusActive, GroupIDs: []int64{group.ID}, ModelPricing: cards}}
					}
					channels.cache.Store(populateChannelCache(configured, map[int64]string{group.ID: PlatformComposite}))
					ctx := t.Context()
					switch scope {
					case "resolved":
						ctx = WithResolvedTargetPlatform(ctx, PlatformAnthropic)
					case "both":
						ctx = WithResolvedTargetPlatform(ctx, PlatformOpenAI)
					}
					if scope == "forced" || scope == "both" {
						ctx = context.WithValue(ctx, ctxkey.ForcePlatform, PlatformAnthropic)
					}
					if scope == "canceled" {
						var cancel context.CancelFunc
						ctx, cancel = context.WithCancel(ctx)
						cancel()
					}
					quota := PlatformOpenAI
					if scope == "quota-only" {
						quota = PlatformAnthropic // Quota attribution must not select the price card.
					}
					key, user := &APIKey{ID: 51, GroupID: &group.ID, Group: group}, &User{ID: 61}
					account := &Account{ID: 71, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
					usage, money := &openAIRecordUsageLogRepoStub{}, &openAIRecordUsageBillingRepoStub{}
					billing := NewBillingService(nil, channels.pricingService)
					resolver := NewModelPricingResolver(channels, billing)
					if engine == "openai" {
						svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usage, money, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
						svc.billingService, svc.channelService, svc.resolver = billing, channels, resolver
						require.NoError(t, svc.RecordUsage(ctx, &OpenAIRecordUsageInput{Result: &OpenAIForwardResult{RequestID: "provider-bill", Model: "gpt-fixture", Usage: OpenAIUsage{InputTokens: 1000, OutputTokens: 200}},
							APIKey: key, User: user, Account: account, QuotaPlatform: quota}))
					} else {
						svc := newGatewayRecordUsageServiceWithBillingRepoForTest(usage, money, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
						svc.billingService, svc.channelService, svc.resolver = billing, channels, resolver
						require.NoError(t, svc.RecordUsage(ctx, &RecordUsageInput{Result: &ForwardResult{RequestID: "provider-bill", Model: "gpt-fixture", Usage: ClaudeUsage{InputTokens: 1000, OutputTokens: 200}},
							APIKey: key, User: user, Account: account, QuotaPlatform: quota}))
					}
					want := .0007
					if scope == "resolved" || scope == "forced" || scope == "both" {
						want = .0063
					}
					require.NotNil(t, usage.lastLog)
					require.InDelta(t, want, usage.lastLog.ActualCost, 1e-12)
					require.Equal(t, &group.ID, usage.lastLog.GroupID)
					require.Equal(t, .5, usage.lastLog.RateMultiplier)
					require.Equal(t, quota, money.lastCmd.PlatformQuotaPlatform)
					require.Equal(t, PlatformOpenAI, account.Platform, "billing must not change the routed account")
				})
			}
		}
	}
}

type openAIRecordUsageBestEffortLogRepoStub struct {
	UsageLogRepository

	bestEffortErr   error
	createErr       error
	bestEffortCalls int
	createCalls     int
	lastLog         *UsageLog
	lastCtxErr      error
}

func (s *openAIRecordUsageBestEffortLogRepoStub) CreateBestEffort(ctx context.Context, log *UsageLog) error {
	s.bestEffortCalls++
	s.lastLog = log
	s.lastCtxErr = ctx.Err()
	return s.bestEffortErr
}

func (s *openAIRecordUsageBestEffortLogRepoStub) Create(ctx context.Context, log *UsageLog) (bool, error) {
	s.createCalls++
	s.lastLog = log
	s.lastCtxErr = ctx.Err()
	return false, s.createErr
}

func TestGatewayServiceRecordUsage_BillingUsesDetachedContext(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: false, err: context.DeadlineExceeded}
	userRepo := &openAIRecordUsageUserRepoStub{}
	subRepo := &openAIRecordUsageSubRepoStub{}
	quotaSvc := &openAIRecordUsageAPIKeyQuotaStub{}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, subRepo)

	reqCtx, cancel := context.WithCancel(context.Background())
	cancel()

	err := svc.RecordUsage(reqCtx, &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "gateway_detached_ctx",
			Usage: ClaudeUsage{
				InputTokens:  10,
				OutputTokens: 6,
			},
			Model:    "claude-sonnet-4",
			Duration: time.Second,
		},
		APIKey: &APIKey{
			ID:    501,
			Quota: 100,
		},
		User:          &User{ID: 601},
		Account:       &Account{ID: 701},
		APIKeyService: quotaSvc,
	})

	require.NoError(t, err)
	require.Equal(t, 1, usageRepo.calls)
	require.Equal(t, 1, userRepo.deductCalls)
	require.NoError(t, userRepo.lastCtxErr)
	require.Equal(t, 1, quotaSvc.quotaCalls)
	require.NoError(t, quotaSvc.lastQuotaCtxErr)
}

func TestGatewayServiceRecordUsage_BillingFingerprintIncludesRequestPayloadHash(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{}
	billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
	svc := newGatewayRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

	payloadHash := HashUsageRequestPayload([]byte(`{"messages":[{"role":"user","content":"hello"}]}`))
	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "gateway_payload_hash",
			Usage: ClaudeUsage{
				InputTokens:  10,
				OutputTokens: 6,
			},
			Model:    "claude-sonnet-4",
			Duration: time.Second,
		},
		APIKey:             &APIKey{ID: 501, Quota: 100},
		User:               &User{ID: 601},
		Account:            &Account{ID: 701},
		RequestPayloadHash: payloadHash,
	})
	require.NoError(t, err)
	require.NotNil(t, billingRepo.lastCmd)
	require.Equal(t, payloadHash, billingRepo.lastCmd.RequestPayloadHash)
}

func TestGatewayServiceRecordUsage_BillingFingerprintFallsBackToContextRequestID(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{}
	billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
	svc := newGatewayRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

	ctx := context.WithValue(context.Background(), ctxkey.RequestID, "req-local-123")
	err := svc.RecordUsage(ctx, &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "gateway_payload_fallback",
			Usage: ClaudeUsage{
				InputTokens:  10,
				OutputTokens: 6,
			},
			Model:    "claude-sonnet-4",
			Duration: time.Second,
		},
		APIKey:  &APIKey{ID: 501, Quota: 100},
		User:    &User{ID: 601},
		Account: &Account{ID: 701},
	})
	require.NoError(t, err)
	require.NotNil(t, billingRepo.lastCmd)
	require.Equal(t, "local:req-local-123", billingRepo.lastCmd.RequestPayloadHash)
}

func TestGatewayServiceRecordUsage_PreservesRequestedAndUpstreamModels(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
	mappedModel := "claude-sonnet-4-20250514"

	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID:     "gateway_models_split",
			Usage:         ClaudeUsage{InputTokens: 10, OutputTokens: 6},
			Model:         "claude-sonnet-4",
			UpstreamModel: mappedModel,
			Duration:      time.Second,
		},
		APIKey:  &APIKey{ID: 501, Quota: 100},
		User:    &User{ID: 601},
		Account: &Account{ID: 701},
	})

	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.Equal(t, "claude-sonnet-4", usageRepo.lastLog.Model)
	require.Equal(t, "claude-sonnet-4", usageRepo.lastLog.RequestedModel)
	require.NotNil(t, usageRepo.lastLog.UpstreamModel)
	require.Equal(t, mappedModel, *usageRepo.lastLog.UpstreamModel)
}

func TestGatewayServiceRecordUsage_GeminiFlashThinkingTierUsesCatalogPrice(t *testing.T) {
	for _, baseModel := range []string{"gemini-3.7-flash", "gemini-3.8-flash"} {
		t.Run(baseModel, func(t *testing.T) {
			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			userRepo := &openAIRecordUsageUserRepoStub{}
			svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{})
			svc.billingService = NewBillingService(svc.cfg, &PricingService{pricingData: map[string]*LiteLLMModelPricing{
				baseModel: {InputCostPerToken: 0.75e-6, OutputCostPerToken: 3.75e-6, CacheReadInputTokenCost: 0.075e-6},
			}})
			svc.resolver = NewModelPricingResolver(nil, svc.billingService)
			group := &Group{ID: 27, Platform: PlatformGemini, RateMultiplier: 0.15}
			model := baseModel + "-medium"

			err := svc.RecordUsage(context.Background(), &RecordUsageInput{
				Result: &ForwardResult{
					RequestID:     "gemini_thinking_tier",
					Model:         model,
					UpstreamModel: model,
					Usage:         ClaudeUsage{InputTokens: 8498, OutputTokens: 469, CacheReadInputTokens: 159248},
					Duration:      time.Second,
				},
				APIKey:  &APIKey{ID: 501, GroupID: &group.ID, Group: group},
				User:    &User{ID: 601},
				Account: &Account{ID: 701, Platform: PlatformGemini, Type: AccountTypeAPIKey},
			})

			require.NoError(t, err)
			require.NotNil(t, usageRepo.lastLog)
			require.Equal(t, model, usageRepo.lastLog.Model)
			require.InDelta(t, 0.02007585, usageRepo.lastLog.TotalCost, 1e-12)
			require.InDelta(t, 0.00301138, usageRepo.lastLog.ActualCost, 1e-12)
			require.InDelta(t, 0.00301138, userRepo.lastAmount, 1e-12)
		})
	}
}

func TestGatewayServiceRecordUsage_PreservesChannelMappedUpstreamModel(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID:     "gateway_channel_mapping_models",
			Usage:         ClaudeUsage{InputTokens: 10, OutputTokens: 6},
			Model:         "gpt-5.6-terra",
			UpstreamModel: "gpt-5.6-terra",
			Duration:      time.Second,
		},
		APIKey:  &APIKey{ID: 501, Quota: 100},
		User:    &User{ID: 601},
		Account: &Account{ID: 701},
		ChannelUsageFields: ChannelUsageFields{
			OriginalModel:      "gpt-5.6-sol",
			ChannelMappedModel: "gpt-5.6-terra",
		},
	})

	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.Equal(t, "gpt-5.6-sol", usageRepo.lastLog.RequestedModel)
	require.Equal(t, "gpt-5.6-terra", usageRepo.lastLog.Model)
	require.NotNil(t, usageRepo.lastLog.UpstreamModel)
	require.Equal(t, "gpt-5.6-terra", *usageRepo.lastLog.UpstreamModel)
}

func TestGatewayServiceRecordUsage_PreservesLoopedChannelAndAccountUpstreamModel(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID:     "gateway_looped_mapping_models",
			Usage:         ClaudeUsage{InputTokens: 10, OutputTokens: 6},
			Model:         "gpt-5.6-terra",
			UpstreamModel: "gpt-5.6-sol",
			Duration:      time.Second,
		},
		APIKey:  &APIKey{ID: 501, Quota: 100},
		User:    &User{ID: 601},
		Account: &Account{ID: 701},
		ChannelUsageFields: ChannelUsageFields{
			OriginalModel:      "gpt-5.6-sol",
			ChannelMappedModel: "gpt-5.6-terra",
		},
	})

	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.Equal(t, "gpt-5.6-sol", usageRepo.lastLog.RequestedModel)
	require.Equal(t, "gpt-5.6-terra", usageRepo.lastLog.Model)
	require.NotNil(t, usageRepo.lastLog.UpstreamModel)
	require.Equal(t, "gpt-5.6-sol", *usageRepo.lastLog.UpstreamModel)
}

func TestGatewayServiceRecordUsage_EmptyImageSizeDefaultsBeforeBillingAndPersistence(t *testing.T) {
	imagePrice2K := 0.19
	groupID := int64(901)
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID:      "gateway_image_default_size",
			Model:          "gemini-image",
			ImageCount:     1,
			ImageInputSize: "auto",
			Duration:       time.Second,
		},
		APIKey: &APIKey{
			ID:      801,
			GroupID: i64p(groupID),
			Group: &Group{
				ID:             groupID,
				RateMultiplier: 1.0,
				ImagePrice2K:   &imagePrice2K,
			},
		},
		User:    &User{ID: 601},
		Account: &Account{ID: 701},
	})

	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.Equal(t, 1, usageRepo.lastLog.ImageCount)
	require.NotNil(t, usageRepo.lastLog.ImageSize)
	require.Equal(t, ImageBillingSize2K, *usageRepo.lastLog.ImageSize)
	require.NotNil(t, usageRepo.lastLog.ImageInputSize)
	require.Equal(t, "auto", *usageRepo.lastLog.ImageInputSize)
	require.NotNil(t, usageRepo.lastLog.ImageSizeSource)
	require.Equal(t, ImageSizeSourceDefault, *usageRepo.lastLog.ImageSizeSource)
	require.InDelta(t, 0.19, usageRepo.lastLog.TotalCost, 1e-12)
	require.InDelta(t, 0.19, usageRepo.lastLog.ActualCost, 1e-12)
}

func TestGatewayServiceRecordUsage_PeakRateAffectsTokenModeImageOutputTokens(t *testing.T) {
	groupID := int64(902)
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	userRepo := &openAIRecordUsageUserRepoStub{}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{})
	svc.resolver = newOpenAITokenImageChannelPricingResolverForTest(t, groupID, "gemini-image")

	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID:  "gateway_peak_image_tokens",
			Model:      "gemini-image",
			ImageCount: 1,
			Usage: ClaudeUsage{
				InputTokens:       1000,
				OutputTokens:      600,
				ImageOutputTokens: 100,
			},
			Duration: time.Second,
		},
		APIKey: &APIKey{
			ID:      802,
			GroupID: i64p(groupID),
			Group: &Group{
				ID:                 groupID,
				RateMultiplier:     1.0,
				SubscriptionType:   SubscriptionTypeSubscription,
				PeakRateEnabled:    true,
				PeakStart:          "00:00",
				PeakEnd:            "23:59",
				PeakRateMultiplier: 3.0,
			},
		},
		User:    &User{ID: 602},
		Account: &Account{ID: 702},
		// The peak window excludes 23:59, so do not depend on the wall clock.
		PricingAt: time.Date(2026, time.January, 15, 12, 0, 0, 0, time.UTC),
	})

	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.NotNil(t, usageRepo.lastLog.BillingMode)
	require.Equal(t, string(BillingModeToken), *usageRepo.lastLog.BillingMode)
	require.Equal(t, 3.0, usageRepo.lastLog.RateMultiplier)

	textInput := 1000 * 3e-6
	textOutput := 500 * 15e-6
	imageOutput := 100 * 15e-6
	expectedActual := (textInput + textOutput + imageOutput) * 3.0

	require.InDelta(t, textInput+textOutput+imageOutput, usageRepo.lastLog.TotalCost, 1e-12)
	require.InDelta(t, imageOutput, usageRepo.lastLog.ImageOutputCost, 1e-12)
	require.InDelta(t, QuantizeUsageBillingAmount(expectedActual), usageRepo.lastLog.ActualCost, 1e-12)
	require.InDelta(t, QuantizeUsageBillingAmount(expectedActual), userRepo.lastAmount, 1e-12)
}

func TestGatewayServiceRecordUsage_TimePricingUsesPricingAt(t *testing.T) {
	groupID := int64(904)
	requestStart := time.Date(2024, time.January, 2, 2, 0, 0, 0, time.UTC) // 上海 10:00
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	userRepo := &openAIRecordUsageUserRepoStub{}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{})
	svc.resolver = newOpenAITokenImageChannelPricingResolverWithTimeForTest(t, groupID, "gpt-5.1", &ChannelTimePricing{
		Timezone: "Asia/Shanghai",
		Periods:  []ChannelTimePricingPeriod{{StartTime: "09:00", EndTime: "12:00", Multiplier: 2}},
	})

	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "gateway_time_pricing_request_start",
			Model:     "gpt-5.1",
			Usage:     ClaudeUsage{InputTokens: 1000, OutputTokens: 500},
		},
		APIKey: &APIKey{ID: 804, GroupID: i64p(groupID), Group: &Group{
			ID: groupID, RateMultiplier: 0.8, SubscriptionType: SubscriptionTypeSubscription,
		}},
		User:      &User{ID: 604},
		Account:   &Account{ID: 704},
		PricingAt: requestStart,
	})

	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	baseCost := 1000*3e-6 + 500*15e-6
	require.InDelta(t, baseCost*2, usageRepo.lastLog.TotalCost, 1e-12)
	require.InDelta(t, QuantizeUsageBillingAmount(baseCost*2*0.8), usageRepo.lastLog.ActualCost, 1e-12)
	require.InDelta(t, 0.8, usageRepo.lastLog.RateMultiplier, 1e-12)
}
func TestGatewayServiceRecordUsage_UsesExplicitPricingAtForPeakRate(t *testing.T) {
	for _, platform := range []string{PlatformAnthropic, PlatformGemini, PlatformGrok, PlatformAntigravity} {
		t.Run(platform, func(t *testing.T) {
			groupID := int64(903)
			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			userRepo := &openAIRecordUsageUserRepoStub{}
			svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{})
			svc.resolver = newOpenAITokenImageChannelPricingResolverForTest(t, groupID, "gemini-image")

			pricingAt := time.Date(2026, time.January, 1, 0, 30, 0, 0, time.UTC)
			err := svc.RecordUsage(context.Background(), &RecordUsageInput{
				Result: &ForwardResult{
					RequestID:  "gateway_explicit_pricing_at_" + platform,
					Model:      "gemini-image",
					ImageCount: 1,
					Usage: ClaudeUsage{
						InputTokens:       1000,
						OutputTokens:      600,
						ImageOutputTokens: 100,
					},
				},
				APIKey: &APIKey{
					ID:      803,
					GroupID: i64p(groupID),
					Group: &Group{
						ID:                 groupID,
						Platform:           platform,
						RateMultiplier:     1.0,
						SubscriptionType:   SubscriptionTypeSubscription,
						PeakRateEnabled:    true,
						PeakStart:          "00:00",
						PeakEnd:            "01:00",
						PeakRateMultiplier: 3.0,
					},
				},
				User:      &User{ID: 603},
				Account:   &Account{ID: 703, Platform: platform},
				PricingAt: pricingAt,
			})

			require.NoError(t, err)
			require.NotNil(t, usageRepo.lastLog)
			require.Equal(t, 3.0, usageRepo.lastLog.RateMultiplier)
		})
	}
}

func TestGatewayServiceRecordUsage_DeepSeekAccountStatsUsesRequestPricingAtAndUpstreamModel(t *testing.T) {
	for _, model := range []struct {
		name        string
		offPeakCost float64
	}{
		{"deepseek-v4-flash", 1000*1.5e-7 + 500*6e-7 + 1000*3e-9},
		{"deepseek-v4-pro", 1000*6.6e-7 + 500*1.98e-6 + 1000*2.2e-8},
	} {
		for _, slot := range []struct {
			name       string
			pricingAt  time.Time
			multiplier float64
		}{
			{"peak", time.Date(2026, time.August, 24, 2, 0, 0, 0, time.UTC), 2},
			{"off_peak", time.Date(2026, time.August, 24, 12, 0, 0, 0, time.UTC), 1},
		} {
			t.Run(model.name+"/"+slot.name, func(t *testing.T) {
				usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
				userRepo := &openAIRecordUsageUserRepoStub{}
				svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{})
				groupID := int64(905)
				svc.channelService = newTestChannelServiceForStats(t, &Channel{ID: 1, Status: StatusActive}, groupID, PlatformDeepseek)
				svc.resolver = NewModelPricingResolver(svc.channelService, svc.billingService)
				alias := "customer-chat"
				inputPrice, outputPrice, cachePrice := 1e-6, 2e-6, 1e-7
				group := &Group{ID: groupID, Platform: PlatformDeepseek, RateMultiplier: 0.8,
					ModelPricing: []ChannelModelPricing{{
						Models: []string{alias}, BillingMode: BillingModeToken,
						InputPrice: &inputPrice, OutputPrice: &outputPrice, CacheReadPrice: &cachePrice,
					}},
				}
				err := svc.RecordUsage(context.Background(), &RecordUsageInput{
					Result: &ForwardResult{
						RequestID: "gateway_deepseek_account_stats_" + model.name + "_" + slot.name,
						Model:     alias, UpstreamModel: model.name,
						Usage: ClaudeUsage{InputTokens: 1000, OutputTokens: 500, CacheReadInputTokens: 1000},
					},
					APIKey: &APIKey{ID: 805, GroupID: &groupID, Group: group},
					User:   &User{ID: 605}, Account: &Account{ID: 705, Platform: PlatformDeepseek},
					PricingAt:          slot.pricingAt,
					ChannelUsageFields: ChannelUsageFields{OriginalModel: alias, BillingModelSource: BillingModelSourceRequested},
				})
				require.NoError(t, err)
				require.NotNil(t, usageRepo.lastLog)
				log := usageRepo.lastLog
				require.Equal(t, alias, log.RequestedModel)
				require.NotNil(t, log.UpstreamModel)
				require.Equal(t, model.name, *log.UpstreamModel)
				require.WithinDuration(t, time.Now(), log.CreatedAt, time.Minute)
				require.False(t, log.CreatedAt.Equal(slot.pricingAt), "request pricing time must differ from record creation")
				customerTotal := 1000*inputPrice + 500*outputPrice + 1000*cachePrice
				require.InDelta(t, customerTotal, log.TotalCost, 1e-12)
				require.InDelta(t, QuantizeUsageBillingAmount(customerTotal*0.8), log.ActualCost, 1e-12)
				require.Equal(t, 1, userRepo.deductCalls)
				require.InDelta(t, QuantizeUsageBillingAmount(customerTotal*0.8), userRepo.lastAmount, 1e-12)
				require.NotNil(t, log.AccountStatsCost)
				require.InDelta(t, model.offPeakCost*slot.multiplier, *log.AccountStatsCost, 1e-12,
					"account cost must use the upstream model and historical PricingAt")
			})
		}
	}
}

func TestGatewayServiceRecordUsage_UsageLogWriteErrorDoesNotSkipBilling(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: false, err: MarkUsageLogCreateNotPersisted(context.Canceled)}
	userRepo := &openAIRecordUsageUserRepoStub{}
	subRepo := &openAIRecordUsageSubRepoStub{}
	quotaSvc := &openAIRecordUsageAPIKeyQuotaStub{}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, subRepo)

	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "gateway_not_persisted",
			Usage: ClaudeUsage{
				InputTokens:  10,
				OutputTokens: 6,
			},
			Model:    "claude-sonnet-4",
			Duration: time.Second,
		},
		APIKey: &APIKey{
			ID:    503,
			Quota: 100,
		},
		User:          &User{ID: 603},
		Account:       &Account{ID: 703},
		APIKeyService: quotaSvc,
	})

	require.NoError(t, err)
	require.Equal(t, 1, usageRepo.calls)
	require.Equal(t, 1, userRepo.deductCalls)
	require.Equal(t, 1, quotaSvc.quotaCalls)
}

func TestGatewayServiceRecordUsage_UsesFallbackRequestIDForUsageLog(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{}
	userRepo := &openAIRecordUsageUserRepoStub{}
	subRepo := &openAIRecordUsageSubRepoStub{}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, subRepo)

	ctx := context.WithValue(context.Background(), ctxkey.RequestID, "gateway-local-fallback")
	err := svc.RecordUsage(ctx, &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "",
			Usage: ClaudeUsage{
				InputTokens:  10,
				OutputTokens: 6,
			},
			Model:    "claude-sonnet-4",
			Duration: time.Second,
		},
		APIKey:  &APIKey{ID: 504},
		User:    &User{ID: 604},
		Account: &Account{ID: 704},
	})

	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.Equal(t, "local:gateway-local-fallback", usageRepo.lastLog.RequestID)
}

func TestGatewayServiceRecordUsage_PrefersClientRequestIDOverUpstreamRequestID(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{}
	billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
	svc := newGatewayRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

	ctx := context.WithValue(context.Background(), ctxkey.ClientRequestID, "client-stable-123")
	ctx = context.WithValue(ctx, ctxkey.RequestID, "req-local-ignored")
	err := svc.RecordUsage(ctx, &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "upstream-volatile-456",
			Usage: ClaudeUsage{
				InputTokens:  10,
				OutputTokens: 6,
			},
			Model:    "claude-sonnet-4",
			Duration: time.Second,
		},
		APIKey:  &APIKey{ID: 506},
		User:    &User{ID: 606},
		Account: &Account{ID: 706},
	})

	require.NoError(t, err)
	require.NotNil(t, billingRepo.lastCmd)
	require.Equal(t, "client:client-stable-123", billingRepo.lastCmd.RequestID)
	require.NotNil(t, usageRepo.lastLog)
	require.Equal(t, "client:client-stable-123", usageRepo.lastLog.RequestID)
}

func TestGatewayServiceRecordUsage_GeneratesRequestIDWhenAllSourcesMissing(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{}
	billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
	svc := newGatewayRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "",
			Usage: ClaudeUsage{
				InputTokens:  10,
				OutputTokens: 6,
			},
			Model:    "claude-sonnet-4",
			Duration: time.Second,
		},
		APIKey:  &APIKey{ID: 507},
		User:    &User{ID: 607},
		Account: &Account{ID: 707},
	})

	require.NoError(t, err)
	require.NotNil(t, billingRepo.lastCmd)
	require.True(t, strings.HasPrefix(billingRepo.lastCmd.RequestID, "generated:"))
	require.NotNil(t, usageRepo.lastLog)
	require.Equal(t, billingRepo.lastCmd.RequestID, usageRepo.lastLog.RequestID)
}

func TestGatewayServiceRecordUsage_DroppedUsageLogFallsBackToSyncCreate(t *testing.T) {
	// 计费成功后 best-effort 写入被丢弃（队列超时）时必须同步兜底，
	// 否则出现“已扣费但无 usage_log”的对账缺口（issue #3656）。
	usageRepo := &openAIRecordUsageBestEffortLogRepoStub{
		bestEffortErr: MarkUsageLogCreateDropped(errors.New("usage log best-effort queue full")),
	}
	billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
	svc := newGatewayRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "gateway_drop_usage_log",
			Usage: ClaudeUsage{
				InputTokens:  10,
				OutputTokens: 6,
			},
			Model:    "claude-sonnet-4",
			Duration: time.Second,
		},
		APIKey:  &APIKey{ID: 508},
		User:    &User{ID: 608},
		Account: &Account{ID: 708},
	})

	require.NoError(t, err)
	require.Equal(t, 1, usageRepo.bestEffortCalls)
	require.Equal(t, 1, usageRepo.createCalls)
	// 兜底调用使用的 ctx 必须仍然存活，不能带着已死的 ctx 走过场。
	require.NoError(t, usageRepo.lastCtxErr)
}

func TestGatewayServiceRecordUsage_BillingErrorDoesNotWriteFalseZeroCostLog(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{}
	billingErr := errors.New("billing tx failed")
	billingRepo := &openAIRecordUsageBillingRepoStub{err: billingErr}
	userRepo := &openAIRecordUsageUserRepoStub{}
	subRepo := &openAIRecordUsageSubRepoStub{}
	svc := newGatewayRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, userRepo, subRepo)

	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "gateway_billing_fail",
			Usage: ClaudeUsage{
				InputTokens:  10,
				OutputTokens: 6,
			},
			Model:    "claude-sonnet-4",
			Duration: time.Second,
		},
		APIKey:  &APIKey{ID: 505},
		User:    &User{ID: 605},
		Account: &Account{ID: 705},
	})

	require.ErrorIs(t, err, billingErr)
	require.Equal(t, 1, billingRepo.calls)
	require.Zero(t, usageRepo.calls)
	require.Nil(t, usageRepo.lastLog, "unknown settlement is not a successful zero-cost usage row")
}

func TestGatewayServiceRecordUsage_ReasoningEffortPersisted(t *testing.T) {
	usageRepo := &openAIRecordUsageBestEffortLogRepoStub{}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

	effort := "max"
	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "effort_test",
			Usage: ClaudeUsage{
				InputTokens:  10,
				OutputTokens: 5,
			},
			Model:           "claude-opus-4-6",
			Duration:        time.Second,
			ReasoningEffort: &effort,
		},
		APIKey:  &APIKey{ID: 1},
		User:    &User{ID: 1},
		Account: &Account{ID: 1},
	})

	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.NotNil(t, usageRepo.lastLog.ReasoningEffort)
	require.Equal(t, "max", *usageRepo.lastLog.ReasoningEffort)
}

func TestGatewayServiceRecordUsage_ReasoningEffortNil(t *testing.T) {
	usageRepo := &openAIRecordUsageBestEffortLogRepoStub{}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID: "no_effort_test",
			Usage: ClaudeUsage{
				InputTokens:  10,
				OutputTokens: 5,
			},
			Model:    "claude-sonnet-4",
			Duration: time.Second,
		},
		APIKey:  &APIKey{ID: 1},
		User:    &User{ID: 1},
		Account: &Account{ID: 1},
	})

	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.Nil(t, usageRepo.lastLog.ReasoningEffort)
}

// newGatewayRecordUsageServiceWithResolverForTest mirrors production wiring for
// token billing: a pricing resolver plus a grouped API key select the unified
// billing path, which is the only one that honours the service tier.
func newGatewayRecordUsageServiceWithResolverForTest(usageRepo UsageLogRepository) (*GatewayService, *APIKey) {
	svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
	svc.resolver = NewModelPricingResolver(nil, svc.billingService)
	groupID := int64(7)
	return svc, &APIKey{ID: 1, GroupID: &groupID, Group: &Group{ID: groupID, RateMultiplier: 1.0}}
}

func TestGatewayServiceRecordUsage_FastSpeedDowngradedByUpstreamResponse(t *testing.T) {
	usageRepo := &openAIRecordUsageBestEffortLogRepoStub{}
	svc, apiKey := newGatewayRecordUsageServiceWithResolverForTest(usageRepo)

	tier := "fast"
	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID:                   "fast_downgraded_test",
			Usage:                       ClaudeUsage{InputTokens: 100, OutputTokens: 50},
			Model:                       "claude-opus-5",
			Duration:                    time.Second,
			ServiceTier:                 &tier,
			UpstreamResponseServiceTier: "standard",
		},
		APIKey:  apiKey,
		User:    &User{ID: 1},
		Account: &Account{ID: 1, Platform: PlatformAnthropic},
	})

	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.NotNil(t, usageRepo.lastLog.ServiceTier)
	require.Equal(t, "standard", *usageRepo.lastLog.ServiceTier)

	tokens := UsageTokens{InputTokens: 100, OutputTokens: 50}
	standardCost, err := svc.billingService.CalculateCost("claude-opus-5", tokens, 1.0)
	require.NoError(t, err)
	fastCost, err := svc.billingService.CalculateCostWithServiceTier("claude-opus-5", tokens, 1.0, "fast")
	require.NoError(t, err)
	require.Greater(t, fastCost.TotalCost, standardCost.TotalCost, "fast mode must carry a premium for the test to be meaningful")
	require.InDelta(t, standardCost.TotalCost, usageRepo.lastLog.TotalCost, 1e-10)
}

func TestGatewayServiceRecordUsage_FastSpeedHonouredKeepsPremium(t *testing.T) {
	usageRepo := &openAIRecordUsageBestEffortLogRepoStub{}
	svc, apiKey := newGatewayRecordUsageServiceWithResolverForTest(usageRepo)

	tier := "fast"
	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{
			RequestID:                   "fast_honoured_test",
			Usage:                       ClaudeUsage{InputTokens: 100, OutputTokens: 50},
			Model:                       "claude-opus-5",
			Duration:                    time.Second,
			ServiceTier:                 &tier,
			UpstreamResponseServiceTier: "fast",
		},
		APIKey:  apiKey,
		User:    &User{ID: 1},
		Account: &Account{ID: 1, Platform: PlatformAnthropic},
	})

	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.Equal(t, "fast", *usageRepo.lastLog.ServiceTier)

	fastCost, err := svc.billingService.CalculateCostWithServiceTier("claude-opus-5", UsageTokens{InputTokens: 100, OutputTokens: 50}, 1.0, "fast")
	require.NoError(t, err)
	require.InDelta(t, fastCost.TotalCost, usageRepo.lastLog.TotalCost, 1e-10)
}

func TestRecordUsageKeepsProfitAdmissionSaleAcrossRateInvalidation(t *testing.T) {
	for _, gatewayMode := range []bool{false, true} {
		for _, rate := range []float64{0, .4, .8} {
			t.Run(fmt.Sprintf("gateway=%t/rate=%g", gatewayMode, rate), func(t *testing.T) {
				group := profitControlTestGroup(993, .1, .1)
				group.RateMultiplier, group.PeakRateEnabled, group.PeakRateMultiplier = .8, true, 3
				group.SubscriptionType = SubscriptionTypeSubscription
				group.PeakStart, group.PeakEnd = "08:00", "09:00"
				pricingAt := time.Date(2026, time.January, 15, 8, 30, 0, 0, timezone.Location())
				repo := &userGroupRateResolverRepoStub{rate: &rate}
				resolver := newUserGroupRateResolver(repo, nil, time.Minute, nil, "service.test")
				user := &User{ID: 55}
				key := &APIKey{ID: 1001, GroupID: &group.ID, Group: group}
				account := profitControlTestAccountWithRate(&Account{ID: 994, Platform: PlatformOpenAI}, 0)
				usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
				userRepo := &openAIRecordUsageUserRepoStub{}
				base := context.WithValue(profitControlTestCtx(group), ctxkey.UserID, user.ID)
				var ctx context.Context
				var record func(context.Context) error
				if gatewayMode {
					svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{})
					svc.userGroupRateResolver = resolver
					base = context.WithValue(base, gatewayTokenRequestPricingAtCtxKey{}, pricingAt)
					ctx = svc.withGatewayProfitControlGate(base, &group.ID)
					record = func(worker context.Context) error {
						return svc.RecordUsage(worker, &RecordUsageInput{Result: &ForwardResult{RequestID: "gateway-frozen-sale", Model: "gpt-5.1", Usage: ClaudeUsage{InputTokens: 100, OutputTokens: 20}, Duration: time.Second}, APIKey: key, User: user, Account: account, PricingAt: pricingAt})
					}
				} else {
					svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{}, repo)
					svc.userGroupRateResolver = resolver
					base = context.WithValue(base, openAIPricingAtCtxKey{}, pricingAt)
					ctx = svc.withOpenAIProfitControlGate(base, &group.ID)
					record = func(worker context.Context) error {
						return svc.RecordUsage(worker, &OpenAIRecordUsageInput{Result: &OpenAIForwardResult{RequestID: "openai-frozen-sale", Model: "gpt-5.1", Usage: OpenAIUsage{InputTokens: 100, OutputTokens: 20}, Duration: time.Second}, APIKey: key, User: user, Account: account, PricingAt: pricingAt})
					}
				}
				gate, _ := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
				require.NotNil(t, gate)
				require.InDelta(t, rate*3*.8, gate.threshold, 1e-12)
				changed := .7
				repo.rate = &changed
				resolver.cache.Flush()
				worker := WithUsageUserGroupRate(context.Background(), ctx)
				require.NoError(t, record(worker))
				require.Equal(t, rate*3, usageRepo.lastLog.RateMultiplier)
				require.Equal(t, 1, repo.calls, "deferred billing must not re-read an invalidated rate")
				billing := NewBillingService(nil, nil)
				expected, err := billing.CalculateCost("gpt-5.1", UsageTokens{InputTokens: 100, OutputTokens: 20}, rate*3)
				require.NoError(t, err)
				require.InDelta(t, QuantizeUsageBillingAmount(expected.ActualCost), usageRepo.lastLog.ActualCost, 1e-12)
				if rate > 0 {
					require.Equal(t, 1, userRepo.deductCalls)
				}
			})
		}
	}
}
