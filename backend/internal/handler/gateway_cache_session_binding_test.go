//go:build unit

package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type gatewayCacheAffinitySessionCache struct {
	service.GatewayCache
	mu           sync.Mutex
	failNextRead bool
	failNextSwap bool
	swaps        []service.SessionAccountBindingSwap
}

func (c *gatewayCacheAffinitySessionCache) GetSessionAccountID(ctx context.Context, groupID int64, sessionHash string) (int64, error) {
	c.mu.Lock()
	fail := c.failNextRead
	c.failNextRead = false
	c.mu.Unlock()
	if fail {
		return 0, errors.New("synthetic initial sticky read failure")
	}
	return c.GatewayCache.GetSessionAccountID(ctx, groupID, sessionHash)
}

func (c *gatewayCacheAffinitySessionCache) CompareAndSwapSessionAccountID(ctx context.Context, groupID int64, swap service.SessionAccountBindingSwap) (bool, error) {
	c.mu.Lock()
	c.swaps = append(c.swaps, swap)
	fail := c.failNextSwap
	c.failNextSwap = false
	c.mu.Unlock()
	if fail {
		return false, errors.New("synthetic atomic swap failure")
	}
	return c.GatewayCache.(interface {
		CompareAndSwapSessionAccountID(context.Context, int64, service.SessionAccountBindingSwap) (bool, error)
	}).CompareAndSwapSessionAccountID(ctx, groupID, swap)
}

// Cancel on actual downstream content, before the handler can publish affinity.
type gatewayCacheCancelWriter struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
	needle string
}

func (w *gatewayCacheCancelWriter) Write(body []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(body)
	needle := w.needle
	if needle == "" {
		needle = "fixture answer"
	}
	if strings.Contains(string(body), needle) {
		w.cancel()
	}
	return n, err
}

func (w *gatewayCacheCancelWriter) WriteString(body string) (int, error) {
	return w.Write([]byte(body))
}

type gatewayCacheAffinitySlots struct {
	fakeConcurrencyCache
	inUse atomic.Int64
}

func (c *gatewayCacheAffinitySlots) AcquireAccountSlot(context.Context, int64, int, string) (bool, error) {
	c.inUse.Add(1)
	return true, nil
}

func (c *gatewayCacheAffinitySlots) ReleaseAccountSlot(context.Context, int64, string) error {
	c.inUse.Add(-1)
	return nil
}

type gatewayCacheAffinityAccountRepo struct {
	service.AccountRepository
	accounts map[int64]*service.Account
}

func (r *gatewayCacheAffinityAccountRepo) GetByID(_ context.Context, id int64) (*service.Account, error) {
	return r.accounts[id], nil
}

func (r *gatewayCacheAffinityAccountRepo) SetError(context.Context, int64, string) error {
	return nil
}

func (r *gatewayCacheAffinityAccountRepo) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	return nil
}

func (r *gatewayCacheAffinityAccountRepo) SetModelRateLimit(context.Context, int64, string, time.Time, ...string) error {
	return nil
}

func newGatewayCacheAffinityHandler(t *testing.T, cache service.GatewayCache, group *service.Group, accounts []*service.Account, usageRepo service.UsageLogRepository) (*GatewayHandler, *gatewayCacheAffinitySlots, *procurementSessionGroupRepo) {
	t.Helper()
	groupRepo := &procurementSessionGroupRepo{fakeGroupRepo: fakeGroupRepo{group: group}}
	accountByID := make(map[int64]*service.Account, len(accounts))
	for _, account := range accounts {
		accountByID[account.ID] = account
	}
	accountRepo := &gatewayCacheAffinityAccountRepo{accounts: accountByID}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Security.URLAllowlist.AllowInsecureHTTP, cfg.Security.URLAllowlist.AllowPrivateHosts = true, true
	snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: accounts}, nil, nil, groupRepo, nil)
	rateLimits := service.NewRateLimitService(accountRepo, nil, cfg, nil, nil)
	slots := &gatewayCacheAffinitySlots{}
	concurrency := service.NewConcurrencyService(slots)
	upstream := testutil.NewRealHTTPUpstream(cfg)
	gateway := service.NewGatewayService(
		accountRepo, groupRepo, usageRepo, nil, nil, nil, nil, cache, cfg, snapshot,
		concurrency, service.NewBillingService(cfg, nil), rateLimits, nil, nil, upstream,
		&service.DeferredService{}, nil, nil, nil, service.NewDigestSessionStore(),
		service.NewSettingService(&anthropic413ReviewSettings{}, cfg), nil, nil, nil, nil, nil, nil,
	)
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	return &GatewayHandler{
		gatewayService: gateway, billingCacheService: billing, cfg: cfg, maxAccountSwitches: 1, maxAccountSwitchesGemini: 1,
		concurrencyHelper:   NewConcurrencyHelper(concurrency, SSEPingFormatClaude, 0),
		geminiCompatService: service.NewGeminiMessagesCompatService(accountRepo, groupRepo, cache, snapshot, nil, rateLimits, upstream, nil, concurrency, cfg),
	}, slots, groupRepo
}

