//go:build integration

package repository_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/server/routes"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

const (
	saleResponsesBody = `{"model":"gpt-5.2","input":"hello","max_output_tokens":450}`
	saleMessagesBody  = `{"model":"claude-sonnet-4","messages":[{"role":"user","content":"hello"}],"max_tokens":450}`
	saleGeminiBody    = `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":900}}`
	saleMainHost      = "main.test.invalid"
	saleSiteHost      = "sale.test.invalid"
)

type saleRedisFailure struct {
	active     atomic.Bool
	scopeOnly  bool
	afterScope func()
}

func (*saleRedisFailure) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h *saleRedisFailure) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if h.active.Load() {
			isScope := (cmd.Name() == "evalsha" || cmd.Name() == "eval") && len(cmd.Args()) == 10 && strings.Contains(fmt.Sprint(cmd.Args()[3]), "billing:inflight_scope:{apikey:")
			if isScope && h.afterScope != nil {
				err := next(ctx, cmd)
				if err == nil {
					h.afterScope()
				}
				return err
			}
			if !h.scopeOnly || isScope {
				return errors.New("isolated sale Redis outage")
			}
		}
		return next(ctx, cmd)
	}
}
func (h *saleRedisFailure) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if h.active.Load() && !h.scopeOnly {
			return errors.New("isolated sale Redis outage")
		}
		return next(ctx, cmds)
	}
}

type saleHTTPFixture struct {
	t *testing.T
	repository.TeamFundingHTTPFixture
	upstream  *httptest.Server
	cfg       *config.Config
	router    *gin.Engine
	keys      service.APIKeyRepository
	keySvc    *service.APIKeyService
	key       *service.APIKey
	groups    service.GroupRepository
	rates     service.UserGroupRateRepository
	ledger    service.UsageBillingRepository
	authCache service.APIKeyCache
	group     *service.Group
	accountID int64
	agentID   int64
	calls     atomic.Int32
}

