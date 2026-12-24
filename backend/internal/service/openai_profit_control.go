package service

// 分组利润控制（配套 migration 192/193 的 groups.profit_* 字段）。
//
// 定位：利润控制是"候选准入过滤"，只决定账号能否进入调度候选池；既有的排序、
// 评分、粘性、熔断、负载均衡在合格账号之间照常工作，本文件不改变它们的行为。
//
// 准入条件：
//
//	U(尝试时刻) <= D(pricingAt) × (1 − profit_min_margin − profit_safety_buffer)
//
//   - D（用户售价倍率）固定在请求开始的 pricingAt：同一请求的全部 failover 与
//     最终扣费共用同一 D（RecordUsage 的高峰因子同样取 pricingAt），一个请求
//     不会中途变价。D 与计费完全同源：按请求真实计费分组（ctxkey.Group，即
//     apiKey 自身分组；composite 请求为父分组）做 ResolveUserGroupRateMultiplier
//     （用户-分组覆盖 ?? 分组默认）× Group.PeakMultiplierAt(pricingAt)，绝不在
//     用户有覆盖时退回分组默认；开关与 margin/buffer 则始终取被调度
//     openai/grok 分组。
//   - U（上游成本倍率）由 profitControlAccountRateAt 与离线预演共用：手工维护
//     使用 accounts.rate_multiplier，0 合法；自动同步的 API Key 还要求最新有效的
//     token 单组快照，按尝试时刻重算上游高峰，并取保存倍率与当前探测倍率较大者。
//     缺失、失败、过期或非法同步证据不回退旧倍率；nil、负数、NaN、Inf 同样拒绝。
//   - 启用门时账号的有效用户附加倍率必须为 1；否则切换账号会改变下游单价。
//     拒绝候选而不改写原计费，关闭门的分组保持账号附加倍率原语义。
//
// 装门点（gate 随 ctx 传播，请求内复用，覆盖等待/重试/failover/抢槽后终检）：
//   - handler 各文本入口经 WithOpenAIRequestPricingContext 在请求开始统一装门并
//     固定 pricingAt。生图意图只用于能力路由与图片计费，不决定是否装门：混合
//     /v1/responses 请求（含声明了生图工具的请求）的 token 计费部分仍受利润门
//     保护，请求体内的任何工具声明都不能作为关门开关。
//   - 门范围之外的路径显式携带 WithOpenAIProfitControlSuppressed 标记：独立
//     图片/视频端点与 Grok 媒体（媒体计费另有倍率来源）、count_tokens（不计费）、
//     live（按时长计费）。所有装门点（含防御性装门）都尊重该标记。
//   - selectAccountWithScheduler 顶部：唯一文本调度入口的防御性装门（ctx 已有
//     同分组门则复用，保证 failover 阈值稳定）；requiredImageCapability != ""
//     的专用图片调度不装门。
//   - 公开 SelectAccountWithLoadAwareness / SelectAccountByPreviousResponseID：
//     防御性装门，保证不经唯一入口的调用方无法绕过。
//   - 选号结果通过 AccountSelectionResult 携带真实生效的门（composite/fallback
//     路由可能解析出与入口分组不同的门），handler 经
//     ContextWithSelectionProfitGate 重放后再做抢槽后终检与准入后粘性绑定。
//   - 长连接（Responses WS）在每个 turn 开始经 WithOpenAITurnPricingContext
//     重新冻结 pricingAt 并重装门：turn 的准入与计费同源，跨峰谷边界不再共用
//     建连时刻的 D。
//
// 否决点（消费 gate，任何 fallback 都无法把已排除账号重新放回）：
//   - defaultOpenAIAccountScheduler.isAccountRequestCompatibleReason：候选池
//     过滤 + 调度器内抢槽后终检共用，named reason 进入 openAISelectionFilterStats。
//   - isOpenAICompatibleAccountEligibleForRequest：legacy 引擎与 DB recheck 共用。
//   - resolveAccountByPreviousResponseIDForCapability：previous_response 粘连
//     两阶段校验；与 quota auto-pause 同语义，跳过复用但不删除绑定。
//   - handler 槽位获取后终检（OpenAIProfitControlVeto）：快速抢槽与 WaitPlan
//     排队成功后复核，越线则释放槽位、加入本请求排除集重新选号，全池耗尽才
//     返回标准 no available accounts。
//
// 失败语义：已配置的分组读取失败、返回空对象或错组时，安装拒绝准入的门，
// 不把未知配置当作关闭开关，也不复用其他分组的阈值；免费账号同样拒绝。
// 已确认关闭或不适用的分组、显式抑制请求保留原行为；OpenAI 未挂接调度快照的
// 内部调用保留原兼容边界，不将该边界当作生产严格范围保证。
// 已装门请求在抢槽后读取账号失败或账号消失时拒绝本次准入，释放槽位后重新
// 选号，避免用选号时的旧倍率放行；缓存失败但数据库回源成功则正常复核。
//
// 可观测性：按分组和平台累计装门/threshold/invalid-rate/upstream-rate/sale-rate 否决/终检刷新
// 失败计数，≥5 分钟采样输出一条 Info（profit_control_activity），无逐请求日志。

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
)

