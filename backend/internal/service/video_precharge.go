package service

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// VideoTask stores only the request identity and the original billing dimensions.
type VideoTask struct {
	ID, TaskID, Model, Platform, Protocol, Endpoint string
	UserID, APIKeyID, AccountID                     int64
	GroupID                                         *int64
	RequestedResolution                             *string
	RequestedDurationSeconds                        *int
	CreatedAt                                       time.Time
}

// VideoPrecharge is internal. Never serialize the event into panel responses.
type VideoPrecharge struct {
	Task             VideoTask
	Event            UsageBillingEvent
	UpstreamID       string
	State            string
	Amount           float64
	CacheDirty       bool
	RouteFingerprint [32]byte `json:"-"`
}

var ErrVideoDuplicate = errors.New("video submission already recorded")

type VideoPrechargeRepository interface {
	ReserveVideo(context.Context, *VideoPrecharge, string) error
	BeginVideoDispatch(context.Context, string) error
	AcceptVideo(context.Context, string, string) error
	FindVideo(context.Context, int64, int64, string) (*VideoPrecharge, error)
	ObserveVideo(context.Context, string, string) error
	ClaimDueVideo(context.Context) (*VideoPrecharge, error)
	FinalizeVideo(context.Context, string) (string, error)
	AckVideoCache(context.Context, string, string) error
	SaveVideoReceipt(context.Context, string, *VideoTaskReceipt) error
}

// QuoteVideo freezes only billing metadata; no API key, prompt or account object.
func (s *OpenAIGatewayService) QuoteVideo(ctx context.Context, task VideoTask, key *APIKey, account *Account, sub *UserSubscription, model, platform string, keys APIKeyQuotaUpdater) (*VideoPrecharge, error) {
	if s == nil || s.billingService == nil || s.regionalMetering != nil || (s.cfg != nil && strings.TrimSpace(s.cfg.Runtime.RegionalFundsFile) != "") || key == nil || key.User == nil || account == nil || task.RequestedDurationSeconds == nil || task.RequestedResolution == nil || !IsOpenAIVideoTaskID(task.TaskID) {
		return nil, ErrBillingServiceUnavailable
	}
	key = s.apiKeyWithFreshGroupMediaPricing(ctx, key)
	if task.UserID != key.User.ID || task.UserID != key.UserID || task.APIKeyID != key.ID || account.ID != task.AccountID || account.Platform != PlatformOpenAI || valueOrZero(task.GroupID) != valueOrZero(key.GroupID) || key.hasUsageFunding() || IsAppBinding(key.Key) {
		return nil, ErrUsageBillingRequestConflict
	}
	ctx = withUsagePricingPlatform(ctx, key, account)
	rate := 1.0
	if s.cfg != nil {
		rate = s.cfg.Default.RateMultiplier
	}
	if key.GroupID != nil && key.Group != nil {
		rate = s.ResolveUserGroupRateMultiplier(ctx, key.User.ID, *key.GroupID, key.Group.RateMultiplier)
	}
	rate = resolveVideoRateMultiplier(key, rate*account.UserGroupRateMultiplier())
	sent := account.GetMappedModel(model)
	tier, seconds := *task.RequestedResolution, *task.RequestedDurationSeconds
	cost, err := s.videoAdmissionCost(ctx, key, model, tier, seconds, rate)
	if err != nil {
		return nil, err
	}
	mode := string(BillingModeVideo)
	acctRate := account.BillingRateMultiplier()
	request := StableGrokVideoBillingRequestID(task.TaskID)
	usage := UsageLog{UserID: key.User.ID, APIKeyID: key.ID, AccountID: account.ID, GroupID: key.GroupID,
		Platform: usagePlatformForRequest(ctx, account, key, platform), RequestID: request, Model: model, RequestedModel: task.Model,
		UpstreamModel: optionalTrimmedStringPtr(sent), InboundEndpoint: optionalTrimmedStringPtr(task.Endpoint),
		BillingMode: &mode, VideoCount: 1, VideoDurationSeconds: &seconds, VideoResolution: &tier,
		ActualCost: cost.ActualCost, TotalCost: cost.TotalCost, RateMultiplier: rate, AccountRateMultiplier: &acctRate,
		CreatedAt: task.CreatedAt, RequestType: RequestTypeSync}
	if key.Group != nil && key.Group.IsSubscriptionType() {
		if sub == nil || sub.GroupID != key.Group.ID || sub.UserID != key.User.ID {
			return nil, ErrSubscriptionNotFound
		}
		usage.SubscriptionID, usage.BillingType = &sub.ID, BillingTypeSubscription
	}
	if key.GroupID != nil {
		applyAccountStatsCost(ctx, &usage, s.channelService, s.billingService, account.ID, *key.GroupID, sent, model, UsageTokens{}, cost.TotalCost, task.CreatedAt, true, 1)
	}
	captureGatewayProcurementCost(&usage, account)
	p := &postUsageBillingParams{Cost: cost, User: key.User, APIKey: key, Account: account, Subscription: sub, IsSubscriptionBill: usage.SubscriptionID != nil,
		RequestPayloadHash: HashUsageRequestPayload([]byte(task.TaskID)), AccountRateMultiplier: acctRate, APIKeyService: keys, Platform: platform}
	p.Cost.ActualCost = QuantizeUsageBillingAmount(p.Cost.ActualCost)
	usage.ActualCost = p.Cost.ActualCost
	cmd := buildUsageBillingCommand(request, &usage, p)
	return &VideoPrecharge{Task: task, RouteFingerprint: AccountRouteFingerprint(account), Event: UsageBillingEvent{Version: 1, Command: *cmd, Usage: usage}, Amount: usage.ActualCost, State: "reserved"}, nil
}

