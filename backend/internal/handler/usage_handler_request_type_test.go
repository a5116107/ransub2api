package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type userUsageRepoCapture struct {
	service.UsageLogRepository
	listParams          pagination.PaginationParams
	listFilters         usagestats.UsageLogFilters
	statsFilters        usagestats.UsageLogFilters
	trendFilters        usagestats.UsageLogFilters
	groupFilters        usagestats.UsageLogFilters
	productUsageUserID  int64
	productUsageFilters usagestats.UsageLogFilters
	productUsageLimit   int
	productUsageOffset  int
	productUsageItems   []usagestats.ProductModelUsageStat
	productUsageTotal   int64
	listRows            []service.UsageLog
	stats               *usagestats.UsageStats
	modelStats          []usagestats.ModelStat
	groupStats          []usagestats.GroupStat
}

func (s *userUsageRepoCapture) ListWithFilters(ctx context.Context, params pagination.PaginationParams, filters usagestats.UsageLogFilters) ([]service.UsageLog, *pagination.PaginationResult, error) {
	s.listParams = params
	s.listFilters = filters
	return s.listRows, &pagination.PaginationResult{
		Total:    int64(len(s.listRows)),
		Page:     params.Page,
		PageSize: params.PageSize,
		Pages:    0,
	}, nil
}

func (s *userUsageRepoCapture) GetStatsWithFilters(ctx context.Context, filters usagestats.UsageLogFilters) (*usagestats.UsageStats, error) {
	s.statsFilters = filters
	if s.stats != nil {
		return s.stats, nil
	}
	return &usagestats.UsageStats{}, nil
}

func (s *userUsageRepoCapture) GetUsageTrendWithFilters(ctx context.Context, startTime, endTime time.Time, granularity string, userID, apiKeyID, accountID, groupID int64, model string, requestType *int16, stream *bool, billingType *int8) ([]usagestats.TrendDataPoint, error) {
	s.trendFilters = usagestats.UsageLogFilters{
		StartTime: &startTime, EndTime: &endTime,
		UserID:      userID,
		APIKeyID:    apiKeyID,
		AccountID:   accountID,
		GroupID:     groupID,
		Model:       model,
		RequestType: requestType,
		Stream:      stream,
		BillingType: billingType,
	}
	return []usagestats.TrendDataPoint{}, nil
}

func (s *userUsageRepoCapture) GetModelStatsWithFilters(ctx context.Context, startTime, endTime time.Time, userID, apiKeyID, accountID, groupID int64, requestType *int16, stream *bool, billingType *int8) ([]usagestats.ModelStat, error) {
	return s.modelStats, nil
}

func (s *userUsageRepoCapture) GetGroupStatsWithFilters(ctx context.Context, startTime, endTime time.Time, userID, apiKeyID, accountID, groupID int64, requestType *int16, stream *bool, billingType *int8) ([]usagestats.GroupStat, error) {
	s.groupFilters = usagestats.UsageLogFilters{
		StartTime: &startTime, EndTime: &endTime,
		UserID:      userID,
		APIKeyID:    apiKeyID,
		AccountID:   accountID,
		GroupID:     groupID,
		RequestType: requestType,
		Stream:      stream,
		BillingType: billingType,
	}
	return s.groupStats, nil
}

func (s *userUsageRepoCapture) GetUserProductModelUsage(_ context.Context, filters usagestats.UsageLogFilters, start, end time.Time, limit, offset int) ([]usagestats.ProductModelUsageStat, int64, error) {
	s.productUsageUserID, s.productUsageFilters = filters.UserID, filters
	s.productUsageFilters.StartTime, s.productUsageFilters.EndTime = &start, &end
	s.productUsageLimit, s.productUsageOffset = limit, offset
	return s.productUsageItems, s.productUsageTotal, nil
}

func newUserUsageRequestTypeTestRouter(repo *userUsageRepoCapture) *gin.Engine {
	return newUserUsageRequestTypeTestRouterWithSettings(repo, nil)
}