func newSaleHTTPFixture(t *testing.T, platform, providerReply string, beforeReply func(*http.Request)) *saleHTTPFixture {
	t.Helper()
	ctx := t.Context()
	f := &saleHTTPFixture{t: t, TeamFundingHTTPFixture: repository.NewTeamFundingHTTPFixture(t)}
	db, client := f.DB, f.Client
	f.groups = repository.NewGroupRepository(client, db)
	f.group = &service.Group{Name: "sale-text", Platform: platform, Status: service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1, AllowMessagesDispatch: platform == service.PlatformOpenAI}
	require.NoError(t, f.groups.Create(ctx, f.group))
	f.keys = repository.NewAPIKeyRepository(client, db)
	f.key = &service.APIKey{UserID: f.UserID, GroupID: &f.group.ID, Key: "sk-reseller-fixture", Name: "resale", Status: service.StatusActive}
	require.NoError(t, f.keys.Create(ctx, f.key))
	f.exec("UPDATE users SET concurrency=8 WHERE id=$1", f.UserID)
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,status)
		VALUES('seller@example.invalid','unused','active') RETURNING id`).Scan(&f.agentID))
	f.exec(`INSERT INTO user_affiliates(user_id,aff_code,is_agent,inviter_id)
		VALUES($1,'fixture-S',true,NULL),($2,'fixture-C',false,$1)`, f.agentID, f.UserID)
	f.exec("INSERT INTO agent_group_rates(agent_user_id,group_id,purchase_multiplier,sell_multiplier) VALUES($1,$2,.5,2)", f.agentID, f.group.ID)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := f.calls.Add(1)
		// Complete the request read before simulating a long provider response.
		// HTTP/1 detects peer disconnects after its request body is consumed.
		if _, err := io.Copy(io.Discard, req.Body); err != nil {
			return
		}
		if beforeReply != nil {
			beforeReply(req)
		}
		contentType := "application/json"
		if strings.HasPrefix(providerReply, "data:") {
			contentType = "text/event-stream"
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set(service.ProviderUsageIDHeader, fmt.Sprintf("loopback-sale-%d", n))
		_, _ = io.WriteString(w, providerReply)
	}))
	t.Cleanup(upstream.Close)
	accounts := repository.NewAccountRepository(client, db, nil)
	costRate := .75
	account := &service.Account{Name: "loopback-sale", Platform: platform, Type: service.AccountTypeAPIKey,
		Schedulable: true, Status: service.StatusActive, Concurrency: 8, RateMultiplier: &costRate,
		Extra: map[string]any{"openai_responses_supported": true}, Credentials: map[string]any{"api_key": "fixture", "base_url": upstream.URL}}
	require.NoError(t, accounts.Create(ctx, account))
	f.accountID = account.ID
	f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", account.ID, f.group.ID)

	f.upstream = upstream
	f.startNode(nil)
	return f
}

func (f *saleHTTPFixture) peer(slots service.ConcurrencyCache) *saleHTTPFixture {
	f.t.Helper()
	peer := &saleHTTPFixture{t: f.t, TeamFundingHTTPFixture: f.TeamFundingHTTPFixture, upstream: f.upstream,
		keys: repository.NewAPIKeyRepository(f.Client, f.DB), groups: repository.NewGroupRepository(f.Client, f.DB)}
	peer.startNode(slots)
	return peer
}

func (f *saleHTTPFixture) startNode(slots service.ConcurrencyCache) {
	t, client, db := f.t, f.Client, f.DB
	accounts := repository.NewAccountRepository(client, db, nil)
	cfg := &config.Config{RunMode: config.RunModeStandard, Gateway: config.GatewayConfig{MaxBodySize: 1 << 20, TextMaxBodySize: 1 << 20}}
	f.cfg = cfg
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.Scheduling.DbFallbackEnabled = true
	cfg.APIKeyAuth.L2TTLSeconds = 60
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 3, MaxReservationUSD: .001}
	users := repository.NewUserRepository(client, db)
	f.rates = repository.NewUserGroupRateRepository(db)
	f.authCache = repository.NewAPIKeyCache(f.Redis)
	f.keySvc = service.NewAPIKeyService(f.keys, users, f.groups, nil, f.rates, f.authCache, cfg)
	limits := repository.NewUserPlatformQuotaServiceAdapter(repository.NewUserPlatformQuotaRepository(client))
	cache := repository.NewBillingCache(f.Redis)
	billing := service.NewBillingCacheService(cache, users, nil, f.keys, nil, f.rates, cfg, limits)
	t.Cleanup(billing.Stop)
	snapshot := service.NewSchedulerSnapshotService(nil, nil, accounts, f.groups, cfg)
	usage := repository.NewUsageLogRepository(client, db)
	f.ledger = repository.NewUsageBillingRepository(client, db)
	pricing := service.NewBillingService(cfg, nil)
	if slots == nil {
		slots = repository.NewConcurrencyCache(f.Redis, 1, 60)
	}
	concurrency := service.NewConcurrencyService(slots)
	t.Cleanup(concurrency.StopAPIKeyQueue)
	sticky := repository.NewGatewayCache(f.Redis)
	transport := teamFundingTestTransport{f.upstream}
	deferred := &service.DeferredService{}
	gateway := service.NewGatewayService(accounts, f.groups, usage, f.ledger, users, nil, f.rates, sticky, cfg, snapshot, concurrency,
		pricing, nil, billing, nil, transport, deferred, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, limits)
	oa := service.NewOpenAIGatewayService(accounts, nil, usage, f.ledger, users, nil, f.rates, sticky, cfg, snapshot, concurrency,
		pricing, nil, billing, transport, deferred, nil, nil, nil, nil, nil, nil, limits)
	t.Cleanup(oa.StopOpenAICodexTicketHarvester)
	t.Cleanup(oa.CloseOpenAIWSPool)
	gemini := service.NewGeminiMessagesCompatService(accounts, f.groups, sticky, snapshot, nil, nil, transport, nil, concurrency, cfg)
	h := &handler.Handlers{
		Gateway: handler.ProvideGatewayHandler(gateway, oa, gemini, nil, nil, concurrency, billing, nil, f.keySvc, nil, nil, nil, nil, cfg, nil, nil,
			service.NewGeminiCachedContentService(repository.NewGeminiCachedContentRepository(db), gemini, cfg)),
		OpenAIGateway: handler.NewOpenAIGatewayHandler(oa, concurrency, billing, f.keySvc, nil, nil, nil, nil, cfg),
	}
	f.router = gin.New()
	routes.RegisterGatewayRoutes(f.router, h, middleware.NewAPIKeyAuthMiddleware(f.keySvc, nil, cfg), f.keySvc, nil, nil, nil, nil, cfg)
}

func (f *saleHTTPFixture) exec(query string, args ...any) {
	f.t.Helper()
	_, err := f.DB.ExecContext(f.t.Context(), query, args...)
	require.NoError(f.t, err)
}

func (f *saleHTTPFixture) setting(key, value string) {
	f.t.Helper()
	require.NoError(f.t, repository.NewSettingRepository(f.Client).Set(f.t.Context(), key, value))
}

func (f *saleHTTPFixture) send(ctx context.Context, method, host, path, body, credential string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	req.Host = host
	req.Header.Set("Authorization", "Bearer "+credential)
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

func (f *saleHTTPFixture) site(owner int64, domain string) int64 {
	f.t.Helper()
	var site int64
	ctx := f.t.Context()
	require.NoError(f.t, f.DB.QueryRowContext(ctx, `INSERT INTO subsites(owner_user_id,site_name,status)
		VALUES($1,$2,'active') RETURNING id`, owner, domain).Scan(&site))
	f.exec("INSERT INTO subsite_domains(subsite_id,domain,verification_token,status) VALUES($1,$2,'unused','active')", site, domain)
	f.exec("INSERT INTO subsite_groups(subsite_id,group_id,purchase_multiplier,sell_multiplier) VALUES($1,$2,.6,3)", site, f.group.ID)
	return site
}

func (f *saleHTTPFixture) checkCharge(eventID string, groupID, payee, site int64, base, customer, purchase float64) {
	f.t.Helper()
	require.NotEmpty(f.t, eventID)
	var charged, debited, quoted, basis, buy, commission, upRate float64
	var payer, group, agent, account int64
	var boundSite sql.NullInt64
	var version int
	require.NoError(f.t, f.DB.QueryRowContext(f.t.Context(), `SELECT l.actual_cost,q.wallet_debit,q.quoted_actual_cost,
		a.base_cost,a.purchase_amount,a.commission_amount,l.account_rate_multiplier,l.account_id,
		q.debited_user_id,l.group_id,a.agent_user_id,a.subsite_id,e.schema_version
		FROM usage_logs l JOIN usage_billing_quotes q USING(request_id,api_key_id)
		JOIN agent_usage_settlements a USING(request_id,api_key_id) JOIN usage_billing_events e USING(request_id,api_key_id)
		WHERE l.request_id=$1 AND l.api_key_id=$2`, eventID, f.key.ID).
		Scan(&charged, &debited, &quoted, &basis, &buy, &commission, &upRate, &account, &payer, &group, &agent, &boundSite, &version))
	require.Equal(f.t, []int64{f.UserID, groupID, payee, site, f.accountID}, []int64{payer, group, agent, boundSite.Int64, account})
	require.Equal(f.t, site != 0, boundSite.Valid)
	require.Equal(f.t, 2, version)
	require.Equal(f.t, []float64{customer, customer, customer, base, purchase, service.QuantizeUsageBillingAmount(customer - purchase), .75},
		[]float64{charged, debited, quoted, basis, buy, commission, upRate})
}

func (f *saleHTTPFixture) seedGeminiCache() *service.GeminiCachedContent {
	f.t.Helper()
	t, ctx := f.t, f.t.Context()
	f.exec(`UPDATE accounts SET credentials=credentials || jsonb_build_object($1::text,true) WHERE id=$2`, service.GeminiExplicitCacheUpstreamCredentialKey, f.accountID)
	account, err := repository.NewAccountRepository(f.Client, f.DB, nil).GetByID(ctx, f.accountID)
	require.NoError(t, err)
	cache := repository.NewGeminiCachedContentRepository(f.DB)
	baseline := time.Now().UTC().Truncate(time.Second).Add(time.Hour + 123456*time.Microsecond)
	record := &service.GeminiCachedContent{PublicID: "replay", UserID: f.UserID, APIKeyID: f.key.ID, GroupID: f.group.ID,
		AccountID: account.ID, RouteFingerprint: service.GeminiCachedContentRouteFingerprint(account), UpstreamName: "cachedContents/example",
		Model: "gemini-2.5-pro", UpstreamModel: "models/gemini-2.5-pro", TotalTokenCount: 1_000_000, ExpireTime: baseline}
	require.NoError(t, cache.Create(ctx, record))
	return record
}

func TestGatewaySaleCacheExpiryReplayHTTP(t *testing.T) {
	ctx := t.Context()
	f := newSaleHTTPFixture(t, service.PlatformGemini, `{}`, nil)
	record := f.seedGeminiCache()
	cache := repository.NewGeminiCachedContentRepository(f.DB)
	baseline := record.ExpireTime
	want := baseline.Add(time.Hour)
	body := fmt.Sprintf(`{"expireTime":%q}`, want.Add(789*time.Nanosecond).Format(time.RFC3339Nano))
	for attempt := 1; attempt <= 2; attempt++ {
		w := f.send(ctx, http.MethodPatch, saleMainHost, "/v1beta/cachedContents/replay?updateMask=expireTime", body, f.key.Key, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"expireTime":"`+want.Format(time.RFC3339Nano)+`"`)
		require.EqualValues(t, attempt, f.calls.Load())
		saved, err := cache.GetForOwner(ctx, f.key.ID, record.PublicID)
		require.NoError(t, err)
		require.True(t, want.Equal(saved.ExpireTime))
		var events, logs int
		var debit, balance float64
		require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT
            (SELECT COUNT(*) FROM usage_billing_events WHERE api_key_id=$1),
            (SELECT COUNT(*) FROM usage_logs WHERE api_key_id=$1),
            (SELECT SUM(wallet_debit) FROM usage_billing_quotes WHERE api_key_id=$1), balance FROM users WHERE id=$2`, f.key.ID, f.UserID).
			Scan(&events, &logs, &debit, &balance))
		require.Equal(t, 1, events)
		require.Equal(t, 1, logs)
		require.Equal(t, 4.5, debit)
		require.Equal(t, 95.5, balance)
	}
}

func TestGatewaySaleCacheConcurrentMutationHTTP(t *testing.T) {
	for _, first := range []string{http.MethodPatch, http.MethodDelete} {
		t.Run(first, func(t *testing.T) {
			arrived := make(chan struct{}, 1)
			release, resume := context.WithCancel(t.Context())
			defer resume()
			f := newSaleHTTPFixture(t, service.PlatformGemini, `{}`, func(r *http.Request) {
				if r.Method == first {
					arrived <- struct{}{}
					select {
					case <-release.Done():
					case <-r.Context().Done():
					}
				}
			})
			record := f.seedGeminiCache()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			want := record.ExpireTime.Add(time.Hour)
			send := func(method string) *httptest.ResponseRecorder {
				path, body := "/v1beta/cachedContents/"+record.PublicID, ""
				if method == http.MethodPatch {
					path += "?updateMask=expireTime"
					body = fmt.Sprintf(`{"expireTime":%q}`, want.Format(time.RFC3339Nano))
				}
				return f.send(ctx, method, saleMainHost, path, body, f.key.Key, nil)
			}
			finished := make(chan *httptest.ResponseRecorder, 1)
			go func() { finished <- send(first) }()
			select {
			case <-arrived:
			case out := <-finished:
				t.Fatalf("no upstream mutation: %d %s", out.Code, out.Body)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			second := http.MethodPatch
			if first == http.MethodPatch {
				second = http.MethodDelete
			}
			conflict := send(second)
			resume()
			select {
			case out := <-finished:
				require.Equal(t, http.StatusOK, out.Code, out.Body.String())
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			require.Equal(t, http.StatusConflict, conflict.Code, conflict.Body.String())
			require.Contains(t, conflict.Body.String(), `"ABORTED"`)
			require.EqualValues(t, 1, f.calls.Load())
			var expiry time.Time
			var deleted, released bool
			var logs, events int
			var balance float64
			require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT expire_time, deleted_at IS NOT NULL,
				mutation_token IS NULL AND mutation_lease_until IS NULL,
				(SELECT count(*) FROM usage_logs WHERE api_key_id=$2),
				(SELECT count(*) FROM usage_billing_events WHERE api_key_id=$2),
				(SELECT balance FROM users WHERE id=$3) FROM gemini_cached_contents WHERE id=$1`, record.ID, f.key.ID, f.UserID).
				Scan(&expiry, &deleted, &released, &logs, &events, &balance))
			require.True(t, released)
			require.Equal(t, first == http.MethodDelete, deleted)
			if deleted {
				require.True(t, expiry.Equal(record.ExpireTime))
				require.Zero(t, logs)
				require.Equal(t, 100.0, balance)
			} else {
				require.True(t, expiry.Equal(want))
				require.Equal(t, 1, logs)
				require.Equal(t, 95.5, balance)
			}
			require.Equal(t, logs, events)
			count, err := f.Redis.Exists(ctx, fmt.Sprintf("billing:inflight:{%d}", f.UserID), fmt.Sprintf("billing:inflight_amt:{%d}", f.UserID)).Result()
			require.NoError(t, err)
			require.Zero(t, count, "no wallet reservation survives a rejected or settled mutation")
		})
	}
}

