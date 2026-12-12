//go:build unit

package handler

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// groupScopedSchedulerCache 按桶的分组只返回该分组的成员账号，并记录被查询过的分组。
type groupScopedSchedulerCache struct {
	*fakeSchedulerCache
	mu       sync.Mutex
	groupIDs []int64
}

func (c *groupScopedSchedulerCache) GetSnapshot(_ context.Context, bucket service.SchedulerBucket) ([]*service.Account, bool, error) {
	c.mu.Lock()
	c.groupIDs = append(c.groupIDs, bucket.GroupID)
	c.mu.Unlock()
	var members []*service.Account
	for _, account := range c.accounts {
		for _, ag := range account.AccountGroups {
			if ag.GroupID == bucket.GroupID {
				members = append(members, account)
				break
			}
		}
	}
	return members, true, nil
}

func (c *groupScopedSchedulerCache) queriedGroupIDs() []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int64(nil), c.groupIDs...)
}

type groupMapRepo struct {
	*fakeGroupRepo
	groups map[int64]*service.Group
}

func (r *groupMapRepo) GetByID(_ context.Context, id int64) (*service.Group, error) {
	if group, ok := r.groups[id]; ok {
		return group, nil
	}
	return nil, service.ErrGroupNotFound
}

func (r *groupMapRepo) GetByIDLite(ctx context.Context, id int64) (*service.Group, error) {
	return r.GetByID(ctx, id)
}

func TestGatewayTextHandlersClaudeCodeOnlyFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		primaryGroupID    = int64(9300)
		fallbackGroupID   = int64(9301)
		primaryAccountID  = int64(9310)
		fallbackAccountID = int64(9311)
	)

	// 账号不带 api_key：转发在取令牌时失败，请求不会触达上游，断言只看选号结果。
	newAccount := func(id, groupID int64) *service.Account {
		return &service.Account{
			ID: id, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1,
			AccountGroups: []service.AccountGroup{{AccountID: id, GroupID: groupID}},
		}
	}

	endpoints := []struct {
		name string
		path string
		body string
		call func(*GatewayHandler, *gin.Context)
	}{
		{
			name: "messages", path: "/v1/messages",
			body: `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hello"}],"max_tokens":5}`,
			call: (*GatewayHandler).Messages,
		},
		{
			name: "count tokens", path: "/v1/messages/count_tokens",
			body: `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hello"}]}`,
			call: (*GatewayHandler).CountTokens,
		},
		{
			name: "responses", path: "/v1/responses",
			body: `{"model":"claude-sonnet-4-5","input":"hello","stream":false}`,
			call: (*GatewayHandler).Responses,
		},
		{
			name: "chat completions", path: "/v1/chat/completions",
			body: `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hello"}],"stream":false}`,
			call: (*GatewayHandler).ChatCompletions,
		},
	}

	for _, ep := range endpoints {
		for _, tc := range []struct {
			name                    string
			claudeOnly, hasFallback bool
			pinned                  bool
			wantGroup, wantAccount  int64
		}{
			{name: "unpinned falls back", claudeOnly: true, hasFallback: true, wantGroup: fallbackGroupID, wantAccount: fallbackAccountID},
			{name: "no configured fallback", claudeOnly: true},
			{name: "pinned rejects cross group fallback", claudeOnly: true, hasFallback: true, pinned: true},
			{name: "pinned eligible group keeps its own account", hasFallback: true, pinned: true, wantGroup: primaryGroupID, wantAccount: primaryAccountID},
		} {
			t.Run(ep.name+"/"+tc.name, func(t *testing.T) {
				primary := &service.Group{
					ID: primaryGroupID, Hydrated: true, Platform: service.PlatformAnthropic,
					Status: service.StatusActive, ClaudeCodeOnly: tc.claudeOnly,
				}
				if tc.hasFallback {
					fallbackID := fallbackGroupID
					primary.FallbackGroupID = &fallbackID
				}
				fallback := &service.Group{
					ID: fallbackGroupID, Hydrated: true, Platform: service.PlatformAnthropic,
					Status: service.StatusActive,
				}

				schedulerCache := &groupScopedSchedulerCache{fakeSchedulerCache: &fakeSchedulerCache{accounts: []*service.Account{
					newAccount(primaryAccountID, primaryGroupID),
					newAccount(fallbackAccountID, fallbackGroupID),
				}}}
				groupRepo := &groupMapRepo{fakeGroupRepo: &fakeGroupRepo{}, groups: map[int64]*service.Group{
					primaryGroupID:  primary,
					fallbackGroupID: fallback,
				}}
				gatewayService := service.NewGatewayService(
					nil, groupRepo, nil, nil, nil, nil, nil, nil, nil,
					service.NewSchedulerSnapshotService(schedulerCache, nil, nil, groupRepo, nil),
					nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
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
					ID: 9320, Key: "pinned-group-fallback-fixture", UserID: 9330, GroupID: &primary.ID, Group: primary, Status: service.StatusActive,
					User: &service.User{ID: 9330, Status: service.StatusActive, Concurrency: 10, Balance: 100},
				}
				keys := service.NewAPIKeyService(&wsRevocationKeyRepo{initial: apiKey}, nil, groupRepo, nil, nil, nil, cfg)
				router := gin.New()
				router.Use(gin.HandlerFunc(middleware.NewAPIKeyAuthMiddleware(keys, nil, cfg)))
				var selected any
				var reachedSelection bool
				router.POST(ep.path, func(c *gin.Context) {
					ep.call(h, c)
					selected, reachedSelection = c.Get(opsAccountIDKey)
				})
				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, ep.path, bytes.NewBufferString(ep.body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+apiKey.Key)
				if tc.pinned {
					req.Header.Set(service.APIKeyGroupHeader, strconv.FormatInt(primaryGroupID, 10))
				}
				router.ServeHTTP(recorder, req)

				queried := schedulerCache.queriedGroupIDs()
				if tc.wantAccount == 0 {
					require.Empty(t, queried, "a rejected request must not query any account pool")
					require.False(t, reachedSelection)
					switch ep.name {
					case "messages", "count tokens":
						if tc.pinned {
							require.Equal(t, http.StatusForbidden, recorder.Code)
						} else {
							require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
						}
						if tc.pinned || ep.name == "messages" {
							require.Contains(t, recorder.Body.String(), service.ErrClaudeCodeOnly.Error())
						}
					default:
						require.Equal(t, http.StatusForbidden, recorder.Code)
						require.Contains(t, recorder.Body.String(), "restricted to Claude Code clients")
					}
					return
				}
				require.True(t, reachedSelection, "body: %s", recorder.Body.String())
				require.Equal(t, tc.wantAccount, selected)
				require.NotEmpty(t, queried)
				for _, groupID := range queried {
					require.Equal(t, tc.wantGroup, groupID)
				}
				require.Equal(t, primaryGroupID, *apiKey.GroupID)
				if tc.hasFallback {
					require.Equal(t, fallbackGroupID, *primary.FallbackGroupID, "request must not mutate persisted fallback")
				}
			})
		}
	}
}

