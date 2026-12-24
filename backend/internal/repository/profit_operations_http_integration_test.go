//go:build integration

package repository_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestProfitOperationsHTTPPostgresWithoutModelChannelBinding(t *testing.T) {
	db := repository.ChannelOperationsTestDatabase()
	var account, user, key int64
	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, db.QueryRow(`INSERT INTO accounts(name,platform,type,credentials,extra) VALUES('HTTP profit fixture','openai','apikey','{"base_url":"https://http.example:8443/tenant/v1/","api_key":"fixture-do-not-return"}','{"cost_multiplier":0.25}') RETURNING id`).Scan(&account))
	require.NoError(t, db.QueryRow(`INSERT INTO users(email,password_hash) VALUES($1,'fixture-hash') RETURNING id`, fmt.Sprintf("http-profit-%d@test.invalid", now.UnixNano())).Scan(&user))
	require.NoError(t, db.QueryRow(`INSERT INTO api_keys(user_id,key,name) VALUES($1,$2,'HTTP fixture') RETURNING id`, user, fmt.Sprintf("http-profit-fixture-%d", account)).Scan(&key))
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM usage_logs WHERE account_id=$1`, account)
		_, _ = db.Exec(`DELETE FROM users WHERE id=$1`, user)
		_, _ = db.Exec(`DELETE FROM accounts WHERE id=$1`, account)
	})
	_, err := db.Exec(`INSERT INTO usage_logs(user_id,api_key_id,account_id,request_id,model,total_cost,actual_cost,account_stats_cost,account_rate_multiplier,created_at) VALUES($1,$2,$3,'http-profit-request','cache-model',10,4,8,999,$4)`, user, key, account, now.Add(-time.Hour))
	require.NoError(t, err)
	var before string
	require.NoError(t, db.QueryRow(`SELECT row_to_json(u)::text FROM usage_logs u WHERE account_id=$1`, account).Scan(&before))
	h := admin.NewChannelHandler(service.NewChannelService(repository.NewChannelRepository(db), nil, nil, nil, nil), nil, nil)
	r := gin.New()
	r.GET("/profit-operations/snapshot", h.ProfitOperations)
	for _, path := range []string{"profit"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", fmt.Sprintf("/%s-operations/snapshot?account_id=%d&from=%s&until=%s", path, account, now.Add(-24*time.Hour).Format(time.RFC3339), now.Format(time.RFC3339)), nil))
		require.Equal(t, 200, w.Code, w.Body.String())
		require.NotContains(t, w.Body.String(), "fixture-do-not-return")
		require.NotContains(t, w.Body.String(), `"credentials"`)
		var body struct {
			Data struct {
				Attribution string
				Usage       struct {
					Summary struct {
						Requests int
						Profit   float64 `json:"estimated_profit"`
					}
					Rows []struct{ Key string }
				}
			}
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Equal(t, 1, body.Data.Usage.Summary.Requests)
		require.Equal(t, 1.5, body.Data.Usage.Summary.Profit, "standard model charge base, not account statistics override")
		require.Len(t, body.Data.Usage.Rows, 1)
		require.Equal(t, "https://http.example:8443/tenant/v1", body.Data.Usage.Rows[0].Key)
		require.Contains(t, body.Data.Attribution, "estimate")
	}
	var after string
	require.NoError(t, db.QueryRowContext(context.Background(), `SELECT row_to_json(u)::text FROM usage_logs u WHERE account_id=$1`, account).Scan(&after))
	require.Equal(t, before, after, "both endpoints are read-only")
}

// A WS turn can finish on the wire before its usage is persisted. Join the
// real handler (including its synchronous billing fallback) before reading PG.
func (g profitGatewayFixture) sendWS(t *testing.T, ctx context.Context, key, session, body string, disconnect chan<- struct{}) (string, coderws.StatusCode) {
	t.Helper()
	done := make(chan struct{})
	r := gin.New()
	r.GET("/v1/responses", func(c *gin.Context) {
		defer close(done)
		c.Next()
	}, g.timing, g.auth, g.ingress.ResponsesWebSocket)
	server := httptest.NewServer(r)
	defer server.Close()
	conn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses", &coderws.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + key}, "Session_id": {session}},
	})
	require.NoError(t, err)
	defer func() {
		_ = conn.CloseNow()
		if disconnect != nil {
			close(disconnect)
		}
		select {
		case <-done:
		case <-ctx.Done():
			t.Error("websocket handler did not release the turn")
		}
	}()
	require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(body)))
	var events strings.Builder
	var status coderws.StatusCode
	for {
		_, event, err := conn.Read(ctx)
		if err != nil {
			require.NoError(t, ctx.Err(), "no terminal from WS ingress")
			status = coderws.CloseStatus(err)
			break
		}
		require.True(t, gjson.ValidBytes(event))
		_, _ = events.Write(event)
		_ = events.WriteByte('\n')
		kind := gjson.GetBytes(event, "type").String()
		if disconnect != nil && kind == "response.output_text.delta" {
			break
		}
		if kind == "response.completed" || kind == "response.failed" || kind == "response.incomplete" || kind == "response.cancelled" || kind == "error" {
			break
		}
	}
	return events.String(), status
}

type profitGatewayFixture struct {
	router      *gin.Engine
	timing      gin.HandlerFunc
	auth        gin.HandlerFunc
	ingress     *handler.OpenAIGatewayHandler
	customer    *handler.UsageHandler
	slots       service.ConcurrencyCache
	concurrency *service.ConcurrencyService
	cache       service.GatewayCache
	groups      service.GroupRepository
	accounts    service.AccountRepository
	keys        service.APIKeyRepository
	channels    *service.ChannelService
	otherNode   service.UpstreamKeyConcurrency
}

func newProfitGatewayFixture(t *testing.T, db *sql.DB, client *dbent.Client, channels *service.ChannelService, limitedKey string) profitGatewayFixture {
	t.Helper()
	nodes := 1
	if limitedKey != "" {
		nodes++
	}
	caches, _ := repository.SharedConcurrencyRedisClients(t, nodes)
	rdb := caches[0]
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Default.RateMultiplier, cfg.Runtime.Role = 1, config.RuntimeRoleFull
	cfg.Security.URLAllowlist.AllowPrivateHosts, cfg.Security.URLAllowlist.AllowInsecureHTTP = true, true
	cfg.Gateway.MaxAccountSwitches = 2
	cfg.Gateway.Scheduling.DbFallbackEnabled = true
	var otherNode service.UpstreamKeyConcurrency
	if limitedKey != "" {
		cfg.Gateway.UpstreamKeyConcurrency = config.UpstreamKeyConcurrencyConfig{Revision: 1, Limits: map[string]int{config.UpstreamKeyFingerprint(limitedKey): 1}}
		otherNode = assertions.Type[service.UpstreamKeyConcurrency](t, repository.ProvideHTTPUpstream(cfg, nil, caches[1], nil))
	}
	ws := &cfg.Gateway.OpenAIWS
	ws.LBTopK = 1
	ws.IngressModeDefault = service.OpenAIWSIngressModeCtxPool
	ws.Enabled, ws.APIKeyEnabled, ws.ResponsesWebsocketsV2, ws.ModeRouterV2Enabled = true, true, true, true
	ws.HTTPBridgeEnabled = true
	ws.DialTimeoutSeconds, ws.ReadTimeoutSeconds, ws.WriteTimeoutSeconds = 3, 3, 3
	ws.IngressInterTurnIdleTimeoutSeconds = 3
	cfg.Gateway.OpenAIResponseHeaderTimeout = 1
	cfg.Gateway.OpenAIFirstOutputTimeoutSeconds, cfg.Gateway.OpenAIHighEffortFirstOutputTimeoutSeconds = 10, 1
	cfg.Gateway.OpenAIUploadTimeoutSeconds, cfg.Gateway.OpenAIPreOutputBudgetSeconds = 10, 10
	users := repository.NewUserRepository(client, db)
	groups := repository.NewGroupRepository(client, db)
	accounts := repository.NewAccountRepository(client, db, nil)
	keys := repository.NewAPIKeyRepository(client, db)
	logs := repository.NewUsageLogRepository(client, db)
	if channels == nil {
		// Only explicit group/channel cards can supply the strict price check.
		channels = service.NewChannelService(repository.NewChannelRepository(db), groups, nil, service.NewPricingService(cfg, nil), nil)
	}
	snapshot := service.NewSchedulerSnapshotService(nil, nil, accounts, groups, cfg)
	t.Cleanup(snapshot.Stop)
	prices := service.NewBillingService(cfg, nil)
	slots := repository.NewConcurrencyCache(rdb, 15, 60)
	concurrency := service.NewConcurrencyService(slots)
	billing := service.NewBillingCacheService(repository.NewBillingCache(rdb), users, nil, keys, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	cache := repository.NewGatewayCache(rdb)
	settings := service.NewSettingService(repository.NewSettingRepository(client), cfg)
	upstream := repository.ProvideHTTPUpstream(cfg, nil, rdb, slots)
	gateway := service.ProvideOpenAIGatewayService(service.OpenAIGatewayDependencies{
		Accounts: accounts, Config: cfg, Users: users, Scheduler: snapshot, Cache: cache, Concurrency: concurrency,
		Settings:       settings,
		ScheduledTests: repository.NewScheduledTestPlanRepository(db),
		Upstream:       upstream, Deferred: &service.DeferredService{}, Channels: channels,
		Billing: prices, BillingCache: billing, Pricing: service.NewModelPricingResolver(channels, prices),
		UsageLogs: logs, UsageBilling: repository.NewUsageBillingRepository(client, db),
	})
	t.Cleanup(gateway.StopOpenAICodexTicketHarvester)
	t.Cleanup(gateway.StopAsyncVideoKeyReleaseRecovery)
	t.Cleanup(gateway.StopBPS403Recovery)
	t.Cleanup(gateway.StopBPSWarmPool)
	t.Cleanup(gateway.CloseOpenAIWSPool)
	t.Cleanup(func() { require.NoError(t, gateway.CloseExcelBPSImages()) })
	keyService := service.NewAPIKeyService(keys, users, groups, nil, nil, nil, cfg)
	usage := service.NewUsageService(logs, users, client, nil)
	customer := handler.NewUsageHandler(usage, keyService, nil, nil)
	ingress := handler.NewOpenAIGatewayHandler(gateway, concurrency, billing, keyService, nil, nil, nil, nil, cfg)
	router := gin.New()
	timing := middleware.RequestTiming(usage)
	auth := gin.HandlerFunc(middleware.NewAPIKeyAuthMiddleware(keyService, nil, cfg))
	router.POST("/v1/responses", timing, auth, ingress.Responses)
	tester := service.NewAccountTestService(accounts, nil, nil, nil, nil, upstream, cfg, nil)
	probe := service.NewUpstreamBillingProbeService(accounts, tester, settings)
	probe.SetMonitoringBudget(service.NewMonitoringProbeBudgetService(repository.NewMonitoringProbeBudgetRepository(db)))
	t.Cleanup(probe.Stop)
	accountHandler := &admin.AccountHandler{}
	accountHandler.SetUpstreamBillingProbeService(probe)
	router.POST("/accounts/:id/upstream-billing-probe", accountHandler.ProbeUpstreamBilling)
	router.POST("/accounts/upstream-billing-probe/batch", accountHandler.ProbeUpstreamBillingBatch)
	operations := admin.NewChannelHandler(channels, nil, nil)
	router.POST("/upstream-procurement/preview", operations.ProcurementClassificationPreview)
	router.GET("/profit-operations/snapshot", operations.ProfitOperations)
	router.GET("/upstream-operations/snapshot", operations.UpstreamOperations)
	return profitGatewayFixture{router: router, timing: timing, auth: auth, ingress: ingress, customer: customer, slots: slots, concurrency: concurrency,
		groups: groups, accounts: accounts, keys: keys, channels: channels, otherNode: otherNode, cache: cache}
}

// Exercise the normal receipt handler with an already-authenticated subject;
// do not expose it as an API-key-authenticated route.
func (g profitGatewayFixture) receipts(t *testing.T, ctx context.Context, subject, usageID int64) []service.UsageSettledDebit {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/usage/settled-debits", strings.NewReader(fmt.Sprintf(`{"usage_ids":[%d]}`, usageID)))
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: subject})
	g.customer.SettledDebits(c)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	var items []service.UsageSettledDebit
	require.NoError(t, json.Unmarshal([]byte(gjson.GetBytes(w.Body.Bytes(), "data.items").Raw), &items))
	return items
}

// Inspect persisted money independently of both the HTTP report and the usage log.
func checkProfitSettlement(t *testing.T, ctx context.Context, db *sql.DB, keyID int64, wantRows int, income float64) string {
	t.Helper()
	var usageRows, quotes, dedup, profits int
	var debit, quota string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT (1-u.balance)::numeric(20,8)::text,k.quota_used::text,
        (SELECT count(*) FROM usage_logs WHERE api_key_id=k.id),
        (SELECT count(*) FROM usage_billing_quotes WHERE api_key_id=k.id),
        (SELECT count(*) FROM usage_billing_dedup WHERE api_key_id=k.id),
        (SELECT count(*) FROM account_profit_events WHERE group_id=k.group_id)
        FROM api_keys k JOIN users u ON u.id=k.user_id WHERE k.id=$1`, keyID).Scan(&debit, &quota, &usageRows, &quotes, &dedup, &profits))
	require.Equal(t, []int{wantRows, wantRows, wantRows, wantRows}, []int{usageRows, quotes, dedup, profits}, "debit=%s quota=%s", debit, quota)
	require.Equal(t, fmt.Sprintf("%.8f", income), debit)
	require.Equal(t, debit, quota)
	t.Logf("rows=%d debit=%s quota=%s", usageRows, debit, quota)
	return debit
}