func newUserUsageRequestTypeTestRouterWithSettings(repo *userUsageRepoCapture, settings *service.SettingService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	usageSvc := service.NewUsageService(repo, nil, nil, nil)
	keyRepo := &dailyUsageAPIKeyRepoStub{keys: map[int64]*service.APIKey{7: {ID: 7, UserID: 42}, 8: {ID: 8, UserID: 99}}}
	keyService := service.NewAPIKeyService(keyRepo, nil, nil, nil, nil, nil, nil)
	handler := NewUsageHandler(usageSvc, keyService, nil, settings)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 42})
		c.Next()
	})
	router.GET("/usage", handler.List)
	router.GET("/usage/stats", handler.Stats)
	router.GET("/usage/dashboard/trend", handler.DashboardTrend)
	router.GET("/usage/dashboard/models", handler.DashboardModels)
	router.GET("/usage/dashboard/product-models", handler.ProductModelUsage)
	router.GET("/usage/dashboard/snapshot-v2", handler.DashboardSnapshotV2)
	return router
}

func TestUserUsageListRequestTypePriority(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage?request_type=ws_v2&stream=bad", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, int64(42), repo.listFilters.UserID)
	require.NotNil(t, repo.listFilters.RequestType)
	require.Equal(t, int16(service.RequestTypeWSV2), *repo.listFilters.RequestType)
	require.Nil(t, repo.listFilters.Stream)
}

func TestUserUsageListInvalidRequestType(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage?request_type=invalid", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestUserUsageListInvalidStream(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage?stream=invalid", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestUserUsageListNativeCompactionFilter(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage?request_type=stream&native_compaction_v2=true", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.NotNil(t, repo.listFilters.RequestType)
	require.Equal(t, int16(service.RequestTypeStream), *repo.listFilters.RequestType)
	require.NotNil(t, repo.listFilters.NativeCompactionV2)
	require.True(t, *repo.listFilters.NativeCompactionV2)
}

func TestUserUsageListInvalidNativeCompactionFilter(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage?native_compaction_v2=unknown", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestUserUsageListAdvancedFilters(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage?group_id=7&model=gpt-5&billing_type=1&billing_mode=image&start_date=2026-03-01&end_date=2026-03-02", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, int64(42), repo.listFilters.UserID)
	require.Equal(t, int64(7), repo.listFilters.GroupID)
	require.Equal(t, "gpt-5", repo.listFilters.Model)
	require.Equal(t, usagestats.ModelSourceRequested, repo.listFilters.ModelFilterSource)
	require.NotNil(t, repo.listFilters.BillingType)
	require.Equal(t, int8(1), *repo.listFilters.BillingType)
	require.Equal(t, "image", repo.listFilters.BillingMode)
	require.NotNil(t, repo.listFilters.StartTime)
	require.NotNil(t, repo.listFilters.EndTime)
}

func TestUserUsageListInvalidBillingMode(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage?billing_mode=bad", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestUserUsageListAllowsVideoBillingMode(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage?billing_mode=video", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "video", repo.listFilters.BillingMode)
}

func TestUserUsageListKeepsUserBillingAndIPWithoutAdminCostFields(t *testing.T) {
	ipAddress := "203.0.113.10"
	upstreamModel := "upstream-private-model"
	billingTier := "internal-tier"
	channelID := int64(99)
	accountRateMultiplier := 1.7
	accountStatsCost := 0.12
	repo := &userUsageRepoCapture{
		listRows: []service.UsageLog{{
			ID:                    1,
			UserID:                42,
			APIKeyID:              7,
			AccountID:             5,
			RequestID:             "req_user_billing",
			Model:                 "gpt-5",
			NativeCompactionV2:    true,
			InputCost:             0.01,
			OutputCost:            0.02,
			CacheCreationCost:     0.03,
			CacheReadCost:         0.04,
			TotalCost:             0.10,
			ActualCost:            0.08,
			RateMultiplier:        0.8,
			IPAddress:             &ipAddress,
			UpstreamModel:         &upstreamModel,
			BillingTier:           &billingTier,
			ChannelID:             &channelID,
			AccountRateMultiplier: &accountRateMultiplier,
			AccountStatsCost:      &accountStatsCost,
		}},
	}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, `"input_cost":0.01`)
	require.Contains(t, body, `"output_cost":0.02`)
	require.Contains(t, body, `"cache_creation_cost":0.03`)
	require.Contains(t, body, `"cache_read_cost":0.04`)
	require.Contains(t, body, `"total_cost":0.1`)
	require.Contains(t, body, `"actual_cost":0.08`)
	require.Contains(t, body, `"rate_multiplier":0.8`)
	require.Contains(t, body, `"native_compaction_v2":true`)
	require.Contains(t, body, `"ip_address":"203.0.113.10"`)
	require.NotContains(t, body, "upstream_endpoint")
	require.NotContains(t, body, "account_rate_multiplier")
	require.NotContains(t, body, "account_stats_cost")
	require.NotContains(t, body, "upstream_model")
	require.NotContains(t, body, "upstream_response_model")
	require.NotContains(t, body, "upstream_model_mismatch")
	require.NotContains(t, body, "billing_tier")
	require.NotContains(t, body, "channel_id")
	require.NotContains(t, body, `"account":`)
}

