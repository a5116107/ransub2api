//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/regional/ledger"
	"github.com/Wei-Shaw/sub2api/internal/regional/video"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

type grokMediaSlotsCache struct {
	testutil.StubConcurrencyCache
	mu                                             sync.Mutex
	accounts                                       map[string]int64
	users                                          map[string]int64
	acquired, released, userAcquired, userReleased int
	waiting, denied                                int
	full                                           bool
	queueFull                                      bool
	onWait                                         func()
	duplicateRelease                               bool
	peak                                           int
}

func (s *grokMediaSlotsCache) AcquireAccountSlot(_ context.Context, id int64, _ int, request string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.full || s.denied > 0 {
		if s.denied > 0 {
			s.denied--
		}
		return false, nil
	}
	s.accounts[request] = id
	s.acquired++
	if len(s.accounts) > s.peak {
		s.peak = len(s.accounts)
	}
	return true, nil
}

func (s *grokMediaSlotsCache) ReleaseAccountSlot(_ context.Context, _ int64, request string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.accounts[request]; !ok {
		s.duplicateRelease = true
	}
	delete(s.accounts, request)
	s.released++
	return nil
}

func (s *grokMediaSlotsCache) AcquireUserSlot(_ context.Context, id int64, _ int, request string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[request] = id
	s.userAcquired++
	return true, nil
}

func (s *grokMediaSlotsCache) ReleaseUserSlot(_ context.Context, _ int64, request string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.users[request]; !ok {
		s.duplicateRelease = true
	}
	delete(s.users, request)
	s.userReleased++
	return nil
}

func (s *grokMediaSlotsCache) IncrementAccountWaitCount(context.Context, int64, int) (bool, error) {
	s.mu.Lock()
	if s.queueFull {
		s.mu.Unlock()
		return false, nil
	}
	s.waiting++
	onWait := s.onWait
	s.mu.Unlock()
	if onWait != nil {
		onWait()
	}
	return true, nil
}

func (s *grokMediaSlotsCache) DecrementAccountWaitCount(context.Context, int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waiting--
	return nil
}

func (s *grokMediaSlotsCache) assertReleased(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	require.Empty(t, s.accounts)
	require.Empty(t, s.users)
	require.Equal(t, s.acquired, s.released)
	require.Equal(t, s.userAcquired, s.userReleased)
	require.False(t, s.duplicateRelease)
	require.Zero(t, s.waiting)
}

type grokMediaSlotBindings struct {
	testutil.StubGatewayCache
	owner        int64
	writes       int
	key          string
	claimMu      sync.Mutex
	pendingReads int
	billed       map[string]bool
	pending      map[string][]byte
}

func (s *grokMediaSlotBindings) SetGrokVideoPendingBilling(_ context.Context, key string, body []byte, _ time.Duration) error {
	if s.pending == nil {
		s.pending = make(map[string][]byte)
	}
	s.pending[key] = append([]byte(nil), body...)
	return nil
}
func (s *grokMediaSlotBindings) GetGrokVideoPendingBilling(_ context.Context, key string) ([]byte, error) {
	s.pendingReads++
	return s.pending[key], nil
}

func (s *grokMediaSlotBindings) GetSessionAccountID(_ context.Context, groupID int64, key string) (int64, error) {
	if groupID != 24 || key != s.key {
		return 0, service.ErrStickySessionNotFound
	}
	return s.owner, nil
}
func (s *grokMediaSlotBindings) SetSessionAccountID(_ context.Context, _ int64, key string, owner int64, _ time.Duration) error {
	s.key, s.owner = key, owner
	s.writes++
	return nil
}
func (s *grokMediaSlotBindings) RefreshSessionTTL(context.Context, int64, string, time.Duration) error {
	s.writes++
	return nil
}
func (s *grokMediaSlotBindings) DeleteSessionAccountID(context.Context, int64, string) error {
	s.writes++
	return nil
}

func (s *grokMediaSlotBindings) ClaimGrokVideoBilled(_ context.Context, key string, _ time.Duration) (bool, error) {
	s.claimMu.Lock()
	defer s.claimMu.Unlock()
	if s.billed == nil {
		s.billed = make(map[string]bool)
	}
	if s.billed[key] {
		return false, nil
	}
	s.billed[key] = true
	return true, nil
}

type grokMediaSlotRepo struct {
	openAIImagesFailoverAccountRepo
	mismatch bool
}

func (r grokMediaSlotRepo) GetByID(ctx context.Context, id int64) (*service.Account, error) {
	if r.mismatch {
		return r.openAIImagesFailoverAccountRepo.GetByID(ctx, 2)
	}
	return r.openAIImagesFailoverAccountRepo.GetByID(ctx, id)
}

type grokMediaSlotUpstream struct {
	service.HTTPUpstream
	call           func(*http.Request, int64) (*http.Response, error)
	calls          int
	guardSupported bool
}

func (u *grokMediaSlotUpstream) SupportsAsyncVideoKeyGuard() bool { return u.guardSupported }

func (u *grokMediaSlotUpstream) Do(req *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	u.calls++
	return u.call(req, id)
}

type grokMediaSlotProber func(context.Context, int64) (bool, string, error)

func (p grokMediaSlotProber) ProbeMediaEligibility(ctx context.Context, id int64) (bool, string, error) {
	return p(ctx, id)
}

func newGrokMediaSlotHandler(t *testing.T, oauth, mismatch bool, platforms ...string) (*OpenAIGatewayHandler, *grokMediaSlotsCache, *grokMediaSlotBindings, *grokMediaSlotUpstream) {
	return newGrokMediaSlotHandlerWithOptions(t, oauth, mismatch, nil, platforms...)
}

