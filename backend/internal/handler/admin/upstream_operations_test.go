package admin

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"testing"
)

func TestUpstreamOperationsHTTPValidation(t *testing.T) {
	h := NewChannelHandler(nil, nil, nil)
	r := gin.New()
	r.GET("/upstream", h.UpstreamOperations)
	for _, q := range []string{"", "?from=invalid&until=invalid", "?from=2026-01-01T00:00:00Z&until=2026-04-01T00:00:00Z"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/upstream"+q, nil))
		require.Equal(t, 400, w.Code, "reject invalid input before repository")
		require.Contains(t, w.Body.String(), "UPSTREAM_OPERATIONS_VALIDATION", "independent analytics must not report model-channel membership errors")
	}
}

type upstreamHTTPRepo struct {
	service.ChannelRepository
	filter service.UpstreamOperationsFilter
	err    error
	cache  service.ChannelOperationsSection
	source service.ChannelOperationsSection
}

func (r *upstreamHTTPRepo) ReadUpstreamOperations(_ context.Context, f service.UpstreamOperationsFilter) (*service.UpstreamOperationsSnapshot, error) {
	r.filter = f
	return &service.UpstreamOperationsSnapshot{Scope: f, Usage: json.RawMessage(`{"summary":{"requests":2},"rows":[],"total":0}`), SourceUsage: r.source, RawCache: r.cache}, r.err
}

func TestUpstreamOperationsHTTPRawCacheEvidenceAndPartialFailure(t *testing.T) {
	repo := &upstreamHTTPRepo{
		cache:  service.ChannelOperationsSection{Status: "ready", Data: json.RawMessage(`{"summary":{"requests":2,"coverage":0.5,"token_read_rate":0.1},"rows":[{"credential_fingerprint":"admin-only-digest","upstream_group_status":"not_observed"}]}`)},
		source: service.ChannelOperationsSection{Status: "ready", Data: json.RawMessage(`{"version":1,"rows":[{"account_id":42,"requested_model":"public-model","upstream_model":null,"service_tier":null}]}`)},
	}
	h := NewChannelHandler(service.NewChannelService(repo, nil, nil, nil, nil), nil, nil)
	r := gin.New()
	r.GET("/upstream", h.UpstreamOperations)
	path := "/upstream?from=2026-10-01T00:00:00Z&until=2026-10-02T00:00:00Z"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	require.Equal(t, 200, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.Contains(t, w.Body.String(), `"raw_cache":{"status":"ready"`)
	require.Contains(t, w.Body.String(), `"token_read_rate":0.1`)
	require.Contains(t, w.Body.String(), `"source_usage":{"status":"ready"`)
	require.Contains(t, w.Body.String(), `"upstream_model":null`)
	require.Contains(t, w.Body.String(), "admin-only-digest")
	repo.cache = service.ChannelOperationsSection{Status: "query_failed", Data: json.RawMessage("null"), Error: "Data query failed; retry"}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"raw_cache":{"status":"query_failed","data":null`)
	require.NotContains(t, w.Body.String(), "admin-only-digest")
	require.Contains(t, w.Body.String(), `"requests":2`, "one failed section must not hide unaffected usage")
	repo.source = service.ChannelOperationsSection{Status: "query_failed", Data: json.RawMessage("null"), Error: "Data query failed; retry"}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"source_usage":{"status":"query_failed","data":null`)
	require.Contains(t, w.Body.String(), `"requests":2`, "source usage failure must not hide the canonical usage summary")
}
func TestUpstreamOperationsHTTPIndependentScopesAndSafeFailure(t *testing.T) {
	repo := &upstreamHTTPRepo{}
	h := NewChannelHandler(service.NewChannelService(repo, nil, nil, nil, nil), nil, nil)
	r := gin.New()
	r.GET("/upstream", h.UpstreamOperations)
	path := "/upstream?from=2026-10-01T00:00:00Z&until=2026-10-02T00:00:00Z&account_id=42&dimension=model&model_scope=upstream&sort=requests&direction=asc"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	require.Equal(t, 200, w.Code)
	require.Equal(t, int64(42), repo.filter.AccountID)
	require.Equal(t, "model", repo.filter.Dimension)
	require.Contains(t, w.Body.String(), `"requests":2`)
	repo.err = errors.New("sensitive raw SQL credentials token")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	require.Equal(t, 500, w.Code)
	require.NotContains(t, w.Body.String(), "sensitive")
	require.NotContains(t, w.Body.String(), `"requests":0`)
}
