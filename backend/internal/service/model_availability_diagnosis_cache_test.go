//go:build unit

package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type countingModelAvailabilityRepo struct {
	*mockAccountRepoForPlatform
	calls       atomic.Int64
	err         error
	lookupGroup chan *int64
}

func (r *countingModelAvailabilityRepo) ListModelAvailabilityCandidates(
	ctx context.Context,
	groupID *int64,
	platforms []string,
	includeGrouped bool,
) ([]Account, error) {
	r.calls.Add(1)
	if r.lookupGroup != nil {
		r.lookupGroup <- groupID
	}
	if r.err != nil {
		return nil, r.err
	}
	return r.mockAccountRepoForPlatform.ListModelAvailabilityCandidates(ctx, groupID, platforms, includeGrouped)
}

func newCountingModelAvailabilityRepo() (*countingModelAvailabilityRepo, int64) {
	groupID := int64(42)
	return &countingModelAvailabilityRepo{
		mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
			accounts: []Account{
				{
					ID:          1,
					Platform:    PlatformOpenAI,
					Status:      StatusActive,
					Schedulable: true,
					AccountGroups: []AccountGroup{
						{GroupID: groupID},
					},
					Credentials: map[string]any{
						"model_mapping": map[string]any{"gpt-5": "gpt-5"},
					},
				},
			},
			accountsByID: map[int64]*Account{},
		},
	}, groupID
}

func TestOpenAIDiagnoseModelAvailabilityCachesRepeatedQueries(t *testing.T) {
	repo, groupID := newCountingModelAvailabilityRepo()
	svc := &OpenAIGatewayService{accountRepo: repo, cfg: testConfig()}
	ctx := context.Background()

	first := svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.True(t, first.HasAccountsInPool)
	require.False(t, first.HasModelSupport)

	for i := 0; i < 10; i++ {
		again := svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
		require.Equal(t, first, again)
	}
	require.Equal(t, int64(1), repo.calls.Load(), "repeated identical diagnoses must share one database query")
}

func TestOpenAIDiagnoseModelAvailabilityCacheSeparatesKeys(t *testing.T) {
	repo, groupID := newCountingModelAvailabilityRepo()
	svc := &OpenAIGatewayService{accountRepo: repo, cfg: testConfig()}
	ctx := context.Background()

	svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.Equal(t, int64(1), repo.calls.Load())

	// A different model must not reuse the cached result.
	svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.6-sol", PlatformOpenAI)
	require.Equal(t, int64(2), repo.calls.Load())

	// A different group must not reuse it either.
	otherGroupID := int64(43)
	svc.DiagnoseModelAvailabilityForPlatform(ctx, &otherGroupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.Equal(t, int64(3), repo.calls.Load())

	// A different OpenAI-compatible platform is a different candidate pool.
	svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformGrok)
	require.Equal(t, int64(4), repo.calls.Load())
}

func TestOpenAIDiagnoseModelAvailabilityCacheSingleflight(t *testing.T) {
	repo, groupID := newCountingModelAvailabilityRepo()
	svc := &OpenAIGatewayService{accountRepo: repo, cfg: testConfig()}
	ctx := context.Background()

	const workers = 32
	start := make(chan struct{})
	results := make([]ModelAvailabilityDiagnosis, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(index int) {
			defer wg.Done()
			<-start
			results[index] = svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
		}(i)
	}
	close(start)
	wg.Wait()

	require.Equal(t, int64(1), repo.calls.Load(), "concurrent identical diagnoses must collapse into one query")
	for _, result := range results {
		require.True(t, result.HasAccountsInPool)
		require.False(t, result.HasModelSupport)
	}
}

func TestOpenAIDiagnoseModelAvailabilityLookupFailureIsNotCached(t *testing.T) {
	repo, groupID := newCountingModelAvailabilityRepo()
	svc := &OpenAIGatewayService{accountRepo: repo, cfg: testConfig()}
	ctx := context.Background()

	repo.err = errors.New("accounts query failed")
	fallback := svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.True(t, fallback.HasAccountsInPool, "lookup failure must keep the caller on 503")
	require.True(t, fallback.HasModelSupport)
	require.False(t, fallback.Complete)
	require.Equal(t, int64(1), repo.calls.Load())

	repo.err = nil
	recovered := svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.True(t, recovered.HasAccountsInPool)
	require.False(t, recovered.HasModelSupport, "the next request must retry the database instead of reusing the failure")
	require.Equal(t, int64(2), repo.calls.Load())
}

