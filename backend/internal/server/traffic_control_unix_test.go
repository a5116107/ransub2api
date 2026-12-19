//go:build !windows

package server

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTrafficControlSignalPreservesStreamAndRestoresTraffic(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := t.TempDir()
	marker := filepath.Join(root, "lb-maintenance")
	l := NewLifecycle()
	l.WatchTrafficControl(ctx, root)
	release := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	srv := httptest.NewServer(l.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/responses" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: first\n\n")
			w.(http.Flusher).Flush()
			<-release
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		w.WriteHeader(http.StatusOK)
	})))
	defer srv.Close()
	defer finish()
	stream, err := srv.Client().Get(srv.URL + "/v1/responses")
	require.NoError(t, err)
	defer func() { _ = stream.Body.Close() }()
	reader := bufio.NewReader(stream.Body)
	line, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "data: first\n", line)

	status := func(path string) (int, http.Header) {
		res, err := srv.Client().Get(srv.URL + path)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		return res.StatusCode, res.Header
	}
	require.NoError(t, os.WriteFile(marker, []byte("maintenance\n"), 0600))
	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGUSR1))
	require.Eventually(t, func() bool {
		code, _ := status("/readyz")
		return code == http.StatusServiceUnavailable
	}, time.Second, 10*time.Millisecond)
	code, health := status("/health")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "true", health.Get("X-Sub2API-Maintenance"))
	require.Equal(t, "1", health.Get("X-Sub2API-Active-Requests"))
	code, _ = status("/api/v1/admin/system/load-balancer")
	require.Equal(t, http.StatusOK, code)
	code, _ = status("/v1/responses")
	require.Equal(t, http.StatusServiceUnavailable, code)

	require.NoError(t, os.Remove(marker))
	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGUSR2))
	require.Eventually(t, func() bool {
		code, _ := status("/readyz")
		return code == http.StatusOK
	}, time.Second, 10*time.Millisecond)
	finish()
	rest, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.Contains(t, string(rest), "data: [DONE]")
	resumed, err := srv.Client().Get(srv.URL + "/v1/responses")
	require.NoError(t, err)
	data, err := io.ReadAll(resumed.Body)
	require.NoError(t, err)
	require.NoError(t, resumed.Body.Close())
	require.Equal(t, http.StatusOK, resumed.StatusCode)
	require.Contains(t, string(data), "data: [DONE]")
}

func TestTrafficControlRestoresPersistentMaintenanceOnStartup(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "lb-maintenance"), nil, 0600))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l := NewLifecycle()
	l.WatchTrafficControl(ctx, root)
	require.True(t, l.isUnavailable())
	l.BeginDrain()
	l.SetMaintenance(false)
	require.True(t, l.isUnavailable(), "releasing maintenance must never reverse shutdown")
}
