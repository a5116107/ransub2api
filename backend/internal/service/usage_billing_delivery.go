package service

import (
	"context"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"go.uber.org/zap"
)

var ErrUsageBillingOutcomeUnknown = errors.New("usage billing outcome is unknown; durable state must be checked")
var ErrUsageBillingEventVersion = errors.New("unsupported usage billing event version")

type UsageBillingEventKey struct {
	RequestID string
	APIKeyID  int64
}

// The delivery snapshot contains only billing metadata, never relation objects
// (which may contain API keys, account credentials or customer profile data).
type UsageBillingEvent struct {
	Version int                 `json:"version"`
	Command UsageBillingCommand `json:"command"`
	Usage   UsageLog            `json:"usage"`
}

type UsageBillingRecovery struct {
	Event      UsageBillingEvent
	Result     UsageBillingApplyResult
	NeedsCache bool
	// Settled proves that this journal event committed its own canonical usage
	// and effects. Applied describes whether this call performed those effects.
	Settled bool
}

// Stage is a separate durable boundary before monetary execution. A crash after
// it commits can be recovered without the handler closure or another model call.
type DurableUsageBillingRepository interface {
	StageUsageBilling(context.Context, *UsageBillingCommand, *UsageLog) error
	ApplyStagedUsageBilling(context.Context, UsageBillingEventKey) (*UsageBillingRecovery, error)
	PendingUsageBilling(context.Context, int) ([]UsageBillingEventKey, error)
	AcknowledgeUsageBillingCache(context.Context, UsageBillingEventKey) error
}

// UsageSettlementRepository uses the upstream claim and the usage ledger in a single transaction.
type UsageSettlementRepository interface {
	ApplyUsage(context.Context, *UsageBillingCommand, *UsageLog) (*UsageBillingRecovery, error)
}

// These receipts describe only cache cleanup, never recoverable monetary work.
type DirectBalanceCacheReceipt struct {
	UsageLogID int64
	UserID     int64
}

type directBalanceCacheRepository interface {
	ClaimDirectBalanceCache(context.Context, int) ([]DirectBalanceCacheReceipt, error)
	AcknowledgeDirectBalanceCache(context.Context, ...int64) error
}

type imageBillingStageRepository interface {
	// True only if this call created the journal event and confirmed its commit.
	StageUsageBillingForReceipt(context.Context, *UsageBillingCommand, *UsageLog) (bool, error)
}

func (s *GatewayService) DurableUsageBillingEnabled() bool {
	if s == nil {
		return false
	}
	_, ok := s.usageBillingRepo.(DurableUsageBillingRepository)
	return ok
}

func (s *OpenAIGatewayService) DurableUsageBillingEnabled() bool {
	if s == nil || s.regionalMetering != nil {
		return false
	}
	_, ok := s.usageBillingRepo.(DurableUsageBillingRepository)
	return ok
}

// Invalidations can safely be repeated after a crash. Never replay a Redis
// monetary delta when the caller cannot know whether it was applied previously.
func invalidateDurableUsageBilling(ctx context.Context, recovered *UsageBillingRecovery, cache *BillingCacheService, auth APIKeyAuthCacheInvalidator) error {
	if recovered == nil || !recovered.NeedsCache {
		return nil
	}
	e := &recovered.Event
	var err error
	if cache != nil {
		if e.Command.TeamID == nil && e.Command.BalanceCost > 0 {
			err = errors.Join(err, cache.InvalidateUserBalance(ctx, e.Command.UserID))
		}
		if e.Command.SubscriptionCost > 0 && e.Usage.GroupID != nil {
			err = errors.Join(err, cache.InvalidateSubscription(ctx, e.Command.UserID, *e.Usage.GroupID))
		}
		if e.Command.APIKeyRateLimitCost > 0 {
			err = errors.Join(err, cache.InvalidateAPIKeyRateLimit(ctx, e.Command.APIKeyID))
		}
		if e.Command.PlatformQuotaCost > 0 {
			err = errors.Join(err, cache.InvalidateDurablePlatformQuota(ctx, e.Command.UserID, e.Command.PlatformQuotaPlatform))
		}
	}
	if recovered.Result.APIKeyQuotaExhausted {
		checked, ok := auth.(interface {
			InvalidateAuthCacheByUserIDChecked(context.Context, int64) error
		})
		if !ok {
			err = errors.Join(err, errors.New("checked auth cache invalidation unavailable; receipt remains pending"))
		} else {
			err = errors.Join(err, checked.InvalidateAuthCacheByUserIDChecked(ctx, e.Command.UserID))
		}
	}
	return err
}