func newGrokMediaSlotHandlerWithOptions(t *testing.T, oauth, mismatch bool, options []service.OpenAIGatewayOption, platforms ...string) (*OpenAIGatewayHandler, *grokMediaSlotsCache, *grokMediaSlotBindings, *grokMediaSlotUpstream) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	accounts := make([]service.Account, 3)
	for i := range accounts {
		accounts[i] = service.Account{ID: int64(i + 1), Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 50, Priority: i,
			GroupIDs: []int64{24}, Credentials: map[string]any{"api_key": "test-key", "access_token": "test-token"}}
		if len(platforms) > 0 {
			accounts[i].Platform = platforms[0]
			accounts[i].Credentials["base_url"] = "https://ark.cn-beijing.volces.com/api/v3"
			if platforms[0] == service.PlatformQwen {
				accounts[i].Credentials["qwen_video_protocol"] = "openai"
			} else {
				accounts[i].Credentials["openai_capabilities"] = []string{"seedance"}
			}
		}
		if oauth {
			accounts[i].Type = service.AccountTypeOAuth
			accounts[i].Credentials["refresh_token"] = "test-refresh"
			accounts[i].Credentials["expires_at"] = time.Now().Add(7 * 24 * time.Hour).UTC().Format(time.RFC3339)
		}
	}
	slots := &grokMediaSlotsCache{accounts: map[string]int64{}, users: map[string]int64{}}
	concurrency := service.NewConcurrencyService(slots)
	bindings := &grokMediaSlotBindings{owner: 1}
	upstream := &grokMediaSlotUpstream{call: func(*http.Request, int64) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"request_id":"task","status":"pending"}`))}, nil
	}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.Scheduling.StickySessionWaitTimeout = 20 * time.Millisecond
	cfg.Gateway.Scheduling.StickySessionMaxWaiting = 3
	cfg.Gateway.OpenAIScheduler.StickyEscapeEnabled = true
	repo := grokMediaSlotRepo{openAIImagesFailoverAccountRepo: openAIImagesFailoverAccountRepo{accounts: accounts}, mismatch: mismatch}
	provider := service.NewGrokTokenProvider(repo, nil)
	if oauth {
		_, err := provider.GetAccessToken(context.Background(), &accounts[1])
		require.NoError(t, err)
	}
	gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, bindings, cfg, nil, concurrency, nil, nil, nil, upstream, nil, nil, provider, nil, nil, nil, nil, nil, options...)
	ownOpenAIGatewayFixture(t, gateway)
	groupID := int64(24)
	require.NoError(t, gateway.BindGrokMediaVideoRequestAccount(context.Background(), &groupID, "task", 10, 20, 1))
	bindings.writes = 0
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	handler := NewOpenAIGatewayHandler(gateway, concurrency, billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	return handler, slots, bindings, upstream
}

type grokMediaAvailabilityReader struct {
	blocked      map[int64]bool
	denyUnlisted bool
}

func (r grokMediaAvailabilityReader) ReadAccountAvailability(_ context.Context, account *service.Account) ([]*service.AvailabilityReport, error) {
	if !r.denyUnlisted && !r.blocked[account.ID] {
		return nil, nil
	}
	return []*service.AvailabilityReport{{AccountID: account.ID, Configured: true, Enabled: true}}, nil
}

func TestGrokMediaAvailabilityFailsClosedBeforeSending(t *testing.T) {
	h, slots, _, upstream := newGrokMediaSlotHandlerWithOptions(t, false, false,
		[]service.OpenAIGatewayOption{service.WithOpenAIAvailabilityReader(grokMediaAvailabilityReader{denyUnlisted: true})})
	c, recorder := grokMediaSlotContext(t.Context(), true)
	h.GrokVideoGeneration(c)

	require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "admission_unavailable")
	require.Zero(t, upstream.calls, "unobserved media must not reach the provider")
	slots.assertReleased(t)
}

func TestGrokMediaAvailabilityAdmissionSwitchesToUnconfiguredAccount(t *testing.T) {
	h, slots, _, upstream := newGrokMediaSlotHandlerWithOptions(t, false, false,
		[]service.OpenAIGatewayOption{service.WithOpenAIAvailabilityReader(grokMediaAvailabilityReader{blocked: map[int64]bool{1: true}})})
	c, recorder := grokMediaSlotContext(t.Context(), true)
	h.GrokVideoGeneration(c)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, 1, upstream.calls, "the next account without an availability rule should be used")
	slots.assertReleased(t)
}

func grokMediaSlotContext(ctx context.Context, generation bool) (*gin.Context, *httptest.ResponseRecorder) {
	groupID := int64(24)
	method, path, body := http.MethodGet, "/v1/videos/task", ""
	if generation {
		method, path, body = http.MethodPost, "/v1/videos/generations", `{"model":"grok-imagine-video","prompt":"test","duration":6}`
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	if !generation {
		req.Header.Set("session-id", "unrelated-client-session")
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	c.Params = gin.Params{{Key: "request_id", Value: "task"}}
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 20, UserID: 10, GroupID: &groupID,
		Group: &service.Group{ID: groupID, Platform: service.PlatformGrok, AllowImageGeneration: true}, User: &service.User{ID: 10}})
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 10, Concurrency: 5})
	return c, w
}

func TestGrokMediaLookupSlotLifecycle(t *testing.T) {
	for _, scenario := range []string{"normal", "mismatch acquired", "mismatch wait", "full", "queue full", "cancel while waiting", "wait then acquired", "upstream error", "cancel", "panic"} {
		t.Run(scenario, func(t *testing.T) {
			h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, strings.HasPrefix(scenario, "mismatch"))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if scenario == "full" || scenario == "mismatch wait" || scenario == "queue full" || scenario == "cancel while waiting" {
				slots.full = true
			}
			if scenario == "queue full" {
				slots.queueFull = true
			}
			if scenario == "cancel while waiting" {
				slots.onWait = cancel
			}
			if scenario == "wait then acquired" {
				slots.denied = 1
			}
			original := upstream.call
			upstream.call = func(req *http.Request, id int64) (*http.Response, error) {
				require.Equal(t, int64(1), id)
				switch scenario {
				case "upstream error":
					return nil, errors.New("upstream unavailable")
				case "cancel":
					cancel()
					return nil, context.Canceled
				case "panic":
					panic("test upstream panic")
				}
				return original(req, id)
			}
			for range 20 {
				c, w := grokMediaSlotContext(ctx, false)
				h.GrokVideoStatus(c)
				slots.assertReleased(t)
				if strings.HasPrefix(scenario, "mismatch") {
					require.Equal(t, 404, w.Code)
				}
				if scenario == "normal" || scenario == "wait then acquired" {
					require.Equal(t, 200, w.Code)
				}
				if scenario == "full" || scenario == "queue full" {
					require.Equal(t, http.StatusTooManyRequests, w.Code)
				}
			}
			require.Zero(t, bindings.writes, "lookups must preserve owner and TTL")
			if scenario == "mismatch acquired" {
				require.Equal(t, 20, slots.released)
			}
			if slots.full {
				require.Zero(t, slots.released)
				require.Zero(t, upstream.calls)
			}
			if scenario == "full" || strings.HasPrefix(scenario, "mismatch") {
				require.Zero(t, upstream.calls)
			}
			switch scenario {
			case "normal", "wait then acquired", "upstream error", "panic":
				require.Equal(t, 20, upstream.calls)
				require.Equal(t, 20, slots.released)
			case "cancel":
				require.Equal(t, 1, upstream.calls)
				require.Equal(t, 1, slots.released)
			}
		})
	}
}

func TestGrokMediaVideoPassesAuthenticatedKeyOwner(t *testing.T) {
	for _, create := range []bool{true, false} {
		t.Run(fmt.Sprintf("create=%t", create), func(t *testing.T) {
			h, slots, _, upstream := newGrokMediaSlotHandler(t, false, false)
			upstream.call = func(req *http.Request, accountID int64) (*http.Response, error) {
				owner, ok := service.AsyncVideoKeyOwnerFromContext(req.Context())
				require.True(t, ok)
				require.Equal(t, int64(10), owner.UserID)
				require.Equal(t, int64(20), owner.APIKeyID)
				require.Equal(t, int64(24), owner.GroupID)
				require.Equal(t, accountID, owner.AccountID)
				require.Equal(t, "grok", owner.Provider)
				require.NotEqual(t, [32]byte{}, owner.RouteFingerprint)
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
					Body: io.NopCloser(strings.NewReader(`{"request_id":"task","status":"pending"}`))}, nil
			}
			c, recorder := grokMediaSlotContext(t.Context(), create)
			if create {
				h.GrokVideoGeneration(c)
			} else {
				h.GrokVideoStatus(c)
			}
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.Equal(t, 1, upstream.calls)
			slots.assertReleased(t)
		})
	}
}

func TestGrokMediaEligibilityReleasesBeforeSwitch(t *testing.T) {
	for _, scenario := range []string{"switch", "exhausted", "cancel during probe"} {
		t.Run(scenario, func(t *testing.T) {
			h, slots, _, upstream := newGrokMediaSlotHandler(t, true, false)
			h.maxAccountSwitches = 1
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			probes := 0
			h.grokMediaEligibilityProber = grokMediaSlotProber(func(context.Context, int64) (bool, string, error) {
				probes++
				if scenario == "cancel during probe" {
					cancel()
					require.Eventually(t, func() bool { slots.mu.Lock(); defer slots.mu.Unlock(); return len(slots.accounts) == 0 }, time.Second, time.Millisecond)
				}
				if scenario == "switch" && probes == 2 {
					return true, "eligible", nil
				}
				return false, "billing_unobserved", errors.New("probe failed")
			})
			c, w := grokMediaSlotContext(ctx, true)
			h.GrokVideoGeneration(c)
			slots.assertReleased(t)
			require.Equal(t, 1, slots.peak, "rejected attempts must release before the next selection")
			if scenario == "switch" {
				events, _ := c.Get(service.OpsUpstreamErrorsKey)
				detail, err := json.Marshal(events)
				require.NoError(t, err)
				require.Equal(t, 200, w.Code, "body=%s probes=%d upstream=%d events=%s", w.Body.String(), probes, upstream.calls, detail)
				require.Equal(t, 1, upstream.calls)
			}
			if scenario == "exhausted" {
				require.Equal(t, 503, w.Code)
				require.Equal(t, 2, slots.released)
				require.Zero(t, upstream.calls)
			}
		})
	}
}

func TestAsyncVideoKeyGuardReturnsLocal503(t *testing.T) {
	for _, tc := range []struct {
		name     string
		endpoint service.GrokMediaEndpoint
		platform string
		body     string
	}{
		{"grok-create", service.GrokMediaEndpointVideosGenerations, service.PlatformGrok, `{"model":"grok-imagine-video","prompt":"waves"}`},
		{"grok-edit", service.GrokMediaEndpointVideosEdits, service.PlatformGrok, `{"model":"grok-imagine-video","prompt":"waves","video":{"url":"https://example.com/a.mp4"}}`},
		{"grok-extension", service.GrokMediaEndpointVideosExtensions, service.PlatformGrok, `{"model":"grok-imagine-video","prompt":"waves","video":{"url":"https://example.com/a.mp4"}}`},
		{"seedance", service.SeedanceEndpointCreate, service.PlatformOpenAI, `{"model":"video","content":[{"type":"text","text":"waves"}]}`},
		{"minimax", service.MiniMaxH3EndpointCreate, service.PlatformMiniMax, `{"model":"MiniMax-H3","prompt":"waves","seconds":"1"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, supported := range []bool{false, true} {
				t.Run(fmt.Sprintf("guard=%v", supported), func(t *testing.T) {
					var h *OpenAIGatewayHandler
					var slots *grokMediaSlotsCache
					var upstream *grokMediaSlotUpstream
					if tc.platform == service.PlatformGrok {
						h, slots, _, upstream = newGrokMediaSlotHandler(t, false, false)
					} else {
						h, slots, _, upstream = newGrokMediaSlotHandler(t, false, false, tc.platform)
					}
					h.cfg.Gateway.UpstreamKeyConcurrency.Revision = 1
					upstream.guardSupported = supported
					upstream.call = func(req *http.Request, _ int64) (*http.Response, error) {
						active, required := service.AsyncVideoKeyGuardState(req)
						require.True(t, active)
						require.True(t, required)
						return nil, service.ErrUpstreamKeyPolicy
					}
					c, recorder := grokMediaSlotContext(t.Context(), true)
					c.Request = httptest.NewRequest(http.MethodPost, "/fixture", strings.NewReader(tc.body)).WithContext(t.Context())
					c.Request.Header.Set("Content-Type", "application/json")
					key, ok := middleware2.GetAPIKeyFromContext(c)
					require.True(t, ok)
					key.Group.Platform = tc.platform
					key.Group.VideoModelPrices = map[string]map[string]float64{service.MiniMaxH3PriceFamily: {"request_1s": 0.02}}
					h.handleGrokMedia(c, tc.endpoint, "")
					require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
					require.Contains(t, recorder.Body.String(), "upstream_key_admission_unavailable")
					require.Contains(t, recorder.Body.String(), "remote task ownership")
					if supported {
						require.Positive(t, upstream.calls, "the transport must perform the final admission")
					} else {
						require.Zero(t, upstream.calls, "the missing guard must be rejected before sending")
					}
					if events, ok := c.Get(service.OpsUpstreamErrorsKey); ok {
						require.Empty(t, events, "local admission failures are not upstream faults")
					}
					slots.assertReleased(t)
				})
			}
		})
	}
}

