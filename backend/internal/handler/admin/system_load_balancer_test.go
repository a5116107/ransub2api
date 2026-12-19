package admin

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestLoadBalancerDisabledDoesNotAcceptMutations(t *testing.T) {
	t.Setenv("SUB2API_LB_SOCKET", "")
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := &SystemHandler{}
	r.GET("/cluster", h.LoadBalancerState)
	r.POST("/cluster", h.LoadBalancerAction)
	get := httptest.NewRecorder()
	r.ServeHTTP(get, httptest.NewRequest("GET", "/cluster", nil))
	require.Equal(t, 200, get.Code)
	require.Contains(t, get.Body.String(), `"configured":false`)
	post := httptest.NewRecorder()
	r.ServeHTTP(post, httptest.NewRequest("POST", "/cluster", strings.NewReader(`{}`)))
	require.Equal(t, 503, post.Code)
}

func TestLoadBalancerForwardsOnlyFixedPathsOverUnixSocket(t *testing.T) {
	// The test name in t.TempDir can exceed the Unix socket path limit on Windows.
	dir, err := os.MkdirTemp("", "lb-")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.Remove(dir)) })
	socket := filepath.Join(dir, "control.sock")
	l, err := net.Listen("unix", socket)
	require.NoError(t, err)
	type forwarded struct {
		uri, body, auth, cookie string
		err                     error
	}
	calls := make(chan forwarded, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		calls <- forwarded{r.RequestURI, string(body), r.Header.Get("Authorization"), r.Header.Get("Cookie"), err}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"code":0,"data":{"id":"fixture"}}`))
	})}
	go func() { _ = server.Serve(l) }()
	t.Cleanup(func() { _ = server.Close() })
	t.Setenv("SUB2API_LB_SOCKET", socket)
	r := gin.New()
	h := &SystemHandler{}
	r.POST("/cluster", h.LoadBalancerAction)
	r.POST("/cluster/:id/drain-decision", h.LoadBalancerDrainDecision)
	const drain = "/8f7a30cf-e4cd-429a-ac71-907fb856b117/drain-decision"
	for _, tc := range []struct{ suffix, body string }{
		{"", `{"kind":"drain"}`},
		{drain, `{"decision":"continue","node_id":"a","round":3}`},
	} {
		out := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/cluster"+tc.suffix+"?ignored=1", strings.NewReader(tc.body))
		req.Header.Set("Authorization", "fixture")
		req.Header.Set("Cookie", "fixture=1")
		r.ServeHTTP(out, req)
		require.Equal(t, http.StatusAccepted, out.Code)
		require.Contains(t, out.Body.String(), "fixture")
		require.Len(t, calls, 1)
		got := <-calls
		require.NoError(t, got.err)
		require.Equal(t, "/tasks"+tc.suffix, got.uri)
		require.JSONEq(t, tc.body, got.body)
		require.Empty(t, got.auth)
		require.Empty(t, got.cookie)
	}
	for _, id := range []string{"invalid", strings.Repeat("a", 36)} {
		out := httptest.NewRecorder()
		r.ServeHTTP(out, httptest.NewRequest(http.MethodPost, "/cluster/"+id+"/drain-decision", nil))
		require.Equal(t, http.StatusBadRequest, out.Code)
		require.Empty(t, calls)
	}
}

func TestManagedSiteRejectsRacingSingleNodeUpdater(t *testing.T) {
	t.Setenv("SUB2API_LB_SOCKET", "/run/sub2api-lb/controller.sock")
	r := gin.New()
	h := &SystemHandler{}
	r.POST("/update", h.PerformUpdate)
	r.POST("/rollback", h.Rollback)
	r.POST("/restart", h.RestartService)
	for _, path := range []string{"/update", "/rollback", "/restart"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(`{}`)))
		require.Equal(t, 409, w.Code)
		require.Contains(t, w.Body.String(), "load balancer panel")
	}
}