func TestMessagesPromptTooLongKeepsExplicitGroup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, pin := range []bool{false, true} {
		t.Run(strconv.FormatBool(pin), func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/v1/messages" {
					w.WriteHeader(http.StatusRequestEntityTooLarge)
					_, _ = io.WriteString(w, `{"error":{"message":"Fallback account received request"}}`)
					return
				}
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"message":"Prompt is too long"}}`)
			}))
			t.Cleanup(provider.Close)
			target, err := url.Parse(provider.URL)
			require.NoError(t, err)
			upstream := &loopbackAccountHTTPUpstream{client: provider.Client(), target: target}

			primary := &service.Group{ID: 9400, Hydrated: true, Platform: service.PlatformAntigravity, Status: service.StatusActive}
			fallback := &service.Group{ID: 9401, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive}
			primary.FallbackGroupIDOnInvalidRequest = &fallback.ID
			first := &service.Account{
				ID: 9410, Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth,
				Status: service.StatusActive, Schedulable: true, Concurrency: 1,
				AccountGroups: []service.AccountGroup{{AccountID: 9410, GroupID: primary.ID}},
				Credentials:   map[string]any{"access_token": "fixture-oauth", "project_id": "fixture-project"},
			}
			second := &service.Account{
				ID: 9411, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 1,
				AccountGroups: []service.AccountGroup{{AccountID: 9411, GroupID: fallback.ID}},
				Credentials:   map[string]any{"api_key": "fixture-upstream"},
			}
			cache := &groupScopedSchedulerCache{fakeSchedulerCache: &fakeSchedulerCache{accounts: []*service.Account{first, second}}}
			repo := &groupMapRepo{fakeGroupRepo: &fakeGroupRepo{}, groups: map[int64]*service.Group{
				primary.ID: primary, fallback.ID: fallback,
			}}
			cfg := &config.Config{RunMode: config.RunModeSimple}
			gw := service.NewGatewayService(
				nil, repo, nil, nil, nil, nil, nil, nil, cfg,
				service.NewSchedulerSnapshotService(cache, nil, nil, repo, nil),
				nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
			)
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			h := &GatewayHandler{
				gatewayService: gw, billingCacheService: billing, cfg: cfg, maxAccountSwitches: 1,
				antigravityGatewayService: service.NewAntigravityGatewayService(nil, nil, nil, service.NewAntigravityTokenProvider(nil, nil, nil), nil, upstream, nil, nil),
				concurrencyHelper:         NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0),
			}
			key := &service.APIKey{
				ID: 9420, Key: "prompt-length-fixture", UserID: 9430, GroupID: &primary.ID, Group: primary, Status: service.StatusActive,
				User: &service.User{ID: 9430, Status: service.StatusActive, Concurrency: 10, Balance: 100},
			}
			keys := service.NewAPIKeyService(&wsRevocationKeyRepo{initial: key}, nil, repo, nil, nil, nil, cfg)
			router := gin.New()
			router.Use(gin.HandlerFunc(middleware.NewAPIKeyAuthMiddleware(keys, nil, cfg)))
			router.POST("/v1/messages", h.Messages)
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(
				`{"model":"claude-opus-4-6","messages":[{"role":"user","content":"hello"}],"max_tokens":5}`,
			))
			req.Header.Set("Authorization", "Bearer "+key.Key)
			req.Header.Set("Content-Type", "application/json")
			if pin {
				req.Header.Set(service.APIKeyGroupHeader, strconv.FormatInt(primary.ID, 10))
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if pin {
				require.Equal(t, []int64{first.ID}, upstream.accounts)
				require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
				require.NotContains(t, cache.queriedGroupIDs(), fallback.ID)
				require.Contains(t, w.Body.String(), "Prompt is too long")
			} else {
				require.Equal(t, []int64{first.ID, second.ID}, upstream.accounts)
				require.Equal(t, http.StatusRequestEntityTooLarge, w.Code, w.Body.String())
				require.Contains(t, cache.queriedGroupIDs(), fallback.ID)
			}
			require.Equal(t, primary.ID, *key.GroupID)
			require.Equal(t, fallback.ID, *primary.FallbackGroupIDOnInvalidRequest)
		})
	}
}