func TestGatewaySaleCacheBoundSharedWalletHTTP(t *testing.T) {
	for _, tc := range []struct {
		name          string
		extra         time.Duration
		debit, budget float64
	}{{"same_size", time.Hour, 4.5, 9}, {"decimal_boundary", 80 * time.Second, .1, 4.6}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			arrived := make(chan struct{}, 1)
			pause, resume := context.WithCancel(ctx)
			defer resume()
			f := newSaleHTTPFixture(t, service.PlatformGemini, `{}`, func(r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/example") {
					arrived <- struct{}{}
					select {
					case <-pause.Done():
					case <-r.Context().Done():
					}
				}
			})
			peer := f.peer(nil)
			f.cfg.Billing.InflightReservation.TTLSeconds = 1
			failure := &saleRedisFailure{scopeOnly: true}
			f.Redis.AddHook(failure)
			first := f.seedGeminiCache()
			other := *first
			other.ID, other.PublicID, other.UpstreamName = 0, "other", "cachedContents/other"
			require.NoError(t, repository.NewGeminiCachedContentRepository(f.DB).Create(ctx, &other))
			f.exec("UPDATE users SET balance=$2::numeric-.00000001 WHERE id=$1", f.UserID, tc.budget)
			f.exec("UPDATE api_keys SET quota=$2 WHERE id=$1", f.key.ID, tc.budget)
			// An optimistic wallet cache must not fund a second concurrent mutation.
			require.NoError(t, repository.NewBillingCache(f.Redis).SetUserBalance(ctx, f.UserID, 100))
			patch := func(node *saleHTTPFixture, id string) *httptest.ResponseRecorder {
				extension := time.Hour
				if id == other.PublicID {
					extension = tc.extra
				}
				body := fmt.Sprintf(`{"expireTime":%q}`, first.ExpireTime.Add(extension).Format(time.RFC3339Nano))
				return node.send(ctx, http.MethodPatch, saleMainHost, "/v1beta/cachedContents/"+id+"?updateMask=expireTime", body, f.key.Key, nil)
			}
			finished := make(chan *httptest.ResponseRecorder, 1)
			go func() { finished <- patch(f, first.PublicID) }()
			select {
			case <-arrived:
			case out := <-finished:
				t.Fatalf("first mutation stopped before upstream: %d %s", out.Code, out.Body)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			var held float64
			require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT reserved_amount FROM personal_transfer_leases
		WHERE user_id=$1 AND funding_state='bounded'`, f.UserID).Scan(&held))
			require.Equal(t, 4.5, held)
			scope := fmt.Sprintf("billing:inflight_scope_amt:{apikey:%d}", f.key.ID)
			require.Equal(t, []string{"4.5"}, f.Redis.HVals(ctx, scope).Val())
			out := patch(peer, other.PublicID)
			require.Equal(t, http.StatusForbidden, out.Code, out.Body.String())
			require.EqualValues(t, 1, f.calls.Load())
			f.exec("UPDATE users SET balance=$2 WHERE id=$1", f.UserID, tc.budget)
			// Keep both Redis scopes alive beyond the initial TTL. Failure of just the
			// key scope must unwind the second SQL claim without touching the first.
			time.Sleep(1250 * time.Millisecond)
			require.Equal(t, []string{"4.5"}, f.Redis.HVals(ctx, scope).Val())
			wallet := fmt.Sprintf("billing:inflight_amt:{%d}", f.UserID)
			require.Equal(t, []string{"4.5"}, f.Redis.HVals(ctx, wallet).Val())
			failure.active.Store(true)
			out = patch(peer, other.PublicID)
			failure.active.Store(false)
			require.Equal(t, http.StatusServiceUnavailable, out.Code, out.Body.String())
			require.EqualValues(t, 1, f.calls.Load())
			require.Equal(t, []string{"4.5"}, f.Redis.HVals(ctx, scope).Val())
			out = patch(peer, other.PublicID)
			require.Equal(t, http.StatusOK, out.Code, out.Body.String())
			resume()
			select {
			case out = <-finished:
				require.Equal(t, http.StatusOK, out.Code, out.Body.String())
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			require.EqualValues(t, 2, f.calls.Load())
			require.Empty(t, f.Redis.HVals(ctx, scope).Val())
			require.Empty(t, f.Redis.HVals(ctx, wallet).Val())
			var settled bool
			require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance=0 AND
		NOT EXISTS (SELECT 1 FROM personal_transfer_leases WHERE user_id=$1) AND
		NOT EXISTS (SELECT 1 FROM gemini_cached_contents WHERE user_id=$1 AND mutation_token IS NOT NULL) AND
		(SELECT count(*)=2 AND SUM(actual_cost)=4.5+$3::numeric FROM usage_logs WHERE api_key_id=$2)
		FROM users WHERE id=$1`, f.UserID, f.key.ID, tc.debit).Scan(&settled))
			require.True(t, settled)
		})
	}
}

func TestGatewaySaleCacheBoundScopeHandoffHTTP(t *testing.T) {
	for _, mode := range []string{"before_send_expiry", "lost_after_send", "settled_between_reads"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			arrived, stopped := make(chan struct{}, 1), make(chan struct{}, 1)
			pause, resume := context.WithCancel(ctx)
			defer resume()
			f := newSaleHTTPFixture(t, service.PlatformGemini, `{}`, func(r *http.Request) {
				if mode == "before_send_expiry" || !strings.HasSuffix(r.URL.Path, "/example") {
					return
				}
				arrived <- struct{}{}
				select {
				case <-r.Context().Done():
					stopped <- struct{}{}
				case <-pause.Done():
				}
			})
			first := f.seedGeminiCache()
			other := *first
			other.ID, other.PublicID, other.UpstreamName = 0, "other", "cachedContents/other"
			require.NoError(t, repository.NewGeminiCachedContentRepository(f.DB).Create(ctx, &other))
			quota := 4.5
			if mode == "settled_between_reads" {
				quota = 9
			}
			f.cfg.Billing.InflightReservation.TTLSeconds = 1
			f.exec("UPDATE api_keys SET quota=$2 WHERE id=$1", f.key.ID, quota)
			patch := func(id string) *httptest.ResponseRecorder {
				body := fmt.Sprintf(`{"expireTime":%q}`, first.ExpireTime.Add(time.Hour).Format(time.RFC3339Nano))
				return f.send(ctx, http.MethodPatch, saleMainHost, "/v1beta/cachedContents/"+id+"?updateMask=expireTime", body, f.key.Key, nil)
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			var previous *httptest.ResponseRecorder
			hook := &saleRedisFailure{scopeOnly: true, afterScope: func() {
				if mode == "before_send_expiry" {
					time.Sleep(1200 * time.Millisecond)
					return
				}
				resume()
				select {
				case previous = <-done:
				case <-ctx.Done():
				}
			}}
			f.Redis.AddHook(hook)
			if mode == "before_send_expiry" {
				hook.active.Store(true)
				out := patch(first.PublicID)
				require.Equal(t, http.StatusServiceUnavailable, out.Code, out.Body.String())
				require.Zero(t, f.calls.Load())
				return
			}
			go func() { done <- patch(first.PublicID) }()
			select {
			case <-arrived:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if mode == "settled_between_reads" {
				hook.active.Store(true)
				out := patch(other.PublicID)
				require.NotNil(t, previous)
				require.Equal(t, http.StatusOK, previous.Code, previous.Body.String())
				require.Equal(t, http.StatusOK, out.Code, out.Body.String())
				require.EqualValues(t, 2, f.calls.Load())
				return
			}
			key := fmt.Sprintf("{apikey:%d}", f.key.ID)
			require.NoError(t, f.Redis.Del(ctx, "billing:inflight_scope:"+key, "billing:inflight_scope_amt:"+key).Err())
			select {
			case <-stopped:
			case <-time.After(3 * time.Second):
				t.Fatal("lost key scope did not cancel upstream")
			}
			select {
			case previous = <-done:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			require.NotEqual(t, http.StatusOK, previous.Code)
			out := patch(other.PublicID)
			require.Equal(t, http.StatusTooManyRequests, out.Code, out.Body.String())
			require.EqualValues(t, 1, f.calls.Load())
			var pending bool
			require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT mutation_token IS NOT NULL AND
				(SELECT count(*)=1 AND sum(reserved_amount)=4.5 FROM personal_transfer_leases WHERE user_id=$2) AND
				NOT EXISTS (SELECT 1 FROM usage_billing_events WHERE api_key_id=$3)
				FROM gemini_cached_contents WHERE id=$1`, first.ID, f.UserID, f.key.ID).Scan(&pending))
			require.True(t, pending)
		})
	}
}

func TestGatewaySaleCacheBoundBeforeSendHTTP(t *testing.T) {
	ctx := t.Context()
	f := newSaleHTTPFixture(t, service.PlatformGemini, `{}`, nil)
	record := f.seedGeminiCache()
	patch := func() *httptest.ResponseRecorder {
		return f.send(ctx, http.MethodPatch, saleMainHost, "/v1beta/cachedContents/replay?updateMask=expireTime",
			fmt.Sprintf(`{"expireTime":%q}`, record.ExpireTime.Add(time.Hour).Format(time.RFC3339Nano)), f.key.Key, nil)
	}
	assertIdle := func() {
		t.Helper()
		require.Zero(t, f.calls.Load())
		var idle bool
		require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT mutation_token IS NULL AND mutation_lease_until IS NULL AND
			NOT EXISTS (SELECT 1 FROM personal_transfer_leases WHERE user_id=$2) AND
			NOT EXISTS (SELECT 1 FROM usage_billing_events WHERE api_key_id=$3)
			FROM gemini_cached_contents WHERE id=$1`, record.ID, f.UserID, f.key.ID).Scan(&idle))
		require.True(t, idle)
	}
	// Wallet contention cannot consume the mutation lease and send a stale PATCH.
	lock, err := f.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = lock.Rollback() }()
	_, err = lock.ExecContext(ctx, `SELECT id FROM users WHERE id=$1 FOR UPDATE`, f.UserID)
	require.NoError(t, err)
	start := time.Now()
	require.GreaterOrEqual(t, patch().Code, 500)
	require.Less(t, time.Since(start), 10*time.Second)
	require.NoError(t, lock.Rollback())
	assertIdle()
	f.exec(`ALTER TABLE personal_transfer_leases ADD CONSTRAINT reject_bound CHECK(false) NOT VALID`)
	require.GreaterOrEqual(t, patch().Code, 500)
	assertIdle()
	f.exec(`ALTER TABLE personal_transfer_leases DROP CONSTRAINT reject_bound`)
	// A concurrent ordinary reservation may consume the balance after the SQL claim.
	wallet := repository.RequireFixtureType[service.InflightBalanceReservationCache](t, repository.NewBillingCache(f.Redis))
	ok, _, err := wallet.ReserveInflightBalance(ctx, f.UserID, "other", 96, 100, time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, http.StatusForbidden, patch().Code)
	assertIdle()
	require.NoError(t, wallet.ReleaseInflightBalance(ctx, f.UserID, "other"))
	// A Redis-only key charge is additive; a SQL shadow is not.
	f.exec("UPDATE api_keys SET quota=5 WHERE id=$1", f.key.ID)
	scopes := repository.RequireFixtureType[service.InflightScopeReservationCache](t, wallet)
	scope := fmt.Sprintf("apikey:%d", f.key.ID)
	_, err = scopes.ReserveInflightScope(ctx, scope, "ordinary", .50000001, time.Minute)
	require.NoError(t, err)
	require.Equal(t, http.StatusTooManyRequests, patch().Code)
	assertIdle()
	require.NoError(t, scopes.ReleaseInflightScope(ctx, scope, "ordinary"))
	f.cfg.Billing.InflightReservation.Enabled = false
	f.exec("UPDATE api_keys SET quota=0, rate_limit_5h=5, usage_5h=1, window_5h_start=now() WHERE id=$1", f.key.ID)
	require.Equal(t, http.StatusTooManyRequests, patch().Code)
	assertIdle()
	f.exec("UPDATE api_keys SET window_5h_start=now()-interval '6 hours' WHERE id=$1", f.key.ID)
	out := patch()
	require.Equal(t, http.StatusOK, out.Code, out.Body.String())
	require.EqualValues(t, 1, f.calls.Load())
	var usage float64
	require.NoError(t, f.DB.QueryRowContext(ctx, "SELECT usage_5h FROM api_keys WHERE id=$1", f.key.ID).Scan(&usage))
	require.Equal(t, 4.5, usage, "settlement must use the live window, not the cached unlimited key")
}

