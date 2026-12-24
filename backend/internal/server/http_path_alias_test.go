//go:build unit

package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestProvideHTTPServerAppliesGatewayPathAlias 确认生产 HTTP handler 真的套了
// 网关路径规范化层（0~N 个 /v1 前缀都能命中同一个普通路由）。
func TestProvideHTTPServerAppliesGatewayPathAlias(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/v1/messages", func(c *gin.Context) {
		c.String(http.StatusOK, "canonical")
	})

	srv := ProvideHTTPServer(&config.Config{}, router, NewLifecycle())
	require.NotNil(t, srv.Handler)

	for _, requestPath := range []string{
		"/v1/messages",
		"/v1/v1/messages",
		"/v1/v1/v1/v1/v1/v1/messages",
		"/messages",
	} {
		req := httptest.NewRequest(http.MethodPost, requestPath, strings.NewReader(`{}`))
		w := httptest.NewRecorder()
		srv.Handler.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, "path=%q", requestPath)
		require.Equal(t, "canonical", w.Body.String(), "path=%q", requestPath)
	}

	// 折叠后仍然不存在的子路径要拿到 JSON 诊断，而不是空 404。
	req := httptest.NewRequest(http.MethodPost, "/v1/v1/definitely-not-a-route", strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	srv.Handler.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code)
	require.Contains(t, w.Header().Get("Content-Type"), "application/json")
	require.Contains(t, w.Body.String(), "Base URL")
}

func TestProvideHTTPServerCountsAndRejectsNormalizedBusinessPaths(t *testing.T) {
	for _, h2c := range []bool{false, true} {
		for _, path := range []string{"//v1/chat/completions", "/v1//chat/completions/", "/chat/completions", "/v1/v1/chat/completions"} {
			t.Run(path+fmt.Sprint(h2c), func(t *testing.T) {
				l := NewLifecycle()
				router := gin.New()
				calls := 0
				router.POST("/v1/chat/completions", func(c *gin.Context) {
					calls++
					require.Equal(t, "/v1/chat/completions", c.Request.URL.Path)
					l.mu.Lock()
					count := l.businessActive
					l.mu.Unlock()
					require.Equal(t, 1, count)
					c.Status(http.StatusOK)
				})
				router.GET("/health", func(c *gin.Context) { c.Status(http.StatusOK) })
				router.GET("/api/v1/admin/system/load-balancer", func(c *gin.Context) { c.Status(http.StatusOK) })
				cfg := ingressTestConfig()
				cfg.Server.H2C.Enabled = h2c
				srv := ProvideHTTPServer(cfg, router, l)
				request := func(method, target string) *httptest.ResponseRecorder {
					w := httptest.NewRecorder()
					srv.Handler.ServeHTTP(w, httptest.NewRequest(method, target, nil))
					return w
				}
				require.Equal(t, http.StatusOK, request(http.MethodPost, path).Code)
				l.SetMaintenance(true)
				require.Equal(t, http.StatusServiceUnavailable, request(http.MethodPost, path).Code)
				require.Equal(t, 1, calls)
				health := request(http.MethodGet, "/health")
				require.Equal(t, http.StatusOK, health.Code)
				require.Equal(t, "0", health.Header().Get("X-Sub2API-Active-Requests"))
				require.Equal(t, http.StatusServiceUnavailable, request(http.MethodGet, "/readyz").Code)
				require.Equal(t, http.StatusOK, request(http.MethodGet, "/api/v1/admin/system/load-balancer").Code)
				l.SetMaintenance(false)
				require.Equal(t, http.StatusOK, request(http.MethodGet, "/readyz").Code)
			})
		}
	}
}