func TestUserUsageListIncludesUpstreamResponseModelOnlyWhenEnabled(t *testing.T) {
	responseModel := "gpt-5.4-actual"
	upstreamModel := "gpt-5.5"
	mismatch := true
	repo := &userUsageRepoCapture{listRows: []service.UsageLog{{
		UserID:                42,
		Model:                 "gpt-5.4",
		RequestedModel:        "gpt-5.4",
		UpstreamModel:         &upstreamModel,
		UpstreamResponseModel: &responseModel,
		UpstreamModelMismatch: &mismatch,
	}}}
	settings := service.NewSettingService(&settingHandlerPublicRepoStub{values: map[string]string{
		service.SettingKeyUsageShowUpstreamResponseModelToUsers: "true",
	}}, nil)
	router := newUserUsageRequestTypeTestRouterWithSettings(repo, settings)

	req := httptest.NewRequest(http.MethodGet, "/usage", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, `"upstream_response_model":"gpt-5.4-actual"`)
	require.NotContains(t, body, `"upstream_model"`)
	require.NotContains(t, body, "upstream_model_mismatch")
	require.NotContains(t, body, "model_mapping_chain")
	require.NotContains(t, body, "account_rate_multiplier")
	require.NotContains(t, body, "billing_tier")
	require.NotContains(t, body, "channel_id")
	require.NotContains(t, body, `"account":`)
}

func TestUserUsageStatsUsesScopedFilters(t *testing.T) {
	accountCost := 0.12
	repo := &userUsageRepoCapture{
		stats: &usagestats.UsageStats{
			TotalCost:        0.10,
			TotalActualCost:  0.08,
			TotalAccountCost: &accountCost,
			UpstreamEndpoints: []usagestats.EndpointStat{{
				Endpoint: "/v1/responses",
			}},
			EndpointPaths: []usagestats.EndpointStat{{
				Endpoint: "/v1/chat/completions -> /v1/responses",
			}},
		},
	}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage/stats?group_id=9&request_type=sync&billing_mode=token&start_date=2026-03-01&end_date=2026-03-02", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, int64(42), repo.statsFilters.UserID)
	require.Equal(t, int64(9), repo.statsFilters.GroupID)
	require.Equal(t, usagestats.ModelSourceRequested, repo.statsFilters.ModelFilterSource)
	require.NotNil(t, repo.statsFilters.RequestType)
	require.Equal(t, int16(service.RequestTypeSync), *repo.statsFilters.RequestType)
	require.Equal(t, "token", repo.statsFilters.BillingMode)
	require.Contains(t, rec.Body.String(), `"total_cost":0.1`)
	require.Contains(t, rec.Body.String(), `"total_actual_cost":0.08`)
	require.NotContains(t, rec.Body.String(), "total_account_cost")
	require.NotContains(t, rec.Body.String(), "upstream_endpoints")
	require.NotContains(t, rec.Body.String(), "endpoint_paths")
}

func TestUserUsageStatsRejectsInvalidRawCacheOption(t *testing.T) {
	router := newUserUsageRequestTypeTestRouter(&userUsageRepoCapture{})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/usage/stats?include_raw_cache=invalid", nil))
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestUserUsageRawCacheStatsKeepAuthenticatedScope(t *testing.T) {
	for _, query := range []string{"", "&api_key_id=7", "&api_key_id=8", "&api_key_id=999"} {
		t.Run(query, func(t *testing.T) {
			repo := &userUsageRepoCapture{stats: &usagestats.UsageStats{RawCache: &usagestats.RawCacheStats{TotalRequests: 2}}}
			apiKeys := &dailyUsageAPIKeyRepoStub{keys: map[int64]*service.APIKey{
				7: {ID: 7, UserID: 42}, 8: {ID: 8, UserID: 43},
			}}
			handler := NewUsageHandler(service.NewUsageService(repo, nil, nil, nil), service.NewAPIKeyService(apiKeys, nil, nil, nil, nil, nil, nil), nil, nil)
			router := gin.New()
			router.Use(func(c *gin.Context) {
				c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 42})
			})
			router.GET("/usage/stats", handler.Stats)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/usage/stats?include_raw_cache=true&user_id=43&account_id=99&group_id=5&model=public-model&model_source=upstream&start_date=2026-11-01&end_date=2026-11-02"+query, nil))
			switch query {
			case "&api_key_id=8":
				require.Equal(t, http.StatusForbidden, rec.Code)
			case "&api_key_id=999":
				require.Equal(t, http.StatusNotFound, rec.Code)
			default:
				require.Equal(t, http.StatusOK, rec.Code)
				require.True(t, repo.statsFilters.IncludeRawCache)
				require.EqualValues(t, 42, repo.statsFilters.UserID)
				require.Zero(t, repo.statsFilters.AccountID)
				require.EqualValues(t, 5, repo.statsFilters.GroupID)
				require.Equal(t, "public-model", repo.statsFilters.Model)
				require.Equal(t, usagestats.ModelSourceRequested, repo.statsFilters.ModelFilterSource)
				require.Contains(t, rec.Body.String(), `"raw_cache":`)
				require.NotContains(t, rec.Body.String(), "credential")
				require.NotContains(t, rec.Body.String(), "account_id")
			}
		})
	}
}

