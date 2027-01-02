//go:build unit

package handler

// 槽位终检与生图跳门回归（handler 半程）：
//   - 槽位获取成功后的利润终检：越线账号释放槽位并要求调用方排除重选，
//     不写响应、不绑定粘连；
//   - openAIResponsesRequiredCapability 的请求能力映射覆盖生图与原生远程压缩。

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

type profitCountingConcurrencyCache struct {
	fakeConcurrencyCache
	accountReleases atomic.Int64
}

func (c *profitCountingConcurrencyCache) ReleaseAccountSlot(context.Context, int64, string) error {
	c.accountReleases.Add(1)
	return nil
}

func profitSlotTestAccount(id int64, rate float64) *service.Account {
	now := time.Now()
	return &service.Account{
		ID:             id,
		Platform:       service.PlatformOpenAI,
		Type:           service.AccountTypeAPIKey,
		Status:         service.StatusActive,
		Schedulable:    true,
		Concurrency:    2,
		RateMultiplier: &rate,
		Extra: map[string]any{
			"upstream_billing_probe": map[string]any{
				"status":          service.UpstreamBillingProbeStatusOK,
				"received_at":     now.Add(-time.Minute),
				"fresh_until":     now.Add(30 * time.Minute),
				"last_attempt_at": now.Add(-time.Minute),
				"data": map[string]any{
					"billing_scope":            "token",
					"resolved_rate_multiplier": rate,
					"peak_rate_enabled":        false,
				},
			},
		},
	}
}

func profitSlotTestContext(t *testing.T, gw *service.OpenAIGatewayService, groupID int64, suppress bool) context.Context {
	t.Helper()
	group := &service.Group{
		ID:                   groupID,
		Platform:             service.PlatformOpenAI,
		Status:               service.StatusActive,
		Hydrated:             true,
		RateMultiplier:       1.0,
		SubscriptionType:     service.SubscriptionTypeStandard,
		ProfitControlEnabled: true,
		ProfitMinMargin:      0.5,
	}
	base := context.WithValue(context.Background(), ctxkey.Group, group)
	if suppress {
		base = service.WithOpenAIProfitControlSuppressed(base)
	}
	ctx, pricingAt := gw.WithOpenAIRequestPricingContext(base, &groupID)
	require.False(t, pricingAt.IsZero())
	return ctx
}

func profitBillingScopeTestAccount(t *testing.T, id int64, model, protocol string, covered bool) *service.Account {
	account := profitSlotTestAccount(id, 0.3)
	account.Credentials = map[string]any{"base_url": "https://relay.example", "api_key": "fixture-key"}
	account.Extra["openai_passthrough"] = true
	account.Extra[service.UpstreamBillingProbeEnabledExtraKey] = true
	account.Extra[service.UpstreamBillingRateSyncEnabledExtraKey] = true
	snapshot := assertions.Type[map[string]any](t, account.Extra[service.UpstreamBillingProbeExtraKey])
	data := assertions.Type[map[string]any](t, snapshot["data"])
	at := time.Now().UTC().Add(-time.Minute)
	data["observed_at"] = at.Format(time.RFC3339Nano)
	data["rate_applicability"] = map[string]any{
		"schema_version": 1, "source_version": "fixture-1", "observed_at": data["observed_at"], "expires_at": at.Add(10 * time.Minute).Format(time.RFC3339Nano),
		"entries": []map[string]any{{"model": model, "protocol": protocol, "service_tier": "priority", "reasoning_effort": "unspecified", "context": "all", "group_rate_applies": covered}},
	}
	return account
}

type streamWaitAuthority struct {
	service.AccountRepository
	reads      int
	restrictAt int
}

func (r *streamWaitAuthority) PerformancePaused(context.Context, []int64) (map[int64]bool, error) {
	return nil, nil
}
func (r *streamWaitAuthority) AIOpsRuntime(_ context.Context, ids []int64) (map[int64]service.AIOpsRuntime, error) {
	r.reads++
	return map[int64]service.AIOpsRuntime{ids[0]: {StreamOnly: ids[0] == 1 && r.reads >= r.restrictAt}}, nil
}

