package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestLoadBalancerTaskRoutes(t *testing.T) {
	t.Setenv("SUB2API_LB_SOCKET", "")
	const base = "/api/v1/admin/system/load-balancer/tasks/8f7a30cf-e4cd-429a-ac71-907fb856b117/"
	observer := func(c *gin.Context) {
		c.Request = c.Request.WithContext(service.WithObserverScope(c.Request.Context(), []int64{11}))
	}
	for _, tc := range []struct {
		name   string
		guards []gin.HandlerFunc
		status int
	}{
		{"unauthenticated", []gin.HandlerFunc{gin.HandlerFunc(middleware.NewAdminAuthMiddleware(nil, nil, nil, nil))}, http.StatusUnauthorized},
		{"observer", []gin.HandlerFunc{observer, (&admin.AccountHandler{}).AuthorizeObserver}, http.StatusForbidden},
		{"unconfigured", nil, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := gin.New()
			group := router.Group("/api/v1/admin", tc.guards...)
			registerSystemRoutes(group, &handler.Handlers{Admin: &handler.AdminHandlers{System: &admin.SystemHandler{}}})
			for _, action := range []string{"drain-decision", "cancel", "reconcile"} {
				out := httptest.NewRecorder()
				router.ServeHTTP(out, httptest.NewRequest(http.MethodPost, base+action, nil))
				require.Equal(t, tc.status, out.Code, action)
			}
		})
	}
}