const (
	// profitControlRateEpsilon 吸收 decimal(10,4) 落库与浮点乘法的边界误差：
	// U 与阈值的相对差在该量级内视为相等（即 U == 阈值 判定为合格）。
	profitControlRateEpsilon = 1e-9

	// 进入 openAISelectionFilterStats 的排除原因，全排除时出现在
	// "no available accounts" 的内部统计摘要里（与 quota_auto_pause 等同通道）。
	openAIProfitFilterReasonThreshold               = "profit_threshold"
	openAIProfitFilterReasonInvalidAccountRate      = "profit_invalid_account_rate"
	openAIProfitFilterReasonGroupConfigUnavailable  = "profit_group_config_unavailable"
	openAIProfitFilterReasonUpstreamRateUnavailable = "profit_upstream_rate_unavailable"
	openAIProfitFilterReasonAccountSaleRateMismatch = "profit_account_sale_rate_mismatch"
	openAIProfitFilterReasonProcurementRange        = "procurement_range"
	openAIProfitFilterReasonProcurementSource       = "procurement_source"
	openAIProfitFilterReasonProcurementBucket       = "procurement_bucket"
	openAIProfitFilterReasonProcurementCatalog      = "procurement_catalog_unavailable"
	openAIProfitFilterReasonProcurementUnavailable  = "procurement_policy_unavailable"

	// 槽位获取后的账号刷新失败由终检返回，沿用 refresh_failure_total 观测。
	openAIProfitFilterReasonAccountRefreshFailed = "profit_account_refresh_failed"

	// profitControlActivityLogInterval 是按分组采样输出累计计数的最小间隔。
	profitControlActivityLogInterval = 5 * time.Minute
)

type openAIProfitControlGateCtxKey struct{}

// Use the admitted request/turn, not account membership or a previous WS turn.
// A fixed source group requires proof of rejection before replaying a send.
func openAIFixedSourceGate(ctx context.Context) *openAIProfitControlGate {
	if ctx == nil {
		return nil
	}
	gate, _ := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
	if gate == nil || gate.configUnavailable || gate.platform != PlatformOpenAI ||
		gate.procurementPolicy == nil || len(gate.procurementPolicy.SourceGroupIDs) == 0 {
		return nil
	}
	return gate
}

// A confirmed disabled policy is also a request decision. Keep its scheduled
// group separate from the billing group without installing an active gate.
type openAIProfitControlDisabledGroupCtxKey struct{}

// openAIProfitControlSuppressCtxKey 标记本请求显式跳过利润门（独立图片/视频
// 端点、Grok 媒体、count_tokens、live 等利润门范围外流量）。所有装门点看到该
// 标记后一律不装门，防止 service 层防御性装门把边界外流量重新拉回利润过滤。
type openAIProfitControlSuppressCtxKey struct{}

// openAIPricingAtCtxKey 携带请求级定价时刻 pricingAt：门的 D 与 RecordUsage
// 的高峰因子共用，保证一个请求从准入到扣费不中途变价。
type openAIPricingAtCtxKey struct{}

// A pricing-only handoff also attests to the admitted turn's billing model.
// Wire/route proof remains independent and must be provided by the transport.
type openAIAdmittedTurnPricingCtxKey struct{}
type openAIWSTurnBillingSourceCtxKey struct{}

// OpenAIWSTurnBilling builds the same inputs for admission and RecordUsage.
// A captured Key target equal to the public model is not an applied rewrite.
// Keep explicit channel matches: openAIUsageBillingModels uses both facts.
func (mapping ChannelMappingResult) OpenAIWSTurnBilling(result *OpenAIForwardResult, public, requestedModel, upstreamModel string) (ChannelUsageFields, string) {
	fields := mapping.ToUsageFields(public, upstreamModel)
	if requestedModel != public {
		fields.APIKeyMappedModel = requestedModel
	}
	billingModel := ""
	if result != nil {
		billingModel = strings.TrimSpace(result.BillingModel)
	}
	if billingModel == "" {
		billingModel = strings.TrimSpace(upstreamModel)
	}
	if billingModel == "" {
		billingModel = strings.TrimSpace(requestedModel)
	}

	requestedModel = strings.TrimSpace(requestedModel)
	switch mapping.BillingModelSource {
	case BillingModelSourceRequested:
		if requestedModel != "" {
			billingModel = requestedModel
		}
	case BillingModelSourceChannelMapped:
		mappedModel := strings.TrimSpace(mapping.MappedModel)
		if mappedModel != "" && mappedModel != requestedModel {
			billingModel = mappedModel
		}
	}
	return fields, billingModel
}

// WithOpenAIWSTurnBillingModel records the current frame's public/Key model
// and whether its captured billing mapping is within the native text contract.
// A later channel-cache edit must not turn a response-priced admitted frame
// into a proven fixed-model bill. Only the primitive mapping result is retained.
func WithOpenAIWSTurnBillingModel(ctx context.Context, public, keyModel string, mapping ChannelMappingResult) context.Context {
	ctx = context.WithValue(ctx, ctxkey.RequestedPublicModel, strings.Clone(public))
	ctx = context.WithValue(ctx, apiKeyMappedModelContextKey{}, strings.Clone(keyModel))
	ctx = context.WithValue(ctx, gatewayChannelMappingKey{}, nil)
	known := mapping.BillingModelSource == "" || mapping.BillingModelSource == BillingModelSourceRequested ||
		mapping.BillingModelSource == BillingModelSourceChannelMapped || mapping.BillingModelSource == BillingModelSourceUpstream
	if mapping.Mapped && (mapping.ChannelID <= 0 || mapping.MappedModel == "") {
		known = false
	}
	if known && (mapping.Mapped || mapping.MappedModel != "" || mapping.ChannelID > 0) {
		ctx = WithGatewayChannelMapping(ctx, mapping)
	}
	return context.WithValue(ctx, openAIWSTurnBillingSourceCtxKey{}, known)
}