// Use the same group/video and channel precedence as completion billing, but
// do not fall back to a generic image tariff or an unrelated resolution tier.
func (s *OpenAIGatewayService) videoAdmissionCost(ctx context.Context, key *APIKey, model, tier string, seconds int, rate float64) (*CostBreakdown, error) {
	switch tier {
	case VideoBillingResolution480P, VideoBillingResolution720P, VideoBillingResolution1080P, "4k":
	default:
		return nil, ErrModelPricingUnavailable
	}
	if seconds <= 0 || math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0 {
		return nil, ErrModelPricingUnavailable
	}
	price := s.resolveOpenAIChannelPricing(ctx, model, key)
	var unit *float64
	units := float64(seconds)
	if key.Group != nil && tier != "4k" {
		unit = key.Group.GetVideoPriceForModel(model, tier)
	}
	if price != nil && (price.Mode == BillingModeVideo || price.Mode == BillingModePerRequest || price.Mode == BillingModeImage) &&
		(unit == nil || (price.Source == PricingSourceGroup && price.Mode == BillingModeVideo)) {
		unit = nil
		if price.channelPricing != nil {
			unit = price.channelPricing.PerRequestPrice
		}
		for _, configured := range price.RequestTiers {
			if configured.TierLabel == tier && configured.PerRequestPrice != nil {
				unit = configured.PerRequestPrice
				break
			}
		}
		if price.Mode != BillingModeVideo {
			units = 1
		}
	} else if unit == nil && tier != "4k" {
		if fallback, ok := getDefaultGrokImagineVideoPrice(model, tier); ok {
			unit = &fallback
		}
	}
	if unit == nil || *unit < 0 {
		return nil, ErrModelPricingUnavailable
	}
	base := *unit * units
	if math.IsNaN(base) || math.IsInf(base, 0) || math.IsInf(base*rate, 0) || base*rate >= 1e12 {
		return nil, ErrModelPricingUnavailable
	}
	return &CostBreakdown{TotalCost: base, ActualCost: base * rate, BillingMode: string(BillingModeVideo)}, nil
}

// VideoDispatch is request-local. Only the adapter that actually attempts a
// generation can distinguish pre-send rejection from a lost acknowledgement.
type VideoDispatch struct {
	TaskID, UpstreamID string
	Sent, Rejected     bool
	BeforeSend         func() error
}
type videoDispatchKey struct{}

func WithVideoDispatch(ctx context.Context, d *VideoDispatch) context.Context {
	return context.WithValue(ctx, videoDispatchKey{}, d)
}

// Prepaid lookups are still rate limited, but do not spend a second time.
func (s *BillingCacheService) CheckVideoReadRPM(ctx context.Context, user *User, group *Group) error {
	return s.checkRPM(ctx, user, group)
}

// MatchesAccount fences both client reads and background polling after a route change.
func (v *VideoPrecharge) MatchesAccount(a *Account) bool {
	return a != nil && a.ID == v.Task.AccountID && a.Platform == v.Task.Platform && v.RouteFingerprint == AccountRouteFingerprint(a)
}

// PollVideoStatus uses only the saved provider, never a user-supplied URL or a replica's current group route.
func (s *OpenAIGatewayService) PollVideoStatus(ctx context.Context, c *gin.Context, v *VideoPrecharge) (*OpenAIForwardResult, error) {
	if v.State != "submitted" || v.UpstreamID == "" || v.Task.Platform != PlatformOpenAI || v.Task.Protocol != string(OpenAIVideoEndpointCreate) {
		return nil, ErrUsageBillingRequestConflict
	}
	if s.accountRepo == nil || s.concurrencyService == nil {
		return nil, ErrServiceUnavailable
	}
	account, err := s.accountRepo.GetByID(ctx, v.Task.AccountID)
	if err != nil {
		return nil, err
	}
	// Generation quota/cooldown are not terminal evidence and should not
	// block settlement reads, but honor an operator's explicit account stop.
	if !v.MatchesAccount(account) || !account.IsActive() || !account.Schedulable || !account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityVideos) {
		return nil, ErrNoAvailableAccounts
	}
	slot, err := s.concurrencyService.AcquireAccountSlot(ctx, account.ID, account.Concurrency)
	if err != nil {
		return nil, err
	}
	if slot == nil || !slot.Acquired {
		return nil, ErrNoAvailableAccounts
	}
	if slot.ReleaseFunc != nil {
		defer slot.ReleaseFunc()
	}
	ctx = WithHeaderOverrideRequestScope(ctx, v.Task.UserID, v.Task.APIKeyID, v.Task.GroupID)
	ctx = WithAsyncVideoKeyOwner(ctx, AsyncVideoKeyOwner{
		UserID: v.Task.UserID, APIKeyID: v.Task.APIKeyID, GroupID: valueOrZero(v.Task.GroupID),
		AccountID: account.ID, Provider: OpenAIVideoEndpointStatus.AsyncVideoProvider(), RouteFingerprint: v.RouteFingerprint,
	})
	result, _, err := s.ForwardOpenAIVideo(ctx, c, account, OpenAIVideoEndpointStatus, v.Task.TaskID, v.UpstreamID, nil, "", GrokMediaRequestInfo{})
	return result, err
}
