//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type capacityHTTPStub struct {
	HTTPUpstream
	read func(context.Context, []string) (map[string]UpstreamKeyCapacity, error)
}

func (r *capacityHTTPStub) ReadUpstreamKeyCapacity(ctx context.Context, ids []string) (map[string]UpstreamKeyCapacity, error) {
	return r.read(ctx, ids)
}
func capacityFixture(limit, used int64) UpstreamKeyCapacity {
	at := time.Now()
	remaining := limit - used
	if remaining < 0 {
		remaining = 0
	}
	e := UpstreamKeyCapacity{Version: 1, State: "available", Reason: "capacity_observed", Source: "redis", Revision: 1, ObservedAt: &at, Limit: &limit, InUse: &used, Remaining: &remaining}
	if remaining == 0 {
		e.State, e.Reason = "full", "capacity_full"
	}
	return e
}
func capacityAccount(id int64, key string) Account {
	return Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 2, GroupIDs: []int64{7}, Credentials: map[string]any{"api_key": key}}
}

func TestUpstreamKeyCapacityAliasesAndReadOnlyAnalysis(t *testing.T) {
	accounts := []Account{capacityAccount(1, "private-shared-fixture"), capacityAccount(2, "private-shared-fixture"), capacityAccount(3, "independent-fixture")}
	calls := 0
	svc := &OpenAIGatewayService{httpUpstream: &capacityHTTPStub{read: func(_ context.Context, ids []string) (map[string]UpstreamKeyCapacity, error) {
		calls++
		require.Len(t, ids, 2)
		out := map[string]UpstreamKeyCapacity{}
		for _, fp := range ids {
			out[fp] = capacityFixture(2, 1)
		}
		return out, nil
	}}}
	rows := svc.priorityUpstreamKeyCapacity(t.Context(), accounts)
	require.Equal(t, 1, calls)
	require.Equal(t, rows[1].Pool, rows[2].Pool)
	require.NotEqual(t, rows[1].Pool, rows[3].Pool)
	*rows[1].Remaining = 0
	require.EqualValues(t, 1, *rows[2].Remaining, "aliases must not share writable DTO pointers")
	analysis, err := ReadPriorityAnalysis(t.Context(), &analysisAccounts{accounts: accounts}, &analysisHistory{}, DefaultPrioritySchedulingConfig(), PriorityAnalysisQuery{GroupID: new(int64(7)), Model: "fixture", Minutes: 60}, svc.priorityUpstreamKeyCapacity)
	require.NoError(t, err)
	require.Len(t, analysis.Snapshot.Candidates, 3)
	require.Nil(t, analysis.Snapshot.SelectionObservation)
	for _, row := range analysis.Snapshot.Candidates {
		require.NotNil(t, row.UpstreamKeyCapacity)
		require.Nil(t, row.LoadPercent, "a Key observation does not invent account-local occupancy")
	}
	wire, err := json.Marshal(analysis)
	require.NoError(t, err)
	require.NotContains(t, string(wire), "private-shared-fixture")
	require.NotContains(t, string(wire), config.UpstreamKeyFingerprint("private-shared-fixture"))
}