// clampProfitControlThreshold 归一化利润门阈值。Validate/Normalize 已保证
// margin+buffer < 1，这里只对存量脏数据兜底：阈值非有限或为负时按 0 处理
// （等价于只放行免费上游）。装门点与 profit-preview 共用，避免口径漂移。
func clampProfitControlThreshold(threshold float64) float64 {
	if math.IsNaN(threshold) || math.IsInf(threshold, 0) || threshold < 0 {
		return 0
	}
	return threshold
}

// profitControlOverThreshold 是"上游倍率越线"的唯一定义：相对 epsilon 吸收
// decimal(10,4) 落库与浮点乘法的边界误差，U == 阈值 判定为合格。
// 线上否决点与 profit-preview 共用，两者不得各自实现。
func profitControlOverThreshold(upstream, threshold float64) bool {
	return upstream-threshold > profitControlRateEpsilon*math.Max(1, math.Abs(threshold))
}

// currentBillingQuote checks scope and freshness without changing the saved rate.
func currentBillingQuote(account *Account, attemptAt time.Time) *UpstreamBillingProbeSnapshot {
	snapshot := decodeUpstreamBillingProbeSnapshot(account.Extra)
	if snapshot == nil || snapshot.Status != UpstreamBillingProbeStatusOK || !upstreamBillingRequestGroupConfirmed(account, snapshot.Data) ||
		snapshot.ReceivedAt == nil || snapshot.ReceivedAt.IsZero() || snapshot.ReceivedAt.After(attemptAt) ||
		snapshot.LastAttemptAt.IsZero() || snapshot.LastAttemptAt.After(attemptAt) ||
		snapshot.FreshUntil == nil || !attemptAt.Before(*snapshot.FreshUntil) {
		return nil
	}
	return snapshot
}

// profitControlAccountRateAt checks fixed-sale compatibility and resolves U without network I/O or writes. The
// original probe owns identity CAS and base-rate write-back; admission only
// consumes its snapshot. Older valid snapshots need no synced_rate_multiplier.
func profitControlAccountRateAt(account *Account, attemptAt time.Time) (float64, string) {
	if account == nil || account.RateMultiplier == nil ||
		math.IsNaN(*account.RateMultiplier) || math.IsInf(*account.RateMultiplier, 0) || *account.RateMultiplier < 0 {
		return 0, openAIProfitFilterReasonInvalidAccountRate
	}
	// A different account-side sale multiplier would change the customer's
	// unit price on failover. Keep billing semantics intact and exclude it
	// from fixed-price admission instead. Use billing's legacy nil/negative default.
	if account.UserGroupRateMultiplier() != 1 {
		return 0, openAIProfitFilterReasonAccountSaleRateMismatch
	}
	saved := *account.RateMultiplier
	if account.Type != AccountTypeAPIKey || !upstreamBillingRateSyncEnabled(account) {
		return saved, ""
	}
	snapshot := currentBillingQuote(account, attemptAt)
	if snapshot == nil {
		return 0, openAIProfitFilterReasonUpstreamRateUnavailable
	}
	// Reuse the automatic writer's range/precision checks, including declarations
	// it intentionally leaves visible without syncing (zero, excessive, multi-group).
	if _, valid := upstreamBillingProbeSyncRate(snapshot.Data); !valid {
		return 0, openAIProfitFilterReasonUpstreamRateUnavailable
	}
	current, valid := upstreamBillingRateAt(snapshot.Data, attemptAt)
	if !valid {
		return 0, openAIProfitFilterReasonUpstreamRateUnavailable
	}
	return math.Max(saved, current), ""
}

// openAIProfitControlGate stores the request's precomputed price threshold.
// Candidate checks also consume any applicable, fresh scope declaration.
type openAIProfitControlGate struct {
	// groupID 是门配置来源的被调度分组；请求内按分组复用（failover 阈值稳定），
	// composite 等跨分组调度切换分组时重新解析。
	groupID int64
	// platform 是利润配置所在分组的平台，用于按平台观测门是否真实生效。
	platform string
	// threshold = D(pricingAt) × (1 − margin − buffer)，账号倍率必须 <= 它。
	threshold float64
	// pricingAt 是本请求的统一定价时刻（D 侧）。
	pricingAt     time.Time
	userGroupRate requestUserGroupRate
	// configUnavailable 拒绝未知配置，不能用 threshold=0 代替（那会放行免费账号）。
	configUnavailable  bool
	procurementCatalog *domain.ProcurementCatalog
	procurementPolicy  *ProcurementPolicy
	procurementSources *domain.ProcurementSourceSnapshot
	procurementGroup   func(context.Context) (*Group, error)
	qualityReader      QualityScopeEvidenceReader
	qualityCache       *sync.Map
	cacheReader        ProcurementCacheScopeEvidenceReader
	cacheEvidence      *sync.Map
	availabilityReader AccountAvailabilityReader
	availabilityCache  *sync.Map
	textCost           func(context.Context, *Account, *AvailabilityRequestScope) *ProcurementComponentPricePreview
}

func profitControlUnavailableGroupGate(groupID int64, pricingAt time.Time) *openAIProfitControlGate {
	return &openAIProfitControlGate{
		groupID: groupID, platform: "unknown", pricingAt: pricingAt, configUnavailable: true,
	}
}

