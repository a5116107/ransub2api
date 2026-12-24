//go:build integration

package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	redisclient "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestGroupMonitoringTurnsIndependentProcessesBudgetRotation(t *testing.T) {
	for i, lane := range []string{"v2", "v3"} {
		t.Run(lane, func(t *testing.T) { t.Parallel(); testGroupMonitoringProcessRotation(t, i, lane, "rotation") })
	}
}

func TestGroupMonitoringNativeReviewPriorityAndRebuild(t *testing.T) {
	for i, lane := range []string{"v2", "v3"} {
		t.Run(lane, func(t *testing.T) { t.Parallel(); testGroupMonitoringProcessRotation(t, i, lane, "reviews") })
	}
}

func TestGroupMonitoringModelGrowthAndRecovery(t *testing.T) {
	for i, lane := range []string{"v2", "v3"} {
		t.Run(lane, func(t *testing.T) { t.Parallel(); testGroupMonitoringProcessRotation(t, i, lane, "growth") })
	}
}

func testGroupMonitoringProcessRotation(t *testing.T, i int, lane, scenario string) {
	t.Helper()
	growth, reviews := scenario == "growth", scenario == "reviews"
	// Three batches cover the initial models. Grow twice, up to each product's limit.
	batch, added := 4, 0
	if growth {
		batch, added = 16, 8
		if lane == "v3" {
			batch, added = 20, 20
		}
	}
	targets := 3 * batch
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	options := *integrationRedis.Options()
	options.DB = 12 + i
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
	seen := map[string]int{}
	challenge := regexp.MustCompile(`(\d+) ([+-]) (\d+) = \?`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tenant/v1/responses" || r.Header.Get("Authorization") != "Bearer shared-turn-fixture" {
			http.Error(w, "invalid fixture route", 400)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		var input struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(body, &input) != nil || input.Model == "" {
			http.Error(w, "missing fixture model", 400)
			return
		}
		mu.Lock()
		seen[input.Model]++
		first := seen[input.Model] == 1
		mu.Unlock()
		answer := "21"
		if lane == "v3" {
			matches := challenge.FindAllSubmatch(body, -1)
			if len(matches) == 0 {
				http.Error(w, "missing arithmetic", 400)
				return
			}
			m := matches[len(matches)-1]
			a, _ := strconv.Atoi(string(m[1]))
			b, _ := strconv.Atoi(string(m[3]))
			if string(m[2]) == "-" {
				b = -b
			}
			answer = strconv.Itoa(a + b)
		}
		if growth && first {
			switch input.Model {
			case "rotation-00", "rotation-01", "rotation-02", "rotation-03":
				answer = "wrong"
			}
		}
		text, _ := json.Marshal(answer)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%s}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":3,\"total_tokens\":7}}}\n\n", text)
	}))
	t.Cleanup(server.Close)
	accounts := NewAccountRepository(client, db, nil)
	a := &service.Account{Name: "shared-age-account", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 8,
		Credentials: map[string]any{"api_key": "shared-turn-fixture", "base_url": server.URL + "/tenant/v1"}}
	require.NoError(t, accounts.Create(ctx, a))
	g := &service.Group{Name: "shared-age-group", Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1, SubscriptionType: service.SubscriptionTypeStandard}
	require.NoError(t, NewGroupRepository(client, db).Create(ctx, g))
	_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, a.ID, g.ID)
	require.NoError(t, err)
	var accountBefore string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, a.ID).Scan(&accountBefore))
	require.NoError(t, NewSettingRepository(client).SetMultiple(ctx, map[string]string{service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: lane}))
	var addModels func(from, to int)
	if lane == "v2" {
		repo := NewChannelMonitorV2Repository(db)
		cfg, err := repo.GetConfig(ctx)
		require.NoError(t, err)
		cfg.Enabled = true
		cfg.GroupIDs = []int64{g.ID}
		cfg.CandyProbes = nil
		for i := range cfg.Platforms {
			cfg.Platforms[i].Enabled = cfg.Platforms[i].Platform == service.PlatformOpenAI
		}
		addModels = func(from, to int) {
			t.Helper()
			for n := from; n < to; n++ {
				cfg.CandyProbes = append(cfg.CandyProbes, service.ChannelMonitorV2CandyProbe{GroupID: g.ID, Model: fmt.Sprintf("rotation-%02d", n), ReasoningEffort: "medium", Enabled: true, IntervalMinutes: 1})
			}
			cfg, err = repo.UpdateConfig(ctx, *cfg, cfg.Version)
			require.NoError(t, err)
		}
	} else {
		repo := NewChannelMonitorV3Repository(db)
		cfg, err := repo.GetConfig(ctx)
		require.NoError(t, err)
		cfg.IntervalMinutes = 5
		cfg.MinRequests = 1
		_, err = repo.UpdateConfig(ctx, *cfg, cfg.Version, 0)
		require.NoError(t, err)
		require.NoError(t, repo.UpdateIdleProbe(ctx, service.ChannelMonitorV3IdleProbe{Enabled: true, Groups: []service.ChannelMonitorV3IdleProbeGroup{{GroupID: g.ID}}}))
		addModels = func(from, to int) {
			t.Helper()
			for n := from; n < to; n++ {
				model := fmt.Sprintf("rotation-%02d", n)
				_, err = repo.CreateComponent(ctx, service.ChannelMonitorV3ComponentInput{Name: model, Model: model, GroupID: g.ID, Enabled: true, Visibility: "public"})
				require.NoError(t, err)
			}
		}
	}
	addModels(0, targets)

	reviewModels := map[string]bool{}
	if reviews {
		type modelScope struct{ model, scope string }
		scopes := []modelScope{}
		for n := range targets {
			model := fmt.Sprintf("rotation-%02d", n)
			scope := model
			if lane == "v2" {
				scope = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("candy-v1:%s:medium:1", model))))
			}
			scopes = append(scopes, modelScope{model, fmt.Sprintf("%x", sha256.Sum256([]byte(scope)))})
		}
		sort.Slice(scopes, func(i, j int) bool { return scopes[i].scope < scopes[j].scope })
		stamp := time.Now().UTC().Truncate(5 * time.Minute).Add(-20 * time.Minute)
		for _, item := range scopes[len(scopes)-4:] {
			reviewModels[item.model] = true
			if lane == "v2" {
				key := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("candy-v1:%s:medium:1", item.model))))
				_, err = db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_candy_results(group_id,config_key,model,reasoning_effort,slot,checked_at,finished_at,verdict) VALUES($1,$2,$3,'medium',$4::timestamptz,$4::timestamptz,$4::timestamptz+INTERVAL '1 second','correct')`, g.ID, key, item.model, stamp)
			} else {
				key := service.ChannelMonitorV3ProbeConfigKey(item.model, "", 5)
				_, err = db.ExecContext(ctx, `INSERT INTO channel_monitor_v3_probe_results(group_id,config_key,model,slot_start,slot_minutes,started_at,finished_at,outcome) VALUES($1,$2,$3,$4::timestamptz,5,$4::timestamptz,$4::timestamptz+INTERVAL '1 second','success')`, g.ID, key, item.model, stamp)
			}
			require.NoError(t, err)
		}
	}

	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.RecoveryReservePercent = 0
	policy.Concurrency = 8
	policy.SiteConcurrency = 8
	policy.KeyConcurrency = 8
	command := monitoringBudgetNodeCommand{Mode: lane, DSN: monitoringBudgetNodeDSN(t, db), RedisAddress: options.Addr, RedisDB: options.DB, Requests: 1, ObserveQueue: true,
		Tick: time.Now().UTC().Truncate(5 * time.Minute).Add(-30 * time.Second)}
	run := func() monitoringBudgetNodeReply {
		t.Helper()
		replies := make(chan monitoringBudgetNodeReply, 1)
		node := startMonitoringBudgetNode(t, command, replies)
		node.wait()
		return receiveMonitoringBudgetReply(t, replies)
	}
	// Model a busy existing day without relaxing the coverage/save validator.
	// Only the private fixture counter is seeded; HTTP observations start at zero.
	previouslySpent, rounds := 20000, 3
	policy.RequestsPerMinute = 100
	if growth {
		previouslySpent = 100000 // 64 one-minute candy checks fit within this daily capacity.
		policy.RequestsPerMinute = 1000
		rounds += (targets + 2*added) / batch
	}
	// Admission and Summary use the current UTC day on PostgreSQL, not Tick.
	// Allow the full child wait per round, one coordination retry on v3, and setup slack.
	window := time.Duration(rounds)*95*time.Second + time.Minute
	if lane == "v3" {
		window = time.Duration(rounds+1)*30*time.Second + time.Minute
	}
	var dbNow time.Time
	require.NoError(t, db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&dbNow))
	midnight := dbNow.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	if midnight.Sub(dbNow) <= window {
		t.Skipf("%s requires %s in one PostgreSQL UTC budget day; %s remaining", lane, window, midnight.Sub(dbNow))
	}
	_, err = db.ExecContext(ctx, `INSERT INTO monitoring_probe_budget_counters(dimension,scope_hash,bucket_start,used,regular_used) VALUES('global_day','',date_trunc('day',clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',$1,$1)`, previouslySpent)
	require.NoError(t, err)
	previousDeferred := 0
	for round := range rounds {
		if growth && (round == 1 || round == 2) {
			from := targets + (round-1)*added
			addModels(from, from+added)
		}
		calls := (round + 1) * batch
		policy.RequestsPerDay = int64(previouslySpent + calls)
		policy, err = budget.SaveSettings(ctx, policy)
		require.NoError(t, err)
		if !growth && lane == "v3" && round == 1 {
			_, err = db.ExecContext(ctx, `ALTER TABLE monitoring_group_probe_turns RENAME TO hidden_group_turns`)
			require.NoError(t, err)
			reply := run()
			require.Equal(t, "coordination_unavailable", reply.State)
			mu.Lock()
			sum := 0
			for _, n := range seen {
				sum += n
			}
			mu.Unlock()
			require.Equal(t, 4, sum, "usable budget must not bypass missing shared state")
			_, err = db.ExecContext(ctx, `ALTER TABLE hidden_group_turns RENAME TO monitoring_group_probe_turns`)
			require.NoError(t, err)
		}
		reply := run()
		require.Equal(t, http.StatusOK, reply.Status)
		require.NotEqual(t, "coordination_unavailable", reply.State)
		mu.Lock()
		observed := maps.Clone(seen)
		mu.Unlock()
		if reviews && round == 0 {
			for model := range observed {
				require.True(t, reviewModels[model], "only native due reviews may spend the first four physical requests")
			}
		}
		if calls <= targets {
			require.Len(t, observed, calls)
			for model, count := range observed {
				require.Equal(t, 1, count, "new processes must not spend increased budget on a previously served scope: %s", model)
			}
			if calls == targets {
				for n := range targets {
					require.Equal(t, 1, observed[fmt.Sprintf("rotation-%02d", n)], "new models must not displace original model %d", n)
				}
			}
		}
		summary, err := budget.Summary(ctx)
		require.NoError(t, err)
		require.EqualValues(t, previouslySpent+calls, summary.DayUsed)
		require.Zero(t, summary.ActiveRequests)
		require.EqualValues(t, calls*7, summary.DayTokens)
		require.EqualValues(t, calls, summary.UsageReported)
		require.Zero(t, summary.UsageUnknown)
		require.Zero(t, summary.UsagePending)
		if growth {
			require.Equal(t, "budget_paused", reply.State)
			deferred := assertGroupProbeGrowth(t, db, lane, observed, calls, targets, targets+min(round, 2)*added)
			require.Greater(t, deferred, previousDeferred, "round %d must persist new budget deferrals", round+1)
			previousDeferred = deferred
			active, err := NewConcurrencyCache(rdb, 1, 60).GetAccountConcurrency(ctx, a.ID)
			require.NoError(t, err)
			require.Zero(t, active)
			t.Logf("%s round %d: %d HTTP, %d models reached, %d reported tokens", lane, round+1, calls, len(observed), summary.DayTokens)
		}
		command.Tick = command.Tick.Add(5 * time.Minute)
	}
	var accountAfter string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, a.ID).Scan(&accountAfter))
	require.Equal(t, accountBefore, accountAfter)
	var usage int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&usage))
	require.Zero(t, usage)
}