func TestGatewaySaleCacheRegionalRefusalHTTP(t *testing.T) {
	ctx := t.Context()
	f := newSaleHTTPFixture(t, service.PlatformGemini, `{}`, nil)
	record := f.seedGeminiCache()
	slots, err := repository.NewRegionalConcurrencyCache(repository.NewConcurrencyCache(f.Redis, 1, 60), repository.NewRegionalSlotAuthority(f.DB), nil)
	require.NoError(t, err)
	peer := f.peer(slots)
	path := "/v1beta/cachedContents/" + record.PublicID
	expiry := record.ExpireTime.Add(time.Hour)
	patch := func() *httptest.ResponseRecorder {
		return peer.send(ctx, http.MethodPatch, saleMainHost, path+"?updateMask=expireTime",
			fmt.Sprintf(`{"expireTime":%q}`, expiry.Format(time.RFC3339Nano)), f.key.Key, nil)
	}
	// This account can no longer admit independent requests. The route and key
	// are unchanged, so a rejected extension has already acquired its SQL hold.
	bind := func() {
		f.exec(`UPDATE accounts SET extra=extra || '{"upstream_pool_id":7,"upstream_pool_concurrency":2}'::jsonb WHERE id=$1`, f.accountID)
	}
	unbind := func() {
		f.exec(`UPDATE accounts SET extra=extra-'upstream_pool_id'-'upstream_pool_concurrency' WHERE id=$1`, f.accountID)
	}
	check := func(sent, bills int, reserved float64, wantExpiry time.Time) {
		t.Helper()
		require.EqualValues(t, sent, f.calls.Load())
		var consistent bool
		require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT deleted_at IS NULL AND expire_time=$2 AND
			(mutation_token IS NOT NULL)=($3::numeric>0) AND (mutation_lease_until IS NOT NULL)=($3::numeric>0) AND
			COALESCE((SELECT sum(reserved_amount) FROM personal_transfer_leases WHERE user_id=c.user_id),0)=$3 AND
			(SELECT balance FROM users WHERE id=c.user_id)=100-4.5*$4::int AND
			(SELECT count(*) FROM usage_billing_events WHERE api_key_id=c.api_key_id)=$4 AND
			(SELECT count(*) FROM usage_logs WHERE api_key_id=c.api_key_id)=$4 AND
			NOT EXISTS (SELECT 1 FROM regional_unlimited_account_requests WHERE account_id=c.account_id)
			FROM gemini_cached_contents c WHERE id=$1`, record.ID, wantExpiry, reserved, bills).Scan(&consistent))
		require.True(t, consistent)
	}
	bind()
	refused := func(r *httptest.ResponseRecorder) {
		t.Helper()
		require.Equal(t, http.StatusServiceUnavailable, r.Code, r.Body.String())
		require.Contains(t, r.Body.String(), "UNAVAILABLE")
		check(0, 0, 0, record.ExpireTime)
	}
	refused(patch())
	refused(peer.send(ctx, http.MethodDelete, saleMainHost, path, "", f.key.Key, nil))
	unbind()
	// A PATCH reached the provider but failed to commit locally. Refusing its
	// recovery must keep the existing hold, unlike a brand new unsent PATCH.
	f.exec(`ALTER TABLE usage_billing_events ADD CONSTRAINT reject_patch CHECK(false) NOT VALID`)
	reply := patch()
	f.exec(`ALTER TABLE usage_billing_events DROP CONSTRAINT reject_patch`)
	require.Equal(t, http.StatusInternalServerError, reply.Code, reply.Body.String())
	check(1, 0, 4.5, record.ExpireTime)
	expire := func() {
		f.exec(`UPDATE gemini_cached_contents SET mutation_lease_until=NOW()-INTERVAL '1 second' WHERE id=$1`, record.ID)
	}
	bind()
	expire()
	reply = patch()
	require.Equal(t, http.StatusConflict, reply.Code, reply.Body.String())
	require.Contains(t, reply.Body.String(), "ABORTED")
	check(1, 0, 4.5, record.ExpireTime)
	unbind()
	expire()
	reply = patch()
	require.Equal(t, http.StatusOK, reply.Code, reply.Body.String())
	check(3, 1, 0, expiry) // original, restore, one billable extension
}

func TestGatewaySaleCacheBoundRecoveryHTTP(t *testing.T) {
	ctx := t.Context()
	f := newSaleHTTPFixture(t, service.PlatformGemini, `{}`, nil)
	record := f.seedGeminiCache()
	path := "/v1beta/cachedContents/" + record.PublicID + "?updateMask=expireTime"
	body := fmt.Sprintf(`{"expireTime":%q}`, record.ExpireTime.Add(time.Hour).Format(time.RFC3339Nano))
	patch := func() *httptest.ResponseRecorder {
		return f.send(ctx, http.MethodPatch, saleMainHost, path, body, f.key.Key, nil)
	}
	f.exec(`ALTER TABLE usage_billing_events ADD CONSTRAINT reject_patch CHECK(false) NOT VALID`)
	out := patch()
	require.Equal(t, http.StatusInternalServerError, out.Code, out.Body.String())
	require.EqualValues(t, 1, f.calls.Load())
	f.exec(`ALTER TABLE usage_billing_events DROP CONSTRAINT reject_patch`)
	var held float64
	var pending bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT mutation_token IS NOT NULL,
       COALESCE((SELECT SUM(reserved_amount) FROM personal_transfer_leases WHERE user_id=$2 AND funding_state='bounded'),0)
       FROM gemini_cached_contents WHERE id=$1`, record.ID, f.UserID).Scan(&pending, &held))
	require.True(t, pending)
	require.Equal(t, 4.5, held, "the bound must survive a failed local write after the provider accepted PATCH")
	// After the Redis reservation is gone, an ordinary request must not
	// spend the gross cached balance through the recovery exception.
	ordinary := f.send(ctx, http.MethodPost, saleMainHost, "/v1beta/models/gemini-2.5-pro:generateContent", saleGeminiBody, f.key.Key, nil)
	require.Equal(t, http.StatusServiceUnavailable, ordinary.Code, ordinary.Body.String())
	require.Equal(t, http.StatusConflict, patch().Code)
	require.EqualValues(t, 1, f.calls.Load())
	var former string
	require.NoError(t, f.DB.QueryRowContext(ctx, `UPDATE gemini_cached_contents SET mutation_lease_until=NOW()-INTERVAL '1 second' WHERE id=$1 RETURNING mutation_token`, record.ID).Scan(&former))
	cache := repository.NewGeminiCachedContentRepository(f.DB)
	_, owner, err := cache.TakeOverStaleMutation(ctx, record.ID, "newowner", time.Minute)
	require.NoError(t, err)
	require.NotEmpty(t, owner)
	require.NotEqual(t, former, owner)
	require.NoError(t, cache.ReleaseMutation(ctx, record.ID, former))
	require.ErrorIs(t, cache.CommitMutation(ctx, record.ID, former, record.ExpireTime), service.ErrGeminiCachedContentMutationConflict)
	require.ErrorIs(t, cache.DeleteMutation(ctx, record.ID, former), service.ErrGeminiCachedContentMutationConflict)
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT reserved_amount FROM personal_transfer_leases WHERE user_id=$1`, f.UserID).Scan(&held))
	require.Equal(t, 4.5, held)
	f.exec(`UPDATE gemini_cached_contents SET mutation_lease_until=NOW()-INTERVAL '1 second' WHERE id=$1`, record.ID)
	out = patch()
	require.Equal(t, http.StatusOK, out.Code, out.Body.String())
	require.EqualValues(t, 3, f.calls.Load(), "restore baseline once, then perform the new extension")
	var settled bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT mutation_token IS NULL AND expire_time=$3 AND
        NOT EXISTS (SELECT 1 FROM personal_transfer_leases WHERE user_id=$2) AND
        (SELECT balance FROM users WHERE id=$2)=95.5 AND
        (SELECT count(*) FROM usage_billing_events WHERE api_key_id=$4)=1 AND
        (SELECT count(*) FROM usage_logs WHERE api_key_id=$4)=1 FROM gemini_cached_contents WHERE id=$1`, record.ID, f.UserID, record.ExpireTime.Add(time.Hour), f.key.ID).Scan(&settled))
	require.True(t, settled)
}