// WithOpenAIRequestPricingContext 在请求开始处装配请求级定价上下文：固定
// pricingAt（返回给调用方，供 RecordUsage 入参共用同一时刻），并按分组安装
// 利润门。ctx 携带 WithOpenAIProfitControlSuppressed 标记（门范围外流量）时
// 只固定 pricingAt、不装门。handler 各文本入口应在选号循环前调用一次。
func (s *OpenAIGatewayService) WithOpenAIRequestPricingContext(ctx context.Context, groupID *int64) (context.Context, time.Time) {
	pricingAt := timezone.Now()
	rate := requestUserGroupRate{}
	userID, _ := ctx.Value(ctxkey.UserID).(int64)
	if sale, ok := admittedGatewaySale(ctx, userID, valueOrZero(groupID)); ok {
		pricingAt = sale.pricingAt
		rate = requestUserGroupRate{userID, sale.terms.GroupID, sale.terms.CustomerRateMultiplier}
	} else if funding := teamUsageFundingFromContext(ctx); funding != nil && valueOrZero(groupID) == funding.scope.GroupID {
		rate = funding.rate
		if !funding.pricingAt.IsZero() {
			pricingAt = funding.pricingAt
		}
	}
	ctx = context.WithValue(ctx, requestUserGroupRateKey{}, rate)
	ctx = context.WithValue(ctx, openAIProfitControlGateCtxKey{}, (*openAIProfitControlGate)(nil))
	ctx = context.WithValue(ctx, openAIProfitControlDisabledGroupCtxKey{}, int64(0))
	ctx = context.WithValue(ctx, openAIPricingAtCtxKey{}, pricingAt)
	return s.withOpenAIProfitControlGate(ctx, groupID), pricingAt
}

// WithOpenAIProfitControlSuppressed 标记本请求在利润门范围之外（独立图片/视频
// 端点、Grok 媒体、count_tokens、live）。所有装门点（含 service 层防御性装门）
// 都尊重该标记；它只关闭利润准入过滤，不影响定价上下文与计费。
func WithOpenAIProfitControlSuppressed(ctx context.Context) context.Context {
	return context.WithValue(ctx, openAIProfitControlSuppressCtxKey{}, struct{}{})
}

// WithOpenAITurnPricingContext 在长连接（Responses WS）的每个 turn 开始重新
// 冻结 pricingAt 并按当前配置重装利润门，使 turn 的准入与计费同源：峰前建连
// 保活不再让后续 turn 继续按建连时刻的谷价定价。连接可能被调度到与入口分组
// 不同的分组（composite 成员分组），turn 级重装以连接上已解析的调度分组为准，
// 包括已确认关闭的成员分组；无既有决定时回退入口分组。抑制标记下只刷新 pricingAt。
func (s *OpenAIGatewayService) WithOpenAITurnPricingContext(ctx context.Context, groupID *int64) (context.Context, time.Time) {
	pricingAt := timezone.Now()
	ctx = context.WithValue(ctx, procurementPhysicalHTTPKey{}, false)
	ctx = context.WithValue(ctx, openAIPricingAtCtxKey{}, pricingAt)
	ctx = context.WithValue(ctx, requestUserGroupRateKey{}, requestUserGroupRate{})
	if _, suppressed := ctx.Value(openAIProfitControlSuppressCtxKey{}).(struct{}); suppressed {
		return ctx, pricingAt
	}
	if existing, ok := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate); ok && existing != nil {
		gid := existing.groupID
		groupID = &gid
	} else if gid, ok := ctx.Value(openAIProfitControlDisabledGroupCtxKey{}).(int64); ok {
		groupID = &gid
	}
	gate := s.resolveOpenAIProfitControlGate(ctx, groupID)
	if gate == nil {
		return withProfitControlDisabledGroup(ctx, groupID), pricingAt
	}
	openAIProfitControlObserverInstance.recordInstall(gate.groupID, gate.platform, gate.threshold)
	return withProfitControlSaleGate(ctx, gate), pricingAt
}

// openAIPricingAtFromContext 返回请求级定价时刻；未装配（内部调用、非文本
// 入口）时 ok=false，调用方回退 timezone.Now() 保持既有行为。
func openAIPricingAtFromContext(ctx context.Context) (time.Time, bool) {
	pricingAt, ok := ctx.Value(openAIPricingAtCtxKey{}).(time.Time)
	return pricingAt, ok && !pricingAt.IsZero()
}

// OpenAIPricingAtFromContext 是 handler 侧读取请求级定价时刻的公开入口（未装配
// 时为零值，RecordUsage 对零值回退记录时刻）。供跨函数传递 pricingAt 不便的
// 记录路径直接从请求 ctx 取值。
func OpenAIPricingAtFromContext(ctx context.Context) time.Time {
	pricingAt, _ := openAIPricingAtFromContext(ctx)
	return pricingAt
}

