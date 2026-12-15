//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	gocache "github.com/patrickmn/go-cache"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyAccountRouting(t *testing.T) {
	base, group := issue1081RoutingContext(t, true, []int64{1})
	accounts := []Account{issue1081RoutingAccount(10, 1, 1), issue1081RoutingAccount(20, 1, 2), issue1081RoutingAccount(30, 1, 3)}
	for _, tc := range []struct {
		name    string
		allowed []int64
		exclude map[int64]struct{}
		want    int64
	}{
		{"default", nil, nil, 10},
		{"cleared", []int64{}, nil, 10},
		{"override sticky", []int64{30}, nil, 30},
		{"retry within selection", []int64{30, 20}, map[int64]struct{}{20: {}}, 30},
		{"exhausted", []int64{20, 30}, map[int64]struct{}{20: {}, 30: {}}, 0},
		{"deleted", []int64{99}, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := WithAPIKeyGroupConstraint(base, &APIKey{AllowedAccountIDs: tc.allowed})
			cfg := &config.Config{RunMode: config.RunModeSimple}
			cfg.Gateway.Scheduling.LoadBatchEnabled = true
			repo := newGroupAwareMockRepo(accounts)
			slots := &mockConcurrencyCache{}
			svc := &GatewayService{accountRepo: repo, groupRepo: &mockGroupRepoForGateway{groups: map[int64]*Group{1: group}}, cfg: cfg, cache: &mockGatewayCacheForPlatform{sessionBindings: map[string]int64{"sticky": 10}}, concurrencyService: NewConcurrencyService(slots)}
			selected, err := svc.SelectAccountWithLoadAwareness(ctx, &group.ID, "sticky", issue1081RoutingModel, tc.exclude, "", 0)
			if tc.want == 0 {
				require.Error(t, err)
				require.Nil(t, selected)
				require.Zero(t, slots.acquireAccountCalls)
			} else {
				require.NoError(t, err)
				require.NotNil(t, selected)
				if selected.ReleaseFunc != nil {
					selected.ReleaseFunc()
				}
				require.Equal(t, tc.want, selected.Account.ID)
			}
			acquired := []int64{}
			openai := &OpenAIGatewayService{accountRepo: schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}}, cache: &schedulerTestGatewayCache{sessionBindings: map[string]int64{"sticky": 10}}, cfg: cfg, concurrencyService: NewConcurrencyService(&schedulerTestConcurrencyCache{acquiredIDs: &acquired})}
			result, err := openai.SelectAccountWithLoadAwareness(ctx, &group.ID, "sticky", issue1081RoutingModel, tc.exclude)
			if tc.want == 0 {
				require.Error(t, err)
				require.Nil(t, result)
				require.Empty(t, acquired)
			} else {
				require.NoError(t, err)
				require.NotNil(t, result)
				if result.ReleaseFunc != nil {
					result.ReleaseFunc()
				}
				require.Equal(t, tc.want, result.Account.ID)
			}
		})
	}
}

func TestAPIKeyAccountScopeIntersectsGroup(t *testing.T) {
	ctx, _ := issue1081RoutingContext(t, false, []int64{1, 2})
	shared := []Account{issue1081RoutingAccount(10, 1, 1), issue1081RoutingAccount(20, 2, 2), issue1081RoutingAccount(30, 1, 3)}
	key := &APIKey{AllowedAccountIDs: []int64{30, 20}}
	ctx = WithAPIKeyGroupConstraint(ctx, key)
	require.Equal(t, []int64{30, 20}, key.AllowedAccountIDs)
	key.AllowedAccountIDs[0] = 10
	ctx = WithAPIKeyGroupConstraint(ctx, &APIKey{})
	filtered := filterAPIKeyGroupAccounts(ctx, shared)
	require.Len(t, filtered, 1)
	require.Equal(t, int64(30), filtered[0].ID)
	require.Equal(t, int64(10), shared[0].ID)
	require.Len(t, filterAPIKeyGroupAccounts(context.Background(), shared), 3)
}

func TestAPIKeyAccountScopeDiagnosisAndProbe(t *testing.T) {
	base, group := issue1081RoutingContext(t, true, []int64{1})
	accounts := []Account{issue1081RoutingAccount(10, 1, 1)}
	svc := &GatewayService{accountRepo: newGroupAwareMockRepo(accounts), cfg: &config.Config{RunMode: config.RunModeSimple}}
	for _, id := range []int64{10, 20, 10} {
		ctx := WithAPIKeyGroupConstraint(base, &APIKey{AllowedAccountIDs: []int64{id}})
		diag := svc.DiagnoseModelAvailabilityForPlatform(ctx, &group.ID, issue1081RoutingModel, PlatformOpenAI)
		require.Equal(t, id == 10, diag.HasAccountsInPool)
		probe, err := svc.ProbeAPIKeyGroup(ctx, group, issue1081RoutingModel, "token")
		require.NoError(t, err)
		require.Equal(t, id == 10, probe.Available)
	}
}