func TestGrokMediaSharedKeyFailureMessageUsesEndpoint(t *testing.T) {
	for _, tc := range []struct {
		endpoint service.GrokMediaEndpoint
		video    bool
	}{
		{service.GrokMediaEndpointVideosGenerations, true},
		{service.SeedanceEndpointCreate, true},
		{service.MiniMaxH3EndpointCreate, true},
		{service.GrokMediaEndpointImagesGenerations, false},
		{service.GrokMediaEndpointVideoStatus, false},
	} {
		t.Run(string(tc.endpoint), func(t *testing.T) {
			c, recorder := grokMediaSlotContext(t.Context(), true)
			h := &OpenAIGatewayHandler{}
			h.handleGrokMediaFailoverExhausted(c, tc.endpoint, &service.UpstreamFailoverError{
				StatusCode: http.StatusServiceUnavailable, Reason: service.UpstreamKeyAdmissionReason,
			}, false)
			require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
			require.Contains(t, recorder.Body.String(), "upstream_key_admission_unavailable")
			if tc.video {
				require.Contains(t, recorder.Body.String(), "remote task ownership")
			} else {
				require.Contains(t, recorder.Body.String(), "No shared upstream Key capacity is available")
				require.NotContains(t, recorder.Body.String(), "remote task ownership")
			}
		})
	}
}

