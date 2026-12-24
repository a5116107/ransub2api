package service

import (
	"context"
	"slices"
	"strings"
	"time"
)

// Only the actual extension may decrease after admission. Never retain a price
// card, a mutable Group or the original request body in the quote.
type cacheExtensionQuote struct {
	requestID, payloadHash, model, upstreamModel, quotaPlatform string
	cacheID, tokens                                             int64
	baseline, limit                                             time.Time
	userID, keyID, groupID, accountID, subscriptionID           int64
	subscriptionBill                                            bool
	leaseID                                                     string
	sale                                                        *AgentBillingSnapshot
	channel                                                     ChannelUsageFields
	billingModel                                                string
	pricingAt                                                   time.Time
	unitPrice, multiplier, maxTokenHours                        float64
}

func (q *cacheExtensionQuote) matchesRecord(r *GeminiCachedContent) bool {
	return r != nil && q.cacheID == r.ID && q.userID == r.UserID && q.keyID == r.APIKeyID && q.accountID == r.AccountID &&
		q.groupID == r.GroupID && q.model == r.Model && q.upstreamModel == r.billingUpstreamModel() &&
		q.channel == r.ChannelUsage && q.tokens == r.TotalTokenCount && q.baseline.Equal(r.ExpireTime)
}

func (q *cacheExtensionQuote) matches(in *RecordUsageInput, key *APIKey) bool {
	r := in.Result
	if sub := in.Subscription; sub != nil && (sub.ID <= 0 || sub.UserID != q.userID || sub.GroupID != q.groupID) {
		return false
	}
	return key != nil && key.TeamID == nil && key.Group != nil && in.User != nil && in.Account != nil && r != nil &&
		key.User != nil && key.User.ID == q.userID && q.quotaPlatform == in.QuotaPlatform &&
		q.userID == in.User.ID && q.userID == key.UserID && q.keyID == key.ID && q.accountID == in.Account.ID &&
		q.groupID == valueOrZero(key.GroupID) && q.groupID == key.Group.ID && q.leaseID == key.FundingLeaseID &&
		q.subscriptionID == valueOrZero(optionalSubscriptionID(in.Subscription)) &&
		q.subscriptionBill == (in.Subscription != nil && key.Group.IsSubscriptionType()) && q.sale.Equal(key.AgentPricing) &&
		q.requestID == r.RequestID && q.payloadHash == in.RequestPayloadHash && q.channel == in.ChannelUsageFields &&
		q.model == r.Model && q.upstreamModel == r.UpstreamModel && q.pricingAt.Equal(in.PricingAt) &&
		isCacheStorageOnlyResult(r) && r.Usage == (ClaudeUsage{}) && !r.ProbePenaltyEligible && r.ProbePenalty == nil &&
		r.CacheStorageTokenHours <= q.maxTokenHours
}

func (q *cacheExtensionQuote) cost(hours float64) *CostBreakdown {
	return addCacheStorageCost(nil, hours, q.unitPrice, q.multiplier)
}

// PinCacheExtensionPrice fixes one PATCH's identity and raw pricing before
// reservation. QuoteUsageCost and RecordUsage then price the actual duration.
func (s *GatewayService) PinCacheExtensionPrice(ctx context.Context, in *RecordUsageInput, record *GeminiCachedContent, limit time.Time) error {
	if in == nil || in.APIKey == nil || in.User == nil || in.Account == nil || in.Result == nil || in.cacheExtension != nil ||
		record == nil || record.ID <= 0 || !geminiCachedContentPublicIDPattern.MatchString(record.PublicID) ||
		record.UserID <= 0 || record.GroupID <= 0 || record.APIKeyID <= 0 || record.AccountID <= 0 ||
		strings.TrimSpace(record.Model) == "" || record.ExpireTime.IsZero() || !limit.After(record.ExpireTime) {
		return ErrUsageBillingRequestConflict
	}
	key := in.APIKey
	if key.TeamID != nil {
		return ErrTeamFundingUnavailable // ReserveFixedCharge does not support team wallets.
	}
	ctx, err := usageFundingContext(ctx, key, in.User, in.Subscription, s.cfg)
	if err != nil {
		return err
	}
	if key.Group == nil || in.Result.RequestID != "" || in.Result.CacheStorageTokenHours != 0 {
		return ErrUsageBillingRequestConflict
	}
	q := &cacheExtensionQuote{
		requestID: GeminiCachedContentPatchUsageRequestID(record.PublicID), payloadHash: in.RequestPayloadHash, quotaPlatform: in.QuotaPlatform,
		cacheID: record.ID, tokens: record.TotalTokenCount, baseline: record.ExpireTime, limit: limit,
		model: record.Model, upstreamModel: record.billingUpstreamModel(), channel: record.ChannelUsage,
		userID: record.UserID, keyID: record.APIKeyID, groupID: record.GroupID, accountID: record.AccountID,
		subscriptionID: valueOrZero(optionalSubscriptionID(in.Subscription)), subscriptionBill: in.Subscription != nil && key.Group.IsSubscriptionType(),
		leaseID: key.FundingLeaseID, pricingAt: in.PricingAt,
		maxTokenHours: GeminiCachedContentStorageTokenHours(record.TotalTokenCount, limit.Sub(record.ExpireTime)),
	}
	if key.AgentPricing != nil {
		terms := *key.AgentPricing
		terms.SubsiteID = cloneInt64Ptr(terms.SubsiteID)
		q.sale = &terms
	}
	// Do not publish a partially prepared request if admission fails.
	candidate, result := *in, *in.Result
	result.RequestID, result.CacheStorageTokenHours = q.requestID, q.maxTokenHours
	candidate.Result = &result
	if len(q.requestID) > 64 || !q.matches(&candidate, key) {
		return ErrUsageBillingRequestConflict
	}
	ctx = withModelBillingConfig(withUsagePricingPlatform(ctx, key, in.Account), s.settingService)
	q.billingModel = s.recordUsageBillingModel(ctx, key, &result, q.channel)
	q.unitPrice = s.cacheStoragePrice(&result, q.billingModel)
	if q.unitPrice <= 0 {
		return ErrModelPricingUnavailable
	}
	q.multiplier, _, q.pricingAt = s.recordUsageMultipliers(ctx, key, in.User, in.PricingAt, in.Account)
	cost := q.cost(q.maxTokenHours)
	if !validUsageFundingAmount(cost.TotalCost) || !validUsageFundingAmount(cost.ActualCost) {
		return ErrUsageBillingRequestConflict
	}
	in.PricingAt, in.Result, in.cacheExtension = q.pricingAt, &result, q
	return nil
}