func TestAPIKeyAccountScopePreviousResponse(t *testing.T) {
	ctx := WithAPIKeyGroupConstraint(context.Background(), &APIKey{AllowedAccountIDs: []int64{20}})
	groupID := int64(1)
	accounts := []Account{issue1081RoutingAccount(10, 1, 1), issue1081RoutingAccount(20, 1, 2)}
	cache := &schedulerTestGatewayCache{}
	store := NewOpenAIWSStateStore(cache)
	require.NoError(t, store.BindResponseAccount(ctx, groupID, "resp_previous", 10, time.Hour))
	acquired := []int64{}
	svc := &OpenAIGatewayService{accountRepo: schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}}, cache: cache, cfg: &config.Config{RunMode: config.RunModeSimple}, openaiWSStateStore: store, concurrencyService: NewConcurrencyService(&schedulerTestConcurrencyCache{acquiredIDs: &acquired})}
	result, _, err := svc.SelectAccountWithSchedulerForCapability(ctx, &groupID, "resp_previous", "", issue1081RoutingModel, nil, OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityResponses, false, true, true)
	require.Error(t, err)
	require.Nil(t, result)
	require.Empty(t, acquired)
	owner, err := store.GetResponseAccount(ctx, groupID, "resp_previous")
	require.NoError(t, err)
	require.Equal(t, int64(10), owner)
}

func TestAPIKeyAccountScopeCatalogAndOwnership(t *testing.T) {
	base, group := issue1081RoutingContext(t, true, []int64{1})
	first, second := issue1081RoutingAccount(10, 1, 1), issue1081RoutingAccount(20, 1, 2)
	first.Credentials["model_mapping"] = map[string]any{"a": "one", "shared": "one"}
	second.Credentials["model_mapping"] = map[string]any{"b": "two", "shared": "two"}
	second.Platform = PlatformAnthropic
	repo := codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{group.ID: {first, second}}}
	svc := &GatewayService{accountRepo: repo, modelsListCache: gocache.New(time.Minute, 0)}
	for _, tc := range []struct {
		allowed  []int64
		models   []string
		platform string
	}{
		{nil, []string{"a", "b", "shared"}, ""},
		{[]int64{10}, []string{"a", "shared"}, PlatformOpenAI},
		{[]int64{20}, []string{"b", "shared"}, PlatformAnthropic},
		{[]int64{99}, []string{}, ""},
		{nil, []string{"a", "b", "shared"}, ""},
	} {
		ctx := WithAPIKeyGroupConstraint(base, &APIKey{AllowedAccountIDs: tc.allowed})
		models := svc.GetAvailableModels(ctx, &group.ID, "")
		require.NotNil(t, models, "an empty restricted pool must not advertise defaults")
		require.ElementsMatch(t, tc.models, models)
		owner, err := svc.resolveCompositeModelOwnership(ctx, group.ID, "shared")
		require.NoError(t, err)
		require.Equal(t, tc.platform, owner.TargetPlatform)
		require.Equal(t, tc.allowed == nil, owner.Ambiguous)
		require.Equal(t, tc.platform != "", owner.Matched)
		if tc.platform != "" {
			require.Equal(t, map[string]struct{}{tc.platform: {}}, svc.GetSchedulablePlatforms(ctx, &group.ID))
		}
	}
	ctx := WithAPIKeyGroupConstraint(base, &APIKey{AllowedAccountIDs: []int64{99}})
	visible, catalog, err := loadCodexGroupCatalogAccounts(ctx, repo, group.ID)
	require.NoError(t, err)
	require.Empty(t, visible)
	require.Empty(t, catalog)
	openai := &OpenAIGatewayService{}
	_, err = openai.FetchCodexModelsManifest(ctx, &first, "", "")
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
	_, err = openai.AdmitOpenAITurn(ctx, nil, &first, issue1081RoutingModel)
	var denied *OpenAITurnAdmissionError
	require.ErrorAs(t, err, &denied)
	require.Equal(t, "group_membership_changed", denied.Reason)
}

func TestAPIKeyAccountScopeDiagnosisKey(t *testing.T) {
	key := func(ids ...int64) string {
		ctx := WithAPIKeyGroupConstraint(context.Background(), &APIKey{AllowedAccountIDs: ids})
		return modelAvailabilityDiagnosisKey(ctx, PlatformOpenAI, issue1081RoutingModel, nil, nil, true)
	}
	require.Equal(t, key(1, 23), key(23, 1))
	require.NotEqual(t, key(1, 23), key(12, 3))
	require.NotEqual(t, key(1), key())
	ids := make([]int64, 200)
	for i := range ids {
		ids[i] = 1_000_000_000_000 + int64(i)
	}
	require.Empty(t, key(ids...), "oversize identity must skip caching rather than truncate the selection")
}