func TestAsyncVideoUnknownSubmissionDoesNotReplay(t *testing.T) {
	for _, tc := range []struct {
		name     string
		endpoint service.GrokMediaEndpoint
		body     string
	}{
		{"create", service.GrokMediaEndpointVideosGenerations, `{"model":"grok-imagine-video","prompt":"waves"}`},
		{"edit", service.GrokMediaEndpointVideosEdits, `{"model":"grok-imagine-video","prompt":"waves","video":{"url":"https://example.com/a.mp4"}}`},
		{"extension", service.GrokMediaEndpointVideosExtensions, `{"model":"grok-imagine-video","prompt":"waves","video":{"url":"https://example.com/a.mp4"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, slots, _, upstream := newGrokMediaSlotHandler(t, false, false)
			h.maxAccountSwitches = 2
			upstream.call = func(*http.Request, int64) (*http.Response, error) {
				// The provider may have accepted the job before the connection failed.
				return nil, errors.New("fixture connection ended after submission")
			}
			c, recorder := grokMediaSlotContext(t.Context(), true)
			c.Request = httptest.NewRequest(http.MethodPost, "/fixture", strings.NewReader(tc.body)).WithContext(t.Context())
			c.Request.Header.Set("Content-Type", "application/json")
			h.handleGrokMedia(c, tc.endpoint, "")
			require.Equal(t, 1, upstream.calls, "an unknown submission must not replay on this or another account")
			require.Equal(t, http.StatusBadGateway, recorder.Code, recorder.Body.String())
			require.Contains(t, recorder.Body.String(), "async_video_submission_unconfirmed")
			slots.assertReleased(t)
		})
	}
}

func TestAsyncVideoPreSendKeyRefusalMaySwitchAccount(t *testing.T) {
	h, slots, _, upstream := newGrokMediaSlotHandler(t, false, false)
	original := upstream.call
	upstream.call = func(req *http.Request, id int64) (*http.Response, error) {
		if upstream.calls == 1 {
			return nil, service.ErrUpstreamKeyCapacity
		}
		return original(req, id)
	}
	c, recorder := grokMediaSlotContext(t.Context(), true)
	h.GrokVideoGeneration(c)
	require.Equal(t, 2, upstream.calls)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	slots.assertReleased(t)
}

func TestAsyncVideoRealConnectionLossDoesNotReplay(t *testing.T) {
	var accepted atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			return
		}
		accepted.Add(1)
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Error("fixture server cannot hijack connection")
			return
		}
		conn, _, err := hijacker.Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	require.NoError(t, err)
	h, slots, _, upstream := newGrokMediaSlotHandler(t, false, false)
	upstream.call = func(req *http.Request, _ int64) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.URL = target
		clone.Host = target.Host
		return server.Client().Do(clone)
	}
	c, recorder := grokMediaSlotContext(t.Context(), true)
	h.GrokVideoGeneration(c)
	require.EqualValues(t, 1, accepted.Load(), "the fixture accepted exactly one complete request body")
	require.Equal(t, 1, upstream.calls)
	require.Equal(t, http.StatusBadGateway, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "async_video_submission_unconfirmed")
	slots.assertReleased(t)
}

func TestAsyncVideoHTTPFailureDoesNotReplayButImagesStillFailOver(t *testing.T) {
	for _, video := range []bool{false, true} {
		t.Run(fmt.Sprintf("video=%v", video), func(t *testing.T) {
			h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false)
			accounts := make([]service.Account, 3)
			for i := range accounts {
				accounts[i] = service.Account{ID: int64(i + 1), Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Concurrency: 10, Priority: i, GroupIDs: []int64{24},
					Credentials: map[string]any{"api_key": "test-key", "pool_mode": true}}
			}
			repo := grokMediaSlotRepo{openAIImagesFailoverAccountRepo: openAIImagesFailoverAccountRepo{accounts: accounts}}
			concurrency := service.NewConcurrencyService(slots)
			h.gatewayService = service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, bindings, h.cfg, nil, concurrency,
				nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil)
			ownOpenAIGatewayFixture(t, h.gatewayService)
			h.maxAccountSwitches = 1
			upstream.call = func(*http.Request, int64) (*http.Response, error) {
				if upstream.calls == 1 {
					return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: make(http.Header),
						Body: io.NopCloser(strings.NewReader(`{"error":{"message":"fixture failure"}}`))}, nil
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
					Body: io.NopCloser(strings.NewReader(`{"data":[{"url":"https://example.com/image.png"}]}`))}, nil
			}
			c, recorder := grokMediaSlotContext(t.Context(), true)
			if video {
				h.GrokVideoGeneration(c)
				require.Equal(t, 1, upstream.calls)
				require.Equal(t, http.StatusBadGateway, recorder.Code, recorder.Body.String())
				require.Contains(t, recorder.Body.String(), "async_video_submission_unconfirmed")
			} else {
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"grok-imagine","prompt":"waves"}`)).WithContext(t.Context())
				c.Request.Header.Set("Content-Type", "application/json")
				h.GrokImages(c)
				require.Equal(t, 2, upstream.calls, "synchronous image failover keeps its existing behavior")
				require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			}
			slots.assertReleased(t)
		})
	}
}

