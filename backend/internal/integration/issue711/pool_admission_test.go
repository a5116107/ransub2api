//go:build integration

package issue711_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/gin-gonic/gin"
	"github.com/lib/pq"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIssue711RegionalPoolAdmission(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f.db.SetMaxOpenConns(1)
	primary := repository.NewRegionalSlotAuthority(f.db)
	id := f.ids[0]
	_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=1,extra=extra || '{"upstream_pool_id":7,"upstream_pool_concurrency":2}'::jsonb WHERE id=$1`, id)
	require.NoError(t, err)
	for i, rdb := range f.redis {
		cache, err := repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(rdb, 15, 30), primary, nil)
		require.NoError(t, err)
		svc := service.NewConcurrencyService(cache)
		defer svc.StopAPIKeyQueue()
		for _, limit := range []int{1, 0} {
			got, err := svc.AcquireAccountSlot(ctx, id, limit)
			require.NoError(t, err)
			require.False(t, got.Acquired, "gateway %d must not admit a pooled account as independent", i)
		}
		require.NoError(t, f.publish(ctx, i, []int64{id}, nil))
		accounts, hit, err := f.cache[i].GetSnapshot(ctx, f.bucket)
		require.NoError(t, err)
		require.True(t, hit)
		require.Len(t, accounts, 1)
		require.Contains(t, accounts[0].Extra, "upstream_pool_id")
		require.Contains(t, accounts[0].Extra, "upstream_pool_concurrency")
	}
	var now time.Time
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now))
	grant := slots.Grant{Resource: slots.Resource{Kind: "account", ID: id}, LeaseID: fmt.Sprintf("pool-%d", now.UnixMicro()), Region: "west", Slots: 1, Revision: 1, IssuedAt: now, ExpiresAt: now.Add(time.Minute)}
	require.ErrorIs(t, primary.Issue(ctx, grant), slots.ErrUnavailable)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{}' WHERE id=$1`, id)
	require.NoError(t, err)
	cache, err := repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(f.redis[0], 15, 30), primary, nil)
	require.NoError(t, err)
	svc := service.NewConcurrencyService(cache)
	defer svc.StopAPIKeyQueue()
	got, err := svc.AcquireAccountSlot(ctx, id, 1)
	require.NoError(t, err)
	require.True(t, got.Acquired)
	defer got.ReleaseFunc()
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{"upstream_pool_id":null}' WHERE id=$1`, id)
	require.NoError(t, err)
	transfer := cache.(service.LiveLeaseTransferCache)
	request := service.LiveLeaseTransferRequest{AccountID: id, AccountMax: 1, AccountRequestID: got.RequestID, UserID: 11, APIKeyID: 12, LeaseID: grant.LeaseID}
	ok, err := transfer.AcquireLiveLeaseTransferring(ctx, request, nil)
	require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
	require.False(t, ok)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{}' WHERE id=$1`, id)
	require.NoError(t, err)
	ok, err = transfer.AcquireLiveLeaseTransferring(ctx, request, nil)
	require.NoError(t, err)
	require.True(t, ok, "refusal must leave the exact source available")
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{"upstream_pool_id":1}' WHERE id=$1`, id)
	require.NoError(t, err)
	ok, err = transfer.AcquireLiveLeaseTransferring(ctx, request, nil)
	require.NoError(t, err)
	require.True(t, ok, "replaying a committed transfer must not allocate a new slot")
	require.NoError(t, cache.(service.LiveConcurrencyCache).ReleaseLiveLease(ctx, id, 11, 12, request.LeaseID))
	count, err := cache.GetAccountConcurrency(ctx, id)
	require.NoError(t, err)
	require.Zero(t, count)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{}',concurrency=0 WHERE id=$1`, id)
	require.NoError(t, err)
	unlimited, err := svc.AcquireAccountSlot(ctx, id, 0)
	require.NoError(t, err)
	require.True(t, unlimited.Acquired)
	unlimited.ReleaseFunc()
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=1 WHERE id=$1`, id)
	require.NoError(t, err)
	require.NoError(t, f.db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&grant.IssuedAt))
	grant.ExpiresAt = grant.IssuedAt.Add(time.Minute)
	require.NoError(t, primary.Issue(ctx, grant))
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{"upstream_pool_concurrency":"invalid"}' WHERE id=$1`, id)
	require.NoError(t, err)
	renewed := grant
	renewed.Revision++
	renewed.ExpiresAt = renewed.ExpiresAt.Add(time.Minute)
	require.ErrorIs(t, primary.Renew(ctx, renewed), slots.ErrUnavailable)
	require.NoError(t, primary.BeginDrain(ctx, grant.Region, grant.LeaseID))
	require.NoError(t, primary.Close(ctx, grant.Region, slots.DrainReceipt{LeaseID: grant.LeaseID, Region: grant.Region, Revision: grant.Revision}))

}

// Inject a lost ordinary reply with the exact identity generated by the service.
// Both seat ownership and cleanup still go through the real regional cache.
type ordinaryReplyLost struct {
	service.ConcurrencyCache
	before   func(string)
	acquired bool
}

func (c *ordinaryReplyLost) AcquireAccountSlot(ctx context.Context, id int64, limit int, request string) (bool, error) {
	c.before(request)
	var err error
	c.acquired, err = c.ConcurrencyCache.AcquireAccountSlot(ctx, id, limit, request)
	if err != nil {
		return false, err
	}
	return false, context.DeadlineExceeded
}

func (c *ordinaryReplyLost) TrackAccountRequest(ctx context.Context, id int64, request string, finite bool, check func() (bool, error)) (bool, error) {
	regional := c.ConcurrencyCache.(service.AccountRequestTracker)
	var err error
	c.acquired, err = regional.TrackAccountRequest(ctx, id, request, finite, check)
	if err != nil || !c.acquired {
		return false, err
	}
	c.before(request)
	if ctx.Err() != nil {
		return true, nil
	}
	return false, context.DeadlineExceeded
}

// Stop at the transport boundary, after real HTTP selection and admission.
type drainingTransport struct {
	service.HTTPUpstream
	onSend func(int64)
}

func (u *drainingTransport) Do(_ *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	u.onSend(id)
	return nil, context.Canceled
}