func applyDurableUsageBilling(ctx context.Context, repo DurableUsageBillingRepository, cmd *UsageBillingCommand, usage *UsageLog, p *postUsageBillingParams, deps *billingDeps) (bool, error) {
	receipt, _ := ctx.Value(imageBillingReceiptKey{}).(*ImageBillingReceipt)
	var recovered *UsageBillingRecovery
	var err error
	var created bool
	key := UsageBillingEventKey{RequestID: cmd.RequestID, APIKeyID: cmd.APIKeyID}
	direct, useDirect := repo.(UsageSettlementRepository)
	funding := teamUsageFundingFromContext(ctx)
	// Journal real funded requests first, so a failed settlement can replay
	// the exact admitted identity and amounts instead of repricing the result.
	scopedSale := p.APIKey.HasAdmittedGatewaySale()
	cacheWrite, _ := ctx.Value(geminiCacheWriteKey{}).(*GeminiCacheWrite)
	useDirect = useDirect && funding == nil && !scopedSale && cacheWrite == nil
	if useDirect {
		recovered, err = direct.ApplyUsage(ctx, cmd, usage)
		created = recovered != nil && recovered.Result.Applied
	} else {
		if cacheWrite != nil {
			stager, ok := repo.(interface {
				StageGeminiCacheUsage(context.Context, *UsageBillingCommand, *UsageLog, *GeminiCacheWrite) error
			})
			if !ok {
				return false, ErrServiceUnavailable
			}
			err = stager.StageGeminiCacheUsage(ctx, cmd, usage, cacheWrite)
			cacheWrite.staged = err == nil
			// Keep the team fence for recovery until the journal outcome is known.
			if cacheWrite.staged || errors.Is(err, ErrUsageBillingOutcomeUnknown) {
				HandOffTeamUsageFunding(ctx)
			}
		} else if stager, ok := repo.(imageBillingStageRepository); receipt != nil && ok {
			created, err = stager.StageUsageBillingForReceipt(ctx, cmd, usage)
		} else {
			err = repo.StageUsageBilling(ctx, cmd, usage)
		}
		if err == nil {
			recovered, err = repo.ApplyStagedUsageBilling(ctx, key)
		} else if funding != nil {
			// A lost commit response may still leave a recoverable event. Link
			// the reservation to receipts without logging external identifiers.
			scope := funding.scope
			fields := []zap.Field{
				zap.String("lease_id", scope.LeaseID), zap.Int64("team_id", scope.TeamID),
				zap.Int64("api_key_id", scope.APIKeyID), zap.Int64("group_id", scope.GroupID),
				zap.Int64("account_id", cmd.AccountID),
				zap.String("usage_id_sha256", HashUsageRequestPayload([]byte(cmd.RequestID))),
			}
			if usage != nil && usage.UpstreamRequestID != nil && *usage.UpstreamRequestID != "" {
				fields = append(fields, zap.String("upstream_id_sha256", HashUsageRequestPayload([]byte(*usage.UpstreamRequestID))))
			}
			logger.FromContext(ctx).Error("team.funding.journal_unconfirmed", fields...)
		}
	}
	if err != nil {
		return false, err
	}
	if target, ok := ctx.Value(probePenaltyResultKey{}).(*ForwardResult); ok && target != nil {
		if recovered == nil || !recovered.Settled {
			return false, ErrUsageBillingOutcomeUnknown
		}
		canonical := recovered.Event.Usage
		target.ProbePenalty = nil
		if canonical.CustomerCostDetails != nil {
			target.ProbePenalty = canonical.CustomerCostDetails.ProbePenalty
		}
		target.Usage.InputTokens = canonical.InputTokens
		target.Usage.OutputTokens = canonical.OutputTokens
		target.Usage.CacheReadInputTokens = canonical.CacheReadTokens
		target.Usage.CacheCreationInputTokens = canonical.CacheCreationTokens
	}
	if funding != nil && (recovered == nil || !recovered.Settled || recovered.Event.Command.FundingLeaseID != funding.scope.LeaseID) {
		return false, ErrUsageBillingOutcomeUnknown
	}
	if scopedSale && (recovered == nil || !recovered.Settled || recovered.Event.Command.BalanceCost != cmd.BalanceCost ||
		!cmd.AgentPricing.Equal(recovered.Event.Command.AgentPricing) || (cmd.BalanceCost > 0 && recovered.Result.NewBalance == nil)) {
		return false, ErrUsageBillingOutcomeUnknown
	}
	if useDirect {
		if recovered != nil && recovered.Result.Applied {
			finalizeCtx, cancel := detachedBillingContext(ctx)
			defer cancel()
			if recovered.Result.APIKeyQuotaExhausted && p.APIKey != nil {
				if auth, ok := p.APIKeyService.(apiKeyAuthCacheInvalidator); ok {
					auth.InvalidateAuthCacheByKey(finalizeCtx, p.APIKey.Key)
				}
			}
			if finalizePostUsageBilling(finalizeCtx, p, deps, &recovered.Result) && cmd.TeamID == nil && recovered.Result.NewBalance != nil {
				acknowledgeDirectBalanceCache(finalizeCtx, repo, recovered.Event.Usage.ID)
			}
		} else if recovered != nil && recovered.Settled && cmd.TeamID == nil && cmd.BalanceCost > 0 {
			// An exact replay confirmed canonical usage. Repair its balance
			// cache even if the original commit or DEL response was lost.
			// Do not rerun financial, quota or notification side effects.
			finalizeCtx, cancel := detachedBillingContext(ctx)
			defer cancel()
			if invalidateBalanceAfterUsage(finalizeCtx, deps.billingCacheService, cmd.UserID) {
				acknowledgeDirectBalanceCache(finalizeCtx, repo, recovered.Event.Usage.ID)
			}
		}
	} else {
		auth, _ := p.APIKeyService.(APIKeyAuthCacheInvalidator)
		if err := invalidateDurableUsageBilling(ctx, recovered, deps.billingCacheService, auth); err != nil {
			// The committed canonical usage is already authoritative. Cache work
			// stays pending for the recovery worker; never call legacy billing.
			deferUsageBillingCache(repo, ctx, key)
			return false, err
		}
		if recovered != nil && recovered.NeedsCache {
			if err := repo.AcknowledgeUsageBillingCache(ctx, key); err != nil {
				return false, err
			}
		}
		if deps.deferredService != nil && p.Account != nil {
			deps.deferredService.ScheduleLastUsedUpdate(p.Account.ID)
		}
		if recovered != nil && recovered.Result.Applied && !p.SimpleModeKeyRateLimitOnly {
			go notifyBalanceLow(p, deps, &recovered.Result)
			go notifyAccountQuota(p, deps, &recovered.Result)
		}
	}
	if recovered != nil && recovered.Settled && created && !p.SimpleModeKeyRateLimitOnly {
		if receipt != nil {
			canonical := recovered.Event.Usage
			mode := ""
			if canonical.BillingMode != nil {
				mode = *canonical.BillingMode
			}
			*receipt = ImageBillingReceipt{Settled: true, ActualCost: canonical.ActualCost, BillingMode: mode, ImageCount: canonical.ImageCount}
			if d := canonical.CustomerCostDetails; d != nil {
				receipt.MinimumCharge = d.ImageMinimumCharge
				receipt.MinimumChargeAdjustment = d.ImageMinimumChargeAdjustment
			}
		}
	}
	return recovered != nil && recovered.Result.Applied, nil
}

