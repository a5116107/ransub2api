//go:build unit

package admin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type supplyOverviewGroupReader struct {
	service.GroupRepository
	err error
}

func (r supplyOverviewGroupReader) ListActive(context.Context) ([]service.Group, error) {
	return []service.Group{}, r.err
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
				require.Contains(t, w.Body.String(), `"lines":[]`)
				require.Contains(t, w.Body.String(), `"dispatchable":false`)
			}
		})
	}
}