func TestIssue711RegionalPoolDrainBeforeAdmission(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	eastDB := f.driver[1].DB()
	f.db.SetMaxOpenConns(1)
	eastDB.SetMaxOpenConns(1)
	west, east := repository.NewRegionalSlotAuthority(f.db), repository.NewRegionalSlotAuthority(eastDB)
	a, b, c := f.ids[0], f.ids[1], f.ids[2]
	var pool int64
	require.NoError(t, f.db.QueryRowContext(ctx, `INSERT INTO upstream_pools(name,config) VALUES('pool-drain',
 jsonb_build_object('concurrency',2,'lines',jsonb_build_array(jsonb_build_object('account_id',$1::bigint),
 jsonb_build_object('account_id',$2::bigint),jsonb_build_object('account_id',$3::bigint)))) RETURNING id`, a, b, c).Scan(&pool))
	bind := func(t *testing.T, id int64) {
		t.Helper()
		_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=3,extra=jsonb_build_object('upstream_pool_id',$2::bigint,'upstream_pool_concurrency',2) WHERE id=$1`, id, pool)
		require.NoError(t, err)
	}
	// A refused attempt must not consume either budget or retire its request ID.
	var admitted int
	tryPool := func(t *testing.T, id int64, want bool) {
		t.Helper()
		request := fmt.Sprintf("drain-%d-%d", id, admitted)
		ok, err := east.AcquirePooledAccount(ctx, id, pool, request, 3)
		require.NoError(t, err)
		if ok {
			admitted++ // The successful ID stays retired, even after release.
			require.NoError(t, east.Release(ctx, slots.Resource{Kind: "account", ID: id}, request))
		} else {
			var exists bool
			require.NoError(t, eastDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM regional_primary_slots WHERE request_id=$1)`, request).Scan(&exists))
			require.False(t, exists)
		}
		require.Equal(t, want, ok, "pool admission for account %d", id)
		var used int
		require.NoError(t, eastDB.QueryRowContext(ctx, `SELECT primary_used FROM regional_slot_budgets WHERE kind='account' AND resource_id=$1`, id).Scan(&used))
		require.Zero(t, used)
		counts, err := east.CountUpstreamPools(ctx, []int64{pool})
		require.NoError(t, err)
		require.Zero(t, counts[pool])
	}
	t.Run("unlimited rechecks pause after budget wait even under stricter session defaults", func(t *testing.T) {
		_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=0 WHERE id=$1`, a)
		require.NoError(t, err)
		_, err = f.db.ExecContext(ctx, `INSERT INTO regional_slot_budgets(kind,resource_id) VALUES('account',$1) ON CONFLICT DO NOTHING`, a)
		require.NoError(t, err)
		_, err = eastDB.ExecContext(ctx, `SET default_transaction_isolation='repeatable read'`)
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := eastDB.ExecContext(ctx, `RESET default_transaction_isolation`)
			assert.NoError(t, err)
		})
		var waiter int
		require.NoError(t, eastDB.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&waiter))
		cache, err := repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(f.redis[1], 15, 30), east, nil)
		require.NoError(t, err)
		svc := service.NewConcurrencyService(cache)
		defer svc.StopAPIKeyQueue()
		tx, err := f.db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		require.NoError(t, slots.LockAccountCapacity(ctx, tx, a))
		// The performance writer does not modify the locked account row.
		_, err = tx.ExecContext(ctx, `INSERT INTO account_performance_monitors(account_id,paused) VALUES($1,true)`, a)
		require.NoError(t, err)
		done := make(chan error, 1)
		go func() {
			result, err := svc.AcquireAccountSlot(ctx, a, 0)
			if err == nil && result.Acquired {
				result.ReleaseFunc()
				err = errors.New("admitted after pause committed")
			}
			done <- err
		}()
		require.Eventually(t, func() bool {
			var blocked bool
			return tx.QueryRowContext(ctx, `SELECT pg_backend_pid()=ANY(pg_blocking_pids($1))`, waiter).Scan(&blocked) == nil && blocked
		}, 2*time.Second, 10*time.Millisecond)
		require.NoError(t, tx.Commit())
		require.NoError(t, <-done)
		_, err = f.db.ExecContext(ctx, `DELETE FROM account_performance_monitors WHERE account_id=$1`, a)
		require.NoError(t, err)
	})
	t.Run("committed unlimited admission is compensated on lost or cancelled reply", func(t *testing.T) {
		_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=0 WHERE id=$1`, a)
		require.NoError(t, err)
		cache, err := repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(f.redis[0], 15, 30), west, nil)
		require.NoError(t, err)
		for _, lost := range []bool{true, false} {
			call, cancelCall := context.WithCancel(ctx)
			defer cancelCall()
			held := func() string {
				var request string
				require.NoError(t, eastDB.QueryRowContext(ctx, `SELECT COALESCE(max(request_id),'') FROM regional_unlimited_account_requests WHERE account_id=$1`, a).Scan(&request))
				return request
			}
			wrapped := &ordinaryReplyLost{ConcurrencyCache: cache, before: func(request string) {
				require.Equal(t, request, held())
				if !lost {
					cancelCall()
				}
			}}
			svc := service.NewConcurrencyService(wrapped)
			defer svc.StopAPIKeyQueue()
			result, err := svc.AcquireAccountSlot(call, a, 0)
			require.Nil(t, result)
			require.True(t, wrapped.acquired)
			if lost {
				require.ErrorIs(t, err, context.DeadlineExceeded)
			} else {
				require.ErrorIs(t, err, context.Canceled)
			}
			require.Empty(t, held())
		}
	})
	t.Run("ordinary unlimited requests survive a gateway restart without taking capacity", func(t *testing.T) {
		_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=0 WHERE id=$1`, a)
		require.NoError(t, err)
		cache, err := repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(f.redis[0], 15, 30), west, nil)
		require.NoError(t, err)
		svc := service.NewConcurrencyService(cache)
		defer svc.StopAPIKeyQueue()
		first, err := svc.AcquireAccountSlot(ctx, a, 0)
		require.NoError(t, err)
		require.True(t, first.Acquired)
		second, err := svc.AcquireAccountSlot(ctx, a, -1)
		require.NoError(t, err)
		require.True(t, second.Acquired)
		used, err := cache.GetAccountConcurrency(ctx, a)
		require.NoError(t, err)
		require.Zero(t, used)
		svc.StopAPIKeyQueue()
		bind(t, a)
		tryPool(t, a, false)
		require.NotEmpty(t, first.RequestID)
		require.NotEqual(t, first.RequestID, second.RequestID)
		first.ReleaseFunc()
		first.ReleaseFunc()
		tryPool(t, a, false)
		restarted, err := repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(f.redis[1], 15, 30), east, nil)
		require.NoError(t, err)
		require.NoError(t, restarted.ReleaseAccountSlot(ctx, a, second.RequestID))
		tryPool(t, a, true)
		second.ReleaseFunc()
		_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{}' WHERE id=$1`, a)
		require.NoError(t, err)
	})
	t.Run("unmetered Live owns only the current attached account", func(t *testing.T) {
		_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=0 WHERE id IN ($1,$2)`, a, b)
		require.NoError(t, err)
		cache, err := repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(f.redis[0], 15, 30), west, nil)
		require.NoError(t, err)
		transfer := cache.(service.LiveLeaseTransferCache)
		live := cache.(service.LiveConcurrencyCache)
		svc := service.NewConcurrencyService(cache)
		defer svc.StopAPIKeyQueue()
		ordinary := func(id int64) string {
			source, err := svc.AcquireAccountSlot(ctx, id, 0)
			require.NoError(t, err)
			require.True(t, source.Acquired)
			require.NotEmpty(t, source.RequestID)
			t.Cleanup(source.ReleaseFunc)
			return source.RequestID
		}
		r := service.LiveLeaseTransferRequest{AccountID: a, AccountRequestID: ordinary(a), UserID: a, APIKeyID: a, LeaseID: "pool-live-drain"}
		ok, err := transfer.AcquireLiveLeaseTransferring(ctx, r, nil)
		require.NoError(t, err)
		require.True(t, ok)
		_, err = f.db.ExecContext(ctx, `UPDATE regional_live_handoffs SET identity=jsonb_set(identity,'{_user_stats_expires_at}','0') WHERE lease_id=$1`, r.LeaseID)
		require.NoError(t, err)
		bind(t, a)
		// A Live writer may already hold this row while waiting for the budget.
		// Reading ownership must not take the locks in the opposite order.
		tx, err := f.db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		_, err = tx.ExecContext(ctx, `SELECT lease_id FROM regional_live_handoffs WHERE lease_id=$1 FOR UPDATE`, r.LeaseID)
		require.NoError(t, err)
		tryPool(t, a, false)
		require.NoError(t, tx.Rollback())
		next := r
		next.AccountID, next.AccountRequestID = b, ordinary(b)
		ok, err = transfer.MigrateLiveLeaseAccount(ctx, next)
		require.ErrorIs(t, err, service.ErrLiveLeaseSourceLost, "migration must identify the previous account")
		require.False(t, ok)
		for range 2 {
			require.NoError(t, transfer.ReleaseLiveLeaseAccount(ctx, a, r.LeaseID))
		}
		ok, err = live.RefreshLiveLease(ctx, a, a, a, r.LeaseID)
		require.NoError(t, err)
		require.False(t, ok)
		ok, err = transfer.AcquireLiveLeaseTransferring(ctx, r, nil)
		require.ErrorIs(t, err, service.ErrLiveLeaseTransferFenced)
		require.False(t, ok)
		tryPool(t, a, true)
		next.ReplacedAccountID = a
		ok, err = transfer.MigrateLiveLeaseAccount(ctx, next)
		require.NoError(t, err)
		require.True(t, ok)
		require.ErrorIs(t, transfer.ReleaseLiveLeaseAccount(ctx, a, r.LeaseID), slots.ErrConflict)
		require.ErrorIs(t, transfer.AbortLiveLeaseTransfer(ctx, r), slots.ErrConflict, "stale abort must not close B")
		bind(t, b)
		tryPool(t, b, false)
		ok, err = live.RefreshLiveLease(ctx, b, a, a, r.LeaseID)
		require.NoError(t, err)
		require.True(t, ok)
		media := cache.(service.LiveMediaFinalizer)
		call := &service.LiveCallRecord{MediaAuthority: media.LiveMediaAuthority(), AccountID: b, UserID: a, APIKeyID: a, LeaseID: r.LeaseID}
		// Fail the first SQL release on a real handoff lock. No ownership
		// may disappear on timeout, including after the statistics expired.
		lock, err := eastDB.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = lock.Rollback() }()
		_, err = lock.ExecContext(ctx, `SELECT 1 FROM regional_live_handoffs WHERE lease_id=$1 FOR UPDATE`, r.LeaseID)
		require.NoError(t, err)
		short, stop := context.WithTimeout(ctx, 150*time.Millisecond)
		defer stop()
		require.Error(t, media.FinishLiveMedia(short, call, false))
		require.ErrorIs(t, short.Err(), context.DeadlineExceeded)
		require.NoError(t, lock.Rollback())
		tryPool(t, b, false)
		require.NoError(t, media.FinishLiveMedia(ctx, call, false))
		ok, err = live.RefreshLiveLease(ctx, b, a, a, r.LeaseID)
		require.NoError(t, err)
		require.False(t, ok, "local lease must close even when remote media is unknown")
		require.NoError(t, live.ReleaseLiveLease(ctx, b, a, a, r.LeaseID))
		tryPool(t, b, false)
		require.NoError(t, media.FinishLiveMedia(ctx, call, true))
		require.NoError(t, media.FinishLiveMedia(ctx, call, false))
		tryPool(t, b, true)
	})
	t.Run("region must return the whole grant at the exact revision", func(t *testing.T) {
		_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=3 WHERE id=$1`, c)
		require.NoError(t, err)
		var now time.Time
		require.NoError(t, f.db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now))
		g := slots.Grant{Resource: slots.Resource{Kind: "account", ID: c}, LeaseID: "pool-grant-drain", Region: "east", Revision: 1, Slots: 2, IssuedAt: now, ExpiresAt: now.Add(time.Second)}
		local := &slots.Local{DB: eastDB, Region: g.Region}
		require.NoError(t, west.Issue(ctx, g))
		require.NoError(t, local.Install(ctx, g))
		for _, request := range []string{"one", "two"} {
			ok, err := local.Acquire(ctx, g.LeaseID, request)
			require.NoError(t, err)
			require.True(t, ok)
		}
		bind(t, c)
		require.NoError(t, local.Release(ctx, g.LeaseID, "one"))
		tryPool(t, c, false)
		require.NoError(t, west.BeginDrain(ctx, g.Region, g.LeaseID))
		require.NoError(t, local.Drain(ctx, g.LeaseID))
		require.Eventually(t, func() bool {
			var expired bool
			return f.db.QueryRowContext(ctx, `SELECT clock_timestamp()>=expires_at FROM regional_slot_grants WHERE lease_id=$1`, g.LeaseID).Scan(&expired) == nil && expired
		}, 3*time.Second, 20*time.Millisecond)
		_, err = local.Close(ctx, g.LeaseID)
		require.ErrorIs(t, err, slots.ErrUnavailable)
		tryPool(t, c, false)
		require.NoError(t, local.Release(ctx, g.LeaseID, "two"))
		receipt, err := local.Close(ctx, g.LeaseID)
		require.NoError(t, err)
		wrong := receipt
		wrong.Revision++
		require.ErrorIs(t, west.Close(ctx, g.Region, wrong), slots.ErrConflict)
		tryPool(t, c, false)
		require.NoError(t, west.Close(ctx, g.Region, receipt))
		tryPool(t, c, true)
	})
	const (
		codexCatalog = "/v1/models"
		geminiList   = "/v1beta/models"
		geminiCache  = "/v1beta/cachedContents/drain"
	)
	remote := func(t *testing.T, path, body string) {
		platform := service.PlatformOpenAI
		if path == geminiList || path == geminiCache {
			platform = service.PlatformGemini
		}
		var sends atomic.Int32
		started, finish := make(chan struct{}), make(chan struct{})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, path, r.URL.Path)
			if platform == service.PlatformGemini {
				if path == geminiCache {
					assert.Equal(t, http.MethodPatch, r.Method)
					assert.Equal(t, "ttl", r.URL.Query().Get("updateMask"))
				} else {
					assert.Equal(t, http.MethodGet, r.Method)
				}
				assert.Equal(t, "supplier-fixture", r.Header.Get("X-Goog-Api-Key"))
			}
			w.Header().Set("Content-Type", "application/json")
			w.(http.Flusher).Flush()
			if sends.Add(1) == 1 {
				close(started)
			}
			select {
			case <-finish:
				_, _ = w.Write([]byte(body))
			case <-r.Context().Done():
			}
		}))
		defer upstream.Close()
		_, err := f.db.ExecContext(ctx, `UPDATE accounts SET platform=$3,type='apikey',concurrency=1,extra='{}',
 credentials=jsonb_build_object('api_key','supplier-fixture','base_url',$2::text,'explicit_cache_upstream',$4::boolean) WHERE id=$1`, a, upstream.URL, platform, path == geminiCache)
		require.NoError(t, err)
		selected, err := f.repo[0].GetByID(ctx, a)
		require.NoError(t, err)
		cache, err := repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(f.redis[0], 15, 30), west, nil)
		require.NoError(t, err)
		svc := service.NewConcurrencyService(cache)
		defer svc.StopAPIKeyQueue()
		cfg := &config.Config{}
		cfg.Security.URLAllowlist.AllowPrivateHosts = true
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.UpstreamKeyConcurrency = config.UpstreamKeyConcurrencyConfig{Revision: 1, Limits: map[string]int{config.UpstreamKeyFingerprint("supplier-fixture"): 1}}
		require.NoError(t, west.PublishUpstreamPolicy(ctx, cfg.Gateway.UpstreamKeyConcurrency))
		transport := repository.ProvideHTTPUpstream(cfg, nil, f.redis[0], cache)
		gemini := service.NewGeminiMessagesCompatService(f.repo[0], nil, nil, nil, nil, nil, transport, nil, svc, cfg)
		gw := service.NewOpenAIGatewayService(f.repo[0], nil, nil, nil, nil, nil, nil, repository.NewGatewayCache(f.redis[0]), cfg,
			nil, svc, nil, nil, nil, transport, nil, nil, nil, nil, nil, nil, nil, nil)
		defer gw.CloseOpenAIWSPool()
		defer gw.StopOpenAICodexTicketHarvester()
		count := func(rec *httptest.ResponseRecorder) error {
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages/count_tokens", nil)
			return gw.ForwardCountTokensAsAnthropic(ctx, c, selected, []byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`), "gpt-5.4")
		}
		check := func(active, seats int) {
			t.Helper()
			var aux, generation, keys, bills int
			require.NoError(t, eastDB.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM regional_unlimited_account_requests WHERE account_id=$1 AND request_id LIKE 'aux:%'),
 (SELECT primary_used FROM regional_slot_budgets WHERE kind='account' AND resource_id=$1),
 (SELECT count(*) FROM regional_primary_slots WHERE kind='upstream_key' AND NOT released),
 (SELECT count(*) FROM usage_logs WHERE account_id=$1)+(SELECT count(*) FROM usage_billing_dedup)`, a).Scan(&aux, &generation, &keys, &bills))
			require.Equal(t, active, aux, "auxiliary ownership")
			require.Equal(t, seats, generation)
			require.Equal(t, active, keys, "shared supplier key")
			require.Zero(t, bills)
		}
		seat, err := svc.AcquireAccountSlot(ctx, a, 1)
		require.NoError(t, err)
		require.True(t, seat.Acquired)
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		var result error
		var list *service.UpstreamHTTPResult
		var cached *service.GeminiCachedContentService
		var record *service.GeminiCachedContent
		if path == geminiCache {
			cached = service.NewGeminiCachedContentService(nil, gemini, cfg)
			record = &service.GeminiCachedContent{AccountID: a, RouteFingerprint: service.GeminiCachedContentRouteFingerprint(selected), UpstreamName: "cachedContents/drain"}
		}
		call, disconnect := context.WithCancel(ctx)
		defer disconnect()
		go func() {
			defer close(done)
			switch path {
			case geminiCache:
				_, result = cached.PatchUpstream(call, selected, record, time.Hour)
			case geminiList:
				list, result = gemini.ForwardListModels(call, selected)
			case codexCatalog:
				_, result = gw.FetchCodexModelsManifest(call, selected, "0.137.0", "")
			default:
				result = count(rec)
			}
		}()
		respond := sync.OnceFunc(func() {
			close(finish)
			<-done
			if path == codexCatalog {
				// Even on a failed assertion, wait for the detached owner before
				// the fixture or its database is torn down. The waiter left early.
				assert.Eventually(t, func() bool {
					var drained bool
					err := eastDB.QueryRowContext(ctx, `SELECT
 NOT EXISTS (SELECT 1 FROM regional_unlimited_account_requests WHERE account_id=$1 AND request_id LIKE 'aux:%')
 AND NOT EXISTS (SELECT 1 FROM regional_primary_slots WHERE kind='upstream_key' AND NOT released)`, a).Scan(&drained)
					return err == nil && drained
				}, 5*time.Second, 10*time.Millisecond)
			}
		})
		defer respond()
		select {
		case <-started:
		case <-done:
			t.Fatalf("expected outbound request, got %d: %v", rec.Code, result)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if path == geminiCache || path == codexCatalog {
			disconnect()
		}
		if path == codexCatalog {
			select {
			case <-done:
				require.ErrorIs(t, result, context.Canceled)
			case <-ctx.Done():
				t.Fatal("cancelled waiter did not detach")
			}
		}
		check(1, 1)
		seat.ReleaseFunc()
		bind(t, a)
		check(1, 0)
		tryPool(t, a, false)
		respond()
		switch path {
		case geminiCache:
			require.NoError(t, result)
		case geminiList:
			require.NoError(t, result)
			require.Equal(t, http.StatusOK, list.StatusCode)
			require.JSONEq(t, body, string(list.Body))
		case codexCatalog:
			// The disconnected caller did not cancel or duplicate this refresh.
			manifest, err := gw.FetchCodexModelsManifest(ctx, selected, "0.137.0", "")
			require.NoError(t, err)
			require.Contains(t, string(manifest.Body), "test-catalog")
		default:
			require.NoError(t, result)
			require.JSONEq(t, body, rec.Body.String())
		}
		check(0, 0)
		tryPool(t, a, true)
		// The same stale account must not open another connection after binding.
		switch path {
		case geminiCache:
			err = cached.DeleteUpstream(ctx, selected, record)
			require.ErrorIs(t, err, service.ErrGeminiCachedContentRequestNotSent)
			require.ErrorIs(t, err, service.ErrGeminiAuxiliaryUnavailable)
		case geminiList:
			_, err = gemini.ForwardGetModel(ctx, selected, "gemini-2.5-flash")
			require.ErrorIs(t, err, service.ErrGeminiAuxiliaryUnavailable)
		case codexCatalog:
			_, err = gw.FetchCodexModelsManifest(ctx, selected, "0.138.0", "")
			require.Error(t, err)
			require.True(t, service.IsRetryableCodexModelsManifestError(err))
		default:
			rec = httptest.NewRecorder()
			require.Error(t, count(rec))
			require.Equal(t, http.StatusServiceUnavailable, rec.Code)
			rec = httptest.NewRecorder()
			local, _ := gin.CreateTestContext(rec)
			local.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses/input_tokens", nil)
			require.NoError(t, gw.ForwardResponsesInputTokens(ctx, local, selected, []byte(`{"model":"gpt-5.4","input":"hi"}`)))
			require.Equal(t, http.StatusOK, rec.Code)
		}
		require.Equal(t, int32(1), sends.Load())
		check(0, 0)
	}
	t.Run("remote token count drains without a generation seat or bill", func(t *testing.T) {
		remote(t, "/v1/responses/input_tokens", `{"input_tokens":42}`)
	})
	t.Run("gemini model query drains before pool admission", func(t *testing.T) {
		remote(t, geminiList, `{"models":[{"name":"models/gemini-2.5-flash"}]}`)
	})
	t.Run("gemini cache mutation drains after the client disconnects", func(t *testing.T) {
		remote(t, geminiCache, `{}`)
	})
	t.Run("catalog refresh drains after the client disconnects", func(t *testing.T) {
		remote(t, codexCatalog, `{"models":[{"slug":"test-catalog"}]}`)
	})
	t.Run("client disconnect cannot open a new pool before HTTP forwarding returns", func(t *testing.T) {
		_, err := f.db.ExecContext(ctx, `UPDATE accounts SET schedulable=(id=$1)`, a)
		require.NoError(t, err)
		_, err = f.db.ExecContext(ctx, `UPDATE accounts SET platform='openai', concurrency=0, type='apikey', credentials='{"api_key":"fixture"}', extra='{}' WHERE id=$1`, a)
		require.NoError(t, err)
		cache, err := repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(f.redis[0], 15, 30), west, nil)
		require.NoError(t, err)
		svc := service.NewConcurrencyService(cache)
		defer svc.StopAPIKeyQueue()
		call, disconnect := context.WithCancel(ctx)
		defer disconnect()
		var sends int
		upstream := &drainingTransport{onSend: func(id int64) {
			sends++
			require.Equal(t, a, id)
			disconnect()
			bind(t, id)
			tryPool(t, id, false)
			var count int
			require.NoError(t, eastDB.QueryRowContext(ctx, `SELECT count(*) FROM regional_unlimited_account_requests WHERE account_id=$1`, id).Scan(&count))
			require.Equal(t, 1, count)
		}}
		cfg := &config.Config{RunMode: config.RunModeSimple}
		gw := service.NewOpenAIGatewayService(f.repo[0], nil, nil, nil, nil, nil, nil, repository.NewGatewayCache(f.redis[0]), cfg,
			nil, svc, nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil)
		defer gw.CloseOpenAIWSPool()
		defer gw.StopOpenAICodexTicketHarvester()
		billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
		defer billing.Stop()
		h := handler.NewOpenAIGatewayHandler(gw, svc, billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
		rec := httptest.NewRecorder()
		request, _ := gin.CreateTestContext(rec)
		request.Request = httptest.NewRequestWithContext(call, http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5.1","input":"hello","stream":false}`))
		request.Request.Header.Set("Content-Type", "application/json")
		request.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 99, UserID: 100, User: &service.User{ID: 100}, AllowLongContext: true})
		request.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 100})
		h.Responses(request)
		require.Equal(t, 1, sends, "HTTP %d: %s", rec.Code, rec.Body.String())
		tryPool(t, a, true)
	})
}