func TestGatewayDiagnoseModelAvailabilityCachesAndSeparatesContexts(t *testing.T) {
	repo, groupID := newCountingModelAvailabilityRepo()
	svc := &GatewayService{accountRepo: repo, cfg: testConfig()}
	ctx := context.Background()

	svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	svc.DiagnoseModelAvailabilityForPlatform(ctx, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.Equal(t, int64(1), repo.calls.Load(), "generic gateway diagnoses must be cached too")

	// The generic support check reads request-scoped inputs; a different
	// thinking setting must not reuse the entry.
	withThinking := WithThinkingEnabled(ctx, true, false)
	svc.DiagnoseModelAvailabilityForPlatform(withThinking, &groupID, "gpt-5.1-codex-mini", PlatformOpenAI)
	require.Equal(t, int64(2), repo.calls.Load())
}

func TestModelAvailabilityDiagnosisCacheBoundsEntries(t *testing.T) {
	var cache modelAvailabilityDiagnosisCache
	now := time.Now()
	for i := 0; i < modelAvailabilityDiagnosisCacheMaxEntries+16; i++ {
		cache.set(strconv.Itoa(i), ModelAvailabilityDiagnosis{Complete: true}, now.Add(time.Duration(i)))
	}
	require.Len(t, cache.entries, modelAvailabilityDiagnosisCacheMaxEntries)
	require.NotContains(t, cache.entries, "15")
	require.Contains(t, cache.entries, "16")
	cache.set("new", ModelAvailabilityDiagnosis{Complete: true}, now.Add(defaultModelAvailabilityDiagnosisCacheTTL+time.Second))
	require.Len(t, cache.entries, 1)

	repo, group := newCountingModelAvailabilityRepo()
	svc := &OpenAIGatewayService{accountRepo: repo}
	longName := strings.Repeat("x", modelAvailabilityDiagnosisMaxKeyBytes+1)
	for range 2 {
		diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), &group, longName, PlatformOpenAI)
		require.True(t, diag.Complete)
		require.False(t, diag.HasModelSupport)
	}
	require.Equal(t, int64(2), repo.calls.Load())
	require.Empty(t, svc.modelAvailabilityDiagCache.entries)
}

func TestOpenAIDiagnoseModelAvailabilityCacheRefreshesAfterTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo, group := newCountingModelAvailabilityRepo()
		svc := &OpenAIGatewayService{accountRepo: repo}
		query := func() ModelAvailabilityDiagnosis {
			return svc.DiagnoseModelAvailabilityForPlatform(context.Background(), &group, "gpt-5.6-sol", PlatformOpenAI)
		}
		require.False(t, query().HasModelSupport)
		repo.accounts[0].Credentials = nil
		time.Sleep(defaultModelAvailabilityDiagnosisCacheTTL - time.Nanosecond)
		require.False(t, query().HasModelSupport)
		time.Sleep(time.Nanosecond)
		require.True(t, query().HasModelSupport)
		require.Equal(t, int64(2), repo.calls.Load())
	})
}

func TestModelAvailabilityDiagnosisSimpleModeKeepsRequestGroup(t *testing.T) {
	for _, generic := range []bool{false, true} {
		repo, denied := newCountingModelAvailabilityRepo()
		repo.accounts[0].AccountGroups[0].AllowedModels = []string{"other"}
		allowed := denied + 1
		cfg := &config.Config{RunMode: config.RunModeSimple}
		var svc ModelAvailabilityDiagnoser = &OpenAIGatewayService{accountRepo: repo, cfg: cfg}
		if generic {
			svc = &GatewayService{accountRepo: repo, cfg: cfg}
		}
		for range 2 {
			diag := svc.DiagnoseModelAvailabilityForPlatform(context.Background(), &denied, "gpt-5", PlatformOpenAI)
			require.True(t, diag.HasAccountsInPool)
			require.False(t, diag.HasModelSupport)
			diag = svc.DiagnoseModelAvailabilityForPlatform(context.Background(), &allowed, " gpt-5 ", PlatformOpenAI)
			require.True(t, diag.HasModelSupport)
		}
		require.Equal(t, int64(2), repo.calls.Load())
	}
}

func TestModelAvailabilityDiagnosisCompositeScope(t *testing.T) {
	for _, generic := range []bool{true, false} {
		repo, group := newCountingModelAvailabilityRepo()
		var svc ModelAvailabilityDiagnoser = &OpenAIGatewayService{accountRepo: repo}
		if generic {
			svc = &GatewayService{accountRepo: repo}
		}
		query := func(source, public string, thinking bool) bool {
			ctx := WithCompositeRouteDecision(context.Background(), CompositeRouteDecision{
				Matched: true, Source: source, PublicModel: public, UpstreamModel: "gpt-5",
			})
			if thinking {
				ctx = WithThinkingEnabled(ctx, true, false)
			}
			return svc.DiagnoseModelAvailabilityForPlatform(ctx, &group, "gpt-5", PlatformOpenAI).HasModelSupport
		}
		for range 2 {
			require.True(t, query(CompositeRouteSourceAccount, "gpt-5", true))
			require.False(t, query(CompositeRouteSourceAccount, "gpt-5;thinking=true", false), "%T must exclude non-owners", svc)
			require.True(t, query("route", "gpt-5;thinking=true", false))
		}
		require.Equal(t, int64(3), repo.calls.Load())
	}
}

