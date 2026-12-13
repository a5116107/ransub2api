//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// lineFailoverUpstream fails account 10 and answers every other account.
type lineFailoverUpstream struct {
	service.HTTPUpstream
	mu   sync.Mutex
	ids  []int64
	fail func() (*http.Response, error)
}

func (u *lineFailoverUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	_, _ = io.Copy(io.Discard, req.Body)
	u.mu.Lock()
	u.ids = append(u.ids, accountID)
	u.mu.Unlock()
	if accountID == 10 {
		return u.fail()
	}
	return excelBPSCompleted(), nil
}

func (u *lineFailoverUpstream) calls() []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.ids...)
}

func newLineFailoverHandler(t *testing.T, upstream service.HTTPUpstream, enabled, profitVeto bool) *OpenAIGatewayHandler {
	t.Helper()
	groupID := int64(3131)
	repo := &initialAdmissionRepo{cache: &encryptedHTTPBindingCache{}}
	for _, a := range []struct {
		id   int64
		prio int
	}{{10, 0}, {11, 1}, {12, 5}} {
		// Non-pool API-key accounts switch immediately on 5xx/429/timeout. OpenAI
		// OAuth 429 first spends a same-account retry window (covered by
		// oauth429 gateway tests), which never reaches line failover ordering.
		repo.accounts = append(repo.accounts, service.Account{
			ID: a.id, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, GroupIDs: []int64{groupID}, Priority: a.prio, Concurrency: 1,
			Credentials: map[string]any{"api_key": fmt.Sprintf("sk-test-%d", a.id), "base_url": "https://api.openai.com"},
		})
	}
	group := &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, Hydrated: true,
		ProcurementSources: &domain.ProcurementSourceSnapshot{Version: 1, ProductGroupID: groupID, PolicyRevision: 4, GroupIDs: []int64{2, 3}, AccountIDs: []int64{10, 11, 12},
			AccountSourceGroups: map[int64][]int64{10: {2}, 11: {3}, 12: {2}}}}
	if profitVeto {
		// Admission ceiling is 0.5*(1-0.1-0.1)=0.4: same-source 12 costs 0.6 and
		// must be vetoed before any upstream call, so failover falls to 11.
		group.RateMultiplier, group.ProfitControlEnabled, group.ProfitMinMargin, group.ProfitSafetyBuffer = .5, true, .1, .1
		for i := range repo.accounts {
			rate := .1
			if repo.accounts[i].ID == 12 {
				rate = .6
			}
			repo.accounts[i].RateMultiplier = &rate
		}
	}
	require.NoError(t, json.Unmarshal([]byte(`{"version":6,"revision":4,"min_rate":null,"max_rate":null,"sources":{"account_ids":null},"buckets":{"codes":null},"quality":"not_required","availability":"not_required","source_group_ids":[2,3]}`), &group.ProcurementPolicy))

	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.OpenAIWS.LBTopK = 1
	if enabled {
		cfg.Gateway.OpenAIScheduler.LineFailoverOrderGroupIDs = []int64{groupID}
	}
	// The generic failover path acquires account slots during selection and
	// again per attempt, so give the stub enough grants for every switch.
	repo.slots = &helperConcurrencyCacheStub{accountSeq: slices.Repeat([]bool{true}, 32)}
	concurrency := service.NewConcurrencyService(repo.slots)
	accounts := make([]*service.Account, 0, len(repo.accounts))
	for i := range repo.accounts {
		accounts = append(accounts, &repo.accounts[i])
	}
	snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: accounts}, nil, repo, &fakeGroupRepo{group: group}, cfg)
	gw := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, repo.cache, cfg,
		snapshot, concurrency, nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil)
	ownOpenAIGatewayFixture(t, gw)
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	h := NewOpenAIGatewayHandler(gw, concurrency, billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	h.maxAccountSwitches = 2
	return h
}

// T3 acceptance: after a 5xx, 429 or transport timeout on account 10, the next
// attempt prefers same-source 12 over higher-priority 11 only when enabled.
func TestOpenAIResponsesLineFailoverSwitchesWithinSourceLine(t *testing.T) {
	gin.SetMode(gin.TestMode)
	enableGrokMediaValidationTestScheduler(t)
	failures := map[string]func() (*http.Response, error){
		"5xx": func() (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"error":{"code":"server_error","message":"fixture upstream unavailable"}}`))}, nil
		},
		"429":     func() (*http.Response, error) { return excelBPS429("30"), nil },
		"timeout": func() (*http.Response, error) { return nil, errors.New("dial tcp: i/o timeout") },
	}
	for name, fail := range failures {
		for _, tc := range []struct {
			enabled bool
			want    []int64
		}{{true, []int64{10, 12}}, {false, []int64{10, 11}}} {
			t.Run(fmt.Sprintf("%s/enabled=%t", name, tc.enabled), func(t *testing.T) {
				upstream := &lineFailoverUpstream{fail: fail}
				h := newLineFailoverHandler(t, upstream, tc.enabled, false)
				c, rec := newExcelBPSFailoverTestContext(context.Background(), false)
				h.Responses(c)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.True(t, slices.Equal(tc.want, upstream.calls()), "calls=%v want=%v", upstream.calls(), tc.want)
			})
		}
	}
}

// T3 acceptance: line ordering never bypasses the profit gate. Same-source 12
// is over the admission ceiling, so it is vetoed without an upstream call and
// the switch lands on 11.
func TestOpenAIResponsesLineFailoverRespectsProfitVeto(t *testing.T) {
	gin.SetMode(gin.TestMode)
	enableGrokMediaValidationTestScheduler(t)
	upstream := &lineFailoverUpstream{fail: func() (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"error":{"code":"server_error","message":"fixture upstream unavailable"}}`))}, nil
	}}
	h := newLineFailoverHandler(t, upstream, true, true)
	c, rec := newExcelBPSFailoverTestContext(context.Background(), false)
	h.Responses(c)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []int64{10, 11}, upstream.calls(), "vetoed same-source account must not reach upstream")
}

// T3 acceptance: the same-source replacement keeps the session. Without the
// sticky binding the second request would go to 10 or 11 by priority, not 12.
func TestOpenAIResponsesLineFailoverKeepsStickyWithinLine(t *testing.T) {
	gin.SetMode(gin.TestMode)
	enableGrokMediaValidationTestScheduler(t)
	upstream := &lineFailoverUpstream{fail: func() (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"error":{"code":"server_error","message":"fixture upstream unavailable"}}`))}, nil
	}}
	h := newLineFailoverHandler(t, upstream, true, false)
	for i := 0; i < 2; i++ {
		c, rec := newExcelBPSFailoverTestContext(context.Background(), false)
		c.Request.Header.Set("session_id", "line-failover-sticky-fixture")
		h.Responses(c)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}
	require.Equal(t, []int64{10, 12, 12}, upstream.calls(), "second request must stay on the same-source replacement")
}
