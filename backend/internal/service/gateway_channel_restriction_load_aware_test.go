//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	testassert "github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/stretchr/testify/require"
)

// loadAwareRestrictionFixture 构造走负载感知路径（load_batch 开启 + 并发服务存在）的
// GatewayService：分组 10 绑定 upstream 计费基准的渠道，定价列表只允许 claude-sonnet-4-6。
// 账号 1 把 claude-fable-5-1 映射为自身（不在定价列表），账号 2 映射为 claude-sonnet-4-6（在列表）。
type loadAwareRestrictionFixture struct {
	svc              *GatewayService
	ctx              context.Context
	groupID          int64
	cache            *mockGatewayCacheForPlatform
	concurrencyCache *mockConcurrencyCache
}

func newLoadAwareRestrictionFixture(t *testing.T, restrict bool, sessionBindings map[string]int64, routing map[string][]int64) *loadAwareRestrictionFixture {
	t.Helper()

	groupID := int64(10)
	ch := Channel{
		ID:                 1,
		Status:             StatusActive,
		GroupIDs:           []int64{groupID},
		RestrictModels:     restrict,
		BillingModelSource: BillingModelSourceUpstream,
		ModelPricing: []ChannelModelPricing{
			{Platform: PlatformAnthropic, Models: []string{"claude-sonnet-4-6"}},
		},
	}
	channelSvc := newTestChannelService(makeStandardRepo(ch, map[int64]string{groupID: PlatformAnthropic}))

	accountRepo := &mockAccountRepoForPlatform{
		accounts: []Account{
			{
				ID: 1, Platform: PlatformAnthropic, Priority: 1, Status: StatusActive, Schedulable: true, Concurrency: 5,
				Credentials: map[string]any{
					"model_mapping": map[string]any{"claude-fable-5-1": "claude-fable-5-1"},
				},
			},
			{
				ID: 2, Platform: PlatformAnthropic, Priority: 2, Status: StatusActive, Schedulable: true, Concurrency: 5,
				Credentials: map[string]any{
					"model_mapping": map[string]any{"claude-fable-5-1": "claude-sonnet-4-6"},
				},
			},
		},
		accountsByID: map[int64]*Account{},
	}
	for i := range accountRepo.accounts {
		accountRepo.accountsByID[accountRepo.accounts[i].ID] = &accountRepo.accounts[i]
	}

	group := &Group{
		ID:                  groupID,
		Platform:            PlatformAnthropic,
		Status:              StatusActive,
		Hydrated:            true,
		ModelRoutingEnabled: len(routing) > 0,
		ModelRouting:        routing,
	}
	groupRepo := &mockGroupRepoForGateway{groups: map[int64]*Group{groupID: group}}

	cfg := testConfig()
	cfg.Gateway.Scheduling.LoadBatchEnabled = true
	cache := &mockGatewayCacheForPlatform{sessionBindings: sessionBindings}
	concurrencyCache := &mockConcurrencyCache{}

	svc := &GatewayService{
		accountRepo:        accountRepo,
		groupRepo:          groupRepo,
		channelService:     channelSvc,
		cache:              cache,
		cfg:                cfg,
		concurrencyService: NewConcurrencyService(concurrencyCache),
	}

	return &loadAwareRestrictionFixture{
		svc:              svc,
		ctx:              context.WithValue(context.Background(), ctxkey.Group, group),
		groupID:          groupID,
		cache:            cache,
		concurrencyCache: concurrencyCache,
	}
}

func TestSelectAccountWithLoadAwareness_UpstreamRestrictionSkipsDisallowedAccount(t *testing.T) {
	t.Parallel()

	f := newLoadAwareRestrictionFixture(t, true, nil, nil)
	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "", "claude-fable-5-1", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Account)
	require.Equal(t, int64(2), result.Account.ID, "上游模型不在渠道定价列表的高优先级账号必须被跳过")
	require.Equal(t, 1, f.concurrencyCache.loadBatchCalls, "应经过 Layer 2 负载感知选择")
}

func TestSelectAccountWithLoadAwareness_UpstreamRestrictionRejectsWhenAllAccountsDisallowed(t *testing.T) {
	t.Parallel()

	f := newLoadAwareRestrictionFixture(t, true, nil, nil)
	testassert.
		// 账号 2 也改为映射到不在定价列表的模型
		Type[*mockAccountRepoForPlatform](t, f.svc.accountRepo).accounts[1].Credentials = map[string]any{
		"model_mapping": map[string]any{"claude-fable-5-1": "claude-fable-5-1"},
	}

	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "", "claude-fable-5-1", nil, "", 0)
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
	require.ErrorContains(t, err, "channel pricing restriction")
	require.Nil(t, result)
	require.Equal(t, 0, f.concurrencyCache.acquireAccountCalls, "没有合规候选时不应尝试占用任何账号槽位")
}

func TestSelectAccountWithLoadAwareness_UpstreamRestrictionIgnoresStickyAccount(t *testing.T) {
	t.Parallel()

	f := newLoadAwareRestrictionFixture(t, true, map[string]int64{"sticky": 1}, nil)
	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "sticky", "claude-fable-5-1", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Account)
	require.Equal(t, int64(2), result.Account.ID, "粘性账号的上游模型不在定价列表时不得沿用粘性会话")
	require.Equal(t, int64(2), f.cache.sessionBindings["sticky"], "粘性会话应重新绑定到合规账号")
}