type streamWaitSlots struct {
	profitCountingConcurrencyCache
	waits int
}

func (c *streamWaitSlots) AcquireAccountSlot(_ context.Context, id int64, _ int, _ string) (bool, error) {
	return id == 2, nil
}
func (c *streamWaitSlots) IncrementAccountWaitCount(context.Context, int64, int) (bool, error) {
	c.waits++
	return true, nil
}
func (c *streamWaitSlots) DecrementAccountWaitCount(context.Context, int64) error {
	c.waits--
	return nil
}

func TestStreamOnlyQueueReselect(t *testing.T) {
	for _, restrictAt := range []int{1, 3} {
		t.Run(fmt.Sprint(restrictAt), func(t *testing.T) {
			repo := &streamWaitAuthority{restrictAt: restrictAt}
			slots := &streamWaitSlots{}
			concurrency := service.ProvideConcurrencyService(slots, repo, &config.Config{Runtime: config.RuntimeConfig{Role: config.RuntimeRoleGateway}}, nil)
			defer concurrency.StopAPIKeyQueue()
			h := &OpenAIGatewayHandler{gatewayService: &service.OpenAIGatewayService{}, concurrencyHelper: NewConcurrencyHelper(concurrency, SSEPingFormatClaude, 0)}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequestWithContext(service.WithRequestStreamMode(t.Context(), service.RequestStreamModeNonStream), http.MethodPost, "/v1/responses", nil)
			started := false
			selectSlot := func(id int64) (func(), openAISlotAcquireResult) {
				selection := &service.AccountSelectionResult{Account: profitSlotTestAccount(id, 0.2), WaitPlan: &service.AccountWaitPlan{AccountID: id, MaxConcurrency: 1, MaxWaiting: 4, Timeout: time.Second}}
				return h.acquireResponsesAccountSlot(c, nil, "", selection, false, &started, zap.NewNop())
			}
			release, result := selectSlot(1)
			require.Nil(t, release)
			require.Equal(t, openAISlotAcquireProfitVetoed, result)
			require.False(t, c.Writer.Written())
			require.Zero(t, slots.waits)
			require.Equal(t, restrictAt, repo.reads)
			release, result = selectSlot(2)
			require.Equal(t, openAISlotAcquireOK, result)
			require.NotNil(t, release)
			release()
			require.Equal(t, int64(1), slots.accountReleases.Load())
		})
	}
}

