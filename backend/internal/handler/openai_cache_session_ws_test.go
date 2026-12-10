//go:build unit

package handler

import (
	"context"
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
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestProcurementWSFailoverCommitsOnlyCompleteTakeover(t *testing.T) {
	for _, mode := range []string{service.OpenAIWSIngressModeCtxPool, service.OpenAIWSIngressModeHTTPBridge} {
		for _, outcome := range []string{"completed", "rejected", "partial-failed", "truncated", "newer-winner"} {
			t.Run(mode+"/"+outcome, func(t *testing.T) {
				clients := issue805Redis(t)
				client := clients()
				cache := repository.NewGatewayCache(client)
				const session = "cache-ws-affinity"
				const groupID int64 = 3131
				const requestBody = `{"type":"response.create","model":"gpt-6-astra","input":"public plain fixture"}`
				sessionHash := service.DeriveSessionHashFromSeed(session)
				bindingKey := "openai:" + sessionHash
				readBinding := func() int64 {
					id, err := cache.GetSessionAccountID(t.Context(), groupID, bindingKey)
					if err != nil {
						require.ErrorIs(t, err, service.ErrStickySessionNotFound)
					}
					return id
				}
				var stage atomic.Int32
				var expected atomic.Int64
				var mu sync.Mutex
				var calls []int64
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var id int64
					_, _ = fmt.Sscanf(r.Header.Get("Authorization"), "Bearer fixture-key-%d", &id)
					failed := stage.Load() == 1 && (id == 1 || outcome == "rejected")
					// A refusal before the WS handshake is still a physical attempt.
					if failed {
						mu.Lock()
						calls = append(calls, id)
						mu.Unlock()
						assert.Equal(t, expected.Load(), readBinding(), "refusal cannot change the session owner")
						w.Header().Set("Content-Type", "application/json")
						if id == 1 {
							w.WriteHeader(http.StatusBadGateway)
						} else {
							w.WriteHeader(http.StatusBadRequest)
						}
						_, _ = io.WriteString(w, `{"error":{"code":"invalid_request_error","message":"fixture unavailable"}}`)
						return
					}
					emit := func(body []byte, write func(string) error) error {
						require.Equal(t, "public plain fixture", gjson.GetBytes(body, "input").String())
						mu.Lock()
						calls = append(calls, id)
						mu.Unlock()
						assert.Equal(t, expected.Load(), readBinding(), "selection and admission must remain provisional")
						if stage.Load() == 1 && outcome == "newer-winner" {
							require.NoError(t, cache.SetSessionAccountID(t.Context(), groupID, bindingKey, 3, time.Minute))
						}
						if stage.Load() == 1 && (outcome == "partial-failed" || outcome == "truncated") {
							if err := write(`{"type":"response.output_text.delta","delta":"partial fixture"}`); err != nil {
								return err
							}
							if outcome == "partial-failed" {
								return write(`{"type":"response.failed","response":{"id":"resp_ws_cache_failed","status":"failed","error":{"code":"server_error","message":"fixture failure after output"}}}`)
							}
							return io.EOF
						}
						return write(`{"type":"response.completed","response":{"id":"resp_ws_cache_complete","model":"gpt-6-astra","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"cache complete"}]}],"usage":{"input_tokens":10,"output_tokens":2}}}`)
					}
					if r.Header.Get("Upgrade") == "websocket" {
						conn, err := coderws.Accept(w, r, nil)
						require.NoError(t, err)
						defer conn.CloseNow()
						for {
							_, body, err := conn.Read(r.Context())
							if err != nil {
								return
							}
							if stage.Load() == 1 && (id == 1 || outcome == "rejected") {
								mu.Lock()
								calls = append(calls, id)
								mu.Unlock()
								assert.Equal(t, expected.Load(), readBinding(), "WS error cannot change the session owner")
								failure := `{"type":"error","status_code":429,"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"fixture retry"}}`
								if outcome == "rejected" && id != 1 {
									failure = `{"type":"error","status_code":400,"error":{"type":"invalid_request_error","code":"invalid_request_error","message":"fixture rejected"}}`
								}
								_ = conn.Write(r.Context(), coderws.MessageText, []byte(failure))
								return
							}
							if err := emit(body, func(event string) error { return conn.Write(r.Context(), coderws.MessageText, []byte(event)) }); err != nil {
								return
							}
						}
					}
					body, err := io.ReadAll(r.Body)
					require.NoError(t, err)
					w.Header().Set("Content-Type", "text/event-stream")
					_ = emit(body, func(event string) error {
						_, err := fmt.Fprintf(w, "data: %s\n\n", event)
						w.(http.Flusher).Flush()
						return err
					})
				}))
				defer upstream.Close()

				threshold, rounds := .8, 1
				group := &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, Hydrated: true, RateMultiplier: 1, ProfitControlEnabled: true}
				group.ProcurementPolicy = &service.ProcurementPolicy{Version: 10, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, Quality: "not_required", Availability: "not_required", TextCost: "not_required", ModelBehavior: "not_required", EvidenceTemplate: &domain.ProcurementEvidenceTemplate{Version: 1, Code: "custom"}, Cache: &domain.ProcurementCacheRequirement{Mode: "current_probe", MinTokenHitRate: &threshold, MinWarmRounds: &rounds}}
				require.NoError(t, group.ProcurementPolicy.Validate())
				repo := &initialAdmissionRepo{cache: cache}
				groupRepo := &procurementSessionGroupRepo{fakeGroupRepo: fakeGroupRepo{group: group}}
				transportConfig := &config.Config{}
				transportConfig.Security.URLAllowlist.AllowInsecureHTTP, transportConfig.Security.URLAllowlist.AllowPrivateHosts = true, true
				h := newInitialAdmissionHandler(t, repo, testutil.NewRealHTTPUpstream(transportConfig), groupRepo)
				cfg := h.cfg
				cfg.Security = transportConfig.Security
				cfg.Gateway.OpenAIWS.Enabled, cfg.Gateway.OpenAIWS.APIKeyEnabled = true, true
				cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2, cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true, true
				cfg.Gateway.OpenAIWS.DialTimeoutSeconds, cfg.Gateway.OpenAIWS.ReadTimeoutSeconds, cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 2, 2, 2
				cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 2
				for i := range repo.accounts {
					a := &repo.accounts[i]
					rate := .1
					a.Type, a.RateMultiplier = service.AccountTypeAPIKey, &rate
					a.Credentials = map[string]any{"api_key": fmt.Sprintf("fixture-key-%d", a.ID), "base_url": upstream.URL}
					a.Extra = map[string]any{"openai_responses_supported": true, "openai_apikey_responses_websockets_v2_enabled": true, "openai_apikey_responses_websockets_v2_mode": mode}
				}
				for range 20 {
					repo.slots.accountSeq = append(repo.slots.accountSeq, true)
				}
				keyContext, _ := newExcelBPSFailoverTestContext(t.Context(), true)
				key, _ := keyContext.Get(string(middleware.ContextKeyAPIKey))
				apiKey := key.(*service.APIKey)
				apiKey.Group = group
				done := make(chan struct{}, 8)
				router := gin.New()
				router.GET("/v1/responses", func(c *gin.Context) {
					defer func() { done <- struct{}{} }()
					c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, group))
					c.Set(string(middleware.ContextKeyAPIKey), apiKey)
					c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID})
					h.ResponsesWebSocket(c)
				})
				server := httptest.NewServer(router)
				defer server.Close()
				run := func(name string) string {
					ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
					defer cancel()
					conn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses", &coderws.DialOptions{HTTPHeader: http.Header{"Session_id": {name}}})
					require.NoError(t, err)
					require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(requestBody)))
					terminal := ""
					for {
						_, event, err := conn.Read(ctx)
						if err != nil {
							t.Logf("websocket terminal read: %v", err)
							break
						}
						typ := gjson.GetBytes(event, "type").String()
						if typ == "response.completed" || typ == "response.failed" || typ == "error" {
							terminal = typ
							break
						}
					}
					if terminal == "response.completed" {
						wantOwner := int64(1)
						switch {
						case stage.Load() == 1 && outcome == "completed":
							wantOwner = 2
						case stage.Load() == 1 && outcome == "newer-winner":
							wantOwner = 3
						case stage.Load() == 2:
							wantOwner = expected.Load()
						}
						require.Eventually(t, func() bool { return readBinding() == wantOwner }, time.Second, 2*time.Millisecond,
							"complete WS turn must commit or retain the current cache-product owner before reconnect; want=%d got=%d stage=%d outcome=%s", wantOwner, readBinding(), stage.Load(), outcome)
					}
					_ = conn.CloseNow()
					select {
					case <-done:
					case <-ctx.Done():
						t.Fatal("websocket handler did not release its turn")
					}
					return terminal
				}
				require.Equal(t, "response.completed", run(session))
				require.EqualValues(t, 1, readBinding())
				expected.Store(1)
				stage.Store(1)
				terminal := run(session)
				want := int64(1)
				if outcome == "completed" || outcome == "newer-winner" {
					require.Equal(t, "response.completed", terminal)
					want = 2
					if outcome == "newer-winner" {
						want = 3
					}
				} else {
					require.NotEqual(t, "response.completed", terminal)
				}
				require.Equal(t, want, readBinding())
				if outcome != "newer-winner" {
					expected.Store(want)
					stage.Store(2)
					require.Equal(t, "response.completed", run(session))
					require.Equal(t, want, readBinding(), "recovered primary must not take back a successful replacement")
					require.Equal(t, "response.completed", run("brand-new-cache-ws-session"))
					mu.Lock()
					require.Equal(t, []int64{1, 1, 2, want, 1}, calls, "new sessions keep native allocation")
					mu.Unlock()
				}
				repo.slots.mu.Lock()
				require.Equal(t, repo.slots.accountAcquireCalls, repo.slots.accountReleaseCalls)
				repo.slots.mu.Unlock()
			})
		}
	}
}