func TestUpstreamKeyCapacityUnknownAndRouteIsolation(t *testing.T) {
	for _, scenario := range []string{"plain", "passthrough", "empty", "ambiguous", "oauth", "shadow", "grant", "managed", "copilot", "gateway", "bps", "unknown-read", "bad-row", "missing-row", "canceled"} {
		t.Run(scenario, func(t *testing.T) {
			a := capacityAccount(1, "fixture-key")
			calls := 0
			ctx := t.Context()
			switch scenario {
			case "passthrough":
				a.Extra = map[string]any{"openai_passthrough": true}
			case "empty":
				a.Credentials = nil
			case "ambiguous":
				a.Credentials["api_key"] = "fixture key"
			case "oauth":
				a.Type = AccountTypeOAuth
			case "shadow":
				a.ParentAccountID = new(int64(9))
			case "grant":
				a.AuthConnectionID = "grant"
			case "managed":
				a.Extra = map[string]any{"openai_connections_managed": true}
			case "copilot":
				a.Extra = map[string]any{"openai_copilot_sdk": true}
			case "gateway":
				a.gatewayProtocolSource = new(Account)
			case "bps":
				a.Type = AccountTypeOAuth
				a.Extra = map[string]any{"openai_excel_bps": true}
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			svc := &OpenAIGatewayService{httpUpstream: &capacityHTTPStub{read: func(ctx context.Context, ids []string) (map[string]UpstreamKeyCapacity, error) {
				calls++
				if scenario == "unknown-read" || ctx.Err() != nil {
					return nil, errors.New("fixture unavailable")
				}
				e := capacityFixture(1, 1)
				if scenario == "bad-row" {
					e.Remaining = new(int64(1))
				}
				if scenario == "missing-row" {
					return map[string]UpstreamKeyCapacity{}, nil
				}
				return map[string]UpstreamKeyCapacity{ids[0]: e}, nil
			}}}
			rows := svc.readUpstreamKeyCapacity(ctx, []Account{a})
			row := rows[1]
			reqCtx := context.WithValue(ctx, upstreamKeyCapacityContextKey{}, rows)
			if scenario == "plain" || scenario == "passthrough" {
				require.Equal(t, "full", row.capacity.State)
				require.Equal(t, "upstream_key_capacity", upstreamKeyCapacityVetoReason(reqCtx, &a))
				a.Credentials = map[string]any{"api_key": "different-key"}
				require.Empty(t, upstreamKeyCapacityVetoReason(reqCtx, &a))
				return
			}
			require.Equal(t, "unknown", row.capacity.State)
			require.Nil(t, row.capacity.Remaining)
			require.Empty(t, upstreamKeyCapacityVetoReason(reqCtx, &a))
			if scenario == "empty" || scenario == "ambiguous" || scenario == "oauth" || scenario == "shadow" || scenario == "grant" || scenario == "managed" || scenario == "copilot" || scenario == "gateway" || scenario == "bps" || scenario == "canceled" {
				require.Zero(t, calls)
			}
		})
	}
}

func TestUpstreamKeyCapacityMissingReaderRetainsAliasIdentity(t *testing.T) {
	accounts := []Account{capacityAccount(1, "shared-fixture"), capacityAccount(2, "shared-fixture"), capacityAccount(3, "independent-fixture")}
	rows := (&OpenAIGatewayService{}).readUpstreamKeyCapacity(t.Context(), accounts)
	require.Positive(t, rows[1].capacity.Pool)
	require.Equal(t, rows[1].capacity.Pool, rows[2].capacity.Pool)
	require.NotEqual(t, rows[1].capacity.Pool, rows[3].capacity.Pool)
	for _, row := range rows {
		require.Equal(t, "unknown", row.capacity.State)
		require.Equal(t, "read_unavailable", row.capacity.Reason)
		require.Nil(t, row.capacity.Remaining)
	}
}

func TestUpstreamKeyCapacityReadDeadlineAndDuplicateIdentity(t *testing.T) {
	a := capacityAccount(1, "fixture-key")
	calls := 0
	svc := &OpenAIGatewayService{httpUpstream: &capacityHTTPStub{read: func(ctx context.Context, _ []string) (map[string]UpstreamKeyCapacity, error) {
		calls++
		<-ctx.Done()
		return nil, ctx.Err()
	}}}
	at := time.Now()
	rows := svc.readUpstreamKeyCapacity(t.Context(), []Account{a})
	require.Less(t, time.Since(at), time.Second)
	require.Equal(t, "unknown", rows[1].capacity.State)
	require.Equal(t, 1, calls)
	require.Empty(t, svc.readUpstreamKeyCapacity(t.Context(), []Account{a, a}))
	require.Equal(t, 1, calls)
}

func TestUpstreamKeyCapacityNativeSelectionSkipsFullAliasesAndRecovers(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
	accounts := []Account{capacityAccount(1, "shared-fixture"), capacityAccount(2, "shared-fixture"), capacityAccount(3, "independent-fixture")}
	for i := range accounts {
		accounts[i].Priority = i
	}
	full := true
	queries := 0
	var acquired []int64
	cfg := newSchedulerTestOpenAIWSV2Config()
	cfg.Gateway.UpstreamKeyConcurrency = config.UpstreamKeyConcurrencyConfig{Revision: 1, Limits: map[string]int{config.UpstreamKeyFingerprint("shared-fixture"): 1}}
	svc := &OpenAIGatewayService{cfg: cfg, accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, rateLimitService: newOpenAIAdvancedSchedulerRateLimitService("true"), concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquiredIDs: &acquired}), httpUpstream: &capacityHTTPStub{read: func(_ context.Context, ids []string) (map[string]UpstreamKeyCapacity, error) {
		queries++
		out := map[string]UpstreamKeyCapacity{}
		for _, fp := range ids {
			used := int64(0)
			if full && fp == config.UpstreamKeyFingerprint("shared-fixture") {
				used = 1
			}
			out[fp] = capacityFixture(1, used)
		}
		return out, nil
	}}}
	priority := DefaultPrioritySchedulingConfig()
	priority.Enabled = true
	svc.settingService = priorityGateway(priority, &priorityReaderStub{}).settingService
	for _, want := range []int64{3, 1} {
		acquired = nil
		selected, _, err := svc.SelectAccountWithScheduler(t.Context(), new(int64(7)), "", "", "fixture", nil, OpenAIUpstreamTransportAny, false)
		require.NoError(t, err)
		require.NotNil(t, selected)
		require.Equal(t, want, selected.Account.ID)
		require.Equal(t, []int64{want}, acquired)
		if selected.ReleaseFunc != nil {
			selected.ReleaseFunc()
		}
		full = false
	}
	require.Equal(t, 2, queries)
}