func TestUserUsageDashboardModelsOmitsAccountCost(t *testing.T) {
	repo := &userUsageRepoCapture{
		modelStats: []usagestats.ModelStat{{
			Model:       "gpt-5",
			Requests:    2,
			TotalTokens: 30,
			Cost:        0.10,
			ActualCost:  0.08,
			AccountCost: 0.07,
		}},
	}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage/dashboard/models?start_date=2026-03-01&end_date=2026-03-02", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	require.Contains(t, body, `"cost":0.1`)
	require.Contains(t, body, `"actual_cost":0.08`)
	require.NotContains(t, body, "account_cost")
}

func TestUserUsageDashboardModelsRejectsAdminModelSources(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage/dashboard/models?model_source=upstream&start_date=2026-03-01&end_date=2026-03-02", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestUserUsageSnapshotUsesScopedFilters(t *testing.T) {
	repo := &userUsageRepoCapture{
		modelStats: []usagestats.ModelStat{{Model: "gpt-5", AccountCost: 0.07}},
		groupStats: []usagestats.GroupStat{{GroupID: 1, GroupName: "default", AccountCost: 0.06}},
	}
	router := newUserUsageRequestTypeTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/usage/dashboard/snapshot-v2?include_trend=true&include_model_stats=true&include_group_stats=true&group_id=11&request_type=stream&start_date=2026-03-01&end_date=2026-03-02", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, int64(42), repo.trendFilters.UserID)
	require.Equal(t, int64(11), repo.trendFilters.GroupID)
	require.NotNil(t, repo.trendFilters.RequestType)
	require.Equal(t, int16(service.RequestTypeStream), *repo.trendFilters.RequestType)
	require.Equal(t, int64(42), repo.groupFilters.UserID)
	require.Equal(t, int64(11), repo.groupFilters.GroupID)
	require.NotContains(t, rec.Body.String(), "account_cost")
}

func TestUserUsageSnapshotRejectsInvalidIncludeFlags(t *testing.T) {
	repo := &userUsageRepoCapture{}
	router := newUserUsageRequestTypeTestRouter(repo)

	for _, query := range []string{
		"include_trend=bad",
		"include_model_stats=bad",
		"include_group_stats=bad",
	} {
		req := httptest.NewRequest(http.MethodGet, "/usage/dashboard/snapshot-v2?start_date=2026-03-01&end_date=2026-03-02&"+query, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadRequest, rec.Code, query)
	}
}

func TestUserProductModelUsageIsScopedAndProjectsOnlyDownstreamDimensions(t *testing.T) {
	serviceTier := "fast"
	keyName, productName := "my key", "my product"
	productID := int64(11)
	repo := &userUsageRepoCapture{
		productUsageItems: []usagestats.ProductModelUsageStat{{APIKeyID: 7, APIKeyName: &keyName, ProductID: &productID, ProductName: &productName, Model: "public-model", ServiceTier: &serviceTier, Requests: 2, TotalTokens: 30, UserCost: 0.08}},
		productUsageTotal: 1,
	}
	router := newUserUsageRequestTypeTestRouter(repo)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/usage/dashboard/product-models?api_key_id=7&group_id=11&start_date=2026-03-01&end_date=2026-03-02&page=2&page_size=5", nil))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, int64(42), repo.productUsageUserID)
	require.Equal(t, int64(7), repo.productUsageFilters.APIKeyID)
	require.Equal(t, int64(11), repo.productUsageFilters.GroupID)
	require.Equal(t, 5, repo.productUsageLimit)
	require.Equal(t, 5, repo.productUsageOffset)
	require.Contains(t, rec.Body.String(), `"model":"public-model"`)
	require.Contains(t, rec.Body.String(), `"service_tier":"fast"`)
	require.Contains(t, rec.Body.String(), `"user_cost":0.08`)
	require.NotContains(t, rec.Body.String(), "account_id")
	require.NotContains(t, rec.Body.String(), "upstream")
	require.NotContains(t, rec.Body.String(), "procurement")
	require.NotContains(t, rec.Body.String(), "account_cost")
}