func TestGrokMediaMayRetryFailureDistinguishesPreSend(t *testing.T) {
	for _, endpoint := range []service.GrokMediaEndpoint{service.GrokMediaEndpointVideosGenerations, service.SeedanceEndpointCreate, service.MiniMaxH3EndpointCreate} {
		require.False(t, grokMediaMayRetryFailure(endpoint, &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway}))
		require.False(t, grokMediaMayRetryFailure(endpoint, &service.UpstreamFailoverError{StatusCode: http.StatusRequestTimeout}))
		require.True(t, grokMediaMayRetryFailure(endpoint, &service.UpstreamFailoverError{Reason: service.UpstreamKeyAdmissionReason}))
		require.True(t, grokMediaMayRetryFailure(endpoint, &service.UpstreamFailoverError{Stage: service.GatewayFailureStageAccountAuth}))
		for _, status := range []int{http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusMethodNotAllowed, http.StatusUnprocessableEntity, http.StatusTooManyRequests} {
			require.True(t, grokMediaMayRetryFailure(endpoint, &service.UpstreamFailoverError{StatusCode: status}))
		}
	}
	require.True(t, grokMediaMayRetryFailure(service.GrokMediaEndpointImagesGenerations, &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway}))
}

type asyncVideoReadFailure struct{}

func (asyncVideoReadFailure) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (asyncVideoReadFailure) Close() error             { return nil }