func TestModelAvailabilityDiagnosisCacheInvalidSharedResult(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		err   error
	}{
		{"failed lookup", ModelAvailabilityDiagnosis{Complete: true}, errors.New("lookup failed")},
		{"unexpected type", "invalid", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var cache modelAvailabilityDiagnosisCache
				release := make(chan struct{})
				cache.sf.DoChan("model", func() (any, error) {
					<-release
					return tc.value, tc.err
				})
				calls := 0
				load := func() ModelAvailabilityDiagnosis {
					calls++
					return ModelAvailabilityDiagnosis{Complete: true}
				}
				result := make(chan ModelAvailabilityDiagnosis, 1)
				go func() { result <- cache.getOrLoad(t.Context(), "model", load) }()
				synctest.Wait()
				close(release)
				require.Equal(t, incompleteModelAvailabilityDiagnosis(), <-result)
				require.Zero(t, calls)
				require.True(t, cache.getOrLoad(t.Context(), "model", load).Complete)
				require.Equal(t, 1, calls)
			})
		})
	}
}

func TestModelAvailabilityDiagnosisCacheCanceledWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo, group := newCountingModelAvailabilityRepo()
		started, release := make(chan struct{}), make(chan struct{})
		repo.listPlatformFunc = func(ctx context.Context, _ string) ([]Account, error) {
			close(started)
			<-release
			return repo.accounts, ctx.Err()
		}
		svc := &GatewayService{accountRepo: repo}
		query := func(ctx context.Context) ModelAvailabilityDiagnosis {
			return svc.DiagnoseModelAvailabilityForPlatform(ctx, &group, "gpt-5", PlatformOpenAI)
		}
		first, second := make(chan ModelAvailabilityDiagnosis, 1), make(chan ModelAvailabilityDiagnosis, 1)
		go func() { first <- query(context.Background()) }()
		<-started
		ctx, cancel := context.WithCancel(context.Background())
		go func() { second <- query(ctx) }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		close(release)
		require.False(t, (<-second).Complete)
		require.True(t, (<-first).HasModelSupport)
		require.False(t, query(ctx).Complete)
		require.True(t, query(context.Background()).Complete)
		require.Equal(t, int64(1), repo.calls.Load())
	})
}

func TestModelAvailabilityDiagnosisCanceledLeader(t *testing.T) {
	for _, generic := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			repo, group := newCountingModelAvailabilityRepo()
			original := group
			repo.lookupGroup = make(chan *int64, 1)
			var svc ModelAvailabilityDiagnoser = &OpenAIGatewayService{accountRepo: repo}
			if generic {
				svc = &GatewayService{accountRepo: repo}
			}
			started, release := make(chan struct{}), make(chan struct{})
			repo.listPlatformFunc = func(ctx context.Context, _ string) ([]Account, error) {
				close(started)
				<-release
				return repo.accounts, nil
			}
			ctx, cancel := context.WithCancel(context.Background())
			result := make(chan ModelAvailabilityDiagnosis, 1)
			go func() { result <- svc.DiagnoseModelAvailabilityForPlatform(ctx, &group, "gpt-5", PlatformOpenAI) }()
			<-started
			cancel()
			canceled := <-result
			// A caller can reuse its group storage once the diagnosis returns.
			group++
			close(release)
			synctest.Wait()
			require.False(t, canceled.Complete)
			require.Equal(t, original, *(<-repo.lookupGroup))
			repo.listPlatformFunc = nil
			require.True(t, svc.DiagnoseModelAvailabilityForPlatform(context.Background(), &original, "gpt-5", PlatformOpenAI).Complete)
			require.Equal(t, int64(2), repo.calls.Load())
		})
	}
}

func TestModelAvailabilityDiagnosisCacheSeparatesPrimaryConstraint(t *testing.T) {
	for _, generic := range []bool{false, true} {
		for _, restrictedFirst := range []bool{false, true} {
			repo, id := newCountingModelAvailabilityRepo()
			// A stale query result outside the primary group must be rechecked.
			repo.listPlatformFunc = func(context.Context, string) ([]Account, error) {
				return []Account{issue1081RoutingAccount(5, id+1, 1)}, nil
			}
			var svc ModelAvailabilityDiagnoser = &OpenAIGatewayService{accountRepo: repo}
			if generic {
				svc = &GatewayService{accountRepo: repo}
			}
			for _, restricted := range []bool{restrictedFirst, !restrictedFirst, restrictedFirst} {
				ctx := context.Background()
				if restricted {
					ctx = WithAPIKeyGroupConstraint(ctx, &APIKey{primaryOnlyGroupID: id})
				}
				diag := svc.DiagnoseModelAvailabilityForPlatform(ctx, &id, issue1081RoutingModel, PlatformOpenAI)
				require.True(t, diag.Complete)
				require.Equal(t, !restricted, diag.HasAccountsInPool)
				require.Equal(t, !restricted, diag.HasModelSupport)
			}
			require.Equal(t, int64(2), repo.calls.Load())
		}
	}
}