func TestAcquireResponsesAccountSlotBillingScope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, protocol := range []string{"responses_http", "chat_http", "messages_chat"} {
		for _, acquired := range []bool{false, true} {
			for _, covered := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/acquired=%v/covered=%v", protocol, acquired, covered), func(t *testing.T) {
					gw := &service.OpenAIGatewayService{}
					cache := &profitCountingConcurrencyCache{}
					h := &OpenAIGatewayHandler{gatewayService: gw,
						concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatClaude, 0)}
					w := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(w)
					groupID := int64(50)
					path := "/v1/responses"
					body := `{"model":"gpt-fixture","service_tier":"priority"}`
					wireProtocol := protocol
					if protocol == "chat_http" {
						path = "/v1/chat/completions"
					}
					if protocol == "messages_chat" {
						path, wireProtocol = "/v1/messages", "chat_http"
						body = `{"model":"gpt-fixture","messages":[{"role":"user","content":"private prompt"}]}`
					}
					c.Request = httptest.NewRequest(http.MethodPost, path, nil)
					ctx := profitSlotTestContext(t, gw, groupID, false)
					ctx = gw.WithUpstreamBillingCandidateRequest(ctx, c.Request, []byte(body))
					c.Request = c.Request.WithContext(ctx)
					account := profitBillingScopeTestAccount(t, 91, "gpt-fixture", wireProtocol, covered)
					if wireProtocol == "chat_http" {
						account.Extra["openai_responses_mode"] = "force_chat_completions"
					}
					if protocol == "messages_chat" {
						data := assertions.Type[map[string]any](t, assertions.Type[map[string]any](t, account.Extra[service.UpstreamBillingProbeExtraKey])["data"])
						entry := assertions.Type[[]map[string]any](t, assertions.Type[map[string]any](t, data["rate_applicability"])["entries"])[0]
						entry["service_tier"], entry["reasoning_effort"] = "unspecified", "medium"
					}
					selection := &service.AccountSelectionResult{Account: account, Acquired: acquired,
						WaitPlan: &service.AccountWaitPlan{AccountID: account.ID, MaxConcurrency: 2, Timeout: time.Second, MaxWaiting: 2}}
					if acquired {
						selection.ReleaseFunc = func() { cache.accountReleases.Add(1) }
					}
					streamStarted := false
					release, result := h.acquireResponsesAccountSlot(c, &groupID, "", selection, false, &streamStarted, zap.NewNop())
					if covered {
						require.Equal(t, openAISlotAcquireOK, result)
						require.NotNil(t, release)
						require.Zero(t, cache.accountReleases.Load())
						release()
					} else {
						require.Equal(t, openAISlotAcquireProfitVetoed, result)
						require.Nil(t, release)
					}
					require.Equal(t, int64(1), cache.accountReleases.Load())
					require.Zero(t, w.Body.Len())
					require.False(t, streamStarted)
				})
			}
		}
	}
}

