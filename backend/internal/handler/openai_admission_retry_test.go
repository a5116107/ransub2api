//go:build unit

package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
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
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type initialAdmissionRepo struct {
	excelBPSFailoverAccountRepo
	cache        service.GatewayCache
	changed      map[int64]bool
	readErr      error
	onRead       func()
	updateLatest func(*service.Account)
	initialReads []int64
	slots        *helperConcurrencyCacheStub
}

func (r *initialAdmissionRepo) GetOpenAITurnAdmission(ctx context.Context, id int64) (*service.Account, *service.Account, error) {
	r.initialReads = append(r.initialReads, id)
	if r.onRead != nil {
		r.onRead()
	}
	if r.readErr != nil {
		return nil, nil, r.readErr
	}
	a, err := r.GetByID(ctx, id)
	if a != nil && r.changed[id] {
		a.Extra = maps.Clone(a.Extra)
		a.Extra["openai_excel_bps"] = false
	}
	if a != nil && r.updateLatest != nil {
		r.updateLatest(a)
	}
	return a, nil, err
}

func newInitialAdmissionHandler(t *testing.T, repo *initialAdmissionRepo, upstream service.HTTPUpstream, groups ...service.GroupRepository) *OpenAIGatewayHandler {
	t.Helper()
	for id := int64(1); id <= 2; id++ {
		repo.accounts = append(repo.accounts, service.Account{
			ID: id, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, GroupIDs: []int64{3131}, Priority: int(id), Concurrency: 1,
			Credentials: map[string]any{"access_token": fmt.Sprintf("test-token-%d", id), "chatgpt_account_id": fmt.Sprintf("test-account-%d", id)},
			Extra:       map[string]any{"openai_excel_bps": true},
		})
	}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	repo.slots = &helperConcurrencyCacheStub{accountSeq: []bool{true, true, true}}
	concurrency := service.NewConcurrencyService(repo.slots)
	var snapshot *service.SchedulerSnapshotService
	if len(groups) > 0 {
		accounts := make([]*service.Account, 0, len(repo.accounts))
		for i := range repo.accounts {
			accounts = append(accounts, &repo.accounts[i])
		}
		snapshot = service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: accounts}, nil, repo, groups[0], cfg)
	}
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

type encryptedHTTPBindingCache struct {
	testutil.StubGatewayCache
	mu       sync.Mutex
	bindings map[string]int64
}

func (s *encryptedHTTPBindingCache) GetSessionAccountID(_ context.Context, groupID int64, key string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id := s.bindings[fmt.Sprintf("%d:%s", groupID, key)]; id > 0 {
		return id, nil
	}
	return 0, service.ErrStickySessionNotFound
}

func (s *encryptedHTTPBindingCache) SetSessionAccountID(_ context.Context, groupID int64, key string, id int64, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bindings == nil {
		s.bindings = make(map[string]int64)
	}
	s.bindings[fmt.Sprintf("%d:%s", groupID, key)] = id
	return nil
}

func (s *encryptedHTTPBindingCache) DeleteSessionAccountID(_ context.Context, groupID int64, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.bindings, fmt.Sprintf("%d:%s", groupID, key))
	return nil
}

func (s *encryptedHTTPBindingCache) snapshot() map[string]int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.bindings)
}