// The provider received the original PATCH before recovery. Only the response
// is delayed; a provider that executes an old command out of order is a separate case.
func TestGatewaySaleCacheBoundLateResponseHTTP(t *testing.T) {
	for _, when := range []string{"during_replacement", "after_replacement", "after_delete"} {
		t.Run(when, func(t *testing.T) {
			var requests sync.WaitGroup
			defer requests.Wait()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			original, releaseOriginal := context.WithCancel(ctx)
			defer releaseOriginal()
			replacement, releaseReplacement := context.WithCancel(ctx)
			defer releaseReplacement()
			first, third := make(chan struct{}), make(chan struct{})
			deleting := when == "after_delete"
			var sends atomic.Int32
			f := newSaleHTTPFixture(t, service.PlatformGemini, `{}`, func(r *http.Request) {
				n := sends.Add(1)
				want := http.MethodPatch
				if n == 3 && deleting {
					want = http.MethodDelete
				}
				if r.Method != want || !strings.HasSuffix(r.URL.Path, "/cachedContents/example") {
					t.Errorf("unexpected upstream call #%d: %s %s", n, r.Method, r.URL.Path)
				}
				switch n {
				case 1:
					close(first)
					<-original.Done()
				case 3: // second call restores the original expiry
					close(third)
					<-replacement.Done()
				}
			})
			peer := f.peer(nil)
			record := f.seedGeminiCache()
			f.exec(`UPDATE api_keys SET quota=9 WHERE id=$1`, f.key.ID)
			path := "/v1beta/cachedContents/" + record.PublicID
			patch := func(node *saleHTTPFixture, extra time.Duration) *httptest.ResponseRecorder {
				body := fmt.Sprintf(`{"expireTime":%q}`, record.ExpireTime.Add(extra).Format(time.RFC3339Nano))
				return node.send(ctx, http.MethodPatch, saleMainHost, path+"?updateMask=expireTime", body, f.key.Key, nil)
			}
			await := func(result <-chan *httptest.ResponseRecorder, status int) {
				t.Helper()
				select {
				case out := <-result:
					require.Equal(t, status, out.Code, out.Body.String())
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			old, current := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
			requests.Go(func() { old <- patch(f, time.Hour) })
			select {
			case <-first:
			case out := <-old:
				t.Fatalf("original stopped before upstream: %d %s", out.Code, out.Body)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			f.exec(`UPDATE gemini_cached_contents SET mutation_lease_until=now()-interval '1 second' WHERE id=$1`, record.ID)
			requests.Go(func() {
				if deleting {
					current <- peer.send(ctx, http.MethodDelete, saleMainHost, path, "", f.key.Key, nil)
				} else {
					current <- patch(peer, 30*time.Minute)
				}
			})
			select {
			case <-third:
			case out := <-current:
				t.Fatalf("replacement stopped before upstream: %d %s", out.Code, out.Body)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			wallet, scope := fmt.Sprintf("{%d}", f.UserID), fmt.Sprintf("{apikey:%d}", f.key.ID)
			if when == "during_replacement" {
				releaseOriginal()
				await(old, http.StatusConflict)
				var held bool
				require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT mutation_token IS NOT NULL AND
					(SELECT count(*)=1 AND sum(reserved_amount)=2.25 FROM personal_transfer_leases WHERE user_id=$2) AND
					NOT EXISTS (SELECT 1 FROM usage_billing_events WHERE api_key_id=$3)
					FROM gemini_cached_contents WHERE id=$1`, record.ID, f.UserID, f.key.ID).Scan(&held))
				require.True(t, held)
				for _, key := range []string{"billing:inflight_amt:" + wallet, "billing:inflight_scope_amt:" + scope} {
					amounts, err := f.Redis.HVals(ctx, key).Result()
					require.NoError(t, err)
					require.Equal(t, []string{"2.25"}, amounts, key)
				}
			}
			releaseReplacement()
			await(current, http.StatusOK)
			if when != "during_replacement" {
				releaseOriginal()
				await(old, http.StatusConflict)
			}
			require.EqualValues(t, 3, f.calls.Load())
			wantExpiry, debit, bills := record.ExpireTime.Add(30*time.Minute), 2.25, 1
			if deleting {
				wantExpiry, debit, bills = record.ExpireTime, 0, 0
			}
			var settled bool
			require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT mutation_token IS NULL AND mutation_lease_until IS NULL
				AND (deleted_at IS NOT NULL)=$4 AND expire_time=$5
				AND NOT EXISTS (SELECT 1 FROM personal_transfer_leases WHERE user_id=$2)
				AND (SELECT balance FROM users WHERE id=$2)=100-$6::numeric
				AND (SELECT quota_used FROM api_keys WHERE id=$3)=$6
				AND (SELECT count(*) FROM usage_billing_events WHERE api_key_id=$3)=$7
				AND (SELECT count(*) FROM usage_logs WHERE api_key_id=$3)=$7
				AND (SELECT count(*)=$7 AND COALESCE(sum(wallet_debit),0)=$6 FROM usage_billing_quotes WHERE api_key_id=$3)
				FROM gemini_cached_contents WHERE id=$1`, record.ID, f.UserID, f.key.ID, deleting, wantExpiry, debit, bills).Scan(&settled))
			require.True(t, settled)
			left, err := f.Redis.Exists(ctx, "billing:inflight:"+wallet, "billing:inflight_amt:"+wallet,
				"billing:inflight_scope:"+scope, "billing:inflight_scope_amt:"+scope).Result()
			require.NoError(t, err)
			require.Zero(t, left)
		})
	}
}

func TestGatewaySaleCacheDeleteCommitRecoveryHTTP(t *testing.T) {
	ctx := t.Context()
	var patches atomic.Int32
	f := newSaleHTTPFixture(t, service.PlatformGemini, `{}`, func(r *http.Request) {
		if r.Method == http.MethodPatch {
			patches.Add(1)
		}
	})
	record := f.seedGeminiCache()
	path := "/v1beta/cachedContents/" + record.PublicID
	f.exec(`ALTER TABLE gemini_cached_contents ADD CONSTRAINT reject_soft_delete CHECK (deleted_at IS NULL) NOT VALID`)
	out := f.send(ctx, http.MethodDelete, saleMainHost, path, "", f.key.Key, nil)
	require.Equal(t, http.StatusInternalServerError, out.Code, out.Body.String())
	f.exec(`ALTER TABLE gemini_cached_contents DROP CONSTRAINT reject_soft_delete`)
	patch := func() *httptest.ResponseRecorder {
		return f.send(ctx, http.MethodPatch, saleMainHost, path+"?updateMask=ttl", `{"ttl":"7200s"}`, f.key.Key, nil)
	}
	require.Equal(t, http.StatusConflict, patch().Code)
	require.EqualValues(t, 1, f.calls.Load())
	f.exec(`UPDATE gemini_cached_contents SET mutation_lease_until=NOW()-INTERVAL '1 second' WHERE id=$1`, record.ID)
	// The next PATCH must finish the previous DELETE, not restore its TTL or charge for an extension.
	require.Equal(t, http.StatusForbidden, patch().Code)
	require.Equal(t, http.StatusForbidden, patch().Code)
	require.EqualValues(t, 2, f.calls.Load())
	require.Zero(t, patches.Load())
	var done bool
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL AND mutation_token IS NULL AND mutation_lease_until IS NULL
		AND NOT EXISTS (SELECT 1 FROM usage_billing_events WHERE api_key_id=$2)
		AND NOT EXISTS (SELECT 1 FROM usage_logs WHERE api_key_id=$2)
		AND (SELECT balance FROM users WHERE id=$3)=100 FROM gemini_cached_contents WHERE id=$1`, record.ID, f.key.ID, f.UserID).Scan(&done))
	require.True(t, done)
}

func TestGatewaySaleAgentHTTP(t *testing.T) {
	ctx := t.Context()
	arrived := make(chan struct{}, 8)
	release := make(chan struct{})
	f := newSaleHTTPFixture(t, service.PlatformOpenAI, teamFundingOpenAIResponse, func(r *http.Request) {
		arrived <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	baseRate := 2.0
	require.NoError(t, f.rates.SyncUserGroupRates(ctx, f.UserID, map[int64]*float64{f.group.ID: &baseRate}))
	key, err := f.keySvc.GetByKey(ctx, f.key.Key)
	require.NoError(t, err)
	require.Nil(t, key.AgentPricing)
	post := func(c context.Context) *httptest.ResponseRecorder {
		return f.send(c, http.MethodPost, saleMainHost, "/responses", saleResponsesBody, f.key.Key, nil)
	}

	// Enable the sale behind a warm auth cache and a stale (higher) wallet cache.
	f.setting("agent_reseller_enabled", "true")
	f.exec("UPDATE users SET balance=.02 WHERE id=$1", f.UserID)
	require.NoError(t, repository.NewBillingCache(f.Redis).SetUserBalance(ctx, f.UserID, 100))
	w := post(ctx)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Zero(t, f.calls.Load(), "even the first request needs the full uncapped sale estimate")
	// A verified deposit may finish between the eligibility check and the
	// Redis reservation. No sale may be dispatched against the old balance.
	transfer := fmt.Sprintf("billing:transfer:{%d}", f.UserID)
	f.exec("UPDATE users SET balance=.04 WHERE id=$1", f.UserID)
	require.NoError(t, f.Redis.Set(ctx, transfer, "deposit", 5*time.Second).Err())
	hook := &depositPollHook{afterReserve: func() {
		f.exec("UPDATE users SET balance=.02 WHERE id=$1", f.UserID)
		require.NoError(t, f.Redis.Del(ctx, transfer).Err())
	}}
	f.Redis.AddHook(hook)
	w = post(ctx)
	require.Nil(t, hook.afterReserve)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Zero(t, f.calls.Load())
	f.exec("UPDATE users SET balance=.04 WHERE id=$1", f.UserID)
	// A personal debit can be staged while a sale is waiting to register.
	// The second SQL read must see it even before it reaches a pending stripe.
	require.NoError(t, f.Redis.Set(ctx, transfer, "deposit", 5*time.Second).Err())
	hook.afterReserve = func() {
		f.exec(`INSERT INTO usage_billing_events(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at)
 VALUES ('before-sale',-1,'test',1,jsonb_build_object('command',jsonb_build_object('UserID',$1::bigint,'BalanceCost',.02)),now())`, f.UserID)
		require.NoError(t, f.Redis.Del(ctx, transfer).Err())
	}
	w = post(ctx)
	require.Nil(t, hook.afterReserve)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Zero(t, f.calls.Load())
	f.exec(`UPDATE usage_billing_events SET state='complete' WHERE request_id='before-sale'`)
	f.exec("UPDATE api_keys SET quota=.02 WHERE id=$1", f.key.ID)
	w = post(ctx)
	require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
	require.Zero(t, f.calls.Load(), "the live Key quota sees the sale estimate, not the cached unlimited quota")
	f.exec("UPDATE api_keys SET quota=.04,rate_limit_5h=1 WHERE id=$1", f.key.ID)

	walletKey := fmt.Sprintf("billing:inflight_amt:{%d}", f.UserID)
	limitKey := fmt.Sprintf("billing:inflight_scope_amt:{apikey:%d}", f.key.ID)
	walletIndex := fmt.Sprintf("billing:inflight:{%d}", f.UserID)
	limitIndex := fmt.Sprintf("billing:inflight_scope:{apikey:%d}", f.key.ID)
	for _, index := range []string{walletIndex, limitIndex} {
		hook.loseReservationFor = index
		attempt, stop := context.WithTimeout(ctx, 4*time.Second)
		w = post(attempt)
		stop()
		require.Empty(t, hook.loseReservationFor)
		require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
		require.Zero(t, f.calls.Load())
		count, err := f.Redis.Exists(ctx, walletIndex, walletKey, limitIndex, limitKey).Result()
		require.NoError(t, err)
		require.Zero(t, count, "lost reply for %s", index)
	}

	// Platform receives purchase revenue, not retail revenue. A dispatched
	// account at .75 would look profitable at the .0182 retail basis.
	f.exec("UPDATE groups SET profit_control_enabled=true,profit_min_margin=.15 WHERE id=$1", f.group.ID)
	f.exec("UPDATE agent_group_rates SET purchase_multiplier=.25 WHERE agent_user_id=$1", f.agentID)
	w = post(ctx)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Zero(t, f.calls.Load())
	f.exec("UPDATE agent_group_rates SET purchase_multiplier=.5 WHERE agent_user_id=$1", f.agentID)
	f.exec(`CREATE FUNCTION sale_http_fault() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'isolated sale usage write failure'; END; $$;
		CREATE TRIGGER sale_http_fault BEFORE INSERT ON usage_logs FOR EACH ROW EXECUTE FUNCTION sale_http_fault()`)

	requestCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	finished := make(chan *httptest.ResponseRecorder, 1)
	go func() { finished <- post(requestCtx) }()
	select {
	case <-arrived:
	case out := <-finished:
		t.Fatalf("admitted request did not reach loopback: %d %s", out.Code, out.Body)
	case <-requestCtx.Done():
		t.Fatal("timed out waiting for admitted request")
	}
	holds, err := f.Redis.HVals(ctx, walletKey).Result()
	require.NoError(t, err)
	require.Len(t, holds, 1)
	held, err := strconv.ParseFloat(holds[0], 64)
	require.NoError(t, err)
	require.Greater(t, held, .02)
	require.Less(t, held, .04)
	keyHolds, err := f.Redis.HVals(ctx, limitKey).Result()
	require.NoError(t, err)
	require.Equal(t, holds, keyHolds)
	w = post(ctx)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	f.exec("UPDATE users SET balance=.2 WHERE id=$1", f.UserID)
	w = post(ctx)
	require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
	require.EqualValues(t, 1, f.calls.Load(), "both contended wallet and Key were rejected before sending")

	// Change both components after the request has already gone upstream.
	f.exec("UPDATE agent_group_rates SET sell_multiplier=4 WHERE agent_user_id=$1", f.agentID)
	f.exec("UPDATE api_keys SET quota=1 WHERE id=$1", f.key.ID)
	nextRate := 3.0
	require.NoError(t, f.rates.SyncUserGroupRates(ctx, f.UserID, map[int64]*float64{f.group.ID: &nextRate}))
	close(release)
	released = true
	select {
	case w = <-finished:
	case <-requestCtx.Done():
		t.Fatal("message did not finish")
	}
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "local ok")
	id := w.Header().Get(service.ProviderUsageIDHeader)
	require.NotEmpty(t, id)
	var state string
	var version, logs, commissions, quoted, queued int
	var balance float64
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT state,schema_version,(SELECT count(*) FROM usage_logs),
		(SELECT count(*) FROM agent_usage_settlements),(SELECT count(*) FROM usage_billing_quotes),
		(SELECT count(*) FROM billing_balance_pending),(SELECT balance FROM users WHERE id=$3)
		FROM usage_billing_events WHERE request_id=$1 AND api_key_id=$2`, id, f.key.ID, f.UserID).
		Scan(&state, &version, &logs, &commissions, &quoted, &queued, &balance))
	require.Equal(t, "pending", state)
	require.Equal(t, []int{2, 0, 0, 0, 0}, []int{version, logs, commissions, quoted, queued})
	require.Equal(t, .2, balance)
	var durableHolds int
	require.NoError(t, f.DB.QueryRowContext(ctx, "SELECT count(*) FROM personal_transfer_leases WHERE user_id=$1", f.UserID).Scan(&durableHolds))
	require.Equal(t, 1, durableHolds)
	reader := repository.RequireFixtureType[interface {
		ReadPersonalFundingBalance(context.Context, int64) (float64, error)
	}](t, f.keys)
	_, err = reader.ReadPersonalFundingBalance(ctx, f.UserID)
	require.ErrorIs(t, err, service.ErrGatewaySaleUnavailable, "a request authenticated before staging must recheck the fence at reservation")
	// Redis has released the completed handler's estimates. The durable,
	// unsettled sale must still fence both this Key and other Keys of the wallet.
	w = post(ctx)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.EqualValues(t, 1, f.calls.Load(), "pending sale cannot spend its unpaid wallet or Key quota again")
	secondKey := &service.APIKey{UserID: f.UserID, GroupID: &f.group.ID, Key: "sk-sale-second-key", Name: "same wallet", Status: service.StatusActive}
	require.NoError(t, f.keys.Create(ctx, secondKey))
	w = f.send(ctx, http.MethodPost, saleMainHost, "/responses", saleResponsesBody, secondKey.Key, nil)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.EqualValues(t, 1, f.calls.Load(), "another Key cannot spend the same unpaid wallet")
	f.setting("agent_reseller_enabled", "false")
	w = post(ctx)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.EqualValues(t, 1, f.calls.Load(), "disabling resale must not bypass its unpaid debit")
	f.setting("agent_reseller_enabled", "true")
	f.exec("DROP TRIGGER sale_http_fault ON usage_logs")
	recovery := repository.RequireFixtureType[service.DurableUsageBillingRepository](t, repository.NewUsageBillingRepository(f.Client, f.DB))
	event := service.UsageBillingEventKey{RequestID: id, APIKeyID: f.key.ID}
	for i := range 2 {
		got, err := recovery.ApplyStagedUsageBilling(ctx, event)
		require.NoError(t, err)
		require.True(t, got.Settled)
		require.Equal(t, i == 0, got.Result.Applied)
		require.NotNil(t, got.Result.NewBalance)
		require.Equal(t, .1818, *got.Result.NewBalance)
	}
	f.checkCharge(id, f.group.ID, f.agentID, 0, .0091, .0182, .00455)
	require.NoError(t, f.DB.QueryRowContext(ctx, "SELECT count(*) FROM personal_transfer_leases WHERE user_id=$1", f.UserID).Scan(&durableHolds))
	require.Zero(t, durableHolds)
	// Restaging a settled receipt must not create a new wallet fence.
	got, err := recovery.ApplyStagedUsageBilling(ctx, event)
	require.NoError(t, err)
	require.NoError(t, recovery.StageUsageBilling(ctx, &got.Event.Command, &got.Event.Usage))
	require.NoError(t, f.DB.QueryRowContext(ctx, "SELECT count(*) FROM personal_transfer_leases WHERE user_id=$1", f.UserID).Scan(&durableHolds))
	require.Zero(t, durableHolds)
	w = post(ctx)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	f.checkCharge(w.Header().Get(service.ProviderUsageIDHeader), f.group.ID, f.agentID, 0, .01365, .0546, .006825)
	walletMembers, err := f.Redis.HLen(ctx, walletKey).Result()
	require.NoError(t, err)
	keyMembers, err := f.Redis.HLen(ctx, limitKey).Result()
	require.NoError(t, err)
	require.Zero(t, walletMembers)
	require.Zero(t, keyMembers)
	key, err = f.keySvc.GetByKey(ctx, f.key.Key)
	require.NoError(t, err)
	require.Nil(t, key.AgentPricing, "funding terms are not written to the shared auth snapshot")

	f.setting("agent_reseller_enabled", "false")
	w = post(ctx)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM usage_billing_events WHERE request_id=$1 AND api_key_id=$2`, w.Header().Get(service.ProviderUsageIDHeader), f.key.ID).Scan(&logs))
	require.Zero(t, logs, "ordinary personal requests still use direct ApplyUsage")
	// A former main-site agent may retain its historical grant and rates.
	site := f.site(f.UserID, "former-agent.test.invalid")
	f.exec("UPDATE users SET subsite_id=$1 WHERE id=$2", site, f.agentID)
	f.setting("agent_reseller_enabled", "true")
	w = post(ctx)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT count(*) FROM agent_usage_settlements WHERE request_id=$1 AND api_key_id=$2`, w.Header().Get(service.ProviderUsageIDHeader), f.key.ID).Scan(&commissions))
	require.Zero(t, commissions, "a subsite member may not earn new main-site commissions")
	t.Logf("1 in-flight reservation %.8f, 1 frozen debit .0182 after replay, then .0546 at the new sale; ordinary request used direct settlement", held)
}