func TestIssue711RegionalSharedPoolCapacity(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	west := repository.NewRegionalSlotAuthority(f.db)
	f.db.SetMaxOpenConns(1)
	// Do not reuse the accounts whose retired grant history is retained by
	// other tests after their fixture resets the accounts table.
	var a, b int64
	for _, account := range []*int64{&a, &b} {
		require.NoError(t, f.db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status,schedulable,credentials,extra,concurrency) VALUES('s32-pool-member','openai','oauth','active',true,'{}','{}',2) RETURNING id`).Scan(account))
	}
	var pool, nextPool int64
	for _, spec := range []struct {
		name  string
		limit int
		id    *int64
	}{{"s32-shared", 1, &pool}, {"s32-next", 2, &nextPool}} {
		require.NoError(t, f.db.QueryRowContext(ctx, `INSERT INTO upstream_pools(name,config) VALUES($1,
 jsonb_build_object('concurrency',$2::integer,'lines',jsonb_build_array(jsonb_build_object('account_id',$3::bigint),jsonb_build_object('account_id',$4::bigint)))) RETURNING id`, spec.name, spec.limit, a, b).Scan(spec.id))
	}
	setLines := func(poolID int64, lines string) {
		t.Helper()
		_, err := f.db.ExecContext(ctx, `UPDATE upstream_pools SET config=jsonb_set(config,'{lines}',$2::jsonb), revision=revision+1 WHERE id=$1`, poolID, lines)
		require.NoError(t, err)
	}
	bothLines := fmt.Sprintf(`[{"account_id":%d},{"account_id":%d}]`, a, b)
	t.Cleanup(func() {
		_, err := f.db.Exec(`DELETE FROM regional_live_handoffs WHERE region_id='' AND lease_id='s32-pool-live'`)
		require.NoError(t, err)
		_, err = f.db.Exec(`DELETE FROM regional_primary_slots WHERE kind='account' AND resource_id IN ($1,$2)`, a, b)
		require.NoError(t, err)
		_, err = f.db.Exec(`DELETE FROM regional_slot_budgets WHERE (kind='account' AND resource_id IN ($1,$2)) OR (kind='upstream_pool' AND resource_id IN ($3,$4))`, a, b, pool, nextPool)
		require.NoError(t, err)
		_, err = f.db.Exec(`DELETE FROM accounts WHERE id IN ($1,$2)`, a, b)
		require.NoError(t, err)
		_, err = f.db.Exec(`DELETE FROM upstream_pools WHERE id IN ($1,$2)`, pool, nextPool)
		require.NoError(t, err)
	})
	// The second client uses a separate connection pool and Redis server.
	eastDB := f.driver[1].DB()
	var err error
	eastDB.SetMaxOpenConns(1)
	east := repository.NewRegionalSlotAuthority(eastDB)
	var gateways [2]*service.ConcurrencyService
	var caches [2]service.ConcurrencyCache
	authorities := []*slots.Primary{west, east}
	for i, primary := range authorities {
		caches[i], err = repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(f.redis[i], 15, 30), primary, nil)
		require.NoError(t, err)
		gateways[i] = service.NewConcurrencyService(caches[i])
		t.Cleanup(gateways[i].StopAPIKeyQueue)
	}
	bind := func(account, poolID int64, mirroredLimit int) {
		t.Helper()
		_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=2, extra=jsonb_build_object('upstream_pool_id',$2::bigint,'upstream_pool_concurrency',$3::integer) WHERE id=$1`, account, poolID, mirroredLimit)
		require.NoError(t, err)
	}
	// An independently admitted member must finish before the first pooled
	// request. Changing the binding must not reclassify that old member.
	old, err := gateways[0].AcquireAccountSlot(ctx, a, 2)
	require.NoError(t, err)
	require.True(t, old.Acquired)
	defer old.ReleaseFunc()
	bind(a, pool, 1)
	bind(b, pool, 1)
	blocked, err := gateways[1].AcquireAccountSlot(ctx, a, 2)
	require.NoError(t, err)
	require.False(t, blocked.Acquired, "ordinary admission must never opt into a pool")
	ok, err := east.AcquirePooledAccount(ctx, a, pool, "s32-drain", 2)
	require.NoError(t, err)
	require.False(t, ok, "old independent request must drain before pooling")
	old.ReleaseFunc()
	blocked, err = gateways[1].AcquireAccountSlot(ctx, a, 2)
	require.NoError(t, err)
	require.False(t, blocked.Acquired, "ordinary admission must reject an empty, valid pool after the independent member drains")
	ok, err = east.AcquirePooledAccount(ctx, a, nextPool, "s32-wrong-route", 2)
	require.NoError(t, err)
	require.False(t, ok, "an explicit route must match the committed account binding")
	for i, lines := range []string{fmt.Sprintf(`[{"account_id":%d}]`, b), fmt.Sprintf(`[{"account_id":"%d"}]`, a), `null`, `[]`} {
		setLines(pool, lines)
		const request = "s32-not-in-current-pool"
		held, err := authorities[i%len(authorities)].AcquirePooledAccount(ctx, a, pool, request, 2)
		require.NoError(t, err)
		require.False(t, held, "an account mirror cannot replace current numeric pool membership: %s", lines)
		var records int
		require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM regional_primary_slots WHERE kind='account' AND resource_id=$1 AND request_id=$2`, a, request).Scan(&records))
		require.Zero(t, records)
	}
	setLines(pool, bothLines)
	t.Run("ambiguous pool membership", func(t *testing.T) {
		const request = "s32-ambiguous-member"
		lines := make([]map[string]int64, 101)
		for i := range lines {
			lines[i] = map[string]int64{"account_id": a + int64(i)}
		}
		encode := func(n int) string {
			t.Helper()
			data, err := json.Marshal(lines[:n])
			require.NoError(t, err)
			return string(data)
		}
		setLimit := func(value string) {
			t.Helper()
			_, err := f.db.ExecContext(ctx, `UPDATE upstream_pools SET config=jsonb_set(config,'{concurrency}',$2::jsonb) WHERE id=$1`, pool, value)
			require.NoError(t, err)
		}
		t.Cleanup(func() {
			require.NoError(t, east.Release(ctx, slots.Resource{Kind: "account", ID: a}, request))
			setLimit("1")
			setLines(pool, bothLines)
		})
		for _, limit := range []string{`1.0`, `"1"`, `null`} {
			setLimit(limit)
			held, err := west.AcquirePooledAccount(ctx, a, pool, request, 2)
			require.NoError(t, err)
			require.False(t, held, "invalid persisted limit: %s", limit)
		}
		setLimit("1")
		for _, invalid := range []string{
			fmt.Sprintf(`[{"account_id":%d},{"account_id":%d}]`, a, a),
			fmt.Sprintf(`[{"account_id":%d},{"account_id":%d},{"account_id":%d}]`, a, b, b),
			fmt.Sprintf(`[{"account_id":%d.0}]`, a), encode(101),
			fmt.Sprintf(`[{"account_id":%d},{}]`, a),
			fmt.Sprintf(`[{"account_id":%d},{"account_id":"%d"}]`, a, b),
			fmt.Sprintf(`[{"account_id":%d},{"account_id":0}]`, a),
			fmt.Sprintf(`[{"account_id":%d},{"account_id":9223372036854775808}]`, a),
		} {
			setLines(pool, invalid)
			held, err := west.AcquirePooledAccount(ctx, a, pool, request, 2)
			require.NoError(t, err)
			require.False(t, held, "invalid persisted lines authorized a seat: %s", invalid)
		}
		load, err := east.Count(ctx, slots.Resource{Kind: "account", ID: a})
		require.NoError(t, err)
		require.Zero(t, load)
		loads, err := east.CountUpstreamPools(ctx, []int64{pool})
		require.NoError(t, err)
		require.Zero(t, loads[pool])
		setLines(pool, encode(100))
		held, err := east.AcquirePooledAccount(ctx, a, pool, request, 2)
		require.NoError(t, err)
		require.True(t, held, "a repaired pool must accept the same request at the official limit")
	})
	t.Run("ordinary cleanup preserves pooled owner", func(t *testing.T) {
		var request string
		resource := slots.Resource{Kind: "account", ID: a}
		cache := &ordinaryReplyLost{ConcurrencyCache: caches[0]}
		cache.before = func(id string) {
			request = id
			held, err := east.AcquirePooledAccount(ctx, a, pool, id, 2)
			require.NoError(t, err)
			require.True(t, held)
			t.Cleanup(func() { assert.NoError(t, east.Release(ctx, resource, id)) })
		}
		svc := service.NewConcurrencyService(cache)
		t.Cleanup(svc.StopAPIKeyQueue)
		result, err := svc.AcquireAccountSlot(ctx, a, 2)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Nil(t, result)
		assertUsage := func(want int) {
			t.Helper()
			count, err := east.Count(ctx, resource)
			require.NoError(t, err)
			require.Equal(t, want, count)
			loads, err := east.CountUpstreamPools(ctx, []int64{pool})
			require.NoError(t, err)
			require.Equal(t, want, loads[pool])
		}
		require.False(t, cache.acquired)
		assertUsage(1)
		// The ordinary cache entry point must preserve the same owner even
		// when its caller does not go through the concurrency service.
		require.NoError(t, caches[1].ReleaseAccountSlot(ctx, a, request))
		assertUsage(1)
		held, err := west.AcquirePooledAccount(ctx, b, pool, "s32-competing", 2)
		require.NoError(t, err)
		require.False(t, held, "a lost ordinary reply must not free a pooled seat")
		for range 2 {
			require.NoError(t, west.Release(ctx, resource, request))
		}
		assertUsage(0)

		// A real ordinary reservation whose reply is lost must still drain,
		// and its late retry must remain fenced after the cleanup.
		_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{}' WHERE id=$1`, a)
		require.NoError(t, err)
		t.Cleanup(func() { bind(a, pool, 1) })
		cache.before = func(id string) { request = id }
		result, err = svc.AcquireAccountSlot(ctx, a, 2)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Nil(t, result)
		require.True(t, cache.acquired, "the ordinary seat was committed before the reply was lost")
		assertUsage(0)
		held, err = caches[1].AcquireAccountSlot(ctx, a, 2, request)
		require.NoError(t, err)
		require.False(t, held)
	})
	t.Run("pause while waiting for pool budget", func(t *testing.T) {
		const request = "s32-pause-at-pool"
		// Both clients have one connection. Observe the actual pool lock wait,
		// not a sleep or a pause that could precede account admission.
		_, err := eastDB.ExecContext(ctx, `SET default_transaction_isolation='repeatable read'`)
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := eastDB.ExecContext(ctx, `RESET default_transaction_isolation`)
			assert.NoError(t, err)
		})
		var waiter int
		require.NoError(t, eastDB.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&waiter))
		_, err = f.db.ExecContext(ctx, `INSERT INTO regional_slot_budgets(kind,resource_id) VALUES('upstream_pool',$1) ON CONFLICT DO NOTHING`, pool)
		require.NoError(t, err)
		tx, err := f.db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		_, err = tx.ExecContext(ctx, `SELECT 1 FROM regional_slot_budgets WHERE kind='upstream_pool' AND resource_id=$1 FOR UPDATE`, pool)
		require.NoError(t, err)
		var held bool
		done := make(chan error, 1)
		go func() {
			var err error
			held, err = east.AcquirePooledAccount(ctx, a, pool, request, 2)
			done <- err
		}()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			var waiting bool
			if assert.NoError(c, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()=ANY(pg_blocking_pids($1))`, waiter).Scan(&waiting)) {
				assert.True(c, waiting)
			}
		}, 2*time.Second, 10*time.Millisecond)
		// Performance monitoring takes a compatible account SHARE lock.
		_, err = tx.ExecContext(ctx, `SELECT id FROM accounts WHERE id=$1 FOR SHARE`, a)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `INSERT INTO account_performance_monitors(account_id,paused) VALUES($1,true)`, a)
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
		err = <-done
		t.Cleanup(func() {
			_, err := f.db.Exec(`DELETE FROM account_performance_monitors WHERE account_id=$1`, a)
			assert.NoError(t, err)
			if held {
				assert.NoError(t, west.Release(ctx, slots.Resource{Kind: "account", ID: a}, request))
			}
		})
		require.False(t, held, "committed pause during pool wait must block admission")
		require.ErrorIs(t, err, slots.ErrUnavailable)
		count, err := caches[0].GetAccountConcurrency(ctx, a)
		require.NoError(t, err)
		require.Zero(t, count)
		loads, err := west.CountUpstreamPools(ctx, []int64{pool})
		require.NoError(t, err)
		require.Zero(t, loads[pool])
		_, err = f.db.ExecContext(ctx, `UPDATE account_performance_monitors SET paused=false WHERE account_id=$1`, a)
		require.NoError(t, err)
		held, err = west.AcquirePooledAccount(ctx, a, pool, request, 2)
		require.NoError(t, err)
		require.True(t, held, "the denied attempt must leave no tombstone")
	})
	t.Run("Live abort preserves pooled reservations", func(t *testing.T) {
		live := caches[1].(service.LiveLeaseTransferCache)
		resource := slots.Resource{Kind: "account", ID: a}
		for _, tc := range []struct {
			name, lease, request, source string
		}{
			{"ordinary source", "s32-abort-source", "s32-pooled-source", "s32-pooled-source"},
			{"Live identity", "s32-abort-live-id", "live:s32-abort-live-id", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				held, err := west.AcquirePooledAccount(ctx, a, pool, tc.request, 2)
				require.NoError(t, err)
				require.True(t, held)
				t.Cleanup(func() {
					require.NoError(t, west.Release(ctx, resource, tc.request))
					_, err := f.db.Exec(`DELETE FROM regional_live_handoffs WHERE region_id='' AND lease_id=$1`, tc.lease)
					require.NoError(t, err)
				})
				r := service.LiveLeaseTransferRequest{AccountID: a, AccountMax: 2, AccountRequestID: tc.source, UserID: a, APIKeyID: a, LeaseID: tc.lease}
				require.NoError(t, live.AbortLiveLeaseTransfer(ctx, r))
				held, err = live.AcquireLiveLeaseTransferring(ctx, r, nil)
				require.ErrorIs(t, err, service.ErrLiveLeaseTransferFenced)
				require.False(t, held, "abort still fences late Live handoff")

				var storedPool int64
				var released bool
				require.NoError(t, f.db.QueryRowContext(ctx, `SELECT upstream_pool_id,released FROM regional_primary_slots
 WHERE kind='account' AND resource_id=$1 AND request_id=$2`, a, tc.request).Scan(&storedPool, &released))
				require.Equal(t, pool, storedPool)
				require.False(t, released, "Live abort must not release the pooled request")
				for kind, id := range map[string]int64{"account": a, "upstream_pool": pool} {
					var used int
					require.NoError(t, f.db.QueryRowContext(ctx, `SELECT primary_used FROM regional_slot_budgets WHERE kind=$1 AND resource_id=$2`, kind, id).Scan(&used))
					require.Equal(t, 1, used, "%s budget stays held by the pooled request", kind)
				}
				held, err = east.AcquirePooledAccount(ctx, b, pool, tc.request+"-other", 2)
				require.NoError(t, err)
				require.False(t, held, "the other account cannot consume still-held capacity")
				require.NoError(t, west.Release(ctx, resource, tc.request))
				held, err = east.AcquirePooledAccount(ctx, a, pool, tc.request, 2)
				require.NoError(t, err)
				require.False(t, held, "release by the actual owner retires the identity")
			})
		}
	})
	// Force the last write in the account+pool transaction to fail: a
	// statement error after both counter updates must leave no held slot.
	_, err = f.db.ExecContext(ctx, `ALTER TABLE regional_primary_slots ADD CONSTRAINT s32_rollback_test CHECK (request_id <> 's32-rejected')`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := f.db.Exec(`ALTER TABLE regional_primary_slots DROP CONSTRAINT s32_rollback_test`)
		require.NoError(t, err)
	})
	ok, err = west.AcquirePooledAccount(ctx, a, pool, "s32-rejected", 2)
	var failure *pq.Error
	require.ErrorAs(t, err, &failure)
	require.Equal(t, "23514", string(failure.Code))
	require.False(t, ok)
	count, err := caches[1].GetAccountConcurrency(ctx, a)
	require.NoError(t, err)
	require.Zero(t, count)

	t.Run("commit rejected after both reservations", func(t *testing.T) {
		const request = "s32-commit-rejected"
		_, err := f.db.ExecContext(ctx, `CREATE FUNCTION s32_reject_commit_test() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'synthetic commit rejected' USING ERRCODE='23514'; END; $$`)
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := f.db.Exec(`DROP FUNCTION s32_reject_commit_test() CASCADE`)
			require.NoError(t, err)
		})
		_, err = f.db.ExecContext(ctx, `CREATE CONSTRAINT TRIGGER s32_reject_commit_test
 AFTER INSERT ON regional_primary_slots DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
 WHEN (NEW.request_id = 's32-commit-rejected') EXECUTE FUNCTION s32_reject_commit_test()`)
		require.NoError(t, err)
		held, err := west.AcquirePooledAccount(ctx, a, pool, request, 2)
		var rejected *pq.Error
		require.ErrorAs(t, err, &rejected)
		require.Equal(t, "23514", string(rejected.Code))
		require.Equal(t, "synthetic commit rejected", rejected.Message)
		load, err := east.Count(ctx, slots.Resource{Kind: "account", ID: a})
		require.NoError(t, err)
		require.Zero(t, load)
		poolLoads, err := east.CountUpstreamPools(ctx, []int64{pool})
		require.NoError(t, err)
		require.Equal(t, map[int64]int{pool: 0}, poolLoads)
		var records int
		require.NoError(t, f.db.QueryRowContext(ctx, `SELECT count(*) FROM regional_primary_slots WHERE kind='account' AND resource_id=$1 AND request_id=$2`, a, request).Scan(&records))
		require.Zero(t, records)
		require.False(t, held, "a rejected commit must not report a held seat")

		// This injected constraint error is a known rollback, unlike a lost commit reply.
		_, err = f.db.ExecContext(ctx, `DROP TRIGGER s32_reject_commit_test ON regional_primary_slots`)
		require.NoError(t, err)
		held, err = east.AcquirePooledAccount(ctx, a, pool, request, 2)
		require.NoError(t, err)
		require.True(t, held)
		require.NoError(t, east.Release(ctx, slots.Resource{Kind: "account", ID: a}, request))
	})

	t.Run("commit acknowledgment lost after both reservations", func(t *testing.T) {
		const request = "s32-commit-ack-lost"
		const otherRequest = "s32-other-confirmed"
		resource := slots.Resource{Kind: "account", ID: a}
		other := slots.Resource{Kind: "account", ID: b}
		base, err := pq.NewConnector(os.Getenv("ISSUE711_POSTGRES_DSN"))
		require.NoError(t, err)
		lost := errors.New("synthetic PostgreSQL commit acknowledgment lost")
		faultDB := sql.OpenDB(lostCommitAckConnector{Connector: base, err: lost})
		t.Cleanup(func() { require.NoError(t, faultDB.Close()) })
		faultAuthority := repository.NewRegionalSlotAuthority(faultDB)

		assertLoads := func(aLoad, bLoad, poolLoad, nextLoad int) {
			t.Helper()
			for r, want := range map[slots.Resource]int{resource: aLoad, other: bLoad} {
				got, err := east.Count(ctx, r)
				require.NoError(t, err)
				require.Equal(t, want, got, "account %d", r.ID)
			}
			got, err := east.CountUpstreamPools(ctx, []int64{pool, nextPool})
			require.NoError(t, err)
			require.Equal(t, map[int64]int{pool: poolLoad, nextPool: nextLoad}, got)
		}
		assertOriginalRow := func(wantReleased bool) {
			t.Helper()
			var savedPool int64
			var released bool
			require.NoError(t, eastDB.QueryRowContext(ctx, `SELECT upstream_pool_id,released FROM regional_primary_slots
 WHERE kind='account' AND resource_id=$1 AND request_id=$2`, a, request).Scan(&savedPool, &released))
			require.Equal(t, pool, savedPool)
			require.Equal(t, wantReleased, released)
		}

		bind(b, nextPool, 2)
		held, err := east.AcquirePooledAccount(ctx, b, nextPool, otherRequest, 2)
		require.NoError(t, err)
		require.True(t, held)
		held, err = faultAuthority.AcquirePooledAccount(ctx, a, pool, request, 2)
		require.ErrorIs(t, err, lost)
		require.False(t, held, "a committed seat with no acknowledgment is not permission to send")
		assertOriginalRow(false)
		assertLoads(1, 1, 1, 1)

		// Do not turn a lost acknowledgment into another send attempt. The
		// original reservation exists, even if the account is now bound elsewhere.
		held, err = east.AcquirePooledAccount(ctx, b, nextPool, request, 2)
		require.ErrorIs(t, err, slots.ErrConflict, "an unknown commit must not authorize a different account or pool")
		require.False(t, held)
		bind(a, nextPool, 2)
		held, err = east.AcquirePooledAccount(ctx, a, nextPool, request, 2)
		require.NoError(t, err)
		require.False(t, held, "the same account and request cannot acquire in a different pool")
		require.NoError(t, east.Release(ctx, other, request))
		require.NoError(t, east.Release(ctx, resource, otherRequest))
		assertOriginalRow(false)
		assertLoads(1, 1, 1, 1)

		// This test never starts an upstream send; it can therefore release
		// the original account/request, not the account's current binding.
		require.NoError(t, east.Release(ctx, resource, request))
		require.NoError(t, east.Release(ctx, resource, request))
		assertOriginalRow(true)
		assertLoads(0, 1, 0, 1)
		bind(a, pool, 1)
		held, err = east.AcquirePooledAccount(ctx, a, pool, request, 2)
		require.NoError(t, err)
		require.False(t, held, "a late retry cannot reopen the released reservation")
		held, err = east.AcquirePooledAccount(ctx, b, nextPool, request, 2)
		require.ErrorIs(t, err, slots.ErrConflict)
		require.False(t, held)
		require.NoError(t, east.Release(ctx, other, otherRequest))
		bind(b, pool, 1)
		assertLoads(0, 0, 0, 0)
	})

	t.Run("one request cannot occupy two independent pools", func(t *testing.T) {
		bind(b, nextPool, 2)
		const request = "s32-cross-pool-request"
		accounts, pools := [2]int64{a, b}, [2]int64{pool, nextPool}
		type outcome struct {
			index int
			held  bool
			err   error
		}
		results := make(chan outcome, 2)
		start := make(chan struct{})
		for i, authority := range authorities {
			go func() {
				<-start
				held, err := authority.AcquirePooledAccount(ctx, accounts[i], pools[i], request, 2)
				results <- outcome{i, held, err}
			}()
		}
		close(start)
		first, second := <-results, <-results
		if !first.held {
			first, second = second, first
		}
		require.NoError(t, first.err)
		require.True(t, first.held)
		require.False(t, second.held, "one request must not hold a second seat even in another pool")
		require.ErrorIs(t, second.err, slots.ErrConflict)
		winner, loser := accounts[first.index], accounts[second.index]
		winnerPool, loserPool := pools[first.index], pools[second.index]
		winnerResource := slots.Resource{Kind: "account", ID: winner}
		loserResource := slots.Resource{Kind: "account", ID: loser}

		// Replaying the original reservation is idempotent; a cleanup for the
		// wrong account must not release it or allow another pool to take over.
		held, err := east.AcquirePooledAccount(ctx, winner, winnerPool, request, 2)
		require.NoError(t, err)
		require.True(t, held)
		require.NoError(t, east.Release(ctx, loserResource, request))
		load, err := east.Count(ctx, winnerResource)
		require.NoError(t, err)
		require.Equal(t, 1, load)
		load, err = east.Count(ctx, loserResource)
		require.NoError(t, err)
		require.Zero(t, load)
		loads, err := east.CountUpstreamPools(ctx, []int64{winnerPool, loserPool})
		require.NoError(t, err)
		require.Equal(t, map[int64]int{winnerPool: 1, loserPool: 0}, loads)
		require.NoError(t, east.Release(ctx, winnerResource, request))
		held, err = west.AcquirePooledAccount(ctx, loser, loserPool, request, 2)
		require.ErrorIs(t, err, slots.ErrConflict, "release must not erase the original request identity")
		require.False(t, held)
		held, err = west.AcquirePooledAccount(ctx, winner, winnerPool, request, 2)
		require.NoError(t, err)
		require.False(t, held, "late retries never reopen a released reservation")
		loads, err = east.CountUpstreamPools(ctx, []int64{winnerPool, loserPool})
		require.NoError(t, err)
		require.Equal(t, map[int64]int{winnerPool: 0, loserPool: 0}, loads)
		held, err = east.AcquirePooledAccount(ctx, loser, loserPool, request+"-new", 2)
		require.NoError(t, err)
		require.True(t, held, "a different request may use the previously losing route")
		require.NoError(t, east.Release(ctx, loserResource, request+"-new"))
		bind(b, pool, 1)
	})

	t.Run("identity index refuses duplicate historical rows", func(t *testing.T) {
		ddl, err := migrations.FS.ReadFile("446_regional_pooled_request_identity.sql")
		require.NoError(t, err)
		tx, err := f.db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		_, err = tx.ExecContext(ctx, `DROP INDEX regional_primary_slots_pooled_request_uidx`)
		require.NoError(t, err)
		const request = "s32-historical-released"
		_, err = tx.ExecContext(ctx, `INSERT INTO regional_primary_slots(kind,resource_id,request_id,released,upstream_pool_id)
 VALUES ('account',$1,$3,true,$4),('account',$2,$3,true,$5)`, a, b, request, pool, nextPool)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `SAVEPOINT before_pooled_index`)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, string(ddl))
		var duplicate *pq.Error
		require.ErrorAs(t, err, &duplicate)
		require.Equal(t, "23505", string(duplicate.Code))
		_, err = tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT before_pooled_index`)
		require.NoError(t, err)
		var rows int
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM regional_primary_slots WHERE request_id=$1 AND released`, request).Scan(&rows))
		require.Equal(t, 2, rows, "a failed index build must not erase history")
		_, err = tx.ExecContext(ctx, `DELETE FROM regional_primary_slots WHERE request_id=$1 AND resource_id=$2`, request, b)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, string(ddl))
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `INSERT INTO regional_primary_slots(kind,resource_id,request_id,released)
 VALUES ('account',$1,$2,true)`, b, request)
		require.NoError(t, err, "the index must not change the independent account ledger's key scope")
		var originalPool int64
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT upstream_pool_id FROM regional_primary_slots
 WHERE request_id=$1 AND resource_id=$2 AND released`, request, a).Scan(&originalPool))
		require.Equal(t, pool, originalPool)
	})

	type outcome struct {
		index int
		held  bool
		err   error
	}
	outcomes := make(chan outcome, 2)
	accounts := []int64{a, b}
	requests := []string{"s32-race-a", "s32-race-b"}
	for i := range authorities {
		go func() {
			held, err := authorities[i].AcquirePooledAccount(ctx, accounts[i], pool, requests[i], 2)
			outcomes <- outcome{i, held, err}
		}()
	}
	var winner, loser outcome
	winners := 0
	for range authorities {
		o := <-outcomes
		require.NoError(t, o.err)
		if o.held {
			defer func() {
				require.NoError(t, authorities[o.index].Release(ctx, slots.Resource{Kind: "account", ID: accounts[o.index]}, requests[o.index]))
			}()
			winner = o
			winners++
		} else {
			loser = o
		}
	}
	require.Equal(t, 1, winners, "two gateway clients must admit exactly one account into the same physical capacity")
	winningAccount, losingAccount := accounts[winner.index], accounts[loser.index]
	load, err := caches[loser.index].GetAccountConcurrency(ctx, losingAccount)
	require.NoError(t, err)
	require.Zero(t, load, "pool exhaustion must not commit an account reservation")
	setLines(pool, fmt.Sprintf(`[{"account_id":%d}]`, losingAccount))
	bind(winningAccount, nextPool, 2)
	ok, err = authorities[loser.index].AcquirePooledAccount(ctx, winningAccount, pool, requests[winner.index], 2)
	require.NoError(t, err)
	require.True(t, ok, "same identity retries the original reservation, not the new pool")
	ok, err = authorities[loser.index].AcquirePooledAccount(ctx, winningAccount, nextPool, requests[winner.index], 2)
	require.NoError(t, err)
	require.False(t, ok, "the original request identity cannot be replayed into a new pool")
	for _, candidate := range [][2]int64{{winningAccount, nextPool}, {losingAccount, pool}} {
		ok, err := authorities[loser.index].AcquirePooledAccount(ctx, candidate[0], candidate[1], "s32-blocked", 2)
		require.NoError(t, err)
		require.False(t, ok, "the old pool and the moved account both have to drain")
	}
	// A blocked Live transfer must not steal the ordinary pool member.
	live := caches[winner.index].(service.LiveLeaseTransferCache)
	_, err = live.AcquireLiveLeaseTransferring(ctx, service.LiveLeaseTransferRequest{LeaseID: "s32-pool-live", AccountID: winningAccount, AccountMax: 2, AccountRequestID: requests[winner.index], APIKeyID: 12, UserID: 11}, func() { t.Error("pooled account stopped ordinary renewal") })
	require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=0,extra='{}' WHERE id=$1`, winningAccount)
	require.NoError(t, err)
	blocked, err = gateways[loser.index].AcquireAccountSlot(ctx, winningAccount, 0)
	require.NoError(t, err)
	require.False(t, blocked.Acquired, "the unlimited shortcut must not bypass a draining pool member")
	require.NoError(t, authorities[winner.index].Release(ctx, slots.Resource{Kind: "account", ID: winningAccount}, requests[winner.index]))
	require.NoError(t, authorities[winner.index].Release(ctx, slots.Resource{Kind: "account", ID: winningAccount}, requests[winner.index]))
	bind(winningAccount, nextPool, 2)
	ok, err = authorities[loser.index].AcquirePooledAccount(ctx, winningAccount, pool, requests[winner.index], 2)
	require.NoError(t, err)
	require.False(t, ok, "late replay must not allocate against the new pool")
	setLines(pool, bothLines)
	bind(winningAccount, pool, 1)
	ok, err = authorities[loser.index].AcquirePooledAccount(ctx, winningAccount, pool, requests[winner.index], 2)
	require.NoError(t, err)
	require.False(t, ok, "restoring the original binding must not reopen a released request")
	const newRequest = "s32-restored-original"
	ok, err = authorities[loser.index].AcquirePooledAccount(ctx, winningAccount, pool, newRequest, 2)
	require.NoError(t, err)
	require.True(t, ok, "restored membership can admit a new request")
	require.NoError(t, authorities[loser.index].Release(ctx, slots.Resource{Kind: "account", ID: winningAccount}, newRequest))
	bind(winningAccount, nextPool, 2)
	// A mismatched mirrored limit must not authorize extra upstream capacity.
	bind(losingAccount, pool, 2)
	ok, err = authorities[loser.index].AcquirePooledAccount(ctx, losingAccount, pool, "s32-invalid-mirror", 2)
	require.NoError(t, err)
	require.False(t, ok)
	bind(losingAccount, pool, 1)
	for _, candidate := range [][2]int64{{winningAccount, nextPool}, {losingAccount, pool}} {
		request := fmt.Sprintf("s32-restored-%d", candidate[0])
		ok, err = authorities[loser.index].AcquirePooledAccount(ctx, candidate[0], candidate[1], request, 1)
		require.NoError(t, err)
		require.True(t, ok, "the old and new pools can be used once the original identity is released")
		defer func() {
			require.NoError(t, authorities[loser.index].Release(ctx, slots.Resource{Kind: "account", ID: candidate[0]}, request))
		}()
		ok, err = authorities[winner.index].AcquirePooledAccount(ctx, candidate[0], candidate[1], "s32-ceiling", 1)
		require.NoError(t, err)
		require.False(t, ok, "pool capacity cannot override a stricter caller account ceiling")
	}
}

// Inject the failure at the database/sql boundary, only after the real
// PostgreSQL driver has acknowledged COMMIT. Keep the other client untouched
// so it can read the durable outcome independently of the failing client.
type lostCommitAckConnector struct {
	driver.Connector
	err error
}

type pqContextConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ExecerContext
	driver.QueryerContext
}

func (c lostCommitAckConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return lostCommitAckConn{pqContextConn: conn.(pqContextConn), err: c.err}, nil
}

type lostCommitAckConn struct {
	pqContextConn
	err error
}

func (c lostCommitAckConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.pqContextConn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return lostCommitAckTx{Tx: tx, err: c.err}, nil
}

type lostCommitAckTx struct {
	driver.Tx
	err error
}

func (tx lostCommitAckTx) Commit() error {
	if err := tx.Tx.Commit(); err != nil {
		return err
	}
	return tx.err
}

func TestIssue711RegionalAccountAdmissionRespectsRequestedCeiling(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	primary := repository.NewRegionalSlotAuthority(f.db)
	for index, mode := range []string{"primary", "subscriber"} {
		t.Run(mode, func(t *testing.T) {
			id := f.ids[len(f.ids)-1-index]
			_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=4 WHERE id=$1`, id)
			require.NoError(t, err)
			var authority *slots.Primary
			var local *slots.Local
			if mode == "primary" {
				authority = primary
			} else {
				local = &slots.Local{DB: f.db, Region: "west"}
				var now time.Time
				require.NoError(t, f.db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now))
				for i := range 2 {
					g := slots.Grant{Resource: slots.Resource{Kind: "account", ID: id}, LeaseID: fmt.Sprintf("ceiling-%d-%d", now.UnixMicro(), i), Region: local.Region, Slots: 2, Revision: 1, IssuedAt: now, ExpiresAt: now.Add(time.Minute)}
					require.NoError(t, primary.Issue(ctx, g))
					require.NoError(t, local.Install(ctx, g))
				}
			}
			var caches [2]service.ConcurrencyCache
			var gateways [2]*service.ConcurrencyService
			for i, rdb := range f.redis {
				caches[i], err = repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(rdb, 15, 30), authority, local)
				require.NoError(t, err)
				gateways[i] = service.NewConcurrencyService(caches[i])
				t.Cleanup(gateways[i].StopAPIKeyQueue)
			}
			first, err := gateways[0].AcquireAccountSlot(ctx, id, 2)
			require.NoError(t, err)
			require.True(t, first.Acquired)
			defer first.ReleaseFunc()
			// Retrying the exact held member must not create or lose capacity.
			replay, err := caches[1].AcquireAccountSlot(ctx, id, 1, first.RequestID)
			require.NoError(t, err)
			require.True(t, replay)
			second, err := gateways[1].AcquireAccountSlot(ctx, id, 1)
			require.NoError(t, err)
			if second.Acquired {
				defer second.ReleaseFunc()
			}
			require.False(t, second.Acquired, "region must enforce the caller's stricter account ceiling")
			live := caches[1].(service.LiveConcurrencyCache)
			liveID := fmt.Sprintf("ceiling-live-%d", id)
			admitted, err := live.AcquireLiveLease(ctx, id, 1, 11, 0, 12, 0, liveID, false)
			require.NoError(t, err)
			if admitted {
				defer func() { require.NoError(t, live.ReleaseLiveLease(ctx, id, 11, 12, liveID)) }()
			}
			require.False(t, admitted, "fresh Live admission must use the same account ceiling")

			third, err := gateways[1].AcquireAccountSlot(ctx, id, 2)
			require.NoError(t, err)
			require.True(t, third.Acquired)
			defer third.ReleaseFunc()
			blocked, err := gateways[0].AcquireAccountSlot(ctx, id, 2)
			require.NoError(t, err)
			if blocked.Acquired {
				defer blocked.ReleaseFunc()
			}
			require.False(t, blocked.Acquired, "a second grant must not reset the requested ceiling")
			first.ReleaseFunc()
			third.ReleaseFunc()
			used, err := caches[1].GetAccountConcurrency(ctx, id)
			require.NoError(t, err)
			require.Zero(t, used)
			replay, err = caches[1].AcquireAccountSlot(ctx, id, 1, first.RequestID)
			require.NoError(t, err)
			require.False(t, replay, "released identity must not reopen")
			fresh, err := gateways[1].AcquireAccountSlot(ctx, id, 1)
			require.NoError(t, err)
			require.True(t, fresh.Acquired)
			fresh.ReleaseFunc()

			// A higher caller ceiling cannot expand the SQL authority or grants.
			for range 4 {
				slot, err := gateways[0].AcquireAccountSlot(ctx, id, 8)
				require.NoError(t, err)
				require.True(t, slot.Acquired)
				defer slot.ReleaseFunc()
			}
			over, err := gateways[1].AcquireAccountSlot(ctx, id, 8)
			require.NoError(t, err)
			if over.Acquired {
				defer over.ReleaseFunc()
			}
			require.False(t, over.Acquired, "a call may narrow but never increase available capacity")
		})
	}
}