func TestAsyncVideoAmbiguousSuccessResponse(t *testing.T) {
	for _, tc := range []struct {
		name     string
		endpoint service.GrokMediaEndpoint
		platform string
		body     string
	}{
		{"grok-create", service.GrokMediaEndpointVideosGenerations, service.PlatformGrok, `{"model":"grok-imagine-video","prompt":"waves"}`},
		{"grok-edit", service.GrokMediaEndpointVideosEdits, service.PlatformGrok, `{"model":"grok-imagine-video","prompt":"waves","video":{"url":"https://example.com/a.mp4"}}`},
		{"grok-extension", service.GrokMediaEndpointVideosExtensions, service.PlatformGrok, `{"model":"grok-imagine-video","prompt":"waves","video":{"url":"https://example.com/a.mp4"}}`},
		{"seedance", service.SeedanceEndpointCreate, service.PlatformOpenAI, `{"model":"video","content":[{"type":"text","text":"waves"}]}`},
		{"minimax", service.MiniMaxH3EndpointCreate, service.PlatformMiniMax, `{"model":"MiniMax-H3","prompt":"waves","seconds":"1"}`},
	} {
		for _, scenario := range []string{"missing_id", "read_failure", "too_large", "redirect", "duplicate_id", "nonstring_id", "empty_id", "trailing_garbage"} {
			t.Run(tc.name+"/"+scenario, func(t *testing.T) {
				var h *OpenAIGatewayHandler
				var slots *grokMediaSlotsCache
				var upstream *grokMediaSlotUpstream
				if tc.platform == service.PlatformGrok {
					h, slots, _, upstream = newGrokMediaSlotHandler(t, false, false)
				} else {
					h, slots, _, upstream = newGrokMediaSlotHandler(t, false, false, tc.platform)
				}
				upstream.call = func(*http.Request, int64) (*http.Response, error) {
					body := io.NopCloser(strings.NewReader(`{"status":"queued"}`))
					switch scenario {
					case "read_failure":
						body = asyncVideoReadFailure{}
					case "too_large":
						h.cfg.Gateway.UpstreamResponseReadMaxBytes = 16
						body = io.NopCloser(strings.NewReader(strings.Repeat("x", 32)))
					case "duplicate_id":
						body = io.NopCloser(strings.NewReader(`{"id":"task-fixture","id":"other-task"}`))
					case "nonstring_id":
						body = io.NopCloser(strings.NewReader(`{"id":123}`))
					case "empty_id":
						body = io.NopCloser(strings.NewReader(`{"id":" "}`))
					case "trailing_garbage":
						body = io.NopCloser(strings.NewReader(`{"id":"task-fixture"}garbage`))
					}
					status, headers := http.StatusOK, make(http.Header)
					if scenario == "redirect" {
						status = http.StatusTemporaryRedirect
						headers.Set("Location", "https://other.example/create")
					}
					return &http.Response{StatusCode: status, Header: headers, Body: body}, nil
				}
				c, recorder := grokMediaSlotContext(t.Context(), true)
				c.Request = httptest.NewRequest(http.MethodPost, "/fixture", strings.NewReader(tc.body)).WithContext(t.Context())
				c.Request.Header.Set("Content-Type", "application/json")
				key, ok := middleware2.GetAPIKeyFromContext(c)
				require.True(t, ok)
				key.Group.Platform = tc.platform
				key.Group.VideoModelPrices = map[string]map[string]float64{service.MiniMaxH3PriceFamily: {"request_1s": 0.02}}
				h.handleGrokMedia(c, tc.endpoint, "")
				require.Equal(t, 1, upstream.calls, "ambiguous responses must not be replayed")
				require.Equal(t, http.StatusBadGateway, recorder.Code, recorder.Body.String())
				require.Contains(t, recorder.Body.String(), "async_video_submission_unconfirmed")
				require.Empty(t, recorder.Header().Get("Location"), "an upstream redirect must not redirect the client")
				slots.assertReleased(t)
			})
		}
	}
}

func TestGrokMediaVideoLookupOwnerIsolation(t *testing.T) {
	for _, other := range []string{"user", "api key", "group", "task"} {
		t.Run(other, func(t *testing.T) {
			h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false)
			c, w := grokMediaSlotContext(context.Background(), false)
			key, ok := middleware2.GetAPIKeyFromContext(c)
			require.True(t, ok)
			switch other {
			case "user":
				c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 11, Concurrency: 5})
			case "api key":
				key.ID = 21
			case "group":
				groupID := int64(25)
				key.GroupID = &groupID
			case "task":
				c.Params = gin.Params{{Key: "request_id", Value: "other-task"}}
			}
			h.GrokVideoStatus(c)
			require.Equal(t, http.StatusNotFound, w.Code)
			slots.assertReleased(t)
			require.Zero(t, slots.acquired)
			require.Zero(t, upstream.calls)
			require.Zero(t, bindings.writes)
		})
	}
}

func TestWanLookupKeepsAcceptedQuote(t *testing.T) {
	for _, endpoint := range []service.GrokMediaEndpoint{service.OpenAIVideoEndpointStatus, service.OpenAIVideoEndpointContent} {
		t.Run(string(endpoint), func(t *testing.T) {
			h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false, service.PlatformQwen)
			c, w := grokMediaSlotContext(t.Context(), false)
			key, ok := middleware2.GetAPIKeyFromContext(c)
			require.True(t, ok)
			key.Group.Platform = service.PlatformQwen
			const task = "video_proxy_40c2e3ad-221b-403d-a201-9ad631466efd"
			require.NoError(t, h.gatewayService.BindGrokMediaVideoRequestAccount(t.Context(), key.GroupID, task, key.UserID, key.ID, 1))
			price := 0.25
			quote := service.GrokVideoPendingBilling{UpstreamTaskID: "wan-task", WanUnitPrice: &price, Model: "wan3.0-video", VideoResolution: "720p", VideoDurationSeconds: 6}
			require.NoError(t, h.gatewayService.StoreGrokVideoPendingBilling(t.Context(), task, key.UserID, key.ID, quote))
			// Simulate a repeated read after an earlier poll already recorded usage.
			claimed, err := h.gatewayService.ClaimGrokVideoBilling(t.Context(), task, key.UserID, key.ID)
			require.NoError(t, err)
			require.True(t, claimed)
			upstream.call = func(r *http.Request, _ int64) (*http.Response, error) {
				require.Contains(t, r.URL.Path, "wan-task")
				clear(bindings.pending)
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":"wan-task","status":"completed","url":"https://media.example/video","billed_seconds":5.5,"resolution":"720p"}`))}, nil
			}
			h.handleGrokMedia(c, endpoint, task)
			c.Writer.WriteHeaderNow()
			require.Equal(t, 1, upstream.calls, w.Body.String())
			want := http.StatusOK
			if endpoint == service.OpenAIVideoEndpointContent {
				want = http.StatusTemporaryRedirect
			}
			require.Equal(t, want, w.Code, w.Body.String())
			require.Equal(t, 1, bindings.pendingReads, "completion must use the authorized quote even after eviction")
			slots.assertReleased(t)
		})
	}
}