func TestGatewaySaleMultiGroupHTTP(t *testing.T) {
	ctx := t.Context()
	f := newSaleHTTPFixture(t, service.PlatformOpenAI, teamFundingOpenAIResponse, nil)
	f.setting("agent_reseller_enabled", "true")
	f.exec("UPDATE groups SET rate_multiplier=.1 WHERE id=$1", f.group.ID)
	f.exec("UPDATE agent_group_rates SET sell_multiplier=10 WHERE agent_user_id=$1", f.agentID)
	second := &service.Group{Name: "second-sale", Platform: service.PlatformOpenAI, Status: service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: .8}
	require.NoError(t, f.groups.Create(ctx, second))
	f.key.GroupIDs = []int64{f.group.ID, second.ID}
	require.NoError(t, f.keys.Update(ctx, f.key, service.APIKeyUpdateFields{GroupID: true}))
	f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", f.accountID, second.ID)
	f.exec("INSERT INTO agent_group_rates(agent_user_id,group_id,purchase_multiplier,sell_multiplier) VALUES($1,$2,.25,.5)", f.agentID, second.ID)
	_, err := f.keySvc.GetByKey(ctx, f.key.Key)
	require.NoError(t, err)
	post := func(host string, selected int64) *httptest.ResponseRecorder {
		var headers map[string]string
		if selected != 0 {
			headers = map[string]string{service.APIKeyGroupHeader: strconv.FormatInt(selected, 10)}
		}
		return f.send(ctx, http.MethodPost, host, "/responses", saleResponsesBody, f.key.Key, headers)
	}
	// Raw group .1 is cheaper than .8, but its resale price 1 is greater than
	// .4. Real routing must compare the admitted customer price.
	w := post(saleMainHost, 0)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	f.checkCharge(w.Header().Get(service.ProviderUsageIDHeader), second.ID, f.agentID, 0, .00364, .00182, .00091)
	w = post(saleMainHost, f.group.ID)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	f.checkCharge(w.Header().Get(service.ProviderUsageIDHeader), f.group.ID, f.agentID, 0, .000455, .00455, .0002275)
	// A selected sale cannot fall back into another group's funds or catalog.
	f.exec("UPDATE groups SET fallback_group_id=$1 WHERE id=$2", second.ID, f.group.ID)
	f.exec("DELETE FROM account_groups WHERE account_id=$1 AND group_id=$2", f.accountID, f.group.ID)
	before := f.calls.Load()
	w = post(saleMainHost, f.group.ID)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Equal(t, before, f.calls.Load())
	f.exec("INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", f.accountID, f.group.ID)
	// Removing a secondary binding behind a warm credential cache is live.
	f.exec("DELETE FROM api_key_groups WHERE api_key_id=$1 AND group_id=$2", f.key.ID, second.ID)
	w = post(saleMainHost, second.ID)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Equal(t, before, f.calls.Load())
	w = post(saleMainHost, 0)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	f.checkCharge(w.Header().Get(service.ProviderUsageIDHeader), f.group.ID, f.agentID, 0, .000455, .00455, .0002275)
	f.exec("INSERT INTO api_key_groups(api_key_id,group_id) VALUES($1,$2)", f.key.ID, second.ID)

	site := f.site(f.agentID, saleSiteHost)
	f.setting("subsites_enabled", "true")
	f.exec("UPDATE users SET subsite_id=$1 WHERE id=$2", site, f.UserID)
	w = post(saleSiteHost, 0)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	f.checkCharge(w.Header().Get(service.ProviderUsageIDHeader), f.group.ID, f.agentID, site, .000455, .001365, .000273)
	before = f.calls.Load()
	w = post(saleSiteHost, second.ID)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Equal(t, before, f.calls.Load(), "a bound group without site pricing cannot fall back to an agent price")
	f.exec("INSERT INTO subsite_groups(subsite_id,group_id,purchase_multiplier,sell_multiplier) VALUES($1,$2,.1,.2)", site, second.ID)
	w = post(saleSiteHost, 0)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	f.checkCharge(w.Header().Get(service.ProviderUsageIDHeader), second.ID, f.agentID, site, .00364, .000728, .000364)
}