func TestIssue711RedisLiveBindingLock(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	id := f.ids[0]
	cache, err := repository.ProvideConcurrencyCache(f.redis[0], &config.Config{}, f.db)
	require.NoError(t, err)
	live := cache.(service.LiveConcurrencyCache)
	transfer := cache.(service.LiveLeaseTransferCache)
	guard := cache.(interface {
		WithLiveAccount(context.Context, int64, int, func() (bool, error)) (bool, error)
	})
	request := service.LiveLeaseTransferRequest{AccountID: id, AccountMax: 1, AccountRequestID: "source", UserID: 11, APIKeyID: 12, LeaseID: "redis-live"}
	ok, err := cache.AcquireAccountSlot(ctx, id, 1, request.AccountRequestID)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = guard.WithLiveAccount(ctx, id, request.AccountMax, func() (bool, error) {
		// An independent writer cannot rebind the account mid-transfer.
		var locked int64
		err := f.db.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id=$1 FOR UPDATE NOWAIT`, id).Scan(&locked)
		var conflict *pq.Error
		require.ErrorAs(t, err, &conflict)
		require.Equal(t, pq.ErrorCode("55P03"), conflict.Code)
		return transfer.AcquireLiveLeaseTransferring(ctx, request, nil)
	})
	require.NoError(t, err)
	require.True(t, ok)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{"upstream_pool_concurrency":null}' WHERE id=$1`, id)
	require.NoError(t, err)
	ok, err = guard.WithLiveAccount(ctx, id, request.AccountMax, func() (bool, error) {
		t.Fatal("binding change reached the Redis transfer")
		return true, nil
	})
	require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
	require.False(t, ok)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{}',schedulable=false WHERE id=$1`, id)
	require.NoError(t, err)
	ok, err = guard.WithLiveAccount(ctx, id, request.AccountMax, func() (bool, error) {
		t.Fatal("disabled account reached the Redis transfer")
		return true, nil
	})
	require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
	require.False(t, ok)
	require.NoError(t, live.ReleaseLiveLease(ctx, id, request.UserID, request.APIKeyID, request.LeaseID))
	count, err := cache.GetAccountConcurrency(ctx, id)
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestIssue711LiveRejectsStaleUnlimitedAccount(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	f.db.SetMaxOpenConns(1)
	primary := repository.NewRegionalSlotAuthority(f.db)
	for i, rdb := range f.redis {
		for _, regional := range []bool{false, true} {
			t.Run(fmt.Sprintf("redis%d/regional=%t", i, regional), func(t *testing.T) {
				var cache service.ConcurrencyCache
				var err error
				if regional {
					cache, err = repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(rdb, 15, 30), primary, nil)
				} else {
					cache, err = repository.ProvideConcurrencyCache(rdb, &config.Config{}, f.db)
				}
				require.NoError(t, err)
				live := cache.(service.LiveConcurrencyCache)
				transfer := cache.(service.LiveLeaseTransferCache)
				setMax := func(id int64, max int) {
					t.Helper()
					_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=$1 WHERE id=$2`, max, id)
					require.NoError(t, err)
				}
				index := 4 * i
				if regional {
					index += 2
				}
				id, nextID := f.ids[index], f.ids[index+1]
				lease := fmt.Sprintf("live-change-%d", index)
				r := service.LiveLeaseTransferRequest{AccountID: id, UserID: id, APIKeyID: id, LeaseID: lease}
				acquire := func(r service.LiveLeaseTransferRequest, op func(context.Context, service.LiveLeaseTransferRequest) (bool, error)) (bool, error) {
					if guard, ok := cache.(interface {
						WithLiveAccount(context.Context, int64, int, func() (bool, error)) (bool, error)
					}); ok {
						return guard.WithLiveAccount(ctx, r.AccountID, r.AccountMax, func() (bool, error) { return op(ctx, r) })
					}
					return op(ctx, r)
				}
				moves := 0
				firstMove := func(ctx context.Context, r service.LiveLeaseTransferRequest) (bool, error) {
					return transfer.AcquireLiveLeaseTransferring(ctx, r, func() { moves++ })
				}
				setMax(id, 0)
				setMax(nextID, 0)
				svc := service.NewConcurrencyService(cache)
				defer svc.StopAPIKeyQueue()
				source, err := svc.AcquireAccountSlot(ctx, id, 0)
				require.NoError(t, err)
				require.True(t, source.Acquired)
				r.AccountRequestID = source.RequestID
				setMax(id, 1)
				ok, err := acquire(r, firstMove)
				require.ErrorIs(t, err, service.ErrLiveAccountIneligible, "stale unlimited selection must not create a joint lease without an account slot")
				require.False(t, ok)
				require.Zero(t, moves, "the original Key owner stays active after a definite refusal")
				source.ReleaseFunc()
				ok, err = cache.AcquireAccountSlot(ctx, id, 1, "original-slot")
				require.NoError(t, err)
				require.True(t, ok)
				r.AccountMax, r.AccountRequestID = 1, "original-slot"
				ok, err = acquire(r, firstMove)
				require.NoError(t, err)
				require.True(t, ok, "rejection must not commit a partial handoff")
				require.Equal(t, 1, moves)
				next := service.LiveLeaseTransferRequest{AccountID: nextID, UserID: id, APIKeyID: id, LeaseID: lease, ReplacedAccountID: id}
				setMax(nextID, 1)
				ok, err = acquire(next, transfer.MigrateLiveLeaseAccount)
				require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
				require.False(t, ok)
				n, err := cache.GetAccountConcurrency(ctx, id)
				require.NoError(t, err)
				require.Equal(t, 1, n, "refused migration must preserve the existing lease")
				n, err = cache.GetAccountConcurrency(ctx, nextID)
				require.NoError(t, err)
				require.Zero(t, n)
				ok, err = cache.AcquireAccountSlot(ctx, nextID, 1, "next-slot")
				require.NoError(t, err)
				require.True(t, ok)
				next.AccountMax, next.AccountRequestID = 1, "next-slot"
				ok, err = acquire(next, transfer.MigrateLiveLeaseAccount)
				require.NoError(t, err)
				require.True(t, ok)
				require.NoError(t, live.ReleaseLiveLease(ctx, nextID, id, id, lease))
				for _, account := range []int64{id, nextID} {
					n, err = cache.GetAccountConcurrency(ctx, account)
					require.NoError(t, err)
					require.Zero(t, n)
				}
			})
		}
	}
}

func TestIssue711WarmTurnAdmission(t *testing.T) {
	f := setup(t)
	f.db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var sends atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		assert.Equal(t, "/v1/responses", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_test","object":"response","status":"completed","model":"gpt-5.1","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer upstream.Close()
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.AllowPrivateHosts = true
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.Scheduling.OpenAITurnAdmissionCacheTTLSeconds = 300
	for i, repo := range f.repo {
		id := f.ids[i]
		exec := func(query string, args ...any) {
			t.Helper()
			_, err := f.db.ExecContext(ctx, query, append([]any{id}, args...)...)
			require.NoError(t, err)
		}
		exec(`UPDATE accounts SET type='apikey',credentials=jsonb_build_object('api_key','synthetic','base_url',$2::text),extra='{}' WHERE id=$1`, upstream.URL)
		selected, err := repo.GetByID(ctx, id)
		require.NoError(t, err)
		gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, repository.NewGatewayCache(f.redis[i]), cfg, nil, nil, nil, nil, nil, repository.NewHTTPUpstream(cfg), nil, nil, nil, nil, nil, nil, nil, nil)
		defer gateway.CloseOpenAIWSPool()
		defer gateway.StopOpenAICodexTicketHarvester()
		// Reuse the original selected account and a warm process cache, as on a later turn.
		forward := func(allowed bool) {
			t.Helper()
			before := sends.Load()
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			result, err := gateway.Forward(ctx, c, selected, []byte(`{"model":"gpt-5.1","input":"hello","stream":false}`))
			if allowed {
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, before+1, sends.Load())
				return
			}
			require.Equal(t, before, sends.Load(), "stale independent account reached upstream")
			var denied *service.OpenAITurnAdmissionError
			require.ErrorAs(t, err, &denied)
			require.Equal(t, "account_ineligible", denied.Reason)
			require.True(t, service.IsOpenAIInitialAdmissionRejection(err))
		}
		forward(true)
		for _, extra := range []string{`{"upstream_pool_id":7,"upstream_pool_concurrency":2}`, `{"upstream_pool_id":null}`, `{"upstream_pool_concurrency":"bad"}`} {
			exec(`UPDATE accounts SET extra=$2::jsonb WHERE id=$1`, extra)
			forward(false)
		}
		exec(`UPDATE accounts SET extra='{}' WHERE id=$1`)
		forward(true)
		exec(`INSERT INTO account_performance_monitors(account_id,paused) VALUES($1,true)`)
		forward(false)
		exec(`INSERT INTO ai_ops_controls(account_id,ai_paused) VALUES($1,true)`)
		exec(`UPDATE account_performance_monitors SET paused=false WHERE account_id=$1`)
		forward(false)
		exec(`UPDATE ai_ops_controls SET ai_paused=false WHERE account_id=$1`)
		forward(true)
	}
}

func TestIssue711PausedAccountAdmission(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	f.db.SetMaxOpenConns(1)
	primary := repository.NewRegionalSlotAuthority(f.db)
	var userID int64
	require.NoError(t, f.db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,status) VALUES('issue711-pause@test.invalid','synthetic','active') RETURNING id`).Scan(&userID))
	t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM users WHERE id=$1`, userID) })
	for i, rdb := range f.redis {
		for _, regional := range []bool{false, true} {
			for source, pause := range []string{
				`INSERT INTO account_performance_monitors(account_id,paused) VALUES($1,$2) ON CONFLICT(account_id) DO UPDATE SET paused=EXCLUDED.paused`,
				`INSERT INTO ai_ops_controls(account_id,ai_paused) VALUES($1,$2) ON CONFLICT(account_id) DO UPDATE SET ai_paused=EXCLUDED.ai_paused`,
			} {
				t.Run(fmt.Sprintf("redis%d/regional=%t/%s", i, regional, []string{"performance", "ai"}[source]), func(t *testing.T) {
					index := 4*i + source
					if regional {
						index += 2
					}
					id := f.ids[index]
					lease := fmt.Sprintf("pause-%d", id)
					var keyID int64
					require.NoError(t, f.db.QueryRowContext(ctx, `INSERT INTO api_keys(user_id,key,name,status,concurrency_limit) VALUES($1,$2,'issue711','active',1) RETURNING id`, userID, lease).Scan(&keyID))
					t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM api_keys WHERE id=$1`, keyID) })
					var cache service.ConcurrencyCache
					var err error
					if regional {
						cache, err = repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(rdb, 15, 30), primary, nil)
					} else {
						cache, err = repository.ProvideConcurrencyCache(rdb, &config.Config{}, f.db)
					}
					require.NoError(t, err)
					live := cache.(service.LiveConcurrencyCache)
					transfer := cache.(service.LiveLeaseTransferCache)
					keys := cache.(interface {
						AcquireAPIKeySlot(context.Context, int64, int, string) (bool, error)
						ReleaseAPIKeySlot(context.Context, int64, string) error
					})
					svc := service.NewConcurrencyService(cache)
					defer svc.StopAPIKeyQueue()
					setPaused := func(paused bool) {
						t.Helper()
						_, err := f.db.ExecContext(ctx, pause, id, paused)
						require.NoError(t, err)
					}
					setMax := func(maximum int) {
						t.Helper()
						_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=$2 WHERE id=$1`, id, maximum)
						require.NoError(t, err)
					}
					setMax(2)
					ok, err := cache.AcquireAccountSlot(ctx, id, 2, lease+"-account")
					require.NoError(t, err)
					require.True(t, ok)
					ok, err = keys.AcquireAPIKeySlot(ctx, keyID, 1, lease+"-key")
					require.NoError(t, err)
					require.True(t, ok)
					request := service.LiveLeaseTransferRequest{AccountID: id, AccountMax: 2, AccountRequestID: lease + "-account", UserID: userID, APIKeyID: keyID, APIKeyMax: 1, KeyRequestID: lease + "-key", LeaseID: lease}
					moves := 0
					handoff := func(r service.LiveLeaseTransferRequest) (bool, error) {
						move := func() (bool, error) { return transfer.AcquireLiveLeaseTransferring(ctx, r, func() { moves++ }) }
						if guard, ok := cache.(interface {
							WithLiveAccount(context.Context, int64, int, func() (bool, error)) (bool, error)
						}); ok {
							return guard.WithLiveAccount(ctx, id, r.AccountMax, move)
						}
						return move()
					}
					var grant slots.Grant
					if regional {
						var now time.Time
						require.NoError(t, f.db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now))
						grant = slots.Grant{Resource: slots.Resource{Kind: "account", ID: id}, LeaseID: lease + "-grant", Region: "west", Slots: 1, Revision: 1, IssuedAt: now, ExpiresAt: now.Add(time.Minute)}
						require.NoError(t, primary.Issue(ctx, grant))
					}
					setPaused(true)
					if regional {
						// Remove the outstanding grant after proving it cannot renew, so
						// the next denial is not attributable to exhausted capacity.
						renew := grant
						renew.Revision++
						renew.ExpiresAt = renew.ExpiresAt.Add(time.Second)
						require.ErrorIs(t, primary.Renew(ctx, renew), slots.ErrUnavailable)
						require.NoError(t, primary.BeginDrain(ctx, grant.Region, grant.LeaseID))
						require.NoError(t, primary.Close(ctx, grant.Region, slots.DrainReceipt{LeaseID: grant.LeaseID, Region: grant.Region, Revision: grant.Revision}))
						grant.LeaseID += "-new"
						require.ErrorIs(t, primary.Issue(ctx, grant), slots.ErrUnavailable)
					}
					ok, err = cache.AcquireAccountSlot(ctx, id, 2, lease+"-new")
					require.NoError(t, err)
					require.False(t, ok, "a committed pause must deny a stale limited selection")
					ok, err = handoff(request)
					require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
					require.False(t, ok)
					setMax(0)
					result, err := svc.AcquireAccountSlot(ctx, id, 0)
					require.NoError(t, err)
					require.False(t, result.Acquired, "a committed pause must deny an unlimited selection")
					unlimited := request
					unlimited.AccountMax, unlimited.AccountRequestID = 0, ""
					ok, err = handoff(unlimited)
					require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
					require.False(t, ok)
					require.Zero(t, moves, "a definite refusal must not stop Key renewal")
					setMax(2)
					setPaused(false)
					ok, err = handoff(request)
					require.NoError(t, err)
					require.True(t, ok, "both original sources must survive refusal")
					require.Equal(t, 1, moves)
					setPaused(true)
					if regional {
						ok, err = handoff(request)
						require.NoError(t, err)
						require.True(t, ok, "a committed identity replay does not allocate a new lease")
						require.Equal(t, 1, moves)
					}
					require.NoError(t, live.ReleaseLiveLease(ctx, id, userID, keyID, lease))
					count, err := cache.GetAccountConcurrency(ctx, id)
					require.NoError(t, err)
					require.Zero(t, count)
					ok, err = keys.AcquireAPIKeySlot(ctx, keyID, 1, lease+"-key-after-release")
					require.NoError(t, err)
					require.True(t, ok, "pause must not prevent release of the old Key slot")
					require.NoError(t, keys.ReleaseAPIKeySlot(ctx, keyID, lease+"-key-after-release"))
				})
			}
		}
	}
}

func TestIssue711RedisRegularPoolAdmission(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	f.db.SetMaxOpenConns(1)
	id := f.ids[0]
	configure := func(extra string, limit int) {
		t.Helper()
		_, err := f.db.ExecContext(ctx, `UPDATE accounts SET extra=$1::jsonb,concurrency=$2 WHERE id=$3`, extra, limit, id)
		require.NoError(t, err)
	}
	var caches [2]service.ConcurrencyCache
	var services [2]*service.ConcurrencyService
	for i, client := range f.redis {
		cache, err := repository.ProvideConcurrencyCache(client, &config.Config{}, f.db)
		require.NoError(t, err)
		caches[i] = cache
		services[i] = service.NewConcurrencyService(cache)
		t.Cleanup(services[i].StopAPIKeyQueue)
	}
	for _, extra := range []string{
		`{"upstream_pool_id":7,"upstream_pool_concurrency":2}`,
		`{"upstream_pool_id":null}`,
		`{"upstream_pool_concurrency":"invalid"}`,
	} {
		for _, limit := range []int{1, 0} {
			configure(extra, limit)
			for i, svc := range services {
				admission, err := svc.AcquireAccountSlot(ctx, id, limit)
				require.NoError(t, err)
				require.False(t, admission.Acquired, "Redis %d: %s must never bypass the pool", i, extra)
				count, err := caches[i].GetAccountConcurrency(ctx, id)
				require.NoError(t, err)
				require.Zero(t, count)
			}
		}
	}

	configure(`{}`, 1)
	for _, svc := range services {
		stale, err := svc.AcquireAccountSlot(ctx, id, 0)
		require.NoError(t, err)
		require.False(t, stale.Acquired, "a stale unlimited snapshot may not bypass the live cap")
		first, err := svc.AcquireAccountSlot(ctx, id, 9)
		require.NoError(t, err)
		require.True(t, first.Acquired)
		second, err := svc.AcquireAccountSlot(ctx, id, 9)
		require.NoError(t, err)
		require.False(t, second.Acquired, "stale caller must not increase the cap")
		first.ReleaseFunc()
	}
	configure(`{}`, 0)
	unlimited, err := services[0].AcquireAccountSlot(ctx, id, 0)
	require.NoError(t, err)
	require.True(t, unlimited.Acquired)
	unlimited.ReleaseFunc()

	configure(`{}`, 1)
	f.db.SetMaxOpenConns(2)
	checkedAdmission, checkedIndex := false, false
	f.redis[0].AddHook(regularPoolLockHook{check: func(cmd redis.Cmder) {
		switch cmd.Name() {
		case "eval", "evalsha":
			if checkedAdmission {
				return
			}
			checkedAdmission = true
			var locked int64
			err := f.db.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id=$1 FOR NO KEY UPDATE NOWAIT`, id).Scan(&locked)
			var conflict *pq.Error
			require.ErrorAs(t, err, &conflict)
			require.Equal(t, pq.ErrorCode("55P03"), conflict.Code, "a non-key binding update must conflict during Redis admission")
		case "zadd":
			if checkedIndex || len(cmd.Args()) < 2 || cmd.Args()[1] != "concurrency:account:active_index" {
				return
			}
			checkedIndex = true
			var locked int64
			err := f.db.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id=$1 FOR NO KEY UPDATE NOWAIT`, id).Scan(&locked)
			require.NoError(t, err, "best-effort indexing must not hold the binding lock")
		}
	}})
	first, err := services[0].AcquireAccountSlot(ctx, id, 1)
	require.NoError(t, err)
	require.True(t, first.Acquired)
	require.True(t, checkedAdmission)
	require.True(t, checkedIndex)
	configure(`{"upstream_pool_id":7,"upstream_pool_concurrency":2}`, 1)
	// Release must not reauthorize the old owner against the new binding.
	first.ReleaseFunc()
	count, err := caches[0].GetAccountConcurrency(ctx, id)
	require.NoError(t, err)
	require.Zero(t, count)
	configure(`{}`, 1)
	approved, err := services[0].AcquireAccountSlot(ctx, id, 1)
	require.NoError(t, err)
	require.True(t, approved.Acquired)
	approved.ReleaseFunc()
}

func TestIssue711AccountPauseAfterAdmissionLockWait(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	for i, rdb := range f.redis {
		for _, mode := range []string{"redis", "live", "regional"} {
			t.Run(fmt.Sprintf("redis-%d/%s", i, mode), func(t *testing.T) {
				var id int64
				require.NoError(t, f.db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status,schedulable,credentials,extra,concurrency)
VALUES('pause-while-waiting','openai','oauth','active',true,'{}','{}',1) RETURNING id`).Scan(&id))
				var cache service.ConcurrencyCache
				var err error
				if mode == "regional" {
					cache, err = repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(rdb, 15, 30), repository.NewRegionalSlotAuthority(f.db), nil)
				} else {
					cache, err = repository.ProvideConcurrencyCache(rdb, &config.Config{}, f.db)
				}
				require.NoError(t, err)
				const request = "pause-after-lock-wait"
				admit := func() (bool, error) {
					if mode == "live" {
						return cache.(interface {
							WithLiveAccount(context.Context, int64, int, func() (bool, error)) (bool, error)
						}).WithLiveAccount(ctx, id, 1, func() (bool, error) { return true, nil })
					}
					return cache.AcquireAccountSlot(ctx, id, 1, request)
				}

				// The AI pause writer changes the account's revision and its
				// separate control row in the same transaction.
				tx, err := f.db.BeginTx(ctx, nil)
				require.NoError(t, err)
				defer func() { _ = tx.Rollback() }()
				var writer int
				require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&writer))
				_, err = tx.ExecContext(ctx, `UPDATE accounts SET ai_ops_revision=ai_ops_revision+1 WHERE id=$1`, id)
				require.NoError(t, err)
				_, err = tx.ExecContext(ctx, `INSERT INTO ai_ops_controls(account_id,ai_paused) VALUES($1,true)`, id)
				require.NoError(t, err)

				type result struct {
					ok  bool
					err error
				}
				done := make(chan result, 1)
				go func() { ok, err := admit(); done <- result{ok, err} }()
				require.EventuallyWithT(t, func(c *assert.CollectT) {
					var waiting bool
					err := f.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
WHERE application_name='issue711-writer-0' AND $1=ANY(pg_blocking_pids(pid)))`, writer).Scan(&waiting)
					if assert.NoError(c, err) {
						assert.True(c, waiting, "admission must have started its statement before the pause commits")
					}
				}, time.Second, 10*time.Millisecond)
				require.NoError(t, tx.Commit())
				got := <-done
				if got.ok && mode != "live" {
					t.Cleanup(func() {
						cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
						defer cancel()
						assert.NoError(t, cache.ReleaseAccountSlot(cleanup, id, request))
					})
				}
				if mode == "live" {
					require.ErrorIs(t, got.err, service.ErrLiveAccountIneligible)
				} else {
					require.NoError(t, got.err)
				}
				require.False(t, got.ok, "admitted a new request after the pause committed")
				count, err := cache.GetAccountConcurrency(ctx, id)
				require.NoError(t, err)
				require.Zero(t, count)

				_, err = f.db.ExecContext(ctx, `UPDATE ai_ops_controls SET ai_paused=false WHERE account_id=$1`, id)
				require.NoError(t, err)
				ok, err := admit()
				require.NoError(t, err)
				require.True(t, ok, "resume must allow new work")
				if mode != "live" {
					require.NoError(t, cache.ReleaseAccountSlot(ctx, id, request))
				}
			})
		}
	}
}

func TestIssue711RedisPoolDrainAfterUnbind(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	f.db.SetMaxOpenConns(1)

	var accountID, poolID int64
	require.NoError(t, f.db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status,schedulable,credentials,extra,concurrency)
VALUES('redis-drain','openai','oauth','active',true,'{}','{}',1) RETURNING id`).Scan(&accountID))
	require.NoError(t, f.db.QueryRowContext(ctx, `INSERT INTO upstream_pools(name,config) VALUES('redis-drain',
 jsonb_build_object('concurrency',1,'lines',jsonb_build_array(jsonb_build_object('account_id',$1::bigint)))) RETURNING id`, accountID).Scan(&poolID))
	_, err := f.db.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_build_object('upstream_pool_id',$2::bigint,'upstream_pool_concurrency',1) WHERE id=$1`, accountID, poolID)
	require.NoError(t, err)
	primary := repository.NewRegionalSlotAuthority(f.db)
	resource := slots.Resource{Kind: "account", ID: accountID}
	const owner = "redis-drain-pool-owner"
	ok, err := primary.AcquirePooledAccount(ctx, accountID, poolID, owner, 1)
	require.NoError(t, err)
	require.True(t, ok)
	defer func() { require.NoError(t, primary.Release(ctx, resource, owner)) }()
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{}' WHERE id=$1`, accountID)
	require.NoError(t, err)

	for i, rdb := range f.redis {
		t.Run(fmt.Sprintf("redis-%d", i), func(t *testing.T) {
			cache, err := repository.ProvideConcurrencyCache(rdb, &config.Config{}, f.db)
			require.NoError(t, err)
			svc := service.NewConcurrencyService(cache)
			t.Cleanup(svc.StopAPIKeyQueue)
			guard, ok := cache.(interface {
				WithLiveAccount(context.Context, int64, int, func() (bool, error)) (bool, error)
			})
			require.True(t, ok)
			t.Run("regular", func(t *testing.T) {
				admission, err := svc.AcquireAccountSlot(ctx, accountID, 1)
				require.NoError(t, err)
				if admission.Acquired {
					t.Cleanup(admission.ReleaseFunc)
				}
				require.False(t, admission.Acquired, "ordinary Redis admitted an account while its old SQL pool member was still held")
				count, err := cache.GetAccountConcurrency(ctx, accountID)
				require.NoError(t, err)
				require.Zero(t, count)
			})
			t.Run("live", func(t *testing.T) {
				moved, err := guard.WithLiveAccount(ctx, accountID, 1, func() (bool, error) {
					t.Error("Live reached Redis transfer while its old SQL pool member was still held")
					return true, nil
				})
				require.ErrorIs(t, err, service.ErrLiveAccountIneligible)
				require.False(t, moved)
			})
		})
	}

	require.NoError(t, primary.Release(ctx, resource, owner))
	for _, rdb := range f.redis {
		cache, err := repository.ProvideConcurrencyCache(rdb, &config.Config{}, f.db)
		require.NoError(t, err)
		svc := service.NewConcurrencyService(cache)
		t.Cleanup(svc.StopAPIKeyQueue)
		admission, err := svc.AcquireAccountSlot(ctx, accountID, 1)
		require.NoError(t, err)
		require.True(t, admission.Acquired, "ordinary Redis must recover once the old owner releases")
		admission.ReleaseFunc()
		guard := cache.(interface {
			WithLiveAccount(context.Context, int64, int, func() (bool, error)) (bool, error)
		})
		moved, err := guard.WithLiveAccount(ctx, accountID, 1, func() (bool, error) { return true, nil })
		require.NoError(t, err)
		require.True(t, moved)
	}
}