func assertGroupProbeGrowth(t *testing.T, db *sql.DB, lane string, observed map[string]int, calls, initial, inventory int) int {
	t.Helper()
	ctx := t.Context()
	var targets, outstanding int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*), count(claim_until) +
		(SELECT count(*) FROM monitoring_probe_budget_waiters) FROM monitoring_group_probe_turns WHERE lane=$1`, lane).Scan(&targets, &outstanding))
	require.Equal(t, inventory, targets)
	require.Zero(t, outstanding)

	// Compare each model's actual replies to its own chronological history, not a
	// group average. A deferred check neither erases a failure nor proves recovery.
	query := `SELECT model, verdict='correct', verdict='incorrect', verdict='deferred', budget_deferral
		FROM channel_monitor_v2_candy_results ORDER BY id`
	if lane == "v3" {
		query = `SELECT model, outcome='success', outcome='failure' AND error_category='wrong_answer', outcome='deferred', budget_deferral
			FROM channel_monitor_v3_probe_results ORDER BY id`
	}
	rows, err := db.QueryContext(ctx, query)
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	history := map[string]int{}
	var sent, deferred, incorrect int
	for rows.Next() {
		var model string
		var pass, wrong, paused bool
		var raw []byte
		require.NoError(t, rows.Scan(&model, &pass, &wrong, &paused, &raw))
		if paused {
			var reason service.MonitoringProbeBudgetDenial
			require.NoError(t, json.Unmarshal(raw, &reason))
			require.Equal(t, "global_day", reason.Scope)
			require.Equal(t, "request_limit", reason.Reason)
			deferred++
			continue
		}
		require.Nil(t, raw)
		history[model]++
		sent++
		if wrong {
			incorrect++
		}
		wantWrong := model < "rotation-04" && history[model] == 1
		require.Equal(t, wantWrong, wrong, model)
		require.Equal(t, !wantWrong, pass, model)
	}
	require.NoError(t, rows.Err())
	if calls >= initial {
		require.Equal(t, 4, incorrect, "preserve the four original incorrect replies")
	}
	require.Equal(t, calls, sent)
	require.Equal(t, observed, history)
	if calls == initial+inventory {
		for n := range inventory {
			want := 1
			if n < initial {
				want++
			}
			model := fmt.Sprintf("rotation-%02d", n)
			require.Equal(t, want, observed[model], model)
		}
	}
	return deferred
}