func TestBillingCandidateHTTPHandlersFilterBeforeSlot(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, ingress := range []string{"chat", "messages", "messages_dispatch", "messages_account_mapping", "messages_responses", "messages_responses_dispatch", "messages_responses_account_mapping"} {
		for _, covered := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/available=%v", ingress, covered), func(t *testing.T) {
				repo := &initialAdmissionRepo{}
				upstream := &apiKeyPolicyForwardingUpstream{}
				h := newInitialAdmissionHandler(t, repo, upstream)
				t.Cleanup(h.gatewayService.StopOpenAICodexTicketHarvester)
				t.Cleanup(h.gatewayService.CloseOpenAIWSPool)
				h.maxAccountSwitches = 0
				groupID := int64(3131)
				requestedModel, wireModel := "gpt-fixture", "wire-fixture"
				dispatch := strings.HasSuffix(ingress, "_dispatch") || strings.HasSuffix(ingress, "_account_mapping")
				responses := strings.Contains(ingress, "responses")
				wireProtocol, wirePath := "chat_http", "/v1/chat/completions"
				if responses {
					wireProtocol, wirePath = "responses_http", "/v1/responses"
				}
				if dispatch {
					requestedModel = "claude-sonnet-fixture"
					if strings.HasSuffix(ingress, "_dispatch") {
						wireModel = "dispatch-fixture"
					}
				}
				repo.accounts = nil
				for id := int64(1); id <= 2; id++ {
					account := profitBillingScopeTestAccount(t, id, wireModel, wireProtocol, covered && id == 2)
					account.Priority, account.GroupIDs = int(id), []int64{groupID}
					if !responses {
						account.Extra["openai_responses_mode"] = "force_chat_completions"
					}
					mapping := map[string]any{requestedModel: wireModel}
					if dispatch {
						// The scheduling model is only a supported routing alias;
						// forwarding resolves the original model with a fallback.
						mapping["dispatch-fixture"] = "scheduling-only-fixture"
						if strings.HasSuffix(ingress, "_dispatch") {
							delete(mapping, requestedModel)
						}
					}
					account.Credentials["model_mapping"] = mapping
					if ingress != "chat" {
						data := assertions.Type[map[string]any](t, assertions.Type[map[string]any](t, account.Extra[service.UpstreamBillingProbeExtraKey])["data"])
						entry := assertions.Type[[]map[string]any](t, assertions.Type[map[string]any](t, data["rate_applicability"])["entries"])[0]
						entry["service_tier"], entry["reasoning_effort"] = "unspecified", "medium"
						if responses {
							assertions.Type[map[string]any](t, data["rate_applicability"])["schema_version"] = 3
							entry["reasoning_summary"], entry["include_encrypted_content"], entry["text_verbosity"] = "auto", true, "medium"
						}
					}
					repo.accounts = append(repo.accounts, *account)
				}
				ctx := profitSlotTestContext(t, h.gatewayService, groupID, false)
				group := assertions.Type[*service.Group](t, ctx.Value(ctxkey.Group))
				group.AllowMessagesDispatch = ingress != "chat"
				if dispatch {
					group.MessagesDispatchModelConfig.SonnetMappedModel = "dispatch-fixture"
				}
				router := gin.New()
				router.Use(func(c *gin.Context) {
					c.Request = c.Request.WithContext(ctx)
					c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 17, GroupID: &groupID, Group: group,
						User: &service.User{ID: 19, Status: service.StatusActive}, AllowLongContext: true,
						ModelMapping: map[string]string{"public-fixture": requestedModel}})
					c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 19})
					c.Next()
				})
				router.Use(middleware2.APIKeyModelPolicy())
				router.POST("/v1/chat/completions", h.ChatCompletions)
				router.POST("/v1/messages", h.Messages)
				path, body := "/v1/chat/completions", `{"model":"public-fixture","messages":[{"role":"user","content":"private prompt"}],"service_tier":"priority"}`
				if ingress != "chat" {
					path, body = "/v1/messages", `{"model":"public-fixture","messages":[{"role":"user","content":"private prompt"}],"max_tokens":1024}`
				}
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				upstream.mu.Lock()
				calls := len(upstream.bodies)
				upstream.mu.Unlock()
				if covered {
					require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
					require.Contains(t, rec.Body.String(), "done")
					require.Equal(t, 1, calls)
					require.Equal(t, wirePath, upstream.paths[0])
					require.Equal(t, wireModel, gjson.GetBytes(upstream.bodies[0], "model").String())
					require.NotEmpty(t, repo.initialReads)
					for _, id := range repo.initialReads {
						require.EqualValues(t, 2, id, "excluded scope must not reach slot/forward admission")
					}
				} else {
					require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
					require.Zero(t, calls)
					require.Empty(t, repo.initialReads)
				}
			})
		}
	}
}

// Model the regional ownership contract without masking duplicate releases.
type regionalHandlerSlots struct {
	profitCountingConcurrencyCache
	attempts, misses int
	unlimitedID      string
}

func (s *regionalHandlerSlots) TrackAccountRequest(_ context.Context, _ int64, request string, _ bool, _ func() (bool, error)) (bool, error) {
	s.unlimitedID = request
	return true, nil
}

func (s *regionalHandlerSlots) AcquireAccountSlot(context.Context, int64, int, string) (bool, error) {
	s.attempts++
	return s.attempts > s.misses, nil
}