func TestEncryptedHTTPFailoverOnlyCommitsSuccessfulReplacement(t *testing.T) {
	for _, outcome := range []string{"rejected", "completed", "partial-failed", "truncated"} {
		for _, passthrough := range []bool{false, true} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/passthrough=%t/stream=%t", outcome, passthrough, stream), func(t *testing.T) {
					cache := &encryptedHTTPBindingCache{}
					repo := &initialAdmissionRepo{cache: cache}
					upstream := &excelBPSFailoverUpstream{answer: func(call int) *http.Response {
						switch call {
						case 1:
							return &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"server_error","message":"fixture upstream unavailable"}}`))}
						case 2:
							if outcome == "rejected" {
								return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"invalid_encrypted_content","message":"fixture encrypted history rejected"}}`))}
							}
							if outcome != "completed" {
								wire := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"partial answer\"}\n\n"
								if outcome == "partial-failed" {
									wire += "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"fixture failure after output\"}}}\n\n"
								}
								return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(wire))}
							}
							return excelBPSCompleted()
						default:
							return excelBPSCompleted()
						}
					}}
					h := newInitialAdmissionHandler(t, repo, upstream)
					repo.slots.accountSeq = []bool{true, true, true, true}
					for i := range repo.accounts {
						a := &repo.accounts[i]
						a.Type = service.AccountTypeAPIKey
						a.Credentials = map[string]any{"api_key": fmt.Sprintf("fixture-key-%d", a.ID), "base_url": "https://fixture.example.test"}
						a.Extra = map[string]any{"openai_passthrough": passthrough}
					}
					request := func(encrypted bool) string {
						c, rec := newExcelBPSFailoverTestContext(t.Context(), stream)
						c.Request.Header.Set("session_id", "history-affinity-regression")
						input := `[{"role":"user","content":"hello"}]`
						if encrypted {
							// Two unlocated opaque items must not be discarded to
							// manufacture recovery. Only the binding timing changes.
							input = `[{"type":"reasoning","encrypted_content":"fixture-one"},{"type":"reasoning","encrypted_content":"fixture-two"},{"role":"user","content":"continue"}]`
						}
						body := fmt.Sprintf(`{"model":"gpt-6-astra","stream":%t,"input":%s}`, stream, input)
						c.Request.Body = io.NopCloser(strings.NewReader(body))
						c.Request.ContentLength = int64(len(body))
						h.Responses(c)
						return rec.Body.String()
					}
					require.Contains(t, request(false), "resp_bps_failover")
					original := cache.snapshot()
					require.Len(t, original, 1)
					for _, id := range original {
						require.Equal(t, int64(1), id)
					}
					upstream.onDo = func(_ int) {
						require.Equal(t, original, cache.snapshot(), "dispatch does not prove that the replacement completed successfully")
					}
					replacement := request(true)
					upstream.onDo = nil
					require.Equal(t, []int64{1, 1, 2}, upstream.calls())
					for _, body := range upstream.bodies[1:] {
						require.Contains(t, string(body), "fixture-one")
						require.Contains(t, string(body), "fixture-two")
					}
					wantAccount := int64(1)
					if outcome == "completed" {
						require.Contains(t, replacement, "resp_bps_failover")
						wantAccount = 2
						for key := range original {
							original[key] = wantAccount
						}
					} else {
						require.NotContains(t, replacement, "resp_bps_failover", "the replacement must really fail")
					}
					require.Equal(t, original, cache.snapshot(), "only a successful replacement becomes the next turn's sticky target")
					require.Contains(t, request(true), "resp_bps_failover")
					require.Equal(t, []int64{1, 1, 2, wantAccount}, upstream.calls(), "the next turn returns to the last successfully bound route")
					require.Equal(t, original, cache.snapshot())
					repo.slots.mu.Lock()
					defer repo.slots.mu.Unlock()
					require.Equal(t, repo.slots.accountAcquireCalls, repo.slots.accountReleaseCalls)
				})
			}
		}
	}
}

func TestOpenAIInitialAdmissionReselectsBeforeSending(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, chat := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("chat=%t/stream=%t", chat, stream), func(t *testing.T) {
				repo := &initialAdmissionRepo{changed: map[int64]bool{1: true}}
				upstream := &excelBPSFailoverUpstream{answer: func(int) *http.Response {
					resp := excelBPSCompleted()
					wire, _ := io.ReadAll(resp.Body)
					_ = resp.Body.Close()
					delta := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"done\",\"output_index\":0,\"content_index\":0}\n\n"
					resp.Body = io.NopCloser(strings.NewReader(delta + string(wire)))
					return resp
				}}
				h := newInitialAdmissionHandler(t, repo, upstream)
				c, rec := newExcelBPSFailoverTestContext(context.Background(), stream)
				if chat {
					// Exercise the same Chat Completions messages shape as model tests.
					body := fmt.Sprintf(`{"model":"gpt-6-astra","stream":%t,"messages":[{"role":"user","content":"hello"}]}`, stream)
					c.Request.Body = io.NopCloser(strings.NewReader(body))
					c.Request.ContentLength = int64(len(body))
					c.Request.URL.Path = "/v1/chat/completions"
					h.ChatCompletions(c)
				} else {
					h.Responses(c)
				}
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Contains(t, rec.Body.String(), "done")
				require.Equal(t, []int64{2}, upstream.calls(), "the stale route must never be sent")
				require.Equal(t, int64(1), repo.initialReads[0])
				repo.slots.mu.Lock()
				acquired, released := repo.slots.accountAcquireCalls, repo.slots.accountReleaseCalls
				repo.slots.mu.Unlock()
				require.Equal(t, 2, acquired)
				require.Equal(t, acquired, released, "both rejected and successful attempts release their slots")
				require.NotContains(t, rec.Body.String(), "admission_unavailable")
				_, recordedUpstreamError := c.Get(service.OpsUpstreamErrorsKey)
				require.False(t, recordedUpstreamError, "a local route change is not an upstream failure")
			})
		}
	}
}

