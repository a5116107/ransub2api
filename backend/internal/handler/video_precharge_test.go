//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type videoPrechargeMemory struct {
	value                       *service.VideoPrecharge
	posts, reads, finalizations int
	reserveErr                  error
	receipt                     *service.VideoTaskReceipt
	idem                        string
}

func (m *videoPrechargeMemory) ReserveVideo(_ context.Context, v *service.VideoPrecharge, idem string) error {
	m.idem = idem
	if m.reserveErr != nil {
		return m.reserveErr
	}
	if m.value != nil {
		return service.ErrVideoDuplicate
	}
	m.value = v
	return nil
}

func (m *videoPrechargeMemory) AcceptVideo(_ context.Context, _, upstream string) error {
	m.value.UpstreamID = upstream
	m.value.State = "submitted"
	return nil
}

func (m *videoPrechargeMemory) BeginVideoDispatch(context.Context, string) error {
	m.value.State = "sending"
	return nil
}

func (m *videoPrechargeMemory) SaveVideoReceipt(_ context.Context, _ string, receipt *service.VideoTaskReceipt) error {
	m.receipt = receipt
	return nil
}

func (m *videoPrechargeMemory) FindVideo(_ context.Context, user, key int64, id string) (*service.VideoPrecharge, error) {
	if m.value == nil || m.value.Task.UserID != user || m.value.Task.APIKeyID != key || m.value.Task.TaskID != id {
		return nil, nil
	}
	copy := *m.value
	return &copy, nil
}

func (m *videoPrechargeMemory) ObserveVideo(_ context.Context, _, state string) error {
	if state == "unknown" {
		m.value.State = "review"
	} else {
		m.value.State = state
	}
	return nil
}

func (m *videoPrechargeMemory) ClaimDueVideo(context.Context) (*service.VideoPrecharge, error) {
	v := *m.value
	return &v, nil
}

func (m *videoPrechargeMemory) FinalizeVideo(_ context.Context, _ string) (string, error) {
	m.finalizations++
	switch m.value.State {
	case "completed":
		m.value.State = "settled"
	case "rejected", "failed":
		m.value.State = "refunded"
	default:
		return "", errors.New("unexpected decision")
	}
	return m.value.State, nil
}

func (m *videoPrechargeMemory) AckVideoCache(context.Context, string, string) error { return nil }

type videoFundingKeyRepo struct{ service.APIKeyRepository }

func (videoFundingKeyRepo) ListKeysByUserID(context.Context, int64) ([]string, error) {
	return nil, nil
}

type videoFundingCache struct{ *handlerInflightCache }

func (videoFundingCache) InvalidateUserBalance(context.Context, int64) error { return nil }
func (videoFundingCache) DeleteUserPlatformQuotaCache(context.Context, int64, string) error {
	return nil
}