func TestUpstreamKeyCapacityUnknownIsNotRoutingPermissionOrRejection(t *testing.T) {
	for _, state := range []string{"unknown", "full"} {
		t.Run(state, func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
			var acquired []int64
			cfg := newSchedulerTestOpenAIWSV2Config()
			cfg.Gateway.UpstreamKeyConcurrency = config.UpstreamKeyConcurrencyConfig{Revision: 1, Limits: map[string]int{config.UpstreamKeyFingerprint("fixture-key"): 1}}
			svc := &OpenAIGatewayService{cfg: cfg, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{capacityAccount(1, "fixture-key")}}, rateLimitService: newOpenAIAdvancedSchedulerRateLimitService("true"), concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquiredIDs: &acquired}), httpUpstream: &capacityHTTPStub{read: func(_ context.Context, ids []string) (map[string]UpstreamKeyCapacity, error) {
				if state == "unknown" {
					return nil, errors.New("fixture read failed")
				}
				return map[string]UpstreamKeyCapacity{ids[0]: capacityFixture(1, 1)}, nil
			}}}
			priority := DefaultPrioritySchedulingConfig()
			priority.Enabled = true
			svc.settingService = priorityGateway(priority, &priorityReaderStub{}).settingService
			selected, _, err := svc.SelectAccountWithScheduler(t.Context(), new(int64(7)), "", "", "fixture", nil, OpenAIUpstreamTransportAny, false)
			if state == "full" {
				require.ErrorContains(t, err, "upstream_key_capacity=1")
				require.Nil(t, selected)
				require.Empty(t, acquired)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, selected)
			require.Equal(t, []int64{1}, acquired, "read failure leaves original account selection in control, never grants a transport slot")
			if selected.ReleaseFunc != nil {
				selected.ReleaseFunc()
			}
		})
	}
}

func TestUpstreamKeyCapacityCandidateHydrationIsScopedAndReadOnly(t *testing.T) {
	for _, scenario := range []string{"complete", "wrong-group", "detail-error", "non-native", "disabled", "too-many"} {
		t.Run(scenario, func(t *testing.T) {
			a := capacityAccount(1, "")
			detail := capacityAccount(1, "fixture-key")
			cache := &schedulerBatchCacheStub{accounts: map[int64]*Account{1: &detail}}
			cfg := newSchedulerTestOpenAIWSV2Config()
			cfg.Gateway.UpstreamKeyConcurrency = config.UpstreamKeyConcurrencyConfig{Revision: 1, Limits: map[string]int{config.UpstreamKeyFingerprint("fixture-key"): 1}}
			req := OpenAIAccountScheduleRequest{GroupID: new(int64(7)), Platform: PlatformOpenAI, UseUpstreamTokenCost: true}
			accounts := []Account{a}
			switch scenario {
			case "wrong-group":
				detail.GroupIDs = []int64{8}
			case "detail-error":
				cache.err = errors.New("fixture unavailable")
			case "non-native":
				req.Platform = PlatformGrok
			case "disabled":
				cfg.Gateway.UpstreamKeyConcurrency = config.UpstreamKeyConcurrencyConfig{}
			case "too-many":
				accounts = make([]Account, 1001)
			}
			reads := 0
			svc := &OpenAIGatewayService{cfg: cfg, schedulerSnapshot: NewSchedulerSnapshotService(cache, nil, nil, nil, snapshotReaderConfig()), httpUpstream: &capacityHTTPStub{read: func(_ context.Context, ids []string) (map[string]UpstreamKeyCapacity, error) {
				reads++
				require.Equal(t, []string{config.UpstreamKeyFingerprint("fixture-key")}, ids)
				return map[string]UpstreamKeyCapacity{ids[0]: capacityFixture(1, 1)}, nil
			}}}
			defer svc.schedulerSnapshot.Stop()
			ctx, got := svc.withUpstreamKeyCapacity(t.Context(), accounts, req)
			if scenario == "complete" {
				require.Equal(t, "upstream_key_capacity", upstreamKeyCapacityVetoReason(ctx, &got[0]))
				require.Equal(t, 1, reads)
			} else {
				require.Empty(t, upstreamKeyCapacityVetoReason(ctx, &a))
				require.Zero(t, reads)
			}
			require.Empty(t, a.GetCredential("api_key"), "hydration must not mutate the cached candidate")
		})
	}
}