func TestAcquireResponsesAccountSlotRegionalOwner(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, path := range []string{"eager", "fast", "queue"} {
		for _, veto := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/veto=%t", path, veto), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					slots := &regionalHandlerSlots{}
					gw := &service.OpenAIGatewayService{}
					svc := service.NewConcurrencyService(slots)
					defer svc.StopAPIKeyQueue()
					h := &OpenAIGatewayHandler{gatewayService: gw, concurrencyHelper: NewConcurrencyHelper(svc, SSEPingFormatNone, 0)}
					groupID := int64(50)
					ctx, cancel := context.WithCancel(profitSlotTestContext(t, gw, groupID, false))
					defer cancel()
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", nil)
					account := profitSlotTestAccount(4, 0.3)
					if veto {
						markup := 2.0
						account.GroupRateMultiplier = &markup
					}
					selection := &service.AccountSelectionResult{Account: account, WaitPlan: &service.AccountWaitPlan{
						AccountID: account.ID, MaxConcurrency: 2, Timeout: time.Second, MaxWaiting: 2}}
					switch path {
					case "eager":
						held, err := svc.AcquireAccountSlot(ctx, account.ID, 0)
						require.NoError(t, err)
						require.NotEmpty(t, held.RequestID)
						selection.Acquired, selection.ReleaseFunc = true, held.ReleaseFunc
					case "queue":
						slots.misses = 2 // fast path and immediate wait retry
					}
					started := false
					release, status := h.acquireResponsesAccountSlot(c, &groupID, "", selection, false, &started, zap.NewNop())
					if path == "queue" {
						require.Equal(t, 3, slots.attempts)
					}
					cancel()
					synctest.Wait()
					if veto {
						require.Equal(t, openAISlotAcquireProfitVetoed, status)
						require.Nil(t, release)
					} else {
						require.Equal(t, openAISlotAcquireOK, status)
						require.Zero(t, slots.accountReleases.Load(), "client disconnect is not upstream completion")
						release()
						release()
					}
					require.EqualValues(t, 1, slots.accountReleases.Load())
				})
			})
		}
	}
}