func TestWanCompletionClaimsOnlyQuotedUsage(t *testing.T) {
	h, _, bindings, _ := newGrokMediaSlotHandler(t, false, false, service.PlatformQwen)
	c, _ := grokMediaSlotContext(t.Context(), false)
	key, ok := middleware2.GetAPIKeyFromContext(c)
	require.True(t, ok)
	key.Group.Platform = service.PlatformQwen
	subject := middleware2.AuthSubject{UserID: key.UserID}
	price := 0.25
	quote := &service.GrokVideoPendingBilling{UpstreamTaskID: "wan-task", WanUnitPrice: &price, Model: "wan3.0-video", VideoResolution: "720p"}
	result := service.OpenAIForwardResult{ResponseID: "task", VideoCount: 1, VideoDurationSeconds: 6, WanBilledSeconds: 5.5}
	bill := func(snapshot *service.GrokVideoPendingBilling, status service.OpenAIForwardResult) *service.OpenAIForwardResult {
		return prepareGrokVideoCompletionBilling(t.Context(), h, zap.NewNop(), key, subject, "task", &status, snapshot)
	}
	require.Nil(t, bill(nil, result))
	require.Nil(t, bill(&service.GrokVideoPendingBilling{}, result))
	invalid := result
	invalid.WanBilledSeconds = 0
	require.Nil(t, bill(quote, invalid))
	invalidPrice := *quote
	zero := 0.0
	invalidPrice.WanUnitPrice = &zero
	require.Nil(t, bill(&invalidPrice, result))
	require.Zero(t, bindings.pendingReads)
	require.Empty(t, bindings.billed, "missing price or seconds must not consume the shared claim")
	// Status and content can observe completion simultaneously.
	results := make(chan *service.OpenAIForwardResult, 2)
	for range 2 {
		go func() { results <- bill(quote, result) }()
	}
	charged := 0
	for range 2 {
		if got := <-results; got != nil {
			charged++
			require.NotNil(t, got.WanBaseCost)
			require.Equal(t, 1.375, *got.WanBaseCost)
			require.Equal(t, "wan3.0-video", got.BillingModel)
			require.Equal(t, service.StableGrokVideoBillingRequestID("task"), got.RequestID)
		}
	}
	require.Equal(t, 1, charged)
	require.Len(t, bindings.billed, 1)
}

func TestGrokMediaVideoCompletionStillClaimsBillingOnce(t *testing.T) {
	h, _, bindings, _ := newGrokMediaSlotHandler(t, false, false)
	c, _ := grokMediaSlotContext(context.Background(), false)
	key, ok := middleware2.GetAPIKeyFromContext(c)
	require.True(t, ok)
	subject := middleware2.AuthSubject{UserID: 10, Concurrency: 5}
	result := &service.OpenAIForwardResult{ResponseID: "task", Model: "grok-imagine-video",
		VideoCount: 1, VideoDurationSeconds: 6}
	for i := range 20 {
		bill := prepareGrokVideoCompletionBilling(c.Request.Context(), h, zap.NewNop(), key, subject, "task", result, nil)
		if i == 0 {
			require.NotNil(t, bill)
			require.Equal(t, service.StableGrokVideoBillingRequestID("task"), bill.RequestID)
		} else {
			require.Nil(t, bill)
		}
	}
	require.Len(t, bindings.billed, 1)
}

func TestRegionalVideoCompletionSkipsLegacyBillingClaims(t *testing.T) {
	h, _, bindings, _ := newGrokMediaSlotHandler(t, false, false)
	c, _ := grokMediaSlotContext(t.Context(), false)
	key, ok := middleware2.GetAPIKeyFromContext(c)
	require.True(t, ok)
	subject := middleware2.AuthSubject{UserID: key.UserID}
	result := &service.OpenAIForwardResult{ResponseID: "task", RegionalMetered: true, VideoCount: 1, VideoDurationSeconds: 6, Usage: service.OpenAIUsage{OutputTokens: 12345}}
	require.Nil(t, prepareGrokVideoCompletionBilling(t.Context(), h, zap.NewNop(), key, subject, "task", result, nil))
	require.Nil(t, prepareMiniMaxH3CompletionBilling(t.Context(), h, key, subject, "minimax-h3:task", result))
	require.Nil(t, prepareSeedanceCompletionBilling(t.Context(), h, key, subject, "seedance:task", result))
	require.Empty(t, bindings.billed, "original funds ledger completion must never consume a legacy one-shot billing claim")
}

type regionalVideoStartFailureLedger struct {
	ledger.VideoTaskLedger
	starts int
}

func (*regionalVideoStartFailureLedger) Reserve(context.Context, ledger.Reservation) (bool, error) {
	return true, nil
}

func (l *regionalVideoStartFailureLedger) Start(context.Context, string) error {
	l.starts++
	return io.ErrUnexpectedEOF
}

func TestRegionalVideoCreationFundsFailureDoesNotSendOrSwitch(t *testing.T) {
	l := &regionalVideoStartFailureLedger{}
	meter := &service.RegionalMetering{Ledger: l, Readiness: func(context.Context) error { return nil }, Admit: func(_ context.Context, key *service.APIKey, account *service.Account, _ []byte) (ledger.Reservation, ledger.Price, error) {
		return ledger.Reservation{RequestID: "fixture-create", UserID: key.UserID, APIKeyID: key.ID, AccountID: account.ID}, ledger.Price{Model: "grok-imagine-video", Video: &ledger.VideoPrice{VideoRequest: ledger.VideoRequest{Provider: "grok", UpstreamModel: "grok-imagine-video", Resolution: "480p", DurationSeconds: 6}, Basis: "second", UnitNano: 20_000_000, SaleNumerator: 1, SaleDenominator: 1}}, nil
	}}
	h, slots, bindings, upstream := newGrokMediaSlotHandlerWithOptions(t, false, false, []service.OpenAIGatewayOption{service.WithRegionalMetering(meter)})
	c, w := grokMediaSlotContext(t.Context(), true)
	h.GrokVideoGeneration(c)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "regional_video_settlement_unavailable")
	require.NotContains(t, w.Body.String(), "retry this task query")
	require.Equal(t, 1, l.starts, "uncertain SQL Start must not create another financial identity")
	require.Zero(t, upstream.calls, "SQL admission failed before the provider was contacted")
	require.Empty(t, bindings.billed)
	require.Zero(t, bindings.writes)
	if events, ok := c.Get(service.OpsUpstreamErrorsKey); ok {
		require.Empty(t, events, "local funds errors must not become supplier failures")
	}
	slots.assertReleased(t)
}