func TestOpenAIInitialAdmissionStopsRedirectReplay(t *testing.T) {
	for _, code := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var first, replay atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/replay" {
					replay.Add(1)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				first.Add(1)
				http.Redirect(w, r, "/replay", code)
			}))
			defer server.Close()
			cfg := &config.Config{}
			cfg.Security.URLAllowlist.AllowPrivateHosts = true
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			repo := &initialAdmissionRepo{}
			h := newInitialAdmissionHandler(t, repo, testutil.NewRealHTTPUpstream(cfg))
			h.cfg.Security = cfg.Security
			for i := range repo.accounts {
				a := &repo.accounts[i]
				rate := .1
				a.RateMultiplier, a.Type = &rate, service.AccountTypeAPIKey
				a.Credentials = map[string]any{"api_key": "fixture", "base_url": server.URL}
				a.Extra = map[string]any{"openai_responses_supported": true}
			}
			group := &service.Group{ID: 3131, Platform: service.PlatformOpenAI, Status: service.StatusActive,
				Hydrated: true, RateMultiplier: .5, ProfitControlEnabled: true, ProfitMinMargin: .1, ProfitSafetyBuffer: .1}
			ctx := context.WithValue(t.Context(), ctxkey.Group, group)
			c, _ := newExcelBPSFailoverTestContext(context.WithValue(ctx, ctxkey.UserID, int64(100)), false)
			key, ok := c.Get(string(middleware.ContextKeyAPIKey))
			require.True(t, ok)
			assertions.Type[*service.APIKey](t, key).Group = group
			const body = `{"model":"gpt-6-astra","stream":false,"input":"fixture"}`
			c.Request.Body, c.Request.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
			h.Responses(c)
			require.EqualValues(t, 1, first.Load())
			require.Zero(t, replay.Load(), "a gated POST cannot follow a redirect inside Client.Do")
		})
	}
}

func TestOpenAIInitialAdmissionReselectsChangedProfitBeforeSending(t *testing.T) {
	for _, chat := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			for _, change := range []string{"purchase-rate", "account-sale"} {
				boundaries := []string{"initial", "prepared", "wire", "passthrough"}
				if chat {
					boundaries = []string{"initial", "wire", "passthrough"}
				} // Chat has no separate request-builder admission.
				for _, boundary := range boundaries {
					t.Run(fmt.Sprintf("chat=%t/stream=%t/%s/%s", chat, stream, change, boundary), func(t *testing.T) {
						type sentRequest struct {
							authorization string
							body          []byte
						}
						sent := make(chan sentRequest, 4)
						server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							body, err := io.ReadAll(r.Body)
							if err != nil {
								w.WriteHeader(http.StatusBadRequest)
								return
							}
							sent <- sentRequest{r.Header.Get("Authorization"), body}
							response := excelBPSCompleted()
							defer func() { _ = response.Body.Close() }()
							w.Header().Set("Content-Type", "text/event-stream")
							_, _ = fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"done\",\"output_index\":0,\"content_index\":0}\n\n")
							_, _ = io.Copy(w, response.Body)
						}))
						defer server.Close()
						transportConfig := &config.Config{}
						transportConfig.Security.URLAllowlist.AllowPrivateHosts = true
						transportConfig.Security.URLAllowlist.AllowInsecureHTTP = true
						reads, changeAt := 0, 1
						if boundary != "initial" {
							changeAt = 2
						}
						if boundary == "wire" && !chat {
							changeAt = 3
						}
						repo := &initialAdmissionRepo{updateLatest: func(account *service.Account) {
							if account.ID != 1 {
								return
							}
							reads++
							if reads < changeAt {
								return
							}
							if change == "purchase-rate" {
								rate := .6
								account.RateMultiplier = &rate
							} else {
								rate := 2.0
								account.GroupRateMultiplier = &rate
							}
						}}
						h := newInitialAdmissionHandler(t, repo, testutil.NewRealHTTPUpstream(transportConfig))
						h.cfg.Security = transportConfig.Security
						for i := range repo.accounts {
							account := &repo.accounts[i]
							rate := .1
							account.RateMultiplier = &rate
							account.Type = service.AccountTypeAPIKey
							account.Credentials = map[string]any{"api_key": fmt.Sprintf("fixture-key-%d", account.ID), "base_url": server.URL}
							account.Extra = map[string]any{"openai_responses_supported": true, "openai_passthrough": boundary == "passthrough"}
						}
						group := &service.Group{ID: 3131, Platform: service.PlatformOpenAI, Status: service.StatusActive,
							Hydrated: true, RateMultiplier: .5, ProfitControlEnabled: true, ProfitMinMargin: .1, ProfitSafetyBuffer: .1}
						ctx := context.WithValue(t.Context(), ctxkey.Group, group)
						ctx = context.WithValue(ctx, ctxkey.UserID, int64(100))
						body := fmt.Sprintf(`{"model":"gpt-6-astra","stream":%t,"input":"public-fixture-history"}`, stream)
						if chat {
							body = fmt.Sprintf(`{"model":"gpt-6-astra","stream":%t,"messages":[{"role":"user","content":"public-fixture-history"}]}`, stream)
						}
						run := func() (*gin.Context, *httptest.ResponseRecorder) {
							c, rec := newExcelBPSFailoverTestContext(ctx, stream)
							key, exists := c.Get(string(middleware.ContextKeyAPIKey))
							require.True(t, exists)
							assertions.Type[*service.APIKey](t, key).Group = group
							c.Request.Body, c.Request.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
							if chat {
								c.Request.URL.Path = "/v1/chat/completions"
								h.ChatCompletions(c)
							} else {
								h.Responses(c)
							}
							return c, rec
						}
						c, rec := run()
						require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
						require.Contains(t, rec.Body.String(), "done")
						require.Len(t, sent, 1, "only the qualified replacement may generate upstream")
						require.Equal(t, changeAt, reads, "the fixture must change price at the intended real admission boundary")
						request := <-sent
						require.Equal(t, "Bearer fixture-key-2", request.authorization)
						require.Contains(t, string(request.body), "public-fixture-history", "reselection must not discard client history")
						sale := h.gatewayService.ResolveUserGroupRateMultiplier(c.Request.Context(), 100, group.ID, 9)
						require.Equal(t, .5, sale, "account reselection retains the customer's admitted price")
						repo.updateLatest = nil
						_, recovered := run()
						require.Equal(t, http.StatusOK, recovered.Code, recovered.Body.String())
						require.Len(t, sent, 1)
						require.Equal(t, "Bearer fixture-key-1", (<-sent).authorization, "recovered price can serve a new request without sticky exclusion")
						repo.slots.mu.Lock()
						acquired, released := repo.slots.accountAcquireCalls, repo.slots.accountReleaseCalls
						repo.slots.mu.Unlock()
						require.Equal(t, 3, acquired)
						require.Equal(t, acquired, released)
						_, recorded := c.Get(service.OpsUpstreamErrorsKey)
						require.False(t, recorded, "a local price veto is not an upstream outage")
					})
				}
			}
		}
	}
}