// The real Messages handler, native/passthrough builders, production transport
// and production single-key Redis Lua CAS are exercised without provider calls.
func TestAnthropicCacheProductCommitsOnlyCompleteFailoverTakeover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, route := range []string{"native", "passthrough"} {
		for _, outcome := range []string{"complete", "failed", "partial", "stream-error", "canceled", "newer-winner", "unknown-binding"} {
			t.Run(route+"/"+outcome, func(t *testing.T) {
				groupID := int64(4138)
				redisServer := miniredis.RunT(t)
				redisClient := redis.NewClient(&redis.Options{Addr: redisServer.Addr(), MaxRetries: -1})
				t.Cleanup(func() { _ = redisClient.Close() })
				cache := &gatewayCacheAffinitySessionCache{GatewayCache: repository.NewGatewayCache(redisClient)}
				rate, rounds := .25, 1
				policy := &service.ProcurementPolicy{
					Version: 10, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{},
					Quality: "not_required", Availability: "not_required", TextCost: "not_required", ModelBehavior: "not_required",
					EvidenceTemplate: &domain.ProcurementEvidenceTemplate{Version: 1, Code: "custom"},
					Cache:            &domain.ProcurementCacheRequirement{Mode: "current_probe", MinTokenHitRate: &rate, MinWarmRounds: &rounds},
				}
				require.NoError(t, policy.Validate())
				group := &service.Group{
					ID: groupID, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive,
					ProfitControlEnabled: true, RateMultiplier: 1, ProcurementPolicy: policy,
				}
				var stage atomic.Int32
				var expectedOwner atomic.Int64
				var currentSession atomic.Value
				var callsMu sync.Mutex
				var calls []int64
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var accountID int64
					_, _ = fmt.Sscanf(r.Header.Get("X-Api-Key"), "fixture-key-%d", &accountID)
					callsMu.Lock()
					calls = append(calls, accountID)
					callsMu.Unlock()
					if r.URL.Path != "/v1/messages" {
						t.Errorf("wrong physical endpoint %q", r.URL.Path)
					}
					if _, err := io.Copy(io.Discard, r.Body); err != nil {
						t.Error(err)
					}
					session := currentSession.Load().(string)
					owner, err := cache.GatewayCache.GetSessionAccountID(t.Context(), groupID, session)
					if err != nil && !errors.Is(err, service.ErrStickySessionNotFound) {
						t.Error(err)
					}
					if owner != expectedOwner.Load() {
						t.Errorf("session binding changed before complete response: got %d want %d", owner, expectedOwner.Load())
					}
					if stage.Load() == 1 && accountID == 4139 {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = io.WriteString(w, `{"type":"error","error":{"type":"api_error","message":"synthetic failover"}}`)
						return
					}
					if stage.Load() == 1 && outcome == "failed" {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusBadRequest)
						_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"synthetic alternate rejection"}}`)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fixture\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-5\",\"content\":[],\"usage\":{\"input_tokens\":12,\"output_tokens\":0}}}\n\nevent: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"fixture answer\"}}\n\n")
					if stage.Load() == 1 {
						if outcome == "stream-error" {
							_, _ = io.WriteString(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"synthetic stream failure\"}}\n\n")
							return
						}
						if outcome == "partial" {
							return
						}
						if outcome == "newer-winner" {
							// Another request commits a different owner while this
							// response is still in flight; CAS must preserve it.
							if err := cache.SetSessionAccountID(t.Context(), groupID, session, 4143, time.Hour); err != nil {
								t.Error(err)
							}
						}
					}
					_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
				}))
				t.Cleanup(provider.Close)
				var accounts []*service.Account
				for _, id := range []int64{4139, 4140} {
					account := &service.Account{
						ID: id, Name: "synthetic-cache-affinity", Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
						Status: service.StatusActive, Schedulable: true, Concurrency: 10, Priority: int(id), RateMultiplier: &rate,
						Credentials: map[string]any{"api_key": fmt.Sprintf("fixture-key-%d", id), "base_url": provider.URL},
						GroupIDs:    []int64{groupID}, AccountGroups: []service.AccountGroup{{AccountID: id, GroupID: groupID}},
						Extra: map[string]any{"anthropic_passthrough": route == "passthrough"},
					}
					accounts = append(accounts, account)
				}
				handler, slots, _ := newGatewayCacheAffinityHandler(t, cache, group, accounts, nil)
				gw := handler.gatewayService
				router := gin.New()
				router.POST("/v1/messages", func(c *gin.Context) {
					apiKey := &service.APIKey{ID: 4141, UserID: 4142, GroupID: &groupID, Group: group, Status: service.StatusActive,
						User: &service.User{ID: 4142, Balance: 100, Concurrency: 10}}
					c.Set(string(middleware.ContextKeyAPIKey), apiKey)
					c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})
					handler.Messages(c)
				})
				run := func(session string) *httptest.ResponseRecorder {
					currentSession.Store(session)
					owner, err := cache.GatewayCache.GetSessionAccountID(t.Context(), groupID, session)
					require.True(t, err == nil || errors.Is(err, service.ErrStickySessionNotFound))
					expectedOwner.Store(owner)
					if stage.Load() == 1 && outcome == "unknown-binding" {
						cache.mu.Lock()
						cache.failNextRead = true
						cache.mu.Unlock()
					}
					metadata := service.FormatMetadataUserID(strings.Repeat("a", 64), "", session, "2.1.78")
					requestBody := fmt.Sprintf(`{"model":"claude-sonnet-4-5","metadata":{"user_id":%q},"max_tokens":16,"stream":true,"messages":[{"role":"user","content":"synthetic-cache-failover"}]}`, metadata)
					parsed, err := service.ParseGatewayRequest(service.NewRequestBodyRef([]byte(requestBody)), service.PlatformAnthropic)
					require.NoError(t, err)
					require.Equal(t, session, gw.GenerateSessionHash(parsed), "fixture must use the real Messages session identity")
					request := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(requestBody))
					request.Header.Set("Content-Type", "application/json")
					request.Header.Set("User-Agent", "cache-affinity-fixture")
					request.Header.Set("Anthropic-Version", "2023-06-01")
					request.Header.Set("X-Api-Key", "downstream-fixture")
					ctx, cancel := context.WithCancel(context.WithValue(request.Context(), ctxkey.Group, group))
					defer cancel()
					recorder := httptest.NewRecorder()
					var writer http.ResponseWriter = recorder
					if stage.Load() == 1 && outcome == "canceled" {
						writer = &gatewayCacheCancelWriter{ResponseRecorder: recorder, cancel: cancel}
					}
					router.ServeHTTP(writer, request.WithContext(ctx))
					if stage.Load() == 1 && outcome == "canceled" {
						require.ErrorIs(t, ctx.Err(), context.Canceled, "the downstream writer must actually cancel the request")
					}
					require.Zero(t, slots.inUse.Load(), "every failure/complete/cancel path releases its owned account slot")
					return recorder
				}
				const session = "cache-takeover"
				// Same text hash in OpenAI or another group must not participate.
				require.NoError(t, cache.SetSessionAccountID(t.Context(), groupID, "openai:"+session, 777, time.Hour))
				require.NoError(t, cache.SetSessionAccountID(t.Context(), groupID+1, session, 888, time.Hour))
				require.Contains(t, run(session).Body.String(), `"type":"message_stop"`)
				initialOwner, err := cache.GatewayCache.GetSessionAccountID(t.Context(), groupID, session)
				require.NoError(t, err)
				require.EqualValues(t, 4139, initialOwner)
				stage.Store(1)
				reply := run(session)
				owner, err := cache.GatewayCache.GetSessionAccountID(t.Context(), groupID, session)
				require.NoError(t, err)
				wantOwner := int64(4139)
				if outcome == "complete" {
					wantOwner = 4140
				} else if outcome == "newer-winner" {
					wantOwner = 4143
				}
				require.Equal(t, wantOwner, owner)
				cache.mu.Lock()
				swaps := append([]service.SessionAccountBindingSwap(nil), cache.swaps...)
				cache.mu.Unlock()
				if outcome == "complete" || outcome == "newer-winner" {
					require.Equal(t, http.StatusOK, reply.Code)
					require.Contains(t, reply.Body.String(), `"type":"message_stop"`)
					require.Len(t, swaps, 2)
					require.EqualValues(t, 4139, swaps[1].ExpectedAccountID)
					require.EqualValues(t, 4140, swaps[1].AccountID)
					require.Equal(t, session, swaps[1].SessionHash)
					require.Empty(t, swaps[1].LegacySessionHash)
				} else {
					require.Len(t, swaps, 1, "failed/partial/canceled/unknown-owner requests never publish a takeover")
				}
				if outcome == "partial" || outcome == "stream-error" {
					require.Contains(t, reply.Body.String(), `"type":"error"`)
					require.NotContains(t, reply.Body.String(), `"type":"message_stop"`)
				}
				stage.Store(2)
				if outcome != "newer-winner" {
					require.Contains(t, run(session).Body.String(), `"type":"message_stop"`)
					require.Contains(t, run("new-cache-session").Body.String(), `"type":"message_stop"`)
				}
				callsMu.Lock()
				actual := append([]int64(nil), calls...)
				callsMu.Unlock()
				expected := []int64{4139, 4139, 4140}
				if outcome != "newer-winner" {
					expected = append(expected, wantOwner, 4139)
				}
				require.Equal(t, expected, actual, "complete takeover persists after original recovery; new sessions retain native allocation")
				for _, other := range []struct {
					groupID int64
					session string
					owner   int64
				}{
					{groupID, "openai:" + session, 777}, {groupID + 1, session, 888},
				} {
					owner, err := cache.GatewayCache.GetSessionAccountID(t.Context(), other.groupID, other.session)
					require.NoError(t, err)
					require.Equal(t, other.owner, owner)
				}
			})
		}
	}
}

func TestGeminiCacheProductCommitsOnlyCompleteFailoverTakeover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, outcome := range []string{"complete", "failed", "partial", "stream-error", "tail-error", "malformed", "after-terminal", "canceled", "tail-canceled", "newer-winner", "unknown-binding", "unknown-without-hint", "cas-error", "safety", "max-tokens", "terminal-unframed"} {
		t.Run(outcome, func(t *testing.T) {
			const model = "gemini-2.5-flash"
			groupID := int64(4150)
			redisServer := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: redisServer.Addr(), MaxRetries: -1})
			t.Cleanup(func() { _ = client.Close() })
			cache := &gatewayCacheAffinitySessionCache{GatewayCache: repository.NewGatewayCache(client)}
			rate, rounds := .25, 1
			group := &service.Group{ID: groupID, Hydrated: true, Platform: service.PlatformGemini, Status: service.StatusActive,
				ProfitControlEnabled: true, RateMultiplier: 1, ProcurementPolicy: &service.ProcurementPolicy{
					Version: 10, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{},
					Quality: "not_required", Availability: "not_required", TextCost: "not_required", ModelBehavior: "not_required",
					EvidenceTemplate: &domain.ProcurementEvidenceTemplate{Version: 1, Code: "custom"},
					Cache:            &domain.ProcurementCacheRequirement{Mode: "current_probe", MinTokenHitRate: &rate, MinWarmRounds: &rounds},
				}}
			var stage atomic.Int32
			var expectedOwner atomic.Int64
			var currentSession atomic.Value
			var mu sync.Mutex
			var calls []int64
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var accountID int64
				_, _ = fmt.Sscanf(req.Header.Get("X-Goog-Api-Key"), "fixture-key-%d", &accountID)
				mu.Lock()
				calls = append(calls, accountID)
				mu.Unlock()
				_, _ = io.Copy(io.Discard, req.Body)
				if req.URL.Path != "/v1beta/models/"+model+":streamGenerateContent" || req.URL.RawQuery != "alt=sse" {
					t.Errorf("unexpected physical Gemini endpoint %q", req.URL.String())
				}
				session := currentSession.Load().(string)
				owner, err := cache.GatewayCache.GetSessionAccountID(t.Context(), groupID, session)
				if err != nil && !errors.Is(err, service.ErrStickySessionNotFound) {
					t.Error(err)
				}
				if owner != expectedOwner.Load() {
					t.Errorf("binding published before complete stream: got %d want %d", owner, expectedOwner.Load())
				}
				if stage.Load() == 1 && accountID == 4151 {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(503)
					_, _ = io.WriteString(w, `{"error":{"code":503,"status":"UNAVAILABLE","message":"synthetic first route failure"}}`)
					return
				}
				if stage.Load() == 1 && outcome == "failed" {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(400)
					_, _ = io.WriteString(w, `{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"synthetic rejection"}}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"fixture answer\"}]}}],\"usageMetadata\":{\"promptTokenCount\":12,\"candidatesTokenCount\":1,\"totalTokenCount\":13}}\n\n")
				bad := stage.Load() == 1
				if bad && outcome == "partial" {
					return
				}
				if bad && outcome == "stream-error" {
					_, _ = io.WriteString(w, "data: {\"error\":{\"code\":503,\"status\":\"UNAVAILABLE\",\"message\":\"synthetic stream error\"}}\n\n")
					return
				}
				if bad && outcome == "malformed" {
					_, _ = io.WriteString(w, "data: {bad-frame\n\n")
				}
				if bad && outcome == "newer-winner" {
					if err := cache.SetSessionAccountID(t.Context(), groupID, session, 4153, time.Hour); err != nil {
						t.Error(err)
					}
				}
				terminal := "data: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":12,\"candidatesTokenCount\":2,\"totalTokenCount\":14}}\n\n"
				if bad && outcome == "safety" {
					terminal = strings.Replace(terminal, "STOP", "SAFETY", 1)
				} else if bad && outcome == "max-tokens" {
					terminal = strings.Replace(terminal, "STOP", "MAX_TOKENS", 1)
				} else if bad && outcome == "terminal-unframed" {
					terminal = strings.TrimRight(terminal, "\n")
				}
				_, _ = io.WriteString(w, terminal)
				if bad && outcome == "tail-error" {
					_, _ = io.WriteString(w, "data: {\"error\":{\"code\":503,\"message\":\"synthetic tail error\"}}\n\n")
				}
				if bad && outcome == "after-terminal" {
					_, _ = io.WriteString(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"parts\":[{\"text\":\"late answer\"}]}}]}\n\n")
				}
			}))
			t.Cleanup(provider.Close)
			var accounts []*service.Account
			for _, id := range []int64{4151, 4152} {
				accounts = append(accounts, &service.Account{ID: id, Name: "synthetic-gemini-cache", Platform: service.PlatformGemini, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Priority: int(id), Concurrency: 10, RateMultiplier: &rate,
					Credentials: map[string]any{"api_key": fmt.Sprintf("fixture-key-%d", id), "base_url": provider.URL},
					GroupIDs:    []int64{groupID}, AccountGroups: []service.AccountGroup{{AccountID: id, GroupID: groupID}}})
			}
			handler, slots, evidenceRepo := newGatewayCacheAffinityHandler(t, cache, group, accounts, nil)
			router := gin.New()
			router.POST("/v1beta/models/*modelAction", func(c *gin.Context) {
				key := &service.APIKey{ID: 4141, UserID: 4142, GroupID: &groupID, Group: group, Status: service.StatusActive, User: &service.User{ID: 4142, Balance: 100, Concurrency: 10}}
				c.Set(string(middleware.ContextKeyAPIKey), key)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.UserID, Concurrency: 10})
				handler.GeminiV1BetaModels(c)
			})
			body := `{"contents":[{"role":"user","parts":[{"text":"synthetic Gemini cache"}]}]}`
			session := "gemini:" + service.GenerateGeminiContentSessionHash(4141, model, []byte(body))
			run := func(body string) *httptest.ResponseRecorder {
				currentSession.Store("gemini:" + service.GenerateGeminiContentSessionHash(4141, model, []byte(body)))
				owner, err := cache.GatewayCache.GetSessionAccountID(t.Context(), groupID, currentSession.Load().(string))
				require.True(t, err == nil || errors.Is(err, service.ErrStickySessionNotFound))
				expectedOwner.Store(owner)
				if stage.Load() == 1 && (outcome == "unknown-binding" || outcome == "unknown-without-hint") {
					cache.mu.Lock()
					cache.failNextRead = true
					cache.mu.Unlock()
				}
				req := httptest.NewRequest(http.MethodPost, "/v1beta/models/"+model+":streamGenerateContent?alt=sse", strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				if stage.Load() == 1 && outcome == "unknown-without-hint" {
					req.Header.Set("User-Agent", "unmatched-digest-prefix")
				}
				if stage.Load() == 1 && outcome == "cas-error" {
					cache.mu.Lock()
					cache.failNextSwap = true
					cache.mu.Unlock()
				}
				ctx, cancel := context.WithCancel(context.WithValue(req.Context(), ctxkey.Group, group))
				defer cancel()
				rec := httptest.NewRecorder()
				var writer http.ResponseWriter = rec
				if stage.Load() == 1 && (outcome == "canceled" || outcome == "tail-canceled") {
					needle := "fixture answer"
					if outcome == "tail-canceled" {
						needle = `"finishReason":"STOP"`
					}
					writer = &gatewayCacheCancelWriter{ResponseRecorder: rec, cancel: cancel, needle: needle}
				}
				router.ServeHTTP(writer, req.WithContext(ctx))
				if stage.Load() == 1 && (outcome == "canceled" || outcome == "tail-canceled") {
					require.ErrorIs(t, ctx.Err(), context.Canceled)
				}
				require.Zero(t, slots.inUse.Load())
				return rec
			}
			require.NoError(t, cache.SetSessionAccountID(t.Context(), groupID, "openai:"+session, 777, time.Hour))
			require.NoError(t, cache.SetSessionAccountID(t.Context(), groupID+1, session, 888, time.Hour))
			require.Contains(t, run(body).Body.String(), `"finishReason":"STOP"`)
			owner, err := cache.GatewayCache.GetSessionAccountID(t.Context(), groupID, session)
			require.NoError(t, err)
			require.EqualValues(t, 4151, owner)
			stage.Store(1)
			run(body)
			owner, err = cache.GatewayCache.GetSessionAccountID(t.Context(), groupID, session)
			require.NoError(t, err)
			wantOwner := int64(4151)
			if outcome == "complete" {
				wantOwner = 4152
			} else if outcome == "newer-winner" {
				wantOwner = 4153
			}
			require.Equal(t, wantOwner, owner)
			cache.mu.Lock()
			swaps := append([]service.SessionAccountBindingSwap(nil), cache.swaps...)
			cache.mu.Unlock()
			wantSwaps := 1
			if outcome == "complete" || outcome == "newer-winner" || outcome == "cas-error" {
				wantSwaps = 2
			}
			require.Len(t, swaps, wantSwaps, "only a complete response with known original owner attempts an atomic takeover")
			if wantSwaps == 2 {
				require.EqualValues(t, 4151, swaps[1].ExpectedAccountID)
				require.Equal(t, session, swaps[1].SessionHash)
				require.Empty(t, swaps[1].LegacySessionHash)
			}
			stage.Store(2)
			if outcome != "newer-winner" {
				require.Contains(t, run(body).Body.String(), `"finishReason":"STOP"`)
				require.Contains(t, run(strings.Replace(body, "synthetic Gemini cache", "new first turn", 1)).Body.String(), `"finishReason":"STOP"`)
			}
			mu.Lock()
			gotCalls := append([]int64(nil), calls...)
			mu.Unlock()
			wantCalls := []int64{4151, 4151, 4152}
			if outcome != "newer-winner" {
				wantCalls = append(wantCalls, wantOwner, 4151)
			}
			require.Equal(t, wantCalls, gotCalls)
			// A healthy persisted owner still needs current cache evidence on
			// every new request. Losing that authority must generate no call.
			if outcome == "complete" {
				evidenceRepo.cacheUnavailable.Store(true)
				require.Equal(t, http.StatusServiceUnavailable, run(body).Code)
				mu.Lock()
				require.Len(t, calls, len(wantCalls), "lost cache evidence prevents all provider sends")
				mu.Unlock()
				owner, err = cache.GatewayCache.GetSessionAccountID(t.Context(), groupID, session)
				require.NoError(t, err)
				require.EqualValues(t, 4152, owner, "zero-send veto does not steal the healthy session")
				evidenceRepo.cacheUnavailable.Store(false)
				require.Contains(t, run(body).Body.String(), `"finishReason":"STOP"`)
				mu.Lock()
				require.Equal(t, append(wantCalls, 4152), calls, "restored evidence resumes the healthy takeover owner")
				mu.Unlock()
			}
			other, err := cache.GatewayCache.GetSessionAccountID(t.Context(), groupID, "openai:"+session)
			require.NoError(t, err)
			require.EqualValues(t, 777, other)
			other, err = cache.GatewayCache.GetSessionAccountID(t.Context(), groupID+1, session)
			require.NoError(t, err)
			require.EqualValues(t, 888, other)
		})
	}
}