func (g profitGatewayFixture) checkProfitReport(t *testing.T, ctx context.Context, groupID int64, sends, rows int, standard, income, estimate float64) {
	t.Helper()
	now := time.Now().UTC()
	path := fmt.Sprintf("/profit-operations/snapshot?basis=account_usage&refresh_report=1&group_id=%d&from=%s&until=%s", groupID, now.Add(-time.Minute).Format(time.RFC3339), now.Add(time.Second).Format(time.RFC3339))
	report := httptest.NewRecorder()
	g.router.ServeHTTP(report, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
	require.Equal(t, http.StatusOK, report.Code)
	usage := gjson.GetBytes(report.Body.Bytes(), "data.usage")
	require.Equal(t, "account_usage", usage.Get("basis").String())
	for field, want := range map[string]float64{
		"requests": float64(rows), "standard_charge": standard, "request_income": income,
		"upstream_cost": estimate, "gross_profit": income - estimate,
		"covered_estimated_cost": estimate, "covered_reconciled_cost": 0,
	} {
		v := usage.Get("summary." + field)
		require.Equal(t, gjson.Number, v.Type, field)
		require.InDelta(t, want, v.Float(), 1e-10, field)
	}
	t.Logf("sends=%d estimated=%.8f reconciled=%.8f", sends, usage.Get("summary.upstream_cost").Float(), usage.Get("summary.covered_reconciled_cost").Float())
}

// Serve the original billing and balance endpoints on the same local site
// as generation. Only a deliberate account refresh may query either one.
type fixedPriceSite struct {
	mu                             sync.Mutex
	functionOutput, confirmedGroup [3]string
	refreshes, billing, balances   [3]int
}

func (s *fixedPriceSite) serve(t *testing.T, w http.ResponseWriter, path string, index int, protocol string, rate float64) {
	w.Header().Set("Content-Type", "application/json")
	s.mu.Lock()
	if path == "/v1/usage" {
		s.balances[index]++
		s.mu.Unlock()
		_, _ = io.WriteString(w, `{"isValid":true,"remaining":1,"balance":1,"unit":"USD"}`)
		return
	}
	s.billing[index]++
	group, functionOutput := s.confirmedGroup[index], s.functionOutput[index]
	s.mu.Unlock()
	at := time.Now().UTC()
	entry := func(capability, output string) map[string]any {
		return map[string]any{"model": "gpt-5.1", "protocol": protocol, "service_tier": "unspecified", "reasoning_effort": "unspecified",
			"context": "all", "group_rate_applies": true, "capability": capability,
			"price_reference": map[string]any{"version": 2, "currency": "USD", "unit": "per_1m_tokens_upper_bound_before_group_rate",
				"components": map[string]string{"input": "2", "output": output, "cache_read": "0.5", "cache_write": "2"},
				"coverage":   map[string]string{"context": "all", "cache_retention": "all", "extra_fees": "none"}}}
	}
	entries := []any{entry("text", "4")}
	if functionOutput != "" {
		entries = append(entries, entry("client_function", functionOutput))
	}
	reply := map[string]any{"object": "sub2api.key_billing", "schema_version": 1, "billing_scope": "token", "selected_group_id": json.Number(group),
		"group_rate_multiplier": rate, "resolved_rate_multiplier": rate, "effective_rate_multiplier": rate, "peak_rate_enabled": false, "observed_at": at,
		"rate_applicability": map[string]any{"schema_version": 4, "source_version": "price-fixture", "observed_at": at, "expires_at": at.Add(time.Hour), "entries": entries}}
	assert.NoError(t, json.NewEncoder(w).Encode(reply))
}

func TestUpstreamBillingQuoteRecoveryHTTPPostgres(t *testing.T) {
	t.Run("balance_received", func(t *testing.T) { checkQuoteRecovery(t, 6, false) })
	t.Run("balance_deferred", func(t *testing.T) { checkQuoteRecovery(t, 5, false) })
	t.Run("batch_balance_deferred", func(t *testing.T) { checkQuoteRecovery(t, 5, true) })
}

func checkQuoteRecovery(t *testing.T, limit int64, batchRejection bool) {
	t.Helper()
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ctx := t.Context()
	g := newProfitGatewayFixture(t, db, client, nil, "")
	management := service.NewAdminService(&config.Config{}, repository.NewUserRepository(client, db), repository.NewAdminGroupRepository(client, db),
		repository.NewAdminAccountRepository(client, db, nil), nil, nil, nil, nil, nil, nil, nil, nil, nil, client, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	h := admin.NewAccountHandler(management, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	g.router.GET("/accounts/upstream-billing-rates", h.GetUpstreamBillingRates)
	g.router.GET("/accounts", h.List)
	budget := repository.NewMonitoringProbeBudgetRepository(db)
	policy := service.DefaultMonitoringProbeBudgetSettings()
	policy.Enabled, policy.RecoveryReservePercent, policy.RequestsPerDay = true, 0, limit
	policy, err := budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	var calls atomic.Int32
	var phase atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		group := r.Header.Get(service.APIKeyGroupHeader)
		if (group != "42" && group != "43") || (r.URL.Path != "/v1/usage" && r.URL.Path != "/v1/sub2api/billing") {
			http.NotFound(w, r)
			return
		}
		rate := .2
		if group == "42" {
			rate = .05
			switch phase.Load() {
			case 1:
				group = "43"
			case 2:
				w.WriteHeader(http.StatusTooManyRequests)
				return
			case 3:
				rate = .08
			}
		}
		site := fixedPriceSite{confirmedGroup: [3]string{group}}
		site.serve(t, w, r.URL.Path, 0, "responses_http", rate)
	}))
	t.Cleanup(upstream.Close)
	var ids []int64
	for _, group := range []string{"42", "43"} {
		a := &service.Account{Name: "quote-" + group, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2,
			Credentials: map[string]any{"base_url": upstream.URL, "api_key": "quote-fixture-" + group,
				"header_override_enabled": true, "header_overrides": map[string]any{service.APIKeyGroupHeader: group}},
			Extra: map[string]any{service.UpstreamBillingProbeEnabledExtraKey: true, service.UpstreamBillingRateSyncEnabledExtraKey: true}}
		require.NoError(t, g.accounts.Create(ctx, a))
		ids = append(ids, a.ID)
	}
	request := func(method, path, body string) gjson.Result {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		g.router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		return gjson.GetBytes(w.Body.Bytes(), "data")
	}
	read := func(first int64) gjson.Result {
		t.Helper()
		const query = "?sort_by=upstream_billing_rate&sort_order=asc&search=quote-"
		list := request("GET", "/accounts"+query+"&lite=1", "")
		rates := request("GET", "/accounts/upstream-billing-rates"+query, "")
		require.NotContains(t, rates.Raw, "quote-fixture-")
		require.Equal(t, first, list.Get("items.0.id").Int())
		require.Equal(t, first, rates.Get("items.0.account_id").Int())
		i := 0
		if first != ids[0] {
			i = 1
		}
		row := rates.Get(fmt.Sprintf("items.%d", i))
		require.Equal(t, ids[0], row.Get("account_id").Int())
		require.Equal(t, list.Get(fmt.Sprintf("items.%d.extra.upstream_billing_probe.quote_block", i)).String(), row.Get("snapshot.quote_block").String())
		return row
	}
	batch := fmt.Sprintf(`{"account_ids":[%d,%d,%d]}`, ids[0], ids[1], ids[0])
	results := request("POST", "/accounts/upstream-billing-probe/batch", batch).Get("results")
	require.Len(t, results.Array(), 2)
	before := read(ids[0]).Get("snapshot")
	require.Equal(t, .05, before.Get("synced_rate_multiplier").Float())
	require.NotEmpty(t, before.Get("balance.received_at").String())
	require.EqualValues(t, 4, calls.Load())
	path := fmt.Sprintf("/accounts/%d/upstream-billing-probe", ids[0])
	phase.Store(1)
	var result gjson.Result
	if batchRejection {
		result = request("POST", "/accounts/upstream-billing-probe/batch", fmt.Sprintf(`{"account_ids":[%d]}`, ids[0])).Get("results.0")
	} else {
		result = request("POST", path, "")
	}
	require.Equal(t, ids[0], result.Get("account_id").Int())
	rejected := result.Get("snapshot")
	require.Equal(t, "group_selection_unconfirmed", rejected.Get("last_error").String())
	require.Equal(t, "ok", rejected.Get("balance.status").String())
	require.Equal(t, before.Get("received_at").String(), rejected.Get("received_at").String())
	if limit == 5 {
		require.Equal(t, "request_limit", result.Get("deferred.reason").String())
		require.JSONEq(t, before.Get("balance").Raw, rejected.Get("balance").Raw)
		partial := read(ids[1])
		require.Equal(t, "group_selection_unconfirmed", partial.Get("snapshot.last_error").String())
		require.Equal(t, "global_day", partial.Get("deferred.scope").String())
		require.JSONEq(t, before.Get("balance").Raw, partial.Get("snapshot.balance").Raw)
	} else {
		require.False(t, result.Get("deferred").Exists())
	}
	require.Equal(t, "request_limit", request("POST", path, "").Get("deferred.reason").String())
	delayed := read(ids[1])
	require.Equal(t, "global_day", delayed.Get("deferred.scope").String())
	require.Equal(t, rejected.Get("last_attempt_at").String(), delayed.Get("snapshot.last_attempt_at").String())
	require.EqualValues(t, limit, calls.Load())
	// The saved limit predates the two accounts. A change must cover their
	// full daily schedule, not just the remaining manual requests in this test.
	policy.RequestsPerDay = 20
	_, err = budget.SaveSettings(ctx, policy)
	require.ErrorContains(t, err, "day_capacity")
	policy.RequestsPerDay = service.DefaultMonitoringProbeBudgetSettings().RequestsPerDay
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	phase.Store(2)
	require.Equal(t, "http_error", request("POST", path, "").Get("snapshot.last_error").String())
	retry := read(ids[1])
	require.Equal(t, "group_selection_unconfirmed", retry.Get("snapshot.quote_block").String())
	require.False(t, retry.Get("snapshot.synced_rate_multiplier").Exists())
	require.Equal(t, rejected.Get("balance.received_at").String(), retry.Get("snapshot.balance.received_at").String())
	require.EqualValues(t, limit+1, calls.Load())
	phase.Store(3)
	require.Equal(t, "ok", request("POST", path, "").Get("snapshot.status").String())
	recovered := read(ids[0])
	require.Equal(t, .08, recovered.Get("snapshot.synced_rate_multiplier").Float())
	require.False(t, recovered.Get("snapshot.quote_block").Exists())
	require.False(t, recovered.Get("deferred.scope").Exists())
	require.EqualValues(t, limit+3, calls.Load())
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, calls.Load(), summary.DayUsed)
	require.Zero(t, summary.ActiveRequests)
}

