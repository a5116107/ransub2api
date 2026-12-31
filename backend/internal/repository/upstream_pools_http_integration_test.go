//go:build integration

package repository_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/server/routes"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type poolListSharedReader interface {
	CountUpstreamPools(context.Context, []int64) (map[int64]int, error)
}

type poolListFailedPoolReader struct {
	service.ConcurrencyCache
	poolListSharedReader
}

func TestUpstreamPoolListCurrentBindingHTTP(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var uid, aid, pid, emptyPID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role) VALUES ('pool-admin@test.invalid','fixture','admin') RETURNING id`).Scan(&uid))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials,concurrency) VALUES ('live line','openai','apikey','{"api_key":"not-for-pool-read"}',3) RETURNING id`).Scan(&aid))
	doc := fmt.Sprintf(`{"name":"parent","base_url":"https://user:fixture-url-credential@supplier.test.invalid/?key=fixture-url-query#fixture-url-fragment","concurrency":5,"in_use":99,"lines":[{"account_id":%d,"name":"obsolete","platform":"obsolete","group_ids":[997],"concurrency":98,"can_probe":true,"can_trace":true,"in_use":99,"initial_models":["import-only"],"provenance":{"key":"import-only"}}]}`, aid)
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO upstream_pools(name,config) VALUES('parent',$1::jsonb) RETURNING id`, doc).Scan(&pid))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO upstream_pools(name,config) VALUES('empty','{"in_use":88,"lines":[]}') RETURNING id`).Scan(&emptyPID))
	userRepo := repository.NewUserRepository(client, db)
	u, err := userRepo.GetByID(ctx, uid)
	require.NoError(t, err)
	cfg := &config.Config{JWT: config.JWTConfig{Secret: "pool-http-isolated-test", ExpireHour: 1}}
	auth := service.NewAuthService(client, userRepo, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	token, err := auth.GenerateToken(ctx, u)
	require.NoError(t, err)
	clients, _ := repository.SharedConcurrencyRedisClients(t, 1)
	cache := clients[0]
	base := repository.NewConcurrencyCache(cache, 15, 30)
	probe := service.NewUpstreamBillingProbeService(repository.NewAccountRepository(client, db, nil), nil, nil)
	probe.SetLeaderLock(nil, db)
	t.Cleanup(probe.Stop)
	channels := service.NewChannelService(repository.NewChannelRepository(db), nil, nil, nil, nil)
	directory, err := channels.UpstreamChannelRepository()
	require.NoError(t, err)
	newRouter := func(backend service.ConcurrencyCache) *gin.Engine {
		t.Helper()
		concurrency := service.NewConcurrencyService(backend)
		t.Cleanup(concurrency.StopAPIKeyQueue)
		accounts := admin.NewAccountHandler(nil, nil, nil, nil, nil, nil, nil, nil, nil, concurrency, nil, nil, nil, nil)
		accounts.SetUpstreamBillingProbeService(probe)
		router := gin.New()
		routes.RegisterAdminRoutes(router.Group("/api/v1"), &handler.Handlers{Admin: &handler.AdminHandlers{Account: accounts, Channel: admin.NewChannelHandler(channels, nil, nil)}}, middleware.NewAdminAuthMiddleware(auth, service.NewUserService(userRepo, nil, nil, nil), nil, nil), middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() }), nil, nil, nil)
		return router
	}
	router := newRouter(base)
	get := func() *httptest.ResponseRecorder {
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
		return w
	}
	read := func(wantLoad int, wantPool *int, noLines bool) service.UpstreamChannelBinding {
		t.Helper()
		w := get()
		if wantPool == nil {
			var raw struct {
				Data struct {
					Items []map[string]json.RawMessage
				}
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
			require.Len(t, raw.Data.Items, 2)
			for _, item := range raw.Data.Items {
				require.Equal(t, "null", string(item["in_use"]), "unknown usage must be an explicit JSON null")
			}
		}
		var out struct {
			Data struct {
				Items    []service.UpstreamPool
				Bindings map[int64]service.UpstreamChannelBinding
			}
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.Len(t, out.Data.Items, 2)
		empty := out.Data.Items[1]
		require.Equal(t, emptyPID, empty.ID)
		if wantPool == nil {
			require.Nil(t, empty.InUse)
		} else {
			require.NotNil(t, empty.InUse)
			require.Zero(t, *empty.InUse)
		}
		pool := out.Data.Items[0]
		require.Equal(t, pid, pool.ID)
		require.Empty(t, pool.BaseURL)
		require.Equal(t, wantPool, pool.InUse)
		if noLines {
			require.Empty(t, pool.Lines)
			require.Empty(t, out.Data.Bindings)
			return service.UpstreamChannelBinding{}
		}
		require.Len(t, pool.Lines, 1)
		require.Equal(t, "live line", pool.Lines[0].Name)
		require.NotNil(t, pool.Lines[0].InUse)
		require.Equal(t, wantLoad, *pool.Lines[0].InUse)
		require.Contains(t, out.Data.Bindings, aid)
		return out.Data.Bindings[aid]
	}
	binding := read(0, nil, false)
	require.Zero(t, binding.ChannelID)
	regularKey, liveKey := fmt.Sprintf("concurrency:account:%d", aid), fmt.Sprintf("concurrency:live:account:%d", aid)
	now, err := cache.Time(ctx).Result()
	require.NoError(t, err)
	// The same 90-second-old score is valid for a regular slot, but not Live.
	regularMembers := []redis.Z{{Score: float64(now.Unix() - 901), Member: "expired-regular"}, {Score: float64(now.Unix() - 90), Member: "active-regular"}}
	liveMembers := []redis.Z{{Score: float64(now.Unix() - 90), Member: "expired-live"}, {Score: float64(now.Unix()), Member: "active-live"}}
	require.NoError(t, cache.ZAdd(ctx, regularKey, regularMembers...).Err())
	require.Equal(t, binding, read(1, nil, false))
	require.NoError(t, cache.ZAdd(ctx, liveKey, liveMembers...).Err())
	for _, code := range []string{"supplier-a", "supplier-b"} {
		ch, err := directory.CreateUpstreamChannel(ctx, service.UpstreamChannelMutation{Code: code, Name: code, Confirm: true})
		require.NoError(t, err)
		_, err = directory.BindUpstreamChannelAccounts(ctx, service.UpstreamChannelBindingsMutation{ChannelID: ch.ID, Bindings: []service.UpstreamChannelBinding{binding}, Confirm: true})
		require.NoError(t, err)
		current := read(2, nil, false)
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

	primary := repository.NewRegionalSlotAuthority(db)
	primaryCache, err := repository.NewRegionalConcurrencyCache(base, primary, nil)
	require.NoError(t, err)
	router = newRouter(primaryCache)
	zero, one := 0, 1
	require.Equal(t, binding, read(0, &zero, false), "no committed seats is a measured zero, not the saved count or two Redis slots")
	// An independent SQL seat is not a seat in this pool.
	accountResource := slots.Resource{Kind: "account", ID: aid}
	held, err := primary.Acquire(ctx, accountResource, "list-independent", 3)
	require.NoError(t, err)
	require.True(t, held)
	read(1, &zero, false)
	require.NoError(t, primary.Release(ctx, accountResource, "list-independent"))
	_, err = db.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_build_object('upstream_pool_id',$2::bigint,'upstream_pool_concurrency',5) WHERE id=$1`, aid, pid)
	require.NoError(t, err)
	held, err = primary.AcquirePooledAccount(ctx, aid, pid, "list-pooled", 3)
	require.NoError(t, err)
	require.True(t, held)
	read(1, &one, false)
	// A subscriber cannot observe the global pool ledger even if it uses the same instance in this test.
	localCache, err := repository.NewRegionalConcurrencyCache(base, nil, &slots.Local{DB: db, Region: "pool-list-test"})
	require.NoError(t, err)
	router = newRouter(localCache)
	read(0, nil, false)
	// Losing the primary query must not break the listing or expose saved counts.
	// No connection is opened: this handle is closed before it is used.
	closedDB, err := sql.Open("postgres", "")
	require.NoError(t, err)
	require.NoError(t, closedDB.Close())
	failedCache, err := repository.NewRegionalConcurrencyCache(base, repository.NewRegionalSlotAuthority(closedDB), nil)
	require.NoError(t, err)
	reader, ok := failedCache.(poolListSharedReader)
	require.True(t, ok)
	router = newRouter(poolListFailedPoolReader{ConcurrencyCache: base, poolListSharedReader: reader})
	require.Equal(t, binding, read(2, nil, false), "pool measurement failure must preserve independent account readings")
	router = newRouter(primaryCache)
	// A removed line may still drain a seat. Do not sum only current lines or skip an empty pool.
	_, err = db.ExecContext(ctx, `UPDATE upstream_pools SET config=jsonb_set(config,'{lines}','[]'::jsonb),revision=revision+1 WHERE id=$1`, pid)
	require.NoError(t, err)
	read(0, &one, true)
	require.NoError(t, primary.Release(ctx, accountResource, "list-pooled"))
	read(0, &zero, true)

	// The saved pool is not a fallback account directory. A deleted account
	// keeps its line and channel history, but has no current capacity or tools.
	_, err = db.ExecContext(ctx, `UPDATE upstream_pools SET config=$1::jsonb, revision=revision+1 WHERE id=$2`, doc, pid)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE accounts SET deleted_at=clock_timestamp() WHERE id=$1`, aid)
	require.NoError(t, err)
	w := get()
	var deleted struct {
		Data struct {
			Items    []service.UpstreamPool
			Bindings map[int64]service.UpstreamChannelBinding
		}
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &deleted))
	require.Len(t, deleted.Data.Items, 2)
	require.True(t, deleted.Data.Bindings[aid].Deleted)
	require.Equal(t, binding.ChannelID, deleted.Data.Bindings[aid].ChannelID)
	require.Equal(t, binding.Revision, deleted.Data.Bindings[aid].Revision)
	require.Len(t, deleted.Data.Items[0].Lines, 1)
	line := deleted.Data.Items[0].Lines[0]
	require.Equal(t, aid, line.AccountID)
	require.Empty(t, line.Name)
	require.Empty(t, line.Platform)
	require.Empty(t, line.GroupIDs)
	require.Zero(t, line.Concurrency)
	require.Nil(t, line.InUse)
	require.False(t, line.CanProbe || line.CanTrace)
	_, err = db.ExecContext(ctx, `UPDATE accounts SET deleted_at=NULL WHERE id=$1`, aid)
	require.NoError(t, err)
	require.Equal(t, binding, read(0, &zero, false))
}