// This provider deliberately shares the pool's shutdown/join boundary. It does
// not start financial work merely by constructing a repository in a test/tool.
func ProvideUsageRecordWorkerPool(cfg *config.Config, billing UsageBillingRepository, cache *BillingCacheService, auth APIKeyAuthCacheInvalidator, settings *SettingService) *UsageRecordWorkerPool {
	p := NewUsageRecordWorkerPool(cfg)
	repo, ok := billing.(DurableUsageBillingRepository)
	if !ok {
		return p
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.billingRecoveryCancel = cancel
	p.startBalanceSettlements(ctx, cfg, billing, cache, settings)
	if direct, ok := billing.(directBalanceCacheRepository); ok && cache != nil && cache.cache != nil {
		p.startBillingRecovery(ctx, "direct balance cache", func(ctx context.Context) error {
			return recoverDirectBalanceCache(ctx, direct, cache)
		})
	}
	p.startBillingRecovery(ctx, "durable billing", func(ctx context.Context) error {
		return recoverUsageBillingBatch(ctx, repo, cache, auth)
	})
	return p
}

func (p *UsageRecordWorkerPool) startBillingRecovery(ctx context.Context, name string, recoverBatch func(context.Context) error) {
	p.lifecycleWg.Add(1)
	go func() {
		defer p.lifecycleWg.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			cycle, stop := context.WithTimeout(ctx, 5*time.Second)
			err := recoverBatch(cycle)
			if err != nil && ctx.Err() == nil {
				logger.LegacyPrintf("usage_billing.recovery", "%s cycle incomplete: %v", name, err)
			}
			stop()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func acknowledgeDirectBalanceCache(ctx context.Context, billing DurableUsageBillingRepository, usageLogID int64) {
	if repo, ok := billing.(directBalanceCacheRepository); ok && usageLogID > 0 {
		if err := repo.AcknowledgeDirectBalanceCache(ctx, usageLogID); err != nil {
			logger.LegacyPrintf("usage_billing.recovery", "direct balance cache acknowledgement failed: %v", err)
		}
	}
}

func recoverDirectBalanceCache(ctx context.Context, repo directBalanceCacheRepository, cache *BillingCacheService) error {
	receipts, err := repo.ClaimDirectBalanceCache(ctx, 64)
	if err != nil || len(receipts) == 0 {
		return err
	}
	var failures error
	ack := make([]int64, 0, len(receipts))
	for _, receipt := range receipts {
		if ctx.Err() != nil {
			failures = errors.Join(failures, ctx.Err())
			break
		}
		if err := cache.InvalidateUserBalance(ctx, receipt.UserID); err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		ack = append(ack, receipt.UsageLogID)
	}
	if len(ack) > 0 {
		failures = errors.Join(failures, repo.AcknowledgeDirectBalanceCache(ctx, ack...))
	}
	return failures
}

func recoverUsageBillingBatch(ctx context.Context, repo DurableUsageBillingRepository, cache *BillingCacheService, auth APIKeyAuthCacheInvalidator) error {
	keys, err := repo.PendingUsageBilling(ctx, 64)
	if err != nil {
		return err
	}
	apply := repo.ApplyStagedUsageBilling
	if worker, ok := repo.(interface {
		RecoverStagedUsageBilling(context.Context, UsageBillingEventKey) (*UsageBillingRecovery, error)
	}); ok {
		apply = worker.RecoverStagedUsageBilling
	}
	var failures error
	for _, key := range keys {
		if ctx.Err() != nil {
			return errors.Join(failures, ctx.Err())
		}
		r, err := apply(ctx, key)
		if err == nil {
			err = invalidateDurableUsageBilling(ctx, r, cache, auth)
		}
		if err == nil && r != nil && r.NeedsCache {
			err = repo.AcknowledgeUsageBillingCache(ctx, key)
		}
		if err != nil && r != nil && r.NeedsCache {
			deferUsageBillingCache(repo, ctx, key)
		}
		failures = errors.Join(failures, err)
	}
	return failures
}

func deferUsageBillingCache(repo DurableUsageBillingRepository, parent context.Context, key UsageBillingEventKey) {
	if retry, ok := repo.(interface {
		DeferUsageBillingCache(context.Context, UsageBillingEventKey) error
	}); ok {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), time.Second)
		defer cancel()
		_ = retry.DeferUsageBillingCache(ctx, key)
	}
}