// The refusal callback can run on a server goroutine. Use non-fatal assertions
// and wait for the real account write to finish before returning the refusal.
func (s *fixedPriceSite) refresh(t *testing.T, ctx context.Context, router http.Handler, index int, accountID int64, groupID, output string, rate float64, mismatch bool) {
	t.Helper()
	s.mu.Lock()
	s.confirmedGroup[index], s.functionOutput[index] = groupID, output
	s.refreshes[index]++
	s.mu.Unlock()
	path := fmt.Sprintf("/accounts/%d/upstream-billing-probe", accountID)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, path, nil))
	if !assert.Equal(t, http.StatusOK, rec.Code) {
		return
	}
	data := gjson.GetBytes(rec.Body.Bytes(), "data")
	assert.Equal(t, accountID, data.Get("account_id").Int())
	assert.Equal(t, "ok", data.Get("snapshot.balance.status").String(), data.Get("snapshot.last_error").String())
	if mismatch {
		assert.Equal(t, "failed", data.Get("snapshot.status").String())
		assert.Equal(t, "group_selection_unconfirmed", data.Get("snapshot.last_error").String())
		assert.False(t, data.Get("snapshot.synced_rate_multiplier").Exists())
		return
	}
	assert.Equal(t, "ok", data.Get("snapshot.status").String(), data.Get("snapshot.last_error").String())
	assert.Equal(t, groupID, data.Get("snapshot.data.selected_group_id").String())
	assert.Equal(t, rate, data.Get("snapshot.synced_rate_multiplier").Float())
}

