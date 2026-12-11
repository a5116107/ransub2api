//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

const gatewayLineFailoverGroupID = int64(3232)

// The 429 fallback cooldown persists through SetRateLimited; the shared fake
// repo embeds a nil interface, so give it a no-op.
func (r *gatewayCacheAffinityAccountRepo) SetRateLimited(context.Context, int64, time.Time) error {
	return nil
}

// gatewayLineFailoverFixture drives the real Claude Messages handler over the
// load-aware path. Account 10 fails with the given mode; 11 and 12 answer.
type gatewayLineFailoverFixture struct {
	handler *GatewayHandler
	router  *gin.Engine
	group   *service.Group
	usage   chan *service.UsageLog
	mu      sync.Mutex
	ids     []int64
}

func (f *gatewayLineFailoverFixture) calls() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int64(nil), f.ids...)
}

func newGatewayLineFailoverFixture(t *testing.T, failMode string, enabled, profitVeto bool) *gatewayLineFailoverFixture {
	t.Helper()
	groupID := gatewayLineFailoverGroupID
	f := &gatewayLineFailoverFixture{usage: make(chan *service.UsageLog, 8)}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var accountID int64
		_, _ = fmt.Sscanf(r.Header.Get("X-Api-Key"), "fixture-key-%d", &accountID)
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		f.ids = append(f.ids, accountID)
		f.mu.Unlock()
		w.Header().Set("X-Oneapi-Request-Id", fmt.Sprintf("oneapi-attempt-%d", accountID))
		if accountID == 10 {
			switch failMode {
			case "5xx":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, `{"type":"error","error":{"type":"api_error","message":"fixture upstream unavailable"}}`)
			case "429":
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "30")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"fixture rate limited"}}`)
			case "conn-reset":
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					_ = conn.Close()
				}
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fixture\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-5\",\"content\":[],\"usage\":{\"input_tokens\":12,\"output_tokens\":0}}}\n\nevent: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"fixture answer\"}}\n\nevent: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	t.Cleanup(provider.Close)

	redisServer := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: redisServer.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = redisClient.Close() })
	cache := &gatewayCacheAffinitySessionCache{GatewayCache: repository.NewGatewayCache(redisClient)}

	group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive, RateMultiplier: 1,
		ProcurementSources: &domain.ProcurementSourceSnapshot{Version: 1, ProductGroupID: groupID, PolicyRevision: 4, GroupIDs: []int64{2, 3}, AccountIDs: []int64{10, 11, 12},
			AccountSourceGroups: map[int64][]int64{10: {2}, 11: {3}, 12: {2}}}}
	require.NoError(t, json.Unmarshal([]byte(`{"version":6,"revision":4,"min_rate":null,"max_rate":null,"sources":{"account_ids":null},"buckets":{"codes":null},"quality":"not_required","availability":"not_required","source_group_ids":[2,3]}`), &group.ProcurementPolicy))
	if profitVeto {
		// Ceiling 0.5*(1-0.1-0.1)=0.4: same-source 12 (0.6) is vetoed pre-call.
		group.RateMultiplier, group.ProfitControlEnabled, group.ProfitMinMargin, group.ProfitSafetyBuffer = .5, true, .1, .1
	}
	var accounts []*service.Account
	for _, a := range []struct {
		id   int64
		prio int
	}{{10, 0}, {11, 1}, {12, 5}} {
		rate := .1
		if profitVeto && a.id == 12 {
			rate = .6
		}
		accounts = append(accounts, &service.Account{
			ID: a.id, Name: "synthetic-line-failover", Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 10, Priority: a.prio, RateMultiplier: &rate,
			Credentials: map[string]any{"api_key": fmt.Sprintf("fixture-key-%d", a.id), "base_url": provider.URL},
			Extra:       map[string]any{"provider_binding": map[string]any{"site_type": "newapi"}},
			GroupIDs:    []int64{groupID}, AccountGroups: []service.AccountGroup{{AccountID: a.id, GroupID: groupID}},
		})
	}
	h, _, _ := newGatewayCacheAffinityHandler(t, cache, group, accounts, &openAIWSUsageHandlerUsageLogRepoStub{created: f.usage})
	h.maxAccountSwitches = 2
	// Production default (gateway.scheduling.load_batch_enabled=true); the
	// legacy non-batch branch is outside T3 line ordering.
	h.cfg.Gateway.Scheduling.LoadBatchEnabled = true
	if enabled {
		// handler and gateway service share this cfg pointer.
		h.cfg.Gateway.Scheduling.LineFailoverOrderGroupIDs = []int64{groupID}
	}
	f.handler, f.group = h, group
	f.router = gin.New()
	f.router.POST("/v1/messages", func(c *gin.Context) {
		apiKey := &service.APIKey{ID: 3233, UserID: 3234, GroupID: &groupID, Group: group, Status: service.StatusActive,
			User: &service.User{ID: 3234, Balance: 100, Concurrency: 10}}
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})
		h.Messages(c)
	})
	return f
}

func (f *gatewayLineFailoverFixture) send(t *testing.T, session string, pinned bool) *httptest.ResponseRecorder {
	t.Helper()
	metadata := service.FormatMetadataUserID(strings.Repeat("a", 64), "", session, "2.1.78")
	body := fmt.Sprintf(`{"model":"claude-sonnet-4-5","metadata":{"user_id":%q},"max_tokens":16,"stream":true,"messages":[{"role":"user","content":"synthetic-line-failover"}]}`, metadata)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "line-failover-fixture")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	req.Header.Set("X-Api-Key", "downstream-fixture")
	rec := httptest.NewRecorder()
	ctx := context.WithValue(req.Context(), ctxkey.Group, f.group)
	if pinned {
		ctx = context.WithValue(ctx, ctxkey.PinnedAPIKeyGroupID, f.group.ID)
	}
	f.router.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

// T3 acceptance (load-aware path): after a 5xx, 429 or dropped connection on
// account 10, same-source 12 is preferred over higher-priority 11 only when
// gateway.scheduling.line_failover_order_group_ids enables the product.
func TestGatewayMessagesLineFailoverSwitchesWithinSourceLine(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{"5xx", "429", "conn-reset"} {
		for _, tc := range []struct {
			enabled bool
			pin     bool
			want    []int64
		}{
			{enabled: true, want: []int64{10, 12}},
			{enabled: true, pin: true, want: []int64{10, 12}},
			{want: []int64{10, 11}},
		} {
			t.Run(fmt.Sprintf("%s/enabled=%t/pin=%t", mode, tc.enabled, tc.pin), func(t *testing.T) {
				f := newGatewayLineFailoverFixture(t, mode, tc.enabled, false)
				rec := f.send(t, "line-failover-"+mode, tc.pin)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Contains(t, rec.Body.String(), `"type":"message_stop"`)
				require.Equal(t, tc.want, f.calls())
				require.Len(t, f.usage, 1)
				usage := <-f.usage
				selectedAccount := tc.want[len(tc.want)-1]
				require.Equal(t, selectedAccount, usage.AccountID)
				require.NotNil(t, usage.UpstreamRequestID)
				require.Equal(t, fmt.Sprintf("oneapi-attempt-%d", selectedAccount), *usage.UpstreamRequestID)
				require.NotEqual(t, *usage.UpstreamRequestID, usage.RequestID)
				require.Equal(t, 12, usage.InputTokens)
				require.Equal(t, 2, usage.OutputTokens)
			})
		}
	}
}

// T3 acceptance: line ordering never bypasses the profit gate on this path.
func TestGatewayMessagesLineFailoverRespectsProfitVeto(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := newGatewayLineFailoverFixture(t, "5xx", true, true)
	rec := f.send(t, "line-failover-veto", false)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []int64{10, 11}, f.calls(), "vetoed same-source account must not reach upstream")
}

// T3 acceptance: the same-source replacement keeps the session binding.
func TestGatewayMessagesLineFailoverKeepsStickyWithinLine(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := newGatewayLineFailoverFixture(t, "5xx", true, false)
	for i := 0; i < 2; i++ {
		rec := f.send(t, "line-failover-sticky", false)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}
	require.Equal(t, []int64{10, 12, 12}, f.calls(), "second request must stay on the same-source replacement")
}
