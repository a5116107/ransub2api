//go:build integration

package repository

import (
	"context"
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
	"github.com/Wei-Shaw/sub2api/internal/service"
	redisclient "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestCNProviderIndependentProcessesPreserveQueueAge(t *testing.T) {
	const original, addedPerWave, waves, failures = 100, 10, 5, 10
	const total = original + (waves-1)*addedPerWave
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	options := *integrationRedis.Options()
	options.DB = 10
	rdb := redisclient.NewClient(&options)
	t.Cleanup(func() { _ = rdb.Close() })
	size, err := rdb.DBSize(ctx).Result()
	require.NoError(t, err)
	require.Zero(t, size)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, rdb.FlushDB(cleanup).Err())
	})
	var calls [total]atomic.Int64
	var invalid, failed atomic.Int64
	var recovering atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index, err := strconv.Atoi(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer cn-age-fixture-"))
		if err != nil || index < 0 || index >= len(calls) || r.Method != http.MethodGet || r.URL.Path != "/tenant/user/balance" {
			invalid.Add(1)
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		calls[index].Add(1)
		if !recovering.Load() && index < failures {
			failed.Add(1)
			http.Error(w, "fixture supplier unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"10"}]}`)
	}))
	t.Cleanup(server.Close)
	accounts := NewAccountRepository(client, db, nil)
	var ids [total]int64
	var before [total]string
	create := func(from, to int) {
		t.Helper()
		for i := from; i < to; i++ {
			a := &service.Account{Name: fmt.Sprintf("cn-age-%d", i), Platform: service.PlatformDeepseek,
				Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"api_key": fmt.Sprintf("cn-age-fixture-%d", i), "base_url": server.URL + "/tenant", "account_mode": service.AccountModePayG},
				Extra:       map[string]any{"manual_note": "preserved"}}
			require.NoError(t, accounts.Create(ctx, a))
			ids[i] = a.ID
			// The existing revision trigger also advances on balance extra writes.
			// Protect actual configuration, not that observation-write metadata.
			require.NoError(t, db.QueryRowContext(ctx, `SELECT (to_jsonb(a)-'extra'-'updated_at'-'ai_ops_revision')::text FROM accounts a WHERE id=$1`, a.ID).Scan(&before[i]))
		}
	}
	create(0, original)
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay = 20
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	command := monitoringBudgetNodeCommand{Mode: "cn", DSN: monitoringBudgetNodeDSN(t, db), RedisAddress: options.Addr, RedisDB: options.DB, Requests: 1}
	previousPID := 0
	run := func(capacity int64) {
		t.Helper()
		if policy.RequestsPerDay != capacity {
			policy.RequestsPerDay = capacity
			policy, err = budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
		}
		replies := make(chan monitoringBudgetNodeReply, 1)
		node := startMonitoringBudgetNode(t, command, replies)
		require.NotEqual(t, previousPID, node.pid)
		previousPID = node.pid
		require.Equal(t, http.StatusOK, receiveMonitoringBudgetReply(t, replies).Status)
		node.wait()
		summary, err := budget.Summary(ctx)
		require.NoError(t, err)
		require.Equal(t, capacity, summary.DayUsed)
		require.Zero(t, summary.ActiveRequests)
		require.Zero(t, summary.UsagePending)
		require.Zero(t, summary.UsageUnknown)
		require.Zero(t, summary.DayTokens)
		require.Zero(t, monitoringFairWaiters(t, db))
		var physical int64
		for i := range calls {
			physical += calls[i].Load()
		}
		require.Equal(t, capacity, physical, "the persisted budget must equal real supplier calls, including supplier failures")
	}
	for wave := range waves {
		if wave > 0 {
			create(original+(wave-1)*addedPerWave, original+wave*addedPerWave)
		}
		capacity := int64((wave + 1) * 20)
		run(capacity)
		unique := 0
		for i := range calls {
			count := calls[i].Load()
			if count > 0 {
				unique++
			}
			require.LessOrEqual(t, count, int64(1), "rebuilding a native node must not repeat the low-ID prefix while old work remains")
			if i >= original {
				require.Zero(t, count, "new inventory must not jump ahead of the original unserved age")
			}
		}
		require.EqualValues(t, capacity, unique, "restored capacity must advance older unserved bindings even as new inventory arrives")
	}
	require.EqualValues(t, failures, failed.Load(), "early supplier failures consumed their turn without starving the rest of the original inventory")
	var previous [total]int64
	for i := range calls {
		previous[i] = calls[i].Load()
		if i < failures {
			var observed bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT extra->>'deepseek_balance_updated_at' IS NOT NULL FROM accounts WHERE id=$1`, ids[i]).Scan(&observed))
			require.False(t, observed, "supplier failure must not manufacture a successful balance observation")
		}
	}
	// New bindings join at their persisted birth age, not before every older
	// review. With fixed inventory, one full inventory's restored capacity must
	// serve every age once, even across restarts and prior supplier failures.
	recovering.Store(true)
	for capacity := original + 20; capacity <= original+total; capacity += 20 {
		run(int64(capacity))
		for i := range calls {
			require.LessOrEqual(t, calls[i].Load(), previous[i]+1, "new process and required reviews cannot monopolize another full turn")
		}
	}
	for i, id := range ids {
		require.Equal(t, previous[i]+1, calls[i].Load(), "one full inventory's capacity must cover both original and newly added bindings")
		var changed string
		var valid bool
		require.NoError(t, db.QueryRowContext(ctx, `SELECT (SELECT COALESCE(jsonb_agg(k ORDER BY k),'[]'::jsonb)::text
 FROM jsonb_object_keys(to_jsonb(a)-'extra'-'updated_at'-'ai_ops_revision') AS k WHERE to_jsonb(a)->k IS DISTINCT FROM $2::jsonb->k),
 (extra->>'deepseek_balance')::numeric=10 AND extra->>'manual_note'='preserved' AND extra->>'deepseek_balance_updated_at' IS NOT NULL
 FROM accounts a WHERE id=$1`, id, before[i]).Scan(&changed, &valid))
		require.Equal(t, "[]", changed, "monitoring must preserve credentials, manual restrictions and account configuration; report changed field names only")
		require.True(t, valid, "the original supplier parser and persistence must recover every binding")
	}
	var downstream int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&downstream))
	require.Zero(t, downstream)
	require.Zero(t, invalid.Load())
	t.Log("native CN processes preserved 100 original bindings ahead of forty newly added keys, ten supplier failures never monopolized budget; the next 140 calls covered every original and new binding exactly once after recovery; 240 actual management calls, original account configuration and zero generated tokens/downstream charges/leaked tickets")
}

func TestCNProviderQuotaAuthorityHTTPPostgresRecovery(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	fixtures := []struct{ platform, base, host, path, body string }{
		{service.PlatformZhipu, "https://open.bigmodel.cn/api/coding/paas/v4", "open.bigmodel.cn", "/api/monitor/usage/quota/limit", `{"success":true,"data":{"limits":[{"type":"TOKENS_LIMIT","unit":3,"percentage":25}]}}`},
		{service.PlatformZhipu, "https://API.Z.AI:443/api/coding/paas/v4", "api.z.ai", "/api/monitor/usage/quota/limit", `{"success":true,"data":{"limits":[{"type":"TOKENS_LIMIT","unit":3,"percentage":25}]}}`},
		{service.PlatformMiniMax, "https://API.MINIMAX.IO:443/anthropic", "api.minimax.io", "/v1/api/openplatform/coding_plan/remains", `{"model_remains":[{"model_name":"general","current_interval_remaining_percent":75}]}`},
		{service.PlatformMiniMax, "https://api.minimaxi.com/v1", "api.minimaxi.com", "/v1/api/openplatform/coding_plan/remains", `{"model_remains":[{"model_name":"general","current_interval_remaining_percent":75}]}`},
		{service.PlatformMiniMax, "https://api.minimax.com/v1", "api.minimaxi.com", "/v1/api/openplatform/coding_plan/remains", `{"model_remains":[{"model_name":"general","current_interval_remaining_percent":75}]}`},
	}
	var calls [5]atomic.Int64
	var invalid atomic.Int64
	upstream := monitoringBudgetTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		index, err := strconv.Atoi(strings.TrimPrefix(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "quota-authority-fixture-"))
		if err != nil || index < 0 || index >= len(fixtures) {
			invalid.Add(1)
			http.Error(w, "invalid local quota credential", http.StatusBadRequest)
			return
		}
		fixture := fixtures[index]
		auth, query := fmt.Sprintf("Bearer quota-authority-fixture-%d", index), ""
		if fixture.platform == service.PlatformZhipu {
			auth, query = fmt.Sprintf("quota-authority-fixture-%d", index), "type=2"
			if r.Header.Get("bigmodel-organization") != "fixture-org" || r.Header.Get("bigmodel-project") != "fixture-project" {
				invalid.Add(1)
			}
		}
		if r.Method != http.MethodGet || r.Host != fixture.host || r.URL.Path != fixture.path || r.URL.RawQuery != query || r.Header.Get("Authorization") != auth {
			invalid.Add(1)
			http.Error(w, "quota route or headers changed", http.StatusBadRequest)
			return
		}
		calls[index].Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, fixture.body)
	})
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RequestsPerDay = 10
	_, err := budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	accounts := newAccountRepositoryWithSQL(client, db, nil)
	svc := service.NewCNProviderQuotaService(accounts, nil, upstream, &config.Config{})
	quotaBudget := service.NewMonitoringProbeBudgetService(budget)
	for index, fixture := range fixtures {
		t.Run(fixture.host+fmt.Sprint(index), func(t *testing.T) {
			account := &service.Account{Name: fmt.Sprintf("quota-authority-%d", index), Platform: fixture.platform,
				Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: false, Concurrency: 1,
				Credentials: map[string]any{"api_key": fmt.Sprintf("quota-authority-fixture-%d", index), "base_url": fixture.base,
					"account_mode": service.AccountModeCoding, "zhipu_organization": "fixture-org", "zhipu_project": "fixture-project"},
				Extra: map[string]any{"manual_note": "preserved"}}
			require.NoError(t, accounts.Create(ctx, account))
			run := func(byID bool) (*service.CNProviderQuotaProbeResult, error) {
				t.Helper()
				callCtx := quotaBudget.Context(t.Context(), "https://"+fixture.host, false)
				if byID {
					return svc.QueryUsage(callCtx, account.ID)
				}
				current, loadErr := accounts.GetByID(t.Context(), account.ID)
				require.NoError(t, loadErr)
				return svc.QueryUsageForAccount(callCtx, current)
			}
			result, err := run(true)
			require.NoError(t, err)
			require.True(t, result.Success && result.Persisted)
			require.EqualValues(t, 1, calls[index].Load())
			before, err := accounts.GetByID(t.Context(), account.ID)
			require.NoError(t, err)
			var evidence string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT extra::text FROM accounts WHERE id=$1`, account.ID).Scan(&evidence))
			beforeBudget, err := budget.Summary(ctx)
			require.NoError(t, err)
			for _, base := range []string{"https://" + fixture.host + ".relay.invalid/v1", "https://relay.invalid/" + fixture.host + "/v1", "https://relay.invalid/?host=" + fixture.host, "http://" + fixture.host + "/v1"} {
				credentials := make(map[string]any, len(before.Credentials))
				for key, value := range before.Credentials {
					credentials[key] = value
				}
				credentials["base_url"] = base
				require.NoError(t, accounts.UpdateCredentials(ctx, account.ID, credentials))
				for _, byID := range []bool{true, false} {
					_, err := run(byID)
					require.ErrorContains(t, err, "CN_QUOTA_NOT_CODING_PLAN")
				}
				var unchanged bool
				require.NoError(t, db.QueryRowContext(ctx, `SELECT extra=$2::jsonb AND NOT schedulable FROM accounts WHERE id=$1`, account.ID, evidence).Scan(&unchanged))
				require.True(t, unchanged, "untrusted quota routing must preserve evidence and manual scheduling restrictions")
			}
			require.EqualValues(t, 1, calls[index].Load(), "rejected provider identity must not emit any HTTP")
			afterBudget, err := budget.Summary(ctx)
			require.NoError(t, err)
			require.Equal(t, beforeBudget.DayUsed, afterBudget.DayUsed, "zero-send rejections do not consume quota")
			require.NoError(t, accounts.UpdateCredentials(ctx, account.ID, before.Credentials))
			result, err = run(false)
			require.NoError(t, err)
			require.True(t, result.Success && result.Persisted)
			require.EqualValues(t, 2, calls[index].Load())
			current, err := accounts.GetByID(ctx, account.ID)
			require.NoError(t, err)
			require.Equal(t, float64(25), current.Extra[fixture.platform+"_5h_used_percent"])
			require.Equal(t, "preserved", current.Extra["manual_note"])
			require.False(t, current.Schedulable)
		})
	}
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 10, summary.DayUsed)
	require.Zero(t, summary.ActiveRequests)
	require.Zero(t, summary.UsagePending)
	require.Zero(t, summary.UsageUnknown)
	require.Zero(t, summary.DayTokens)
	require.Zero(t, monitoringFairWaiters(t, db))
	require.Zero(t, invalid.Load())
	var downstream int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&downstream))
	require.Zero(t, downstream)
	t.Log("five official quota authorities: 10 actual TLS GETs equal saved budget; 40 rejected ID/loaded relay lookups emitted zero HTTP and preserved evidence/manual restrictions; official recovery kept raw Zhipu authorization/team headers and original 25-percent snapshots")
}