type regionalVideoSettlementTestLedger struct {
	ledger.VideoTaskLedger
	record ledger.VideoTaskRecord
	called int
	err    error
}

func (l *regionalVideoSettlementTestLedger) ResolveVideoTaskOwner(context.Context, video.Owner, string) (*video.Owner, error) {
	return &l.record.Reservation.VideoOrigin.Owner, nil
}

func (l *regionalVideoSettlementTestLedger) LoadVideoTask(context.Context, video.Owner, string) (ledger.VideoTaskRecord, error) {
	return l.record, nil
}

func (l *regionalVideoSettlementTestLedger) Complete(context.Context, ledger.Event) error {
	l.called++
	return l.err
}

type regionalVideoSettlementTestUpstream struct {
	*grokMediaSlotUpstream
	service.AsyncVideoKeyLeaseController
}

func (*regionalVideoSettlementTestUpstream) LoadAsyncVideoKeyLeaseByTask(context.Context, service.AsyncVideoKeyOwner, string) (*service.PersistentUpstreamKeyLease, error) {
	return nil, nil
}

func newRegionalVideoSettlementHandler(t *testing.T) (*OpenAIGatewayHandler, *grokMediaSlotsCache, *grokMediaSlotBindings, *grokMediaSlotUpstream, *regionalVideoSettlementTestLedger) {
	t.Helper()
	h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false)
	account := service.Account{ID: 1, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 50, GroupIDs: []int64{24}, Credentials: map[string]any{"api_key": "fixture-key"}}
	price := ledger.Price{Model: "grok-imagine-video", Video: &ledger.VideoPrice{VideoRequest: ledger.VideoRequest{Provider: "grok", UpstreamModel: "grok-imagine-video", Resolution: "720p", DurationSeconds: 6}, Basis: "second", UnitNano: 20_000_000, SaleNumerator: 1, SaleDenominator: 10}}
	owner := video.Owner{UserID: 10, APIKeyID: 20, GroupID: 24, AccountID: account.ID, Provider: "grok", RouteFingerprint: service.AccountRouteFingerprint(&account)}
	l := &regionalVideoSettlementTestLedger{record: ledger.VideoTaskRecord{TaskID: "task", State: "started", Price: price, Reservation: ledger.Reservation{RequestID: "financial-task", UserID: owner.UserID, APIKeyID: owner.APIKeyID, AccountID: account.ID, Model: price.Model, PricingVersion: price.Version(), AdmittedAt: time.Now().Add(-time.Minute), Maximum: 12_000_000, PayloadSHA256: strings.Repeat("a", 64), Video: &price.Video.VideoRequest, VideoOrigin: &ledger.VideoOrigin{Member: "video:00000000-0000-4000-8000-000000000001", Owner: owner}}}}
	upstream.call = func(*http.Request, int64) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"request_id":"task","status":"done","video":{"url":"https://cdn.example/video.mp4"}}`))}, nil
	}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	repo := grokMediaSlotRepo{openAIImagesFailoverAccountRepo: openAIImagesFailoverAccountRepo{accounts: []service.Account{account}}}
	concurrency := service.NewConcurrencyService(slots)
	provider := service.NewGrokTokenProvider(repo, nil)
	up := &regionalVideoSettlementTestUpstream{grokMediaSlotUpstream: upstream}
	meter := &service.RegionalMetering{Ledger: l, Readiness: func(context.Context) error { return nil }, Admit: func(context.Context, *service.APIKey, *service.Account, []byte) (ledger.Reservation, ledger.Price, error) {
		panic("task queries must never reserve new funds")
	}}
	h.gatewayService = service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, bindings, cfg, nil, concurrency, nil, nil, nil, up, nil, nil, provider, nil, nil, nil, nil, nil, service.WithRegionalMetering(meter))
	ownOpenAIGatewayFixture(t, h.gatewayService)
	return h, slots, bindings, upstream, l
}

func TestRegionalVideoSettlementFailureReturns503WithoutReleasingTask(t *testing.T) {
	h, slots, bindings, upstream, l := newRegionalVideoSettlementHandler(t)
	l.err = errors.New("original funds temporarily unavailable")
	c, w := grokMediaSlotContext(t.Context(), false)
	h.GrokVideoStatus(c)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "regional_video_settlement_unavailable")
	require.Equal(t, 1, l.called)
	require.Equal(t, 1, upstream.calls, "financial errors must not switch accounts or resubmit work")
	require.Empty(t, bindings.billed)
	slots.assertReleased(t)
}

func TestRegionalVideoFundedLookupDoesNotRequireNewAdmission(t *testing.T) {
	h, slots, bindings, upstream, l := newRegionalVideoSettlementHandler(t)
	funds := h.gatewayService.RegionalFundsReadiness()
	funds.Readiness = func(context.Context) error {
		t.Error("existing funded task must not require new admission readiness")
		return errors.New("new admission paused")
	}
	cfg := &config.Config{RunMode: config.RunModeStandard}
	h.billingCacheService = service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(h.billingCacheService.Stop)
	c, w := grokMediaSlotContext(t.Context(), false)
	h.GrokVideoStatus(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, 1, l.called)
	require.Equal(t, 1, upstream.calls)
	require.Empty(t, bindings.billed)
	slots.assertReleased(t)
}