func TestGatewaySaleUnpricedAndFreeHTTP(t *testing.T) {
	ctx := t.Context()
	f := newSaleHTTPFixture(t, service.PlatformOpenAI, teamFundingOpenAIResponse, nil)
	f.setting("agent_reseller_enabled", "true")
	f.exec("UPDATE groups SET rate_multiplier=0 WHERE id=$1", f.group.ID)
	w := f.send(ctx, http.MethodPost, saleMainHost, "/responses",
		`{"model":"sale-unpriced-fixture","input":"hello","max_output_tokens":10}`, f.key.Key, nil)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Zero(t, f.calls.Load(), "zero customer multiplier does not turn an unknown quote into a known free one")
	w = f.send(ctx, http.MethodPost, saleMainHost, "/responses", saleResponsesBody, f.key.Key, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var balance, actual, quota float64
	var events, commissions, leases int
	require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT u.balance,k.quota_used,l.actual_cost,
		(SELECT count(*) FROM usage_billing_events),(SELECT count(*) FROM agent_usage_settlements),
		(SELECT count(*) FROM personal_transfer_leases) FROM users u JOIN api_keys k ON k.user_id=u.id
		JOIN usage_logs l ON l.api_key_id=k.id WHERE u.id=$1 AND k.id=$2`, f.UserID, f.key.ID).
		Scan(&balance, &quota, &actual, &events, &commissions, &leases))
	require.Equal(t, []float64{100, 0, 0}, []float64{balance, quota, actual})
	require.Equal(t, []int{1, 0, 0}, []int{events, commissions, leases})
	f.cfg.Billing.InflightReservation.Enabled = false
	w = f.send(ctx, http.MethodPost, saleMainHost, "/responses", saleResponsesBody, f.key.Key, nil)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.EqualValues(t, 1, f.calls.Load(), "scoped funding requires reservations even for a known free quote")
	f.cfg.Billing.InflightReservation.Enabled = true
	failure := &saleRedisFailure{}
	f.Redis.AddHook(failure)
	failure.active.Store(true)
	defer failure.active.Store(false)
	w = f.send(ctx, http.MethodPost, saleMainHost, "/responses", saleResponsesBody, f.key.Key, nil)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.EqualValues(t, 1, f.calls.Load(), "Redis outage must not turn strict admission into personal fail-open")
}

func TestGatewaySaleLeaseRenewalAndLossHTTP(t *testing.T) {
	for _, scope := range []string{"wallet", "key"} {
		t.Run(scope, func(t *testing.T) {
			ctx := t.Context()
			arrived, canceled := make(chan struct{}, 1), make(chan struct{}, 1)
			stopUpstream := make(chan struct{})
			f := newSaleHTTPFixture(t, service.PlatformOpenAI, teamFundingOpenAIResponse, func(r *http.Request) {
				arrived <- struct{}{}
				select {
				case <-r.Context().Done():
					canceled <- struct{}{}
				case <-stopUpstream:
				}
			})
			t.Cleanup(func() { close(stopUpstream) })
			f.setting("agent_reseller_enabled", "true")
			f.exec("UPDATE api_keys SET quota=100 WHERE id=$1", f.key.ID)
			requestCtx, stop := context.WithTimeout(ctx, 12*time.Second)
			defer stop()
			finished := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				finished <- f.send(requestCtx, http.MethodPost, saleMainHost, "/responses", saleResponsesBody, f.key.Key, nil)
			}()
			select {
			case <-arrived:
			case out := <-finished:
				t.Fatalf("funded request did not reach loopback: %d %s", out.Code, out.Body)
			case <-requestCtx.Done():
				t.Fatal("timed out waiting for upstream")
			}
			walletIndex := fmt.Sprintf("billing:inflight:{%d}", f.UserID)
			walletHash := fmt.Sprintf("billing:inflight_amt:{%d}", f.UserID)
			keyIndex := fmt.Sprintf("billing:inflight_scope:{apikey:%d}", f.key.ID)
			keyHash := fmt.Sprintf("billing:inflight_scope_amt:{apikey:%d}", f.key.ID)
			// A real long request must retain both scopes beyond the configured
			// 3-second TTL before a lost member is tested.
			select {
			case <-time.After(3200 * time.Millisecond):
			case <-requestCtx.Done():
				t.Fatal("request expired before the renewal check")
			}
			for _, index := range []string{walletIndex, keyIndex} {
				ttl, err := f.Redis.PTTL(ctx, index).Result()
				require.NoError(t, err)
				require.Greater(t, ttl, time.Duration(0), "both live reservations must have renewed")
			}
			index, hash := walletIndex, walletHash
			if scope == "key" {
				index, hash = keyIndex, keyHash
			}
			require.NoError(t, f.Redis.Del(ctx, index, hash).Err())
			select {
			case <-canceled:
			case <-time.After(3 * time.Second):
				t.Fatal("lost funded reservation did not cancel the actual upstream request")
			}
			select {
			case out := <-finished:
				require.NotContains(t, out.Body.String(), "local ok")
			case <-requestCtx.Done():
				t.Fatal("canceled upstream left the gateway handler running")
			}
			require.EqualValues(t, 1, f.calls.Load(), "lease loss must not resubmit upstream")
			var balance float64
			var logs, events, leases int
			require.NoError(t, f.DB.QueryRowContext(ctx, `SELECT balance,(SELECT count(*) FROM usage_logs),
				(SELECT count(*) FROM usage_billing_events),(SELECT count(*) FROM personal_transfer_leases)
				FROM users WHERE id=$1`, f.UserID).Scan(&balance, &logs, &events, &leases))
			require.Equal(t, 100.0, balance)
			require.Equal(t, []int{0, 0, 0}, []int{logs, events, leases}, "no unobserved usage may be invented")
			for _, hash := range []string{walletHash, keyHash} {
				n, err := f.Redis.HLen(ctx, hash).Result()
				require.NoError(t, err)
				require.Zero(t, n)
			}
		})
	}
}

func TestGatewaySaleSubsiteHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, platform, path, payload, reply string
		base                                 float64
	}{
		{"messages", service.PlatformAnthropic, "/v1/messages", saleMessagesBody, teamFundingMessagesJSON, .006},
		{"gemini-stream", service.PlatformGemini, "/v1beta/models/gemini-4-hydrogen:streamGenerateContent?alt=sse", saleGeminiBody, teamFundingGeminiStream, .003},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newSaleHTTPFixture(t, tc.platform, tc.reply, nil)
			var otherOwner int64
			require.NoError(t, f.DB.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,status)
				VALUES('other@example.invalid','unused','active') RETURNING id`).Scan(&otherOwner))
			site := f.site(otherOwner, saleSiteHost)
			f.site(f.agentID, "another.test.invalid")
			f.exec("UPDATE users SET subsite_id=$1 WHERE id=$2", site, f.UserID)
			f.setting("agent_reseller_enabled", "true")
			override := 9.0
			require.NoError(t, f.rates.SyncUserGroupRates(ctx, f.UserID, map[int64]*float64{f.group.ID: &override}))
			post := func(host string, headers map[string]string) *httptest.ResponseRecorder {
				return f.send(ctx, http.MethodPost, host, tc.path, tc.payload, f.key.Key, headers)
			}
			w := post(saleMainHost, nil)
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			require.Zero(t, f.calls.Load(), "an owned subsite does not fall back when the switch is off")
			f.setting("subsites_enabled", "true")
			w = post("another.test.invalid", map[string]string{"X-Forwarded-Host": saleSiteHost})
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			require.Zero(t, f.calls.Load(), "the forwarded Host does not change tenancy")

			f.exec("UPDATE subsite_domains SET status='revoked' WHERE domain=$1", saleSiteHost)
			w = post(saleSiteHost, nil)
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			f.exec("UPDATE subsite_domains SET status='active' WHERE domain=$1", saleSiteHost)
			f.exec("UPDATE users SET status='disabled' WHERE id=$1", otherOwner)
			w = post(saleMainHost, nil)
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			f.exec("UPDATE users SET status='active' WHERE id=$1", otherOwner)
			f.exec("UPDATE subsites SET status='suspended' WHERE id=$1", site)
			w = post(saleMainHost, nil)
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			f.exec("UPDATE subsites SET status='active' WHERE id=$1", site)
			f.exec("UPDATE subsite_groups SET enabled=false WHERE subsite_id=$1", site)
			w = post(saleMainHost, nil)
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			f.exec("UPDATE subsite_groups SET enabled=true WHERE subsite_id=$1", site)
			f.exec("UPDATE api_keys SET group_id=NULL WHERE id=$1", f.key.ID)
			w = post(saleMainHost, nil)
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			f.exec("UPDATE api_keys SET group_id=$1 WHERE id=$2", f.group.ID, f.key.ID)
			f.exec("UPDATE groups SET is_exclusive=true WHERE id=$1", f.group.ID)
			w = post(saleMainHost, nil)
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			f.exec("UPDATE groups SET is_exclusive=false WHERE id=$1", f.group.ID)
			f.exec("UPDATE api_keys SET status='disabled' WHERE id=$1", f.key.ID)
			w = post(saleMainHost, nil)
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			f.exec("UPDATE api_keys SET status='active' WHERE id=$1", f.key.ID)
			w = f.send(ctx, http.MethodGet, saleMainHost, "/v1/responses", "", f.key.Key, map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"})
			require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
			if tc.platform == service.PlatformGemini {
				w = f.send(ctx, http.MethodGet, saleMainHost, "/v1beta/cachedContents", "", f.key.Key, nil)
				require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
			}
			f.exec("UPDATE api_keys SET group_id=$1 WHERE id=$2", f.group.ID, f.KeyID)
			teamKey, err := f.keys.GetByID(ctx, f.KeyID)
			require.NoError(t, err)
			f.setting("teams_enabled", "true")
			w = f.send(ctx, http.MethodPost, saleMainHost, tc.path, tc.payload, teamKey.Key, nil)
			require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
			require.Zero(t, f.calls.Load(), "disabled, stale, foreign and unsupported scopes never reach upstream")

			// Both the registered site and the main entry keep the same site
			// price. Agent and user overrides do not stack on that price.
			for _, host := range []string{"SALE.TEST.INVALID.:8443", saleMainHost, ""} {
				w := post(host, map[string]string{"X-Forwarded-Host": "another.test.invalid"})
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				require.Contains(t, w.Body.String(), "local ok")
				f.checkCharge(w.Header().Get(service.ProviderUsageIDHeader), f.group.ID, otherOwner, site, tc.base,
					service.QuantizeUsageBillingAmount(tc.base*3), service.QuantizeUsageBillingAmount(tc.base*.6))
			}
			t.Logf("%d site-priced text requests, one ledger entry each, rejected scopes sent nothing", f.calls.Load())
		})
	}
}
