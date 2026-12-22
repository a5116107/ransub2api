//go:build unit

package admin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type supplyOverviewGroupReader struct {
	service.GroupRepository
	err error
}

func (r supplyOverviewGroupReader) SupplyObservationTime(context.Context) (time.Time, error) {
	return time.Now(), r.err
}

func (r supplyOverviewGroupReader) ListSupplyProducts(context.Context) ([]service.SupplyOverviewProduct, error) {
	return []service.SupplyOverviewProduct{}, r.err
}

type supplyOverviewChannelReader struct {
	service.ChannelRepository
	service.ProcurementManagementRepository
}

func TestSupplyOverviewHTTPReadAndPermissions(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name   string
		ctx    context.Context
		err    error
		status int
	}{
		{"admin", context.Background(), nil, http.StatusOK},
		{"observer", service.WithObserverScope(context.Background(), []int64{1}), nil, http.StatusForbidden},
		{"restricted key", adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{}), nil, http.StatusForbidden},
		{"full key", adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{Policy: adminaccess.Policy{FullAccess: true}}), nil, http.StatusOK},
		{"read failure", context.Background(), errors.New("private database credentials"), http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := service.NewChannelService(supplyOverviewChannelReader{}, supplyOverviewGroupReader{err: tc.err}, nil, nil, nil)
			h := NewChannelHandler(svc, nil, nil)
			r := gin.New()
			r.GET("/supply/overview", h.SupplyOverview)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/supply/overview", nil).WithContext(tc.ctx))
			require.Equal(t, tc.status, w.Code)
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			require.NotContains(t, w.Body.String(), "private database credentials")
			if tc.status == http.StatusOK {
				require.Contains(t, w.Body.String(), `"products":[]`)
				require.Contains(t, w.Body.String(), `"lines":[]`)
				require.Contains(t, w.Body.String(), `"dispatchable":false`)
			}
		})
	}
}

func (r supplyOverviewGroupReader) ReadSupplyAccountImpact(_ context.Context, ids []int64, _ service.ProcurementComponentPriceEvaluator) (*service.SupplyAccountImpact, error) {
	return &service.SupplyAccountImpact{AccountIDs: ids}, r.err
}

func TestSupplyAccountImpactHTTPSelection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, query string
		ctx         context.Context
		err         error
		status      int
	}{
		{"explicit", "ids=2,1&timezone=UTC", t.Context(), nil, 200},
		{"empty", "", t.Context(), nil, 400},
		{"empty member", "ids=1,,2", t.Context(), nil, 400},
		{"duplicate query", "ids=1&ids=2", t.Context(), nil, 400},
		{"duplicate id", "ids=1,1", t.Context(), nil, 400},
		{"mixed selection", "ids=1&account_id=2", t.Context(), nil, 400},
		{"invalid", "ids=0", t.Context(), nil, 400},
		{"unsafe", "ids=9007199254740992", t.Context(), nil, 400},
		{"over limit", "ids=" + strings.Repeat("1,", 100) + "2", t.Context(), nil, 400},
		{"observer", "ids=1", service.WithObserverScope(t.Context(), []int64{1}), nil, 403},
		{"restricted", "ids=1", adminaccess.WithPrincipal(t.Context(), &adminaccess.Principal{}), nil, 403},
		{"missing", "ids=1", t.Context(), service.ErrAccountNotFound, 404},
		{"db error", "ids=1", t.Context(), errors.New("private SQL"), 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewChannelHandler(service.NewChannelService(supplyOverviewChannelReader{}, supplyOverviewGroupReader{err: tc.err}, nil, nil, nil), nil, nil)
			r := gin.New()
			r.GET("/impact", h.SupplyAccountImpact)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/impact?"+tc.query, nil).WithContext(tc.ctx))
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			require.NotContains(t, w.Body.String(), "private SQL")
			if tc.status == 200 {
				require.Contains(t, w.Body.String(), `"account_ids":[2,1]`)
			} else {
				require.NotContains(t, w.Body.String(), "account_ids")
			}
		})
	}
}