func TestSelectAccountWithLoadAwareness_UpstreamRestrictionFiltersRoutedAccounts(t *testing.T) {
	t.Parallel()

	f := newLoadAwareRestrictionFixture(t, true, nil, map[string][]int64{"claude-fable-5-1": {1}})
	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "", "claude-fable-5-1", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Account)
	require.Equal(t, int64(2), result.Account.ID, "模型路由指向的账号被渠道限制时应回退到合规账号")
}

func TestSelectAccountWithLoadAwareness_UpstreamRestrictionRoutedStickyAccountNotHonored(t *testing.T) {
	t.Parallel()

	f := newLoadAwareRestrictionFixture(t, true, map[string]int64{"sticky": 1}, map[string][]int64{"claude-fable-5-1": {1, 2}})
	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "sticky", "claude-fable-5-1", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Account)
	require.Equal(t, int64(2), result.Account.ID, "路由列表内的粘性账号被渠道限制时不得沿用")
}

func TestSelectAccountWithLoadAwareness_RestrictModelsDisabledKeepsPriorityOrder(t *testing.T) {
	t.Parallel()

	f := newLoadAwareRestrictionFixture(t, false, nil, nil)
	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "", "claude-fable-5-1", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Account)
	require.Equal(t, int64(1), result.Account.ID, "未开启限制时不应因定价列表过滤账号")
}

type streamSlotCache struct {
	*mockConcurrencyCache
	released []int64
}

func (c *streamSlotCache) ReleaseAccountSlot(_ context.Context, id int64, _ string) error {
	c.released = append(c.released, id)
	return nil
}

type streamSessionCache struct {
	SessionLimitCache
	registrations []int64
	rollbacks     []int64
}

func (s *streamSessionCache) RegisterSession(_ context.Context, id int64, _ string, _ int, _ time.Duration) (bool, SessionFinalizer, error) {
	s.registrations = append(s.registrations, id)
	return true, func(_ context.Context, served bool) error {
		if !served {
			s.rollbacks = append(s.rollbacks, id)
		}
		return nil
	}, nil
}

func TestStreamOnlyStaleSelectionReleasesAndRetries(t *testing.T) {
	f := newLoadAwareRestrictionFixture(t, false, nil, nil)
	accounts := f.svc.accountRepo.(*mockAccountRepoForPlatform).accounts
	sessions := &streamSessionCache{}
	f.svc.sessionLimitCache = sessions
	for i := range accounts {
		accounts[i].Type = AccountTypeOAuth
		accounts[i].Extra = map[string]any{"max_sessions": 1}
	}
	blocked := accounts[0]
	blocked.StreamOnly = true
	cache := &openAISnapshotCacheStub{snapshotAccounts: []*Account{&accounts[0], &accounts[1]}, accountsByID: map[int64]*Account{1: &blocked, 2: &accounts[1]}}
	f.svc.schedulerSnapshot = NewSchedulerSnapshotService(cache, nil, nil, nil, f.svc.cfg)
	slots := &streamSlotCache{mockConcurrencyCache: f.concurrencyCache}
	f.svc.concurrencyService = NewConcurrencyService(slots)
	ctx := WithRequestStreamMode(f.ctx, RequestStreamModeNonStream)
	excluded := map[int64]struct{}{99: {}}
	result, err := f.svc.SelectAccountWithLoadAwareness(ctx, &f.groupID, "session", "claude-fable-5-1", excluded, "", 0)
	require.NoError(t, err)
	require.True(t, result.Acquired)
	require.Equal(t, int64(2), result.Account.ID)
	require.Equal(t, []int64{1}, slots.released)
	result.ReleaseFunc()
	require.Equal(t, []int64{1, 2}, slots.released)
	require.Equal(t, []int64{2}, sessions.registrations, "never register a stale candidate")
	result.FinishSession(ctx, false)
	require.Equal(t, []int64{2}, sessions.rollbacks)
	require.Equal(t, map[int64]struct{}{99: {}}, excluded)
}

func TestStreamOnlyGatewayRoutedSticky(t *testing.T) {
	for _, tc := range []struct {
		mode RequestStreamMode
		want int64
	}{{RequestStreamModeNonStream, 2}, {RequestStreamModeStream, 1}, {RequestStreamModeUnknown, 1}} {
		f := newLoadAwareRestrictionFixture(t, false, map[string]int64{"sticky": 1}, map[string][]int64{"claude-fable-5-1": {1}})
		f.svc.accountRepo.(*mockAccountRepoForPlatform).accounts[0].StreamOnly = true
		result, err := f.svc.SelectAccountWithLoadAwareness(WithRequestStreamMode(f.ctx, tc.mode), &f.groupID, "sticky", "claude-fable-5-1", nil, "", 0)
		require.NoError(t, err)
		require.True(t, result.Acquired)
		result.ReleaseFunc()
		require.Equal(t, tc.want, result.Account.ID)
		require.Nil(t, result.WaitPlan)
	}
}

func TestGatewaySelectionSkipsPoolBeforeRoutedStickyWait(t *testing.T) {
	f := newLoadAwareRestrictionFixture(t, false, map[string]int64{"sticky": 1}, map[string][]int64{"claude-fable-5-1": {1}})
	repo := f.svc.accountRepo.(*mockAccountRepoForPlatform)
	repo.accounts[0].Extra = map[string]any{"upstream_pool_concurrency": nil}
	result, err := f.svc.SelectAccountWithLoadAwareness(f.ctx, &f.groupID, "sticky", "claude-fable-5-1", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, int64(2), result.Account.ID)
	require.Equal(t, int64(2), f.cache.sessionBindings["sticky"])
	require.Nil(t, result.WaitPlan)
	require.True(t, result.Acquired)
	result.ReleaseFunc()
}
