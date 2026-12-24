//go:build unit

package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type sharedCapacityAccounts struct {
	service.AccountRepository
	accounts []service.Account
}

func (r *sharedCapacityAccounts) ListSchedulableByGroupIDAndPlatform(context.Context, int64, string) ([]service.Account, error) {
	return slices.Clone(r.accounts), nil
}
func (r *sharedCapacityAccounts) ListModelAvailabilityCandidates(context.Context, *int64, []string, bool) ([]service.Account, error) {
	return slices.Clone(r.accounts), nil
}
func (r *sharedCapacityAccounts) GetByID(_ context.Context, id int64) (*service.Account, error) {
	for _, a := range r.accounts {
		if a.ID == id {
			return &a, nil
		}
	}
	return nil, errors.New("fixture account missing")
}
func (r *sharedCapacityAccounts) GetOpenAITurnAdmission(ctx context.Context, id int64) (*service.Account, *service.Account, error) {
	a, err := r.GetByID(ctx, id)
	return a, nil, err
}

type sharedCapacitySettings struct {
	service.SettingRepository
	mu  sync.Mutex
	raw string
}

func (r *sharedCapacitySettings) GetValue(_ context.Context, key string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if key == "priority_scheduling_v1" {
		return r.raw, nil
	}
	return "", service.ErrSettingNotFound
}
func (r *sharedCapacitySettings) Set(_ context.Context, key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if key != "priority_scheduling_v1" {
		return service.ErrSettingNotFound
	}
	r.raw = value
	return nil
}
func (*sharedCapacitySettings) GetMultiple(context.Context, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

type sharedCapacityHistory struct{ service.UsageLogRepository }

func (*sharedCapacityHistory) ReadPrioritySchedulingSignals(_ context.Context, q service.PrioritySchedulingQuery) (map[int64]service.PrioritySchedulingSignal, error) {
	rows := map[int64]service.PrioritySchedulingSignal{}
	for _, id := range q.AccountIDs {
		rows[id] = service.PrioritySchedulingSignal{}
	}
	return rows, nil
}

func TestUpstreamKeyCapacityNativeRoutingAndAnalysisHTTP(t *testing.T) {
	redisServer := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	testUpstreamKeyCapacityNativeRoutingAndAnalysisHTTP(t, client)
}

func TestUpstreamKeyCapacityRealRedisReadOnlyAndRoutingHTTP(t *testing.T) {
	client := isolatedUpstreamKeyRedis(t)
	t.Run("read-only", func(t *testing.T) { testUpstreamKeyCapacityReadOnlyCountsAndPolicy(t, client, true) })
	routing := redis.NewClient(&redis.Options{Addr: client.Options().Addr, DB: 1})
	t.Cleanup(func() { require.NoError(t, routing.Close()) })
	t.Run("routing-http", func(t *testing.T) { testUpstreamKeyCapacityNativeRoutingAndAnalysisHTTP(t, routing) })
}

func testUpstreamKeyCapacityNativeRoutingAndAnalysisHTTP(t *testing.T, client *redis.Client) {
	t.Helper()
	var sends atomic.Int32
	var mu sync.Mutex
	sentKeys := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
			t.Errorf("unexpected forwarding route: %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.Copy(io.Discard, r.Body)
		sends.Add(1)
		mu.Lock()
		sentKeys = append(sentKeys, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_fixture-capacity\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n")
	}))
	t.Cleanup(server.Close)
	cfg := upstreamKeyTestConfig(1, 1)
	cfg.Runtime.Role = config.RuntimeRoleGateway
	cfg.Security.URLAllowlist.AllowPrivateHosts = true
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	transport := newHTTPUpstream(cfg, nil, client, nil)
	if core, ok := transport.(*httpUpstreamService); ok {
		t.Cleanup(func() {
			core.mu.Lock()
			defer core.mu.Unlock()
			for key, entry := range core.clients {
				core.removeClientLocked(key, entry)
			}
		})
	}
	slots, ok := transport.(service.UpstreamKeyConcurrency)
	require.True(t, ok)
	_, held, err := slots.AcquireUpstreamKeySlots(t.Context(), []string{config.UpstreamKeyFingerprint("supplier-fixture")})
	require.NoError(t, err)
	require.NotNil(t, held)
	defer held()
	accounts := &sharedCapacityAccounts{}
	// More aliases than the original bounded selection probe budget. One full
	// credential must not conceal the independent eligible account behind them.
	for id := int64(1); id <= 71; id++ {
		key := "supplier-fixture"
		if id == 71 {
			key = "independent-fixture"
		}
		accounts.accounts = append(accounts.accounts, service.Account{ID: id, Name: fmt.Sprintf("fixture-%d", id), Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: int(id), GroupIDs: []int64{7}, Credentials: map[string]any{"api_key": key, "base_url": server.URL}, Extra: map[string]any{"openai_passthrough": true}})
	}
	settings := service.NewSettingService(&sharedCapacitySettings{}, nil)
	policy := service.DefaultPrioritySchedulingConfig()
	policy.Enabled = true
	require.NoError(t, settings.SavePrioritySchedulingConfig(t.Context(), &policy))
	gateway := service.NewOpenAIGatewayService(accounts, nil, &sharedCapacityHistory{}, nil, nil, nil, nil, nil, cfg, nil, nil, nil, nil, nil, transport, nil, nil, nil, nil, nil, nil, settings, nil)
	t.Cleanup(gateway.CloseOpenAIWSPool)
	t.Cleanup(gateway.StopOpenAICodexTicketHarvester)
	group := int64(7)
	analysis, err := gateway.PriorityAnalysis(t.Context(), service.PriorityAnalysisQuery{GroupID: &group, Model: "gpt-fixture", Minutes: 60})
	require.NoError(t, err)
	require.Len(t, analysis.Snapshot.Candidates, 71)
	require.Nil(t, analysis.Snapshot.SelectionObservation)
	var sharedPool int
	for _, row := range analysis.Snapshot.Candidates {
		require.NotNil(t, row.UpstreamKeyCapacity)
		if row.AccountID < 71 {
			require.Equal(t, "full", row.UpstreamKeyCapacity.State)
			require.EqualValues(t, 1, *row.UpstreamKeyCapacity.InUse)
			if sharedPool == 0 {
				sharedPool = row.UpstreamKeyCapacity.Pool
			}
			require.Equal(t, sharedPool, row.UpstreamKeyCapacity.Pool)
		} else {
			require.Equal(t, "not_limited", row.UpstreamKeyCapacity.State)
			require.NotEqual(t, sharedPool, row.UpstreamKeyCapacity.Pool)
		}
	}
	wire, err := json.Marshal(analysis)
	require.NoError(t, err)
	require.NotContains(t, string(wire), "supplier-fixture")
	require.NotContains(t, string(wire), config.UpstreamKeyFingerprint("supplier-fixture"))
	require.NotContains(t, string(wire), server.URL)
	for _, want := range []int64{71, 1} {
		selected, _, err := gateway.SelectAccountWithScheduler(t.Context(), &group, "", "", "gpt-fixture", nil, service.OpenAIUpstreamTransportAny, false)
		require.NoError(t, err)
		require.NotNil(t, selected)
		require.Equal(t, want, selected.Account.ID)
		require.True(t, selected.Acquired)
		body := []byte(`{"model":"gpt-fixture","stream":true,"input":"public local capacity fixture"}`)
		if want == 1 {
			// The previous observation was available, not a reservation. Another
			// request filling the key before forwarding must still block all I/O.
			_, competingRelease, err := slots.AcquireUpstreamKeySlots(t.Context(), []string{config.UpstreamKeyFingerprint("supplier-fixture")})
			require.NoError(t, err)
			defer competingRelease()
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/v1/responses", strings.NewReader(string(body)))
			require.NoError(t, err)
			request.Header.Set("Authorization", "Bearer supplier-fixture")
			_, err = transport.Do(request, "", selected.Account.ID, selected.Account.Concurrency)
			require.ErrorIs(t, err, service.ErrUpstreamKeyCapacity)
			require.EqualValues(t, 1, sends.Load(), "a stale available observation cannot override the final gate")
			competingRelease()
		}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(body)))
		result, err := gateway.Forward(t.Context(), c, selected.Account, body)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.True(t, result.SucceededForScheduling())
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), "response.completed")
		if selected.ReleaseFunc != nil {
			selected.ReleaseFunc()
		}
		held()
	}
	require.EqualValues(t, 2, sends.Load())
	mu.Lock()
	observedKeys := slices.Clone(sentKeys)
	mu.Unlock()
	require.Equal(t, []string{"Bearer independent-fixture", "Bearer supplier-fixture"}, observedKeys)
	reader, ok := transport.(service.UpstreamKeyCapacityReader)
	require.True(t, ok)
	rows, err := reader.ReadUpstreamKeyCapacity(t.Context(), []string{config.UpstreamKeyFingerprint("supplier-fixture")})
	require.NoError(t, err)
	require.Equal(t, "available", rows[config.UpstreamKeyFingerprint("supplier-fixture")].State)
	require.EqualValues(t, 0, *rows[config.UpstreamKeyFingerprint("supplier-fixture")].InUse)
}