func TestCNProviderIndependentProcessesDoNotDuplicateCycle(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	options := *integrationRedis.Options()
	options.DB = 9
	rdb := redisclient.NewClient(&options)
	t.Cleanup(func() { _ = rdb.Close() })
	size, err := rdb.DBSize(ctx).Result()
	require.NoError(t, err)
	require.Zero(t, size)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, rdb.FlushDB(cleanup).Err())
	})
	var mu sync.Mutex
	calls := map[string]int{}
	manual := false
	manualCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index, err := strconv.Atoi(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer fixture-cn-node-"))
		if err != nil || index < 0 || index >= 4 || r.Method != http.MethodGet || r.URL.Path != "/tenant/user/balance" {
			http.Error(w, "invalid CN fixture request", http.StatusBadRequest)
			return
		}
		key := fmt.Sprintf("%d/%d", time.Now().UTC().Truncate(time.Second).Unix(), index)
		mu.Lock()
		if manual {
			manualCalls++
		} else {
			calls[key]++
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"10"}]}`)
	}))
	t.Cleanup(server.Close)
	accounts := NewAccountRepository(client, db, nil)
	var firstID int64
	for i := range 4 {
		account := &service.Account{Name: fmt.Sprintf("cn-node-%d", i), Platform: service.PlatformDeepseek,
			Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 2,
			Credentials: map[string]any{"api_key": fmt.Sprintf("fixture-cn-node-%d", i), "base_url": server.URL + "/tenant", "account_mode": service.AccountModePayG}}
		require.NoError(t, accounts.Create(ctx, account))
		if i == 0 {
			firstID = account.ID
		}
	}
	budget := NewMonitoringProbeBudgetRepository(db)
	policy, err := budget.SaveSettings(ctx, monitoringBudgetPolicy())
	require.NoError(t, err)
	command := monitoringBudgetNodeCommand{Mode: "cn", DSN: monitoringBudgetNodeDSN(t, db), RedisAddress: options.Addr, RedisDB: options.DB, Requests: 1}
	runPair := func(held bool) {
		t.Helper()
		// Keep the short fixture's outbound work away from the UTC edge;
		// duplicate assertions use actual HTTP arrival time, not a fake tick.
		start := time.Now().UTC().Truncate(time.Second).Add(200 * time.Millisecond)
		if !time.Now().Before(start) {
			start = start.Add(time.Second)
		}
		time.Sleep(time.Until(start))
		replies := make(chan monitoringBudgetNodeReply, 2)
		left, right := startMonitoringBudgetNode(t, command, replies), startMonitoringBudgetNode(t, command, replies)
		require.NotEqual(t, left.pid, right.pid)
		for _, node := range []monitoringBudgetNode{left, right} {
			node.wait()
			require.Equal(t, monitoringBudgetNodeReply{Status: http.StatusOK}, receiveMonitoringBudgetReply(t, replies))
		}
		remaining, err := rdb.Exists(ctx, "leader:lock:cn_provider_balance_check").Result()
		require.NoError(t, err)
		if held {
			require.EqualValues(t, 1, remaining, "stopping contenders must preserve the live holder")
		} else {
			require.Zero(t, remaining, "stopped processes must release their running lease")
		}
	}
	physicalCount := func() int64 {
		mu.Lock()
		defer mu.Unlock()
		var total int64
		for _, n := range calls {
			total += int64(n)
		}
		return total
	}
	accountRows := func() string {
		t.Helper()
		var rows string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT json_agg(a ORDER BY id)::text FROM accounts a`).Scan(&rows))
		return rows
	}
	runPair(false)
	firstPhysical := physicalCount()
	require.GreaterOrEqual(t, firstPhysical, int64(8))
	firstRows := accountRows()
	// A live holder gates both independent runners, not ordinary management.
	locks := NewLeaderLockCache(rdb)
	acquired, err := locks.TryAcquireLeaderLock(ctx, "cn_provider_balance_check", "fixture-live-holder", 30*time.Second)
	require.NoError(t, err)
	require.True(t, acquired)
	runPair(true)
	require.Equal(t, firstPhysical, physicalCount())
	require.Equal(t, firstRows, accountRows(), "a peer-owned cycle must not rewrite snapshots or freshness")
	mu.Lock()
	manual = true
	mu.Unlock()
	cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
	upstream := NewHTTPUpstream(cfg)
	native := pr612NativeTransport(t, upstream)
	defer func() {
		native.mu.Lock()
		defer native.mu.Unlock()
		for _, entry := range native.clients {
			entry.client.CloseIdleConnections()
		}
	}()
	result, err := service.NewCNProviderBalanceService(accounts, nil, upstream, cfg).QueryBalance(ctx, firstID)
	require.NoError(t, err)
	require.True(t, result.Success)
	mu.Lock()
	manual = false
	manualCount := manualCalls
	mu.Unlock()
	require.Equal(t, 1, manualCount)
	require.NoError(t, locks.ReleaseLeaderLock(ctx, "cn_provider_balance_check", "fixture-live-holder"))
	// New processes must still honor the actual consumed budget, without
	// refreshing the old rows or writing a false successful observation.
	policy.RequestsPerDay = firstPhysical
	policy, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	pausedRows := accountRows()
	runPair(false)
	require.Equal(t, firstPhysical, physicalCount())
	require.Equal(t, pausedRows, accountRows())
	policy.RequestsPerDay = 10000
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	runPair(false)
	physical := physicalCount()
	require.GreaterOrEqual(t, physical-firstPhysical, int64(8), "fresh independent processes must resume after the budget is restored")
	mu.Lock()
	for key, n := range calls {
		require.Equal(t, 1, n, "CN credential/cycle %s was sent more than once across independent full nodes", key)
	}
	mu.Unlock()
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.Equal(t, physical, summary.DayUsed)
	require.Zero(t, summary.DayTokens)
	require.Zero(t, summary.ActiveRequests)
	require.Zero(t, summary.UsagePending)
	require.Zero(t, summary.UsageUnknown)
	var usage int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&usage))
	require.Zero(t, usage)
	t.Logf("four real-ticker stages / eight independent processes: periodic=%d, manual=%d, tokens=0, active=0, pending=0, unknown=0, downstream_usage=0", physical, manualCalls)
}