// WithOpenAIAdmittedTurnPricing transfers only an already admitted pricing
// decision. The live receiver owns cancellation, leases, authorization and
// protocol evidence; the source's request, credentials and body are not kept.
// Only primitive public/Key-mapped names and the channel mapping accompany the
// price. Empty values also end a preceding turn's gate, price or billing model.
func WithOpenAIAdmittedTurnPricing(ctx, source context.Context) context.Context {
	gate, _ := source.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
	disabled, _ := source.Value(openAIProfitControlDisabledGroupCtxKey{}).(int64)
	ctx = context.WithValue(ctx, openAIProfitControlGateCtxKey{}, gate)
	ctx = context.WithValue(ctx, openAIProfitControlDisabledGroupCtxKey{}, disabled)
	at := OpenAIPricingAtFromContext(source)
	public, known := RequestedPublicModelFromContext(source)
	ctx = context.WithValue(ctx, openAIPricingAtCtxKey{}, at)
	ctx = context.WithValue(ctx, ctxkey.RequestedPublicModel, strings.Clone(public))
	ctx = context.WithValue(ctx, apiKeyMappedModelContextKey{}, strings.Clone(APIKeyMappedModelFromContext(source)))
	ctx = context.WithValue(ctx, openAIAdmittedTurnPricingCtxKey{}, known && !at.IsZero())
	billingKnown, _ := source.Value(openAIWSTurnBillingSourceCtxKey{}).(bool)
	ctx = context.WithValue(ctx, openAIWSTurnBillingSourceCtxKey{}, billingKnown)
	ctx = context.WithValue(ctx, gatewayChannelMappingKey{}, nil)
	if mapping, ok := source.Value(gatewayChannelMappingKey{}).(ChannelMappingResult); ok {
		ctx = WithGatewayChannelMapping(ctx, mapping)
	}
	return WithUsageUserGroupRate(ctx, source)
}

// withOpenAIProfitControlGate 解析分组利润控制配置；启用时把预计算好的准入门
// 装进 ctx。抑制标记、已确认关闭或不适用的分组维持无门行为；配置读取失败
// 则安装拒绝准入门。ctx 已有同分组门或已确认关闭的决定时直接
// 复用：同一请求的全部 failover 重入共享同一阈值和开关决定。
func (s *OpenAIGatewayService) withOpenAIProfitControlGate(ctx context.Context, groupID *int64) context.Context {
	if _, suppressed := ctx.Value(openAIProfitControlSuppressCtxKey{}).(struct{}); suppressed {
		return ctx
	}
	if groupID != nil {
		if existing, ok := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate); ok && existing != nil && existing.groupID == *groupID {
			return ctx
		}
		if disabledGroup, ok := ctx.Value(openAIProfitControlDisabledGroupCtxKey{}).(int64); ok && disabledGroup == *groupID {
			return withProfitControlDisabledGroup(ctx, groupID)
		}
	}
	gate := s.resolveOpenAIProfitControlGate(ctx, groupID)
	if gate == nil {
		return withProfitControlDisabledGroup(ctx, groupID)
	}
	openAIProfitControlObserverInstance.recordInstall(gate.groupID, gate.platform, gate.threshold)
	return withProfitControlSaleGate(ctx, gate)
}

func withProfitControlDisabledGroup(ctx context.Context, groupID *int64) context.Context {
	if groupID == nil || *groupID <= 0 {
		return ctx
	}
	if disabledGroup, ok := ctx.Value(openAIProfitControlDisabledGroupCtxKey{}).(int64); !ok || disabledGroup != *groupID {
		ctx = context.WithValue(ctx, openAIProfitControlDisabledGroupCtxKey{}, *groupID)
	}
	if existing, ok := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate); ok && existing != nil {
		ctx = context.WithValue(ctx, openAIProfitControlGateCtxKey{}, (*openAIProfitControlGate)(nil))
	}
	return ctx
}

func (s *OpenAIGatewayService) resolveOpenAIProfitControlGate(ctx context.Context, groupID *int64) *openAIProfitControlGate {
	if s == nil || groupID == nil || *groupID <= 0 {
		return nil
	}
	pricingAt, ok := openAIPricingAtFromContext(ctx)
	if !ok {
		pricingAt = timezone.Now()
	}
	// Read policy at each request/turn boundary, independently of the auth
	// billing snapshot. Subsequent attempts reuse the request decision above.
	var group *Group
	var err error
	if s.schedulerSnapshot != nil {
		// Lite 读取：门只用平台/倍率/利润/高峰字段，不需要账号计数聚合。
		group, err = s.schedulerSnapshot.GetGroupByIDLite(ctx, *groupID)
	} else if ctxGroup, ok := ctx.Value(ctxkey.Group).(*Group); ok && IsGroupContextValid(ctxGroup) && ctxGroup.ID == *groupID {
		group = ctxGroup
	} else {
		// 未接入配置源的内部调用保持原行为；这不是一次失败的配置读取。
		return nil
	}
	if err != nil || group == nil || group.ID != *groupID {
		slog.Warn("profit_control_group_load_failed", "group_id", *groupID, "error", err)
		return profitControlUnavailableGroupGate(*groupID, pricingAt)
	}
	if !group.ProfitControlEnabled ||
		(group.Platform != PlatformOpenAI && group.Platform != PlatformGrok) {
		return nil
	}

	// D 与计费完全同源（RecordUsage 组合）：计费永远按 apiKey 自身分组
	//（composite 请求即父分组）的"用户覆盖 ?? 分组默认 × 高峰因子"计算，
	// 因此优先取认证中间件放入 ctx 的分组；ctx 中无有效分组（内部调用）时
	// 退回调度分组组合，直连 openai 分组场景两者等价。
	billingGroup := group
	if ctxGroup, ok := ctx.Value(ctxkey.Group).(*Group); ok && IsGroupContextValid(ctxGroup) {
		billingGroup = ctxGroup
	}
	userID, _ := ctx.Value(ctxkey.UserID).(int64)
	base, downstream := gatewaySaleProfitBasis(ctx, userID, billingGroup, s.ResolveUserGroupRateMultiplier)
	userRate := requestUserGroupRate{userID: userID, groupID: billingGroup.ID, multiplier: base}
	downstream *= billingGroup.PeakMultiplierAt(pricingAt)

	deduction := group.ProfitMinMargin + group.ProfitSafetyBuffer
	threshold := clampProfitControlThreshold(downstream * (1 - deduction))
	return &openAIProfitControlGate{
		groupID:            *groupID,
		platform:           group.Platform,
		threshold:          threshold,
		pricingAt:          pricingAt,
		userGroupRate:      userRate,
		procurementPolicy:  group.ProcurementPolicy.Clone(),
		procurementCatalog: group.ProcurementCatalog.Clone(),
		procurementSources: group.ProcurementSources.Clone(),
		procurementGroup:   procurementPolicyGroupReader(s.schedulerSnapshot, nil, *groupID),
		qualityReader:      procurementQualityReader(s.schedulerSnapshot, nil),
		qualityCache:       &sync.Map{},
		cacheReader:        procurementCacheReader(s.schedulerSnapshot, nil),
		cacheEvidence:      &sync.Map{},
		availabilityReader: procurementAvailabilityReader(s.schedulerSnapshot, s.availabilityReader),
		availabilityCache:  &sync.Map{},
		textCost:           procurementTextCostEvaluator(s.channelService, billingGroup, downstream, pricingAt, group.ProfitMinMargin, group.ProfitSafetyBuffer),
	}
}

