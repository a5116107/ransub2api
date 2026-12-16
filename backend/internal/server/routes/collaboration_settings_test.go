//go:build unit

package routes

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type collaborationRepo struct {
	service.SettingRepository
	reads  [][]string
	writes []map[string]string
	err    error
}

func (s *collaborationRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	s.reads = append(s.reads, keys)
	return map[string]string{"teams_enabled": "true", "subsites_enabled": "TRUE", "agent_reseller_enabled": "true"}, s.err
}

func (s *collaborationRepo) SetMultiple(_ context.Context, values map[string]string) error {
	s.writes = append(s.writes, values)
	return s.err
}

func TestCollaborationSettingsRoutes(t *testing.T) {
	repo := &collaborationRepo{}
	settings := service.NewSettingService(repo, &config.Config{})
	refreshes := 0
	settings.SetOnUpdateCallback(func() { refreshes++ })
	h := &handler.Handlers{Admin: &handler.AdminHandlers{Setting: admin.NewSettingHandler(settings, nil, nil, nil, nil, nil, nil)}}
	r := gin.New()
	next := func(c *gin.Context) { c.Next() }
	granted := false
	RegisterAdminRoutes(r.Group("/api/v1"), h, next, next, func(c *gin.Context) {
		if !granted {
			c.AbortWithStatus(403)
			return
		}
		c.Next()
	}, nil, nil)
	call := func(method, body string, status int) string {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/admin/collaboration/settings", strings.NewReader(body)))
		require.Equal(t, status, w.Code, w.Body.String())
		if status != 403 {
			require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
		}
		return w.Body.String()
	}
	const body = `{"teams_enabled":false,"subsites_enabled":true}`
	require.JSONEq(t, `{"code":0,"message":"success","data":{"teams_enabled":true,"subsites_enabled":false}}`, call("GET", "", 200))
	require.Len(t, repo.reads, 1)
	require.ElementsMatch(t, []string{"teams_enabled", "subsites_enabled"}, repo.reads[0])
	call("PUT", body, 403)
	granted = true
	for _, invalid := range []string{
		"", `null`, `{}`, `{"teams_enabled":true}`, `{"subsites_enabled":true}`,
		`{"teams_enabled":null,"subsites_enabled":true}`,
		`{"teams_enabled":"true","subsites_enabled":false}`,
		`{"teams_enabled":true,"teams_enabled":false,"subsites_enabled":true}`,
		`{"teams_enabled":false,"subsites_enabled":true,"agent_reseller_enabled":false}`,
		body + `{}`, body + strings.Repeat(" ", 16384),
	} {
		call("PUT", invalid, 400)
	}
	require.Empty(t, repo.writes)
	require.Zero(t, refreshes)
	require.JSONEq(t, `{"code":0,"message":"success","data":`+body+`}`, call("PUT", body, 200))
	require.Equal(t, []map[string]string{{"teams_enabled": "false", "subsites_enabled": "true"}}, repo.writes)
	require.Equal(t, 1, refreshes)
	repo.err = errors.New("fixture storage detail")
	for _, method := range []string{"GET", "PUT"} {
		res := call(method, body, 503)
		require.NotContains(t, res, "fixture storage detail")
		require.NotContains(t, res, "teams_enabled")
		require.Equal(t, 1, refreshes)
	}
}