func TestUserProductModelUsageRejectsAnotherUsersAPIKey(t *testing.T) {
	repo := &userUsageRepoCapture{}
	w := httptest.NewRecorder()
	newUserUsageRequestTypeTestRouter(repo).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/usage/dashboard/product-models?api_key_id=8&start_date=2026-03-01&end_date=2026-03-02", nil))
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Zero(t, repo.productUsageUserID)
}

func TestUserUsageListHidesUpstreamAccountID(t *testing.T) {
	repo := &userUsageRepoCapture{listRows: []service.UsageLog{{ID: 9, UserID: 42, APIKeyID: 4, AccountID: 777, RequestedModel: "public-model"}}}
	router := newUserUsageRequestTypeTestRouter(repo)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/usage", nil))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "public-model")
	require.NotContains(t, rec.Body.String(), `"account_id"`)
}

func TestUserUsageTimeRange(t *testing.T) {
	for _, tc := range []struct {
		start, end, wantStart string
		hours                 int
	}{
		{"2026-03-07T11:30:12.345-05:00", "2026-03-08T12:30:12.345-04:00", "2026-03-07T16:30:12.345Z", 24},
		{"2026-11-01T01:00:00.000001+09:00", "2026-11-02T01:00:00.000001+09:00", "2026-10-31T16:00:00.000001Z", 24},
		{"2026-03-08", "2026-03-08", "2026-03-08T05:00:00Z", 23},
		{"2026-11-01", "2026-11-01", "2026-11-01T04:00:00Z", 25},
	} {
		t.Run(tc.start, func(t *testing.T) {
			repo := &userUsageRepoCapture{}
			router := newUserUsageRequestTypeTestRouter(repo)
			query := url.Values{"start_date": {tc.start}, "end_date": {tc.end}, "timezone": {"America/New_York"}, "include_group_stats": {"true"}}.Encode()
			for _, path := range []string{"/usage", "/usage/stats", "/usage/dashboard/product-models", "/usage/dashboard/trend", "/usage/dashboard/models", "/usage/dashboard/snapshot-v2"} {
				w := usageGET(router, path+"?"+query)
				require.Equal(t, http.StatusOK, w.Code, "%s: %s", path, w.Body.String())
				if path == "/usage/dashboard/trend" || path == "/usage/dashboard/models" || path == "/usage/dashboard/snapshot-v2" {
					require.Contains(t, w.Body.String(), `"start_date":"`+tc.start+`"`, path)
					require.Contains(t, w.Body.String(), `"end_date":"`+tc.end+`"`, path)
				}
			}
			for _, f := range []usagestats.UsageLogFilters{repo.listFilters, repo.statsFilters, repo.trendFilters, repo.groupFilters, repo.productUsageFilters} {
				require.EqualValues(t, 42, f.UserID)
				require.NotNil(t, f.StartTime)
				require.NotNil(t, f.EndTime)
				require.Equal(t, tc.wantStart, f.StartTime.UTC().Format(time.RFC3339Nano))
				require.Equal(t, time.Duration(tc.hours)*time.Hour, f.EndTime.Sub(*f.StartTime))
			}
		})
	}
}

func TestUserUsageRejectsInvalidTimeRange(t *testing.T) {
	router := newUserUsageRequestTypeTestRouter(&userUsageRepoCapture{})
	for _, query := range []string{"start_date=2026-03-07T16:30:12", "end_date=2026-03-07T16:30:12", "start_date=2026-03-09&end_date=2026-03-07", "start_date=2026-03-07T16:30:12Z&end_date=2026-03-07T16:30:12Z"} {
		for _, path := range []string{"/usage", "/usage/stats", "/usage/dashboard/product-models"} {
			require.Equal(t, http.StatusBadRequest, usageGET(router, path+"?"+query).Code, path+"?"+query)
		}
	}
}
