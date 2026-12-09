package service

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
)

func lineFailoverCandidates(ids ...int64) []openAIAccountCandidateScore {
	out := make([]openAIAccountCandidateScore, 0, len(ids))
	for _, id := range ids {
		out = append(out, openAIAccountCandidateScore{account: &Account{ID: id}})
	}
	return out
}

func lineFailoverIDs(order []openAIAccountCandidateScore) []int64 {
	ids := make([]int64, 0, len(order))
	for _, c := range order {
		if c.account == nil {
			ids = append(ids, 0)
			continue
		}
		ids = append(ids, c.account.ID)
	}
	return ids
}

// T3 observation: a degraded same-source account loses line priority but stays
// a candidate; healthy same-source accounts keep it.
func TestBuildOpenAISelectionOrderDemotesDegradedSameSource(t *testing.T) {
	for name, tc := range map[string]struct {
		failures int
		want     []int64
	}{
		"healthy":     {failures: 2, want: []int64{12, 13, 11}},
		"12 degraded": {failures: 4, want: []int64{13, 11, 12}},
	} {
		t.Run(name, func(t *testing.T) {
			stats := newOpenAIAccountRuntimeStats()
			for i := 0; i < tc.failures; i++ {
				stats.report(12, false, nil)
			}
			scheduler := &defaultOpenAIAccountScheduler{stats: stats}
			req := OpenAIAccountScheduleRequest{lineFailoverOrder: &openAILineFailoverOrder{
				previousGroups: []int64{2},
				accountGroups:  map[int64][]int64{11: {3}, 12: {2}, 13: {2}},
			}}
			got := lineFailoverIDs(scheduler.buildOpenAISelectionOrder(req, openAIAccountLoadPlan{
				candidates: []openAIAccountCandidateScore{
					{account: &Account{ID: 11}, loadInfo: &AccountLoadInfo{}, score: 3},
					{account: &Account{ID: 12}, loadInfo: &AccountLoadInfo{}, score: 2},
					{account: &Account{ID: 13}, loadInfo: &AccountLoadInfo{}, score: 1},
				},
				topK:                    1,
				includeOverflowFallback: true,
			}))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("order = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOpenAILineFailoverOrderApplyStablePartition(t *testing.T) {
	o := &openAILineFailoverOrder{
		previousGroups: []int64{10, 20},
		accountGroups: map[int64][]int64{
			1: {10},
			2: {30},
			3: {5, 20},
			4: {30},
			5: {10},
		},
	}
	in := lineFailoverCandidates(2, 1, 4, 3, 6, 5)
	in = append(in, openAIAccountCandidateScore{})
	got := lineFailoverIDs(o.apply(in))
	want := []int64{1, 3, 5, 2, 4, 6, 0}
	if !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestOpenAILineFailoverOrderApplyNoop(t *testing.T) {
	o := &openAILineFailoverOrder{previousGroups: []int64{10}, accountGroups: map[int64][]int64{1: {10}, 2: {10}}}
	cases := map[string]struct {
		order *openAILineFailoverOrder
		in    []int64
	}{
		"nil order": {nil, []int64{3, 1, 2}},
		"single":    {o, []int64{1}},
		"all same":  {o, []int64{2, 1}},
		"none same": {o, []int64{4, 3}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := lineFailoverIDs(tc.order.apply(lineFailoverCandidates(tc.in...)))
			if !slices.Equal(got, tc.in) {
				t.Fatalf("order = %v, want unchanged %v", got, tc.in)
			}
		})
	}
}

func TestOpenAILineFailoverOrderEnabledGate(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.LineFailoverOrderGroupIDs = []int64{7}
	svc := &OpenAIGatewayService{cfg: cfg}
	listed, unlisted := int64(7), int64(8)
	cases := []struct {
		name     string
		svc      *OpenAIGatewayService
		group    *int64
		platform string
		image    OpenAIImagesCapability
		want     bool
	}{
		{"listed openai", svc, &listed, PlatformOpenAI, "", true},
		{"listed qwen", svc, &listed, PlatformQwen, "", true},
		{"unlisted", svc, &unlisted, PlatformOpenAI, "", false},
		{"nil group", svc, nil, PlatformOpenAI, "", false},
		{"other platform", svc, &listed, PlatformAnthropic, "", false},
		{"image request", svc, &listed, PlatformOpenAI, OpenAIImagesCapability("image"), false},
		{"nil cfg", &OpenAIGatewayService{}, &listed, PlatformOpenAI, "", false},
		{"empty list", &OpenAIGatewayService{cfg: &config.Config{}}, &listed, PlatformOpenAI, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.svc.lineFailoverOrderEnabled(tc.group, tc.platform, tc.image); got != tc.want {
				t.Fatalf("enabled = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOpenAILineFailoverResolveDisabledOrNoPrevious(t *testing.T) {
	listed := int64(7)
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.LineFailoverOrderGroupIDs = []int64{7}
	svc := &OpenAIGatewayService{cfg: cfg}
	if got := svc.resolveLineFailoverOrder(context.Background(), &listed, PlatformOpenAI, ""); got != nil {
		t.Fatalf("without previous account: got %+v, want nil", got)
	}
	off := &OpenAIGatewayService{cfg: &config.Config{}}
	ctx := WithLineFailoverPreviousAccount(context.Background(), 1)
	if got := off.resolveLineFailoverOrder(ctx, &listed, PlatformOpenAI, ""); got != nil {
		t.Fatalf("switch off: got %+v, want nil", got)
	}
}

func TestLineFailoverPreviousAccountContext(t *testing.T) {
	if got := lineFailoverPreviousAccountFromContext(context.Background()); got != 0 {
		t.Fatalf("empty ctx = %d", got)
	}
	ctx := WithLineFailoverPreviousAccount(context.Background(), 42)
	if got := lineFailoverPreviousAccountFromContext(ctx); got != 42 {
		t.Fatalf("ctx = %d, want 42", got)
	}
	ctx = WithLineFailoverPreviousAccount(ctx, 0)
	if got := lineFailoverPreviousAccountFromContext(ctx); got != 0 {
		t.Fatalf("cleared ctx = %d, want 0", got)
	}
}

func lineFailoverResolveService(t *testing.T, sources *domain.ProcurementSourceSnapshot, cache SchedulerCache, group *Group) *OpenAIGatewayService {
	t.Helper()
	if group == nil {
		group = &Group{ID: 7, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true}
	}
	group.ProcurementSources = sources
	if err := json.Unmarshal([]byte(`{"version":6,"revision":4,"min_rate":null,"max_rate":null,"sources":{"account_ids":null},"buckets":{"codes":null},"quality":"not_required","availability":"not_required","source_group_ids":[2,3]}`), &group.ProcurementPolicy); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.LineFailoverOrderGroupIDs = []int64{7}
	cfg.Gateway.OpenAIWS.LBTopK = 1
	return &OpenAIGatewayService{cfg: cfg, schedulerSnapshot: NewSchedulerSnapshotService(cache, nil, nil, profitControlGroupRepo{group: group}, nil)}
}

func TestOpenAILineFailoverResolveFromSnapshot(t *testing.T) {
	groupID := int64(7)
	valid := func() *domain.ProcurementSourceSnapshot {
		return &domain.ProcurementSourceSnapshot{Version: 1, ProductGroupID: 7, PolicyRevision: 4, GroupIDs: []int64{2, 3}, AccountIDs: []int64{10, 11, 12},
			AccountSourceGroups: map[int64][]int64{10: {2}, 11: {3}, 12: {2, 3}}}
	}
	ctx := WithLineFailoverPreviousAccount(context.Background(), 10)

	o := lineFailoverResolveService(t, valid(), nil, nil).resolveLineFailoverOrder(ctx, &groupID, PlatformOpenAI, "")
	if o == nil {
		t.Fatal("valid snapshot: want order, got nil")
	}
	if got, want := lineFailoverIDs(o.apply(lineFailoverCandidates(11, 12, 99, 10))), []int64{12, 10, 11, 99}; !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}

	unknown := WithLineFailoverPreviousAccount(context.Background(), 99)
	if got := lineFailoverResolveService(t, valid(), nil, nil).resolveLineFailoverOrder(unknown, &groupID, PlatformOpenAI, ""); got != nil {
		t.Fatalf("unmapped previous account: got %+v, want nil", got)
	}
	broken := valid()
	broken.AccountSourceGroups[10] = []int64{9}
	if got := lineFailoverResolveService(t, broken, nil, nil).resolveLineFailoverOrder(ctx, &groupID, PlatformOpenAI, ""); got != nil {
		t.Fatalf("invalid map: got %+v, want nil", got)
	}
	legacy := valid()
	legacy.AccountSourceGroups = nil
	if got := lineFailoverResolveService(t, legacy, nil, nil).resolveLineFailoverOrder(ctx, &groupID, PlatformOpenAI, ""); got != nil {
		t.Fatalf("missing map: got %+v, want nil", got)
	}
}

func TestOpenAILineFailoverSelectPrefersSameSourceAfterFailure(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()

	newAccount := func(id int64, priority int) Account {
		return Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: priority, GroupIDs: []int64{7}}
	}
	accounts := []Account{newAccount(10, 0), newAccount(11, 0), newAccount(12, 5)}
	sources := &domain.ProcurementSourceSnapshot{Version: 1, ProductGroupID: 7, PolicyRevision: 4, GroupIDs: []int64{2, 3}, AccountIDs: []int64{10, 11, 12},
		AccountSourceGroups: map[int64][]int64{10: {2}, 11: {3}, 12: {2}}}
	groupID := int64(7)
	failed := map[int64]struct{}{10: {}}
	ctx := WithLineFailoverPreviousAccount(context.Background(), 10)

	for _, tc := range []struct {
		name    string
		enabled bool
		want    int64
	}{{"line order on", true, 12}, {"line order off", false, 11}} {
		t.Run(tc.name, func(t *testing.T) {
			snap := &openAISnapshotCacheStub{accountsByID: map[int64]*Account{}}
			for i := range accounts {
				a := accounts[i]
				snap.snapshotAccounts = append(snap.snapshotAccounts, &a)
				snap.accountsByID[a.ID] = &a
			}
			svc := lineFailoverResolveService(t, sources, snap, nil)
			if !tc.enabled {
				svc.cfg.Gateway.OpenAIScheduler.LineFailoverOrderGroupIDs = nil
			}
			svc.accountRepo = schedulerTestOpenAIAccountRepo{accounts: accounts}
			svc.cache = &schedulerTestGatewayCache{}
			svc.rateLimitService = newOpenAIAdvancedSchedulerRateLimitService("true")
			svc.concurrencyService = NewConcurrencyService(schedulerTestConcurrencyCache{})
			selection, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", "", "gpt-test", failed, OpenAIUpstreamTransportAny, false)
			if err != nil {
				t.Fatal(err)
			}
			if selection.Account.ID != tc.want {
				t.Fatalf("selected %d, want %d", selection.Account.ID, tc.want)
			}
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
		})
	}
}

func TestOpenAILineFailoverSelectHonorsProfitVeto(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()

	newAccount := func(id int64, priority int, rate float64) Account {
		a := Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: priority, GroupIDs: []int64{7}}
		profitControlTestAccountWithRate(&a, rate)
		return a
	}
	accounts := []Account{newAccount(10, 0, 0.1), newAccount(11, 5, 0.1), newAccount(12, 0, 0.9)}
	sources := &domain.ProcurementSourceSnapshot{Version: 1, ProductGroupID: 7, PolicyRevision: 4, GroupIDs: []int64{2, 3}, AccountIDs: []int64{10, 11, 12},
		AccountSourceGroups: map[int64][]int64{10: {2}, 11: {3}, 12: {2}}}
	groupID := int64(7)
	ctx := WithLineFailoverPreviousAccount(profitControlTestCtx(profitControlTestGroup(7, 0.5, 0)), 10)

	snap := &openAISnapshotCacheStub{accountsByID: map[int64]*Account{}}
	for i := range accounts {
		a := accounts[i]
		snap.snapshotAccounts = append(snap.snapshotAccounts, &a)
		snap.accountsByID[a.ID] = &a
	}
	svc := lineFailoverResolveService(t, sources, snap, profitControlTestGroup(7, 0.5, 0))
	svc.accountRepo = schedulerTestOpenAIAccountRepo{accounts: accounts}
	svc.cache = &schedulerTestGatewayCache{}
	svc.rateLimitService = newOpenAIAdvancedSchedulerRateLimitService("true")
	svc.concurrencyService = NewConcurrencyService(schedulerTestConcurrencyCache{})

	selection, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", "", "gpt-test", map[int64]struct{}{10: {}}, OpenAIUpstreamTransportAny, false)
	if err != nil {
		t.Fatal(err)
	}
	if selection.Account.ID != 11 {
		t.Fatalf("selected %d, want 11 (same-source 12 must stay vetoed)", selection.Account.ID)
	}
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}

func TestLineFailoverPartitionLoadsAndAccounts(t *testing.T) {
	o := &openAILineFailoverOrder{previousGroups: []int64{2}, accountGroups: map[int64][]int64{11: {3}, 12: {2}, 13: {2}}}
	acc := func(id int64) *Account { return &Account{ID: id} }
	loads := []accountWithLoad{{account: acc(11)}, {account: acc(12)}, {account: acc(13)}}
	phases := o.partitionLoads(loads)
	if len(phases) != 2 || len(phases[0]) != 2 || phases[0][0].account.ID != 12 || phases[0][1].account.ID != 13 || phases[1][0].account.ID != 11 {
		t.Fatalf("unexpected phases: %+v", phases)
	}
	got := o.partitionAccounts([]*Account{acc(11), acc(12), acc(13)})
	if got[0].ID != 12 || got[1].ID != 13 || got[2].ID != 11 {
		t.Fatalf("unexpected order: %d %d %d", got[0].ID, got[1].ID, got[2].ID)
	}
}

func TestLineFailoverPartitionNilKeepsOrder(t *testing.T) {
	var o *openAILineFailoverOrder
	loads := []accountWithLoad{{account: &Account{ID: 1}}, {account: &Account{ID: 2}}}
	if phases := o.partitionLoads(loads); len(phases) != 1 || len(phases[0]) != 2 {
		t.Fatalf("nil order must keep one phase: %+v", phases)
	}
	accs := []*Account{{ID: 1}, {ID: 2}}
	if got := o.partitionAccounts(accs); got[0].ID != 1 || got[1].ID != 2 {
		t.Fatalf("nil order must keep order")
	}
}