// attachSelectionProfitGate 把调度上下文里生效的利润门记录到选号结果上。门在
// 选号函数内部的局部 ctx 上安装（composite/fallback 路由还可能解析出与入口
// 分组不同的门），不随返回值离开调度栈；结果携带后 handler 才能对"真实过滤了
// 候选的那个门"做抢槽后终检与准入后绑定。
func attachSelectionProfitGate(ctx context.Context, sel *AccountSelectionResult) *AccountSelectionResult {
	if sel == nil {
		return nil
	}
	if gate, ok := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate); ok && gate != nil {
		sel.profitGate = gate
	}
	if snapshot, ok := ctx.Value(openAIStickyBindingSnapshotContextKey{}).(*openAIStickyBindingSnapshot); ok {
		sel.stickyBindingSnapshot = snapshot
	}
	return sel
}

// ContextWithSelectionProfitGate 把选号时真实生效的利润门重放到 ctx 上。
// handler 在拿到选号结果后必须用返回的 ctx 做抢槽后终检
// （ProfitControlVetoLatest / GatewayProfitControlVetoLatest）与准入后粘性
// 绑定，否则这两步会因为看不到调度栈内安装的门而退化为空操作。
func ContextWithSelectionProfitGate(ctx context.Context, sel *AccountSelectionResult) context.Context {
	if sel == nil {
		return ctx
	}
	if sel.stickyBindingSnapshot != nil {
		ctx = context.WithValue(ctx, openAIStickyBindingSnapshotContextKey{}, sel.stickyBindingSnapshot)
	}
	if sel.profitGate == nil {
		return ctx
	}
	if existing, ok := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate); ok && existing == sel.profitGate {
		return ctx
	}
	return withProfitControlSaleGate(ctx, sel.profitGate)
}

// openAIProfitControlVetoReason 报告利润门是否否决该账号。ctx 中没有门
// （分组未启用利润控制或本请求跳门）或账号为 nil 时一律放行。
func openAIProfitControlVetoReason(ctx context.Context, account *Account) (bool, string) {
	gate, _ := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
	if gate == nil || account == nil {
		return false, ""
	}
	if gate.configUnavailable {
		openAIProfitControlObserverInstance.recordVeto(gate.groupID, gate.platform, gate.threshold, openAIProfitFilterReasonGroupConfigUnavailable)
		return true, openAIProfitFilterReasonGroupConfigUnavailable
	}
	attemptAt := timezone.Now()
	upstream, reason := profitControlAccountRateAt(account, attemptAt)
	if reason != "" {
		openAIProfitControlObserverInstance.recordVeto(gate.groupID, gate.platform, gate.threshold, reason)
		return true, reason
	}
	if profitControlOverThreshold(upstream, gate.threshold) {
		openAIProfitControlObserverInstance.recordVeto(gate.groupID, gate.platform, gate.threshold, openAIProfitFilterReasonThreshold)
		return true, openAIProfitFilterReasonThreshold
	}
	if reason := procurementPolicyVetoReason(gate.procurementPolicy, gate.procurementCatalog, account, upstream, gate.procurementSources, gate.groupID); reason != "" {
		openAIProfitControlObserverInstance.recordVeto(gate.groupID, gate.platform, gate.threshold, reason)
		return true, reason
	}
	if reason := procurementQualityCandidateVetoReason(ctx, account); reason != "" {
		openAIProfitControlObserverInstance.recordVeto(gate.groupID, gate.platform, gate.threshold, reason)
		return true, reason
	}
	if reason := procurementAvailabilityCandidateVetoReason(ctx, account); reason != "" {
		openAIProfitControlObserverInstance.recordVeto(gate.groupID, gate.platform, gate.threshold, reason)
		return true, reason
	}
	if reason := procurementCacheCandidateVetoReason(ctx, account); reason != "" {
		openAIProfitControlObserverInstance.recordVeto(gate.groupID, gate.platform, gate.threshold, reason)
		return true, reason
	}
	if reason := upstreamBillingCandidateVetoReason(ctx, account, attemptAt); reason != "" {
		openAIProfitControlObserverInstance.recordVeto(gate.groupID, gate.platform, gate.threshold, reason)
		return true, reason
	}
	if reason := procurementTextCostVetoReason(ctx, gate, account); reason != "" {
		openAIProfitControlObserverInstance.recordVeto(gate.groupID, gate.platform, gate.threshold, reason)
		return true, reason
	}
	return false, ""
}