// Gemini 显式上下文缓存存储的内置官方单价（USD / token / 小时，Standard 档）。
// 存储价与上下文长度无关（≤200K 与 >200K 同价）；Priority 档的更高存储价不在此列。
// 来源：https://ai.google.dev/gemini-api/docs/pricing
// 与 https://cloud.google.com/gemini-enterprise-agent-platform/generative-ai/pricing
const (
	geminiProCacheStoragePrice   = 4.5e-6 // $4.50 / 1M tokens / 小时
	geminiFlashCacheStoragePrice = 1e-6   // $1.00 / 1M tokens / 小时，Flash-Lite 同价

	// 3.6/3.7/3.8 Flash 的优惠价 $0.50 / 1M tokens / 小时，有效期至 2026-12-31，
	// 2027-01-01 起恢复为 geminiFlashCacheStoragePrice。AI Studio 价目页直接标注该优惠价；
	// Vertex 价目页存储价标 $1.00，优惠以「按该模型净消费返还 50% 抵扣金」发放，
	// 官方未明确存储费是否在返还范围内，两类账号统一按优惠价计。
	geminiFlashPromoCacheStoragePrice = 0.5e-6
)

// geminiCacheStorageModelPrices 是已发布型号的存储单价。模型名等于前缀，或以「前缀-」开头
// （-preview、-customtools、-001 等变体）即命中；更具体的前缀排在前面。
var geminiCacheStorageModelPrices = []struct {
	prefix string
	price  float64
}{
	{"gemini-3.8-flash-cyber", geminiFlashCacheStoragePrice},
	{"gemini-3.8-flash", geminiFlashPromoCacheStoragePrice},
	{"gemini-3.7-flash", geminiFlashPromoCacheStoragePrice},
	{"gemini-3.6-flash", geminiFlashPromoCacheStoragePrice},
	{"gemini-3.5-flash-lite", geminiFlashCacheStoragePrice},
	{"gemini-3.5-flash", geminiFlashCacheStoragePrice},
	{"gemini-3.1-flash-lite", geminiFlashCacheStoragePrice},
	{"gemini-3.1-pro", geminiProCacheStoragePrice},
	{"gemini-3-flash", geminiFlashCacheStoragePrice},
	{"gemini-3-pro", geminiProCacheStoragePrice},
	{"gemini-2.5-flash-lite", geminiFlashCacheStoragePrice},
	{"gemini-2.5-flash", geminiFlashCacheStoragePrice},
	{"gemini-2.5-pro", geminiProCacheStoragePrice},
	{"gemini-2.0-flash-lite", geminiFlashCacheStoragePrice},
	{"gemini-2.0-flash", geminiFlashCacheStoragePrice},
}

// builtinGeminiCacheStoragePrice 返回内置的显式缓存存储单价：先按已发布型号匹配，未命中时按系列兜底，
// Pro 系列取 geminiProCacheStoragePrice，Flash 与 Flash-Lite 系列取 geminiFlashCacheStoragePrice（标准价，
// 不套用优惠价）。其他 Gemini 模型与非 Gemini 模型返回 0。
func builtinGeminiCacheStoragePrice(model string) float64 {
	name := lastSegment(strings.ToLower(strings.TrimSpace(model)))
	if !strings.HasPrefix(name, "gemini-") {
		return 0
	}
	parts := strings.Split(name, "-")
	lite := slices.Contains(parts, "lite")
	for _, entry := range geminiCacheStorageModelPrices {
		// Flash-Lite 变体只匹配 Flash-Lite 条目：gemini-3.8-flash-lite 不能落到 3.8 Flash 的优惠价。
		if lite != strings.HasSuffix(entry.prefix, "-lite") {
			continue
		}
		if name == entry.prefix || strings.HasPrefix(name, entry.prefix+"-") {
			return entry.price
		}
	}
	switch {
	case slices.Contains(parts, "pro"):
		return geminiProCacheStoragePrice
	case slices.Contains(parts, "flash"):
		return geminiFlashCacheStoragePrice
	}
	return 0
}
