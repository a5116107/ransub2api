//go:build unit

package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type countingGatewaySchedulerCache struct {
	*fakeSchedulerCache
	snapshotCalls atomic.Int64
	restrict      atomic.Bool
}

func (c *countingGatewaySchedulerCache) GetSnapshot(ctx context.Context, bucket service.SchedulerBucket) ([]*service.Account, bool, error) {
	c.snapshotCalls.Add(1)
	if c.restrict.Load() {
		account := *c.accounts[0]
		account.StreamOnly = true
		return []*service.Account{&account}, true, nil
	}
	return c.fakeSchedulerCache.GetSnapshot(ctx, bucket)
}

func TestGatewayHandlerPreCancelledCompatibleRequestsDoNotSelectAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	groupID := int64(9100)
	group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive}
	account := &service.Account{
		ID: 9101, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		AccountGroups: []service.AccountGroup{{AccountID: 9101, GroupID: groupID}},
	}
	schedulerCache := &countingGatewaySchedulerCache{fakeSchedulerCache: &fakeSchedulerCache{accounts: []*service.Account{account}}}
	groupRepo := &fakeGroupRepo{group: group}
	schedulerSnapshot := service.NewSchedulerSnapshotService(schedulerCache, nil, nil, groupRepo, nil)
	gatewayService := service.NewGatewayService(
		nil, groupRepo, nil, nil, nil, nil, nil, nil, nil,
		schedulerSnapshot, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billingCacheService := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheService.Stop)
	h := &GatewayHandler{
		gatewayService:      gatewayService,
		billingCacheService: billingCacheService,
		concurrencyHelper:   NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0),
		maxAccountSwitches:  1,
		cfg:                 cfg,
	}
	apiKey := &service.APIKey{
		ID: 9102, UserID: 9103, GroupID: &groupID, Group: group, Status: service.StatusActive,
		User: &service.User{ID: 9103, Concurrency: 10, Balance: 100},
	}

	tests := []struct {
		name string
		path string
		body string
		call func(*gin.Context)
	}{
		{
			name: "responses", path: "/v1/responses", body: `{"model":"claude-test","input":"hello","stream":false}`,
			call: h.Responses,
		},
		{
			name: "chat completions", path: "/v1/chat/completions", body: `{"model":"claude-test","messages":[{"role":"user","content":"hello"}],"stream":false}`,
			call: h.ChatCompletions,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			schedulerCache.snapshotCalls.Store(0)
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			ctx = context.WithValue(ctx, ctxkey.Group, group)
			req := httptest.NewRequest(http.MethodPost, tt.path, bytes.NewBufferString(tt.body)).WithContext(ctx)
			req.Header.Set("Content-Type", "application/json")
			c.Request = req
			c.Set(string(middleware.ContextKeyAPIKey), apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})

			tt.call(c)

			require.Zero(t, schedulerCache.snapshotCalls.Load(), "a cancelled request must stop before the account selector")
			_, selected := c.Get(opsAccountIDKey)
			require.False(t, selected)
			require.Equal(t, statusClientClosedRequest, c.Writer.Status(), "an uncommitted cancelled request is marked 499")
			require.Zero(t, recorder.Body.Len())
		})
	}
}

type pendingGatewaySession struct {
	service.SessionLimitCache
	registered, rolledBack int
}

func (s *pendingGatewaySession) RegisterSession(_ context.Context, _ int64, _ string, _ int, _ time.Duration) (bool, service.SessionFinalizer, error) {
	s.registered++
	return true, func(ctx context.Context, served bool) error {
		if !served && ctx.Err() == nil {
			s.rolledBack++
		}
		return nil
	}, nil
}

type pendingGatewaySlots struct {
	fakeConcurrencyCache
	full bool
}

func (*pendingGatewaySlots) AcquireAccountSlot(context.Context, int64, int, string) (bool, error) {
	return false, nil
}
func (s *pendingGatewaySlots) IncrementAccountWaitCount(context.Context, int64, int) (bool, error) {
	return !s.full, nil
}

func TestStreamOnlyPendingSessionHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	group := &service.Group{ID: 9100, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive}
	apiKey := &service.APIKey{ID: 9102, UserID: 9103, GroupID: &group.ID, Group: group, Status: service.StatusActive, User: &service.User{ID: 9103, Concurrency: 10, Balance: 100}}
	account := &service.Account{ID: 1, Platform: group.Platform, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Concurrency: 1, Extra: map[string]any{"max_sessions": 1}, AccountGroups: []service.AccountGroup{{AccountID: 1, GroupID: group.ID}}}
	groups := &fakeGroupRepo{group: group}
	snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: []*service.Account{account}}, nil, nil, groups, nil)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.Scheduling.FallbackWaitTimeout = 100 * time.Millisecond
	cfg.Gateway.Scheduling.FallbackMaxWaiting = 2
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	const messages = `{"model":"claude-test","messages":[{"role":"user","content":"hello"}],"stream":false}`
	for _, tc := range []struct {
		name, path, body string
		call             func(*GatewayHandler, *gin.Context)
		restrictAt       int
		full             bool
	}{
		{"queue_full", "/v1/messages", messages, (*GatewayHandler).Messages, 99, true},
		{"timeout", "/v1/messages", messages, (*GatewayHandler).Messages, 99, false},
		{"messages", "/v1/messages", messages, (*GatewayHandler).Messages, 2, false},
		{"chat", "/v1/chat/completions", messages, (*GatewayHandler).ChatCompletions, 2, false},
		{"responses", "/v1/responses", `{"model":"claude-test","input":"hello","stream":false}`, (*GatewayHandler).Responses, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessions := &pendingGatewaySession{}
			authority := &streamWaitAuthority{restrictAt: tc.restrictAt}
			concurrency := service.ProvideConcurrencyService(&pendingGatewaySlots{full: tc.full}, authority, &config.Config{Runtime: config.RuntimeConfig{Role: config.RuntimeRoleGateway}}, nil)
			t.Cleanup(concurrency.StopAPIKeyQueue)
			gateway := service.NewGatewayService(nil, groups, nil, nil, nil, nil, nil, nil, cfg, snapshot, concurrency, nil, nil, billing, nil, nil, nil, nil, sessions, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			h := &GatewayHandler{gatewayService: gateway, billingCacheService: billing, concurrencyHelper: NewConcurrencyHelper(concurrency, SSEPingFormatClaude, 0), maxAccountSwitches: 1, cfg: cfg}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			ctx := service.WithRequestStreamMode(context.WithValue(t.Context(), ctxkey.Group, group), service.RequestStreamModeNonStream)
			c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, tc.path, bytes.NewBufferString(tc.body))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})
			tc.call(h, c)
			require.Equal(t, 1, sessions.registered, w.Body.String())
			require.Equal(t, 1, sessions.rolledBack)
			if tc.restrictAt == 2 {
				require.GreaterOrEqual(t, authority.reads, 2)
				require.True(t, isOpsRoutingCapacityLimited(c))
				require.Contains(t, w.Body.String(), profitVetoExhaustedMessage)
				require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
			} else {
				require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
			}
		})
	}
}

// After the first 503 the only account becomes stream-only. Clearing an
// already empty exclusion set must not start another backoff cycle.
func TestStreamOnlyAfter503StopsEmptyRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	group := &service.Group{ID: 9100, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive}
	groups := &fakeGroupRepo{group: group}
	account := &service.Account{ID: 1, Platform: group.Platform, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 1, Credentials: map[string]any{"api_key": "fixture"}, AccountGroups: []service.AccountGroup{{AccountID: 1, GroupID: group.ID}}}
	cache := &countingGatewaySchedulerCache{fakeSchedulerCache: &fakeSchedulerCache{accounts: []*service.Account{account}}}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cache.restrict.Store(true)
		w.Header().Set("Retry-After", "17")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"type":"api_error","message":"temporarily unavailable"}}`))
	}))
	t.Cleanup(provider.Close)
	target, err := url.Parse(provider.URL)
	require.NoError(t, err)
	upstream := &loopbackAccountHTTPUpstream{client: provider.Client(), target: target}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	snapshot := service.NewSchedulerSnapshotService(cache, nil, nil, groups, nil)
	rateLimits := service.NewRateLimitService(&anthropic413AccountRepo{}, nil, cfg, nil, nil)
	gateway := service.NewGatewayService(nil, groups, nil, nil, nil, nil, nil, nil, cfg, snapshot, nil, nil, rateLimits, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	h := &GatewayHandler{gatewayService: gateway, billingCacheService: billing, cfg: cfg, maxAccountSwitches: 1, concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0)}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	ctx, cancel := context.WithTimeout(t.Context(), 3*singleAccountBackoffDelay)
	defer cancel()
	ctx = service.WithRequestStreamMode(context.WithValue(ctx, ctxkey.Group, group), service.RequestStreamModeNonStream)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", bytes.NewBufferString(`{"model":"claude-sonnet-4-5","max_tokens":16,"stream":false,"messages":[{"role":"user","content":"hello"}]}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 9102, UserID: 9103, GroupID: &group.ID, Group: group, Status: service.StatusActive, User: &service.User{ID: 9103, Concurrency: 10, Balance: 100}})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9103, Concurrency: 10})
	h.Messages(c)
	require.NoError(t, ctx.Err())
	require.Equal(t, []int64{1}, upstream.accounts)
	require.GreaterOrEqual(t, cache.snapshotCalls.Load(), int64(3))
	require.Equal(t, http.StatusBadGateway, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "upstream_error")
	require.Equal(t, "17", w.Header().Get("Retry-After"))
}
