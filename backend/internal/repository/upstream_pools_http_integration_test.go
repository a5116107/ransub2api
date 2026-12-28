//go:build integration

package repository_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/server/routes"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestUpstreamPoolListCurrentBindingHTTP(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var uid, aid, pid int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role) VALUES ('pool-admin@test.invalid','fixture','admin') RETURNING id`).Scan(&uid))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials,concurrency) VALUES ('live line','openai','apikey','{"api_key":"not-for-pool-read"}',3) RETURNING id`).Scan(&aid))
	doc := fmt.Sprintf(`{"name":"parent","base_url":"https://user:fixture-url-credential@supplier.test.invalid/?key=fixture-url-query#fixture-url-fragment","concurrency":5,"in_use":99,"lines":[{"account_id":%d,"name":"obsolete","in_use":99,"initial_models":["import-only"],"provenance":{"key":"import-only"}}]}`, aid)
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO upstream_pools(name,config) VALUES('parent',$1::jsonb) RETURNING id`, doc).Scan(&pid))
	userRepo := repository.NewUserRepository(client, db)
	u, err := userRepo.GetByID(ctx, uid)
	require.NoError(t, err)
	cfg := &config.Config{JWT: config.JWTConfig{Secret: "pool-http-isolated-test", ExpireHour: 1}}
	auth := service.NewAuthService(client, userRepo, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	token, err := auth.GenerateToken(ctx, u)
	require.NoError(t, err)
	clients, _ := repository.SharedConcurrencyRedisClients(t, 1)
	cache := clients[0]
	slots := service.NewConcurrencyService(repository.NewConcurrencyCache(cache, 15, 30))
	t.Cleanup(slots.StopAPIKeyQueue)
	probe := service.NewUpstreamBillingProbeService(repository.NewAccountRepository(client, db, nil), nil, nil)
	probe.SetLeaderLock(nil, db)
	t.Cleanup(probe.Stop)
	accounts := admin.NewAccountHandler(nil, nil, nil, nil, nil, nil, nil, nil, nil, slots, nil, nil, nil, nil)
	accounts.SetUpstreamBillingProbeService(probe)
	channels := service.NewChannelService(repository.NewChannelRepository(db), nil, nil, nil, nil)
	directory, err := channels.UpstreamChannelRepository()
	require.NoError(t, err)
	router := gin.New()
	routes.RegisterAdminRoutes(router.Group("/api/v1"), &handler.Handlers{Admin: &handler.AdminHandlers{Account: accounts, Channel: admin.NewChannelHandler(channels, nil, nil)}}, middleware.NewAdminAuthMiddleware(auth, service.NewUserService(userRepo, nil, nil, nil), nil, nil), middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() }), nil, nil, nil)
	read := func(wantLoad int) service.UpstreamChannelBinding {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, "GET", "/api/v1/admin/accounts/upstream-pools", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		for _, value := range []string{"not-for-pool-read", "import-only", "obsolete", "fixture-url-"} {
			require.NotContains(t, w.Body.String(), value)
		}
		var out struct {
			Data struct {
				Items    []service.UpstreamPool
				Bindings map[int64]service.UpstreamChannelBinding
			}
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.Len(t, out.Data.Items, 1)
		pool := out.Data.Items[0]
		require.Equal(t, pid, pool.ID)
		require.Empty(t, pool.BaseURL)
		require.Nil(t, pool.InUse)
		require.Len(t, pool.Lines, 1)
		require.Equal(t, "live line", pool.Lines[0].Name)
		require.NotNil(t, pool.Lines[0].InUse)
		require.Equal(t, wantLoad, *pool.Lines[0].InUse)
		require.Contains(t, out.Data.Bindings, aid)
		return out.Data.Bindings[aid]
	}
	binding := read(0)
	require.Zero(t, binding.ChannelID)
	regularKey, liveKey := fmt.Sprintf("concurrency:account:%d", aid), fmt.Sprintf("concurrency:live:account:%d", aid)
	now, err := cache.Time(ctx).Result()
	require.NoError(t, err)
	// The same 90-second-old score is valid for a regular slot, but not Live.
	regularMembers := []redis.Z{{Score: float64(now.Unix() - 901), Member: "expired-regular"}, {Score: float64(now.Unix() - 90), Member: "active-regular"}}
	liveMembers := []redis.Z{{Score: float64(now.Unix() - 90), Member: "expired-live"}, {Score: float64(now.Unix()), Member: "active-live"}}
	require.NoError(t, cache.ZAdd(ctx, regularKey, regularMembers...).Err())
	require.Equal(t, binding, read(1))
	require.NoError(t, cache.ZAdd(ctx, liveKey, liveMembers...).Err())
	for _, code := range []string{"supplier-a", "supplier-b"} {
		ch, err := directory.CreateUpstreamChannel(ctx, service.UpstreamChannelMutation{Code: code, Name: code, Confirm: true})
		require.NoError(t, err)
		_, err = directory.BindUpstreamChannelAccounts(ctx, service.UpstreamChannelBindingsMutation{ChannelID: ch.ID, Bindings: []service.UpstreamChannelBinding{binding}, Confirm: true})
		require.NoError(t, err)
		current := read(2)
		require.Equal(t, ch.ID, current.ChannelID)
		require.Equal(t, binding.Revision+1, current.Revision)
		binding = current
	}
	regularAfter, err := cache.ZRangeWithScores(ctx, regularKey, 0, -1).Result()
	require.NoError(t, err)
	require.Equal(t, regularMembers, regularAfter)
	liveAfter, err := cache.ZRangeWithScores(ctx, liveKey, 0, -1).Result()
	require.NoError(t, err)
	require.Equal(t, liveMembers, liveAfter)
	var unchanged bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT revision=1 AND config=$1::jsonb FROM upstream_pools WHERE id=$2`, doc, pid).Scan(&unchanged))
	require.True(t, unchanged)
}