func TestIssue711RedisRegularPoolLostReply(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f.db.SetMaxOpenConns(1)
	id := f.ids[0]
	_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=1 WHERE id=$1`, id)
	require.NoError(t, err)
	cache, err := repository.ProvideConcurrencyCache(f.redis[0], &config.Config{}, f.db)
	require.NoError(t, err)
	svc := service.NewConcurrencyService(cache)
	t.Cleanup(svc.StopAPIKeyQueue)
	requestCtx, cancelRequest := context.WithCancel(ctx)
	defer cancelRequest()
	lostReply := errors.New("synthetic lost reply after committed Redis reservation")
	lost := false
	key := fmt.Sprintf("concurrency:account:%d", id)
	f.redis[0].AddHook(regularPoolLockHook{after: func(cmd redis.Cmder) error {
		if lost || (cmd.Name() != "eval" && cmd.Name() != "evalsha") {
			return nil
		}
		lost = true
		cancelRequest()
		return lostReply
	}})
	result, err := svc.AcquireAccountSlot(requestCtx, id, 1)
	require.ErrorIs(t, err, lostReply)
	require.Nil(t, result)
	require.True(t, lost)
	count, err := f.redis[0].ZCard(ctx, key).Result()
	require.NoError(t, err)
	require.Zero(t, count, "ambiguous ordinary reservation must be released even with request canceled")
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{"upstream_pool_id":null}' WHERE id=$1`, id)
	require.NoError(t, err, "the single database connection and binding lock must be returned")
	denied, err := svc.AcquireAccountSlot(ctx, id, 1)
	require.NoError(t, err)
	require.False(t, denied.Acquired)
}