func (g profitGatewayFixture) checkFixedQuote(t *testing.T, ctx context.Context, groupID int64, source *service.ProcurementSourceMapping, scope service.AvailabilityRequestScope, want, sourceReason string) {
	t.Helper()
	command := service.ProcurementPreviewCommand{ProductGroupID: &groupID, EvaluateCandidate: true,
		Requests:      []service.ProfitPreviewRequestScope{{AccountID: source.AccountID, PublicModel: scope.Model, Scope: scope}},
		SourceMapping: &service.ProcurementSourceObservationSelection{ID: source.ID, Revision: source.Revision, GroupRevision: source.SourceGroupRevision, SiteRevision: source.SiteRevision}}
	body, err := json.Marshal(command)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	g.router.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/upstream-procurement/preview", bytes.NewReader(body)))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	var envelope struct {
		Data service.ProcurementClassificationPreview `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
	require.Len(t, envelope.Data.Results, 1)
	result := envelope.Data.Results[0]
	require.NotNil(t, result.Product)
	require.NotNil(t, result.Product.EvaluatedGates)
	require.NotNil(t, result.SourceObservation)
	require.False(t, result.SourceObservation.Dispatchable)
	require.Equal(t, sourceReason, result.SourceObservation.Reason)
	price, gates := result.Product.ComponentPrice, result.Product.EvaluatedGates
	require.NotNil(t, price)
	require.Equal(t, want, price.State, "%s price=%+v", scope.Capability, price)
	require.Equal(t, want, gates.State, "%s gates=%+v", scope.Capability, gates)
	if want == "unknown" {
		require.Equal(t, "scope_unconfirmed", price.Reason)
		require.Empty(t, price.Components, "do not show stale costs as current")
		return
	}
	purchases := map[string]string{"input": "0.2", "output": "0.4", "cache_read": "0.05", "cache_write": "0.2"}
	if want == "fail" {
		require.Equal(t, "component_exceeds_limit", price.Reason)
		purchases["output"] = "10"
	} else {
		require.Equal(t, "text_charge_envelope_covered", price.Reason)
	}
	for _, c := range price.Components {
		require.Contains(t, purchases, c.Code)
		state := "pass"
		if c.Code == "output" {
			state = want
		}
		require.Equal(t, state, c.State, c.Code)
		require.NotNil(t, c.Purchase)
		require.Equal(t, purchases[c.Code], *c.Purchase, c.Code)
		delete(purchases, c.Code)
	}
	require.Empty(t, purchases)
}

// Compare the actual continuation debit with the user's cache reports and
// the operators' two different denominators. No diagnostic rows are seeded.
func (g profitGatewayFixture) checkContinuationCache(t *testing.T, ctx context.Context, db *sql.DB, key *service.APIKey, refused, serving int64) {
	t.Helper()
	// 2 original turns + (40 ordinary inputs + 60 half-price reads + 50 outputs) at .2x.
	checkProfitSettlement(t, ctx, db, key.ID, 3, .00114)
	var id int64
	var inputs, reads int
	var inputCost, readCost, actual float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT id,input_tokens,cache_read_tokens,input_cost,cache_read_cost,actual_cost
        FROM usage_logs WHERE api_key_id=$1 AND account_id=$2 AND cache_read_tokens>0`, key.ID, serving).
		Scan(&id, &inputs, &reads, &inputCost, &readCost, &actual))
	require.Equal(t, []int{40, 60}, []int{inputs, reads})
	require.InDeltaSlice(t, []float64{.0004, .0003, .00034}, []float64{inputCost, readCost, actual}, 1e-10)
	receipts := g.receipts(t, ctx, key.UserID, id)
	require.Len(t, receipts, 1)
	require.Equal(t, "0.00034000", receipts[0].Amount)

	// Timing and connection writers finish independently of synchronous billing.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var billed, physical int
		require.NoError(c, db.QueryRowContext(ctx, `SELECT
            (SELECT count(*) FROM request_timing_details d JOIN usage_logs l ON l.id=d.usage_log_id WHERE l.api_key_id=$1),
            (SELECT COALESCE(sum(jsonb_array_length(detail#>'{physical_upstream,attempts}')),0) FROM request_connection_traces WHERE api_key_id=$1)`, key.ID).Scan(&billed, &physical))
		require.Equal(c, []int{3, 4}, []int{billed, physical})
	}, 3*time.Second, 20*time.Millisecond)
	var reports string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT jsonb_agg(detail#>>'{raw_cache,status}' ORDER BY l.id)::text
        FROM request_timing_details d JOIN usage_logs l ON l.id=d.usage_log_id WHERE l.api_key_id=$1 AND l.account_id=$2`, key.ID, serving).Scan(&reports))
	require.JSONEq(t, `["not_reported","observed","observed"]`, reports)

	stats := func(subject int64, status int) gjson.Result {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		path := fmt.Sprintf("/usage/stats?api_key_id=%d&group_id=%d&model=gpt-5.1&include_raw_cache=true", key.ID, *key.GroupID)
		c.Request = httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: subject})
		g.customer.Stats(c)
		require.Equal(t, status, w.Code)
		for _, field := range []string{`"account_id"`, `"total_account_cost"`, `"credential_fingerprint"`, `"upstream_endpoints"`} {
			require.NotContains(t, w.Body.String(), field)
		}
		return gjson.GetBytes(w.Body.Bytes(), "data")
	}
	require.False(t, stats(key.UserID+1, http.StatusForbidden).Get("raw_cache").Exists())
	mine := stats(key.UserID, http.StatusOK)
	now := time.Now().UTC()
	path := fmt.Sprintf("/upstream-operations/snapshot?dimension=account&group_id=%d&from=%s&until=%s", *key.GroupID, now.Add(-time.Minute).Format(time.RFC3339), now.Add(time.Second).Format(time.RFC3339))
	report := httptest.NewRecorder()
	g.router.ServeHTTP(report, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
	require.Equal(t, http.StatusOK, report.Code)
	ops := gjson.GetBytes(report.Body.Bytes(), "data")
	require.Equal(t, "ready", ops.Get("raw_cache.status").String())
	require.Equal(t, "ready", ops.Get("attempts.status").String())
	check := func(data gjson.Result, want map[string]float64) {
		t.Helper()
		for field, value := range want {
			got := data.Get(field)
			require.Equal(t, gjson.Number, got.Type, field)
			require.InDelta(t, value, got.Float(), 1e-10, field)
		}
	}
	check(mine, map[string]float64{"total_requests": 3, "total_input_tokens": 240, "total_cache_read_tokens": 60, "total_actual_cost": .00114, "raw_cache.total_requests": 3})
	final := ops.Get("raw_cache.data")
	check(final, map[string]float64{"summary.requests": 3, "summary.unattributed_requests": 0})
	require.NotEmpty(t, final.Get("rows").Array())
	for _, row := range final.Get("rows").Array() {
		require.Equal(t, serving, row.Get("account_id").Int())
		require.Equal(t, "not_observed", row.Get("upstream_group_status").String())
	}
	for _, data := range []gjson.Result{mine.Get("raw_cache"), final.Get("summary")} {
		check(data, map[string]float64{"observed_requests": 2, "hit_requests": 1, "unknown_requests": 1, "coverage": 2.0 / 3,
			"input_tokens": 200, "read_tokens": 60, "request_hit_rate": .5, "token_read_rate": .3})
	}
	check(ops.Get("attempts.data.raw_cache"), map[string]float64{"attempts": 4, "observed_attempts": 2, "unknown_attempts": 2, "hit_attempts": 1,
		"input_tokens": 200, "read_tokens": 60, "coverage": .5, "attempt_hit_rate": .5, "token_read_rate": .3})
	// Function, text and history turns can occupy separate report rows.
	byAccount := make(map[int64][3]int64)
	for _, row := range ops.Get("attempts.data.rows").Array() {
		require.Equal(t, "not_observed", row.Get("upstream_group_status").String())
		id := row.Get("account_id").Int()
		counts := byAccount[id]
		counts[0] += row.Get("attempts").Int()
		counts[1] += row.Get("raw_cache.observed_attempts").Int()
		counts[2] += row.Get("raw_cache.read_tokens").Int()
		byAccount[id] = counts
	}
	require.Equal(t, map[int64][3]int64{refused: {1, 0, 0}, serving: {3, 2, 60}}, byAccount)
	g.checkProfitReport(t, ctx, *key.GroupID, int(ops.Get("attempts.data.raw_cache.attempts").Int()), 3, .0057, .00114, .00057)
}

// Count complete POSTs or response.create frames independently of the gateway
// and compare the customer's debit with the final account's cost estimate.
// A timeout is not proof of a supplier charge.
func TestProfitOperationsHTTPSubmittedRetries(t *testing.T) {
	db, client := repository.UpstreamChannelsTestDatabase(t)
	ordinary := newProfitGatewayFixture(t, db, client, nil, "")
	mappings := assertions.Type[service.ProcurementSourceMappingRepository](t, repository.NewChannelRepository(db))

	// The first account on A/42 refuses. A second account at A and an account at B/42
	// are both product members; membership alone does not qualify a backup.
	type fixedPool struct {
		secondGroup string
		secondRate  float64
		approveB    bool
		sharedKey   string
		onRefusal   string
		interrupt   string
		want        []int
	}
	interrupted := func(stage string, attempts ...int) *fixedPool {
		return &fixedPool{secondGroup: "43", secondRate: .1, approveB: true, interrupt: stage, want: attempts}
	}
	sameGroup := &fixedPool{secondGroup: "42", secondRate: .1, want: []int{0, 1}}
	sameSite := &fixedPool{secondGroup: "43", secondRate: .1, want: []int{0, 1}}
	noDispatch := &fixedPool{secondGroup: "43", secondRate: .1}
	for _, tc := range []struct {
		name                 string
		timeouts             int
		refusal              bool
		reported             string
		byResponse           bool
		wantSends, wantUnits int
		wantBase             float64
		fixed                *fixedPool
	}{
		{"baseline", 0, false, "gpt-5.1", false, 1, 1, .002, nil},
		{"one_timeout", 1, false, "gpt-5.1", false, 2, 2, .002, nil},
		{"two_timeouts", 2, false, "gpt-5.1", false, 3, 3, .002, nil},
		{"refusal", 0, true, "gpt-5.1", false, 2, 1, .002, nil},
		{"timeout_then_refusal", 1, true, "gpt-5.1", false, 3, 2, .002, nil},
		{"all_timeout", 3, false, "gpt-5.1", false, 3, 0, 0, nil},
		{"response_off", 0, false, "fixture-half", false, 1, 1, .002, nil},
		{"response_half", 0, false, "fixture-half", true, 1, 1, .001, nil},
		{"response_half_retry", 1, false, "fixture-half", true, 2, 2, .001, nil},
		{"response_expensive", 0, false, "fixture-double", true, 1, 1, .002, nil},
		{"response_zero", 0, false, "fixture-zero", true, 1, 1, .002, nil},
		{"response_missing", 0, false, "fixture-unlisted", true, 1, 1, .002, nil},
		{"fixed_same_group", 0, true, "gpt-5.1", false, 2, 1, .002, sameGroup},
		{"fixed_same_site", 0, true, "gpt-5.1", false, 2, 1, .002, sameSite},
		{"fixed_cache_tool", 0, true, "gpt-5.1", false, 2, 1, .002, sameGroup},
		{"fixed_cache_text", 0, true, "gpt-5.1", false, 2, 1, .002, sameSite},
		{"fixed_strict_tool", 0, true, "gpt-5.1", false, 2, 1, .002, sameSite},
		{"fixed_strict_reprice", 0, true, "gpt-5.1", false, 2, 1, .002, &fixedPool{secondGroup: "43", secondRate: .1, approveB: true, onRefusal: "function_price", want: []int{0, 2}}},
		{"fixed_strict_stop", 0, true, "gpt-5.1", false, 1, 0, 0, &fixedPool{secondGroup: "43", secondRate: .1, onRefusal: "function_price", want: []int{0}}},
		{"fixed_strict_response", 0, false, "fixture-half", true, 0, 0, 0, noDispatch},
		{"fixed_strict_search", 0, false, "gpt-5.1", false, 0, 0, 0, noDispatch},
		{"fixed_strict_image", 0, false, "gpt-5.1", false, 0, 0, 0, noDispatch},
		{"fixed_response_off", 0, true, "fixture-half", false, 2, 1, .002, sameSite},
		{"fixed_response_half", 0, true, "fixture-half", true, 2, 1, .001, sameSite},
		{"fixed_response_expensive", 0, true, "fixture-double", true, 2, 1, .002, sameSite},
		{"fixed_response_zero", 0, true, "fixture-zero", true, 2, 1, .002, sameSite},
		{"fixed_response_missing", 0, true, "fixture-unlisted", true, 2, 1, .002, sameSite},
		{"fixed_response_conflict", 0, true, "fixture-half", true, 2, 1, .002, sameSite},
		{"fixed_cross_site", 0, true, "gpt-5.1", false, 2, 1, .002, &fixedPool{secondGroup: "43", secondRate: .6, approveB: true, want: []int{0, 2}}},
		{"fixed_no_backup", 0, true, "gpt-5.1", false, 1, 0, 0, &fixedPool{secondGroup: "43", secondRate: .6, want: []int{0}}},
		{"fixed_reprice", 0, true, "gpt-5.1", false, 2, 1, .002, &fixedPool{secondGroup: "43", secondRate: .1, approveB: true, onRefusal: "reprice", want: []int{0, 2}}},
		{"fixed_revoke", 0, true, "gpt-5.1", false, 2, 1, .002, &fixedPool{secondGroup: "43", secondRate: .1, approveB: true, onRefusal: "revoke", want: []int{0, 2}}},
		{"fixed_shared_busy", 0, false, "gpt-5.1", false, 1, 1, .002, &fixedPool{secondGroup: "43", secondRate: .1, approveB: true, sharedKey: "held", want: []int{2}}},
		{"fixed_shared_no_backup", 0, false, "gpt-5.1", false, 0, 0, 0, &fixedPool{secondGroup: "43", secondRate: .1, sharedKey: "held"}},
		{"fixed_shared_released", 0, true, "gpt-5.1", false, 2, 1, .002, &fixedPool{secondGroup: "43", secondRate: .1, sharedKey: "released", want: []int{0, 1}}},
		{"fixed_unknown", 1, false, "gpt-5.1", false, 1, 0, 0, interrupted("submitted", 0)},
		{"fixed_lost_headers", 0, false, "gpt-5.1", false, 1, 0, 0, interrupted("lost", 0)},
		{"fixed_empty_stream", 0, false, "gpt-5.1", false, 1, 0, 0, interrupted("empty", 0)},
		{"fixed_first_output", 0, false, "gpt-5.1", false, 1, 0, 0, interrupted("silent", 0)},
		{"fixed_partial", 0, true, "gpt-5.1", false, 2, 0, 0, interrupted("failed", 0, 1)},
		{"fixed_partial_empty", 0, true, "gpt-5.1", false, 2, 0, 0, interrupted("empty_usage", 0, 1)},
		{"fixed_partial_zero", 0, true, "gpt-5.1", false, 2, 1, 0, interrupted("zero_usage", 0, 1)},
		{"fixed_partial_usage", 0, true, "gpt-5.1", false, 2, 1, .002, interrupted("billed", 0, 1)},
		{"fixed_incomplete", 0, true, "gpt-5.1", false, 2, 0, 0, interrupted("incomplete", 0, 1)},
		{"fixed_cancelled", 0, true, "gpt-5.1", false, 2, 0, 0, interrupted("cancelled", 0, 1)},
		{"fixed_truncated", 0, true, "gpt-5.1", false, 2, 0, 0, interrupted("truncated", 0, 1)},
		{"fixed_tool", 0, true, "gpt-5.1", false, 2, 0, 0, interrupted("tool", 0, 1)},
		{"fixed_cancel", 0, true, "gpt-5.1", false, 2, 0, 0, interrupted("cancel", 0, 1)},
	} {
		type route struct {
			stream      bool
			wsMode      string
			bufferedSSE bool
		}
		var interrupt string
		if tc.fixed != nil {
			interrupt = tc.fixed.interrupt
		}
		routes := []route{{}, {stream: true}}
		if tc.fixed != nil {
			native := route{stream: true, wsMode: service.OpenAIWSIngressModeCtxPool}
			pass := route{stream: true, wsMode: service.OpenAIWSIngressModePassthrough}
			bridge := route{stream: true, wsMode: service.OpenAIWSIngressModeHTTPBridge}
			switch interrupt {
			case "lost":
				routes = append(routes, bridge)
			case "empty":
				routes = []route{{stream: true}, bridge}
			case "silent":
				routes = []route{{stream: true}, native, pass}
			case "cancel", "billed", "empty_usage", "zero_usage", "incomplete", "cancelled":
				routes = []route{native, pass, bridge}
			case "failed", "truncated", "tool":
				routes = []route{{stream: true}, native, pass, bridge}
			default:
				routes = append(routes, native, pass, bridge)
			}
		}
		conflictingModels := tc.name == "fixed_response_conflict"
		strict := strings.HasPrefix(tc.name, "fixed_strict_")
		repriceFunction := tc.fixed != nil && tc.fixed.onRefusal == "function_price"
		cacheRound := tc.name == "fixed_cache_text" || tc.name == "fixed_cache_tool" || tc.name == "fixed_strict_tool"
		if conflictingModels || cacheRound {
			routes = append(routes, route{bufferedSSE: true})
		}
		for _, transport := range routes {
			stream, wsMode := transport.stream, transport.wsMode
			if conflictingModels && !stream && !transport.bufferedSSE {
				continue // A single JSON response has no earlier event.
			}
			name := fmt.Sprintf("stream=%t", stream)
			if wsMode != "" {
				name = wsMode
			} else if transport.bufferedSSE {
				name = "sse_to_json"
			}
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				user, err := client.User.Create().SetEmail(uuid.NewString() + "@test.invalid").SetPasswordHash("fixture").SetRole(service.RoleUser).SetStatus(service.StatusActive).SetBalance(1).SetConcurrency(8).Save(ctx)
				require.NoError(t, err)
				pool := tc.fixed
				g := ordinary
				var releaseHeld func()
				var fp []string
				secrets := [3]string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
				if pool != nil && pool.sharedKey != "" {
					// Two fixed groups on A use one supplier slot. A separate Redis
					// client holds it; eligibility at B must still be checked.
					secrets[1] = secrets[0]
					g = newProfitGatewayFixture(t, db, client, nil, secrets[0])
					fp = []string{config.UpstreamKeyFingerprint(secrets[0])}
					_, releaseHeld, err = g.otherNode.AcquireUpstreamKeySlots(ctx, fp)
					require.NoError(t, err)
					require.NotNil(t, releaseHeld)
					defer releaseHeld()
					_, _, err = g.otherNode.AcquireUpstreamKeySlots(ctx, fp)
					require.ErrorIs(t, err, service.ErrUpstreamKeyCapacity)
					if pool.sharedKey == "released" {
						releaseHeld()
					}
				}
				card := func(model string, in, out float64) service.ChannelModelPricing {
					return service.ChannelModelPricing{Platform: service.PlatformOpenAI, Models: []string{model}, BillingMode: service.BillingModeToken, InputPrice: &in, OutputPrice: &out}
				}
				group := &service.Group{Name: fmt.Sprintf("retry-%d", user.ID), Platform: service.PlatformOpenAI, Status: service.StatusActive,
					SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: .2,
					ModelPricing: []service.ChannelModelPricing{card("gpt-5.1", .00001, .00002)}}
				if cacheRound || strict {
					readPrice := .000005
					group.ModelPricing[0].CacheReadPrice = &readPrice
				}
				var sourceIDs [3]int64
				if pool != nil {
					for _, i := range []int{0, 2} {
						source := &service.Group{Name: fmt.Sprintf("%s-source-%d", group.Name, i), Platform: group.Platform,
							Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
						require.NoError(t, g.groups.Create(ctx, source))
						sourceIDs[i] = source.ID
					}
					sourceIDs[1] = sourceIDs[0]
					approved := []int64{sourceIDs[0]}
					if pool.approveB {
						approved = append(approved, sourceIDs[2])
					}
					group.ProfitControlEnabled, group.ProfitMinMargin = true, .1
					group.ProcurementPolicy = &service.ProcurementPolicy{Version: 6, Revision: 1, SourceGroupIDs: approved,
						Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{}, Quality: "not_required", Availability: "not_required"}
					if strict {
						writePrice := .00001
						group.ModelPricing[0].CacheWritePrice = &writePrice
						group.ProcurementPolicy.Version = 8
						group.ProcurementPolicy.EvidenceTemplate = &domain.ProcurementEvidenceTemplate{Version: 1, Code: "custom"}
						group.ProcurementPolicy.TextCost = "required"
					}
				}
				require.NoError(t, g.groups.Create(ctx, group))
				if tc.reported != "gpt-5.1" {
					source := service.BillingModelSourceRequested
					if tc.byResponse {
						source = service.BillingModelSourceResponse
					}
					_, err = g.channels.Create(ctx, &service.CreateChannelInput{Name: group.Name, GroupIDs: []int64{group.ID}, BillingModelSource: source, ApplyPricingToAccountStats: true,
						ModelPricing: []service.ChannelModelPricing{card("fixture-half", .000005, .00001), card("fixture-double", .00002, .00004), card("fixture-zero", 0, 0)}})
					require.NoError(t, err)
				}
				key := &service.APIKey{UserID: user.ID, GroupID: &group.ID, Key: uuid.NewString(), Name: group.Name, Status: service.StatusActive, Quota: 1, AllowLongContext: true}
				require.NoError(t, g.keys.Create(ctx, key))
				session := uuid.NewString()
				sessionKey := "openai:" + service.DeriveSessionHashFromSeed(session)
				previousID := "resp_" + uuid.NewString()
				toolRound := tc.name == "fixed_same_group" || tc.name == "fixed_cache_tool" || tc.name == "fixed_strict_tool"
				reconnect := tc.name == "fixed_same_site" || toolRound || cacheRound
				const lookup = `,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}]`
				const completedCall = `{"type":"function_call","id":"fc_lookup","call_id":"call_lookup","name":"lookup","arguments":"{}","status":"completed"}`

				var disconnect chan struct{}
				if interrupt == "cancel" {
					disconnect = make(chan struct{})
				}
				var mu sync.Mutex
				var received []int
				var handshakeOnly [2]int
				native := wsMode == service.OpenAIWSIngressModeCtxPool || wsMode == service.OpenAIWSIngressModePassthrough
				protocol := "responses_http"
				if native {
					protocol = "responses_ws_v2"
				}
				held := pool != nil && pool.sharedKey == "held"
				var accountIDs [3]int64
				sites, external := [3]int{0, 1, 2}, [3]string{}
				if pool != nil {
					sites[1] = 0
					external = [3]string{"42", pool.secondGroup, "42"}
				}
				bySource := make(map[[2]string]int, len(secrets))
				for i, secret := range secrets {
					bySource[[2]string{"Bearer " + secret, external[i]}] = i
				}
				rates := [3]float64{1, 1, 1}
				if pool != nil {
					rates = [3]float64{.1, pool.secondRate, .1}
					if wsMode != "" {
						// Distinguish a stale primary price from either replacement.
						rates[0], rates[2] = .15, .08
					}
				}
				var urls [3]string
				var pricing fixedPriceSite
				refresh := func(index int, groupID, output string) {
					t.Helper()
					mu.Lock()
					accountID := accountIDs[index]
					mu.Unlock()
					pricing.refresh(t, ctx, g.router, index, accountID, groupID, output, rates[index], groupID != external[index])
				}
				for site := range urls {
					if sites[site] != site {
						continue
					}
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						index, ok := bySource[[2]string{r.Header.Get("Authorization"), r.Header.Get(service.APIKeyGroupHeader)}]
						if !ok || sites[index] != site {
							t.Errorf("unexpected account/site/group: known=%t index=%d site=%d group=%q", ok, index, site, r.Header.Get(service.APIKeyGroupHeader))
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						if strict && r.Method == http.MethodGet && (r.URL.Path == "/v1/sub2api/billing" || r.URL.Path == "/v1/usage") {
							pricing.serve(t, w, r.URL.Path, index, protocol, rates[index])
							return
						}
						if r.URL.Path != "/v1/responses" || native != strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || (!native && r.Method != http.MethodPost) {
							t.Errorf("unexpected transport for %s: %s %s", name, r.Method, r.URL.Path)
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						var raw []byte
						var err error
						var peer *coderws.Conn
						if native {
							peer, err = coderws.Accept(w, r, nil)
							if err != nil {
								t.Errorf("accept websocket: %v", err)
								return
							}
							defer func() {
								if err := peer.CloseNow(); err != nil && !errors.Is(err, net.ErrClosed) {
									t.Errorf("close websocket: %v", err)
								}
							}()
							_, raw, err = peer.Read(ctx)
							// A native turn takes its slot using the actual handshake credential.
							// Capacity or an unconfirmed turn can stop it before response.create.
							closed := errors.Is(err, io.EOF) || strict && coderws.CloseStatus(err) == coderws.StatusNormalClosure
							if (held || strict) && index < 2 && len(raw) == 0 && closed && ctx.Err() == nil {
								mu.Lock()
								handshakeOnly[index]++
								mu.Unlock()
								return
							}
						} else {
							raw, err = io.ReadAll(r.Body)
						}
						if err != nil || !gjson.ValidBytes(raw) || (native && gjson.GetBytes(raw, "type").String() != "response.create") || !gjson.GetBytes(raw, "input").Exists() || gjson.GetBytes(raw, "model").String() != "gpt-5.1" {
							t.Errorf("expected a complete Responses request via %s: %v", name, err)
							return
						}
						mu.Lock()
						received = append(received, index)
						n := len(received)
						backup := accountIDs[1]
						mu.Unlock()
						if (interrupt == "tool" || repriceFunction || toolRound && n == 3) && gjson.GetBytes(raw, "tools.0.name").String() != "lookup" {
							t.Error("client function missing at receiver")
						}
						input := gjson.GetBytes(raw, "input")
						if repriceFunction {
							tools := gjson.GetBytes(raw, "tools")
							if len(tools.Array()) != 1 || tools.Get("0.type").String() != "function" || tools.Get("0.name").String() != "lookup" {
								t.Error("an eligible retry must retain the requested function")
							}
						}
						if reconnect && n == 4 {
							previous := gjson.GetBytes(raw, "previous_response_id")
							switch {
							case strict:
								if previous.Exists() || !input.IsArray() || len(input.Array()) != 3 || input.Get("0.role").String() != "user" || input.Get("0.content").String() != "synthetic" ||
									input.Get("1.type").String() != "function_call" || input.Get("1.call_id").String() != "call_lookup" || input.Get("1.name").String() != "lookup" ||
									input.Get("2.type").String() != "function_call_output" || input.Get("2.call_id").String() != "call_lookup" || input.Get("2.output").String() != "0.00040000" {
									t.Error("only the explicitly supplied complete history may reach the priced account")
								}
							case toolRound:
								if previous.String() != previousID || !input.IsArray() || len(input.Array()) != 1 || input.Get("0.type").String() != "function_call_output" ||
									input.Get("0.call_id").String() != "call_lookup" || input.Get("0.output").String() != "0.00040000" {
									t.Error("the producer must receive exactly one result of the original lookup")
								}
							case wsMode == service.OpenAIWSIngressModeHTTPBridge:
								// The opt-in readable rebuild explicitly detaches the pointer.
								if previous.Exists() || !input.IsArray() || len(input.Array()) != 1 || input.Get("0.role").String() != "user" || input.Get("0.content").String() != "synthetic" {
									t.Error("readable rebuild must retain just the supplied user text")
								}
							default:
								if previous.String() != previousID || input.String() != "synthetic" {
									t.Error("continuation lost its original response or input")
								}
							}
						} else if input.String() != "synthetic" {
							t.Errorf("unexpected input on attempt %d", n)
						}
						if pool != nil && n <= tc.wantSends {
							if owner, readErr := g.cache.GetSessionAccountID(ctx, group.ID, sessionKey); !errors.Is(readErr, service.ErrStickySessionNotFound) {
								t.Errorf("attempt %d: session already bound before completion (owner=%d, err=%v)", n, owner, readErr)
							}
						}
						if n == 1 && interrupt == "lost" {
							panic(http.ErrAbortHandler) // Close after receiving the POST, before writing headers.
						}
						if n == 1 && (interrupt == "empty" || interrupt == "silent") {
							if native {
								// Hold the open socket after the complete request, without any events.
								if _, _, err := peer.Read(ctx); err == nil {
									t.Error("unexpected second frame while waiting for first output")
								}
								return
							}
							w.Header().Set("Content-Type", "text/event-stream")
							if err := http.NewResponseController(w).Flush(); err != nil {
								t.Errorf("flush first headers: %v", err)
								return
							}
							if interrupt == "empty" {
								return
							}
						}
						if n <= tc.timeouts || (n == 1 && interrupt == "silent") {
							if native {
								// The complete frame arrived, but the response was lost.
								return
							}
							// Hold headers or the first output until the attempt is canceled.
							select {
							case <-r.Context().Done():
							case <-time.After(6 * time.Second):
								t.Error("timed-out request not canceled")
							}
							return
						}
						if tc.refusal && n == tc.timeouts+1 {
							// Change eligibility after the first send, before its rejection reaches the gateway.
							if pool != nil {
								switch pool.onRefusal {
								case "function_price":
									refresh(1, external[1], "100")
								case "reprice":
									_, err = db.ExecContext(ctx, `UPDATE accounts SET rate_multiplier=0.6 WHERE id=$1`, backup)
								case "revoke":
									_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, backup)
								}
								if err != nil {
									t.Errorf("change backup eligibility: %v", err)
								}
							}
							if native {
								_ = peer.Write(ctx, coderws.MessageText, []byte(`{"type":"error","status_code":429,"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"synthetic refusal"}}`))
								return
							}
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusTooManyRequests)
							_, _ = io.WriteString(w, `{"error":{"type":"rate_limit_error","message":"synthetic refusal"}}`)
							return
						}
						responseID := "resp_" + uuid.NewString()
						output := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"OK"}]}`
						if reconnect && n == 3 {
							responseID = previousID
							if toolRound {
								output = completedCall
							}
						}
						// The replacement has no cache report on its first success.
						// Report a real zero on reconnect, then a hit on continuation.
						details := ""
						if cacheRound && n == 3 {
							details = `,"input_tokens_details":{"cached_tokens":0}`
						} else if cacheRound && n == 4 {
							details = `,"input_tokens_details":{"cached_tokens":60}`
						}
						body := `{"id":"` + responseID + `","object":"response","model":"` + tc.reported + `","status":"completed","output":[` + output + `],"usage":{"input_tokens":100,"output_tokens":50,"total_tokens":150` + details + `}}`
						if !native {
							w.Header().Set("X-Request-Id", uuid.NewString())
						}
						if !stream && !transport.bufferedSSE {
							w.Header().Set("Content-Type", "application/json")
							_, _ = io.WriteString(w, body)
							return
						}
						events := []string{`{"type":"response.output_text.delta","delta":"OK"}`, `{"type":"response.completed","response":` + body + `}`}
						if conflictingModels {
							// Audit the terminal declaration, but don't price this conflicting stream at half cost.
							created := `{"type":"response.created","response":{"id":"` + responseID + `","model":"gpt-5.1","status":"in_progress"}}`
							events = append([]string{created}, events...)
						}
						if toolRound && n == 3 {
							events = events[1:]
						}
						if tc.refusal && n == 2 && interrupt != "" {
							events = []string{`{"type":"response.output_text.delta","delta":"partial fixture"}`}
							if interrupt == "tool" {
								events[0] = `{"type":"response.output_item.done","output_index":0,"item":` + completedCall + `}`
							}
							switch interrupt {
							case "truncated", "cancel": // End at the partial output.
							case "incomplete", "cancelled":
								events = append(events, fmt.Sprintf(`{"type":"response.%s","response":{"id":"resp_interrupted","model":"gpt-5.1","status":"%s"}}`, interrupt, interrupt))
							default:
								usage := ""
								switch interrupt {
								case "empty_usage":
									usage = `,"usage":{}`
								case "zero_usage":
									usage = `,"usage":{"input_tokens":0,"output_tokens":0}`
								case "billed":
									usage = `,"usage":{"input_tokens":100,"output_tokens":50,"total_tokens":150}`
								}
								events = append(events, `{"type":"response.failed","response":{"id":"resp_interrupted","model":"gpt-5.1","status":"failed","error":{"code":"server_error","message":"failure after output"}`+usage+`}}`)
							}
						}
						if !native {
							w.Header().Set("Content-Type", "text/event-stream")
						}
						for _, event := range events {
							if native {
								err = peer.Write(ctx, coderws.MessageText, []byte(event))
							} else {
								_, err = fmt.Fprintf(w, "data: %s\n\n", event)
								if err == nil {
									err = http.NewResponseController(w).Flush()
								}
							}
							if err != nil {
								t.Errorf("send response via %s: %v", name, err)
								return
							}
						}
						if disconnect != nil && n == 2 {
							select {
							case <-disconnect:
							case <-ctx.Done():
								t.Error("client did not cancel after output")
							}
						}
					}))
					t.Cleanup(upstream.Close)
					urls[site] = upstream.URL
				}
				var replacement *service.ProcurementSourceMapping
				for index, site := range sites {
					rate := rates[index]
					credentials := map[string]any{"base_url": urls[site], "api_key": secrets[index]}
					memberships := []int64{group.ID}
					if pool != nil {
						credentials["header_override_enabled"] = true
						credentials["header_overrides"] = map[string]any{service.APIKeyGroupHeader: external[index]}
						memberships = append(memberships, sourceIDs[index])
					}
					account := &service.Account{Name: fmt.Sprintf("%s-%d", group.Name, index), Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
						Schedulable: true, Concurrency: 2, Priority: index + 1, RateMultiplier: &rate,
						Credentials: credentials, Extra: map[string]any{service.AccountCostMultiplierExtraKey: .05}}
					if strict {
						account.Extra[service.UpstreamBillingProbeEnabledExtraKey] = true
						account.Extra[service.UpstreamBillingRateSyncEnabledExtraKey] = true
					}
					if wsMode != "" {
						account.Extra["openai_responses_supported"] = true
						account.Extra["openai_apikey_responses_websockets_v2_enabled"] = true
						account.Extra["openai_apikey_responses_websockets_v2_mode"] = wsMode
					}
					require.NoError(t, g.accounts.Create(ctx, account))
					require.NoError(t, g.accounts.BindGroups(ctx, account.ID, memberships))
					if pool != nil {
						code := fmt.Sprintf("site-%d-%d", user.ID, site)
						mapping, err := mappings.CreateProcurementSourceMapping(ctx, domain.ProcurementSourceMappingCommand{
							Version: 1, SiteCode: code, SiteName: code, Platform: group.Platform, ExternalGroupID: external[index],
							LocalGroupID: sourceIDs[index], AccountID: account.ID, Confirm: true})
						require.NoError(t, err)
						if index == 1 {
							replacement = mapping
						}
					}
					mu.Lock()
					accountIDs[index] = account.ID
					mu.Unlock()
				}
				checkQuote := func(capability, want, sourceReason string) {
					t.Helper()
					scope := service.AvailabilityRequestScope{Version: 2, Capability: capability, Model: "gpt-5.1", Protocol: protocol, Stream: stream, ServiceTier: "unspecified", ReasoningEffort: "unspecified"}
					if capability == "client_function" {
						scope.Version = 5
					}
					g.checkFixedQuote(t, ctx, group.ID, replacement, scope, want, sourceReason)
				}
				if strict {
					defer func() {
						pricing.mu.Lock()
						defer pricing.mu.Unlock()
						assert.Equal(t, pricing.refreshes, pricing.billing, "previews and customer traffic cannot refresh prices")
						assert.Equal(t, pricing.refreshes, pricing.balances)
					}()
					otherOutput := ""
					if repriceFunction {
						otherOutput = "4"
					}
					refresh(0, external[0], otherOutput)
					refresh(1, external[1], "4")
					refresh(2, external[2], otherOutput)
					want := "pass"
					if tc.byResponse {
						want = "unknown"
					}
					checkQuote("text", want, "source_scope_matching")
					checkQuote("client_function", want, "source_scope_matching")
				}
				fields := `"model":"gpt-5.1","input":"synthetic"`
				switch tc.name {
				case "fixed_strict_search":
					fields += `,"tools":[{"type":"web_search"}]`
				case "fixed_strict_image":
					fields = `"model":"gpt-5.1","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]}]`
				}
				if interrupt == "tool" || repriceFunction {
					fields += lookup
				} else if interrupt == "silent" {
					fields += `,"reasoning":{"effort":"high"}`
				}
				send := func() (string, int, coderws.StatusCode) {
					t.Helper()
					if wsMode != "" {
						reply, closeCode := g.sendWS(t, ctx, key.Key, session, `{"type":"response.create",`+fields+`}`, disconnect)
						return reply, 0, closeCode
					}
					req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", strings.NewReader(fmt.Sprintf(`{%s,"stream":%t}`, fields, stream)))
					req.Header.Set("Authorization", "Bearer "+key.Key)
					req.Header.Set("Content-Type", "application/json")
					if pool != nil {
						req.Header.Set("Session_id", session)
					}
					rec := httptest.NewRecorder()
					g.router.ServeHTTP(rec, req)
					return rec.Body.String(), rec.Code, 0
				}
				reply, status, wsStatus := send()
				require.NoError(t, ctx.Err())
				if repriceFunction {
					checkQuote("text", "pass", "source_scope_matching")
					checkQuote("client_function", "fail", "source_scope_matching")
				}
				if held && native {
					require.Eventually(t, func() bool {
						mu.Lock()
						defer mu.Unlock()
						return handshakeOnly == [2]int{1, 1}
					}, time.Second, 5*time.Millisecond, "expected one handshake without a generation per A group")
				}
				if releaseHeld != nil {
					if held {
						_, _, err = g.otherNode.AcquireUpstreamKeySlots(ctx, fp)
						require.ErrorIs(t, err, service.ErrUpstreamKeyCapacity, "do not release the other node's slot")
						releaseHeld()
					}
					_, release, err := g.otherNode.AcquireUpstreamKeySlots(ctx, fp)
					require.NoError(t, err, "shared slot must be reusable after the last turn")
					require.NotNil(t, release)
					release()
				}
				sent := func() []int {
					mu.Lock()
					defer mu.Unlock()
					return append([]int(nil), received...)
				}
				attempts := sent()
				require.Len(t, attempts, tc.wantSends, "HTTP=%d WS=%d reply=%s", status, wsStatus, reply)
				if pool != nil {
					require.Equal(t, pool.want, attempts)
					require.NotContains(t, reply, "synthetic refusal")
					for _, secret := range secrets {
						require.False(t, strings.Contains(reply, secret), "internal credential in public response")
					}
					require.NotContains(t, reply, group.Name)
					owner, err := g.cache.GetSessionAccountID(ctx, group.ID, sessionKey)
					if tc.wantUnits == 0 || interrupt != "" {
						require.ErrorIs(t, err, service.ErrStickySessionNotFound, "failed turn pinned account %d", owner)
					} else {
						require.NoError(t, err)
						require.Equal(t, accountIDs[attempts[len(attempts)-1]], owner, "only the completed turn may bind a new session")
					}
				}
				seen := map[int]bool{}
				for _, index := range attempts {
					require.False(t, seen[index], "failover must use a different account")
					seen[index] = true
				}
				var wantRows int
				if tc.wantUnits > 0 {
					wantRows = 1
				}
				if tc.wantUnits == 0 || interrupt != "" {
					require.NotContains(t, reply, `"response.completed"`)
					if interrupt != "" && tc.refusal {
						marker := "partial fixture"
						if interrupt == "tool" {
							marker = "call_lookup"
						}
						require.Equal(t, 1, strings.Count(reply, marker), reply)
						require.NotContains(t, reply, `"OK"`)
						if interrupt == "incomplete" || interrupt == "cancelled" {
							require.Equal(t, 1, strings.Count(reply, `"response.`+interrupt+`"`), reply)
						} else if interrupt != "truncated" && interrupt != "cancel" {
							require.Equal(t, 1, strings.Count(reply, `"response.failed"`), reply)
						}
					} else if interrupt != "" {
						if wsMode != "" {
							require.True(t, wsStatus == coderws.StatusInternalError || strings.Contains(reply, `"error"`), "WS=%d reply=%s", wsStatus, reply)
						} else if interrupt == "submitted" || interrupt == "silent" {
							require.Equal(t, http.StatusGatewayTimeout, status, reply)
						} else {
							require.Equal(t, http.StatusBadGateway, status, reply)
						}
					} else if wsMode != "" {
						require.Equal(t, coderws.StatusTryAgainLater, wsStatus, reply)
					} else if strict && !tc.refusal {
						require.Equal(t, http.StatusServiceUnavailable, status, reply)
					} else if held {
						require.Equal(t, http.StatusServiceUnavailable, status, reply)
						require.Contains(t, reply, string(service.UpstreamKeyAdmissionReason))
					} else if tc.refusal {
						require.Equal(t, http.StatusTooManyRequests, status)
					} else {
						require.Equal(t, http.StatusBadGateway, status)
					}
				} else {
					if wsMode == "" {
						require.Equal(t, http.StatusOK, status)
					}
					if stream {
						require.Equal(t, 1, strings.Count(reply, `"response.completed"`), "WS=%d reply=%s", wsStatus, reply)
					} else {
						require.Equal(t, "completed", gjson.Get(reply, "status").String())
					}
				}
				for _, id := range accountIDs {
					used, err := g.slots.GetAccountConcurrency(ctx, id)
					require.NoError(t, err)
					require.Zero(t, used)
				}
				userSlots, err := g.slots.GetUserConcurrency(ctx, user.ID)
				require.NoError(t, err)
				require.Zero(t, userSlots)
				keySlots, err := g.concurrency.GetAPIKeyConcurrencyBatch(ctx, []int64{key.ID})
				require.NoError(t, err)
				require.Zero(t, keySlots[key.ID])

				standard := tc.wantBase * float64(tc.wantUnits)
				income, estimate := .2*standard, .05*standard
				if pool != nil && wantRows != 0 {
					// The final fixed account's rate, not the saved .05 estimate.
					estimate = rates[pool.want[len(pool.want)-1]] * standard
				}
				debit := checkProfitSettlement(t, ctx, db, key.ID, wantRows, income)
				var usageID int64
				if wantRows == 1 {
					var finalID int64
					var requestID, charged, reported string
					var payer *int64
					var wallet *string
					var mismatch bool
					var input, output int
					var inputCost, outputCost, total, actual, quote float64
					require.NoError(t, db.QueryRowContext(ctx, `SELECT l.id,l.account_id,l.request_id,l.upstream_response_model,l.upstream_model_mismatch,l.input_tokens,l.output_tokens,l.input_cost,l.output_cost,l.total_cost,l.actual_cost,
                        q.quoted_actual_cost,q.canonical_actual_cost::text,q.debited_user_id,q.wallet_debit::text
                        FROM usage_logs l JOIN usage_billing_quotes q USING(api_key_id,request_id)
                        JOIN usage_billing_dedup d USING(api_key_id,request_id)
                        WHERE l.api_key_id=$1 AND l.user_id=$2 AND l.group_id=$3`, key.ID, user.ID, group.ID).
						Scan(&usageID, &finalID, &requestID, &reported, &mismatch, &input, &output, &inputCost, &outputCost, &total, &actual, &quote, &charged, &payer, &wallet))
					require.Equal(t, accountIDs[attempts[len(attempts)-1]], finalID)
					require.Equal(t, tc.reported, reported)
					require.Equal(t, tc.reported != "gpt-5.1", mismatch)
					if interrupt == "zero_usage" {
						require.Zero(t, input)
						require.Zero(t, output)
					} else {
						require.Equal(t, []int{100, 50}, []int{input, output})
					}
					require.InDeltaSlice(t, []float64{tc.wantBase / 2, tc.wantBase / 2, standard, income, income}, []float64{inputCost, outputCost, total, actual, quote}, 1e-10)
					require.Equal(t, debit, charged)
					if income > 0 {
						require.Equal(t, &user.ID, payer)
						require.Equal(t, &debit, wallet)
						require.Equal(t, []service.UsageSettledDebit{{UsageID: usageID, APIKeyID: key.ID, UserID: user.ID, RequestID: requestID, Amount: debit, Currency: "USD"}}, g.receipts(t, ctx, user.ID, usageID))
					} else {
						require.Nil(t, payer)
						require.Nil(t, wallet)
						require.Empty(t, g.receipts(t, ctx, user.ID, usageID))
					}
					require.Empty(t, g.receipts(t, ctx, user.ID+1, usageID))
					var source string
					var cost float64
					require.NoError(t, db.QueryRowContext(ctx, `SELECT procurement_source,procurement_amount FROM account_profit_events WHERE group_id=$1 AND account_id=$2`, group.ID, finalID).Scan(&source, &cost))
					wantSource := "snapshot"
					if pool != nil {
						wantSource = "account_debit"
					}
					require.Equal(t, wantSource, source)
					require.InDelta(t, estimate, cost, 1e-10)
				}
				g.checkProfitReport(t, ctx, group.ID, len(attempts), wantRows, standard, income, estimate)
				if reconnect {
					// Reconnect with the same session, not the same socket. Both
					// accounts can now succeed; the healthy replacement should win.
					fields += `,"store":true`
					if toolRound {
						fields += lookup
					}
					next, _, _ := send()
					require.Contains(t, next, `"completed"`)
					require.Contains(t, next, previousID)
					require.Equal(t, []int{0, 1, 1}, sent())
					checkProfitSettlement(t, ctx, db, key.ID, 2, 2*income)

					// A pointer is not a portable transcript. Pause its creator while
					// the other group is healthy, then resume on the original route.
					owners := service.NewOpenAIWSStateStore(g.cache)
					owner, found, err := owners.GetResponseOwner(ctx, group.ID, previousID)
					require.NoError(t, err)
					require.True(t, found)
					require.Equal(t, user.ID, owner.UserID)
					require.Equal(t, accountIDs[1], owner.Scope.AccountID)
					var functionResult string
					if toolRound {
						// Execute the local client function once. Retry only its result.
						require.Equal(t, 1, strings.Count(next, `"call_lookup"`))
						receipts := g.receipts(t, ctx, user.ID, usageID)
						require.Len(t, receipts, 1)
						functionResult = `{"type":"function_call_output","call_id":"call_lookup","output":"` + receipts[0].Amount + `"}`
						fields = `"model":"gpt-5.1","store":true,"input":[` + functionResult + `]`
					}
					fields += `,"previous_response_id":"` + previousID + `"`
					require.NoError(t, g.accounts.SetSchedulable(ctx, accountIDs[1], false))
					blocked, code, _ := send()
					require.Equal(t, []int{0, 1, 1}, sent(), "must not replay a continuation as a new request")
					require.Equal(t, "encrypted_agent_recovery_owner_unavailable", gjson.Get(blocked, "error.code").String(), blocked)
					if wsMode == "" {
						require.Equal(t, http.StatusConflict, code, blocked)
					} else {
						require.Equal(t, "error", gjson.Get(blocked, "type").String(), blocked)
						require.Equal(t, int64(http.StatusConflict), gjson.Get(blocked, "status").Int(), blocked)
					}
					checkProfitSettlement(t, ctx, db, key.ID, 2, 2*income)
					retained, found, err := owners.GetResponseOwner(ctx, group.ID, previousID)
					require.NoError(t, err)
					require.True(t, found)
					require.Equal(t, owner, retained)
					require.NoError(t, g.accounts.SetSchedulable(ctx, accountIDs[1], true))
					if wsMode == service.OpenAIWSIngressModeHTTPBridge {
						// A new bridge cannot reconstruct a prior socket's transcript.
						// Preserving a stored pointer requires explicit compatibility.
						denied, _, deniedCode := send()
						require.Equal(t, coderws.StatusPolicyViolation, deniedCode, denied)
						require.Equal(t, []int{0, 1, 1}, sent())
						checkProfitSettlement(t, ctx, db, key.ID, 2, 2*income)
						settings := repository.NewSettingRepository(client)
						require.NoError(t, settings.Set(ctx, service.SettingKeyOpenAI409OmitEncryptedHistoryEnabled, "true"))
						defer func() {
							require.NoError(t, settings.Delete(ctx, service.SettingKeyOpenAI409OmitEncryptedHistoryEnabled))
						}()
					}
					if strict {
						// A pointer hides unpriced input, even with a valid owner. The
						// next request supplies the history explicitly, not via a retry.
						checkDenied := func() {
							t.Helper()
							denied, status, closeCode := send()
							require.Equal(t, []int{0, 1, 1}, sent(), "HTTP=%d WS=%d", status, closeCode)
							require.NotContains(t, denied, `"completed"`)
							require.True(t, status == http.StatusServiceUnavailable || closeCode == coderws.StatusTryAgainLater || gjson.Get(denied, "type").String() == "error", "HTTP=%d WS=%d", status, closeCode)
							checkProfitSettlement(t, ctx, db, key.ID, 2, 2*income)
							retained, found, err := owners.GetResponseOwner(ctx, group.ID, previousID)
							require.NoError(t, err)
							require.True(t, found)
							require.Equal(t, owner, retained)
						}
						checkDenied()
						fields = `"model":"gpt-5.1","input":[{"role":"user","content":"synthetic"},` + completedCall + `,` + functionResult + `]`
						refresh(1, external[1], "")
						checkQuote("text", "pass", "source_scope_matching")
						checkQuote("client_function", "unknown", "model_scope_not_declared")
						checkDenied()
						refresh(1, external[1], "100")
						checkQuote("text", "pass", "source_scope_matching")
						checkQuote("client_function", "fail", "source_scope_matching")
						checkDenied()
						refresh(1, external[0], "4") // A/43 now answers as A/42.
						checkQuote("text", "unknown", "quote_failed")
						checkQuote("client_function", "unknown", "quote_failed")
						checkDenied()
						refresh(1, external[1], "4")
						checkQuote("text", "pass", "source_scope_matching")
						checkQuote("client_function", "pass", "source_scope_matching")
					}
					resumed, _, resumedCode := send()
					require.Contains(t, resumed, `"completed"`, "close=%d sends=%v", resumedCode, sent())
					require.NotContains(t, resumed, `"function_call"`)
					require.Equal(t, []int{0, 1, 1, 1}, sent())
					if cacheRound {
						g.checkContinuationCache(t, ctx, db, key, accountIDs[0], accountIDs[1])
					} else {
						checkProfitSettlement(t, ctx, db, key.ID, 3, 3*income)
					}
				}
			})
		}
	}
}
