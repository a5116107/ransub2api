//go:build integration

package repository_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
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
	"github.com/stretchr/testify/assert"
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

// Pause a single-account ordinary event after its real database read. The
// pool refresh for this ID is a bulk event and can still publish independently.
type poolSettingsReader struct {
	service.AccountRepository
	service.LatestSchedulerAccountsRepository
	delayID int64
	read    chan *service.Account
	resume  chan struct{}
}

func (r *poolSettingsReader) GetByID(ctx context.Context, id int64) (*service.Account, error) {
	a, err := r.AccountRepository.GetByID(ctx, id)
	if err == nil && id == r.delayID {
		select {
		case r.read <- a:
		case <-r.resume:
			return a, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case <-r.resume:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return a, err
}

func TestUpstreamPoolSettingsHTTP(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var uid, pid, first, second int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role) VALUES ('pool-settings@test.invalid','fixture','admin') RETURNING id`).Scan(&uid))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO upstream_pools(id,name) VALUES (9007199254740993,'shared') RETURNING id`).Scan(&pid))
	_, err := db.ExecContext(ctx, `INSERT INTO upstream_pools(name) VALUES ('reserved')`)
	require.NoError(t, err)
	var original [2]string
	var groupIDs [2]int64
	for i, id := range []*int64{&first, &second} {
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(id,name,platform,type,concurrency,extra)
 VALUES ($3,$1,'openai','apikey',2,jsonb_build_object('upstream_pool_id',$2::bigint,'upstream_pool_concurrency',2,'upstream_pool_quote',0.01234567890123456789,'unknown',null)) RETURNING id,extra::text`, fmt.Sprint("line-", i), pid, []int64{9007199254740993, 9007199254740992}[i]).Scan(id, &original[i]))
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES ($1,'openai') RETURNING id`, fmt.Sprint("pool-product-", i)).Scan(&groupIDs[i]))
		_, err := db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id,priority,created_at) VALUES($1,$2,1,NOW())`, *id, groupIDs[i])
		require.NoError(t, err)
	}
	// Deliberately reverse member order and include fields outside the narrow
	// settings form; a save must neither re-encode nor expose them.
	lines := fmt.Sprintf(`[{"account_id":%d,"model_costs":{"example":0.01234567890123456789},"legacy":9007199254740993},{"account_id":%d}]`, second, first)
	_, err = db.ExecContext(ctx, `UPDATE upstream_pools SET config=jsonb_build_object('name',name,'concurrency',2,'lines',$1::jsonb) WHERE id=$2`, lines, pid)
	require.NoError(t, err)
	userRepo := repository.NewUserRepository(client, db)
	user, err := userRepo.GetByID(ctx, uid)
	require.NoError(t, err)
	cfg := &config.Config{JWT: config.JWTConfig{Secret: "pool-settings-isolated-test", ExpireHour: 1}}
	auth := service.NewAuthService(client, userRepo, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	token, err := auth.GenerateToken(ctx, user)
	require.NoError(t, err)
	clients, _ := repository.SharedConcurrencyRedisClients(t, 1)
	base := repository.NewConcurrencyCache(clients[0], 15, 30)
	primary := repository.NewRegionalSlotAuthority(db)
	primaryCache, err := repository.NewRegionalConcurrencyCache(base, primary, nil)
	require.NoError(t, err)
	localCache, err := repository.NewRegionalConcurrencyCache(base, nil, &slots.Local{DB: db, Region: "pool-settings-test"})
	require.NoError(t, err)
	probe := service.NewUpstreamBillingProbeService(repository.NewAccountRepository(client, db, nil), nil, nil)
	probe.SetLeaderLock(nil, db)
	t.Cleanup(probe.Stop)
	newRouter := func(cache service.ConcurrencyCache) *gin.Engine {
		concurrency := service.NewConcurrencyService(cache)
		t.Cleanup(concurrency.StopAPIKeyQueue)
		accounts := admin.NewAccountHandler(nil, nil, nil, nil, nil, nil, nil, nil, nil, concurrency, nil, nil, nil, nil)
		accounts.SetUpstreamBillingProbeService(probe)
		router := gin.New()
		routes.RegisterAdminRoutes(router.Group("/api/v1"), &handler.Handlers{Admin: &handler.AdminHandlers{Account: accounts}}, middleware.NewAdminAuthMiddleware(auth, service.NewUserService(userRepo, nil, nil, nil), nil, nil), middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() }), nil, nil, nil)
		return router
	}
	put := func(router *gin.Engine, pool int64, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, "PUT", fmt.Sprintf("/api/v1/admin/accounts/upstream-pools/%d", pool), strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	check := func(w *httptest.ResponseRecorder, status int, marker string) {
		t.Helper()
		require.Equal(t, status, w.Code, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.Contains(t, w.Body.String(), marker)
	}
	assertState := func(rev, limit, refreshes int, name string) {
		t.Helper()
		var poolOK, mirrorsOK bool
		var events, bulkEvents, typedEvents int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT revision=$2 AND name=$3 AND config->>'name'=$3
 AND config->'concurrency'=to_jsonb($4::integer) AND config->'lines'=$5::jsonb FROM upstream_pools WHERE id=$1`, pid, rev, name, limit, lines).Scan(&poolOK))
		require.True(t, poolOK)
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*)=2 AND bool_and(extra=jsonb_set(
 CASE WHEN id=$1 THEN $3::jsonb ELSE $4::jsonb END,'{upstream_pool_concurrency}',to_jsonb($5::int)))
 FROM accounts WHERE id IN ($1,$2)`, first, second, original[0], original[1], limit).Scan(&mirrorsOK))
		require.True(t, mirrorsOK)
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*),
 count(*) FILTER (WHERE event_type='account_bulk_changed' AND account_id IS NULL AND payload=jsonb_build_object('account_ids',jsonb_build_array($2::bigint))),
 count(*) FILTER (WHERE event_type='account_changed' AND account_id=$1 AND payload IS NULL)
 FROM scheduler_outbox_retries`, first, second).Scan(&events, &bulkEvents, &typedEvents))
		require.Equal(t, 2*refreshes, events)
		require.Equal(t, refreshes, bulkEvents)
		require.Equal(t, refreshes, typedEvents)
	}
	router := newRouter(primaryCache)
	const valid = `{"revision":1,"name":"renamed","concurrency":1}`
	check(put(newRouter(base), pid, valid), 503, "UPSTREAM_POOL_UNAVAILABLE")
	check(put(newRouter(localCache), pid, valid), 503, "UPSTREAM_POOL_UNAVAILABLE")
	check(put(router, pid+1, valid), 404, "UPSTREAM_POOL_NOT_FOUND")
	check(put(router, pid, `{"revision":1,"name":"renamed","concurrency":1,"lines":[]}`), 400, "Invalid pool settings")
	check(put(router, pid, valid+` {}`), 400, "Invalid pool settings")
	assertState(1, 2, 0, "shared")

	for i, id := range []int64{first, second} {
		held, err := primary.AcquirePooledAccount(ctx, id, pid, fmt.Sprint("old-", i), 2)
		require.NoError(t, err)
		require.True(t, held)
	}
	check(put(router, pid, valid), 409, "UPSTREAM_POOL_BUSY")
	assertState(1, 2, 0, "shared")
	require.NoError(t, primary.Release(ctx, slots.Resource{Kind: "account", ID: second}, "old-1"))
	// Queue a real admission behind the pool budget, then queue the
	// settings write behind that admission's account budget. Observe both
	// SQL waits before releasing the gate; no timing assumption picks the winner.
	db.SetMaxOpenConns(4)
	gate, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = gate.Rollback() }()
	var gatePID int
	require.NoError(t, gate.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&gatePID))
	require.NoError(t, slots.LockPoolCapacity(ctx, gate, pid))
	type admissionResult struct {
		held bool
		err  error
	}
	admission := make(chan admissionResult, 1)
	go func() {
		held, err := primary.AcquirePooledAccount(ctx, second, pid, "pre-edit", 2)
		admission <- admissionResult{held, err}
	}()
	assertWaiting := func(blocker int, query string) int {
		t.Helper()
		var waiting int
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			err := db.QueryRowContext(ctx, `SELECT COALESCE(min(pid),0) FROM pg_stat_activity
 WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE $2 AND $1=ANY(pg_blocking_pids(pid))`, blocker, query).Scan(&waiting)
			assert.NoError(c, err)
			assert.Positive(c, waiting)
		}, 5*time.Second, 10*time.Millisecond)
		return waiting
	}
	const budgetWait = "SELECT resource_id FROM regional_slot_budgets%"
	admissionPID := assertWaiting(gatePID, budgetWait)
	edit := make(chan *httptest.ResponseRecorder, 1)
	go func() { edit <- put(router, pid, valid) }()
	assertWaiting(admissionPID, budgetWait)
	require.NoError(t, gate.Commit())
	result := <-admission
	require.NoError(t, result.err)
	require.True(t, result.held)
	check(<-edit, 409, "UPSTREAM_POOL_BUSY")
	assertState(1, 2, 0, "shared")
	require.NoError(t, primary.Release(ctx, slots.Resource{Kind: "account", ID: second}, "pre-edit"))
	db.SetMaxOpenConns(1)

	check(put(router, pid, `{"revision":1,"name":"reserved","concurrency":1}`), 409, "UPSTREAM_POOL_NAME_EXISTS")
	assertState(1, 2, 0, "shared") // Includes rollback of account mirrors and outbox.
	check(put(router, pid, valid), 200, `"revision":2`)
	assertState(2, 1, 1, "renamed")
	check(put(router, pid, valid), 409, "UPSTREAM_POOL_CONFLICT")
	check(put(router, pid, `{"revision":2,"name":"renamed","concurrency":1}`), 200, `"revision":2`)
	assertState(2, 1, 1, "renamed")
	held, err := primary.AcquirePooledAccount(ctx, second, pid, "over-new-limit", 2)
	require.NoError(t, err)
	require.False(t, held)
	require.NoError(t, primary.Release(ctx, slots.Resource{Kind: "account", ID: first}, "old-0"))
	held, err = primary.AcquirePooledAccount(ctx, second, pid, "new-after-release", 2)
	require.NoError(t, err)
	require.True(t, held)
	require.NoError(t, primary.Release(ctx, slots.Resource{Kind: "account", ID: second}, "new-after-release"))

	// Two writers with the same displayed revision cannot both win, even
	// with independent database connections.
	db.SetMaxOpenConns(4)
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, name := range []string{"one-writer", "other-writer"} {
		go func() { results <- put(router, pid, fmt.Sprintf(`{"revision":2,"name":%q,"concurrency":2}`, name)) }()
	}
	a, b := <-results, <-results
	if b.Code == 200 {
		a, b = b, a
	}
	check(a, 200, `"revision":3`)
	check(b, 409, "UPSTREAM_POOL_CONFLICT")
	var saved struct{ Data service.PoolSettings }
	require.NoError(t, json.Unmarshal(a.Body.Bytes(), &saved))
	assertState(3, 2, 2, saved.Data.Name)

	// Force this save to allocate its notification before another event, but
	// commit after the real consumer advances past that other event's ID.
	// Disable periodic rebuilds so they cannot mask a lost invalidation.
	cache := repository.NewSchedulerCache(clients[0])
	outbox := repository.NewSchedulerOutboxRepository(db)
	accountRepo := repository.NewAccountRepository(client, db, nil)
	reader := &poolSettingsReader{
		AccountRepository: accountRepo, LatestSchedulerAccountsRepository: accountRepo.(service.LatestSchedulerAccountsRepository),
		delayID: second, read: make(chan *service.Account, 1), resume: make(chan struct{}, 1),
	}
	scheduler := service.NewSchedulerSnapshotService(cache, outbox, reader, repository.NewGroupRepository(client, db), &config.Config{RunMode: config.RunModeStandard})
	scheduler.Start()
	t.Cleanup(scheduler.Stop)
	t.Cleanup(func() { close(reader.resume) })
	assertCachedCapacity := func(limit int) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			for i, id := range []int64{first, second} {
				account, err := cache.GetAccount(ctx, id)
				if assert.NoError(c, err) && assert.NotNil(c, account) {
					assert.EqualValues(c, limit, account.Extra["upstream_pool_concurrency"], "account %d", id)
				}
				bucket := service.SchedulerBucket{GroupID: groupIDs[i], Platform: service.PlatformOpenAI, Mode: service.SchedulerModeSingle}
				accounts, hit, err := cache.GetSnapshot(ctx, bucket)
				if assert.NoError(c, err) && assert.True(c, hit) && assert.Len(c, accounts, 1) {
					assert.Equal(c, id, accounts[0].ID)
					assert.EqualValues(c, limit, accounts[0].Extra["upstream_pool_concurrency"], "group %d", groupIDs[i])
				}
			}
		}, 8*time.Second, 30*time.Millisecond)
	}
	assertCachedCapacity(2)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var pending int
		assert.NoError(c, db.QueryRowContext(ctx, `SELECT count(*) FROM scheduler_outbox_retries`).Scan(&pending))
		assert.Zero(c, pending, "drain previous saves before forcing an out-of-order commit")
	}, 6*time.Second, 30*time.Millisecond)
	_, err = db.ExecContext(ctx, `CREATE FUNCTION wait_for_pool_settings_commit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN PERFORM pg_advisory_xact_lock(831021); RETURN NEW; END $$;
CREATE TRIGGER wait_for_pool_settings_commit BEFORE UPDATE ON upstream_pools
FOR EACH ROW EXECUTE FUNCTION wait_for_pool_settings_commit()`)
	require.NoError(t, err)
	commitGate, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = commitGate.Rollback() }()
	require.NoError(t, commitGate.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&gatePID))
	_, err = commitGate.ExecContext(ctx, `SELECT pg_advisory_xact_lock(831021)`)
	require.NoError(t, err)
	go func() { edit <- put(router, pid, `{"revision":3,"name":"delayed","concurrency":3}`) }()
	assertWaiting(gatePID, "UPDATE upstream_pools SET name=%")
	var laterEvent int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO scheduler_outbox (event_type) VALUES ('account_last_used') RETURNING id`).Scan(&laterEvent))
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		watermark, err := cache.GetOutboxWatermark(ctx)
		assert.NoError(c, err)
		assert.Equal(c, laterEvent, watermark)
	}, 5*time.Second, 30*time.Millisecond)
	assertCachedCapacity(2)
	// In one ordinary batch the bulk event visits the group first. Its next
	// event reads 2 and will skip a redundant rebuild of the same bucket.
	var lastOrdinary int64
	require.NoError(t, db.QueryRowContext(ctx, `WITH pushed AS (
 INSERT INTO scheduler_outbox (event_type, account_id, payload) VALUES
 ('account_bulk_changed', NULL, jsonb_build_object('account_ids', jsonb_build_array($1::bigint))),
 ('account_changed', $1, NULL) RETURNING id) SELECT max(id) FROM pushed`, second).Scan(&lastOrdinary))
	var stale *service.Account
	select {
	case stale = <-reader.read:
		require.EqualValues(t, 2, stale.Extra["upstream_pool_concurrency"])
	case <-ctx.Done():
		t.Fatal("ordinary consumer did not reach its pre-publication read")
	}
	require.NoError(t, commitGate.Commit())
	check(<-edit, 200, `"revision":4`)
	assertCachedCapacity(3)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var pending int
		assert.NoError(c, db.QueryRowContext(ctx, `SELECT count(*) FROM scheduler_outbox_retries`).Scan(&pending))
		assert.Zero(c, pending, "refresh is acknowledged only after publication")
	}, 5*time.Second, 30*time.Millisecond)
	reader.resume <- struct{}{}
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		watermark, err := cache.GetOutboxWatermark(ctx)
		assert.NoError(c, err)
		assert.Equal(c, lastOrdinary, watermark)
	}, 5*time.Second, 30*time.Millisecond)
	assertCachedCapacity(3)
	// Delayed request feedback is a second publisher, not an outbox retry.
	require.NoError(t, scheduler.UpdateAccountInCache(ctx, stale))
	assertCachedCapacity(3)
}