func TestAcquireResponsesAccountSlotProfitRecheck(t *testing.T) {
	gin.SetMode(gin.TestMode)
	gw := &service.OpenAIGatewayService{}
	groupID := int64(50)

	newHandler := func(cache *profitCountingConcurrencyCache) *OpenAIGatewayHandler {
		return &OpenAIGatewayHandler{
			gatewayService:    gw,
			concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatClaude, 0),
		}
	}
	newSelection := func(account *service.Account) *service.AccountSelectionResult {
		return &service.AccountSelectionResult{
			Account:  account,
			Acquired: false,
			WaitPlan: &service.AccountWaitPlan{AccountID: account.ID, MaxConcurrency: 2, Timeout: time.Second, MaxWaiting: 2},
		}
	}

	for _, acquired := range []bool{false, true} {
		t.Run(fmt.Sprintf("sale rate change rejects slot acquired=%v", acquired), func(t *testing.T) {
			cache := &profitCountingConcurrencyCache{}
			h := newHandler(cache)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", "/v1/responses", nil).WithContext(profitSlotTestContext(t, gw, groupID, false))
			account := profitSlotTestAccount(5, 0.3)
			markup := 2.0
			account.GroupRateMultiplier = &markup
			selection := newSelection(account)
			if acquired {
				selection.Acquired = true
				selection.ReleaseFunc = func() { cache.accountReleases.Add(1) }
			}
			streamStarted := false
			release, result := h.acquireResponsesAccountSlot(c, &groupID, "", selection, false, &streamStarted, zap.NewNop())
			require.Equal(t, openAISlotAcquireProfitVetoed, result)
			require.Nil(t, release)
			require.Equal(t, int64(1), cache.accountReleases.Load())
			require.Zero(t, w.Body.Len())
			require.False(t, streamStarted)
		})
		for _, healthy := range []bool{false, true} {
			name := "synced wait slot rejects failed evidence"
			if acquired {
				name = "synced acquired slot rejects failed evidence"
			}
			if healthy {
				name += " after recovery admits"
			}
			t.Run(name, func(t *testing.T) {
				cache := &profitCountingConcurrencyCache{}
				h := newHandler(cache)
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest("POST", "/v1/responses", nil).WithContext(profitSlotTestContext(t, gw, groupID, false))
				account := profitSlotTestAccount(4, 0.3)
				account.Extra[service.UpstreamBillingProbeEnabledExtraKey] = true
				account.Extra[service.UpstreamBillingRateSyncEnabledExtraKey] = true
				snapshot, ok := account.Extra[service.UpstreamBillingProbeExtraKey].(map[string]any)
				require.True(t, ok)
				if !healthy {
					snapshot["status"] = service.UpstreamBillingProbeStatusFailed
				}
				selection := newSelection(account)
				if acquired {
					selection.Acquired = true
					selection.ReleaseFunc = func() { cache.accountReleases.Add(1) }
				}
				streamStarted := false
				release, result := h.acquireResponsesAccountSlot(c, &groupID, "", selection, false, &streamStarted, zap.NewNop())
				if healthy {
					require.Equal(t, openAISlotAcquireOK, result)
					require.NotNil(t, release)
					require.Zero(t, cache.accountReleases.Load())
					release()
				} else {
					require.Equal(t, openAISlotAcquireProfitVetoed, result)
					require.Nil(t, release)
				}
				require.Equal(t, int64(1), cache.accountReleases.Load())
				require.Zero(t, w.Body.Len())
				require.False(t, streamStarted)
			})
		}
	}

	t.Run("veto releases slot and requests reschedule without writing response", func(t *testing.T) {
		cache := &profitCountingConcurrencyCache{}
		h := newHandler(cache)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/v1/responses", nil).WithContext(profitSlotTestContext(t, gw, groupID, false))
		streamStarted := false

		release, result := h.acquireResponsesAccountSlot(c, &groupID, "", newSelection(profitSlotTestAccount(1, 0.8)), false, &streamStarted, zap.NewNop())
		require.Equal(t, openAISlotAcquireProfitVetoed, result)
		require.Nil(t, release)
		require.Zero(t, w.Body.Len(), "利润终检否决不得写出任何响应")
		require.Equal(t, int64(1), cache.accountReleases.Load(), "否决后必须立即释放已获取的槽位")
	})

	t.Run("qualifying account acquires normally", func(t *testing.T) {
		cache := &profitCountingConcurrencyCache{}
		h := newHandler(cache)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/v1/responses", nil).WithContext(profitSlotTestContext(t, gw, groupID, false))
		streamStarted := false

		release, result := h.acquireResponsesAccountSlot(c, &groupID, "", newSelection(profitSlotTestAccount(2, 0.3)), false, &streamStarted, zap.NewNop())
		require.Equal(t, openAISlotAcquireOK, result)
		require.NotNil(t, release)
		release()
	})

	t.Run("image intent suppression keeps official behavior", func(t *testing.T) {
		cache := &profitCountingConcurrencyCache{}
		h := newHandler(cache)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/v1/responses", nil).WithContext(profitSlotTestContext(t, gw, groupID, true))
		streamStarted := false

		release, result := h.acquireResponsesAccountSlot(c, &groupID, "", newSelection(profitSlotTestAccount(3, 0.8)), false, &streamStarted, zap.NewNop())
		require.Equal(t, openAISlotAcquireOK, result, "生图意图跳门：过贵账号照常获取（图片边界不装门）")
		require.NotNil(t, release)
		release()
	})
}

func TestOpenAIResponsesRequiredCapabilityForRequest(t *testing.T) {
	require.Equal(t, service.OpenAIEndpointCapabilityResponses, openAIResponsesRequiredCapability(true, service.PlatformOpenAI))
	require.Equal(t, service.OpenAIEndpointCapabilityChatCompletions, openAIResponsesRequiredCapability(false, service.PlatformOpenAI))
	require.Equal(t, service.OpenAIEndpointCapabilityChatCompletions, openAIResponsesRequiredCapability(true, service.PlatformGrok))
	require.Equal(t, service.OpenAIEndpointCapabilityResponses, openAIResponsesRequiredCapabilityForRequest(false, true, service.PlatformOpenAI))
	require.Equal(t, service.OpenAIEndpointCapabilityChatCompletions, openAIResponsesRequiredCapabilityForRequest(false, true, service.PlatformGrok))
}