func TestIssue711RedisCanceledAccountGrant(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	f.db.SetMaxOpenConns(1)
	id := f.ids[0]
	_, err := f.db.ExecContext(ctx, `UPDATE accounts SET concurrency=2 WHERE id=$1`, id)
	require.NoError(t, err)
	for _, client := range f.redis {
		cache, err := repository.ProvideConcurrencyCache(client, &config.Config{}, f.db)
		require.NoError(t, err)
		svc := service.NewConcurrencyService(cache)
		t.Cleanup(svc.StopAPIKeyQueue)
		peer, err := svc.AcquireAccountSlot(ctx, id, 2)
		require.NoError(t, err)
		require.True(t, peer.Acquired)
		t.Cleanup(peer.ReleaseFunc)

		request, stop := context.WithCancelCause(ctx)
		cause := errors.New("forwarding stopped before adopting account slot")
		t.Cleanup(func() { stop(nil) })
		canceled := false
		client.AddHook(regularPoolLockHook{after: func(cmd redis.Cmder) error {
			// Cancel only after Redis reports the successful reservation.
			if !canceled && (cmd.Name() == "eval" || cmd.Name() == "evalsha") && cmd.Err() == nil {
				canceled = true
				stop(cause)
			}
			return nil
		}})
		grant, err := svc.AcquireAccountSlot(request, id, 2)
		require.True(t, canceled)
		require.ErrorIs(t, err, cause)
		require.Nil(t, grant)
		key := fmt.Sprintf("concurrency:account:%d", id)
		members, err := client.ZRange(ctx, key, 0, -1).Result()
		require.NoError(t, err)
		require.Equal(t, []string{peer.RequestID}, members)
		peer.ReleaseFunc()
		count, err := client.ZCard(ctx, key).Result()
		require.NoError(t, err)
		require.Zero(t, count)
	}
}