func TestStreamOnlyRetryKeepsUpstreamLimit(t *testing.T) {
	repo := &initialAdmissionRepo{}
	upstream := &excelBPSFailoverUpstream{answer: func(call int) *http.Response {
		repo.accounts[0].StreamOnly = true
		return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"17"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"too many requests"}}`))}
	}}
	h := newInitialAdmissionHandler(t, repo, upstream)
	repo.accounts = repo.accounts[:1]
	account := &repo.accounts[0]
	account.Type = service.AccountTypeAPIKey
	account.Credentials = map[string]any{"api_key": "fixture", "base_url": "https://api.example.test", "pool_mode": true, "pool_mode_retry_count": 1, "pool_mode_retry_status_codes": []any{float64(429)}}
	account.Extra = nil
	c, rec := newExcelBPSFailoverTestContext(service.WithRequestStreamMode(t.Context(), service.RequestStreamModeNonStream), false)
	body := `{"model":"gpt-6-astra","input":"hello","stream":false}`
	c.Request.Body = io.NopCloser(strings.NewReader(body))
	c.Request.ContentLength = int64(len(body))
	h.Responses(c)
	require.Equal(t, []int64{1}, upstream.calls(), rec.Body.String())
	require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
	require.Equal(t, "17", rec.Header().Get("Retry-After"))
}

func TestOpenAIBareServerFailureSwitchesOnlyBeforeOutput(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			for _, outcome := range []string{"server_error", "partial_output", "policy"} {
				t.Run(fmt.Sprintf("passthrough=%t/stream=%t/%s", passthrough, stream, outcome), func(t *testing.T) {
					repo := &initialAdmissionRepo{}
					upstream := &excelBPSFailoverUpstream{answer: func(call int) *http.Response {
						if call > 0 {
							return excelBPSCompleted()
						}
						body := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_failed\"}}\n\n"
						if outcome == "partial_output" && stream {
							body += "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"partial answer\"}\n\n"
						}
						code := "internal_server_error"
						if outcome == "policy" {
							code = "content_policy_violation"
						}
						body += fmt.Sprintf("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"server_error\",\"code\":%q,\"message\":\"siwc executor: stream ended without terminal event\"}}\n\n", code)
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}
					}}
					h := newInitialAdmissionHandler(t, repo, upstream)
					for i := range repo.accounts {
						a := &repo.accounts[i]
						a.Type = service.AccountTypeAPIKey
						a.Credentials = map[string]any{"api_key": fmt.Sprintf("fixture-key-%d", a.ID), "base_url": "https://api.example.test"}
						a.Extra = map[string]any{"openai_passthrough": passthrough}
					}
					c, rec := newExcelBPSFailoverTestContext(context.Background(), stream)
					body := fmt.Sprintf(`{"model":"gpt-6-astra","input":"hello","stream":%t}`, stream)
					c.Request.Body = io.NopCloser(strings.NewReader(body))
					c.Request.ContentLength = int64(len(body))
					h.Responses(c)
					if outcome == "policy" || (outcome == "partial_output" && stream) {
						require.Equal(t, []int64{1}, upstream.calls())
						require.NotContains(t, rec.Body.String(), "resp_bps_failover")
						if stream && outcome == "partial_output" {
							require.Contains(t, rec.Body.String(), "partial answer")
						}
					} else {
						require.Equal(t, []int64{1, 2}, upstream.calls(), rec.Body.String())
						require.Equal(t, http.StatusOK, rec.Code)
						require.Contains(t, rec.Body.String(), "resp_bps_failover")
						require.NotContains(t, rec.Body.String(), "resp_failed")
						require.NotContains(t, rec.Body.String(), "internal_server_error")
					}
					repo.slots.mu.Lock()
					defer repo.slots.mu.Unlock()
					require.Equal(t, repo.slots.accountAcquireCalls, repo.slots.accountReleaseCalls)
				})
			}
		}
	}
}

func TestOpenAIInitialAdmissionReselectsDisabledAccountBeforeSending(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*service.Account)
	}{
		{"disabled", func(a *service.Account) { a.Schedulable = false }},
		{"pool_bound", func(a *service.Account) {
			a.Extra = maps.Clone(a.Extra)
			a.Extra["upstream_pool_id"] = 7
			a.Extra["upstream_pool_concurrency"] = 2
		}},
		{"paused", func(a *service.Account) { a.PerformancePaused = true }},
	} {
		for _, chat := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/chat=%t", tc.name, chat), func(t *testing.T) {
				repo := &initialAdmissionRepo{updateLatest: func(a *service.Account) {
					if a.ID == 1 {
						tc.change(a)
					}
				}}
				upstream := &excelBPSFailoverUpstream{answer: func(int) *http.Response { return excelBPSCompleted() }}
				h := newInitialAdmissionHandler(t, repo, upstream)
				c, rec := newExcelBPSFailoverTestContext(context.Background(), false)
				if chat {
					c.Request.URL.Path = "/v1/chat/completions"
					h.ChatCompletions(c)
				} else {
					h.Responses(c)
				}
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Equal(t, []int64{2}, upstream.calls(), "the ineligible account must not send; another eligible account serves")
				repo.slots.mu.Lock()
				defer repo.slots.mu.Unlock()
				require.Equal(t, 2, repo.slots.accountAcquireCalls)
				require.Equal(t, repo.slots.accountAcquireCalls, repo.slots.accountReleaseCalls)
			})
		}
	}
}

func TestPrismSharedKeyAdmissionReselectsBeforeSending(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var adapterCalls atomic.Int32
	adapter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		adapterCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(adapter.Close)
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			repo := &initialAdmissionRepo{}
			upstream := &excelBPSFailoverUpstream{answer: func(int) *http.Response {
				resp := excelBPSCompleted()
				wire, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				resp.Body = io.NopCloser(strings.NewReader(strings.ReplaceAll(string(wire), "gpt-6-astra", "gpt-6.1-sol")))
				return resp
			}}
			h := newInitialAdmissionHandler(t, repo, upstream)
			repo.accounts[0].Extra = map[string]any{"openai_prism_browser": true}
			repo.accounts[1].Extra = map[string]any{"openai_passthrough": true}
			h.cfg.Gateway.PrismBrowser = config.GatewayPrismBrowserConfig{Enabled: true, BaseURL: adapter.URL + "/v1", APIKey: "fixture"}
			h.cfg.Gateway.UpstreamKeyConcurrency = config.UpstreamKeyConcurrencyConfig{Revision: 1, Limits: map[string]int{config.UpstreamKeyFingerprint("fixture-supplier"): 1}}
			c, rec := newExcelBPSFailoverTestContext(context.Background(), stream)
			body := fmt.Sprintf(`{"model":"gpt-6.1-sol","stream":%t,"input":"hello"}`, stream)
			c.Request.Body = io.NopCloser(strings.NewReader(body))
			c.Request.ContentLength = int64(len(body))
			h.Responses(c)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "done")
			require.Equal(t, []int64{2}, upstream.calls(), "only the second account may send")
			require.Zero(t, adapterCalls.Load())
			require.NotContains(t, rec.Body.String(), "admission_unavailable")
			_, recorded := c.Get(service.OpsUpstreamErrorsKey)
			require.False(t, recorded, "local admission is not an upstream failure")
		})
	}
}

func TestOpenAIResponses_HTTPContinuationScopeRejectsAndRecovers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &initialAdmissionRepo{cache: testutil.NewRedisGatewayCache(t)}
	upstream := &excelBPSFailoverUpstream{answer: func(int) *http.Response { return excelBPSCompleted() }}
	h := newInitialAdmissionHandler(t, repo, upstream)
	repo.accounts = repo.accounts[:1]
	account := &repo.accounts[0]
	account.Type = service.AccountTypeAPIKey
	account.Credentials = map[string]any{"api_key": "creation-fixture", "base_url": "https://supplier.invalid/v1"}
	account.Extra = map[string]any{}
	origin := service.OpenAIResponseOwner{UserID: 100, APIKeyID: 99, Scope: service.OpenAIWSContinuationScope{
		AccountID: account.ID, RouteFingerprint: service.AccountRouteFingerprint(account), Model: "gpt-6-astra"}}
	require.NoError(t, h.gatewayService.BindOpenAIResponseOwner(t.Context(), 3131, "resp_http_scope", origin))
	require.NoError(t, service.NewOpenAIWSStateStore(repo.cache).BindResponseAccount(t.Context(), 3131, "resp_http_scope", account.ID, time.Minute))
	for _, changed := range []bool{true, false} {
		account.Credentials["api_key"] = "creation-fixture"
		if changed {
			account.Credentials["api_key"] = "replacement-fixture"
		}
		c, rec := newExcelBPSFailoverTestContext(t.Context(), false)
		body := `{"model":"gpt-6-astra","stream":false,"previous_response_id":"resp_http_scope","input":"continue"}`
		c.Request.Body = io.NopCloser(strings.NewReader(body))
		c.Request.ContentLength = int64(len(body))
		h.Responses(c)
		if changed {
			require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "admission_unavailable")
			require.Empty(t, upstream.calls(), "scope mismatch must not send or switch upstream")
			_, recordedUpstreamError := c.Get(service.OpsUpstreamErrorsKey)
			require.False(t, recordedUpstreamError, "scope mismatch is not a provider failure")
		} else {
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "done")
			require.Equal(t, []int64{account.ID}, upstream.calls())
		}
	}
	repo.slots.mu.Lock()
	acquired, released := repo.slots.accountAcquireCalls, repo.slots.accountReleaseCalls
	repo.slots.mu.Unlock()
	require.Equal(t, 2, acquired)
	require.Equal(t, acquired, released, "denied and recovered requests must both release their slots")
}

func TestOpenAIInitialAdmissionRetryBoundaries(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, rejection := range []string{"binding", "profit"} {
		for _, chat := range []bool{false, true} {
			for _, kind := range []string{"budget", "all_changed", "database_error", "cancel", "downstream_written", "conversation"} {
				t.Run(fmt.Sprintf("%s/chat=%t/%s", rejection, chat, kind), func(t *testing.T) {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					repo := &initialAdmissionRepo{changed: map[int64]bool{1: true}}
					upstream := &excelBPSFailoverUpstream{answer: func(int) *http.Response { return excelBPSCompleted() }}
					h := newInitialAdmissionHandler(t, repo, upstream)
					c, rec := newExcelBPSFailoverTestContext(ctx, false)
					if rejection == "profit" {
						repo.changed = nil
						repo.updateLatest = func(a *service.Account) {
							if a.ID == 1 || kind == "all_changed" {
								rate := .6
								a.RateMultiplier = &rate
							}
						}
						for i := range repo.accounts {
							rate := .1
							repo.accounts[i].RateMultiplier = &rate
						}
						group := &service.Group{ID: 3131, Platform: service.PlatformOpenAI, Status: service.StatusActive,
							Hydrated: true, RateMultiplier: .5, ProfitControlEnabled: true}
						ctx = context.WithValue(ctx, ctxkey.Group, group)
						c.Request = c.Request.WithContext(ctx)
						key, _ := c.Get(string(middleware.ContextKeyAPIKey))
						assertions.Type[*service.APIKey](t, key).Group = group
					}
					switch kind {
					case "budget":
						h.maxAccountSwitches = 0
					case "all_changed":
						if rejection == "binding" {
							repo.changed[2] = true
						}
					case "database_error":
						repo.readErr = errors.New("test database unavailable")
					case "cancel":
						repo.onRead = cancel
					case "downstream_written":
						repo.onRead = func() { c.Writer.WriteHeaderNow() }
					case "conversation":
						c.Request.Body = http.NoBody
						body := `{"model":"gpt-6-astra","input":"hello","conversation":"conv_test"}`
						c.Request.Body = io.NopCloser(strings.NewReader(body))
						c.Request.ContentLength = int64(len(body))
					}
					if chat {
						c.Request.URL.Path = "/v1/chat/completions"
						h.ChatCompletions(c)
					} else {
						h.Responses(c)
					}
					require.Empty(t, upstream.calls(), "unsafe/exhausted admission must not send")
					if kind == "all_changed" {
						require.Equal(t, []int64{1, 2}, repo.initialReads)
					} else {
						require.Equal(t, []int64{1}, repo.initialReads)
					}
					if kind != "cancel" && kind != "downstream_written" {
						require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
						require.Contains(t, rec.Body.String(), "admission_unavailable")
					}
				})
			}
		}
	}
}

func TestOpenAIInitialAdmissionCannotReplayContinuationOrOutput(t *testing.T) {
	for _, rejection := range []string{"binding", "profit"} {
		for _, kind := range []string{"previous_response_id", "conversation", "partial_result", "written", "canceled", "budget", "already_excluded", "later_send"} {
			t.Run(rejection+"/"+kind, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				repo := &initialAdmissionRepo{changed: map[int64]bool{1: true}}
				upstream := &excelBPSFailoverUpstream{answer: func(int) *http.Response { t.Fatal("unexpected upstream call"); return nil }}
				h := newInitialAdmissionHandler(t, repo, upstream)
				c, _ := newExcelBPSFailoverTestContext(ctx, false)
				if rejection == "profit" {
					repo.changed = nil
					repo.updateLatest = func(a *service.Account) {
						if a.ID == 1 {
							rate := .6
							a.RateMultiplier = &rate
						}
					}
					for i := range repo.accounts {
						rate := .1
						repo.accounts[i].RateMultiplier = &rate
					}
					group := &service.Group{ID: 3131, Platform: service.PlatformOpenAI, Status: service.StatusActive,
						Hydrated: true, RateMultiplier: .5, ProfitControlEnabled: true}
					ctx = context.WithValue(ctx, ctxkey.Group, group)
					c.Request = c.Request.WithContext(ctx)
					key, _ := c.Get(string(middleware.ContextKeyAPIKey))
					assertions.Type[*service.APIKey](t, key).Group = group
					ctx, _ = h.gatewayService.WithOpenAIRequestPricingContext(ctx, &group.ID)
				}
				account, err := repo.GetByID(ctx, 1)
				require.NoError(t, err)
				_, admissionErr := h.gatewayService.Forward(ctx, c, account, []byte(`{"model":"gpt-6-astra"}`))
				require.True(t, service.IsOpenAIInitialAdmissionRejection(admissionErr))
				body := []byte(`{"model":"gpt-6-astra","input":"hello"}`)
				excluded := map[int64]struct{}{}
				switches, budget := 0, 2
				var result *service.OpenAIForwardResult
				switch kind {
				case "previous_response_id":
					body = []byte(`{"previous_response_id":"resp_test"}`)
				case "conversation":
					body = []byte(`{"conversation":{"id":"conv_test"}}`)
				case "partial_result":
					result = &service.OpenAIForwardResult{}
				case "written":
					_, err = c.Writer.Write([]byte(": heartbeat\n\n"))
					require.NoError(t, err)
				case "canceled":
					cancel()
				case "budget":
					budget = 0
				case "already_excluded":
					excluded[1] = struct{}{}
				case "later_send":
					admissionErr = &service.OpenAITurnAdmissionError{Reason: "account_binding_changed"}
				}
				require.False(t, retryOpenAIInitialAdmission(c, admissionErr, result, body, 1, excluded, &switches, budget))
				require.Zero(t, switches)
				require.Empty(t, upstream.calls())
			})
		}
	}
}

// This fixture supplies only saved cache evidence. Real HTTP forwarding,
// scheduler/admission, terminal classification and session binding are native.
type procurementSessionGroupRepo struct {
	fakeGroupRepo
	cacheUnavailable atomic.Bool
}

func (r *procurementSessionGroupRepo) ReadProcurementCacheScopeEvidence(_ context.Context, account *service.Account, scope service.AvailabilityRequestScope) (*service.ProcurementCacheScopeEvidence, error) {
	if r.cacheUnavailable.Load() {
		return nil, errors.New("synthetic saved cache evidence unavailable")
	}
	at, rate := time.Now(), .9
	until := at.Add(time.Minute)
	return &service.ProcurementCacheScopeEvidence{Version: 1, AccountID: account.ID, Scope: scope, State: "current", Reason: "observation_current", Source: "synthetic_upstream_reported_usage", EvaluatedAt: at, ValidUntil: &until, PlanID: 1, ResultID: 1, WarmRounds: 2, TokenHitRate: &rate, RequestHitRate: &rate}, nil
}

func TestProcurementHTTPFailoverCommitsOnlyCompleteTakeover(t *testing.T) {
	for _, outcome := range []string{"completed", "rejected", "partial-failed", "truncated"} {
		for _, route := range []string{"responses_standard", "responses_passthrough", "chat_raw"} {
			passthrough, chat := route == "responses_passthrough", route == "chat_raw"
			t.Run(fmt.Sprintf("%s/%s", outcome, route), func(t *testing.T) {
				cache := &encryptedHTTPBindingCache{}
				var stage atomic.Int32
				var mu sync.Mutex
				var calls []int64
				var expected map[string]int64
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					_, _ = io.Copy(io.Discard, req.Body)
					if chat {
						require.Equal(t, "/v1/chat/completions", req.URL.Path)
					}
					var id int64
					_, _ = fmt.Sscanf(req.Header.Get("Authorization"), "Bearer fixture-key-%d", &id)
					mu.Lock()
					calls = append(calls, id)
					if !maps.Equal(expected, cache.snapshot()) {
						t.Errorf("binding changed before complete reply: got %v want %v", cache.snapshot(), expected)
					}
					mu.Unlock()
					if stage.Load() == 1 && id == 1 {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusBadGateway)
						_, _ = io.WriteString(w, `{"error":{"code":"server_error","message":"fixture unavailable"}}`)
						return
					}
					if stage.Load() == 1 && outcome == "rejected" {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusBadRequest)
						_, _ = io.WriteString(w, `{"error":{"code":"invalid_request_error","message":"fixture rejected"}}`)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					if chat {
						if stage.Load() == 1 && outcome != "completed" {
							_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl_partial\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial answer\"},\"finish_reason\":null}]}\n\n")
							if outcome == "partial-failed" {
								_, _ = io.WriteString(w, "data: {\"error\":{\"message\":\"fixture stream failure\",\"type\":\"server_error\"}}\n\n")
							}
							return
						}
						_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl_cache_takeover\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"cache complete\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2,\"total_tokens\":12}}\n\ndata: [DONE]\n\n")
						return
					}
					if stage.Load() == 1 && outcome != "completed" {
						_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"partial answer\"}\n\n")
						if outcome == "partial-failed" {
							_, _ = io.WriteString(w, "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"fixture after output\"}}}\n\n")
						}
						return
					}
					resp := excelBPSCompleted()
					defer resp.Body.Close()
					_, _ = io.Copy(w, resp.Body)
				}))
				defer server.Close()
				group := &service.Group{ID: 3131, Platform: service.PlatformOpenAI, Status: service.StatusActive, Hydrated: true, RateMultiplier: 1, ProfitControlEnabled: true}
				threshold, rounds := .8, 1
				group.ProcurementPolicy = &service.ProcurementPolicy{Version: 10, Revision: 1, Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, Quality: "not_required", Availability: "not_required", TextCost: "not_required", ModelBehavior: "not_required", EvidenceTemplate: &domain.ProcurementEvidenceTemplate{Version: 1, Code: "custom"}, Cache: &domain.ProcurementCacheRequirement{Mode: "current_probe", MinTokenHitRate: &threshold, MinWarmRounds: &rounds}}
				require.NoError(t, group.ProcurementPolicy.Validate())
				repo := &initialAdmissionRepo{cache: cache}
				transport := &config.Config{}
				transport.Security.URLAllowlist.AllowPrivateHosts, transport.Security.URLAllowlist.AllowInsecureHTTP = true, true
				h := newInitialAdmissionHandler(t, repo, testutil.NewRealHTTPUpstream(transport), &procurementSessionGroupRepo{fakeGroupRepo: fakeGroupRepo{group: group}})
				h.cfg.Security = transport.Security
				repo.slots.accountSeq = []bool{true, true, true, true, true, true, true, true}
				for i := range repo.accounts {
					a := &repo.accounts[i]
					rate := .1
					a.Type, a.RateMultiplier = service.AccountTypeAPIKey, &rate
					a.Credentials = map[string]any{"api_key": fmt.Sprintf("fixture-key-%d", a.ID), "base_url": server.URL}
					a.Extra = map[string]any{"openai_responses_supported": true, "openai_passthrough": passthrough}
					if chat {
						a.Extra["openai_responses_mode"] = "force_chat_completions"
					}
				}
				run := func(session string) *httptest.ResponseRecorder {
					mu.Lock()
					expected = cache.snapshot()
					mu.Unlock()
					ctx := context.WithValue(t.Context(), ctxkey.Group, group)
					c, rec := newExcelBPSFailoverTestContext(ctx, true)
					key, _ := c.Get(string(middleware.ContextKeyAPIKey))
					assertions.Type[*service.APIKey](t, key).Group = group
					body := `{"model":"gpt-6-astra","stream":true,"input":"public plain fixture"}`
					if chat {
						body = `{"model":"gpt-6-astra","stream":true,"messages":[{"role":"user","content":"public plain fixture"}]}`
						c.Request.URL.Path = "/v1/chat/completions"
					}
					c.Request.Header.Set("session_id", session)
					c.Request.Body, c.Request.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
					if chat {
						h.ChatCompletions(c)
					} else {
						h.Responses(c)
					}
					return rec
				}
				completedID := "resp_bps_failover"
				if chat {
					completedID = "chatcmpl_cache_takeover"
				}
				require.Contains(t, run("cache-affinity").Body.String(), completedID)
				initial := cache.snapshot()
				require.Len(t, initial, 1)
				for _, id := range initial {
					require.EqualValues(t, 1, id)
				}
				stage.Store(1)
				reply := run("cache-affinity")
				want := int64(1)
				if outcome == "completed" {
					want = 2
					require.Contains(t, reply.Body.String(), completedID)
				} else {
					require.NotContains(t, reply.Body.String(), completedID)
				}
				for key := range initial {
					require.Equal(t, want, cache.snapshot()[key])
				}
				stage.Store(2)
				require.Contains(t, run("cache-affinity").Body.String(), completedID)
				require.Contains(t, run("brand-new-cache-session").Body.String(), completedID)
				mu.Lock()
				got := append([]int64(nil), calls...)
				mu.Unlock()
				require.Equal(t, []int64{1, 1, 2, want, 1}, got, "recovery must not steal a successful takeover; new sessions retain native ranking")
				for key := range initial {
					require.Equal(t, want, cache.snapshot()[key])
				}
				repo.slots.mu.Lock()
				defer repo.slots.mu.Unlock()
				require.Equal(t, repo.slots.accountAcquireCalls, repo.slots.accountReleaseCalls)
			})
		}
	}
}