// OpenAIProfitControlVeto 是 handler 层槽位获取后终检的公开入口：语义与调度
// 内否决点完全一致。ctx 必须是经 WithOpenAIRequestPricingContext 装配过的
// 请求上下文，否则视为无门放行。
func OpenAIProfitControlVeto(ctx context.Context, account *Account) (bool, string) {
	return openAIProfitControlVetoReason(ctx, account)
}

// ProfitControlVetoLatest performs the handler-side terminal check after a
// concurrency slot is actually acquired. The latest cached account replaces
// the selection snapshot when available, so a probe/manual rate change during
// wait time cannot pass on a stale pointer.
func (s *OpenAIGatewayService) ProfitControlVetoLatest(ctx context.Context, selected *Account) (*Account, bool, string) {
	if s == nil {
		return selected, false, ""
	}
	return profitControlVetoLatest(ctx, selected, s.schedulerSnapshot)
}

// bindOpenAIStickySessionDuringSelection preserves the official eager binding
// behavior for requests without a profit gate. Profit-controlled requests bind
// only after the terminal post-slot check. HTTP encrypted-history affinity
// waits further, until a complete successful response accepts that history.
func (s *OpenAIGatewayService) bindOpenAIStickySessionDuringSelection(ctx context.Context, groupID *int64, sessionHash string, accountID int64) error {
	if gatewayProfitControlGateActive(ctx) || preserveOpenAIGuardianParentBinding(ctx, sessionHash) || openAISessionBindingDeferred(ctx, groupID, sessionHash) {
		return nil
	}
	return s.BindStickySession(ctx, groupID, sessionHash, accountID)
}

// BindStickySessionAfterProfitAdmission records the terminally admitted
// account. Without a profit gate it preserves the pre-existing eager binding
// behavior at the handler bind points, except provisional history, fixed-source
// or cache-product requests. Those bind only at complete success. Other gated
// requests never overwrite a different binding, so a temporarily ineligible account
// remains sticky and becomes eligible again automatically after its rate
// recovers.
func (s *OpenAIGatewayService) BindStickySessionAfterProfitAdmission(ctx context.Context, groupID *int64, sessionHash string, accountID int64) error {
	if openAISessionBindingDeferred(ctx, groupID, sessionHash) {
		return nil
	}
	return s.bindOpenAIStickySessionAfterAdmission(ctx, groupID, sessionHash, accountID)
}

func (s *OpenAIGatewayService) bindOpenAIStickySessionAfterAdmission(ctx context.Context, groupID *int64, sessionHash string, accountID int64) error {
	if sessionHash == "" || accountID <= 0 {
		return nil
	}
	if preserveOpenAIGuardianParentBinding(ctx, sessionHash) {
		return nil
	}
	if !gatewayProfitControlGateActive(ctx) {
		return s.BindStickySession(ctx, groupID, sessionHash, accountID)
	}
	existingAccountID, err := s.getStickySessionAccountID(ctx, groupID, sessionHash)
	if err != nil && !errors.Is(err, ErrStickySessionNotFound) {
		slog.Warn("profit_control_sticky_binding_read_failed", "group_id", derefGroupID(groupID), "account_id", accountID, "error", err)
		return nil
	}
	if existingAccountID > 0 && existingAccountID != accountID {
		return nil
	}
	return s.BindStickySession(ctx, groupID, sessionHash, accountID)
}

// ---- 可观测性：按分组累计计数 + 采样日志（无逐请求输出） ----
//
// 计数按"每次准入评估"累计，而非每请求：粘性层校验与候选池过滤可能对同一账号
// 各评估一次，failover 重入也会再次计数。计数用于确认门在真实流量上生效及否决
// 构成，不能当作精确的请求数或账号数。

type openAIProfitControlGroupStats struct {
	installs                atomic.Int64
	vetoThreshold           atomic.Int64
	vetoInvalidRate         atomic.Int64
	vetoGroupConfig         atomic.Int64
	vetoUpstreamRate        atomic.Int64
	vetoSaleRate            atomic.Int64
	vetoScope               atomic.Int64
	vetoProcurement         atomic.Int64
	vetoTextCost            atomic.Int64
	vetoTextCostUnknown     atomic.Int64
	vetoSource              atomic.Int64
	vetoPolicy              atomic.Int64
	vetoBucket              atomic.Int64
	vetoCatalog             atomic.Int64
	vetoQuality             atomic.Int64
	vetoQualityUnknown      atomic.Int64
	vetoCache               atomic.Int64
	vetoCacheUnknown        atomic.Int64
	vetoAvailability        atomic.Int64
	vetoAvailabilityUnknown atomic.Int64
	refreshFailures         atomic.Int64
	lastLogUnixMilli        atomic.Int64
}

type openAIProfitControlObserver struct {
	groups sync.Map // "platform:groupID" -> *openAIProfitControlGroupStats
}

var openAIProfitControlObserverInstance = &openAIProfitControlObserver{}

func profitControlObserverKey(groupID int64, platform string) string {
	return platform + ":" + fmt.Sprintf("%d", groupID)
}