type regularPoolLockHook struct {
	check func(redis.Cmder)
	after func(redis.Cmder) error
}

func (h regularPoolLockHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h regularPoolLockHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h regularPoolLockHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if h.check != nil {
			h.check(cmd)
		}
		if err := next(ctx, cmd); err != nil || h.after == nil {
			return err
		}
		return h.after(cmd)
	}
}

// An ordinary account save must neither manufacture pool membership nor turn a
// pooled account back into an independent source of capacity.
func TestIssue711PoolFieldOwnership(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	f.db.SetMaxOpenConns(1)
	id := f.ids[0]
	repo := f.repo[0]
	stale, err := repo.GetByID(ctx, id)
	require.NoError(t, err)
	const managed = `{"upstream_pool_id":9007199254740993,"upstream_pool_concurrency":2,"upstream_cost_first":true,"upstream_model_costs":{"m":0.123456789012345678},"upstream_capability_hold":{"mode":"model"},"upstream_pool_quote":{"revision":3},"upstream_model_routes":[{"model":"m"}],"upstream_pool_scheduling":{"window_minutes":5}}`
	patch := map[string]any{"upstream_pool_id": 99, "upstream_pool_concurrency": nil, "upstream_cost_first": false, "upstream_model_costs": nil, "upstream_capability_hold": nil, "upstream_pool_quote": nil, "upstream_model_routes": nil, "upstream_pool_scheduling": nil, "ordinary": "ok"}
	check := func(id int64, want string) {
		t.Helper()
		var same bool
		require.NoError(t, f.db.QueryRowContext(ctx, `SELECT extra->>'ordinary'='ok' AND
			(SELECT COALESCE(jsonb_object_agg(key,value),'{}'::jsonb) FROM jsonb_each(extra) WHERE $2::jsonb ? key)=$3::jsonb
			FROM accounts WHERE id=$1`, id, managed, want).Scan(&same))
		require.True(t, same, "pool fields changed on ordinary write for %d", id)
	}
	a := &service.Account{Name: "pool-ownership", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Concurrency: 2, Extra: patch}
	require.NoError(t, repo.Create(ctx, a))
	check(a.ID, `{}`)
	require.Contains(t, patch, "upstream_pool_id")
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra=$2::jsonb WHERE id=$1`, id, managed)
	require.NoError(t, err)
	stale.Extra = map[string]any{"ordinary": "ok"}
	require.NoError(t, repo.Update(ctx, stale))
	check(id, managed)
	require.NoError(t, f.repo[1].UpdateExtra(ctx, id, patch))
	check(id, managed)
	_, err = repo.BulkUpdate(ctx, []int64{id, a.ID}, service.AccountBulkUpdate{Extra: patch})
	require.NoError(t, err)
	check(id, managed)
	check(a.ID, `{}`)
	patch["codex_5h_used_percent"] = 42
	require.NoError(t, repo.UpdateExtra(ctx, id, patch))
	check(id, managed)
	var taskID int64
	require.NoError(t, f.db.QueryRowContext(ctx, `INSERT INTO openai_oauth_reauth_tasks
        (account_id,status,worker_id,expected_credentials_hash) VALUES ($1,'callback_processing','worker','synthetic') RETURNING id`, id).Scan(&taskID))
	applied, err := repo.(service.OpenAIOAuthReauthCredentialUpdater).ApplyOpenAIOAuthReauth(ctx, taskID, "worker", id, stale.Credentials, stale.Credentials, patch)
	require.NoError(t, err)
	require.True(t, applied)
	check(id, managed)
	for i, client := range f.redis {
		require.NoError(t, f.publish(ctx, i, []int64{id}, nil))
		cached, err := f.cache[i].GetAccount(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, cached)
		require.Contains(t, cached.Extra, "upstream_pool_id")
		require.False(t, cached.IsSchedulable())
		cache, err := repository.ProvideConcurrencyCache(client, &config.Config{}, f.db)
		require.NoError(t, err)
		ok, err := cache.AcquireAccountSlot(ctx, id, 1, "must-not-admit")
		require.NoError(t, err)
		require.False(t, ok)
	}
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{"upstream_pool_concurrency":null}' WHERE id=$1`, id)
	require.NoError(t, err)
	stale.Extra = patch
	require.NoError(t, repo.Update(ctx, stale))
	check(id, `{"upstream_pool_concurrency":null}`)
	_, err = f.db.ExecContext(ctx, `UPDATE accounts SET extra='{}' WHERE id=$1`, id)
	require.NoError(t, err)
	require.NoError(t, repo.Update(ctx, stale))
	check(id, `{}`)
}