func TestProvideHTTPServerAliasesPreserveBodyLimit(t *testing.T) {
	for _, path := range []string{"/responses", "/v1/v1/responses", "/v1//responses/"} {
		t.Run(path, func(t *testing.T) {
			router := gin.New()
			router.POST("/v1/responses", func(c *gin.Context) {
				_, err := io.ReadAll(c.Request.Body)
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) {
					c.Status(http.StatusRequestEntityTooLarge)
					return
				}
				c.Status(http.StatusOK)
			})
			srv := ProvideHTTPServer(ingressTestConfig(), router, NewLifecycle())
			w := httptest.NewRecorder()
			srv.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(strings.Repeat("x", 1025))))
			require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		})
	}
}

func TestProvideHTTPServerAliasesPreserveLiveStreamsDuringMaintenance(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	l := NewLifecycle()
	router := gin.New()
	var admitted atomic.Int32
	router.Use(func(c *gin.Context) { admitted.Add(1); c.Next() })
	release := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	router.POST("/v1/responses", func(c *gin.Context) {
		body, err := io.ReadAll(c.Request.Body)
		if err != nil || string(body) != `{"stream":true}` || c.Query("fixture") != "1" || c.GetHeader("X-Fixture") != "preserved" {
			c.Status(http.StatusBadRequest)
			return
		}
		c.Header("Content-Type", "text/event-stream")
		_, _ = io.WriteString(c.Writer, "data: first\n\n")
		c.Writer.Flush()
		select {
		case <-release:
			_, _ = io.WriteString(c.Writer, "data: [DONE]\n\n")
		case <-ctx.Done():
		}
	})
	router.GET("/v1/realtime", func(c *gin.Context) {
		conn, err := websocket.Accept(c.Writer, c.Request, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		if conn.Write(ctx, websocket.MessageText, []byte("ready")) != nil {
			return
		}
		kind, data, err := conn.Read(ctx)
		if err == nil {
			_ = conn.Write(ctx, kind, data)
		}
	})
	router.GET("/health", func(c *gin.Context) { c.Status(http.StatusOK) })
	srv := httptest.NewServer(ProvideHTTPServer(ingressTestConfig(), router, l).Handler)
	defer srv.Close()
	defer finish()
	request := func() *http.Response {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/v1/responses?fixture=1", strings.NewReader(`{"stream":true}`))
		require.NoError(t, err)
		req.Header.Set("X-Fixture", "preserved")
		res, err := srv.Client().Do(req)
		require.NoError(t, err)
		return res
	}
	stream := request()
	defer func() { _ = stream.Body.Close() }()
	require.Equal(t, http.StatusOK, stream.StatusCode)
	reader := bufio.NewReader(stream.Body)
	line, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "data: first\n", line)
	require.EqualValues(t, 1, admitted.Load(), "the original middleware chain runs once")
	l.SetMaintenance(true)
	denied := request()
	require.Equal(t, http.StatusServiceUnavailable, denied.StatusCode)
	require.NoError(t, denied.Body.Close())
	require.EqualValues(t, 1, admitted.Load(), "maintenance rejects aliases before admission")
	finish()
	rest, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.Contains(t, string(rest), "data: [DONE]")
	l.SetMaintenance(false)
	resumed := request()
	require.Equal(t, http.StatusOK, resumed.StatusCode)
	_, err = io.Copy(io.Discard, resumed.Body)
	require.NoError(t, err)
	require.NoError(t, resumed.Body.Close())
	require.EqualValues(t, 2, admitted.Load())

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/v1/realtime"
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	_, data, err := conn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "ready", string(data))
	l.SetMaintenance(true)
	_, response, err := websocket.Dial(ctx, wsURL, nil)
	require.Error(t, err)
	require.NotNil(t, response)
	require.Equal(t, http.StatusServiceUnavailable, response.StatusCode)
	if response.Body != nil {
		require.NoError(t, response.Body.Close())
	}
	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte("still-open")))
	_, data, err = conn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "still-open", string(data), "an admitted WebSocket survives maintenance")
	require.EqualValues(t, 3, admitted.Load())
	l.SetMaintenance(false)
}