func TestVideoPrechargeHTTP(t *testing.T) {
	for _, tc := range []struct {
		name         string
		code         int
		reply, state string
		want         int
	}{
		{"worker", 202, `{"id":"upstream-1","status":"queued"}`, "settled", 202},
		{"poll", 202, `{"id":"upstream-1","status":"queued"}`, "settled", 202},
		{"late-details", 200, `{"id":"upstream-1","status":"completed"}`, "settled", 200},
		{"late-cancel", 200, `{"id":"upstream-1","status":"failed"}`, "refunded", 200},
		{"changed-route", 202, `{"id":"upstream-1","status":"queued"}`, "submitted", 202},
		{"reserve-failed", 0, "", "", 503},
		{"explicit", 422, `{"error":{"message":"invalid duration"}}`, "refunded", 422},
		{"disconnect", 0, "", "review", 502},
		{"server-error", 500, `{"error":"upstream"}`, "review", 500},
		{"conflict", 202, `{"id":"upstream-1","status":"failed","data":{"status":"completed"}}`, "review", 502},
		{"duplicate-id", 202, `{"id":"upstream-1","id":"upstream-2","status":"completed"}`, "review", 502},
		{"duplicate-status", 202, `{"id":"upstream-1","status":"completed","status":"failed"}`, "review", 502},
		{"completion-not-billable", 200, `{"id":"upstream-1","status":"completed","billable":false}`, "submitted", 200},
		{"failure-billable", 200, `{"id":"upstream-1","status":"failed","billable":true}`, "submitted", 200},
		{"unclear-cancellation", 200, `{"id":"upstream-1","status":"cancelled"}`, "submitted", 200},
		{"nested-error", 200, `{"id":"upstream-1","status":"completed","data":{"error":"failed"}}`, "submitted", 200},
		{"failed", 200, `{"id":"upstream-1","status":"failed"}`, "refunded", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			groupID := int64(24)
			unit := .25
			group := &service.Group{ID: groupID, Platform: service.PlatformOpenAI, AllowImageGeneration: true, RateMultiplier: 1, VideoPrice720P: &unit}
			account := service.Account{ID: 7, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, GroupIDs: []int64{groupID}, Concurrency: 4, Credentials: map[string]any{"base_url": "https://video.example/v1", "api_key": "fixture", "openai_capabilities": []string{"videos"}, "model_mapping": map[string]any{"fixture-video": "fixture-video"}}}
			memory := &videoPrechargeMemory{}
			repo := openAIImagesFailoverAccountRepo{accounts: []service.Account{account}}
			slots := &grokMediaSlotsCache{accounts: map[string]int64{}, users: map[string]int64{}}
			upstream := &grokMediaSlotUpstream{}
			upstream.call = func(req *http.Request, _ int64) (*http.Response, error) {
				code, reply := tc.code, tc.reply
				switch req.Method {
				case http.MethodGet:
					memory.reads++
					require.Equal(t, "/v1/videos/upstream-1", req.URL.Path)
					code, reply = 200, `{"id":"upstream-1","request_id":"provider-trace","status":"completed","outputs":[{"url":"https://video.example/output?sig=private"}]}`
					if tc.name == "late-cancel" {
						reply = `{"id":"upstream-1","status":"cancelled","billable":false}`
					}
				case http.MethodPost:
					memory.posts++
					require.NotNil(t, memory.value)
					require.Equal(t, 1.25, memory.value.Amount)
					require.Equal(t, "sending", memory.value.State)
					require.Nil(t, req.GetBody)
					if code == 0 {
						return nil, io.ErrUnexpectedEOF
					}
				default:
					t.Fatal("unexpected method")
				}
				return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply))}, nil
			}
			cfg := &config.Config{RunMode: config.RunModeStandard}
			billing := service.NewBillingCacheService(videoFundingCache{newHandlerInflightCache(10)}, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			concurrency := service.NewConcurrencyService(slots)
			gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, &openAIVideoBindings{tasks: map[string]int64{}}, cfg, nil, concurrency, service.NewBillingService(cfg, nil), nil, billing, upstream, nil, nil, nil, nil, nil, nil, nil, nil)
			ownOpenAIGatewayFixture(t, gateway)
			h := NewOpenAIGatewayHandler(gateway, concurrency, billing, service.NewAPIKeyService(videoFundingKeyRepo{}, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
			h.videoPrecharges = memory
			if tc.name == "reserve-failed" {
				memory.reserveErr = errors.New("database unavailable")
			}
			key := &service.APIKey{ID: 20, UserID: 10, GroupID: &groupID, Group: group, User: &service.User{ID: 10, Balance: 10}}
			router := gin.New()
			router.Use(func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), key)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 10, Concurrency: 5})
				c.Next()
			})
			router.POST("/v1/videos", func(c *gin.Context) { require.True(t, h.TryOpenAIVideoGeneration(c)) })
			router.GET("/v1/videos/:request_id", h.OpenAIVideoLookup)
			request := func(method, path string) *httptest.ResponseRecorder {
				var body io.Reader
				if method == http.MethodPost {
					body = strings.NewReader(`{"model":"fixture-video","prompt":"wave","seconds":5,"size":"1280x720"}`)
				}
				req := httptest.NewRequest(method, path, body)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Idempotency-Key", "fixture-client-id")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				return w
			}
			w := request(http.MethodPost, "/v1/videos")
			require.Equal(t, tc.want, w.Code, w.Body.String())
			if tc.name == "reserve-failed" {
				require.Len(t, memory.idem, 64)
				require.Contains(t, w.Body.String(), "Could not confirm video precharge")
				require.Zero(t, memory.posts)
				return
			}
			require.Len(t, memory.idem, 64)
			require.NotContains(t, memory.idem, "fixture-client-id")
			if tc.code == 202 && tc.want == 202 {
				require.Equal(t, "submitted", memory.value.State)
				require.Equal(t, "upstream-1", memory.value.UpstreamID)
				require.Contains(t, w.Body.String(), memory.value.Task.TaskID)
				require.NotContains(t, w.Body.String(), "upstream-1")
				repeat := request(http.MethodPost, "/v1/videos")
				require.Equal(t, http.StatusConflict, repeat.Code, repeat.Body.String())
				path := "/v1/videos/" + memory.value.Task.TaskID
				switch tc.name {
				case "changed-route":
					account.Credentials["base_url"] = "https://other.example/v1"
					require.True(t, h.reconcileNextVideo(context.Background(), memory))
					require.Equal(t, http.StatusNotFound, request(http.MethodGet, path).Code)
					require.Zero(t, memory.reads)
				case "worker":
					require.True(t, h.reconcileNextVideo(context.Background(), memory))
				case "poll":
					key.User.Balance = 0
					got := request(http.MethodGet, path)
					require.Equal(t, 200, got.Code, got.Body.String())
				}
			}
			if tc.name == "late-details" || tc.name == "late-cancel" {
				require.Equal(t, 1, memory.finalizations)
				require.NotNil(t, memory.receipt)
				require.Nil(t, memory.receipt.OutputCount)
				got := request(http.MethodGet, "/v1/videos/"+memory.value.Task.TaskID)
				require.Equal(t, http.StatusOK, got.Code, got.Body.String())
				if tc.name == "late-details" {
					require.NotNil(t, memory.receipt.OutputCount)
					require.Equal(t, 1, *memory.receipt.OutputCount)
				} else {
					require.Equal(t, "cancelled", memory.receipt.Status)
				}
			}
			require.Equal(t, 1, memory.posts)
			require.Equal(t, tc.state, memory.value.State)
			if tc.state == "submitted" && tc.code == 200 {
				require.Nil(t, memory.receipt, "ambiguous terminal receipt must not enter history")
			}
			if tc.state == "settled" {
				require.Equal(t, 1, memory.reads)
				require.NotNil(t, memory.receipt)
				require.Equal(t, "completed", memory.receipt.Status)
				raw, err := json.Marshal(memory.receipt)
				require.NoError(t, err)
				require.NotContains(t, string(raw), "video.example")
				require.NotContains(t, string(raw), "private")
				require.NotContains(t, string(raw), "provider-trace")
			}
			if tc.state == "settled" || tc.state == "refunded" {
				require.Equal(t, 1, memory.finalizations)
			} else {
				require.Zero(t, memory.finalizations)
			}
		})
	}
}