func TestIssue711RedisCanceledKeyGrant(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for i, client := range f.redis {
		svc := service.NewConcurrencyService(repository.NewConcurrencyCache(client, 1, 60))
		t.Cleanup(svc.StopAPIKeyQueue)
		peer, stopPeer := service.WithAPIKeyAdmissionOwner(ctx)
		t.Cleanup(stopPeer)
		active, err := svc.AcquireAPIKeySlot(peer, 17, 2)
		require.NoError(t, err)
		require.True(t, active.Acquired)
		t.Cleanup(active.ReleaseFunc)
		request, stop := service.WithAPIKeyAdmissionOwner(ctx)
		t.Cleanup(stop)
		// Redis has already executed the grant. Cancel just before the caller
		// sees the successful reply, once per immediate admission path.
		canceled := false
		client.AddHook(regularPoolLockHook{after: func(cmd redis.Cmder) error {
			if !canceled && (cmd.Name() == "evalsha" || cmd.Name() == "eval") {
				canceled = true
				stop()
			}
			return nil
		}})
		acquire := svc.AcquireAPIKeySlot
		if i == 1 {
			svc.SetAPIKeyQueuePolicy(service.APIKeyQueuePolicy{MaxWaiting: 1})
			acquire = svc.AcquireAPIKeySlotWithWait
		}
		grant, err := acquire(request, 17, 2)
		require.True(t, canceled)
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, grant)
		for _, want := range []int{1, 0} {
			counts, err := svc.GetAPIKeyConcurrencyBatch(ctx, []int64{17})
			require.NoError(t, err)
			require.Contains(t, counts, int64(17))
			require.Equal(t, want, counts[17])
			active.ReleaseFunc()
		}
	}
}