func (o *openAIProfitControlObserver) stats(groupID int64, platform string) *openAIProfitControlGroupStats {
	key := profitControlObserverKey(groupID, platform)
	if v, ok := o.groups.Load(key); ok {
		if s, ok := v.(*openAIProfitControlGroupStats); ok {
			return s
		}
	}
	v, _ := o.groups.LoadOrStore(key, &openAIProfitControlGroupStats{})
	if s, ok := v.(*openAIProfitControlGroupStats); ok {
		return s
	}
	// 不可达：map 中只存 *openAIProfitControlGroupStats；兜底返回独立实例避免 panic。
	return &openAIProfitControlGroupStats{}
}

func (o *openAIProfitControlObserver) recordInstall(groupID int64, platform string, threshold float64) {
	s := o.stats(groupID, platform)
	s.installs.Add(1)
	o.maybeLog(groupID, platform, threshold, s)
}

func (o *openAIProfitControlObserver) recordVeto(groupID int64, platform string, threshold float64, reason string) {
	s := o.stats(groupID, platform)
	switch reason {
	case openAIProfitFilterReasonThreshold:
		s.vetoThreshold.Add(1)
	case openAIProfitFilterReasonInvalidAccountRate:
		s.vetoInvalidRate.Add(1)
	case openAIProfitFilterReasonGroupConfigUnavailable:
		s.vetoGroupConfig.Add(1)
	case openAIProfitFilterReasonUpstreamRateUnavailable:
		s.vetoUpstreamRate.Add(1)
	case openAIProfitFilterReasonAccountSaleRateMismatch:
		s.vetoSaleRate.Add(1)
	case openAIProfitFilterReasonProcurementRange:
		s.vetoProcurement.Add(1)
	case openAIProfitFilterReasonProcurementSource:
		s.vetoSource.Add(1)
	case openAIProfitFilterReasonProcurementBucket:
		s.vetoBucket.Add(1)
	case openAIProfitFilterReasonProcurementCatalog:
		s.vetoCatalog.Add(1)
	case "procurement_quality_failed", "procurement_model_behavior_failed":
		s.vetoQuality.Add(1)
	case "procurement_quality_unavailable", "procurement_model_behavior_unavailable":
		s.vetoQualityUnknown.Add(1)
	case "procurement_cache_failed":
		s.vetoCache.Add(1)
	case "procurement_cache_unavailable":
		s.vetoCacheUnknown.Add(1)
	case "procurement_availability_failed":
		s.vetoAvailability.Add(1)
	case "procurement_availability_unavailable":
		s.vetoAvailabilityUnknown.Add(1)
	case "procurement_text_cost_failed":
		s.vetoTextCost.Add(1)
	case "procurement_text_cost_unavailable":
		s.vetoTextCostUnknown.Add(1)
	case openAIProfitFilterReasonProcurementUnavailable:
		s.vetoPolicy.Add(1)
	default:
		if strings.HasPrefix(reason, "profit_upstream_scope_") {
			s.vetoScope.Add(1)
		}
	}
	o.maybeLog(groupID, platform, threshold, s)
}

func (o *openAIProfitControlObserver) recordRefreshFailure(groupID int64, platform string, threshold float64) {
	s := o.stats(groupID, platform)
	s.refreshFailures.Add(1)
	o.maybeLog(groupID, platform, threshold, s)
}

// maybeLog 以 CAS 保证同分组 ≥ profitControlActivityLogInterval 才输出一条
// 累计计数 Info；计数为进程内累计值，用于确认门在真实流量上生效及否决构成。
func (o *openAIProfitControlObserver) maybeLog(groupID int64, platform string, threshold float64, s *openAIProfitControlGroupStats) {
	now := time.Now().UnixMilli()
	last := s.lastLogUnixMilli.Load()
	if last != 0 && now-last < profitControlActivityLogInterval.Milliseconds() {
		return
	}
	if !s.lastLogUnixMilli.CompareAndSwap(last, now) {
		return
	}
	slog.Info("profit_control_activity",
		"group_id", groupID,
		"platform", platform,
		"threshold", threshold,
		"installs_total", s.installs.Load(),
		"veto_threshold_total", s.vetoThreshold.Load(),
		"veto_invalid_account_rate_total", s.vetoInvalidRate.Load(),
		"veto_group_config_unavailable_total", s.vetoGroupConfig.Load(),
		"veto_upstream_rate_unavailable_total", s.vetoUpstreamRate.Load(),
		"veto_account_sale_rate_mismatch_total", s.vetoSaleRate.Load(),
		"veto_upstream_scope_total", s.vetoScope.Load(),
		"veto_procurement_range_total", s.vetoProcurement.Load(),
		"veto_procurement_source_total", s.vetoSource.Load(),
		"veto_procurement_bucket_total", s.vetoBucket.Load(),
		"veto_procurement_catalog_unavailable_total", s.vetoCatalog.Load(),
		"veto_procurement_policy_unavailable_total", s.vetoPolicy.Load(),
		"veto_procurement_quality_failed_total", s.vetoQuality.Load(),
		"veto_procurement_quality_unknown_total", s.vetoQualityUnknown.Load(),
		"veto_procurement_cache_failed_total", s.vetoCache.Load(),
		"veto_procurement_cache_unknown_total", s.vetoCacheUnknown.Load(),
		"veto_procurement_availability_failed_total", s.vetoAvailability.Load(),
		"veto_procurement_availability_unknown_total", s.vetoAvailabilityUnknown.Load(),
		"veto_text_cost_failed_total", s.vetoTextCost.Load(),
		"veto_text_cost_unknown_total", s.vetoTextCostUnknown.Load(),
		"refresh_failure_total", s.refreshFailures.Load(),
	)
}
